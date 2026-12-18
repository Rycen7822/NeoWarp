package control

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
)

func openControlTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA foreign_keys=ON;"} {
		if _, err := db.Exec(p); err != nil {
			t.Fatalf("exec %q: %v", p, err)
		}
	}
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}
	ts := "2026-12-18T09:30:00Z"
	if _, err := db.Exec(`
		INSERT INTO bots (id, slug, name, agent, folder, allow_worker_approvals, created_at, updated_at)
		VALUES ('bot-1', 'helper', 'Helper', 'codex', 'helper', 0, ?, ?),
		       ('bot-2', 'other', 'Other', 'codex', 'other', 1, ?, ?)`, ts, ts, ts, ts); err != nil {
		t.Fatalf("seed bots: %v", err)
	}
	return db
}

type fakeWorktreeProvisioner struct {
	mu           sync.Mutex
	seenActivate []bool
	created      int
}

func (f *fakeWorktreeProvisioner) CreateBackground(_ context.Context, spec WorktreeSpec) (WorktreeInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seenActivate = append(f.seenActivate, spec.Activate)
	if spec.Activate {
		return WorktreeInfo{}, ErrInvalidArgument
	}
	f.created++
	return WorktreeInfo{
		ID:     "wt-" + spec.TaskID,
		Path:   `D:\worktrees\` + spec.TaskID,
		Branch: "neowarp/auto/" + spec.TaskID,
	}, nil
}

type fakeWorkerController struct {
	mu       sync.Mutex
	busy     map[string]bool
	outputs  map[string]string
	released map[string]int
	stopped  map[string]int
}

func newFakeWorkerController() *fakeWorkerController {
	return &fakeWorkerController{
		busy:     make(map[string]bool),
		outputs:  make(map[string]string),
		released: make(map[string]int),
		stopped:  make(map[string]int),
	}
}

func (c *fakeWorkerController) Start(_ context.Context, d WorkerDispatch, _ string) error {
	c.mu.Lock()
	c.outputs[d.DispatchID] = "live output line 1\nlive output line 2\n"
	c.mu.Unlock()
	return nil
}

func (c *fakeWorkerController) Stop(_ context.Context, dispatchID string) error {
	c.mu.Lock()
	c.stopped[dispatchID]++
	c.mu.Unlock()
	return nil
}

func (c *fakeWorkerController) Release(_ context.Context, dispatchID string) error {
	c.mu.Lock()
	c.released[dispatchID]++
	delete(c.outputs, dispatchID)
	c.mu.Unlock()
	return nil
}

func (c *fakeWorkerController) ReadOutput(_ context.Context, dispatchID, _ string) (ArchiveKind, string, error) {
	c.mu.Lock()
	out := c.outputs[dispatchID]
	c.mu.Unlock()
	if out == "" {
		return "", "", ErrWorkerOutputUnavailable
	}
	return ArchiveTerminalTail, out, nil
}

func (c *fakeWorkerController) IsBusy(dispatchID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.busy[dispatchID]
}

func TestOrchestrationMailboxWaitKeepaliveReplyAndDecisionGates(t *testing.T) {
	ctx := context.Background()
	db := openControlTestDB(t)
	now := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)
	ctrl := newFakeWorkerController()
	orch := NewOrchestrator(db, func() time.Time { return now }, WithWorkerController(ctrl))

	run, err := orch.RunCreate(ctx, "bot-1", "Implement feature", "", "caller-1", "req-run-1")
	if err != nil {
		t.Fatalf("RunCreate: %v", err)
	}
	runReplay, err := orch.RunCreate(ctx, "bot-1", "Implement feature", "", "caller-1", "req-run-1")
	if err != nil || runReplay.ID != run.ID {
		t.Fatalf("RunCreate --retry-request replay failed: (%+v, %v)", runReplay, err)
	}
	if _, err := orch.RunCreate(ctx, "bot-1", "Different objective", "", "caller-1", "req-run-1"); !errors.Is(err, ErrReceiptPayloadMismatch) {
		t.Fatalf("expected ErrReceiptPayloadMismatch, got %v", err)
	}

	mailbox := "run:" + run.ID
	if _, err := orch.Send(ctx, SendRequest{
		RunID: run.ID, FromHandle: "dispatch:wrk-1", ToHandle: mailbox,
		Subject: "Progress", Body: "Compiling", Type: "status",
	}); err != nil {
		t.Fatalf("Send status: %v", err)
	}

	peekStatus, err := orch.Check(ctx, CheckRequest{MailboxHandle: mailbox, Peek: true, Types: []string{"status"}})
	if err != nil || len(peekStatus.Messages) != 1 || peekStatus.Messages[0].Read {
		t.Fatalf("Check --peek failed: (%+v, %v)", peekStatus, err)
	}

	var keepalives int
	var keepMu sync.Mutex
	waitDone := make(chan CheckResult, 1)
	waitErr := make(chan error, 1)
	go func() {
		res, cerr := orch.Check(ctx, CheckRequest{
			RunID:             run.ID,
			MailboxHandle:     mailbox,
			Types:             []string{"worker_done"},
			Wait:              true,
			Timeout:           2 * time.Second,
			KeepaliveInterval: 20 * time.Millisecond,
			OnKeepalive: func(ev KeepaliveEvent) {
				if ev.Keepalive {
					keepMu.Lock()
					keepalives++
					keepMu.Unlock()
				}
			},
			CallerFingerprint: "caller-1",
			RequestID:         "req-check-1",
		})
		if cerr != nil {
			waitErr <- cerr
			return
		}
		waitDone <- res
	}()

	time.Sleep(55 * time.Millisecond)
	doneMsg, err := orch.Send(ctx, SendRequest{
		RunID: run.ID, FromHandle: "dispatch:wrk-1", ToHandle: mailbox,
		Subject: "Finished", Body: "Tests green", Type: "worker_done",
	})
	if err != nil {
		t.Fatalf("Send worker_done: %v", err)
	}

	var firstDeliveryID string
	select {
	case cerr := <-waitErr:
		t.Fatalf("Check --wait failed: %v", cerr)
	case batch := <-waitDone:
		if len(batch.Messages) != 2 || batch.DeliveryID == "" {
			t.Fatalf("consuming Check --wait must return WHOLE unread FIFO batch (2 msgs), got %+v", batch)
		}
		if batch.Messages[0].Type != "status" || batch.Messages[1].ID != doneMsg.ID {
			t.Fatalf("unexpected FIFO order: %+v", batch.Messages)
		}
		firstDeliveryID = batch.DeliveryID
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Check --wait")
	}

	keepMu.Lock()
	gotKA := keepalives
	keepMu.Unlock()
	if gotKA == 0 {
		t.Fatalf("expected at least 1 keepalive while blocked on Check --wait")
	}

	reply, err := orch.Reply(ctx, ReplyRequest{
		MessageID: doneMsg.ID, FromHandle: mailbox, Body: "Thanks, reviewing now",
	})
	if err != nil || reply.ToHandle != "dispatch:wrk-1" || reply.ThreadID != doneMsg.ID {
		t.Fatalf("Reply = (%+v, %v)", reply, err)
	}

	gate, err := orch.GateCreate(ctx, GateCreateRequest{
		RunID: run.ID, TaskID: "task-1", FromHandle: "dispatch:wrk-1",
		Question: "Deploy to staging?", Options: []string{"Yes", "No"},
	})
	if err != nil || gate.Status != "open" {
		t.Fatalf("GateCreate = (%+v, %v)", gate, err)
	}
	resolved, err := orch.GateResolve(ctx, GateResolveRequest{
		GateID: gate.ID, Resolution: "Yes", ResolvedBy: "owner",
	})
	if err != nil || resolved.Status != "resolved" || resolved.Resolution != "Yes" {
		t.Fatalf("GateResolve = (%+v, %v)", resolved, err)
	}
	if _, err := orch.GateResolve(ctx, GateResolveRequest{
		GateID: gate.ID, Resolution: "No", ResolvedBy: "owner",
	}); !errors.Is(err, ErrGateAlreadyResolved) {
		t.Fatalf("double GateResolve = %v, want ErrGateAlreadyResolved", err)
	}
	gates, err := orch.GateList(ctx, GateListFilter{RunID: run.ID, Status: "resolved"})
	if err != nil || len(gates) != 1 || gates[0].ID != gate.ID {
		t.Fatalf("GateList = (%+v, %v)", gates, err)
	}

	gen, err := orch.AdvanceConsumerGeneration(ctx, run.ID)
	if err != nil || gen != 1 {
		t.Fatalf("AdvanceConsumerGeneration = (%d, %v)", gen, err)
	}
	if err := orch.Ack(ctx, firstDeliveryID); !errors.Is(err, ErrDeliveryFenced) {
		t.Fatalf("Ack on superseded delivery must return ErrDeliveryFenced, got %v", err)
	}
	if _, err := orch.Send(ctx, SendRequest{
		RunID: run.ID, FromHandle: "dispatch:wrk-1", ToHandle: mailbox,
		Subject: "Post-gen", Body: "New batch", Type: "status",
	}); err != nil {
		t.Fatalf("Send post-gen: %v", err)
	}
	batch2, err := orch.Check(ctx, CheckRequest{RunID: run.ID, MailboxHandle: mailbox})
	if err != nil || batch2.DeliveryID == "" || batch2.ConsumerGeneration != 1 {
		t.Fatalf("Check post-gen = (%+v, %v)", batch2, err)
	}
	if err := orch.Ack(ctx, batch2.DeliveryID); err != nil {
		t.Fatalf("Ack current generation failed: %v", err)
	}
	if err := orch.Ack(ctx, batch2.DeliveryID); err != nil {
		t.Fatalf("repeat Ack must be idempotent, got %v", err)
	}
}

func TestWorkerLifecycleSettleAutoReleaseArchiveAndFailedTurn(t *testing.T) {
	ctx := context.Background()
	db := openControlTestDB(t)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wtProv := &fakeWorktreeProvisioner{}
	ctrl := newFakeWorkerController()
	orch := NewOrchestrator(
		db,
		func() time.Time { return now },
		WithWorktreeProvisioner(wtProv),
		WithWorkerController(ctrl),
	)

	w1, err := orch.WorkerStart(ctx, WorkerStartRequest{
		BotID: "bot-1", Agent: "codex", Spec: "Implement unit tests",
		CreateWorktree: true, CallerFingerprint: "c1", RequestID: "start-1",
	})
	if err != nil || w1.State != WorkerStateReady || w1.Handle != "dispatch:"+w1.DispatchID || w1.WorktreeID == "" {
		t.Fatalf("WorkerStart = (%+v, %v)", w1, err)
	}
	if len(wtProv.seenActivate) != 1 || wtProv.seenActivate[0] {
		t.Fatalf("WorkerStart must pass activate=false to worktree provisioner: %v", wtProv.seenActivate)
	}

	ctrl.busy[w1.DispatchID] = true
	if _, err := orch.Send(ctx, SendRequest{
		RunID: w1.RunID, ToHandle: w1.Handle, Subject: "Ping", Delivery: DeliveryImmediate,
	}); !errors.Is(err, ErrWorkerNotImmediate) {
		t.Fatalf("DeliveryImmediate on busy worker = %v, want ErrWorkerNotImmediate", err)
	}
	ctrl.busy[w1.DispatchID] = false

	if _, err := orch.SettleWorkerDone(ctx, WorkerDoneRequest{
		DispatchID: w1.DispatchID, Outcome: "succeeded", Body: "",
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty worker_done body must fail, got %v", err)
	}

	settled, err := orch.SettleWorkerDone(ctx, WorkerDoneRequest{
		DispatchID: w1.DispatchID, Outcome: "succeeded", Body: "All tests pass",
		CallerFingerprint: "c1", RequestID: "done-1",
	})
	if err != nil || settled.Dispatch.State != WorkerStateSucceeded || settled.AutoReleaseAt == nil {
		t.Fatalf("SettleWorkerDone = (%+v, %v)", settled, err)
	}
	if settled.AutoReleaseAt.Sub(now) != DefaultAutoReleaseDelay {
		t.Fatalf("expected 2m auto_release_at, got %v", settled.AutoReleaseAt.Sub(now))
	}

	dueBefore, err := orch.ProcessDueAutoReleases(ctx, now.Add(time.Minute))
	if err != nil || len(dueBefore) != 0 {
		t.Fatalf("should not auto-release before 2m: (%v, %v)", dueBefore, err)
	}
	dueAfter, err := orch.ProcessDueAutoReleases(ctx, now.Add(2*time.Minute+time.Second))
	if err != nil || len(dueAfter) != 1 || dueAfter[0] != w1.DispatchID {
		t.Fatalf("expected auto-release at 2m: (%v, %v)", dueAfter, err)
	}

	readAfterRelease, err := orch.WorkerRead(ctx, WorkerReadRequest{DispatchID: w1.DispatchID})
	if err != nil || !readAfterRelease.Archived || readAfterRelease.Content != "live output line 1\nlive output line 2\n" {
		t.Fatalf("worker-read must remain readable from bot_worker_archives after release: (%+v, %v)", readAfterRelease, err)
	}
	rel2, err := orch.WorkerRelease(ctx, w1.DispatchID, "", "")
	if err != nil || rel2.Status != "already_released" {
		t.Fatalf("second WorkerRelease should report already_released: (%+v, %v)", rel2, err)
	}

	w2, err := orch.WorkerStart(ctx, WorkerStartRequest{
		RunID: w1.RunID, BotID: "bot-1", Agent: "pi", Spec: "Keep open task", KeepOpen: true,
	})
	if err != nil {
		t.Fatalf("WorkerStart(w2): %v", err)
	}
	s2, err := orch.SettleWorkerDone(ctx, WorkerDoneRequest{
		DispatchID: w2.DispatchID, Outcome: "succeeded", Body: "Done",
	})
	if err != nil || s2.AutoReleaseAt != nil {
		t.Fatalf("--keep-open worker must not schedule auto_release_at: (%+v, %v)", s2, err)
	}

	wKeep, err := orch.WorkerStart(ctx, WorkerStartRequest{
		RunID: w1.RunID, BotID: "bot-1", Agent: "codex", Spec: "Keep open after settle",
	})
	if err != nil {
		t.Fatalf("WorkerStart(wKeep): %v", err)
	}
	if _, err := orch.SettleWorkerDone(ctx, WorkerDoneRequest{
		DispatchID: wKeep.DispatchID, Outcome: "succeeded", Body: "Done",
	}); err != nil {
		t.Fatalf("SettleWorkerDone(wKeep): %v", err)
	}
	kept, err := orch.WorkerKeepOpen(ctx, wKeep.DispatchID, "", "")
	if err != nil || !kept.KeepOpen || kept.AutoReleaseAt != nil {
		t.Fatalf("WorkerKeepOpen = (%+v, %v)", kept, err)
	}
	dueAfterKeep, err := orch.ProcessDueAutoReleases(ctx, now.Add(5*time.Minute))
	if err != nil || len(dueAfterKeep) != 0 {
		t.Fatalf("ProcessDueAutoReleases must skip kept-open worker: (%v, %v)", dueAfterKeep, err)
	}
	keptAfter, _ := orch.WorkerShow(ctx, wKeep.DispatchID)
	if !keptAfter.KeepOpen {
		t.Fatalf("keep_open flag must remain set after ProcessDueAutoReleases")
	}

	w3, err := orch.WorkerStart(ctx, WorkerStartRequest{
		RunID: w1.RunID, BotID: "bot-1", Agent: "agy", Spec: "Crash test",
	})
	if err != nil {
		t.Fatalf("WorkerStart(w3): %v", err)
	}
	ft1, err := orch.SettleFailedWorkerTurn(ctx, FailedTurnRequest{
		DispatchID: w3.DispatchID, TurnKey: "turn-9", FailureKind: "provider_error", ErrorDetail: "CLI crashed",
	})
	if err != nil || ft1.Action != "settled" || ft1.Dispatch.State != WorkerStateFailed {
		t.Fatalf("SettleFailedWorkerTurn(1) = (%+v, %v)", ft1, err)
	}
	ft2, err := orch.SettleFailedWorkerTurn(ctx, FailedTurnRequest{
		DispatchID: w3.DispatchID, TurnKey: "turn-9", FailureKind: "provider_error", ErrorDetail: "CLI crashed",
	})
	if err != nil || ft2.Action != "settled" || ft2.MessageID != ft1.MessageID {
		t.Fatalf("duplicate SettleFailedWorkerTurn must deduplicate idempotently: (%+v, %v)", ft2, err)
	}
}

func TestWorkerApprovalDelegationBoundaries(t *testing.T) {
	ctx := context.Background()
	db := openControlTestDB(t)
	now := time.Date(2026, 12, 18, 10, 30, 0, 0, time.UTC)

	engCfg := policy.DefaultEngineConfig()
	engCfg.Now = func() time.Time { return now }
	eng, err := policy.NewEngine(engCfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	orch := NewOrchestrator(db, func() time.Time { return now }, WithPolicyEngine(eng))

	w1, err := orch.WorkerStart(ctx, WorkerStartRequest{BotID: "bot-1", Agent: "codex", Spec: "Edit file"})
	if err != nil {
		t.Fatalf("WorkerStart: %v", err)
	}
	wtRoot := filepath.Join(t.TempDir(), "wt")

	if _, err := eng.Evaluate(ctx, policy.ActionRequest{
		RequestID: "apr-l2", RunID: w1.RunID, StepID: "s1", BotID: "bot-1",
		Initiator: policy.InitiatorPerson, Action: policy.ActionCreateDraftPR,
		WorktreeRoot: wtRoot, PlanDigest: "p1", PlanMaxLevel: policy.LevelL2, RequestedAt: now,
	}, nil); err != nil {
		t.Fatalf("Evaluate L2: %v", err)
	}
	if _, err := eng.Evaluate(ctx, policy.ActionRequest{
		RequestID: "apr-l3", RunID: w1.RunID, StepID: "s2", BotID: "bot-1",
		Initiator: policy.InitiatorPerson, Action: policy.ActionMergePR,
		WorktreeRoot: wtRoot, PlanDigest: "p2", PlanMaxLevel: policy.LevelL3, RequestedAt: now,
	}, nil); err != nil {
		t.Fatalf("Evaluate L3: %v", err)
	}

	if _, err := orch.ApproveWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
		BotID: "bot-1", Reason: "Looks safe",
		Prompt: WorkerApprovalPrompt{ApprovalID: "apr-l2", DispatchID: w1.DispatchID, Action: policy.ActionCreateDraftPR},
	}); !errors.Is(err, ErrWorkerApprovalsDisabled) {
		t.Fatalf("default allow_worker_approvals=0 must fail with ErrWorkerApprovalsDisabled, got %v", err)
	}

	if _, err := db.Exec(`UPDATE bots SET allow_worker_approvals = 1 WHERE id = 'bot-1'`); err != nil {
		t.Fatalf("enable allow_worker_approvals: %v", err)
	}

	if _, err := orch.ApproveWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
		BotID: "bot-1", Scope: policy.ApprovalScopeAllowBot, Reason: "Standing rule attempt",
		Prompt: WorkerApprovalPrompt{ApprovalID: "apr-l2", DispatchID: w1.DispatchID, Action: policy.ActionCreateDraftPR},
	}); !errors.Is(err, ErrStandingRuleForbidden) {
		t.Fatalf("standing scope must fail with ErrStandingRuleForbidden, got %v", err)
	}

	if _, err := orch.ApproveWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
		BotID: "bot-1", Reason: "Answer user question",
		Prompt: WorkerApprovalPrompt{ApprovalID: "apr-l2", DispatchID: w1.DispatchID, Action: policy.ActionCreateDraftPR, IsHumanQuestion: true},
	}); !errors.Is(err, ErrHumanApprovalRequired) {
		t.Fatalf("human question must fail with ErrHumanApprovalRequired, got %v", err)
	}

	if _, err := orch.ApproveWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
		BotID: "bot-1", Reason: "Try merge",
		Prompt: WorkerApprovalPrompt{ApprovalID: "apr-l3", DispatchID: w1.DispatchID, Action: policy.ActionEditWorktreeFile},
	}); !errors.Is(err, ErrHumanApprovalRequired) {
		t.Fatalf("L3 pending approval must ALWAYS refuse even with spoofed L1 prompt action, got %v", err)
	}

	if _, err := orch.ApproveWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
		BotID: "bot-2", Reason: "Foreign bot",
		Prompt: WorkerApprovalPrompt{ApprovalID: "apr-l2", DispatchID: w1.DispatchID, Action: policy.ActionCreateDraftPR},
	}); !errors.Is(err, ErrWorkerNotOwnedByBot) {
		t.Fatalf("foreign bot must fail with ErrWorkerNotOwnedByBot, got %v", err)
	}

	if _, err := orch.ApproveWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
		BotID: "bot-1", Reason: "Spoofed L1 action for L2 pending prompt",
		Prompt: WorkerApprovalPrompt{ApprovalID: "apr-l2", DispatchID: w1.DispatchID, Action: policy.ActionEditWorktreeFile},
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("mismatched Prompt.Action must be rejected, got %v", err)
	}

	okRes, err := orch.ApproveWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
		BotID: "bot-1", Reason: "Draft PR matches item scope",
		Prompt: WorkerApprovalPrompt{ApprovalID: "apr-l2", DispatchID: w1.DispatchID, Action: policy.ActionCreateDraftPR},
	})
	if err != nil || okRes.Decision != "approved" || okRes.Scope != policy.ApprovalScopeAllowOnce || okRes.GrantID == "" {
		t.Fatalf("opt-in L2 allow_once failed: (%+v, %v)", okRes, err)
	}

	wOther, err := orch.WorkerStart(ctx, WorkerStartRequest{BotID: "bot-2", Agent: "codex", Spec: "Other bot work"})
	if err != nil {
		t.Fatalf("WorkerStart(bot-2): %v", err)
	}

	if _, err := eng.Evaluate(ctx, policy.ActionRequest{
		RequestID: "apr-deny", RunID: w1.RunID, StepID: "s3", BotID: "bot-1",
		Initiator: policy.InitiatorPerson, Action: policy.ActionPostComment,
		WorktreeRoot: wtRoot, PlanDigest: "p3", PlanMaxLevel: policy.LevelL2, RequestedAt: now,
	}, nil); err != nil {
		t.Fatalf("Evaluate deny target: %v", err)
	}
	if _, err := orch.DenyWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
		BotID: "bot-2", Reason: "Cross-bot deny attempt",
		Prompt: WorkerApprovalPrompt{ApprovalID: "apr-deny", DispatchID: wOther.DispatchID, Action: policy.ActionPostComment},
	}); !errors.Is(err, ErrWorkerNotOwnedByBot) {
		t.Fatalf("cross-bot DenyWorkerPrompt must fail with ErrWorkerNotOwnedByBot, got %v", err)
	}
	if _, err := orch.DenyWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
		BotID: "bot-1", Reason: "L3 deny attempt",
		Prompt: WorkerApprovalPrompt{ApprovalID: "apr-l3", DispatchID: w1.DispatchID, Action: policy.ActionMergePR},
	}); !errors.Is(err, ErrHumanApprovalRequired) {
		t.Fatalf("DenyWorkerPrompt on L3 must fail with ErrHumanApprovalRequired, got %v", err)
	}
	denyRes, err := orch.DenyWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
		BotID: "bot-1", Reason: "Do not post comment yet",
		Prompt: WorkerApprovalPrompt{ApprovalID: "apr-deny", DispatchID: w1.DispatchID, Action: policy.ActionPostComment},
	})
	if err != nil || denyRes.Decision != "denied" {
		t.Fatalf("DenyWorkerPrompt = (%+v, %v)", denyRes, err)
	}
	msgs, err := orch.Inbox(ctx, InboxFilter{MailboxHandle: w1.Handle})
	if err != nil || len(msgs) != 1 || msgs[0].Body != "Do not post comment yet" {
		t.Fatalf("expected denial reason mailed to worker, got (%+v, %v)", msgs, err)
	}
}

type gatedStartController struct {
	*fakeWorkerController
	startedCh chan string
	releaseCh chan struct{}
}

func (g *gatedStartController) Start(ctx context.Context, d WorkerDispatch, spec string) error {
	_ = g.fakeWorkerController.Start(ctx, d, spec)
	g.startedCh <- d.DispatchID
	<-g.releaseCh
	return nil
}

func TestControlConcurrencyGuardsApprovalsInitiatorAndGateRead(t *testing.T) {
	ctx := context.Background()
	db := openControlTestDB(t)
	now := time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	gated := &gatedStartController{
		fakeWorkerController: newFakeWorkerController(),
		startedCh:            make(chan string, 1),
		releaseCh:            make(chan struct{}),
	}
	engCfg := policy.DefaultEngineConfig()
	engCfg.Now = nowFn
	eng, err := policy.NewEngine(engCfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	orch := NewOrchestrator(db, nowFn, WithWorkerController(gated), WithPolicyEngine(eng))

	startDone := make(chan WorkerDispatch, 1)
	startErr := make(chan error, 1)
	go func() {
		d, serr := orch.WorkerStart(ctx, WorkerStartRequest{BotID: "bot-1", Agent: "codex", Spec: "raced start"})
		if serr != nil {
			startErr <- serr
			return
		}
		startDone <- d
	}()

	dispID := <-gated.startedCh
	stopped, err := orch.WorkerStop(ctx, dispID, "", "")
	if err != nil || stopped.State != WorkerStateStopped {
		t.Fatalf("WorkerStop during starting = (%+v, %v)", stopped, err)
	}
	close(gated.releaseCh)

	select {
	case serr := <-startErr:
		t.Fatalf("WorkerStart unexpected error: %v", serr)
	case d := <-startDone:
		if d.State != WorkerStateStopped {
			t.Fatalf("WorkerStart must not clobber stopped worker, returned state=%s", d.State)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WorkerStart")
	}
	shown, err := orch.WorkerShow(ctx, dispID)
	if err != nil || shown.State != WorkerStateStopped {
		t.Fatalf("DB worker state must remain stopped, got (%+v, %v)", shown, err)
	}
	gated.mu.Lock()
	stopCalls := gated.stopped[dispID]
	gated.mu.Unlock()
	if stopCalls < 2 {
		t.Fatalf("expected controller.Stop cleanup on raced WorkerStart, stopCalls=%d", stopCalls)
	}

	if _, err := db.Exec(`UPDATE bots SET allow_worker_approvals = 1 WHERE id = 'bot-1'`); err != nil {
		t.Fatalf("enable approvals: %v", err)
	}
	wtRoot := filepath.Join(t.TempDir(), "wt")
	if _, err := eng.Evaluate(ctx, policy.ActionRequest{
		RequestID: "apr-init-l2", RunID: stopped.RunID, StepID: "s1", BotID: "bot-1",
		Initiator: policy.InitiatorPerson, Action: policy.ActionCreateDraftPR,
		WorktreeRoot: wtRoot, PlanDigest: "p1", PlanMaxLevel: policy.LevelL2, RequestedAt: now,
	}, nil); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	for _, tc := range []struct {
		init policy.InitiatorKind
		want error
	}{
		{policy.InitiatorKind("bogus"), ErrInvalidArgument},
		{policy.InitiatorMemoryTidy, ErrUIActionDenied},
		{policy.InitiatorLookAround, ErrUIActionDenied},
	} {
		if _, err := orch.ApproveWorkerPrompt(ctx, WorkerApprovalDecisionRequest{
			BotID:     "bot-1",
			Initiator: tc.init,
			Reason:    "attempt",
			Prompt:    WorkerApprovalPrompt{ApprovalID: "apr-init-l2", DispatchID: dispID, Action: policy.ActionCreateDraftPR},
		}); !errors.Is(err, tc.want) {
			t.Fatalf("ApproveWorkerPrompt(initiator=%q) = %v, want %v", tc.init, err, tc.want)
		}
	}

	gate, err := orch.GateCreate(ctx, GateCreateRequest{
		RunID: stopped.RunID, FromHandle: "dispatch:" + dispID, Question: "Proceed?",
	})
	if err != nil {
		t.Fatalf("GateCreate: %v", err)
	}
	if _, err := orch.GateResolve(ctx, GateResolveRequest{
		GateID: gate.ID, Resolution: "yes", ResolvedBy: "owner",
	}); err != nil {
		t.Fatalf("GateResolve: %v", err)
	}
	var readFlag int
	if err := db.QueryRowContext(ctx, `SELECT read FROM bot_orchestration_messages WHERE id = ?`, gate.ID).Scan(&readFlag); err != nil {
		t.Fatalf("query gate read flag: %v", err)
	}
	if readFlag != 1 {
		t.Fatalf("GateResolve must set read = 1, got %d", readFlag)
	}

	if _, err := orch.Send(ctx, SendRequest{
		RunID: stopped.RunID, FromHandle: "dispatch:" + dispID, ToHandle: "run:" + stopped.RunID, Subject: "Hi", Body: "x",
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	batch, err := orch.Check(ctx, CheckRequest{RunID: stopped.RunID, MailboxHandle: "run:" + stopped.RunID})
	if err != nil || batch.DeliveryID == "" {
		t.Fatalf("Check: (%+v, %v)", batch, err)
	}
	if _, err := orch.AdvanceConsumerGeneration(ctx, stopped.RunID); err != nil {
		t.Fatalf("AdvanceConsumerGeneration: %v", err)
	}
	if err := orch.Ack(ctx, batch.DeliveryID); !errors.Is(err, ErrDeliveryFenced) {
		t.Fatalf("Ack on fenced delivery = %v, want ErrDeliveryFenced", err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for i := 0; i < 8; i++ {
		failIt := i%2 == 0
		wg.Add(1)
		go func(doFail bool) {
			defer wg.Done()
			_, _, rerr := RunIdempotent(ctx, db, nowFn, "fp-race", "req-race", "op", "hash-same", func() (string, error) {
				if doFail {
					return "", errors.New("transient failure")
				}
				return "ok", nil
			})
			if errors.Is(rerr, ErrReceiptPayloadMismatch) {
				errCh <- rerr
			}
		}(failIt)
	}
	wg.Wait()
	close(errCh)
	for rerr := range errCh {
		t.Fatalf("RunIdempotent must never report ErrReceiptPayloadMismatch on identical concurrent retries: %v", rerr)
	}
}

package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func openControlTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA synchronous=OFF;", "PRAGMA foreign_keys=ON;"} {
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

func TestUIActionControllerDefaultsAutoApproveAndUnattendedL3Fuse(t *testing.T) {
	ctx := context.Background()
	db := openControlTestDB(t)
	now := time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC)

	engCfg := policy.DefaultEngineConfig()
	engCfg.Policy.DenyUnattendedL3 = true
	engCfg.Now = func() time.Time { return now }
	eng, err := policy.NewEngine(engCfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	autoApprove := false
	var executed []UIActionRequest
	execFn := UIActionExecutorFunc(func(_ context.Context, req UIActionRequest) (UIActionReceipt, error) {
		executed = append(executed, req)
		return UIActionReceipt{TabID: "tab-1", Focused: req.Focus}, nil
	})
	uiCtrl := NewUIActionController(UIActionConfig{
		AutoApproveUIActions: func() bool { return autoApprove },
		PolicyEngine:         eng,
		Executor:             execFn,
		DB:                   db,
		Now:                  func() time.Time { return now },
	})

	wtRoot := t.TempDir()
	bgOut, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:         UIActionFileOpen,
		BotID:        "bot-1",
		SessionID:    "sess-1",
		Initiator:    policy.InitiatorPerson,
		WorktreeRoot: wtRoot,
		Path:         "internal/main.go",
		Line:         42,
		Column:       7,
	})
	if err != nil || bgOut.Status != UIStatusExecuted || bgOut.Focused || len(executed) != 1 {
		t.Fatalf("background file.open should execute without stealing focus: (%+v, %v)", bgOut, err)
	}

	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind: UIActionFileOpen, Path: "a.go", Column: 4,
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("--column without --line must fail, got %v", err)
	}

	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind: UIActionFileDiff, WorktreeRoot: wtRoot, Path: filepath.Join("..", "outside.txt"),
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("path escaping worktree must fail with ErrUIActionDenied, got %v", err)
	}

	outsideDir := t.TempDir()
	escapeLink := filepath.Join(wtRoot, "escape-link")
	linkCreated := os.Symlink(outsideDir, escapeLink) == nil
	if !linkCreated && runtime.GOOS == "windows" {
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", escapeLink, outsideDir)
		procutil.HideWindow(cmd)
		linkCreated = cmd.Run() == nil
	}
	if !linkCreated {
		t.Fatalf("failed to create test symlink or Windows junction for escape test")
	}
	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:         UIActionFileOpen,
		WorktreeRoot: wtRoot,
		Path:         filepath.Join("escape-link", "sub", "newfile.go"),
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("non-existent leaf under symlink/junction escaping worktree must fail closed, got %v", err)
	}

	offerReq := UIActionRequest{
		Kind:         UIActionOfferProposal,
		BotID:        "bot-1",
		SessionID:    "sess-1",
		Initiator:    policy.InitiatorPerson,
		OfferKind:    "bot_create",
		OfferTitle:   "Create Release Bot",
		OfferSummary: "Monitors release branches.",
	}
	cardOut, err := uiCtrl.Dispatch(ctx, offerReq)
	if err != nil || cardOut.Status != UIStatusConfirmationRequired || cardOut.Card == nil || len(executed) != 1 {
		t.Fatalf("with auto-approve OFF, --offer must emit confirmation card without executing: (%+v, %v)", cardOut, err)
	}

	autoApprove = true
	autoOut, err := uiCtrl.Dispatch(ctx, offerReq)
	if err != nil || autoOut.Status != UIStatusExecuted || !autoOut.AutoApproved || len(executed) != 2 {
		t.Fatalf("with auto-approve ON, person --offer should auto-execute: (%+v, %v)", autoOut, err)
	}

	l3Out, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:         UIActionOfferProposal,
		BotID:        "bot-1",
		SessionID:    "sess-sched",
		Initiator:    policy.InitiatorSchedule,
		WorktreeRoot: wtRoot,
		OfferKind:    "config_change",
		OfferTitle:   "Merge PR #99",
		PolicyAction: policy.ActionMergePR,
	})
	if !errors.Is(err, ErrUnattendedL3Blocked) || l3Out.Status != UIStatusDenied || len(executed) != 2 {
		t.Fatalf("unattended L3 MUST fail closed even when bots_auto_approve_ui_actions=true: (%+v, %v)", l3Out, err)
	}

	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:      UIActionBotChatsOpen,
		BotID:     "bot-1",
		Initiator: policy.InitiatorMemoryTidy,
		ChatID:    "chat-1",
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("memory_tidy must deny all UI actions, got %v", err)
	}

	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:      UIActionFileOpenChanged,
		BotID:     "bot-1",
		Initiator: policy.InitiatorLookAround,
		Focus:     true,
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("look_around must deny focus-stealing actions, got %v", err)
	}

	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:      UIActionBotChatsOpen,
		BotID:     "bot-1",
		Initiator: policy.InitiatorLookAround,
		ChatID:    "chat-1",
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("look_around must deny bot.chats.open, got %v", err)
	}

	var auditCount int
	err = db.QueryRow(
		`SELECT COUNT(*) FROM bot_audit_events WHERE bot_id = 'bot-1' AND initiator_kind = 'schedule'`,
	).Scan(&auditCount)
	if err != nil || auditCount == 0 {
		t.Fatalf("expected schedule initiator audit row in bot_audit_events, count=%d err=%v", auditCount, err)
	}

	for _, initKind := range []policy.InitiatorKind{
		policy.InitiatorSchedule,
		policy.InitiatorEvent,
		policy.InitiatorHandoff,
		policy.InitiatorLookAround,
	} {
		for _, req := range []UIActionRequest{
			{Kind: UIActionFileOpen, BotID: "bot-1", Initiator: initKind, Path: "outside.go"},
			{Kind: UIActionFileDiff, BotID: "bot-1", Initiator: initKind, Path: "outside.go"},
			{Kind: UIActionFileOpenChanged, BotID: "bot-1", Initiator: initKind, Mode: "diff"},
		} {
			out, derr := uiCtrl.Dispatch(ctx, req)
			if !errors.Is(derr, ErrUIActionDenied) || out.Status != UIStatusDenied {
				t.Fatalf("non-person %s %s with empty WorktreeRoot must deny, got (%+v, %v)", initKind, req.Kind, out, derr)
			}
		}
	}
}

func TestUIActionControllerWindowsRootRelativePathsAndPolicyWithoutWorktree(t *testing.T) {
	ctx := context.Background()
	db := openControlTestDB(t)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	engCfg := policy.DefaultEngineConfig()
	engCfg.Policy.DenyUnattendedL3 = true
	engCfg.Project.L2Mode = policy.ProjectL2Deny
	engCfg.Now = func() time.Time { return now }
	eng, err := policy.NewEngine(engCfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	var executed []UIActionRequest
	uiCtrl := NewUIActionController(UIActionConfig{
		AutoApproveUIActions: func() bool { return true },
		PolicyEngine:         eng,
		Executor: UIActionExecutorFunc(func(_ context.Context, req UIActionRequest) (UIActionReceipt, error) {
			executed = append(executed, req)
			return UIActionReceipt{TabID: "tab-1", Opened: []string{req.Path}}, nil
		}),
		DB:  db,
		Now: func() time.Time { return now },
	})

	wtRoot := t.TempDir()
	for _, badPath := range []string{`\Windows\win.ini`, `/Windows/win.ini`, `C:..\outside.txt`, `D:foo.txt`} {
		out, derr := uiCtrl.Dispatch(ctx, UIActionRequest{
			Kind:         UIActionFileOpen,
			BotID:        "bot-1",
			Initiator:    policy.InitiatorSchedule,
			WorktreeRoot: wtRoot,
			Path:         badPath,
		})
		if !errors.Is(derr, ErrUIActionDenied) || out.Status == UIStatusExecuted {
			t.Fatalf("path %q must be denied, got (%+v, %v)", badPath, out, derr)
		}
	}

	okOut, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:         UIActionFileOpen,
		BotID:        "bot-1",
		Initiator:    policy.InitiatorSchedule,
		WorktreeRoot: wtRoot,
		Path:         filepath.Join("src", "newfile.go"),
	})
	if err != nil || okOut.Status != UIStatusExecuted || len(executed) != 1 {
		t.Fatalf("valid relative path should execute: (%+v, %v)", okOut, err)
	}
	if !filepath.IsAbs(executed[0].Path) || filepath.Base(executed[0].Path) != "newfile.go" {
		t.Fatalf("executor must receive canonical absolute path with full leaf, got %q", executed[0].Path)
	}

	denyOut, derr := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:         UIActionOfferProposal,
		BotID:        "bot-1",
		Initiator:    policy.InitiatorSchedule,
		OfferKind:    "pr_comment",
		OfferTitle:   "Post comment",
		PolicyAction: policy.ActionPostComment,
	})
	if !errors.Is(derr, ErrUIActionDenied) || denyOut.Status != UIStatusDenied {
		t.Fatalf("ProjectL2Deny must be enforced even with empty WorktreeRoot, got (%+v, %v)", denyOut, derr)
	}
}

type fakeDesktopBridge struct {
	attached bool
	method   string
	req      UIActionRequest
	receipt  UIActionReceipt
	err      error
}

func (f *fakeDesktopBridge) HasDesktop() bool { return f.attached }

func (f *fakeDesktopBridge) CallDesktop(_ context.Context, method string, params any, out any) error {
	f.method = method
	if r, ok := params.(UIActionRequest); ok {
		f.req = r
	}
	if f.err != nil {
		return f.err
	}
	if dst, ok := out.(*UIActionReceipt); ok {
		*dst = f.receipt
	}
	return nil
}

func TestDesktopBridgeUIExecutor(t *testing.T) {
	ctx := context.Background()
	bridge := &fakeDesktopBridge{attached: false}
	exec := NewDesktopBridgeUIExecutor(bridge)

	if _, err := exec.ExecuteUIAction(ctx, UIActionRequest{Kind: UIActionFileOpen, Path: "a.go"}); !errors.Is(err, ErrRendererUnavailable) {
		t.Fatalf("detached bridge must return ErrRendererUnavailable, got %v", err)
	}

	bridge.attached = true
	bridge.receipt = UIActionReceipt{TabID: "tab-9", Focused: false, Opened: []string{"a.go"}}
	rec, err := exec.ExecuteUIAction(ctx, UIActionRequest{Kind: UIActionFileOpen, Path: "a.go"})
	if err != nil || bridge.method != rpcv1.MethodDesktopUIExecute || rec.TabID != "tab-9" || rec.Focused {
		t.Fatalf("attached bridge dispatch mismatch: method=%q rec=%+v err=%v", bridge.method, rec, err)
	}

	bridge.err = ipc.ErrNoDesktopRegistered
	if _, err := exec.ExecuteUIAction(ctx, UIActionRequest{Kind: UIActionFileOpen, Path: "a.go"}); !errors.Is(err, ErrRendererUnavailable) {
		t.Fatalf("ErrNoDesktopRegistered race must map to ErrRendererUnavailable, got %v", err)
	}
}

func TestUIActionPreviewCaptureAndRenderPromptPolicy(t *testing.T) {
	ctx := context.Background()
	engCfg := policy.DefaultEngineConfig()
	engCfg.Policy.DenyUnattendedL3 = true
	eng, err := policy.NewEngine(engCfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	var lastReq UIActionRequest
	exec := UIActionExecutorFunc(func(_ context.Context, req UIActionRequest) (UIActionReceipt, error) {
		lastReq = req
		if req.Kind == UIActionPreviewCapture {
			return UIActionReceipt{
				Focused:             false,
				CapturePNGBase64:    "iVBORw0KGgo=",
				CaptureWidth:        640,
				CaptureHeight:       360,
				CaptureDiagnostics:  []string{"ok"},
				CaptureOverflowHint: true,
			}, nil
		}
		return UIActionReceipt{TabID: "prompt-1", Focused: req.Focus}, nil
	})
	ctrl := NewUIActionController(UIActionConfig{
		AutoApproveUIActions: func() bool { return false },
		PolicyEngine:         eng,
		Executor:             exec,
	})

	capOut, err := ctrl.Dispatch(ctx, UIActionRequest{
		Kind:          UIActionPreviewCapture,
		BotID:         "bot-1",
		Initiator:     policy.InitiatorPerson,
		CaptureSource: `root = Card("Health")`,
		CaptureWidth:  640,
		CaptureHeight: 360,
		CaptureDark:   true,
		Focus:         true,
	})
	if err != nil || capOut.Status != UIStatusExecuted || capOut.Receipt == nil {
		t.Fatalf("Dispatch(preview_capture) = (%+v, %v)", capOut, err)
	}
	if lastReq.CaptureKind != "openui" || lastReq.Focus {
		t.Fatalf("preview_capture must default kind=openui and force Focus=false: %+v", lastReq)
	}
	if capOut.Receipt.CapturePNGBase64 != "iVBORw0KGgo=" ||
		capOut.Receipt.CaptureWidth != 640 ||
		capOut.Receipt.CaptureHeight != 360 ||
		!capOut.Receipt.CaptureOverflowHint {
		t.Fatalf("unexpected preview_capture receipt: %+v", capOut.Receipt)
	}

	for _, bad := range []UIActionRequest{
		{Kind: UIActionPreviewCapture, CaptureKind: "html", CaptureSource: "<div/>"},
		{Kind: UIActionPreviewCapture, CaptureKind: "svg", CaptureSource: "   "},
		{Kind: UIActionPreviewCapture, CaptureKind: "svg", CaptureSource: "<svg/>", CaptureWidth: -1},
	} {
		if _, err := ctrl.Dispatch(ctx, bad); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid preview_capture %+v err = %v, want ErrInvalidArgument", bad, err)
		}
	}

	if _, err := ctrl.Dispatch(ctx, UIActionRequest{
		Kind:          UIActionPreviewCapture,
		BotID:         "bot-1",
		Initiator:     policy.InitiatorMemoryTidy,
		CaptureKind:   "svg",
		CaptureSource: "<svg/>",
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("memory_tidy preview_capture err = %v, want ErrUIActionDenied", err)
	}

	if _, err := ctrl.Dispatch(ctx, UIActionRequest{
		Kind:          UIActionPreviewCapture,
		BotID:         "bot-1",
		Initiator:     policy.InitiatorSchedule,
		CaptureKind:   "svg",
		CaptureSource: "<svg/>",
		PolicyAction:  policy.ActionMergePR,
	}); !errors.Is(err, ErrUnattendedL3Blocked) {
		t.Fatalf("unattended L3 preview_capture err = %v, want ErrUnattendedL3Blocked", err)
	}

	bridge := &fakeDesktopBridge{
		attached: true,
		receipt: UIActionReceipt{
			CapturePNGBase64:    "AAAA",
			CaptureWidth:        800,
			CaptureHeight:       400,
			CaptureOverflowHint: false,
		},
	}
	rec, err := NewDesktopBridgeUIExecutor(bridge).ExecuteUIAction(ctx, UIActionRequest{
		Kind:          UIActionPreviewCapture,
		CaptureKind:   "math",
		CaptureSource: `x^2 + y^2 = z^2`,
	})
	if err != nil || rec.CapturePNGBase64 != "AAAA" || rec.CaptureWidth != 800 {
		t.Fatalf("DesktopBridgeUIExecutor preview_capture round-trip = (%+v, %v)", rec, err)
	}
}

func TestUIPromptBrokerAwaitAnswerSubmitDeclineAndTimeout(t *testing.T) {
	broker := NewUIPromptBroker(UIPromptBrokerOptions{})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	doneCh := make(chan struct {
		out UIPromptOutcome
		err error
	}, 1)
	go func() {
		out, err := broker.Create(ctx, UIPromptRequest{
			ID:            "p-submit",
			BotID:         "bot-1",
			SessionID:     "sess-1",
			Mode:          UIPromptModeAwaitAnswer,
			Title:         "Confirm Deploy",
			OpenUISource:  `root = Form("f", [Input("env", "Env", $env = "prod")])`,
			AllowNoteOnly: true,
		})
		doneCh <- struct {
			out UIPromptOutcome
			err error
		}{out: out, err: err}
	}()

	waitForPending(t, broker, "bot-1", "sess-1", "p-submit")

	settled, err := broker.Submit("p-submit", UIPromptAnswer{
		Summary: "Deploy to prod",
		Data:    map[string]any{"env": "prod"},
		Note:    "go ahead",
	})
	if err != nil || settled.Status != uiPromptStatusSubmitted {
		t.Fatalf("Submit = (%+v, %v)", settled, err)
	}
	if _, err := broker.Submit("p-submit", UIPromptAnswer{Summary: "dup"}); !errors.Is(err, ErrUIPromptAlreadyResolved) {
		t.Fatalf("double Submit err = %v, want ErrUIPromptAlreadyResolved", err)
	}

	res := <-doneCh
	if res.err != nil || res.out.Answer == nil || res.out.Answer.Summary != "Deploy to prod" ||
		res.out.Answer.Data["env"] != "prod" || res.out.Answer.Note != "go ahead" {
		t.Fatalf("Create(submit) = (%+v, %v)", res.out, res.err)
	}

	declineCh := make(chan struct {
		out UIPromptOutcome
		err error
	}, 1)
	go func() {
		out, err := broker.Create(ctx, UIPromptRequest{
			ID:           "p-decline",
			BotID:        "bot-1",
			SessionID:    "sess-1",
			Mode:         UIPromptModeAwaitAnswer,
			Title:        "Approve Restart",
			OpenUISource: `root = Card("Restart")`,
		})
		declineCh <- struct {
			out UIPromptOutcome
			err error
		}{out: out, err: err}
	}()
	waitForPending(t, broker, "bot-1", "sess-1", "p-decline")
	if _, err := broker.Decline("p-decline", "not now"); err != nil {
		t.Fatalf("Decline: %v", err)
	}
	decRes := <-declineCh
	if decRes.err != nil || decRes.out.Answer == nil || !decRes.out.Answer.Declined || decRes.out.Answer.Note != "not now" {
		t.Fatalf("Create(decline) = (%+v, %v)", decRes.out, decRes.err)
	}

	_, err = broker.Create(context.Background(), UIPromptRequest{
		ID:           "p-timeout",
		BotID:        "bot-1",
		Mode:         UIPromptModeAwaitAnswer,
		Title:        "Slow Prompt",
		OpenUISource: `root = Card("Wait")`,
		Timeout:      30 * time.Millisecond,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Create(timeout) err = %v, want context.DeadlineExceeded", err)
	}
	if left := broker.ListPending("bot-1", ""); len(left) != 0 {
		t.Fatalf("timed-out prompt must be removed from pending, got %+v", left)
	}
}

func TestUIPromptBrokerNotDrawnRetryCapAndAnswerLaterPersistence(t *testing.T) {
	homeDir := t.TempDir()
	broker := NewUIPromptBroker(UIPromptBrokerOptions{
		ResolveHomeDir: func(botID string) string {
			if botID == "bot-1" {
				return homeDir
			}
			return ""
		},
	})

	runNotDrawn := func(id, retryOf string) (UIPromptOutcome, error) {
		ch := make(chan struct {
			out UIPromptOutcome
			err error
		}, 1)
		go func() {
			out, err := broker.Create(context.Background(), UIPromptRequest{
				ID:           id,
				BotID:        "bot-1",
				SessionID:    "sess-r",
				Mode:         UIPromptModeAwaitAnswer,
				Title:        "Retry Form",
				OpenUISource: `root = BadWidget()`,
				RetryOf:      retryOf,
				Timeout:      2 * time.Second,
			})
			ch <- struct {
				out UIPromptOutcome
				err error
			}{out: out, err: err}
		}()
		waitForPending(t, broker, "bot-1", "sess-r", id)
		_, _ = broker.ReportNotDrawn(id, []string{"unknown component BadWidget"})
		got := <-ch
		return got.out, got.err
	}

	out1, err1 := runNotDrawn("nd-1", "")
	if !errors.Is(err1, ErrNotDrawnRetry) || !out1.CanRetry || out1.Prompt.NotDrawnCount != 1 {
		t.Fatalf("attempt 1 = (%+v, %v), want ErrNotDrawnRetry count=1", out1, err1)
	}
	out2, err2 := runNotDrawn("nd-2", "nd-1")
	if !errors.Is(err2, ErrNotDrawnRetry) || !out2.CanRetry || out2.Prompt.NotDrawnCount != 2 {
		t.Fatalf("attempt 2 = (%+v, %v), want ErrNotDrawnRetry count=2", out2, err2)
	}
	out3, err3 := runNotDrawn("nd-3", "nd-2")
	if !errors.Is(err3, ErrNotDrawnRetriesExhausted) || out3.CanRetry || out3.Prompt.NotDrawnCount != 3 {
		t.Fatalf("attempt 3 = (%+v, %v), want ErrNotDrawnRetriesExhausted count=3", out3, err3)
	}
	if _, err4 := broker.Create(context.Background(), UIPromptRequest{
		ID:           "nd-4",
		BotID:        "bot-1",
		Mode:         UIPromptModeAwaitAnswer,
		OpenUISource: `root = Card("Too late")`,
		RetryOf:      "nd-3",
	}); !errors.Is(err4, ErrNotDrawnRetriesExhausted) {
		t.Fatalf("attempt 4 err = %v, want ErrNotDrawnRetriesExhausted", err4)
	}

	deferredOut, err := broker.Create(context.Background(), UIPromptRequest{
		ID:            "def-1",
		BotID:         "bot-1",
		SessionID:     "sess-d",
		Mode:          UIPromptModeAnswerLater,
		Title:         "Deferred Question",
		OpenUISource:  `root = Card("Later")`,
		AllowNoteOnly: true,
	})
	if err != nil || deferredOut.Prompt.ID != "def-1" {
		t.Fatalf("Create(answer_later) = (%+v, %v)", deferredOut, err)
	}

	restarted := NewUIPromptBroker(UIPromptBrokerOptions{
		ResolveHomeDir: func(botID string) string {
			if botID == "bot-1" {
				return homeDir
			}
			return ""
		},
		ListHomeDirs: func() map[string]string {
			return map[string]string{"bot-1": homeDir}
		},
	})
	listed := restarted.ListPending("bot-1", "sess-d")
	if len(listed) != 1 || listed[0].ID != "def-1" || !listed[0].AllowNoteOnly {
		t.Fatalf("restarted ListPending = %+v, want [def-1]", listed)
	}
	if _, err := restarted.Submit("def-1", UIPromptAnswer{Note: "answered after restart"}); err != nil {
		t.Fatalf("restarted Submit(def-1): %v", err)
	}

	restartedAgain := NewUIPromptBroker(UIPromptBrokerOptions{
		ResolveHomeDir: func(botID string) string { return homeDir },
	})
	if remaining := restartedAgain.ListPending("bot-1", ""); len(remaining) != 0 {
		t.Fatalf("submitted deferred prompt must be cleaned up on disk, got %+v", remaining)
	}
}

func TestBuildOpenUIFromJSONSchemaElicitation(t *testing.T) {
	schema := map[string]any{
		"type":        "object",
		"description": "Configure deployment target",
		"required":    []any{"env", "email"},
		"properties": map[string]any{
			"env": map[string]any{
				"title": "Target Environment",
				"oneOf": []any{
					map[string]any{"const": "staging", "title": "Staging"},
					map[string]any{"const": "prod", "title": "Production"},
					map[string]any{"const": "other", "title": "Other"},
				},
			},
			"env_other": map[string]any{
				"type":        "string",
				"title":       "Custom Environment",
				"description": "Enter cluster name",
			},
			"replicas": map[string]any{
				"type":    "integer",
				"title":   "Replicas",
				"minimum": 1,
				"maximum": 16,
				"default": 3,
			},
			"dry_run": map[string]any{
				"type":    "boolean",
				"title":   "Dry Run",
				"default": true,
			},
			"email": map[string]any{
				"type":      "string",
				"title":     "Owner \"Email\"\nLine2",
				"format":    "email",
				"minLength": 5,
			},
		},
	}

	src, err := BuildOpenUIFromJSONSchema("Deploy Settings", schema)
	if err != nil {
		t.Fatalf("BuildOpenUIFromJSONSchema: %v", err)
	}
	for _, want := range []string{
		`Form("elicitation"`,
		`Card("Deploy Settings", [form], "Configure deployment target")`,
		`Select("env", [SelectItem("staging", "Staging"), SelectItem("prod", "Production"), SelectItem("other", "Other")]`,
		`Input("env_other", "Enter cluster name"`,
		`NumberInput("replicas", 1, 16, 1, $replicas = 3`,
		`Checkbox("dry_run", "Dry Run", $dry_run = true)`,
		`Input("email", "", $email = "", {required: true, minLength: 5, email: true})`,
		`Buttons([Button("Submit", Action([@ToAssistant("Submit Deploy Settings")]), "primary")])`,
		`"Owner \"Email\"\nLine2"`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("generated OpenUI missing %q:\n%s", want, src)
		}
	}
	idxEnv := strings.Index(src, `Select("env"`)
	idxOther := strings.Index(src, `Input("env_other"`)
	if idxEnv < 0 || idxOther < idxEnv {
		t.Fatalf("env_other must appear right after env:\n%s", src)
	}

	if _, err := BuildOpenUIFromJSONSchema("Bad", map[string]any{"type": "string"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("non-object schema err = %v, want ErrInvalidArgument", err)
	}
	if _, err := BuildOpenUIFromJSONSchema("Empty", map[string]any{"type": "object"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty properties schema err = %v, want ErrInvalidArgument", err)
	}

	extSchema := map[string]any{
		"type": "object",
		"$defs": map[string]any{
			"Runner": map[string]any{
				"type": "string",
				"oneOf": []any{
					map[string]any{"const": "native", "title": "Native"},
					map[string]any{"const": "docker", "title": "Docker"},
				},
			},
		},
		"properties": map[string]any{
			"q10": map[string]any{"type": "string", "title": "Tenth"},
			"q2": map[string]any{
				"type":  "array",
				"title": "Features",
				"items": map[string]any{"anyOf": []any{
					map[string]any{"const": "wal", "title": "WAL"},
					map[string]any{"const": "fts", "title": "FTS5"},
				}},
			},
			"q1": map[string]any{"$ref": "#/$defs/Runner", "title": "Runner"},
		},
	}
	extSrc, err := BuildOpenUIFromJSONSchema("Factory", extSchema)
	if err != nil {
		t.Fatalf("BuildOpenUIFromJSONSchema(ext): %v", err)
	}
	idxQ1 := strings.Index(extSrc, `Select("q1"`)
	idxQ2 := strings.Index(extSrc, `Select("q2"`)
	idxQ10 := strings.Index(extSrc, `Input("q10"`)
	if idxQ1 < 0 || idxQ2 < idxQ1 || idxQ10 < idxQ2 {
		t.Fatalf("expected natural numeric order q1 < q2 < q10 with $ref and array items:\n%s", extSrc)
	}
}

func TestSecretVaultScopesPrecedenceWipeAndNoSerialization(t *testing.T) {
	vault := NewSecretVault()

	rBot, err := vault.Store(SecretStoreRequest{
		BotID: "bot-1",
		Key:   "API_TOKEN",
		Value: "bot-secret-value",
		Scope: SecretScopeBot,
	})
	if err != nil || !rBot.OK || rBot.Key != "API_TOKEN" || rBot.Scope != SecretScopeBot {
		t.Fatalf("Store(bot) = (%+v, %v)", rBot, err)
	}
	rawReceipt, _ := json.Marshal(rBot)
	if strings.Contains(string(rawReceipt), "bot-secret-value") {
		t.Fatalf("SecretReceipt leaked secret value: %s", string(rawReceipt))
	}

	if _, err := vault.Store(SecretStoreRequest{
		BotID:     "bot-1",
		SessionID: "sess-1",
		Key:       "API_TOKEN",
		Value:     "session-secret-value",
		Scope:     SecretScopeSession,
	}); err != nil {
		t.Fatalf("Store(session): %v", err)
	}
	if _, err := vault.Store(SecretStoreRequest{
		BotID:     "bot-1",
		SessionID: "sess-1",
		Key:       "API_TOKEN",
		Value:     "once-secret-value",
		Scope:     SecretScopeOnce,
	}); err != nil {
		t.Fatalf("Store(once): %v", err)
	}

	v1, s1, err := vault.Consume("bot-1", "sess-1", "API_TOKEN")
	if err != nil || v1 != "once-secret-value" || s1 != SecretScopeOnce {
		t.Fatalf("Consume(1) = (%q, %q, %v), want once", v1, s1, err)
	}
	v2, s2, err := vault.Consume("bot-1", "sess-1", "API_TOKEN")
	if err != nil || v2 != "session-secret-value" || s2 != SecretScopeSession {
		t.Fatalf("Consume(2) = (%q, %q, %v), want session after once wiped", v2, s2, err)
	}

	vault.ClearSession("sess-1")
	v3, s3, err := vault.Consume("bot-1", "sess-1", "API_TOKEN")
	if err != nil || v3 != "bot-secret-value" || s3 != SecretScopeBot {
		t.Fatalf("Consume(3 after ClearSession) = (%q, %q, %v), want bot fallback", v3, s3, err)
	}

	vault.ClearBot("bot-1")
	if _, _, err := vault.Consume("bot-1", "sess-1", "API_TOKEN"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("Consume(after ClearBot) err = %v, want ErrSecretNotFound", err)
	}

	if _, err := vault.Store(SecretStoreRequest{
		BotID: "bot-1",
		Key:   "BAD",
		Value: "super-secret-xyz",
		Scope: "forever",
	}); !errors.Is(err, ErrInvalidSecretScope) || strings.Contains(err.Error(), "super-secret-xyz") {
		t.Fatalf("invalid scope err = %v (must not leak secret)", err)
	}

	if _, err := json.Marshal(vault); err == nil {
		t.Fatal("SecretVault.MarshalJSON must fail to prevent accidental secret serialization")
	}
	if strings.Contains(vault.String(), "secret-value") {
		t.Fatalf("SecretVault.String leaked contents: %s", vault.String())
	}
}

func waitForPending(t *testing.T, broker *UIPromptBroker, botID, sessionID, wantID string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		for _, p := range broker.ListPending(botID, sessionID) {
			if p.ID == wantID {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pending prompt %q", wantID)
}

func TestMailboxWaitWithoutKeepaliveWakesEventDriven(t *testing.T) {
	ctx := context.Background()
	db := openControlTestDB(t)
	orch := NewOrchestrator(db, nil)

	run, err := orch.RunCreate(ctx, "bot-1", "event-driven wait", "", "caller-ev", "req-ev-1")
	if err != nil {
		t.Fatalf("RunCreate: %v", err)
	}
	mailbox := "run:" + run.ID

	resCh := make(chan CheckResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, cerr := orch.Check(ctx, CheckRequest{
			RunID:         run.ID,
			MailboxHandle: mailbox,
			Wait:          true,
			Timeout:       2 * time.Second,
		})
		if cerr != nil {
			errCh <- cerr
			return
		}
		resCh <- res
	}()

	time.Sleep(25 * time.Millisecond)
	if _, err := orch.Send(ctx, SendRequest{
		RunID:      run.ID,
		FromHandle: "dispatch:wrk-ev",
		ToHandle:   mailbox,
		Subject:    "Ping",
		Body:       "Ready",
		Type:       "status",
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	select {
	case cerr := <-errCh:
		t.Fatalf("Check --wait without keepalive failed: %v", cerr)
	case res := <-resCh:
		if len(res.Messages) != 1 || res.Messages[0].Subject != "Ping" {
			t.Fatalf("unexpected wait result: %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event-driven mailbox wake")
	}
}

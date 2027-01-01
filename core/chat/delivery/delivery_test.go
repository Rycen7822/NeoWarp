package delivery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
)

func openDeliveryTestDB(t *testing.T) (*sql.DB, *Manager, *time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "delivery.db"))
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
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	st, err := journal.NewStore(journal.StoreOptions{Writer: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("journal.NewStore: %v", err)
	}
	if err := st.CreateSession(context.Background(), journal.Session{
		ID:                "s-1",
		WorkspaceDir:      `D:\dev\NeoWarp`,
		ProviderKind:      "codex",
		ProviderSessionID: "codex-orig-1",
	}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	mgr, err := NewManager(ManagerOptions{DB: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return db, mgr, &now
}

func TestPermissionBreadthAndNonWideningGuard(t *testing.T) {
	ordered := []PermissionMode{
		PermissionAsk, PermissionAcceptEdits, PermissionAuto, PermissionFullAccess, PermissionOwn,
	}
	for i := 1; i < len(ordered); i++ {
		if ordered[i-1].Breadth() >= ordered[i].Breadth() {
			t.Fatalf("expected %s < %s", ordered[i-1], ordered[i])
		}
	}
	if _, err := ValidateTargetSwitchPermission(PermissionAsk, PermissionFullAccess, false, true); !errors.Is(err, ErrPermissionWidening) {
		t.Fatalf("expected ErrPermissionWidening, got %v", err)
	}
	if _, err := ValidateTargetSwitchPermission(PermissionAsk, PermissionAsk, true, false); !errors.Is(err, ErrTargetLacksApprovals) {
		t.Fatalf("expected ErrTargetLacksApprovals, got %v", err)
	}
	eff, err := ValidateTargetSwitchPermission(PermissionAuto, PermissionAsk, true, true)
	if err != nil || eff != PermissionAsk {
		t.Fatalf("tightening switch = (%q, %v), want ask", eff, err)
	}
}

func TestAdmitSendSteerEditLeaseAndSendAll(t *testing.T) {
	ctx := context.Background()
	db, mgr, now := openDeliveryTestDB(t)

	res1, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID:   "s-1",
		Epoch:       "ep-1",
		MessageID:   "m-1",
		Text:        "hello",
		PayloadJSON: `{"text":"hello"}`,
	})
	if err != nil || res1.Outcome != AdmissionImmediate || res1.SubmissionState != "pending" {
		t.Fatalf("AdmitSend(idle) = (%+v, %v)", res1, err)
	}

	if _, err := db.Exec(`UPDATE chat_state SET active_turn_item_id = 'turn-1' WHERE session_id = 's-1'`); err != nil {
		t.Fatalf("set active turn: %v", err)
	}
	if _, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID:           "s-1",
		Epoch:               "ep-1",
		MessageID:           "m-slash",
		Text:                "/compact",
		PayloadJSON:         `{"text":"/compact"}`,
		Mode:                ModeSteer,
		ChildReady:          true,
		SteerIntoTurnItemID: "turn-1",
	}); !errors.Is(err, ErrSteerRejected) {
		t.Fatalf("expected slash steer rejected, got %v", err)
	}

	steerRes, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID:           "s-1",
		Epoch:               "ep-1",
		MessageID:           "m-steer",
		Text:                "also check tests",
		PayloadJSON:         `{"text":"also check tests"}`,
		Mode:                ModeSteer,
		ChildReady:          true,
		CurrentAgent:        "codex",
		SteerIntoTurnItemID: "turn-1",
	})
	if err != nil || steerRes.Outcome != AdmissionImmediate || steerRes.SteerTurnItemID != "turn-1" {
		t.Fatalf("AdmitSend(steer) = (%+v, %v)", steerRes, err)
	}
	if err := mgr.MarkNotAnsweredBeforeStop(ctx, "s-1", "ep-1", "m-steer"); err != nil {
		t.Fatalf("MarkNotAnsweredBeforeStop: %v", err)
	}
	var reason string
	err = db.QueryRow(
		`SELECT not_answered_reason FROM chat_submissions WHERE message_id = 'm-steer'`,
	).Scan(&reason)
	if err != nil || reason != NotAnsweredBeforeStopReason {
		t.Fatalf("not_answered_reason = (%q, %v)", reason, err)
	}

	for _, c := range []struct {
		id, agent, opts, body string
	}{
		{"q-1", "codex", `{"m":"o3"}`, `{"text":"one"}`},
		{"q-2", "codex", `{"m":"o3"}`, `{"text":"two"}`},
		{"q-3", "pi", `{"m":"sonnet"}`, `{"text":"three"}`},
	} {
		qRes, err := mgr.AdmitSend(ctx, SendRequest{
			SessionID:              "s-1",
			Epoch:                  "ep-1",
			MessageID:              c.id,
			Text:                   c.id,
			PayloadJSON:            c.body,
			TargetAgent:            c.agent,
			CurrentAgent:           "codex",
			TargetSupportsApproval: true,
			OptionsJSON:            c.opts,
			ForceQueue:             true,
		})
		if err != nil || qRes.Outcome != AdmissionQueued {
			t.Fatalf("AdmitSend(%s) = (%+v, %v)", c.id, qRes, err)
		}
	}

	card1 := QueueCard{MessageID: "q-1", TargetAgent: "codex", OptionsJSON: `{"m":"o3"}`, PayloadJSON: `{"text":"one"}`}
	key := EditLeaseKey{OwnerID: "win-1", CallerKey: "ui", EditID: "e-1"}
	if _, err := mgr.AcquireEditLease(ctx, "s-1", "ep-1", key, "q-1", "wrong-fp"); !errors.Is(err, ErrEditLeaseChanged) {
		t.Fatalf("expected ErrEditLeaseChanged, got %v", err)
	}
	if _, err := mgr.AcquireEditLease(ctx, "s-1", "ep-1", key, "q-1", card1.Fingerprint()); err != nil {
		t.Fatalf("AcquireEditLease: %v", err)
	}
	if _, err := mgr.PickNextQueued(ctx, "s-1", "ep-1"); !errors.Is(err, ErrQueueEditLeaseActive) {
		t.Fatalf("expected edit lease barrier on PickNextQueued, got %v", err)
	}
	rev, err := mgr.QueueRevision(ctx, "s-1", "ep-1")
	if err != nil {
		t.Fatalf("QueueRevision: %v", err)
	}
	if _, err := mgr.SendAll(ctx, SendAllRequest{
		SessionID: "s-1", Epoch: "ep-1", ClientOpID: "op-all", ExpectedRevision: rev,
	}); !errors.Is(err, ErrQueueEditLeaseActive) {
		t.Fatalf("expected edit lease barrier on SendAll, got %v", err)
	}

	*now = now.Add(DefaultEditLeaseTTL + time.Second)
	revAfterExpiry, err := mgr.QueueRevision(ctx, "s-1", "ep-1")
	if err != nil {
		t.Fatalf("QueueRevision after expiry: %v", err)
	}
	if _, err := mgr.SendAll(ctx, SendAllRequest{
		SessionID: "s-1", Epoch: "ep-1", ClientOpID: "op-stale", ExpectedRevision: "stale-hash",
	}); !errors.Is(err, ErrQueueRevisionMismatch) {
		t.Fatalf("expected ErrQueueRevisionMismatch, got %v", err)
	}

	liveRes, err := mgr.SendAll(ctx, SendAllRequest{
		SessionID:        "s-1",
		Epoch:            "ep-1",
		ClientOpID:       "op-steer-batch",
		ExpectedRevision: revAfterExpiry,
		MessageIDs:       []string{"q-1", "q-2"},
		LiveTurnItemID:   "turn-1",
		CurrentAgent:     "codex",
		ChildReady:       true,
	})
	if err != nil || len(liveRes.DispatchedIDs) != 2 || liveRes.SteeredTurnItemID != "turn-1" {
		t.Fatalf("mid-turn live steer SendAll = (%+v, %v)", liveRes, err)
	}

	if _, err := db.Exec(`UPDATE chat_state SET active_turn_item_id = '' WHERE session_id = 's-1'`); err != nil {
		t.Fatalf("clear active turn: %v", err)
	}
	if _, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID: "s-1", Epoch: "ep-1", MessageID: "q-4", Text: "four",
		PayloadJSON: `{"text":"four"}`, TargetAgent: "codex", CurrentAgent: "codex",
		TargetSupportsApproval: true, OptionsJSON: `{"m":"o3"}`, ForceQueue: true,
	}); err != nil {
		t.Fatalf("queue q-4: %v", err)
	}
	revIdle, err := mgr.QueueRevision(ctx, "s-1", "ep-1")
	if err != nil {
		t.Fatalf("QueueRevision idle: %v", err)
	}
	if _, err := mgr.SendAll(ctx, SendAllRequest{
		SessionID: "s-1", Epoch: "ep-1", ClientOpID: "op-blocked-inflight", ExpectedRevision: revIdle,
	}); !errors.Is(err, ErrSendAllUnavailable) {
		t.Fatalf("expected idle SendAll rejected while pending submissions in flight, got %v", err)
	}
	if _, err := db.Exec(`UPDATE chat_submissions SET dispatch_state = 'accepted' WHERE session_id = 's-1'`); err != nil {
		t.Fatalf("accept in-flight submissions: %v", err)
	}
	idleRes, err := mgr.SendAll(ctx, SendAllRequest{
		SessionID:        "s-1",
		Epoch:            "ep-1",
		ClientOpID:       "op-idle-split",
		ExpectedRevision: revIdle,
	})
	if err != nil || len(idleRes.DispatchedIDs) != 1 || idleRes.DispatchedIDs[0] != "q-3" ||
		len(idleRes.SplitCardIDs) != 1 || idleRes.SplitCardIDs[0] != "op-idle-split:split:1" {
		t.Fatalf("idle multi-agent SendAll = (%+v, %v)", idleRes, err)
	}
	if _, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID: "s-1", Epoch: "ep-1", MessageID: "q-5", Text: "five",
		PayloadJSON: `{"text":"five"}`, TargetAgent: "codex", CurrentAgent: "codex",
		TargetSupportsApproval: true, OptionsJSON: `{"m":"o3"}`, ForceQueue: true,
	}); err != nil {
		t.Fatalf("queue q-5: %v", err)
	}
	if picked, err := mgr.PickNextQueued(ctx, "s-1", "ep-1"); err != nil || picked != nil {
		t.Fatalf("held head split card must block PickNextQueued from skipping to q-5, got (%+v, %v)", picked, err)
	}
}

func TestPauseUsageLimitSwitchHarnessRestoreAndCrashRecovery(t *testing.T) {
	ctx := context.Background()
	db, mgr, now := openDeliveryTestDB(t)

	if err := mgr.SetPause(ctx, "s-1", PauseEntry{Reason: PauseFailed, Sequence: 5, UsageLimit: true}); err != nil {
		t.Fatalf("SetPause: %v", err)
	}
	resumed, err := mgr.AutoResumeUsageLimitOnAgentSwitch(ctx, "s-1", "codex", "pi", 6)
	if err != nil || !resumed {
		t.Fatalf("expected usage-limit auto-resume on switch, got (%v, %v)", resumed, err)
	}

	restored, err := mgr.SwitchHarness(ctx, "s-1", "pi")
	if err != nil || restored {
		t.Fatalf("SwitchHarness A->B = (%v, %v)", restored, err)
	}
	restored, err = mgr.SwitchHarness(ctx, "s-1", "codex")
	if err != nil || !restored {
		t.Fatalf("SwitchHarness B->A before send should restore handle, got (%v, %v)", restored, err)
	}
	var providerID string
	err = db.QueryRow(`SELECT provider_session_id FROM chat_sessions WHERE id = 's-1'`).Scan(&providerID)
	if err != nil || providerID != "codex-orig-1" {
		t.Fatalf("restored provider_session_id = (%q, %v), want codex-orig-1", providerID, err)
	}

	if _, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID: "s-1", Epoch: "ep-1", MessageID: "m-clear-1", Text: "c1",
		PayloadJSON: `{"text":"c1"}`, ForceQueue: true,
	}); err != nil {
		t.Fatalf("queue m-clear-1: %v", err)
	}
	if err := mgr.SetClearedPause(ctx, "s-1", "ep-1", 7, []string{"m-clear-1"}); err != nil {
		t.Fatalf("SetClearedPause: %v", err)
	}
	if picked, err := mgr.PickNextQueued(ctx, "s-1", "ep-1"); err != nil || picked != nil {
		t.Fatalf("expected cleared member held, got (%+v, %v)", picked, err)
	}
	if err := mgr.ResumeQueue(ctx, "s-1", "ep-1", 8); err != nil {
		t.Fatalf("ResumeQueue: %v", err)
	}

	if _, err := mgr.SubmitThreadGoal(ctx, "s-1", "ep-1", "goal-1", "Ship S1.2"); err != nil {
		t.Fatalf("SubmitThreadGoal: %v", err)
	}
	if g, err := mgr.ReconcileThreadGoal(ctx, "s-1", "ep-1", "goal-1", "rejected", `{"code":"denied"}`); err != nil || g != nil {
		t.Fatalf("expected goal withdrawn on reject, got (%+v, %v)", g, err)
	}
	if _, err := mgr.SubmitThreadGoal(ctx, "s-1", "ep-1", "goal-2", "Ship S1.2 retry"); err != nil {
		t.Fatalf("SubmitThreadGoal(2): %v", err)
	}
	if g, err := mgr.ReconcileThreadGoal(ctx, "s-1", "ep-1", "goal-2", "unknown", ""); err != nil || g == nil || g.Status != "pending_reconcile" {
		t.Fatalf("expected goal retained on unknown, got (%+v, %v)", g, err)
	}

	if _, err := db.Exec(`
		INSERT INTO chat_submissions (session_id, epoch, message_id, attempt_seq, current, dispatch_state, payload_json, created_at, updated_at)
		VALUES ('s-1', 'ep-1', 'sub-direct', 1, 1, 'pending', '{"text":"sent"}', ?, ?)`,
		journal.FormatTime(*now), journal.FormatTime(*now),
	); err != nil {
		t.Fatalf("seed direct pending submission: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO chat_submissions (
			session_id, epoch, message_id, attempt_seq, current, dispatch_state,
			queued_message_id, payload_json, created_at, updated_at
		) VALUES ('s-1', 'ep-1', 'sub-queued', 1, 1, 'pending', 'q-unhanded', '{"text":"queued"}', ?, ?)`,
		journal.FormatTime(*now), journal.FormatTime(*now),
	); err != nil {
		t.Fatalf("seed queued pending submission: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO chat_items (session_id, epoch, item_id, ordinal, revision, sequence, kind, lifecycle_state, payload_json, created_at, updated_at)
		VALUES ('s-1', 'ep-1', 'turn-run', 1, 1, 9, 'turn', 'running', '{}', ?, ?)`,
		journal.FormatTime(*now), journal.FormatTime(*now),
	); err != nil {
		t.Fatalf("seed running turn: %v", err)
	}

	rep, err := mgr.RecoverOnRestart(ctx, "s-1", "ep-1", 4, nil, nil)
	if err != nil {
		t.Fatalf("RecoverOnRestart(no proof): %v", err)
	}
	if len(rep.UnknownSubmissionIDs) != 1 || rep.UnknownSubmissionIDs[0] != "sub-direct" ||
		len(rep.ReturnedQueueIDs) != 1 || rep.ReturnedQueueIDs[0] != "q-unhanded" ||
		len(rep.UnverifiableTurnIDs) != 1 || rep.UnverifiableTurnIDs[0] != "turn-run" {
		t.Fatalf("unexpected recovery report: %+v", rep)
	}

	if _, err := db.Exec(`UPDATE chat_items SET lifecycle_state = 'running' WHERE item_id = 'turn-run'`); err != nil {
		t.Fatalf("reset running turn: %v", err)
	}
	proof := &DeathEvidence{Kind: DeathExitObserved, OwnerFence: 4, HasOwnerFence: true, ObservedAt: now.Add(time.Second)}
	rep2, err := mgr.RecoverOnRestart(ctx, "s-1", "ep-1", 4, proof, nil)
	if err != nil || len(rep2.InterruptedTurnIDs) != 1 || rep2.InterruptedTurnIDs[0] != "turn-run" {
		t.Fatalf("expected interrupted turn with matching owner fence proof, got (%+v, %v)", rep2, err)
	}

	if _, err := db.Exec(`DELETE FROM chat_queue_cards WHERE session_id = 's-1'`); err != nil {
		t.Fatalf("clear cards: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM chat_submissions WHERE session_id = 's-1'`); err != nil {
		t.Fatalf("clear submissions: %v", err)
	}
	if err := mgr.ResumeQueue(ctx, "s-1", "ep-1", 10); err != nil {
		t.Fatalf("ResumeQueue: %v", err)
	}
	for _, id := range []string{"mq-1", "mq-2"} {
		if _, err := mgr.AdmitSend(ctx, SendRequest{
			SessionID: "s-1", Epoch: "ep-1", MessageID: id, Text: id,
			PayloadJSON: `{"text":"` + id + `"}`, ForceQueue: true,
		}); err != nil {
			t.Fatalf("queue %s: %v", id, err)
		}
	}
	revMerge, err := mgr.QueueRevision(ctx, "s-1", "ep-1")
	if err != nil {
		t.Fatalf("QueueRevision merge: %v", err)
	}
	if _, err := mgr.SendAll(ctx, SendAllRequest{
		SessionID: "s-1", Epoch: "ep-1", ClientOpID: "op-merged", ExpectedRevision: revMerge,
	}); err != nil {
		t.Fatalf("SendAll merge: %v", err)
	}
	repMerge, err := mgr.RecoverOnRestart(ctx, "s-1", "ep-1", 5, nil, nil)
	if err != nil || len(repMerge.ReturnedQueueIDs) != 2 ||
		repMerge.ReturnedQueueIDs[0] != "mq-1" || repMerge.ReturnedQueueIDs[1] != "mq-2" {
		t.Fatalf("expected both merged cards restored on crash recovery, got (%+v, %v)", repMerge, err)
	}
	var waitingCount int
	err = db.QueryRow(
		`SELECT COUNT(*) FROM chat_queue_cards WHERE session_id = 's-1' AND state = 'waiting'`,
	).Scan(&waitingCount)
	if err != nil || waitingCount != 2 {
		t.Fatalf("restored waiting cards = (%d, %v), want 2", waitingCount, err)
	}
}

func TestAdmitSendPermissionsPersistenceAndQueueSwitchValidation(t *testing.T) {
	ctx := context.Background()
	db, mgr, _ := openDeliveryTestDB(t)

	if _, err := db.Exec(`UPDATE chat_state SET permission_mode = 'auto' WHERE session_id = 's-1'`); err != nil {
		t.Fatalf("set auto mode: %v", err)
	}

	if _, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID:              "s-1",
		Epoch:                  "ep-1",
		MessageID:              "m-no-cur",
		Text:                   "switch",
		PayloadJSON:            `{"text":"switch"}`,
		TargetAgent:            "pi",
		RequestedPermission:    PermissionFullAccess,
		TargetSupportsApproval: true,
	}); !errors.Is(err, ErrPermissionWidening) {
		t.Fatalf("expected ErrPermissionWidening when CurrentAgent omitted, got %v", err)
	}

	tight, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID:           "s-1",
		Epoch:               "ep-1",
		MessageID:           "m-tight",
		Text:                "tighten",
		PayloadJSON:         `{"text":"tighten"}`,
		RequestedPermission: PermissionAsk,
	})
	if err != nil || tight.EffectiveMode != PermissionAsk {
		t.Fatalf("tightening AdmitSend = (%+v, %v)", tight, err)
	}
	var persistedPerm string
	if err := db.QueryRow(`SELECT permission_mode FROM chat_state WHERE session_id = 's-1'`).Scan(&persistedPerm); err != nil {
		t.Fatalf("query permission_mode: %v", err)
	}
	if persistedPerm != string(PermissionAsk) {
		t.Fatalf("persisted permission_mode = %q, want ask", persistedPerm)
	}
	if _, err := db.Exec(`UPDATE chat_submissions SET dispatch_state = 'accepted' WHERE session_id = 's-1'`); err != nil {
		t.Fatalf("accept m-tight: %v", err)
	}

	subsequent, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID:           "s-1",
		Epoch:               "ep-1",
		MessageID:           "m-subseq",
		Text:                "try widen",
		PayloadJSON:         `{"text":"try widen"}`,
		RequestedPermission: PermissionFullAccess,
	})
	if err != nil || subsequent.EffectiveMode != PermissionAsk {
		t.Fatalf("subsequent send must clamp to persisted ask, got (%+v, %v)", subsequent, err)
	}
	if _, err := db.Exec(`UPDATE chat_submissions SET dispatch_state = 'accepted' WHERE session_id = 's-1'`); err != nil {
		t.Fatalf("accept m-subseq: %v", err)
	}

	if _, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID:   "s-1",
		Epoch:       "ep-1",
		MessageID:   "q-edit-1",
		Text:        "queued",
		PayloadJSON: `{"text":"queued"}`,
		ForceQueue:  true,
	}); err != nil {
		t.Fatalf("queue q-edit-1: %v", err)
	}

	targetPi := "pi"
	if _, err := mgr.EditQueuedCard(ctx, EditQueuedCardRequest{
		SessionID:              "s-1",
		Epoch:                  "ep-1",
		MessageID:              "q-edit-1",
		TargetAgent:            &targetPi,
		TargetSupportsApproval: false,
	}); !errors.Is(err, ErrTargetLacksApprovals) {
		t.Fatalf("EditQueuedCard without approval support = %v, want ErrTargetLacksApprovals", err)
	}

	widenOpts := `{"permission_mode":"full-access"}`
	if _, err := mgr.EditQueuedCard(ctx, EditQueuedCardRequest{
		SessionID:              "s-1",
		Epoch:                  "ep-1",
		MessageID:              "q-edit-1",
		TargetAgent:            &targetPi,
		OptionsJSON:            &widenOpts,
		TargetSupportsApproval: true,
	}); !errors.Is(err, ErrPermissionWidening) {
		t.Fatalf("EditQueuedCard widening options = %v, want ErrPermissionWidening", err)
	}

	okOpts := `{"permission_mode":"ask"}`
	edited, err := mgr.EditQueuedCard(ctx, EditQueuedCardRequest{
		SessionID:              "s-1",
		Epoch:                  "ep-1",
		MessageID:              "q-edit-1",
		TargetAgent:            &targetPi,
		OptionsJSON:            &okOpts,
		TargetSupportsApproval: true,
	})
	if err != nil || edited.Card.TargetAgent != "pi" || edited.QueueRevision == "" {
		t.Fatalf("EditQueuedCard valid switch = (%+v, %v)", edited, err)
	}

	if _, err := mgr.PickNextQueuedWithApproval(ctx, "s-1", "ep-1", func(string) bool {
		return false
	}); !errors.Is(err, ErrTargetLacksApprovals) {
		t.Fatalf("PickNextQueuedWithApproval = %v, want ErrTargetLacksApprovals", err)
	}

	if _, err := mgr.SendAll(ctx, SendAllRequest{
		SessionID:           "s-1",
		Epoch:               "ep-1",
		ClientOpID:          "op-check-all",
		ExpectedRevision:    edited.QueueRevision,
		TargetApprovalCheck: func(string) bool { return false },
	}); !errors.Is(err, ErrTargetLacksApprovals) {
		t.Fatalf("SendAll with failing TargetApprovalCheck = %v, want ErrTargetLacksApprovals", err)
	}

	if _, err := mgr.SwitchHarness(ctx, "s-1", "pi"); err != nil {
		t.Fatalf("SwitchHarness: %v", err)
	}
	var rawHandoff string
	if err := db.QueryRow(`SELECT provider_handoff_json FROM chat_sessions WHERE id = 's-1'`).Scan(&rawHandoff); err != nil {
		t.Fatalf("read handoff json: %v", err)
	}
	var hs HandoffState
	if err := json.Unmarshal([]byte(rawHandoff), &hs); err != nil {
		t.Fatalf("unmarshal unified handoff json: %v", err)
	}
	if hs.FromProvider != "codex" || hs.ToProvider != "pi" || hs.PreviousSessionID != "codex-orig-1" || !hs.ContextRequired {
		t.Fatalf("unexpected unified HandoffState: %+v raw=%s", hs, rawHandoff)
	}
	if err := mgr.MarkHandoffCommitted(ctx, "s-1"); err != nil {
		t.Fatalf("MarkHandoffCommitted: %v", err)
	}
	restoredAfterCommit, err := mgr.SwitchHarness(ctx, "s-1", "codex")
	if err != nil || restoredAfterCommit {
		t.Fatalf("switch back after commit must not restore old handle: restored=%v err=%v", restoredAfterCommit, err)
	}
}

func TestRecoveryUnknownBarrierPhantomTurnSplitRollbackAndLeaseSwitch(t *testing.T) {
	ctx := context.Background()
	db, mgr, _ := openDeliveryTestDB(t)

	if _, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID: "s-1", Epoch: "ep-1", MessageID: "m-1", Text: "one", PayloadJSON: `{"text":"one"}`,
	}); err != nil {
		t.Fatalf("AdmitSend m-1: %v", err)
	}
	if _, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID: "s-1", Epoch: "ep-1", MessageID: "m-2", Text: "two", PayloadJSON: `{"text":"two"}`,
	}); err != nil {
		t.Fatalf("AdmitSend m-2: %v", err)
	}
	if _, err := db.Exec(`UPDATE chat_state SET active_turn_item_id = 'turn-phantom' WHERE session_id = 's-1'`); err != nil {
		t.Fatal(err)
	}

	rep, err := mgr.RecoverOnRestart(ctx, "s-1", "ep-1", 1, nil, nil)
	if err != nil || len(rep.UnknownSubmissionIDs) != 1 || rep.UnknownSubmissionIDs[0] != "m-1" {
		t.Fatalf("RecoverOnRestart unknown = (%+v, %v)", rep, err)
	}
	var activeTurn, pauseRaw string
	if err := db.QueryRow(`SELECT active_turn_item_id, queue_pause_json FROM chat_state WHERE session_id = 's-1'`).
		Scan(&activeTurn, &pauseRaw); err != nil {
		t.Fatal(err)
	}
	if activeTurn != "" {
		t.Fatalf("phantom active_turn_item_id not cleared: %q", activeTurn)
	}
	if !parsePauseState(pauseRaw).HasReason(PauseRestarted) {
		t.Fatalf("expected PauseRestarted when unknown submission exists, got %q", pauseRaw)
	}

	if err := mgr.ResumeQueue(ctx, "s-1", "ep-1", 1); err != nil {
		t.Fatal(err)
	}
	if picked, err := mgr.PickNextQueued(ctx, "s-1", "ep-1"); err != nil || picked != nil {
		t.Fatalf("PickNextQueued bypassed unknown submission: (%+v, %v)", picked, err)
	}
	admitBlocked, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID: "s-1", Epoch: "ep-1", MessageID: "m-3", Text: "three", PayloadJSON: `{"text":"three"}`,
	})
	if err != nil || admitBlocked.Outcome != AdmissionQueued {
		t.Fatalf("AdmitSend during unknown submission = (%+v, %v), want queued", admitBlocked, err)
	}
	rev, err := mgr.QueueRevision(ctx, "s-1", "ep-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.SendAll(ctx, SendAllRequest{
		SessionID: "s-1", Epoch: "ep-1", ClientOpID: "sa-blocked", ExpectedRevision: rev,
	}); !errors.Is(err, ErrSendAllUnavailable) {
		t.Fatalf("SendAll during unknown submission err = %v, want ErrSendAllUnavailable", err)
	}

	if _, err := db.Exec(`UPDATE chat_submissions SET dispatch_state = 'accepted' WHERE session_id = 's-1'`); err != nil {
		t.Fatal(err)
	}
	key := EditLeaseKey{OwnerID: "o1", CallerKey: "ui", EditID: "e1"}
	c2 := QueueCard{MessageID: "m-2", OptionsJSON: "{}", PayloadJSON: `{"text":"two"}`}
	c3 := QueueCard{MessageID: "m-3", OptionsJSON: "{}", PayloadJSON: `{"text":"three"}`}
	if _, err := mgr.AcquireEditLease(ctx, "s-1", "ep-1", key, "m-2", c2.Fingerprint()); err != nil {
		t.Fatalf("AcquireEditLease(m-2): %v", err)
	}
	if _, err := mgr.AcquireEditLease(ctx, "s-1", "ep-1", key, "m-3", c3.Fingerprint()); err != nil {
		t.Fatalf("AcquireEditLease(m-3): %v", err)
	}
	var m2State, m3State string
	if err := db.QueryRow(`SELECT state FROM chat_queue_cards WHERE message_id = 'm-2'`).Scan(&m2State); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT state FROM chat_queue_cards WHERE message_id = 'm-3'`).Scan(&m3State); err != nil {
		t.Fatal(err)
	}
	if m2State != "waiting" || m3State != "editing" {
		t.Fatalf("lease card switch states: m-2=%q m-3=%q, want waiting/editing", m2State, m3State)
	}
	if err := mgr.ReleaseEditLease(ctx, "s-1", "ep-1", key, "m-3"); err != nil {
		t.Fatalf("ReleaseEditLease(m-3): %v", err)
	}

	if _, err := db.Exec(`DELETE FROM chat_queue_cards WHERE session_id = 's-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID: "s-1", Epoch: "ep-1", MessageID: "sp-1", Text: "a", PayloadJSON: `{"text":"a"}`,
		TargetAgent: "codex", TargetSupportsApproval: true, ForceQueue: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID: "s-1", Epoch: "ep-1", MessageID: "sp-2", Text: "b", PayloadJSON: `{"text":"b"}`,
		TargetAgent: "antigravity", TargetSupportsApproval: true, ForceQueue: true,
	}); err != nil {
		t.Fatal(err)
	}
	revSplit, err := mgr.QueueRevision(ctx, "s-1", "ep-1")
	if err != nil {
		t.Fatal(err)
	}
	splitRes, err := mgr.SendAll(ctx, SendAllRequest{
		SessionID: "s-1", Epoch: "ep-1", ClientOpID: "sa-split", ExpectedRevision: revSplit,
	})
	if err != nil || len(splitRes.SplitCardIDs) != 1 {
		t.Fatalf("SendAll multi-agent split = (%+v, %v)", splitRes, err)
	}
	if _, err := mgr.RecoverOnRestart(ctx, "s-1", "ep-1", 2, nil, nil); err != nil {
		t.Fatalf("RecoverOnRestart after split: %v", err)
	}
	var heldCount, synthCount, waitingCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_queue_cards WHERE session_id = 's-1' AND COALESCE(hold_reason, '') != ''`).
		Scan(&heldCount); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_queue_cards WHERE session_id = 's-1' AND message_id LIKE 'sa-split:split:%'`).
		Scan(&synthCount); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_queue_cards WHERE session_id = 's-1' AND state = 'waiting'`).
		Scan(&waitingCount); err != nil {
		t.Fatal(err)
	}
	if heldCount != 0 || synthCount != 0 || waitingCount != 2 {
		t.Fatalf("split crash rollback state: held=%d synth=%d waiting=%d, want 0/0/2", heldCount, synthCount, waitingCount)
	}
}

func TestListReorderRemoveQueueAndLeaseExpiry(t *testing.T) {
	ctx := context.Background()
	_, mgr, now := openDeliveryTestDB(t)

	empty, err := mgr.ListQueueCards(ctx, "s-1", "ep-1")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty ListQueueCards = (%#v, %v), want non-nil empty slice", empty, err)
	}

	for _, id := range []string{"q-1", "q-2"} {
		if _, err := mgr.AdmitSend(ctx, SendRequest{
			SessionID: "s-1", Epoch: "ep-1", MessageID: id,
			Text: id, PayloadJSON: `{"text":"` + id + `"}`, ForceQueue: true,
		}); err != nil {
			t.Fatalf("AdmitSend(%s): %v", id, err)
		}
	}

	cards, err := mgr.ListQueueCards(ctx, "s-1", "ep-1")
	if err != nil || len(cards) != 2 || cards[0].MessageID != "q-1" || cards[1].MessageID != "q-2" {
		t.Fatalf("ListQueueCards = (%+v, %v)", cards, err)
	}

	leaseKey := EditLeaseKey{OwnerID: "o1", CallerKey: "ui", EditID: "ed-1"}
	if _, err := mgr.AcquireEditLease(ctx, "s-1", "ep-1", leaseKey, "q-1", cards[0].Fingerprint()); err != nil {
		t.Fatalf("AcquireEditLease: %v", err)
	}
	if _, err := mgr.ReorderQueue(ctx, "s-1", "ep-1", []string{"q-2", "q-1"}); !errors.Is(err, ErrQueueEditLeaseActive) {
		t.Fatalf("ReorderQueue under active lease = %v, want ErrQueueEditLeaseActive", err)
	}
	if _, err := mgr.RemoveQueuedCard(ctx, "s-1", "ep-1", "q-1"); !errors.Is(err, ErrQueueEditLeaseActive) {
		t.Fatalf("RemoveQueuedCard under active lease = %v, want ErrQueueEditLeaseActive", err)
	}

	*now = now.Add(DefaultEditLeaseTTL + time.Second)
	rev, err := mgr.ReorderQueue(ctx, "s-1", "ep-1", []string{"q-2", "q-1"})
	if err != nil || rev == "" {
		t.Fatalf("ReorderQueue after lease expiry = (%q, %v)", rev, err)
	}
	reordered, err := mgr.ListQueueCards(ctx, "s-1", "ep-1")
	if err != nil || len(reordered) != 2 || reordered[0].MessageID != "q-2" || reordered[1].State != "waiting" {
		t.Fatalf("after expired-lease reorder: (%+v, %v)", reordered, err)
	}

	rev2, err := mgr.RemoveQueuedCard(ctx, "s-1", "ep-1", "q-2")
	if err != nil || rev2 == "" || rev2 == rev {
		t.Fatalf("RemoveQueuedCard = (%q, %v), prev=%q", rev2, err, rev)
	}
	if _, err := mgr.RemoveQueuedCard(ctx, "s-1", "ep-1", "q-2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RemoveQueuedCard missing = %v, want ErrNotFound", err)
	}
}

func TestSteerQueuedCardAtomicAndClaimNextQueued(t *testing.T) {
	ctx := context.Background()
	db, mgr, _ := openDeliveryTestDB(t)

	for _, c := range []struct {
		id, text string
	}{
		{"sq-1", "follow up"},
		{"sq-slash", "/compact"},
	} {
		if _, err := mgr.AdmitSend(ctx, SendRequest{
			SessionID:   "s-1",
			Epoch:       "ep-1",
			MessageID:   c.id,
			Text:        c.text,
			PayloadJSON: `{"text":"` + c.text + `"}`,
			ForceQueue:  true,
		}); err != nil {
			t.Fatalf("queue %s: %v", c.id, err)
		}
	}

	if _, err := mgr.SteerQueuedCard(ctx, SteerQueuedCardRequest{
		SessionID:  "s-1",
		Epoch:      "ep-1",
		MessageID:  "sq-1",
		ChildReady: false,
	}); !errors.Is(err, ErrSteerRejected) {
		t.Fatalf("expected ErrSteerRejected when idle/not ready, got %v", err)
	}
	cards, err := mgr.ListQueueCards(ctx, "s-1", "ep-1")
	if err != nil || len(cards) != 2 || cards[0].MessageID != "sq-1" {
		t.Fatalf("rejected steer must preserve queued card, got (%+v, %v)", cards, err)
	}

	if _, err := db.Exec(`UPDATE chat_state SET active_turn_item_id = 'turn-live' WHERE session_id = 's-1'`); err != nil {
		t.Fatalf("set active turn: %v", err)
	}
	if _, err := mgr.SteerQueuedCard(ctx, SteerQueuedCardRequest{
		SessionID:           "s-1",
		Epoch:               "ep-1",
		MessageID:           "sq-slash",
		SteerIntoTurnItemID: "turn-live",
		ChildReady:          true,
	}); !errors.Is(err, ErrSteerRejected) {
		t.Fatalf("expected ErrSteerRejected for slash card, got %v", err)
	}

	steered, err := mgr.SteerQueuedCard(ctx, SteerQueuedCardRequest{
		SessionID:           "s-1",
		Epoch:               "ep-1",
		MessageID:           "sq-1",
		SteerIntoTurnItemID: "turn-live",
		ChildReady:          true,
	})
	if err != nil || steered.Card.MessageID != "sq-1" || steered.SteerTurnItemID != "turn-live" {
		t.Fatalf("SteerQueuedCard = (%+v, %v)", steered, err)
	}
	cards, err = mgr.ListQueueCards(ctx, "s-1", "ep-1")
	if err != nil || len(cards) != 1 || cards[0].MessageID != "sq-slash" {
		t.Fatalf("cards after successful steer = (%+v, %v)", cards, err)
	}

	if claimed, _, err := mgr.ClaimNextQueuedWithApproval(ctx, "s-1", "ep-1", nil); err != nil || claimed != nil {
		t.Fatalf("ClaimNextQueued during active turn/inFlight = (%+v, %v), want nil", claimed, err)
	}
	if _, err := db.Exec(`UPDATE chat_state SET active_turn_item_id = '' WHERE session_id = 's-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE chat_submissions SET dispatch_state = 'accepted' WHERE session_id = 's-1'`); err != nil {
		t.Fatal(err)
	}
	claimed, _, err := mgr.ClaimNextQueuedWithApproval(ctx, "s-1", "ep-1", nil)
	if err != nil || claimed == nil || claimed.MessageID != "sq-slash" || claimed.State != "dispatched" {
		t.Fatalf("ClaimNextQueued idle = (%+v, %v)", claimed, err)
	}
	if second, _, err := mgr.ClaimNextQueuedWithApproval(ctx, "s-1", "ep-1", nil); err != nil || second != nil {
		t.Fatalf("second ClaimNextQueued must be blocked by in-flight submission: (%+v, %v)", second, err)
	}
}

func TestRecoverOnRestartCancelsPendingPrompts(t *testing.T) {
	ctx := context.Background()
	db, mgr, _ := openDeliveryTestDB(t)

	if _, err := db.ExecContext(ctx, `
		INSERT INTO chat_items (
			session_id, epoch, item_id, ordinal, revision, sequence,
			kind, role, lifecycle_state, payload_json, created_at, updated_at
		) VALUES ('s-1', 'ep-1', 'prm-orphan', 1, 1, 1, 'approval', 'system', 'pending', '{"text":"approve?"}', '', '')`); err != nil {
		t.Fatalf("seed pending prompt: %v", err)
	}
	evidence := &DeathEvidence{Kind: DeathExitObserved, OwnerFence: 1, HasOwnerFence: true, ObservedAt: time.Now().UTC()}
	if _, err := mgr.RecoverOnRestart(ctx, "s-1", "ep-1", 1, evidence, nil); err != nil {
		t.Fatalf("RecoverOnRestart: %v", err)
	}
	res, err := mgr.AdmitSend(ctx, SendRequest{
		SessionID:   "s-1",
		Epoch:       "ep-1",
		MessageID:   "m-after-restart",
		Text:        "hello",
		PayloadJSON: `{"text":"hello"}`,
	})
	if err != nil {
		t.Fatalf("AdmitSend: %v", err)
	}
	if res.Outcome != AdmissionImmediate {
		t.Fatalf("expected AdmissionImmediate after restart recovery, got %q", res.Outcome)
	}
}

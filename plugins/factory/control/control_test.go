package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

type testFixture struct {
	st        *store.Store
	factoryID string
	projectID string
	agentID   string
}

func newTestFixture(t *testing.T) *testFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.OpenOptions{
		DataDir:        t.TempDir(),
		LitestreamMode: true,
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	f := &testFixture{
		st:        st,
		factoryID: model.NewUUIDv7(),
		projectID: model.NewUUIDv7(),
		agentID:   model.NewUUIDv7(),
	}
	now := model.NowMS()
	if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO factories (id, name, issue_prefix, created_at_ms, updated_at_ms)
			 VALUES (?, 'test-factory', ?, ?, ?)`,
			f.factoryID, "TF-"+f.factoryID[:8], now, now,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO projects (id, factory_id, name, created_at_ms, updated_at_ms)
			 VALUES (?, ?, 'test-project', ?, ?)`,
			f.projectID, f.factoryID, now, now,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO agents (id, factory_id, name, max_concurrent_runs, created_at_ms, updated_at_ms)
			 VALUES (?, ?, 'agent-0', 2, ?, ?)`,
			f.agentID, f.factoryID, now, now,
		)
		return err
	}); err != nil {
		t.Fatalf("seed fixture: %v", err)
	}
	return f
}

func (f *testFixture) seedAgent(t *testing.T, name string, maxConc int, status model.AgentStatus) string {
	t.Helper()
	id := model.NewUUIDv7()
	now := model.NowMS()
	if status == "" {
		status = model.AgentIdle
	}
	if maxConc <= 0 {
		maxConc = 1
	}
	if err := f.st.InWriteTx(context.Background(), func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO agents (id, factory_id, name, status, max_concurrent_runs, created_at_ms, updated_at_ms)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, f.factoryID, name, string(status), maxConc, now, now,
		)
		return err
	}); err != nil {
		t.Fatalf("seed agent: %v", err)
	}
	return id
}

func (f *testFixture) seedIssue(t *testing.T, title string, status model.IssueStatus) string {
	t.Helper()
	id := model.NewUUIDv7()
	now := model.NowMS()
	if status == "" {
		status = model.IssueTodo
	}
	if err := f.st.InWriteTx(context.Background(), func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO issues (id, factory_id, project_id, title, title_norm, status, created_at_ms, updated_at_ms)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, f.factoryID, f.projectID, title, title, string(status), now, now,
		)
		return err
	}); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	return id
}

func (f *testFixture) seedStageRun(
	t *testing.T,
	agentID, issueID string,
	status model.StageRunStatus,
	createdAtMS int64,
) string {
	t.Helper()
	id := model.NewUUIDv7()
	if createdAtMS <= 0 {
		createdAtMS = model.NowMS()
	}
	if err := f.st.InWriteTx(context.Background(), func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (
			     id, factory_id, agent_id, issue_id, project_id, status, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, f.factoryID, agentID, nullStr(issueID), f.projectID, string(status), createdAtMS, createdAtMS,
		)
		return err
	}); err != nil {
		t.Fatalf("seed stage_run: %v", err)
	}
	return id
}

func TestCheckoutCAS100GoroutinesAndIdempotency(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()
	issueID := fx.seedIssue(t, "hot-issue", model.IssueTodo)

	const workers = 100
	agents := make([]string, workers)
	runs := make([]string, workers)
	for i := range workers {
		agents[i] = fx.seedAgent(t, fmt.Sprintf("coder-%d", i), 1, model.AgentIdle)
		runs[i] = fx.seedStageRun(t, agents[i], issueID, model.StageRunRunning, 0)
	}

	var (
		startCh   = make(chan struct{})
		wg        sync.WaitGroup
		wins      atomic.Int64
		conflicts atomic.Int64
		winAgent  atomic.Value
		winRun    atomic.Value
		errCh     = make(chan error, workers)
	)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			res, err := CheckoutIssue(ctx, fx.st, CheckoutRequest{
				FactoryID: fx.factoryID,
				IssueID:   issueID,
				AgentID:   agents[idx],
				RunID:     runs[idx],
			})
			if err == nil {
				if !res.CheckedOut || res.Reentered {
					errCh <- fmt.Errorf("unexpected win result: %+v", res)
					return
				}
				wins.Add(1)
				winAgent.Store(agents[idx])
				winRun.Store(runs[idx])
				return
			}
			var ce *CheckoutConflictError
			if !errors.As(err, &ce) || ce.HTTPStatus() != 409 || ce.HolderAgentID == "" || ce.HolderRunID == "" {
				errCh <- fmt.Errorf("unexpected conflict err: %v", err)
				return
			}
			conflicts.Add(1)
		}(i)
	}
	close(startCh)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	if wins.Load() != 1 || conflicts.Load() != workers-1 {
		t.Fatalf("expected 1 win + %d conflicts, got wins=%d conflicts=%d", workers-1, wins.Load(), conflicts.Load())
	}

	winnerAgent := winAgent.Load().(string)
	winnerRun := winRun.Load().(string)

	reenter, err := CheckoutIssue(ctx, fx.st, CheckoutRequest{
		FactoryID: fx.factoryID,
		IssueID:   issueID,
		AgentID:   winnerAgent,
		RunID:     winnerRun,
	})
	if err != nil {
		t.Fatalf("idempotent re-checkout failed: %v", err)
	}
	if !reenter.CheckedOut || !reenter.Reentered || reenter.ClaimEpoch != 1 {
		t.Fatalf("expected idempotent reenter with claim_epoch=1, got %+v", reenter)
	}

	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(wctx, `UPDATE stage_runs SET status = 'pausing' WHERE id = ?`, winnerRun)
		return err
	}); err != nil {
		t.Fatalf("set winner run pausing: %v", err)
	}

	retryRun := fx.seedStageRun(t, winnerAgent, issueID, model.StageRunRunning, 0)
	_, err = CheckoutIssue(ctx, fx.st, CheckoutRequest{
		FactoryID: fx.factoryID,
		IssueID:   issueID,
		AgentID:   winnerAgent,
		RunID:     retryRun,
	})
	var pauseConflict *CheckoutConflictError
	if !errors.As(err, &pauseConflict) || pauseConflict.HolderRunID != winnerRun {
		t.Fatalf("expected pausing lock to be preserved with 409, got %v", err)
	}

	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(wctx, `UPDATE stage_runs SET status = 'failed' WHERE id = ?`, winnerRun)
		return err
	}); err != nil {
		t.Fatalf("set winner run failed: %v", err)
	}

	adopted, err := CheckoutIssue(ctx, fx.st, CheckoutRequest{
		FactoryID: fx.factoryID,
		IssueID:   issueID,
		AgentID:   winnerAgent,
		RunID:     retryRun,
	})
	if err != nil {
		t.Fatalf("stale lock adoption failed: %v", err)
	}
	if !adopted.CheckedOut || adopted.Reentered || adopted.HolderRunID != retryRun || adopted.ClaimEpoch != 2 {
		t.Fatalf("unexpected adopted result: %+v", adopted)
	}

	_, err = CheckoutIssue(ctx, fx.st, CheckoutRequest{
		FactoryID: fx.factoryID,
		IssueID:   model.NewUUIDv7(),
		AgentID:   winnerAgent,
		RunID:     retryRun,
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing issue, got %v", err)
	}
}

func TestWakeupCoalesceDeferPromoteAndPartialUniqueIndexes(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()
	issueID := fx.seedIssue(t, "wakeup-issue", model.IssueTodo)
	agentPaused := fx.seedAgent(t, "paused-agent", 1, model.AgentPaused)
	agentReady2 := fx.seedAgent(t, "ready-agent-2", 1, model.AgentIdle)

	var signals []store.WorkSignal
	unsub := fx.st.Signals().Subscribe("run.queued", func(sig store.WorkSignal) {
		signals = append(signals, sig)
	})
	defer unsub()

	w1, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID:      fx.factoryID,
		AgentID:        fx.agentID,
		IssueID:        issueID,
		Source:         "assignment",
		Reason:         "issue_assigned",
		ActorType:      "user",
		ActorID:        "u1",
		IdempotencyKey: "task-retry:1",
		PayloadJSON:    `{"step":"init","keep":true}`,
		NowMS:          1000,
	})
	if err != nil || w1.Status != model.WakeupQueued || w1.RunID == "" {
		t.Fatalf("enqueue w1 failed: res=%+v err=%v", w1, err)
	}

	dupRetry, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID:      fx.factoryID,
		AgentID:        fx.agentID,
		IssueID:        issueID,
		Source:         "assignment",
		IdempotencyKey: "task-retry:1",
		NowMS:          1010,
	})
	if err != nil || !dupRetry.Deduplicated || dupRetry.WakeupID != w1.WakeupID {
		t.Fatalf("expected task-retry dedup, got %+v err=%v", dupRetry, err)
	}

	w2, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID:      fx.factoryID,
		AgentID:        fx.agentID,
		IssueID:        issueID,
		Source:         "comment",
		IdempotencyKey: "interaction:1",
		PayloadJSON:    `{"step":"patched","extra":42}`,
		NowMS:          1020,
	})
	if err != nil || !w2.Coalesced || w2.RunID != w1.RunID {
		t.Fatalf("expected coalesce into queued run, got %+v err=%v", w2, err)
	}

	var snapshotJSON string
	var coalescedCount int
	if err := fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		if err := tx.QueryRowContext(
			rctx, `SELECT json(context_snapshot_jsonb) FROM stage_runs WHERE id = ?`, w1.RunID,
		).Scan(&snapshotJSON); err != nil {
			return err
		}
		return tx.QueryRowContext(
			rctx, `SELECT coalesced_count FROM agent_wakeup_requests WHERE id = ?`, w1.WakeupID,
		).Scan(&coalescedCount)
	}); err != nil {
		t.Fatalf("inspect coalesced state: %v", err)
	}
	var snapMap map[string]any
	if err := json.Unmarshal([]byte(snapshotJSON), &snapMap); err != nil {
		t.Fatalf("parse snapshot json: %v", err)
	}
	if snapMap["step"] != "patched" || snapMap["keep"] != true || coalescedCount != 1 {
		t.Fatalf("unexpected jsonb_patch result: snap=%v coalescedCount=%d", snapMap, coalescedCount)
	}

	dupInteraction, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID:      fx.factoryID,
		AgentID:        fx.agentID,
		IssueID:        issueID,
		IdempotencyKey: "interaction:1",
		NowMS:          1025,
	})
	if err != nil || !dupInteraction.Deduplicated {
		t.Fatalf("expected interaction dedup, got %+v err=%v", dupInteraction, err)
	}

	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(wctx, `UPDATE stage_runs SET status = 'running' WHERE id = ?`, w1.RunID)
		return err
	}); err != nil {
		t.Fatalf("mark w1 running: %v", err)
	}

	defPaused, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID:      fx.factoryID,
		AgentID:        agentPaused,
		IssueID:        issueID,
		Source:         "timer",
		Reason:         "issue_timer_due",
		IdempotencyKey: "issue-timer:1",
		PayloadJSON:    `{"from":"paused"}`,
		NowMS:          1100,
	})
	if err != nil || !defPaused.Deferred {
		t.Fatalf("expected deferred wakeup for paused agent, got %+v err=%v", defPaused, err)
	}
	dupTimer, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID:      fx.factoryID,
		AgentID:        agentPaused,
		IssueID:        issueID,
		Reason:         "issue_timer_due",
		IdempotencyKey: "issue-timer:1",
		NowMS:          1105,
	})
	if err != nil || !dupTimer.Deduplicated {
		t.Fatalf("expected timer dedup, got %+v err=%v", dupTimer, err)
	}

	defReady1, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID:      fx.factoryID,
		AgentID:        agentReady2,
		IssueID:        issueID,
		Source:         "recovery",
		IdempotencyKey: "issue_blocker_stalled:1",
		PayloadJSON:    `{"order":1}`,
		NowMS:          1200,
	})
	if err != nil || !defReady1.Deferred {
		t.Fatalf("expected deferred wakeup for ready agent2, got %+v err=%v", defReady1, err)
	}
	dupBlocker, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID:      fx.factoryID,
		AgentID:        agentReady2,
		IssueID:        issueID,
		IdempotencyKey: "issue_blocker_stalled:1",
		NowMS:          1205,
	})
	if err != nil || !dupBlocker.Deduplicated {
		t.Fatalf("expected blocker_stalled dedup, got %+v err=%v", dupBlocker, err)
	}

	defReady2, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID:      fx.factoryID,
		AgentID:        fx.agentID,
		IssueID:        issueID,
		Source:         "resume",
		IdempotencyKey: "tree-hold-resume:1",
		PayloadJSON:    `{"order":2}`,
		NowMS:          1300,
	})
	if err != nil || !defReady2.Deferred {
		t.Fatalf("expected second deferred wakeup, got %+v err=%v", defReady2, err)
	}
	dupTree, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID:      fx.factoryID,
		AgentID:        fx.agentID,
		IssueID:        issueID,
		IdempotencyKey: "tree-hold-resume:1",
		NowMS:          1305,
	})
	if err != nil || !dupTree.Deduplicated {
		t.Fatalf("expected tree-hold-resume dedup, got %+v err=%v", dupTree, err)
	}

	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(wctx, `UPDATE stage_runs SET status = 'succeeded' WHERE id = ?`, w1.RunID)
		return err
	}); err != nil {
		t.Fatalf("finish w1: %v", err)
	}

	prom, err := ReleaseIssueExecutionAndPromote(ctx, fx.st, ReleasePromoteRequest{
		FactoryID:      fx.factoryID,
		IssueID:        issueID,
		FinishingRunID: w1.RunID,
		NowMS:          1400,
	})
	if err != nil {
		t.Fatalf("release and promote: %v", err)
	}
	if !prom.LockReleased || !prom.Promoted || prom.WakeupID != defReady1.WakeupID || prom.AgentID != agentReady2 {
		t.Fatalf("expected FIFO promotion skipping paused agent to %s, got %+v", defReady1.WakeupID, prom)
	}
	if len(signals) < 2 {
		t.Fatalf("expected run.queued signals on enqueue and promote, got %d", len(signals))
	}
}

func TestDispatch4TierPriorityAntiStarvationAndSlotAdmission(t *testing.T) {
	nowMS := int64(10_000_000)

	runs := []QueuedRunFacts{
		{ID: "backlog", CreatedAtMS: nowMS - 40*60_000, WakeReason: "issue_continuation_needed"},
		{ID: "recovery", CreatedAtMS: nowMS - 10*60_000, WakeReason: "issue_continuation_needed"},
		{ID: "bg_work", CreatedAtMS: nowMS - 5*60_000, WakeReason: "heartbeat_timer"},
		{ID: "work", CreatedAtMS: nowMS - 2*60_000, WakeReason: "issue_assigned"},
		{ID: "person", CreatedAtMS: nowMS - 1*60_000, RequestedByUser: true},
	}
	ordered := OrderQueuedRunsForDispatch(runs, DispatchCounters{}, nowMS)
	want := []string{"person", "work", "bg_work", "recovery", "backlog"}
	for i, w := range want {
		if ordered[i].ID != w {
			t.Fatalf("tier order mismatch at %d: want=%s got=%s", i, w, ordered[i].ID)
		}
	}

	starveRuns := []QueuedRunFacts{
		{ID: "w1", CreatedAtMS: nowMS - 5000, WakeReason: "issue_assigned"},
		{ID: "w2", CreatedAtMS: nowMS - 4000, WakeReason: "issue_assigned"},
		{ID: "w3", CreatedAtMS: nowMS - 3000, WakeReason: "issue_assigned"},
		{ID: "w4", CreatedAtMS: nowMS - 2000, WakeReason: "issue_assigned"},
		{ID: "rec", CreatedAtMS: nowMS - 10_000, WakeReason: "issue_continuation_needed"},
	}
	recentWork := []RunStartRecord{
		{WakeReason: "issue_assigned", CreatedAtMS: nowMS - 6000, StartedAtMS: nowMS - 1000},
		{WakeReason: "issue_assigned", CreatedAtMS: nowMS - 7000, StartedAtMS: nowMS - 2000},
		{WakeReason: "issue_assigned", CreatedAtMS: nowMS - 8000, StartedAtMS: nowMS - 3000},
	}
	counters := ReconstructDispatchCounters(starveRuns, recentWork, nowMS)
	if counters.StartsSinceRecovery != 3 {
		t.Fatalf("expected startsSinceRecovery=3, got %d", counters.StartsSinceRecovery)
	}
	fair := OrderQueuedRunsForDispatch(starveRuns, counters, nowMS)
	if fair[0].ID != "rec" {
		t.Fatalf("expected recovery to win guaranteed 4th slot, got %s", fair[0].ID)
	}

	agedRuns := []QueuedRunFacts{
		{ID: "fresh_person", CreatedAtMS: nowMS - 1000, RequestedByUser: true, PriorityRank: 0},
		{ID: "aged_work", CreatedAtMS: nowMS - QueuedRunAgingMS - 5000, WakeReason: "issue_assigned", PriorityRank: 4},
	}
	agedOrder := OrderQueuedRunsForDispatch(agedRuns, DispatchCounters{StartsSinceOldest: 3}, nowMS)
	if agedOrder[0].ID != "aged_work" {
		t.Fatalf("expected aged run to win guaranteed 4th slot, got %s", agedOrder[0].ID)
	}

	fx := newTestFixture(t)
	ctx := context.Background()
	for i := range 3 {
		fx.seedStageRun(t, fx.agentID, "", model.StageRunWaitingHuman, nowMS-int64(i+100))
		fx.seedStageRun(t, fx.agentID, "", model.StageRunWaitingGate, nowMS-int64(i+200))
	}
	q1 := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, nowMS-50)
	q2 := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, nowMS-40)
	_ = fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, nowMS-30)

	a1, err := AdmitNextRunForAgent(ctx, fx.st, AdmitRunRequest{
		FactoryID: fx.factoryID, AgentID: fx.agentID, NowMS: nowMS,
	})
	if err != nil || !a1.Admitted || a1.RunID != q1 || a1.ActiveSlots != 1 {
		t.Fatalf("expected first admission excluding waiting_human/waiting_gate, got %+v err=%v", a1, err)
	}

	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(wctx, `UPDATE stage_runs SET status = 'pausing' WHERE id = ?`, q1)
		return err
	}); err != nil {
		t.Fatalf("mark q1 pausing: %v", err)
	}

	a2, err := AdmitNextRunForAgent(ctx, fx.st, AdmitRunRequest{
		FactoryID: fx.factoryID, AgentID: fx.agentID, NowMS: nowMS + 1,
	})
	if err != nil || !a2.Admitted || a2.RunID != q2 || a2.ActiveSlots != 2 {
		t.Fatalf("expected second admission while q1 is pausing, got %+v err=%v", a2, err)
	}

	_, err = AdmitNextRunForAgent(ctx, fx.st, AdmitRunRequest{
		FactoryID: fx.factoryID, AgentID: fx.agentID, NowMS: nowMS + 2,
	})
	if !errors.Is(err, ErrAgentSlotsFull) {
		t.Fatalf("expected ErrAgentSlotsFull with 1 pausing + 1 running, got %v", err)
	}
}

func TestBudget100GoroutinePreReservationZeroOvershootAndCommitBefore409(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()
	nowMS := model.NowMS()

	if _, err := UpsertBudgetPolicy(ctx, fx.st, BudgetPolicyUpsert{
		FactoryID:                  fx.factoryID,
		ScopeType:                  model.BudgetScopeFactory,
		ScopeID:                    fx.factoryID,
		WindowKind:                 model.BudgetWindowCalendarMonthUTC,
		WeightedTokensLimit:        1000,
		TurnsLimit:                 10,
		DisplayUSDBudgetMicroCents: 100,
		WarnPercent:                80,
		HardStopEnabled:            true,
		NotifyEnabled:              true,
		IsActive:                   true,
		NowMS:                      nowMS,
	}); err != nil {
		t.Fatalf("upsert factory policy: %v", err)
	}

	const total = 100
	runIDs := make([]string, total)
	for i := range total {
		runIDs[i] = fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, nowMS)
	}

	var (
		startCh       = make(chan struct{})
		wg            sync.WaitGroup
		admitted      atomic.Int64
		hardStops     atomic.Int64
		warnCount     atomic.Int64
		firstApproval atomic.Value
		firstRunHeld  atomic.Value
		errCh         = make(chan error, total)
	)
	for i := range total {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			res, err := ReserveBudget(ctx, fx.st, ReserveBudgetRequest{
				FactoryID:             fx.factoryID,
				ProjectID:             fx.projectID,
				AgentID:               fx.agentID,
				RunID:                 runIDs[idx],
				WeightedTokens:        100,
				Turns:                 1,
				DisplayCostMicroCents: 500_000_000,
				NowMS:                 nowMS,
			})
			if err == nil {
				admitted.Add(1)
				firstRunHeld.CompareAndSwap(nil, res.ReservationID)
				if res.Warning {
					warnCount.Add(1)
				}
				return
			}
			var hse *BudgetHardStopError
			if !errors.As(err, &hse) || hse.HTTPStatus() != 409 {
				errCh <- fmt.Errorf("unexpected reserve error: %v", err)
				return
			}
			hardStops.Add(1)
			if hse.ApprovalID != "" {
				firstApproval.CompareAndSwap(nil, hse.ApprovalID)
			}
		}(i)
	}
	close(startCh)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	if admitted.Load() != 10 || hardStops.Load() != total-10 {
		t.Fatalf("expected 10 admitted + %d hard stops, got admitted=%d hardStops=%d", total-10, admitted.Load(), hardStops.Load())
	}
	if warnCount.Load() == 0 {
		t.Fatalf("expected 80%% soft warning before hard stop")
	}

	var (
		totalHeldTokens int64
		totalHeldTurns  int64
		factoryStatus   string
		pauseReason     string
		hardIncidents   int
	)
	if err := fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		if err := tx.QueryRowContext(
			rctx,
			`SELECT COALESCE(SUM(weighted_tokens_held), 0), COALESCE(SUM(turns_held), 0)
			 FROM budget_reservations WHERE factory_id = ? AND state = 'held'`,
			fx.factoryID,
		).Scan(&totalHeldTokens, &totalHeldTurns); err != nil {
			return err
		}
		if err := tx.QueryRowContext(
			rctx,
			`SELECT status, COALESCE(pause_reason, '') FROM factories WHERE id = ?`,
			fx.factoryID,
		).Scan(&factoryStatus, &pauseReason); err != nil {
			return err
		}
		return tx.QueryRowContext(
			rctx,
			`SELECT COUNT(*) FROM budget_incidents WHERE factory_id = ? AND threshold_type = 'hard' AND status = 'open'`,
			fx.factoryID,
		).Scan(&hardIncidents)
	}); err != nil {
		t.Fatalf("verify commit-before-409 state: %v", err)
	}
	if totalHeldTokens != 1000 || totalHeldTurns != 10 {
		t.Fatalf("zero-overshoot violated: tokens=%d turns=%d", totalHeldTokens, totalHeldTurns)
	}
	if factoryStatus != "paused" || pauseReason != "budget_hard_stop" || hardIncidents != 1 {
		t.Fatalf("commit-before-409 violated: status=%s reason=%s hardIncidents=%d", factoryStatus, pauseReason, hardIncidents)
	}

	approvals, err := ListApprovals(ctx, fx.st, fx.factoryID, model.ApprovalPending, model.RiskL3)
	if err != nil || len(approvals) != 1 || approvals[0].Type != model.ApprovalBudgetOverride {
		t.Fatalf("expected 1 committed L3 budget_override_required approval, got %+v err=%v", approvals, err)
	}
	approvalID := approvals[0].ID
	linkedRunID := approvals[0].StageRunID

	_, err = DecideApproval(ctx, fx.st, ApprovalDecideRequest{
		ApprovalID: approvalID,
		Decision:   "approve",
		RiskLevel:  model.RiskL3,
		CallerKind: model.CallerBot,
		Actor:      "bot-supervisor",
	})
	var forb *ForbiddenError
	if !errors.As(err, &forb) || !errors.Is(err, ErrForbiddenBotL3) || forb.HTTPStatus() != 403 {
		t.Fatalf("expected 403 ErrForbiddenBotL3 for bot caller, got %v", err)
	}

	_, err = DecideApproval(ctx, fx.st, ApprovalDecideRequest{
		ApprovalID: approvalID,
		Decision:   "approve",
		RiskLevel:  model.RiskL1,
		CallerKind: model.CallerBot,
		Actor:      "bot-spoof",
	})
	if !errors.Is(err, ErrForbiddenBotL3) {
		t.Fatalf("expected 403 ErrForbiddenBotL3 even when bot spoofs RiskL1 on stored L3 approval, got %v", err)
	}

	const sentinelResult = `{"sentinel":"must_not_be_overwritten"}`
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(wctx, `UPDATE stage_runs SET result_jsonb = jsonb(?) WHERE id = ?`, sentinelResult, linkedRunID)
		return err
	}); err != nil {
		t.Fatalf("seed result_jsonb sentinel: %v", err)
	}

	decided, err := DecideApproval(ctx, fx.st, ApprovalDecideRequest{
		ApprovalID:             approvalID,
		Decision:               "approve",
		RiskLevel:              model.RiskL3,
		CallerKind:             model.CallerHumanDesktop,
		Actor:                  "human-alice",
		IncreaseWeightedTokens: 5000,
		IncreaseTurns:          50,
		NowMS:                  nowMS + 10,
	})
	if err != nil || decided.Status != model.ApprovalApproved || len(decided.ResumeClaimIDs) != 1 {
		t.Fatalf("human L3 override failed: res=%+v err=%v", decided, err)
	}

	var resultAfter string
	var claimState string
	if err := fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		if err := tx.QueryRowContext(rctx, `SELECT json(result_jsonb) FROM stage_runs WHERE id = ?`, linkedRunID).Scan(&resultAfter); err != nil {
			return err
		}
		return tx.QueryRowContext(rctx, `SELECT state FROM budget_resume_claims WHERE run_id = ?`, linkedRunID).Scan(&claimState)
	}); err != nil {
		t.Fatalf("check resume claim and result_jsonb: %v", err)
	}
	if resultAfter != sentinelResult || claimState != "pending" {
		t.Fatalf("expected untouched result_jsonb and pending resume claim, got result=%s claim=%s", resultAfter, claimState)
	}
	if ok, err := ClaimBudgetResume(ctx, fx.st, fx.factoryID, linkedRunID, nowMS+20); err != nil || !ok {
		t.Fatalf("claim budget resume: ok=%v err=%v", ok, err)
	}
	if ok, err := SettleBudgetResume(ctx, fx.st, fx.factoryID, linkedRunID, nowMS+30); err != nil || !ok {
		t.Fatalf("settle budget resume: ok=%v err=%v", ok, err)
	}

	pricing := &PricingTable{
		SnapshotVersion: "v1",
		Prices: []ModelPrice{
			{
				Provider:                        "anthropic",
				Model:                           "claude-sonnet-4-6",
				InputPerMillionMicroCents:       30_000_000,
				OutputPerMillionMicroCents:      150_000_000,
				CachedInputPerMillionMicroCents: 3_000_000,
			},
		},
	}
	cost, st := pricing.PriceUsage("anthropic", "claude-sonnet-4-6", 1_000_000, 1_000_000, 1_000_000)
	if cost != 183_000_000 || st != model.CostStatusExact {
		t.Fatalf("exact pricing mismatch: cost=%d status=%s", cost, st)
	}
	if _, st := pricing.PriceUsage("anthropic", "claude-sonnet-4-6-20260101", 1000, 1000, 0); st != model.CostStatusEstimated {
		t.Fatalf("expected estimated status, got %s", st)
	}
	if cost, st := pricing.PriceUsage("custom", "unknown-model", 1000, 1000, 0); cost != 0 || st != model.CostStatusUnpriced {
		t.Fatalf("expected unpriced status, got cost=%d status=%s", cost, st)
	}

	heldResID := firstRunHeld.Load().(string)
	settled, err := SettleBudget(ctx, fx.st, SettleBudgetRequest{
		ReservationID:     heldResID,
		InputTokens:       500,
		OutputTokens:      200,
		CachedInputTokens: 1000,
		ActualTurns:       1,
		Provider:          "anthropic",
		Model:             "claude-sonnet-4-6",
		CostMicroCents:    999_000_000,
		CostStatus:        model.CostStatusExact,
		NowMS:             nowMS + 40,
	})
	if err != nil || settled.WeightedTokens != 800 || settled.CostMicroCents != 999_000_000 {
		t.Fatalf("settle budget failed: res=%+v err=%v", settled, err)
	}

	usdOverRun := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, nowMS+50)
	if _, err := ReserveBudget(ctx, fx.st, ReserveBudgetRequest{
		FactoryID:      fx.factoryID,
		ProjectID:      fx.projectID,
		AgentID:        fx.agentID,
		RunID:          usdOverRun,
		WeightedTokens: 100,
		Turns:          1,
		NowMS:          nowMS + 50,
	}); err != nil {
		t.Fatalf("USD display spend exceeding display_usd_budget_micro_cents must NEVER hard-stop: %v", err)
	}

	summaries, err := SummarizeQuotas(ctx, fx.st, fx.factoryID, model.BudgetScopeFactory, fx.factoryID, nowMS+60)
	if err != nil || len(summaries) != 1 || summaries[0].DisplayUSDUsedMicroCents != 999_000_000 {
		t.Fatalf("unexpected quota summary: %+v err=%v", summaries, err)
	}

	relRun := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, nowMS+70)
	relRes, err := ReserveBudget(ctx, fx.st, ReserveBudgetRequest{
		FactoryID:      fx.factoryID,
		ProjectID:      fx.projectID,
		AgentID:        fx.agentID,
		RunID:          relRun,
		WeightedTokens: 200,
		Turns:          1,
		NowMS:          nowMS + 70,
	})
	if err != nil {
		t.Fatalf("reserve before release: %v", err)
	}
	relOut, err := SettleBudget(ctx, fx.st, SettleBudgetRequest{
		ReservationID: relRes.ReservationID,
		Release:       true,
		NowMS:         nowMS + 75,
	})
	if err != nil || !relOut.Released {
		t.Fatalf("release reservation: %+v err=%v", relOut, err)
	}

	agent2 := fx.seedAgent(t, "agent-turn-cap", 1, model.AgentIdle)
	if _, err := UpsertBudgetPolicy(ctx, fx.st, BudgetPolicyUpsert{
		FactoryID:       fx.factoryID,
		ScopeType:       model.BudgetScopeAgent,
		ScopeID:         agent2,
		WindowKind:      model.BudgetWindowRolling24H,
		TurnsLimit:      1,
		WarnPercent:     80,
		HardStopEnabled: true,
		NotifyEnabled:   true,
		IsActive:        true,
		NowMS:           nowMS + 80,
	}); err != nil {
		t.Fatalf("upsert agent turns policy: %v", err)
	}
	rT1 := fx.seedStageRun(t, agent2, "", model.StageRunQueued, nowMS+80)
	rT2 := fx.seedStageRun(t, agent2, "", model.StageRunQueued, nowMS+81)
	if _, err := ReserveBudget(ctx, fx.st, ReserveBudgetRequest{
		FactoryID: fx.factoryID, AgentID: agent2, RunID: rT1, Turns: 1, NowMS: nowMS + 80,
	}); err != nil {
		t.Fatalf("first agent turn reserve failed: %v", err)
	}
	_, err = ReserveBudget(ctx, fx.st, ReserveBudgetRequest{
		FactoryID: fx.factoryID, AgentID: agent2, RunID: rT2, Turns: 1, NowMS: nowMS + 81,
	})
	var turnStop *BudgetHardStopError
	if !errors.As(err, &turnStop) || turnStop.ScopeType != model.BudgetScopeAgent || turnStop.Metric != QuotaMetricTurns {
		t.Fatalf("expected agent turns hard stop, got %v", err)
	}
}

func TestBootEpochLease100RenewalsZeroSequenceBurnAndMonotonicFencing(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()

	var curTime atomic.Int64
	curTime.Store(1_700_000_000_000)
	clock := func() time.Time { return time.UnixMilli(curTime.Load()).UTC() }

	var lostReason atomic.Value
	lease1, err := AcquireBootLease(ctx, fx.st, LeaseConfig{
		BootID: "boot-1",
		Now:    clock,
		OnLost: func(reason string) { lostReason.Store(reason) },
	})
	if err != nil {
		t.Fatalf("acquire boot1 lease: %v", err)
	}

	readSeq := func() int64 {
		var seq int64
		if err := fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
			return tx.QueryRowContext(
				rctx, `SELECT seq FROM sqlite_sequence WHERE name = 'controller_instances'`,
			).Scan(&seq)
		}); err != nil {
			t.Fatalf("read sqlite_sequence: %v", err)
		}
		return seq
	}

	seqBefore := readSeq()
	var prevExp int64
	for i := range 100 {
		curTime.Add(30_000)
		holds := i%2 == 1
		exp, err := lease1.Renew(ctx, holds)
		if err != nil {
			t.Fatalf("renew %d failed: %v", i, err)
		}
		if !holds && prevExp > 0 && exp != prevExp {
			t.Fatalf("idle renew %d unexpectedly changed expiry from %d to %d", i, prevExp, exp)
		}
		prevExp = exp
	}
	seqAfter := readSeq()
	if seqAfter-seqBefore != 0 {
		t.Fatalf("expected sqlite_sequence delta == 0 after 100 renewals, got %d (%d -> %d)", seqAfter-seqBefore, seqBefore, seqAfter)
	}

	if err := lease1.BeginDrain(ctx); err != nil || !lease1.Draining() {
		t.Fatalf("begin drain failed: draining=%v err=%v", lease1.Draining(), err)
	}
	if readSeq() != seqBefore {
		t.Fatalf("begin drain must not burn sqlite_sequence")
	}

	lease2, err := AcquireBootLease(ctx, fx.st, LeaseConfig{
		BootID: "boot-2",
		Now:    clock,
	})
	if err != nil {
		t.Fatalf("acquire boot2 lease: %v", err)
	}
	if lease2.Epoch() <= lease1.Epoch() {
		t.Fatalf("expected strictly monotonic epoch: boot2=%d <= boot1=%d", lease2.Epoch(), lease1.Epoch())
	}

	stLive, err := lease2.ProvePeerLease(ctx, lease1.BootID(), 0, false)
	if err != nil || stLive != ControllerStateLive {
		t.Fatalf("expected live state within ttl, got %s err=%v", stLive, err)
	}

	curTime.Add(DefaultLeaseTTL.Milliseconds() + 5_000)
	stGrace, err := lease2.ProvePeerLease(ctx, lease1.BootID(), 0, false)
	if err != nil || stGrace != ControllerStateGrace {
		t.Fatalf("expected grace state, got %s err=%v", stGrace, err)
	}

	curTime.Add(DefaultLeaseFenceGrace.Milliseconds() + 1_000)
	stOlderCannotFence, err := lease1.ProvePeerLease(ctx, lease2.BootID(), 0, false)
	if err != nil || stOlderCannotFence != ControllerStateExpired {
		t.Fatalf("older epoch must never fence newer epoch: got %s err=%v", stOlderCannotFence, err)
	}

	stFenced, err := lease2.ProvePeerLease(ctx, lease1.BootID(), 0, false)
	if err != nil || stFenced != ControllerStateFenced {
		t.Fatalf("newer epoch must fence expired older epoch: got %s err=%v", stFenced, err)
	}

	if _, err := lease1.Renew(ctx, true); !errors.Is(err, ErrLeaseFenced) {
		t.Fatalf("expected ErrLeaseFenced on fenced boot1 renew, got %v", err)
	}
	if lostReason.Load() != "fenced" {
		t.Fatalf("expected OnLost(fenced), got %v", lostReason.Load())
	}

	if err := lease2.Stop(ctx); err != nil {
		t.Fatalf("stop boot2: %v", err)
	}
	stStopped, err := ProveControllerInstance(
		ctx, fx.st, lease2.BootID(), 0, lease2.Epoch()+1,
		DefaultLeaseTTL, DefaultLeaseFenceGrace, curTime.Load(), true,
	)
	if err != nil || stStopped != ControllerStateStopped {
		t.Fatalf("expected stopped state, got %s err=%v", stStopped, err)
	}

	_, err = AcquireBootLease(ctx, fx.st, LeaseConfig{
		TTL:        30 * time.Second,
		RenewEvery: 20 * time.Second,
		SelfFence:  20 * time.Second,
	})
	if !errors.Is(err, store.ErrInvalidArgument) {
		t.Fatalf("expected invalid timing invariant error, got %v", err)
	}
}

func TestProveRunProcessGoneAliveGoneReusedUnprovable(t *testing.T) {
	ctx := context.Background()
	const hostHash = "host-space-abc123"

	baseProbe := ProcessProbe{
		BootID:           "boot-new",
		HostHash:         hostHash,
		StartPrecisionMS: UnixStartPrecisionMS,
		PIDExists:        func(pid int) (bool, error) { return false, nil },
		ReadStartedAtMS:  func(pid int) (int64, error) { return 10_000, nil },
		ProcessGroupAlive: func(pgid int) (bool, error) {
			return false, nil
		},
	}

	cases := []struct {
		name        string
		stamp       RunProcessStamp
		probe       ProcessProbe
		wantVerdict OwnerVerdict
		wantReason  string
	}{
		{
			name:        "same_boot_alive",
			stamp:       RunProcessStamp{BootID: "boot-new", HostHash: hostHash, PID: 100},
			probe:       baseProbe,
			wantVerdict: ProofAlive,
			wantReason:  "current_process",
		},
		{
			name: "pid_alive_same_start",
			stamp: RunProcessStamp{
				BootID: "boot-old", HostHash: hostHash, PID: 100, ProcessStartedAtMS: 10_200,
			},
			probe: func() ProcessProbe {
				p := baseProbe
				p.PIDExists = func(int) (bool, error) { return true, nil }
				p.ReadStartedAtMS = func(int) (int64, error) { return 10_500, nil }
				return p
			}(),
			wantVerdict: ProofAlive,
			wantReason:  "pid_alive",
		},
		{
			name: "pid_dead_gone",
			stamp: RunProcessStamp{
				BootID: "boot-old", HostHash: hostHash, PID: 100, ProcessGroupID: 100, ProcessStartedAtMS: 10_000,
			},
			probe:       baseProbe,
			wantVerdict: ProofGone,
			wantReason:  "pid_dead",
		},
		{
			name: "pid_reused_unix_ge_1s",
			stamp: RunProcessStamp{
				BootID: "boot-old", HostHash: hostHash, PID: 100, ProcessStartedAtMS: 10_000,
			},
			probe: func() ProcessProbe {
				p := baseProbe
				p.PIDExists = func(int) (bool, error) { return true, nil }
				p.ReadStartedAtMS = func(int) (int64, error) { return 11_000, nil }
				return p
			}(),
			wantVerdict: ProofGone,
			wantReason:  "pid_reused",
		},
		{
			name: "pid_reused_windows_100ns",
			stamp: RunProcessStamp{
				BootID: "boot-old", HostHash: hostHash, PID: 100, ProcessStartedAt100ns: 133_500_000_000_000_000,
			},
			probe: func() ProcessProbe {
				p := baseProbe
				p.PIDExists = func(int) (bool, error) { return true, nil }
				p.ReadStartedAt100ns = func(int) (int64, error) { return 133_500_000_000_000_001, nil }
				return p
			}(),
			wantVerdict: ProofGone,
			wantReason:  "pid_reused",
		},
		{
			name: "pid_start_earlier_unprovable",
			stamp: RunProcessStamp{
				BootID: "boot-old", HostHash: hostHash, PID: 100, ProcessStartedAtMS: 20_000,
			},
			probe: func() ProcessProbe {
				p := baseProbe
				p.PIDExists = func(int) (bool, error) { return true, nil }
				p.ReadStartedAtMS = func(int) (int64, error) { return 10_000, nil }
				return p
			}(),
			wantVerdict: ProofUnprovable,
			wantReason:  "pid_start_inconsistent",
		},
		{
			name: "unix_process_group_surviving_children",
			stamp: RunProcessStamp{
				BootID: "boot-old", HostHash: hostHash, PID: 100, ProcessGroupID: 100, ProcessStartedAtMS: 10_000,
			},
			probe: func() ProcessProbe {
				p := baseProbe
				p.ProcessGroupAlive = func(int) (bool, error) { return true, nil }
				return p
			}(),
			wantVerdict: ProofAlive,
			wantReason:  "process_group_alive",
		},
		{
			name: "windows_job_object_active_even_if_parent_dead",
			stamp: RunProcessStamp{
				BootID: "boot-old", HostHash: hostHash, PID: 100, WindowsJobHandle: 99,
			},
			probe: func() ProcessProbe {
				p := baseProbe
				p.WindowsJobActive = func(uintptr, int) (bool, bool) { return true, true }
				return p
			}(),
			wantVerdict: ProofAlive,
			wantReason:  "job_object_active",
		},
		{
			name: "different_host_fail_closed_unprovable",
			stamp: RunProcessStamp{
				BootID: "boot-old", HostHash: "other-host", PID: 100, ProcessStartedAtMS: 10_000,
			},
			probe:       baseProbe,
			wantVerdict: ProofUnprovable,
			wantReason:  "different_process_space",
		},
		{
			name: "different_host_fenced_controller_gone",
			stamp: RunProcessStamp{
				BootID: "boot-old", HostHash: "other-host", PID: 100,
			},
			probe: func() ProcessProbe {
				p := baseProbe
				p.ControllerLease = func(context.Context, string, int64) (ControllerInstanceState, error) {
					return ControllerStateFenced, nil
				}
				return p
			}(),
			wantVerdict: ProofGone,
			wantReason:  "controller_fenced",
		},
		{
			name:        "unknown_space_unprovable",
			stamp:       RunProcessStamp{BootID: "boot-old", HostHash: UnknownProcessSpace, PID: 100},
			probe:       baseProbe,
			wantVerdict: ProofUnprovable,
			wantReason:  "unknown_process_space",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ProveRunProcessGone(ctx, tc.stamp, tc.probe)
			if got.Verdict != tc.wantVerdict || got.Reason != tc.wantReason {
				t.Fatalf("got %+v, want verdict=%s reason=%s", got, tc.wantVerdict, tc.wantReason)
			}
		})
	}

	realProbe := DefaultProcessProbe("different-boot-id", nil)
	if realProbe.HostHash == "" || realProbe.HostHash == UnknownProcessSpace {
		t.Fatalf("expected valid host hash on %s, got %q", runtime.GOOS, realProbe.HostHash)
	}
	startMS, err := CurrentProcessStartTimeMS()
	if err != nil || startMS <= 0 {
		t.Fatalf("CurrentProcessStartTimeMS failed: ms=%d err=%v", startMS, err)
	}
	start100ns, err := CurrentProcessStartTime100ns()
	if err != nil {
		t.Fatalf("CurrentProcessStartTime100ns failed: err=%v", err)
	}
	selfProof := ProveRunProcessGone(ctx, RunProcessStamp{
		BootID:                "old-boot-id",
		HostHash:              realProbe.HostHash,
		PID:                   os.Getpid(),
		ProcessStartedAtMS:    startMS,
		ProcessStartedAt100ns: start100ns,
	}, realProbe)
	if selfProof.Verdict != ProofAlive {
		t.Fatalf("expected live current pid to prove alive, got %+v", selfProof)
	}

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/c", "exit", "0")
	} else {
		cmd = exec.Command("sh", "-c", "exit 0")
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("spawn short process: %v", err)
	}
	deadPID := cmd.Process.Pid
	_ = cmd.Wait()
	deadProof := ProveRunProcessGone(ctx, RunProcessStamp{
		BootID:             "old-boot-id",
		HostHash:           realProbe.HostHash,
		PID:                deadPID,
		ProcessStartedAtMS: startMS,
	}, realProbe)
	if deadProof.Verdict != ProofGone {
		t.Fatalf("expected exited subprocess pid %d to prove gone, got %+v", deadPID, deadProof)
	}
}

func TestSessionFreshness13DimensionsAndForcedRotation(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()

	base := SessionConfigInput{
		AgentIdentityKeyID:        "key-1",
		AdapterType:               "native_host",
		EffectiveAdapterConfig:    map[string]any{"b": 2, "a": 1},
		ManagedInstructionsHash:   "inst-sha",
		ManagedAIHome:             "/ai/home",
		AgentRuntimeConfig:        map[string]any{"model": "sonnet"},
		IssueOverrides:            map[string]any{"mode": "strict"},
		WorkspaceConfig:           map[string]any{"isolation": "worktree"},
		Environment:               map[string]any{"driver": "local"},
		EnvVars:                   map[string]any{"GOFLAGS": "-race"},
		SecretManifest:            []SecretManifestEntry{{Name: "S2", VersionDigest: "v2"}, {Name: "S1", VersionDigest: "v1"}},
		RuntimeSkills:             []RuntimeSkillEntry{{Key: "k2", ScanBundleHash: "h2"}, {Key: "k1", ScanBundleHash: "h1"}},
		LatestAgentConfigRevision: "rev-1",
	}

	reordered := base
	reordered.EffectiveAdapterConfig = map[string]any{"a": 1, "b": 2}
	reordered.SecretManifest = []SecretManifestEntry{{Name: "S1", VersionDigest: "v1"}, {Name: "S2", VersionDigest: "v2"}}
	reordered.RuntimeSkills = []RuntimeSkillEntry{{Key: "k1", ScanBundleHash: "h1"}, {Key: "k2", ScanBundleHash: "h2"}}

	fpBase, err := ComputeConfigFingerprint(base)
	if err != nil || len(fpBase) != 64 {
		t.Fatalf("compute base fingerprint: fp=%q err=%v", fpBase, err)
	}
	fpReordered, err := ComputeConfigFingerprint(reordered)
	if err != nil || fpReordered != fpBase {
		t.Fatalf("canonical fingerprint mismatch on reordered input: %s vs %s", fpReordered, fpBase)
	}

	mutations := []struct {
		name   string
		mutate func(*SessionConfigInput)
	}{
		{"dim1_identity", func(c *SessionConfigInput) { c.AgentIdentityKeyID = "key-2" }},
		{"dim2_adapter", func(c *SessionConfigInput) { c.AdapterType = "acp" }},
		{"dim3_adapter_cfg", func(c *SessionConfigInput) { c.EffectiveAdapterConfig = map[string]any{"a": 9} }},
		{"dim4_instructions", func(c *SessionConfigInput) { c.ManagedInstructionsHash = "inst-sha-2" }},
		{"dim5_ai_home", func(c *SessionConfigInput) { c.ManagedAIHome = "/ai/home2" }},
		{"dim6_runtime_cfg", func(c *SessionConfigInput) { c.AgentRuntimeConfig = map[string]any{"model": "opus"} }},
		{"dim7_issue_overrides", func(c *SessionConfigInput) { c.IssueOverrides = map[string]any{"mode": "balanced"} }},
		{"dim8_workspace", func(c *SessionConfigInput) { c.WorkspaceConfig = map[string]any{"isolation": "container"} }},
		{"dim9_environment", func(c *SessionConfigInput) { c.Environment = map[string]any{"driver": "docker"} }},
		{"dim10_env_vars", func(c *SessionConfigInput) { c.EnvVars = map[string]any{"GOFLAGS": ""} }},
		{"dim11_secrets", func(c *SessionConfigInput) {
			c.SecretManifest = []SecretManifestEntry{{Name: "S1", VersionDigest: "v9"}}
		}},
		{"dim12_skills", func(c *SessionConfigInput) {
			c.RuntimeSkills = []RuntimeSkillEntry{{Key: "k1", ScanBundleHash: "h9"}}
		}},
		{"dim13_revision", func(c *SessionConfigInput) { c.LatestAgentConfigRevision = "rev-2" }},
	}
	for _, m := range mutations {
		copyCfg := base
		m.mutate(&copyCfg)
		fp, err := ComputeConfigFingerprint(copyCfg)
		if err != nil {
			t.Fatalf("%s compute failed: %v", m.name, err)
		}
		if fp == fpBase {
			t.Fatalf("dimension %s did not alter config_fingerprint", m.name)
		}
	}

	runID := fx.seedStageRun(t, fx.agentID, "", model.StageRunRunning, 0)
	saved, err := UpsertTaskSession(ctx, fx.st, TaskSession{
		FactoryID:          fx.factoryID,
		AgentID:            fx.agentID,
		AdapterType:        "native_host",
		TaskKey:            "issue-1",
		ConfigFingerprint:  fpBase,
		CredentialIdentity: "cred-a",
		SessionDisplayID:   "sess-1",
		SessionParamsJSON:  `{"thread":"t1"}`,
		LastRunID:          runID,
	})
	if err != nil || saved.ConfigFingerprint != fpBase {
		t.Fatalf("upsert task session: %+v err=%v", saved, err)
	}

	loaded, err := LookupTaskSession(ctx, fx.st, fx.factoryID, fx.agentID, "native_host", "issue-1")
	if err != nil || loaded == nil || loaded.SessionDisplayID != "sess-1" {
		t.Fatalf("lookup task session: %+v err=%v", loaded, err)
	}

	reuse, err := EvaluateSessionFreshness(loaded, SessionFreshnessCheck{
		Config:             base,
		CredentialIdentity: "cred-a",
	})
	if err != nil || !reuse.ReuseSession || reuse.Rotate {
		t.Fatalf("expected session reuse, got %+v err=%v", reuse, err)
	}

	rot, err := EvaluateSessionFreshness(loaded, SessionFreshnessCheck{
		Config:                      base,
		CredentialIdentity:          "cred-b",
		WorkspaceSelectionChanged:   true,
		RefreshToolsRequested:       true,
		SupportsToolRefreshOnResume: false,
		RunContentDeleted:           true,
		SessionContainsUndoneTurn:   true,
		ForceFreshSession:           true,
	})
	if err != nil || rot.ReuseSession || !rot.Rotate || !rot.StripResumeDelta || len(rot.Reasons) != 6 {
		t.Fatalf("expected all 6 forced rotation reasons, got %+v err=%v", rot, err)
	}

	rotated, err := UpsertTaskSession(ctx, fx.st, TaskSession{
		FactoryID:          fx.factoryID,
		AgentID:            fx.agentID,
		AdapterType:        "native_host",
		TaskKey:            "issue-1",
		ConfigFingerprint:  "rotated-fp",
		CredentialIdentity: "cred-b",
		SessionDisplayID:   "sess-2",
		LastRunID:          runID,
	})
	if err != nil || rotated.ID != saved.ID || rotated.SessionDisplayID != "sess-2" {
		t.Fatalf("upsert rotation failed: %+v err=%v", rotated, err)
	}
}

func TestEmergencyStopCommitBeforeCleanupAndVerification(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()
	nowMS := model.NowMS()
	issueID := fx.seedIssue(t, "stop-issue", model.IssueInProgress)

	runActive := fx.seedStageRun(t, fx.agentID, issueID, model.StageRunRunning, nowMS)
	runQueued := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, nowMS)
	runHuman := fx.seedStageRun(t, fx.agentID, "", model.StageRunWaitingHuman, nowMS)

	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if _, err := tx.ExecContext(wctx, `UPDATE stage_runs SET sandbox_id = 'sbx-1' WHERE id = ?`, runActive); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx, `UPDATE issues SET execution_run_id = ?, checkout_run_id = ? WHERE id = ?`,
			runActive, runActive, issueID,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO agent_wakeup_requests (
			     id, factory_id, agent_id, issue_id, source, status, requested_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, 'manual', 'deferred_issue_execution', ?, ?, ?)`,
			model.NewUUIDv7(), fx.factoryID, fx.agentID, issueID, nowMS, nowMS, nowMS,
		)
		return err
	}); err != nil {
		t.Fatalf("seed stop state: %v", err)
	}

	if _, err := ReserveBudget(ctx, fx.st, ReserveBudgetRequest{
		FactoryID:      fx.factoryID,
		ProjectID:      fx.projectID,
		AgentID:        fx.agentID,
		RunID:          runActive,
		WeightedTokens: 50,
		Turns:          1,
		NowMS:          nowMS,
	}); err != nil {
		t.Fatalf("reserve active run budget: %v", err)
	}

	var (
		sawPausedInCallback bool
		destroyedSandbox    string
	)
	res, err := EmergencyStop(ctx, fx.st, EmergencyStopRequest{
		FactoryID:  fx.factoryID,
		Reason:     "runaway",
		Actor:      "human-ops",
		CallerKind: model.CallerHumanDesktop,
		NowMS:      nowMS + 10,
	}, EmergencyStopCleanup{
		CancelRun: func(cctx context.Context, target ActiveRunTarget) error {
			var fStatus string
			if err := fx.st.InReadTx(cctx, func(rctx context.Context, tx *store.ReadTx) error {
				return tx.QueryRowContext(rctx, `SELECT status FROM factories WHERE id = ?`, fx.factoryID).Scan(&fStatus)
			}); err != nil {
				return err
			}
			sawPausedInCallback = fStatus == "paused"
			return nil
		},
		DestroySandbox: func(_ context.Context, sbxID string) error {
			destroyedSandbox = sbxID
			return nil
		},
	})
	if err != nil {
		t.Fatalf("emergency stop failed: %v", err)
	}
	if !sawPausedInCallback {
		t.Fatalf("commit-before-cleanup violated: factory was not yet committed paused during cleanup callback")
	}
	if !res.VerifiedStopped || res.TerminatedRuns != 3 || res.CancelledWakeups != 1 || destroyedSandbox != "sbx-1" {
		t.Fatalf("unexpected emergency stop result: %+v sbx=%s", res, destroyedSandbox)
	}
	t.Logf("emergency stop freeze commit duration: %s", res.CommitDuration)
	if res.CommitDuration >= 10*time.Millisecond {
		t.Fatalf("emergency stop freeze commit exceeded 10ms budget: %s", res.CommitDuration)
	}
	_ = runQueued
	_ = runHuman

	err = EmergencyResume(ctx, fx.st, EmergencyResumeRequest{
		FactoryID:  fx.factoryID,
		Actor:      "bot-1",
		CallerKind: model.CallerBot,
	})
	if !errors.Is(err, ErrForbiddenBotL3) {
		t.Fatalf("expected bot emergency resume rejection, got %v", err)
	}
	if err := EmergencyResume(ctx, fx.st, EmergencyResumeRequest{
		FactoryID:  fx.factoryID,
		Actor:      "human-ops",
		CallerKind: model.CallerHumanDesktop,
		Reason:     "all clear",
	}); err != nil {
		t.Fatalf("human emergency resume failed: %v", err)
	}

	failRun := fx.seedStageRun(t, fx.agentID, "", model.StageRunRunning, nowMS+20)
	_ = failRun
	resFail, err := EmergencyStop(ctx, fx.st, EmergencyStopRequest{
		FactoryID:  fx.factoryID,
		Reason:     "cleanup-err",
		Actor:      "human-ops",
		CallerKind: model.CallerHumanDesktop,
	}, EmergencyStopCleanup{
		CancelRun: func(context.Context, ActiveRunTarget) error {
			return errors.New("sandbox unreachable")
		},
	})
	if err != nil {
		t.Fatalf("emergency stop with failing cleanup should still return status: %v", err)
	}
	if resFail.VerifiedStopped || resFail.UnconfirmedCleanups != 1 || resFail.ActiveRunsRemaining != 1 {
		t.Fatalf("expected fail-closed verified_stopped=false on cleanup failure, got %+v", resFail)
	}

	bs, err := GetBrakeStatus(ctx, fx.st, fx.factoryID)
	if err != nil || bs.State != model.BrakeClosed {
		t.Fatalf("default brake status: %+v err=%v", bs, err)
	}
	reset, err := ResetBrake(ctx, fx.st, fx.factoryID, "human-ops", model.CallerHumanDesktop, nowMS+30)
	if err != nil || reset.State != model.BrakeClosed {
		t.Fatalf("reset brake: %+v err=%v", reset, err)
	}

	pricePath := filepath.Join(t.TempDir(), "pricing.json")
	if err := os.WriteFile(pricePath, []byte(`{"snapshot_version":"s1","prices":[]}`), 0o600); err != nil {
		t.Fatalf("write pricing file: %v", err)
	}
	if tbl, err := LoadPricingTable(pricePath); err != nil || tbl.SnapshotVersion != "s1" {
		t.Fatalf("load pricing table: %+v err=%v", tbl, err)
	}
}

func TestPauseLiftPromotesEligibleDeferredWakeups(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()
	nowMS := model.NowMS()
	issueID := fx.seedIssue(t, "deferred-orphan-issue", model.IssueTodo)
	agent2 := fx.seedAgent(t, "agent-2", 1, model.AgentIdle)

	if _, err := UpsertBudgetPolicy(ctx, fx.st, BudgetPolicyUpsert{
		FactoryID:           fx.factoryID,
		ScopeType:           model.BudgetScopeFactory,
		ScopeID:             fx.factoryID,
		WindowKind:          model.BudgetWindowCalendarMonthUTC,
		WeightedTokensLimit: 100,
		TurnsLimit:          1,
		WarnPercent:         80,
		HardStopEnabled:     true,
		NotifyEnabled:       true,
		IsActive:            true,
		NowMS:               nowMS,
	}); err != nil {
		t.Fatalf("upsert factory policy: %v", err)
	}

	run1 := fx.seedStageRun(t, fx.agentID, issueID, model.StageRunRunning, nowMS)
	if _, err := CheckoutIssue(ctx, fx.st, CheckoutRequest{
		FactoryID: fx.factoryID,
		IssueID:   issueID,
		AgentID:   fx.agentID,
		RunID:     run1,
		NowMS:     nowMS,
	}); err != nil {
		t.Fatalf("checkout run1: %v", err)
	}

	defW, err := EnqueueWakeup(ctx, fx.st, WakeupRequest{
		FactoryID: fx.factoryID,
		AgentID:   agent2,
		IssueID:   issueID,
		Source:    "assignment",
		Reason:    "issue_assigned",
		NowMS:     nowMS + 10,
	})
	if err != nil || !defW.Deferred {
		t.Fatalf("expected deferred wakeup while run1 holds issue: %+v err=%v", defW, err)
	}

	if _, err := ReserveBudget(ctx, fx.st, ReserveBudgetRequest{
		FactoryID:      fx.factoryID,
		AgentID:        fx.agentID,
		RunID:          run1,
		WeightedTokens: 100,
		Turns:          1,
		NowMS:          nowMS + 20,
	}); err != nil {
		t.Fatalf("reserve run1: %v", err)
	}

	runTrip := fx.seedStageRun(t, agent2, "", model.StageRunQueued, nowMS+30)
	_, err = ReserveBudget(ctx, fx.st, ReserveBudgetRequest{
		FactoryID:      fx.factoryID,
		AgentID:        agent2,
		RunID:          runTrip,
		WeightedTokens: 100,
		Turns:          1,
		NowMS:          nowMS + 30,
	})
	var hse *BudgetHardStopError
	if !errors.As(err, &hse) || hse.ApprovalID == "" {
		t.Fatalf("expected factory hard stop with approval, got %v", err)
	}

	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(wctx, `UPDATE stage_runs SET status = 'cancelled' WHERE id = ?`, run1)
		return err
	}); err != nil {
		t.Fatalf("cancel run1: %v", err)
	}

	rel, err := ReleaseIssueExecutionAndPromote(ctx, fx.st, ReleasePromoteRequest{
		FactoryID:      fx.factoryID,
		IssueID:        issueID,
		FinishingRunID: run1,
		NowMS:          nowMS + 40,
	})
	if err != nil || !rel.LockReleased || rel.Promoted {
		t.Fatalf("expected lock released without promotion while factory paused: %+v err=%v", rel, err)
	}

	if _, err := DecideApproval(ctx, fx.st, ApprovalDecideRequest{
		ApprovalID:             hse.ApprovalID,
		Decision:               "approve",
		RiskLevel:              model.RiskL3,
		CallerKind:             model.CallerHumanDesktop,
		Actor:                  "human-alice",
		IncreaseWeightedTokens: 500,
		IncreaseTurns:          5,
		NowMS:                  nowMS + 50,
	}); err != nil {
		t.Fatalf("approve budget override: %v", err)
	}

	var (
		wakeupStatus string
		wakeupRunID  string
		issueExecRun string
	)
	if err := fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		if err := tx.QueryRowContext(
			rctx, `SELECT status, COALESCE(run_id, '') FROM agent_wakeup_requests WHERE id = ?`, defW.WakeupID,
		).Scan(&wakeupStatus, &wakeupRunID); err != nil {
			return err
		}
		return tx.QueryRowContext(
			rctx, `SELECT COALESCE(execution_run_id, '') FROM issues WHERE id = ?`, issueID,
		).Scan(&issueExecRun)
	}); err != nil {
		t.Fatalf("read promoted state after budget unpause: %v", err)
	}
	if wakeupStatus != string(model.WakeupQueued) || wakeupRunID == "" || issueExecRun != wakeupRunID {
		t.Fatalf(
			"deferred wakeup orphaned after budget unpause: status=%s run=%s exec=%s",
			wakeupStatus, wakeupRunID, issueExecRun,
		)
	}

	issue2 := fx.seedIssue(t, "deferred-emergency-resume", model.IssueTodo)
	if _, err := EmergencyStop(ctx, fx.st, EmergencyStopRequest{
		FactoryID:  fx.factoryID,
		Reason:     "drill",
		Actor:      "human-ops",
		CallerKind: model.CallerHumanDesktop,
		NowMS:      nowMS + 60,
	}, EmergencyStopCleanup{}); err != nil {
		t.Fatalf("emergency stop: %v", err)
	}
	defAfterStopID := model.NewUUIDv7()
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO agent_wakeup_requests (
			     id, factory_id, agent_id, issue_id, source, status,
			     requested_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, 'manual', 'deferred_issue_execution', ?, ?, ?)`,
			defAfterStopID, fx.factoryID, agent2, issue2, nowMS+65, nowMS+65, nowMS+65,
		)
		return err
	}); err != nil {
		t.Fatalf("seed deferred wakeup during emergency stop: %v", err)
	}

	if err := EmergencyResume(ctx, fx.st, EmergencyResumeRequest{
		FactoryID:  fx.factoryID,
		Actor:      "human-ops",
		CallerKind: model.CallerHumanDesktop,
		Reason:     "resumed",
		NowMS:      nowMS + 70,
	}); err != nil {
		t.Fatalf("emergency resume: %v", err)
	}

	var w2Status, w2Run, i2Exec string
	if err := fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		if err := tx.QueryRowContext(
			rctx, `SELECT status, COALESCE(run_id, '') FROM agent_wakeup_requests WHERE id = ?`, defAfterStopID,
		).Scan(&w2Status, &w2Run); err != nil {
			return err
		}
		return tx.QueryRowContext(
			rctx, `SELECT COALESCE(execution_run_id, '') FROM issues WHERE id = ?`, issue2,
		).Scan(&i2Exec)
	}); err != nil {
		t.Fatalf("read promoted state after emergency resume: %v", err)
	}
	if w2Status != string(model.WakeupQueued) || w2Run == "" || i2Exec != w2Run {
		t.Fatalf(
			"deferred wakeup orphaned after emergency resume: status=%s run=%s exec=%s",
			w2Status, w2Run, i2Exec,
		)
	}
}

func TestLayer1UnattendedWorkLimit(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()
	var clockMS atomic.Int64
	clockMS.Store(1_700_000_000_000)
	limiter := NewUnattendedWorkLimiter(fx.st, func() int64 { return clockMS.Load() })

	seedRestartRun := func(issueID string, createdAt int64, weightedTokens int64) string {
		rid := model.NewUUIDv7()
		if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
			if _, err := tx.ExecContext(
				wctx,
				`INSERT INTO stage_runs (
				     id, factory_id, agent_id, issue_id, status, wake_reason,
				     started_at_ms, finished_at_ms, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, ?, 'failed', 'task_retry', ?, ?, ?, ?)`,
				rid, fx.factoryID, fx.agentID, issueID, createdAt, createdAt+1000, createdAt, createdAt+1000,
			); err != nil {
				return err
			}
			if weightedTokens > 0 {
				_, err := tx.ExecContext(
					wctx,
					`INSERT INTO cost_events (
					     id, factory_id, agent_id, issue_id, stage_run_id, provider, model,
					     weighted_tokens, turns_delta, occurred_at_ms, created_at_ms
					 ) VALUES (?, ?, ?, ?, ?, 'anthropic', 'claude', ?, 1, ?, ?)`,
					model.NewUUIDv7(), fx.factoryID, fx.agentID, issueID, rid, weightedTokens, createdAt, createdAt,
				)
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("seed restart run: %v", err)
		}
		return rid
	}

	issue1 := fx.seedIssue(t, "unattended-restarts", model.IssueInProgress)
	base := clockMS.Load()
	for i := range 11 {
		seedRestartRun(issue1, base-int64(11-i)*60_000, 1000)
	}
	cand1 := seedRestartRun(issue1, base, 0)
	dec, err := limiter.Evaluate(ctx, fx.factoryID, issue1, cand1, base)
	if err != nil || dec.Exceeded {
		t.Fatalf("11 restarts should not exceed 12/6h cap: dec=%+v err=%v", dec, err)
	}

	seedRestartRun(issue1, base-5000, 1000)
	cand2 := seedRestartRun(issue1, base+100, 0)
	dec, err = limiter.Evaluate(ctx, fx.factoryID, issue1, cand2, base+100)
	if err != nil || !dec.Exceeded || dec.LimitKind != "restarts" || dec.WindowHours != 6 {
		t.Fatalf("12 restarts in 6h must exceed: dec=%+v err=%v", dec, err)
	}

	var status string
	if err := fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		return tx.QueryRowContext(rctx, `SELECT status FROM issues WHERE id = ?`, issue1).Scan(&status)
	}); err != nil || status != string(model.IssueBlocked) {
		t.Fatalf("expected issue blocked on unattended halt, status=%s err=%v", status, err)
	}

	later := base + UnattendedLongWindowMS + 60_000
	decLater, err := limiter.Evaluate(ctx, fx.factoryID, issue1, cand2, later)
	if err != nil || !decLater.Exceeded {
		t.Fatalf("durable halt must persist past 24h until human acts: dec=%+v err=%v", decLater, err)
	}

	if err := RecordHumanIssueInteraction(ctx, fx.st, fx.factoryID, issue1, "human-ops", "issue.updated", later+1000); err != nil {
		t.Fatalf("record human interaction: %v", err)
	}
	decReset, err := limiter.Evaluate(ctx, fx.factoryID, issue1, cand2, later+2000)
	if err != nil || decReset.Exceeded {
		t.Fatalf("human interaction must clear unattended halt: dec=%+v err=%v", decReset, err)
	}

	issueTok := fx.seedIssue(t, "unattended-tokens", model.IssueInProgress)
	for i := range 4 {
		seedRestartRun(issueTok, base-int64(4-i)*60_000, 2_500_000)
	}
	candTok := seedRestartRun(issueTok, base+10, 0)
	decTok, err := limiter.Evaluate(ctx, fx.factoryID, issueTok, candTok, base+10)
	if err != nil || !decTok.Exceeded || decTok.LimitKind != "restart_tokens" || decTok.Tokens < 10_000_000 {
		t.Fatalf("4 restarts with 10M tokens must trigger restart_tokens halt: dec=%+v err=%v", decTok, err)
	}

	issueRuns := fx.seedIssue(t, "unattended-runs-6h", model.IssueInProgress)
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		for i := range 40 {
			ts := base - int64(40-i)*30_000
			if _, err := tx.ExecContext(
				wctx,
				`INSERT INTO stage_runs (
				     id, factory_id, agent_id, issue_id, status, started_at_ms, finished_at_ms, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, ?, 'succeeded', ?, ?, ?, ?)`,
				model.NewUUIDv7(), fx.factoryID, fx.agentID, issueRuns, ts, ts+500, ts, ts+500,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed 40 runs: %v", err)
	}
	candRuns := fx.seedStageRun(t, fx.agentID, issueRuns, model.StageRunQueued, base+50)
	decRuns, err := limiter.Evaluate(ctx, fx.factoryID, issueRuns, candRuns, base+50)
	if err != nil || !decRuns.Exceeded || decRuns.LimitKind != "runs" || decRuns.WindowHours != 6 {
		t.Fatalf("40 runs in 6h must exceed: dec=%+v err=%v", decRuns, err)
	}
}

func TestLayer2AutomaticRunBrakeStateMachineAndHumanBypass(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()
	var clockMS atomic.Int64
	clockMS.Store(1_700_000_000_000)
	brake := NewAutomaticBrakeController(fx.st, func() int64 { return clockMS.Load() })

	t0 := clockMS.Load()
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		for i := range 10 {
			ts := t0 - int64(12-i)*10_000
			if _, err := tx.ExecContext(
				wctx,
				`INSERT INTO stage_runs (
				     id, factory_id, agent_id, status, error_code, finished_at_ms, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, 'failed', 'workspace_prepare_failed', ?, ?, ?)`,
				model.NewUUIDv7(), fx.factoryID, fx.agentID, ts, ts-500, ts,
			); err != nil {
				return err
			}
		}
		for i := range 2 {
			ts := t0 - int64(2-i)*5_000
			if _, err := tx.ExecContext(
				wctx,
				`INSERT INTO stage_runs (
				     id, factory_id, agent_id, status, started_at_ms, finished_at_ms, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, 'succeeded', ?, ?, ?, ?)`,
				model.NewUUIDv7(), fx.factoryID, fx.agentID, ts-500, ts, ts-500, ts,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed 12 runs with 83%% failure: %v", err)
	}

	st, err := brake.Refresh(ctx, fx.factoryID, t0)
	if err != nil || st.State != model.BrakeOpen {
		t.Fatalf("10/12 pre-start failures must open brake: st=%+v err=%v", st, err)
	}

	humanRun := model.NewUUIDv7()
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (
			     id, factory_id, agent_id, status, requested_by_user, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, 'queued', 1, ?, ?)`,
			humanRun, fx.factoryID, fx.agentID, t0+1000, t0+1000,
		)
		return err
	}); err != nil {
		t.Fatalf("seed human run: %v", err)
	}
	hDec, err := brake.ReserveAutomaticStart(ctx, fx.factoryID, humanRun, t0+1000)
	if err != nil || hDec.Held || !hDec.Bypassed {
		t.Fatalf("human-initiated run must always bypass open brake: dec=%+v err=%v", hDec, err)
	}

	autoEarly := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, t0+10_000)
	decEarly, err := brake.ReserveAutomaticStart(ctx, fx.factoryID, autoEarly, t0+10_000)
	if err != nil || !decEarly.Held || decEarly.State != model.BrakeOpen {
		t.Fatalf("automatic run before 60s probe window must be held: dec=%+v err=%v", decEarly, err)
	}

	tProbe1 := t0 + BrakeProbeIntervalMS
	probe1 := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, tProbe1)
	decP1, err := brake.ReserveAutomaticStart(ctx, fx.factoryID, probe1, tProbe1)
	if err != nil || decP1.Held {
		t.Fatalf("first probe at +60s must be admitted: dec=%+v err=%v", decP1, err)
	}
	autoCompete := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, tProbe1+100)
	decComp, err := brake.ReserveAutomaticStart(ctx, fx.factoryID, autoCompete, tProbe1+100)
	if err != nil || !decComp.Held {
		t.Fatalf("competing automatic run during probe window must be held: dec=%+v err=%v", decComp, err)
	}
	stAfterP1, err := brake.RecordProbeOutcome(ctx, fx.factoryID, probe1, true, tProbe1+5000)
	if err != nil || stAfterP1.State != model.BrakeOpen || stAfterP1.ProbeSuccesses != 1 {
		t.Fatalf("1 healthy probe should keep open with probe_successes=1: st=%+v err=%v", stAfterP1, err)
	}

	tProbe2 := tProbe1 + BrakeProbeIntervalMS
	probe2 := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, tProbe2)
	decP2, err := brake.ReserveAutomaticStart(ctx, fx.factoryID, probe2, tProbe2)
	if err != nil || decP2.Held {
		t.Fatalf("second probe at +120s must be admitted: dec=%+v err=%v", decP2, err)
	}
	stHalf, err := brake.RecordProbeOutcome(ctx, fx.factoryID, probe2, true, tProbe2+5000)
	if err != nil || stHalf.State != model.BrakeHalfOpen {
		t.Fatalf("2 healthy probes must enter half_open: st=%+v err=%v", stHalf, err)
	}

	halfStart := stHalf.StateChangedAt
	for step := range BrakeReleaseSteps {
		wantRate := 2 << step
		if RampRateForStep(step) != wantRate {
			t.Fatalf("RampRateForStep(%d) = %d, want %d", step, RampRateForStep(step), wantRate)
		}
		if step < 2 {
			ts := halfStart + int64(step)*BrakeReleaseIntervalMS + 100
			for j := range wantRate {
				rID := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, ts+int64(j))
				d, err := brake.ReserveAutomaticStart(ctx, fx.factoryID, rID, ts+int64(j))
				if err != nil || d.Held || d.RampRate != wantRate {
					t.Fatalf("step %d slot %d/%d should admit: dec=%+v err=%v", step, j+1, wantRate, d, err)
				}
			}
			extra := fx.seedStageRun(t, fx.agentID, "", model.StageRunQueued, ts+500)
			dExtra, err := brake.ReserveAutomaticStart(ctx, fx.factoryID, extra, ts+500)
			if err != nil || !dExtra.Held {
				t.Fatalf("step %d exceeding rate %d must hold: dec=%+v err=%v", step, wantRate, dExtra, err)
			}
		}
	}

	tClosed := halfStart + int64(BrakeReleaseSteps)*BrakeReleaseIntervalMS + 100
	stClosed, err := brake.Refresh(ctx, fx.factoryID, tClosed)
	if err != nil || stClosed.State != model.BrakeClosed {
		t.Fatalf("completing 6 ramp steps must restore closed: st=%+v err=%v", stClosed, err)
	}

	tRefuse := tClosed + 10_000
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		for i := range 5 {
			ts := tRefuse + int64(i)*1000
			if _, err := tx.ExecContext(
				wctx,
				`INSERT INTO stage_runs (
				     id, factory_id, agent_id, status, error_code, finished_at_ms, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, 'failed', 'dispatch_rejected', ?, ?, ?)`,
				model.NewUUIDv7(), fx.factoryID, fx.agentID, ts, ts-100, ts,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed 5 dispatch rejects: %v", err)
	}
	stRefused, err := brake.Refresh(ctx, fx.factoryID, tRefuse+6000)
	if err != nil || stRefused.State != model.BrakeOpen {
		t.Fatalf("5 consecutive dispatch rejects must open brake: st=%+v err=%v", stRefused, err)
	}
}

func TestLayer3IssueRewakeThrottle(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()
	base := int64(1_700_000_000_000)
	throttler := NewIssueRewakeThrottler(fx.st, func() int64 { return base })
	issueID := fx.seedIssue(t, "rewake-loop-issue", model.IssueInProgress)

	addNoProgress := func(finMS int64, commitSHA string) {
		if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
			_, err := tx.ExecContext(
				wctx,
				`INSERT INTO stage_runs (
				     id, factory_id, agent_id, issue_id, status, git_commit_sha,
				     started_at_ms, finished_at_ms, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, ?, 'succeeded', ?, ?, ?, ?, ?)`,
				model.NewUUIDv7(), fx.factoryID, fx.agentID, issueID, nullStr(commitSHA),
				finMS-1000, finMS, finMS-1000, finMS,
			)
			return err
		}); err != nil {
			t.Fatalf("seed run: %v", err)
		}
	}

	addNoProgress(base+1000, "")
	d1, err := throttler.EvaluateRewake(ctx, fx.factoryID, fx.agentID, issueID, base+2000)
	if err != nil || d1.Throttled || d1.Streak != 1 {
		t.Fatalf("1 no-progress run should not throttle: %+v err=%v", d1, err)
	}

	addNoProgress(base+5000, "")
	d2, err := throttler.EvaluateRewake(ctx, fx.factoryID, fx.agentID, issueID, base+6000)
	if err != nil || !d2.Throttled || d2.BackoffMS != 120_000 {
		t.Fatalf("2 no-progress runs must apply 120s backoff: %+v err=%v", d2, err)
	}

	for i := range 5 {
		addNoProgress(base+10_000+int64(i)*1000, "")
	}
	dCap, err := throttler.EvaluateRewake(ctx, fx.factoryID, fx.agentID, issueID, base+20_000)
	if err != nil || !dCap.Throttled || dCap.BackoffMS != 1_800_000 {
		t.Fatalf("streak backoff must cap at 1800s: %+v err=%v", dCap, err)
	}

	dAfter, err := throttler.EvaluateRewake(ctx, fx.factoryID, fx.agentID, issueID, dCap.NextAllowedMS+1)
	if err != nil || dAfter.Throttled {
		t.Fatalf("rewake after backoff deadline should be allowed: %+v err=%v", dAfter, err)
	}

	if err := RecordHumanIssueInteraction(ctx, fx.st, fx.factoryID, issueID, "human-bob", "issue.updated", base+25_000); err != nil {
		t.Fatalf("human interaction: %v", err)
	}
	dReset, err := throttler.EvaluateRewake(ctx, fx.factoryID, fx.agentID, issueID, base+26_000)
	if err != nil || dReset.Throttled || dReset.Streak != 0 {
		t.Fatalf("human interaction must immediately reset throttle: %+v err=%v", dReset, err)
	}
}

func TestLayer4SilenceWatchdogExcludesWaitingHuman24h(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()
	t0 := int64(1_700_000_000_000)
	t24h := t0 + 24*60*60*1000
	wd := NewSilenceWatchdog(fx.st, SilenceWatchdogConfig{}, func() int64 { return t24h })

	waitingHumanID := fx.seedStageRun(t, fx.agentID, "", model.StageRunWaitingHuman, t0)
	waitingGateID := fx.seedStageRun(t, fx.agentID, "", model.StageRunWaitingGate, t0)
	silentRunningID := model.NewUUIDv7()
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (
			     id, factory_id, agent_id, status, started_at_ms, process_started_at_ms,
			     last_output_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, 'running', ?, ?, ?, ?, ?)`,
			silentRunningID, fx.factoryID, fx.agentID, t24h-20*60_000, t24h-20*60_000, t24h-16*60_000, t24h-20*60_000, t24h-16*60_000,
		)
		return err
	}); err != nil {
		t.Fatalf("seed silent running stage: %v", err)
	}

	findings, err := wd.ScanSilentRuns(ctx, fx.factoryID, t24h)
	if err != nil {
		t.Fatalf("ScanSilentRuns: %v", err)
	}
	if len(findings) != 1 || findings[0].RunID != silentRunningID || findings[0].Severity != "critical" {
		t.Fatalf("expected only silentRunningID (never waiting_human/waiting_gate after 24h), got %+v", findings)
	}

	if _, err := wd.RecordDecision(ctx, WatchdogDecisionRequest{
		FactoryID:      fx.factoryID,
		RunID:          silentRunningID,
		Decision:       "continue_snooze",
		SnoozedUntilMS: t24h + 60_000,
		Actor:          "human-ops",
		NowMS:          t24h,
	}); err != nil {
		t.Fatalf("record snooze: %v", err)
	}
	snoozed, err := wd.ScanSilentRuns(ctx, fx.factoryID, t24h+30_000)
	if err != nil || len(snoozed) != 0 {
		t.Fatalf("snoozed run should not alert before snooze expires: %+v err=%v", snoozed, err)
	}

	if _, err := wd.RecordDecision(ctx, WatchdogDecisionRequest{
		FactoryID: fx.factoryID,
		RunID:     waitingHumanID,
		Decision:  "terminate",
		Actor:     "system",
		NowMS:     t24h + 65_000,
	}); err != nil {
		t.Fatalf("record decision on waiting_human: %v", err)
	}
	if _, err := wd.RecordDecision(ctx, WatchdogDecisionRequest{
		FactoryID: fx.factoryID,
		RunID:     silentRunningID,
		Decision:  "terminate",
		Actor:     "human-ops",
		Reason:    "hung worker",
		NowMS:     t24h + 65_000,
	}); err != nil {
		t.Fatalf("terminate silent running: %v", err)
	}

	var whStatus, wgStatus, runStatus string
	if err := fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		if err := tx.QueryRowContext(rctx, `SELECT status FROM stage_runs WHERE id = ?`, waitingHumanID).Scan(&whStatus); err != nil {
			return err
		}
		if err := tx.QueryRowContext(rctx, `SELECT status FROM stage_runs WHERE id = ?`, waitingGateID).Scan(&wgStatus); err != nil {
			return err
		}
		return tx.QueryRowContext(rctx, `SELECT status FROM stage_runs WHERE id = ?`, silentRunningID).Scan(&runStatus)
	}); err != nil {
		t.Fatalf("read statuses after watchdog decisions: %v", err)
	}
	if whStatus != string(model.StageRunWaitingHuman) || wgStatus != string(model.StageRunWaitingGate) {
		t.Fatalf("waiting_human/waiting_gate must never be killed by watchdog: wh=%s wg=%s", whStatus, wgStatus)
	}
	if runStatus != string(model.StageRunTimedOut) {
		t.Fatalf("terminated silent running stage status = %s, want timed_out", runStatus)
	}
}

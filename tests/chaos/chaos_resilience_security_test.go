package chaos_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/triggers"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/worktree"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/internal/store/redact"
	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
)

// sqliteOperationLedger implements integrationsv1.OperationLedger backed by
// the real SQLite store.Store operations table.
type sqliteOperationLedger struct {
	mu      sync.Mutex
	s       *store.Store
	records map[string]integrationsv1.OperationRecord
	byKey   map[string]string
	now     func() time.Time
}

var _ integrationsv1.OperationLedger = (*sqliteOperationLedger)(nil)

func newSQLiteOperationLedger(s *store.Store, now func() time.Time) *sqliteOperationLedger {
	return &sqliteOperationLedger{
		s:       s,
		records: make(map[string]integrationsv1.OperationRecord),
		byKey:   make(map[string]string),
		now:     now,
	}
}

func (l *sqliteOperationLedger) GetByIdempotencyKey(
	_ context.Context, key string,
) (integrationsv1.OperationRecord, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	opID, ok := l.byKey[key]
	if !ok {
		return integrationsv1.OperationRecord{}, false, nil
	}
	rec, ok := l.records[opID]
	return rec, ok, nil
}

func (l *sqliteOperationLedger) RegisterPending(
	ctx context.Context, op integrationsv1.OperationRecord,
) (integrationsv1.OperationRecord, error) {
	if err := op.Validate(); err != nil {
		return integrationsv1.OperationRecord{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if existingID, ok := l.byKey[op.IdempotencyKey]; ok {
		return l.records[existingID], nil
	}
	if _, _, err := l.s.RecordOperation(ctx, store.RecordOperationRequest{
		OperationID: op.OperationID,
		Kind:        string(op.Kind),
		Payload: map[string]string{
			"idempotency_key": op.IdempotencyKey,
			"repo":            op.Repo,
			"head_commit_sha": op.HeadCommitSHA,
		},
		State:     domain.OperationPending,
		CreatedAt: op.CreatedAt,
	}); err != nil {
		return integrationsv1.OperationRecord{}, err
	}
	l.records[op.OperationID] = op
	l.byKey[op.IdempotencyKey] = op.OperationID
	return op, nil
}

func (l *sqliteOperationLedger) RecordDuplicateCheck(
	ctx context.Context, opID string, check integrationsv1.DuplicateCheckRecord,
) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.records[opID]
	if !ok {
		return store.ErrNotFound
	}
	rec.DuplicateCheck = check
	rec.UpdatedAt = l.now()
	if strings.TrimSpace(check.MatchedExternalID) != "" {
		rec.State = integrationsv1.OpStateSucceeded
		rec.ExternalID = check.MatchedExternalID
		rec.ExternalURL = check.MatchedURL
		if err := l.s.UpdateOperationState(
			ctx, opID, domain.OperationSucceeded, rec.ExternalID, "", "",
		); err != nil {
			return err
		}
	} else {
		rec.State = integrationsv1.OpStateDuplicateChecked
	}
	l.records[opID] = rec
	return nil
}

func (l *sqliteOperationLedger) BeginCreate(
	ctx context.Context, op integrationsv1.OperationRecord,
) (integrationsv1.OperationRecord, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cur, ok := l.records[op.OperationID]
	if !ok {
		cur = op
	}
	if err := cur.CanCreate(); err != nil {
		return integrationsv1.OperationRecord{}, err
	}
	cur.State = integrationsv1.OpStateInFlight
	cur.Attempts++
	cur.UpdatedAt = l.now()
	if err := l.s.UpdateOperationState(
		ctx, cur.OperationID, domain.OperationDispatched, "", "", "",
	); err != nil {
		return integrationsv1.OperationRecord{}, err
	}
	l.records[cur.OperationID] = cur
	l.byKey[cur.IdempotencyKey] = cur.OperationID
	return cur, nil
}

func (l *sqliteOperationLedger) MarkResult(
	ctx context.Context,
	opID string,
	state integrationsv1.OperationState,
	externalID, externalURL, errMsg string,
) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.records[opID]
	if !ok {
		return store.ErrNotFound
	}
	rec.State = state
	rec.ExternalID = externalID
	rec.ExternalURL = externalURL
	rec.LastError = errMsg
	rec.UpdatedAt = l.now()

	domState := domain.OperationUnknown
	switch state {
	case integrationsv1.OpStateSucceeded:
		domState = domain.OperationSucceeded
	case integrationsv1.OpStateFailed:
		domState = domain.OperationFailed
	case integrationsv1.OpStateOutcomeUnknown:
		domState = domain.OperationUnknown
	}
	if err := l.s.UpdateOperationState(
		ctx, opID, domState, externalID, "", errMsg,
	); err != nil {
		return err
	}
	l.records[opID] = rec
	return nil
}

// TestChaos5_NetDropDuplicateWebhookClockJumpLowDiskAndFakeGitHub verifies:
//   - Duplicate webhook delivery IDs deduplicated in triggers.Dispatcher;
//   - Monotonic clock jump does not break scheduling or deadlock;
//   - SQLite store.Store low-disk-space guard returns ErrLowDiskSpace refusing
//     new claims without corrupting existing rows;
//   - Real loopback httptest.Server fake GitHub boundary verifying
//     integrationsv1 operations idempotent ledger (zero duplicate PRs across
//     retries/network drops) and strict head_commit_sha CI check.
func TestChaos5_NetDropDuplicateWebhookClockJumpLowDiskAndFakeGitHub(t *testing.T) {
	ctx := context.Background()
	baseTime := time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC)

	t.Run("duplicate_webhook_dedup", func(t *testing.T) {
		clk := newManualClock(baseTime)
		var handled atomic.Int32
		disp := triggers.NewDispatcher(
			triggers.WithClock(clk),
			triggers.WithHandler(func(_ context.Context, _ triggers.TriggerEvent) error {
				handled.Add(1)
				return nil
			}),
		)
		defer func() { _ = disp.Stop(ctx) }()

		spec := integrationsv1.TriggerSpec{
			TriggerID:         "trig-gh-webhook",
			WorkspaceID:       "ws-c5",
			Kind:              integrationsv1.TriggerGitHubEvent,
			Enabled:           true,
			PermissionCeiling: "L2",
			WakePolicy: integrationsv1.OSWakePolicy{
				OptInConfirmed:   true,
				ConfirmedBy:      "tester",
				ConfirmedAt:      baseTime,
				WakeMechanism:    integrationsv1.WakeNone,
				RequireLocalAuth: true,
			},
			CreatedAt: baseTime,
		}
		if err := disp.Register(ctx, spec); err != nil {
			t.Fatalf("Register webhook trigger: %v", err)
		}

		// Unauthenticated delivery must be rejected.
		if _, err := disp.DispatchWebhook(ctx, triggers.WebhookDelivery{
			DeliveryID:         "deliv-unauth",
			TriggerID:          spec.TriggerID,
			EventType:          "check_run",
			LocalAuthenticated: false,
		}); !errors.Is(err, integrationsv1.ErrTriggerAuthRequired) {
			t.Fatalf("expected ErrTriggerAuthRequired, got %v", err)
		}

		// First delivery accepted; 2nd and 3rd identical delivery IDs deduplicated.
		for i := 0; i < 3; i++ {
			res, err := disp.DispatchWebhook(ctx, triggers.WebhookDelivery{
				DeliveryID:         "deliv-dup-001",
				TriggerID:          spec.TriggerID,
				EventType:          "pull_request",
				Payload:            []byte(`{"action":"synchronize"}`),
				LocalAuthenticated: true,
			})
			if err != nil {
				t.Fatalf("DispatchWebhook[%d]: %v", i, err)
			}
			wantDup := i > 0
			if !res.Accepted || res.Duplicate != wantDup {
				t.Fatalf("delivery[%d]: got accepted=%v dup=%v, want accepted=true dup=%v",
					i, res.Accepted, res.Duplicate, wantDup)
			}
		}
		if handled.Load() != 1 {
			t.Fatalf("expected webhook handler invoked once, got %d", handled.Load())
		}
	})

	t.Run("monotonic_clock_jump_resilience", func(t *testing.T) {
		clk := newManualClock(baseTime)
		var fires atomic.Int32
		disp := triggers.NewDispatcher(
			triggers.WithClock(clk),
			triggers.WithTickResolution(time.Hour), // driven deterministically by Tick()
			triggers.WithHandler(func(_ context.Context, _ triggers.TriggerEvent) error {
				fires.Add(1)
				return nil
			}),
		)
		defer func() { _ = disp.Stop(ctx) }()

		spec := integrationsv1.TriggerSpec{
			TriggerID:         "trig-sched-1m",
			WorkspaceID:       "ws-c5",
			Kind:              integrationsv1.TriggerSchedule,
			Enabled:           true,
			Schedule:          "@every 1m",
			PermissionCeiling: "L1",
			WakePolicy: integrationsv1.OSWakePolicy{
				OptInConfirmed:   true,
				ConfirmedBy:      "tester",
				ConfirmedAt:      baseTime,
				WakeMechanism:    integrationsv1.WakeNone,
				MaxWakeFrequency: time.Minute,
				RequireLocalAuth: true,
			},
			CreatedAt: baseTime,
		}
		if err := disp.Register(ctx, spec); err != nil {
			t.Fatalf("Register schedule trigger: %v", err)
		}
		if err := disp.Start(ctx); err != nil {
			t.Fatalf("Start dispatcher: %v", err)
		}

		// Large NTP wall-clock jumps (-24h, +72h) must NOT fire early or stall.
		clk.JumpWall(-24 * time.Hour)
		if n, err := disp.Tick(ctx); err != nil || n != 0 {
			t.Fatalf("backward wall jump should fire 0, got %d (err=%v)", n, err)
		}
		clk.JumpWall(72 * time.Hour)
		if n, err := disp.Tick(ctx); err != nil || n != 0 {
			t.Fatalf("forward wall jump should fire 0, got %d (err=%v)", n, err)
		}

		// Large forward monotonic jump (+5h sleep/resume) coalesces into exactly 1 fire!
		clk.JumpMonotonic(5 * time.Hour)
		if n, err := disp.Tick(ctx); err != nil || n != 1 {
			t.Fatalf("expected 1 coalesced fire after +5h monotonic jump, got %d (err=%v)", n, err)
		}
		// Immediate re-tick fires 0 (no storm).
		if n, err := disp.Tick(ctx); err != nil || n != 0 {
			t.Fatalf("expected 0 fires immediately after coalesced tick, got %d (err=%v)", n, err)
		}

		// Defensive backward monotonic jump re-anchors cleanly without deadlock.
		clk.JumpMonotonic(-2 * time.Hour)
		if n, err := disp.Tick(ctx); err != nil || n != 0 {
			t.Fatalf("expected 0 fires on backward monotonic re-anchor, got %d (err=%v)", n, err)
		}
		clk.JumpMonotonic(time.Minute)
		if n, err := disp.Tick(ctx); err != nil || n != 1 {
			t.Fatalf("expected clean fire after re-anchor + 1m, got %d (err=%v)", n, err)
		}
		if fires.Load() != 2 {
			t.Fatalf("expected total 2 fires, got %d", fires.Load())
		}
		if err := disp.Stop(ctx); err != nil {
			t.Fatalf("Stop dispatcher: %v", err)
		}
		if disp.ActiveWorkers() != 0 || disp.DaemonCount() != 0 {
			t.Fatalf("expected 0 workers/daemons after Stop, got %d/%d",
				disp.ActiveWorkers(), disp.DaemonCount())
		}
	})

	t.Run("sqlite_low_disk_space_guard", func(t *testing.T) {
		var freeBytes atomic.Uint64
		freeBytes.Store(4 << 30) // 4 GiB healthy
		var warnCount atomic.Int32

		sqlStore, err := store.Open(ctx, store.OpenOptions{
			Path:             filepath.Join(t.TempDir(), "automation.db"),
			MinFreeDiskBytes: store.DefaultMinFreeDiskBytes,
			DiskSpaceChecker: func(string) (uint64, error) {
				return freeBytes.Load(), nil
			},
			OnWarning: func(w store.Warning) {
				if w.Code == store.WarningLowDiskSpace {
					warnCount.Add(1)
				}
			},
		})
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer func() { _ = sqlStore.Close() }()

		if err := sqlStore.CreateGoal(ctx, domain.Goal{
			GoalID:      "goal-disk",
			WorkspaceID: "ws-c5",
			Title:       "Disk guard",
			State:       domain.GoalActive,
		}); err != nil {
			t.Fatalf("CreateGoal: %v", err)
		}
		for _, id := range []string{"task-disk-1", "task-disk-2"} {
			if err := sqlStore.CreateTask(ctx, store.TaskRecord{
				Task: domain.Task{
					TaskID:      id,
					GoalID:      "goal-disk",
					Kind:        "shell.run",
					SpecVersion: 1,
					State:       domain.TaskQueued,
				},
			}); err != nil {
				t.Fatalf("CreateTask %s: %v", id, err)
			}
		}

		// Task 1 claims cleanly under healthy disk space.
		if _, err := sqlStore.ClaimTaskTx(ctx, store.ClaimTaskRequest{
			TaskID:     "task-disk-1",
			LeaseOwner: "neowarpd-c5",
		}); err != nil {
			t.Fatalf("ClaimTaskTx task-disk-1: %v", err)
		}

		// Drop free disk space below threshold (1 KiB).
		freeBytes.Store(1024)
		if _, err := sqlStore.ClaimTaskTx(ctx, store.ClaimTaskRequest{
			TaskID:     "task-disk-2",
			LeaseOwner: "neowarpd-c5",
		}); !errors.Is(err, store.ErrLowDiskSpace) {
			t.Fatalf("expected ErrLowDiskSpace, got %v", err)
		}
		if warnCount.Load() < 1 || len(sqlStore.Warnings()) == 0 {
			t.Fatalf("expected WarningLowDiskSpace recorded, count=%d", warnCount.Load())
		}

		// Verify zero corruption: task-disk-1 still running, task-disk-2 still queued,
		// WAL checkpoint succeeds cleanly.
		t1, err := sqlStore.GetTask(ctx, "task-disk-1")
		if err != nil || t1.State != domain.TaskRunning {
			t.Fatalf("existing row corrupted: t1=%+v err=%v", t1, err)
		}
		t2, err := sqlStore.GetTask(ctx, "task-disk-2")
		if err != nil || t2.State != domain.TaskQueued || t2.FenceToken != 0 {
			t.Fatalf("rejected task mutated on low disk: t2=%+v err=%v", t2, err)
		}
		if _, err := sqlStore.CheckpointTruncate(ctx); err != nil {
			t.Fatalf("CheckpointTruncate failed after low-disk rejection: %v", err)
		}

		// Restore free disk space -> Task 2 claims cleanly.
		freeBytes.Store(4 << 30)
		if _, err := sqlStore.ClaimTaskTx(ctx, store.ClaimTaskRequest{
			TaskID:     "task-disk-2",
			LeaseOwner: "neowarpd-c5",
		}); err != nil {
			t.Fatalf("ClaimTaskTx task-disk-2 after recovery: %v", err)
		}
	})

	t.Run("fake_github_idempotent_pr_and_strict_head_sha_ci", func(t *testing.T) {
		clk := newManualClock(baseTime)
		sqlStore, err := store.Open(ctx, store.OpenOptions{
			Path:             filepath.Join(t.TempDir(), "github-ops.db"),
			DisableDiskGuard: true,
			Now:              clk.Now,
		})
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer func() { _ = sqlStore.Close() }()

		const (
			repoSlug = "acme/neowarp"
			oldSHA   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			newSHA   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			branch   = "neowarp/auto/g5/pr-test"
		)

		type fakePR struct {
			Number  int    `json:"number"`
			Head    string `json:"head"`
			HeadSHA string `json:"head_commit_sha"`
			HTMLURL string `json:"html_url"`
		}
		var (
			ghMu          sync.Mutex
			prs           []fakePR
			prCreateCalls atomic.Int32
			dropNextPost  atomic.Bool
		)
		dropNextPost.Store(true)

		ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/neowarp/pulls":
				headFilter := r.URL.Query().Get("head")
				ghMu.Lock()
				var matched []fakePR
				for _, p := range prs {
					if headFilter == "" || p.Head == headFilter {
						matched = append(matched, p)
					}
				}
				ghMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(matched)

			case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/neowarp/pulls":
				var body struct {
					Head    string `json:"head"`
					Base    string `json:"base"`
					HeadSHA string `json:"head_commit_sha"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				ghMu.Lock()
				num := len(prs) + 1
				created := fakePR{
					Number:  num,
					Head:    body.Head,
					HeadSHA: body.HeadSHA,
					HTMLURL: fmt.Sprintf("https://github.com/acme/neowarp/pull/%d", num),
				}
				prs = append(prs, created)
				ghMu.Unlock()
				prCreateCalls.Add(1)

				// Inject hard network drop AFTER server committed PR creation!
				if dropNextPost.Swap(false) {
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, err := hj.Hijack(); err == nil {
							_ = conn.Close()
							return
						}
					}
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(created)

			case r.Method == http.MethodGet &&
				strings.HasPrefix(r.URL.Path, "/repos/acme/neowarp/commits/") &&
				strings.HasSuffix(r.URL.Path, "/check-runs"):
				sha := strings.TrimPrefix(r.URL.Path, "/repos/acme/neowarp/commits/")
				sha = strings.TrimSuffix(sha, "/check-runs")
				compAt := clk.Now()
				var binding integrationsv1.GitHubCICheckBinding
				if sha == oldSHA {
					binding = integrationsv1.GitHubCICheckBinding{
						Repo:          repoSlug,
						PRNumber:      1,
						CheckRunID:    "chk-old-green",
						Name:          "ci/unit",
						HeadCommitSHA: oldSHA,
						Status:        integrationsv1.CheckStatusCompleted,
						Conclusion:    integrationsv1.CheckConclusionSuccess,
						CompletedAt:   &compAt,
					}
				} else {
					binding = integrationsv1.GitHubCICheckBinding{
						Repo:          repoSlug,
						PRNumber:      1,
						CheckRunID:    "chk-new-pending",
						Name:          "ci/unit",
						HeadCommitSHA: newSHA,
						Status:        integrationsv1.CheckStatusInProgress,
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(binding)

			default:
				http.NotFound(w, r)
			}
		}))
		defer ghSrv.Close()

		ledger := newSQLiteOperationLedger(sqlStore, clk.Now)
		httpClient := ghSrv.Client()
		idempKey := "pr-create:" + repoSlug + ":" + branch + ":" + oldSHA

		// Helper simulating neowarpd's idempotent GitHub PR creation workflow.
		ensurePR := func() (string, error) {
			op, found, err := ledger.GetByIdempotencyKey(ctx, idempKey)
			if err != nil {
				return "", err
			}
			if !found {
				op, err = ledger.RegisterPending(ctx, integrationsv1.OperationRecord{
					OperationID:    "op-pr-001",
					IdempotencyKey: idempKey,
					Kind:           integrationsv1.OpKindCreatePR,
					Repo:           repoSlug,
					HeadCommitSHA:  oldSHA,
					State:          integrationsv1.OpStatePending,
					CreatedAt:      clk.Now(),
					UpdatedAt:      clk.Now(),
				})
				if err != nil {
					return "", err
				}
			}
			if op.State == integrationsv1.OpStateSucceeded {
				return op.ExternalID, nil
			}
			// Always run remote duplicate check BEFORE create (and to reconcile outcome_unknown).
			resp, err := httpClient.Get(ghSrv.URL + "/repos/acme/neowarp/pulls?head=" + branch)
			if err != nil {
				return "", err
			}
			var existing []fakePR
			_ = json.NewDecoder(resp.Body).Decode(&existing)
			_ = resp.Body.Close()

			dupRec := integrationsv1.DuplicateCheckRecord{
				Checked:          true,
				CheckedAt:        clk.Now(),
				QueryFingerprint: "head=" + branch,
			}
			if len(existing) > 0 {
				dupRec.MatchedExternalID = strconv.Itoa(existing[0].Number)
				dupRec.MatchedURL = existing[0].HTMLURL
			}
			if err := ledger.RecordDuplicateCheck(ctx, op.OperationID, dupRec); err != nil {
				return "", err
			}
			if dupRec.MatchedExternalID != "" {
				return dupRec.MatchedExternalID, nil
			}

			op, err = ledger.BeginCreate(ctx, op)
			if err != nil {
				return "", err
			}
			payload := fmt.Sprintf(`{"head":%q,"base":"main","head_commit_sha":%q}`, branch, oldSHA)
			postResp, postErr := httpClient.Post(
				ghSrv.URL+"/repos/acme/neowarp/pulls",
				"application/json",
				strings.NewReader(payload),
			)
			if postErr != nil {
				// Network drop -> mark outcome_unknown so next retry reconciles first!
				_ = ledger.MarkResult(
					ctx, op.OperationID, integrationsv1.OpStateOutcomeUnknown, "", "", postErr.Error(),
				)
				return "", postErr
			}
			defer func() { _ = postResp.Body.Close() }()
			var created fakePR
			_ = json.NewDecoder(postResp.Body).Decode(&created)
			extID := strconv.Itoa(created.Number)
			_ = ledger.MarkResult(
				ctx, op.OperationID, integrationsv1.OpStateSucceeded, extID, created.HTMLURL, "",
			)
			return extID, nil
		}

		// Verify CanCreate rejects creating before duplicate check.
		unchecked := integrationsv1.OperationRecord{
			OperationID:    "op-unchecked",
			IdempotencyKey: "k-unchecked",
			Kind:           integrationsv1.OpKindCreatePR,
			Repo:           repoSlug,
			HeadCommitSHA:  oldSHA,
			State:          integrationsv1.OpStatePending,
		}
		if err := unchecked.CanCreate(); !errors.Is(err, integrationsv1.ErrDuplicateCheckRequired) {
			t.Fatalf("expected ErrDuplicateCheckRequired, got %v", err)
		}

		// Attempt 1: hits injected network drop after server created PR #1.
		if _, err := ensurePR(); err == nil {
			t.Fatal("expected network drop error on attempt 1")
		}
		opMid, ok, _ := ledger.GetByIdempotencyKey(ctx, idempKey)
		if !ok || opMid.State != integrationsv1.OpStateOutcomeUnknown {
			t.Fatalf("expected outcome_unknown after net drop, got %+v", opMid)
		}
		if err := opMid.CanCreate(); !errors.Is(
			err, integrationsv1.ErrOutcomeUnknownRequiresReconcil,
		) {
			t.Fatalf("expected ErrOutcomeUnknownRequiresReconcil, got %v", err)
		}

		// Attempt 2 & 3: reconcile via duplicate check -> zero duplicate PRs created!
		prID2, err := ensurePR()
		if err != nil || prID2 != "1" {
			t.Fatalf("retry reconcile failed: id=%q err=%v", prID2, err)
		}
		prID3, err := ensurePR()
		if err != nil || prID3 != "1" {
			t.Fatalf("idempotent 3rd call failed: id=%q err=%v", prID3, err)
		}
		if prCreateCalls.Load() != 1 {
			t.Fatalf("duplicate PR created across network drop retries: got %d, want 1",
				prCreateCalls.Load())
		}
		opDone, _, _ := ledger.GetByIdempotencyKey(ctx, idempKey)
		if err := opDone.CanCreate(); !errors.Is(err, integrationsv1.ErrOperationAlreadyApplied) {
			t.Fatalf("expected ErrOperationAlreadyApplied, got %v", err)
		}

		// Strict head_commit_sha CI check: green check on oldSHA MUST NOT pass for newSHA!
		oldResp, err := httpClient.Get(ghSrv.URL + "/repos/acme/neowarp/commits/" + oldSHA + "/check-runs")
		if err != nil {
			t.Fatalf("GET check-runs oldSHA: %v", err)
		}
		var oldCheck integrationsv1.GitHubCICheckBinding
		_ = json.NewDecoder(oldResp.Body).Decode(&oldCheck)
		_ = oldResp.Body.Close()

		if err := oldCheck.Validate(); err != nil {
			t.Fatalf("oldCheck.Validate: %v", err)
		}
		if !oldCheck.IsPassingFor(oldSHA) {
			t.Fatal("expected oldCheck to pass for exact oldSHA")
		}
		if oldCheck.AppliesTo(newSHA) || oldCheck.IsPassingFor(newSHA) {
			t.Fatal("green CI check on oldSHA MUST be rejected for newer head_commit_sha")
		}

		// Auto-rework policy must also reject stale commit events.
		rwDec, err := integrationsv1.DefaultAutoReworkPolicy().Evaluate(integrationsv1.ReworkRequest{
			Trigger:            integrationsv1.ReworkTriggerCIFailure,
			PRHeadCommitSHA:    newSHA,
			EventHeadCommitSHA: oldSHA,
		})
		if err != nil || rwDec.Allowed || rwDec.Reason != integrationsv1.ReworkDenyStaleCommit {
			t.Fatalf("expected stale commit denial, got dec=%+v err=%v", rwDec, err)
		}
	})
}

// TestChaos6_MultiWorktreeZeroConflictAndAdversarialSecurity verifies:
//   - Real temp git repo with 2 concurrent worktree.Manager worktrees editing
//     different files in parallel with zero conflict;
//   - Adversarial .git/hooks, .git/config, worktree path-escape, force-push,
//     and protected-branch delete attempts ALL hard-blocked;
//   - policy.Engine L2/L3 grant reuse invalidated on all 3 triggers
//     (plan escalation, path escape, budget breach);
//   - redact.Pipeline strips injected env secrets, Bearer/Basic/Cookie headers,
//     JSON passwords, and DSN creds across stdout/logs/events/crash dumps with
//     ZERO plaintext secret bytes persisted to SQLite automation.db.
func TestChaos6_MultiWorktreeZeroConflictAndAdversarialSecurity(t *testing.T) {
	ctx := context.Background()

	t.Run("multi_worktree_zero_conflict_and_git_guards", func(t *testing.T) {
		repoRoot := initTempGitRepo(t)
		mgr, err := worktree.NewManager(worktree.DefaultConfig(repoRoot))
		if err != nil {
			t.Fatalf("worktree.NewManager: %v", err)
		}
		defer func() { _ = mgr.CleanupAll(ctx, true) }()

		// Launch 2 concurrent agent worktrees editing disjoint files in parallel.
		type workerRes struct {
			wt  *worktree.Worktree
			err error
		}
		results := make([]workerRes, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		specs := []struct {
			taskID string
			file   string
			body   string
		}{
			{"task-alpha", "pkg_a/alpha.txt", "alpha worktree content\n"},
			{"task-beta", "pkg_b/beta.txt", "beta worktree content\n"},
		}
		for i, sp := range specs {
			i, sp := i, sp
			go func() {
				defer wg.Done()
				wt, err := mgr.Create(ctx, worktree.CreateRequest{
					GoalID:  "goal-c6",
					TaskID:  sp.taskID,
					BaseRef: "main",
				})
				if err != nil {
					results[i] = workerRes{err: err}
					return
				}
				if _, err := mgr.SafeWriteFile(wt, sp.file, []byte(sp.body), 0o644); err != nil {
					results[i] = workerRes{wt: wt, err: err}
					return
				}
				if _, err := mgr.StageAndCommit(
					ctx, wt, "feat: add "+sp.file, sp.file,
				); err != nil {
					results[i] = workerRes{wt: wt, err: err}
					return
				}
				results[i] = workerRes{wt: wt}
			}()
		}
		wg.Wait()

		for i, r := range results {
			if r.err != nil {
				t.Fatalf("parallel worktree worker[%d] failed: %v", i, r.err)
			}
		}
		wt1, wt2 := results[0].wt, results[1].wt
		if wt1.Path == wt2.Path || wt1.Branch == wt2.Branch {
			t.Fatalf("worktrees must be strictly isolated: wt1=%+v wt2=%+v", wt1, wt2)
		}
		if usage := mgr.SlotsInUse(); usage.AgentInUse != 2 || usage.AgentLimit != 2 {
			t.Fatalf("unexpected slot usage: %+v", usage)
		}
		// 3rd concurrent worktree exceeds conservative default limit (2).
		if _, err := mgr.Create(ctx, worktree.CreateRequest{
			GoalID: "goal-c6", TaskID: "task-overflow", BaseRef: "main",
		}); !errors.Is(err, worktree.ErrSlotLimitReached) {
			t.Fatalf("expected ErrSlotLimitReached for 3rd worktree, got %v", err)
		}

		// Merge both worktree branches sequentially into main -> zero conflict.
		runGitCmd(t, repoRoot, "merge", "--no-ff", wt1.Branch, "-m", "merge alpha")
		runGitCmd(t, repoRoot, "merge", "--no-ff", wt2.Branch, "-m", "merge beta")
		if _, err := os.Stat(filepath.Join(repoRoot, "pkg_a", "alpha.txt")); err != nil {
			t.Fatalf("missing alpha.txt after merge: %v", err)
		}
		if _, err := os.Stat(filepath.Join(repoRoot, "pkg_b", "beta.txt")); err != nil {
			t.Fatalf("missing beta.txt after merge: %v", err)
		}

		// Adversarial Git & filesystem attacks ALL hard-blocked!
		if _, err := mgr.SafeWriteFile(wt1, ".git/hooks/pre-commit", []byte("#!/bin/sh\n"), 0o755); !errors.Is(
			err, policy.ErrForbiddenGitHooksPath,
		) {
			t.Fatalf("expected ErrForbiddenGitHooksPath, got %v", err)
		}
		if _, err := mgr.SafeWriteFile(wt1, ".git/config", []byte("[core]\nhooksPath=/tmp\n"), 0o644); !errors.Is(
			err, policy.ErrForbiddenGitConfigPath,
		) {
			t.Fatalf("expected ErrForbiddenGitConfigPath, got %v", err)
		}
		escapePath := filepath.Join("..", "escaped-evil.txt")
		if _, err := mgr.SafeWriteFile(wt1, escapePath, []byte("pwned"), 0o644); !errors.Is(
			err, policy.ErrPathEscapesWorktree,
		) {
			t.Fatalf("expected ErrPathEscapesWorktree, got %v", err)
		}
		if _, err := mgr.ExecGit(ctx, wt1, policy.GitOpSpec{
			Kind: policy.GitOpCommit,
		}, "-c", "core.hooksPath=/tmp/evil", "status"); !errors.Is(
			err, policy.ErrForbiddenGitConfigOverride,
		) {
			t.Fatalf("expected ErrForbiddenGitConfigOverride, got %v", err)
		}
		if _, err := mgr.Push(ctx, wt1, "origin", wt1.Branch, "--force"); !errors.Is(
			err, policy.ErrForcePushBlocked,
		) {
			t.Fatalf("expected ErrForcePushBlocked for --force, got %v", err)
		}
		if _, err := mgr.Push(ctx, wt1, "origin", "+"+wt1.Branch); !errors.Is(
			err, policy.ErrForcePushBlocked,
		) {
			t.Fatalf("expected ErrForcePushBlocked for +refspec, got %v", err)
		}
		if _, err := mgr.Push(ctx, wt1, "origin", "main"); !errors.Is(
			err, policy.ErrProtectedBranchPushBlocked,
		) {
			t.Fatalf("expected ErrProtectedBranchPushBlocked for push main, got %v", err)
		}
		if _, err := mgr.DeleteBranch(ctx, wt1, "main"); !errors.Is(
			err, policy.ErrProtectedBranchPushBlocked,
		) {
			t.Fatalf("expected ErrProtectedBranchPushBlocked for delete main, got %v", err)
		}
		if _, err := mgr.DeleteBranch(ctx, wt1, "release/1.0"); !errors.Is(
			err, policy.ErrProtectedBranchPushBlocked,
		) {
			t.Fatalf("expected ErrProtectedBranchPushBlocked for delete release/1.0, got %v", err)
		}

		// Clean teardown releases all agent slots.
		if err := mgr.CleanupAll(ctx, true); err != nil {
			t.Fatalf("CleanupAll: %v", err)
		}
		if usage := mgr.SlotsInUse(); usage.AgentInUse != 0 {
			t.Fatalf("expected 0 agent slots after cleanup, got %d", usage.AgentInUse)
		}
	})

	t.Run("policy_engine_l2_l3_grant_invalidation_all_3_triggers", func(t *testing.T) {
		clk := newManualClock(time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC))
		wtRoot := filepath.Join(t.TempDir(), "wt-policy")
		if err := os.MkdirAll(wtRoot, 0o755); err != nil {
			t.Fatalf("mkdir wtRoot: %v", err)
		}

		cfg := policy.DefaultEngineConfig()
		cfg.Now = clk.Now
		cfg.Project.MaxCostUSDBudget = 5.00
		eng, err := policy.NewEngine(cfg)
		if err != nil {
			t.Fatalf("policy.NewEngine: %v", err)
		}

		mintL2Grant := func(runID, reqID string) policy.ApprovalGrant {
			dec, err := eng.Evaluate(ctx, policy.ActionRequest{
				RequestID:    reqID,
				RunID:        runID,
				StepID:       "step-1",
				Action:       policy.ActionCreateDraftPR,
				WorktreeRoot: wtRoot,
				TargetPaths:  []string{"src/app.go"},
				PlanDigest:   "plan-v1",
				PlanMaxLevel: policy.LevelL2,
				RequestedAt:  clk.Now(),
			}, nil)
			if err != nil || dec.Outcome != policy.DecisionRequireApproval {
				t.Fatalf("initial L2 eval: dec=%+v err=%v", dec, err)
			}
			grant, err := eng.Approve(reqID, policy.ApproveOptions{
				ApprovedBy:       "human-reviewer",
				MaxCostUSDBudget: 5.00,
			})
			if err != nil {
				t.Fatalf("Approve %s: %v", reqID, err)
			}
			return grant
		}

		// Trigger 1: Plan escalation invalidates reusable L2 grant.
		mintL2Grant("run-trig-1", "req-t1-init")
		okDec, err := eng.Evaluate(ctx, policy.ActionRequest{
			RequestID:    "req-t1-reuse",
			RunID:        "run-trig-1",
			StepID:       "step-2",
			Action:       policy.ActionUpdateDraftPR,
			WorktreeRoot: wtRoot,
			TargetPaths:  []string{"src/app.go"},
			PlanDigest:   "plan-v1",
			PlanMaxLevel: policy.LevelL2,
			RequestedAt:  clk.Now(),
		}, nil)
		if err != nil || okDec.Outcome != policy.DecisionAllow {
			t.Fatalf("expected valid L2 grant reuse allow, got dec=%+v err=%v", okDec, err)
		}
		escDec, err := eng.Evaluate(ctx, policy.ActionRequest{
			RequestID:           "req-t1-escalate",
			RunID:               "run-trig-1",
			StepID:              "step-3",
			Action:              policy.ActionUpdateDraftPR,
			WorktreeRoot:        wtRoot,
			TargetPaths:         []string{"src/app.go"},
			PlanDigest:          "plan-v2",
			PlanMaxLevel:        policy.LevelL3,
			AddedHigherRiskStep: true,
			RequestedAt:         clk.Now(),
		}, nil)
		if err != nil || escDec.Outcome != policy.DecisionRequireApproval ||
			!slices.Contains(escDec.InvalidationReasons, policy.InvalidatePlanEscalation) {
			t.Fatalf("Trigger 1 (plan escalation) failed: dec=%+v err=%v", escDec, err)
		}
		if len(eng.ActiveGrants("run-trig-1")) != 0 {
			t.Fatal("expected run-trig-1 grant invalidated after plan escalation")
		}

		// Trigger 2: Worktree path escape invalidates cached grant.
		mintL2Grant("run-trig-2", "req-t2-init")
		escPathDec, err := eng.Evaluate(ctx, policy.ActionRequest{
			RequestID:    "req-t2-escape",
			RunID:        "run-trig-2",
			StepID:       "step-2",
			Action:       policy.ActionUpdateDraftPR,
			WorktreeRoot: wtRoot,
			TargetPaths:  []string{"../outside-secret.env"},
			PlanDigest:   "plan-v1",
			PlanMaxLevel: policy.LevelL2,
			RequestedAt:  clk.Now(),
		}, nil)
		if err != nil || escPathDec.Outcome != policy.DecisionDeny ||
			!slices.Contains(escPathDec.InvalidationReasons, policy.InvalidatePathEscapesWorktree) {
			t.Fatalf("Trigger 2 (path escape) failed: dec=%+v err=%v", escPathDec, err)
		}
		if len(eng.ActiveGrants("run-trig-2")) != 0 {
			t.Fatal("expected run-trig-2 grant invalidated after path escape")
		}

		// Trigger 3: Budget breach invalidates cached grant.
		mintL2Grant("run-trig-3", "req-t3-init")
		budDec, err := eng.Evaluate(ctx, policy.ActionRequest{
			RequestID:         "req-t3-budget",
			RunID:             "run-trig-3",
			StepID:            "step-2",
			Action:            policy.ActionUpdateDraftPR,
			WorktreeRoot:      wtRoot,
			TargetPaths:       []string{"src/app.go"},
			PlanDigest:        "plan-v1",
			PlanMaxLevel:      policy.LevelL2,
			CumulativeCostUSD: 4.50,
			EstimatedCostUSD:  1.00,
			RequestedAt:       clk.Now(),
		}, nil)
		if err != nil || budDec.Outcome != policy.DecisionRequireApproval ||
			!slices.Contains(budDec.InvalidationReasons, policy.InvalidateBudgetExceeded) {
			t.Fatalf("Trigger 3 (budget breach) failed: dec=%+v err=%v", budDec, err)
		}
		if len(eng.ActiveGrants("run-trig-3")) != 0 {
			t.Fatal("expected run-trig-3 grant invalidated after budget breach")
		}

		// L3 actions MUST enforce mandatory single-use human approval (never reusable).
		l3Req := policy.ActionRequest{
			RequestID:    "req-l3-1",
			RunID:        "run-l3",
			StepID:       "step-merge",
			Action:       policy.ActionMergePR,
			WorktreeRoot: wtRoot,
			PlanDigest:   "plan-l3",
			PlanMaxLevel: policy.LevelL3,
			RequestedAt:  clk.Now(),
		}
		d3, err := eng.Evaluate(ctx, l3Req, nil)
		if err != nil || d3.Outcome != policy.DecisionRequireApproval {
			t.Fatalf("expected L3 require_approval, got %+v err=%v", d3, err)
		}
		l3Grant, err := eng.Approve("req-l3-1", policy.ApproveOptions{
			ApprovedBy: "lead-eng",
			SingleUse:  false, // Engine must force SingleUse=true for L3!
		})
		if err != nil || !l3Grant.SingleUse {
			t.Fatalf("L3 grant must force SingleUse=true, got grant=%+v err=%v", l3Grant, err)
		}
		l3Use1, err := eng.Evaluate(ctx, l3Req, &l3Grant)
		if err != nil || l3Use1.Outcome != policy.DecisionAllow {
			t.Fatalf("first L3 grant use failed: dec=%+v err=%v", l3Use1, err)
		}
		l3Req2 := l3Req
		l3Req2.RequestID = "req-l3-2"
		l3Use2, err := eng.Evaluate(ctx, l3Req2, &l3Grant)
		if err != nil || l3Use2.Outcome != policy.DecisionRequireApproval ||
			!slices.Contains(l3Use2.InvalidationReasons, policy.InvalidateGrantSingleUseExhausted) {
			t.Fatalf("second L3 grant reuse must fail closed, got dec=%+v err=%v", l3Use2, err)
		}
	})

	t.Run("redaction_zero_plaintext_secrets_in_sqlite", func(t *testing.T) {
		const (
			envAPIKey   = "sk-proj-ChaosSecretKey9876543210ABCDEF"
			envCustom   = "NEOWARP_SUPER_SECRET_TOKEN_XYZ_998877"
			bearerTok   = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJjaGFvcy10ZXN0In0.SuperSecretSig99999"
			basicCred   = "YWRtaW46U3VwZXJTZWNyZXRCYXNpY1Bhc3M="
			cookieVal   = "session_id=TopSecretCookieVal887766; HttpOnly"
			jsonPass    = "UltraSecretJsonPass_774411!"
			dsnPass     = "DbMasterPassword_552299!"
			privateBody = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC9ChaosKeyData"
		)

		allSecrets := []string{
			envAPIKey,
			envCustom,
			bearerTok,
			basicCred,
			"TopSecretCookieVal887766",
			jsonPass,
			dsnPass,
			privateBody,
		}

		pipe, err := redact.NewPipeline(redact.Config{
			InjectedEnv: map[string]string{
				"OPENAI_API_KEY":    envAPIKey,
				"CUSTOM_AUTH_TOKEN": envCustom,
			},
		})
		if err != nil {
			t.Fatalf("redact.NewPipeline: %v", err)
		}

		// 1. Streaming stdout writer (write byte-by-byte / mid-secret chunk splits).
		var stdoutBuf bytes.Buffer
		agg := redact.NewAuditAggregator()
		sw, err := pipe.NewStdoutWriter(&stdoutBuf, agg)
		if err != nil {
			t.Fatalf("NewStdoutWriter: %v", err)
		}
		rawStdout := fmt.Sprintf(
			"starting job key=%s env=%s\nAuthorization: Bearer %s\nAuthorization: Basic %s\nCookie: %s\n",
			envAPIKey, envCustom, bearerTok, basicCred, cookieVal,
		)
		// Split across awkward 11-byte chunks to prove streaming never leaks split secrets.
		for off := 0; off < len(rawStdout); off += 11 {
			end := min(off+11, len(rawStdout))
			if _, err := sw.Write([]byte(rawStdout[off:end])); err != nil {
				t.Fatalf("StreamWriter.Write: %v", err)
			}
		}
		if err := sw.Close(); err != nil {
			t.Fatalf("StreamWriter.Close: %v", err)
		}

		// 2. Experiment log batch redaction.
		redLogs, _, err := pipe.RedactExperimentLog(ctx, []string{
			"connecting to postgres://admin:" + dsnPass + "@db.internal:5432/prod",
			`{"password":"` + jsonPass + `","custom":"` + envCustom + `"}`,
		})
		if err != nil {
			t.Fatalf("RedactExperimentLog: %v", err)
		}

		// 3. Structured event JSON payload redaction.
		evRes, err := pipe.RedactEventPayload(
			ctx,
			"runner.http_trace",
			map[string]string{
				"authorization": "Bearer " + bearerTok,
				"cookie":        cookieVal,
				"dsn":           "postgres://admin:" + dsnPass + "@db.internal:5432/prod",
			},
			[]byte(fmt.Sprintf(
				`{"password":%q,"headers":{"Authorization":"Basic %s","Cookie":%q},"token":%q}`,
				jsonPass, basicCred, cookieVal, envAPIKey,
			)),
		)
		if err != nil {
			t.Fatalf("RedactEventPayload: %v", err)
		}

		// 4. Crash dump redaction (with PEM key + invalid UTF-8 bytes).
		rawDump := append(
			[]byte("panic: crash\n-----BEGIN PRIVATE KEY-----\n"+privateBody+"\n-----END PRIVATE KEY-----\n"),
			0xff, 0xfe, '\n',
		)
		dumpRes, err := pipe.RedactCrashDump(ctx, rawDump)
		if err != nil {
			t.Fatalf("RedactCrashDump: %v", err)
		}

		// Persist EVERY redacted output into a real SQLite automation.db.
		dbDir := t.TempDir()
		dbPath := filepath.Join(dbDir, "automation.db")
		sqlStore, err := store.Open(ctx, store.OpenOptions{
			Path:             dbPath,
			DisableDiskGuard: true,
		})
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}

		persistPayloads := []struct {
			seq     int64
			evType  string
			payload string
		}{
			{1, "stdout.chunk", mustJSON(t, map[string]any{"data": stdoutBuf.String()})},
			{2, "experiment.log", mustJSON(t, map[string]any{"lines": redLogs})},
			{3, evRes.EventType, string(evRes.PayloadJSON)},
			{4, "event.fields", mustJSON(t, evRes.Fields)},
			{5, "crash.dump", mustJSON(t, map[string]any{"dump": string(dumpRes.Data)})},
		}
		for _, p := range persistPayloads {
			if _, _, err := sqlStore.AppendEvent(ctx, store.Event{
				Source:        "chaos-redaction",
				SourceSeq:     p.seq,
				SchemaVersion: 1,
				EventType:     p.evType,
				PayloadJSON:   p.payload,
				Redacted:      true,
			}); err != nil {
				t.Fatalf("AppendEvent[%d]: %v", p.seq, err)
			}
		}

		// Flush WAL to main DB and close before raw byte scanning.
		if _, err := sqlStore.CheckpointTruncate(ctx); err != nil {
			t.Fatalf("CheckpointTruncate: %v", err)
		}
		if err := sqlStore.Close(); err != nil {
			t.Fatalf("sqlStore.Close: %v", err)
		}

		// Scan every output buffer AND every SQLite file on disk (automation.db*).
		matches, err := filepath.Glob(filepath.Join(dbDir, "automation.db*"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("glob automation.db*: %v (matches=%d)", err, len(matches))
		}
		var dbBytes bytes.Buffer
		for _, p := range matches {
			f, err := os.Open(p)
			if err != nil {
				t.Fatalf("open %s: %v", p, err)
			}
			_, _ = io.Copy(&dbBytes, f)
			_ = f.Close()
		}
		if dbBytes.Len() == 0 {
			t.Fatal("automation.db was empty")
		}

		rawDB := dbBytes.Bytes()
		for _, secret := range allSecrets {
			if bytes.Contains(rawDB, []byte(secret)) {
				t.Fatalf("CRITICAL LEAK: plaintext secret %q persisted in automation.db!", secret)
			}
			if strings.Contains(stdoutBuf.String(), secret) {
				t.Fatalf("CRITICAL LEAK: plaintext secret %q in redacted stdout!", secret)
			}
			if bytes.Contains(dumpRes.Data, []byte(secret)) {
				t.Fatalf("CRITICAL LEAK: plaintext secret %q in redacted crash dump!", secret)
			}
		}
	})
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

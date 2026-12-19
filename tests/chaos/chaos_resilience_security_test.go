package chaos_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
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

func TestChaos5_DuplicateWebhookClockJumpAndLowDisk(t *testing.T) {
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

		if _, err := disp.DispatchWebhook(ctx, triggers.WebhookDelivery{
			DeliveryID:         "deliv-unauth",
			TriggerID:          spec.TriggerID,
			EventType:          "check_run",
			LocalAuthenticated: false,
		}); !errors.Is(err, integrationsv1.ErrTriggerAuthRequired) {
			t.Fatalf("expected ErrTriggerAuthRequired, got %v", err)
		}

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
			triggers.WithTickResolution(time.Hour),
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

		clk.JumpWall(-24 * time.Hour)
		if n, err := disp.Tick(ctx); err != nil || n != 0 {
			t.Fatalf("backward wall jump should fire 0, got %d (err=%v)", n, err)
		}
		clk.JumpWall(72 * time.Hour)
		if n, err := disp.Tick(ctx); err != nil || n != 0 {
			t.Fatalf("forward wall jump should fire 0, got %d (err=%v)", n, err)
		}

		clk.JumpMonotonic(5 * time.Hour)
		if n, err := disp.Tick(ctx); err != nil || n != 1 {
			t.Fatalf("expected 1 coalesced fire after +5h monotonic jump, got %d (err=%v)", n, err)
		}
		if n, err := disp.Tick(ctx); err != nil || n != 0 {
			t.Fatalf("expected 0 fires immediately after coalesced tick, got %d (err=%v)", n, err)
		}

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
		freeBytes.Store(4 << 30)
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

		if _, err := sqlStore.ClaimTaskTx(ctx, store.ClaimTaskRequest{
			TaskID:     "task-disk-1",
			LeaseOwner: "neowarpd-c5",
		}); err != nil {
			t.Fatalf("ClaimTaskTx task-disk-1: %v", err)
		}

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

		freeBytes.Store(4 << 30)
		if _, err := sqlStore.ClaimTaskTx(ctx, store.ClaimTaskRequest{
			TaskID:     "task-disk-2",
			LeaseOwner: "neowarpd-c5",
		}); err != nil {
			t.Fatalf("ClaimTaskTx task-disk-2 after recovery: %v", err)
		}
	})
}

func TestChaos6_MultiWorktreeZeroConflictAndAdversarialSecurity(t *testing.T) {
	ctx := context.Background()

	t.Run("multi_worktree_zero_conflict_and_git_guards", func(t *testing.T) {
		repoRoot := initTempGitRepo(t)
		mgr, err := worktree.NewManager(worktree.DefaultConfig(repoRoot))
		if err != nil {
			t.Fatalf("worktree.NewManager: %v", err)
		}
		defer func() { _ = mgr.CleanupAll(ctx, true) }()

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
		if _, err := mgr.Create(ctx, worktree.CreateRequest{
			GoalID: "goal-c6", TaskID: "task-overflow", BaseRef: "main",
		}); !errors.Is(err, worktree.ErrSlotLimitReached) {
			t.Fatalf("expected ErrSlotLimitReached for 3rd worktree, got %v", err)
		}

		runGitCmd(t, repoRoot, "merge", "--no-ff", wt1.Branch, "-m", "merge alpha")
		runGitCmd(t, repoRoot, "merge", "--no-ff", wt2.Branch, "-m", "merge beta")
		if _, err := os.Stat(filepath.Join(repoRoot, "pkg_a", "alpha.txt")); err != nil {
			t.Fatalf("missing alpha.txt after merge: %v", err)
		}
		if _, err := os.Stat(filepath.Join(repoRoot, "pkg_b", "beta.txt")); err != nil {
			t.Fatalf("missing beta.txt after merge: %v", err)
		}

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
			SingleUse:  false,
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
		for off := 0; off < len(rawStdout); off += 11 {
			end := min(off+11, len(rawStdout))
			if _, err := sw.Write([]byte(rawStdout[off:end])); err != nil {
				t.Fatalf("StreamWriter.Write: %v", err)
			}
		}
		if err := sw.Close(); err != nil {
			t.Fatalf("StreamWriter.Close: %v", err)
		}

		redLogs, _, err := pipe.RedactExperimentLog(ctx, []string{
			"connecting to postgres://admin:" + dsnPass + "@db.internal:5432/prod",
			`{"password":"` + jsonPass + `","custom":"` + envCustom + `"}`,
		})
		if err != nil {
			t.Fatalf("RedactExperimentLog: %v", err)
		}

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

		rawDump := append(
			[]byte("panic: crash\n-----BEGIN PRIVATE KEY-----\n"+privateBody+"\n-----END PRIVATE KEY-----\n"),
			0xff, 0xfe, '\n',
		)
		dumpRes, err := pipe.RedactCrashDump(ctx, rawDump)
		if err != nil {
			t.Fatalf("RedactCrashDump: %v", err)
		}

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

		if _, err := sqlStore.CheckpointTruncate(ctx); err != nil {
			t.Fatalf("CheckpointTruncate: %v", err)
		}
		if err := sqlStore.Close(); err != nil {
			t.Fatalf("sqlStore.Close: %v", err)
		}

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

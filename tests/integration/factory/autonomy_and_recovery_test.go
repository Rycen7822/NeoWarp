package factory_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/factoryhost"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
)

type brakeStatusRPCResult struct {
	FactoryID        string `json:"factory_id"`
	State            string `json:"state"`
	Reason           string `json:"reason"`
	ReasonJSON       string `json:"reason_json"`
	EmergencyStopped bool   `json:"emergency_stopped"`
	SilentRuns       []struct {
		RunID     string `json:"run_id"`
		FactoryID string `json:"factory_id"`
		AgentID   string `json:"agent_id"`
		SilentMS  int64  `json:"silent_ms"`
		Severity  string `json:"severity"`
		Dimension string `json:"dimension"`
	} `json:"silent_runs"`
}

type forkRunRPCResult struct {
	NewRunID           string `json:"new_run_id"`
	SourceRunID        string `json:"source_run_id"`
	CheckpointID       string `json:"checkpoint_id"`
	ResumeStageKey     string `json:"resume_stage_key"`
	BranchName         string `json:"branch_name"`
	WorkspaceDir       string `json:"workspace_dir"`
	BaseCommitSHA      string `json:"base_commit_sha"`
	Status             string `json:"status"`
	FidelityDowngraded bool   `json:"fidelity_downgraded"`
	SupersededSource   bool   `json:"superseded_source"`
}

type prWatchSyncRPCResult struct {
	Record struct {
		ID                   string `json:"id"`
		FactoryID            string `json:"factory_id"`
		Repo                 string `json:"repo"`
		PRNumber             int    `json:"pr_number"`
		HeadSHA              string `json:"head_sha"`
		AttentionKey         string `json:"attention_key"`
		ConsecutiveFixPushes int    `json:"consecutive_fix_pushes"`
		RetriesForHead       int    `json:"retries_for_head"`
	} `json:"record"`
	Verdict struct {
		Outcome             string `json:"outcome"`
		Satisfied           bool   `json:"satisfied"`
		FetchIgnored        bool   `json:"fetch_ignored"`
		FixPushCapReached   bool   `json:"fix_push_cap_reached"`
		HeadRetryCapReached bool   `json:"head_retry_cap_reached"`
		CanAutoFix          bool   `json:"can_auto_fix"`
		CanAutoReview       bool   `json:"can_auto_review"`
		RevokeBotApprovals  []struct {
			ReviewID string `json:"review_id"`
			Author   string `json:"author"`
			HeadSHA  string `json:"head_sha"`
		} `json:"revoke_bot_approvals"`
		ActionableComments []struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"actionable_comments"`
	} `json:"verdict"`
}

type pgExportManifestJSON struct {
	SchemaVersion  int    `json:"schema_version"`
	TargetDialect  string `json:"target_dialect"`
	Format         string `json:"format"`
	SnapshotSHA256 string `json:"snapshot_sha256"`
	OutputSHA256   string `json:"output_sha256"`
	OutputBytes    int64  `json:"output_bytes"`
	TotalTables    int    `json:"total_tables"`
	TotalRows      int64  `json:"total_rows"`
	DurationMS     int64  `json:"duration_ms"`
	Tables         []struct {
		Name     string `json:"name"`
		RowCount int64  `json:"row_count"`
		SHA256   string `json:"sha256"`
	} `json:"tables"`
}

func openControlDBReadWrite(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	slash := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	dsn := "file:" + slash + "?_pragma=busy_timeout(5000)&_pragma=mmap_size(0)&_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open control.db rw: %v", err)
	}
	db.SetMaxOpenConns(1)
	return db
}

func TestFactoryAutonomyBrakesSilenceWatchdogAndEmergencyStopSub10ms(t *testing.T) {
	ctx := context.Background()
	binPath := ensureSharedPluginBinary(t)
	dataDir := t.TempDir()

	h := startConfiguredFactoryHost(t, dataDir, binPath, factoryv1.ConfigureParams{
		SafetyPreset: factoryv1.SafetyBalanced,
	}, nil)

	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRegister, map[string]any{
		"factory_id":   "fac-brakes",
		"name":         "Brakes Factory",
		"issue_prefix": "BRK",
	}, nil); err != nil {
		t.Fatalf("register factory: %v", err)
	}
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCreate, factoryv1.IssueCreateParams{
		FactoryID: "fac-brakes",
		IssueID:   "iss-brk-1",
		Title:     "Active run before emergency stop",
	}, nil); err != nil {
		t.Fatalf("issue.create: %v", err)
	}
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCheckout, factoryv1.IssueCheckoutParams{
		FactoryID: "fac-brakes",
		IssueID:   "iss-brk-1",
		AgentID:   "agent-brk",
		RunID:     "run-brk-live",
	}, nil); err != nil {
		t.Fatalf("issue.checkout: %v", err)
	}
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueWakeup, factoryv1.IssueWakeupParams{
		FactoryID: "fac-brakes",
		IssueID:   "iss-brk-1",
		AgentID:   "agent-brk",
		Source:    "assignment",
		Reason:    "queued_work",
	}, nil); err != nil {
		t.Fatalf("issue.wakeup: %v", err)
	}

	var stopRes factoryv1.EmergencyStopResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryEmergencyStop, factoryv1.EmergencyStopParams{
		FactoryID:  "fac-brakes",
		Reason:     "integration_test_stop",
		Actor:      "human:operator",
		CallerKind: factoryv1.CallerHumanDesktop,
	}, &stopRes); err != nil {
		t.Fatalf("emergency_stop: %v", err)
	}
	if !stopRes.OK || !stopRes.VerifiedStopped {
		t.Fatalf("expected verified emergency stop, got %+v", stopRes)
	}
	if stopRes.CommitMs >= 10 {
		t.Fatalf("Emergency STOP commit latency = %dms, want < 10ms", stopRes.CommitMs)
	}

	var stAfterStop brakeStatusRPCResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryBrakeStatus, map[string]any{
		"factory_id": "fac-brakes",
	}, &stAfterStop); err != nil {
		t.Fatalf("brake.status after emergency stop: %v", err)
	}
	if !stAfterStop.EmergencyStopped {
		t.Fatalf("expected emergency_stopped=true, got %+v", stAfterStop)
	}

	var botResume factoryv1.EmergencyResumeResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryEmergencyResume, factoryv1.EmergencyResumeParams{
		FactoryID:  "fac-brakes",
		Actor:      "bot:supervisor",
		CallerKind: factoryv1.CallerBot,
	}, &botResume); factoryhost.StatusCode(err) != factoryv1.ErrCodeForbidden {
		t.Fatalf("expected 403 for bot emergency_resume, got err=%v", err)
	}

	var humanResume factoryv1.EmergencyResumeResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryEmergencyResume, factoryv1.EmergencyResumeParams{
		FactoryID:  "fac-brakes",
		Actor:      "human:operator",
		CallerKind: factoryv1.CallerHumanDesktop,
		Reason:     "verified_safe",
	}, &humanResume); err != nil || !humanResume.OK {
		t.Fatalf("human emergency_resume failed: res=%+v err=%v", humanResume, err)
	}

	if err := h.Drain(ctx); err != nil {
		t.Fatalf("Drain before seeding Layer 2/4 scenarios: %v", err)
	}

	dbPath := filepath.Join(dataDir, "factory", "control.db")
	rw := openControlDBReadWrite(t, dbPath)
	nowMS := time.Now().UTC().UnixMilli()
	tx, err := rw.BeginTx(ctx, nil)
	if err != nil {
		_ = rw.Close()
		t.Fatalf("begin seed tx: %v", err)
	}
	for i := range 5 {
		fin := nowMS - int64((i+1)*1000)
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO stage_runs (
			     id, factory_id, agent_id, status, outcome, error_code,
			     requested_by_user, person_task, finished_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, 'fac-brakes', 'agent-brk', 'failed', 'failed', 'dispatch_rejected', 0, 0, ?, ?, ?)`,
			fmt.Sprintf("sr-refuse-%d", i), fin, fin-500, fin,
		); err != nil {
			_ = tx.Rollback()
			_ = rw.Close()
			t.Fatalf("seed refusal run %d: %v", i, err)
		}
	}
	silentRunningAt := nowMS - (35 * time.Minute).Milliseconds()
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO stage_runs (
		     id, factory_id, agent_id, status, started_at_ms, process_started_at_ms,
		     last_output_at_ms, created_at_ms, updated_at_ms
		 ) VALUES ('sr-silent-running', 'fac-brakes', 'agent-brk', 'running', ?, ?, ?, ?, ?)`,
		silentRunningAt, silentRunningAt, silentRunningAt, silentRunningAt, silentRunningAt,
	); err != nil {
		_ = tx.Rollback()
		_ = rw.Close()
		t.Fatalf("seed silent running stage: %v", err)
	}
	wait24h := nowMS - (24 * time.Hour).Milliseconds()
	for _, spec := range []struct{ id, status string }{
		{"sr-waiting-human-24h", "waiting_human"},
		{"sr-waiting-gate-24h", "waiting_gate"},
	} {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO stage_runs (
			     id, factory_id, agent_id, status, started_at_ms, process_started_at_ms,
			     last_output_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, 'fac-brakes', 'agent-brk', ?, ?, ?, ?, ?, ?)`,
			spec.id, spec.status, wait24h, wait24h, wait24h, wait24h, wait24h,
		); err != nil {
			_ = tx.Rollback()
			_ = rw.Close()
			t.Fatalf("seed %s stage: %v", spec.status, err)
		}
	}
	if err := tx.Commit(); err != nil {
		_ = rw.Close()
		t.Fatalf("commit seed tx: %v", err)
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("close rw seed db: %v", err)
	}

	h2 := startConfiguredFactoryHost(t, dataDir, binPath, factoryv1.ConfigureParams{
		SafetyPreset: factoryv1.SafetyBalanced,
	}, nil)

	var refreshed brakeStatusRPCResult
	if err := h2.Call(ctx, "factory", factoryv1.MethodFactoryBrakeStatus, map[string]any{
		"factory_id": "fac-brakes",
		"refresh":    true,
	}, &refreshed); err != nil {
		t.Fatalf("brake.status refresh: %v", err)
	}
	if refreshed.State != "open" || refreshed.Reason != "consecutive_dispatch_rejects" {
		t.Fatalf("expected Layer 2 brake open on 5 dispatch_rejected runs, got %+v", refreshed)
	}
	if len(refreshed.SilentRuns) != 1 || refreshed.SilentRuns[0].RunID != "sr-silent-running" {
		t.Fatalf("Layer 4 watchdog must flag ONLY running silent stage and exclude 24h waiting_human/waiting_gate, got %+v", refreshed.SilentRuns)
	}

	var resetRes brakeStatusRPCResult
	if err := h2.Call(ctx, "factory", factoryv1.MethodFactoryBrakeReset, map[string]any{
		"factory_id":  "fac-brakes",
		"actor":       "human:operator",
		"caller_kind": "human_desktop",
	}, &resetRes); err != nil {
		t.Fatalf("brake.reset: %v", err)
	}
	if resetRes.State != "closed" {
		t.Fatalf("expected brake state closed after reset, got %+v", resetRes)
	}
}

func TestFactoryTimeTravelForkRewindFidelityDowngradeAndScorers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binPath := ensureSharedPluginBinary(t)
	dataDir := t.TempDir()

	var stage3Count atomic.Int32
	adapter := &scriptedE2EAdapter{
		onSend: func(_ string, cwd, prompt string, emit func(adapters.SessionEvent)) error {
			emit(adapters.SessionEvent{Kind: adapters.EventTurnStarted})
			switch {
			case strings.Contains(prompt, "STAGE_ONE"):
				if err := os.WriteFile(filepath.Join(cwd, "step1.txt"), []byte("one\n"), 0o600); err != nil {
					return err
				}
				emit(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: `{"step":1}`})
			case strings.Contains(prompt, "STAGE_TWO"):
				if err := os.WriteFile(filepath.Join(cwd, "step2.txt"), []byte("two\n"), 0o600); err != nil {
					return err
				}
				emit(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: `{"step":2}`})
			case strings.Contains(prompt, "STAGE_THREE"):
				n := stage3Count.Add(1)
				fname := fmt.Sprintf("step3_run_%d.txt", n)
				if err := os.WriteFile(filepath.Join(cwd, fname), []byte("three\n"), 0o600); err != nil {
					return err
				}
				emit(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: fmt.Sprintf(`{"step":3,"visit":%d}`, n)})
			default:
				emit(adapters.SessionEvent{
					Kind:  adapters.EventTextDelta,
					Delta: `{"label_value":"pass","score":0.95,"rationale":"clean"}`,
				})
			}
			emit(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, StopReason: "end_turn"})
			return nil
		},
	}

	backend := factoryhost.NewAdapterFactoryBackend(func(string) (adapters.Adapter, error) {
		return adapter, nil
	})
	h, _ := startFactoryHostWithCapabilities(t, dataDir, binPath, factoryv1.ConfigureParams{
		SafetyPreset: factoryv1.SafetyBalanced,
	}, backend)

	repoDir, _ := initE2EGitRepo(t, map[string]string{
		"README.md": "# TimeTravel Repo\n",
		"factory.yaml": `schemaVersion: "1.0.0"
name: timetravel-factory
repositories:
  - owner: acme
    name: tt
workerDefaults:
  model: claude-sonnet-4-6
scorerDefaults:
  model: claude-haiku-4-5
blueprint:
  worker: foreman
  onFailure: exit
  defaultFidelity: full
  checkpoint:
    gitBranch: true
  start:
    to: stage1
  stages:
    stage1:
      kind: agent
      worker: coder
      workspaceIsolation: worktree
      prompt: "Execute STAGE_ONE"
      to: stage2
    stage2:
      kind: agent
      worker: coder
      workspaceIsolation: worktree
      prompt: "Execute STAGE_TWO"
      to: stage3
    stage3:
      kind: agent
      worker: coder
      workspaceIsolation: worktree
      prompt: "Execute STAGE_THREE"
      to: end
`,
		"workers/foreman/worker.md": "---\nworkerRole: foreman\n---\nForeman.",
		"workers/coder/worker.md":   "---\nworkerRole: implement\n---\nCoder.",
		"scorers/quality/scorer.md": `---
name: Quality Judge
stages: ["stage3"]
samplingRate: 1.0
passingScore: 0.7
labels:
  - value: pass
    score: 1.0
  - value: fail
    score: 0.0
---
Evaluate output quality.
`,
	})

	var startRes e2eRunStartResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRunStart, map[string]any{
		"factory_id": "fac-tt",
		"root_dir":   repoDir,
		"work_dir":   repoDir,
	}, &startRes); err != nil {
		t.Fatalf("factory.run.start: %v", err)
	}

	detail := pollRunDetailUntil(t, ctx, h, startRes.RunID, 20*time.Second, func(d e2eRunDetail) bool {
		return d.Status == "succeeded" || d.Status == "failed"
	})
	if detail.Status != "succeeded" || len(detail.Stages) != 3 {
		t.Fatalf("expected 3-stage run to succeed, got %+v", detail)
	}

	dbPath := filepath.Join(dataDir, "factory", "control.db")
	ro := openControlDBReadOnly(t, dbPath)
	type cpRow struct {
		id       string
		stageKey string
		sha      string
	}
	var cps []cpRow
	rows, err := ro.QueryContext(
		ctx,
		`SELECT c.id, sr.stage_key, COALESCE(c.git_commit_sha, '')
		 FROM stage_checkpoints c
		 JOIN stage_runs sr ON sr.id = c.stage_run_id
		 WHERE c.blueprint_run_id = ?
		 ORDER BY c.created_at_ms ASC, c.id ASC`,
		startRes.RunID,
	)
	if err != nil {
		_ = ro.Close()
		t.Fatalf("query stage_checkpoints: %v", err)
	}
	for rows.Next() {
		var r cpRow
		if err := rows.Scan(&r.id, &r.stageKey, &r.sha); err != nil {
			_ = rows.Close()
			_ = ro.Close()
			t.Fatalf("scan checkpoint: %v", err)
		}
		cps = append(cps, r)
	}
	_ = rows.Close()
	_ = ro.Close()
	if len(cps) != 3 || cps[0].sha == "" || cps[1].sha == "" || cps[2].sha == "" {
		t.Fatalf("expected 3 git checkpoints with commit SHAs, got %+v", cps)
	}

	var termFork forkRunRPCResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRunFork, map[string]any{
		"source_run_id": startRes.RunID,
		"checkpoint_id": cps[2].id,
		"rerun_last":    false,
	}, &termFork); factoryhost.StatusCode(err) != factoryv1.ErrCodeConflict {
		t.Fatalf("forking terminal checkpoint without rerun_last must return 409, got err=%v res=%+v", err, termFork)
	}

	forkWT := filepath.Join(t.TempDir(), "wt-fork")
	var forkRes forkRunRPCResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRunFork, map[string]any{
		"source_run_id": startRes.RunID,
		"checkpoint_id": cps[1].id,
		"rerun_last":    false,
		"work_dir":      repoDir,
		"worktree_dir":  forkWT,
	}, &forkRes); err != nil {
		t.Fatalf("factory.run.fork from stage2 checkpoint: %v", err)
	}
	if !forkRes.FidelityDowngraded || forkRes.SupersededSource || forkRes.ResumeStageKey != "stage3" ||
		forkRes.BaseCommitSHA != cps[1].sha || !strings.HasPrefix(forkRes.BranchName, "factory/run/") {
		t.Fatalf("unexpected fork result: %+v (want base=%s)", forkRes, cps[1].sha)
	}

	forkDetail := pollRunDetailUntil(t, ctx, h, forkRes.NewRunID, 20*time.Second, func(d e2eRunDetail) bool {
		return d.Status == "succeeded" || d.Status == "failed"
	})
	if forkDetail.Status != "succeeded" || len(forkDetail.Stages) != 1 || forkDetail.Stages[0].StageKey != "stage3" {
		t.Fatalf("expected forked run to execute only stage3 and succeed, got %+v", forkDetail)
	}
	if _, err := os.Stat(filepath.Join(forkWT, "step2.txt")); err != nil {
		t.Fatalf("forked worktree missing step2.txt from cp2: %v", err)
	}
	if _, err := os.Stat(filepath.Join(forkWT, "step3_run_1.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("forked worktree from cp2 must NOT contain stage3 file from original run: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(forkWT, "step3_run_2.txt")); err != nil {
		t.Fatalf("forked worktree missing new stage3_run_2.txt: %v", err)
	}

	rewindWT := filepath.Join(t.TempDir(), "wt-rewind")
	var rewindRes forkRunRPCResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRunRewind, map[string]any{
		"source_run_id": startRes.RunID,
		"checkpoint_id": cps[0].id,
		"rerun_last":    false,
		"work_dir":      repoDir,
		"worktree_dir":  rewindWT,
	}, &rewindRes); err != nil {
		t.Fatalf("factory.run.rewind from stage1 checkpoint: %v", err)
	}
	if !rewindRes.SupersededSource || rewindRes.ResumeStageKey != "stage2" || rewindRes.BaseCommitSHA != cps[0].sha {
		t.Fatalf("unexpected rewind result: %+v", rewindRes)
	}

	rewindDetail := pollRunDetailUntil(t, ctx, h, rewindRes.NewRunID, 20*time.Second, func(d e2eRunDetail) bool {
		return d.Status == "succeeded" || d.Status == "failed"
	})
	if rewindDetail.Status != "succeeded" || len(rewindDetail.Stages) != 2 {
		t.Fatalf("expected rewound run to re-execute stage2+stage3, got %+v", rewindDetail)
	}

	ro2 := openControlDBReadOnly(t, dbPath)
	var supBy sql.NullString
	if err := ro2.QueryRowContext(
		ctx, `SELECT superseded_by_run_id FROM blueprint_runs WHERE id = ?`, startRes.RunID,
	).Scan(&supBy); err != nil {
		_ = ro2.Close()
		t.Fatalf("query superseded_by_run_id: %v", err)
	}
	_ = ro2.Close()
	if !supBy.Valid || supBy.String != rewindRes.NewRunID {
		t.Fatalf("source run superseded_by_run_id = %+v, want %q", supBy, rewindRes.NewRunID)
	}

	var secondRewind forkRunRPCResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRunRewind, map[string]any{
		"source_run_id": startRes.RunID,
		"checkpoint_id": cps[0].id,
	}, &secondRewind); factoryhost.StatusCode(err) != factoryv1.ErrCodeConflict {
		t.Fatalf("second rewind of superseded run must fail with 409, got err=%v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	var scorerOut struct {
		Evaluations []struct {
			ScorerSlug string  `json:"scorer_slug"`
			LabelValue string  `json:"label_value"`
			Score      float64 `json:"score"`
			Passed     bool    `json:"passed"`
		} `json:"evaluations"`
	}
	for time.Now().Before(deadline) {
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryScorerList, map[string]any{
			"factory_id":       "fac-tt",
			"blueprint_run_id": startRes.RunID,
		}, &scorerOut); err == nil && len(scorerOut.Evaluations) > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(scorerOut.Evaluations) == 0 || scorerOut.Evaluations[0].ScorerSlug != "quality" || !scorerOut.Evaluations[0].Passed {
		t.Fatalf("expected async L3 scorer evaluation recorded for stage3, got %+v", scorerOut.Evaluations)
	}
}

func TestFactoryPRWatchEdgeDedupBabySitCapsStaleBotRevocationAndFetchSafety(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binPath := ensureSharedPluginBinary(t)
	dataDir := t.TempDir()

	h := startConfiguredFactoryHost(t, dataDir, binPath, factoryv1.ConfigureParams{
		SafetyPreset: factoryv1.SafetyBalanced,
	}, nil)

	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRegister, map[string]any{
		"factory_id":   "fac-prw",
		"name":         "PRWatch Factory",
		"issue_prefix": "PRW",
	}, nil); err != nil {
		t.Fatalf("register factory: %v", err)
	}

	baseMS := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	syncPR := func(nowMS int64, snap map[string]any) prWatchSyncRPCResult {
		t.Helper()
		var res prWatchSyncRPCResult
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryPRWatchSync, map[string]any{
			"factory_id": "fac-prw",
			"repo":       "acme/core",
			"pr_number":  77,
			"now_ms":     nowMS,
			"snapshot":   snap,
		}, &res); err != nil {
			t.Fatalf("factory.prwatch.sync: %v", err)
		}
		return res
	}

	r1 := syncPR(baseMS, map[string]any{
		"read":     "found",
		"head_sha": "sha-aaa",
		"ci":       "passed",
		"facts":    map[string]any{"review": "approved", "merge": "mergeable"},
		"comments": []map[string]any{
			{"id": "c-bot", "author": "robin-bot", "is_bot": true, "body": "<!-- robin-notification --> Robin Review: in progress"},
		},
		"active_bot_approvals": []map[string]any{
			{"review_id": "rev-bot-1", "author": "auto-reviewer", "head_sha": "sha-aaa"},
		},
	})
	if !strings.Contains(r1.Verdict.Outcome, "ready to merge") {
		t.Fatalf("expected initial ready-to-merge edge, got %+v", r1.Verdict)
	}
	if len(r1.Verdict.ActionableComments) != 0 {
		t.Fatalf("placeholder bot comment must be filtered, got %+v", r1.Verdict.ActionableComments)
	}

	r2 := syncPR(baseMS+60_000, map[string]any{
		"read":     "found",
		"head_sha": "sha-aaa",
		"ci":       "passed",
		"facts":    map[string]any{"review": "approved", "merge": "mergeable"},
	})
	if r2.Verdict.Outcome != "" {
		t.Fatalf("duplicate poll on same head must deduplicate edge outcome, got %q", r2.Verdict.Outcome)
	}

	rFetchErr := syncPR(baseMS+120_000, map[string]any{
		"read":     "fetch_error",
		"head_sha": "sha-corrupt",
	})
	if !rFetchErr.Verdict.FetchIgnored || rFetchErr.Record.HeadSHA != "sha-aaa" {
		t.Fatalf("fetch_error must be ignored without mutating persisted state: %+v", rFetchErr)
	}

	rNewHead := syncPR(baseMS+180_000, map[string]any{
		"read":       "found",
		"head_sha":   "sha-bbb",
		"ci":         "passed",
		"fix_pushed": true,
		"facts":      map[string]any{"review": "approved", "merge": "mergeable"},
	})
	if len(rNewHead.Verdict.RevokeBotApprovals) != 1 || rNewHead.Verdict.RevokeBotApprovals[0].ReviewID != "rev-bot-1" {
		t.Fatalf("expected stale bot approval on sha-aaa revoked upon sha-bbb push, got %+v", rNewHead.Verdict.RevokeBotApprovals)
	}
	if !strings.Contains(rNewHead.Verdict.Outcome, "ready to merge") {
		t.Fatalf("new head sha-bbb must emit fresh ready-to-merge edge, got %+v", rNewHead.Verdict)
	}

	var capRes prWatchSyncRPCResult
	for i := 2; i <= 5; i++ {
		capRes = syncPR(baseMS+int64(i)*60_000+180_000, map[string]any{
			"read":       "found",
			"head_sha":   fmt.Sprintf("sha-fix-%d", i),
			"ci":         "failed",
			"fix_pushed": true,
			"facts":      map[string]any{"merge": "mergeable"},
		})
	}
	if !capRes.Verdict.FixPushCapReached || capRes.Verdict.CanAutoFix || capRes.Record.ConsecutiveFixPushes != 5 {
		t.Fatalf("expected max_fix_pushes=5 baby-sit cap reached, got %+v", capRes)
	}

	var listOut struct {
		Watches []struct {
			Repo                 string `json:"repo"`
			PRNumber             int    `json:"pr_number"`
			HeadSHA              string `json:"head_sha"`
			ConsecutiveFixPushes int    `json:"consecutive_fix_pushes"`
		} `json:"watches"`
	}
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryPRWatchList, map[string]any{
		"factory_id": "fac-prw",
	}, &listOut); err != nil {
		t.Fatalf("factory.prwatch.list: %v", err)
	}
	if len(listOut.Watches) != 1 || listOut.Watches[0].PRNumber != 77 || listOut.Watches[0].ConsecutiveFixPushes != 5 {
		t.Fatalf("unexpected prwatch.list result: %+v", listOut.Watches)
	}
}

func TestFactoryBackupSub500msLitestreamModeEventClaimsAndPG17Escape(t *testing.T) {
	ctx := context.Background()
	binPath := ensureSharedPluginBinary(t)
	dataDir := t.TempDir()

	h := startConfiguredFactoryHost(t, dataDir, binPath, factoryv1.ConfigureParams{
		SafetyPreset: factoryv1.SafetyBalanced,
	}, nil)

	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRegister, map[string]any{
		"factory_id":   "fac-rec",
		"name":         "Recovery Factory",
		"issue_prefix": "REC",
	}, nil); err != nil {
		t.Fatalf("register factory: %v", err)
	}
	for i := range 20 {
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCreate, factoryv1.IssueCreateParams{
			FactoryID: "fac-rec",
			IssueID:   fmt.Sprintf("iss-rec-%02d", i),
			Title:     fmt.Sprintf("Recovery Issue %d", i),
		}, nil); err != nil {
			t.Fatalf("seed issue %d: %v", i, err)
		}
	}

	stopWriters := make(chan struct{})
	var writerWG sync.WaitGroup
	var writeBusy atomic.Int32
	for w := range 3 {
		writerWG.Add(1)
		go func(worker int) {
			defer writerWG.Done()
			seq := 0
			for {
				select {
				case <-stopWriters:
					return
				default:
				}
				seq++
				err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueWakeup, factoryv1.IssueWakeupParams{
					FactoryID: "fac-rec",
					IssueID:   fmt.Sprintf("iss-rec-%02d", (worker+seq)%20),
					AgentID:   fmt.Sprintf("agent-%d", worker),
					Source:    "timer",
					Reason:    "load",
				}, nil)
				if isBusyError(err) {
					writeBusy.Add(1)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}(w)
	}
	time.Sleep(40 * time.Millisecond)

	backupPath := filepath.Join(t.TempDir(), "hot-vacuum-backup.db")
	var bkRes factoryv1.BackupSnapshotResult
	bkErr := h.Call(ctx, "factory", factoryv1.MethodFactoryBackupSnapshot, factoryv1.BackupSnapshotParams{
		DestPath: backupPath,
	}, &bkRes)
	close(stopWriters)
	writerWG.Wait()

	if bkErr != nil || !bkRes.OK || bkRes.SizeBytes <= 0 {
		t.Fatalf("hot VACUUM INTO backup under load failed: res=%+v err=%v", bkRes, bkErr)
	}
	if bkRes.DurationMs >= 500 {
		t.Fatalf("hot VACUUM INTO under write load took %dms, want < 500ms", bkRes.DurationMs)
	}
	if writeBusy.Load() != 0 {
		t.Fatalf("detected SQLITE_BUSY during hot VACUUM INTO: %d", writeBusy.Load())
	}

	bkRO := openControlDBReadOnly(t, backupPath)
	var integrity string
	if err := bkRO.QueryRow(`PRAGMA integrity_check;`).Scan(&integrity); err != nil {
		_ = bkRO.Close()
		t.Fatalf("backup integrity_check: %v", err)
	}
	_ = bkRO.Close()
	if integrity != "ok" {
		t.Fatalf("backup integrity_check = %q, want ok", integrity)
	}

	if err := h.Configure(ctx, "factory", factoryv1.ConfigureParams{
		Enabled:        true,
		DataDir:        dataDir,
		SafetyPreset:   factoryv1.SafetyBalanced,
		LitestreamMode: true,
	}); err != nil {
		t.Fatalf("reconfigure LitestreamMode=true: %v", err)
	}
	for i := 20; i < 45; i++ {
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCreate, factoryv1.IssueCreateParams{
			FactoryID: "fac-rec",
			IssueID:   fmt.Sprintf("iss-rec-%02d", i),
			Title:     fmt.Sprintf("Litestream Issue %d", i),
		}, nil); err != nil {
			t.Fatalf("issue.create in LitestreamMode %d: %v", i, err)
		}
	}

	dbPath := filepath.Join(dataDir, "factory", "control.db")
	walInfo, walErr := os.Stat(dbPath + "-wal")
	if walErr != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty WAL in LitestreamMode (built-in coordinator disabled): err=%v info=%+v", walErr, walInfo)
	}

	if err := h.Drain(ctx); err != nil {
		t.Fatalf("Drain after LitestreamMode writes: %v", err)
	}

	rw := openControlDBReadWrite(t, dbPath)
	nowMS := time.Now().UTC().UnixMilli()
	claimSQL := `INSERT INTO event_claims (scope, claim_key, claimed_at_ms, expires_at_ms)
	             VALUES (?, ?, ?, ?)
	             ON CONFLICT(scope, claim_key) DO UPDATE SET
	                 claimed_at_ms = excluded.claimed_at_ms,
	                 expires_at_ms = excluded.expires_at_ms
	             WHERE event_claims.expires_at_ms <= excluded.claimed_at_ms`
	res1, err := rw.ExecContext(ctx, claimSQL, "webhook", "deliv-100", nowMS, nowMS+60_000)
	if err != nil {
		_ = rw.Close()
		t.Fatalf("first event_claim: %v", err)
	}
	if n, _ := res1.RowsAffected(); n != 1 {
		_ = rw.Close()
		t.Fatalf("first event_claim rows=%d, want 1", n)
	}
	res2, err := rw.ExecContext(ctx, claimSQL, "webhook", "deliv-100", nowMS+1000, nowMS+61_000)
	if err != nil {
		_ = rw.Close()
		t.Fatalf("duplicate event_claim: %v", err)
	}
	if n, _ := res2.RowsAffected(); n != 0 {
		_ = rw.Close()
		t.Fatalf("duplicate active event_claim must be rejected (rows=0), got %d", n)
	}
	res3, err := rw.ExecContext(ctx, claimSQL, "webhook", "deliv-100", nowMS+65_000, nowMS+125_000)
	if err != nil {
		_ = rw.Close()
		t.Fatalf("post-TTL event_claim: %v", err)
	}
	if n, _ := res3.RowsAffected(); n != 1 {
		_ = rw.Close()
		t.Fatalf("expired event_claim must be reclaimable (rows=1), got %d", n)
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("close rw after event_claims: %v", err)
	}

	outDir := t.TempDir()
	outCopySQL := filepath.Join(outDir, "factory-pg17-copy.sql")
	outCopySQL2 := filepath.Join(outDir, "factory-pg17-copy2.sql")
	outInsSQL := filepath.Join(outDir, "factory-pg17-insert.sql")
	tmpSnapDir := filepath.Join(outDir, "snap-tmp")

	runMigrate := func(args ...string) ([]byte, error) {
		cmd := exec.Command(binPath, append([]string{"migrate-to-postgres"}, args...)...)
		procutil.HideWindow(cmd)
		return cmd.CombinedOutput()
	}

	out1, err := runMigrate("--data-dir", dataDir, "--out", outCopySQL, "--format", "copy", "--temp-dir", tmpSnapDir)
	if err != nil {
		t.Fatalf("migrate-to-postgres (copy) failed: %v\n%s", err, string(out1))
	}
	var m1 pgExportManifestJSON
	if err := json.Unmarshal(out1, &m1); err != nil {
		t.Fatalf("unmarshal migrate-to-postgres stdout: %v\n%s", err, string(out1))
	}
	if m1.TargetDialect != "postgresql-17" || m1.TotalTables != 24 || m1.TotalRows < 46 || m1.DurationMS >= 10_000 {
		t.Fatalf("unexpected PG17 export manifest: %+v", m1)
	}

	leftovers, err := os.ReadDir(tmpSnapDir)
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("expected zero leftover temp snapshots after migrate-to-postgres, got %d err=%v", len(leftovers), err)
	}

	out2, err := runMigrate("--data-dir", dataDir, "--out", outCopySQL2, "--format", "copy", "--temp-dir", tmpSnapDir)
	if err != nil {
		t.Fatalf("second migrate-to-postgres failed: %v\n%s", err, string(out2))
	}
	var m2 pgExportManifestJSON
	if err := json.Unmarshal(out2, &m2); err != nil {
		t.Fatalf("unmarshal second manifest: %v", err)
	}
	if m1.OutputSHA256 != m2.OutputSHA256 {
		t.Fatalf("PG17 escape output must be deterministic: %s != %s", m1.OutputSHA256, m2.OutputSHA256)
	}

	sqlBytes, err := os.ReadFile(outCopySQL)
	if err != nil {
		t.Fatalf("read PG17 sql: %v", err)
	}
	sqlText := string(sqlBytes)
	for _, want := range []string{
		"SET CONSTRAINTS ALL DEFERRED;",
		"CREATE TABLE IF NOT EXISTS factories",
		"CREATE TABLE IF NOT EXISTS event_claims",
		"DEFERRABLE INITIALLY DEFERRED",
		`COPY "factories"`,
		`COPY "issues"`,
		`COPY "event_claims"`,
		"deliv-100",
		"pg_get_serial_sequence('controller_instances', 'epoch')",
		"COMMIT;",
	} {
		if !strings.Contains(sqlText, want) {
			t.Fatalf("PG17 SQL missing %q", want)
		}
	}

	outIns, err := runMigrate("--data-dir", dataDir, "--out", outInsSQL, "--format", "insert")
	if err != nil {
		t.Fatalf("migrate-to-postgres (insert) failed: %v\n%s", err, string(outIns))
	}
	insBytes, err := os.ReadFile(outInsSQL)
	if err != nil {
		t.Fatalf("read insert sql: %v", err)
	}
	if !strings.Contains(string(insBytes), `INSERT INTO "issues"`) {
		t.Fatalf("PG17 insert export missing INSERT INTO issues")
	}

	if uncOut, uncErr := runMigrate("--data-dir", `\\server\share\factory`, "--out", filepath.Join(outDir, "bad.sql")); uncErr == nil {
		t.Fatalf("migrate-to-postgres must reject UNC --data-dir fail-closed, got: %s", string(uncOut))
	}
}

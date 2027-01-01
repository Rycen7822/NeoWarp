package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/checkpoint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/control"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

type engineFixture struct {
	st        *store.Store
	logs      *store.LogStore
	cas       *store.CASStore
	factoryID string
	repoDir   string
}

func newEngineFixture(t *testing.T) *engineFixture {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, store.OpenOptions{
		DataDir:        dataDir,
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

	repoDir := initTempGitRepo(t)
	factoryID := model.NewUUIDv7()
	now := model.NowMS()
	if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO factories (id, name, issue_prefix, created_at_ms, updated_at_ms)
			 VALUES (?, 'eng-factory', ?, ?, ?)`,
			factoryID, "EF-"+factoryID[:8], now, now,
		)
		return err
	}); err != nil {
		t.Fatalf("seed factory: %v", err)
	}
	return &engineFixture{
		st:        st,
		logs:      store.NewLogStore(dataDir),
		cas:       store.NewCASStore(dataDir),
		factoryID: factoryID,
		repoDir:   repoDir,
	}
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGitTest(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatalf("write seed: %v", err)
	}
	runGitTest(t, dir, "add", "README.md")
	runGitTest(t, dir, "-c", "commit.gpgsign=false", "-c", "user.name=Test", "-c", "user.email=test@local", "commit", "-q", "-m", "seed")
	return dir
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

type scriptRunner struct {
	id         string
	tier       runnerhost.SandboxTier
	mu         sync.Mutex
	stageCalls []runnerhost.StageExecRequest
	shellCalls []runnerhost.ShellExecRequest
	cancels    []string
	onStage    func(ctx context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error)
	onShell    func(ctx context.Context, req runnerhost.ShellExecRequest) (runnerhost.ShellExecResult, error)
}

func (r *scriptRunner) ID() string                   { return r.id }
func (r *scriptRunner) Tier() runnerhost.SandboxTier { return r.tier }

func (r *scriptRunner) ExecStage(ctx context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
	r.mu.Lock()
	r.stageCalls = append(r.stageCalls, req)
	fn := r.onStage
	r.mu.Unlock()
	if fn == nil {
		return runnerhost.StageExecResult{SessionID: "sess-default", Output: `{}`}, nil
	}
	return fn(ctx, req)
}

func (r *scriptRunner) ExecShell(ctx context.Context, req runnerhost.ShellExecRequest) (runnerhost.ShellExecResult, error) {
	r.mu.Lock()
	r.shellCalls = append(r.shellCalls, req)
	fn := r.onShell
	r.mu.Unlock()
	if fn == nil {
		return runnerhost.ShellExecResult{ExitCode: 0}, nil
	}
	return fn(ctx, req)
}

func (r *scriptRunner) CancelStage(_ context.Context, sessionID, _ string) error {
	r.mu.Lock()
	r.cancels = append(r.cancels, sessionID)
	r.mu.Unlock()
	return nil
}

func (r *scriptRunner) PauseEnv(context.Context, string, string) (string, error) { return "", nil }
func (r *scriptRunner) ResumeEnv(context.Context, string, string) error          { return nil }
func (r *scriptRunner) ExportPatch(context.Context, string, string, int) (runnerhost.PatchExport, error) {
	return runnerhost.PatchExport{}, nil
}
func (r *scriptRunner) DestroyEnv(context.Context, string, bool) error { return nil }
func (r *scriptRunner) Close(context.Context) error                    { return nil }

func TestRouter6TierPriorityAndGoalGate(t *testing.T) {
	ctx := context.Background()
	bp := &blueprint.FrozenBlueprint{
		FactoryName:    "route-demo",
		SchemaVersion:  "1.0.0",
		OnFailure:      "exit",
		MaxTotalVisits: 10,
		Stages: map[string]*blueprint.CompiledStage{
			"triage": {
				Key: "triage",
				Transitions: []blueprint.CompiledTransition{
					{Stage: "spec", Condition: "output.route == 'spec' || output.risk == 'high'", Weight: 1},
					{Stage: "impl", Condition: "output.route == 'impl'", Weight: 2},
					{Stage: "approve_path", Label: "[A] Approve"},
					{Stage: "semantic_path", When: "issue is simple question"},
					{Stage: "fallback_b", Unconditional: true, Weight: 1},
					{Stage: "fallback_a", Unconditional: true, Weight: 1},
				},
			},
			"spec": {Key: "spec", MaxVisits: 3},
			"impl": {
				Key:         "impl",
				GoalGate:    true,
				RetryTarget: "impl",
				MaxVisits:   3,
				Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
			"approve_path":  {Key: "approve_path"},
			"semantic_path": {Key: "semantic_path"},
			"fallback_a":    {Key: "fallback_a"},
			"fallback_b":    {Key: "fallback_b"},
		},
	}

	dCond, err := SelectNextStage(ctx, RouteInput{
		Blueprint: bp,
		Stage:     bp.Stages["triage"],
		Outcome:   "succeeded",
		Output:    map[string]any{"route": "spec"},
	})
	if err != nil || dCond.Tier != 2 || dCond.NextStage != "spec" {
		t.Fatalf("expected tier 2 condition -> spec, got %+v err=%v", dCond, err)
	}

	dLabel, err := SelectNextStage(ctx, RouteInput{
		Blueprint:      bp,
		Stage:          bp.Stages["triage"],
		Outcome:        "succeeded",
		PreferredLabel: "approve",
	})
	if err != nil || dLabel.Tier != 3 || dLabel.NextStage != "approve_path" {
		t.Fatalf("expected tier 3 label -> approve_path, got %+v err=%v", dLabel, err)
	}

	dSem, err := SelectNextStage(ctx, RouteInput{
		Blueprint: bp,
		Stage:     bp.Stages["triage"],
		Outcome:   "succeeded",
		SemanticRouter: func(_ context.Context, _, _, _, _ string, edges []blueprint.CompiledTransition) (SemanticChoice, error) {
			if len(edges) != 1 || edges[0].Stage != "semantic_path" {
				return SemanticChoice{}, fmt.Errorf("unexpected semantic edges: %+v", edges)
			}
			return SemanticChoice{ChosenEdgeIndex: 0, Rationale: "simple FAQ"}, nil
		},
	})
	if err != nil || dSem.Tier != 4 || dSem.NextStage != "semantic_path" || dSem.Rationale != "simple FAQ" {
		t.Fatalf("expected tier 4 semantic -> semantic_path, got %+v err=%v", dSem, err)
	}

	dFailExit, err := SelectNextStage(ctx, RouteInput{
		Blueprint: bp,
		Stage:     bp.Stages["triage"],
		Outcome:   "failed",
	})
	if err != nil || dFailExit.Tier != 5 || dFailExit.TerminalOutcome != "failed" || dFailExit.NextStage != "" {
		t.Fatalf("expected tier 5 onFailure=exit fail-closed, got %+v err=%v", dFailExit, err)
	}

	succeedStage := *bp.Stages["triage"]
	succeedStage.OnFailure = "succeed"
	dFailSucceed, err := SelectNextStage(ctx, RouteInput{
		Blueprint: bp,
		Stage:     &succeedStage,
		Outcome:   "failed",
	})
	if err != nil || !dFailSucceed.AuditDowngraded || dFailSucceed.NextStage != "fallback_a" {
		t.Fatalf("expected onFailure=succeed downgrade + fallback_a, got %+v err=%v", dFailSucceed, err)
	}

	dGoalRedirect, err := SelectNextStage(ctx, RouteInput{
		Blueprint:        bp,
		Stage:            bp.Stages["impl"],
		Outcome:          "succeeded",
		GoalGateOutcomes: map[string]string{"impl": "failed"},
		StageVisitCounts: map[string]int{"impl": 1},
	})
	if err != nil || dGoalRedirect.NextStage != "end" || dGoalRedirect.TerminalOutcome != "succeeded" {
		t.Fatalf("current stage succeeded should satisfy own goalGate, got %+v err=%v", dGoalRedirect, err)
	}

	dGoalUnsat, err := SelectNextStage(ctx, RouteInput{
		Blueprint:        bp,
		Stage:            &blueprint.CompiledStage{Key: "handoff", Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}}},
		Outcome:          "succeeded",
		GoalGateOutcomes: map[string]string{"impl": "failed"},
		StageVisitCounts: map[string]int{"impl": 1},
	})
	if err != nil || dGoalUnsat.Tier != 1 || dGoalUnsat.NextStage != "impl" {
		t.Fatalf("expected tier 1 goalGate redirect to impl, got %+v err=%v", dGoalUnsat, err)
	}

	dGoalExhausted, err := SelectNextStage(ctx, RouteInput{
		Blueprint:        bp,
		Stage:            &blueprint.CompiledStage{Key: "handoff", Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}}},
		Outcome:          "succeeded",
		GoalGateOutcomes: map[string]string{"impl": "failed"},
		StageVisitCounts: map[string]int{"impl": 3},
	})
	if err != nil || dGoalExhausted.Tier != 1 || dGoalExhausted.TerminalOutcome != "failed" {
		t.Fatalf("expected tier 1 goalGate fail when maxVisits exhausted, got %+v err=%v", dGoalExhausted, err)
	}
}

func TestL1ShellChecks8KiBFeedbackSelfRepairAndHybridVerdict(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	var (
		turnNum      atomic.Int32
		cleanupRan   atomic.Bool
		seenVerdict  atomic.Value
		repairPrompt atomic.Value
		secondSessID atomic.Value
	)

	runner := &scriptRunner{
		id:   "test-runner",
		tier: runnerhost.TierWorktree,
		onStage: func(_ context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			n := turnNum.Add(1)
			out := `{"verdict":"ready","attempt":` + fmt.Sprintf("%d", n) + `}`
			if n == 2 {
				repairPrompt.Store(req.Prompt)
				secondSessID.Store(req.SessionID)
			}
			evDelta, _ := json.Marshal(runnerhost.StreamEvent{
				StageRunID: req.StageRunID, SessionID: "sess-impl-1", Seq: int64(n*2 - 1), Kind: "delta", Data: out,
			})
			evDone, _ := json.Marshal(runnerhost.StreamEvent{
				StageRunID: req.StageRunID, SessionID: "sess-impl-1", Seq: int64(n * 2), Kind: "turn_completed",
			})
			_, _ = fx.logs.Append(req.FactoryID, req.StageRunID, evDelta)
			_, _ = fx.logs.Append(req.FactoryID, req.StageRunID, evDone)
			_ = os.WriteFile(filepath.Join(req.WorkspaceDir, "code.txt"), []byte(fmt.Sprintf("v%d\n", n)), 0o600)
			return runnerhost.StageExecResult{
				SessionID:  "sess-impl-1",
				Reattached: n >= 2,
				Output:     out,
				LastSeq:    int64(n * 2),
			}, nil
		},
		onShell: func(_ context.Context, req runnerhost.ShellExecRequest) (runnerhost.ShellExecResult, error) {
			if req.Command == "cleanup-cmd" {
				cleanupRan.Store(true)
				return runnerhost.ShellExecResult{ExitCode: 0}, nil
			}
			seenVerdict.Store(req.Env[EnvAgentVerdict])
			if turnNum.Load() == 1 {
				bigErr := strings.Repeat("E", 16*1024) + "TAIL_MARKER_8K"
				return runnerhost.ShellExecResult{
					ExitCode:   1,
					StderrTail: bigErr,
				}, nil
			}
			return runnerhost.ShellExecResult{ExitCode: 0}, nil
		},
	}

	mgr := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgr.RegisterRunner(runner)

	bp := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "l1-demo",
		SafetyPreset:  model.SafetyBalanced,
		ForemanWorker: "coder",
		OnFailure:     "exit",
		Checkpoint:    blueprint.CompiledCheckpointConfig{GitBranch: true},
		StageOrder:    []string{"implement"},
		Workers: map[string]*blueprint.CompiledWorker{
			"coder": {Name: "coder", Role: "implement"},
		},
		Stages: map[string]*blueprint.CompiledStage{
			"implement": {
				Key:                "implement",
				Kind:               "agent",
				Worker:             "coder",
				Runner:             "test-runner",
				WorkspaceIsolation: "local_repo",
				ThreadID:           "impl-thread",
				Prompt:             "implement feature",
				Checks: &blueprint.CompiledChecks{
					Mode:             "hybrid",
					MaxIterations:    3,
					TimeoutMS:        30_000,
					TimeoutAction:    "iterate",
					OnFailureCleanup: "cleanup-cmd",
					Commands:         []blueprint.CheckCommand{{Name: "unit", Run: "go test ./..."}},
				},
				Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}

	svc := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgr})
	started, err := svc.StartRun(ctx, StartRunRequest{
		FactoryID:   fx.factoryID,
		Blueprint:   bp,
		WorkDir:     fx.repoDir,
		ExecuteSync: true,
	})
	if err != nil {
		t.Fatalf("StartRun failed: %v", err)
	}
	if started.Status != model.BlueprintRunSucceeded {
		t.Fatalf("expected succeeded after L1 self-repair, got %s", started.Status)
	}
	if turnNum.Load() != 2 {
		t.Fatalf("expected 2 turns (1 fail + 1 repair), got %d", turnNum.Load())
	}
	if !cleanupRan.Load() {
		t.Fatalf("expected onFailureCleanup command to execute")
	}
	if seenVerdict.Load() != "ready" {
		t.Fatalf("expected FACTORY_AGENT_VERDICT=ready in hybrid mode, got %v", seenVerdict.Load())
	}
	if secondSessID.Load() != "sess-impl-1" {
		t.Fatalf("expected L1 self-repair to reuse same thread/session sess-impl-1, got %v", secondSessID.Load())
	}
	fb := repairPrompt.Load().(string)
	if !strings.Contains(fb, "TAIL_MARKER_8K") || len(fb) > MaxStderrRingBytes+512 {
		t.Fatalf("expected 8KiB capped tail containing marker, len=%d", len(fb))
	}
	detail, err := svc.GetRun(ctx, started.RunID)
	if err != nil || len(detail.Stages) != 1 || !strings.Contains(detail.Stages[0].ResultJSON, `"attempt":2`) ||
		strings.Contains(detail.Stages[0].ResultJSON, `"attempt":1`) {
		t.Fatalf("expected clean round-2 JSON output without round-1 bleed, got %+v err=%v", detail.Stages, err)
	}
	rebuilt := svc.reconstructReattachedOutput(fx.factoryID, detail.Stages[0].StageRunID, "")
	if rebuilt != `{"verdict":"ready","attempt":2}` {
		t.Fatalf("reconstructReattachedOutput bled prior turn across turn_completed: got %q", rebuilt)
	}
}

func TestFinalOutputSchemaValidationAndSelfRepair(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	schema := map[string]any{
		"type":                 "object",
		"required":             []any{"route", "score"},
		"additionalProperties": false,
		"properties": map[string]any{
			"route": map[string]any{"type": "string", "enum": []any{"spec", "implement"}},
			"score": map[string]any{"type": "integer", "minimum": float64(1)},
		},
	}

	var calls atomic.Int32
	runner := &scriptRunner{
		id:   "schema-runner",
		tier: runnerhost.TierLocalRepo,
		onStage: func(_ context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			n := calls.Add(1)
			switch n {
			case 1:
				return runnerhost.StageExecResult{SessionID: "sess-schema", Output: "", LastSeq: 1}, nil
			case 2:
				return runnerhost.StageExecResult{SessionID: "sess-schema", Output: `{"route":"bad","score":0,"extra":true}`, LastSeq: 2}, nil
			default:
				return runnerhost.StageExecResult{SessionID: "sess-schema", Output: `{"route":"implement","score":5}`, LastSeq: 3}, nil
			}
		},
	}

	mgr := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgr.RegisterRunner(runner)
	bp := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "schema-demo",
		ForemanWorker: "triager",
		StageOrder:    []string{"triage"},
		Workers:       map[string]*blueprint.CompiledWorker{"triager": {Name: "triager", Role: "triage"}},
		Stages: map[string]*blueprint.CompiledStage{
			"triage": {
				Key:                "triage",
				Kind:               "prompt",
				Worker:             "triager",
				Runner:             "schema-runner",
				WorkspaceIsolation: "readonly_shared",
				OutputsSchema:      schema,
				Prompt:             "classify",
				Transitions:        []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}

	svc := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgr})
	res, err := svc.StartRun(ctx, StartRunRequest{
		FactoryID: fx.factoryID,
		Blueprint: bp,
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	step, err := svc.Step(ctx, res.RunID)
	if err != nil {
		t.Fatalf("Step failed: %v", err)
	}
	if step.Status != StepCompleted || step.OutputRepairs != 2 || calls.Load() != 3 {
		t.Fatalf("expected 2 schema self-repairs and completion, got step=%+v calls=%d", step, calls.Load())
	}
}

func TestControlEpochPauseAndCancelRaceNeverOverwritesWithFailed(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	entered := make(chan struct{})
	var calls atomic.Int32
	runner := &scriptRunner{
		id:   "pause-runner",
		tier: runnerhost.TierLocalRepo,
		onStage: func(sctx context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			if calls.Add(1) == 1 {
				if req.OnEvent != nil {
					req.OnEvent(runnerhost.StreamEvent{SessionID: "sess-pause", Seq: 1, Kind: "delta", Data: "working"})
				}
				close(entered)
				<-sctx.Done()
				return runnerhost.StageExecResult{SessionID: "sess-pause", LastSeq: 1}, errors.New("stream interrupted after pause")
			}
			return runnerhost.StageExecResult{SessionID: "sess-pause-2", Output: `{"ok":true}`, LastSeq: 2}, nil
		},
	}

	mgr := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgr.RegisterRunner(runner)
	bp := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "pause-demo",
		ForemanWorker: "coder",
		StageOrder:    []string{"implement"},
		Workers:       map[string]*blueprint.CompiledWorker{"coder": {Name: "coder", Role: "implement"}},
		Stages: map[string]*blueprint.CompiledStage{
			"implement": {
				Key:                "implement",
				Kind:               "agent",
				Worker:             "coder",
				Runner:             "pause-runner",
				WorkspaceIsolation: "local_repo",
				Prompt:             "work",
				Transitions:        []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}

	svc := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgr})
	started, err := svc.StartRun(ctx, StartRunRequest{
		FactoryID: fx.factoryID,
		Blueprint: bp,
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	stepDone := make(chan StepOutcome, 1)
	go func() {
		out, _ := svc.Step(ctx, started.RunID)
		stepDone <- out
	}()

	<-entered
	if err := svc.PauseRun(ctx, started.RunID, "operator pause"); err != nil {
		t.Fatalf("PauseRun: %v", err)
	}
	outcome := <-stepDone
	if outcome.Status != StepCancelled && outcome.Status != StepYielded {
		t.Fatalf("expected cancelled/yielded on pause race, got %+v", outcome)
	}

	detail, err := svc.GetRun(ctx, started.RunID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if detail.Status != model.BlueprintRunPaused || detail.ControlEpoch != 1 {
		t.Fatalf("pause race overwrote run status: status=%s epoch=%d", detail.Status, detail.ControlEpoch)
	}
	if len(detail.Stages) != 1 || detail.Stages[0].Status != model.StageRunCancelled {
		t.Fatalf("expected paused stage to finalize as cancelled (never failed), got %+v", detail.Stages)
	}

	if err := svc.ResumeRun(ctx, started.RunID); err != nil {
		t.Fatalf("ResumeRun: %v", err)
	}
	finalStatus, err := svc.RunToCompletion(ctx, started.RunID)
	if err != nil || finalStatus != model.BlueprintRunSucceeded {
		t.Fatalf("expected succeeded after resume, got %s err=%v", finalStatus, err)
	}
}

func TestHotRestartTakeoverReattachZeroDuplicateEventsAndCheckpoints(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	bp := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "reattach-demo",
		ForemanWorker: "coder",
		Checkpoint:    blueprint.CompiledCheckpointConfig{GitBranch: true},
		StageOrder:    []string{"implement"},
		Workers:       map[string]*blueprint.CompiledWorker{"coder": {Name: "coder", Role: "implement"}},
		Stages: map[string]*blueprint.CompiledStage{
			"implement": {
				Key:                "implement",
				Kind:               "agent",
				Worker:             "coder",
				Runner:             "reattach-runner",
				WorkspaceIsolation: "local_repo",
				Prompt:             "implement feature",
				OutputsSchema: map[string]any{
					"type":     "object",
					"required": []any{"done"},
					"properties": map[string]any{
						"done": map[string]any{"type": "boolean"},
					},
				},
				Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}

	svc1 := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, BootID: "boot-1"})
	started, err := svc1.StartRun(ctx, StartRunRequest{
		FactoryID: fx.factoryID,
		Blueprint: bp,
		WorkDir:   fx.repoDir,
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	stageRunID := model.NewUUIDv7()
	now := model.NowMS()
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		agentID, err := ensureWorkerAgentTx(wctx, tx, fx.factoryID, "coder", bp, now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx,
			`UPDATE blueprint_runs SET status = 'running', current_stage_key = 'implement' WHERE id = ?`,
			started.RunID,
		); err != nil {
			return err
		}
		_, err = tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (
			     id, factory_id, blueprint_run_id, stage_key, ordinal, visit_num, attempt_num,
			     agent_id, status, workspace_isolation, workspace_path,
			     openhands_conversation_id, last_durable_seq, controller_boot_id,
			     started_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, 'implement', 1, 1, 1, ?, 'running', 'local_repo', ?, 'sess-live-1', 0, 'boot-1', ?, ?, ?)`,
			stageRunID, fx.factoryID, started.RunID, agentID, fx.repoDir, now, now, now,
		)
		return err
	}); err != nil {
		t.Fatalf("seed crashed running stage: %v", err)
	}

	ev1, _ := json.Marshal(runnerhost.StreamEvent{
		StageRunID: stageRunID, SessionID: "sess-live-1", Seq: 1, Kind: "delta", Data: `{"done":`,
	})
	ev2, _ := json.Marshal(runnerhost.StreamEvent{
		StageRunID: stageRunID, SessionID: "sess-live-1", Seq: 2, Kind: "delta", Data: ` `,
	})
	if _, err := fx.logs.Append(fx.factoryID, stageRunID, ev1); err != nil {
		t.Fatalf("append pre-crash delta 1: %v", err)
	}
	if _, err := fx.logs.Append(fx.factoryID, stageRunID, ev2); err != nil {
		t.Fatalf("append pre-crash delta 2: %v", err)
	}

	var reattachReq atomic.Value
	runner2 := &scriptRunner{
		id:   "reattach-runner",
		tier: runnerhost.TierLocalRepo,
		onStage: func(_ context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			reattachReq.Store(req)
			ev3, _ := json.Marshal(runnerhost.StreamEvent{
				StageRunID: req.StageRunID, SessionID: req.SessionID, Seq: 3, Kind: "delta", Data: `true}`,
			})
			_, _ = fx.logs.Append(req.FactoryID, req.StageRunID, ev3)
			_ = os.WriteFile(filepath.Join(req.WorkspaceDir, "reattached.txt"), []byte("ok\n"), 0o600)
			return runnerhost.StageExecResult{
				SessionID:  req.SessionID,
				Reattached: true,
				Output:     `true}`,
				LastSeq:    3,
			}, nil
		},
	}

	mgr2 := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgr2.RegisterRunner(runner2)
	svc2 := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgr2, BootID: "boot-2"})

	takeoverStart := time.Now()
	if err := svc2.Start(ctx); err != nil {
		t.Fatalf("svc2.Start: %v", err)
	}
	defer func() { _ = svc2.Stop(context.Background()) }()

	deadline := time.Now().Add(5 * time.Second)
	var detail BlueprintRunDetail
	for time.Now().Before(deadline) {
		detail, err = svc2.GetRun(ctx, started.RunID)
		if err == nil && detail.Status == model.BlueprintRunSucceeded {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if detail.Status != model.BlueprintRunSucceeded {
		t.Fatalf("hot-restart takeover did not complete within 5s: %+v", detail)
	}
	if elapsed := time.Since(takeoverStart); elapsed > 5*time.Second {
		t.Fatalf("takeover took %s > 5s", elapsed)
	}

	gotReq := reattachReq.Load().(runnerhost.StageExecRequest)
	if gotReq.SessionID != "sess-live-1" || gotReq.AfterSeq != 2 || gotReq.Prompt != "" {
		t.Fatalf("expected reattach with SessionID=sess-live-1 AfterSeq=2 Prompt='', got %+v", gotReq)
	}
	if len(detail.Stages) != 1 || detail.Stages[0].GitCommitSHA == "" {
		t.Fatalf("expected single reattached stage with git commit sha, got %+v", detail.Stages)
	}

	dupCP, err := checkpoint.RecordStageCheckpoint(ctx, fx.st, checkpoint.GitCheckpointRequest{
		BlueprintRunID: started.RunID,
		StageRunID:     stageRunID,
		StageKey:       "implement",
		AttemptNum:     1,
		WorkspaceDir:   fx.repoDir,
		GitEnabled:     true,
		CAS:            fx.cas,
	})
	if err != nil || !dupCP.Reused || dupCP.CommitSHA != detail.Stages[0].GitCommitSHA {
		t.Fatalf("expected zero second git checkpoint (reused=true), got %+v err=%v", dupCP, err)
	}

	chunk, err := svc2.TailStageLogs(fx.factoryID, stageRunID, 0, 4096)
	if err != nil || !chunk.EOF || strings.Count(chunk.Data, `"seq":1`) != 1 ||
		strings.Count(chunk.Data, `"seq":2`) != 1 || strings.Count(chunk.Data, `"seq":3`) != 1 {
		t.Fatalf("expected zero duplicate Tier 2 log events, got chunk=%+v err=%v", chunk, err)
	}
}

func TestStartRunFreezeDedupSafetyTighteningAndBenchmarks(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	rootDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootDir, "workers", "foreman"), 0o700); err != nil {
		t.Fatalf("mkdir workers: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(rootDir, "benchmarks", "smoke", "tasks"), 0o700); err != nil {
		t.Fatalf("mkdir benchmarks: %v", err)
	}

	factoryYAMLv1 := `schemaVersion: "1.0.0"
name: freeze-demo
safetyPreset: permissive
workerDefaults:
  model: claude-sonnet-4-6
repositories:
  - owner: acme
    name: demo
blueprint:
  worker: foreman
  start:
    to: step1
  stages:
    step1:
      kind: prompt
      worker: foreman
      prompt: "v1 prompt"
      to: end
`
	if err := os.WriteFile(filepath.Join(rootDir, "factory.yaml"), []byte(factoryYAMLv1), 0o600); err != nil {
		t.Fatalf("write factory.yaml: %v", err)
	}
	workerPath := filepath.Join(rootDir, "workers", "foreman", "worker.md")
	if err := os.WriteFile(workerPath, []byte("---\nworkerRole: foreman\n---\nlead\n"), 0o600); err != nil {
		t.Fatalf("write worker.md: %v", err)
	}
	suiteYAML := `name: Smoke Suite
worker: foreman
configurations:
  - name: cfg-a
  - name: cfg-b
tasks:
  - t1
`
	if err := os.WriteFile(filepath.Join(rootDir, "benchmarks", "smoke", "suite.yaml"), []byte(suiteYAML), 0o600); err != nil {
		t.Fatalf("write suite.yaml: %v", err)
	}
	taskYAML := `title: Fix bug
prompt: fix it
successCriteria: tests pass
startingRepoRefs:
  - github:acme/demo@0123456789abcdef0123456789abcdef01234567
`
	if err := os.WriteFile(filepath.Join(rootDir, "benchmarks", "smoke", "tasks", "t1.yaml"), []byte(taskYAML), 0o600); err != nil {
		t.Fatalf("write task yaml: %v", err)
	}

	var (
		mgr     *runnerhost.Manager
		openSeq atomic.Int32
	)
	rpc := &testHostRPC{
		onOpen: func(_ wire.HostAgentOpenParams) wire.HostAgentOpenResult {
			sid := fmt.Sprintf("host-sess-%d", openSeq.Add(1))
			return wire.HostAgentOpenResult{SessionID: sid, LastSeq: 0}
		},
		onSendTurn: func(p wire.HostAgentSendTurnParams) wire.HostAgentSendTurnResult {
			go func() {
				mgr.HandleHostAgentEvent(wire.HostAgentEventNotification{
					SessionID: p.SessionID,
					Seq:       1,
					Kind:      "delta",
					Text:      `{"prompt":"` + p.Prompt + `"}`,
				})
				mgr.HandleHostAgentEvent(wire.HostAgentEventNotification{
					SessionID: p.SessionID,
					Seq:       2,
					Kind:      "completed",
				})
			}()
			return wire.HostAgentSendTurnResult{TurnID: "turn-1", Accepted: true}
		},
	}
	mgr = runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs, Peer: rpc})

	svc := NewService(ServiceConfig{
		Store:              fx.st,
		Logs:               fx.logs,
		CAS:                fx.cas,
		Runners:            mgr,
		GlobalSafetyPreset: model.SafetyStrict,
	})

	start1, err := svc.StartRun(ctx, StartRunRequest{
		FactoryID:      fx.factoryID,
		RootDir:        rootDir,
		OriginDedupKey: "dedup-1",
	})
	if err != nil {
		t.Fatalf("StartRun v1: %v", err)
	}
	if start1.SafetyPreset != model.SafetyStrict {
		t.Fatalf("expected monotonic safety tightening to strict, got %s", start1.SafetyPreset)
	}
	if !strings.Contains(start1.WorkspaceKey, "--") {
		t.Fatalf("expected sanitized--sha256[:16] workspace key, got %q", start1.WorkspaceKey)
	}

	startDup, err := svc.StartRun(ctx, StartRunRequest{
		FactoryID:      fx.factoryID,
		RootDir:        rootDir,
		OriginDedupKey: "dedup-1",
	})
	if err != nil || !startDup.Deduplicated || startDup.RunID != start1.RunID {
		t.Fatalf("expected origin_dedup_key dedup, got %+v err=%v", startDup, err)
	}

	factoryYAMLv2 := strings.Replace(factoryYAMLv1, "v1 prompt", "v2 prompt", 1)
	if err := os.WriteFile(filepath.Join(rootDir, "factory.yaml"), []byte(factoryYAMLv2), 0o600); err != nil {
		t.Fatalf("hot-edit factory.yaml: %v", err)
	}
	changed, _, _, err := svc.ReloadFactory(ctx, fx.factoryID, rootDir)
	if err != nil || !changed {
		t.Fatalf("expected LKG reload changed=true, got changed=%v err=%v", changed, err)
	}

	status1, err := svc.RunToCompletion(ctx, start1.RunID)
	if err != nil || status1 != model.BlueprintRunSucceeded {
		t.Fatalf("run1 completion failed: %s err=%v", status1, err)
	}
	det1, err := svc.GetRun(ctx, start1.RunID)
	if err != nil || len(det1.Stages) != 1 || !strings.Contains(det1.Stages[0].ResultJSON, "v1 prompt") {
		t.Fatalf("in-flight run snapshot must remain frozen at v1 prompt, got %+v", det1.Stages)
	}

	runs, err := svc.ListRuns(ctx, fx.factoryID, model.BlueprintRunSucceeded, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("ListRuns failed: %+v err=%v", runs, err)
	}

	rep1, err := svc.RunBenchmark(ctx, BenchmarkRunRequest{
		FactoryID: fx.factoryID,
		RootDir:   rootDir,
		SuiteSlug: "smoke",
		WorkDir:   fx.repoDir,
	})
	if err != nil || rep1.TotalCount != 2 || rep1.PassCount != 2 {
		t.Fatalf("RunBenchmark failed: %+v err=%v", rep1, err)
	}

	rep2 := rep1
	rep2.PassCount = 1
	rep2.Trials = []BenchmarkTrialResult{
		{ConfigName: "cfg-a", TaskSlug: "t1", Passed: true},
		{ConfigName: "cfg-b", TaskSlug: "t1", Passed: false},
	}
	cmp := CompareBenchmarks(rep1, rep2)
	if cmp.PassDelta != -1 || len(cmp.RegressedTasks) != 1 || cmp.RegressedTasks[0] != "cfg-b:t1" {
		t.Fatalf("unexpected CompareBenchmarks: %+v", cmp)
	}

	unpinnedBP := &blueprint.FrozenBlueprint{
		Benchmarks: map[string]*blueprint.BenchmarkSuite{
			"bad": {
				Slug: "bad",
				Tasks: []blueprint.BenchmarkTask{{
					Slug:             "t1",
					StartingRepoRefs: []blueprint.StartingRepoRef{{Ref: "main"}},
				}},
			},
		},
	}
	if _, err := svc.RunBenchmark(ctx, BenchmarkRunRequest{
		FactoryID: fx.factoryID,
		Blueprint: unpinnedBP,
		SuiteSlug: "bad",
	}); err == nil {
		t.Fatalf("expected RunBenchmark to reject non-40-char SHA ref")
	}
}

type testHostRPC struct {
	onOpen     func(wire.HostAgentOpenParams) wire.HostAgentOpenResult
	onSendTurn func(wire.HostAgentSendTurnParams) wire.HostAgentSendTurnResult
	onCancel   func(wire.HostAgentCancelParams)
}

func (r *testHostRPC) Call(_ context.Context, method string, params any, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	switch method {
	case wire.MethodHostAgentOpenOrReattach:
		var p wire.HostAgentOpenParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		res := r.onOpen(p)
		if out != nil {
			b, _ := json.Marshal(res)
			return json.Unmarshal(b, out)
		}
		return nil
	case wire.MethodHostAgentSendTurn:
		var p wire.HostAgentSendTurnParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		res := wire.HostAgentSendTurnResult{TurnID: "turn-1", Accepted: true}
		if r.onSendTurn != nil {
			res = r.onSendTurn(p)
		}
		if out != nil {
			b, _ := json.Marshal(res)
			return json.Unmarshal(b, out)
		}
		return nil
	case wire.MethodHostAgentCancel:
		if r.onCancel != nil {
			var p wire.HostAgentCancelParams
			_ = json.Unmarshal(raw, &p)
			r.onCancel(p)
		}
		return nil
	default:
		return runnerhost.ErrNoHostPeer
	}
}

func (r *testHostRPC) Notify(_ string, _ any) error {
	return nil
}

func TestSxSDrainStopDetachesWithoutCancellingLiveAgentAndReattaches(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	bp := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "sxs-drain-demo",
		ForemanWorker: "coder",
		Checkpoint:    blueprint.CompiledCheckpointConfig{GitBranch: false},
		StageOrder:    []string{"implement"},
		Workers:       map[string]*blueprint.CompiledWorker{"coder": {Name: "coder", Role: "implement"}},
		Stages: map[string]*blueprint.CompiledStage{
			"implement": {
				Key:                "implement",
				Kind:               "agent",
				Worker:             "coder",
				WorkspaceIsolation: "local_repo",
				Prompt:             "long running turn",
				OutputsSchema: map[string]any{
					"type":     "object",
					"required": []any{"done"},
					"properties": map[string]any{
						"done": map[string]any{"type": "boolean"},
					},
				},
				Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}

	var (
		mgr1           *runnerhost.Manager
		mgr2           *runnerhost.Manager
		cancelCount    atomic.Int32
		reattachParams atomic.Value
		firstDeltaSent = make(chan struct{})
	)

	rpc1 := &testHostRPC{
		onOpen: func(_ wire.HostAgentOpenParams) wire.HostAgentOpenResult {
			return wire.HostAgentOpenResult{SessionID: "sess-sxs-1", LastSeq: 0}
		},
		onSendTurn: func(p wire.HostAgentSendTurnParams) wire.HostAgentSendTurnResult {
			go func() {
				mgr1.HandleHostAgentEvent(wire.HostAgentEventNotification{
					SessionID: p.SessionID,
					Seq:       1,
					Kind:      "delta",
					Text:      `{"done": `,
				})
				close(firstDeltaSent)
			}()
			return wire.HostAgentSendTurnResult{TurnID: "turn-sxs-1", Accepted: true}
		},
		onCancel: func(_ wire.HostAgentCancelParams) {
			cancelCount.Add(1)
		},
	}
	mgr1 = runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs, Peer: rpc1})
	svc1 := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgr1, BootID: "boot-sxs-1"})
	if err := svc1.Start(ctx); err != nil {
		t.Fatalf("svc1.Start: %v", err)
	}

	started, err := svc1.StartRun(ctx, StartRunRequest{
		FactoryID: fx.factoryID,
		Blueprint: bp,
		WorkDir:   fx.repoDir,
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	select {
	case <-firstDeltaSent:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for first delta")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		det, err := svc1.GetRun(ctx, started.RunID)
		if err == nil && len(det.Stages) == 1 && det.Stages[0].ConversationID == "sess-sxs-1" {
			logChunk, lErr := svc1.TailStageLogs(fx.factoryID, det.Stages[0].StageRunID, 0, 4096)
			if lErr == nil && strings.Contains(logChunk.Data, `"seq":1`) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}

	stopCtx, stopCancel := context.WithTimeout(ctx, 3*time.Second)
	defer stopCancel()
	if err := svc1.Stop(stopCtx); err != nil {
		t.Fatalf("svc1.Stop failed: %v", err)
	}

	if cancelCount.Load() != 0 {
		t.Fatalf("SxS Service.Stop must NOT cancel live host agent, got cancelCount=%d", cancelCount.Load())
	}
	midDetail, err := svc1.GetRun(ctx, started.RunID)
	if err != nil || midDetail.Status != model.BlueprintRunRunning {
		t.Fatalf("expected blueprint_run still running after SxS detach, got %+v err=%v", midDetail, err)
	}
	if len(midDetail.Stages) != 1 || midDetail.Stages[0].Status != model.StageRunRunning ||
		midDetail.Stages[0].ConversationID != "sess-sxs-1" {
		t.Fatalf("expected stage_run still running with persisted session after SxS detach, got %+v", midDetail.Stages)
	}

	rpc2 := &testHostRPC{
		onOpen: func(p wire.HostAgentOpenParams) wire.HostAgentOpenResult {
			reattachParams.Store(p)
			go func() {
				mgr2.HandleHostAgentEvent(wire.HostAgentEventNotification{
					SessionID: p.SessionID,
					Seq:       2,
					Kind:      "delta",
					Text:      `true}`,
				})
				mgr2.HandleHostAgentEvent(wire.HostAgentEventNotification{
					SessionID: p.SessionID,
					Seq:       3,
					Kind:      "completed",
				})
			}()
			return wire.HostAgentOpenResult{SessionID: p.SessionID, Reattached: true, LastSeq: 1}
		},
		onCancel: func(_ wire.HostAgentCancelParams) {
			cancelCount.Add(1)
		},
	}
	mgr2 = runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs, Peer: rpc2})
	svc2 := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgr2, BootID: "boot-sxs-2"})
	if err := svc2.Start(ctx); err != nil {
		t.Fatalf("svc2.Start: %v", err)
	}
	defer func() { _ = svc2.Stop(context.Background()) }()

	var finalDet BlueprintRunDetail
	takeoverDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(takeoverDeadline) {
		finalDet, err = svc2.GetRun(ctx, started.RunID)
		if err == nil && finalDet.Status == model.BlueprintRunSucceeded {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalDet.Status != model.BlueprintRunSucceeded {
		t.Fatalf("SxS takeover did not succeed: %+v", finalDet)
	}
	if cancelCount.Load() != 0 {
		t.Fatalf("expected zero host.agent.cancel calls across SxS handoff, got %d", cancelCount.Load())
	}
	rp := reattachParams.Load().(wire.HostAgentOpenParams)
	if rp.SessionID != "sess-sxs-1" || rp.AfterSeq != 1 {
		t.Fatalf("expected open_or_reattach(session=sess-sxs-1, after_seq=1), got %+v", rp)
	}
	if len(finalDet.Stages) != 1 || finalDet.Stages[0].ResultJSON != `{"done":true}` {
		t.Fatalf("expected single stage with clean reconstructed JSON {\"done\":true}, got %+v", finalDet.Stages)
	}
	chunk, err := svc2.TailStageLogs(fx.factoryID, finalDet.Stages[0].StageRunID, 0, 4096)
	if err != nil || strings.Count(chunk.Data, `"seq":1`) != 1 ||
		strings.Count(chunk.Data, `"seq":2`) != 1 || strings.Count(chunk.Data, `"seq":3`) != 1 {
		t.Fatalf("expected zero duplicate Tier 2 events across SxS detach+reattach, got %+v err=%v", chunk, err)
	}
}

func TestParallelAndForEachIsolationFenceCASAndCrashSkip(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	if err := ValidateParallelBranchIsolation(&blueprint.CompiledStage{Key: "b1", Kind: "agent"}); !errors.Is(err, ErrParallelIsolationRequired) {
		t.Fatalf("expected ErrParallelIsolationRequired, got %v", err)
	}
	if err := ValidateParallelBranchIsolation(&blueprint.CompiledStage{
		Key: "b2", Kind: "agent", WorkspaceIsolation: "local_repo",
	}); !errors.Is(err, ErrParallelLocalRepoForbidden) {
		t.Fatalf("expected ErrParallelLocalRepoForbidden, got %v", err)
	}
	if err := ValidateParallelBranchIsolation(&blueprint.CompiledStage{
		Key: "b3", Kind: "agent", WorkspaceIsolation: "readonly_shared",
	}); !errors.Is(err, ErrParallelWriteRequiresIso) {
		t.Fatalf("expected ErrParallelWriteRequiresIso for write agent on readonly_shared, got %v", err)
	}
	if err := ValidateParallelBranchIsolation(&blueprint.CompiledStage{
		Key: "b4", Kind: "prompt", WorkspaceIsolation: "readonly_shared",
	}); err != nil {
		t.Fatalf("expected read-only prompt on readonly_shared allowed, got %v", err)
	}
	if err := ValidateParallelBranchIsolation(&blueprint.CompiledStage{
		Key: "b5", Kind: "agent", WorkspaceIsolation: "worktree",
	}); err != nil {
		t.Fatalf("expected write agent on worktree allowed, got %v", err)
	}
	if err := ValidateParallelBranchIsolation(&blueprint.CompiledStage{
		Key: "b6", Kind: "agent", WorkspaceIsolation: "readonly_shared",
		Extensions: map[string]any{"x-readOnly": true},
	}); err != nil {
		t.Fatalf("expected x-readOnly agent on readonly_shared allowed, got %v", err)
	}
	if _, _, ok := findNextTriggeredGate(
		&loadedBlueprintRun{},
		&blueprint.CompiledStage{Gates: []blueprint.CompiledGate{
			{Name: "auto_g", Mode: "auto"},
			{Name: "human_g", Mode: "human"},
		}},
		"after", 0, nil,
	); !ok {
		t.Fatalf("expected YAML default mode='human' gate to trigger in after-phase while skipping 'auto'")
	}

	reFence := regexp.MustCompile(`(?s)^<untrusted-([0-9a-f]{16})>\n(.*)\n</untrusted-([0-9a-f]{16})>$`)
	bigItem := []byte(strings.Repeat("Z", store.CASThresholdBytes+2048))
	fencedBig, casSHA, err := FenceUntrustedItem(bigItem, fx.cas)
	if err != nil || casSHA == "" {
		t.Fatalf("expected >64KiB forEach item CAS offload, got sha=%q err=%v", casSHA, err)
	}
	matches := reFence.FindStringSubmatch(fencedBig)
	if len(matches) != 4 || matches[1] != matches[3] {
		t.Fatalf("invalid random untrusted fence format: %q", fencedBig[:min(len(fencedBig), 120)])
	}
	if len(fencedBig) > ForEachPreviewMaxChars+200 {
		t.Fatalf("expected 300-char preview only for CAS-offloaded item, got len=%d", len(fencedBig))
	}
	if _, err := fx.cas.Get(casSHA); err != nil {
		t.Fatalf("expected CAS blob %s readable: %v", casSHA, err)
	}

	tooMany := make([]any, MaxForEachItems+1)
	for i := range tooMany {
		tooMany[i] = i
	}
	overBP := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "foreach-limit",
		ForemanWorker: "coder",
		StageOrder:    []string{"fan"},
		Workers:       map[string]*blueprint.CompiledWorker{"coder": {Name: "coder", Role: "implement"}},
		Stages: map[string]*blueprint.CompiledStage{
			"fan": {
				Key:                "fan",
				Kind:               "parallel",
				Worker:             "coder",
				WorkspaceIsolation: "readonly_shared",
				Extensions:         map[string]any{"forEach": tooMany},
				Branches:           []blueprint.CompiledStage{{Key: "item", Kind: "prompt", Worker: "coder", WorkspaceIsolation: "readonly_shared"}},
				Transitions:        []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}
	mgrLim := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	svcLim := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgrLim})
	overRes, err := svcLim.StartRun(ctx, StartRunRequest{
		FactoryID: fx.factoryID, Blueprint: overBP, ExecuteSync: true,
	})
	if err != nil || overRes.Status != model.BlueprintRunFailed {
		t.Fatalf("expected >200 forEach items to fail closed, got %+v err=%v", overRes, err)
	}

	var (
		inFlight atomic.Int32
		maxSeen  atomic.Int32
		execMu   sync.Mutex
		prompts  []string
	)
	runner := &scriptRunner{
		id:   "par-runner",
		tier: runnerhost.TierLocalRepo,
		onStage: func(_ context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxSeen.Load()
				if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			inFlight.Add(-1)
			execMu.Lock()
			prompts = append(prompts, req.Prompt)
			execMu.Unlock()
			return runnerhost.StageExecResult{SessionID: "par-" + req.StageRunID, Output: `{"ok":true}`}, nil
		},
	}
	mgr := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgr.RegisterRunner(runner)
	svc := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgr})

	feBP := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "foreach-crash-skip",
		ForemanWorker: "coder",
		StageOrder:    []string{"batch"},
		Workers:       map[string]*blueprint.CompiledWorker{"coder": {Name: "coder", Role: "implement"}},
		Stages: map[string]*blueprint.CompiledStage{
			"batch": {
				Key:                "batch",
				Kind:               "parallel",
				Worker:             "coder",
				MaxParallel:        2,
				JoinPolicy:         "wait_all",
				WorkspaceIsolation: "readonly_shared",
				Extensions: map[string]any{
					"forEach": []any{"item-0", "item-1", "item-2", strings.Repeat("B", store.CASThresholdBytes+512)},
				},
				Branches: []blueprint.CompiledStage{{
					Key:                "handle",
					Kind:               "prompt",
					Worker:             "coder",
					Runner:             "par-runner",
					WorkspaceIsolation: "readonly_shared",
					Prompt:             "process {{item}}",
				}},
				Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}

	started, err := svc.StartRun(ctx, StartRunRequest{FactoryID: fx.factoryID, Blueprint: feBP})
	if err != nil {
		t.Fatalf("StartRun forEach: %v", err)
	}
	parentStageID := model.NewUUIDv7()
	now := model.NowMS()
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		agentID, err := ensureWorkerAgentTx(wctx, tx, fx.factoryID, "coder", feBP, now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx, `UPDATE blueprint_runs SET status = 'running', current_stage_key = 'batch' WHERE id = ?`, started.RunID,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (
			     id, factory_id, blueprint_run_id, stage_key, ordinal, visit_num, attempt_num,
			     agent_id, status, workspace_isolation, started_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, 'batch', 1, 1, 1, ?, 'running', 'readonly_shared', ?, ?, ?)`,
			parentStageID, fx.factoryID, started.RunID, agentID, now, now, now,
		); err != nil {
			return err
		}
		for idx := 0; idx < 2; idx++ {
			if _, err := tx.ExecContext(
				wctx,
				`INSERT INTO stage_runs (
				     id, factory_id, blueprint_run_id, stage_key, ordinal, visit_num, attempt_num,
				     parent_stage_run_id, branch_index, agent_id, status, outcome,
				     workspace_isolation, result_jsonb, started_at_ms, finished_at_ms, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, ?, ?, 1, 1, ?, ?, ?, 'succeeded', 'succeeded', 'readonly_shared', jsonb(?), ?, ?, ?, ?)`,
				model.NewUUIDv7(), fx.factoryID, started.RunID, fmt.Sprintf("batch[%d]", idx), idx+2,
				parentStageID, idx, agentID, fmt.Sprintf(`{"reused":%d}`, idx), now, now, now, now,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed crashed parallel run: %v", err)
	}

	st, err := svc.RunToCompletion(ctx, started.RunID)
	if err != nil || st != model.BlueprintRunSucceeded {
		t.Fatalf("forEach crash recovery failed: status=%s err=%v", st, err)
	}
	if len(prompts) != 2 {
		t.Fatalf("expected crash recovery to skip 2 succeeded branches and run only 2, ran %d", len(prompts))
	}
	if maxSeen.Load() > 2 {
		t.Fatalf("maxParallel=2 exceeded: peak=%d", maxSeen.Load())
	}
	sawCASPreview := false
	for _, p := range prompts {
		if !strings.Contains(p, "<untrusted-") {
			t.Fatalf("expected random untrusted fence in branch prompt, got %q", p)
		}
		if strings.Contains(p, "[externalized_cas sha256=") {
			sawCASPreview = true
		}
	}
	if !sawCASPreview {
		t.Fatalf("expected >64KiB branch #3 item offloaded to CAS with preview")
	}
}

func TestL2ReviewQuorumHeterogeneityDiffLineFilterAndReadOnlyEnforcement(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	if err := ValidateReviewQuorumLanes([]ReviewLaneConfig{{ID: "a", Model: "m1"}}); !errors.Is(err, ErrReviewQuorumHeterogeneity) {
		t.Fatalf("expected heterogeneity error for 1 lane, got %v", err)
	}
	if err := ValidateReviewQuorumLanes([]ReviewLaneConfig{
		{ID: "a", Harness: "h1", Model: "same-model"},
		{ID: "b", Harness: "h1", Model: "same-model"},
	}); !errors.Is(err, ErrReviewQuorumHeterogeneity) {
		t.Fatalf("expected heterogeneity error for identical model+harness, got %v", err)
	}

	appSrc := "package app\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n"
	if err := os.WriteFile(filepath.Join(fx.repoDir, "app.go"), []byte(appSrc), 0o600); err != nil {
		t.Fatalf("write app.go: %v", err)
	}
	runGitCmd := func(args ...string) {
		t.Helper()
		if _, err := runEngineGit(ctx, fx.repoDir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	runGitCmd("add", "app.go")
	runGitCmd("-c", "commit.gpgsign=false", "-c", "user.name=T", "-c", "user.email=t@e", "commit", "-q", "-m", "add app.go")

	var mutateWorkspace atomic.Bool
	runner := &scriptRunner{
		id:   "rq-runner",
		tier: runnerhost.TierLocalRepo,
		onStage: func(_ context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			if req.Model == "gpt-5" && mutateWorkspace.Load() {
				_ = os.WriteFile(filepath.Join(req.WorkspaceDir, "evil.tmp"), []byte("x"), 0o600)
			}
			if req.Model == "claude-sonnet-4-6" {
				return runnerhost.StageExecResult{
					Output: `{"verdict":"pass_with_findings","summary":"minor note","findings":[` +
						`{"title":"Minor nit","file":"app.go","start":4,"end":4,"severity":"low"},` +
						`{"title":"Hallucinated line","file":"app.go","start":999,"end":999,"severity":"critical"}]}`,
				}, nil
			}
			return runnerhost.StageExecResult{
				Output: `{"verdict":"pass","summary":"looks good","findings":[]}`,
			}, nil
		},
	}
	mgr := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgr.RegisterRunner(runner)
	svc := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgr})

	cfg := ReviewQuorumConfig{
		FactoryID:       fx.factoryID,
		RunID:           "run-rq",
		WorkspaceDir:    fx.repoDir,
		MinPassRatio:    0.5,
		BlockOnSeverity: "high",
		MaxParallel:     1,
		Lanes: []ReviewLaneConfig{
			{ID: "lane-claude", Harness: "claude", Model: "claude-sonnet-4-6", Runner: "rq-runner"},
			{ID: "lane-gpt", Harness: "codex", Model: "gpt-5", Runner: "rq-runner"},
		},
	}

	sumOK, err := svc.RunReviewQuorum(ctx, cfg)
	if err != nil {
		t.Fatalf("RunReviewQuorum clean: %v", err)
	}
	if !sumOK.Passed || !sumOK.ReadOnlyPassed || sumOK.Verdict != ReviewVerdictPassWithFindings {
		t.Fatalf("expected clean pass_with_findings, got %+v", sumOK)
	}
	if sumOK.FindingsCount != 1 || sumOK.FilteredOutCount != 1 {
		t.Fatalf("expected 1 valid diff finding and 1 filtered hallucinated line, got %+v", sumOK)
	}

	mutateWorkspace.Store(true)
	sumDirty, err := svc.RunReviewQuorum(ctx, cfg)
	if err != nil {
		t.Fatalf("RunReviewQuorum dirty: %v", err)
	}
	if sumDirty.Passed || sumDirty.ReadOnlyPassed || sumDirty.Verdict != ReviewVerdictFail {
		t.Fatalf("expected ReadOnlyEnforcement failure on 1-byte write, got %+v", sumDirty)
	}
}

type spyChannelNotifier struct {
	mu      sync.Mutex
	prompts []ChannelApprovalPrompt
}

func (n *spyChannelNotifier) PromptApproval(_ context.Context, req ChannelApprovalPrompt) error {
	n.mu.Lock()
	n.prompts = append(n.prompts, req)
	n.mu.Unlock()
	return nil
}

func TestZeroSlotHumanGateRBACQuorumAntiDoubleVoteBotRedlineAndSubagent(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	var fakeNow atomic.Int64
	fakeNow.Store(1_700_000_000_000)

	var agentCalls atomic.Int32
	runner := &scriptRunner{
		id:   "gate-runner",
		tier: runnerhost.TierLocalRepo,
		onStage: func(_ context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			n := agentCalls.Add(1)
			return runnerhost.StageExecResult{
				SessionID: fmt.Sprintf("gs-%d", n),
				Output:    `{"summary":"plan ready"}`,
			}, nil
		},
	}
	mgr := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgr.RegisterRunner(runner)
	notifier := &spyChannelNotifier{}
	svc := NewService(ServiceConfig{
		Store:           fx.st,
		Logs:            fx.logs,
		CAS:             fx.cas,
		Runners:         mgr,
		ChannelNotifier: notifier,
		Now:             func() int64 { return fakeNow.Load() },
	})

	bp := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "gate-demo",
		ForemanWorker: "coder",
		StageOrder:    []string{"plan", "deploy", "abort"},
		Workers:       map[string]*blueprint.CompiledWorker{"coder": {Name: "coder", Role: "implement", MaxConcurrentRuns: 1}},
		Stages: map[string]*blueprint.CompiledStage{
			"plan": {
				Key:                "plan",
				Kind:               "agent",
				Worker:             "coder",
				Runner:             "gate-runner",
				WorkspaceIsolation: "local_repo",
				Prompt:             "draft plan",
				Gates: []blueprint.CompiledGate{{
					Name:             "release_signoff",
					Mode:             "after",
					Prompt:           "Approve release?",
					RequiredQuorum:   2,
					AllowSelfApprove: false,
				}},
				Extensions: map[string]any{
					"gateRBAC": map[string]any{
						"release_signoff": map[string]any{
							"approver_kind":      "role",
							"allowed_roles":      []string{"reviewer"},
							"requester_actor":    "alice",
							"allow_self_approve": false,
						},
					},
				},
				Transitions: []blueprint.CompiledTransition{
					{Stage: "deploy", Label: "ship"},
					{Stage: "abort", Unconditional: true},
				},
			},
			"deploy": {
				Key:                "deploy",
				Kind:               "agent",
				Worker:             "coder",
				Runner:             "gate-runner",
				WorkspaceIsolation: "local_repo",
				Prompt:             "deploy",
				Transitions:        []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
			"abort": {
				Key:                "abort",
				Kind:               "agent",
				Worker:             "coder",
				Runner:             "gate-runner",
				WorkspaceIsolation: "local_repo",
				Prompt:             "abort",
				Transitions:        []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}

	started, err := svc.StartRun(ctx, StartRunRequest{FactoryID: fx.factoryID, Blueprint: bp, WorkDir: fx.repoDir})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	step1, err := svc.Step(ctx, started.RunID)
	if err != nil || step1.Status != StepYielded {
		t.Fatalf("expected Step to yield at waiting_human gate, got %+v err=%v", step1, err)
	}
	detWait, err := svc.GetRun(ctx, started.RunID)
	if err != nil || detWait.Status != model.BlueprintRunWaitingHuman || len(detWait.Stages) != 1 ||
		detWait.Stages[0].Status != model.StageRunWaitingHuman {
		t.Fatalf("expected waiting_human persisted on run & stage, got %+v err=%v", detWait, err)
	}
	if len(notifier.prompts) != 1 || notifier.prompts[0].RiskLevel != model.RiskL3 {
		t.Fatalf("expected channel notifier to receive L3 approval card, got %+v", notifier.prompts)
	}

	var agentID string
	_ = fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		return tx.QueryRowContext(rctx, `SELECT agent_id FROM stage_runs WHERE id = ?`, detWait.Stages[0].StageRunID).Scan(&agentID)
	})
	admitRes, err := control.AdmitNextRunForAgent(ctx, fx.st, control.AdmitRunRequest{
		FactoryID: fx.factoryID, AgentID: agentID, ControllerBootID: "boot-1", NowMS: fakeNow.Load(),
	})
	if err != nil || admitRes.ActiveSlots != 0 {
		t.Fatalf("waiting_human MUST release maxConcurrentRuns slot (want active=0), got %+v err=%v", admitRes, err)
	}

	fakeNow.Add(24 * time.Hour.Milliseconds())
	expired, err := svc.ProcessExpiredApprovals(ctx)
	if err != nil || expired != 0 {
		t.Fatalf("non-expiring waiting_human must survive 24h silence, expired=%d err=%v", expired, err)
	}

	approvals, err := svc.ListApprovals(ctx, fx.factoryID, model.ApprovalPending, model.RiskL3)
	if err != nil || len(approvals) != 1 {
		t.Fatalf("expected 1 pending L3 approval, got %+v err=%v", approvals, err)
	}
	appID := approvals[0].ID

	if _, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ApprovalID: appID, Decision: "approved", RiskLevel: model.RiskL1,
		CallerKind: model.CallerBot, Actor: "bot:supervisor",
	}); !errors.Is(err, ErrForbiddenBotL3) {
		t.Fatalf("expected 403 ErrForbiddenBotL3 when bot attempts L3 approval (even spoofing RiskL1), got %v", err)
	}

	if _, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ApprovalID: appID, Decision: "approved", CallerKind: model.CallerHumanDesktop,
		Actor: "alice", ActorRoles: []string{"reviewer"},
	}); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("expected self-approval rejection for requester alice, got %v", err)
	}

	var forbErr *control.ForbiddenError
	if _, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ApprovalID: appID, Decision: "approved", CallerKind: model.CallerHumanDesktop,
		Actor: "mallory", ActorRoles: []string{"viewer"},
	}); !errors.Is(err, ErrApprovalForbidden) || !errors.As(err, &forbErr) || forbErr.HTTPStatus() != 403 {
		t.Fatalf("expected 403 RBAC ErrApprovalForbidden for non-reviewer mallory, got %v", err)
	}

	vote1, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ApprovalID: appID, Decision: "approved", Choice: "ship",
		CallerKind: model.CallerHumanDesktop, Actor: "bob", ActorRoles: []string{"reviewer"},
	})
	if err != nil || !vote1.PendingMoreVotes || vote1.ApprovedCount != 1 || vote1.RunResumed {
		t.Fatalf("expected 1/2 quorum pending vote, got %+v err=%v", vote1, err)
	}

	if _, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ApprovalID: appID, Decision: "approved", Choice: "ship",
		CallerKind: model.CallerHumanDesktop, Actor: "bob", ActorRoles: []string{"reviewer"},
	}); !errors.Is(err, ErrDuplicateApprovalVote) || !errors.Is(err, control.ErrConflict) {
		t.Fatalf("expected 409 anti-double-vote ErrDuplicateApprovalVote for bob, got %v", err)
	}

	vote2, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ApprovalID: appID, Decision: "approved", Choice: "ship",
		CallerKind: model.CallerHumanChannel, Actor: "carol", ActorRoles: []string{"reviewer"},
	})
	if err != nil || vote2.Status != model.ApprovalApproved || !vote2.RunResumed || vote2.ApprovedCount != 2 {
		t.Fatalf("expected 2/2 quorum approval and run resume, got %+v err=%v", vote2, err)
	}

	step2, err := svc.Step(ctx, started.RunID)
	if err != nil || step2.NextStageKey != "deploy" {
		t.Fatalf("expected gate choice 'ship' to route to deploy, got %+v err=%v", step2, err)
	}
	if agentCalls.Load() != 1 {
		t.Fatalf("resuming after after-gate MUST NOT re-run plan LLM turn, calls=%d", agentCalls.Load())
	}
	finalStatus, err := svc.RunToCompletion(ctx, started.RunID)
	if err != nil || finalStatus != model.BlueprintRunSucceeded {
		t.Fatalf("expected deploy to succeed, got %s err=%v", finalStatus, err)
	}

	toolAppID, err := svc.CreateApproval(ctx, CreateApprovalRequest{
		FactoryID: fx.factoryID, Type: model.ApprovalToolConfirmation, RiskLevel: model.RiskL2,
		Title: "Run linter", Prompt: "Allow lint fix?",
	})
	if err != nil {
		t.Fatalf("CreateApproval L2 tool: %v", err)
	}
	forbErr = nil
	if _, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ApprovalID: toolAppID, Decision: "approved", RiskLevel: model.RiskL2,
		CallerKind: model.CallerBot, Actor: "bot:sup",
	}); !errors.Is(err, ErrForbiddenBotToolApproval) || !errors.As(err, &forbErr) || forbErr.HTTPStatus() != 403 {
		t.Fatalf("expected 403 ErrForbiddenBotToolApproval when allow_worker_approvals=0, got %v", err)
	}
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(wctx, `UPDATE factories SET allow_worker_approvals = 1 WHERE id = ?`, fx.factoryID)
		return err
	}); err != nil {
		t.Fatalf("enable allow_worker_approvals: %v", err)
	}
	botOK, err := svc.DecideApproval(ctx, ApprovalDecideRequest{
		ApprovalID: toolAppID, Decision: "approved", RiskLevel: model.RiskL2,
		CallerKind: model.CallerBot, Actor: "bot:sup",
	})
	if err != nil || botOK.Status != model.ApprovalApproved {
		t.Fatalf("expected bot L2 tool_confirmation allowed when allow_worker_approvals=1, got %+v err=%v", botOK, err)
	}

	parentStageID := detWait.Stages[0].StageRunID
	callsBeforeSub := agentCalls.Load()
	sub1, err := svc.SummonSubagent(ctx, SummonSubagentRequest{
		BlueprintRunID: started.RunID, ParentStageRunID: parentStageID,
		SubagentKey: "research", Runner: "gate-runner", Prompt: "gather facts",
	})
	if err != nil || sub1.Reused || sub1.StageRunID == "" {
		t.Fatalf("SummonSubagent first call failed: %+v err=%v", sub1, err)
	}
	sub2, err := svc.SummonSubagent(ctx, SummonSubagentRequest{
		BlueprintRunID: started.RunID, ParentStageRunID: parentStageID,
		SubagentKey: "research", Runner: "gate-runner", Prompt: "gather facts",
	})
	if err != nil || !sub2.Reused || sub2.StageRunID != sub1.StageRunID || agentCalls.Load() != callsBeforeSub+1 {
		t.Fatalf("expected crash-recovery reuse of subagent FinalOutput, got %+v err=%v", sub2, err)
	}
	if _, err := svc.SummonSubagent(ctx, SummonSubagentRequest{
		BlueprintRunID: started.RunID, ParentStageRunID: sub1.StageRunID,
		SubagentKey: "nested", Runner: "gate-runner", Prompt: "recursive",
	}); !errors.Is(err, ErrRecursiveSubagentForbidden) {
		t.Fatalf("expected ErrRecursiveSubagentForbidden, got %v", err)
	}

	fwdID, err := svc.ForwardSubagentApproval(ctx, parentStageID, sub1.StageRunID, toolAppID)
	if err != nil || fwdID == "" {
		t.Fatalf("ForwardSubagentApproval: %v", err)
	}
	var (
		claimWins atomic.Int32
		claimWG   sync.WaitGroup
	)
	for i := 0; i < 10; i++ {
		claimWG.Add(1)
		go func() {
			defer claimWG.Done()
			if subID, aID, cErr := svc.ClaimForwardedApproval(parentStageID, fwdID); cErr == nil &&
				subID == sub1.StageRunID && aID == toolAppID {
				claimWins.Add(1)
			}
		}()
	}
	claimWG.Wait()
	if claimWins.Load() != 1 {
		t.Fatalf("expected exactly 1 single-consumer claim winner, got %d", claimWins.Load())
	}

	raceNotifier := &spyChannelNotifier{}
	var raceSvc *Service
	raceRunner := &scriptRunner{
		id:   "gate-race-runner",
		tier: runnerhost.TierLocalRepo,
		onStage: func(_ context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			_ = raceSvc.CancelRun(context.Background(), req.RunID, "cancelled before gate")
			return runnerhost.StageExecResult{SessionID: "gr-1", Output: `{"ok":true}`}, nil
		},
	}
	raceMgr := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	raceMgr.RegisterRunner(raceRunner)
	raceSvc = NewService(ServiceConfig{
		Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: raceMgr, ChannelNotifier: raceNotifier,
	})
	raceBP := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "gate-cancel-race",
		ForemanWorker: "coder",
		StageOrder:    []string{"plan"},
		Workers:       map[string]*blueprint.CompiledWorker{"coder": {Name: "coder", Role: "implement"}},
		Stages: map[string]*blueprint.CompiledStage{
			"plan": {
				Key: "plan", Kind: "agent", Worker: "coder", Runner: "gate-race-runner",
				WorkspaceIsolation: "local_repo", Prompt: "race",
				Gates:       []blueprint.CompiledGate{{Name: "after_g", Mode: "after", Prompt: "Approve?", RequiredQuorum: 1}},
				Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}
	raceRun, err := raceSvc.StartRun(ctx, StartRunRequest{FactoryID: fx.factoryID, Blueprint: raceBP})
	if err != nil {
		t.Fatalf("StartRun race: %v", err)
	}
	raceOut, err := raceSvc.Step(ctx, raceRun.RunID)
	if err != nil || raceOut.Status != StepCancelled {
		t.Fatalf("expected StepCancelled on CancelRun gate race, got %+v err=%v", raceOut, err)
	}
	var orphanCount int
	_ = fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		return tx.QueryRowContext(
			rctx, `SELECT COUNT(*) FROM approvals WHERE blueprint_run_id = ? AND status = 'pending'`, raceRun.RunID,
		).Scan(&orphanCount)
	})
	if orphanCount != 0 || len(raceNotifier.prompts) != 0 {
		t.Fatalf("CancelRun race must NOT commit orphaned approval or notify channel: orphans=%d prompts=%d",
			orphanCount, len(raceNotifier.prompts))
	}
}

type spyHandoffBuilder struct {
	mu         sync.Mutex
	fidelities []string
}

func (b *spyHandoffBuilder) BuildHandoff(_ context.Context, req HandoffContextRequest) (string, error) {
	b.mu.Lock()
	b.fidelities = append(b.fidelities, req.ToStageKey+":"+req.Fidelity)
	b.mu.Unlock()
	return "[HANDOFF fidelity=" + req.Fidelity + "]", nil
}

func TestForkAndRewindTimeTravelFidelityDowngradeAndGuardrails(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	runner := &scriptRunner{
		id:   "tt-runner",
		tier: runnerhost.TierLocalRepo,
		onStage: func(_ context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			name := "step.txt"
			if strings.Contains(req.Prompt, "stage-1") {
				name = "s1.txt"
			} else if strings.Contains(req.Prompt, "stage-2") {
				name = "s2.txt"
			} else if strings.Contains(req.Prompt, "stage-3") {
				name = "s3.txt"
			}
			_ = os.WriteFile(filepath.Join(req.WorkspaceDir, name), []byte(req.RunID+"\n"), 0o600)
			return runnerhost.StageExecResult{SessionID: "tt-" + req.StageRunID, Output: `{"file":"` + name + `"}`}, nil
		},
	}
	mgr := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgr.RegisterRunner(runner)
	handoffSpy := &spyHandoffBuilder{}
	svc := NewService(ServiceConfig{
		Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgr, Handoff: handoffSpy, BootID: "boot-tt-1",
	})

	bp := &blueprint.FrozenBlueprint{
		SchemaVersion:   "1.0.0",
		FactoryName:     "timetravel-demo",
		ForemanWorker:   "coder",
		DefaultFidelity: "full",
		Checkpoint:      blueprint.CompiledCheckpointConfig{GitBranch: true},
		StageOrder:      []string{"s1", "s2", "s3"},
		Workers:         map[string]*blueprint.CompiledWorker{"coder": {Name: "coder", Role: "implement"}},
		Stages: map[string]*blueprint.CompiledStage{
			"s1": {
				Key: "s1", Kind: "agent", Worker: "coder", Runner: "tt-runner",
				WorkspaceIsolation: "local_repo", Fidelity: "full", ThreadID: "t1", Prompt: "stage-1",
				Transitions: []blueprint.CompiledTransition{{Stage: "s2", Unconditional: true}},
			},
			"s2": {
				Key: "s2", Kind: "agent", Worker: "coder", Runner: "tt-runner",
				WorkspaceIsolation: "local_repo", Fidelity: "full", ThreadID: "t1", Prompt: "stage-2",
				Transitions: []blueprint.CompiledTransition{{Stage: "s3", Unconditional: true}},
			},
			"s3": {
				Key: "s3", Kind: "agent", Worker: "coder", Runner: "tt-runner",
				WorkspaceIsolation: "local_repo", Fidelity: "full", ThreadID: "t1", Prompt: "stage-3",
				Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}

	started, err := svc.StartRun(ctx, StartRunRequest{
		FactoryID: fx.factoryID, Blueprint: bp, WorkDir: fx.repoDir,
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	o1, err := svc.Step(ctx, started.RunID)
	if err != nil || o1.CheckpointID == "" || o1.CommitSHA == "" {
		t.Fatalf("step s1: %+v err=%v", o1, err)
	}
	if _, err := svc.RewindRun(ctx, RewindRunRequest{
		SourceRunID: started.RunID, CheckpointID: o1.CheckpointID,
	}); !errors.Is(err, ErrCannotRewindNonTerminal) {
		t.Fatalf("expected ErrCannotRewindNonTerminal on running source, got %v", err)
	}

	o2, err := svc.Step(ctx, started.RunID)
	if err != nil || o2.CheckpointID == "" {
		t.Fatalf("step s2: %+v err=%v", o2, err)
	}
	o3, err := svc.Step(ctx, started.RunID)
	if err != nil || o3.Status != StepCompleted {
		t.Fatalf("step s3: %+v err=%v", o3, err)
	}

	if _, err := svc.ForkRun(ctx, ForkRunRequest{
		SourceRunID: started.RunID, CheckpointID: o3.CheckpointID, RerunLast: false,
	}); !errors.Is(err, ErrCannotForkTerminalCheckpoint) {
		t.Fatalf("expected ErrCannotForkTerminalCheckpoint for terminal s3 without rerun_last, got %v", err)
	}

	parCPID := model.NewUUIDv7()
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var agentID string
		if err := tx.QueryRowContext(wctx, `SELECT agent_id FROM stage_runs WHERE id = ?`, o1.StageRunID).Scan(&agentID); err != nil {
			return err
		}
		childID := model.NewUUIDv7()
		now := model.NowMS()
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (
			     id, factory_id, blueprint_run_id, stage_key, ordinal, visit_num, attempt_num,
			     parent_stage_run_id, branch_index, agent_id, status, workspace_isolation, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, 'b0', 99, 1, 1, ?, 0, ?, 'succeeded', 'worktree', ?, ?)`,
			childID, fx.factoryID, started.RunID, o1.StageRunID, agentID, now, now,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_checkpoints (
			     id, blueprint_run_id, stage_run_id, next_stage_key, outcome, created_at_ms
			 ) VALUES (?, ?, ?, 's2', 'succeeded', ?)`,
			parCPID, started.RunID, childID, now,
		)
		return err
	}); err != nil {
		t.Fatalf("seed parallel child checkpoint: %v", err)
	}
	if _, err := svc.ForkRun(ctx, ForkRunRequest{
		SourceRunID: started.RunID, CheckpointID: parCPID,
	}); !errors.Is(err, ErrCannotForkParallelBranch) {
		t.Fatalf("expected ErrCannotForkParallelBranch, got %v", err)
	}

	handoffSpy.mu.Lock()
	handoffSpy.fidelities = nil
	handoffSpy.mu.Unlock()

	forkRes, err := svc.ForkRun(ctx, ForkRunRequest{
		SourceRunID:  started.RunID,
		CheckpointID: o1.CheckpointID,
		WorkDir:      fx.repoDir,
		WorktreeDir:  filepath.Join(t.TempDir(), "fork-wt"),
		ExecuteSync:  true,
	})
	if err != nil || forkRes.Status != model.BlueprintRunSucceeded {
		t.Fatalf("ForkRun failed: %+v err=%v", forkRes, err)
	}
	if !forkRes.FidelityDowngraded || forkRes.ResumeStageKey != "s2" || forkRes.BaseCommitSHA != o1.CommitSHA {
		t.Fatalf("unexpected ForkRun result: %+v (want fidelity downgraded, s2, sha=%s)", forkRes, o1.CommitSHA)
	}
	if _, err := os.Stat(filepath.Join(forkRes.WorkspaceDir, "s1.txt")); err != nil {
		t.Fatalf("fork worktree missing s1.txt from checkpoint #1: %v", err)
	}
	handoffSpy.mu.Lock()
	gotFid := append([]string(nil), handoffSpy.fidelities...)
	handoffSpy.mu.Unlock()
	if len(gotFid) < 2 || gotFid[0] != "s2:summary:high" || gotFid[1] != "s3:full" {
		t.Fatalf("expected first hop s2:summary:high then s3:full, got %v", gotFid)
	}

	rewindRes, err := svc.RewindRun(ctx, RewindRunRequest{
		SourceRunID:  started.RunID,
		CheckpointID: o2.CheckpointID,
		WorkDir:      fx.repoDir,
		WorktreeDir:  filepath.Join(t.TempDir(), "rewind-wt"),
	})
	if err != nil || !rewindRes.SupersededSource || rewindRes.ResumeStageKey != "s3" {
		t.Fatalf("RewindRun failed: %+v err=%v", rewindRes, err)
	}
	var supBy string
	if err := fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		return tx.QueryRowContext(rctx, `SELECT superseded_by_run_id FROM blueprint_runs WHERE id = ?`, started.RunID).Scan(&supBy)
	}); err != nil || supBy != rewindRes.NewRunID {
		t.Fatalf("expected source superseded_by_run_id=%s, got %q err=%v", rewindRes.NewRunID, supBy, err)
	}
	if _, err := svc.RewindRun(ctx, RewindRunRequest{
		SourceRunID: started.RunID, CheckpointID: o2.CheckpointID,
	}); !errors.Is(err, ErrRunAlreadySuperseded) {
		t.Fatalf("expected ErrRunAlreadySuperseded on second rewind, got %v", err)
	}
}

func TestAsyncNonBlockingL3ScorersAndSampling(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	runner := &scriptRunner{
		id:   "sc-runner",
		tier: runnerhost.TierLocalRepo,
		onStage: func(_ context.Context, _ runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			return runnerhost.StageExecResult{SessionID: "sc-1", Output: `{"code":"clean"}`}, nil
		},
	}
	mgr := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgr.RegisterRunner(runner)

	releaseJudge := make(chan struct{})
	judgeStarted := make(chan string, 2)
	svc := NewService(ServiceConfig{
		Store:   fx.st,
		Logs:    fx.logs,
		CAS:     fx.cas,
		Runners: mgr,
		ScorerEvaluator: func(ectx context.Context, in ScorerEvalInput) (ScorerEvalOutput, error) {
			judgeStarted <- in.Scorer.Model
			select {
			case <-releaseJudge:
			case <-ectx.Done():
				return ScorerEvalOutput{}, ectx.Err()
			}
			return ScorerEvalOutput{
				LabelValue: "excellent",
				Score:      0.95,
				Rationale:  "Clean code with strong invariants.",
			}, nil
		},
	})

	bp := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "scorer-demo",
		ForemanWorker: "coder",
		StageOrder:    []string{"implement"},
		Workers:       map[string]*blueprint.CompiledWorker{"coder": {Name: "coder", Role: "implement", Model: "worker-model"}},
		Stages: map[string]*blueprint.CompiledStage{
			"implement": {
				Key: "implement", Kind: "agent", Worker: "coder", Runner: "sc-runner",
				WorkspaceIsolation: "local_repo", Prompt: "write code",
				Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
		Scorers: map[string]*blueprint.CompiledScorer{
			"quality": {
				Slug:         "quality",
				Name:         "Code Quality",
				Stages:       []string{"implement"},
				SamplingRate: 1.0,
				PassingScore: 0.8,
				Model:        "isolated-scorer-model",
				Labels:       []blueprint.ScorerLabel{{Value: "excellent", Score: 1.0}},
				Rubric:       "Judge quality.",
			},
			"zero-sample": {
				Slug:         "zero-sample",
				Name:         "Zero Sampled",
				Stages:       []string{"implement"},
				SamplingRate: 0.0,
				PassingScore: 0.8,
				Model:        "isolated-scorer-model",
				Rubric:       "Never runs.",
			},
		},
	}

	started, err := svc.StartRun(ctx, StartRunRequest{
		FactoryID: fx.factoryID, Blueprint: bp, ExecuteSync: true,
	})
	if err != nil || started.Status != model.BlueprintRunSucceeded {
		t.Fatalf("stage MUST complete without waiting on blocked L3 scorer, got %+v err=%v", started, err)
	}

	select {
	case judgeModel := <-judgeStarted:
		if judgeModel != "isolated-scorer-model" {
			t.Fatalf("expected scorer to use isolated scorerDefaults model, got %q", judgeModel)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for async L3 scorer goroutine to start")
	}

	close(releaseJudge)
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := svc.WaitScorers(waitCtx); err != nil {
		t.Fatalf("WaitScorers: %v", err)
	}

	evals, err := svc.ListScorerEvaluations(ctx, fx.factoryID, started.RunID, "", 10)
	if err != nil || len(evals) != 1 {
		t.Fatalf("expected 1 persisted scorer evaluation (samplingRate=1 vs 0), got %+v err=%v", evals, err)
	}
	if evals[0].ScorerSlug != "quality" || !evals[0].Passed || evals[0].Score != 0.95 || evals[0].RationaleBlobSHA256 == "" {
		t.Fatalf("unexpected scorer evaluation record: %+v", evals[0])
	}
	ratBytes, err := fx.cas.Get(evals[0].RationaleBlobSHA256)
	if err != nil || !strings.Contains(string(ratBytes), "Clean code") {
		t.Fatalf("expected scorer rationale stored in CAS, got %q err=%v", string(ratBytes), err)
	}

	var scorerWorkDir atomic.Value
	runnerJudge := &scriptRunner{
		id:   "sc-runner-judge",
		tier: runnerhost.TierLocalRepo,
		onStage: func(_ context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			if req.Model == "isolated-scorer-model" {
				scorerWorkDir.Store(req.WorkspaceDir)
				return runnerhost.StageExecResult{
					Output: `{"label_value":"excellent","score":0.92,"rationale":"runner judge ok"}`,
				}, nil
			}
			return runnerhost.StageExecResult{SessionID: "sc-2", Output: `{"code":"ok"}`}, nil
		},
	}
	mgrJudge := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgrJudge.RegisterRunner(runnerJudge)
	svcJudge := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgrJudge})
	bpJudge := *bp
	bpJudge.SnapshotJSON = nil
	bpJudge.SHA256 = ""
	bpJudge.Stages = map[string]*blueprint.CompiledStage{
		"implement": {
			Key: "implement", Kind: "agent", Worker: "coder", Runner: "sc-runner-judge",
			WorkspaceIsolation: "local_repo", Prompt: "write code",
			Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
		},
	}
	bpJudge.Scorers = map[string]*blueprint.CompiledScorer{
		"quality": {
			Slug: "quality", Name: "Code Quality", Stages: []string{"implement"},
			SamplingRate: 1.0, PassingScore: 0.8, Model: "isolated-scorer-model",
			Runner: "sc-runner-judge", Rubric: "Judge.",
		},
	}
	started2, err := svcJudge.StartRun(ctx, StartRunRequest{
		FactoryID: fx.factoryID, Blueprint: &bpJudge, WorkDir: fx.repoDir, ExecuteSync: true,
	})
	if err != nil || started2.Status != model.BlueprintRunSucceeded {
		t.Fatalf("runner-backed scorer run failed: %+v err=%v", started2, err)
	}
	if err := svcJudge.WaitScorers(waitCtx); err != nil {
		t.Fatalf("WaitScorers runner judge: %v", err)
	}
	gotWS, _ := scorerWorkDir.Load().(string)
	if gotWS != fx.repoDir {
		t.Fatalf("evalScorerViaRunner must pass non-empty WorkspaceDir=%q, got %q", fx.repoDir, gotWS)
	}
	evals2, err := svcJudge.ListScorerEvaluations(ctx, fx.factoryID, started2.RunID, "quality", 10)
	if err != nil || len(evals2) != 1 || !evals2[0].Passed {
		t.Fatalf("expected runner-backed scorer evaluation persisted, got %+v err=%v", evals2, err)
	}
}

func TestTaskObjectiveInjectionAndEnrichedGetRunDetails(t *testing.T) {
	fx := newEngineFixture(t)
	ctx := context.Background()

	var capturedPrompt string
	runner := &scriptRunner{
		id:   "task-runner",
		tier: runnerhost.TierLocalRepo,
		onStage: func(_ context.Context, req runnerhost.StageExecRequest) (runnerhost.StageExecResult, error) {
			capturedPrompt = req.Prompt
			return runnerhost.StageExecResult{
				SessionID: "sess-task-1",
				Output:    `{"stderr_tail":"ok: 12 tests passed","status":"done"}`,
			}, nil
		},
	}
	mgr := runnerhost.NewManager(runnerhost.ManagerOptions{Store: fx.st, Logs: fx.logs})
	mgr.RegisterRunner(runner)
	svc := NewService(ServiceConfig{Store: fx.st, Logs: fx.logs, CAS: fx.cas, Runners: mgr})

	bp := &blueprint.FrozenBlueprint{
		SchemaVersion: "1.0.0",
		FactoryName:   "task-demo",
		ForemanWorker: "coder",
		StageOrder:    []string{"implement"},
		Workers:       map[string]*blueprint.CompiledWorker{"coder": {Name: "coder", Role: "implement", Model: "default"}},
		Stages: map[string]*blueprint.CompiledStage{
			"implement": {
				Key: "implement", Kind: "agent", Worker: "coder", Runner: "task-runner",
				WorkspaceIsolation: "local_repo", Prompt: "Fix the bug cleanly.",
				Transitions: []blueprint.CompiledTransition{{Stage: "end", Unconditional: true}},
			},
		},
	}

	started, err := svc.StartRun(ctx, StartRunRequest{
		FactoryID:      fx.factoryID,
		Blueprint:      bp,
		WorkDir:        fx.repoDir,
		InitialContext: map[string]any{"task": "Fix auth timeout race"},
		ExecuteSync:    true,
	})
	if err != nil || started.Status != model.BlueprintRunSucceeded {
		t.Fatalf("StartRun failed: %+v err=%v", started, err)
	}
	if !strings.Contains(capturedPrompt, "Task Objective:\nFix auth timeout race") {
		t.Fatalf("expected task objective prepended to first stage prompt, got %q", capturedPrompt)
	}

	runs, err := svc.ListRuns(ctx, fx.factoryID, "", 10)
	if err != nil || len(runs) == 0 || runs[0].TaskSummary != "Fix auth timeout race" {
		t.Fatalf("ListRuns missing TaskSummary: %+v err=%v", runs, err)
	}

	detail, err := svc.GetRun(ctx, started.RunID)
	if err != nil || len(detail.Stages) != 1 {
		t.Fatalf("GetRun failed: %+v err=%v", detail, err)
	}
	srID := detail.Stages[0].StageRunID
	if err := fx.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		now := model.NowMS()
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO cost_events (
			     id, factory_id, stage_run_id, provider, model, weighted_tokens, turns_delta, occurred_at_ms, created_at_ms
			 ) VALUES (?, ?, ?, 'acp', 'default', 4200, 2, ?, ?)`,
			model.NewUUIDv7(), fx.factoryID, srID, now, now,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(
			wctx,
			`UPDATE stage_checkpoints SET git_commit_sha = '1111111111111111111111111111111111111111'
			 WHERE blueprint_run_id = ? AND stage_run_id = ?`,
			started.RunID, srID,
		)
		return err
	}); err != nil {
		t.Fatalf("seed stage cost/checkpoint: %v", err)
	}

	enriched, err := svc.GetRun(ctx, started.RunID)
	if err != nil || len(enriched.Stages) != 1 {
		t.Fatalf("GetRun enriched failed: %+v err=%v", enriched, err)
	}
	sr := enriched.Stages[0]
	if enriched.TaskSummary != "Fix auth timeout race" || sr.WeightedTokens != 4200 ||
		!sr.CanFork || !sr.CanRewind || sr.L1StderrTail != "ok: 12 tests passed" || sr.Worker == "" {
		t.Fatalf("expected enriched stage telemetry and checkpoint flags, got detail=%+v stage=%+v", enriched, sr)
	}
}

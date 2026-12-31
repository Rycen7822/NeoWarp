package engine

import (
	"context"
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

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/checkpoint"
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

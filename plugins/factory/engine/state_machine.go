package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/checkpoint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/control"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

// StepStatus classifies the outcome of one reentrant blueprint state-machine step.
type StepStatus string

const (
	StepContinuing StepStatus = "continuing"
	StepYielded    StepStatus = "yielded"
	StepCompleted  StepStatus = "completed"
	StepFailed     StepStatus = "failed"
	StepCancelled  StepStatus = "cancelled"
)

// StepOutcome summarizes one persisted stage transition performed by Step.
type StepOutcome struct {
	BlueprintRunID     string
	StageRunID         string
	StageKey           string
	NextStageKey       string
	Status             StepStatus
	CheckpointID       string
	CommitSHA          string
	ReusedCommit       bool
	Reattached         bool
	FidelityDowngraded bool
	L1Iterations       int
	OutputRepairs      int
}

type dagRuntimeState struct {
	NextStageKey             string                    `json:"next_stage_key,omitempty"`
	WorkspaceDir             string                    `json:"workspace_dir,omitempty"`
	WorkspaceKey             string                    `json:"workspace_key,omitempty"`
	BaseRef                  string                    `json:"base_ref,omitempty"`
	WorktreePrepared         bool                      `json:"worktree_prepared,omitempty"`
	SafetyPreset             model.SafetyPreset        `json:"safety_preset,omitempty"`
	StageVisits              map[string]int            `json:"stage_visits,omitempty"`
	GoalGateOutcomes         map[string]string         `json:"goal_gate_outcomes,omitempty"`
	ThreadSessions           map[string]string         `json:"thread_sessions,omitempty"`
	Context                  map[string]any            `json:"context,omitempty"`
	GateResults              map[string]map[string]any `json:"gate_results,omitempty"`
	LastRationale            string                    `json:"last_rationale,omitempty"`
	LastGateChoice           string                    `json:"last_gate_choice,omitempty"`
	LastStageKey             string                    `json:"last_stage_key,omitempty"`
	LastOutputJSON           string                    `json:"last_output_json,omitempty"`
	LastBootID               string                    `json:"last_boot_id,omitempty"`
	FirstHopFidelityOverride string                    `json:"first_hop_fidelity_override,omitempty"`
	PendingApprovalID        string                    `json:"pending_approval_id,omitempty"`
	PendingGateMode          string                    `json:"pending_gate_mode,omitempty"`
	PendingStageRunID        string                    `json:"pending_stage_run_id,omitempty"`
	PendingStageOutcome      string                    `json:"pending_stage_outcome,omitempty"`
	PendingStageOutputJSON   string                    `json:"pending_stage_output_json,omitempty"`
	PendingStageSessionID    string                    `json:"pending_stage_session_id,omitempty"`
	PendingStageLastSeq      int64                     `json:"pending_stage_last_seq,omitempty"`
	PendingStageChecksPassed bool                      `json:"pending_stage_checks_passed,omitempty"`
	PendingSandboxSnapshotID string                    `json:"pending_sandbox_snapshot_id,omitempty"`
	NextBeforeGateIdx        int                       `json:"next_before_gate_idx,omitempty"`
	NextAfterGateIdx         int                       `json:"next_after_gate_idx,omitempty"`
	BeforeGateRejected       bool                      `json:"before_gate_rejected,omitempty"`
}

type loadedBlueprintRun struct {
	id           string
	factoryID    string
	projectID    string
	issueID      string
	status       model.BlueprintRunStatus
	controlEpoch int64
	totalVisits  int
	currentStage string
	bp           *blueprint.FrozenBlueprint
	dag          dagRuntimeState
}

type activeStageRow struct {
	id             string
	stageKey       string
	ordinal        int
	visitNum       int
	attemptNum     int
	agentID        string
	status         model.StageRunStatus
	controlEpoch   int64
	workspacePath  string
	gitBaseSHA     string
	conversationID string
	lastDurableSeq int64
}

const maxFinalOutputRepairs = 2

// Step reloads persistent truth from control.db and advances blueprintRunID by one stage.
func (s *Service) Step(ctx context.Context, blueprintRunID string) (StepOutcome, error) {
	run, stageRow, hasRunningStage, err := s.loadBlueprintRunAndInFlightStage(ctx, blueprintRunID)
	if err != nil {
		return StepOutcome{}, err
	}
	switch run.status {
	case model.BlueprintRunSucceeded:
		return StepOutcome{BlueprintRunID: run.id, Status: StepCompleted}, nil
	case model.BlueprintRunFailed:
		return StepOutcome{BlueprintRunID: run.id, Status: StepFailed}, nil
	case model.BlueprintRunCancelled:
		return StepOutcome{BlueprintRunID: run.id, Status: StepCancelled}, nil
	case model.BlueprintRunPaused, model.BlueprintRunWaitingHuman, model.BlueprintRunWaitingGate:
		return StepOutcome{BlueprintRunID: run.id, Status: StepYielded}, nil
	}

	if run.status == model.BlueprintRunQueued {
		if err := s.markBlueprintRunRunning(ctx, run.id, run.controlEpoch); err != nil {
			return StepOutcome{}, err
		}
		run.status = model.BlueprintRunRunning
	}

	stageKey := run.dag.NextStageKey
	if hasRunningStage {
		stageKey = stageRow.stageKey
	}
	if stageKey == "" {
		stageKey = resolveStartStageKey(run.bp)
	}
	if stageKey == "" || stageKey == "end" {
		if err := s.finishBlueprintRun(ctx, run.id, run.controlEpoch, model.BlueprintRunSucceeded, run.dag, run.totalVisits, "end"); err != nil {
			return StepOutcome{}, err
		}
		return StepOutcome{BlueprintRunID: run.id, StageKey: "end", Status: StepCompleted}, nil
	}

	stage, ok := run.bp.Stage(stageKey)
	if !ok {
		_ = s.finishBlueprintRun(ctx, run.id, run.controlEpoch, model.BlueprintRunFailed, run.dag, run.totalVisits, stageKey)
		return StepOutcome{BlueprintRunID: run.id, StageKey: stageKey, Status: StepFailed},
			fmt.Errorf("engine: stage %q missing from frozen blueprint", stageKey)
	}

	if !hasRunningStage {
		if run.bp.MaxTotalVisits > 0 && run.totalVisits >= run.bp.MaxTotalVisits {
			_ = s.finishBlueprintRun(ctx, run.id, run.controlEpoch, model.BlueprintRunFailed, run.dag, run.totalVisits, stageKey)
			return StepOutcome{BlueprintRunID: run.id, StageKey: stageKey, Status: StepFailed}, nil
		}
		if stage.MaxVisits > 0 && run.dag.StageVisits[stageKey] >= stage.MaxVisits {
			_ = s.finishBlueprintRun(ctx, run.id, run.controlEpoch, model.BlueprintRunFailed, run.dag, run.totalVisits, stageKey)
			return StepOutcome{BlueprintRunID: run.id, StageKey: stageKey, Status: StepFailed}, nil
		}
	}

	workDir, baseSHA, err := s.ensureRunWorkspace(ctx, run, stage)
	if err != nil {
		return StepOutcome{}, err
	}

	if s.policy != nil {
		if pErr := s.policy.InspectStage(ctx, run.factoryID, run.id, stageKey, run.dag.SafetyPreset, map[string]any{
			"kind":                stage.Kind,
			"workspace_isolation": stage.WorkspaceIsolation,
			"worker":              stage.Worker,
		}); pErr != nil {
			_ = s.finishBlueprintRun(ctx, run.id, run.controlEpoch, model.BlueprintRunFailed, run.dag, run.totalVisits, stageKey)
			return StepOutcome{BlueprintRunID: run.id, StageKey: stageKey, Status: StepFailed}, pErr
		}
	}

	if !hasRunningStage {
		stageRow, err = s.createRunningStageRow(ctx, run, stage, workDir, baseSHA)
		if err != nil {
			return StepOutcome{}, err
		}
	} else {
		if workDir == "" {
			workDir = stageRow.workspacePath
		}
		if err := s.claimReattachStageRow(ctx, stageRow.id); err != nil {
			return StepOutcome{}, err
		}
	}

	if run.dag.PendingGateMode != "after" && !run.dag.BeforeGateRejected {
		if gate, idx, ok := findNextTriggeredGate(run, stage, "before", run.dag.NextBeforeGateIdx, nil); ok {
			run.dag.NextBeforeGateIdx = idx
			if _, gErr := s.suspendForStageGate(ctx, run, stage, &stageRow, gate, "before", nil); gErr != nil {
				if errors.Is(gErr, control.ErrConflict) {
					return s.handleGateControlRace(ctx, run, stageRow.id, stageKey, "", stage)
				}
				return StepOutcome{}, gErr
			}
			return StepOutcome{
				BlueprintRunID: run.id,
				StageRunID:     stageRow.id,
				StageKey:       stageKey,
				Status:         StepYielded,
			}, nil
		}
	}

	if run.dag.FirstHopFidelityOverride == "" &&
		run.dag.LastBootID != "" && run.dag.LastBootID != s.bootID &&
		stageRow.conversationID == "" && resolveEffectiveFidelity(run.bp, stage) == "full" {
		run.dag.FirstHopFidelityOverride = "summary:high"
	}
	fidelityDowngraded := run.dag.FirstHopFidelityOverride != ""

	var execRes stageExecOutcome
	if run.dag.PendingGateMode == "after" && run.dag.PendingStageRunID == stageRow.id {
		var outMap map[string]any
		if run.dag.PendingStageOutputJSON != "" {
			_ = json.Unmarshal([]byte(run.dag.PendingStageOutputJSON), &outMap)
		}
		stStatus := model.StageRunSucceeded
		if run.dag.PendingStageOutcome == "failed" {
			stStatus = model.StageRunFailed
		}
		execRes = stageExecOutcome{
			outcome:      firstNonEmpty(run.dag.PendingStageOutcome, "succeeded"),
			stageStatus:  stStatus,
			stopReason:   model.StopReasonCompleted,
			sessionID:    run.dag.PendingStageSessionID,
			lastSeq:      run.dag.PendingStageLastSeq,
			outputJSON:   run.dag.PendingStageOutputJSON,
			outputMap:    outMap,
			checksPassed: run.dag.PendingStageChecksPassed,
		}
	} else if run.dag.BeforeGateRejected {
		execRes = stageExecOutcome{
			outcome:      "failed",
			stageStatus:  model.StageRunFailed,
			stopReason:   model.StopReasonCompleted,
			errorMessage: "before-gate rejected",
			exitCode:     1,
		}
	} else {
		execCtx, cancelExec := context.WithCancelCause(ctx)
		s.trackActiveStage(run.id, stageRow.id, cancelExec)
		defer func() {
			s.untrackActiveStage(run.id, stageRow.id)
			cancelExec(nil)
		}()

		var err error
		if strings.EqualFold(stage.Kind, "parallel") || hasForEachExtension(stage) {
			execRes, err = s.executeParallelStage(execCtx, run, stage, &stageRow, workDir)
		} else if rqRes, handled, rqErr := s.executeReviewQuorumStage(execCtx, run, stage, &stageRow, workDir); handled {
			execRes, err = rqRes, rqErr
		} else {
			execRes, err = s.executeStageWithChecks(execCtx, run, stage, &stageRow, workDir)
		}
		isDetaching := errors.Is(err, runnerhost.ErrDetaching) ||
			errors.Is(context.Cause(execCtx), runnerhost.ErrDetaching) ||
			errors.Is(context.Cause(ctx), runnerhost.ErrDetaching)
		if isDetaching && (err != nil || ctx.Err() != nil) {
			if execRes.sessionID != "" || execRes.lastSeq > stageRow.lastDurableSeq {
				s.persistStageSession(context.Background(), stageRow.id, execRes.sessionID, execRes.lastSeq)
			}
			return StepOutcome{
				BlueprintRunID: run.id,
				StageRunID:     stageRow.id,
				StageKey:       stageKey,
				Status:         StepYielded,
			}, nil
		}
		if !isDetaching && (err != nil || execCtx.Err() != nil) {
			cancelled, finErr := s.finalizeStageCancellation(ctx, run.id, stageRow.id, run.controlEpoch, execRes.sessionID, stage, err)
			if finErr != nil {
				return StepOutcome{}, finErr
			}
			if cancelled {
				return StepOutcome{
					BlueprintRunID: run.id,
					StageRunID:     stageRow.id,
					StageKey:       stageKey,
					Status:         StepCancelled,
				}, nil
			}
			if err != nil {
				execRes.outcome = "failed"
				execRes.stopReason = model.StopReasonCompleted
				execRes.errorMessage = err.Error()
			}
		}
	}

	currentEpoch, curRunStatus, err := s.readBlueprintRunControl(ctx, run.id)
	if err != nil {
		return StepOutcome{}, err
	}
	if currentEpoch != run.controlEpoch || curRunStatus == model.BlueprintRunPaused || curRunStatus == model.BlueprintRunCancelled {
		_, _ = s.finalizeStageCancellation(ctx, run.id, stageRow.id, run.controlEpoch, execRes.sessionID, stage, context.Canceled)
		st := StepCancelled
		if curRunStatus == model.BlueprintRunPaused {
			st = StepYielded
		}
		return StepOutcome{BlueprintRunID: run.id, StageRunID: stageRow.id, StageKey: stageKey, Status: st}, nil
	}

	if !run.dag.BeforeGateRejected && !(run.dag.PendingGateMode == "after" && execRes.outcome == "failed") {
		if gate, idx, ok := findNextTriggeredGate(run, stage, "after", run.dag.NextAfterGateIdx, &execRes); ok {
			run.dag.NextAfterGateIdx = idx
			if _, gErr := s.suspendForStageGate(ctx, run, stage, &stageRow, gate, "after", &execRes); gErr != nil {
				if errors.Is(gErr, control.ErrConflict) {
					return s.handleGateControlRace(ctx, run, stageRow.id, stageKey, execRes.sessionID, stage)
				}
				return StepOutcome{}, gErr
			}
			return StepOutcome{
				BlueprintRunID:     run.id,
				StageRunID:         stageRow.id,
				StageKey:           stageKey,
				Status:             StepYielded,
				FidelityDowngraded: fidelityDowngraded,
			}, nil
		}
	}

	if run.dag.StageVisits == nil {
		run.dag.StageVisits = make(map[string]int)
	}
	if run.dag.GoalGateOutcomes == nil {
		run.dag.GoalGateOutcomes = make(map[string]string)
	}
	if run.dag.ThreadSessions == nil {
		run.dag.ThreadSessions = make(map[string]string)
	}
	if run.dag.Context == nil {
		run.dag.Context = make(map[string]any)
	}
	run.dag.StageVisits[stageKey] = stageRow.visitNum
	if stage.GoalGate {
		run.dag.GoalGateOutcomes[stageKey] = execRes.outcome
	}
	if stage.ThreadID != "" && execRes.sessionID != "" {
		run.dag.ThreadSessions[stage.ThreadID] = execRes.sessionID
	}
	if len(execRes.outputMap) > 0 {
		run.dag.Context[stageKey] = execRes.outputMap
	}

	nextVisitsTotal := run.totalVisits + 1
	routeDec, err := SelectNextStage(ctx, RouteInput{
		Blueprint:        run.bp,
		Stage:            stage,
		Outcome:          execRes.outcome,
		Output:           execRes.outputMap,
		OutputJSON:       execRes.outputJSON,
		Context:          run.dag.Context,
		GateResults:      run.dag.GateResults,
		StageVisits:      stageRow.visitNum,
		TotalVisits:      nextVisitsTotal,
		ChecksPassed:     execRes.checksPassed,
		PreferredLabel:   run.dag.LastGateChoice,
		GoalGateOutcomes: run.dag.GoalGateOutcomes,
		StageVisitCounts: run.dag.StageVisits,
		SemanticRouter:   s.semanticRouter,
	})
	if err != nil {
		return StepOutcome{}, err
	}
	if routeDec.Rationale != "" {
		run.dag.LastRationale = routeDec.Rationale
	}

	run.dag.NextStageKey = routeDec.NextStage
	run.dag.LastStageKey = stageKey
	run.dag.LastOutputJSON = execRes.outputJSON
	run.dag.LastBootID = s.bootID
	run.dag.LastGateChoice = ""
	run.dag.FirstHopFidelityOverride = ""
	run.dag.PendingApprovalID = ""
	run.dag.PendingGateMode = ""
	run.dag.PendingStageRunID = ""
	run.dag.PendingStageOutcome = ""
	run.dag.PendingStageOutputJSON = ""
	run.dag.PendingStageSessionID = ""
	run.dag.PendingStageLastSeq = 0
	run.dag.PendingStageChecksPassed = false
	run.dag.NextBeforeGateIdx = 0
	run.dag.NextAfterGateIdx = 0
	run.dag.BeforeGateRejected = false
	ctxBytes, _ := json.Marshal(run.dag.Context)
	cpRes, err := checkpoint.RecordStageCheckpoint(ctx, s.st, checkpoint.GitCheckpointRequest{
		BlueprintRunID:  run.id,
		StageRunID:      stageRow.id,
		StageKey:        stageKey,
		AttemptNum:      stageRow.attemptNum,
		NextStageKey:    routeDec.NextStage,
		Outcome:         execRes.outcome,
		WorkspaceDir:    workDir,
		BaseRef:         baseSHA,
		EnsureRunBranch: run.bp.Checkpoint.GitBranch,
		ExcludeGlobs:    run.bp.Checkpoint.ExcludeGlobs,
		OutputJSON:      []byte(execRes.outputJSON),
		ContextJSON:     ctxBytes,
		GitEnabled:      run.bp.Checkpoint.GitBranch && workDir != "",
		Bridge:          s.checkpointGitBridge(),
		CAS:             s.cas,
	})
	if err != nil {
		return StepOutcome{}, fmt.Errorf("record stage checkpoint: %w", err)
	}

	nextRunStatus := model.BlueprintRunRunning
	stepStatus := StepContinuing
	if routeDec.TerminalOutcome == "succeeded" || routeDec.NextStage == "end" {
		nextRunStatus = model.BlueprintRunSucceeded
		stepStatus = StepCompleted
	} else if routeDec.TerminalOutcome == "failed" || routeDec.NextStage == "" {
		nextRunStatus = model.BlueprintRunFailed
		stepStatus = StepFailed
	}

	if err := s.commitStageCompletion(ctx, run, stageRow.id, execRes, routeDec, cpRes, nextRunStatus, nextVisitsTotal); err != nil {
		return StepOutcome{}, err
	}

	s.enqueueAsyncScorers(run, stageRow.id, stageKey, stage.Worker, execRes.outputJSON, firstNonEmpty(workDir, run.dag.WorkspaceDir))

	s.emitEvent("stage.completed", map[string]any{
		"factory_id":       run.factoryID,
		"blueprint_run_id": run.id,
		"stage_run_id":     stageRow.id,
		"stage_key":        stageKey,
		"next_stage_key":   routeDec.NextStage,
		"outcome":          execRes.outcome,
		"commit_sha":       cpRes.CommitSHA,
		"reused_commit":    cpRes.Reused,
	})

	return StepOutcome{
		BlueprintRunID:     run.id,
		StageRunID:         stageRow.id,
		StageKey:           stageKey,
		NextStageKey:       routeDec.NextStage,
		Status:             stepStatus,
		CheckpointID:       cpRes.CheckpointID,
		CommitSHA:          cpRes.CommitSHA,
		ReusedCommit:       cpRes.Reused,
		Reattached:         execRes.reattached,
		FidelityDowngraded: fidelityDowngraded,
		L1Iterations:       execRes.l1Iterations,
		OutputRepairs:      execRes.outputRepairs,
	}, nil
}

type stageExecOutcome struct {
	outcome       string
	stageStatus   model.StageRunStatus
	stopReason    model.StopReason
	sessionID     string
	lastSeq       int64
	reattached    bool
	outputJSON    string
	outputMap     map[string]any
	checksPassed  bool
	l1Iterations  int
	outputRepairs int
	errorMessage  string
	exitCode      int
}

func (s *Service) executeStageWithChecks(
	ctx context.Context,
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
	row *activeStageRow,
	workDir string,
) (stageExecOutcome, error) {
	if s.runners == nil {
		return stageExecOutcome{}, errors.New("engine: runner manager is not configured")
	}
	tier := isolationToSandboxTier(stage.WorkspaceIsolation)
	shellExec := func(
		sctx context.Context,
		cmdStr, dir string,
		env map[string]string,
		timeout time.Duration,
	) (int, string, bool, error) {
		res, err := s.runners.ExecShell(sctx, runnerhost.ShellExecRequest{
			FactoryID:      run.factoryID,
			RunID:          run.id,
			StageRunID:     row.id,
			Command:        cmdStr,
			Shell:          true,
			WorkDir:        dir,
			Env:            env,
			Timeout:        timeout,
			MaxStderrBytes: MaxStderrRingBytes,
			RunnerID:       stage.Runner,
			SandboxTier:    tier,
		})
		return res.ExitCode, res.StderrTail, res.TimedOut, err
	}

	if strings.EqualFold(stage.Kind, "command") {
		code, stderrTail, timedOut, err := shellExec(ctx, stage.Script, workDir, nil, DefaultCheckTimeout)
		if err != nil && (errors.Is(err, runnerhost.ErrDetaching) || errors.Is(context.Cause(ctx), runnerhost.ErrDetaching)) {
			return stageExecOutcome{}, runnerhost.ErrDetaching
		}
		passed := err == nil && !timedOut && code == 0
		res := stageExecOutcome{
			outcome:      "succeeded",
			stageStatus:  model.StageRunSucceeded,
			stopReason:   model.StopReasonCompleted,
			checksPassed: passed,
			exitCode:     code,
			outputMap:    map[string]any{"exit_code": code, "stderr_tail": stderrTail},
		}
		if !passed {
			res.outcome = "failed"
			res.stageStatus = model.StageRunFailed
			if timedOut {
				res.stageStatus = model.StageRunTimedOut
				res.stopReason = model.StopReasonTimeout
			}
			if err != nil {
				res.errorMessage = err.Error()
			} else {
				res.errorMessage = stderrTail
			}
		}
		b, _ := json.Marshal(res.outputMap)
		res.outputJSON = string(b)
		return res, nil
	}

	sessionID := row.conversationID
	reattaching := sessionID != ""
	effectiveFidelity := resolveEffectiveFidelity(run.bp, stage)
	if run.dag.FirstHopFidelityOverride != "" {
		effectiveFidelity = run.dag.FirstHopFidelityOverride
	}
	if !reattaching && stage.ThreadID != "" && effectiveFidelity != "summary:high" {
		sessionID = run.dag.ThreadSessions[stage.ThreadID]
	}

	worker, _ := run.bp.Worker(stage.Worker)
	harness, modelName, systemPrompt := resolveStageModelAndPrompt(stage, worker)
	promptText := stage.Prompt
	if !reattaching && run.dag.LastStageKey == "" {
		if rawTask, ok := run.dag.Context["task"].(string); ok {
			if task := strings.TrimSpace(rawTask); task != "" {
				promptText = "Task Objective:\n" + task + "\n\n" + promptText
			}
		}
	}
	if !reattaching && s.handoff != nil && (run.dag.LastStageKey != "" || run.dag.FirstHopFidelityOverride != "") {
		if hText, hErr := s.handoff.BuildHandoff(ctx, HandoffContextRequest{
			RunID:           run.id,
			FromStageKey:    run.dag.LastStageKey,
			ToStageKey:      stage.Key,
			Fidelity:        effectiveFidelity,
			ContextSnapshot: run.dag.Context,
			LastOutputJSON:  run.dag.LastOutputJSON,
		}); hErr == nil && strings.TrimSpace(hText) != "" {
			promptText = strings.TrimSpace(hText) + "\n\n" + promptText
		}
	}
	if reattaching {
		promptText = ""
	}
	afterSeq := row.lastDurableSeq
	if reattaching {
		if logSeq := s.maxLoggedStageSeq(run.factoryID, row.id); logSeq > afterSeq {
			afterSeq = logSeq
		}
		if afterSeq > row.lastDurableSeq {
			row.lastDurableSeq = afterSeq
		}
	}

	maxCheckIters := 1
	if stage.Checks != nil && len(stage.Checks.Commands) > 0 && stage.Checks.MaxIterations > 0 {
		maxCheckIters = stage.Checks.MaxIterations
	}

	var (
		lastSeq       = afterSeq
		reattached    bool
		outputJSON    string
		outputMap     map[string]any
		checksPassed  = true
		l1Iterations  int
		outputRepairs int
		exitCode      int
		errMessage    string
	)

	for iter := 1; iter <= maxCheckIters; iter++ {
		isCrashReattach := reattaching && iter == 1 && promptText == ""
		turnRes, err := s.runAgentTurn(
			ctx, run, stage, row, workDir, tier, harness, modelName, systemPrompt,
			sessionID, promptText, afterSeq,
		)
		if turnRes.SessionID != "" {
			needPersist := turnRes.SessionID != sessionID || turnRes.LastSeq > lastSeq
			sessionID = turnRes.SessionID
			if needPersist && (err != nil || (stage.Checks != nil && len(stage.Checks.Commands) > 0) || len(stage.OutputsSchema) > 0) {
				s.persistStageSession(context.Background(), row.id, sessionID, turnRes.LastSeq)
			}
		}
		if turnRes.LastSeq > lastSeq {
			lastSeq = turnRes.LastSeq
		}
		if isCrashReattach && turnRes.Reattached {
			reattached = true
		}
		exitCode = turnRes.ExitCode
		if err != nil {
			return stageExecOutcome{
				outcome:      "failed",
				stageStatus:  model.StageRunFailed,
				sessionID:    sessionID,
				lastSeq:      lastSeq,
				reattached:   reattached,
				exitCode:     exitCode,
				errorMessage: err.Error(),
			}, err
		}
		if turnRes.TimedOut {
			return stageExecOutcome{
				outcome:      "failed",
				stageStatus:  model.StageRunTimedOut,
				stopReason:   model.StopReasonTimeout,
				sessionID:    sessionID,
				lastSeq:      lastSeq,
				reattached:   reattached,
				exitCode:     exitCode,
				errorMessage: "stage execution timed out",
			}, nil
		}

		rawOut := turnRes.Output
		if isCrashReattach && turnRes.Reattached {
			rawOut = s.reconstructReattachedOutput(run.factoryID, row.id, rawOut)
		}

		validJSON, parsedMap, repairs, validErr := s.ensureValidFinalOutput(
			ctx, run, stage, row, workDir, tier, harness, modelName, systemPrompt,
			&sessionID, &lastSeq, rawOut,
		)
		outputRepairs += repairs
		if validErr != nil {
			if errors.Is(validErr, runnerhost.ErrDetaching) || errors.Is(context.Cause(ctx), runnerhost.ErrDetaching) {
				return stageExecOutcome{
					sessionID: sessionID,
					lastSeq:   lastSeq,
				}, runnerhost.ErrDetaching
			}
			return stageExecOutcome{
				outcome:       "failed",
				stageStatus:   model.StageRunFailed,
				stopReason:    model.StopReasonCompleted,
				sessionID:     sessionID,
				lastSeq:       lastSeq,
				reattached:    reattached,
				outputRepairs: outputRepairs,
				exitCode:      1,
				errorMessage:  validErr.Error(),
			}, nil
		}
		outputJSON = validJSON
		outputMap = parsedMap

		if stage.Checks == nil || len(stage.Checks.Commands) == 0 {
			checksPassed = true
			return stageExecOutcome{
				outcome:       "succeeded",
				stageStatus:   model.StageRunSucceeded,
				stopReason:    model.StopReasonCompleted,
				sessionID:     sessionID,
				lastSeq:       lastSeq,
				reattached:    reattached,
				outputJSON:    outputJSON,
				outputMap:     outputMap,
				checksPassed:  checksPassed,
				l1Iterations:  l1Iterations,
				outputRepairs: outputRepairs,
				exitCode:      0,
			}, nil
		}

		l1Iterations++
		checkCfg := buildCheckSuiteConfig(stage.Checks, outputMap)
		checkRes, cErr := RunL1Checks(ctx, checkCfg, workDir, nil, shellExec)
		if cErr != nil {
			return stageExecOutcome{
				outcome:       "failed",
				stageStatus:   model.StageRunFailed,
				sessionID:     sessionID,
				lastSeq:       lastSeq,
				reattached:    reattached,
				l1Iterations:  l1Iterations,
				outputRepairs: outputRepairs,
				errorMessage:  cErr.Error(),
			}, cErr
		}
		if checkRes.Passed {
			checksPassed = true
			return stageExecOutcome{
				outcome:       "succeeded",
				stageStatus:   model.StageRunSucceeded,
				stopReason:    model.StopReasonCompleted,
				sessionID:     sessionID,
				lastSeq:       lastSeq,
				reattached:    reattached,
				outputJSON:    outputJSON,
				outputMap:     outputMap,
				checksPassed:  true,
				l1Iterations:  l1Iterations,
				outputRepairs: outputRepairs,
				exitCode:      0,
			}, nil
		}

		checksPassed = false
		errMessage = checkRes.FeedbackText
		if checkRes.TimedOut && checkRes.TimeoutAction == "terminate" {
			return stageExecOutcome{
				outcome:       "failed",
				stageStatus:   model.StageRunTimedOut,
				stopReason:    model.StopReasonTimeout,
				sessionID:     sessionID,
				lastSeq:       lastSeq,
				reattached:    reattached,
				outputJSON:    outputJSON,
				outputMap:     outputMap,
				checksPassed:  false,
				l1Iterations:  l1Iterations,
				outputRepairs: outputRepairs,
				exitCode:      1,
				errorMessage:  errMessage,
			}, nil
		}
		if iter >= maxCheckIters {
			break
		}
		promptText = checkRes.FeedbackText
		afterSeq = lastSeq
	}

	return stageExecOutcome{
		outcome:       "failed",
		stageStatus:   model.StageRunFailed,
		stopReason:    model.StopReasonCompleted,
		sessionID:     sessionID,
		lastSeq:       lastSeq,
		reattached:    reattached,
		outputJSON:    outputJSON,
		outputMap:     outputMap,
		checksPassed:  checksPassed,
		l1Iterations:  l1Iterations,
		outputRepairs: outputRepairs,
		exitCode:      1,
		errorMessage:  errMessage,
	}, nil
}

func (s *Service) runAgentTurn(
	ctx context.Context,
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
	row *activeStageRow,
	workDir string,
	tier runnerhost.SandboxTier,
	harness, modelName, systemPrompt, sessionID, prompt string,
	afterSeq int64,
) (runnerhost.StageExecResult, error) {
	var (
		cbMu         sync.Mutex
		boundSession = sessionID
		maxSeq       = row.lastDurableSeq
	)
	runnerID := stage.Runner
	if runnerID == "" {
		if w, ok := run.bp.Worker(stage.Worker); ok && w != nil {
			runnerID = w.Runner
		}
	}
	res, err := s.runners.ExecStage(ctx, runnerhost.StageExecRequest{
		FactoryID:    run.factoryID,
		RunID:        run.id,
		StageRunID:   row.id,
		SessionID:    sessionID,
		WorkspaceDir: workDir,
		Harness:      harness,
		Model:        modelName,
		Prompt:       prompt,
		SystemPrompt: systemPrompt,
		AfterSeq:     afterSeq,
		ReadOnly:     stage.WorkspaceIsolation == "readonly_shared",
		RunnerID:     runnerID,
		SandboxTier:  tier,
		OnSession: func(sid string, lastSeq int64) {
			cbMu.Lock()
			if sid != "" {
				boundSession = sid
			}
			if lastSeq > maxSeq {
				maxSeq = lastSeq
			}
			persistSeq := maxSeq
			cbMu.Unlock()
			if sid != "" {
				s.persistStageSession(context.Background(), row.id, sid, persistSeq)
			}
		},
		OnEvent: func(ev runnerhost.StreamEvent) {
			cbMu.Lock()
			if ev.Seq > maxSeq {
				maxSeq = ev.Seq
			}
			needPersist := false
			persistSID := ""
			persistSeq := maxSeq
			if ev.SessionID != "" && boundSession == "" {
				boundSession = ev.SessionID
				needPersist = true
				persistSID = ev.SessionID
			}
			cbMu.Unlock()
			if needPersist {
				s.persistStageSession(context.Background(), row.id, persistSID, persistSeq)
			}
		},
	})
	cbMu.Lock()
	if maxSeq > row.lastDurableSeq {
		row.lastDurableSeq = maxSeq
	}
	if res.SessionID == "" && boundSession != "" {
		res.SessionID = boundSession
	}
	if res.LastSeq < maxSeq {
		res.LastSeq = maxSeq
	}
	cbMu.Unlock()
	return res, err
}

func (s *Service) ensureValidFinalOutput(
	ctx context.Context,
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
	row *activeStageRow,
	workDir string,
	tier runnerhost.SandboxTier,
	harness, modelName, systemPrompt string,
	sessionID *string,
	lastSeq *int64,
	rawOutput string,
) (string, map[string]any, int, error) {
	if len(stage.OutputsSchema) == 0 {
		trimmed := strings.TrimSpace(rawOutput)
		if trimmed == "" {
			return "{}", map[string]any{}, 0, nil
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil && obj != nil {
			b, _ := json.Marshal(obj)
			return string(b), obj, 0, nil
		}
		m := map[string]any{"text": trimmed}
		b, _ := json.Marshal(m)
		return string(b), m, 0, nil
	}

	cur := rawOutput
	repairs := 0
	for attempt := 0; attempt <= maxFinalOutputRepairs; attempt++ {
		canonical, violations, err := ValidateFinalOutput(stage.OutputsSchema, []byte(cur))
		if err == nil {
			var obj map[string]any
			_ = json.Unmarshal([]byte(canonical), &obj)
			if obj == nil {
				obj = map[string]any{}
			}
			return canonical, obj, repairs, nil
		}
		if attempt >= maxFinalOutputRepairs {
			return "", nil, repairs, err
		}
		repairs++
		repairPrompt := BuildFinalOutputRepairPrompt(
			stage.OutputsSchema, violations, errors.Is(err, ErrFinalOutputMissing),
		)
		turnRes, turnErr := s.runAgentTurn(
			ctx, run, stage, row, workDir, tier, harness, modelName, systemPrompt,
			*sessionID, repairPrompt, *lastSeq,
		)
		if turnRes.SessionID != "" {
			*sessionID = turnRes.SessionID
			s.persistStageSession(context.Background(), row.id, *sessionID, turnRes.LastSeq)
		}
		if turnRes.LastSeq > *lastSeq {
			*lastSeq = turnRes.LastSeq
		}
		if turnErr != nil {
			return "", nil, repairs, turnErr
		}
		cur = turnRes.Output
	}
	return "", nil, repairs, ErrFinalOutputInvalid
}

func (s *Service) scanStageLogEvents(
	factoryID, stageRunID string,
	visit func(ev runnerhost.StreamEvent),
) {
	if s.logs == nil {
		return
	}
	var (
		offset int64
		carry  []byte
	)
	processLine := func(raw []byte) {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			return
		}
		var ev runnerhost.StreamEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return
		}
		visit(ev)
	}
	for {
		chunk, nextOff, eof, err := s.logs.Tail(factoryID, stageRunID, offset, 64*1024)
		if err != nil {
			break
		}
		if len(chunk) > 0 {
			offset = nextOff
			data := chunk
			if len(carry) > 0 {
				data = append(carry, chunk...)
				carry = nil
			}
			for {
				idx := bytes.IndexByte(data, '\n')
				if idx < 0 {
					break
				}
				processLine(data[:idx])
				data = data[idx+1:]
			}
			if len(data) > 0 {
				carry = append([]byte(nil), data...)
			}
		}
		if eof || len(chunk) == 0 {
			break
		}
	}
	if len(carry) > 0 {
		processLine(carry)
	}
}

func (s *Service) maxLoggedStageSeq(factoryID, stageRunID string) int64 {
	var maxSeq int64 = -1
	s.scanStageLogEvents(factoryID, stageRunID, func(ev runnerhost.StreamEvent) {
		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
	})
	return maxSeq
}

func (s *Service) reconstructReattachedOutput(factoryID, stageRunID, suffix string) string {
	if s.logs == nil {
		return suffix
	}
	var (
		curBuf        strings.Builder
		lastCompleted string
		turnEnded     bool
		seen          = make(map[int64]struct{})
	)
	s.scanStageLogEvents(factoryID, stageRunID, func(ev runnerhost.StreamEvent) {
		if ev.Seq > 0 {
			if _, dup := seen[ev.Seq]; dup {
				return
			}
			seen[ev.Seq] = struct{}{}
		}
		switch strings.ToLower(ev.Kind) {
		case "turn_started", "turn.started":
			curBuf.Reset()
			turnEnded = false
		case "text_delta", "delta", "output", "assistant", "text", "stdout":
			if turnEnded {
				curBuf.Reset()
				turnEnded = false
			}
			curBuf.WriteString(ev.Data)
		case "done", "completed", "turn_completed", "turn.completed":
			if ev.Data != "" {
				if turnEnded {
					curBuf.Reset()
					turnEnded = false
				}
				curBuf.WriteString(ev.Data)
			}
			lastCompleted = curBuf.String()
			turnEnded = true
		}
	})
	if curBuf.Len() > 0 {
		return curBuf.String()
	}
	if lastCompleted != "" {
		return lastCompleted
	}
	return suffix
}

func (s *Service) finalizeStageCancellation(
	ctx context.Context,
	blueprintRunID, stageRunID string,
	expectedEpoch int64,
	sessionID string,
	stage *blueprint.CompiledStage,
	cause error,
) (bool, error) {
	curEpoch, curRunStatus, err := s.readBlueprintRunControl(ctx, blueprintRunID)
	if err != nil {
		return false, err
	}
	isControlCancel := curEpoch != expectedEpoch ||
		curRunStatus == model.BlueprintRunPaused ||
		curRunStatus == model.BlueprintRunCancelled ||
		errors.Is(cause, context.Canceled)
	if !isControlCancel {
		return false, nil
	}

	if sessionID != "" && s.runners != nil && stage != nil {
		cancelCtx, cancelFn := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.runners.CancelStage(cancelCtx, stage.Runner, isolationToSandboxTier(stage.WorkspaceIsolation), sessionID, "cancelled")
		cancelFn()
	}

	nowMS := model.NowMS()
	stopReason := model.StopReasonUserCancelled
	err = s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs
			 SET status = 'cancelled',
			     outcome = 'cancelled',
			     stop_reason = ?,
			     finished_at_ms = COALESCE(finished_at_ms, ?),
			     updated_at_ms = ?
			 WHERE id = ? AND status IN ('queued', 'running', 'pausing')`,
			string(stopReason), nowMS, nowMS, stageRunID,
		)
		return err
	})
	return true, err
}

const maxCachedBlueprints = 64

func (s *Service) getCachedBlueprint(sha string) (*blueprint.FrozenBlueprint, bool) {
	if sha == "" {
		return nil, false
	}
	s.mu.Lock()
	bp, ok := s.bpCache[sha]
	s.mu.Unlock()
	return bp, ok
}

func (s *Service) putCachedBlueprint(sha string, bp *blueprint.FrozenBlueprint) {
	if sha == "" || bp == nil {
		return
	}
	s.mu.Lock()
	if s.bpCache == nil {
		s.bpCache = make(map[string]*blueprint.FrozenBlueprint, 16)
	}
	if _, exists := s.bpCache[sha]; !exists {
		if len(s.bpCacheOrder) >= maxCachedBlueprints {
			evict := s.bpCacheOrder[0]
			s.bpCacheOrder = s.bpCacheOrder[1:]
			delete(s.bpCache, evict)
		}
		s.bpCacheOrder = append(s.bpCacheOrder, sha)
	}
	s.bpCache[sha] = bp
	s.mu.Unlock()
}

func (s *Service) loadBlueprintRunAndInFlightStage(ctx context.Context, runID string) (*loadedBlueprintRun, activeStageRow, bool, error) {
	var (
		factoryID    string
		projectID    sql.NullString
		issueID      sql.NullString
		bpSHA        string
		statusRaw    string
		controlEpoch int64
		totalVisits  int
		curStage     sql.NullString
		snapJSON     string
		dagJSON      string
		bp           *blueprint.FrozenBlueprint
		stageRow     activeStageRow
		hasStage     bool
	)
	err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		if err := tx.QueryRowContext(
			rctx,
			`SELECT factory_id, project_id, issue_id, blueprint_sha256, status, control_epoch, total_visits,
			        current_stage_key, json(dag_state_jsonb)
			 FROM blueprint_runs WHERE id = ?`,
			runID,
		).Scan(
			&factoryID, &projectID, &issueID, &bpSHA, &statusRaw, &controlEpoch, &totalVisits,
			&curStage, &dagJSON,
		); err != nil {
			return err
		}
		if cached, ok := s.getCachedBlueprint(bpSHA); ok {
			bp = cached
		} else {
			if err := tx.QueryRowContext(
				rctx,
				`SELECT json(blueprint_snapshot_jsonb) FROM blueprint_runs WHERE id = ?`,
				runID,
			).Scan(&snapJSON); err != nil {
				return err
			}
		}
		st := model.BlueprintRunStatus(statusRaw)
		if st == model.BlueprintRunQueued || st == model.BlueprintRunRunning {
			var (
				stRaw  string
				wPath  sql.NullString
				base   sql.NullString
				convID sql.NullString
			)
			qErr := tx.QueryRowContext(
				rctx,
				`SELECT id, stage_key, ordinal, visit_num, attempt_num, agent_id, status,
				        control_epoch, workspace_path, git_base_sha, openhands_conversation_id, last_durable_seq
				 FROM stage_runs
				 WHERE blueprint_run_id = ? AND parent_stage_run_id IS NULL AND status = 'running'
				 ORDER BY ordinal DESC, id DESC
				 LIMIT 1`,
				runID,
			).Scan(
				&stageRow.id, &stageRow.stageKey, &stageRow.ordinal, &stageRow.visitNum, &stageRow.attemptNum,
				&stageRow.agentID, &stRaw, &stageRow.controlEpoch, &wPath, &base, &convID, &stageRow.lastDurableSeq,
			)
			if qErr == nil {
				stageRow.status = model.StageRunStatus(stRaw)
				stageRow.workspacePath = wPath.String
				stageRow.gitBaseSHA = base.String
				stageRow.conversationID = convID.String
				hasStage = true
			} else if !errors.Is(qErr, sql.ErrNoRows) {
				return qErr
			}
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, activeStageRow{}, false, store.ErrNotFound
	}
	if err != nil {
		return nil, activeStageRow{}, false, fmt.Errorf("load blueprint_run %s: %w", runID, err)
	}

	if bp == nil {
		var parsed blueprint.FrozenBlueprint
		if err := json.Unmarshal([]byte(snapJSON), &parsed); err != nil {
			return nil, activeStageRow{}, false, fmt.Errorf("decode frozen blueprint snapshot: %w", err)
		}
		bp = &parsed
		s.putCachedBlueprint(bpSHA, bp)
	}
	var dag dagRuntimeState
	_ = json.Unmarshal([]byte(dagJSON), &dag)
	if dag.StageVisits == nil {
		dag.StageVisits = make(map[string]int)
	}
	if dag.GoalGateOutcomes == nil {
		dag.GoalGateOutcomes = make(map[string]string)
	}
	if dag.ThreadSessions == nil {
		dag.ThreadSessions = make(map[string]string)
	}
	if dag.Context == nil {
		dag.Context = make(map[string]any)
	}

	return &loadedBlueprintRun{
		id:           runID,
		factoryID:    factoryID,
		projectID:    projectID.String,
		issueID:      issueID.String,
		status:       model.BlueprintRunStatus(statusRaw),
		controlEpoch: controlEpoch,
		totalVisits:  totalVisits,
		currentStage: curStage.String,
		bp:           bp,
		dag:          dag,
	}, stageRow, hasStage, nil
}

func (s *Service) createRunningStageRow(
	ctx context.Context,
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
	workDir, baseSHA string,
) (activeStageRow, error) {
	nowMS := model.NowMS()
	stageRunID := model.NewUUIDv7()
	var row activeStageRow

	err := s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		agentID, err := ensureWorkerAgentTx(wctx, tx, run.factoryID, stage.Worker, run.bp, nowMS)
		if err != nil {
			return err
		}
		var maxOrdinal, prevVisits int
		if err := tx.QueryRowContext(
			wctx,
			`SELECT COALESCE(MAX(ordinal), 0),
			        COALESCE(SUM(CASE WHEN parent_stage_run_id IS NULL AND stage_key = ? THEN 1 ELSE 0 END), 0)
			 FROM stage_runs WHERE blueprint_run_id = ?`,
			stage.Key, run.id,
		).Scan(&maxOrdinal, &prevVisits); err != nil {
			return err
		}

		ordinal := maxOrdinal + 1
		visitNum := prevVisits + 1
		iso := normalizeWorkspaceIsolation(stage.WorkspaceIsolation)
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (
			     id, factory_id, blueprint_run_id, stage_key, ordinal, visit_num, attempt_num,
			     control_epoch, agent_id, issue_id, project_id, status,
			     workspace_isolation, workspace_path, git_base_sha, controller_boot_id,
			     started_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, 'running', ?, ?, ?, ?, ?, ?, ?)`,
			stageRunID, run.factoryID, run.id, stage.Key, ordinal, visitNum,
			run.controlEpoch, agentID, nullStrVal(run.issueID), nullStrVal(run.projectID),
			iso, nullStrVal(workDir), nullStrVal(baseSHA), nullStrVal(s.bootID),
			nowMS, nowMS, nowMS,
		); err != nil {
			return fmt.Errorf("insert stage_run: %w", err)
		}
		if _, err := tx.ExecContext(
			wctx,
			`UPDATE blueprint_runs SET current_stage_key = ?, updated_at_ms = ? WHERE id = ?`,
			stage.Key, nowMS, run.id,
		); err != nil {
			return err
		}

		row = activeStageRow{
			id:             stageRunID,
			stageKey:       stage.Key,
			ordinal:        ordinal,
			visitNum:       visitNum,
			attemptNum:     1,
			agentID:        agentID,
			status:         model.StageRunRunning,
			controlEpoch:   run.controlEpoch,
			workspacePath:  workDir,
			gitBaseSHA:     baseSHA,
			lastDurableSeq: -1,
		}
		return nil
	})
	return row, err
}

func (s *Service) claimReattachStageRow(ctx context.Context, stageRunID string) error {
	nowMS := model.NowMS()
	return s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs SET controller_boot_id = ?, updated_at_ms = ? WHERE id = ? AND status = 'running'`,
			nullStrVal(s.bootID), nowMS, stageRunID,
		)
		return err
	})
}

func (s *Service) persistStageSession(ctx context.Context, stageRunID, sessionID string, seq int64) {
	nowMS := model.NowMS()
	_ = s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs
			 SET openhands_conversation_id = COALESCE(NULLIF(?, ''), openhands_conversation_id),
			     last_durable_seq = MAX(last_durable_seq, ?),
			     updated_at_ms = ?
			 WHERE id = ?`,
			sessionID, seq, nowMS, stageRunID,
		)
		return err
	})
}

func (s *Service) commitStageCompletion(
	ctx context.Context,
	run *loadedBlueprintRun,
	stageRunID string,
	execRes stageExecOutcome,
	routeDec RouteDecision,
	cpRes checkpoint.GitCheckpointResult,
	nextRunStatus model.BlueprintRunStatus,
	nextTotalVisits int,
) error {
	nowMS := model.NowMS()
	dagBytes, err := json.Marshal(run.dag)
	if err != nil {
		return err
	}
	resJSON := execRes.outputJSON
	if strings.TrimSpace(resJSON) == "" {
		resJSON = "{}"
	}
	var finishedMS any
	if nextRunStatus == model.BlueprintRunSucceeded ||
		nextRunStatus == model.BlueprintRunFailed ||
		nextRunStatus == model.BlueprintRunCancelled {
		finishedMS = nowMS
	}

	return s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if _, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs
			 SET status = ?,
			     outcome = ?,
			     stop_reason = ?,
			     openhands_conversation_id = COALESCE(?, openhands_conversation_id),
			     last_durable_seq = MAX(last_durable_seq, ?),
			     git_commit_sha = COALESCE(?, git_commit_sha),
			     result_jsonb = jsonb(?),
			     error_message = ?,
			     exit_code = ?,
			     finished_at_ms = ?,
			     updated_at_ms = ?
			 WHERE id = ? AND control_epoch = ?`,
			string(execRes.stageStatus), execRes.outcome, nullStrVal(string(execRes.stopReason)),
			nullStrVal(execRes.sessionID), execRes.lastSeq, nullStrVal(cpRes.CommitSHA),
			resJSON, nullStrVal(execRes.errorMessage), execRes.exitCode,
			nowMS, nowMS, stageRunID, run.controlEpoch,
		); err != nil {
			return fmt.Errorf("finalize stage_run: %w", err)
		}

		res, err := tx.ExecContext(
			wctx,
			`UPDATE blueprint_runs
			 SET status = ?,
			     current_stage_key = ?,
			     total_visits = ?,
			     dag_state_jsonb = jsonb(?),
			     finished_at_ms = COALESCE(?, finished_at_ms),
			     updated_at_ms = ?
			 WHERE id = ? AND control_epoch = ?`,
			string(nextRunStatus), nullStrVal(routeDec.NextStage), nextTotalVisits,
			string(dagBytes), finishedMS, nowMS, run.id, run.controlEpoch,
		)
		if err != nil {
			return fmt.Errorf("advance blueprint_run: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 && nextRunStatus == model.BlueprintRunRunning {
			tx.SignalOnCommit("blueprint.step_advanced", run.factoryID, run.id)
		}
		return nil
	})
}

func (s *Service) markBlueprintRunRunning(ctx context.Context, runID string, epoch int64) error {
	nowMS := model.NowMS()
	return s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE blueprint_runs SET status = 'running', updated_at_ms = ?
			 WHERE id = ? AND status = 'queued' AND control_epoch = ?`,
			nowMS, runID, epoch,
		)
		return err
	})
}

func (s *Service) finishBlueprintRun(
	ctx context.Context,
	runID string,
	epoch int64,
	status model.BlueprintRunStatus,
	dag dagRuntimeState,
	totalVisits int,
	stageKey string,
) error {
	nowMS := model.NowMS()
	dagBytes, _ := json.Marshal(dag)
	return s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE blueprint_runs
			 SET status = ?, current_stage_key = ?, total_visits = ?,
			     dag_state_jsonb = jsonb(?), finished_at_ms = ?, updated_at_ms = ?
			 WHERE id = ? AND control_epoch = ?`,
			string(status), nullStrVal(stageKey), totalVisits, string(dagBytes), nowMS, nowMS, runID, epoch,
		)
		return err
	})
}

func (s *Service) readBlueprintRunControl(ctx context.Context, runID string) (int64, model.BlueprintRunStatus, error) {
	var epoch int64
	var statusRaw string
	err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		return tx.QueryRowContext(
			rctx, `SELECT control_epoch, status FROM blueprint_runs WHERE id = ?`, runID,
		).Scan(&epoch, &statusRaw)
	})
	return epoch, model.BlueprintRunStatus(statusRaw), err
}

func (s *Service) ensureRunWorkspace(
	ctx context.Context,
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
) (string, string, error) {
	workDir := strings.TrimSpace(run.dag.WorkspaceDir)
	baseRef := strings.TrimSpace(run.dag.BaseRef)
	if workDir == "" || stage.WorkspaceIsolation != "worktree" || run.dag.WorktreePrepared {
		return workDir, baseRef, nil
	}
	if s.runners == nil || s.runners.Workspace() == nil {
		return workDir, baseRef, nil
	}
	prepRes, err := s.runners.Workspace().PrepareWorktree(ctx, wire.HostWorkspacePrepareParams{
		RepoDir:   workDir,
		Branch:    checkpoint.RunBranchName(run.id),
		BaseRef:   baseRef,
		Isolation: stage.WorkspaceIsolation,
	})
	if err != nil {
		if errors.Is(err, runnerhost.ErrNoHostPeer) {
			return workDir, baseRef, nil
		}
		return "", "", fmt.Errorf("prepare worktree: %w", err)
	}
	if prepRes.WorktreeDir != "" {
		run.dag.WorkspaceDir = prepRes.WorktreeDir
		workDir = prepRes.WorktreeDir
	}
	if prepRes.HeadSHA != "" {
		run.dag.BaseRef = prepRes.HeadSHA
		baseRef = prepRes.HeadSHA
	}
	run.dag.WorktreePrepared = true
	return workDir, baseRef, nil
}

func (s *Service) checkpointGitBridge() checkpoint.GitBridge {
	if s.runners == nil || s.runners.Workspace() == nil {
		return nil
	}
	return &workspaceGitBridge{ws: s.runners.Workspace()}
}

type workspaceGitBridge struct {
	ws runnerhost.WorkspaceBridge
}

func (b *workspaceGitBridge) CheckpointCommit(
	ctx context.Context,
	dir, message string,
	trailers map[string]string,
	excludeGlobs []string,
) (string, bool, error) {
	res, err := b.ws.GitCheckpoint(ctx, wire.HostWorkspaceCheckpointParams{
		Dir:          dir,
		Message:      message,
		Trailers:     trailers,
		ExcludeGlobs: excludeGlobs,
	})
	if errors.Is(err, runnerhost.ErrNoHostPeer) {
		return "", false, checkpoint.ErrBridgeUnavailable
	}
	return res.CommitSHA, res.Reused, err
}

func (b *workspaceGitBridge) GitDiff(ctx context.Context, dir, baseRef string, maxBytes int) (string, error) {
	res, err := b.ws.GitDiff(ctx, wire.HostWorkspaceGitDiffParams{
		Dir:      dir,
		BaseRef:  baseRef,
		MaxBytes: maxBytes,
	})
	if errors.Is(err, runnerhost.ErrNoHostPeer) {
		return "", checkpoint.ErrBridgeUnavailable
	}
	if err != nil {
		return "", err
	}
	return res.Diff, nil
}

func buildCheckSuiteConfig(cc *blueprint.CompiledChecks, outputMap map[string]any) CheckSuiteConfig {
	cmds := make([]CheckCommand, 0, len(cc.Commands))
	for _, c := range cc.Commands {
		cmds = append(cmds, CheckCommand{Name: c.Name, Run: c.Run})
	}
	verdict := ""
	if outputMap != nil {
		if v, ok := outputMap["verdict"].(string); ok {
			verdict = v
		}
	}
	timeout := time.Duration(cc.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = DefaultCheckTimeout
	}
	return CheckSuiteConfig{
		Mode:             cc.Mode,
		MaxIterations:    cc.MaxIterations,
		Timeout:          timeout,
		TimeoutAction:    cc.TimeoutAction,
		OnFailureCleanup: cc.OnFailureCleanup,
		Commands:         cmds,
		AgentVerdict:     verdict,
	}
}

func resolveStageModelAndPrompt(
	stage *blueprint.CompiledStage,
	worker *blueprint.CompiledWorker,
) (string, string, string) {
	var harness, modelName, sysPrompt string
	if worker != nil {
		sysPrompt = worker.SystemPrompt
		if worker.Harness != nil {
			harness = worker.Harness.Type
			modelName = worker.Harness.Model
		}
		if modelName == "" {
			modelName = worker.Model
		}
	}
	if stage != nil {
		if stage.Harness != nil {
			if stage.Harness.Type != "" {
				harness = stage.Harness.Type
			}
			if stage.Harness.Model != "" {
				modelName = stage.Harness.Model
			}
		}
		if stage.Model != "" {
			modelName = stage.Model
		}
	}
	return harness, modelName, sysPrompt
}

func resolveStartStageKey(bp *blueprint.FrozenBlueprint) string {
	if bp == nil {
		return ""
	}
	for _, tr := range bp.StartTransitions {
		if strings.TrimSpace(tr.Stage) != "" {
			return strings.TrimSpace(tr.Stage)
		}
	}
	if len(bp.StageOrder) > 0 {
		return bp.StageOrder[0]
	}
	return ""
}

func isolationToSandboxTier(iso string) runnerhost.SandboxTier {
	switch strings.ToLower(strings.TrimSpace(iso)) {
	case "local_repo", "readonly_shared":
		return runnerhost.TierLocalRepo
	case "container":
		return runnerhost.TierContainer
	case "cloud":
		return runnerhost.TierCloud
	case "microvm":
		return runnerhost.TierMicroVM
	default:
		return runnerhost.TierWorktree
	}
}

func normalizeWorkspaceIsolation(iso string) string {
	switch strings.ToLower(strings.TrimSpace(iso)) {
	case "local_repo", "readonly_shared", "worktree", "container", "cloud", "microvm":
		return strings.ToLower(strings.TrimSpace(iso))
	default:
		return "worktree"
	}
}

func (s *Service) handleGateControlRace(
	ctx context.Context,
	run *loadedBlueprintRun,
	stageRunID, stageKey, sessionID string,
	stage *blueprint.CompiledStage,
) (StepOutcome, error) {
	_, _ = s.finalizeStageCancellation(ctx, run.id, stageRunID, run.controlEpoch, sessionID, stage, context.Canceled)
	_, curStatus, _ := s.readBlueprintRunControl(ctx, run.id)
	st := StepCancelled
	if curStatus == model.BlueprintRunPaused {
		st = StepYielded
	}
	return StepOutcome{
		BlueprintRunID: run.id,
		StageRunID:     stageRunID,
		StageKey:       stageKey,
		Status:         st,
	}, nil
}

func hasForEachExtension(stage *blueprint.CompiledStage) bool {
	_, ok := lookupStageExt(stage, "forEach", "for_each")
	return ok
}

func findNextTriggeredGate(
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
	mode string,
	startIdx int,
	execRes *stageExecOutcome,
) (blueprint.CompiledGate, int, bool) {
	if stage == nil || len(stage.Gates) == 0 {
		return blueprint.CompiledGate{}, 0, false
	}
	filtered := make([]blueprint.CompiledGate, 0, len(stage.Gates))
	for _, g := range stage.Gates {
		gm := strings.ToLower(strings.TrimSpace(g.Mode))
		if gm == "auto" {
			continue
		}
		if gm == "" || gm == "human" {
			gm = "after"
		}
		if gm == mode {
			filtered = append(filtered, g)
		}
	}
	for i := startIdx; i < len(filtered); i++ {
		g := filtered[i]
		if strings.TrimSpace(g.When) != "" {
			outMap := map[string]any{}
			outcome := "running"
			checksPassed := true
			if execRes != nil {
				if execRes.outputMap != nil {
					outMap = execRes.outputMap
				}
				outcome = execRes.outcome
				checksPassed = execRes.checksPassed
			}
			env := buildRouteExprEnv(RouteInput{
				Blueprint:    run.bp,
				Stage:        stage,
				Outcome:      outcome,
				Output:       outMap,
				Context:      run.dag.Context,
				GateResults:  run.dag.GateResults,
				ChecksPassed: checksPassed,
			}, outcome)
			ok, err := blueprint.EvalCondition(g.When, env)
			if err == nil && !ok {
				continue
			}
		}
		return g, i, true
	}
	return blueprint.CompiledGate{}, len(filtered), false
}

func ensureWorkerAgentTx(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID, workerName string,
	bp *blueprint.FrozenBlueprint,
	nowMS int64,
) (string, error) {
	name := strings.TrimSpace(workerName)
	if name == "" && bp != nil {
		name = bp.ForemanWorker
	}
	if name == "" {
		name = "foreman"
	}
	var existingID string
	err := tx.QueryRowContext(
		ctx, `SELECT id FROM agents WHERE factory_id = ? AND name = ? LIMIT 1`, factoryID, name,
	).Scan(&existingID)
	if err == nil && existingID != "" {
		return existingID, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("lookup worker agent %q: %w", name, err)
	}
	maxConc := 1
	role := "engineer"
	if bp != nil {
		if w, ok := bp.Worker(name); ok && w != nil {
			if w.MaxConcurrentRuns >= 1 && w.MaxConcurrentRuns <= 50 {
				maxConc = w.MaxConcurrentRuns
			}
			if w.Role != "" {
				role = w.Role
			}
		}
	}
	agentID := model.NewUUIDv7()
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO agents (
		     id, factory_id, name, role, max_concurrent_runs, created_at_ms, updated_at_ms
		 ) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		agentID, factoryID, name, role, maxConc, nowMS, nowMS,
	); err != nil {
		return "", fmt.Errorf("auto-create worker agent %q: %w", name, err)
	}
	return agentID, nil
}

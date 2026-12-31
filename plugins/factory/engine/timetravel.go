package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/checkpoint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

// Sentinel errors for time-travel ForkRun and RewindRun preconditions.
var (
	ErrCannotForkParallelBranch     = errors.New("engine: cannot fork or rewind a parallel child branch checkpoint")
	ErrCannotForkTerminalCheckpoint = errors.New("engine: cannot fork a terminal checkpoint unless rerun_last is true")
	ErrCannotRewindNonTerminal      = errors.New("engine: can only rewind a terminal blueprint run")
	ErrRunAlreadySuperseded         = errors.New("engine: source blueprint run has already been superseded")
)

// ForkRunRequest creates a new blueprint run continuing from a historical stage checkpoint.
type ForkRunRequest struct {
	SourceRunID  string
	CheckpointID string
	RerunLast    bool
	WorkDir      string
	WorktreeDir  string
	Actor        string
	ExecuteSync  bool
}

// RewindRunRequest forks a terminal run from a checkpoint and marks the source run superseded.
type RewindRunRequest struct {
	SourceRunID  string
	CheckpointID string
	RerunLast    bool
	WorkDir      string
	WorktreeDir  string
	Actor        string
	ExecuteSync  bool
}

// ForkRunResult reports the forked or rewound blueprint run and fidelity downgrade status.
type ForkRunResult struct {
	NewRunID           string                   `json:"new_run_id"`
	SourceRunID        string                   `json:"source_run_id"`
	CheckpointID       string                   `json:"checkpoint_id"`
	ResumeStageKey     string                   `json:"resume_stage_key"`
	BranchName         string                   `json:"branch_name"`
	WorkspaceDir       string                   `json:"workspace_dir,omitempty"`
	BaseCommitSHA      string                   `json:"base_commit_sha,omitempty"`
	Status             model.BlueprintRunStatus `json:"status"`
	FidelityDowngraded bool                     `json:"fidelity_downgraded,omitempty"`
	SupersededSource   bool                     `json:"superseded_source,omitempty"`
}

// ForkRun clones a blueprint run from CheckpointID onto a new factory/run/<new_id> branch.
func (s *Service) ForkRun(ctx context.Context, req ForkRunRequest) (ForkRunResult, error) {
	return s.forkOrRewind(ctx, req, false)
}

// RewindRun forks a terminal blueprint run and atomically sets superseded_by_run_id on the source.
func (s *Service) RewindRun(ctx context.Context, req RewindRunRequest) (ForkRunResult, error) {
	return s.forkOrRewind(ctx, ForkRunRequest{
		SourceRunID:  req.SourceRunID,
		CheckpointID: req.CheckpointID,
		RerunLast:    req.RerunLast,
		WorkDir:      req.WorkDir,
		WorktreeDir:  req.WorktreeDir,
		Actor:        req.Actor,
		ExecuteSync:  req.ExecuteSync,
	}, true)
}

type forkCheckpointInfo struct {
	cpID           string
	stageRunID     string
	stageKey       string
	nextStageKey   string
	outcome        string
	contextJSON    string
	cpCommitSHA    string
	stageBaseSHA   string
	parentStageID  string
	hasBranchIndex bool
	createdAtMS    int64
}

func (s *Service) forkOrRewind(
	ctx context.Context,
	req ForkRunRequest,
	isRewind bool,
) (ForkRunResult, error) {
	if s.st == nil {
		return ForkRunResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.SourceRunID = strings.TrimSpace(req.SourceRunID)
	req.CheckpointID = strings.TrimSpace(req.CheckpointID)
	if req.SourceRunID == "" || req.CheckpointID == "" {
		return ForkRunResult{}, fmt.Errorf("%w: source_run_id and checkpoint_id are required", store.ErrInvalidArgument)
	}

	var (
		srcRun       *loadedBlueprintRun
		srcSnapJSON  string
		srcBPName    string
		srcBPVersion string
		srcBPSHA     string
		srcDefID     string
		srcSupBy     string
		cpInfo       forkCheckpointInfo
		priorVisits  map[string]int
		priorGoals   map[string]string
		totalVisits  int
	)

	err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		var (
			factoryID string
			projectID sql.NullString
			issueID   sql.NullString
			defID     sql.NullString
			supBy     sql.NullString
			statusRaw string
			epoch     int64
			curStage  sql.NullString
			dagJSON   string
		)
		qErr := tx.QueryRowContext(
			rctx,
			`SELECT factory_id, project_id, issue_id, definition_id, blueprint_name,
			        blueprint_version, blueprint_sha256, json(blueprint_snapshot_jsonb),
			        superseded_by_run_id, status, control_epoch, current_stage_key, json(dag_state_jsonb)
			 FROM blueprint_runs WHERE id = ?`,
			req.SourceRunID,
		).Scan(
			&factoryID, &projectID, &issueID, &defID, &srcBPName,
			&srcBPVersion, &srcBPSHA, &srcSnapJSON,
			&supBy, &statusRaw, &epoch, &curStage, &dagJSON,
		)
		if errors.Is(qErr, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if qErr != nil {
			return qErr
		}
		var bp blueprint.FrozenBlueprint
		if err := json.Unmarshal([]byte(srcSnapJSON), &bp); err != nil {
			return fmt.Errorf("decode source blueprint snapshot: %w", err)
		}
		var dag dagRuntimeState
		_ = json.Unmarshal([]byte(dagJSON), &dag)
		srcRun = &loadedBlueprintRun{
			id:           req.SourceRunID,
			factoryID:    factoryID,
			projectID:    projectID.String,
			issueID:      issueID.String,
			status:       model.BlueprintRunStatus(statusRaw),
			controlEpoch: epoch,
			currentStage: curStage.String,
			bp:           &bp,
			dag:          dag,
		}
		srcDefID = defID.String
		srcSupBy = supBy.String

		var (
			nextStage  sql.NullString
			cpCommit   sql.NullString
			stageBase  sql.NullString
			parentStID sql.NullString
			branchIdx  sql.NullInt64
		)
		qErr = tx.QueryRowContext(
			rctx,
			`SELECT c.id, c.stage_run_id, sr.stage_key, c.next_stage_key, c.outcome,
			        json(c.context_snapshot_jsonb), c.git_commit_sha, sr.git_base_sha,
			        sr.parent_stage_run_id, sr.branch_index, c.created_at_ms
			 FROM stage_checkpoints c
			 JOIN stage_runs sr ON sr.id = c.stage_run_id
			 WHERE c.id = ? AND c.blueprint_run_id = ?`,
			req.CheckpointID, req.SourceRunID,
		).Scan(
			&cpInfo.cpID, &cpInfo.stageRunID, &cpInfo.stageKey, &nextStage, &cpInfo.outcome,
			&cpInfo.contextJSON, &cpCommit, &stageBase,
			&parentStID, &branchIdx, &cpInfo.createdAtMS,
		)
		if errors.Is(qErr, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if qErr != nil {
			return qErr
		}
		cpInfo.nextStageKey = nextStage.String
		cpInfo.cpCommitSHA = cpCommit.String
		cpInfo.stageBaseSHA = stageBase.String
		cpInfo.parentStageID = parentStID.String
		cpInfo.hasBranchIndex = branchIdx.Valid

		priorVisits = make(map[string]int)
		priorGoals = make(map[string]string)
		rows, err := tx.QueryContext(
			rctx,
			`SELECT sr.stage_key, c.outcome
			 FROM stage_checkpoints c
			 JOIN stage_runs sr ON sr.id = c.stage_run_id
			 WHERE c.blueprint_run_id = ?
			   AND sr.parent_stage_run_id IS NULL
			   AND (c.created_at_ms < ? OR (c.created_at_ms = ? AND c.id <= ?))
			 ORDER BY c.created_at_ms ASC, c.id ASC`,
			req.SourceRunID, cpInfo.createdAtMS, cpInfo.createdAtMS, cpInfo.cpID,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sKey, outc string
			if err := rows.Scan(&sKey, &outc); err != nil {
				return err
			}
			priorVisits[sKey]++
			totalVisits++
			if st, ok := srcRun.bp.Stage(sKey); ok && st.GoalGate {
				priorGoals[sKey] = outc
			}
		}
		return rows.Err()
	})
	if err != nil {
		return ForkRunResult{}, err
	}

	if cpInfo.parentStageID != "" || cpInfo.hasBranchIndex {
		return ForkRunResult{}, ErrCannotForkParallelBranch
	}
	if !req.RerunLast && (cpInfo.nextStageKey == "" || cpInfo.nextStageKey == "end") {
		return ForkRunResult{}, ErrCannotForkTerminalCheckpoint
	}
	if isRewind {
		if !isTerminalBlueprintRun(srcRun.status) {
			return ForkRunResult{}, fmt.Errorf("%w: source status is %s", ErrCannotRewindNonTerminal, srcRun.status)
		}
		if srcSupBy != "" {
			return ForkRunResult{}, fmt.Errorf("%w: superseded by %s", ErrRunAlreadySuperseded, srcSupBy)
		}
	}

	resumeStage := cpInfo.nextStageKey
	targetCommit := cpInfo.cpCommitSHA
	if req.RerunLast {
		resumeStage = cpInfo.stageKey
		if cpInfo.stageBaseSHA != "" {
			targetCommit = cpInfo.stageBaseSHA
		}
		if priorVisits[cpInfo.stageKey] > 0 {
			priorVisits[cpInfo.stageKey]--
		}
		if totalVisits > 0 {
			totalVisits--
		}
	}

	restoredCtx := s.restoreCheckpointContext(cpInfo.contextJSON)
	newRunID := model.NewUUIDv7()
	branchName := checkpoint.RunBranchName(newRunID)

	fidelityDowngraded := false
	firstHopFidelity := ""
	if st, ok := srcRun.bp.Stage(resumeStage); ok && resolveEffectiveFidelity(srcRun.bp, st) == "full" {
		firstHopFidelity = "summary:high"
		fidelityDowngraded = true
	}

	baseWorkDir := firstNonEmpty(req.WorkDir, srcRun.dag.WorkspaceDir)
	workDir, resolvedCommit, err := s.checkoutForkWorkspace(ctx, baseWorkDir, req.WorktreeDir, branchName, targetCommit, newRunID)
	if err != nil {
		return ForkRunResult{}, err
	}

	newDAG := dagRuntimeState{
		NextStageKey:             resumeStage,
		WorkspaceDir:             workDir,
		WorkspaceKey:             WorkspaceKey(srcBPName, newRunID),
		BaseRef:                  resolvedCommit,
		WorktreePrepared:         workDir != "" && workDir != baseWorkDir,
		SafetyPreset:             srcRun.dag.SafetyPreset,
		StageVisits:              priorVisits,
		GoalGateOutcomes:         priorGoals,
		ThreadSessions:           make(map[string]string),
		Context:                  restoredCtx,
		GateResults:              make(map[string]map[string]any),
		FirstHopFidelityOverride: firstHopFidelity,
	}
	dagBytes, err := json.Marshal(newDAG)
	if err != nil {
		return ForkRunResult{}, err
	}

	nowMS := s.nowMS()
	err = s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if isRewind {
			var curStatus string
			var curSup sql.NullString
			if err := tx.QueryRowContext(
				wctx, `SELECT status, superseded_by_run_id FROM blueprint_runs WHERE id = ?`, req.SourceRunID,
			).Scan(&curStatus, &curSup); err != nil {
				return err
			}
			if !isTerminalBlueprintRun(model.BlueprintRunStatus(curStatus)) {
				return ErrCannotRewindNonTerminal
			}
			if curSup.Valid && curSup.String != "" {
				return ErrRunAlreadySuperseded
			}
		}

		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO blueprint_runs (
			     id, factory_id, project_id, issue_id, definition_id,
			     blueprint_name, blueprint_version, blueprint_sha256,
			     blueprint_snapshot_jsonb, forked_from_run_id, forked_from_checkpoint_id,
			     total_visits, status, current_stage_key, dag_state_jsonb,
			     created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, jsonb(?), ?, ?, ?, 'queued', ?, jsonb(?), ?, ?)`,
			newRunID, srcRun.factoryID, nullStrVal(srcRun.projectID), nullStrVal(srcRun.issueID), nullStrVal(srcDefID),
			srcBPName, srcBPVersion, srcBPSHA, srcSnapJSON, req.SourceRunID, req.CheckpointID,
			totalVisits, nullStrVal(resumeStage), string(dagBytes), nowMS, nowMS,
		); err != nil {
			return fmt.Errorf("insert forked blueprint_run: %w", err)
		}

		if isRewind {
			res, err := tx.ExecContext(
				wctx,
				`UPDATE blueprint_runs
				 SET superseded_by_run_id = ?, updated_at_ms = ?
				 WHERE id = ? AND superseded_by_run_id IS NULL`,
				newRunID, nowMS, req.SourceRunID,
			)
			if err != nil {
				return fmt.Errorf("mark source run superseded: %w", err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return ErrRunAlreadySuperseded
			}
		}
		if !req.ExecuteSync {
			tx.SignalOnCommit("blueprint.run_queued", srcRun.factoryID, newRunID)
		}
		return nil
	})
	if err != nil {
		return ForkRunResult{}, err
	}

	out := ForkRunResult{
		NewRunID:           newRunID,
		SourceRunID:        req.SourceRunID,
		CheckpointID:       req.CheckpointID,
		ResumeStageKey:     resumeStage,
		BranchName:         branchName,
		WorkspaceDir:       workDir,
		BaseCommitSHA:      resolvedCommit,
		Status:             model.BlueprintRunQueued,
		FidelityDowngraded: fidelityDowngraded,
		SupersededSource:   isRewind,
	}
	if req.ExecuteSync {
		finalSt, runErr := s.RunToCompletion(ctx, newRunID)
		out.Status = finalSt
		if runErr != nil {
			return out, runErr
		}
	}
	return out, nil
}

func (s *Service) checkoutForkWorkspace(
	ctx context.Context,
	repoDir, customWTDir, branchName, targetCommit, newRunID string,
) (string, string, error) {
	if repoDir == "" || targetCommit == "" {
		return repoDir, targetCommit, nil
	}
	if s.runners != nil && s.runners.Workspace() != nil {
		prepRes, err := s.runners.Workspace().PrepareWorktree(ctx, wire.HostWorkspacePrepareParams{
			RepoDir:     repoDir,
			Branch:      branchName,
			BaseRef:     targetCommit,
			WorktreeDir: customWTDir,
			Isolation:   "worktree",
		})
		if err == nil && prepRes.WorktreeDir != "" {
			return prepRes.WorktreeDir, firstNonEmpty(prepRes.HeadSHA, targetCommit), nil
		}
		if err != nil && !errors.Is(err, runnerhost.ErrNoHostPeer) {
			return "", "", fmt.Errorf("prepare fork worktree: %w", err)
		}
	}

	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		return repoDir, targetCommit, nil
	}
	wtDir := strings.TrimSpace(customWTDir)
	if wtDir == "" {
		wtDir = filepath.Join(filepath.Dir(repoDir), fmt.Sprintf("fork-%s", shortID(newRunID)))
	}
	if _, err := runEngineGit(ctx, repoDir, "worktree", "add", "-B", branchName, wtDir, targetCommit); err != nil {
		return "", "", fmt.Errorf("checkout fork branch %s at %s: %w", branchName, targetCommit, err)
	}
	head, _ := runEngineGit(ctx, wtDir, "rev-parse", "HEAD")
	return wtDir, firstNonEmpty(strings.TrimSpace(head), targetCommit), nil
}

func (s *Service) restoreCheckpointContext(rawJSON string) map[string]any {
	out := make(map[string]any)
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" || trimmed == "{}" {
		return out
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil || parsed == nil {
		return out
	}
	if sha, ok := parsed["$cas_sha256"].(string); ok && sha != "" && s.cas != nil {
		if rawBlob, err := s.cas.Get(sha); err == nil {
			var expanded map[string]any
			if json.Unmarshal(rawBlob, &expanded) == nil && expanded != nil {
				return expanded
			}
		}
	}
	return parsed
}

func isTerminalBlueprintRun(st model.BlueprintRunStatus) bool {
	switch st {
	case model.BlueprintRunSucceeded, model.BlueprintRunFailed, model.BlueprintRunCancelled:
		return true
	default:
		return false
	}
}

func resolveEffectiveFidelity(bp *blueprint.FrozenBlueprint, st *blueprint.CompiledStage) string {
	if st != nil && strings.TrimSpace(st.Fidelity) != "" {
		return strings.ToLower(strings.TrimSpace(st.Fidelity))
	}
	if bp != nil && strings.TrimSpace(bp.DefaultFidelity) != "" {
		return strings.ToLower(strings.TrimSpace(bp.DefaultFidelity))
	}
	return "compact"
}

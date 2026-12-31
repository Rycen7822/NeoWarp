package engine

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/checkpoint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

// Concurrency and untrusted payload bounds for parallel and forEach stage execution.
const (
	MaxForEachItems        = 200
	DefaultMaxParallel     = 4
	ForEachPreviewMaxChars = 300
)

// Sentinel errors for parallel and forEach isolation and item-count invariants.
var (
	ErrParallelIsolationRequired  = errors.New("engine: parallel branch requires explicit workspaceIsolation")
	ErrParallelWriteRequiresIso   = errors.New("engine: parallel write branch forbids readonly_shared isolation")
	ErrParallelLocalRepoForbidden = errors.New("engine: parallel branch forbids mutable local_repo isolation")
	ErrForEachLimitExceeded       = errors.New("engine: forEach item count exceeds hard limit of 200")
	ErrForEachInvalidItems        = errors.New("engine: forEach items must be a JSON array")
)

// ParallelBranchResult records the persisted outcome of one parallel or forEach child branch.
type ParallelBranchResult struct {
	BranchIndex int                  `json:"branch_index"`
	StageRunID  string               `json:"stage_run_id"`
	StageKey    string               `json:"stage_key"`
	Status      model.StageRunStatus `json:"status"`
	Outcome     string               `json:"outcome"`
	Skipped     bool                 `json:"skipped,omitempty"`
	Output      map[string]any       `json:"output,omitempty"`
	OutputJSON  string               `json:"output_json,omitempty"`
	CommitSHA   string               `json:"commit_sha,omitempty"`
	Error       string               `json:"error,omitempty"`
	CASBlobSHA  string               `json:"cas_blob_sha,omitempty"`
}

// ParallelStageResult aggregates all child branch outcomes under the configured join policy.
type ParallelStageResult struct {
	JoinPolicy     string                 `json:"join_policy"`
	TotalBranches  int                    `json:"total_branches"`
	SucceededCount int                    `json:"succeeded_count"`
	FailedCount    int                    `json:"failed_count"`
	SkippedCount   int                    `json:"skipped_count"`
	Passed         bool                   `json:"passed"`
	Branches       []ParallelBranchResult `json:"branches"`
}

// ValidateParallelBranchIsolation enforces mandatory isolation and forbids readonly_shared on write branches.
func ValidateParallelBranchIsolation(branch *blueprint.CompiledStage) error {
	if branch == nil {
		return fmt.Errorf("%w: nil branch", ErrParallelIsolationRequired)
	}
	iso := strings.ToLower(strings.TrimSpace(branch.WorkspaceIsolation))
	switch iso {
	case "":
		return fmt.Errorf("%w: stage %q", ErrParallelIsolationRequired, branch.Key)
	case "local_repo":
		return fmt.Errorf("%w: stage %q", ErrParallelLocalRepoForbidden, branch.Key)
	case "readonly_shared":
		if isParallelWriteBranch(branch) {
			return fmt.Errorf("%w: stage %q", ErrParallelWriteRequiresIso, branch.Key)
		}
		return nil
	case "worktree", "container", "cloud", "microvm":
		return nil
	default:
		return fmt.Errorf("%w: stage %q has unknown isolation %q", ErrParallelIsolationRequired, branch.Key, iso)
	}
}

func lookupStageExt(stage *blueprint.CompiledStage, keys ...string) (any, bool) {
	if stage == nil || stage.Extensions == nil {
		return nil, false
	}
	for _, k := range keys {
		if v, ok := stage.Extensions[k]; ok && v != nil {
			return v, true
		}
		if !strings.HasPrefix(k, "x-") {
			if v, ok := stage.Extensions["x-"+k]; ok && v != nil {
				return v, true
			}
		}
	}
	return nil, false
}

func isParallelWriteBranch(branch *blueprint.CompiledStage) bool {
	if raw, ok := lookupStageExt(branch, "mutatesWorkspace", "mutates_workspace"); ok {
		if v, isBool := raw.(bool); isBool && v {
			return true
		}
	}
	if raw, ok := lookupStageExt(branch, "readOnly", "read_only"); ok {
		if v, isBool := raw.(bool); isBool && v {
			return false
		}
	}
	switch strings.ToLower(strings.TrimSpace(branch.Kind)) {
	case "prompt", "fan_in":
		return false
	default:
		return true
	}
}

// FenceUntrustedItem wraps a forEach payload in a random 16-hex untrusted fence with >64 KiB CAS offload.
func FenceUntrustedItem(raw []byte, cas *store.CASStore) (string, string, error) {
	var nonceBytes [8]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return "", "", fmt.Errorf("generate untrusted fence nonce: %w", err)
	}
	tag := "untrusted-" + hex.EncodeToString(nonceBytes[:])
	var (
		body   string
		casSHA string
	)
	if cas != nil && store.ShouldExternalize(raw) {
		digest, err := cas.Put(raw)
		if err != nil {
			return "", "", fmt.Errorf("externalize forEach item to cas: %w", err)
		}
		casSHA = digest
		preview := truncateUTF8Chars(string(raw), ForEachPreviewMaxChars)
		body = fmt.Sprintf("[externalized_cas sha256=%s bytes=%d]\n%s", digest, len(raw), preview)
	} else {
		body = string(raw)
	}
	body = strings.ReplaceAll(body, "</"+tag+">", "</"+tag+"-escaped>")
	fenced := fmt.Sprintf("<%s>\n%s\n</%s>", tag, body, tag)
	return fenced, casSHA, nil
}

func truncateUTF8Chars(s string, maxChars int) string {
	if maxChars <= 0 || utf8.RuneCountInString(s) <= maxChars {
		return s
	}
	n := 0
	for i := range s {
		if n == maxChars {
			return s[:i]
		}
		n++
	}
	return s
}

type parallelBranchSpec struct {
	index  int
	stage  blueprint.CompiledStage
	casSHA string
}

func (s *Service) executeParallelStage(
	ctx context.Context,
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
	parentRow *activeStageRow,
	workDir string,
) (stageExecOutcome, error) {
	specs, err := s.resolveParallelSpecs(run, stage)
	if err != nil {
		return stageExecOutcome{
			outcome:      "failed",
			stageStatus:  model.StageRunFailed,
			stopReason:   model.StopReasonCompleted,
			errorMessage: err.Error(),
			exitCode:     1,
		}, nil
	}
	for i := range specs {
		if err := ValidateParallelBranchIsolation(&specs[i].stage); err != nil {
			return stageExecOutcome{
				outcome:      "failed",
				stageStatus:  model.StageRunFailed,
				stopReason:   model.StopReasonCompleted,
				errorMessage: err.Error(),
				exitCode:     1,
			}, nil
		}
	}

	existing, err := s.loadChildBranchRows(ctx, parentRow.id)
	if err != nil {
		return stageExecOutcome{}, err
	}

	maxPar := stage.MaxParallel
	if maxPar <= 0 {
		maxPar = DefaultMaxParallel
	}
	if maxPar > len(specs) && len(specs) > 0 {
		maxPar = len(specs)
	}
	if maxPar < 1 {
		maxPar = 1
	}

	results := make([]ParallelBranchResult, len(specs))
	sem := make(chan struct{}, maxPar)
	var (
		wg        sync.WaitGroup
		detaching bool
		firstErr  error
		resMu     sync.Mutex
	)

	for i := range specs {
		spec := specs[i]
		if prev, ok := existing[spec.index]; ok && prev.status == model.StageRunSucceeded {
			var outMap map[string]any
			if prev.resultJSON != "" {
				_ = json.Unmarshal([]byte(prev.resultJSON), &outMap)
			}
			results[i] = ParallelBranchResult{
				BranchIndex: spec.index,
				StageRunID:  prev.id,
				StageKey:    spec.stage.Key,
				Status:      model.StageRunSucceeded,
				Outcome:     "succeeded",
				Skipped:     true,
				Output:      outMap,
				OutputJSON:  prev.resultJSON,
				CommitSHA:   prev.commitSHA,
				CASBlobSHA:  spec.casSHA,
			}
			continue
		}

		wg.Add(1)
		go func(idx int, sp parallelBranchSpec, prevChild existingChildBranch, hasPrev bool) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				resMu.Lock()
				if errors.Is(context.Cause(ctx), runnerhost.ErrDetaching) {
					detaching = true
				}
				resMu.Unlock()
				return
			}

			brRes, brErr := s.runOneParallelBranch(ctx, run, parentRow, sp, prevChild, hasPrev, workDir)
			resMu.Lock()
			if brErr != nil {
				if errors.Is(brErr, runnerhost.ErrDetaching) || errors.Is(context.Cause(ctx), runnerhost.ErrDetaching) {
					detaching = true
				} else if firstErr == nil {
					firstErr = brErr
				}
			}
			results[idx] = brRes
			resMu.Unlock()
		}(i, spec, existing[spec.index], existing[spec.index].id != "")
	}
	wg.Wait()

	if detaching {
		return stageExecOutcome{}, runnerhost.ErrDetaching
	}
	if firstErr != nil {
		return stageExecOutcome{
			outcome:      "failed",
			stageStatus:  model.StageRunFailed,
			errorMessage: firstErr.Error(),
		}, firstErr
	}

	agg := aggregateParallelResults(stage.JoinPolicy, results)
	outBytes, _ := json.Marshal(agg)
	var outMap map[string]any
	_ = json.Unmarshal(outBytes, &outMap)

	outcome := "succeeded"
	stStatus := model.StageRunSucceeded
	exitCode := 0
	errMsg := ""
	if !agg.Passed {
		outcome = "failed"
		stStatus = model.StageRunFailed
		exitCode = 1
		errMsg = fmt.Sprintf(
			"parallel join %q failed (%d/%d succeeded)",
			agg.JoinPolicy, agg.SucceededCount, agg.TotalBranches,
		)
	}
	return stageExecOutcome{
		outcome:      outcome,
		stageStatus:  stStatus,
		stopReason:   model.StopReasonCompleted,
		outputJSON:   string(outBytes),
		outputMap:    outMap,
		checksPassed: agg.Passed,
		exitCode:     exitCode,
		errorMessage: errMsg,
	}, nil
}

func (s *Service) resolveParallelSpecs(
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
) ([]parallelBranchSpec, error) {
	items, isForEach, err := extractForEachItems(run, stage)
	if err != nil {
		return nil, err
	}
	if isForEach {
		if len(items) > MaxForEachItems {
			return nil, fmt.Errorf("%w: got %d", ErrForEachLimitExceeded, len(items))
		}
		var tmpl blueprint.CompiledStage
		if len(stage.Branches) > 0 {
			tmpl = stage.Branches[0]
		} else {
			tmpl = *stage
			tmpl.Kind = "agent"
			tmpl.Branches = nil
		}
		if tmpl.WorkspaceIsolation == "" {
			tmpl.WorkspaceIsolation = stage.WorkspaceIsolation
		}
		if tmpl.Worker == "" {
			tmpl.Worker = stage.Worker
		}
		if tmpl.Runner == "" {
			tmpl.Runner = stage.Runner
		}
		specs := make([]parallelBranchSpec, 0, len(items))
		for i, item := range items {
			raw, err := marshalForEachItem(item)
			if err != nil {
				return nil, err
			}
			fenced, casSHA, err := FenceUntrustedItem(raw, s.cas)
			if err != nil {
				return nil, err
			}
			br := tmpl
			br.Key = fmt.Sprintf("%s[%d]", stage.Key, i)
			if strings.Contains(br.Prompt, "{{item}}") {
				br.Prompt = strings.ReplaceAll(br.Prompt, "{{item}}", fenced)
			} else if br.Prompt != "" {
				br.Prompt = br.Prompt + "\n\n" + fenced
			} else {
				br.Prompt = fenced
			}
			specs = append(specs, parallelBranchSpec{index: i, stage: br, casSHA: casSHA})
		}
		return specs, nil
	}

	specs := make([]parallelBranchSpec, 0, len(stage.Branches))
	for i, br := range stage.Branches {
		if br.Key == "" {
			br.Key = fmt.Sprintf("%s[%d]", stage.Key, i)
		}
		specs = append(specs, parallelBranchSpec{index: i, stage: br})
	}
	return specs, nil
}

func extractForEachItems(run *loadedBlueprintRun, stage *blueprint.CompiledStage) ([]any, bool, error) {
	raw, ok := lookupStageExt(stage, "forEach", "for_each")
	if !ok {
		return nil, false, nil
	}
	switch v := raw.(type) {
	case []any:
		return v, true, nil
	case string:
		resolved, found := lookupContextPath(run.dag.Context, v)
		if !found {
			return nil, true, fmt.Errorf("%w: context key %q not found", ErrForEachInvalidItems, v)
		}
		arr, ok := resolved.([]any)
		if !ok {
			return nil, true, fmt.Errorf("%w: context key %q is not an array", ErrForEachInvalidItems, v)
		}
		return arr, true, nil
	case map[string]any:
		if arr, ok := v["items"].([]any); ok {
			return arr, true, nil
		}
		if key, ok := v["itemsFrom"].(string); ok && strings.TrimSpace(key) != "" {
			resolved, found := lookupContextPath(run.dag.Context, key)
			if !found {
				return nil, true, fmt.Errorf("%w: context key %q not found", ErrForEachInvalidItems, key)
			}
			arr, ok := resolved.([]any)
			if !ok {
				return nil, true, fmt.Errorf("%w: context key %q is not an array", ErrForEachInvalidItems, key)
			}
			return arr, true, nil
		}
		return nil, true, ErrForEachInvalidItems
	default:
		return nil, true, ErrForEachInvalidItems
	}
}

func lookupContextPath(ctxMap map[string]any, path string) (any, bool) {
	trimmed := strings.TrimSpace(path)
	trimmed = strings.TrimPrefix(trimmed, "context.")
	if trimmed == "" || ctxMap == nil {
		return nil, false
	}
	var cur any = ctxMap
	for _, part := range strings.Split(trimmed, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[part]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func marshalForEachItem(item any) ([]byte, error) {
	if s, ok := item.(string); ok {
		return []byte(s), nil
	}
	b, err := json.Marshal(item)
	if err != nil {
		return nil, fmt.Errorf("marshal forEach item: %w", err)
	}
	return b, nil
}

type existingChildBranch struct {
	id         string
	branchIdx  int
	attemptNum int
	status     model.StageRunStatus
	resultJSON string
	commitSHA  string
	workDir    string
	convID     string
	lastSeq    int64
}

func (s *Service) loadChildBranchRows(
	ctx context.Context,
	parentStageRunID string,
) (map[int]existingChildBranch, error) {
	out := make(map[int]existingChildBranch)
	err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		rows, err := tx.QueryContext(
			rctx,
			`SELECT id, branch_index, attempt_num, status, json(result_jsonb), git_commit_sha,
			        workspace_path, openhands_conversation_id, last_durable_seq
			 FROM stage_runs
			 WHERE parent_stage_run_id = ? AND branch_index IS NOT NULL
			 ORDER BY branch_index ASC, attempt_num DESC, created_at_ms DESC`,
			parentStageRunID,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				rec    existingChildBranch
				stRaw  string
				res    sql.NullString
				sha    sql.NullString
				wPath  sql.NullString
				convID sql.NullString
			)
			if err := rows.Scan(
				&rec.id, &rec.branchIdx, &rec.attemptNum, &stRaw, &res, &sha, &wPath, &convID, &rec.lastSeq,
			); err != nil {
				return err
			}
			rec.status = model.StageRunStatus(stRaw)
			rec.resultJSON = res.String
			rec.commitSHA = sha.String
			rec.workDir = wPath.String
			rec.convID = convID.String
			if cur, exists := out[rec.branchIdx]; !exists || cur.status != model.StageRunSucceeded {
				out[rec.branchIdx] = rec
			}
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) runOneParallelBranch(
	ctx context.Context,
	run *loadedBlueprintRun,
	parentRow *activeStageRow,
	spec parallelBranchSpec,
	prev existingChildBranch,
	hasPrev bool,
	parentWorkDir string,
) (ParallelBranchResult, error) {
	brDir, baseSHA, err := s.prepareBranchWorkspace(ctx, run, &spec.stage, spec.index, parentWorkDir)
	if err != nil {
		return ParallelBranchResult{
			BranchIndex: spec.index,
			StageKey:    spec.stage.Key,
			Status:      model.StageRunFailed,
			Outcome:     "failed",
			Error:       err.Error(),
			CASBlobSHA:  spec.casSHA,
		}, nil
	}

	var childRow activeStageRow
	if hasPrev && prev.status == model.StageRunRunning {
		childRow = activeStageRow{
			id:             prev.id,
			stageKey:       spec.stage.Key,
			ordinal:        parentRow.ordinal,
			visitNum:       parentRow.visitNum,
			attemptNum:     prev.attemptNum,
			status:         model.StageRunRunning,
			controlEpoch:   run.controlEpoch,
			workspacePath:  firstNonEmpty(prev.workDir, brDir),
			gitBaseSHA:     baseSHA,
			conversationID: prev.convID,
			lastDurableSeq: prev.lastSeq,
		}
		_ = s.claimReattachStageRow(ctx, childRow.id)
	} else {
		nextAttempt := 1
		if hasPrev {
			nextAttempt = prev.attemptNum + 1
		}
		childRow, err = s.createChildBranchStageRow(ctx, run, parentRow, &spec.stage, spec.index, nextAttempt, brDir, baseSHA)
		if err != nil {
			return ParallelBranchResult{}, err
		}
	}

	execRes, execErr := s.executeStageWithChecks(ctx, run, &spec.stage, &childRow, childRow.workspacePath)
	if execErr != nil {
		if errors.Is(execErr, runnerhost.ErrDetaching) || errors.Is(context.Cause(ctx), runnerhost.ErrDetaching) {
			s.persistStageSession(context.Background(), childRow.id, execRes.sessionID, execRes.lastSeq)
			return ParallelBranchResult{BranchIndex: spec.index, StageRunID: childRow.id}, runnerhost.ErrDetaching
		}
		execRes.outcome = "failed"
		execRes.stageStatus = model.StageRunFailed
		execRes.stopReason = model.StopReasonCompleted
		execRes.errorMessage = execErr.Error()
		execRes.exitCode = 1
	}

	var commitSHA string
	if execRes.outcome == "succeeded" && run.bp.Checkpoint.GitBranch && childRow.workspacePath != "" &&
		spec.stage.WorkspaceIsolation == "worktree" {
		cpRes, cpErr := checkpoint.RecordStageCheckpoint(ctx, s.st, checkpoint.GitCheckpointRequest{
			BlueprintRunID:  run.id,
			StageRunID:      childRow.id,
			StageKey:        spec.stage.Key,
			AttemptNum:      childRow.attemptNum,
			Outcome:         execRes.outcome,
			WorkspaceDir:    childRow.workspacePath,
			BaseRef:         baseSHA,
			EnsureRunBranch: false,
			ExcludeGlobs:    run.bp.Checkpoint.ExcludeGlobs,
			OutputJSON:      []byte(execRes.outputJSON),
			GitEnabled:      true,
			Bridge:          s.checkpointGitBridge(),
			CAS:             s.cas,
		})
		if cpErr == nil {
			commitSHA = cpRes.CommitSHA
		}
	}

	if err := s.finalizeChildBranchRow(ctx, childRow.id, run.controlEpoch, execRes, commitSHA); err != nil {
		return ParallelBranchResult{}, err
	}

	return ParallelBranchResult{
		BranchIndex: spec.index,
		StageRunID:  childRow.id,
		StageKey:    spec.stage.Key,
		Status:      execRes.stageStatus,
		Outcome:     execRes.outcome,
		Output:      execRes.outputMap,
		OutputJSON:  execRes.outputJSON,
		CommitSHA:   commitSHA,
		Error:       execRes.errorMessage,
		CASBlobSHA:  spec.casSHA,
	}, nil
}

func (s *Service) prepareBranchWorkspace(
	ctx context.Context,
	run *loadedBlueprintRun,
	branch *blueprint.CompiledStage,
	branchIndex int,
	parentWorkDir string,
) (string, string, error) {
	if parentWorkDir == "" || branch.WorkspaceIsolation != "worktree" {
		return parentWorkDir, run.dag.BaseRef, nil
	}
	branchName := fmt.Sprintf("%s-b%d", checkpoint.RunBranchName(run.id), branchIndex)
	if s.runners != nil && s.runners.Workspace() != nil {
		prepRes, err := s.runners.Workspace().PrepareWorktree(ctx, wire.HostWorkspacePrepareParams{
			RepoDir:   parentWorkDir,
			Branch:    branchName,
			BaseRef:   run.dag.BaseRef,
			Isolation: "worktree",
		})
		if err == nil && prepRes.WorktreeDir != "" {
			return prepRes.WorktreeDir, firstNonEmpty(prepRes.HeadSHA, run.dag.BaseRef), nil
		}
		if err != nil && !errors.Is(err, runnerhost.ErrNoHostPeer) {
			return "", "", fmt.Errorf("prepare branch %d worktree: %w", branchIndex, err)
		}
	}
	if _, err := os.Stat(filepath.Join(parentWorkDir, ".git")); err == nil {
		wtDir := filepath.Join(
			filepath.Dir(parentWorkDir),
			fmt.Sprintf(".wt-%s-b%d", shortID(run.id), branchIndex),
		)
		baseRef := firstNonEmpty(run.dag.BaseRef, "HEAD")
		if _, err := runEngineGit(ctx, parentWorkDir, "worktree", "add", "-B", branchName, wtDir, baseRef); err == nil {
			headSHA, _ := runEngineGit(ctx, wtDir, "rev-parse", "HEAD")
			return wtDir, strings.TrimSpace(headSHA), nil
		}
	}
	return parentWorkDir, run.dag.BaseRef, nil
}

func (s *Service) createChildBranchStageRow(
	ctx context.Context,
	run *loadedBlueprintRun,
	parentRow *activeStageRow,
	branch *blueprint.CompiledStage,
	branchIndex, attemptNum int,
	workDir, baseSHA string,
) (activeStageRow, error) {
	nowMS := s.nowMS()
	stageRunID := model.NewUUIDv7()
	var row activeStageRow
	err := s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		agentID, err := ensureWorkerAgentTx(wctx, tx, run.factoryID, branch.Worker, run.bp, nowMS)
		if err != nil {
			return err
		}
		var maxOrdinal int
		if err := tx.QueryRowContext(
			wctx, `SELECT COALESCE(MAX(ordinal), 0) FROM stage_runs WHERE blueprint_run_id = ?`, run.id,
		).Scan(&maxOrdinal); err != nil {
			return err
		}
		ordinal := maxOrdinal + 1
		iso := normalizeWorkspaceIsolation(branch.WorkspaceIsolation)
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (
			     id, factory_id, blueprint_run_id, stage_key, ordinal, visit_num, attempt_num,
			     parent_stage_run_id, branch_index, control_epoch, agent_id, issue_id, project_id,
			     status, workspace_isolation, workspace_path, git_base_sha, controller_boot_id,
			     started_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'running', ?, ?, ?, ?, ?, ?, ?)`,
			stageRunID, run.factoryID, run.id, branch.Key, ordinal, parentRow.visitNum, attemptNum,
			parentRow.id, branchIndex, run.controlEpoch, agentID, nullStrVal(run.issueID), nullStrVal(run.projectID),
			iso, nullStrVal(workDir), nullStrVal(baseSHA), nullStrVal(s.bootID), nowMS, nowMS, nowMS,
		); err != nil {
			return fmt.Errorf("insert parallel child stage_run: %w", err)
		}
		row = activeStageRow{
			id:             stageRunID,
			stageKey:       branch.Key,
			ordinal:        ordinal,
			visitNum:       parentRow.visitNum,
			attemptNum:     attemptNum,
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

func (s *Service) finalizeChildBranchRow(
	ctx context.Context,
	stageRunID string,
	controlEpoch int64,
	execRes stageExecOutcome,
	commitSHA string,
) error {
	nowMS := s.nowMS()
	resJSON := execRes.outputJSON
	if strings.TrimSpace(resJSON) == "" {
		resJSON = "{}"
	}
	return s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs
			 SET status = ?, outcome = ?, stop_reason = ?,
			     openhands_conversation_id = COALESCE(NULLIF(?, ''), openhands_conversation_id),
			     last_durable_seq = MAX(last_durable_seq, ?),
			     git_commit_sha = COALESCE(NULLIF(?, ''), git_commit_sha),
			     result_jsonb = jsonb(?), error_message = ?, exit_code = ?,
			     finished_at_ms = ?, updated_at_ms = ?
			 WHERE id = ? AND control_epoch = ?`,
			string(execRes.stageStatus), execRes.outcome, nullStrVal(string(execRes.stopReason)),
			execRes.sessionID, execRes.lastSeq, commitSHA,
			resJSON, nullStrVal(execRes.errorMessage), execRes.exitCode,
			nowMS, nowMS, stageRunID, controlEpoch,
		)
		return err
	})
}

func aggregateParallelResults(joinPolicy string, results []ParallelBranchResult) ParallelStageResult {
	policy := strings.ToLower(strings.TrimSpace(joinPolicy))
	if policy == "" {
		policy = "wait_all"
	}
	sorted := slices.Clone(results)
	slices.SortFunc(sorted, func(a, b ParallelBranchResult) int {
		return a.BranchIndex - b.BranchIndex
	})
	agg := ParallelStageResult{
		JoinPolicy:    policy,
		TotalBranches: len(sorted),
		Branches:      sorted,
	}
	for _, r := range sorted {
		if r.Status == model.StageRunSucceeded {
			agg.SucceededCount++
		} else {
			agg.FailedCount++
		}
		if r.Skipped {
			agg.SkippedCount++
		}
	}
	switch policy {
	case "first_success", "any":
		agg.Passed = agg.SucceededCount > 0 || agg.TotalBranches == 0
	case "quorum", "majority":
		agg.Passed = agg.TotalBranches == 0 || agg.SucceededCount*2 > agg.TotalBranches
	default:
		agg.Passed = agg.FailedCount == 0
	}
	return agg
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

var reCommitSHA40 = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// PolicyInspector inspects stage execution actions before running under the active safety preset.
type PolicyInspector interface {
	InspectStage(ctx context.Context, factoryID, runID, stageKey string, preset model.SafetyPreset, meta map[string]any) error
}

// ChannelApprovalPrompt describes an interactive approval card pushed to an external channel.
type ChannelApprovalPrompt struct {
	ApprovalID  string
	FactoryID   string
	RunID       string
	StageRunID  string
	GateName    string
	RiskLevel   model.RiskLevel
	Title       string
	Summary     string
	ExpiresAtMS int64
}

// ChannelNotifier delivers interactive approval cards to external channels such as Feishu.
type ChannelNotifier interface {
	PromptApproval(ctx context.Context, req ChannelApprovalPrompt) error
}

// HandoffContextRequest carries prior stage outcomes for zero-LLM handoff context synthesis.
type HandoffContextRequest struct {
	RunID            string
	FromStageKey     string
	ToStageKey       string
	Fidelity         string
	ContextSnapshot  map[string]any
	LastOutputJSON   string
	FailureSummaries []string
}

// HandoffBuilder synthesizes bounded zero-LLM handoff text across stage or fidelity transitions.
type HandoffBuilder interface {
	BuildHandoff(ctx context.Context, req HandoffContextRequest) (string, error)
}

// ServiceConfig wires storage, runners, blueprint compiler, and event hooks into Service.
type ServiceConfig struct {
	Store              *store.Store
	Logs               *store.LogStore
	CAS                *store.CASStore
	Runners            *runnerhost.Manager
	Compiler           *blueprint.Compiler
	GlobalSafetyPreset model.SafetyPreset
	BootID             string
	SemanticRouter     SemanticRouterFunc
	Policy             PolicyInspector
	ChannelNotifier    ChannelNotifier
	Handoff            HandoffBuilder
	ScorerEvaluator    ScorerEvalFunc
	Now                func() int64
	EventSink          func(eventType string, payload any)
}

// StartRunRequest creates a frozen blueprint_run with monotonic safety preset tightening.
type StartRunRequest struct {
	FactoryID             string
	ProjectID             string
	IssueID               string
	RootDir               string
	DefinitionID          string
	Blueprint             *blueprint.FrozenBlueprint
	WorkDir               string
	BaseRef               string
	OriginDedupKey        string
	FactorySafetyOverride model.SafetyPreset
	InitialContext        map[string]any
	ExecuteSync           bool
}

// StartRunResult reports the created or deduplicated blueprint run metadata.
type StartRunResult struct {
	RunID           string                   `json:"run_id"`
	DefinitionID    string                   `json:"definition_id,omitempty"`
	BlueprintName   string                   `json:"blueprint_name"`
	BlueprintSHA256 string                   `json:"blueprint_sha256"`
	SafetyPreset    model.SafetyPreset       `json:"safety_preset"`
	WorkspaceKey    string                   `json:"workspace_key"`
	Status          model.BlueprintRunStatus `json:"status"`
	Deduplicated    bool                     `json:"deduplicated,omitempty"`
}

// BlueprintRunSummary describes one persisted blueprint_runs row for listing APIs.
type BlueprintRunSummary struct {
	RunID           string                   `json:"run_id"`
	FactoryID       string                   `json:"factory_id"`
	ProjectID       string                   `json:"project_id,omitempty"`
	IssueID         string                   `json:"issue_id,omitempty"`
	BlueprintName   string                   `json:"blueprint_name"`
	BlueprintSHA256 string                   `json:"blueprint_sha256"`
	TaskSummary     string                   `json:"task_summary,omitempty"`
	Status          model.BlueprintRunStatus `json:"status"`
	CurrentStageKey string                   `json:"current_stage_key,omitempty"`
	ControlEpoch    int64                    `json:"control_epoch"`
	TotalVisits     int                      `json:"total_visits"`
	CreatedAtMS     int64                    `json:"created_at_ms"`
	UpdatedAtMS     int64                    `json:"updated_at_ms"`
	FinishedAtMS    int64                    `json:"finished_at_ms,omitempty"`
}

// StageReviewFinding captures one review finding projected onto stage details.
type StageReviewFinding struct {
	Reviewer string `json:"reviewer,omitempty"`
	Model    string `json:"model,omitempty"`
	Severity string `json:"severity,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message,omitempty"`
	Passed   bool   `json:"passed,omitempty"`
}

// StageRunSummary describes one orthogonal stage execution row inside a blueprint run.
type StageRunSummary struct {
	StageRunID         string               `json:"stage_run_id"`
	StageKey           string               `json:"stage_key"`
	Ordinal            int                  `json:"ordinal"`
	VisitNum           int                  `json:"visit_num"`
	AttemptNum         int                  `json:"attempt_num"`
	BranchIndex        int                  `json:"branch_index,omitempty"`
	Status             model.StageRunStatus `json:"status"`
	Outcome            string               `json:"outcome,omitempty"`
	StopReason         string               `json:"stop_reason,omitempty"`
	Worker             string               `json:"worker,omitempty"`
	WorkspaceIsolation string               `json:"workspace_isolation,omitempty"`
	WorkspacePath      string               `json:"workspace_path,omitempty"`
	ConversationID     string               `json:"conversation_id,omitempty"`
	LastDurableSeq     int64                `json:"last_durable_seq"`
	GitCommitSHA       string               `json:"git_commit_sha,omitempty"`
	WeightedTokens     int64                `json:"weighted_tokens,omitempty"`
	ElapsedMS          int64                `json:"elapsed_ms,omitempty"`
	L1StderrTail       string               `json:"l1_stderr_tail,omitempty"`
	DiffFilePath       string               `json:"diff_file_path,omitempty"`
	DiffPatch          string               `json:"diff_patch,omitempty"`
	L2PassedCount      int                  `json:"l2_passed_count,omitempty"`
	L2TotalCount       int                  `json:"l2_total_count,omitempty"`
	L2Verdict          string               `json:"l2_verdict,omitempty"`
	L2Findings         []StageReviewFinding `json:"l2_findings,omitempty"`
	ResultJSON         string               `json:"result_json,omitempty"`
	ErrorMessage       string               `json:"error_message,omitempty"`
	CanFork            bool                 `json:"can_fork,omitempty"`
	CanRewind          bool                 `json:"can_rewind,omitempty"`
}

// BlueprintRunDetail returns a blueprint run together with all its stage_runs rows.
type BlueprintRunDetail struct {
	BlueprintRunSummary
	BlueprintSnapshotJSON json.RawMessage   `json:"blueprint_snapshot_json,omitempty"`
	Stages                []StageRunSummary `json:"stages"`
}

// StageLogChunk holds a byte-offset slice read directly from Tier 2 NDJSON stage logs.
type StageLogChunk struct {
	Data       string `json:"data"`
	NextOffset int64  `json:"next_offset"`
	EOF        bool   `json:"eof"`
}

// BenchmarkRunRequest executes a 40-char SHA pinned benchmark suite across its configurations.
type BenchmarkRunRequest struct {
	FactoryID string
	RootDir   string
	Blueprint *blueprint.FrozenBlueprint
	SuiteSlug string
	WorkDir   string
}

// BenchmarkTrialResult records one (configuration, task) benchmark execution outcome.
type BenchmarkTrialResult struct {
	ConfigName string `json:"config_name"`
	TaskSlug   string `json:"task_slug"`
	Passed     bool   `json:"passed"`
	DurationMS int64  `json:"duration_ms"`
	Output     string `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
}

// BenchmarkRunReport aggregates trial results and pass counts for one benchmark run.
type BenchmarkRunReport struct {
	SuiteSlug  string                 `json:"suite_slug"`
	SuiteName  string                 `json:"suite_name"`
	ExecutedAt int64                  `json:"executed_at_ms"`
	Trials     []BenchmarkTrialResult `json:"trials"`
	PassCount  int                    `json:"pass_count"`
	TotalCount int                    `json:"total_count"`
}

// BenchmarkComparison reports deterministic regressions and improvements between two runs.
type BenchmarkComparison struct {
	SuiteSlug      string   `json:"suite_slug"`
	BaselinePass   int      `json:"baseline_pass"`
	CandidatePass  int      `json:"candidate_pass"`
	PassDelta      int      `json:"pass_delta"`
	RegressedTasks []string `json:"regressed_tasks,omitempty"`
	ImprovedTasks  []string `json:"improved_tasks,omitempty"`
}

// Service orchestrates blueprint runs, signal-driven reconciliation, and hot-restart takeover.
type Service struct {
	st                 *store.Store
	logs               *store.LogStore
	cas                *store.CASStore
	runners            *runnerhost.Manager
	compiler           *blueprint.Compiler
	globalSafetyPreset model.SafetyPreset
	bootID             string
	semanticRouter     SemanticRouterFunc
	policy             PolicyInspector
	channelNotifier    ChannelNotifier
	handoff            HandoffBuilder
	scorerEval         ScorerEvalFunc
	nowFn              func() int64
	eventSink          func(eventType string, payload any)
	passthrough        *ActionPassthrough

	mu            sync.Mutex
	watchers      map[string]*blueprint.Watcher
	bpCache       map[string]*blueprint.FrozenBlueprint
	bpCacheOrder  []string
	activeCancels map[string]context.CancelCauseFunc
	inFlightRuns  map[string]struct{}
	wakeCh        chan struct{}
	stopCh        chan struct{}
	doneCh        chan struct{}
	unsubs        []func()
	started       bool
	stopped       bool
	wg            sync.WaitGroup
	scorerWg      sync.WaitGroup
}

// NewService constructs a Factory blueprint execution Service.
func NewService(cfg ServiceConfig) *Service {
	logs := cfg.Logs
	if logs == nil && cfg.Store != nil && cfg.Store.DataDir() != "" {
		logs = store.NewLogStore(cfg.Store.DataDir())
	}
	cas := cfg.CAS
	if cas == nil && cfg.Store != nil && cfg.Store.DataDir() != "" {
		cas = store.NewCASStore(cfg.Store.DataDir())
	}
	preset := cfg.GlobalSafetyPreset
	if !preset.Valid() {
		preset = model.SafetyBalanced
	}
	comp := cfg.Compiler
	if comp == nil {
		comp = blueprint.NewCompiler(blueprint.CompileOptions{
			GlobalSafetyPreset: preset,
			SkillScanner:       &blueprint.BasicSkillScanner{},
		})
	}
	bootID := strings.TrimSpace(cfg.BootID)
	if bootID == "" {
		bootID = model.NewUUIDv7()
	}
	return &Service{
		st:                 cfg.Store,
		logs:               logs,
		cas:                cas,
		runners:            cfg.Runners,
		compiler:           comp,
		globalSafetyPreset: preset,
		bootID:             bootID,
		semanticRouter:     cfg.SemanticRouter,
		policy:             cfg.Policy,
		channelNotifier:    cfg.ChannelNotifier,
		handoff:            cfg.Handoff,
		scorerEval:         cfg.ScorerEvaluator,
		nowFn:              cfg.Now,
		eventSink:          cfg.EventSink,
		passthrough:        NewActionPassthrough(),
		watchers:           make(map[string]*blueprint.Watcher),
		bpCache:            make(map[string]*blueprint.FrozenBlueprint, 16),
		activeCancels:      make(map[string]context.CancelCauseFunc),
		inFlightRuns:       make(map[string]struct{}),
		wakeCh:             make(chan struct{}, 1),
	}
}

// WorkspaceKey produces a Symphony-style collision-safe key (sanitized--sha256[:16]).
func WorkspaceKey(factoryName, runID string) string {
	var clean strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(factoryName)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			clean.WriteRune(r)
		} else if clean.Len() > 0 {
			clean.WriteByte('-')
		}
		if clean.Len() >= 24 {
			break
		}
	}
	prefix := strings.Trim(clean.String(), "-_")
	if prefix == "" {
		prefix = "factory"
	}
	sum := sha256.Sum256([]byte(factoryName + "\x00" + runID))
	return prefix + "--" + hex.EncodeToString(sum[:])[:16]
}

// Start subscribes to post-commit work signals and triggers hot-restart startup reconciliation.
func (s *Service) Start(ctx context.Context) error {
	if s.st == nil {
		return fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.started = true
	s.stopped = false
	s.stopCh = make(chan struct{})
	s.doneCh = make(chan struct{})
	bus := s.st.Signals()
	for _, topic := range []string{"blueprint.run_queued", "blueprint.step_advanced", "run.queued"} {
		s.unsubs = append(s.unsubs, bus.Subscribe(topic, func(store.WorkSignal) {
			s.triggerWake()
		}))
	}
	s.mu.Unlock()

	go s.reconcileLoop(ctx)
	_, err := s.ReconcileOnStartup(ctx)
	return err
}

// Stop gracefully drains the reconcile loop and cancels in-flight step workers.
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.started || s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	for _, unsub := range s.unsubs {
		unsub()
	}
	s.unsubs = nil
	close(s.stopCh)
	for _, cancel := range s.activeCancels {
		cancel(runnerhost.ErrDetaching)
	}
	doneCh := s.doneCh
	s.mu.Unlock()

	select {
	case <-doneCh:
	case <-ctx.Done():
		return ctx.Err()
	}

	waitDone := make(chan struct{})
	go func() {
		s.wg.Wait()
		s.scorerWg.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ReconcileOnStartup schedules immediate hot-restart takeover for all queued/running blueprint runs.
func (s *Service) ReconcileOnStartup(ctx context.Context) (int, error) {
	if s.st == nil {
		return 0, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	runIDs, err := s.listRunnableBlueprintRunIDs(ctx)
	if err != nil {
		return 0, err
	}
	scheduled := 0
	for _, id := range runIDs {
		if s.dispatchRunAsync(ctx, id) {
			scheduled++
		}
	}
	return scheduled, nil
}

// CompileFactory compiles and persists a Factory directory, updating its LKG watcher.
func (s *Service) CompileFactory(
	ctx context.Context,
	factoryID, rootDir string,
) (*blueprint.CompileResult, string, error) {
	if s.st == nil {
		return nil, "", fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	res, defID, err := s.compiler.CompileAndPersist(ctx, s.st, factoryID, rootDir)
	if err != nil {
		return res, "", err
	}
	w := s.getOrCreateWatcher(factoryID, rootDir)
	_, _ = w.Load(ctx)
	return res, defID, nil
}

// ReloadFactory performs a Symphony-style LKG reload without mutating in-flight blueprint snapshots.
func (s *Service) ReloadFactory(
	ctx context.Context,
	factoryID, rootDir string,
) (bool, *blueprint.CompileResult, string, error) {
	w := s.getOrCreateWatcher(factoryID, rootDir)
	changed, res, err := w.Reload(ctx)
	if err != nil || res == nil || res.Blueprint == nil {
		return false, res, "", err
	}
	if !changed {
		return false, res, "", nil
	}
	_, defID, persistErr := s.compiler.CompileAndPersist(ctx, s.st, factoryID, rootDir)
	return true, res, defID, persistErr
}

// StartRun freezes the compiled blueprint snapshot into control.db and dispatches execution.
func (s *Service) StartRun(ctx context.Context, req StartRunRequest) (StartRunResult, error) {
	if s.st == nil {
		return StartRunResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.FactoryID = strings.TrimSpace(req.FactoryID)
	if req.FactoryID == "" {
		return StartRunResult{}, fmt.Errorf("%w: factory_id is required", store.ErrInvalidArgument)
	}

	bp, defID, err := s.resolveRunBlueprint(ctx, req)
	if err != nil {
		return StartRunResult{}, err
	}
	if len(bp.SnapshotJSON) == 0 {
		raw, mErr := json.Marshal(bp)
		if mErr != nil {
			return StartRunResult{}, mErr
		}
		bp.SnapshotJSON = raw
	}
	if bp.SHA256 == "" {
		sum := sha256.Sum256(bp.SnapshotJSON)
		bp.SHA256 = hex.EncodeToString(sum[:])
	}

	effectivePreset := model.TightenSafetyPreset(
		s.globalSafetyPreset, req.FactorySafetyOverride, bp.SafetyPreset,
	)
	runID := model.NewUUIDv7()
	wsKey := WorkspaceKey(bp.FactoryName, runID)
	nowMS := model.NowMS()

	dag := dagRuntimeState{
		NextStageKey: resolveStartStageKey(bp),
		WorkspaceDir: strings.TrimSpace(req.WorkDir),
		WorkspaceKey: wsKey,
		BaseRef:      strings.TrimSpace(req.BaseRef),
		SafetyPreset: effectivePreset,
		Context:      req.InitialContext,
	}
	dagBytes, err := json.Marshal(dag)
	if err != nil {
		return StartRunResult{}, err
	}

	var out StartRunResult
	err = s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if dedupKey := strings.TrimSpace(req.OriginDedupKey); dedupKey != "" {
			var existingID, existingSHA, existingStatus string
			qErr := tx.QueryRowContext(
				wctx,
				`SELECT id, blueprint_sha256, status FROM blueprint_runs
				 WHERE factory_id = ? AND blueprint_name = ? AND origin_dedup_key = ?`,
				req.FactoryID, bp.FactoryName, dedupKey,
			).Scan(&existingID, &existingSHA, &existingStatus)
			if qErr == nil && existingID != "" {
				out = StartRunResult{
					RunID:           existingID,
					DefinitionID:    defID,
					BlueprintName:   bp.FactoryName,
					BlueprintSHA256: existingSHA,
					SafetyPreset:    effectivePreset,
					WorkspaceKey:    WorkspaceKey(bp.FactoryName, existingID),
					Status:          model.BlueprintRunStatus(existingStatus),
					Deduplicated:    true,
				}
				return nil
			}
			if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
				return qErr
			}
		}

		var factoryPresetRaw string
		err := tx.QueryRowContext(
			wctx, `SELECT safety_preset_override FROM factories WHERE id = ?`, req.FactoryID,
		).Scan(&factoryPresetRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if factoryPresetRaw != "" {
			effectivePreset = model.TightenSafetyPreset(effectivePreset, model.SafetyPreset(factoryPresetRaw))
			dag.SafetyPreset = effectivePreset
			dagBytes, _ = json.Marshal(dag)
		}

		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO blueprint_runs (
			     id, factory_id, project_id, issue_id, definition_id,
			     blueprint_name, blueprint_version, blueprint_sha256,
			     blueprint_snapshot_jsonb, origin_dedup_key, status,
			     current_stage_key, dag_state_jsonb, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, jsonb(?), ?, 'queued', ?, jsonb(?), ?, ?)`,
			runID, req.FactoryID, nullStrVal(req.ProjectID), nullStrVal(req.IssueID), nullStrVal(defID),
			bp.FactoryName, bp.SchemaVersion, bp.SHA256,
			string(bp.SnapshotJSON), nullStrVal(req.OriginDedupKey),
			nullStrVal(dag.NextStageKey), string(dagBytes), nowMS, nowMS,
		); err != nil {
			return fmt.Errorf("insert blueprint_run: %w", err)
		}

		out = StartRunResult{
			RunID:           runID,
			DefinitionID:    defID,
			BlueprintName:   bp.FactoryName,
			BlueprintSHA256: bp.SHA256,
			SafetyPreset:    effectivePreset,
			WorkspaceKey:    wsKey,
			Status:          model.BlueprintRunQueued,
		}
		if !req.ExecuteSync {
			tx.SignalOnCommit("blueprint.run_queued", req.FactoryID, runID)
		}
		return nil
	})
	if err != nil {
		return StartRunResult{}, err
	}

	if req.ExecuteSync && !out.Deduplicated {
		finalStatus, runErr := s.RunToCompletion(ctx, out.RunID)
		out.Status = finalStatus
		if runErr != nil {
			return out, runErr
		}
	}
	return out, nil
}

// RunToCompletion repeatedly calls Step until blueprintRunID reaches a terminal or yielded state.
func (s *Service) RunToCompletion(ctx context.Context, blueprintRunID string) (model.BlueprintRunStatus, error) {
	for {
		if s.isStopping() {
			_, st, _ := s.readBlueprintRunControl(ctx, blueprintRunID)
			return st, nil
		}
		outcome, err := s.Step(ctx, blueprintRunID)
		if err != nil {
			return model.BlueprintRunFailed, err
		}
		switch outcome.Status {
		case StepContinuing:
			continue
		case StepCompleted:
			return model.BlueprintRunSucceeded, nil
		case StepFailed:
			return model.BlueprintRunFailed, nil
		case StepCancelled:
			return model.BlueprintRunCancelled, nil
		default:
			_, st, _ := s.readBlueprintRunControl(ctx, blueprintRunID)
			return st, nil
		}
	}
}

// PauseRun atomically increments control_epoch, marks paused/pausing, and cancels in-flight turns.
func (s *Service) PauseRun(ctx context.Context, blueprintRunID, reason string) error {
	return s.transitionRunControl(ctx, blueprintRunID, model.BlueprintRunPaused, reason)
}

// CancelRun atomically increments control_epoch, marks cancelled, and cancels in-flight turns.
func (s *Service) CancelRun(ctx context.Context, blueprintRunID, reason string) error {
	return s.transitionRunControl(ctx, blueprintRunID, model.BlueprintRunCancelled, reason)
}

// ResumeRun transitions a paused blueprint_run back to running with a bumped control_epoch.
func (s *Service) ResumeRun(ctx context.Context, blueprintRunID string) error {
	if s.st == nil {
		return fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	nowMS := model.NowMS()
	return s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var factoryID string
		err := tx.QueryRowContext(
			wctx,
			`UPDATE blueprint_runs
			 SET status = 'running', control_epoch = control_epoch + 1, updated_at_ms = ?
			 WHERE id = ? AND status = 'paused'
			 RETURNING factory_id`,
			nowMS, blueprintRunID,
		).Scan(&factoryID)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		tx.SignalOnCommit("blueprint.run_queued", factoryID, blueprintRunID)
		return nil
	})
}

// GetRun loads a blueprint run and all of its stage runs via the read-only pool.
func (s *Service) GetRun(ctx context.Context, blueprintRunID string) (BlueprintRunDetail, error) {
	if s.st == nil {
		return BlueprintRunDetail{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	var detail BlueprintRunDetail
	err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		var (
			projID     sql.NullString
			issueID    sql.NullString
			statusRaw  string
			curStage   sql.NullString
			finishedMS sql.NullInt64
			snapJSON   sql.NullString
			taskRaw    sql.NullString
		)
		qErr := tx.QueryRowContext(
			rctx,
			`SELECT id, factory_id, project_id, issue_id, blueprint_name, blueprint_sha256,
			        status, current_stage_key, control_epoch, total_visits,
			        created_at_ms, updated_at_ms, finished_at_ms, json(blueprint_snapshot_jsonb),
			        COALESCE(json_extract(dag_state_jsonb, '$.context.task'), '')
			 FROM blueprint_runs WHERE id = ?`,
			blueprintRunID,
		).Scan(
			&detail.RunID, &detail.FactoryID, &projID, &issueID,
			&detail.BlueprintName, &detail.BlueprintSHA256,
			&statusRaw, &curStage, &detail.ControlEpoch, &detail.TotalVisits,
			&detail.CreatedAtMS, &detail.UpdatedAtMS, &finishedMS, &snapJSON, &taskRaw,
		)
		if errors.Is(qErr, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if qErr != nil {
			return qErr
		}
		detail.ProjectID = projID.String
		detail.IssueID = issueID.String
		detail.TaskSummary = trimTaskSummary(taskRaw.String)
		detail.Status = model.BlueprintRunStatus(statusRaw)
		detail.CurrentStageKey = curStage.String
		detail.FinishedAtMS = finishedMS.Int64
		if trimmed := strings.TrimSpace(snapJSON.String); trimmed != "" && trimmed != "{}" {
			detail.BlueprintSnapshotJSON = json.RawMessage(trimmed)
		}

		tokensByStage := map[string]int64{}
		if tokRows, err := tx.QueryContext(
			rctx,
			`SELECT stage_run_id, COALESCE(SUM(weighted_tokens), 0)
			 FROM cost_events
			 WHERE stage_run_id IN (SELECT id FROM stage_runs WHERE blueprint_run_id = ?)
			 GROUP BY stage_run_id`,
			blueprintRunID,
		); err == nil {
			for tokRows.Next() {
				var sID string
				var sumTok int64
				if tokRows.Scan(&sID, &sumTok) == nil {
					tokensByStage[sID] = sumTok
				}
			}
			_ = tokRows.Close()
		}

		type cpMeta struct {
			commitSHA  string
			diffDigest string
		}
		cpByStage := map[string]cpMeta{}
		if cpRows, err := tx.QueryContext(
			rctx,
			`SELECT stage_run_id, COALESCE(git_commit_sha, ''), COALESCE(diff_blob_sha256, '')
			 FROM stage_checkpoints
			 WHERE blueprint_run_id = ?
			 ORDER BY created_at_ms ASC, id ASC`,
			blueprintRunID,
		); err == nil {
			for cpRows.Next() {
				var sID, sha, diffDigest string
				if cpRows.Scan(&sID, &sha, &diffDigest) == nil {
					cpByStage[sID] = cpMeta{commitSHA: strings.TrimSpace(sha), diffDigest: strings.TrimSpace(diffDigest)}
				}
			}
			_ = cpRows.Close()
		}

		rows, err := tx.QueryContext(
			rctx,
			`SELECT sr.id, sr.stage_key, sr.ordinal, sr.visit_num, sr.attempt_num, sr.branch_index, sr.status,
			        sr.outcome, sr.stop_reason, COALESCE(a.name, sr.agent_id), sr.workspace_isolation, sr.workspace_path,
			        sr.openhands_conversation_id, sr.last_durable_seq,
			        sr.git_commit_sha, json(sr.result_jsonb), sr.error_message,
			        sr.started_at_ms, sr.finished_at_ms
			 FROM stage_runs sr
			 LEFT JOIN agents a ON a.id = sr.agent_id
			 WHERE sr.blueprint_run_id = ?
			 ORDER BY sr.ordinal ASC, sr.id ASC`,
			blueprintRunID,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		nowMS := s.nowMS()
		for rows.Next() {
			var (
				sr         StageRunSummary
				branch     sql.NullInt64
				stRaw      string
				outcome    sql.NullString
				stopR      sql.NullString
				worker     sql.NullString
				isolation  sql.NullString
				wsPath     sql.NullString
				convID     sql.NullString
				commit     sql.NullString
				resJSON    sql.NullString
				errMsg     sql.NullString
				startedMS  sql.NullInt64
				finishedMS sql.NullInt64
			)
			if err := rows.Scan(
				&sr.StageRunID, &sr.StageKey, &sr.Ordinal, &sr.VisitNum, &sr.AttemptNum, &branch,
				&stRaw, &outcome, &stopR, &worker, &isolation, &wsPath, &convID, &sr.LastDurableSeq,
				&commit, &resJSON, &errMsg, &startedMS, &finishedMS,
			); err != nil {
				return err
			}
			sr.BranchIndex = int(branch.Int64)
			sr.Status = model.StageRunStatus(stRaw)
			sr.Outcome = outcome.String
			sr.StopReason = stopR.String
			sr.Worker = strings.TrimSpace(worker.String)
			sr.WorkspaceIsolation = strings.TrimSpace(isolation.String)
			sr.WorkspacePath = strings.TrimSpace(wsPath.String)
			sr.ConversationID = convID.String
			sr.GitCommitSHA = strings.TrimSpace(commit.String)
			sr.ResultJSON = resJSON.String
			sr.ErrorMessage = errMsg.String
			sr.WeightedTokens = tokensByStage[sr.StageRunID]
			if startedMS.Valid && startedMS.Int64 > 0 {
				endMS := finishedMS.Int64
				if !finishedMS.Valid || endMS <= 0 {
					endMS = nowMS
				}
				if endMS > startedMS.Int64 {
					sr.ElapsedMS = endMS - startedMS.Int64
				}
			}
			if cp, ok := cpByStage[sr.StageRunID]; ok {
				if sr.GitCommitSHA == "" && cp.commitSHA != "" {
					sr.GitCommitSHA = cp.commitSHA
				}
				if sr.GitCommitSHA != "" {
					sr.CanFork = true
					sr.CanRewind = true
				}
				if cp.diffDigest != "" && s.cas != nil {
					if rawDiff, err := s.cas.Get(cp.diffDigest); err == nil && len(rawDiff) > 0 {
						const maxInlineDiff = 64 * 1024
						if len(rawDiff) > maxInlineDiff {
							rawDiff = rawDiff[:maxInlineDiff]
						}
						sr.DiffPatch = string(rawDiff)
						sr.DiffFilePath = firstDiffFilePath(sr.DiffPatch)
					}
				}
			}
			enrichStageSummaryFromResultJSON(&sr)
			detail.Stages = append(detail.Stages, sr)
		}
		return rows.Err()
	})
	return detail, err
}

func trimTaskSummary(raw string) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	runes := []rune(clean)
	if len(runes) > 120 {
		return string(runes[:117]) + "..."
	}
	return clean
}

func firstDiffFilePath(patch string) string {
	for _, line := range strings.Split(patch, "\n") {
		if strings.HasPrefix(line, "+++ b/") {
			return strings.TrimSpace(strings.TrimPrefix(line, "+++ b/"))
		}
		if strings.HasPrefix(line, "+++ ") && !strings.HasPrefix(line, "+++ /dev/null") {
			return strings.TrimSpace(strings.TrimPrefix(line, "+++ "))
		}
	}
	return ""
}

func enrichStageSummaryFromResultJSON(sr *StageRunSummary) {
	if sr == nil || strings.TrimSpace(sr.ResultJSON) == "" {
		return
	}
	var payload struct {
		StderrTail    string               `json:"stderr_tail"`
		L1StderrTail  string               `json:"l1_stderr_tail"`
		DiffFilePath  string               `json:"diff_file_path"`
		DiffPatch     string               `json:"diff_patch"`
		L2PassedCount int                  `json:"l2_passed_count"`
		L2TotalCount  int                  `json:"l2_total_count"`
		L2Verdict     string               `json:"l2_verdict"`
		L2Findings    []StageReviewFinding `json:"l2_findings"`
	}
	if json.Unmarshal([]byte(sr.ResultJSON), &payload) != nil {
		return
	}
	if sr.L1StderrTail == "" {
		sr.L1StderrTail = strings.TrimSpace(payload.L1StderrTail)
		if sr.L1StderrTail == "" {
			sr.L1StderrTail = strings.TrimSpace(payload.StderrTail)
		}
	}
	if sr.DiffPatch == "" && strings.TrimSpace(payload.DiffPatch) != "" {
		sr.DiffPatch = payload.DiffPatch
	}
	if sr.DiffFilePath == "" {
		sr.DiffFilePath = strings.TrimSpace(payload.DiffFilePath)
		if sr.DiffFilePath == "" && sr.DiffPatch != "" {
			sr.DiffFilePath = firstDiffFilePath(sr.DiffPatch)
		}
	}
	if sr.L2TotalCount == 0 && payload.L2TotalCount > 0 {
		sr.L2TotalCount = payload.L2TotalCount
		sr.L2PassedCount = payload.L2PassedCount
		sr.L2Verdict = payload.L2Verdict
	}
	if len(sr.L2Findings) == 0 && len(payload.L2Findings) > 0 {
		sr.L2Findings = payload.L2Findings
	}
}

// ListRuns lists blueprint runs for a factory with optional status filter via the read-only pool.
func (s *Service) ListRuns(
	ctx context.Context,
	factoryID string,
	status model.BlueprintRunStatus,
	limit int,
) ([]BlueprintRunSummary, error) {
	if s.st == nil {
		return nil, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []BlueprintRunSummary
	err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		query := `SELECT id, factory_id, project_id, issue_id, blueprint_name, blueprint_sha256,
		                 status, current_stage_key, control_epoch, total_visits,
		                 created_at_ms, updated_at_ms, finished_at_ms,
		                 COALESCE(json_extract(dag_state_jsonb, '$.context.task'), '')
		          FROM blueprint_runs WHERE 1=1`
		var args []any
		if fid := strings.TrimSpace(factoryID); fid != "" {
			query += ` AND factory_id = ?`
			args = append(args, fid)
		}
		if status != "" {
			query += ` AND status = ?`
			args = append(args, string(status))
		}
		query += ` ORDER BY created_at_ms DESC, id DESC LIMIT ?`
		args = append(args, limit)

		rows, err := tx.QueryContext(rctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				item       BlueprintRunSummary
				projID     sql.NullString
				issueID    sql.NullString
				statusRaw  string
				curStage   sql.NullString
				finishedMS sql.NullInt64
				taskRaw    sql.NullString
			)
			if err := rows.Scan(
				&item.RunID, &item.FactoryID, &projID, &issueID,
				&item.BlueprintName, &item.BlueprintSHA256,
				&statusRaw, &curStage, &item.ControlEpoch, &item.TotalVisits,
				&item.CreatedAtMS, &item.UpdatedAtMS, &finishedMS, &taskRaw,
			); err != nil {
				return err
			}
			item.ProjectID = projID.String
			item.IssueID = issueID.String
			item.TaskSummary = trimTaskSummary(taskRaw.String)
			item.Status = model.BlueprintRunStatus(statusRaw)
			item.CurrentStageKey = curStage.String
			item.FinishedAtMS = finishedMS.Int64
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

// TailStageLogs reads stage logs directly from Tier 2 NDJSON storage without touching SQLite.
func (s *Service) TailStageLogs(
	factoryID, stageRunID string,
	offset int64,
	maxBytes int,
) (StageLogChunk, error) {
	if s.logs == nil {
		return StageLogChunk{}, fmt.Errorf("%w: log store not configured", store.ErrInvalidArgument)
	}
	data, nextOff, eof, err := s.logs.Tail(factoryID, stageRunID, offset, maxBytes)
	if err != nil {
		return StageLogChunk{}, err
	}
	return StageLogChunk{
		Data:       string(data),
		NextOffset: nextOff,
		EOF:        eof,
	}, nil
}

// TailStageLogsLast reads the final maxBytes of Tier 2 NDJSON stage logs with UTF-8 alignment.
func (s *Service) TailStageLogsLast(
	factoryID, stageRunID string,
	maxBytes int,
) (StageLogChunk, error) {
	if s.logs == nil {
		return StageLogChunk{}, fmt.Errorf("%w: log store not configured", store.ErrInvalidArgument)
	}
	data, nextOff, eof, err := s.logs.TailLast(factoryID, stageRunID, maxBytes)
	if err != nil {
		return StageLogChunk{}, err
	}
	return StageLogChunk{
		Data:       string(data),
		NextOffset: nextOff,
		EOF:        eof,
	}, nil
}

// RunBenchmark validates 40-char SHA pins and executes all benchmark suite configuration trials.
func (s *Service) RunBenchmark(ctx context.Context, req BenchmarkRunRequest) (BenchmarkRunReport, error) {
	bp := req.Blueprint
	if bp == nil && strings.TrimSpace(req.RootDir) != "" {
		res, err := s.compiler.CompileDir(ctx, req.RootDir)
		if err != nil {
			return BenchmarkRunReport{}, err
		}
		bp = res.Blueprint
	}
	if bp == nil {
		return BenchmarkRunReport{}, fmt.Errorf("%w: blueprint or root_dir is required", store.ErrInvalidArgument)
	}
	suite, ok := bp.Benchmark(req.SuiteSlug)
	if !ok {
		return BenchmarkRunReport{}, fmt.Errorf("%w: benchmark suite %q not found", store.ErrNotFound, req.SuiteSlug)
	}
	for _, task := range suite.Tasks {
		for _, ref := range task.StartingRepoRefs {
			if !reCommitSHA40.MatchString(strings.TrimSpace(ref.Ref)) {
				return BenchmarkRunReport{}, fmt.Errorf(
					"%w: benchmark task %q repo ref %q must be a 40-char commit SHA",
					store.ErrInvalidArgument, task.Slug, ref.Ref,
				)
			}
		}
	}

	configs := suite.Configurations
	if len(configs) == 0 {
		configs = []blueprint.BenchmarkConfig{{Name: "default"}}
	}
	report := BenchmarkRunReport{
		SuiteSlug:  suite.Slug,
		SuiteName:  suite.Name,
		ExecutedAt: model.NowMS(),
		Trials:     make([]BenchmarkTrialResult, 0, len(configs)*len(suite.Tasks)),
	}

	for _, cfg := range configs {
		for _, task := range suite.Tasks {
			start := time.Now()
			trial := BenchmarkTrialResult{
				ConfigName: cfg.Name,
				TaskSlug:   task.Slug,
			}
			if s.runners != nil {
				modelName, harness, runnerID := resolveBenchmarkModel(bp, suite, cfg)
				execRes, err := s.runners.ExecStage(ctx, runnerhost.StageExecRequest{
					FactoryID:    req.FactoryID,
					RunID:        "bench-" + suite.Slug + "-" + cfg.Name + "-" + task.Slug,
					StageRunID:   model.NewUUIDv7(),
					WorkspaceDir: req.WorkDir,
					Harness:      harness,
					Model:        modelName,
					RunnerID:     runnerID,
					Prompt:       task.Prompt,
				})
				trial.DurationMS = time.Since(start).Milliseconds()
				trial.Output = execRes.Output
				if err != nil {
					trial.Error = err.Error()
				} else if execRes.ExitCode == 0 {
					trial.Passed = true
				}
			} else {
				trial.DurationMS = time.Since(start).Milliseconds()
				trial.Error = "runner manager not configured"
			}
			report.TotalCount++
			if trial.Passed {
				report.PassCount++
			}
			report.Trials = append(report.Trials, trial)
		}
	}
	return report, nil
}

// CompareBenchmarks computes pass-count deltas, regressions, and improvements across two reports.
func CompareBenchmarks(baseline, candidate BenchmarkRunReport) BenchmarkComparison {
	basePass := make(map[string]bool, len(baseline.Trials))
	for _, t := range baseline.Trials {
		basePass[t.ConfigName+":"+t.TaskSlug] = t.Passed
	}
	cmp := BenchmarkComparison{
		SuiteSlug:     candidate.SuiteSlug,
		BaselinePass:  baseline.PassCount,
		CandidatePass: candidate.PassCount,
		PassDelta:     candidate.PassCount - baseline.PassCount,
	}
	for _, t := range candidate.Trials {
		key := t.ConfigName + ":" + t.TaskSlug
		prev, existed := basePass[key]
		if !existed {
			continue
		}
		if prev && !t.Passed {
			cmp.RegressedTasks = append(cmp.RegressedTasks, key)
		} else if !prev && t.Passed {
			cmp.ImprovedTasks = append(cmp.ImprovedTasks, key)
		}
	}
	return cmp
}

func (s *Service) transitionRunControl(
	ctx context.Context,
	blueprintRunID string,
	targetStatus model.BlueprintRunStatus,
	reason string,
) error {
	if s.st == nil {
		return fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	nowMS := model.NowMS()
	var (
		finishedMS any
		sessions   []string
	)
	if targetStatus == model.BlueprintRunCancelled {
		finishedMS = nowMS
	}

	err := s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		res, err := tx.ExecContext(
			wctx,
			`UPDATE blueprint_runs
			 SET status = ?, control_epoch = control_epoch + 1,
			     finished_at_ms = COALESCE(?, finished_at_ms), updated_at_ms = ?
			 WHERE id = ? AND status IN ('queued', 'running', 'paused', 'waiting_human', 'waiting_gate')`,
			string(targetStatus), finishedMS, nowMS, blueprintRunID,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}

		rows, err := tx.QueryContext(
			wctx,
			`SELECT openhands_conversation_id FROM stage_runs
			 WHERE blueprint_run_id = ? AND status = 'running' AND openhands_conversation_id IS NOT NULL`,
			blueprintRunID,
		)
		if err != nil {
			return err
		}
		for rows.Next() {
			var sid string
			if err := rows.Scan(&sid); err == nil && sid != "" {
				sessions = append(sessions, sid)
			}
		}
		rows.Close()

		_, err = tx.ExecContext(
			wctx,
			`UPDATE stage_runs
			 SET status = 'pausing', control_epoch = control_epoch + 1, updated_at_ms = ?
			 WHERE blueprint_run_id = ? AND status = 'running'`,
			nowMS, blueprintRunID,
		)
		if err != nil {
			return err
		}
		if targetStatus == model.BlueprintRunCancelled {
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE stage_runs
				 SET status = 'cancelled', outcome = 'cancelled', stop_reason = 'user_cancelled',
				     control_epoch = control_epoch + 1, finished_at_ms = COALESCE(finished_at_ms, ?), updated_at_ms = ?
				 WHERE blueprint_run_id = ? AND status IN ('queued', 'waiting_human', 'waiting_gate')`,
				nowMS, nowMS, blueprintRunID,
			); err != nil {
				return err
			}
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE approvals
				 SET status = 'expired', decision_note = 'run_cancelled', decided_at_ms = ?, updated_at_ms = ?
				 WHERE blueprint_run_id = ? AND status = 'pending'`,
				nowMS, nowMS, blueprintRunID,
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	s.cancelActiveRun(blueprintRunID)
	if s.runners != nil {
		for _, sid := range sessions {
			cancelCtx, cancelFn := context.WithTimeout(context.Background(), 2*time.Second)
			_ = s.runners.CancelStage(cancelCtx, "", runnerhost.TierWorktree, sid, reason)
			cancelFn()
		}
	}
	return nil
}

func (s *Service) resolveRunBlueprint(
	ctx context.Context,
	req StartRunRequest,
) (*blueprint.FrozenBlueprint, string, error) {
	if req.Blueprint != nil {
		return req.Blueprint, req.DefinitionID, nil
	}
	if strings.TrimSpace(req.DefinitionID) != "" {
		bp, err := blueprint.LoadDefinition(ctx, s.st, req.DefinitionID)
		return bp, req.DefinitionID, err
	}
	if strings.TrimSpace(req.RootDir) != "" {
		res, defID, err := s.CompileFactory(ctx, req.FactoryID, req.RootDir)
		if err != nil {
			return nil, "", err
		}
		return res.Blueprint, defID, nil
	}
	return nil, "", fmt.Errorf("%w: blueprint, definition_id, or root_dir is required", store.ErrInvalidArgument)
}

func (s *Service) getOrCreateWatcher(factoryID, rootDir string) *blueprint.Watcher {
	key := factoryID + "::" + rootDir
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, ok := s.watchers[key]; ok {
		return w
	}
	w := blueprint.NewWatcher(rootDir, s.compiler)
	s.watchers[key] = w
	return w
}

func (s *Service) reconcileLoop(ctx context.Context) {
	defer close(s.doneCh)
	for {
		select {
		case <-s.stopCh:
			return
		case <-ctx.Done():
			return
		case <-s.wakeCh:
			runIDs, err := s.listRunnableBlueprintRunIDs(ctx)
			if err != nil {
				continue
			}
			for _, id := range runIDs {
				s.dispatchRunAsync(ctx, id)
			}
		}
	}
}

func (s *Service) listRunnableBlueprintRunIDs(ctx context.Context) ([]string, error) {
	var ids []string
	err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		rows, err := tx.QueryContext(
			rctx,
			`SELECT id FROM blueprint_runs
			 WHERE status IN ('queued', 'running')
			 ORDER BY created_at_ms ASC, id ASC`,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

func (s *Service) dispatchRunAsync(ctx context.Context, runID string) bool {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return false
	}
	if _, busy := s.inFlightRuns[runID]; busy {
		s.mu.Unlock()
		return false
	}
	s.inFlightRuns[runID] = struct{}{}
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.inFlightRuns, runID)
			s.mu.Unlock()
			s.wg.Done()
		}()
		_, _ = s.RunToCompletion(ctx, runID)
	}()
	return true
}

func (s *Service) triggerWake() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *Service) trackActiveStage(runID, stageRunID string, cancel context.CancelCauseFunc) {
	s.mu.Lock()
	s.activeCancels[runID+"::"+stageRunID] = cancel
	s.mu.Unlock()
}

func (s *Service) untrackActiveStage(runID, stageRunID string) {
	s.mu.Lock()
	delete(s.activeCancels, runID+"::"+stageRunID)
	s.mu.Unlock()
}

func (s *Service) cancelActiveRun(runID string) {
	prefix := runID + "::"
	s.mu.Lock()
	var cancels []context.CancelCauseFunc
	for k, fn := range s.activeCancels {
		if strings.HasPrefix(k, prefix) {
			cancels = append(cancels, fn)
		}
	}
	s.mu.Unlock()
	for _, fn := range cancels {
		fn(context.Canceled)
	}
}

func (s *Service) emitEvent(eventType string, payload any) {
	if s.eventSink != nil {
		s.eventSink(eventType, payload)
	}
}

func (s *Service) nowMS() int64 {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return model.NowMS()
}

func (s *Service) isStopping() bool {
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	return stopped
}

func resolveBenchmarkModel(
	bp *blueprint.FrozenBlueprint,
	suite *blueprint.BenchmarkSuite,
	cfg blueprint.BenchmarkConfig,
) (string, string, string) {
	targetWorker := suite.Worker
	if targetWorker == "" {
		targetWorker = bp.ForemanWorker
	}
	var runnerID string
	if w, ok := bp.Worker(targetWorker); ok && w != nil {
		runnerID = w.Runner
	}
	for _, ov := range cfg.Workers {
		if ov.Worker == targetWorker || targetWorker == "" {
			if ov.Harness != nil {
				return ov.Harness.Model, ov.Harness.Type, runnerID
			}
			if ov.Model != "" {
				return ov.Model, "", runnerID
			}
		}
	}
	if w, ok := bp.Worker(targetWorker); ok && w != nil {
		if w.Harness != nil {
			return w.Harness.Model, w.Harness.Type, runnerID
		}
		return w.Model, "", runnerID
	}
	return "", "", runnerID
}

func nullStrVal(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

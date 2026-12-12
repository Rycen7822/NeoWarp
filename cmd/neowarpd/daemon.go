package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/Rycen7822/NeoWarp/internal/scheduler"
	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const version = "1.0.0-dev"

// Config holds parsed CLI configuration for neowarpd.
type Config struct {
	ShowVersion bool
	Stdio       bool
	Pipe        string
	Socket      string
	DataDir     string
	IdleTimeout time.Duration
	Check       bool
}

// CheckReport is emitted as JSON by `neowarpd --check`.
type CheckReport struct {
	OK            bool   `json:"ok"`
	Version       string `json:"version"`
	GOOS          string `json:"goos"`
	DataDir       string `json:"data_dir"`
	EndpointKind  string `json:"endpoint_kind"`
	EndpointAddr  string `json:"endpoint_addr"`
	SecurityACL   string `json:"security_acl"`
	SchemaVersion int    `json:"schema_version"`
}

// Daemon wires the headless scheduler engine to the local JSON-RPC 2.0 server.
type Daemon struct {
	cfg      Config
	logger   *slog.Logger
	store    scheduler.SchedulerStore
	engine   *scheduler.Engine
	server   *ipc.Server
	cancelFn context.CancelFunc
	journal  *journal.FileJournal
}

func resolveDataDir(explicit string) (string, error) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return filepath.Abs(trimmed)
	}
	if envDir := strings.TrimSpace(os.Getenv("NEOWARP_ADE_DATA_DIR")); envDir != "" {
		return filepath.Abs(envDir)
	}
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return filepath.Abs(filepath.Join(base, "neowarp", "daemon"))
}

func resolveEndpoint(cfg Config, dataDir string) (ipc.Endpoint, error) {
	if cfg.Stdio {
		return ipc.Endpoint{Kind: ipc.TransportStdio, Address: "stdio"}, nil
	}
	if cfg.Pipe != "" {
		return ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: cfg.Pipe}, nil
	}
	if cfg.Socket != "" {
		return ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: cfg.Socket}, nil
	}
	return ipc.DefaultEndpoint(dataDir)
}

func runCheck(cfg Config, stdout io.Writer) error {
	dataDir, err := resolveDataDir(cfg.DataDir)
	if err != nil {
		return err
	}
	if info, statErr := os.Stat(dataDir); statErr == nil && !info.IsDir() {
		return fmt.Errorf("data-dir %s exists and is not a directory", dataDir)
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("stat data-dir %s: %w", dataDir, statErr)
	}
	ep, err := resolveEndpoint(cfg, dataDir)
	if err != nil {
		return err
	}
	acl, err := ipc.CheckSecurityDescriptor()
	if err != nil {
		return err
	}

	// Smoke-check scheduler initialization against in-memory store.
	eng := scheduler.NewEngine(scheduler.NewMemoryStore(), scheduler.EngineConfig{
		IdleTimeout: cfg.IdleTimeout,
	})
	if _, err := eng.Status(context.Background()); err != nil {
		return err
	}

	rep := CheckReport{
		OK:            true,
		Version:       version,
		GOOS:          runtime.GOOS,
		DataDir:       dataDir,
		EndpointKind:  string(ep.Kind),
		EndpointAddr:  ep.Address,
		SecurityACL:   acl,
		SchemaVersion: migrations.LatestVersion,
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

func newDaemon(cfg Config, logger *slog.Logger, cancel context.CancelFunc) (*Daemon, error) {
	dataDir, err := resolveDataDir(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data-dir %s: %w", dataDir, err)
	}
	cfg.DataDir = dataDir

	var fj *journal.FileJournal
	jPath := filepath.Join(dataDir, "journal", "runner.jsonl")
	if _, statErr := os.Stat(jPath); statErr == nil {
		if opened, jerr := journal.Open(jPath); jerr == nil {
			fj = opened
		}
	}

	store := scheduler.NewMemoryStore()
	d := &Daemon{
		cfg:      cfg,
		logger:   logger,
		store:    store,
		cancelFn: cancel,
		journal:  fj,
	}

	var jLookup scheduler.JournalLookup
	if fj != nil {
		jLookup = fj
	}
	d.engine = scheduler.NewEngine(store, scheduler.EngineConfig{
		OwnerID:     fmt.Sprintf("neowarpd-%d", os.Getpid()),
		IdleTimeout: cfg.IdleTimeout,
		Journal:     jLookup,
		OnIdleExit: func() {
			logger.Info("idle timeout reached with zero active tasks and zero clients; exiting")
			if d.cancelFn != nil {
				d.cancelFn()
			}
		},
	})

	d.server = ipc.NewServer(ipc.ServerConfig{
		ServerName:         "neowarpd",
		MaxMessageBytes:    rpcv1.MaxControlMessageBytes,
		MaxConcurrentCalls: rpcv1.DefaultConcurrentRequests,
		DefaultCallTimeout: 30 * time.Second,
		Logger:             logger,
		OnClientChange: func(n int) {
			d.engine.SetAttachedClients(n)
		},
	})
	d.registerMethods()
	return d, nil
}

func (d *Daemon) Close() {
	if d.journal != nil {
		_ = d.journal.Close()
	}
}

func (d *Daemon) registerMethods() {
	d.server.Register(rpcv1.MethodDaemonStatus, d.handleDaemonStatus)
	d.server.Register(rpcv1.MethodDaemonDrain, d.handleDaemonDrain)
	d.server.Register(rpcv1.MethodDaemonShutdown, d.handleDaemonShutdown)
	d.server.Register(rpcv1.MethodGoalCreate, d.handleGoalCreate)
	d.server.Register(rpcv1.MethodGoalGet, d.handleGoalGet)
	d.server.Register(rpcv1.MethodGoalList, d.handleGoalList)
	d.server.Register(rpcv1.MethodGoalCancel, d.handleGoalCancel)
	d.server.Register(rpcv1.MethodTaskCreate, d.handleTaskCreate)
	d.server.Register(rpcv1.MethodTaskGet, d.handleTaskGet)
	d.server.Register(rpcv1.MethodTaskList, d.handleTaskList)
	d.server.Register(rpcv1.MethodTaskCancel, d.handleTaskCancel)
	d.server.Register(rpcv1.MethodTaskTransition, d.handleTaskTransition)
}

func (d *Daemon) handleDaemonStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st, err := d.engine.Status(ctx)
	if err != nil {
		return nil, err
	}
	return rpcv1.DaemonStatusResult{
		PID:           os.Getpid(),
		SchemaVersion: migrations.LatestVersion,
		Draining:      st.Draining,
		ActiveTasks:   st.ActiveTasks,
		ActiveLeases:  st.ActiveLeases,
		DataDir:       d.cfg.DataDir,
	}, nil
}

func (d *Daemon) handleDaemonDrain(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		TimeoutMs int64 `json:"timeout_ms,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
	}
	timeout := 5 * time.Second
	if params.TimeoutMs > 0 {
		timeout = time.Duration(params.TimeoutMs) * time.Millisecond
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rep, err := d.engine.UpgradeDrain(dctx)
	if err != nil {
		return nil, err
	}
	if d.cancelFn != nil {
		time.AfterFunc(25*time.Millisecond, d.cancelFn)
	}
	return rep, nil
}

func (d *Daemon) handleDaemonShutdown(_ context.Context, _ json.RawMessage) (any, error) {
	if d.cancelFn != nil {
		time.AfterFunc(25*time.Millisecond, d.cancelFn)
	}
	return map[string]any{"ok": true}, nil
}

func (d *Daemon) handleGoalCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var g domain.Goal
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, invalidParamsErr(err)
	}
	created, err := d.engine.CreateGoal(ctx, g)
	if err != nil {
		return nil, mapSchedulerError(err)
	}
	return created, nil
}

func (d *Daemon) handleGoalGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		GoalID string `json:"goal_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || params.GoalID == "" {
		return nil, invalidParamsErr(errors.New("goal_id is required"))
	}
	g, err := d.engine.GetGoal(ctx, params.GoalID)
	if err != nil {
		return nil, mapSchedulerError(err)
	}
	return g, nil
}

func (d *Daemon) handleGoalList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		WorkspaceID string `json:"workspace_id,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
	}
	goals, err := d.engine.ListGoals(ctx, params.WorkspaceID)
	if err != nil {
		return nil, mapSchedulerError(err)
	}
	return map[string]any{"goals": goals}, nil
}

func (d *Daemon) handleGoalCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		GoalID string `json:"goal_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || params.GoalID == "" {
		return nil, invalidParamsErr(errors.New("goal_id is required"))
	}
	if err := d.engine.CancelGoal(ctx, params.GoalID); err != nil {
		return nil, mapSchedulerError(err)
	}
	return map[string]any{"ok": true, "goal_id": params.GoalID}, nil
}

func (d *Daemon) handleTaskCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var t domain.Task
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, invalidParamsErr(err)
	}
	created, err := d.engine.CreateTask(ctx, t, nil)
	if err != nil {
		return nil, mapSchedulerError(err)
	}
	return created, nil
}

func (d *Daemon) handleTaskGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || params.TaskID == "" {
		return nil, invalidParamsErr(errors.New("task_id is required"))
	}
	t, err := d.engine.GetTask(ctx, params.TaskID)
	if err != nil {
		return nil, mapSchedulerError(err)
	}
	return t, nil
}

func (d *Daemon) handleTaskList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		GoalID string             `json:"goal_id,omitempty"`
		States []domain.TaskState `json:"states,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
	}
	tasks, err := d.engine.ListTasks(ctx, scheduler.TaskFilter{
		GoalID: params.GoalID,
		States: params.States,
	})
	if err != nil {
		return nil, mapSchedulerError(err)
	}
	return map[string]any{"tasks": tasks}, nil
}

func (d *Daemon) handleTaskCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || params.TaskID == "" {
		return nil, invalidParamsErr(errors.New("task_id is required"))
	}
	t, err := d.engine.CancelTask(ctx, params.TaskID)
	if err != nil {
		return nil, mapSchedulerError(err)
	}
	return t, nil
}

func (d *Daemon) handleTaskTransition(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		TaskID       string           `json:"task_id"`
		ToState      domain.TaskState `json:"to_state"`
		FenceToken   uint64           `json:"fence_token"`
		ResultRef    string           `json:"result_ref,omitempty"`
		RetryAfterMs int64            `json:"retry_after_ms,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || params.TaskID == "" || !params.ToState.Valid() {
		return nil, invalidParamsErr(errors.New("task_id and valid to_state are required"))
	}

	cur, err := d.engine.GetTask(ctx, params.TaskID)
	if err != nil {
		return nil, mapSchedulerError(err)
	}

	var t domain.Task
	if cur.State == domain.TaskOutcomeUnknown {
		t, err = d.engine.ResolveOutcomeUnknown(ctx, params.TaskID, params.FenceToken, params.ToState)
		if err != nil {
			return nil, mapSchedulerError(err)
		}
		return t, nil
	}

	switch params.ToState {
	case domain.TaskWaitingInput:
		t, err = d.engine.ReportTaskWaitingInput(ctx, params.TaskID, params.FenceToken)
	case domain.TaskRunning:
		t, err = d.engine.ReportTaskResumed(ctx, params.TaskID, params.FenceToken)
	case domain.TaskVerifying:
		t, err = d.engine.ReportTaskVerifying(ctx, params.TaskID, params.FenceToken, params.ResultRef)
	case domain.TaskSucceeded:
		t, err = d.engine.ReportTaskSucceeded(ctx, params.TaskID, params.FenceToken, params.ResultRef)
	case domain.TaskRetryWait:
		t, err = d.engine.ReportTaskRetryWait(
			ctx, params.TaskID, params.FenceToken, time.Duration(params.RetryAfterMs)*time.Millisecond,
		)
	case domain.TaskFailed:
		t, err = d.engine.ReportTaskFailed(ctx, params.TaskID, params.FenceToken)
	case domain.TaskOutcomeUnknown:
		t, err = d.engine.ReportTaskOutcomeUnknown(ctx, params.TaskID, params.FenceToken)
	case domain.TaskCancelling:
		if params.FenceToken > 0 {
			if ferr := cur.CheckFence(params.FenceToken); ferr != nil {
				return nil, ferr
			}
		}
		t, err = d.engine.CancelTask(ctx, params.TaskID)
	case domain.TaskCancelled:
		t, err = d.engine.ConfirmTaskCancelled(ctx, params.TaskID, params.FenceToken)
	default:
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeInvalidStateTransition,
			Message: fmt.Sprintf("unsupported transition target %q", params.ToState),
		}
	}
	if err != nil {
		return nil, mapSchedulerError(err)
	}
	return t, nil
}

func invalidParamsErr(err error) *rpcv1.Error {
	return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
}

func mapSchedulerError(err error) error {
	switch {
	case errors.Is(err, scheduler.ErrNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, scheduler.ErrCycleDetected),
		errors.Is(err, scheduler.ErrInvalidDependency),
		errors.Is(err, domain.ErrInvalidGoal),
		errors.Is(err, domain.ErrInvalidTask):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, scheduler.ErrAlreadyExists):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	case errors.Is(err, scheduler.ErrDraining):
		return &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: err.Error()}
	default:
		return err
	}
}

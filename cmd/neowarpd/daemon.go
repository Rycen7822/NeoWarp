package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/relay"
	botsservice "github.com/Rycen7822/NeoWarp/internal/bots/service"
	"github.com/Rycen7822/NeoWarp/internal/buildinfo"
	"github.com/Rycen7822/NeoWarp/internal/chat"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/internal/controlspec"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/mcpserver"
	"github.com/Rycen7822/NeoWarp/internal/projects"
	"github.com/Rycen7822/NeoWarp/internal/redact"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/Rycen7822/NeoWarp/internal/scheduler"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/broker"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/gc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

var version = buildinfo.Version

type Config struct {
	ShowVersion bool
	Stdio       bool
	Pipe        string
	Socket      string
	DataDir     string
	IdleTimeout time.Duration
	KeepAlive   bool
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

type daemonOptions struct {
	Dispatcher         scheduler.TaskDispatcher
	Canceller          scheduler.CancelSignaler
	Inspector          journal.ProcessInspector
	RedactConfig       redact.Config
	StoreOptions       store.OpenOptions
	RepoRoot           string
	OnReady            func(d *Daemon)
	UIExecutor         control.UIActionExecutor
	AutoApproveUI      func() bool
	CatalogProbe       catalog.Probe
	RelayConfig        *relay.RelayConfig
	RevertProvider     func(ctx context.Context, rec checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error)
	EnableLiveAdapters bool
	AdapterFactory     func(providerKind string) (adapters.Adapter, error)
}

// Daemon wires the headless durable scheduler runtime to the local JSON-RPC 2.0 server.
type Daemon struct {
	cfg               Config
	opts              daemonOptions
	logger            *slog.Logger
	runtime           *scheduler.Runtime
	store             *scheduler.SQLiteSchedulerStore
	engine            *scheduler.Engine
	server            *ipc.Server
	cancelFn          context.CancelFunc
	eventSeq          atomic.Int64
	svcMu             sync.Mutex
	svcDraining       bool
	lazyDB            *sql.DB
	chatSvc           *chat.Service
	botsSvc           *botsservice.Service
	projectsSvc       *projects.Service
	botsSuspended     atomic.Bool
	keepAlive         atomic.Bool
	autoApproveUI     atomic.Bool
	mcpSrv            *mcpserver.Server
	receipts          *controlspec.MemoryReceiptStore
	controlMu         sync.Mutex
	externalToken     string
	consumedApprovals map[string]struct{}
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
	return filepath.Abs(filepath.Join(base, "neowarp-ade"))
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

	if _, err := redact.NewPipeline(redact.Config{}); err != nil {
		return fmt.Errorf("redaction pipeline check: %w", err)
	}
	if _, err := policy.NewEngine(policy.DefaultEngineConfig()); err != nil {
		return fmt.Errorf("policy engine check: %w", err)
	}
	if _, err := broker.NewBroker(); err != nil {
		return fmt.Errorf("broker check: %w", err)
	}
	if gc.NewCollector() == nil {
		return errors.New("gc collector check failed")
	}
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
	return newDaemonWithOptions(context.Background(), cfg, logger, cancel, daemonOptions{})
}

func newDaemonWithOptions(
	ctx context.Context,
	cfg Config,
	logger *slog.Logger,
	cancel context.CancelFunc,
	opts daemonOptions,
) (*Daemon, error) {
	dataDir, err := resolveDataDir(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	cfg.DataDir = dataDir
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	d := &Daemon{
		cfg:      cfg,
		opts:     opts,
		logger:   logger,
		cancelFn: cancel,
	}
	d.keepAlive.Store(cfg.KeepAlive)

	rt, err := scheduler.NewRuntime(ctx, scheduler.RuntimeConfig{
		DataDir:      dataDir,
		StoreOptions: opts.StoreOptions,
		RepoRoot:     opts.RepoRoot,
		RedactConfig: opts.RedactConfig,
		EngineConfig: scheduler.EngineConfig{
			OwnerID:     fmt.Sprintf("neowarpd-%d", os.Getpid()),
			IdleTimeout: cfg.IdleTimeout,
			Dispatcher:  opts.Dispatcher,
			Canceller:   opts.Canceller,
			Inspector:   opts.Inspector,
			OnIdleExit: func() {
				if d.keepAlive.Load() {
					return
				}
				logger.Info("idle timeout reached with zero active tasks and zero clients; exiting")
				if d.cancelFn != nil {
					d.cancelFn()
				}
			},
			OnReleaseWriterLock: func() error {
				d.closeLazyServices()
				return nil
			},
		},
	})
	if err != nil {
		return nil, err
	}

	d.runtime = rt
	d.store = rt.Store
	d.engine = rt.Engine
	d.seedEventSeq(ctx)

	d.server = ipc.NewServer(ipc.ServerConfig{
		ServerName:         "neowarpd",
		MaxMessageBytes:    rpcv1.MaxControlMessageBytes,
		MaxConcurrentCalls: rpcv1.MaxConcurrentRequests,
		DefaultCallTimeout: 30 * time.Minute,
		Logger:             logger,
		OnClientChange: func(n int) {
			d.engine.SetAttachedClients(n)
		},
		ErrorMapper: mapDomainError,
	})
	d.initControlPlane(ctx)
	d.registerMethods()
	return d, nil
}

func (d *Daemon) seedEventSeq(ctx context.Context) {
	events, err := d.store.ReadEventsSince(ctx, 0, store.EventFilter{Source: "neowarpd"})
	if err != nil {
		return
	}
	var maxSeq int64
	for _, ev := range events {
		if ev.SourceSeq > maxSeq {
			maxSeq = ev.SourceSeq
		}
	}
	d.eventSeq.Store(maxSeq)
}

func (d *Daemon) closeLazyServices() {
	d.svcMu.Lock()
	d.svcDraining = true
	chatSvc := d.chatSvc
	botsSvc := d.botsSvc
	d.chatSvc = nil
	d.botsSvc = nil
	d.projectsSvc = nil
	d.lazyDB = nil
	d.svcMu.Unlock()

	if chatSvc != nil {
		chatSvc.Close()
	}
	if botsSvc != nil {
		botsSvc.Close()
	}
}

func (d *Daemon) policyEngine() *policy.Engine {
	if d == nil || d.runtime == nil {
		return nil
	}
	return d.runtime.Policy
}

func (d *Daemon) Close() {
	d.closeLazyServices()
	if d.runtime != nil {
		_ = d.runtime.Close()
	}
}

func (d *Daemon) ensureLazyDBLocked(ctx context.Context) (*sql.DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.svcDraining || (d.engine != nil && d.engine.IsDraining()) {
		return nil, mapSchedulerError(scheduler.ErrDraining)
	}
	if d.lazyDB != nil {
		return d.lazyDB, nil
	}
	if d.runtime == nil || d.runtime.DB == nil {
		return nil, errors.New("neowarpd: database unavailable")
	}
	db, err := d.runtime.DB.WriterDB()
	if err != nil {
		if errors.Is(err, store.ErrClosed) {
			return nil, mapSchedulerError(scheduler.ErrDraining)
		}
		return nil, err
	}
	d.lazyDB = db
	return db, nil
}

func (d *Daemon) registerScheduler(method string, h ipc.HandlerFunc) {
	d.server.Register(method, func(ctx context.Context, raw json.RawMessage) (any, error) {
		res, err := h(ctx, raw)
		if err != nil {
			return nil, mapSchedulerError(err)
		}
		return res, nil
	})
}

func (d *Daemon) registerMethods() {
	d.server.Register(rpcv1.MethodDaemonStatus, d.handleDaemonStatus)
	d.server.Register(rpcv1.MethodDaemonDrain, d.handleDaemonDrain)
	d.server.Register(rpcv1.MethodDaemonShutdown, d.handleDaemonShutdown)
	d.registerScheduler(rpcv1.MethodGoalCreate, d.handleGoalCreate)
	d.registerScheduler(rpcv1.MethodGoalGet, d.handleGoalGet)
	d.registerScheduler(rpcv1.MethodGoalList, d.handleGoalList)
	d.registerScheduler(rpcv1.MethodGoalCancel, d.handleGoalCancel)
	d.registerScheduler(rpcv1.MethodTaskCreate, d.handleTaskCreate)
	d.registerScheduler(rpcv1.MethodTaskGet, d.handleTaskGet)
	d.registerScheduler(rpcv1.MethodTaskList, d.handleTaskList)
	d.registerScheduler(rpcv1.MethodTaskCancel, d.handleTaskCancel)
	d.registerScheduler(rpcv1.MethodTaskTransition, d.handleTaskTransition)
	d.registerScheduler(rpcv1.MethodEventNotify, d.handleEventNotify)
	d.server.Register(rpcv1.MethodEventSubscribe, d.handleEventSubscribe)
	d.server.Register(rpcv1.MethodEventUnsubscribe, d.handleEventUnsubscribe)
	d.server.Register(rpcv1.MethodDesktopRegister, d.handleDesktopRegister)
	d.server.Register(rpcv1.MethodDesktopUnregister, d.handleDesktopUnregister)
	d.server.Register(rpcv1.MethodApprovalList, d.handleApprovalList)
	d.server.Register(rpcv1.MethodApprovalResolve, d.handleApprovalResolve)
	d.registerChatMethods()
	d.registerBotsMethods()
	d.registerProjectsMethods()
	d.registerControlMethods()
}

func (d *Daemon) handleDaemonStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st, err := d.engine.Status(ctx)
	if err != nil {
		return nil, err
	}
	schemaVer := migrations.LatestVersion
	if d.runtime != nil && d.runtime.DB != nil {
		if ver, verr := d.runtime.DB.SchemaVersion(ctx); verr == nil && ver > 0 {
			schemaVer = ver
		}
	}
	return rpcv1.DaemonStatusResult{
		PID:           os.Getpid(),
		SchemaVersion: schemaVer,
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
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	timeout := 5 * time.Second
	if params.TimeoutMs > 0 {
		timeout = time.Duration(params.TimeoutMs) * time.Millisecond
	}
	d.closeLazyServices()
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
	g, err := decodeParams[domain.Goal](raw)
	if err != nil {
		return nil, err
	}
	return d.engine.CreateGoal(ctx, g)
}

func (d *Daemon) handleGoalGet(ctx context.Context, raw json.RawMessage) (any, error) {
	goalID, err := decodeGoalID(raw)
	if err != nil {
		return nil, err
	}
	return d.engine.GetGoal(ctx, goalID)
}

func (d *Daemon) handleGoalList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		WorkspaceID string `json:"workspace_id,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	goals, err := d.engine.ListGoals(ctx, params.WorkspaceID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"goals": goals}, nil
}

func (d *Daemon) handleGoalCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	goalID, err := decodeGoalID(raw)
	if err != nil {
		return nil, err
	}
	if err := d.engine.CancelGoal(ctx, goalID); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "goal_id": goalID}, nil
}

func (d *Daemon) handleTaskCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	t, err := decodeParams[domain.Task](raw)
	if err != nil {
		return nil, err
	}
	return d.engine.CreateTask(ctx, t, nil)
}

func (d *Daemon) handleTaskGet(ctx context.Context, raw json.RawMessage) (any, error) {
	taskID, err := decodeTaskID(raw)
	if err != nil {
		return nil, err
	}
	return d.engine.GetTask(ctx, taskID)
}

func (d *Daemon) handleTaskList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		GoalID string             `json:"goal_id,omitempty"`
		States []domain.TaskState `json:"states,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	tasks, err := d.engine.ListTasks(ctx, scheduler.TaskFilter{
		GoalID: params.GoalID,
		States: params.States,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"tasks": tasks}, nil
}

func (d *Daemon) handleTaskCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	taskID, err := decodeTaskID(raw)
	if err != nil {
		return nil, err
	}
	return d.engine.CancelTask(ctx, taskID)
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
		return nil, err
	}

	if cur.State == domain.TaskOutcomeUnknown {
		return d.engine.ResolveOutcomeUnknown(ctx, params.TaskID, params.FenceToken, params.ToState)
	}

	switch params.ToState {
	case domain.TaskWaitingInput:
		return d.engine.ReportTaskWaitingInput(ctx, params.TaskID, params.FenceToken)
	case domain.TaskRunning:
		return d.engine.ReportTaskResumed(ctx, params.TaskID, params.FenceToken)
	case domain.TaskVerifying:
		return d.engine.ReportTaskVerifying(ctx, params.TaskID, params.FenceToken, params.ResultRef)
	case domain.TaskSucceeded:
		return d.engine.ReportTaskSucceeded(ctx, params.TaskID, params.FenceToken, params.ResultRef)
	case domain.TaskRetryWait:
		return d.engine.ReportTaskRetryWait(
			ctx, params.TaskID, params.FenceToken, time.Duration(params.RetryAfterMs)*time.Millisecond,
		)
	case domain.TaskFailed:
		return d.engine.ReportTaskFailed(ctx, params.TaskID, params.FenceToken)
	case domain.TaskOutcomeUnknown:
		return d.engine.ReportTaskOutcomeUnknown(ctx, params.TaskID, params.FenceToken)
	case domain.TaskCancelling:
		if params.FenceToken > 0 {
			if ferr := cur.CheckFence(params.FenceToken); ferr != nil {
				return nil, ferr
			}
		}
		return d.engine.CancelTask(ctx, params.TaskID)
	case domain.TaskCancelled:
		return d.engine.ConfirmTaskCancelled(ctx, params.TaskID, params.FenceToken)
	default:
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeInvalidStateTransition,
			Message: fmt.Sprintf("unsupported transition target %q", params.ToState),
		}
	}
}

func (d *Daemon) handleEventNotify(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		Source        string          `json:"source"`
		SourceSeq     *int64          `json:"source_seq,omitempty"`
		SchemaVersion int             `json:"schema_version,omitempty"`
		EventType     string          `json:"event_type"`
		GoalID        string          `json:"goal_id,omitempty"`
		TaskID        string          `json:"task_id,omitempty"`
		PayloadJSON   string          `json:"payload_json,omitempty"`
		Payload       json.RawMessage `json:"payload,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.EventType) == "" {
		return nil, invalidParamsErr(errors.New("event_type is required"))
	}
	src := strings.TrimSpace(params.Source)
	if src == "" {
		src = "neowarpd"
	}
	seq := int64(0)
	if params.SourceSeq != nil {
		seq = *params.SourceSeq
	} else {
		seq = d.eventSeq.Add(1)
	}
	payloadJSON := strings.TrimSpace(params.PayloadJSON)
	if payloadJSON == "" && len(params.Payload) > 0 {
		payloadJSON = string(params.Payload)
	}
	if payloadJSON == "" {
		payloadJSON = "{}"
	}

	ev, inserted, err := d.store.AppendEvent(ctx, store.Event{
		Source:        src,
		SourceSeq:     seq,
		SchemaVersion: params.SchemaVersion,
		EventType:     params.EventType,
		GoalID:        params.GoalID,
		TaskID:        params.TaskID,
		PayloadJSON:   payloadJSON,
	})
	if err != nil {
		return nil, err
	}
	d.logger.Info(
		"event recorded",
		"event_id", ev.EventID,
		"event_type", ev.EventType,
		"task_id", ev.TaskID,
		"payload", ev.PayloadJSON,
	)
	if d.server != nil {
		_, _ = d.server.PublishEvent(eventTopicForNotify(ev.EventType, src), ev.EventType, json.RawMessage(ev.PayloadJSON))
	}
	return map[string]any{
		"event":    ev,
		"inserted": inserted,
	}, nil
}

func (d *Daemon) handleApprovalList(_ context.Context, _ json.RawMessage) (any, error) {
	return map[string]any{
		"approvals": d.runtime.Policy.PendingApprovals(),
	}, nil
}

func (d *Daemon) handleApprovalResolve(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		RequestID string `json:"request_id"`
		Decision  string `json:"decision"`
		Actor     string `json:"actor"`
		Note      string `json:"note,omitempty"`
		SingleUse bool   `json:"single_use,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.RequestID) == "" {
		return nil, invalidParamsErr(errors.New("request_id is required"))
	}
	switch strings.ToLower(strings.TrimSpace(params.Decision)) {
	case "approve", "approved":
		grant, err := d.runtime.Policy.Approve(params.RequestID, policy.ApproveOptions{
			ApprovedBy: params.Actor,
			SingleUse:  params.SingleUse,
			Note:       params.Note,
		})
		if err != nil {
			return nil, mapPolicyError(err)
		}
		return map[string]any{"status": "approved", "grant": grant}, nil
	case "deny", "denied", "reject", "rejected":
		if err := d.runtime.Policy.Deny(params.RequestID, params.Actor, params.Note); err != nil {
			return nil, mapPolicyError(err)
		}
		return map[string]any{"status": "denied", "request_id": params.RequestID}, nil
	default:
		return nil, invalidParamsErr(errors.New("decision must be approve or deny"))
	}
}

func decodeParams[P any](raw json.RawMessage) (P, error) {
	var params P
	if err := json.Unmarshal(raw, &params); err != nil {
		return params, invalidParamsErr(err)
	}
	return params, nil
}

func rpcHandler[S, P, R any](
	withSvc func(context.Context, func(S) (any, error)) (any, error),
	fn func(S, context.Context, P) (R, error),
) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		params, err := decodeParams[P](raw)
		if err != nil {
			return nil, err
		}
		return withSvc(ctx, func(svc S) (any, error) {
			return fn(svc, ctx, params)
		})
	}
}

func rpcOptWrapHandler[S, P, R any](
	withSvc func(context.Context, func(S) (any, error)) (any, error),
	key string,
	fn func(S, context.Context, P) (R, error),
) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params P
		if err := decodeOptionalParams(raw, &params); err != nil {
			return nil, err
		}
		return withSvc(ctx, func(svc S) (any, error) {
			res, err := fn(svc, ctx, params)
			if err != nil {
				return nil, err
			}
			return map[string]any{key: res}, nil
		})
	}
}

func decodeOptionalParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return invalidParamsErr(err)
	}
	return nil
}

func decodeGoalID(raw json.RawMessage) (string, error) {
	var params struct {
		GoalID string `json:"goal_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || params.GoalID == "" {
		return "", invalidParamsErr(errors.New("goal_id is required"))
	}
	return params.GoalID, nil
}

func decodeTaskID(raw json.RawMessage) (string, error) {
	var params struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || params.TaskID == "" {
		return "", invalidParamsErr(errors.New("task_id is required"))
	}
	return params.TaskID, nil
}

func invalidParamsErr(err error) *rpcv1.Error {
	return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
}

func mapPolicyError(err error) error {
	switch {
	case errors.Is(err, policy.ErrApprovalNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, policy.ErrEmptyActor):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, policy.ErrApprovalAlreadyDone):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	default:
		return err
	}
}

func mapSchedulerError(err error) error {
	switch {
	case errors.Is(err, scheduler.ErrNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, scheduler.ErrCycleDetected),
		errors.Is(err, scheduler.ErrInvalidDependency),
		errors.Is(err, domain.ErrInvalidGoal),
		errors.Is(err, domain.ErrInvalidTask),
		errors.Is(err, store.ErrInvalidArgument):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, scheduler.ErrAlreadyExists):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	case errors.Is(err, scheduler.ErrDraining):
		return &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: err.Error()}
	default:
		return err
	}
}

func mapDomainError(err error) *rpcv1.Error {
	switch {
	case errors.Is(err, domain.ErrStaleFenceToken):
		return &rpcv1.Error{Code: rpcv1.CodeStaleFence, Message: err.Error()}
	case errors.Is(err, domain.ErrInvalidTaskTransition):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidStateTransition, Message: err.Error()}
	case errors.Is(err, domain.ErrOperationPayloadMismatch):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	default:
		return nil
	}
}

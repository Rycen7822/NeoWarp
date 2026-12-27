package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/relay"
	botsservice "github.com/Rycen7822/NeoWarp/core/bots/service"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/core/mcpserver"
	"github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/redact"
	"github.com/Rycen7822/NeoWarp/platform/store"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	defaultDBFilename = "automation.db"
	RoleAll           = "all"
	RoleTools         = "tools"
	RoleRuntime       = "runtime"
)

func normalizeRole(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", RoleAll:
		return RoleAll, nil
	case RoleTools:
		return RoleTools, nil
	case RoleRuntime:
		return RoleRuntime, nil
	default:
		return "", fmt.Errorf("neowarpd: invalid role %q (expected all, tools, or runtime)", raw)
	}
}

func leaseRoleForDaemonRole(role string) string {
	switch role {
	case RoleTools:
		return "tools"
	case RoleRuntime:
		return "runtime"
	default:
		return "neowarpd"
	}
}

func acquireRoleInstanceLock(dataDir, role string) (ipc.InstanceLock, error) {
	if role == RoleTools {
		return ipc.AcquireNamedInstanceLock(dataDir, "tools")
	}
	return ipc.AcquireInstanceLock(dataDir)
}

var (
	version     = buildinfo.Version
	errDraining = errors.New("neowarpd: daemon is draining")
)

func effectiveDaemonVersion() string {
	if envVer := strings.TrimSpace(os.Getenv("NEOWARP_ADE_ACTIVE_VERSION")); envVer != "" {
		return envVer
	}
	if exe, err := os.Executable(); err == nil {
		if exeVer := ipc.ResolveExecutableVersion(exe); exeVer != "" {
			return exeVer
		}
	}
	return version
}

type Config struct {
	ShowVersion bool
	Stdio       bool
	Pipe        string
	Socket      string
	DataDir     string
	Role        string
	IdleTimeout time.Duration
	KeepAlive   bool
	Check       bool
}

// CheckReport is emitted as JSON by `neowarpd --check`.
type CheckReport struct {
	OK            bool   `json:"ok"`
	Version       string `json:"version"`
	Role          string `json:"role,omitempty"`
	GOOS          string `json:"goos"`
	DataDir       string `json:"data_dir"`
	EndpointKind  string `json:"endpoint_kind"`
	EndpointAddr  string `json:"endpoint_addr"`
	SecurityACL   string `json:"security_acl"`
	SchemaVersion int    `json:"schema_version"`
}

type DrainReport = rpcv1.DaemonDrainResult

var (
	exeHashOnce sync.Once
	exeHashVal  string
)

func executableSHA256() string {
	exeHashOnce.Do(func() {
		exe, err := os.Executable()
		if err != nil || strings.TrimSpace(exe) == "" {
			return
		}
		f, err := os.Open(exe)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return
		}
		exeHashVal = hex.EncodeToString(h.Sum(nil))
	})
	return exeHashVal
}

type daemonOptions struct {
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

// Daemon wires the headless SQLite store, policy engine, redaction pipeline,
// and lazy Chat/Bots/Projects services to the local JSON-RPC 2.0 server.
type Daemon struct {
	cfg                   Config
	opts                  daemonOptions
	logger                *slog.Logger
	binaryHash            string
	dbPath                string
	db                    *store.Store
	redactor              *redact.Pipeline
	redactAudit           *redact.AuditAggregator
	policy                *policy.Engine
	server                *ipc.Server
	serveCtx              context.Context
	cancelFn              context.CancelFunc
	draining              atomic.Bool
	handoffDraining       atomic.Bool
	handoffMu             sync.Mutex
	handoffEP             ipc.Endpoint
	handoffDone           chan struct{}
	handoffSessions       map[string]struct{}
	handoffInflight       int
	releasePrimaryLock    func()
	closePrimaryListener  func()
	releasePrimaryHandoff func(string)
	updateLeaseDraining   func(ipc.Endpoint)
	attachedClients       atomic.Int64
	idleMu                sync.Mutex
	idleTimer             *time.Timer
	idleGen               uint64
	closed                bool
	svcMu                 sync.Mutex
	svcDraining           bool
	lazyDB                *sql.DB
	chatSvc               *chat.Service
	botsSvc               *botsservice.Service
	projectsSvc           *projects.Service
	feedSup               *feeds.Supervisor
	feedUnsub             func()
	feedStateReset        func(string)
	feedBundleMu          sync.Mutex
	feedConnMu            sync.Mutex
	connFeedLeases        map[*ipc.Conn]map[connFeedLease]struct{}
	chatSubMu             sync.Mutex
	connChatSubs          map[*ipc.Conn]map[string]func()
	swarmMu               sync.Mutex
	swarmWatchers         map[string]*swarmWatchEntry
	pendingSwarmConns     map[string]map[*ipc.Conn]struct{}
	connSwarmWatches      map[*ipc.Conn]map[string]struct{}
	botsSuspended         atomic.Bool
	keepAlive             atomic.Bool
	autoApproveUI         atomic.Bool
	mcpSrv                *mcpserver.Server
	receipts              *controlspec.MemoryReceiptStore
	controlMu             sync.Mutex
	externalToken         string
	consumedApprovals     map[string]struct{}
}

func newRedactedLogger(
	pipeline *redact.Pipeline,
	audit *redact.AuditAggregator,
	dst io.Writer,
	opts *slog.HandlerOptions,
) (*slog.Logger, *redact.StreamWriter, error) {
	if dst == nil {
		dst = io.Discard
	}
	sw, err := pipeline.NewStderrWriter(dst, audit)
	if err != nil {
		return nil, nil, err
	}
	return slog.New(slog.NewTextHandler(sw, opts)), sw, nil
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
	if strings.EqualFold(strings.TrimSpace(cfg.Role), RoleTools) {
		return ipc.NamedEndpoint(dataDir, "tools")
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

	role, err := normalizeRole(cfg.Role)
	if err != nil {
		return err
	}
	cfg.Role = role
	rep := CheckReport{
		OK:            true,
		Version:       effectiveDaemonVersion(),
		Role:          role,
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
	if ctx == nil {
		ctx = context.Background()
	}
	role, err := normalizeRole(cfg.Role)
	if err != nil {
		return nil, err
	}
	cfg.Role = role
	dataDir, err := resolveDataDir(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data-dir %s: %w", dataDir, err)
	}
	cfg.DataDir = dataDir
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	redactor, err := redact.NewPipeline(opts.RedactConfig)
	if err != nil {
		return nil, fmt.Errorf("init redactor: %w", err)
	}
	pol, err := policy.NewEngine(policy.DefaultEngineConfig())
	if err != nil {
		return nil, fmt.Errorf("init policy engine: %w", err)
	}

	sOpts := opts.StoreOptions
	if strings.TrimSpace(sOpts.Path) == "" {
		sOpts.Path = filepath.Join(dataDir, defaultDBFilename)
	}
	db, err := store.Open(ctx, sOpts)
	if err != nil {
		return nil, fmt.Errorf("open sqlite store %s: %w", sOpts.Path, err)
	}

	d := &Daemon{
		cfg:            cfg,
		opts:           opts,
		logger:         logger,
		binaryHash:     executableSHA256(),
		dbPath:         db.Path(),
		db:             db,
		redactor:       redactor,
		redactAudit:    redact.NewAuditAggregator(),
		policy:         pol,
		serveCtx:       ctx,
		cancelFn:       cancel,
		connFeedLeases: make(map[*ipc.Conn]map[connFeedLease]struct{}),
		connChatSubs:   make(map[*ipc.Conn]map[string]func()),
	}
	d.keepAlive.Store(cfg.KeepAlive)

	d.server = ipc.NewServer(ipc.ServerConfig{
		ServerName:         "neowarpd",
		Version:            effectiveDaemonVersion(),
		BinaryHash:         d.binaryHash,
		Features:           []string{"hot-update-v1", "chat-live-snapshot", "feed-lease-disconnect", "side-by-side-handoff"},
		MaxMessageBytes:    rpcv1.MaxControlMessageBytes,
		MaxConcurrentCalls: rpcv1.MaxConcurrentRequests,
		DefaultCallTimeout: 30 * time.Minute,
		Logger:             logger,
		OnClientChange: func(n int) {
			if n < 0 {
				n = 0
			}
			d.attachedClients.Store(int64(n))
			d.refreshIdleTimer()
		},
		OnDisconnect: d.onClientDisconnect,
	})
	d.initControlPlane(ctx)
	d.registerMethods()
	if d.cfg.Role != RoleTools && !d.botsSuspended.Load() && d.hasEnabledPersistedSchedules(ctx) {
		_, _ = d.ensureBotsService(ctx)
	}
	d.refreshIdleTimer()
	return d, nil
}

func (d *Daemon) hasEnabledPersistedSchedules(ctx context.Context) bool {
	if d == nil || d.db == nil {
		return false
	}
	rdb, err := d.db.ReaderDB()
	if err != nil || rdb == nil {
		return false
	}
	var one int
	return rdb.QueryRowContext(ctx, `SELECT 1 FROM bot_schedules WHERE enabled = 1 LIMIT 1`).Scan(&one) == nil && one == 1
}

func (d *Daemon) refreshIdleTimer() {
	d.idleMu.Lock()
	defer d.idleMu.Unlock()

	if d.closed || d.cfg.IdleTimeout <= 0 || d.cancelFn == nil ||
		d.keepAlive.Load() || d.attachedClients.Load() > 0 {
		d.stopIdleTimerLocked()
		return
	}
	if d.idleTimer != nil {
		return
	}
	d.idleGen++
	gen := d.idleGen
	d.idleTimer = time.AfterFunc(d.cfg.IdleTimeout, func() {
		d.onIdleTimerFired(gen)
	})
}

func (d *Daemon) stopIdleTimerLocked() {
	d.idleGen++
	if d.idleTimer != nil {
		d.idleTimer.Stop()
		d.idleTimer = nil
	}
}

func (d *Daemon) onClientDisconnect(conn *ipc.Conn) {
	d.releaseFeedClientsForConn(conn)
	d.releaseChatSubsForConn(conn)
	d.releaseSwarmWatchesForConn(conn)
}

type daemonWorkStats struct {
	chatTurns   int
	subagents   int
	orchWorkers int
	prompts     int
	feedWorkers int
	feedLeases  int
}

func (s daemonWorkStats) activeAITasks() int {
	return s.chatTurns + s.orchWorkers + s.prompts
}

func (d *Daemon) collectWorkStats(ctx context.Context) daemonWorkStats {
	var st daemonWorkStats
	d.svcMu.Lock()
	chatSvc := d.chatSvc
	botsSvc := d.botsSvc
	feedSup := d.feedSup
	d.svcMu.Unlock()

	if chatSvc != nil {
		st.chatTurns, st.subagents, st.prompts = chatSvc.ActiveWorkStats()
	}
	if d.policy != nil {
		st.prompts += len(d.policy.PendingApprovals())
	}
	if botsSvc != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		st.orchWorkers = len(botsSvc.ActiveOwnedWorkers(ctx))
	}
	if feedSup != nil {
		st.feedWorkers, st.feedLeases = feedSup.Stats()
	}
	return st
}

func (d *Daemon) hasActiveBackgroundWork(ctx context.Context) bool {
	return d.collectWorkStats(ctx).activeAITasks() > 0
}

func (d *Daemon) onIdleTimerFired(gen uint64) {
	d.idleMu.Lock()
	if d.closed || d.idleGen != gen || d.keepAlive.Load() || d.attachedClients.Load() > 0 {
		d.idleMu.Unlock()
		return
	}
	d.idleTimer = nil
	timeout := d.cfg.IdleTimeout
	d.idleMu.Unlock()

	checkCtx, checkCancel := context.WithTimeout(context.Background(), 2*time.Second)
	busy := d.hasActiveBackgroundWork(checkCtx)
	checkCancel()
	if busy {
		d.idleMu.Lock()
		if !d.closed && d.idleGen == gen && !d.keepAlive.Load() &&
			d.attachedClients.Load() == 0 && timeout > 0 {
			d.idleGen++
			nextGen := d.idleGen
			d.idleTimer = time.AfterFunc(timeout, func() {
				d.onIdleTimerFired(nextGen)
			})
		}
		d.idleMu.Unlock()
		return
	}

	d.idleMu.Lock()
	if d.closed || d.idleGen != gen || d.keepAlive.Load() || d.attachedClients.Load() > 0 {
		d.idleMu.Unlock()
		return
	}
	cancel := d.cancelFn
	d.idleMu.Unlock()

	d.logger.Info("idle timeout reached with zero clients; exiting")
	if cancel != nil {
		cancel()
	}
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
	d.closeSwarmWatchers()
	d.closeFeedSupervisor()
}

func (d *Daemon) policyEngine() *policy.Engine {
	if d == nil {
		return nil
	}
	return d.policy
}

func (d *Daemon) Close() {
	d.idleMu.Lock()
	d.closed = true
	d.stopIdleTimerLocked()
	d.idleMu.Unlock()

	d.closeLazyServices()
	if d.db != nil {
		_ = d.db.Close()
	}
}

func (d *Daemon) ensureLazyDBLocked(ctx context.Context) (*sql.DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.svcDraining || d.draining.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	if d.lazyDB != nil {
		return d.lazyDB, nil
	}
	if d.db == nil {
		return nil, errors.New("neowarpd: database unavailable")
	}
	db, err := d.db.WriterDB()
	if err != nil {
		if errors.Is(err, store.ErrClosed) {
			return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
		}
		return nil, err
	}
	d.lazyDB = db
	return db, nil
}

func (d *Daemon) registerMethods() {
	d.server.Register(rpcv1.MethodDaemonStatus, d.handleDaemonStatus)
	d.server.Register(rpcv1.MethodDaemonDrain, d.handleDaemonDrain)
	d.server.Register(rpcv1.MethodDaemonShutdown, d.handleDaemonShutdown)
	d.server.Register(rpcv1.MethodEventNotify, d.handleEventNotify)
	d.server.Register(rpcv1.MethodEventSubscribe, d.handleEventSubscribe)
	d.server.Register(rpcv1.MethodEventUnsubscribe, d.handleEventUnsubscribe)
	d.server.Register(rpcv1.MethodDesktopRegister, d.handleDesktopRegister)
	d.server.Register(rpcv1.MethodDesktopUnregister, d.handleDesktopUnregister)
	switch d.cfg.Role {
	case RoleTools:
		d.registerProjectsMethods()
		d.registerBotUIMethods()
		d.registerFeedMethods()
	case RoleRuntime:
		d.server.Register(rpcv1.MethodApprovalList, d.handleApprovalList)
		d.server.Register(rpcv1.MethodApprovalResolve, d.handleApprovalResolve)
		d.registerChatMethods()
		d.registerBotsMethods()
		d.registerControlMethods()
	default:
		d.server.Register(rpcv1.MethodApprovalList, d.handleApprovalList)
		d.server.Register(rpcv1.MethodApprovalResolve, d.handleApprovalResolve)
		d.registerChatMethods()
		d.registerBotsMethods()
		d.registerProjectsMethods()
		d.registerControlMethods()
		d.registerFeedMethods()
	}
}

func (d *Daemon) setRuntimeHooks(
	releaseLock, closePrimaryLn func(),
	releasePrimaryHandoff func(string),
	updateLease func(ipc.Endpoint),
) {
	d.handoffMu.Lock()
	d.releasePrimaryLock = releaseLock
	d.closePrimaryListener = closePrimaryLn
	d.releasePrimaryHandoff = releasePrimaryHandoff
	d.updateLeaseDraining = updateLease
	d.handoffMu.Unlock()
}

func (d *Daemon) waitHandoffDrain() {
	d.handoffMu.Lock()
	done := d.handoffDone
	d.handoffMu.Unlock()
	if done != nil {
		<-done
	}
}

func (d *Daemon) isHandoffDraining() bool {
	return d != nil && d.handoffDraining.Load()
}

func (d *Daemon) isHandoffSessionLocked(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false
	}
	_, ok := d.handoffSessions[sid]
	return ok
}

func (d *Daemon) isHandoffSession(sessionID string) bool {
	d.handoffMu.Lock()
	defer d.handoffMu.Unlock()
	return d.isHandoffSessionLocked(sessionID)
}

func (d *Daemon) guardHandoffNewWork() error {
	if d != nil && (d.draining.Load() || d.handoffDraining.Load()) {
		return &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	return nil
}

func (d *Daemon) beginHandoffSessionOp(sessionID string) (func(), error) {
	if d == nil {
		return func() {}, nil
	}
	d.handoffMu.Lock()
	if d.draining.Load() {
		d.handoffMu.Unlock()
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	if d.handoffDraining.Load() {
		if !d.isHandoffSessionLocked(sessionID) {
			d.handoffMu.Unlock()
			return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
		}
		d.handoffInflight++
		d.handoffMu.Unlock()
		return func() {
			d.handoffMu.Lock()
			d.handoffInflight--
			d.handoffMu.Unlock()
		}, nil
	}
	d.handoffMu.Unlock()
	return func() {}, nil
}

func (d *Daemon) drainingWorkIDs(ctx context.Context) (sessionIDs []string, approvalIDs []string) {
	seenSess := make(map[string]struct{})
	addSess := func(sid string) {
		if clean := strings.TrimSpace(sid); clean != "" {
			seenSess[clean] = struct{}{}
		}
	}
	d.svcMu.Lock()
	chatSvc := d.chatSvc
	botsSvc := d.botsSvc
	d.svcMu.Unlock()

	if chatSvc != nil {
		for _, sid := range chatSvc.ActiveSessionIDs() {
			addSess(sid)
		}
	}
	if d.policy != nil {
		for _, appr := range d.policy.PendingApprovals() {
			if id := strings.TrimSpace(appr.RequestID); id != "" {
				approvalIDs = append(approvalIDs, id)
			}
			if sid, ok := strings.CutPrefix(strings.TrimSpace(appr.RunID), "session:"); ok {
				addSess(sid)
			}
		}
	}
	if botsSvc != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		for _, w := range botsSvc.ActiveOwnedWorkers(ctx) {
			addSess(w.ChatSessionID)
		}
	}
	if len(seenSess) > 0 {
		sessionIDs = make([]string, 0, len(seenSess))
		for sid := range seenSess {
			sessionIDs = append(sessionIDs, sid)
		}
		slices.Sort(sessionIDs)
	}
	if len(approvalIDs) > 0 {
		slices.Sort(approvalIDs)
	}
	return sessionIDs, approvalIDs
}

func (d *Daemon) activeChatSessionIDs() []string {
	sids, _ := d.drainingWorkIDs(context.Background())
	return sids
}

func (d *Daemon) beginHandoffDrain(ctx context.Context, ws daemonWorkStats) (rpcv1.DaemonDrainResult, error) {
	d.handoffMu.Lock()
	if d.handoffDraining.Load() {
		ep := d.handoffEP
		d.handoffMu.Unlock()
		sids, approvalIDs := d.drainingWorkIDs(ctx)
		return rpcv1.DaemonDrainResult{
			DrainedCleanly:          false,
			Busy:                    true,
			ActiveChatTurns:         ws.chatTurns,
			ActiveOrchWorkers:       ws.orchWorkers,
			PendingPrompts:          ws.prompts,
			HandoffAccepted:         true,
			DrainingSessionIDs:      sids,
			PendingApprovalIDs:      approvalIDs,
			DrainingEndpointKind:    string(ep.Kind),
			DrainingEndpointAddress: ep.Address,
			Message:                 "daemon already draining in side-by-side handoff mode",
		}, nil
	}

	drainEP, err := ipc.NamedEndpoint(d.cfg.DataDir, fmt.Sprintf("ade-drain-%d", os.Getpid()))
	if err != nil {
		d.handoffMu.Unlock()
		return rpcv1.DaemonDrainResult{}, err
	}
	drainLn, err := ipc.Listen(drainEP)
	if err != nil {
		d.handoffMu.Unlock()
		return rpcv1.DaemonDrainResult{}, err
	}

	sids, approvalIDs := d.drainingWorkIDs(ctx)
	sessMap := make(map[string]struct{}, len(sids))
	for _, sid := range sids {
		sessMap[sid] = struct{}{}
	}
	done := make(chan struct{})
	d.handoffEP = drainEP
	d.handoffDone = done
	d.handoffSessions = sessMap
	d.handoffDraining.Store(true)
	releaseLock := d.releasePrimaryLock
	closePrimary := d.closePrimaryListener
	releasePrimaryHandoff := d.releasePrimaryHandoff
	updateLease := d.updateLeaseDraining
	serveCtx := d.serveCtx
	if serveCtx == nil {
		serveCtx = context.Background()
	}
	d.handoffMu.Unlock()

	d.closeFeedSupervisor()
	d.svcMu.Lock()
	botsSvc := d.botsSvc
	d.svcMu.Unlock()
	if botsSvc != nil {
		botsSvc.StopDispatcher(context.Background())
	}

	go func() {
		defer close(done)
		_ = d.server.Serve(serveCtx, drainLn)
	}()

	if updateLease != nil {
		updateLease(drainEP)
	}
	if releasePrimaryHandoff != nil {
		releasePrimaryHandoff(drainEP.Address)
	} else {
		if closePrimary != nil {
			closePrimary()
		}
		if releaseLock != nil {
			releaseLock()
		}
	}
	go d.watchHandoffCompletion(serveCtx)

	return rpcv1.DaemonDrainResult{
		DrainedCleanly:          false,
		Busy:                    true,
		ActiveChatTurns:         ws.chatTurns,
		ActiveOrchWorkers:       ws.orchWorkers,
		PendingPrompts:          ws.prompts,
		HandoffAccepted:         true,
		DrainingSessionIDs:      sids,
		PendingApprovalIDs:      approvalIDs,
		DrainingEndpointKind:    string(drainEP.Kind),
		DrainingEndpointAddress: drainEP.Address,
		Message:                 "daemon entered side-by-side handoff drain; primary endpoint released",
	}, nil
}

func (d *Daemon) watchHandoffCompletion(ctx context.Context) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			ws := d.collectWorkStats(checkCtx)
			cancel()
			if ws.activeAITasks() > 0 {
				continue
			}
			t := time.NewTimer(200 * time.Millisecond)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			d.handoffMu.Lock()
			if d.handoffInflight > 0 {
				d.handoffMu.Unlock()
				continue
			}
			recheckCtx, recheckCancel := context.WithTimeout(ctx, 2*time.Second)
			ws = d.collectWorkStats(recheckCtx)
			recheckCancel()
			if ws.activeAITasks() > 0 {
				d.handoffMu.Unlock()
				continue
			}
			d.draining.Store(true)
			d.handoffMu.Unlock()
			if d.cancelFn != nil {
				d.cancelFn()
			}
			return
		}
	}
}

func (d *Daemon) handleDaemonStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	schemaVer := migrations.LatestVersion
	if d.db != nil {
		if ver, err := d.db.SchemaVersion(ctx); err == nil && ver > 0 {
			schemaVer = ver
		}
	}
	ws := d.collectWorkStats(ctx)
	return rpcv1.DaemonStatusResult{
		PID:               os.Getpid(),
		SchemaVersion:     schemaVer,
		Draining:          d.draining.Load() || d.handoffDraining.Load(),
		ActiveTasks:       ws.activeAITasks(),
		ActiveLeases:      ws.feedLeases,
		DataDir:           d.cfg.DataDir,
		Version:           effectiveDaemonVersion(),
		BinaryHash:        d.binaryHash,
		Role:              d.cfg.Role,
		ActiveChatTurns:   ws.chatTurns,
		ActiveSubagents:   ws.subagents,
		ActiveOrchWorkers: ws.orchWorkers,
		PendingPrompts:    ws.prompts,
		ActiveFeedWorkers: ws.feedWorkers,
		ActiveFeedLeases:  ws.feedLeases,
		AttachedClients:   int(d.attachedClients.Load()),
	}, nil
}

func (d *Daemon) handleDaemonDrain(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.DaemonDrainParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	timeout := 5 * time.Second
	if params.TimeoutMs > 0 {
		timeout = time.Duration(params.TimeoutMs) * time.Millisecond
	}
	mode := strings.ToLower(strings.TrimSpace(params.Mode))
	isForce := params.Force || mode == "force"
	isHandoff := mode == "handoff" && !isForce
	if !isForce {
		ws := d.collectWorkStats(ctx)
		if ws.activeAITasks() > 0 {
			if isHandoff {
				return d.beginHandoffDrain(ctx, ws)
			}
			if !params.Wait || timeout <= 0 {
				return rpcv1.DaemonDrainResult{
					DrainedCleanly:    false,
					Busy:              true,
					ActiveChatTurns:   ws.chatTurns,
					ActiveOrchWorkers: ws.orchWorkers,
					PendingPrompts:    ws.prompts,
					Message:           "daemon has active AI work; retry later or use force drain",
				}, nil
			}
			waitCtx, waitCancel := context.WithTimeout(ctx, timeout)
			defer waitCancel()
			ticker := time.NewTicker(25 * time.Millisecond)
			defer ticker.Stop()
			for ws.activeAITasks() > 0 {
				select {
				case <-waitCtx.Done():
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return rpcv1.DaemonDrainResult{
						DrainedCleanly:    false,
						Busy:              true,
						ActiveChatTurns:   ws.chatTurns,
						ActiveOrchWorkers: ws.orchWorkers,
						PendingPrompts:    ws.prompts,
						Message:           "timed out waiting for active AI work to finish",
					}, nil
				case <-ticker.C:
					ws = d.collectWorkStats(waitCtx)
				}
			}
		}
	}

	d.draining.Store(true)
	d.closeLazyServices()
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	rep := rpcv1.DaemonDrainResult{DrainedCleanly: true}
	if d.db != nil {
		if _, err := d.db.CheckpointTruncate(dctx); err != nil && !errors.Is(err, store.ErrClosed) {
			return rep, err
		}
		if err := d.db.ReleaseWriterLock(); err != nil {
			return rep, err
		}
	}
	rep.WriterLockReleased = true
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

func (d *Daemon) handleEventNotify(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		Source      string          `json:"source"`
		EventType   string          `json:"event_type"`
		PayloadJSON string          `json:"payload_json,omitempty"`
		Payload     json.RawMessage `json:"payload,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.EventType) == "" {
		return nil, invalidParamsErr(errors.New("event_type is required"))
	}
	src := strings.TrimSpace(params.Source)
	if src == "" {
		src = "neowarpd"
	}
	payloadJSON := strings.TrimSpace(params.PayloadJSON)
	if payloadJSON == "" && len(params.Payload) > 0 {
		payloadJSON = string(params.Payload)
	}
	if payloadJSON == "" {
		payloadJSON = "{}"
	}

	eventType := params.EventType
	redacted := false
	if d.redactor != nil {
		redRes, err := d.redactor.RedactEventPayload(
			ctx, eventType, map[string]string{"source": src}, []byte(payloadJSON),
		)
		if err != nil {
			return nil, fmt.Errorf("redact event payload: %w", err)
		}
		if d.redactAudit != nil {
			d.redactAudit.Record(redRes.Stats)
		}
		eventType = redRes.EventType
		if s, ok := redRes.Fields["source"]; ok {
			src = s
		}
		safe := strings.TrimSpace(string(redRes.PayloadJSON))
		if safe == "" {
			safe = "{}"
		} else if !json.Valid([]byte(safe)) {
			wrapped, merr := json.Marshal(map[string]string{"raw": safe})
			if merr != nil {
				return nil, fmt.Errorf("marshal redacted payload: %w", merr)
			}
			safe = string(wrapped)
		}
		payloadJSON = safe
		redacted = true
	}

	d.logger.Info("event notified", "source", src, "event_type", eventType, "payload", payloadJSON)
	var seq uint64
	if d.server != nil {
		seq, _ = d.server.PublishEvent(eventTopicForNotify(eventType, src), eventType, json.RawMessage(payloadJSON))
	}
	return map[string]any{
		"ok":           true,
		"seq":          seq,
		"source":       src,
		"event_type":   eventType,
		"payload_json": payloadJSON,
		"redacted":     redacted,
	}, nil
}

func (d *Daemon) handleApprovalList(_ context.Context, _ json.RawMessage) (any, error) {
	return map[string]any{
		"approvals": d.policy.PendingApprovals(),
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
		grant, err := d.policy.Approve(params.RequestID, policy.ApproveOptions{
			ApprovedBy: params.Actor,
			SingleUse:  params.SingleUse,
			Note:       params.Note,
		})
		if err != nil {
			return nil, mapPolicyError(err)
		}
		return map[string]any{"status": "approved", "grant": grant}, nil
	case "deny", "denied", "reject", "rejected":
		if err := d.policy.Deny(params.RequestID, params.Actor, params.Note); err != nil {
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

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
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/botplugins"
	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/bots/relay"
	botsservice "github.com/Rycen7822/NeoWarp/core/bots/service"
	"github.com/Rycen7822/NeoWarp/core/channels"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/extplugin"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	"github.com/Rycen7822/NeoWarp/core/mcpserver"
	"github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/redact"
	"github.com/Rycen7822/NeoWarp/platform/store"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/agenthost"
	"github.com/Rycen7822/NeoWarp/runtime/edge"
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
	ShowVersion  bool
	Stdio        bool
	Pipe         string
	Socket       string
	DataDir      string
	Role         string
	EdgeEndpoint string
	IdleTimeout  time.Duration
	KeepAlive    bool
	Check        bool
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
	RedactConfig        redact.Config
	Redactor            *redact.Pipeline
	StoreOptions        store.OpenOptions
	RepoRoot            string
	OnReady             func(d *Daemon)
	UIExecutor          control.UIActionExecutor
	AutoApproveUI       func() bool
	CatalogProbe        catalog.Probe
	RelayConfig         *relay.RelayConfig
	RevertProvider      func(ctx context.Context, rec checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error)
	EnableLiveAdapters  bool
	AdapterFactory      func(providerKind string) (adapters.Adapter, error)
	AgentHost           *agenthost.Manager
	EdgeHost            *edge.Manager
	EdgeGateway         *rpcv1.EdgeGatewayConfig
	ChannelSecretSealer channels.Sealer
	OnReloadConfigHooks []func(dataDir string) (string, int, error)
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
	channelRelayEP        ipc.Endpoint
	releasePrimaryLock    func()
	closePrimaryListener  func()
	releasePrimaryHandoff func(string)
	updateLeaseDraining   func(ipc.Endpoint)
	attachedClients       atomic.Int64
	idleMu                sync.Mutex
	idleTimer             *time.Timer
	idleGen               uint64
	shrinkTimer           *time.Timer
	shrinkGen             uint64
	dbMaintDone           atomic.Bool
	closed                bool
	svcMu                 sync.Mutex
	svcDraining           bool
	lazyDB                *sql.DB
	roDB                  *sql.DB
	chatSvc               *chat.Service
	botsSvc               *botsservice.Service
	projectsSvc           *projects.Service
	livestreamReg         *livestream.Registry
	channelsRT            *channelsRuntime
	factoryRT             *factoryRuntime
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
	botPluginsMu          sync.Mutex
	botPluginsApplyMu     sync.Mutex
	botPlugins            *botplugins.Host
	botPluginBridge       *botplugins.StdioHTTPBridge
	mcpSrv                *mcpserver.Server
	receipts              *controlspec.MemoryReceiptStore
	controlMu             sync.Mutex
	externalToken         string
	consumedApprovals     map[string]struct{}
	collabRelay           botRelayGuard
	reloadHooksMu         sync.RWMutex
	onReloadConfigHooks   []func(dataDir string) (string, int, error)
	edgeMu                sync.Mutex
	edgeOverride          *rpcv1.EdgeGatewayConfig
	edgeClient            *ipc.Client
	edgeClientEP          ipc.Endpoint
	edgeMgr               *edge.Manager
	ownsEdgeMgr           bool
	selfEndpointAddr      string
	agentMgr              *agenthost.Manager
	ownsAgentMgr          bool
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

	redactor := opts.Redactor
	if redactor == nil {
		redactor, err = redact.NewPipeline(opts.RedactConfig)
		if err != nil {
			return nil, fmt.Errorf("init redactor: %w", err)
		}
	}
	pol, err := policy.NewEngine(policy.DefaultEngineConfig())
	if err != nil {
		return nil, fmt.Errorf("init policy engine: %w", err)
	}

	sOpts := opts.StoreOptions
	if strings.TrimSpace(sOpts.Path) == "" {
		sOpts.Path = filepath.Join(dataDir, defaultDBFilename)
	}
	absDBPath, err := filepath.Abs(sOpts.Path)
	if err != nil {
		return nil, fmt.Errorf("resolve sqlite path %s: %w", sOpts.Path, err)
	}
	var db *store.Store
	if cfg.Role != RoleTools {
		db, err = store.Open(ctx, sOpts)
		if err != nil {
			return nil, fmt.Errorf("open sqlite store %s: %w", sOpts.Path, err)
		}
		absDBPath = db.Path()
	}

	var selfAddr string
	if !cfg.Stdio {
		if ep, epErr := resolveEndpoint(cfg, dataDir); epErr == nil {
			selfAddr = strings.TrimSpace(ep.Address)
		}
	}

	var edgeOverride *rpcv1.EdgeGatewayConfig
	if opts.EdgeGateway != nil {
		norm, normErr := normalizeEdgeGatewayConfig(*opts.EdgeGateway)
		if normErr != nil {
			if db != nil {
				_ = db.Close()
			}
			return nil, normErr
		}
		edgeOverride = &norm
	}

	var agentMgr *agenthost.Manager
	ownsAgentMgr := false
	if opts.AgentHost != nil {
		agentMgr = opts.AgentHost
	} else if cfg.Role != RoleTools && opts.AdapterFactory == nil && opts.EnableLiveAdapters {
		agentMgr = agenthost.NewManager(agenthost.ManagerConfig{DataDir: dataDir})
		ownsAgentMgr = true
	}

	var edgeMgr *edge.Manager
	ownsEdgeMgr := false
	if opts.EdgeHost != nil {
		edgeMgr = opts.EdgeHost
	} else if cfg.Role != RoleTools && edgeOverride == nil && opts.AdapterFactory == nil && opts.EnableLiveAdapters {
		edgeMgr = edge.NewManager(edge.ManagerConfig{DataDir: dataDir})
		ownsEdgeMgr = true
	}

	d := &Daemon{
		cfg:                 cfg,
		opts:                opts,
		logger:              logger,
		binaryHash:          executableSHA256(),
		dbPath:              absDBPath,
		db:                  db,
		redactor:            redactor,
		redactAudit:         redact.NewAuditAggregator(),
		policy:              pol,
		serveCtx:            ctx,
		cancelFn:            cancel,
		connFeedLeases:      make(map[*ipc.Conn]map[connFeedLease]struct{}),
		connChatSubs:        make(map[*ipc.Conn]map[string]func()),
		onReloadConfigHooks: slices.Clone(opts.OnReloadConfigHooks),
		edgeOverride:        edgeOverride,
		edgeMgr:             edgeMgr,
		ownsEdgeMgr:         ownsEdgeMgr,
		selfEndpointAddr:    selfAddr,
		agentMgr:            agentMgr,
		ownsAgentMgr:        ownsAgentMgr,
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
			if n == 0 {
				d.scheduleDBShrink(5 * time.Second)
			}
		},
		OnDisconnect: d.onClientDisconnect,
	})
	d.initControlPlane(ctx)
	d.registerMethods()
	if d.cfg.Role != RoleTools && !d.botsSuspended.Load() && d.hasEnabledPersistedSchedules(ctx) {
		_, _ = d.ensureBotsService(ctx)
	}
	if d.cfg.Role != RoleTools && d.hasPendingAgentHandoff() {
		_, _ = d.ensureChatService(ctx)
	}
	if d.cfg.Role != RoleTools {
		d.startEnabledChannels(ctx)
		d.startEnabledFactory(ctx)
		go d.reconcileBotPluginsOnStartup(ctx)
	}
	d.refreshIdleTimer()
	return d, nil
}

func (d *Daemon) hasPendingAgentHandoff() bool {
	if d == nil || d.agentMgr == nil || strings.TrimSpace(d.cfg.DataDir) == "" {
		return false
	}
	manifestPath := filepath.Join(d.cfg.DataDir, "run", "agent-handoff.json")
	if info, err := os.Stat(manifestPath); err == nil && !info.IsDir() {
		return true
	}
	return len(ipc.ListLiveHostLeases(d.cfg.DataDir, "agent")) > 0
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

func (d *Daemon) scheduleDBShrink(delay time.Duration) {
	if d == nil || d.db == nil || d.draining.Load() {
		return
	}
	if delay <= 0 {
		delay = 5 * time.Second
	}
	d.idleMu.Lock()
	if d.closed {
		d.idleMu.Unlock()
		return
	}
	d.shrinkGen++
	gen := d.shrinkGen
	if d.shrinkTimer != nil {
		d.shrinkTimer.Stop()
	}
	d.shrinkTimer = time.AfterFunc(delay, func() {
		d.idleMu.Lock()
		if d.closed || d.shrinkGen != gen {
			d.idleMu.Unlock()
			return
		}
		d.shrinkTimer = nil
		d.idleMu.Unlock()
		if d.draining.Load() || d.db == nil {
			return
		}
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		busy := d.hasActiveBackgroundWork(sctx)
		if busy {
			_, _ = d.db.CheckpointPassive(sctx)
		} else if d.cfg.Role != RoleTools && d.dbMaintDone.CompareAndSwap(false, true) {
			if wdb, werr := d.db.WriterDB(); werr == nil && wdb != nil {
				mctx, mcancel := context.WithTimeout(context.Background(), 15*time.Second)
				if _, merr := chat.RunIdleDBMaintenance(mctx, wdb); merr != nil {
					d.dbMaintDone.Store(false)
				}
				mcancel()
			} else {
				d.dbMaintDone.Store(false)
			}
		}
		_ = d.db.Optimize(sctx)
		_ = d.db.ShrinkMemory(sctx)
		cancel()
		debug.FreeOSMemory()
	})
	d.idleMu.Unlock()
}

func (d *Daemon) stopDBShrinkTimer() {
	if d == nil {
		return
	}
	d.idleMu.Lock()
	d.shrinkGen++
	if d.shrinkTimer != nil {
		d.shrinkTimer.Stop()
		d.shrinkTimer = nil
	}
	d.idleMu.Unlock()
}

func (d *Daemon) onClientDisconnect(conn *ipc.Conn) {
	d.releaseFeedClientsForConn(conn)
	d.releaseChatSubsForConn(conn)
	d.releaseSwarmWatchesForConn(conn)
	d.scheduleDBShrink(10 * time.Second)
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
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	d.shutdownChannels(shutCtx)
	d.drainFactory(shutCtx)
	shutCancel()

	d.svcMu.Lock()
	d.svcDraining = true
	chatSvc := d.chatSvc
	botsSvc := d.botsSvc
	roDB := d.roDB
	d.chatSvc = nil
	d.botsSvc = nil
	d.projectsSvc = nil
	d.lazyDB = nil
	d.roDB = nil
	d.svcMu.Unlock()

	if chatSvc != nil {
		chatSvc.Close()
	}
	if botsSvc != nil {
		botsSvc.Close()
	}
	d.closeBotPluginBridge()
	if roDB != nil {
		_ = roDB.Close()
	}
	d.closeEdgeClient()
	d.closeSwarmWatchers()
	d.closeFeedSupervisor()
	d.closeLivestreamRegistry()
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
	d.shrinkGen++
	if d.shrinkTimer != nil {
		d.shrinkTimer.Stop()
		d.shrinkTimer = nil
	}
	d.idleMu.Unlock()

	d.closeLazyServices()
	if d.ownsEdgeMgr && d.edgeMgr != nil {
		d.edgeMgr.Close()
	}
	if d.ownsAgentMgr && d.agentMgr != nil {
		d.agentMgr.Close()
	}
	if d.db != nil {
		_ = d.db.Close()
	}
}

func (d *Daemon) ensureLazyDBLocked(ctx context.Context) (*sql.DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.cfg.Role == RoleTools {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: "neowarpd: tools role does not open a SQLite writer",
		}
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

func (d *Daemon) readOnlyDB(ctx context.Context) (*sql.DB, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.draining.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	if d.db != nil {
		rdb, err := d.db.ReaderDB()
		if err != nil {
			if errors.Is(err, store.ErrClosed) {
				return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
			}
			return nil, err
		}
		return rdb, nil
	}
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.svcDraining || d.draining.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	if d.roDB != nil {
		return d.roDB, nil
	}
	path := strings.TrimSpace(d.dbPath)
	if path == "" {
		return nil, os.ErrNotExist
	}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	roDB, err := sql.Open("sqlite", buildReadOnlySQLiteURI(path, 2000))
	if err != nil {
		return nil, err
	}
	roDB.SetMaxOpenConns(2)
	roDB.SetMaxIdleConns(1)
	roDB.SetConnMaxIdleTime(30 * time.Second)
	roDB.SetConnMaxLifetime(0)
	if err := roDB.PingContext(ctx); err != nil {
		_ = roDB.Close()
		return nil, err
	}
	d.roDB = roDB
	return roDB, nil
}

func buildReadOnlySQLiteURI(absPath string, busyTimeoutMs int) string {
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(ON)")
	q.Add("_pragma", "cache_size(-2048)")
	if busyTimeoutMs > 0 {
		q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMs))
	}
	q.Add("_pragma", "temp_store(MEMORY)")
	return (&url.URL{Scheme: "file", Path: slashPath, RawQuery: q.Encode()}).String()
}

func (d *Daemon) registerMethods() {
	d.server.Register(rpcv1.MethodDaemonStatus, d.handleDaemonStatus)
	d.server.Register(rpcv1.MethodDaemonDrain, d.handleDaemonDrain)
	d.server.Register(rpcv1.MethodDaemonShutdown, d.handleDaemonShutdown)
	d.server.Register(rpcv1.MethodDaemonReloadConfig, d.handleDaemonReloadConfig)
	d.server.Register(rpcv1.MethodEventNotify, d.handleEventNotify)
	d.server.Register(rpcv1.MethodEventSubscribe, d.handleEventSubscribe)
	d.server.Register(rpcv1.MethodEventUnsubscribe, d.handleEventUnsubscribe)
	d.server.Register(rpcv1.MethodDesktopRegister, d.handleDesktopRegister)
	d.server.Register(rpcv1.MethodDesktopUnregister, d.handleDesktopUnregister)
	switch d.cfg.Role {
	case RoleTools:
		d.registerBotUIStatelessMethods()
		d.registerFeedMethods()
		d.registerSQLiteMethods()
	case RoleRuntime:
		d.server.Register(rpcv1.MethodApprovalList, d.handleApprovalList)
		d.server.Register(rpcv1.MethodApprovalResolve, d.handleApprovalResolve)
		d.server.Register(rpcv1.MethodDaemonSetEdgeGateway, d.handleDaemonSetEdgeGateway)
		d.server.Register(rpcv1.MethodBotPluginList, d.handleBotPluginList)
		d.server.Register(rpcv1.MethodBotPluginStatus, d.handleBotPluginStatus)
		d.server.Register(rpcv1.MethodBotPluginApply, d.handleBotPluginApply)
		d.registerChatMethods()
		d.registerBotsMethods()
		d.registerProjectsMethods()
		d.registerSQLiteMethods()
		d.registerControlMethods()
		d.registerChannelMethods()
		d.registerFactoryMethods()
	default:
		d.server.Register(rpcv1.MethodApprovalList, d.handleApprovalList)
		d.server.Register(rpcv1.MethodApprovalResolve, d.handleApprovalResolve)
		d.server.Register(rpcv1.MethodDaemonSetEdgeGateway, d.handleDaemonSetEdgeGateway)
		d.server.Register(rpcv1.MethodBotPluginList, d.handleBotPluginList)
		d.server.Register(rpcv1.MethodBotPluginStatus, d.handleBotPluginStatus)
		d.server.Register(rpcv1.MethodBotPluginApply, d.handleBotPluginApply)
		d.registerChatMethods()
		d.registerBotsMethods()
		d.registerBotUIStatelessMethods()
		d.registerProjectsMethods()
		d.registerSQLiteMethods()
		d.registerControlMethods()
		d.registerFeedMethods()
		d.registerChannelMethods()
		d.registerFactoryMethods()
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

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	d.shutdownChannels(shutCtx)
	d.drainFactory(shutCtx)
	shutCancel()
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
	edgeEnabled, edgeMCPURL := d.edgeGatewayStatusSnapshot()
	return rpcv1.DaemonStatusResult{
		PID:                os.Getpid(),
		SchemaVersion:      schemaVer,
		Draining:           d.draining.Load() || d.handoffDraining.Load(),
		ActiveTasks:        ws.activeAITasks(),
		ActiveLeases:       ws.feedLeases,
		DataDir:            d.cfg.DataDir,
		Version:            effectiveDaemonVersion(),
		BinaryHash:         d.binaryHash,
		Role:               d.cfg.Role,
		ActiveChatTurns:    ws.chatTurns,
		ActiveSubagents:    ws.subagents,
		ActiveOrchWorkers:  ws.orchWorkers,
		PendingPrompts:     ws.prompts,
		ActiveFeedWorkers:  ws.feedWorkers,
		ActiveFeedLeases:   ws.feedLeases,
		AttachedClients:    int(d.attachedClients.Load()),
		EdgeGatewayEnabled: edgeEnabled,
		EdgeMCPURL:         edgeMCPURL,
	}, nil
}

// RegisterReloadConfigHook appends an in-process hook invoked by daemon.reload_config.
func (d *Daemon) RegisterReloadConfigHook(fn func(dataDir string) (string, int, error)) {
	if d == nil || fn == nil {
		return
	}
	d.reloadHooksMu.Lock()
	d.onReloadConfigHooks = append(d.onReloadConfigHooks, fn)
	d.reloadHooksMu.Unlock()
}

func (d *Daemon) initDeclarativeOverlays() {
	if d == nil {
		return
	}
	if _, err := acp.SetOverlayDir(d.cfg.DataDir); err != nil && d.logger != nil {
		d.logger.Warn("load acp registry overlays", "err", err)
	}
	if _, err := extplugin.SetPluginDir(d.cfg.DataDir); err != nil && d.logger != nil {
		d.logger.Warn("load extplugin adapters", "err", err)
	}
	if err := home.SetOverlayDataDir(d.cfg.DataDir); err != nil && d.logger != nil {
		d.logger.Warn("load bots home overlays", "err", err)
	}
	d.RegisterReloadConfigHook(func(_ string) (string, int, error) {
		n, err := acp.ReloadRegistryOverlays()
		return "acp-registry", n, err
	})
	d.RegisterReloadConfigHook(func(_ string) (string, int, error) {
		n, err := extplugin.Reload()
		return "extplugin", n, err
	})
	d.RegisterReloadConfigHook(func(_ string) (string, int, error) {
		err := home.ReloadOverrides()
		return "bots-home", len(home.BuiltinWarehouseTemplates()), err
	})
	d.RegisterReloadConfigHook(func(dataDir string) (string, int, error) {
		return d.reloadChannelManifests(dataDir)
	})
	d.RegisterReloadConfigHook(func(dataDir string) (string, int, error) {
		return d.reloadBotPluginManifests(dataDir)
	})
	d.RegisterReloadConfigHook(func(dataDir string) (string, int, error) {
		return d.reloadFactoryConfig(dataDir)
	})
	d.RegisterReloadConfigHook(func(_ string) (string, int, error) {
		if d.agentMgr == nil {
			return "agent-host", 0, nil
		}
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		results, err := d.agentMgr.ReloadConfig(rctx)
		return "agent-host", len(results), err
	})
}

func (d *Daemon) handleDaemonReloadConfig(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.DaemonReloadConfigParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	if d.draining.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	fs, err := config.NewFileStore(d.cfg.DataDir)
	if err != nil {
		return nil, err
	}
	res := rpcv1.DaemonReloadConfigResult{OK: true}
	settings, lerr := fs.Load(ctx)
	if lerr != nil {
		if errors.Is(lerr, config.ErrCorruptFile) {
			res.Errors = append(res.Errors, lerr.Error())
		} else {
			return nil, lerr
		}
	}

	pluginEnabled := settings.AgentSelfControlPluginEnabled
	externalEnabled := settings.EffectiveAgentSelfControlExternalClients()
	autoApprove := settings.BotsAutoApproveUIActions
	d.autoApproveUI.Store(autoApprove)
	d.updateLivestreamPolicy(settings)
	if d.mcpSrv != nil {
		d.controlMu.Lock()
		d.mcpSrv.SetPolicy(pluginEnabled, externalEnabled)
		if !pluginEnabled || !externalEnabled {
			d.externalToken = ""
		}
		d.controlMu.Unlock()
		d.syncExternalEdgePolicy(ctx, pluginEnabled, externalEnabled)
	}
	res.PluginEnabled = pluginEnabled
	res.ExternalClientsEnabled = externalEnabled
	res.BotsAutoApproveUI = autoApprove

	d.reloadHooksMu.RLock()
	hooks := slices.Clone(d.onReloadConfigHooks)
	d.reloadHooksMu.RUnlock()
	if len(hooks) > 0 {
		res.Hooks = make([]rpcv1.DaemonReloadHookResult, 0, len(hooks))
		for _, fn := range hooks {
			if fn == nil {
				continue
			}
			name, count, herr := fn(d.cfg.DataDir)
			item := rpcv1.DaemonReloadHookResult{Name: strings.TrimSpace(name), Count: count}
			if herr != nil {
				item.Error = herr.Error()
				res.Errors = append(res.Errors, fmt.Sprintf("hook %s: %v", firstNonEmptyStr(item.Name, "unnamed"), herr))
			}
			res.Hooks = append(res.Hooks, item)
		}
	}

	if d.cfg.Role != RoleTools {
		if _, serr := home.InstallSystemSkills(d.cfg.DataDir); serr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("system skills: %v", serr))
		} else if dirs, ferr := home.SystemSkillFolders(d.cfg.DataDir); ferr == nil {
			res.SystemSkillsSynced = len(dirs)
		}
		if !d.botsSuspended.Load() && !d.isHandoffDraining() {
			d.svcMu.Lock()
			botsSvc := d.botsSvc
			d.svcMu.Unlock()
			if botsSvc != nil {
				if rerr := botsSvc.ResumeSchedules(ctx); rerr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("bot schedules: %v", rerr))
				} else {
					res.SchedulesRefreshed = true
				}
			} else if d.hasEnabledPersistedSchedules(ctx) {
				if _, berr := d.ensureBotsService(ctx); berr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("bot schedules: %v", berr))
				} else {
					res.SchedulesRefreshed = true
				}
			}
		}
	}

	res.OK = len(res.Errors) == 0
	if d.server != nil {
		_, _ = d.server.PublishEvent("daemon", "daemon.config_reloaded", res)
	}
	return res, nil
}

type resolvedEdgeConfig struct {
	Enabled        bool
	HasEndpoint    bool
	Endpoint       ipc.Endpoint
	MCPURL         string
	MCPToken       string
	ProxyAuthToken string
}

func normalizeLoopbackMCPURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid edge mcp_url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("edge mcp_url must use http or https scheme")
	}
	if u.User != nil {
		return "", fmt.Errorf("edge mcp_url must not contain credentials")
	}
	host := u.Hostname()
	if host == "" {
		return "", fmt.Errorf("edge mcp_url host is required")
	}
	if !strings.EqualFold(host, "localhost") {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return "", fmt.Errorf("edge mcp_url host %q must be loopback", host)
		}
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/ade/mcp"
	}
	return u.String(), nil
}

func parseExternalEndpoint(kindRaw, addrRaw string) (ipc.Endpoint, error) {
	addr := strings.TrimSpace(addrRaw)
	if addr == "" {
		return ipc.Endpoint{}, errors.New("endpoint address is required")
	}
	kindStr := strings.ToLower(strings.TrimSpace(kindRaw))
	if strings.HasPrefix(addr, "unix:") {
		addr = strings.TrimSpace(strings.TrimPrefix(addr, "unix:"))
		kindStr = string(ipc.TransportUnixSocket)
	} else if strings.HasPrefix(addr, "pipe:") {
		addr = strings.TrimSpace(strings.TrimPrefix(addr, "pipe:"))
		kindStr = string(ipc.TransportNamedPipe)
	}
	var kind ipc.TransportKind
	switch kindStr {
	case string(ipc.TransportNamedPipe), "pipe":
		kind = ipc.TransportNamedPipe
	case string(ipc.TransportUnixSocket), "socket":
		kind = ipc.TransportUnixSocket
	case "":
		switch {
		case strings.HasPrefix(addr, `\\.\pipe\`):
			kind = ipc.TransportNamedPipe
		case strings.HasPrefix(addr, "/") || strings.HasSuffix(addr, ".sock"):
			kind = ipc.TransportUnixSocket
		case runtime.GOOS == "windows":
			kind = ipc.TransportNamedPipe
		default:
			kind = ipc.TransportUnixSocket
		}
	default:
		return ipc.Endpoint{}, fmt.Errorf("unsupported endpoint kind %q", kindRaw)
	}
	return ipc.Endpoint{Kind: kind, Address: addr}, nil
}

func normalizeEdgeGatewayConfig(in rpcv1.EdgeGatewayConfig) (rpcv1.EdgeGatewayConfig, error) {
	out := rpcv1.EdgeGatewayConfig{
		Enabled:         in.Enabled,
		EndpointKind:    strings.TrimSpace(in.EndpointKind),
		EndpointAddress: strings.TrimSpace(in.EndpointAddress),
		MCPToken:        strings.TrimSpace(in.MCPToken),
		ProxyAuthToken:  strings.TrimSpace(in.ProxyAuthToken),
	}
	if strings.TrimSpace(in.MCPURL) != "" {
		normURL, err := normalizeLoopbackMCPURL(in.MCPURL)
		if err != nil {
			return rpcv1.EdgeGatewayConfig{}, err
		}
		out.MCPURL = normURL
	}
	if out.EndpointAddress != "" {
		ep, err := parseExternalEndpoint(out.EndpointKind, out.EndpointAddress)
		if err != nil {
			return rpcv1.EdgeGatewayConfig{}, err
		}
		out.EndpointKind = string(ep.Kind)
		out.EndpointAddress = ep.Address
	}
	if !out.Enabled && (out.MCPURL != "" || out.EndpointAddress != "") {
		out.Enabled = true
	}
	return out, nil
}

func (d *Daemon) handleDaemonSetEdgeGateway(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.DaemonSetEdgeGatewayParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	if params.Clear {
		d.edgeMu.Lock()
		d.edgeOverride = nil
		d.edgeMu.Unlock()
		d.closeEdgeClient()
		return rpcv1.DaemonSetEdgeGatewayResult{OK: true, Enabled: false}, nil
	}
	if !params.Enabled && strings.TrimSpace(params.MCPURL) == "" && strings.TrimSpace(params.EndpointAddress) == "" {
		disabled := rpcv1.EdgeGatewayConfig{Enabled: false}
		d.edgeMu.Lock()
		d.edgeOverride = &disabled
		d.edgeMu.Unlock()
		d.closeEdgeClient()
		return rpcv1.DaemonSetEdgeGatewayResult{OK: true, Enabled: false}, nil
	}
	norm, err := normalizeEdgeGatewayConfig(params.EdgeGatewayConfig)
	if err != nil {
		return nil, invalidParamsErr(err)
	}
	d.edgeMu.Lock()
	d.edgeOverride = &norm
	oldClient := d.edgeClient
	d.edgeClient = nil
	d.edgeClientEP = ipc.Endpoint{}
	d.edgeMu.Unlock()
	if oldClient != nil {
		_ = oldClient.Close()
	}
	return rpcv1.DaemonSetEdgeGatewayResult{
		OK:              true,
		Enabled:         norm.Enabled,
		EndpointKind:    norm.EndpointKind,
		EndpointAddress: norm.EndpointAddress,
		MCPURL:          norm.MCPURL,
		HasMCPToken:     norm.MCPToken != "",
	}, nil
}

func (d *Daemon) isSelfEndpoint(addr string) bool {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" || d.selfEndpointAddr == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(trimmed, d.selfEndpointAddr)
	}
	return trimmed == d.selfEndpointAddr
}

func (d *Daemon) findLiveLeaseEndpoint(role string) (ipc.Endpoint, bool) {
	if strings.TrimSpace(d.cfg.DataDir) == "" {
		return ipc.Endpoint{}, false
	}
	if strings.EqualFold(strings.TrimSpace(role), leaseRoleForDaemonRole(d.cfg.Role)) {
		return ipc.Endpoint{}, false
	}
	leases := ipc.ListLiveHostLeases(d.cfg.DataDir, role)
	for i := len(leases) - 1; i >= 0; i-- {
		l := leases[i]
		if l.Draining || strings.TrimSpace(l.EndpointAddress) == "" {
			continue
		}
		if d.isSelfEndpoint(l.EndpointAddress) {
			continue
		}
		if ep, err := parseExternalEndpoint(l.EndpointKind, l.EndpointAddress); err == nil {
			return ep, true
		}
	}
	return ipc.Endpoint{}, false
}

func (d *Daemon) resolveEdgeConfig() resolvedEdgeConfig {
	d.edgeMu.Lock()
	var override *rpcv1.EdgeGatewayConfig
	if d.edgeOverride != nil {
		cp := *d.edgeOverride
		override = &cp
	}
	d.edgeMu.Unlock()

	if override != nil {
		if !override.Enabled {
			return resolvedEdgeConfig{Enabled: false}
		}
		out := resolvedEdgeConfig{
			Enabled:        true,
			MCPURL:         override.MCPURL,
			MCPToken:       override.MCPToken,
			ProxyAuthToken: override.ProxyAuthToken,
		}
		if override.EndpointAddress != "" && !d.isSelfEndpoint(override.EndpointAddress) {
			if ep, err := parseExternalEndpoint(override.EndpointKind, override.EndpointAddress); err == nil {
				out.Endpoint = ep
				out.HasEndpoint = true
			}
		}
		if !out.HasEndpoint {
			if ep, ok := d.findLiveLeaseEndpoint("edge"); ok {
				out.Endpoint = ep
				out.HasEndpoint = true
			}
		}
		if out.ProxyAuthToken == "" {
			out.ProxyAuthToken = strings.TrimSpace(os.Getenv("NEOWARP_EDGE_PROXY_TOKEN"))
		}
		return out
	}

	var out resolvedEdgeConfig
	if rawURL := strings.TrimSpace(os.Getenv("NEOWARP_EDGE_MCP_URL")); rawURL != "" {
		if norm, err := normalizeLoopbackMCPURL(rawURL); err == nil && norm != "" {
			out.MCPURL = norm
			out.Enabled = true
		}
	}
	out.MCPToken = strings.TrimSpace(os.Getenv("NEOWARP_EDGE_MCP_TOKEN"))
	out.ProxyAuthToken = strings.TrimSpace(os.Getenv("NEOWARP_EDGE_PROXY_TOKEN"))

	rawEP := firstNonEmptyStr(d.cfg.EdgeEndpoint, os.Getenv("NEOWARP_EDGE_ENDPOINT"))
	if rawEP != "" && !d.isSelfEndpoint(rawEP) {
		if ep, err := parseExternalEndpoint("", rawEP); err == nil {
			out.Endpoint = ep
			out.HasEndpoint = true
			out.Enabled = true
		}
	}
	if !out.HasEndpoint {
		if ep, ok := d.findLiveLeaseEndpoint("edge"); ok {
			out.Endpoint = ep
			out.HasEndpoint = true
			out.Enabled = true
		} else if d.edgeMgr != nil && d.edgeMgr.Connected() {
			if ep, err := d.edgeMgr.DefaultEndpoint(); err == nil &&
				strings.TrimSpace(ep.Address) != "" && !d.isSelfEndpoint(ep.Address) {
				out.Endpoint = ep
				out.HasEndpoint = true
				out.Enabled = true
			}
		}
	}
	return out
}

func (d *Daemon) ensureExternalEdgeConfig(ctx context.Context) resolvedEdgeConfig {
	cfg := d.resolveEdgeConfig()
	if cfg.Enabled {
		return cfg
	}
	d.edgeMu.Lock()
	explicitDisabled := d.edgeOverride != nil && !d.edgeOverride.Enabled
	d.edgeMu.Unlock()
	if explicitDisabled || d.draining.Load() || d.edgeMgr == nil || !d.edgeMgr.Available() {
		return cfg
	}

	parent := ctx
	if parent == nil {
		parent = context.Background()
	}
	spawnCtx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	cli, err := d.edgeMgr.EnsureConnected(spawnCtx)
	if err != nil || cli == nil {
		if d.logger != nil && err != nil {
			d.logger.Warn("lazy start neowarp-edge for stable ADE MCP failed", "err", err)
		}
		return cfg
	}
	ep := cli.Endpoint()
	if strings.TrimSpace(ep.Address) == "" || d.isSelfEndpoint(ep.Address) {
		return cfg
	}
	if d.mcpSrv != nil {
		pluginEnabled, externalEnabled := d.mcpSrv.Policy()
		syncCtx, syncCancel := context.WithTimeout(spawnCtx, 1500*time.Millisecond)
		_ = d.callExternalIPC(syncCtx, ep, rpcv1.MethodEdgeMCPConfigure, map[string]any{
			"plugin_enabled":           pluginEnabled,
			"external_clients_enabled": externalEnabled,
			"ensure_listening":         true,
		}, nil)
		syncCancel()
	}
	return resolvedEdgeConfig{
		Enabled:        true,
		HasEndpoint:    true,
		Endpoint:       ep,
		ProxyAuthToken: strings.TrimSpace(os.Getenv("NEOWARP_EDGE_PROXY_TOKEN")),
	}
}

func (d *Daemon) resolveBotToolsRelayOrigin(ctx context.Context, localOrigin string) string {
	cleanLocal := strings.TrimRight(strings.TrimSpace(localOrigin), "/")
	if d == nil || cleanLocal == "" {
		return cleanLocal
	}
	cfg := d.ensureExternalEdgeConfig(ctx)
	if !cfg.Enabled || !cfg.HasEndpoint {
		return cleanLocal
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var res rpcv1.EdgeMCPConfigureResult
	if err := d.callExternalIPC(cctx, cfg.Endpoint, rpcv1.MethodEdgeMCPConfigure, map[string]any{
		"bot_tools_upstream": cleanLocal,
		"ensure_listening":   true,
	}, &res); err == nil {
		if edgeOrigin := strings.TrimRight(strings.TrimSpace(res.Origin), "/"); edgeOrigin != "" {
			return edgeOrigin
		}
	}
	return cleanLocal
}

func (d *Daemon) resolveToolsOrEdgeEndpoint() (ipc.Endpoint, string, bool) {
	cfg := d.resolveEdgeConfig()
	if cfg.Enabled && cfg.HasEndpoint {
		return cfg.Endpoint, "edge", true
	}
	if d.cfg.Role == RoleRuntime {
		if ep, ok := d.findLiveLeaseEndpoint("tools"); ok {
			return ep, "tools", true
		}
	}
	return ipc.Endpoint{}, "", false
}

func (d *Daemon) edgeGatewayStatusSnapshot() (bool, string) {
	cfg := d.resolveEdgeConfig()
	if !cfg.Enabled {
		return false, ""
	}
	return true, cfg.MCPURL
}

func (d *Daemon) closeEdgeClient() {
	d.edgeMu.Lock()
	cli := d.edgeClient
	d.edgeClient = nil
	d.edgeClientEP = ipc.Endpoint{}
	d.edgeMu.Unlock()
	if cli != nil {
		_ = cli.Close()
	}
}

func (d *Daemon) getOrDialExternalClient(ctx context.Context, ep ipc.Endpoint) (*ipc.Client, error) {
	d.edgeMu.Lock()
	if d.edgeClient != nil && !d.edgeClient.Closed() && d.edgeClientEP == ep {
		cli := d.edgeClient
		d.edgeMu.Unlock()
		return cli, nil
	}
	old := d.edgeClient
	d.edgeClient = nil
	d.edgeClientEP = ipc.Endpoint{}
	d.edgeMu.Unlock()
	if old != nil {
		_ = old.Close()
	}

	dialCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	cli, err := ipc.Dial(dialCtx, ep, ipc.ClientConfig{})
	if err != nil {
		return nil, err
	}
	if _, herr := cli.Hello(dialCtx, "neowarpd", effectiveDaemonVersion()); herr != nil {
		_ = cli.Close()
		return nil, herr
	}

	d.edgeMu.Lock()
	if d.edgeClient != nil && !d.edgeClient.Closed() && d.edgeClientEP == ep {
		existing := d.edgeClient
		d.edgeMu.Unlock()
		_ = cli.Close()
		return existing, nil
	}
	prev := d.edgeClient
	d.edgeClient = cli
	d.edgeClientEP = ep
	d.edgeMu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
	return cli, nil
}

func (d *Daemon) callExternalIPC(ctx context.Context, ep ipc.Endpoint, method string, params, out any) error {
	cli, err := d.getOrDialExternalClient(ctx, ep)
	if err != nil {
		return err
	}
	err = cli.Call(ctx, method, params, out)
	if err != nil {
		var re *rpcv1.Error
		if !errors.As(err, &re) {
			d.edgeMu.Lock()
			if d.edgeClient == cli {
				d.edgeClient = nil
				d.edgeClientEP = ipc.Endpoint{}
			}
			d.edgeMu.Unlock()
			_ = cli.Close()
		}
	}
	return err
}

func (d *Daemon) syncExternalEdgePolicy(ctx context.Context, pluginEnabled, externalEnabled bool) {
	cfg := d.resolveEdgeConfig()
	if !cfg.Enabled || !cfg.HasEndpoint {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_ = d.callExternalIPC(cctx, cfg.Endpoint, "edge.mcp.configure", map[string]any{
		"plugin_enabled":           pluginEnabled,
		"external_clients_enabled": externalEnabled,
	}, nil)
}

func (d *Daemon) revokeExternalEdgeSession(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	cfg := d.resolveEdgeConfig()
	if !cfg.Enabled || !cfg.HasEndpoint {
		return
	}
	go func(ep ipc.Endpoint, id string) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_ = d.callExternalIPC(ctx, ep, "edge.mcp.revoke_session", map[string]any{"session_id": id}, nil)
	}(cfg.Endpoint, sid)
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
		d.svcMu.Lock()
		chatSvc := d.chatSvc
		d.svcMu.Unlock()
		ws := d.collectWorkStats(ctx)
		pendingPolicyApprovals := 0
		if d.policy != nil {
			pendingPolicyApprovals = len(d.policy.PendingApprovals())
		}
		if ws.activeAITasks() > 0 {
			if isHandoff {
				canFastDetach := ws.orchWorkers == 0 && pendingPolicyApprovals == 0 &&
					chatSvc != nil && chatSvc.HasHostedSessions() && chatSvc.AllActiveSessionsHosted()
				if !canFastDetach {
					return d.beginHandoffDrain(ctx, ws)
				}
				d.draining.Store(true)
				if _, derr := chatSvc.DetachHostedSessionsForHotSwap(ctx); derr != nil && d.logger != nil {
					d.logger.Warn("detach hosted sessions on handoff drain", "err", derr)
				}
			} else {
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
		} else if chatSvc != nil && chatSvc.HasHostedSessions() {
			d.draining.Store(true)
			if _, derr := chatSvc.DetachHostedSessionsForHotSwap(ctx); derr != nil && d.logger != nil {
				d.logger.Warn("detach warm idle hosted sessions on drain", "err", derr)
			}
		}
	}

	d.draining.Store(true)
	d.stopDBShrinkTimer()
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	d.shutdownChannels(dctx)
	d.drainFactory(dctx)
	d.closeLazyServices()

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

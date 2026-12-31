// Command neowarp-plugin-factory runs the standalone NeoWarp Software Factory plugin
// speaking factory.v1 bidirectional JSON-RPC 2.0 over stdio.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/control"
	"github.com/Rycen7822/NeoWarp/plugins/factory/engine"
	"github.com/Rycen7822/NeoWarp/plugins/factory/handoff"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/policy"
	"github.com/Rycen7822/NeoWarp/plugins/factory/prwatch"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/safeoutputs"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/triggers"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

const (
	// PluginID is the canonical manifest identifier for the Factory plugin.
	PluginID = "factory"
	// PluginVersion is the semantic version reported during factory.initialize.
	PluginVersion = "0.1.0"
)

// Plugin owns the SQLite store, controller boot lease, policy/hook servers, engine, and RPC dispatch.
type Plugin struct {
	peer        *wire.Peer
	lifecycleMu sync.Mutex

	mu                           sync.Mutex
	shuttingDown                 bool
	st                           *store.Store
	logs                         *store.LogStore
	cas                          *store.CASStore
	lease                        *control.ControllerLease
	leaseCancel                  context.CancelFunc
	leaseDone                    chan struct{}
	leaseRenewInterval           time.Duration
	runners                      *runnerhost.Manager
	eng                          *engine.Service
	engCtx                       context.Context
	engCancel                    context.CancelCauseFunc
	skillScanner                 *policy.SkillScanner
	signer                       *policy.PromptSigner
	toolInspector                *policy.ToolInspectionManager
	permInspector                *policy.PermissionInspector
	repInspector                 *policy.RepetitionInspector
	hookDispatcher               *policy.HookDispatcher
	hookServer                   *policy.HookServer
	hookEndpointPath             string
	mcpProxy                     *policy.SessionMCPProxy
	controlSrv                   *localControlServer
	publisher                    *safeoutputs.Publisher
	unattendedLimiter            *control.UnattendedWorkLimiter
	brakeCtrl                    *control.AutomaticBrakeController
	rewakeThrottler              *control.IssueRewakeThrottler
	silenceWatchdog              *control.SilenceWatchdogService
	prWatchRepo                  *prwatch.Repository
	triggerDisp                  *triggers.Dispatcher
	dataDir                      string
	strictDurability             bool
	litestreamMode               bool
	safetyPreset                 wire.SafetyPreset
	factorySafetyOverrides       map[string]wire.SafetyPreset
	allowWorkerApprovals         bool
	allowFeishuL3Approval        bool
	defaultMaxConcurrent         int
	defaultMonthlyWeightedTokens int64
	defaultMonthlyTurns          int64
	pricing                      *control.PricingTable
	cleanup                      control.EmergencyStopCleanup
	extensions                   map[string]wire.RequestHandler

	eventSeq   atomic.Int64
	shutdownCh chan struct{}
	stopOnce   sync.Once
}

// NewPlugin allocates a Factory plugin controller ready to attach to a wire.Peer.
func NewPlugin() *Plugin {
	return &Plugin{
		leaseRenewInterval: control.DefaultLeaseRenewInterval,
		runners:            runnerhost.NewManager(runnerhost.ManagerOptions{}),
		skillScanner:       policy.NewSkillScanner(),
		safetyPreset:       wire.SafetyBalanced,
		extensions:         make(map[string]wire.RequestHandler),
		shutdownCh:         make(chan struct{}),
	}
}

// AttachPeer binds the bidirectional stdio JSON-RPC 2.0 peer to the plugin and runner manager.
func (p *Plugin) AttachPeer(peer *wire.Peer) {
	p.mu.Lock()
	p.peer = peer
	runners := p.runners
	p.mu.Unlock()
	if runners != nil {
		runners.SetPeer(peer)
	}
}

// RegisterHandler registers or clears an extension JSON-RPC handler for method.
func (p *Plugin) RegisterHandler(method string, fn wire.RequestHandler) {
	key := strings.TrimSpace(method)
	if key == "" {
		return
	}
	p.mu.Lock()
	if fn == nil {
		delete(p.extensions, key)
	} else {
		p.extensions[key] = fn
	}
	p.mu.Unlock()
}

// SetEmergencyCleanup sets optional out-of-tx teardown callbacks used by EmergencyStop.
func (p *Plugin) SetEmergencyCleanup(cleanup control.EmergencyStopCleanup) {
	p.mu.Lock()
	p.cleanup = cleanup
	p.mu.Unlock()
}

// HandleNotification routes inbound Host-to-Plugin notifications such as host.agent.event.
func (p *Plugin) HandleNotification(_ context.Context, method string, raw json.RawMessage) {
	if method != wire.NotificationHostAgentEvent {
		return
	}
	var ev wire.HostAgentEventNotification
	if err := json.Unmarshal(raw, &ev); err != nil {
		return
	}
	p.mu.Lock()
	runners := p.runners
	p.mu.Unlock()
	if runners != nil {
		runners.HandleHostAgentEvent(ev)
	}
}

// Close drains the engine reconciler, local hook/MCP servers, boot lease, runners, and SQLite store.
func (p *Plugin) Close(ctx context.Context) error {
	return p.closeStore(ctx, false)
}

func (p *Plugin) handleInitialize(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.InitializeParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr("initialize", err)
		}
	}
	if params.ProtocolVersion != 0 && params.ProtocolVersion != wire.ProtocolVersion {
		return nil, &wire.RPCError{
			Code:    wire.ErrCodeInvalidParams,
			Message: fmt.Sprintf("unsupported protocol_version %d (want %d)", params.ProtocolVersion, wire.ProtocolVersion),
		}
	}
	var bootEpoch int64
	if dir := strings.TrimSpace(params.DataDir); dir != "" {
		epoch, err := p.ensureStore(ctx, dir, false, false, 0)
		if err != nil {
			return nil, mapControlError(err)
		}
		bootEpoch = epoch
	}
	return wire.InitializeResult{
		ProtocolVersion: wire.ProtocolVersion,
		PluginID:        PluginID,
		PluginVersion:   PluginVersion,
		Capabilities: wire.Capabilities{
			Blueprints:      true,
			ControlPlane:    true,
			Approvals:       true,
			ExternalRunners: true,
			Benchmarks:      true,
			Backup:          true,
		},
		BootEpoch: bootEpoch,
	}, nil
}

func (p *Plugin) handleConfigure(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.ConfigureParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("configure", err)
	}
	effectiveSafety := wire.TightenSafetyPreset(params.SafetyPreset)
	if !params.Enabled {
		_ = p.closeStore(ctx, false)
		p.mu.Lock()
		p.safetyPreset = effectiveSafety
		p.allowWorkerApprovals = params.AllowWorkerApprovals
		p.allowFeishuL3Approval = params.AllowFeishuL3Approval
		p.mu.Unlock()
		p.emitStatus(wire.StateDisconnected, "factory plugin disabled")
		return wire.ConfigureResult{
			OK:                    true,
			State:                 wire.StateDisconnected,
			EffectiveSafetyPreset: effectiveSafety,
		}, nil
	}

	targetDir := strings.TrimSpace(params.DataDir)
	if targetDir == "" {
		p.mu.Lock()
		targetDir = p.dataDir
		p.mu.Unlock()
	}
	if targetDir == "" {
		return p.configureFail("data_dir is required to enable factory plugin"), nil
	}

	var pricing *control.PricingTable
	if path := strings.TrimSpace(params.PricingTablePath); path != "" {
		tbl, err := control.LoadPricingTable(path)
		if err != nil {
			return p.configureFail(err.Error()), nil
		}
		pricing = tbl
	}

	renewInterval := parseLeaseRenewInterval(params.Settings)
	if _, err := p.ensureStore(ctx, targetDir, params.StrictDurability, params.LitestreamMode, renewInterval); err != nil {
		return p.configureFail(err.Error()), nil
	}

	overrides := make(map[string]wire.SafetyPreset, len(params.FactorySafetyOverrides))
	for k, v := range params.FactorySafetyOverrides {
		overrides[k] = wire.TightenSafetyPreset(effectiveSafety, v)
	}

	p.mu.Lock()
	safetyChanged := p.safetyPreset != effectiveSafety
	p.safetyPreset = effectiveSafety
	p.factorySafetyOverrides = overrides
	p.allowWorkerApprovals = params.AllowWorkerApprovals
	p.allowFeishuL3Approval = params.AllowFeishuL3Approval
	p.defaultMaxConcurrent = params.DefaultMaxConcurrent
	p.defaultMonthlyWeightedTokens = params.DefaultMonthlyWeightedTokens
	p.defaultMonthlyTurns = params.DefaultMonthlyTurns
	p.pricing = pricing
	runners := p.runners
	p.mu.Unlock()

	if err := p.ensureRuntimeServices(effectiveSafety, safetyChanged); err != nil {
		return p.configureFail(err.Error()), nil
	}
	if runners != nil {
		_, _ = runners.DiscoverExternalRunners(targetDir)
	}
	p.ensureEngine(effectiveSafety)

	p.emitStatus(wire.StateConnected, "factory control plane ready")
	return wire.ConfigureResult{
		OK:                    true,
		State:                 wire.StateConnected,
		EffectiveSafetyPreset: effectiveSafety,
	}, nil
}

func (p *Plugin) configureFail(msg string) wire.ConfigureResult {
	p.emitStatus(wire.StateError, msg)
	return wire.ConfigureResult{OK: false, State: wire.StateError, Message: msg}
}

func (p *Plugin) handleShutdown(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.ShutdownParams
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &params)
	}
	drainCtx := ctx
	if params.TimeoutMs > 0 {
		var cancel context.CancelFunc
		drainCtx, cancel = context.WithTimeout(ctx, time.Duration(params.TimeoutMs)*time.Millisecond)
		defer cancel()
	}
	isDrain := strings.EqualFold(strings.TrimSpace(params.Reason), "sxs_drain")
	p.lifecycleMu.Lock()
	p.mu.Lock()
	p.shuttingDown = true
	p.mu.Unlock()
	closeErr := p.closeStoreLocked(drainCtx, isDrain)
	p.lifecycleMu.Unlock()
	p.emitStatus(wire.StateDisconnected, "factory plugin shutdown")
	p.stopOnce.Do(func() {
		close(p.shutdownCh)
	})
	return wire.ShutdownResult{OK: closeErr == nil, Drained: closeErr == nil}, nil
}

func (p *Plugin) ensureStore(
	ctx context.Context,
	rawDataDir string,
	strict, litestream bool,
	renewInterval time.Duration,
) (int64, error) {
	trimmed := strings.TrimSpace(rawDataDir)
	if trimmed == "" {
		return 0, fmt.Errorf("%w: data_dir is required", store.ErrInvalidArgument)
	}
	if store.IsNetworkPathSyntax(trimmed) {
		return 0, fmt.Errorf("%w: remote data_dir %q rejected", store.ErrNetworkFilesystem, trimmed)
	}

	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	p.mu.Lock()
	if p.shuttingDown {
		p.mu.Unlock()
		return 0, store.ErrClosed
	}
	targetInterval := p.leaseRenewInterval
	if renewInterval > 0 {
		targetInterval = renewInterval
	}
	if targetInterval <= 0 {
		targetInterval = control.DefaultLeaseRenewInterval
	}
	if p.st != nil && p.dataDir == trimmed && p.strictDurability == strict && p.litestreamMode == litestream {
		lease := p.lease
		oldInterval := p.leaseRenewInterval
		oldCancel := p.leaseCancel
		oldDone := p.leaseDone
		var epoch int64
		if lease != nil {
			epoch = lease.Epoch()
		}
		p.mu.Unlock()

		if lease != nil && targetInterval != oldInterval {
			if oldCancel != nil {
				oldCancel()
			}
			if oldDone != nil {
				<-oldDone
			}
			leaseCtx, leaseCancel := context.WithCancel(context.Background())
			leaseDone := make(chan struct{})
			go runLeaseRenewLoop(leaseCtx, lease, targetInterval, leaseDone)
			p.mu.Lock()
			p.leaseCancel = leaseCancel
			p.leaseDone = leaseDone
			p.leaseRenewInterval = targetInterval
			p.mu.Unlock()
		}
		return epoch, nil
	}
	p.mu.Unlock()

	if err := p.closeStoreLocked(ctx, false); err != nil {
		return 0, err
	}

	factoryDir := filepath.Join(trimmed, "factory")
	st, err := store.Open(ctx, store.OpenOptions{
		DataDir:          factoryDir,
		StrictDurability: strict,
		LitestreamMode:   litestream,
	})
	if err != nil {
		return 0, err
	}

	lease, err := control.AcquireBootLease(ctx, st, control.LeaseConfig{})
	if err != nil {
		_ = st.Close()
		return 0, err
	}

	logs := store.NewLogStore(st.DataDir())
	cas := store.NewCASStore(st.DataDir())
	leaseCtx, leaseCancel := context.WithCancel(context.Background())
	leaseDone := make(chan struct{})
	go runLeaseRenewLoop(leaseCtx, lease, targetInterval, leaseDone)

	p.mu.Lock()
	p.st = st
	p.logs = logs
	p.cas = cas
	p.lease = lease
	p.leaseCancel = leaseCancel
	p.leaseDone = leaseDone
	p.leaseRenewInterval = targetInterval
	p.unattendedLimiter = control.NewUnattendedWorkLimiter(st, nil)
	p.brakeCtrl = control.NewAutomaticBrakeController(st, nil)
	p.rewakeThrottler = control.NewIssueRewakeThrottler(st, nil)
	p.silenceWatchdog = control.NewSilenceWatchdog(st, control.SilenceWatchdogConfig{}, nil)
	p.prWatchRepo = prwatch.NewRepository(st)
	p.triggerDisp = triggers.NewDispatcher(st, triggers.DispatcherOptions{
		Secrets: p.lookupTriggerSecret,
		Handler: p.handleTriggerDispatch,
	})
	p.dataDir = trimmed
	p.strictDurability = strict
	p.litestreamMode = litestream
	runners := p.runners
	p.mu.Unlock()

	if runners != nil {
		runners.SetStore(st, logs)
	}
	return lease.Epoch(), nil
}

func (p *Plugin) ensureRuntimeServices(effectiveSafety wire.SafetyPreset, safetyChanged bool) error {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	p.mu.Lock()
	if p.shuttingDown || p.st == nil {
		p.mu.Unlock()
		return nil
	}
	st := p.st
	signer := p.signer
	hookSrv := p.hookServer
	mcpProxy := p.mcpProxy
	controlSrv := p.controlSrv
	publisher := p.publisher
	p.mu.Unlock()

	factoryDir := st.DataDir()
	if signer == nil {
		s, err := policy.LoadOrCreatePromptSigner(filepath.Join(factoryDir, "keys"))
		if err != nil {
			s, err = policy.NewEphemeralPromptSigner()
			if err != nil {
				return fmt.Errorf("init prompt signer: %w", err)
			}
		}
		signer = s
	}

	var (
		newToolMgr  *policy.ToolInspectionManager
		newPerm     *policy.PermissionInspector
		newRep      *policy.RepetitionInspector
		newHookDisp *policy.HookDispatcher
		newHookSrv  *policy.HookServer
		newHookFile string
	)
	if hookSrv == nil || safetyChanged {
		newToolMgr, newPerm, newRep = policy.NewDefaultToolInspectionManager(policy.DefaultInspectorConfig{
			SafetyPreset: model.SafetyPreset(effectiveSafety),
			Signer:       signer,
		})
		newHookDisp = policy.NewHookDispatcher(newToolMgr, newRep)
		hs, err := policy.StartHookServer(newHookDisp, policy.HookServerOptions{})
		if err != nil {
			return fmt.Errorf("start policy hook server: %w", err)
		}
		fp, err := writeHookEndpointFile(factoryDir, hs)
		if err != nil {
			_ = hs.Close()
			return fmt.Errorf("write hook endpoint metadata: %w", err)
		}
		newHookSrv = hs
		newHookFile = fp
	}

	if mcpProxy == nil {
		mcpProxy = policy.NewSessionMCPProxy(0)
	}
	if publisher == nil {
		publisher = safeoutputs.NewPublisher(safeoutputs.PublisherConfig{
			SecretLookup: p.lookupHostSecret,
		})
	}
	if controlSrv == nil {
		cs, err := startLocalControlServer(p, factoryDir)
		if err != nil {
			if newHookSrv != nil {
				_ = newHookSrv.Close()
				_ = os.Remove(newHookFile)
			}
			return fmt.Errorf("start local control server: %w", err)
		}
		controlSrv = cs
	}

	var oldHookSrv *policy.HookServer
	p.mu.Lock()
	p.signer = signer
	p.mcpProxy = mcpProxy
	p.publisher = publisher
	p.controlSrv = controlSrv
	if newHookSrv != nil {
		oldHookSrv = p.hookServer
		p.toolInspector = newToolMgr
		p.permInspector = newPerm
		p.repInspector = newRep
		p.hookDispatcher = newHookDisp
		p.hookServer = newHookSrv
		p.hookEndpointPath = newHookFile
	}
	p.mu.Unlock()

	if oldHookSrv != nil {
		_ = oldHookSrv.Close()
	}
	return nil
}

func (p *Plugin) ensureEngine(effectiveSafety wire.SafetyPreset) {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	p.mu.Lock()
	if p.shuttingDown || p.st == nil {
		p.mu.Unlock()
		return
	}
	if p.eng != nil {
		p.mu.Unlock()
		return
	}
	st := p.st
	logs := p.logs
	cas := p.cas
	runners := p.runners
	scanner := p.skillScanner
	bootID := ""
	if p.lease != nil {
		bootID = p.lease.BootID()
	}
	p.mu.Unlock()

	if scanner == nil {
		scanner = policy.NewSkillScanner()
	}
	preset := model.SafetyPreset(effectiveSafety)
	compiler := blueprint.NewCompiler(blueprint.CompileOptions{
		GlobalSafetyPreset: preset,
		StrictImports:      preset == model.SafetyStrict,
		ImportCacheDir:     filepath.Join(st.DataDir(), "imports-cache"),
		SkillScanner:       scanner,
	})
	svc := engine.NewService(engine.ServiceConfig{
		Store:              st,
		Logs:               logs,
		CAS:                cas,
		Runners:            runners,
		Compiler:           compiler,
		GlobalSafetyPreset: preset,
		BootID:             bootID,
		Policy:             &pluginPolicyInspector{plugin: p},
		ChannelNotifier:    &pluginChannelNotifier{plugin: p},
		Handoff:            pluginHandoffBuilder{},
		EventSink:          p.onEngineEvent,
	})
	engCtx, engCancel := context.WithCancelCause(context.Background())

	p.mu.Lock()
	p.eng = svc
	p.engCtx = engCtx
	p.engCancel = engCancel
	p.mu.Unlock()

	_ = svc.Start(engCtx)
}

func (p *Plugin) ensureEngineStarted() (*engine.Service, *wire.RPCError) {
	p.mu.Lock()
	eng := p.eng
	engCtx := p.engCtx
	safety := p.safetyPreset
	st := p.st
	p.mu.Unlock()
	if st == nil {
		return nil, &wire.RPCError{
			Code:    wire.ErrCodeConflict,
			Message: "factory plugin store is not initialized or disabled",
		}
	}
	if eng == nil {
		p.ensureEngine(safety)
		p.mu.Lock()
		eng = p.eng
		engCtx = p.engCtx
		p.mu.Unlock()
	}
	if eng == nil {
		return nil, &wire.RPCError{Code: wire.ErrCodeConflict, Message: "factory engine unavailable"}
	}
	if engCtx == nil {
		engCtx = context.Background()
	}
	_ = eng.Start(engCtx)
	return eng, nil
}

func (p *Plugin) closeStore(ctx context.Context, drain bool) error {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	return p.closeStoreLocked(ctx, drain)
}

func (p *Plugin) closeStoreLocked(ctx context.Context, drain bool) error {
	p.mu.Lock()
	st := p.st
	lease := p.lease
	leaseCancel := p.leaseCancel
	leaseDone := p.leaseDone
	eng := p.eng
	engCancel := p.engCancel
	runners := p.runners
	controlSrv := p.controlSrv
	hookSrv := p.hookServer
	hookPath := p.hookEndpointPath
	mcpProxy := p.mcpProxy
	p.st = nil
	p.logs = nil
	p.cas = nil
	p.lease = nil
	p.leaseCancel = nil
	p.leaseDone = nil
	p.eng = nil
	p.engCtx = nil
	p.engCancel = nil
	p.signer = nil
	p.toolInspector = nil
	p.permInspector = nil
	p.repInspector = nil
	p.hookDispatcher = nil
	p.hookServer = nil
	p.hookEndpointPath = ""
	p.mcpProxy = nil
	p.controlSrv = nil
	p.publisher = nil
	p.unattendedLimiter = nil
	p.brakeCtrl = nil
	p.rewakeThrottler = nil
	p.silenceWatchdog = nil
	p.prWatchRepo = nil
	p.triggerDisp = nil
	p.mu.Unlock()

	var errs []error
	if controlSrv != nil {
		if err := controlSrv.Close(ctxOrBg(ctx)); err != nil {
			errs = append(errs, err)
		}
	}
	if hookPath != "" {
		_ = os.Remove(hookPath)
	}
	if hookSrv != nil {
		if err := hookSrv.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if mcpProxy != nil {
		mcpProxy.Close()
	}
	if engCancel != nil {
		engCancel(runnerhost.ErrDetaching)
	}
	if eng != nil {
		stopCtx, cancel := context.WithTimeout(ctxOrBg(ctx), time.Second)
		if err := eng.Stop(stopCtx); err != nil && !errors.Is(err, context.Canceled) {
			errs = append(errs, err)
		}
		cancel()
	}
	if leaseCancel != nil {
		leaseCancel()
	}
	if leaseDone != nil {
		<-leaseDone
	}
	if runners != nil {
		if err := runners.Close(ctxOrBg(ctx)); err != nil {
			errs = append(errs, err)
		}
	}
	if lease != nil {
		stopCtx, cancel := context.WithTimeout(ctxOrBg(ctx), time.Second)
		if drain {
			_ = lease.BeginDrain(stopCtx)
		}
		if err := lease.Stop(stopCtx); err != nil && !errors.Is(err, store.ErrClosed) {
			errs = append(errs, err)
		}
		cancel()
	}
	if st != nil {
		if err := st.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *Plugin) requireStore() (*store.Store, *wire.RPCError) {
	p.mu.Lock()
	st := p.st
	p.mu.Unlock()
	if st == nil {
		return nil, &wire.RPCError{
			Code:    wire.ErrCodeConflict,
			Message: "factory plugin store is not initialized or disabled",
		}
	}
	return st, nil
}

func (p *Plugin) getSkillScanner() blueprint.SkillScanner {
	p.mu.Lock()
	s := p.skillScanner
	p.mu.Unlock()
	if s == nil {
		return policy.NewSkillScanner()
	}
	return s
}

func (p *Plugin) currentSafetyPreset() model.SafetyPreset {
	p.mu.Lock()
	preset := p.safetyPreset
	p.mu.Unlock()
	return model.TightenSafetyPreset(model.SafetyPreset(preset))
}

func (p *Plugin) lookupHostSecret(ctx context.Context, scope, key, purpose string) (string, bool, error) {
	p.mu.Lock()
	peer := p.peer
	p.mu.Unlock()
	if peer == nil {
		return "", false, errors.New("host peer unavailable for secret lookup")
	}
	callCtx, cancel := context.WithTimeout(ctxOrBg(ctx), 10*time.Second)
	defer cancel()
	var res wire.HostSecretLookupResult
	if err := peer.Call(callCtx, wire.MethodHostSecretLookup, wire.HostSecretLookupParams{
		Scope:   scope,
		Key:     key,
		Purpose: purpose,
	}, &res); err != nil {
		return "", false, err
	}
	return res.Value, res.Found, nil
}

func (p *Plugin) lookupTriggerSecret(ctx context.Context, factoryID, secretName string) ([]byte, error) {
	val, found, err := p.lookupHostSecret(ctx, "webhook:"+factoryID, secretName, "webhook_hmac")
	if err != nil {
		return nil, err
	}
	if !found || strings.TrimSpace(val) == "" {
		return nil, triggers.ErrSecretUnavailable
	}
	return []byte(val), nil
}

func (p *Plugin) handleTriggerDispatch(ctx context.Context, ev triggers.DispatchEvent) error {
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return errors.New(rpcErr.Message)
	}
	agentID := firstString(ev.Worker, "default")
	if err := ensureAgentIfFactoryExists(ctx, st, ev.FactoryID, agentID, model.NowMS()); err != nil {
		return err
	}
	payloadBytes, _ := json.Marshal(ev)
	_, err := control.EnqueueWakeup(ctx, st, control.WakeupRequest{
		FactoryID:      ev.FactoryID,
		AgentID:        agentID,
		Source:         ev.Kind,
		Reason:         firstString(ev.TriggerName, ev.Kind),
		IdempotencyKey: ev.ClaimKey,
		PayloadJSON:    string(payloadBytes),
	})
	return err
}

func (p *Plugin) onEngineEvent(eventType string, payload any) {
	raw, _ := json.Marshal(payload)
	kind := wire.EventRunUpdated
	switch {
	case eventType == "approval.pending" || eventType == "approval.escalated":
		kind = wire.EventApprovalNeeded
	case eventType == "approval.decided":
		kind = wire.EventApprovalDecided
	case strings.HasPrefix(eventType, "brake."):
		kind = wire.EventBrakeChanged
	case eventType == "quota.warning":
		kind = wire.EventQuotaWarning
	case eventType == "quota.hard_stop":
		kind = wire.EventQuotaHardStop
	case strings.Contains(eventType, "stage") || strings.Contains(eventType, "scorer"):
		kind = wire.EventStageUpdated
	}
	ev := wire.FactoryEventNotification{
		Kind:    kind,
		Summary: eventType,
		Payload: raw,
	}
	if m, ok := payload.(map[string]any); ok {
		if v, ok := m["factory_id"].(string); ok {
			ev.FactoryID = v
		}
		if v, ok := m["run_id"].(string); ok {
			ev.RunID = v
		} else if v, ok := m["blueprint_run_id"].(string); ok {
			ev.RunID = v
		}
		if v, ok := m["stage_run_id"].(string); ok {
			ev.StageRunID = v
		}
		if v, ok := m["approval_id"].(string); ok {
			ev.ApprovalID = v
		}
	}
	p.emitEvent(ev)
}

func (p *Plugin) emitStatus(state wire.ConnectionState, summary string) {
	p.emitEvent(wire.FactoryEventNotification{
		Kind:    wire.EventPluginStatus,
		State:   state,
		Summary: summary,
	})
}

func (p *Plugin) emitEvent(ev wire.FactoryEventNotification) {
	p.mu.Lock()
	peer := p.peer
	p.mu.Unlock()
	if peer == nil {
		return
	}
	ev.Seq = p.eventSeq.Add(1)
	if ev.TimestampMs == 0 {
		ev.TimestampMs = model.NowMS()
	}
	_ = peer.Notify(wire.NotificationFactoryEvent, ev)
}

type pluginPolicyInspector struct {
	plugin *Plugin
}

func (i *pluginPolicyInspector) InspectStage(
	ctx context.Context,
	factoryID, runID, stageKey string,
	preset model.SafetyPreset,
	meta map[string]any,
) error {
	if i == nil || i.plugin == nil {
		return nil
	}
	effective := model.TightenSafetyPreset(i.plugin.currentSafetyPreset(), preset)
	i.plugin.mu.Lock()
	mgr := i.plugin.toolInspector
	i.plugin.mu.Unlock()

	if mgr != nil && len(meta) > 0 {
		toolName, _ := meta["tool_name"].(string)
		cmd, _ := meta["command"].(string)
		targetPath, _ := meta["target_path"].(string)
		stageRole, _ := meta["stage_role"].(string)
		if toolName != "" || cmd != "" || targetPath != "" {
			args := map[string]any{}
			if cmd != "" {
				args["command"] = cmd
			}
			if targetPath != "" {
				args["path"] = targetPath
			}
			if toolName == "" {
				if cmd != "" {
					toolName = "bash"
				} else {
					toolName = "write_file"
				}
			}
			agg := mgr.Inspect(ctx, policy.ToolCallRequest{
				ID:           runID + ":" + stageKey,
				ToolName:     toolName,
				Arguments:    args,
				RunID:        runID,
				StageID:      stageKey,
				StageRole:    stageRole,
				SafetyPreset: effective,
			})
			if agg.FinalAction == policy.InspectionDeny {
				reason := "stage blocked by policy inspector"
				for _, r := range agg.Results {
					if r.Action == policy.InspectionDeny && r.Reason != "" {
						reason = r.Reason
						break
					}
				}
				return fmt.Errorf("%s (%s/%s): %s", factoryID, runID, stageKey, reason)
			}
		}
	}
	return nil
}

type pluginChannelNotifier struct {
	plugin *Plugin
}

func (n *pluginChannelNotifier) PromptApproval(ctx context.Context, req engine.ChannelApprovalPrompt) error {
	if n == nil || n.plugin == nil {
		return nil
	}
	n.plugin.emitEvent(wire.FactoryEventNotification{
		Kind:       wire.EventApprovalNeeded,
		FactoryID:  req.FactoryID,
		RunID:      req.RunID,
		StageRunID: req.StageRunID,
		ApprovalID: req.ApprovalID,
		Summary:    firstString(req.Title, req.GateName),
	})

	n.plugin.mu.Lock()
	peer := n.plugin.peer
	n.plugin.mu.Unlock()
	if peer == nil {
		return nil
	}
	expiresAt := ""
	if req.ExpiresAtMS > 0 {
		expiresAt = time.UnixMilli(req.ExpiresAtMS).UTC().Format(time.RFC3339)
	}
	callCtx, cancel := context.WithTimeout(ctxOrBg(ctx), 10*time.Second)
	defer cancel()
	var res wire.HostChannelPromptApprovalResult
	return peer.Call(callCtx, wire.MethodHostChannelPromptApproval, wire.HostChannelPromptApprovalParams{
		ApprovalID: req.ApprovalID,
		FactoryID:  req.FactoryID,
		RunID:      req.RunID,
		StageID:    firstString(req.GateName, req.StageRunID),
		RiskLevel:  wire.RiskLevel(req.RiskLevel),
		Title:      req.Title,
		Summary:    req.Summary,
		ExpiresAt:  expiresAt,
	}, &res)
}

type pluginHandoffBuilder struct{}

func (pluginHandoffBuilder) BuildHandoff(_ context.Context, req engine.HandoffContextRequest) (string, error) {
	failures := make([]handoff.CheckFailure, 0, len(req.FailureSummaries))
	for idx, summary := range req.FailureSummaries {
		if strings.TrimSpace(summary) == "" {
			continue
		}
		failures = append(failures, handoff.CheckFailure{
			CheckName:  fmt.Sprintf("check-%d", idx+1),
			ExitCode:   1,
			StderrTail: summary,
		})
	}
	homeDir, _ := os.UserHomeDir()
	reason := handoff.ReasonStageTransition
	if strings.Contains(strings.ToLower(req.Fidelity), "summary") {
		reason = handoff.ReasonFork
	}
	return handoff.Build(handoff.Request{
		Reason:     reason,
		RunID:      req.RunID,
		FromStage:  req.FromStageKey,
		ToStage:    req.ToStageKey,
		At:         time.Now().UTC(),
		L1Failures: failures,
		Inherited:  req.LastOutputJSON,
		HomeDir:    homeDir,
	}), nil
}

func parseLeaseRenewInterval(settings map[string]any) time.Duration {
	if settings == nil {
		return control.DefaultLeaseRenewInterval
	}
	raw, ok := settings["lease_renew_interval_ms"]
	if !ok || raw == nil {
		return control.DefaultLeaseRenewInterval
	}
	var ms int64
	switch v := raw.(type) {
	case float64:
		ms = int64(v)
	case int:
		ms = int64(v)
	case int64:
		ms = v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			ms = n
		}
	default:
		return control.DefaultLeaseRenewInterval
	}
	if ms <= 0 {
		return control.DefaultLeaseRenewInterval
	}
	d := time.Duration(ms) * time.Millisecond
	if d < 20*time.Millisecond {
		return 20 * time.Millisecond
	}
	return d
}

func runLeaseRenewLoop(
	ctx context.Context,
	lease *control.ControllerLease,
	interval time.Duration,
	done chan struct{},
) {
	defer close(done)
	if interval < 20*time.Millisecond {
		interval = control.DefaultLeaseRenewInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			renewCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := lease.Renew(renewCtx, true)
			cancel()
			if errors.Is(err, control.ErrLeaseFenced) {
				return
			}
		}
	}
}

func ctxOrBg(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func runServe() int {
	rpcOut := os.Stdout
	os.Stdout = os.Stderr

	plugin := NewPlugin()
	peer := wire.NewPeer(os.Stdin, rpcOut, plugin.HandleRPC, wire.PeerOptions{
		OnNotification: plugin.HandleNotification,
	})
	plugin.AttachPeer(peer)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	runDone := make(chan error, 1)
	go func() {
		runDone <- peer.Run()
	}()

	select {
	case <-plugin.shutdownCh:
		waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		peer.WaitRequests(waitCtx)
		cancel()
		_ = peer.Close()
		_ = plugin.Close(context.Background())
		return 0
	case <-sigCh:
		_ = plugin.Close(context.Background())
		_ = peer.Close()
		return 0
	case err := <-runDone:
		_ = plugin.Close(context.Background())
		if err != nil {
			fmt.Fprintf(os.Stderr, "factory plugin exited with error: %v\n", err)
			return 1
		}
		return 0
	}
}

func main() {
	sub := "serve"
	if len(os.Args) > 1 {
		sub = strings.ToLower(strings.TrimSpace(os.Args[1]))
	}
	switch sub {
	case "serve":
		os.Exit(runServe())
	case "cli":
		os.Exit(runCLI(os.Args[2:]))
	case "hook":
		os.Exit(runHook(os.Args[2:]))
	case "mcp":
		os.Exit(runMCP())
	case "migrate-to-postgres":
		os.Exit(runMigrateToPostgres(os.Args[2:]))
	case "version", "--version", "-v":
		fmt.Printf("neowarp-plugin-factory %s (protocol factory.v%d)\n", PluginVersion, wire.ProtocolVersion)
	default:
		fmt.Fprintf(os.Stderr, "usage: neowarp-plugin-factory [serve|cli|hook|mcp|migrate-to-postgres|version]\n")
		os.Exit(2)
	}
}

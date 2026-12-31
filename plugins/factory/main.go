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
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

const (
	// PluginID is the canonical manifest identifier for the Factory plugin.
	PluginID = "factory"
	// PluginVersion is the semantic version reported during factory.initialize.
	PluginVersion = "0.1.0"
)

// Plugin owns the SQLite store, controller boot lease, runner manager, engine, and RPC dispatch.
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

// Close drains the engine reconciler, boot lease, runners, and SQLite store in Windows-safe order.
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
	bootID := ""
	if p.lease != nil {
		bootID = p.lease.BootID()
	}
	p.mu.Unlock()

	preset := model.SafetyPreset(effectiveSafety)
	compiler := blueprint.NewCompiler(blueprint.CompileOptions{
		GlobalSafetyPreset: preset,
		StrictImports:      preset == model.SafetyStrict,
		ImportCacheDir:     filepath.Join(st.DataDir(), "imports-cache"),
		SkillScanner:       &blueprint.BasicSkillScanner{},
	})
	svc := engine.NewService(engine.ServiceConfig{
		Store:              st,
		Logs:               logs,
		CAS:                cas,
		Runners:            runners,
		Compiler:           compiler,
		GlobalSafetyPreset: preset,
		BootID:             bootID,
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
	p.st = nil
	p.logs = nil
	p.cas = nil
	p.lease = nil
	p.leaseCancel = nil
	p.leaseDone = nil
	p.eng = nil
	p.engCtx = nil
	p.engCancel = nil
	p.mu.Unlock()

	if engCancel != nil {
		engCancel(runnerhost.ErrDetaching)
	}
	var errs []error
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

func (p *Plugin) onEngineEvent(eventType string, payload any) {
	raw, _ := json.Marshal(payload)
	kind := wire.EventRunUpdated
	if strings.Contains(eventType, "stage") {
		kind = wire.EventStageUpdated
	}
	p.emitEvent(wire.FactoryEventNotification{
		Kind:    kind,
		Summary: eventType,
		Payload: raw,
	})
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
	case "version", "--version", "-v":
		fmt.Printf("neowarp-plugin-factory %s (protocol factory.v%d)\n", PluginVersion, wire.ProtocolVersion)
	case "hook":
		fmt.Fprintln(os.Stderr, "neowarp-plugin-factory hook: phase 2 policy hook gate stub")
		os.Exit(2)
	case "mcp":
		fmt.Fprintln(os.Stderr, "neowarp-plugin-factory mcp: phase 2 bot supervision MCP stub")
		os.Exit(2)
	default:
		fmt.Fprintf(os.Stderr, "usage: neowarp-plugin-factory [serve|cli|hook|mcp|version]\n")
		os.Exit(2)
	}
}

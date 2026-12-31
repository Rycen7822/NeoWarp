package factoryhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
)

const (
	DefaultPluginID        = "factory"
	DefaultStartupTimeout  = 15 * time.Second
	DefaultCallTimeout     = 15 * time.Second
	DefaultShutdownTimeout = 2 * time.Second
	DefaultBaseBackoff     = 500 * time.Millisecond
	DefaultMaxBackoff      = 30 * time.Second
	DefaultStableDuration  = 30 * time.Second

	maxStderrCaptureBytes = 4096
)

var (
	ErrPluginNotFound   = errors.New("factoryhost: factory plugin manifest not found")
	ErrPluginNotRunning = errors.New("factoryhost: factory plugin is not running")
	ErrHostClosed       = errors.New("factoryhost: plugin host is closed")
	ErrForbiddenBotL3   = errors.New("factoryhost: bot caller forbidden on L3 human-redline action")
)

type activePeerCtxKey struct{}

func peerFromContext(ctx context.Context) *jsonlrpc.Peer {
	if ctx == nil {
		return nil
	}
	peer, _ := ctx.Value(activePeerCtxKey{}).(*jsonlrpc.Peer)
	return peer
}

type statusCodedError interface {
	StatusCode() int
}

type forbiddenError struct {
	rpc *jsonlrpc.RPCError
	err error
}

func (e *forbiddenError) Error() string   { return e.rpc.Error() }
func (e *forbiddenError) Unwrap() []error { return []error{e.err, e.rpc} }
func (e *forbiddenError) StatusCode() int { return e.rpc.Code }

// StatusCode extracts an HTTP/JSON-RPC status code (such as 403 or 409) from err if present.
func StatusCode(err error) int {
	if err == nil {
		return 0
	}
	var sc statusCodedError
	if errors.As(err, &sc) {
		return sc.StatusCode()
	}
	var rpcErr *jsonlrpc.RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr.Code
	}
	return 0
}

// ValidateL3Caller enforces the Host-side human redline, rejecting bot or invalid callers on L3 with 403.
func ValidateL3Caller(risk factoryv1.RiskLevel, caller factoryv1.CallerKind) error {
	if !caller.Valid() {
		return newForbiddenError(fmt.Sprintf("invalid caller_kind %q", caller))
	}
	if !risk.Valid() {
		if !caller.IsHuman() {
			return newForbiddenError(fmt.Sprintf("bot caller requires explicit non-L3 risk_level (got %q)", risk))
		}
		return nil
	}
	if risk.RequiresHuman() && !caller.IsHuman() {
		return newForbiddenError("caller_kind \"bot\" cannot approve or decide L3 human-redline actions")
	}
	return nil
}

// GuardApprovalDecision enforces the Host-side L3 human redline before proxying factory.approval.decide.
func GuardApprovalDecision(params factoryv1.ApprovalDecideParams) error {
	return ValidateL3Caller(params.RiskLevel, params.CallerKind)
}

// GuardEmergencyResume rejects non-human callers attempting to lift an active emergency stop with 403.
func GuardEmergencyResume(params factoryv1.EmergencyResumeParams) error {
	return ValidateL3Caller(factoryv1.RiskL3, params.CallerKind)
}

func newForbiddenError(detail string) error {
	msg := ErrForbiddenBotL3.Error()
	if detail != "" {
		msg = msg + ": " + detail
	}
	return &forbiddenError{
		rpc: &jsonlrpc.RPCError{Code: factoryv1.ErrCodeForbidden, Message: msg},
		err: ErrForbiddenBotL3,
	}
}

// PluginTransport represents a live stdio or pipe stream connected to a factory plugin process.
type PluginTransport struct {
	Reader io.Reader
	Writer io.WriteCloser
	Proc   *procutil.JobProcess
	Job    *procutil.Job
	Stderr *limitedBuffer
	Close  func(grace time.Duration) error
}

// TransportLauncher spawns a factory plugin transport for manifest.
type TransportLauncher func(manifest factoryv1.Manifest) (*PluginTransport, error)

// ReverseRPCHandler handles a custom plugin-initiated JSON-RPC 2.0 request on the host.
type ReverseRPCHandler func(ctx context.Context, pluginID string, params json.RawMessage) (any, *jsonlrpc.RPCError)

// ReverseCallHandler handles one typed plugin-to-host reverse-RPC request.
type ReverseCallHandler[Req, Res any] func(ctx context.Context, pluginID string, params Req) (Res, error)

// ReverseHandlers holds typed callbacks for plugin-initiated events and host capability requests.
type ReverseHandlers struct {
	OnEvent                 func(pluginID string, event factoryv1.FactoryEventNotification)
	OnAgentOpen             ReverseCallHandler[factoryv1.HostAgentOpenParams, factoryv1.HostAgentOpenResult]
	OnAgentSendTurn         ReverseCallHandler[factoryv1.HostAgentSendTurnParams, factoryv1.HostAgentSendTurnResult]
	OnAgentCancel           ReverseCallHandler[factoryv1.HostAgentCancelParams, factoryv1.HostAgentCancelResult]
	OnAgentStatus           ReverseCallHandler[factoryv1.HostAgentStatusParams, factoryv1.HostAgentStatusResult]
	OnWorkspacePrepare      ReverseCallHandler[factoryv1.HostWorkspacePrepareParams, factoryv1.HostWorkspacePrepareResult]
	OnWorkspaceCleanup      ReverseCallHandler[factoryv1.HostWorkspaceCleanupParams, factoryv1.HostWorkspaceCleanupResult]
	OnWorkspaceGitStatus    ReverseCallHandler[factoryv1.HostWorkspaceGitStatusParams, factoryv1.HostWorkspaceGitStatusResult]
	OnWorkspaceGitDiff      ReverseCallHandler[factoryv1.HostWorkspaceGitDiffParams, factoryv1.HostWorkspaceGitDiffResult]
	OnWorkspaceCheckpoint   ReverseCallHandler[factoryv1.HostWorkspaceCheckpointParams, factoryv1.HostWorkspaceCheckpointResult]
	OnSecretLookup          ReverseCallHandler[factoryv1.HostSecretLookupParams, factoryv1.HostSecretLookupResult]
	OnChannelPromptApproval ReverseCallHandler[factoryv1.HostChannelPromptApprovalParams, factoryv1.HostChannelPromptApprovalResult]
	OnBoardPublishSummary   ReverseCallHandler[factoryv1.HostBoardPublishSummaryParams, factoryv1.HostBoardPublishSummaryResult]
}

// HostOptions configures timeouts, restart backoff, dataDir, and optional transport injection.
type HostOptions struct {
	DataDir         string
	StartupTimeout  time.Duration
	CallTimeout     time.Duration
	ShutdownTimeout time.Duration
	BaseBackoff     time.Duration
	MaxBackoff      time.Duration
	StableDuration  time.Duration
	Launcher        TransportLauncher
	Handlers        ReverseHandlers
	Clock           func() time.Time
}

// RuntimeStatus summarizes live process, epoch, and connectivity state for a managed factory plugin.
type RuntimeStatus struct {
	PluginID              string                    `json:"plugin_id"`
	DisplayName           string                    `json:"display_name"`
	Enabled               bool                      `json:"enabled"`
	State                 factoryv1.ConnectionState `json:"state"`
	PID                   int                       `json:"pid,omitempty"`
	PluginVersion         string                    `json:"plugin_version,omitempty"`
	BootEpoch             int64                     `json:"boot_epoch,omitempty"`
	EffectiveSafetyPreset factoryv1.SafetyPreset    `json:"effective_safety_preset,omitempty"`
	LastError             string                    `json:"last_error,omitempty"`
	Details               string                    `json:"details,omitempty"`
	RestartCount          int                       `json:"restart_count,omitempty"`
	UpdatedAt             time.Time                 `json:"updated_at"`
	Capabilities          factoryv1.Capabilities    `json:"capabilities"`
}

// Host supervises out-of-process factory plugins with backoff restarts, SxS drain, and reverse-RPC.
type Host struct {
	dataDir         string
	startupTimeout  time.Duration
	callTimeout     time.Duration
	shutdownTimeout time.Duration
	baseBackoff     time.Duration
	maxBackoff      time.Duration
	stableDuration  time.Duration
	launcher        TransportLauncher
	now             func() time.Time

	handlersMu      sync.RWMutex
	handlers        ReverseHandlers
	reverseHandlers map[string]ReverseRPCHandler

	mu      sync.Mutex
	closed  bool
	plugins map[string]*managedPlugin
}

type pluginInstance struct {
	peer      *jsonlrpc.Peer
	transport *PluginTransport
	pid       int
	startedAt time.Time
	closeOnce sync.Once
}

type managedPlugin struct {
	host     *Host
	manifest factoryv1.Manifest

	mu       sync.Mutex
	gen      uint64
	enabled  bool
	cfg      factoryv1.ConfigureParams
	inst     *pluginInstance
	stopLoop context.CancelFunc
	loopDone chan struct{}
	status   RuntimeStatus
}

// NewHost creates a Host with bounded startup, call, shutdown, and restart settings.
func NewHost(opts HostOptions) *Host {
	h := &Host{
		dataDir:         strings.TrimSpace(opts.DataDir),
		startupTimeout:  defaultDuration(opts.StartupTimeout, DefaultStartupTimeout),
		callTimeout:     defaultDuration(opts.CallTimeout, DefaultCallTimeout),
		shutdownTimeout: defaultDuration(opts.ShutdownTimeout, DefaultShutdownTimeout),
		baseBackoff:     defaultDuration(opts.BaseBackoff, DefaultBaseBackoff),
		maxBackoff:      defaultDuration(opts.MaxBackoff, DefaultMaxBackoff),
		stableDuration:  defaultDuration(opts.StableDuration, DefaultStableDuration),
		launcher:        opts.Launcher,
		handlers:        opts.Handlers,
		reverseHandlers: make(map[string]ReverseRPCHandler),
		now:             defaultClock(opts.Clock),
		plugins:         make(map[string]*managedPlugin),
	}
	if h.launcher == nil {
		h.launcher = launchSubprocessTransport
	}
	return h
}

// SetReverseHandlers replaces the typed callbacks handling plugin-initiated requests and events.
func (h *Host) SetReverseHandlers(handlers ReverseHandlers) {
	h.handlersMu.Lock()
	h.handlers = handlers
	h.handlersMu.Unlock()
}

// RegisterReverseHandler binds a custom reverse-RPC handler for method (nil unregisters).
func (h *Host) RegisterReverseHandler(method string, fn ReverseRPCHandler) {
	key := strings.TrimSpace(method)
	if key == "" {
		return
	}
	h.handlersMu.Lock()
	if fn == nil {
		delete(h.reverseHandlers, key)
	} else {
		h.reverseHandlers[key] = fn
	}
	h.handlersMu.Unlock()
}

// RegisterManifest validates and registers a factory plugin manifest on the host.
func (h *Host) RegisterManifest(m factoryv1.Manifest) error {
	norm, err := NormalizeManifest(m)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHostClosed
	}
	if existing, ok := h.plugins[norm.ID]; ok {
		existing.mu.Lock()
		existing.manifest = norm
		existing.status.DisplayName = norm.DisplayName
		existing.status.Capabilities = norm.Capabilities
		existing.mu.Unlock()
		return nil
	}
	h.plugins[norm.ID] = &managedPlugin{
		host:     h,
		manifest: norm,
		status: RuntimeStatus{
			PluginID:     norm.ID,
			DisplayName:  norm.DisplayName,
			State:        factoryv1.StateDisconnected,
			UpdatedAt:    h.now(),
			Capabilities: norm.Capabilities,
		},
	}
	return nil
}

// LoadManifests discovers and registers all valid manifests under <dataDir>/plugins/factory.d.
func (h *Host) LoadManifests(dataDir string) (int, error) {
	list, err := DiscoverManifests(dataDir)
	count := 0
	var errs []error
	if err != nil {
		errs = append(errs, err)
	}
	for _, m := range list {
		if rerr := h.RegisterManifest(m); rerr != nil {
			errs = append(errs, rerr)
			continue
		}
		count++
	}
	return count, errors.Join(errs...)
}

// ListManifests returns a sorted defensive copy of registered factory plugin manifests.
func (h *Host) ListManifests() []factoryv1.Manifest {
	list := h.sortedPlugins()
	out := make([]factoryv1.Manifest, 0, len(list))
	for _, mp := range list {
		mp.mu.Lock()
		out = append(out, CloneManifest(mp.manifest))
		mp.mu.Unlock()
	}
	return out
}

// Configure updates plugin configuration and starts, reconfigures, or stops the plugin process.
func (h *Host) Configure(ctx context.Context, pluginID string, cfg factoryv1.ConfigureParams) error {
	mp, err := h.lookupPlugin(pluginID)
	if err != nil {
		return err
	}
	cfgCopy := cloneConfigureParams(cfg)
	if strings.TrimSpace(cfgCopy.DataDir) == "" {
		cfgCopy.DataDir = h.dataDir
	}
	if !cfgCopy.Enabled {
		mp.disable(ctx, "disabled")
		return nil
	}
	return mp.enableAndConfigure(ctx, cfgCopy)
}

// Call proxies a JSON-RPC 2.0 request to pluginID after enforcing Host-side L3 redline guards.
func (h *Host) Call(ctx context.Context, pluginID, method string, params, out any) error {
	if err := guardOutboundCall(method, params); err != nil {
		return err
	}
	mp, err := h.lookupPlugin(pluginID)
	if err != nil {
		return err
	}
	inst := mp.currentInstance()
	if inst == nil {
		return fmt.Errorf("%w: %s", ErrPluginNotRunning, pluginID)
	}
	callCtx, cancel := withDefaultTimeout(ctx, h.callTimeout)
	defer cancel()
	if err := inst.peer.Call(callCtx, method, params, out); err != nil {
		if errors.Is(err, jsonlrpc.ErrPeerClosed) {
			return fmt.Errorf("%w: %w", ErrPluginNotRunning, err)
		}
		return err
	}
	return nil
}

// DecideApproval enforces the Host-side L3 redline guard and calls factory.approval.decide.
func (h *Host) DecideApproval(
	ctx context.Context,
	pluginID string,
	params factoryv1.ApprovalDecideParams,
) (factoryv1.ApprovalDecideResult, error) {
	if err := GuardApprovalDecision(params); err != nil {
		return factoryv1.ApprovalDecideResult{}, err
	}
	var res factoryv1.ApprovalDecideResult
	err := h.Call(ctx, pluginID, factoryv1.MethodFactoryApprovalDecide, params, &res)
	return res, err
}

// Notify sends a one-way JSON-RPC 2.0 notification (such as host.agent.event) to pluginID.
func (h *Host) Notify(pluginID, method string, params any) error {
	mp, err := h.lookupPlugin(pluginID)
	if err != nil {
		return err
	}
	inst := mp.currentInstance()
	if inst == nil {
		return fmt.Errorf("%w: %s", ErrPluginNotRunning, pluginID)
	}
	if err := inst.peer.Notify(method, params); err != nil {
		if errors.Is(err, jsonlrpc.ErrPeerClosed) {
			return fmt.Errorf("%w: %w", ErrPluginNotRunning, err)
		}
		return err
	}
	return nil
}

// Status returns the current runtime status snapshot for pluginID.
func (h *Host) Status(pluginID string) (RuntimeStatus, bool) {
	mp, err := h.lookupPlugin(pluginID)
	if err != nil {
		return RuntimeStatus{}, false
	}
	mp.mu.Lock()
	st := mp.status
	mp.mu.Unlock()
	return st, true
}

// AllStatuses returns runtime status snapshots for all registered plugins sorted by ID.
func (h *Host) AllStatuses() []RuntimeStatus {
	list := h.sortedPlugins()
	out := make([]RuntimeStatus, 0, len(list))
	for _, mp := range list {
		mp.mu.Lock()
		out = append(out, mp.status)
		mp.mu.Unlock()
	}
	return out
}

// Drain executes an ordered SxS drain shutdown across all running factory plugins.
func (h *Host) Drain(ctx context.Context) error {
	return h.Shutdown(ctx, "sxs_drain")
}

// ShutdownAll gracefully drains and stops every running factory plugin.
func (h *Host) ShutdownAll(ctx context.Context) error {
	return h.Shutdown(ctx, "sxs_drain")
}

// Shutdown marks the host closed and stops all running factory plugins with reason.
func (h *Host) Shutdown(ctx context.Context, reason string) error {
	if strings.TrimSpace(reason) == "" {
		reason = "sxs_drain"
	}
	h.mu.Lock()
	h.closed = true
	list := make([]*managedPlugin, 0, len(h.plugins))
	for _, mp := range h.plugins {
		list = append(list, mp)
	}
	h.mu.Unlock()

	var wg sync.WaitGroup
	for _, mp := range list {
		wg.Add(1)
		go func(p *managedPlugin) {
			defer wg.Done()
			p.disable(ctx, reason)
		}(mp)
	}
	wg.Wait()
	return nil
}

func guardOutboundCall(method string, params any) error {
	switch method {
	case factoryv1.MethodFactoryApprovalDecide:
		var p factoryv1.ApprovalDecideParams
		if err := decodeGuardParams(params, &p); err != nil {
			return newForbiddenError("unparseable approval decision payload")
		}
		return GuardApprovalDecision(p)
	case factoryv1.MethodFactoryEmergencyResume:
		var p factoryv1.EmergencyResumeParams
		if err := decodeGuardParams(params, &p); err != nil {
			return newForbiddenError("unparseable emergency resume payload")
		}
		return GuardEmergencyResume(p)
	default:
		return nil
	}
}

func decodeGuardParams[T any](params any, out *T) error {
	switch v := params.(type) {
	case T:
		*out = v
		return nil
	case *T:
		if v == nil {
			return errors.New("nil params")
		}
		*out = *v
		return nil
	case json.RawMessage:
		return json.Unmarshal(v, out)
	case []byte:
		return json.Unmarshal(v, out)
	default:
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
}

func (h *Host) sortedPlugins() []*managedPlugin {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := slices.Sorted(maps.Keys(h.plugins))
	out := make([]*managedPlugin, 0, len(ids))
	for _, id := range ids {
		out = append(out, h.plugins[id])
	}
	return out
}

func (h *Host) lookupPlugin(pluginID string) (*managedPlugin, error) {
	id := strings.ToLower(strings.TrimSpace(pluginID))
	if id == "" {
		id = DefaultPluginID
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	mp, ok := h.plugins[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrPluginNotFound, id)
	}
	return mp, nil
}

func (mp *managedPlugin) currentInstance() *pluginInstance {
	mp.mu.Lock()
	defer mp.mu.Unlock()
	return mp.inst
}

func (mp *managedPlugin) enableAndConfigure(ctx context.Context, cfg factoryv1.ConfigureParams) error {
	mp.mu.Lock()
	existing := mp.inst
	mp.enabled = true
	mp.cfg = cfg
	mp.status.Enabled = true
	mp.status.UpdatedAt = mp.host.now()
	mp.mu.Unlock()

	if existing != nil {
		callCtx, cancel := withDefaultTimeout(ctx, mp.host.callTimeout)
		defer cancel()
		var res factoryv1.ConfigureResult
		if err := existing.peer.Call(callCtx, factoryv1.MethodFactoryConfigure, cfg, &res); err == nil {
			mp.applyConfigureResult(res)
			if !res.OK {
				return configureRejectedError(res)
			}
			return nil
		}
	}

	mp.stopSupervisor(ctx, "reconfigure")

	mp.mu.Lock()
	mp.gen++
	myGen := mp.gen
	mp.enabled = true
	mp.cfg = cfg
	mp.status.Enabled = true
	mp.status.State = factoryv1.StateConnecting
	mp.status.LastError = ""
	mp.status.UpdatedAt = mp.host.now()
	manifest := CloneManifest(mp.manifest)
	mp.mu.Unlock()

	startCtx, cancel := withDefaultTimeout(ctx, mp.host.startupTimeout)
	defer cancel()
	inst, initRes, cfgRes, err := mp.host.startConfiguredInstance(startCtx, manifest, cfg, mp)
	if err != nil {
		mp.mu.Lock()
		if mp.gen == myGen {
			mp.status.State = factoryv1.StateError
			mp.status.LastError = err.Error()
			mp.status.UpdatedAt = mp.host.now()
		}
		mp.mu.Unlock()
		return err
	}

	loopCtx, stopLoop := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	mp.mu.Lock()
	if mp.gen != myGen || !mp.enabled {
		mp.mu.Unlock()
		stopLoop()
		close(loopDone)
		inst.shutdown(mp.host.shutdownTimeout, "superseded")
		return nil
	}
	mp.inst = inst
	mp.stopLoop = stopLoop
	mp.loopDone = loopDone
	mp.applyInitAndConfigureLocked(inst, initRes, cfgRes)
	mp.mu.Unlock()

	go mp.superviseLoop(loopCtx, myGen, inst, loopDone)
	return nil
}

func (mp *managedPlugin) disable(ctx context.Context, reason string) {
	mp.mu.Lock()
	mp.gen++
	mp.enabled = false
	mp.status.Enabled = false
	if mp.inst != nil {
		mp.status.State = factoryv1.StateDraining
		mp.status.UpdatedAt = mp.host.now()
	}
	mp.mu.Unlock()

	mp.stopSupervisor(ctx, reason)

	mp.mu.Lock()
	mp.status.State = factoryv1.StateDisconnected
	mp.status.PID = 0
	mp.status.UpdatedAt = mp.host.now()
	mp.mu.Unlock()
}

func (mp *managedPlugin) stopSupervisor(ctx context.Context, reason string) {
	mp.mu.Lock()
	inst := mp.inst
	mp.inst = nil
	stopLoop := mp.stopLoop
	mp.stopLoop = nil
	loopDone := mp.loopDone
	mp.loopDone = nil
	mp.mu.Unlock()

	if stopLoop != nil {
		stopLoop()
	}
	timeout := mp.host.shutdownTimeout
	if ctx != nil {
		if dl, ok := ctx.Deadline(); ok {
			if rem := time.Until(dl); rem > 0 && rem < timeout {
				timeout = rem
			}
		}
	}
	if inst != nil {
		inst.shutdown(timeout, reason)
	}
	if loopDone != nil {
		<-loopDone
	}
}

func (mp *managedPlugin) superviseLoop(
	loopCtx context.Context,
	myGen uint64,
	current *pluginInstance,
	done chan struct{},
) {
	defer close(done)
	backoff := mp.host.baseBackoff

	for {
		select {
		case <-loopCtx.Done():
			return
		case <-current.peer.Done():
		}

		uptime := time.Since(current.startedAt)
		readErr := current.peer.Err()
		current.shutdown(mp.host.shutdownTimeout, "reap_exited")

		if uptime >= mp.host.stableDuration {
			backoff = mp.host.baseBackoff
		}

		mp.mu.Lock()
		if mp.gen != myGen || !mp.enabled || loopCtx.Err() != nil {
			if mp.inst == current {
				mp.inst = nil
			}
			mp.mu.Unlock()
			return
		}
		if mp.inst == current {
			mp.inst = nil
		}
		mp.status.RestartCount++
		mp.status.PID = 0
		mp.status.State = factoryv1.StateError
		if readErr != nil {
			mp.status.LastError = readErr.Error()
		} else {
			mp.status.LastError = "plugin process exited unexpectedly"
		}
		mp.status.UpdatedAt = mp.host.now()
		mp.mu.Unlock()

		var nextInst *pluginInstance
		var initRes factoryv1.InitializeResult
		var cfgRes factoryv1.ConfigureResult
		for {
			timer := time.NewTimer(backoff)
			select {
			case <-loopCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(backoff*2, mp.host.maxBackoff)

			mp.mu.Lock()
			if mp.gen != myGen || !mp.enabled || loopCtx.Err() != nil {
				mp.mu.Unlock()
				return
			}
			manifest := CloneManifest(mp.manifest)
			cfg := cloneConfigureParams(mp.cfg)
			mp.status.State = factoryv1.StateConnecting
			mp.status.UpdatedAt = mp.host.now()
			mp.mu.Unlock()

			startCtx, cancel := context.WithTimeout(loopCtx, mp.host.startupTimeout)
			var err error
			nextInst, initRes, cfgRes, err = mp.host.startConfiguredInstance(startCtx, manifest, cfg, mp)
			cancel()
			if err == nil {
				break
			}
			mp.mu.Lock()
			if mp.gen == myGen {
				mp.status.State = factoryv1.StateError
				mp.status.LastError = err.Error()
				mp.status.UpdatedAt = mp.host.now()
			}
			mp.mu.Unlock()
			if loopCtx.Err() != nil {
				return
			}
		}

		mp.mu.Lock()
		if mp.gen != myGen || !mp.enabled || loopCtx.Err() != nil {
			mp.mu.Unlock()
			nextInst.shutdown(mp.host.shutdownTimeout, "superseded")
			return
		}
		mp.inst = nextInst
		mp.applyInitAndConfigureLocked(nextInst, initRes, cfgRes)
		mp.mu.Unlock()
		current = nextInst
	}
}

func (mp *managedPlugin) applyInitAndConfigureLocked(
	inst *pluginInstance,
	initRes factoryv1.InitializeResult,
	cfgRes factoryv1.ConfigureResult,
) {
	mp.status.PID = inst.pid
	if strings.TrimSpace(initRes.PluginVersion) != "" {
		mp.status.PluginVersion = strings.TrimSpace(initRes.PluginVersion)
	}
	if initRes.BootEpoch > 0 {
		mp.status.BootEpoch = initRes.BootEpoch
	}
	if cfgRes.State.Valid() {
		mp.status.State = cfgRes.State
	} else if mp.status.State == factoryv1.StateConnecting || mp.status.State == factoryv1.StateDisconnected {
		mp.status.State = factoryv1.StateConnected
	}
	if cfgRes.EffectiveSafetyPreset.Valid() {
		mp.status.EffectiveSafetyPreset = cfgRes.EffectiveSafetyPreset
	}
	mp.status.LastError = ""
	if cfgRes.Message != "" {
		mp.status.Details = cfgRes.Message
	}
	mp.status.UpdatedAt = mp.host.now()
}

func (mp *managedPlugin) applyConfigureResult(res factoryv1.ConfigureResult) {
	mp.mu.Lock()
	if !res.OK {
		mp.status.State = factoryv1.StateError
		mp.status.LastError = configureRejectedMessage(res)
	} else {
		if res.State.Valid() {
			mp.status.State = res.State
		}
		if res.EffectiveSafetyPreset.Valid() {
			mp.status.EffectiveSafetyPreset = res.EffectiveSafetyPreset
		}
		mp.status.LastError = ""
	}
	if res.Message != "" {
		mp.status.Details = res.Message
	}
	mp.status.UpdatedAt = mp.host.now()
	mp.mu.Unlock()
}

func configureRejectedMessage(res factoryv1.ConfigureResult) string {
	if msg := strings.TrimSpace(res.Message); msg != "" {
		return msg
	}
	return "factory plugin rejected configuration"
}

func configureRejectedError(res factoryv1.ConfigureResult) error {
	return errors.New("factoryhost: " + configureRejectedMessage(res))
}

func (h *Host) startConfiguredInstance(
	handshakeCtx context.Context,
	manifest factoryv1.Manifest,
	cfg factoryv1.ConfigureParams,
	mp *managedPlugin,
) (*pluginInstance, factoryv1.InitializeResult, factoryv1.ConfigureResult, error) {
	inst, initRes, err := h.spawnAndInitialize(handshakeCtx, manifest, cfg.DataDir, mp)
	if err != nil {
		return nil, factoryv1.InitializeResult{}, factoryv1.ConfigureResult{}, err
	}
	stopCancel := context.AfterFunc(handshakeCtx, func() {
		inst.forceKill()
	})
	var cfgRes factoryv1.ConfigureResult
	cfgErr := inst.peer.Call(handshakeCtx, factoryv1.MethodFactoryConfigure, cfg, &cfgRes)
	stopCancel()
	if cfgErr != nil {
		inst.shutdown(h.shutdownTimeout, "configure_failed")
		return nil, factoryv1.InitializeResult{}, factoryv1.ConfigureResult{}, annotateStderr(cfgErr, inst.transport.Stderr)
	}
	if !cfgRes.OK {
		inst.shutdown(h.shutdownTimeout, "configure_rejected")
		return nil, factoryv1.InitializeResult{}, cfgRes, configureRejectedError(cfgRes)
	}
	return inst, initRes, cfgRes, nil
}

func (h *Host) spawnAndInitialize(
	handshakeCtx context.Context,
	manifest factoryv1.Manifest,
	dataDir string,
	mp *managedPlugin,
) (*pluginInstance, factoryv1.InitializeResult, error) {
	if err := handshakeCtx.Err(); err != nil {
		return nil, factoryv1.InitializeResult{}, err
	}
	tr, err := h.launcher(manifest)
	if err != nil {
		return nil, factoryv1.InitializeResult{}, err
	}
	pid := 0
	if tr.Proc != nil {
		pid = tr.Proc.PID()
	}
	inst := &pluginInstance{
		transport: tr,
		pid:       pid,
		startedAt: time.Now(),
	}
	pluginID := manifest.ID
	inst.peer = jsonlrpc.NewPeerPaused(tr.Reader, tr.Writer, jsonlrpc.StreamCloser(tr.Reader, tr.Writer), jsonlrpc.Config{
		OnNotification: func(method string, params json.RawMessage) {
			h.handleNotification(pluginID, mp, method, params)
		},
		OnRequest: func(ctx context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			reqCtx := context.WithValue(ctx, activePeerCtxKey{}, inst.peer)
			return h.handleRequest(reqCtx, pluginID, method, params)
		},
	})
	inst.peer.Start()

	if strings.TrimSpace(dataDir) == "" {
		dataDir = h.dataDir
	}
	stopCancel := context.AfterFunc(handshakeCtx, func() {
		inst.forceKill()
	})
	var initRes factoryv1.InitializeResult
	initErr := inst.peer.Call(handshakeCtx, factoryv1.MethodFactoryInitialize, factoryv1.InitializeParams{
		ProtocolVersion: factoryv1.ProtocolVersion,
		Client:          "neowarp",
		ClientVersion:   hostClientVersion(),
		DataDir:         dataDir,
	}, &initRes)
	stopCancel()
	if initErr != nil {
		inst.shutdown(h.shutdownTimeout, "init_failed")
		return nil, factoryv1.InitializeResult{}, annotateStderr(initErr, tr.Stderr)
	}
	if initRes.ProtocolVersion != 0 && initRes.ProtocolVersion != factoryv1.ProtocolVersion {
		inst.shutdown(h.shutdownTimeout, "protocol_mismatch")
		return nil, factoryv1.InitializeResult{}, fmt.Errorf(
			"%w: plugin returned %d, want %d", ErrUnsupportedProtocol, initRes.ProtocolVersion, factoryv1.ProtocolVersion,
		)
	}
	return inst, initRes, nil
}

func (h *Host) handleNotification(pluginID string, mp *managedPlugin, method string, params json.RawMessage) {
	if method != factoryv1.NotificationFactoryEvent {
		return
	}
	var ev factoryv1.FactoryEventNotification
	if err := json.Unmarshal(params, &ev); err != nil {
		return
	}
	if mp != nil && ev.Kind == factoryv1.EventPluginStatus {
		mp.mu.Lock()
		if ev.State.Valid() {
			mp.status.State = ev.State
		}
		if ev.Summary != "" {
			mp.status.Details = ev.Summary
		}
		mp.status.UpdatedAt = h.now()
		mp.mu.Unlock()
	}
	h.handlersMu.RLock()
	cb := h.handlers.OnEvent
	h.handlersMu.RUnlock()
	if cb != nil {
		cb(pluginID, ev)
	}
}

func (h *Host) handleRequest(
	ctx context.Context,
	pluginID string,
	method string,
	params json.RawMessage,
) (any, *jsonlrpc.RPCError) {
	h.handlersMu.RLock()
	custom := h.reverseHandlers[method]
	handlers := h.handlers
	h.handlersMu.RUnlock()

	if custom != nil {
		return custom(ctx, pluginID, params)
	}

	switch method {
	case factoryv1.MethodHostAgentOpenOrReattach:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnAgentOpen)
	case factoryv1.MethodHostAgentSendTurn:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnAgentSendTurn)
	case factoryv1.MethodHostAgentCancel:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnAgentCancel)
	case factoryv1.MethodHostAgentStatus:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnAgentStatus)
	case factoryv1.MethodHostWorkspacePrepare:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnWorkspacePrepare)
	case factoryv1.MethodHostWorkspaceCleanup:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnWorkspaceCleanup)
	case factoryv1.MethodHostWorkspaceGitStatus:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnWorkspaceGitStatus)
	case factoryv1.MethodHostWorkspaceGitDiff:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnWorkspaceGitDiff)
	case factoryv1.MethodHostWorkspaceCheckpoint:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnWorkspaceCheckpoint)
	case factoryv1.MethodHostSecretLookup:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnSecretLookup)
	case factoryv1.MethodHostChannelPromptApproval:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnChannelPromptApproval)
	case factoryv1.MethodHostBoardPublishSummary:
		return dispatchReverse(ctx, pluginID, method, params, handlers.OnBoardPublishSummary)
	default:
		return nil, &jsonlrpc.RPCError{Code: factoryv1.ErrCodeMethodNotFound, Message: "method not found: " + method}
	}
}

func dispatchReverse[Req, Res any](
	ctx context.Context,
	pluginID, method string,
	params json.RawMessage,
	handler ReverseCallHandler[Req, Res],
) (any, *jsonlrpc.RPCError) {
	var req Req
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, &jsonlrpc.RPCError{Code: factoryv1.ErrCodeInvalidParams, Message: "invalid " + method + " params"}
	}
	if handler == nil {
		return nil, &jsonlrpc.RPCError{Code: factoryv1.ErrCodeMethodNotFound, Message: method + " handler not registered"}
	}
	res, err := handler(ctx, pluginID, req)
	if err != nil {
		code := StatusCode(err)
		if code == 0 {
			code = -32000
		}
		return nil, &jsonlrpc.RPCError{Code: code, Message: err.Error()}
	}
	return res, nil
}

func (inst *pluginInstance) shutdown(timeout time.Duration, reason string) {
	if inst == nil {
		return
	}
	inst.closeOnce.Do(func() {
		if timeout <= 0 {
			timeout = DefaultShutdownTimeout
		}
		deadline := time.Now().Add(timeout)
		if inst.peer != nil {
			select {
			case <-inst.peer.Done():
			default:
				rpcBudget := min(timeout/2, time.Second)
				if rpcBudget < 50*time.Millisecond {
					rpcBudget = 50 * time.Millisecond
				}
				callCtx, cancel := context.WithTimeout(context.Background(), rpcBudget)
				_ = inst.peer.Call(callCtx, factoryv1.MethodFactoryShutdown, factoryv1.ShutdownParams{
					Reason:    reason,
					TimeoutMs: int(rpcBudget / time.Millisecond),
				}, nil)
				cancel()
			}
			_ = inst.peer.Close()
			<-inst.peer.Done()
		}
		grace := time.Until(deadline)
		if grace < 50*time.Millisecond {
			grace = 50 * time.Millisecond
		}
		if inst.transport != nil {
			if inst.transport.Close != nil {
				_ = inst.transport.Close(grace)
			} else {
				stopJobProcess(inst.transport.Proc, inst.transport.Job, grace)
			}
		}
	})
}

func (inst *pluginInstance) forceKill() {
	if inst == nil {
		return
	}
	if inst.peer != nil {
		_ = inst.peer.Close()
	}
	if inst.transport != nil {
		if inst.transport.Job != nil {
			_ = inst.transport.Job.Terminate(1)
		} else if inst.transport.Proc != nil {
			_ = inst.transport.Proc.Terminate()
		}
	}
}

func launchSubprocessTransport(manifest factoryv1.Manifest) (*PluginTransport, error) {
	program, err := ResolveCommandPath(manifest)
	if err != nil {
		return nil, err
	}
	job, err := procutil.NewJob()
	if err != nil {
		return nil, err
	}
	stderrBuf := newLimitedBuffer(maxStderrCaptureBytes)
	spec := procspawn.LaunchSpec{
		Program:    program,
		Args:       slices.Clone(manifest.Args),
		EnvOverlay: maps.Clone(manifest.Env),
		Stderr:     stderrBuf,
		JobOpts:    procutil.JobStartOptions{Job: job},
	}
	piped, err := procspawn.StartPiped(nil, spec)
	if err != nil {
		_ = job.Close()
		return nil, err
	}
	return &PluginTransport{
		Reader: piped.Stdout,
		Writer: piped.Stdin,
		Proc:   piped.Process,
		Job:    job,
		Stderr: stderrBuf,
	}, nil
}

func stopJobProcess(proc *procutil.JobProcess, job *procutil.Job, grace time.Duration) {
	if proc == nil {
		if job != nil {
			_ = job.Close()
		}
		return
	}
	waitDone := make(chan struct{})
	go func() {
		_ = proc.Wait()
		close(waitDone)
	}()
	if grace <= 0 {
		grace = 200 * time.Millisecond
	}
	timer := time.NewTimer(grace)
	select {
	case <-waitDone:
		timer.Stop()
	case <-timer.C:
		if job != nil {
			_ = job.Terminate(1)
		} else {
			_ = proc.Terminate()
		}
		<-waitDone
	}
	if job != nil {
		_ = job.Close()
	} else {
		_ = proc.Close()
	}
}

func cloneConfigureParams(cfg factoryv1.ConfigureParams) factoryv1.ConfigureParams {
	cfg.FactorySafetyOverrides = maps.Clone(cfg.FactorySafetyOverrides)
	cfg.Settings = maps.Clone(cfg.Settings)
	return cfg
}

func hostClientVersion() string {
	if v := strings.TrimSpace(buildinfo.Version); v != "" {
		return v
	}
	return "1.0.0"
}

func defaultDuration(v, fallback time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return fallback
}

func defaultClock(clock func() time.Time) func() time.Time {
	if clock != nil {
		return clock
	}
	return func() time.Time { return time.Now().UTC() }
}

func withDefaultTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline || d <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

func annotateStderr(err error, buf *limitedBuffer) error {
	if err == nil || buf == nil {
		return err
	}
	detail := strings.TrimSpace(buf.String())
	if detail == "" {
		return err
	}
	return fmt.Errorf("%w (stderr: %s)", err, detail)
}

type limitedBuffer struct {
	mu  sync.Mutex
	max int
	buf bytes.Buffer
}

func newLimitedBuffer(limit int) *limitedBuffer {
	return &limitedBuffer{max: limit}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

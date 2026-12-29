package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
)

const (
	DefaultStartupTimeout  = 15 * time.Second
	DefaultCallTimeout     = 15 * time.Second
	DefaultShutdownTimeout = 2 * time.Second
	DefaultBaseBackoff     = 500 * time.Millisecond
	DefaultMaxBackoff      = 30 * time.Second
	DefaultStableDuration  = 30 * time.Second

	maxStderrCaptureBytes = 4096
)

var (
	ErrChannelNotFound   = errors.New("channels: channel manifest not found")
	ErrChannelNotRunning = errors.New("channels: channel plugin is not running")
	ErrHostClosed        = errors.New("channels: plugin host is closed")
)

// PluginTransport represents a live stdio or pipe stream connected to a channel plugin.
type PluginTransport struct {
	Reader io.Reader
	Writer io.WriteCloser
	Proc   *procutil.JobProcess
	Job    *procutil.Job
	Stderr *limitedBuffer
	Close  func(grace time.Duration) error
}

// TransportLauncher spawns a channel plugin transport for manifest.
type TransportLauncher func(manifest channelv1.Manifest) (*PluginTransport, error)

// InboundHandlers receives plugin-initiated notifications and JSON-RPC requests.
type InboundHandlers struct {
	OnStatus         func(channelID string, status channelv1.ChannelStatusNotification)
	OnInboundMessage func(ctx context.Context, channelID string, params channelv1.InboundMessageParams) (channelv1.InboundMessageResult, error)
	OnInboundAction  func(ctx context.Context, channelID string, params channelv1.InboundActionParams) (channelv1.InboundActionResult, error)
	OnCapturePreview func(ctx context.Context, channelID string, params channelv1.CapturePreviewParams) (channelv1.CapturePreviewResult, error)
}

// HostOptions configures timeouts, restart backoff, and optional transport injection.
type HostOptions struct {
	StartupTimeout  time.Duration
	CallTimeout     time.Duration
	ShutdownTimeout time.Duration
	BaseBackoff     time.Duration
	MaxBackoff      time.Duration
	StableDuration  time.Duration
	Launcher        TransportLauncher
	Handlers        InboundHandlers
	Clock           func() time.Time
}

// ChannelRuntimeStatus summarizes live process and connectivity state for one channel.
type ChannelRuntimeStatus struct {
	ChannelID     string                    `json:"channel_id"`
	DisplayName   string                    `json:"display_name"`
	Enabled       bool                      `json:"enabled"`
	State         channelv1.ConnectionState `json:"state"`
	PID           int                       `json:"pid,omitempty"`
	PluginVersion string                    `json:"plugin_version,omitempty"`
	LatencyMs     int64                     `json:"latency_ms,omitempty"`
	LastError     string                    `json:"last_error,omitempty"`
	Details       string                    `json:"details,omitempty"`
	RestartCount  int                       `json:"restart_count,omitempty"`
	UpdatedAt     time.Time                 `json:"updated_at"`
	Capabilities  channelv1.Capabilities    `json:"capabilities"`
	Limits        channelv1.Limits          `json:"limits"`
}

// PluginHost supervises out-of-process channel plugins with backoff restarts and drain shutdown.
type PluginHost struct {
	startupTimeout  time.Duration
	callTimeout     time.Duration
	shutdownTimeout time.Duration
	baseBackoff     time.Duration
	maxBackoff      time.Duration
	stableDuration  time.Duration
	launcher        TransportLauncher
	now             func() time.Time

	handlersMu sync.RWMutex
	handlers   InboundHandlers

	mu       sync.Mutex
	closed   bool
	channels map[string]*managedChannel
}

type pluginInstance struct {
	peer      *jsonlrpc.Peer
	transport *PluginTransport
	pid       int
	startedAt time.Time
	closeOnce sync.Once
}

type managedChannel struct {
	host     *PluginHost
	manifest channelv1.Manifest

	mu           sync.Mutex
	gen          uint64
	enabled      bool
	cfg          channelv1.ConfigureParams
	inst         *pluginInstance
	stopLoop     context.CancelFunc
	loopDone     chan struct{}
	status       ChannelRuntimeStatus
	restartCount int
}

// NewHost creates a PluginHost with bounded startup, call, shutdown, and restart settings.
func NewHost(opts HostOptions) *PluginHost {
	h := &PluginHost{
		startupTimeout:  defaultDuration(opts.StartupTimeout, DefaultStartupTimeout),
		callTimeout:     defaultDuration(opts.CallTimeout, DefaultCallTimeout),
		shutdownTimeout: defaultDuration(opts.ShutdownTimeout, DefaultShutdownTimeout),
		baseBackoff:     defaultDuration(opts.BaseBackoff, DefaultBaseBackoff),
		maxBackoff:      defaultDuration(opts.MaxBackoff, DefaultMaxBackoff),
		stableDuration:  defaultDuration(opts.StableDuration, DefaultStableDuration),
		launcher:        opts.Launcher,
		handlers:        opts.Handlers,
		now:             opts.Clock,
		channels:        make(map[string]*managedChannel),
	}
	if h.launcher == nil {
		h.launcher = launchSubprocessTransport
	}
	if h.now == nil {
		h.now = func() time.Time { return time.Now().UTC() }
	}
	return h
}

// SetInboundHandlers updates the callbacks handling plugin-initiated requests and notifications.
func (h *PluginHost) SetInboundHandlers(handlers InboundHandlers) {
	h.handlersMu.Lock()
	h.handlers = handlers
	h.handlersMu.Unlock()
}

// RegisterManifest validates and registers a channel plugin manifest on the host.
func (h *PluginHost) RegisterManifest(m channelv1.Manifest) error {
	norm, err := NormalizeManifest(m)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHostClosed
	}
	if existing, ok := h.channels[norm.ID]; ok {
		existing.mu.Lock()
		existing.manifest = norm
		existing.status.DisplayName = norm.DisplayName
		existing.status.Capabilities = norm.Capabilities
		existing.status.Limits = norm.Limits
		existing.mu.Unlock()
		return nil
	}
	h.channels[norm.ID] = &managedChannel{
		host:     h,
		manifest: norm,
		status: ChannelRuntimeStatus{
			ChannelID:    norm.ID,
			DisplayName:  norm.DisplayName,
			State:        channelv1.StateDisconnected,
			UpdatedAt:    h.now(),
			Capabilities: norm.Capabilities,
			Limits:       norm.Limits,
		},
	}
	return nil
}

// LoadManifests discovers and registers all valid manifests under <dataDir>/plugins/channels.d.
func (h *PluginHost) LoadManifests(dataDir string) (int, error) {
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

// ListManifests returns a sorted defensive copy of registered channel manifests.
func (h *PluginHost) ListManifests() []channelv1.Manifest {
	h.mu.Lock()
	ids := make([]string, 0, len(h.channels))
	for id := range h.channels {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]channelv1.Manifest, 0, len(ids))
	for _, id := range ids {
		mc := h.channels[id]
		mc.mu.Lock()
		out = append(out, CloneManifest(mc.manifest))
		mc.mu.Unlock()
	}
	h.mu.Unlock()
	return out
}

// Configure updates channel configuration and starts, reconfigures, or stops the plugin.
func (h *PluginHost) Configure(ctx context.Context, channelID string, cfg channelv1.ConfigureParams) error {
	mc, err := h.lookupChannel(channelID)
	if err != nil {
		return err
	}
	cfgCopy := cloneConfigureParams(cfg)
	if !cfgCopy.Enabled {
		return mc.disable(ctx, "disabled")
	}
	return mc.enableAndConfigure(ctx, cfgCopy)
}

// TestConnection verifies channel connectivity via channel.test on a live or ephemeral plugin.
func (h *PluginHost) TestConnection(
	ctx context.Context,
	channelID string,
	params channelv1.TestParams,
) (channelv1.TestResult, error) {
	mc, err := h.lookupChannel(channelID)
	if err != nil {
		return channelv1.TestResult{}, err
	}
	inst := mc.currentInstance()
	if inst != nil {
		callCtx, cancel := withDefaultTimeout(ctx, h.callTimeout)
		defer cancel()
		var res channelv1.TestResult
		if err := inst.peer.Call(callCtx, channelv1.MethodChannelTest, params, &res); err != nil {
			return channelv1.TestResult{}, err
		}
		return res, nil
	}

	mc.mu.Lock()
	manifest := CloneManifest(mc.manifest)
	mc.mu.Unlock()

	startCtx, cancel := withDefaultTimeout(ctx, h.startupTimeout)
	defer cancel()
	ephemeral, _, err := h.spawnAndInitialize(startCtx, manifest, nil)
	if err != nil {
		return channelv1.TestResult{}, err
	}
	defer ephemeral.shutdown(h.shutdownTimeout, "test_complete")

	callCtx, callCancel := withDefaultTimeout(ctx, h.callTimeout)
	defer callCancel()
	var res channelv1.TestResult
	if err := ephemeral.peer.Call(callCtx, channelv1.MethodChannelTest, params, &res); err != nil {
		return channelv1.TestResult{}, err
	}
	return res, nil
}

// PublishSurface calls surface.publish on the running channel plugin.
func (h *PluginHost) PublishSurface(
	ctx context.Context,
	channelID string,
	params channelv1.SurfacePublishParams,
) (channelv1.SurfacePublishResult, error) {
	var res channelv1.SurfacePublishResult
	err := h.callChannel(ctx, channelID, channelv1.MethodSurfacePublish, params, &res)
	return res, err
}

// UpdateSurface calls surface.update on the running channel plugin.
func (h *PluginHost) UpdateSurface(
	ctx context.Context,
	channelID string,
	params channelv1.SurfaceUpdateParams,
) (channelv1.SurfaceUpdateResult, error) {
	var res channelv1.SurfaceUpdateResult
	err := h.callChannel(ctx, channelID, channelv1.MethodSurfaceUpdate, params, &res)
	return res, err
}

// AlertSurface calls surface.alert on the running channel plugin.
func (h *PluginHost) AlertSurface(
	ctx context.Context,
	channelID string,
	params channelv1.SurfaceAlertParams,
) (channelv1.SurfaceAlertResult, error) {
	var res channelv1.SurfaceAlertResult
	err := h.callChannel(ctx, channelID, channelv1.MethodSurfaceAlert, params, &res)
	return res, err
}

// ReplyChat calls chat.reply on the running channel plugin.
func (h *PluginHost) ReplyChat(
	ctx context.Context,
	channelID string,
	params channelv1.ChatReplyParams,
) (channelv1.ChatReplyResult, error) {
	var res channelv1.ChatReplyResult
	err := h.callChannel(ctx, channelID, channelv1.MethodChatReply, params, &res)
	return res, err
}

// PromptApproval calls approval.prompt on the running channel plugin.
func (h *PluginHost) PromptApproval(
	ctx context.Context,
	channelID string,
	params channelv1.ApprovalPromptParams,
) (channelv1.ApprovalPromptResult, error) {
	var res channelv1.ApprovalPromptResult
	err := h.callChannel(ctx, channelID, channelv1.MethodApprovalPrompt, params, &res)
	return res, err
}

// Status returns the current runtime status snapshot for channelID.
func (h *PluginHost) Status(channelID string) (ChannelRuntimeStatus, bool) {
	mc, err := h.lookupChannel(channelID)
	if err != nil {
		return ChannelRuntimeStatus{}, false
	}
	mc.mu.Lock()
	st := mc.status
	mc.mu.Unlock()
	return st, true
}

// AllStatuses returns runtime status snapshots for all registered channels sorted by ID.
func (h *PluginHost) AllStatuses() []ChannelRuntimeStatus {
	h.mu.Lock()
	ids := make([]string, 0, len(h.channels))
	for id := range h.channels {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]ChannelRuntimeStatus, 0, len(ids))
	for _, id := range ids {
		mc := h.channels[id]
		mc.mu.Lock()
		out = append(out, mc.status)
		mc.mu.Unlock()
	}
	h.mu.Unlock()
	return out
}

// ShutdownAll gracefully stops every running channel plugin within the bounded drain timeout.
func (h *PluginHost) ShutdownAll(ctx context.Context) error {
	h.mu.Lock()
	h.closed = true
	list := make([]*managedChannel, 0, len(h.channels))
	for _, mc := range h.channels {
		list = append(list, mc)
	}
	h.mu.Unlock()

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, mc := range list {
		wg.Add(1)
		go func(c *managedChannel) {
			defer wg.Done()
			if err := c.disable(ctx, "daemon_drain"); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}(mc)
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (h *PluginHost) lookupChannel(channelID string) (*managedChannel, error) {
	id := strings.ToLower(strings.TrimSpace(channelID))
	h.mu.Lock()
	defer h.mu.Unlock()
	mc, ok := h.channels[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrChannelNotFound, channelID)
	}
	return mc, nil
}

func (h *PluginHost) callChannel(ctx context.Context, channelID, method string, params, out any) error {
	mc, err := h.lookupChannel(channelID)
	if err != nil {
		return err
	}
	inst := mc.currentInstance()
	if inst == nil {
		return fmt.Errorf("%w: %s", ErrChannelNotRunning, channelID)
	}
	callCtx, cancel := withDefaultTimeout(ctx, h.callTimeout)
	defer cancel()
	if err := inst.peer.Call(callCtx, method, params, out); err != nil {
		if errors.Is(err, jsonlrpc.ErrPeerClosed) {
			return fmt.Errorf("%w: %w", ErrChannelNotRunning, err)
		}
		return err
	}
	return nil
}

func (mc *managedChannel) currentInstance() *pluginInstance {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	return mc.inst
}

func (mc *managedChannel) enableAndConfigure(ctx context.Context, cfg channelv1.ConfigureParams) error {
	mc.mu.Lock()
	existing := mc.inst
	mc.enabled = true
	mc.cfg = cfg
	mc.status.Enabled = true
	mc.status.UpdatedAt = mc.host.now()
	mc.mu.Unlock()

	if existing != nil {
		callCtx, cancel := withDefaultTimeout(ctx, mc.host.callTimeout)
		defer cancel()
		var res channelv1.ConfigureResult
		if err := existing.peer.Call(callCtx, channelv1.MethodChannelConfigure, cfg, &res); err == nil {
			mc.applyConfigureResult(res)
			if !res.OK {
				return configureRejectedError(res)
			}
			return nil
		}
	}

	if err := mc.stopSupervisor(ctx, "reconfigure"); err != nil {
		return err
	}

	mc.mu.Lock()
	mc.gen++
	myGen := mc.gen
	mc.enabled = true
	mc.cfg = cfg
	mc.status.Enabled = true
	mc.status.State = channelv1.StateConnecting
	mc.status.LastError = ""
	mc.status.UpdatedAt = mc.host.now()
	manifest := CloneManifest(mc.manifest)
	mc.mu.Unlock()

	startCtx, cancel := withDefaultTimeout(ctx, mc.host.startupTimeout)
	defer cancel()
	inst, initRes, cfgRes, err := mc.host.startConfiguredInstance(startCtx, manifest, cfg, mc)
	if err != nil {
		mc.mu.Lock()
		if mc.gen == myGen {
			mc.status.State = channelv1.StateError
			mc.status.LastError = err.Error()
			mc.status.UpdatedAt = mc.host.now()
		}
		mc.mu.Unlock()
		return err
	}

	loopCtx, stopLoop := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	mc.mu.Lock()
	if mc.gen != myGen || !mc.enabled {
		mc.mu.Unlock()
		stopLoop()
		close(loopDone)
		inst.shutdown(mc.host.shutdownTimeout, "superseded")
		return nil
	}
	mc.inst = inst
	mc.stopLoop = stopLoop
	mc.loopDone = loopDone
	mc.applyInitAndConfigureLocked(inst, initRes, cfgRes)
	mc.mu.Unlock()

	go mc.superviseLoop(loopCtx, myGen, inst, loopDone)
	return nil
}

func (mc *managedChannel) disable(ctx context.Context, reason string) error {
	mc.mu.Lock()
	mc.gen++
	mc.enabled = false
	mc.status.Enabled = false
	mc.mu.Unlock()

	err := mc.stopSupervisor(ctx, reason)

	mc.mu.Lock()
	mc.status.State = channelv1.StateDisconnected
	mc.status.PID = 0
	mc.status.UpdatedAt = mc.host.now()
	mc.mu.Unlock()
	return err
}

func (mc *managedChannel) stopSupervisor(ctx context.Context, reason string) error {
	mc.mu.Lock()
	inst := mc.inst
	mc.inst = nil
	stopLoop := mc.stopLoop
	mc.stopLoop = nil
	loopDone := mc.loopDone
	mc.loopDone = nil
	mc.mu.Unlock()

	if stopLoop != nil {
		stopLoop()
	}
	timeout := mc.host.shutdownTimeout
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
	return nil
}

func (mc *managedChannel) superviseLoop(
	loopCtx context.Context,
	myGen uint64,
	current *pluginInstance,
	done chan struct{},
) {
	defer close(done)
	backoff := mc.host.baseBackoff

	for {
		select {
		case <-loopCtx.Done():
			return
		case <-current.peer.Done():
		}

		uptime := time.Since(current.startedAt)
		readErr := current.peer.Err()
		current.shutdown(mc.host.shutdownTimeout, "reap_exited")

		if uptime >= mc.host.stableDuration {
			backoff = mc.host.baseBackoff
		}

		mc.mu.Lock()
		if mc.gen != myGen || !mc.enabled || loopCtx.Err() != nil {
			if mc.inst == current {
				mc.inst = nil
			}
			mc.mu.Unlock()
			return
		}
		if mc.inst == current {
			mc.inst = nil
		}
		mc.restartCount++
		mc.status.RestartCount = mc.restartCount
		mc.status.PID = 0
		mc.status.State = channelv1.StateError
		if readErr != nil {
			mc.status.LastError = readErr.Error()
		} else {
			mc.status.LastError = "plugin process exited unexpectedly"
		}
		mc.status.UpdatedAt = mc.host.now()
		mc.mu.Unlock()

		var nextInst *pluginInstance
		var initRes channelv1.InitializeResult
		var cfgRes channelv1.ConfigureResult
		for {
			timer := time.NewTimer(backoff)
			select {
			case <-loopCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(backoff*2, mc.host.maxBackoff)

			mc.mu.Lock()
			if mc.gen != myGen || !mc.enabled || loopCtx.Err() != nil {
				mc.mu.Unlock()
				return
			}
			manifest := CloneManifest(mc.manifest)
			cfg := cloneConfigureParams(mc.cfg)
			mc.status.State = channelv1.StateConnecting
			mc.status.UpdatedAt = mc.host.now()
			mc.mu.Unlock()

			startCtx, cancel := context.WithTimeout(loopCtx, mc.host.startupTimeout)
			var err error
			nextInst, initRes, cfgRes, err = mc.host.startConfiguredInstance(startCtx, manifest, cfg, mc)
			cancel()
			if err == nil {
				break
			}
			mc.mu.Lock()
			if mc.gen == myGen {
				mc.status.State = channelv1.StateError
				mc.status.LastError = err.Error()
				mc.status.UpdatedAt = mc.host.now()
			}
			mc.mu.Unlock()
			if loopCtx.Err() != nil {
				return
			}
		}

		mc.mu.Lock()
		if mc.gen != myGen || !mc.enabled || loopCtx.Err() != nil {
			mc.mu.Unlock()
			nextInst.shutdown(mc.host.shutdownTimeout, "superseded")
			return
		}
		mc.inst = nextInst
		mc.applyInitAndConfigureLocked(nextInst, initRes, cfgRes)
		mc.mu.Unlock()
		current = nextInst
	}
}

func (mc *managedChannel) applyInitAndConfigureLocked(
	inst *pluginInstance,
	initRes channelv1.InitializeResult,
	cfgRes channelv1.ConfigureResult,
) {
	mc.status.PID = inst.pid
	if strings.TrimSpace(initRes.PluginVersion) != "" {
		mc.status.PluginVersion = strings.TrimSpace(initRes.PluginVersion)
	}
	if cfgRes.State.Valid() {
		mc.status.State = cfgRes.State
	} else if mc.status.State == channelv1.StateConnecting || mc.status.State == channelv1.StateDisconnected {
		mc.status.State = channelv1.StateConnected
	}
	mc.status.LastError = ""
	if cfgRes.Message != "" {
		mc.status.Details = cfgRes.Message
	}
	mc.status.UpdatedAt = mc.host.now()
}

func (mc *managedChannel) applyConfigureResult(res channelv1.ConfigureResult) {
	mc.mu.Lock()
	if !res.OK {
		mc.status.State = channelv1.StateError
		mc.status.LastError = configureRejectedMessage(res)
	} else {
		if res.State.Valid() {
			mc.status.State = res.State
		}
		mc.status.LastError = ""
	}
	if res.Message != "" {
		mc.status.Details = res.Message
	}
	mc.status.UpdatedAt = mc.host.now()
	mc.mu.Unlock()
}

func configureRejectedMessage(res channelv1.ConfigureResult) string {
	if msg := strings.TrimSpace(res.Message); msg != "" {
		return msg
	}
	return "channel plugin rejected configuration"
}

func configureRejectedError(res channelv1.ConfigureResult) error {
	return errors.New("channels: " + configureRejectedMessage(res))
}

func (h *PluginHost) startConfiguredInstance(
	handshakeCtx context.Context,
	manifest channelv1.Manifest,
	cfg channelv1.ConfigureParams,
	mc *managedChannel,
) (*pluginInstance, channelv1.InitializeResult, channelv1.ConfigureResult, error) {
	inst, initRes, err := h.spawnAndInitialize(handshakeCtx, manifest, mc)
	if err != nil {
		return nil, channelv1.InitializeResult{}, channelv1.ConfigureResult{}, err
	}
	stopCancel := context.AfterFunc(handshakeCtx, func() {
		inst.forceKill()
	})
	var cfgRes channelv1.ConfigureResult
	cfgErr := inst.peer.Call(handshakeCtx, channelv1.MethodChannelConfigure, cfg, &cfgRes)
	stopCancel()
	if cfgErr != nil {
		inst.shutdown(h.shutdownTimeout, "configure_failed")
		return nil, channelv1.InitializeResult{}, channelv1.ConfigureResult{}, annotateStderr(cfgErr, inst.transport.Stderr)
	}
	if !cfgRes.OK {
		inst.shutdown(h.shutdownTimeout, "configure_rejected")
		return nil, channelv1.InitializeResult{}, cfgRes, configureRejectedError(cfgRes)
	}
	return inst, initRes, cfgRes, nil
}

func (h *PluginHost) spawnAndInitialize(
	handshakeCtx context.Context,
	manifest channelv1.Manifest,
	mc *managedChannel,
) (*pluginInstance, channelv1.InitializeResult, error) {
	if err := handshakeCtx.Err(); err != nil {
		return nil, channelv1.InitializeResult{}, err
	}
	tr, err := h.launcher(manifest)
	if err != nil {
		return nil, channelv1.InitializeResult{}, err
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
	channelID := manifest.ID
	inst.peer = jsonlrpc.NewPeerPaused(tr.Reader, tr.Writer, jsonlrpc.StreamCloser(tr.Reader, tr.Writer), jsonlrpc.Config{
		OnNotification: func(method string, params json.RawMessage) {
			h.handleNotification(channelID, mc, method, params)
		},
		OnRequest: func(ctx context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			return h.handleRequest(ctx, channelID, method, params)
		},
	})
	inst.peer.Start()

	stopCancel := context.AfterFunc(handshakeCtx, func() {
		inst.forceKill()
	})
	var initRes channelv1.InitializeResult
	initErr := inst.peer.Call(handshakeCtx, channelv1.MethodChannelInitialize, channelv1.InitializeParams{
		ProtocolVersion: channelv1.ProtocolVersion,
		Client:          "neowarp",
		ClientVersion:   hostClientVersion(),
	}, &initRes)
	stopCancel()
	if initErr != nil {
		inst.shutdown(h.shutdownTimeout, "init_failed")
		return nil, channelv1.InitializeResult{}, annotateStderr(initErr, tr.Stderr)
	}
	if initRes.ProtocolVersion != 0 && initRes.ProtocolVersion != channelv1.ProtocolVersion {
		inst.shutdown(h.shutdownTimeout, "protocol_mismatch")
		return nil, channelv1.InitializeResult{}, fmt.Errorf(
			"%w: plugin returned %d, want %d", ErrUnsupportedProtocol, initRes.ProtocolVersion, channelv1.ProtocolVersion,
		)
	}
	return inst, initRes, nil
}

func (h *PluginHost) handleNotification(channelID string, mc *managedChannel, method string, params json.RawMessage) {
	if method != channelv1.NotificationChannelStatus {
		return
	}
	var note channelv1.ChannelStatusNotification
	if err := json.Unmarshal(params, &note); err != nil {
		return
	}
	if mc != nil {
		mc.mu.Lock()
		if note.State.Valid() {
			mc.status.State = note.State
		}
		if note.LatencyMs > 0 {
			mc.status.LatencyMs = note.LatencyMs
		}
		mc.status.LastError = note.Error
		if note.Details != "" {
			mc.status.Details = note.Details
		}
		mc.status.UpdatedAt = h.now()
		mc.mu.Unlock()
	}
	h.handlersMu.RLock()
	cb := h.handlers.OnStatus
	h.handlersMu.RUnlock()
	if cb != nil {
		cb(channelID, note)
	}
}

func (h *PluginHost) handleRequest(
	ctx context.Context,
	channelID string,
	method string,
	params json.RawMessage,
) (any, *jsonlrpc.RPCError) {
	h.handlersMu.RLock()
	handlers := h.handlers
	h.handlersMu.RUnlock()

	switch method {
	case channelv1.MethodInboundMessage:
		var req channelv1.InboundMessageParams
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &jsonlrpc.RPCError{Code: -32602, Message: "invalid inbound.message params"}
		}
		if handlers.OnInboundMessage == nil {
			return channelv1.InboundMessageResult{Accepted: false, Error: "inbound message handler not configured"}, nil
		}
		res, err := handlers.OnInboundMessage(ctx, channelID, req)
		if err != nil {
			return nil, &jsonlrpc.RPCError{Code: -32000, Message: err.Error()}
		}
		return res, nil

	case channelv1.MethodInboundAction:
		var req channelv1.InboundActionParams
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &jsonlrpc.RPCError{Code: -32602, Message: "invalid inbound.action params"}
		}
		if handlers.OnInboundAction == nil {
			return channelv1.InboundActionResult{OK: false, Error: "inbound action handler not configured"}, nil
		}
		res, err := handlers.OnInboundAction(ctx, channelID, req)
		if err != nil {
			return nil, &jsonlrpc.RPCError{Code: -32000, Message: err.Error()}
		}
		return res, nil

	case channelv1.MethodHostCapturePreview:
		var req channelv1.CapturePreviewParams
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &jsonlrpc.RPCError{Code: -32602, Message: "invalid host.capture_preview params"}
		}
		if handlers.OnCapturePreview == nil {
			return channelv1.CapturePreviewResult{Available: false, Reason: "unavailable"}, nil
		}
		res, err := handlers.OnCapturePreview(ctx, channelID, req)
		if err != nil {
			return nil, &jsonlrpc.RPCError{Code: -32000, Message: err.Error()}
		}
		return res, nil

	default:
		return nil, &jsonlrpc.RPCError{Code: -32601, Message: "method not found: " + method}
	}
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
				_ = inst.peer.Call(callCtx, channelv1.MethodChannelShutdown, channelv1.ShutdownParams{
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

func launchSubprocessTransport(manifest channelv1.Manifest) (*PluginTransport, error) {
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
	resolved, err := procspawn.ResolveLaunch(spec, runtime.GOOS)
	if err != nil {
		_ = job.Close()
		return nil, err
	}
	if resolved.VerbatimCmdLine != "" {
		piped, serr := procspawn.StartPiped(nil, spec)
		if serr != nil {
			_ = job.Close()
			return nil, serr
		}
		return &PluginTransport{
			Reader: piped.Stdout,
			Writer: piped.Stdin,
			Proc:   piped.Process,
			Job:    job,
			Stderr: stderrBuf,
		}, nil
	}

	cmd := exec.Command(resolved.Program, resolved.Args...)
	procutil.HideWindow(cmd)
	cmd.Dir = resolved.Dir
	cmd.Env = resolved.Env
	cmd.Stderr = stderrBuf
	stdinW, err := cmd.StdinPipe()
	if err != nil {
		_ = job.Close()
		return nil, err
	}
	stdoutR, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinW.Close()
		_ = job.Close()
		return nil, err
	}
	jp, err := procutil.StartInJob(cmd, spec.JobOpts)
	if err != nil {
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = job.Close()
		return nil, err
	}
	return &PluginTransport{
		Reader: stdoutR,
		Writer: stdinW,
		Proc:   jp,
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

func cloneConfigureParams(cfg channelv1.ConfigureParams) channelv1.ConfigureParams {
	return channelv1.ConfigureParams{
		Enabled:  cfg.Enabled,
		Settings: maps.Clone(cfg.Settings),
		Secrets:  maps.Clone(cfg.Secrets),
	}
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

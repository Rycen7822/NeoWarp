package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/desktop/approvals"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/pdf"
	"github.com/Rycen7822/NeoWarp/internal/desktop/research"
	"github.com/Rycen7822/NeoWarp/internal/extensions"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
)

// ErrDeactivated is returned when an in-flight optional activation (such as
// ActivatePlugin or ConnectDaemon) completes after DeactivateAllOptional or
// Close has already advanced the deactivation generation.
var ErrDeactivated = errors.New("desktop: ade host deactivated while operation was in flight")

// DaemonDialFunc connects an on-demand local JSON-RPC 2.0 client to neowarpd.
type DaemonDialFunc func(ctx context.Context, ep ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error)

// DaemonSpawnFunc launches an on-demand local neowarpd process without stealing
// focus and returns an io.Closer handle that stops the spawned process.
type DaemonSpawnFunc func(ctx context.Context, dataDir string, ep ipc.Endpoint) (io.Closer, error)

// ADEHostConfig configures the on-demand desktop ADE module host.
// Constructing an ADEHost spawns ZERO Node.js processes, ZERO neowarpd
// processes, ZERO SQLite connections, ZERO Python kernels, ZERO browser
// workers, ZERO timers, and ZERO research goroutines.
type ADEHostConfig struct {
	DataDir       string
	WorkspaceRoot string
	Tokens        kit.Tokens

	// ExtensionHostOptions customizes the lazy TypeScript ExtensionHost.
	ExtensionHostOptions extensions.HostOptions
	// PluginDiscoveryRoots optionally registers static plugin manifests at
	// startup (data-only; zero Node.js processes spawned).
	PluginDiscoveryRoots []extensions.DiscoveryRoot

	// DeclarativeCallbacks wires user interactions from declarative views.
	DeclarativeCallbacks declarative.HostCallbacks

	// PolicyEngine optionally supplies an existing L0-L3 policy engine.
	// When nil, one is lazily initialized on first approvals access.
	PolicyEngine *policy.Engine

	// ResearchArtifactLimits optionally overrides Vibe Research artifact limits.
	ResearchArtifactLimits research.ArtifactLimits

	// PDF hooks and limits used only when PDFService is lazily opened.
	PDFLimits         pdf.Limits
	PDFNativeViewer   pdf.NativeViewerHook
	PDFSystemLauncher pdf.SystemLauncherHook

	// DaemonDialer optionally overrides ipc.Dial for on-demand neowarpd IPC.
	DaemonDialer       DaemonDialFunc
	DaemonSpawner      DaemonSpawnFunc
	DaemonClientConfig ipc.ClientConfig

	// BotsKeepDaemonAlive preserves an on-demand spawned neowarpd across Close.
	BotsKeepDaemonAlive bool
	// BotsActions optionally supplies default UI action callbacks for the Bots module.
	BotsActions botsui.BotActions

	// OnCopy optionally handles clipboard copy requests from ADE panels.
	OnCopy func(string) error
}

// ADEDiagnostics reports the live overhead and activation state of all optional
// ADE modules attached to the native desktop shell.
type ADEDiagnostics struct {
	BasicModeClean     bool
	OptionalProcesses  int
	ActiveRuntimeRefs  int
	ActiveTimers       int
	SQLiteConnections  int
	PythonKernels      int
	BrowserWorkers     int
	ResearchGoroutines int

	RegisteredPlugins  int
	LiveNodeProcesses  int
	ResearchActive     bool
	PDFActive          bool
	PDFActiveDocuments int64
	DaemonConnected    bool
	DeclarativeActive  bool
	DeclarativeStreams int
	ApprovalsPending   int
	ApprovalsActive    bool
	ChatActive         bool
	ChatSessions       int
	BotsActive         bool
	BotsDaemonSpawned  bool
}

// DeclarativeHost wraps P2's declarative.Registry and ViewController with the
// real P4 native vector chart renderer registered on KindChart (zero WebView).
type DeclarativeHost struct {
	applyMu          sync.Mutex
	mu               sync.RWMutex
	tokens           kit.Tokens
	callbacks        declarative.HostCallbacks
	registry         *declarative.Registry
	controller       *declarative.ViewController
	chartState       *chart.ChartState
	chartViewID      string
	chartRevision    uint64
	stagedChart      *chart.ChartState
	stagedViewID     string
	stagedRevision   uint64
	stagedPayload    []byte
	chartRenderCount atomic.Int64
	active           bool
	viewRev          *ui.Signal[uint64]
}

// NewDeclarativeHost constructs a native DeclarativeHost with all 8 protocol
// view kinds plus the real P4 native chart renderer registered on KindChart.
func NewDeclarativeHost(tokens kit.Tokens, callbacks declarative.HostCallbacks) *DeclarativeHost {
	reg := declarative.DefaultRegistry()
	ctrl := declarative.NewViewController(tokens, callbacks)
	resolved := ctrl.Tokens()
	dh := &DeclarativeHost{
		tokens:     resolved,
		callbacks:  callbacks,
		registry:   reg,
		controller: ctrl,
		chartState: chart.NewChartState(resolved),
		viewRev:    ui.NewSignal[uint64](1),
	}
	reg.RegisterChartRenderer(dh.renderNativeChart)
	return dh
}

// Registry returns the declarative renderer registry with P4 native chart hook.
func (dh *DeclarativeHost) Registry() *declarative.Registry { return dh.registry }

// Controller returns the active declarative ViewController.
func (dh *DeclarativeHost) Controller() *declarative.ViewController {
	dh.mu.RLock()
	defer dh.mu.RUnlock()
	return dh.controller
}

// ChartState returns the P4 native chart.ChartState backing KindChart views.
func (dh *DeclarativeHost) ChartState() *chart.ChartState {
	dh.mu.RLock()
	defer dh.mu.RUnlock()
	return dh.chartState
}

// NativeChartRenderCount returns how many times the P4 native chart hook rendered.
func (dh *DeclarativeHost) NativeChartRenderCount() int64 {
	return dh.chartRenderCount.Load()
}

// Active reports whether a declarative snapshot or stream is currently loaded.
func (dh *DeclarativeHost) Active() bool {
	dh.mu.RLock()
	defer dh.mu.RUnlock()
	return dh.active
}

// HasActiveStream reports whether an open declarative Markdown stream exists.
func (dh *DeclarativeHost) HasActiveStream() bool {
	dh.mu.RLock()
	ctrl := dh.controller
	dh.mu.RUnlock()
	if ctrl == nil {
		return false
	}
	return ctrl.StreamBuffer() != nil
}

// SetTokens propagates updated theme tokens to the declarative controller and
// native P4 chart state.
func (dh *DeclarativeHost) SetTokens(tokens kit.Tokens) {
	dh.mu.Lock()
	dh.tokens = tokens
	ctrl := dh.controller
	cs := dh.chartState
	dh.mu.Unlock()
	if cs != nil {
		cs.SetTokens(tokens)
	}
	if ctrl != nil {
		ctrl.SetTokens(tokens)
	}
}

// ApplyEnvelope validates and applies a ViewEnvelope, committing the P4 native
// chart state only after the ViewController accepts the snapshot so rejected
// envelopes leave existing chart state untouched.
func (dh *DeclarativeHost) ApplyEnvelope(env viewsv1.ViewEnvelope) error {
	if err := env.Validate(); err != nil {
		return err
	}
	return dh.applyWithStagedChart(
		env.Kind, env.ViewID, env.Revision, env.Payload,
		func(ctrl *declarative.ViewController) error { return ctrl.ApplyEnvelope(env) },
		func(promoted bool) {
			dh.mu.Lock()
			if !promoted {
				dh.chartViewID = ""
				dh.chartRevision = 0
			}
			dh.active = true
			dh.mu.Unlock()
		},
	)
}

// ApplyEnvelopeJSON decodes and applies a ViewEnvelope JSON payload.
func (dh *DeclarativeHost) ApplyEnvelopeJSON(raw []byte) error {
	env, err := declarative.DecodeEnvelopeJSON(raw)
	if err != nil {
		return err
	}
	return dh.ApplyEnvelope(env)
}

// ApplyPatch applies an optimistic ViewPatch and commits native P4 chart state
// only after ViewController accepts the patch, ensuring stale, frozen, or
// mismatched patches never overwrite the rendered chart.
func (dh *DeclarativeHost) ApplyPatch(patch viewsv1.ViewPatch) error {
	return dh.applyWithStagedChart(
		patch.Kind, patch.ViewID, patch.Revision, patch.Payload,
		func(ctrl *declarative.ViewController) error { return ctrl.ApplyPatch(patch) },
		nil,
	)
}

func (dh *DeclarativeHost) applyWithStagedChart(
	kind viewsv1.ViewKind,
	viewID string,
	rev uint64,
	payload []byte,
	apply func(*declarative.ViewController) error,
	afterCommit func(promoted bool),
) error {
	dh.applyMu.Lock()
	defer dh.applyMu.Unlock()

	var staged *chart.ChartState
	if kind == viewsv1.KindChart {
		cs, err := dh.buildStagedChartState(viewID, payload)
		if err != nil {
			return err
		}
		staged = cs
		dh.mu.Lock()
		dh.stagedChart = staged
		dh.stagedViewID = viewID
		dh.stagedRevision = rev
		dh.stagedPayload = append([]byte(nil), payload...)
		dh.mu.Unlock()
		defer func() {
			if staged != nil {
				dh.mu.Lock()
				dh.clearStagedChartLocked()
				dh.mu.Unlock()
				staged.Close()
			}
		}()
	}

	dh.mu.RLock()
	ctrl := dh.controller
	dh.mu.RUnlock()
	if err := apply(ctrl); err != nil {
		return err
	}

	promoted := staged != nil
	if promoted {
		dh.promoteStagedChart(staged, viewID, rev)
		staged = nil
	}
	if afterCommit != nil {
		afterCommit(promoted)
	}
	return nil
}

// AppendStreamChunk appends an incremental stream chunk to the active
// declarative Markdown view.
func (dh *DeclarativeHost) AppendStreamChunk(chunk viewsv1.StreamChunk) error {
	dh.mu.RLock()
	ctrl := dh.controller
	dh.mu.RUnlock()
	if err := ctrl.AppendStreamChunk(chunk); err != nil {
		return err
	}
	dh.mu.Lock()
	dh.active = true
	dh.mu.Unlock()
	return nil
}

// ClearStreams releases active declarative streams, snapshots, and cached P4
// chart fallback buffers, returning the declarative host to baseline.
func (dh *DeclarativeHost) ClearStreams() {
	dh.applyMu.Lock()
	defer dh.applyMu.Unlock()

	dh.mu.Lock()
	oldChart := dh.chartState
	toks := dh.tokens
	cbs := dh.callbacks
	dh.chartState = chart.NewChartState(toks)
	dh.chartViewID = ""
	dh.chartRevision = 0
	dh.controller = declarative.NewViewController(toks, cbs)
	dh.active = false
	dh.mu.Unlock()

	if oldChart != nil {
		oldChart.Close()
	}
	dh.viewRev.Update(func(v uint64) uint64 { return v + 1 })
}

// View renders the native declarative host panel inside a MyGo ui.View tree.
func (dh *DeclarativeHost) View(onClose func()) ui.Element {
	return ui.Box().Label("ADE Declarative Host").Children(func() {
		ui.Dynamic(func() {
			_ = dh.viewRev.Get()
			dh.mu.RLock()
			ctrl := dh.controller
			reg := dh.registry
			dh.mu.RUnlock()
			ui.Untrack(func() struct{} {
				declarative.HostView(declarative.HostViewProps{
					Controller: ctrl,
					Registry:   reg,
					Label:      "ADE Declarative View",
					OnClose:    onClose,
				})
				return struct{}{}
			})
		})
	})
}

func (dh *DeclarativeHost) buildStagedChartState(viewID string, payload []byte) (*chart.ChartState, error) {
	decoded, err := declarative.DecodeViewSpec(viewsv1.KindChart, payload)
	if err != nil {
		return nil, err
	}
	vSpec, ok := decoded.(viewsv1.ChartSpec)
	if !ok {
		return nil, fmt.Errorf("desktop: unexpected chart spec type %T", decoded)
	}
	rSpec, err := chart.FromViewsChartSpec(viewID, vSpec)
	if err != nil {
		return nil, err
	}
	dh.mu.RLock()
	toks := dh.tokens
	dh.mu.RUnlock()
	cs := chart.NewChartState(toks)
	if err := cs.SetSpec(rSpec, chart.LayoutOptions{}); err != nil {
		cs.Close()
		return nil, err
	}
	return cs, nil
}

func (dh *DeclarativeHost) clearStagedChartLocked() {
	dh.stagedChart = nil
	dh.stagedViewID = ""
	dh.stagedRevision = 0
	dh.stagedPayload = nil
}

func (dh *DeclarativeHost) promoteStagedChart(cs *chart.ChartState, viewID string, rev uint64) {
	dh.mu.Lock()
	old := dh.chartState
	dh.chartState = cs
	dh.chartViewID = viewID
	dh.chartRevision = rev
	dh.clearStagedChartLocked()
	dh.mu.Unlock()
	if old != nil && old != cs {
		old.Close()
	}
}

func (dh *DeclarativeHost) renderNativeChart(
	rc declarative.RenderContext,
	spec viewsv1.ChartSpec,
) ui.Element {
	dh.chartRenderCount.Add(1)

	dh.mu.RLock()
	var selected *chart.ChartState
	if dh.stagedChart != nil &&
		dh.stagedViewID == rc.Envelope.ViewID &&
		dh.stagedRevision == rc.Envelope.Revision &&
		bytes.Equal(dh.stagedPayload, rc.Envelope.Payload) {
		selected = dh.stagedChart
	} else if dh.chartState != nil &&
		dh.chartViewID == rc.Envelope.ViewID &&
		dh.chartRevision == rc.Envelope.Revision {
		selected = dh.chartState
	}
	dh.mu.RUnlock()

	if selected != nil {
		return chart.View(chart.Props{
			State: selected,
			Label: "Native P4 Chart",
		})
	}

	var ephemeral *chart.ChartState
	ui.Untrack(func() struct{} {
		ephemeral = chart.NewChartState(rc.Tokens)
		if rSpec, err := chart.FromViewsChartSpec(rc.Envelope.ViewID, spec); err == nil {
			_ = ephemeral.SetSpec(rSpec, chart.LayoutOptions{})
		}
		return struct{}{}
	})
	return chart.View(chart.Props{
		State: ephemeral,
		Label: "Native P4 Chart",
	})
}

const methodBotRuntimeKeepAlive = "bot.runtime.keep_alive"

type daemonStartFlight struct {
	done     chan struct{}
	refs     int
	gen      uint64
	deactGen uint64
	cancel   context.CancelFunc
	client   *ipc.Client
	err      error
}

// ADEHost manages all optional NeoWarp ADE modules strictly on-demand while
// preserving the zero-overhead basic terminal startup invariant.
type ADEHost struct {
	mu            sync.Mutex
	cfg           ADEHostConfig
	dataDir       string
	workspaceRoot string
	tokens        kit.Tokens
	closed        bool
	deactivateGen uint64
	daemonGen     uint64

	extHost        *extensions.Host
	botEvents      *extensions.BotEventRouter
	pluginLeases   map[string][]*extensions.RuntimeLease
	lastActLatency time.Duration

	declHost *DeclarativeHost

	policyEngine    *policy.Engine
	approvalsState  *approvals.State
	approvalsActive bool

	researchWB *research.WorkbenchState
	pdfSvc     *pdf.Service

	chatSessions        map[string]*chatui.SessionState
	chatDecoders        map[string]*journal.TextAppendDecoder
	chatResyncInFlight  map[string]bool
	chatApplyMu         sync.Mutex
	botsMod             *botsui.Module
	botsEnabled         bool
	botsDaemonSuspended bool
	botsSuspendSynced   bool
	botsToggleGen       uint64
	botsSuspendedGen    uint64
	botsSuspendMu       sync.Mutex
	keepDaemonAlive     bool

	daemonClient   *ipc.Client
	daemonEndpoint ipc.Endpoint
	daemonProc     io.Closer
	daemonFlight   *daemonStartFlight
}

// NewADEHost constructs the desktop ADE module host.
// It registers static plugin manifests only (when PluginDiscoveryRoots is set)
// and spawns ZERO Node processes, ZERO neowarpd processes, ZERO SQLite
// connections, ZERO Python kernels, ZERO browser workers, ZERO timers, and
// ZERO research goroutines.
func NewADEHost(cfg ADEHostConfig) (*ADEHost, error) {
	extHost, err := extensions.NewHost(cfg.ExtensionHostOptions)
	if err != nil {
		return nil, fmt.Errorf("desktop: init extension host: %w", err)
	}
	if len(cfg.PluginDiscoveryRoots) > 0 {
		if _, err := extHost.Registry().Discover(cfg.PluginDiscoveryRoots...); err != nil {
			_ = extHost.Close(context.Background())
			return nil, fmt.Errorf("desktop: discover plugin manifests: %w", err)
		}
	}

	h := &ADEHost{
		cfg:             cfg,
		dataDir:         strings.TrimSpace(cfg.DataDir),
		workspaceRoot:   strings.TrimSpace(cfg.WorkspaceRoot),
		tokens:          cfg.Tokens,
		extHost:         extHost,
		botEvents:       extensions.NewBotEventRouter(extHost),
		pluginLeases:    make(map[string][]*extensions.RuntimeLease),
		policyEngine:    cfg.PolicyEngine,
		keepDaemonAlive: cfg.BotsKeepDaemonAlive,
	}
	if err := extensions.RegisterBotsHostHandlers(extHost.Proxy(), &adeBotsBridge{host: h}); err != nil {
		_ = extHost.Close(context.Background())
		return nil, fmt.Errorf("desktop: register bots host handlers: %w", err)
	}
	return h, nil
}

// ExtensionHost returns the managed TypeScript ExtensionHost (zero Node procs
// until a plugin is explicitly activated).
func (h *ADEHost) ExtensionHost() *extensions.Host {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.extHost
}

// RegisterPluginDir registers a single plugin manifest directory without
// spawning any Node.js process.
func (h *ADEHost) RegisterPluginDir(
	dir string,
	origin extensions.PluginOrigin,
) (extensions.RegisteredPlugin, error) {
	return h.extHost.Registry().RegisterFromDir(dir, origin)
}

// ActivatePlugin explicitly activates pluginID on demand, tracking its
// RuntimeLease so DeactivateAllOptional cleanly tears down every Node process.
func (h *ADEHost) ActivatePlugin(
	ctx context.Context,
	pluginID string,
) (*extensions.RuntimeLease, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, extensions.ErrHostClosed
	}
	gen := h.deactivateGen
	ext := h.extHost
	h.mu.Unlock()

	start := time.Now()
	lease, err := ext.Activate(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	elapsed := time.Since(start)

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = lease.Release(context.Background())
		return nil, extensions.ErrHostClosed
	}
	if h.deactivateGen != gen {
		h.mu.Unlock()
		_ = lease.Release(context.Background())
		return nil, ErrDeactivated
	}
	h.pluginLeases[pluginID] = append(h.pluginLeases[pluginID], lease)
	h.lastActLatency = elapsed
	h.mu.Unlock()
	return lease, nil
}

// LastPluginActivationLatency returns the wall-clock duration of the most
// recent ActivatePlugin call.
func (h *ADEHost) LastPluginActivationLatency() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastActLatency
}

// DeactivatePlugin releases all tracked RuntimeLeases for pluginID and ensures
// its Node host process is terminated when RuntimeRefs reaches zero.
func (h *ADEHost) DeactivatePlugin(ctx context.Context, pluginID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	leases := h.pluginLeases[pluginID]
	delete(h.pluginLeases, pluginID)
	h.mu.Unlock()

	var errs []error
	for _, lease := range leases {
		if err := lease.Release(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if st, err := h.extHost.Status(pluginID); err == nil && (st.RuntimeRefs > 0 || st.ProcessPID > 0) {
		if err := h.extHost.Disable(ctx, pluginID); err != nil {
			errs = append(errs, err)
		}
		_ = h.extHost.Enable(pluginID)
	}
	return errors.Join(errs...)
}

// DeclarativeHost lazily creates and returns the native DeclarativeHost with
// the real P4 vector chart renderer registered on KindChart.
func (h *ADEHost) DeclarativeHost() *DeclarativeHost {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.declHost == nil {
		h.declHost = NewDeclarativeHost(h.tokens, h.cfg.DeclarativeCallbacks)
	}
	return h.declHost
}

// PolicyEngine lazily creates and returns the stateful L0-L3 policy.Engine.
func (h *ADEHost) PolicyEngine() (*policy.Engine, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.policyEngine != nil {
		return h.policyEngine, nil
	}
	eng, err := policy.NewEngine(policy.DefaultEngineConfig())
	if err != nil {
		return nil, err
	}
	h.policyEngine = eng
	return eng, nil
}

// ApprovalsState lazily creates and returns the reactive approvals.State bound
// to the host's policy.Engine without writing signals during UI rendering.
// Call SyncApprovals outside render to pull fresh snapshots from policy.Engine.
func (h *ADEHost) ApprovalsState() *approvals.State {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.approvalsState == nil {
		h.approvalsState = approvals.NewState()
	}
	h.approvalsActive = true
	return h.approvalsState
}

// SyncApprovals refreshes the reactive ApprovalsPanel state from policy.Engine.
func (h *ADEHost) SyncApprovals() error {
	eng, err := h.PolicyEngine()
	if err != nil {
		return err
	}
	st := h.ApprovalsState()
	st.SyncFromEngine(eng)
	return nil
}

// ApproveRequest approves a pending policy request via policy.Engine and syncs
// the ApprovalsPanel state.
func (h *ADEHost) ApproveRequest(
	requestID string,
	opts policy.ApproveOptions,
) (policy.ApprovalGrant, error) {
	eng, err := h.PolicyEngine()
	if err != nil {
		return policy.ApprovalGrant{}, err
	}
	grant, err := eng.Approve(requestID, opts)
	if err != nil {
		return policy.ApprovalGrant{}, err
	}
	h.ApprovalsState().SyncFromEngine(eng)
	return grant, nil
}

// DenyRequest denies a pending policy request via policy.Engine and syncs the
// ApprovalsPanel state.
func (h *ADEHost) DenyRequest(requestID, actor, reason string) error {
	eng, err := h.PolicyEngine()
	if err != nil {
		return err
	}
	if err := eng.Deny(requestID, actor, reason); err != nil {
		return err
	}
	h.ApprovalsState().SyncFromEngine(eng)
	return nil
}

// RenderApprovalsPanel renders the native MyGo L2/L3 Approvals Panel bound to
// the host's policy.Engine.
func (h *ADEHost) RenderApprovalsPanel(tokens kit.Tokens, operator string) ui.Element {
	eng, _ := h.PolicyEngine()
	st := h.ApprovalsState()
	return approvals.Panel(approvals.Props{
		Tokens:   tokens,
		State:    st,
		Engine:   eng,
		Operator: operator,
	})
}

// OpenResearchWorkbench lazily constructs and activates the Vibe Research
// Workbench on demand. Calling NewADEHost never creates it.
func (h *ADEHost) OpenResearchWorkbench() *research.WorkbenchState {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.researchWB != nil && !h.researchWB.Closed() && h.researchWB.Active() {
		return h.researchWB
	}
	if h.researchWB != nil {
		h.researchWB.Close()
	}
	h.researchWB = research.NewWorkbenchState(research.WorkbenchConfig{
		Tokens:         h.tokens,
		ArtifactLimits: h.cfg.ResearchArtifactLimits,
		OnCopy:         h.cfg.OnCopy,
	})
	return h.researchWB
}

// ResearchWorkbench returns the active ResearchWorkbench or nil if research
// mode has not been opened.
func (h *ADEHost) ResearchWorkbench() *research.WorkbenchState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.researchWB
}

// CloseResearchWorkbench permanently tears down the lazy ResearchWorkbench and
// frees all cached viewport, artifact, and chart buffers.
func (h *ADEHost) CloseResearchWorkbench() research.TeardownStats {
	h.mu.Lock()
	wb := h.researchWB
	h.researchWB = nil
	h.mu.Unlock()
	if wb == nil {
		return research.TeardownStats{}
	}
	return wb.Close()
}

// OpenPDFService lazily constructs the zero-WebView PDF inspection & handoff
// service on first demand.
func (h *ADEHost) OpenPDFService() *pdf.Service {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pdfSvc != nil && !h.pdfSvc.Closed() {
		return h.pdfSvc
	}
	h.pdfSvc = pdf.NewService(pdf.ServiceConfig{
		WorkspaceRoot:  h.workspaceRoot,
		Limits:         h.cfg.PDFLimits,
		NativeViewer:   h.cfg.PDFNativeViewer,
		SystemLauncher: h.cfg.PDFSystemLauncher,
	})
	return h.pdfSvc
}

// PDFService returns the lazy PDFService or nil if no PDF has been opened.
func (h *ADEHost) PDFService() *pdf.Service {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pdfSvc
}

// InspectPDF lazily opens PDFService and safely inspects a bounded local PDF.
func (h *ADEHost) InspectPDF(
	ctx context.Context,
	rawPath string,
	expectedSHA256 string,
) (*pdf.Inspection, error) {
	return h.OpenPDFService().Inspect(ctx, rawPath, expectedSHA256)
}

// ExtractPDFExcerpt lazily opens PDFService and extracts a bounded page excerpt.
func (h *ADEHost) ExtractPDFExcerpt(
	ctx context.Context,
	req researchv1.PDFReadRequest,
) (researchv1.PDFExcerptResult, error) {
	return h.OpenPDFService().ExtractExcerpt(ctx, req)
}

// OpenPDFInSystemReader lazily opens PDFService and hands off a validated PDF
// to the OS system PDF reader after explicit user action confirmation.
func (h *ADEHost) OpenPDFInSystemReader(
	ctx context.Context,
	req researchv1.PDFReadRequest,
) error {
	return h.OpenPDFService().OpenInSystemReader(ctx, req)
}

// ClosePDFService cancels any in-flight PDF operations, releases cached buffers,
// and tears down the lazy PDFService.
func (h *ADEHost) ClosePDFService() error {
	h.mu.Lock()
	svc := h.pdfSvc
	h.pdfSvc = nil
	h.mu.Unlock()
	if svc == nil {
		return nil
	}
	return svc.Close()
}

// ConnectDaemon connects on demand to a running local neowarpd IPC endpoint
// (Named Pipe on Windows, 0700 Unix socket on Linux/macOS). Basic terminal mode
// NEVER invokes ConnectDaemon automatically.
func (h *ADEHost) ConnectDaemon(ctx context.Context, ep *ipc.Endpoint) (*ipc.Client, error) {
	return h.connectDaemonWithGen(ctx, ep, false, 0, 0)
}

func (h *ADEHost) daemonDemandActiveLocked() bool {
	return h.botsEnabled || len(h.chatSessions) > 0
}

func (h *ADEHost) clearDaemonClientStateLocked() {
	h.daemonClient = nil
	h.daemonEndpoint = ipc.Endpoint{}
	h.chatDecoders = nil
	h.botsDaemonSuspended = false
	h.botsSuspendSynced = false
	h.botsSuspendedGen = 0
}

func (h *ADEHost) liveDaemonClientLocked() *ipc.Client {
	if h.daemonClient == nil {
		return nil
	}
	if h.daemonClient.Closed() {
		h.clearDaemonClientStateLocked()
		return nil
	}
	return h.daemonClient
}

func (h *ADEHost) detachDaemonLocked(keepProc bool) (*ipc.Client, io.Closer) {
	client := h.daemonClient
	h.clearDaemonClientStateLocked()
	var proc io.Closer
	if keepProc {
		h.daemonProc = nil
	} else {
		proc = h.daemonProc
		h.daemonProc = nil
	}
	return client, proc
}

func (h *ADEHost) watchDaemonClientLocked(client *ipc.Client) {
	if client == nil {
		return
	}
	doneCh := client.Done()
	go func() {
		<-doneCh
		h.mu.Lock()
		if h.daemonClient == client {
			h.clearDaemonClientStateLocked()
		}
		h.mu.Unlock()
	}()
}

func (h *ADEHost) daemonFlightErrLocked(deactGen, daemonGen uint64, requireDemand bool) error {
	if h.closed {
		return ipc.ErrClientClosed
	}
	if h.deactivateGen != deactGen || h.daemonGen != daemonGen {
		return ErrDeactivated
	}
	if requireDemand && !h.daemonDemandActiveLocked() {
		return ErrDeactivated
	}
	return nil
}

func (h *ADEHost) cancelDaemonFlightLocked() context.CancelFunc {
	h.daemonGen++
	if h.daemonFlight == nil {
		return nil
	}
	cancel := h.daemonFlight.cancel
	h.daemonFlight = nil
	return cancel
}

func resolveDaemonEndpoint(ep *ipc.Endpoint, dataDir string) (ipc.Endpoint, error) {
	if ep != nil {
		return *ep, nil
	}
	target, err := ipc.DefaultEndpoint(dataDir)
	if err != nil {
		return ipc.Endpoint{}, fmt.Errorf("desktop: resolve daemon ipc endpoint: %w", err)
	}
	return target, nil
}

func (h *ADEHost) connectDaemonWithGen(
	ctx context.Context,
	ep *ipc.Endpoint,
	hasExpected bool,
	expectedDeactGen, expectedDaemonGen uint64,
) (*ipc.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	if hasExpected {
		if err := h.daemonFlightErrLocked(expectedDeactGen, expectedDaemonGen, true); err != nil {
			h.mu.Unlock()
			return nil, err
		}
	} else if h.closed {
		h.mu.Unlock()
		return nil, ipc.ErrClientClosed
	}
	if c := h.liveDaemonClientLocked(); c != nil {
		needUnsuspend := h.botsEnabled && h.botsDaemonSuspended
		h.mu.Unlock()
		if needUnsuspend {
			_ = h.reconcileBotsSuspend(ctx, c)
		}
		return c, nil
	}
	gen := h.deactivateGen
	dGen := h.daemonGen
	if hasExpected {
		gen = expectedDeactGen
		dGen = expectedDaemonGen
	}
	dataDir := h.dataDir
	dialer := h.cfg.DaemonDialer
	clientCfg := h.cfg.DaemonClientConfig
	h.mu.Unlock()

	origNotif := clientCfg.OnNotification
	clientCfg.OnNotification = func(method string, params json.RawMessage) {
		if origNotif != nil {
			origNotif(method, params)
		}
		h.handleDaemonNotification(method, params)
	}

	target, err := resolveDaemonEndpoint(ep, dataDir)
	if err != nil {
		return nil, err
	}
	if dialer == nil {
		dialer = ipc.Dial
	}
	client, err := dialer(ctx, target, clientCfg)
	if err != nil {
		return nil, fmt.Errorf("desktop: dial neowarpd %s: %w", target.Address, err)
	}
	if client.Closed() {
		_ = client.Close()
		return nil, ipc.ErrClientClosed
	}

	h.mu.Lock()
	if err := h.daemonFlightErrLocked(gen, dGen, hasExpected); err != nil {
		h.mu.Unlock()
		_ = client.Close()
		return nil, err
	}
	if existing := h.liveDaemonClientLocked(); existing != nil {
		h.mu.Unlock()
		_ = client.Close()
		return existing, nil
	}
	h.daemonClient = client
	h.daemonEndpoint = target
	h.chatDecoders = nil
	h.botsDaemonSuspended = false
	h.botsSuspendSynced = false
	h.botsSuspendedGen = 0
	h.watchDaemonClientLocked(client)
	h.mu.Unlock()
	return client, nil
}

// DaemonClient returns the active on-demand neowarpd IPC client or nil.
func (h *ADEHost) DaemonClient() *ipc.Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.liveDaemonClientLocked()
}

// DaemonConnected reports whether an on-demand neowarpd IPC client is connected.
func (h *ADEHost) DaemonConnected() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.liveDaemonClientLocked() != nil
}

// DisconnectDaemon closes the on-demand neowarpd IPC client connection.
func (h *ADEHost) DisconnectDaemon() error {
	h.mu.Lock()
	client := h.daemonClient
	h.clearDaemonClientStateLocked()
	h.mu.Unlock()
	if client == nil {
		return nil
	}
	return client.Close()
}

// SetBotsKeepDaemonAlive configures whether an on-demand spawned neowarpd
// survives ADEHost.Close and DisableBots.
func (h *ADEHost) SetBotsKeepDaemonAlive(keep bool) {
	h.mu.Lock()
	h.keepDaemonAlive = keep
	client := h.liveDaemonClientLocked()
	h.mu.Unlock()
	_ = callDaemonBounded(nil, client, methodBotRuntimeKeepAlive, map[string]any{"keep_alive": keep})
}

// BotsKeepDaemonAlive reports whether an on-demand spawned neowarpd is kept
// alive across Close.
func (h *ADEHost) BotsKeepDaemonAlive() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.keepDaemonAlive
}

// EnsureDaemonRunning connects to an existing local neowarpd or spawns one on
// demand via procutil.HideWindow (never called automatically in basic mode).
func (h *ADEHost) EnsureDaemonRunning(ctx context.Context, ep *ipc.Endpoint) (*ipc.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, ipc.ErrClientClosed
	}
	if !h.daemonDemandActiveLocked() {
		h.mu.Unlock()
		return nil, ErrDeactivated
	}
	if c := h.liveDaemonClientLocked(); c != nil {
		needUnsuspend := h.botsEnabled && h.botsDaemonSuspended
		h.mu.Unlock()
		if needUnsuspend {
			_ = h.reconcileBotsSuspend(ctx, c)
		}
		return c, nil
	}
	target, err := resolveDaemonEndpoint(ep, h.dataDir)
	if err != nil {
		h.mu.Unlock()
		return nil, err
	}

	flight := h.daemonFlight
	if flight != nil {
		flight.refs++
		h.mu.Unlock()
	} else {
		flightCtx, cancel := context.WithCancel(context.Background())
		flight = &daemonStartFlight{
			done:     make(chan struct{}),
			refs:     1,
			gen:      h.daemonGen,
			deactGen: h.deactivateGen,
			cancel:   cancel,
		}
		h.daemonFlight = flight
		dataDir := h.dataDir
		spawner := h.cfg.DaemonSpawner
		keepAlive := h.keepDaemonAlive
		h.mu.Unlock()
		go h.runDaemonStartFlight(flight, flightCtx, dataDir, target, spawner, keepAlive)
	}

	select {
	case <-flight.done:
		h.releaseDaemonFlight(flight, false)
		if flight.err != nil {
			return nil, flight.err
		}
		h.mu.Lock()
		if err := h.daemonFlightErrLocked(flight.deactGen, flight.gen, true); err != nil {
			h.mu.Unlock()
			return nil, err
		}
		c := h.liveDaemonClientLocked()
		needUnsuspend := h.botsEnabled && h.botsDaemonSuspended
		h.mu.Unlock()
		if c == nil {
			return nil, ErrDeactivated
		}
		if needUnsuspend {
			_ = h.reconcileBotsSuspend(ctx, c)
		}
		return c, nil
	case <-ctx.Done():
		h.releaseDaemonFlight(flight, true)
		return nil, ctx.Err()
	}
}

func (h *ADEHost) releaseDaemonFlight(flight *daemonStartFlight, cancelIfEmpty bool) {
	var cancelFn context.CancelFunc
	h.mu.Lock()
	if flight.refs > 0 {
		flight.refs--
	}
	if cancelIfEmpty && flight.refs == 0 {
		if h.daemonFlight == flight {
			h.daemonFlight = nil
		}
		cancelFn = flight.cancel
	}
	h.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
}

func (h *ADEHost) finishDaemonFlight(flight *daemonStartFlight, client *ipc.Client, err error) {
	h.mu.Lock()
	if h.daemonFlight == flight {
		h.daemonFlight = nil
	}
	h.mu.Unlock()
	flight.client = client
	flight.err = err
	close(flight.done)
	flight.cancel()
}

func (h *ADEHost) runDaemonStartFlight(
	flight *daemonStartFlight,
	ctx context.Context,
	dataDir string,
	target ipc.Endpoint,
	spawner DaemonSpawnFunc,
	keepAlive bool,
) {
	if client, err := h.connectDaemonWithGen(ctx, &target, true, flight.deactGen, flight.gen); err == nil {
		h.finishDaemonFlight(flight, client, nil)
		return
	} else if errors.Is(err, ErrDeactivated) || errors.Is(err, ipc.ErrClientClosed) || ctx.Err() != nil {
		h.finishDaemonFlight(flight, nil, err)
		return
	}

	if spawner == nil {
		spawner = func(sctx context.Context, dir string, endpoint ipc.Endpoint) (io.Closer, error) {
			return defaultSpawnDaemon(sctx, dir, endpoint, keepAlive)
		}
	}

	h.mu.Lock()
	if err := h.daemonFlightErrLocked(flight.deactGen, flight.gen, true); err != nil {
		h.mu.Unlock()
		h.finishDaemonFlight(flight, nil, err)
		return
	}
	alreadySpawned := h.daemonProc != nil
	h.mu.Unlock()

	var spawned io.Closer
	if !alreadySpawned {
		proc, err := spawner(ctx, dataDir, target)
		if err != nil {
			h.finishDaemonFlight(flight, nil, fmt.Errorf("desktop: spawn neowarpd: %w", err))
			return
		}
		h.mu.Lock()
		if err := h.daemonFlightErrLocked(flight.deactGen, flight.gen, true); err != nil {
			h.mu.Unlock()
			if proc != nil {
				_ = proc.Close()
			}
			h.finishDaemonFlight(flight, nil, err)
			return
		}
		if h.daemonProc == nil {
			h.daemonProc = proc
			spawned = proc
			h.watchSpawnedDaemonLocked(proc)
			h.mu.Unlock()
		} else {
			h.mu.Unlock()
			if proc != nil {
				_ = proc.Close()
			}
		}
	}

	var lastErr error
	backoff := 20 * time.Millisecond
	for attempt := 0; attempt < 25; attempt++ {
		client, err := h.connectDaemonWithGen(ctx, &target, true, flight.deactGen, flight.gen)
		if err == nil {
			h.finishDaemonFlight(flight, client, nil)
			return
		}
		lastErr = err
		if errors.Is(err, ErrDeactivated) || errors.Is(err, ipc.ErrClientClosed) || ctx.Err() != nil {
			break
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			lastErr = ctx.Err()
			goto dialFailed
		case <-timer.C:
		}
		if backoff < 100*time.Millisecond {
			backoff += 20 * time.Millisecond
		}
	}

dialFailed:
	if spawned != nil {
		h.mu.Lock()
		if h.daemonProc == spawned {
			h.daemonProc = nil
		}
		h.mu.Unlock()
		_ = spawned.Close()
	}
	h.finishDaemonFlight(flight, nil, lastErr)
}

type daemonExitNotifier interface {
	Done() <-chan struct{}
}

func (h *ADEHost) watchSpawnedDaemonLocked(proc io.Closer) {
	notifier, ok := proc.(daemonExitNotifier)
	if !ok {
		return
	}
	doneCh := notifier.Done()
	if doneCh == nil {
		return
	}
	go func() {
		<-doneCh
		h.mu.Lock()
		var staleClient *ipc.Client
		if h.daemonProc == proc {
			h.daemonProc = nil
			staleClient = h.daemonClient
			h.clearDaemonClientStateLocked()
		}
		h.mu.Unlock()
		if staleClient != nil {
			_ = staleClient.Close()
		}
	}()
}

type spawnedDaemonHandle struct {
	cmd  *exec.Cmd
	done chan struct{}
	once sync.Once
}

func (s *spawnedDaemonHandle) Done() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.done
}

func (s *spawnedDaemonHandle) Close() error {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return nil
	}
	var err error
	s.once.Do(func() {
		select {
		case <-s.done:
			return
		case <-time.After(250 * time.Millisecond):
		}
		err = s.cmd.Process.Kill()
		<-s.done
	})
	return err
}

func defaultSpawnDaemon(_ context.Context, dataDir string, ep ipc.Endpoint, keepAlive bool) (io.Closer, error) {
	bin, err := resolveDaemonBinary()
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, 6)
	if strings.TrimSpace(dataDir) != "" {
		args = append(args, "-data-dir", dataDir)
	}
	if strings.TrimSpace(ep.Address) != "" {
		if ep.Kind == ipc.TransportNamedPipe {
			args = append(args, "-pipe", ep.Address)
		} else if ep.Kind == ipc.TransportUnixSocket {
			args = append(args, "-socket", ep.Address)
		}
	}
	if keepAlive {
		args = append(args, "-keep-alive")
	}
	cmd := exec.Command(bin, args...)
	procutil.HideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	return &spawnedDaemonHandle{cmd: cmd, done: done}, nil
}

func resolveDaemonBinary() (string, error) {
	name := "neowarpd"
	if runtime.GOOS == "windows" {
		name = "neowarpd.exe"
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), name)
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand, nil
		}
	}
	return exec.LookPath(name)
}

// OpenChatSession lazily creates or returns the reactive SessionState for id.
func (h *ADEHost) OpenChatSession(id, title string) *chatui.SessionState {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		cleanID = "chat-default"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	if h.chatSessions == nil {
		h.chatSessions = make(map[string]*chatui.SessionState)
	}
	if existing, ok := h.chatSessions[cleanID]; ok && existing != nil {
		return existing
	}
	st := chatui.NewSessionState(cleanID, title)
	h.chatSessions[cleanID] = st
	return st
}

// ChatSession returns the active SessionState for id without creating one.
func (h *ADEHost) ChatSession(id string) *chatui.SessionState {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.chatSessions == nil {
		return nil
	}
	return h.chatSessions[strings.TrimSpace(id)]
}

// ChatSessionIDs returns sorted IDs of currently materialized chat sessions.
func (h *ADEHost) ChatSessionIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.chatSessions) == 0 {
		return nil
	}
	out := make([]string, 0, len(h.chatSessions))
	for id := range h.chatSessions {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// ForEachChatSession invokes fn for each currently materialized chat session.
func (h *ADEHost) ForEachChatSession(fn func(*chatui.SessionState)) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	list := make([]*chatui.SessionState, 0, len(h.chatSessions))
	for _, st := range h.chatSessions {
		if st != nil {
			list = append(list, st)
		}
	}
	h.mu.Unlock()
	for _, st := range list {
		fn(st)
	}
}

// CloseChatSession removes id from the active chat session map and shuts down
// an idle on-demand neowarpd daemon if no chat sessions or bots remain active.
func (h *ADEHost) CloseChatSession(id string) {
	h.mu.Lock()
	removedLast := false
	if h.chatSessions != nil {
		cleanID := strings.TrimSpace(id)
		if _, exists := h.chatSessions[cleanID]; exists {
			delete(h.chatSessions, cleanID)
			delete(h.chatDecoders, cleanID)
			delete(h.chatResyncInFlight, cleanID)
			if len(h.chatSessions) == 0 {
				h.chatSessions = nil
				h.chatDecoders = nil
				h.chatResyncInFlight = nil
				removedLast = true
			}
		}
	}
	shouldStopDaemon := removedLast && !h.botsEnabled && h.botsMod == nil
	var flightCancel context.CancelFunc
	var client *ipc.Client
	var proc io.Closer
	if shouldStopDaemon {
		flightCancel = h.cancelDaemonFlightLocked()
		client, proc = h.detachDaemonLocked(false)
	}
	h.mu.Unlock()

	if flightCancel != nil {
		flightCancel()
	}
	if shouldStopDaemon {
		_ = closeDetachedDaemon(context.Background(), client, proc)
	}
}

// CloseAllChatSessions clears all materialized chat session states and shuts
// down an idle on-demand neowarpd daemon if bots are disabled.
func (h *ADEHost) CloseAllChatSessions() {
	h.mu.Lock()
	hadSessions := len(h.chatSessions) > 0
	h.chatSessions = nil
	h.chatDecoders = nil
	h.chatResyncInFlight = nil
	shouldStopDaemon := hadSessions && !h.botsEnabled && h.botsMod == nil
	var flightCancel context.CancelFunc
	var client *ipc.Client
	var proc io.Closer
	if shouldStopDaemon {
		flightCancel = h.cancelDaemonFlightLocked()
		client, proc = h.detachDaemonLocked(false)
	}
	h.mu.Unlock()

	if flightCancel != nil {
		flightCancel()
	}
	if shouldStopDaemon {
		_ = closeDetachedDaemon(context.Background(), client, proc)
	}
}

// EnableBots lazily materializes the Bots UI Module with actions (or defaults)
// without spawning neowarpd until an action explicitly requests it. If a live
// neowarpd client is already connected, it immediately unsuspends bots runtime.
func (h *ADEHost) EnableBots(actions botsui.BotActions) *botsui.Module {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	if actions == nil {
		actions = h.cfg.BotsActions
	}
	if h.botsMod == nil {
		h.botsMod = botsui.NewModule(actions)
	} else if actions != nil {
		h.botsMod.Actions = actions
	}
	h.botsEnabled = true
	h.botsToggleGen++
	client := h.liveDaemonClientLocked()
	mod := h.botsMod
	h.mu.Unlock()

	if client != nil {
		_ = h.reconcileBotsSuspend(context.Background(), client)
	}
	return mod
}

func (h *ADEHost) reconcileBotsSuspend(ctx context.Context, client *ipc.Client) error {
	if client == nil || client.Closed() {
		return nil
	}
	h.botsSuspendMu.Lock()
	defer h.botsSuspendMu.Unlock()

	var lastErr error
	for range 8 {
		h.mu.Lock()
		curClient := h.liveDaemonClientLocked()
		if curClient == nil || curClient != client {
			h.mu.Unlock()
			return lastErr
		}
		desiredSuspended := !h.botsEnabled
		gen := h.botsToggleGen
		if h.botsSuspendSynced && h.botsDaemonSuspended == desiredSuspended && h.botsSuspendedGen == gen {
			h.mu.Unlock()
			return nil
		}
		h.mu.Unlock()

		err := callDaemonBounded(ctx, client, rpcv1.MethodBotRuntimeSuspend, map[string]any{
			"suspended": desiredSuspended,
		})
		h.mu.Lock()
		stillSame := h.liveDaemonClientLocked() == client
		changed := h.botsToggleGen != gen
		if err == nil && stillSame {
			h.botsDaemonSuspended = desiredSuspended
			h.botsSuspendSynced = true
			h.botsSuspendedGen = gen
			if !changed {
				h.mu.Unlock()
				return nil
			}
			h.mu.Unlock()
			continue
		}
		if err != nil {
			if stillSame || !errors.Is(err, ipc.ErrClientClosed) {
				lastErr = err
			}
		}
		if !stillSame || !changed {
			h.mu.Unlock()
			return lastErr
		}
		h.mu.Unlock()
	}
	return lastErr
}

// BotsModule returns the active Bots UI Module, or nil when Bots is disabled.
func (h *ADEHost) BotsModule() *botsui.Module {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.botsEnabled {
		return nil
	}
	return h.botsMod
}

// BotsEnabled reports whether the Bots plugin UI module is currently active.
func (h *ADEHost) BotsEnabled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.botsEnabled
}

// DisableBots suspends the remote bot runtime via IPC (if connected), unmounts
// the Bots UI module, shuts down and disconnects the daemon when no chat
// sessions remain, and preserves all disk data.
func (h *ADEHost) DisableBots(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	mod := h.botsMod
	h.botsMod = nil
	h.botsEnabled = false
	h.botsToggleGen++
	shouldStopDaemon := len(h.chatSessions) == 0
	var flightCancel context.CancelFunc
	var client *ipc.Client
	var proc io.Closer
	if shouldStopDaemon {
		flightCancel = h.cancelDaemonFlightLocked()
		client, proc = h.detachDaemonLocked(false)
	} else {
		client = h.liveDaemonClientLocked()
	}
	h.mu.Unlock()

	if flightCancel != nil {
		flightCancel()
	}

	var errs []error
	if shouldStopDaemon {
		if err := callDaemonBounded(ctx, client, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": true}); err != nil {
			errs = append(errs, err)
		}
		if mod != nil {
			mod.Suspend()
		}
		if err := closeDetachedDaemon(ctx, client, proc); err != nil {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}

	if err := h.reconcileBotsSuspend(ctx, client); err != nil {
		errs = append(errs, err)
	}
	if mod != nil {
		mod.Suspend()
	}
	return errors.Join(errs...)
}

func closeDetachedDaemon(ctx context.Context, client *ipc.Client, proc io.Closer) error {
	var errs []error
	if proc != nil {
		_ = callDaemonBounded(ctx, client, rpcv1.MethodDaemonShutdown, nil)
	}
	if client != nil {
		if err := client.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if proc != nil {
		if err := proc.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func callDaemonBounded(ctx context.Context, client *ipc.Client, method string, params any) error {
	if client == nil {
		return nil
	}
	rpcCtx, cancel := boundedRPCCtx(ctx, 2*time.Second)
	defer cancel()
	return client.Call(rpcCtx, method, params, nil)
}

func boundedRPCCtx(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		return context.WithTimeout(context.Background(), d)
	}
	if _, hasDeadline := parent.Deadline(); hasDeadline {
		return parent, func() {}
	}
	return context.WithTimeout(parent, d)
}

// SetTokens propagates theme token updates to any currently materialized
// optional ADE surfaces without instantiating lazy modules.
func (h *ADEHost) SetTokens(tokens kit.Tokens) {
	h.mu.Lock()
	h.tokens = tokens
	decl := h.declHost
	rwb := h.researchWB
	h.mu.Unlock()

	if decl != nil {
		decl.SetTokens(tokens)
	}
	if rwb != nil && !rwb.Closed() {
		rwb.SetTokens(tokens)
	}
}

// SetWorkspaceRoot updates the workspace root used for lazy PDFService
// confinement, closing any previously opened PDFService scoped to an old root.
func (h *ADEHost) SetWorkspaceRoot(root string) {
	clean := strings.TrimSpace(root)
	h.mu.Lock()
	var oldPDF *pdf.Service
	if h.workspaceRoot != clean {
		h.workspaceRoot = clean
		oldPDF = h.pdfSvc
		h.pdfSvc = nil
	}
	h.mu.Unlock()
	if oldPDF != nil {
		_ = oldPDF.Close()
	}
}

// Diagnostics returns a live, side-effect-free snapshot of optional ADE module
// overhead and activation state. Never lazily creates any module.
func (h *ADEHost) Diagnostics() ADEDiagnostics {
	h.mu.Lock()
	ext := h.extHost
	decl := h.declHost
	eng := h.policyEngine
	appState := h.approvalsState
	appActive := h.approvalsActive
	rwb := h.researchWB
	pdfSvc := h.pdfSvc
	daemon := h.liveDaemonClientLocked()
	daemonProc := h.daemonProc
	chatCount := len(h.chatSessions)
	botsEnabled := h.botsEnabled
	botsMod := h.botsMod
	h.mu.Unlock()

	var diag ADEDiagnostics
	if ext != nil {
		registered := ext.Registry().List()
		diag.RegisteredPlugins = len(registered)
		diag.LiveNodeProcesses = ext.LiveProcessCount()
		for _, reg := range registered {
			if st, err := ext.Status(reg.Manifest.ID); err == nil {
				diag.ActiveRuntimeRefs += st.RuntimeRefs
			}
		}
	}
	diag.ChatSessions = chatCount
	diag.ChatActive = chatCount > 0
	diag.BotsActive = botsEnabled || botsMod != nil
	diag.BotsDaemonSpawned = daemonProc != nil
	spawnedCount := 0
	if diag.BotsDaemonSpawned {
		spawnedCount = 1
	}
	diag.OptionalProcesses = diag.LiveNodeProcesses + diag.PythonKernels + diag.BrowserWorkers + spawnedCount
	diag.ResearchActive = rwb != nil && rwb.Active()
	if pdfSvc != nil && !pdfSvc.Closed() {
		diag.PDFActive = true
		diag.PDFActiveDocuments = pdfSvc.ActiveDocuments()
	}
	diag.DaemonConnected = daemon != nil
	if decl != nil {
		diag.DeclarativeActive = decl.Active()
		if decl.HasActiveStream() {
			diag.DeclarativeStreams = 1
		}
	}
	if eng != nil {
		diag.ApprovalsPending = len(eng.PendingApprovals())
	}
	diag.ApprovalsActive = appState != nil && appActive

	diag.BasicModeClean = diag.OptionalProcesses == 0 &&
		diag.ActiveRuntimeRefs == 0 &&
		diag.ActiveTimers == 0 &&
		diag.SQLiteConnections == 0 &&
		diag.PythonKernels == 0 &&
		diag.BrowserWorkers == 0 &&
		diag.ResearchGoroutines == 0 &&
		!diag.ResearchActive &&
		!diag.DaemonConnected &&
		!diag.PDFActive &&
		!diag.ChatActive &&
		!diag.BotsActive &&
		!diag.BotsDaemonSpawned &&
		diag.DeclarativeStreams == 0

	return diag
}

// DeactivateAllOptional tears down every active optional ADE module and returns
// the desktop host cleanly to its zero-overhead baseline:
//   - releases all active plugin leases and reaps all Node.js host processes
//   - suspends Bots, clears Chat sessions, and disconnects/shuts down neowarpd
//   - closes the lazy ResearchWorkbench and releases viewport/artifact/chart memory
//   - closes the lazy PDFService and releases retained PDF buffers
//   - clears declarative streams and resets declarative view state
func (h *ADEHost) DeactivateAllOptional(ctx context.Context) error {
	return h.deactivateAll(ctx, false)
}

func (h *ADEHost) deactivateAll(ctx context.Context, respectKeepDaemonAlive bool) error {
	if ctx == nil {
		ctx = context.Background()
	}

	h.mu.Lock()
	h.deactivateGen++
	h.botsToggleGen++
	flightCancel := h.cancelDaemonFlightLocked()
	allLeases := h.pluginLeases
	h.pluginLeases = make(map[string][]*extensions.RuntimeLease)
	decl := h.declHost
	appState := h.approvalsState
	h.approvalsActive = false
	ext := h.extHost
	wasBots := h.botsEnabled || h.botsMod != nil
	botsMod := h.botsMod
	h.botsMod = nil
	h.botsEnabled = false
	h.chatSessions = nil
	h.chatDecoders = nil
	h.chatResyncInFlight = nil
	keepAlive := respectKeepDaemonAlive && h.keepDaemonAlive && wasBots
	client, proc := h.detachDaemonLocked(keepAlive)
	h.mu.Unlock()

	if flightCancel != nil {
		flightCancel()
	}

	var errs []error
	if wasBots && !keepAlive {
		_ = callDaemonBounded(ctx, client, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": true})
	}
	if botsMod != nil {
		botsMod.Suspend()
	}
	for _, leases := range allLeases {
		for _, lease := range leases {
			if err := lease.Release(ctx); err != nil {
				errs = append(errs, err)
			}
		}
	}

	if ext != nil {
		for _, reg := range ext.Registry().List() {
			st, err := ext.Status(reg.Manifest.ID)
			if err != nil {
				continue
			}
			if st.RuntimeRefs > 0 || st.ProcessPID > 0 ||
				st.State == extensions.StateActive || st.State == extensions.StateActivating {
				if derr := ext.Disable(ctx, reg.Manifest.ID); derr != nil {
					errs = append(errs, derr)
				}
				_ = ext.Enable(reg.Manifest.ID)
			}
		}
	}

	if err := closeDetachedDaemon(ctx, client, proc); err != nil {
		errs = append(errs, err)
	}
	h.CloseResearchWorkbench()
	if err := h.ClosePDFService(); err != nil {
		errs = append(errs, err)
	}
	if decl != nil {
		decl.ClearStreams()
	}
	if appState != nil {
		appState.Clear()
	}

	return errors.Join(errs...)
}

// Close deactivates all optional ADE modules and permanently closes the
// ExtensionHost, preserving a spawned neowarpd only when BotsKeepDaemonAlive is set.
func (h *ADEHost) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	h.deactivateGen++
	ext := h.extHost
	h.mu.Unlock()

	var errs []error
	if err := h.deactivateAll(ctx, true); err != nil {
		errs = append(errs, err)
	}
	if ext != nil {
		if err := ext.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// BotEventRouter returns the host's local BotEventRouter used by host.bots.subscribe.
func (h *ADEHost) BotEventRouter() *extensions.BotEventRouter {
	return h.botEvents
}

// PublishBotEvent forwards a local bot runtime event to matching subscribed TS plugins.
func (h *ADEHost) PublishBotEvent(topic, botID string, payload any) (int, error) {
	if h.botEvents == nil {
		return 0, nil
	}
	return h.botEvents.PublishBotEvent(topic, botID, payload)
}

func (h *ADEHost) handleDaemonNotification(method string, params json.RawMessage) {
	if len(params) == 0 {
		return
	}
	if method == rpcv1.MethodChatEvent {
		h.handleChatEventNotification(params)
		return
	}
	if h.botEvents == nil {
		return
	}
	if method == extensions.MethodHostBotsEvent {
		var ev struct {
			Topic   string `json:"topic"`
			BotID   string `json:"botId"`
			BotIDSn string `json:"bot_id"`
			Payload any    `json:"payload"`
		}
		if json.Unmarshal(params, &ev) != nil || strings.TrimSpace(ev.Topic) == "" {
			return
		}
		botID := strings.TrimSpace(ev.BotID)
		if botID == "" {
			botID = strings.TrimSpace(ev.BotIDSn)
		}
		_, _ = h.botEvents.PublishBotEvent(ev.Topic, botID, ev.Payload)
		return
	}
	var topic string
	switch {
	case strings.HasPrefix(method, "bot.item."):
		topic = "items"
	case strings.HasPrefix(method, "bot.group."):
		topic = "groups"
	case strings.HasPrefix(method, "bot.orchestration."):
		topic = "workers"
	case strings.HasPrefix(method, "bot.skill."):
		topic = "proposals"
	case strings.HasPrefix(method, "bot.message."):
		topic = "messages"
	default:
		return
	}
	var rawMap map[string]any
	if json.Unmarshal(params, &rawMap) != nil {
		return
	}
	botID, _ := rawMap["bot_id"].(string)
	if botID == "" {
		botID, _ = rawMap["botId"].(string)
	}
	_, _ = h.botEvents.PublishBotEvent(topic, botID, rawMap)
}

func (h *ADEHost) handleChatEventNotification(params json.RawMessage) {
	var msg struct {
		SessionID string            `json:"session_id"`
		Event     journal.WireEvent `json:"event"`
	}
	if json.Unmarshal(params, &msg) != nil || strings.TrimSpace(msg.SessionID) == "" {
		return
	}
	sessID := strings.TrimSpace(msg.SessionID)
	h.mu.Lock()
	sess := h.chatSessions[sessID]
	if sess == nil {
		h.mu.Unlock()
		return
	}
	if h.chatDecoders == nil {
		h.chatDecoders = make(map[string]*journal.TextAppendDecoder)
	}
	dec := h.chatDecoders[sessID]
	if dec == nil {
		dec = journal.NewTextAppendDecoder(journal.TextAppendCaps{
			TextAppend:       true,
			ToolOutputAppend: true,
		})
		h.chatDecoders[sessID] = dec
	}
	decoded, err := dec.Decode(msg.Event)
	if err != nil {
		delete(h.chatDecoders, sessID)
		client := h.liveDaemonClientLocked()
		shouldResync := client != nil && !h.chatResyncInFlight[sessID]
		if shouldResync {
			if h.chatResyncInFlight == nil {
				h.chatResyncInFlight = make(map[string]bool)
			}
			h.chatResyncInFlight[sessID] = true
		}
		h.mu.Unlock()
		if shouldResync {
			go h.resyncChatSessionFromHistory(sessID, sess, client)
		}
		return
	}
	h.mu.Unlock()
	h.applyWireEventToChatSession(sess, decoded)
}

func (h *ADEHost) resyncChatSessionFromHistory(sessID string, sess *chatui.SessionState, client *ipc.Client) {
	defer func() {
		h.mu.Lock()
		delete(h.chatResyncInFlight, sessID)
		h.mu.Unlock()
	}()
	if sess == nil || client == nil || client.Closed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var page struct {
		Items []struct {
			ItemID         string           `json:"item_id"`
			TurnItemID     string           `json:"turn_item_id"`
			Kind           journal.ItemKind `json:"kind"`
			Role           string           `json:"role"`
			LifecycleState string           `json:"lifecycle_state"`
			PayloadJSON    string           `json:"payload_json"`
		} `json:"items"`
	}
	if err := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": sessID}, &page); err != nil {
		return
	}
	if len(page.Items) == 0 {
		return
	}
	update := func() {
		for _, it := range page.Items {
			var p struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal([]byte(it.PayloadJSON), &p)
			if p.Text == "" && sess.Row(it.ItemID) != nil {
				continue
			}
			role := chatRoleFromWire(it.Kind, it.Role)
			streaming := it.LifecycleState == "running"
			row := chatui.NewMessageRow(it.ItemID, it.TurnItemID, role, p.Text, streaming)
			if it.LifecycleState == "failed" {
				row.ReportsFailure = true
			}
			applied := sess.AppendRow(row)
			if !streaming && applied != nil {
				applied.MarkDone()
			}
		}
	}
	h.applyChatSessionUpdate(sess, update)
}

func chatRoleFromWire(kind journal.ItemKind, role string) chatui.Role {
	switch {
	case kind == journal.ItemKindStatus || role == "system":
		return chatui.RoleSystem
	case kind == journal.ItemKindToolCall || role == "tool":
		return chatui.RoleTool
	case role == "reasoning":
		return chatui.RoleReasoning
	case role == "user":
		return chatui.RoleUser
	default:
		return chatui.RoleAssistant
	}
}

func (h *ADEHost) applyChatSessionUpdate(sess *chatui.SessionState, update func()) {
	if sess == nil || update == nil {
		return
	}
	if sess.Post(update) {
		return
	}
	h.chatApplyMu.Lock()
	defer h.chatApplyMu.Unlock()
	if sess.Post(update) {
		return
	}
	update()
}

func (h *ADEHost) applyWireEventToChatSession(sess *chatui.SessionState, ev journal.WireEvent) {
	update := func() {
		for _, it := range ev.Items {
			role := chatRoleFromWire(it.Kind, it.Role)
			body := it.Text
			if it.Kind == journal.ItemKindToolCall && it.OutputHead != "" {
				if body != "" {
					body += "\n" + it.OutputHead
				} else {
					body = it.OutputHead
				}
			}
			streaming := it.LifecycleState == "running"
			row := chatui.NewMessageRow(it.ItemID, it.TurnItemID, role, body, streaming)
			if it.LifecycleState == "failed" {
				row.ReportsFailure = true
			}
			applied := sess.AppendRow(row)
			if !streaming && applied != nil {
				applied.MarkDone()
			}
			if it.Kind == journal.ItemKindStatus && it.LifecycleState == "failed" && body != "" {
				sess.Notice.Set(body)
			}
		}
		sess.Busy.Set(ev.TurnRunning)
		if !ev.TurnRunning {
			sess.ActivityLine.Set("")
		}
		sess.ScrollToEnd()
	}
	h.applyChatSessionUpdate(sess, update)
}

type adeBotsBridge struct {
	host *ADEHost
}

func (b *adeBotsBridge) requireActive() error {
	b.host.mu.Lock()
	closed := b.host.closed
	enabled := b.host.botsEnabled
	b.host.mu.Unlock()
	if closed {
		return extensions.ErrHostClosed
	}
	if !enabled {
		return &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "bots plugin is disabled"}
	}
	return nil
}

func (b *adeBotsBridge) requireClient(ctx context.Context) (*ipc.Client, error) {
	if err := b.requireActive(); err != nil {
		return nil, err
	}
	return b.host.EnsureDaemonRunning(ctx, nil)
}

func (b *adeBotsBridge) ListBots(
	ctx context.Context,
	_ string,
	req extensions.BotsListRequest,
) (extensions.BotsListResult, error) {
	client, err := b.requireClient(ctx)
	if err != nil {
		return extensions.BotsListResult{}, err
	}
	var rpcRes struct {
		Bots []struct {
			ID             string `json:"id"`
			Slug           string `json:"slug"`
			Name           string `json:"name"`
			Agent          string `json:"agent"`
			PermissionMode string `json:"permission_mode"`
			Paused         bool   `json:"paused"`
		} `json:"bots"`
	}
	if err := client.Call(ctx, rpcv1.MethodBotList, map[string]any{}, &rpcRes); err != nil {
		return extensions.BotsListResult{}, err
	}
	out := make([]extensions.BotSummary, 0, len(rpcRes.Bots))
	for _, bot := range rpcRes.Bots {
		if !req.IncludePaused && bot.Paused {
			continue
		}
		out = append(out, extensions.BotSummary{
			ID:             bot.ID,
			Slug:           bot.Slug,
			Name:           bot.Name,
			Agent:          bot.Agent,
			PermissionMode: bot.PermissionMode,
			Paused:         bot.Paused,
		})
	}
	return extensions.BotsListResult{Bots: out}, nil
}

func (b *adeBotsBridge) DeliverBotMessage(
	ctx context.Context,
	_ string,
	req extensions.BotDeliverMessageRequest,
) (extensions.BotDeliverMessageResult, error) {
	client, err := b.requireClient(ctx)
	if err != nil {
		return extensions.BotDeliverMessageResult{}, err
	}
	var bot struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Agent string `json:"agent"`
	}
	if err := client.Call(ctx, rpcv1.MethodBotGet, map[string]any{"bot_id": req.BotID}, &bot); err != nil {
		return extensions.BotDeliverMessageResult{}, err
	}
	sessID := strings.TrimSpace(req.SessionID)
	if sessID == "" {
		sessID = "bot-" + bot.ID + "-glue"
	}
	payloadRaw, _ := json.Marshal(map[string]any{
		"text":     req.Text,
		"metadata": req.Metadata,
	})
	sendParams := map[string]any{
		"session_id":   sessID,
		"message_id":   strings.TrimSpace(req.OperationID),
		"text":         req.Text,
		"payload_json": string(payloadRaw),
	}
	var sendRes struct {
		MessageID string `json:"message_id"`
	}
	err = client.Call(ctx, rpcv1.MethodChatSessionSend, sendParams, &sendRes)
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeNotFound {
		b.host.mu.Lock()
		wsRoot := b.host.workspaceRoot
		b.host.mu.Unlock()
		if cerr := client.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
			"id":            sessID,
			"workspace_dir": wsRoot,
			"provider_kind": bot.Agent,
			"title":         bot.Name,
		}, nil); cerr != nil {
			return extensions.BotDeliverMessageResult{}, cerr
		}
		err = client.Call(ctx, rpcv1.MethodChatSessionSend, sendParams, &sendRes)
	}
	if err != nil {
		return extensions.BotDeliverMessageResult{}, err
	}
	return extensions.BotDeliverMessageResult{
		BotID:     bot.ID,
		SessionID: sessID,
		MessageID: sendRes.MessageID,
		Accepted:  true,
	}, nil
}

func (b *adeBotsBridge) UpdateBotItem(
	ctx context.Context,
	_ string,
	req extensions.BotItemUpdateRequest,
) (extensions.BotItemUpdateResult, error) {
	client, err := b.requireClient(ctx)
	if err != nil {
		return extensions.BotItemUpdateResult{}, err
	}
	params := map[string]any{"item_uid": req.ItemUID}
	if req.ExpectedVersion > 0 {
		params["expected_version"] = req.ExpectedVersion
	}
	if s := strings.TrimSpace(req.Status); s != "" {
		params["status"] = s
	}
	if s := strings.TrimSpace(req.Title); s != "" {
		params["title"] = s
	}
	if s := strings.TrimSpace(req.Comment); s != "" {
		params["comment"] = s
	}
	if s := strings.TrimSpace(req.Note); s != "" {
		params["note"] = s
	}
	if s := strings.TrimSpace(req.Reason); s != "" {
		params["reason"] = s
	}
	var updated struct {
		UID     string `json:"uid"`
		Version int64  `json:"version"`
		Status  string `json:"status"`
	}
	if err := client.Call(ctx, rpcv1.MethodBotItemSet, params, &updated); err != nil {
		return extensions.BotItemUpdateResult{}, err
	}
	return extensions.BotItemUpdateResult{
		ItemUID: updated.UID,
		Version: updated.Version,
		Status:  updated.Status,
		Updated: true,
	}, nil
}

func (b *adeBotsBridge) SubscribeBots(
	_ context.Context,
	pluginID string,
	req extensions.BotsSubscribeRequest,
) (extensions.BotsSubscribeResult, error) {
	if err := b.requireActive(); err != nil {
		return extensions.BotsSubscribeResult{}, err
	}
	return b.host.botEvents.Subscribe(pluginID, req)
}

package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/approvals"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/pdf"
	"github.com/Rycen7822/NeoWarp/internal/desktop/research"
	"github.com/Rycen7822/NeoWarp/internal/extensions"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
)

// ErrDeactivated is returned when an in-flight optional activation (such as
// ActivatePlugin or ConnectDaemon) completes after DeactivateAllOptional or
// Close has already advanced the deactivation generation.
var ErrDeactivated = errors.New("desktop: ade host deactivated while operation was in flight")

// DaemonDialFunc connects an on-demand local JSON-RPC 2.0 client to neowarpd.
type DaemonDialFunc func(ctx context.Context, ep ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error)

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
	DaemonClientConfig ipc.ClientConfig

	// OnCopy optionally handles clipboard copy requests from ADE panels.
	OnCopy func(string) error
}

// ADEDiagnostics reports the live overhead and activation state of all optional
// ADE modules attached to the native desktop shell (ADE §1.3, §2.1, §12.1).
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
	dh.applyMu.Lock()
	defer dh.applyMu.Unlock()

	var staged *chart.ChartState
	if env.Kind == viewsv1.KindChart {
		cs, err := dh.buildStagedChartState(env.ViewID, env.Payload)
		if err != nil {
			return err
		}
		staged = cs
		dh.setStagedChart(staged, env.ViewID, env.Revision, env.Payload)
		defer func() {
			if staged != nil {
				dh.clearStagedChart()
				staged.Close()
			}
		}()
	}

	dh.mu.RLock()
	ctrl := dh.controller
	dh.mu.RUnlock()
	if err := ctrl.ApplyEnvelope(env); err != nil {
		return err
	}

	if staged != nil {
		dh.promoteStagedChart(staged, env.ViewID, env.Revision)
		staged = nil
	} else {
		dh.mu.Lock()
		dh.chartViewID = ""
		dh.chartRevision = 0
		dh.mu.Unlock()
	}

	dh.mu.Lock()
	dh.active = true
	dh.mu.Unlock()
	return nil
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
	dh.applyMu.Lock()
	defer dh.applyMu.Unlock()

	var staged *chart.ChartState
	if patch.Kind == viewsv1.KindChart {
		cs, err := dh.buildStagedChartState(patch.ViewID, patch.Payload)
		if err != nil {
			return err
		}
		staged = cs
		dh.setStagedChart(staged, patch.ViewID, patch.Revision, patch.Payload)
		defer func() {
			if staged != nil {
				dh.clearStagedChart()
				staged.Close()
			}
		}()
	}

	dh.mu.RLock()
	ctrl := dh.controller
	dh.mu.RUnlock()
	if err := ctrl.ApplyPatch(patch); err != nil {
		return err
	}

	if staged != nil {
		dh.promoteStagedChart(staged, patch.ViewID, patch.Revision)
		staged = nil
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

func (dh *DeclarativeHost) setStagedChart(cs *chart.ChartState, viewID string, rev uint64, payload []byte) {
	dh.mu.Lock()
	dh.stagedChart = cs
	dh.stagedViewID = viewID
	dh.stagedRevision = rev
	dh.stagedPayload = append([]byte(nil), payload...)
	dh.mu.Unlock()
}

func (dh *DeclarativeHost) clearStagedChart() {
	dh.mu.Lock()
	dh.stagedChart = nil
	dh.stagedViewID = ""
	dh.stagedRevision = 0
	dh.stagedPayload = nil
	dh.mu.Unlock()
}

func (dh *DeclarativeHost) promoteStagedChart(cs *chart.ChartState, viewID string, rev uint64) {
	dh.mu.Lock()
	old := dh.chartState
	dh.chartState = cs
	dh.chartViewID = viewID
	dh.chartRevision = rev
	dh.stagedChart = nil
	dh.stagedViewID = ""
	dh.stagedRevision = 0
	dh.stagedPayload = nil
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

	// Fallback when caller mutated ViewController directly without going through
	// DeclarativeHost.ApplyEnvelope: construct an ephemeral state in Untrack so
	// reactive rendering stays clean.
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

// ADEHost manages all optional NeoWarp ADE modules strictly on-demand while
// preserving the zero-overhead basic terminal startup invariant (ADE §1.3, §2.1,
// §5, §8, §12.1).
type ADEHost struct {
	mu            sync.Mutex
	cfg           ADEHostConfig
	dataDir       string
	workspaceRoot string
	tokens        kit.Tokens
	closed        bool
	deactivateGen uint64

	extHost        *extensions.Host
	pluginLeases   map[string][]*extensions.RuntimeLease
	lastActLatency time.Duration

	declHost *DeclarativeHost

	policyEngine    *policy.Engine
	approvalsState  *approvals.State
	approvalsActive bool

	researchWB *research.WorkbenchState
	pdfSvc     *pdf.Service

	daemonClient   *ipc.Client
	daemonEndpoint ipc.Endpoint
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

	return &ADEHost{
		cfg:           cfg,
		dataDir:       strings.TrimSpace(cfg.DataDir),
		workspaceRoot: strings.TrimSpace(cfg.WorkspaceRoot),
		tokens:        cfg.Tokens,
		extHost:       extHost,
		pluginLeases:  make(map[string][]*extensions.RuntimeLease),
		policyEngine:  cfg.PolicyEngine,
	}, nil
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
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, ipc.ErrClientClosed
	}
	if h.daemonClient != nil {
		c := h.daemonClient
		h.mu.Unlock()
		return c, nil
	}
	gen := h.deactivateGen
	dataDir := h.dataDir
	dialer := h.cfg.DaemonDialer
	clientCfg := h.cfg.DaemonClientConfig
	h.mu.Unlock()

	var target ipc.Endpoint
	if ep != nil {
		target = *ep
	} else {
		var err error
		target, err = ipc.DefaultEndpoint(dataDir)
		if err != nil {
			return nil, fmt.Errorf("desktop: resolve daemon ipc endpoint: %w", err)
		}
	}
	if dialer == nil {
		dialer = ipc.Dial
	}
	client, err := dialer(ctx, target, clientCfg)
	if err != nil {
		return nil, fmt.Errorf("desktop: dial neowarpd %s: %w", target.Address, err)
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = client.Close()
		return nil, ipc.ErrClientClosed
	}
	if h.deactivateGen != gen {
		h.mu.Unlock()
		_ = client.Close()
		return nil, ErrDeactivated
	}
	if h.daemonClient != nil {
		existing := h.daemonClient
		h.mu.Unlock()
		_ = client.Close()
		return existing, nil
	}
	h.daemonClient = client
	h.daemonEndpoint = target
	h.mu.Unlock()
	return client, nil
}

// DaemonClient returns the active on-demand neowarpd IPC client or nil.
func (h *ADEHost) DaemonClient() *ipc.Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemonClient
}

// DaemonConnected reports whether an on-demand neowarpd IPC client is connected.
func (h *ADEHost) DaemonConnected() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemonClient != nil
}

// DisconnectDaemon closes the on-demand neowarpd IPC client connection.
func (h *ADEHost) DisconnectDaemon() error {
	h.mu.Lock()
	client := h.daemonClient
	h.daemonClient = nil
	h.daemonEndpoint = ipc.Endpoint{}
	h.mu.Unlock()
	if client == nil {
		return nil
	}
	return client.Close()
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
	daemon := h.daemonClient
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
	diag.OptionalProcesses = diag.LiveNodeProcesses + diag.PythonKernels + diag.BrowserWorkers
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
		diag.DeclarativeStreams == 0

	return diag
}

// DeactivateAllOptional tears down every active optional ADE module and returns
// the desktop host cleanly to its zero-overhead baseline:
//   - releases all active plugin leases and reaps all Node.js host processes
//   - disconnects the on-demand neowarpd IPC client
//   - closes the lazy ResearchWorkbench and releases viewport/artifact/chart memory
//   - closes the lazy PDFService and releases retained PDF buffers
//   - clears declarative streams and resets declarative view state
func (h *ADEHost) DeactivateAllOptional(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	h.mu.Lock()
	h.deactivateGen++
	allLeases := h.pluginLeases
	h.pluginLeases = make(map[string][]*extensions.RuntimeLease)
	decl := h.declHost
	appState := h.approvalsState
	h.approvalsActive = false
	ext := h.extHost
	h.mu.Unlock()

	var errs []error
	for _, leases := range allLeases {
		for _, lease := range leases {
			if err := lease.Release(ctx); err != nil {
				errs = append(errs, err)
			}
		}
	}

	// Safety net: if any plugin was activated directly on ExtensionHost(),
	// drain and reset it so LiveProcessCount() and ActiveRuntimeRefs == 0.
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

	if err := h.DisconnectDaemon(); err != nil {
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
		appState.SetPending(nil)
		appState.SetActiveGrants(nil)
		appState.SetNotice("")
	}

	return errors.Join(errs...)
}

// Close deactivates all optional ADE modules and permanently closes the
// ExtensionHost, guaranteeing zero surviving Node.js or daemon resources.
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
	if err := h.DeactivateAllOptional(ctx); err != nil {
		errs = append(errs, err)
	}
	if ext != nil {
		if err := ext.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

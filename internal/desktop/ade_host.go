package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/desktop/approvals"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/pdf"
	"github.com/Rycen7822/NeoWarp/internal/desktop/research"
	"github.com/Rycen7822/NeoWarp/internal/extensions"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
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

	ExtensionHostOptions extensions.HostOptions
	// PluginDiscoveryRoots optionally registers static plugin manifests at
	// startup (data-only; zero Node.js processes spawned).
	PluginDiscoveryRoots []extensions.DiscoveryRoot

	DeclarativeCallbacks declarative.HostCallbacks

	// PolicyEngine optionally supplies an existing L0-L3 policy engine.
	// When nil, one is lazily initialized on first approvals access.
	PolicyEngine *policy.Engine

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
	BotsActions         botsui.BotActions

	ApprovalsPostUI func(func()) bool
	OnCopy          func(string) error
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

	extHost      *extensions.Host
	botEvents    *extensions.BotEventRouter
	pluginLeases map[string][]*extensions.RuntimeLease

	declHost *declarative.DeclarativeHost

	policyEngine    *policy.Engine
	approvalsState  *approvals.State
	approvalsActive bool

	researchWB *research.WorkbenchState
	pdfSvc     *pdf.Service

	chatSessions        map[string]*chatui.SessionState
	chatDecoders        map[string]*journal.TextAppendDecoder
	chatResyncInFlight  map[string]bool
	chatApplyMu         sync.Mutex
	onChatLifecycle     func(sessionID string)
	projectsActive      bool
	botsMod             *botsui.Module
	botsEnabled         bool
	botsDaemonSuspended bool
	botsSuspendSynced   bool
	botsToggleGen       uint64
	botsSuspendedGen    uint64
	botsSuspendMu       sync.Mutex
	keepDaemonAlive     bool

	daemonClient       *ipc.Client
	daemonProc         io.Closer
	daemonFlight       *daemonStartFlight
	onDaemonConnect    func(*ipc.Client)
	onDaemonDisconnect func()
	onDaemonRequest    func(ctx context.Context, method string, params json.RawMessage) (any, error)
	origDaemonRequest  func(ctx context.Context, method string, params json.RawMessage) (any, error)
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
		cfg:               cfg,
		dataDir:           strings.TrimSpace(cfg.DataDir),
		workspaceRoot:     strings.TrimSpace(cfg.WorkspaceRoot),
		tokens:            cfg.Tokens,
		extHost:           extHost,
		botEvents:         extensions.NewBotEventRouter(extHost),
		pluginLeases:      make(map[string][]*extensions.RuntimeLease),
		policyEngine:      cfg.PolicyEngine,
		keepDaemonAlive:   cfg.BotsKeepDaemonAlive,
		origDaemonRequest: cfg.DaemonClientConfig.OnRequest,
	}
	h.cfg.DaemonClientConfig.OnRequest = h.dispatchDaemonRequest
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

	lease, err := ext.Activate(ctx, pluginID)
	if err != nil {
		return nil, err
	}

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
	h.mu.Unlock()
	return lease, nil
}

// DeclarativeHost lazily creates and returns the native DeclarativeHost with
// the real P4 vector chart renderer registered on KindChart.
func (h *ADEHost) DeclarativeHost() *declarative.DeclarativeHost {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.declHost == nil {
		h.declHost = declarative.NewDeclarativeHost(h.tokens, h.cfg.DeclarativeCallbacks)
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
	created := false
	if h.approvalsState == nil {
		h.approvalsState = approvals.NewState()
		created = true
	}
	if h.cfg.ApprovalsPostUI != nil {
		h.approvalsState.SetPostUI(h.cfg.ApprovalsPostUI)
	}
	wasActive := h.approvalsActive
	h.approvalsActive = true
	st := h.approvalsState
	client := h.liveDaemonClientLocked()
	wsRoot := h.workspaceRoot
	h.mu.Unlock()
	if client != nil && (created || !wasActive || st.DaemonClient() == nil) {
		st.SetDaemonClient(client, wsRoot)
		go func() {
			_ = st.SyncFromDaemon(context.Background(), client)
		}()
	}
	return st
}

// SyncApprovals refreshes the reactive ApprovalsPanel state from policy.Engine.
func (h *ADEHost) SyncApprovals() error {
	eng, err := h.PolicyEngine()
	if err != nil {
		return err
	}
	st := h.ApprovalsState()
	if st.DaemonClient() == nil {
		st.SyncFromEngine(eng)
	}
	return nil
}

// RenderApprovalsPanel renders the native MyGo L2/L3 Approvals Panel bound to
// the host's policy.Engine.
func (h *ADEHost) RenderApprovalsPanel(tokens kit.Tokens, operator string) ui.Element {
	return h.RenderApprovalsPanelWithClose(tokens, operator, nil)
}

func (h *ADEHost) RenderApprovalsPanelWithClose(tokens kit.Tokens, operator string, onClose func()) ui.Element {
	eng, _ := h.PolicyEngine()
	st := h.ApprovalsState()
	return approvals.Panel(approvals.Props{
		Tokens:   tokens,
		State:    st,
		Engine:   eng,
		Operator: operator,
		OnClose:  onClose,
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

func (h *ADEHost) clearChatMapsLocked() {
	h.chatSessions = nil
	h.chatDecoders = nil
	h.chatResyncInFlight = nil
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
				h.clearChatMapsLocked()
				removedLast = true
			}
		}
	}
	stopDaemon := h.stopIdleDaemonLocked(removedLast)
	h.mu.Unlock()

	if stopDaemon != nil {
		stopDaemon()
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

func (h *ADEHost) BotsModule() *botsui.Module {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.botsEnabled {
		return nil
	}
	return h.botsMod
}

func (h *ADEHost) BotsEnabled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.botsEnabled
}

// ActivateProjects marks the headless projects RPC surface as active so
// on-demand EnsureDaemonRunning stays enabled until DeactivateAllOptional.
func (h *ADEHost) ActivateProjects() {
	h.mu.Lock()
	if !h.closed {
		h.projectsActive = true
	}
	h.mu.Unlock()
}

// SetChatLifecycleHook registers a callback invoked when a streamed chat event
// signals a turn, approval, or failure lifecycle transition.
func (h *ADEHost) SetChatLifecycleHook(fn func(sessionID string)) {
	h.mu.Lock()
	h.onChatLifecycle = fn
	h.mu.Unlock()
}

// SetDaemonLifecycleHooks registers callbacks invoked outside h.mu whenever
// the on-demand neowarpd IPC client attaches or disconnects.
func (h *ADEHost) SetDaemonLifecycleHooks(onConnect func(*ipc.Client), onDisconnect func()) {
	h.mu.Lock()
	h.onDaemonConnect = onConnect
	h.onDaemonDisconnect = onDisconnect
	h.mu.Unlock()
}

// SetDaemonRequestHandler installs the reverse JSON-RPC request handler for
// server-initiated calls from neowarpd (such as DesktopBridge commands).
func (h *ADEHost) SetDaemonRequestHandler(
	fn func(ctx context.Context, method string, params json.RawMessage) (any, error),
) {
	h.mu.Lock()
	h.onDaemonRequest = fn
	h.mu.Unlock()
}

func (h *ADEHost) dispatchDaemonRequest(
	ctx context.Context,
	method string,
	params json.RawMessage,
) (any, error) {
	h.mu.Lock()
	handler := h.onDaemonRequest
	orig := h.origDaemonRequest
	h.mu.Unlock()
	if handler != nil {
		return handler(ctx, method, params)
	}
	if orig != nil {
		return orig(ctx, method, params)
	}
	return nil, &rpcv1.Error{
		Code:    rpcv1.CodeMethodNotFound,
		Message: "desktop handler not registered: " + method,
	}
}

func (h *ADEHost) notifyDaemonConnected(client *ipc.Client) {
	if client == nil {
		return
	}
	h.mu.Lock()
	fn := h.onDaemonConnect
	h.mu.Unlock()
	if fn != nil {
		fn(client)
	}
}

func (h *ADEHost) notifyDaemonDisconnected() {
	h.mu.Lock()
	fn := h.onDaemonDisconnect
	h.mu.Unlock()
	if fn != nil {
		fn()
	}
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
	shouldStopDaemon := len(h.chatSessions) == 0 && !h.projectsActive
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
		if err := suspendDaemonBots(ctx, client, true); err != nil {
			errs = append(errs, err)
		}
		if mod != nil {
			mod.Suspend()
		}
		if err := closeDetachedDaemon(ctx, client, proc); err != nil {
			errs = append(errs, err)
		}
		if client != nil {
			h.notifyDaemonDisconnected()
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
	h.projectsActive = false
	h.clearChatMapsLocked()
	keepAlive := respectKeepDaemonAlive && h.keepDaemonAlive && wasBots
	client, proc := h.detachDaemonLocked(keepAlive)
	h.mu.Unlock()

	if flightCancel != nil {
		flightCancel()
	}

	var errs []error
	if wasBots && !keepAlive {
		_ = suspendDaemonBots(ctx, client, true)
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
	if client != nil {
		h.notifyDaemonDisconnected()
	}
	h.CloseResearchWorkbench()
	if err := h.ClosePDFService(); err != nil {
		errs = append(errs, err)
	}
	if decl != nil {
		decl.ClearStreams()
	}
	if appState != nil {
		appState.SetDaemonClient(nil, "")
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

// PublishBotEvent forwards a local bot runtime event to matching subscribed TS plugins.
func (h *ADEHost) PublishBotEvent(topic, botID string, payload any) (int, error) {
	if h.botEvents == nil {
		return 0, nil
	}
	return h.botEvents.PublishBotEvent(topic, botID, payload)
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
	var rpcRes rpcv1.BotListResult
	if err := client.Call(ctx, rpcv1.MethodBotList, struct{}{}, &rpcRes); err != nil {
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
	var bot rpcv1.BotRecord
	if err := client.Call(ctx, rpcv1.MethodBotGet, rpcv1.BotIDParams{BotID: req.BotID}, &bot); err != nil {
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
	var updated rpcv1.BotItem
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

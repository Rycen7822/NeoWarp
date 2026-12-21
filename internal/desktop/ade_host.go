package desktop

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

// ErrDeactivated is returned when an in-flight optional activation (such as
// ConnectDaemon or EnsureDaemonRunning) completes after DeactivateAllOptional
// or Close has already advanced the deactivation generation.
var ErrDeactivated = errors.New("desktop: ade host deactivated while operation was in flight")

// DaemonDialFunc connects an on-demand local JSON-RPC 2.0 client to neowarpd.
type DaemonDialFunc func(ctx context.Context, ep ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error)

// DaemonSpawnFunc launches an on-demand local neowarpd process without stealing
// focus and returns an io.Closer handle that stops the spawned process.
type DaemonSpawnFunc func(ctx context.Context, dataDir string, ep ipc.Endpoint) (io.Closer, error)

// ADEHostConfig configures the on-demand desktop ADE module host.
// Constructing an ADEHost spawns ZERO neowarpd processes, ZERO SQLite
// connections, ZERO Python kernels, ZERO browser workers, and ZERO timers.
type ADEHostConfig struct {
	DataDir       string
	WorkspaceRoot string
	Tokens        kit.Tokens

	DeclarativeCallbacks declarative.HostCallbacks

	// PolicyEngine optionally supplies an existing L0-L3 policy engine.
	// When nil, one is lazily initialized on first approvals access.
	PolicyEngine *policy.Engine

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
	BasicModeClean    bool
	OptionalProcesses int
	ActiveTimers      int
	SQLiteConnections int
	PythonKernels     int
	BrowserWorkers    int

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

	declHost *declarative.DeclarativeHost

	policyEngine    *policy.Engine
	approvalsState  *approvals.State
	approvalsActive bool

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
// It spawns ZERO neowarpd processes, ZERO SQLite connections, ZERO Python
// kernels, ZERO browser workers, and ZERO timers.
func NewADEHost(cfg ADEHostConfig) (*ADEHost, error) {
	h := &ADEHost{
		cfg:               cfg,
		dataDir:           strings.TrimSpace(cfg.DataDir),
		workspaceRoot:     strings.TrimSpace(cfg.WorkspaceRoot),
		tokens:            cfg.Tokens,
		policyEngine:      cfg.PolicyEngine,
		keepDaemonAlive:   cfg.BotsKeepDaemonAlive,
		origDaemonRequest: cfg.DaemonClientConfig.OnRequest,
	}
	h.cfg.DaemonClientConfig.OnRequest = h.dispatchDaemonRequest
	return h, nil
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
	h.mu.Unlock()

	if decl != nil {
		decl.SetTokens(tokens)
	}
}

// SetWorkspaceRoot updates the workspace root tracked by the ADE host.
func (h *ADEHost) SetWorkspaceRoot(root string) {
	clean := strings.TrimSpace(root)
	h.mu.Lock()
	h.workspaceRoot = clean
	h.mu.Unlock()
}

// Diagnostics returns a live, side-effect-free snapshot of optional ADE module
// overhead and activation state. Never lazily creates any module.
func (h *ADEHost) Diagnostics() ADEDiagnostics {
	h.mu.Lock()
	decl := h.declHost
	eng := h.policyEngine
	appState := h.approvalsState
	appActive := h.approvalsActive
	daemon := h.liveDaemonClientLocked()
	daemonProc := h.daemonProc
	chatCount := len(h.chatSessions)
	botsEnabled := h.botsEnabled
	botsMod := h.botsMod
	h.mu.Unlock()

	var diag ADEDiagnostics
	diag.ChatSessions = chatCount
	diag.ChatActive = chatCount > 0
	diag.BotsActive = botsEnabled || botsMod != nil
	diag.BotsDaemonSpawned = daemonProc != nil
	spawnedCount := 0
	if diag.BotsDaemonSpawned {
		spawnedCount = 1
	}
	diag.OptionalProcesses = diag.PythonKernels + diag.BrowserWorkers + spawnedCount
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
		diag.ActiveTimers == 0 &&
		diag.SQLiteConnections == 0 &&
		diag.PythonKernels == 0 &&
		diag.BrowserWorkers == 0 &&
		!diag.DaemonConnected &&
		!diag.ChatActive &&
		!diag.BotsActive &&
		!diag.BotsDaemonSpawned &&
		diag.DeclarativeStreams == 0

	return diag
}

// DeactivateAllOptional tears down every active optional ADE module and returns
// the desktop host cleanly to its zero-overhead baseline:
//   - suspends Bots, clears Chat sessions, and disconnects/shuts down neowarpd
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
	decl := h.declHost
	appState := h.approvalsState
	h.approvalsActive = false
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

	if err := closeDetachedDaemon(ctx, client, proc); err != nil {
		errs = append(errs, err)
	}
	if client != nil {
		h.notifyDaemonDisconnected()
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

// Close deactivates all optional ADE modules and permanently closes the host,
// preserving a spawned neowarpd only when BotsKeepDaemonAlive is set.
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
	h.mu.Unlock()

	return h.deactivateAll(ctx, true)
}

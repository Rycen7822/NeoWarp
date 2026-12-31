package desktop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/desktop/approvals"
	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/edge"
	"github.com/egoist/mygo/ui"
)

// ErrDeactivated is returned when an in-flight optional activation completes
// after DeactivateAllOptional or Close has advanced the deactivation generation.
var ErrDeactivated = errors.New("desktop: ade host deactivated while operation was in flight")

type DaemonDialFunc func(ctx context.Context, ep ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error)

// DaemonSpawnFunc launches an on-demand neowarpd without stealing focus; its closer stops it.
type DaemonSpawnFunc func(ctx context.Context, dataDir string, ep ipc.Endpoint) (io.Closer, error)

// ADEHostConfig configures ADEHost; construction spawns no daemons, DBs, kernels, or timers.
type ADEHostConfig struct {
	DataDir       string
	WorkspaceRoot string
	Tokens        kit.Tokens

	DeclarativeCallbacks declarative.HostCallbacks

	// PolicyEngine defaults to a lazily created L0-L3 engine when nil.
	PolicyEngine *policy.Engine

	DaemonDialer       DaemonDialFunc
	DaemonSpawner      DaemonSpawnFunc
	DaemonClientConfig ipc.ClientConfig

	EdgeManager    *edge.Manager
	EdgeBinaryPath string
	EdgeEndpoint   *ipc.Endpoint

	// BotsKeepDaemonAlive preserves an on-demand spawned neowarpd across Close.
	BotsKeepDaemonAlive bool
	BotsActions         botsui.BotActions

	ApprovalsPostUI func(func()) bool
	OnCopy          func(string) error
}

type ADEDiagnostics struct {
	BasicModeClean    bool
	OptionalProcesses int
	ActiveTimers      int
	SQLiteConnections int
	PythonKernels     int
	BrowserWorkers    int

	DaemonConnected    bool
	EdgeConnected      bool
	DeclarativeActive  bool
	DeclarativeStreams int
	ApprovalsPending   int
	ApprovalsActive    bool
	ChatActive         bool
	ChatSessions       int
	BotsActive         bool
	BotsDaemonSpawned  bool
}

type DrainingDaemonInfo struct {
	Endpoint   ipc.Endpoint `json:"endpoint"`
	SessionIDs []string     `json:"session_ids,omitempty"`
	PID        int          `json:"pid,omitempty"`
	BinaryHash string       `json:"binary_hash,omitempty"`
}

type drainingClientMeta struct {
	endpoint   ipc.Endpoint
	pid        int
	binaryHash string
}

type drainingSessionBusyState struct {
	compacting         bool
	pendingPromptCount int
	pendingPromptIDs   map[string]struct{}
}

// ADEHost manages optional ADE modules lazily with zero basic-mode startup overhead.
type ADEHost struct {
	mu            sync.Mutex
	cfg           ADEHostConfig
	clientID      string
	dataDir       string
	workspaceRoot string
	tokens        kit.Tokens
	closed        bool
	deactivateGen uint64
	daemonGen     uint64
	drainingSwap  atomic.Bool

	declHost *declarative.DeclarativeHost

	policyEngine    *policy.Engine
	approvalsState  *approvals.State
	approvalsActive bool

	chatSessions        map[string]*chatui.SessionState
	chatDecoders        map[string]*journal.TextAppendDecoder
	chatResyncInFlight  map[string]bool
	chatEarly           map[string]*earlyChatBuffer
	chatResync          map[string]*chatResyncState
	chatQueueSync       map[string]*chatQueueSyncState
	chatPendingEvents   map[string][]journal.WireEvent
	chatSyncMu          sync.Mutex
	chatSync            map[*chatui.SessionState]*chatSessionSyncMeta
	chatApplyMu         sync.Mutex
	onChatLifecycle     func(sessionID string)
	onChatCommands      func(sess *chatui.SessionState, commandsJSON string)
	onChatTitle         func(sessionID, title, source string)
	onBotSessionChanged func(botID, sessionID string)
	onChatFileChange    func(sessionID string)
	onChatToolChanges   func(sess *chatui.SessionState)
	projectsActive      bool
	boardsActive        bool
	botsMod             *botsui.Module
	botsEnabled         bool
	botsDaemonSuspended bool
	botsSuspendSynced   bool
	botsToggleGen       uint64
	botsSuspendedGen    uint64
	botsSuspendMu       sync.Mutex
	keepDaemonAlive     bool

	daemonClient          *ipc.Client
	daemonProc            io.Closer
	daemonFlight          *daemonStartFlight
	daemonVersion         string
	daemonBinaryHash      string
	daemonSupportsHandoff bool
	drainingClients       map[string]*ipc.Client
	drainingMeta          map[*ipc.Client]*drainingClientMeta
	drainingBusy          map[string]*drainingSessionBusyState
	lastDaemonEndpoint    *ipc.Endpoint
	hasConnectedOnce      bool
	onDaemonConnect       func(*ipc.Client)
	onDaemonDisconnect    func()
	onDaemonReconnect     func(*ipc.Client)
	onDaemonHello         func(version, binaryHash string)
	onDrainingAttach      func(context.Context, *ipc.Client)
	onFeedEvent           func(feedID, state string)
	onSwarmEvent          func(sessionID string, snap swarmcore.Snapshot)
	onChannelStatus       func(ev ChannelStatusEvent)
	onDaemonRequest       func(ctx context.Context, method string, params json.RawMessage) (any, error)
	origDaemonRequest     func(ctx context.Context, method string, params json.RawMessage) (any, error)
	reconnectMu           sync.Mutex
	reconnectGen          uint64
	reconnectCancel       context.CancelFunc
	reconnectWakeCh       chan struct{}
	reconnectRunning      atomic.Bool
	reconnectBaseBackoff  time.Duration
	reconnectMaxBackoff   time.Duration

	edgeMgr        *edge.Manager
	ownsEdgeMgr    bool
	edgeFeedSubMu  sync.Mutex
	edgeFeedSubCli *edge.Client
	edgeFeedUnsub  func()
}

func newDesktopClientID() string {
	var raw [2]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("desktop-%d-%s", os.Getpid(), hex.EncodeToString(raw[:]))
}

func NewADEHost(cfg ADEHostConfig) (*ADEHost, error) {
	h := &ADEHost{
		cfg:                  cfg,
		clientID:             newDesktopClientID(),
		dataDir:              strings.TrimSpace(cfg.DataDir),
		workspaceRoot:        strings.TrimSpace(cfg.WorkspaceRoot),
		tokens:               cfg.Tokens,
		policyEngine:         cfg.PolicyEngine,
		keepDaemonAlive:      cfg.BotsKeepDaemonAlive,
		origDaemonRequest:    cfg.DaemonClientConfig.OnRequest,
		reconnectWakeCh:      make(chan struct{}, 1),
		reconnectBaseBackoff: time.Second,
		reconnectMaxBackoff:  15 * time.Second,
	}
	h.cfg.DaemonClientConfig.OnRequest = h.dispatchDaemonRequest
	if cfg.EdgeManager != nil {
		h.edgeMgr = cfg.EdgeManager
	} else if cfg.DaemonDialer == nil || cfg.EdgeEndpoint != nil || strings.TrimSpace(cfg.EdgeBinaryPath) != "" {
		var primaryEP *ipc.Endpoint
		if h.dataDir != "" && cfg.EdgeEndpoint == nil {
			if ep, epErr := ipc.DefaultEndpoint(h.dataDir); epErr == nil {
				primaryEP = &ep
			}
		}
		h.edgeMgr = edge.NewManager(edge.ManagerConfig{
			DataDir:         h.dataDir,
			BinaryPath:      strings.TrimSpace(cfg.EdgeBinaryPath),
			IdleTimeout:     30 * time.Second,
			PrimaryEndpoint: primaryEP,
			DefaultEndpoint: cfg.EdgeEndpoint,
		})
		h.ownsEdgeMgr = true
	}
	return h, nil
}

// EdgeManager returns the lazy neowarp-edge manager owned or attached to ADEHost.
func (h *ADEHost) EdgeManager() *edge.Manager {
	if h == nil {
		return nil
	}
	return h.edgeMgr
}

// ClientID returns this desktop instance's unique client identifier for daemon lease and bridge ownership.
func (h *ADEHost) ClientID() string {
	if h == nil {
		return "desktop"
	}
	h.mu.Lock()
	id := h.clientID
	if id == "" {
		id = newDesktopClientID()
		h.clientID = id
	}
	h.mu.Unlock()
	return id
}

func (h *ADEHost) DeclarativeHost() *declarative.DeclarativeHost {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.declHost == nil {
		h.declHost = declarative.NewDeclarativeHost(h.tokens, h.cfg.DeclarativeCallbacks)
	}
	return h.declHost
}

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

// ApprovalsState lazily creates approvals.State without writing signals during render;
// call SyncApprovals outside render to pull fresh snapshots from policy.Engine.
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
	extraCallers := h.drainingDaemonCallersLocked()
	wsRoot := h.workspaceRoot
	h.mu.Unlock()
	if client != nil || len(extraCallers) > 0 {
		st.SetExtraDaemonClients(extraCallers)
		if client != nil && (created || !wasActive || st.DaemonClient() == nil) {
			st.SetDaemonClient(client, wsRoot)
		}
		if (created || !wasActive || st.DaemonClient() == nil) && (h.cfg.ApprovalsPostUI != nil || st.HasMountedContext()) {
			go func() {
				_ = st.SyncFromDaemon(context.Background(), client)
			}()
		}
	}
	return st
}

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

func (h *ADEHost) OpenChatSession(id, title string) *chatui.SessionState {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		cleanID = "chat-default"
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	if h.chatSessions == nil {
		h.chatSessions = make(map[string]*chatui.SessionState)
	}
	if existing, ok := h.chatSessions[cleanID]; ok && existing != nil {
		h.mu.Unlock()
		return existing
	}
	st := chatui.NewSessionState(cleanID, title)
	h.chatSessions[cleanID] = st
	earlyDec, earlyEvents := h.takeEarlyChatBufferLocked(cleanID)
	if earlyDec != nil {
		if h.chatDecoders == nil {
			h.chatDecoders = make(map[string]*journal.TextAppendDecoder)
		}
		h.chatDecoders[cleanID] = earlyDec
	}
	enqueued := h.enqueueChatEventsLocked(cleanID, st, earlyEvents...)
	h.mu.Unlock()
	if enqueued {
		h.scheduleChatEventDrain(cleanID, st, earlyEvents)
	}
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

// ExtractChatSession detaches id from h without closing the session or stopping neowarpd.
func (h *ADEHost) ExtractChatSession(id string) *chatui.SessionState {
	cleanID := strings.TrimSpace(id)
	if h == nil || cleanID == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.chatSessions == nil {
		return nil
	}
	st, ok := h.chatSessions[cleanID]
	if !ok || st == nil {
		return nil
	}
	delete(h.chatSessions, cleanID)
	delete(h.chatDecoders, cleanID)
	delete(h.chatResyncInFlight, cleanID)
	delete(h.chatEarly, cleanID)
	delete(h.chatResync, cleanID)
	delete(h.chatQueueSync, cleanID)
	delete(h.chatPendingEvents, cleanID)
	return st
}

// AdoptChatSession registers a detached live SessionState in h for cross-window tab transfer.
func (h *ADEHost) AdoptChatSession(st *chatui.SessionState) bool {
	if h == nil || st == nil {
		return false
	}
	cleanID := strings.TrimSpace(st.SessionID)
	if cleanID == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	if h.chatSessions == nil {
		h.chatSessions = make(map[string]*chatui.SessionState)
	}
	h.chatSessions[cleanID] = st
	return true
}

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
	var owned []*chatui.SessionState
	var ownedIDs []string
	if len(h.chatSessions) > 0 {
		owned = make([]*chatui.SessionState, 0, len(h.chatSessions))
		ownedIDs = make([]string, 0, len(h.chatSessions))
		for id, st := range h.chatSessions {
			if id != "" {
				ownedIDs = append(ownedIDs, id)
			}
			if st != nil {
				owned = append(owned, st)
			}
		}
	}
	h.chatSessions = nil
	h.chatDecoders = nil
	h.chatResyncInFlight = nil
	h.clearADEWireAuxLocked()
	h.clearChatSyncMetaFor(owned, ownedIDs)
}

// CloseChatSession removes id and stops an idle on-demand neowarpd if nothing remains active.
func (h *ADEHost) CloseChatSession(id string) {
	h.mu.Lock()
	removedLast := false
	var closedSess *chatui.SessionState
	if h.chatSessions != nil {
		cleanID := strings.TrimSpace(id)
		if existing, exists := h.chatSessions[cleanID]; exists {
			closedSess = existing
			delete(h.chatSessions, cleanID)
			delete(h.chatDecoders, cleanID)
			delete(h.chatResyncInFlight, cleanID)
			delete(h.chatEarly, cleanID)
			delete(h.chatResync, cleanID)
			delete(h.chatQueueSync, cleanID)
			delete(h.chatPendingEvents, cleanID)
			if len(h.chatSessions) == 0 {
				h.clearChatMapsLocked()
				removedLast = true
			}
		}
	}
	stopDaemon := h.stopIdleDaemonLocked(removedLast)
	h.mu.Unlock()
	if closedSess != nil {
		h.deleteChatSyncMeta(closedSess)
	}

	if stopDaemon != nil {
		stopDaemon()
	}
}

// EnableBots lazily creates the Bots module without spawning neowarpd until needed,
// and immediately unsuspends bots runtime if neowarpd is already connected.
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

// ActivateProjects keeps on-demand daemon startup enabled until DeactivateAllOptional.
func (h *ADEHost) ActivateProjects() {
	h.mu.Lock()
	if !h.closed {
		h.projectsActive = true
	}
	h.mu.Unlock()
}

// ProjectsActive reports whether the projects sidebar currently expects neowarpd connectivity.
func (h *ADEHost) ProjectsActive() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.closed && h.projectsActive
}

// SetBoardsActive marks managed board surfaces as active daemon consumers for reconnect.
func (h *ADEHost) SetBoardsActive(active bool) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if !h.closed {
		h.boardsActive = active
	}
	h.mu.Unlock()
}

// HasDaemonDemand reports whether any ADE consumer currently expects neowarpd connectivity.
func (h *ADEHost) HasDaemonDemand() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.closed && h.daemonDemandActiveLocked()
}

func (h *ADEHost) SetChatLifecycleHook(fn func(sessionID string)) {
	h.mu.Lock()
	h.onChatLifecycle = fn
	h.mu.Unlock()
}

func (h *ADEHost) SetChatCommandsHook(fn func(sess *chatui.SessionState, commandsJSON string)) {
	h.mu.Lock()
	h.onChatCommands = fn
	h.mu.Unlock()
}

func (h *ADEHost) SetChatTitleHook(fn func(sessionID, title, source string)) {
	h.mu.Lock()
	h.onChatTitle = fn
	h.mu.Unlock()
}

func (h *ADEHost) SetBotSessionChangedHook(fn func(botID, sessionID string)) {
	h.mu.Lock()
	h.onBotSessionChanged = fn
	h.mu.Unlock()
}

func (h *ADEHost) SetChatFileChangeHook(fn func(sessionID string)) {
	h.mu.Lock()
	h.onChatFileChange = fn
	h.mu.Unlock()
}

func (h *ADEHost) SetChatToolChangesHook(fn func(sess *chatui.SessionState)) {
	h.mu.Lock()
	h.onChatToolChanges = fn
	h.mu.Unlock()
}

// SetDaemonLifecycleHooks registers callbacks invoked outside h.mu on daemon attach/disconnect.
func (h *ADEHost) SetDaemonLifecycleHooks(onConnect func(*ipc.Client), onDisconnect func()) {
	h.mu.Lock()
	h.onDaemonConnect = onConnect
	h.onDaemonDisconnect = onDisconnect
	h.mu.Unlock()
}

// SetDaemonReconnectHook registers a callback invoked after a post-disconnect daemon reconnection.
func (h *ADEHost) SetDaemonReconnectHook(fn func(*ipc.Client)) {
	h.mu.Lock()
	h.onDaemonReconnect = fn
	h.mu.Unlock()
}

// SetDaemonHelloHook registers a callback invoked when rpc.hello returns daemon version and hash.
func (h *ADEHost) SetDaemonHelloHook(fn func(version, binaryHash string)) {
	h.mu.Lock()
	h.onDaemonHello = fn
	h.mu.Unlock()
}

// SetDrainingDaemonAttachHook registers a callback invoked when a draining daemon client is attached.
func (h *ADEHost) SetDrainingDaemonAttachHook(fn func(context.Context, *ipc.Client)) {
	h.mu.Lock()
	h.onDrainingAttach = fn
	h.mu.Unlock()
}

func (h *ADEHost) notifyDrainingDaemonAttached(ctx context.Context, client *ipc.Client) {
	if client == nil {
		return
	}
	h.mu.Lock()
	fn := h.onDrainingAttach
	h.mu.Unlock()
	if fn != nil {
		fn(ctx, client)
	}
}

// SetFeedEventHook registers a callback invoked for incoming daemon feed state notifications.
func (h *ADEHost) SetFeedEventHook(fn func(feedID, state string)) {
	h.mu.Lock()
	h.onFeedEvent = fn
	h.mu.Unlock()
}

// SetSwarmEventHook registers a callback invoked for incoming daemon swarm snapshot notifications.
func (h *ADEHost) SetSwarmEventHook(fn func(sessionID string, snap swarmcore.Snapshot)) {
	h.mu.Lock()
	h.onSwarmEvent = fn
	h.mu.Unlock()
}

// SetChannelStatusHook registers a callback invoked for incoming daemon channel status events.
func (h *ADEHost) SetChannelStatusHook(fn func(ev ChannelStatusEvent)) {
	h.mu.Lock()
	h.onChannelStatus = fn
	h.mu.Unlock()
}

func (h *ADEHost) notifyDaemonReconnected(client *ipc.Client) {
	if client == nil {
		return
	}
	h.mu.Lock()
	fn := h.onDaemonReconnect
	h.mu.Unlock()
	if fn != nil {
		fn(client)
	}
}

func (h *ADEHost) notifyDaemonHello(version, binaryHash string) {
	h.mu.Lock()
	fn := h.onDaemonHello
	h.mu.Unlock()
	if fn != nil {
		fn(version, binaryHash)
	}
}

func (h *ADEHost) notifyFeedEvent(feedID, state string) {
	if strings.TrimSpace(feedID) == "" || strings.TrimSpace(state) == "" {
		return
	}
	h.mu.Lock()
	fn := h.onFeedEvent
	h.mu.Unlock()
	if fn != nil {
		fn(feedID, state)
	}
}

func (h *ADEHost) notifySwarmEvent(sessionID string, snap swarmcore.Snapshot) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	h.mu.Lock()
	fn := h.onSwarmEvent
	h.mu.Unlock()
	if fn != nil {
		fn(sessionID, snap)
	}
}

func (h *ADEHost) notifyChannelStatusEvent(ev ChannelStatusEvent) {
	if strings.TrimSpace(ev.ChannelID) == "" {
		return
	}
	h.mu.Lock()
	fn := h.onChannelStatus
	h.mu.Unlock()
	if fn != nil {
		fn(ev)
	}
}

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

// DisableBots suspends bots runtime, unmounts the Bots module, and stops neowarpd when idle,
// while preserving all on-disk data.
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

// SetTokens propagates token updates to materialized ADE surfaces without creating lazy modules.
func (h *ADEHost) SetTokens(tokens kit.Tokens) {
	h.mu.Lock()
	h.tokens = tokens
	decl := h.declHost
	h.mu.Unlock()

	if decl != nil {
		decl.SetTokens(tokens)
	}
}

func (h *ADEHost) SetWorkspaceRoot(root string) {
	clean := strings.TrimSpace(root)
	h.mu.Lock()
	h.workspaceRoot = clean
	h.mu.Unlock()
}

// Diagnostics returns a side-effect-free overhead snapshot without instantiating lazy modules.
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
	edgeMgr := h.edgeMgr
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
	diag.EdgeConnected = edgeMgr != nil && edgeMgr.Connected()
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
		!diag.EdgeConnected &&
		!diag.ChatActive &&
		!diag.BotsActive &&
		!diag.BotsDaemonSpawned &&
		diag.DeclarativeStreams == 0

	return diag
}

// DeactivateAllOptional tears down all optional ADE modules and returns to zero-overhead baseline.
func (h *ADEHost) DeactivateAllOptional(ctx context.Context) error {
	return h.deactivateAll(ctx, false)
}

func (h *ADEHost) deactivateAll(ctx context.Context, respectKeepDaemonAlive bool) error {
	if ctx == nil {
		ctx = context.Background()
	}

	h.stopDaemonReconnect()
	h.stopEdgeFeedSub()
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
	h.boardsActive = false
	h.clearChatMapsLocked()
	drainingSwap := h.drainingSwap.Load()
	keepAlive := drainingSwap || (respectKeepDaemonAlive && h.keepDaemonAlive && wasBots)
	client, proc := h.detachDaemonLocked(keepAlive)
	drainClients := h.detachDrainingClientsLocked()
	h.mu.Unlock()

	if flightCancel != nil {
		flightCancel()
	}

	var errs []error
	for _, dc := range drainClients {
		if dc != nil {
			_ = dc.Close()
		}
	}
	if wasBots && !keepAlive {
		_ = suspendDaemonBots(ctx, client, true)
	}
	if botsMod != nil {
		botsMod.Suspend()
	}

	if drainingSwap {
		if client != nil {
			if err := client.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	} else if err := closeDetachedDaemon(ctx, client, proc); err != nil {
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
		appState.SetExtraDaemonClients(nil)
		appState.Clear()
	}

	return errors.Join(errs...)
}

// Close permanently shuts down ADEHost, keeping a spawned neowarpd only if BotsKeepDaemonAlive is set.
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

	err := h.deactivateAll(ctx, true)
	if h.ownsEdgeMgr && h.edgeMgr != nil {
		h.edgeMgr.Close()
	}
	return err
}

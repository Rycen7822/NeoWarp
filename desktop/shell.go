package desktop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	appicons "github.com/Rycen7822/NeoWarp/assets/icons"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/domain"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	wscontract "github.com/Rycen7822/NeoWarp/core/workspace"
	"github.com/Rycen7822/NeoWarp/desktop/boards"
	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	swarmui "github.com/Rycen7822/NeoWarp/desktop/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	factoryui "github.com/Rycen7822/NeoWarp/desktop/factory"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/preview"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/diag"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/edge"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/ptyhost"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
	termshell "github.com/Rycen7822/NeoWarp/runtime/terminal/shell"
	termssh "github.com/Rycen7822/NeoWarp/runtime/terminal/ssh"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	DefaultTerminalScrollback       = termcontract.DefaultPerTerminalScrollbackBytes
	DefaultTerminalImageLimit int64 = termcontract.DefaultImageLimitBytes

	DefaultWindowWidth  = 1280
	DefaultWindowHeight = 800

	defaultSplitPercent float32 = 55
)

type ViewMode string

const (
	ModeSplit    ViewMode = "split"
	ModeTerminal ViewMode = "terminal"
	ModeEditor   ViewMode = "editor"
	ModeDiff     ViewMode = "diff"
)

type InspectorPane string

const (
	PaneEditor InspectorPane = "editor"
	PaneDiff   InspectorPane = "diff"
)

type ShellConfig struct {
	AppVersion          string
	DataDir             string
	BootstrapDir        string
	Settings            *config.Settings
	ConfigStore         config.ConfigStore
	CrashReporter       diag.Reporter
	Budget              *session.BudgetManager
	ShowPromptIndicator *bool
	LeftSidebarOpen     *bool
	GitService          wscontract.GitService
	ExternalOpener      func(preview.ResolvedLink) error
	ClipboardCopy       func(string) error

	TerminalConn    io.ReadWriteCloser
	ConnFactory     func(ctx context.Context, spec termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error)
	PTYHost         *ptyhost.Manager
	TerminalCommand []string
	TerminalDir     string
	InitialMode     ViewMode
	EditorText      string
	DiffOld         string
	DiffNew         string

	DeclarativeCallbacks     declarative.HostCallbacks
	PolicyEngine             *policy.Engine
	DaemonDialer             DaemonDialFunc
	DaemonSpawner            DaemonSpawnFunc
	DaemonClientConfig       ipc.ClientConfig
	EdgeManager              *edge.Manager
	EdgeBinaryPath           string
	EdgeEndpoint             *ipc.Endpoint
	WSLProbe                 coreprojects.WSLDistroLister
	BotsActions              botsui.BotActions
	SecondaryWindow          bool
	initialCustomThemes      []theme.CustomThemeEntry
	initialCustomThemesReady bool

	incomingSwap *incomingHotSwap
}

// Shell owns the reactive UI state, terminal workspace, theme/kit tokens, and config.
type Shell struct {
	cfg           ShellConfig
	store         config.ConfigStore
	crashReporter diag.Reporter
	bootstrapper  *termshell.Bootstrapper

	mu            sync.RWMutex
	settings      config.Settings
	keymap        *config.Keymap
	resolvedTheme *theme.ResolvedTheme
	customThemes  []theme.CustomThemeEntry
	tokens        kit.Tokens
	uiTheme       *ui.Theme
	editorTheme   *editor.Theme
	tr            *i18n.Translator

	workspace    *workspace.Workspace
	ptyHost      *ptyhost.Manager
	ownsPTYHost  bool
	wb           *workbench
	editorState  *editor.State
	diffState    *editor.DiffState
	inspectorURI string

	mode         *ui.Signal[ViewMode]
	inspector    *ui.Signal[InspectorPane]
	splitPercent *ui.Signal[float32]
	splitDir     *ui.Signal[termcontract.SplitDirection]
	splitSwapped *ui.Signal[bool]
	tabsRev      *ui.Signal[uint64]
	activeTabRev *ui.Signal[uint64]
	chromeRev    *ui.Signal[uint64]
	uiZoomSig    *ui.Signal[float32]
	motionSig    *ui.Signal[ui.MotionSetting]

	findState           *kit.FindBarState
	findOwnerMu         sync.Mutex
	findOwnerSessionID  string
	findOwnerTerm       weak.Pointer[terminal.Terminal]
	paletteState        *kit.CommandPaletteState
	newMenuOpen         *ui.Signal[bool]
	settingsState       *settingsui.State
	confirmCloseOpen    *ui.Signal[bool]
	gitDiffRev          *ui.Signal[uint64]
	activeCWD           *ui.Signal[string]
	chatTabs            *ui.Signal[[]chatTabEntry]
	activeChatTab       *ui.Signal[string]
	blankTabs           *ui.Signal[[]blankTabEntry]
	activeBlankTab      *ui.Signal[string]
	newTabScope         *ui.Signal[string]
	wslProbe            coreprojects.WSLDistroLister
	wslUseShared        bool
	localWSLEnvs        *ui.Signal[[]rpcv1.Environment]
	wslProbeMu          sync.Mutex
	wslProbeInFly       bool
	wslProbeAt          time.Time
	wslProbeValid       bool
	splitChatID         string
	tabWorkspace        map[string]tabWorkspaceBinding
	chatBindings        map[string]tabWorkspaceBinding
	tabOrder            []string
	lastGroupCtx        newTabGroupContext
	botsEnabledSig      *ui.Signal[bool]
	botsRev             *ui.Signal[uint64]
	factoryEnabledSig   *ui.Signal[bool]
	factoryOnlineSig    *ui.Signal[bool]
	factoryTabOpen      *ui.Signal[bool]
	factoryTabActive    *ui.Signal[bool]
	factoryOnline       atomic.Bool
	factoryDeactivated  atomic.Bool
	factoryRefreshDirty atomic.Bool
	factoryLoadedOnce   atomic.Bool
	factoryLoadInFlight atomic.Bool
	factoryMu           sync.Mutex
	factoryState        *factoryui.State
	blankSeq            atomic.Uint64
	botMetaMu           sync.RWMutex
	botMeta             map[string]rpcv1.BotRecord
	sessionCanvasMu     sync.Mutex
	sessionCanvas       map[string]*sessionCanvasGens
	fileIndex           workspaceFileIndex
	slashIndex          slashCommandIndex
	uiCtx               kit.ContextBinder
	toasts              *kit.ToastHost
	statusPills         *kit.StatusPillStore
	bridge              *DesktopBridge
	selfControlSyncMu   sync.Mutex

	livestreamMu         sync.Mutex
	livestreamReg        *livestream.Registry
	livestreamSuspended  atomic.Bool
	surfaceDeactGen      atomic.Uint64
	liveUIPolicy         *ui.Signal[openui.LivePolicy]
	windowPaused         *ui.Signal[bool]
	windowPausedAtomic   atomic.Bool
	windowInactiveAtomic atomic.Bool

	rightBoardOpen           *ui.Signal[bool]
	rightBoardWidth          *ui.Signal[float32]
	rightBoardExpanded       *ui.Signal[bool]
	rightBoardExpandPrompt   *ui.Signal[bool]
	boardDockState           *boards.DockState
	boardsSig                *ui.Signal[[]bothome.BoardRecord]
	remoteChannelsSig        *ui.Signal[[]boards.RemoteChannelOption]
	boardRemoteWatchesSig    *ui.Signal[[]boards.RemoteWatchInfo]
	channelsSeq              atomic.Uint64
	boardWatchesSeq          atomic.Uint64
	botPluginsSyncMu         sync.Mutex
	botPluginsSeq            atomic.Uint64
	swarmMu                  sync.Mutex
	swarmStates              map[string]*swarmui.PanelState
	swarmWatched             map[string]bool
	swarmWorkerGen           map[string]uint64
	swarmAutoOpened          map[string]bool
	paneSwarmWatchers        map[string]*paneSwarmEntry
	swarmHintRev             *ui.Signal[uint64]
	feedStatesSig            *ui.Signal[map[string]string]
	feedStatesMu             sync.Mutex
	feedStatesCache          map[string]string
	feedStatesSeq            atomic.Uint64
	feedLeaseMu              sync.Mutex
	feedLeaseEntries         map[string]*feedLeaseSyncEntry
	boardsSyncSeq            atomic.Uint64
	warehouseSyncSeq         atomic.Uint64
	livePolicySeq            atomic.Uint64
	warehouseSig             *ui.Signal[[]bothome.WarehouseSummary]
	warehouseDialogOpen      *ui.Signal[bool]
	warehouseDialogBotID     *ui.Signal[string]
	warehouseDialogSessionID *ui.Signal[string]
	saveWarehouseOpen        *ui.Signal[bool]
	saveWarehouseDraft       *ui.Signal[boards.SaveWarehouseDraft]
	pendingSurfaceMu         sync.Mutex
	pendingBoards            []bothome.BoardRecord
	pendingBoardsSeq         uint64
	pendingBoardsGen         uint64
	hasPendingBoards         bool
	pendingWarehouse         []bothome.WarehouseSummary
	pendingWarehouseSeq      uint64
	pendingWarehouseGen      uint64
	hasPendingWarehouse      bool
	pendingLivePolicy        openui.LivePolicy
	pendingLivePolicySeq     uint64
	hasPendingLivePolicy     bool
	pendingWindowPaused      bool
	hasPendingWindowPaused   bool
	pendingSurfaceFns        []func()

	win                 *mygo.Window
	winMgr              *WindowManager
	tabBarDrop          *kit.TabBarDropController
	lifeCtx             context.Context
	lifeCancel          context.CancelFunc
	wakeMu              sync.Mutex
	wakeCancel          context.CancelFunc
	wakeDone            chan struct{}
	wakeConnect         atomic.Bool
	configWatchMu       sync.Mutex
	configWatchCancel   context.CancelFunc
	configWatchNudge    chan struct{}
	configWatchReady    chan struct{}
	configWatchDone     chan struct{}
	configWatchPeriod   time.Duration
	configWatchDebounce time.Duration
	lastSettingsHash    string
	hotUpdate           *HotUpdateController
	incomingSwap        *incomingHotSwap
	closingForHotSwap   atomic.Bool
	closed              atomic.Bool
	closeOnce           sync.Once
	closeErr            error
	forceClose          atomic.Bool
	unsubOSTheme        func()
	unsubWinLife        []func()
	reclaimMu           sync.Mutex
	reclaimTimer        *time.Timer
	startupTrimTimer    *time.Timer
	pendingForceWSTrim  bool
	lastWSTrim          time.Time
}

const (
	memoryReclaimDebounce      = 2 * time.Second
	workingSetTrimCooldown     = 30 * time.Second
	startupWorkingSetTrimDelay = 12 * time.Second
)

func (sh *Shell) setWindowInactive(inactive bool) {
	if sh == nil || sh.closed.Load() {
		return
	}
	prev := sh.windowInactiveAtomic.Swap(inactive)
	if prev && !inactive {
		sh.nudgeForegroundPollers()
	}
}

func (sh *Shell) isWindowPollingSuppressed() bool {
	if sh == nil {
		return true
	}
	return sh.windowPausedAtomic.Load() || sh.windowInactiveAtomic.Load()
}

func (sh *Shell) nudgeForegroundPollers() {
	if sh == nil || sh.closed.Load() {
		return
	}
	sh.nudgeFilesPoller()
	sh.nudgeGitPoller()
	sh.nudgeConfigWatcher()
	if sh.workspace != nil {
		if paneID := strings.TrimSpace(sh.workspace.ActivePaneID()); paneID != "" {
			sh.nudgePaneSwarmDiscovery(paneID)
		}
	}
}

func (sh *Shell) trimIdleCaches() {
	if sh == nil || sh.closed.Load() {
		return
	}
	sh.fileIndex.trimStale(time.Now())
	chatui.SharedChatImageLRU().TrimIdle()
	icons.TrimSymbolSVGCache()
	swarmui.TrimAvatarCaches()
	sh.postUI(sh.trimIdleUICaches)
}

func (sh *Shell) trimIdleUICaches() {
	if sh == nil || sh.closed.Load() || sh.wb == nil {
		return
	}
	wb := sh.wb
	if wb.previewState != nil && wb.previewState.Mode() != preview.ModeEmpty {
		previewVisible := sh.mode != nil && sh.inspector != nil &&
			sh.mode.Peek() == ModeSplit && sh.inspector.Peek() == PanePreview
		if !previewVisible {
			wb.previewState.ClearPreview()
		}
	}
	if wb.reviewState != nil {
		wb.reviewState.TrimIdleDiffs()
	}
	if wb.ade == nil || sh.chatTabs == nil {
		return
	}
	activeChat := ""
	if !sh.SettingsActive() {
		activeChat = sh.ActiveChatTabID()
	}
	splitSess := sh.SplitChatSession()
	for _, entry := range sh.chatTabs.Peek() {
		if entry.ID == activeChat {
			continue
		}
		if sess := wb.ade.ChatSession(entry.SessionID); sess != nil && sess != splitSess {
			sess.ReleaseColdUIState()
		}
	}
}

func (sh *Shell) reclaimMemory() {
	if sh.closed.Load() {
		return
	}
	sh.trimIdleCaches()
	sh.reclaimMu.Lock()
	forceTrimWS := sh.pendingForceWSTrim
	sh.pendingForceWSTrim = false
	sh.reclaimMu.Unlock()
	runtime.GC()
	debug.FreeOSMemory()
	sh.reclaimMu.Lock()
	shouldTrim := forceTrimWS || sh.lastWSTrim.IsZero() || time.Since(sh.lastWSTrim) >= workingSetTrimCooldown
	if shouldTrim {
		sh.lastWSTrim = time.Now()
	}
	sh.reclaimMu.Unlock()
	if shouldTrim {
		trimProcessWorkingSet()
	}
}

func (sh *Shell) scheduleMemoryReclaim() {
	sh.scheduleMemoryReclaimMode(false)
}

func (sh *Shell) scheduleBackgroundMemoryReclaim() {
	sh.scheduleMemoryReclaimMode(true)
}

func (sh *Shell) scheduleMemoryReclaimMode(forceTrimWS bool) {
	if sh.closed.Load() {
		return
	}
	sh.reclaimMu.Lock()
	defer sh.reclaimMu.Unlock()
	if sh.closed.Load() {
		return
	}
	if forceTrimWS {
		sh.pendingForceWSTrim = true
	}
	if sh.reclaimTimer != nil {
		sh.reclaimTimer.Reset(memoryReclaimDebounce)
		return
	}
	sh.reclaimTimer = time.AfterFunc(memoryReclaimDebounce, sh.reclaimMemory)
}

func (sh *Shell) scheduleStartupWorkingSetTrim() {
	if sh.closed.Load() {
		return
	}
	sh.reclaimMu.Lock()
	defer sh.reclaimMu.Unlock()
	if sh.closed.Load() || sh.startupTrimTimer != nil {
		return
	}
	sh.startupTrimTimer = time.AfterFunc(startupWorkingSetTrimDelay, func() {
		if sh.closed.Load() {
			return
		}
		sh.reclaimMu.Lock()
		sh.lastWSTrim = time.Now()
		sh.reclaimMu.Unlock()
		trimProcessWorkingSet()
	})
}

func (sh *Shell) stopMemoryReclaim() {
	sh.reclaimMu.Lock()
	tm := sh.reclaimTimer
	sh.reclaimTimer = nil
	stm := sh.startupTrimTimer
	sh.startupTrimTimer = nil
	sh.reclaimMu.Unlock()
	if tm != nil {
		tm.Stop()
	}
	if stm != nil {
		stm.Stop()
	}
}

func DefaultTerminalOptions(
	onKey func(ui.Modifiers, ui.Key) bool,
	onSearch func(terminal.SearchStatus),
) terminal.Options {
	return terminal.Options{
		Theme:           theme.ToTerminalTheme(theme.Campbell().Palette()),
		Scrollback:      DefaultTerminalScrollback,
		ImageLimit:      DefaultTerminalImageLimit,
		InputQueueLimit: termcontract.DefaultInputQueueBytes,
		QueryQueueLimit: termcontract.DefaultQueryQueueBytes,
		CopyOnSelect:    terminal.CopyOnSelectClipboard,
		NoBlink:         true,
		NoExitMessage:   true,
		OnKey:           onKey,
		OnSearch:        onSearch,
	}
}

func NewShell(cfg ShellConfig) (*Shell, error) {
	cfg.DataDir = absIfSet(cfg.DataDir)
	cfg.BootstrapDir = absIfSet(cfg.BootstrapDir)
	cfg.TerminalDir = absIfSet(cfg.TerminalDir)
	var customThemes []theme.CustomThemeEntry
	if cfg.initialCustomThemesReady {
		customThemes = cfg.initialCustomThemes
	} else if cfg.DataDir != "" {
		_, _ = i18n.LoadOverlays(cfg.DataDir)
		termshell.SetBootstrapOverlayDir(cfg.DataDir)
		customThemes, _ = theme.DiscoverCustomThemes(cfg.DataDir)
	}
	ctx := context.Background()
	settings := config.DefaultSettings()
	if cfg.Settings != nil {
		settings = *cfg.Settings
	} else if cfg.ConfigStore != nil {
		loaded, err := cfg.ConfigStore.Load(ctx)
		if err == nil || errors.Is(err, config.ErrCorruptFile) {
			settings = loaded
		}
	}
	savedLayout := settings.Layout
	hasSavedLayout := len(savedLayout.Tabs) > 0
	if usesBundledHackFont(settings) {
		WarmBundledFonts()
	}

	km, err := config.NewKeymap(settings.Keybindings)
	if err != nil {
		km, _ = config.NewKeymap(nil)
	}

	resolvedTheme, _, _ := theme.ResolveWithCustomThemes(settings.Theme.ID, settings.Theme.CustomPath, customThemes)
	tb := buildThemeBundle(resolvedTheme, settings)

	mode := cfg.InitialMode
	if mode == "" {
		mode = ModeTerminal
	}
	initialDir := resolveInitialDir(cfg.TerminalDir)

	lifeCtx, lifeCancel := context.WithCancel(context.Background())

	sh := &Shell{
		cfg:                      cfg,
		store:                    cfg.ConfigStore,
		crashReporter:            cfg.CrashReporter,
		bootstrapper:             termshell.NewBootstrapper(cfg.BootstrapDir),
		lifeCtx:                  lifeCtx,
		lifeCancel:               lifeCancel,
		settings:                 settings,
		keymap:                   km,
		resolvedTheme:            resolvedTheme,
		customThemes:             customThemes,
		tokens:                   tb.tokens,
		uiTheme:                  tb.uiTheme,
		editorTheme:              tb.editorTheme,
		tr:                       i18n.NewTranslator(settings.Locale),
		inspectorURI:             "desktop/shell.go",
		mode:                     ui.NewSignal(mode),
		inspector:                ui.NewSignal(PaneEditor),
		splitPercent:             ui.NewSignal(defaultSplitPercent),
		splitDir:                 ui.NewSignal(termcontract.SplitHorizontal),
		splitSwapped:             ui.NewSignal(false),
		tabsRev:                  ui.NewSignal[uint64](0),
		activeTabRev:             ui.NewSignal[uint64](0),
		chromeRev:                ui.NewSignal[uint64](0),
		uiZoomSig:                ui.NewSignal(settings.UIZoomFactor()),
		motionSig:                ui.NewSignal(motionSettingFromConfig(settings.EffectiveMotionMode())),
		findState:                kit.NewFindBarState(),
		paletteState:             kit.NewCommandPaletteState(),
		newMenuOpen:              ui.NewSignal(false),
		settingsState:            settingsui.NewState(settings),
		confirmCloseOpen:         ui.NewSignal(false),
		gitDiffRev:               ui.NewSignal[uint64](0),
		activeCWD:                ui.NewSignal(initialDir),
		chatTabs:                 ui.NewSignalFunc[[]chatTabEntry](nil, nil),
		activeChatTab:            ui.NewSignal(""),
		blankTabs:                ui.NewSignalFunc[[]blankTabEntry](nil, nil),
		activeBlankTab:           ui.NewSignal(""),
		newTabScope:              ui.NewSignal(newTabScopeStandalone),
		localWSLEnvs:             ui.NewSignalFunc([]rpcv1.Environment(nil), wslEnvSlicesEqual),
		botsEnabledSig:           ui.NewSignal(settings.BotsEnabled),
		botsRev:                  ui.NewSignal[uint64](0),
		factoryEnabledSig:        ui.NewSignal(settings.FactoryPlugin.Enabled),
		factoryOnlineSig:         ui.NewSignal(false),
		factoryTabOpen:           ui.NewSignal(false),
		factoryTabActive:         ui.NewSignal(false),
		toasts:                   kit.NewToastHost(kit.ToastHostConfig{DefaultTTL: kit.DefaultToastTTL}),
		statusPills:              kit.NewStatusPillStore(),
		liveUIPolicy:             ui.NewSignal(livePolicyFromSettings(settings)),
		windowPaused:             ui.NewSignal(false),
		rightBoardOpen:           ui.NewSignal(savedLayout.RightBoardOpen),
		rightBoardWidth:          ui.NewSignal(clampRightSidebarWidth(float32(savedLayout.RightBoardWidth), 0)),
		rightBoardExpanded:       ui.NewSignal(false),
		rightBoardExpandPrompt:   ui.NewSignal(false),
		boardDockState:           boards.NewDockState(),
		boardsSig:                ui.NewSignalFunc[[]bothome.BoardRecord](nil, nil),
		remoteChannelsSig:        ui.NewSignalFunc[[]boards.RemoteChannelOption](nil, nil),
		boardRemoteWatchesSig:    ui.NewSignalFunc[[]boards.RemoteWatchInfo](nil, nil),
		swarmHintRev:             ui.NewSignal[uint64](0),
		incomingSwap:             cfg.incomingSwap,
		feedStatesSig:            ui.NewSignalFunc[map[string]string](nil, nil),
		feedStatesCache:          make(map[string]string),
		feedLeaseEntries:         make(map[string]*feedLeaseSyncEntry),
		warehouseSig:             ui.NewSignalFunc[[]bothome.WarehouseSummary](nil, nil),
		warehouseDialogOpen:      ui.NewSignal(false),
		warehouseDialogBotID:     ui.NewSignal(""),
		warehouseDialogSessionID: ui.NewSignal(""),
		saveWarehouseOpen:        ui.NewSignal(false),
		saveWarehouseDraft:       ui.NewSignalFunc(boards.SaveWarehouseDraft{}, nil),
		tabBarDrop:               kit.NewTabBarDropController(),
	}
	sh.toasts.SetPostUI(sh.uiCtx.Post)
	sh.statusPills.SetPostUI(sh.uiCtx.Post)

	if err := sh.initWorkbench(ctx); err != nil {
		sh.closed.Store(true)
		lifeCancel()
		return nil, err
	}
	sh.syncSanitizerSettings()
	sh.hotUpdate = newHotUpdateController(sh)
	if !cfg.SecondaryWindow && sh.incomingSwap == nil {
		sh.startUIWakeListener()
		sh.hotUpdate.Start()
	}

	connFactory := cfg.ConnFactory
	if connFactory == nil && cfg.TerminalConn != nil {
		var once sync.Once
		firstConn := cfg.TerminalConn
		connFactory = func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			var c io.ReadWriteCloser
			once.Do(func() { c = firstConn })
			if c == nil {
				return nil, fmt.Errorf("desktop: single TerminalConn already consumed")
			}
			return c, nil
		}
	}

	if cfg.PTYHost != nil {
		sh.ptyHost = cfg.PTYHost
	} else if connFactory == nil {
		sh.ptyHost = ptyhost.NewManager(ptyhost.ManagerConfig{
			DataDir:   resolveDataDir(cfg.DataDir),
			ConPTYDLL: strings.TrimSpace(os.Getenv("NEOWARP_CONPTY_DLL")),
		})
		sh.ownsPTYHost = true
	}

	showPromptInd := cfg.ShowPromptIndicator
	if showPromptInd == nil {
		off := false
		showPromptInd = &off
	}

	prefs := workspace.TerminalPrefsFromSettings(settings)
	sh.workspace = workspace.New(workspace.Config{
		Theme:               resolvedTheme,
		Budget:              cfg.Budget,
		MaxUndo:             settings.EffectiveUndoCloseMax(),
		ShowPromptIndicator: showPromptInd,
		InputMode:           settings.EffectiveInputMode(),
		ConnFactory:         connFactory,
		PTYHost:             sh.ptyHost,
		PrepareSpec:         sh.prepareWorkspaceSpec,
		ToolbeltActive: func() bool {
			return sh.wb != nil && sh.wb.toolbeltState.Agent.Get().Active
		},
		OSCParserFactory: func() termcontract.OSCStreamParser {
			return termshell.NewOSCParser()
		},
		OnKey: func(_ string, mods ui.Modifiers, key ui.Key) bool {
			return sh.handleTerminalKey(mods, key)
		},
		OnSearch: func(sessionID string, status terminal.SearchStatus) {
			sh.HandleSearchStatusForSession(sessionID, status)
		},
		OnMetadataChange: func() {
			sh.syncActiveTabMetadata()
		},
		OnFocusChange: func(paneID string) {
			sh.syncActiveTabMetadata()
			sh.syncFindActivePane()
			sh.nudgePaneSwarmDiscovery(paneID)
			sh.nudgeFilesPoller()
		},
		OnClickCWD: func(paneID, cwd string) {
			if sh.wb == nil {
				return
			}
			sh.syncClickedPaneWorkspace(paneID, cwd)
			sh.ToggleLeftPane(LeftFiles)
		},
		OnClickGit: func(paneID, cwd string) {
			if sh.wb == nil {
				return
			}
			sh.syncClickedPaneWorkspace(paneID, cwd)
			sh.ToggleGitReview()
		},
		OnSplitPane: func(paneID string, dir termcontract.SplitDirection) {
			_, _ = sh.splitPaneByID(context.Background(), paneID, dir)
		},
		OnCopyPath: func(path string) {
			sh.copyToClipboard(path)
		},
		OnCommandSubmitted: func(paneID, cmd, cwd string) {
			if sh.wb != nil && sh.wb.toolbeltState != nil {
				sh.wb.toolbeltState.DetectCommand(cmd, domain.ShellKind(""), domain.Host{}, cwd)
			}
			sh.onTerminalCommandSubmitted(paneID, cmd, cwd)
		},
		OnCommandFinished: func(paneID string) {
			if sh.wb != nil && sh.wb.toolbeltState != nil && sh.wb.toolbeltState.IsAgentActive() {
				sh.wb.toolbeltState.Deactivate()
			}
			sh.onTerminalCommandFinished(paneID)
			sh.refreshPaneGitAfterCommand(paneID)
		},
		OnPaneClosed: sh.stopPaneSwarm,
		PostUI:       sh.uiCtx.Post,
		TerminalFont: kit.ToTerminalFont(tb.tokens.TerminalFont),
		UIFont:       tb.tokens.UIFont,
		Locale:       settings.Locale,
		NoBlink:      !settings.CursorBlinkEnabled(),
		Prefs:        &prefs,
	})
	sh.workspace.SetDefaultScrollbackBytes(settings.EffectiveScrollbackMiB() << 20)
	sh.workspace.SetNewTabAfterCurrent(settings.EffectiveNewTabPlacement() == config.NewTabAfterCurrent)
	sh.workspace.SetUndoCloseConfig(settings.UndoCloseTabEnabled(), settings.EffectiveUndoCloseMax())
	sh.syncWorkspaceEnvSeal()

	restored := false
	if sh.incomingSwap != nil {
		sh.applyHotSwapManifest(ctx, sh.incomingSwap.manifest)
		sh.initLocalWSLProbe()
		sh.refreshLocalWSLEnvironmentsAsync(false)
		sh.startConfigWatcher()
		return sh, nil
	}
	if cfg.SecondaryWindow {
		sh.bumpTabs()
		sh.syncActiveTabMetadata()
		sh.initLocalWSLProbe()
		sh.refreshLocalWSLEnvironmentsAsync(false)
		sh.startConfigWatcher()
		return sh, nil
	}
	if sh.usesLiveLocalWorkspace() && sh.workspace.ReattachOrphanPTYSessions(ctx) > 0 {
		restored = true
	}
	if !restored && hasSavedLayout && settings.RestoreSessionEnabled() {
		if _, err := sh.workspace.RestoreAndActivate(ctx, savedLayout.Tabs, savedLayout.ActiveTab); err == nil {
			restored = true
		} else {
			_ = sh.workspace.Manager().CloseAll()
		}
	}
	if !restored {
		spec := sh.defaultLaunchSpec()
		if _, err := sh.workspace.OpenTab(ctx, spec); err != nil {
			sh.closed.Store(true)
			lifeCancel()
			sh.waitUIWakeListener()
			_ = sh.workspace.Close()
			return nil, fmt.Errorf("open initial terminal tab: %w", err)
		}
	}
	for _, tab := range sh.workspace.Tabs() {
		sh.tabOrder = append(sh.tabOrder, tab.ID)
	}
	sh.bumpTabs()
	sh.syncActiveTabMetadata()
	sh.initLocalWSLProbe()
	sh.refreshLocalWSLEnvironmentsAsync(false)
	sh.startConfigWatcher()
	return sh, nil
}

type shellThemeBundle struct {
	tokens      kit.Tokens
	uiTheme     *ui.Theme
	editorTheme *editor.Theme
}

func buildThemeBundle(resolved *theme.ResolvedTheme, st config.Settings) shellThemeBundle {
	tokens := kit.TokensFromTheme(resolved, st.UIFont, st.TerminalFont)
	tokens.Locale = i18n.NormalizeLocale(string(st.Locale))
	tokens.Palette = theme.EnhanceLightUIText(tokens.Palette)
	tokens.Palette = tokens.Palette.EnhanceFactoryWarmPalette()
	uiTheme := theme.ToUIThemeWithRuler(tokens.Palette, tokens.Ruler)
	uiTheme.Accent = kit.AccentFill(tokens.Palette)
	uiTheme.AccentText = kit.AccentOnFill(tokens.Palette)
	uiTheme.Focus = kit.AccentFill(tokens.Palette)
	uiTheme.Danger = kit.Color(tokens.Palette.UIDangerText(tokens.Palette.Surface2))
	kit.ApplyUIFontTheme(uiTheme, tokens.UIFont)
	return shellThemeBundle{
		tokens:      tokens,
		uiTheme:     uiTheme,
		editorTheme: theme.ToEditorTheme(tokens.Palette, uiTheme),
	}
}

func absIfSet(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		return abs
	}
	return trimmed
}

func resolveDataDir(configured string) string {
	if dir := absIfSet(configured); dir != "" {
		return dir
	}
	if resolved, err := config.ResolveDataDir(); err == nil {
		return absIfSet(resolved)
	}
	return ""
}

func (sh *Shell) usesLiveLocalWorkspace() bool {
	return sh.cfg.ConnFactory == nil && sh.cfg.TerminalConn == nil
}

func (sh *Shell) syncActivePaneGitInfo(paneID string) {
	if sh.workspace == nil {
		return
	}
	if paneID == "" {
		paneID = sh.workspace.ActivePaneID()
	}
	if paneID == "" {
		return
	}
	branch, filesCount, added, deleted := sh.gitDiffSummary()
	sh.workspace.SetPaneGitInfo(paneID, workspace.PaneGitInfo{
		Branch:  branch,
		Files:   filesCount,
		Added:   added,
		Deleted: deleted,
	})
}

func resolveInitialDir(configured string) string {
	if clean := strings.TrimSpace(configured); clean != "" {
		return clean
	}
	if cwd, err := os.Getwd(); err == nil && strings.TrimSpace(cwd) != "" {
		return cwd
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return home
	}
	return ""
}

func (sh *Shell) postUI(fn func()) {
	if fn == nil || sh.closed.Load() {
		return
	}
	sh.uiCtx.Post(func() {
		if sh.closed.Load() {
			return
		}
		fn()
	})
}

func (sh *Shell) copyToClipboard(text string) {
	if text == "" {
		return
	}
	if sh.wb != nil && sh.wb.onCopyText != nil {
		_ = sh.wb.onCopyText(text)
		return
	}
	if ctx := sh.uiCtx.Live(); ctx != nil {
		ctx.Clipboard().SetText(text)
	}
}

func (sh *Shell) focusActiveTerminal() {
	if sh.workspace != nil {
		sh.workspace.FocusActivePane()
	}
}

func (sh *Shell) syncActiveTabMetadata() {
	sh.syncActiveTabMetadataMode(true)
}

func (sh *Shell) syncActiveTabMetadataMode(bumpTabList bool) {
	if sh.workspace == nil {
		return
	}
	tab, ok := sh.workspace.Manager().Tab(sh.workspace.ActiveTabID())
	if !ok {
		return
	}
	cwd := strings.TrimSpace(sh.workspace.ActivePaneCWD())
	if cwd == "" {
		cwd = strings.TrimSpace(tab.CWD)
	}
	cwdChanged := false
	if cwd != "" && cwd != sh.activeCWD.Peek() {
		cwdChanged = true
		sh.activeCWD.Set(cwd)
		if sh.wb != nil &&
			sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" && !sh.SettingsActive() {
			spec, _ := sh.workspace.ActivePaneLaunchSpec()
			if hostDir, ok := resolvePaneGitDir(spec, cwd); ok {
				if sh.usesLiveLocalWorkspace() {
					_ = sh.SetWorkspaceRoot(context.Background(), hostDir)
					sh.refreshGitAsync(hostDir, tab.ActivePaneID)
				}
			} else if distro, linuxDir, ok := resolvePaneWSLDir(spec, cwd, sh.workspace.PaneLiveEnv(tab.ActivePaneID)); ok {
				sh.syncWSLPaneWorkspace(distro, linuxDir, tab.ActivePaneID, false)
			} else {
				if b, _, bound := sh.activeTabWorkspaceBinding(); !bound {
					if spec.Host == termcontract.HostWSL && strings.TrimSpace(spec.WSLDistro) != "" {
						sh.resetEmptyWSLContext(spec.WSLDistro)
					} else if spec.SSH != nil {
						sh.resetEmptySSHContext(spec.SSH.Host)
					}
				} else if spec.SSH != nil {
					hostID := firstNonEmptyString(b.EnvID, "ssh:"+strings.TrimSpace(spec.SSH.Host))
					sh.clearReviewTarget(wscontract.Host{
						Kind: wscontract.HostRemote,
						ID:   wscontract.HostID(hostID),
					})
				}
				if tab.ActivePaneID != "" {
					sh.workspace.SetPaneGitInfo(tab.ActivePaneID, workspace.PaneGitInfo{})
				}
			}
		}
	} else if sh.wb != nil && tab.ActivePaneID != "" {
		spec, _ := sh.workspace.ActivePaneLaunchSpec()
		if _, ok := resolvePaneGitDir(spec, cwd); ok {
			sh.syncActivePaneGitInfo(tab.ActivePaneID)
		} else if _, _, ok := resolvePaneWSLDir(spec, cwd, sh.workspace.PaneLiveEnv(tab.ActivePaneID)); ok {
			sh.syncActivePaneGitInfo(tab.ActivePaneID)
		} else {
			sh.workspace.SetPaneGitInfo(tab.ActivePaneID, workspace.PaneGitInfo{})
		}
	}
	if bumpTabList || cwdChanged {
		sh.bumpTabs()
	} else {
		sh.bumpActiveTab()
	}
}

func resolvePaneGitDir(spec termcontract.SessionLaunchSpec, cwd string) (string, bool) {
	if spec.SSH != nil {
		return "", false
	}
	clean := strings.TrimSpace(cwd)
	if clean == "" {
		return "", false
	}
	if spec.Host != termcontract.HostWSL {
		if runtime.GOOS != "windows" || !strings.HasPrefix(clean, "/") {
			return clean, true
		}
		return "", false
	}
	if runtime.GOOS != "windows" {
		return "", false
	}
	if len(clean) >= 6 && strings.HasPrefix(clean, "/mnt/") &&
		((clean[5] >= 'a' && clean[5] <= 'z') || (clean[5] >= 'A' && clean[5] <= 'Z')) &&
		(len(clean) == 6 || clean[6] == '/') {
		drive := strings.ToUpper(clean[5:6])
		if len(clean) == 6 || len(clean) == 7 {
			return drive + `:\`, true
		}
		return drive + `:\` + strings.ReplaceAll(clean[7:], "/", `\`), true
	}
	return "", false
}

func expandLinuxTilde(rawPath string, liveEnv map[string]string) string {
	clean := strings.TrimSpace(rawPath)
	if clean != "~" && !strings.HasPrefix(clean, "~/") {
		return clean
	}
	home := strings.TrimRight(strings.TrimSpace(liveEnv["HOME"]), "/")
	if home == "" || !strings.HasPrefix(home, "/") {
		return clean
	}
	if clean == "~" {
		return home
	}
	return home + clean[1:]
}

func resolvePaneWSLDir(
	spec termcontract.SessionLaunchSpec,
	cwd string,
	liveEnv map[string]string,
) (distro, linuxDir string, ok bool) {
	if spec.Host != termcontract.HostWSL {
		return "", "", false
	}
	distro = strings.TrimSpace(spec.WSLDistro)
	if distro == "" {
		return "", "", false
	}
	clean := expandLinuxTilde(cwd, liveEnv)
	if wscontract.ClassifyPath(clean) != wscontract.PathLinux {
		return "", "", false
	}
	return distro, clean, true
}

func (sh *Shell) syncClickedPaneWorkspace(paneID, cwd string) {
	cleanCWD := strings.TrimSpace(cwd)
	if sh.wb == nil || cleanCWD == "" {
		return
	}
	var (
		spec    termcontract.SessionLaunchSpec
		liveEnv map[string]string
	)
	if sh.workspace != nil {
		var ok bool
		if paneID != "" {
			spec, ok = sh.workspace.PaneLaunchSpec(paneID)
			liveEnv = sh.workspace.PaneLiveEnv(paneID)
		}
		if !ok {
			spec, _ = sh.workspace.ActivePaneLaunchSpec()
			if liveEnv == nil {
				liveEnv = sh.workspace.ActivePaneLiveEnv()
			}
		}
	}
	if hostDir, ok := resolvePaneGitDir(spec, cleanCWD); ok {
		_ = sh.SetWorkspaceRoot(context.Background(), hostDir)
		return
	}
	if distro, linuxDir, ok := resolvePaneWSLDir(spec, cleanCWD, liveEnv); ok {
		sh.syncWSLPaneWorkspace(distro, linuxDir, paneID, false)
	}
}

func (sh *Shell) refreshPaneGitAfterCommand(paneID string) {
	if sh.wb == nil || sh.workspace == nil {
		return
	}
	sh.notifyGitPollActivity()
	activePaneID := sh.workspace.ActivePaneID()
	if paneID != "" && activePaneID != "" && paneID != activePaneID {
		return
	}
	cwd := strings.TrimSpace(sh.workspace.ActivePaneCWD())
	spec, _ := sh.workspace.ActivePaneLaunchSpec()
	if hostDir, ok := resolvePaneGitDir(spec, cwd); ok {
		if sh.usesLiveLocalWorkspace() {
			sh.refreshGitAsync(hostDir, paneID)
		}
		return
	}
	if distro, linuxDir, ok := resolvePaneWSLDir(spec, cwd, sh.workspace.ActivePaneLiveEnv()); ok {
		sh.syncWSLPaneWorkspace(distro, linuxDir, paneID, true)
	}
}

func (sh *Shell) prepareWorkspaceSpec(
	ctx context.Context,
	spec termcontract.SessionLaunchSpec,
) (termcontract.SessionLaunchSpec, error) {
	if spec.Host == "" {
		spec.Host = termcontract.HostLocal
	}
	if spec.CWD == "" {
		spec.CWD = resolveInitialDir(sh.cfg.TerminalDir)
	}
	if len(spec.Command) == 0 && len(sh.cfg.TerminalCommand) > 0 {
		spec.Command = append([]string(nil), sh.cfg.TerminalCommand...)
	}
	sh.applyLocalLaunchDefaults(&spec)
	sh.mu.RLock()
	inputMode := sh.settings.EffectiveInputMode()
	sh.mu.RUnlock()
	if spec.ShellIntegration {
		spec.Env = setEnvKey(spec.Env, "NEOWARP_INPUT_MODE", string(inputMode))
	}
	return sh.PrepareLaunchSpec(ctx, spec)
}

func (sh *Shell) applyLocalLaunchDefaults(spec *termcontract.SessionLaunchSpec) {
	sh.mu.RLock()
	shellIntEnabled := sh.settings.ShellIntegrationEnabled()
	scrollMiB := sh.settings.EffectiveScrollbackMiB()
	startupShell := strings.TrimSpace(sh.settings.StartupShell)
	customShell := strings.TrimSpace(sh.settings.CustomShellPath)
	sh.mu.RUnlock()

	if spec.Budget.PerTerminalScrollbackBytes <= 0 {
		spec.Budget = termcontract.DefaultBudgetConfig()
		spec.Budget.PerTerminalScrollbackBytes = scrollMiB << 20
	}
	if spec.Host == termcontract.HostLocal && len(spec.Command) == 0 {
		applyConfiguredStartupShell(spec, startupShell, customShell)
	}
	if sh.cfg.BootstrapDir != "" && shellIntEnabled {
		if spec.Host == termcontract.HostWSL && len(spec.Command) == 0 {
			spec.ShellIntegration = true
		} else if spec.Host == termcontract.HostLocal && canBootstrapLocalCommand(spec.Shell, spec.Command) {
			spec.ShellIntegration = true
			if spec.Shell == "" {
				spec.Shell = detectDefaultLocalShell()
			}
		}
	}
}

func canBootstrapLocalCommand(shellKind termcontract.ShellKind, cmd []string) bool {
	if len(cmd) == 0 {
		return true
	}
	switch shellKind {
	case termcontract.ShellPwsh, termcontract.ShellZsh, termcontract.ShellFish:
		return len(cmd) == 1
	case termcontract.ShellBash:
		return len(cmd) == 1 || (len(cmd) == 3 && cmd[1] == "--login" && cmd[2] == "-i")
	default:
		return false
	}
}

func setEnvKey(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if len(entry) >= len(prefix) && strings.EqualFold(entry[:len(prefix)], prefix) {
			out = append(out, prefix+value)
			replaced = true
		} else {
			out = append(out, entry)
		}
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

func (sh *Shell) PrepareLaunchSpec(
	ctx context.Context,
	spec termcontract.SessionLaunchSpec,
) (termcontract.SessionLaunchSpec, error) {
	if spec.Budget.PerTerminalScrollbackBytes <= 0 {
		spec.Budget = termcontract.DefaultBudgetConfig()
	}
	if spec.SSH != nil {
		argv, err := termssh.BuildCommand(*spec.SSH)
		if err != nil {
			return termcontract.SessionLaunchSpec{}, err
		}
		spec.Command = argv
		return spec, nil
	}
	if sh.bootstrapper == nil {
		return spec, nil
	}
	return sh.bootstrapper.PrepareLaunch(ctx, spec)
}

func (sh *Shell) defaultLaunchSpec() termcontract.SessionLaunchSpec {
	sh.mu.RLock()
	cwdMode := sh.settings.EffectiveWorkingDirMode()
	customCWD := strings.TrimSpace(sh.settings.CustomWorkingDir)
	sh.mu.RUnlock()

	cwd := strings.TrimSpace(sh.cfg.TerminalDir)
	if cwd == "" {
		switch cwdMode {
		case config.WorkingDirHome:
			if h, err := os.UserHomeDir(); err == nil {
				cwd = h
			}
		case config.WorkingDirCustom:
			if customCWD != "" {
				cwd = customCWD
			}
		default:
			if sh.activeCWD != nil {
				cwd = strings.TrimSpace(sh.activeCWD.Peek())
			}
		}
	}

	spec := termcontract.SessionLaunchSpec{
		Host:    termcontract.HostLocal,
		Command: append([]string(nil), sh.cfg.TerminalCommand...),
		CWD:     cwd,
	}
	sh.applyLocalLaunchDefaults(&spec)
	return spec
}

type startupShellTarget struct {
	kind termcontract.ShellKind
	bin  string
}

var startupShellTargets = map[string]startupShellTarget{
	"pwsh":       {kind: termcontract.ShellPwsh, bin: "pwsh"},
	"powershell": {kind: termcontract.ShellPwsh, bin: "powershell"},
	"bash":       {kind: termcontract.ShellBash, bin: "bash"},
	"zsh":        {kind: termcontract.ShellZsh, bin: "zsh"},
	"fish":       {kind: termcontract.ShellFish, bin: "fish"},
}

func applyConfiguredStartupShell(spec *termcontract.SessionLaunchSpec, shellName, customPath string) {
	name := strings.ToLower(strings.TrimSpace(shellName))
	if target, ok := startupShellTargets[name]; ok {
		spec.Shell = target.kind
		if p, err := exec.LookPath(target.bin); err == nil {
			spec.Command = []string{p}
		}
		return
	}
	switch name {
	case "cmd":
		spec.Command = []string{"cmd.exe"}
	case "custom":
		if customPath != "" {
			spec.Command = []string{customPath}
		}
	}
}

func detectDefaultLocalShell() termcontract.ShellKind {
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("pwsh"); err == nil {
			return termcontract.ShellPwsh
		}
		if _, err := exec.LookPath("powershell"); err == nil {
			return termcontract.ShellPwsh
		}
		return ""
	}
	base := strings.ToLower(filepath.Base(strings.TrimSpace(os.Getenv("SHELL"))))
	switch base {
	case "zsh":
		return termcontract.ShellZsh
	case "bash":
		return termcontract.ShellBash
	case "fish":
		return termcontract.ShellFish
	case "pwsh":
		return termcontract.ShellPwsh
	default:
		return ""
	}
}

// IsClosingForHotSwap reports whether this Shell is exiting as v1 during an overlap hot swap.
func (sh *Shell) IsClosingForHotSwap() bool {
	return sh != nil && sh.closingForHotSwap.Load()
}

// HotUpdate returns the Shell's HotUpdateController.
func (sh *Shell) HotUpdate() *HotUpdateController {
	if sh == nil {
		return nil
	}
	return sh.hotUpdate
}

// BoardDockState returns the hoisted Board dock state shared across remounts and hot swaps.
func (sh *Shell) BoardDockState() *boards.DockState {
	if sh == nil {
		return nil
	}
	return sh.boardDockState
}

// CloseForHotSwap exits v1 cleanly after v2 is shown without shutting down neowarpd, suspending bots, or overwriting layout.
func (sh *Shell) CloseForHotSwap() error {
	if sh == nil {
		return nil
	}
	sh.closingForHotSwap.Store(true)
	sh.forceClose.Store(true)
	if sh.wb != nil && sh.wb.ade != nil {
		sh.wb.ade.PrepareForHotSwap()
	}
	if sh.bridge != nil {
		sh.bridge.CloseForHotSwap()
	}
	sh.mu.RLock()
	win := sh.win
	sh.mu.RUnlock()
	if win != nil && !win.IsDestroyed() {
		win.Destroy()
	}
	return sh.Close()
}

func (sh *Shell) keepSharedHostsOnClose() bool {
	return sh.closingForHotSwap.Load() || (sh.winMgr != nil && sh.winMgr.HasOtherWindows(sh))
}

// Close persists workspace layout and releases tabs, FFI handles, Job Objects, and budgets.
func (sh *Shell) Close() error {
	if sh == nil {
		return nil
	}
	sh.closed.Store(true)
	sh.closeOnce.Do(func() {
		keepShared := sh.keepSharedHostsOnClose()
		if keepShared && sh.wb != nil && sh.wb.ade != nil {
			sh.wb.ade.PrepareForHotSwap()
		}
		if sh.hotUpdate != nil {
			sh.hotUpdate.Stop()
		}
		if sh.incomingSwap != nil {
			_ = sh.incomingSwap.Close()
		}
		sh.stopMemoryReclaim()
		sh.closeLivestreamRegistry()
		sh.clearPendingSurfaceUI()
		if sh.toasts != nil {
			sh.toasts.Close()
		}
		if sh.bridge != nil {
			if keepShared {
				sh.bridge.CloseForHotSwap()
			} else {
				sh.bridge.Close()
			}
		}
		if sh.lifeCancel != nil {
			sh.lifeCancel()
		}
		sh.waitUIWakeListener()
		sh.waitConfigWatcher()
		sh.mu.Lock()
		unsub := sh.unsubOSTheme
		sh.unsubOSTheme = nil
		unsubLife := sh.unsubWinLife
		sh.unsubWinLife = nil
		sh.mu.Unlock()
		if unsub != nil {
			unsub()
		}
		for _, off := range unsubLife {
			if off != nil {
				off()
			}
		}
		if sh.store != nil && sh.workspace != nil && !keepShared {
			sh.saveLayoutSnapshot(context.Background())
		}
		sh.closeAllPaneSwarms()
		sh.swarmMu.Lock()
		clear(sh.swarmStates)
		clear(sh.swarmWatched)
		clear(sh.swarmWorkerGen)
		clear(sh.swarmAutoOpened)
		sh.swarmMu.Unlock()
		sh.sessionCanvasMu.Lock()
		clear(sh.sessionCanvas)
		sh.sessionCanvasMu.Unlock()
		sh.fileIndex.mu.Lock()
		sh.fileIndex.entries = nil
		sh.fileIndex.mu.Unlock()
		sh.slashIndex.mu.Lock()
		sh.slashIndex.entries = nil
		sh.slashIndex.localSkills = nil
		sh.slashIndex.mu.Unlock()
		sh.botMetaMu.Lock()
		sh.botMeta = nil
		sh.botMetaMu.Unlock()
		sh.clearFeedLeaseEntries()
		sh.clearFeedStatesCache()
		sh.mu.Lock()
		sh.tabWorkspace = nil
		sh.chatBindings = nil
		sh.tabOrder = nil
		sh.mu.Unlock()
		sh.closeWorkbench()
		if sh.workspace != nil {
			if sh.closingForHotSwap.Load() {
				sh.closeErr = sh.workspace.DetachForHotSwap()
			} else {
				sh.closeErr = sh.workspace.Close()
			}
		}
		if sh.ownsPTYHost && sh.ptyHost != nil && !keepShared {
			sh.ptyHost.Close()
		}
	})
	return sh.closeErr
}

func (sh *Shell) ToastHost() *kit.ToastHost { return sh.toasts }

func (sh *Shell) StatusPills() *kit.StatusPillStore { return sh.statusPills }

func (sh *Shell) DesktopBridge() *DesktopBridge { return sh.bridge }

func (sh *Shell) startUIWakeListener() {
	sh.startUIWakeListenerMode(false)
}

func (sh *Shell) startUIWakeListenerWithRetry() {
	sh.startUIWakeListenerMode(true)
}

func (sh *Shell) startUIWakeListenerMode(retryBusy bool) {
	dataDir := strings.TrimSpace(sh.cfg.DataDir)
	if dataDir == "" || sh.closed.Load() {
		return
	}
	sh.wakeMu.Lock()
	if sh.wakeDone != nil || sh.closed.Load() {
		sh.wakeMu.Unlock()
		return
	}
	parent := sh.lifeCtx
	if parent == nil {
		parent = context.Background()
	}
	wakeCtx, wakeCancel := context.WithCancel(parent)
	done := make(chan struct{})
	sh.wakeCancel = wakeCancel
	sh.wakeDone = done
	sh.wakeMu.Unlock()

	go func() {
		defer close(done)
		defer wakeCancel()
		if !retryBusy {
			_ = ipc.WaitUIWake(wakeCtx, dataDir, sh.handleUIWakeSignal)
			return
		}
		for attempt := range 25 {
			err := ipc.WaitUIWake(wakeCtx, dataDir, sh.handleUIWakeSignal)
			if err == nil || wakeCtx.Err() != nil || !errors.Is(err, ipc.ErrInstanceAlreadyRunning) {
				break
			}
			t := time.NewTimer(time.Duration(40+attempt*10) * time.Millisecond)
			select {
			case <-wakeCtx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
		if wakeCtx.Err() == nil {
			sh.handleUIWakeSignal()
		}
	}()
}

func (sh *Shell) stopUIWakeListener() {
	sh.wakeMu.Lock()
	cancel := sh.wakeCancel
	done := sh.wakeDone
	sh.wakeCancel = nil
	sh.wakeDone = nil
	sh.wakeMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (sh *Shell) waitUIWakeListener() {
	sh.stopUIWakeListener()
}

func (sh *Shell) handleUIWakeSignal() {
	if sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	if sh.wb.ade.IsDrainingForSwap() {
		return
	}
	st := sh.Settings()
	hasDemand := sh.wb.ade.HasDaemonDemand() || st.BotsEnabled ||
		st.AgentSelfControlPluginEnabled || st.FactoryPlugin.Enabled
	if !hasDemand {
		return
	}
	if sh.wb.ade.DaemonConnected() {
		return
	}
	sh.wb.ade.TriggerReconnectWake()
	if !sh.wakeConnect.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer sh.wakeConnect.Store(false)
		ctx, cancel := context.WithTimeout(sh.lifeCtx, 3*time.Second)
		defer cancel()
		_, _ = sh.wb.ade.ConnectDaemon(ctx, nil)
	}()
}

func (sh *Shell) saveLayoutSnapshot(ctx context.Context) {
	if sh.store == nil || sh.workspace == nil {
		return
	}
	sh.mu.RLock()
	layout := sh.settings.Layout
	win := sh.win
	sh.mu.RUnlock()

	if win != nil && !win.IsDestroyed() {
		layout.Maximized = win.IsMaximized()
		if !layout.Maximized && !win.IsMinimized() {
			b := win.Bounds()
			if b.Width >= 640 && b.Height >= 420 {
				layout.X = b.X
				layout.Y = b.Y
				layout.Width = b.Width
				layout.Height = b.Height
			}
		}
	}

	tabs := sh.workspace.ExportLayout()
	activeID := sh.workspace.ActiveTabID()
	activeIdx := 0
	for i, tab := range sh.workspace.Tabs() {
		if tab.ID == activeID {
			activeIdx = i
			break
		}
	}
	layout.Tabs = tabs
	layout.ActiveTab = activeIdx
	sh.applySidebarLayoutFields(&layout)
	if sh.rightBoardOpen != nil {
		layout.RightBoardOpen = sh.rightBoardOpen.Peek()
	}
	if sh.rightBoardWidth != nil {
		layout.RightBoardWidth = int(clampRightSidebarWidth(sh.rightBoardWidth.Peek(), 0))
	}
	sh.mu.Lock()
	sh.settings.Layout = layout
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if ls, ok := sh.store.(interface {
		SaveLayout(context.Context, config.WindowLayout) error
	}); ok {
		_ = ls.SaveLayout(ctx, layout)
		return
	}
	_ = sh.saveSettings(ctx, settingsCopy)
}

func (sh *Shell) Workspace() *workspace.Workspace { return sh.workspace }

func (sh *Shell) Terminal() *terminal.Terminal {
	if sh.workspace != nil {
		return sh.workspace.ActiveTerminal()
	}
	return nil
}

func (sh *Shell) EditorState() *editor.State {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.editorState == nil {
		editorText := sh.cfg.EditorText
		if editorText == "" {
			editorText = defaultEditorSample
		}
		sh.editorState = &editor.State{
			Buffer: editor.NewBuffer(editorText),
			Theme:  sh.editorTheme,
		}
	}
	return sh.editorState
}

func (sh *Shell) DiffState() *editor.DiffState {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.diffState == nil {
		diffOld, diffNew := sh.cfg.DiffOld, sh.cfg.DiffNew
		if diffOld == "" && diffNew == "" {
			diffOld = defaultDiffOldSample
			diffNew = defaultDiffNewSample
		}
		sh.diffState = &editor.DiffState{
			Old:        editor.NewBuffer(diffOld),
			New:        editor.NewBuffer(diffNew),
			Layout:     editor.DiffSplit,
			Editable:   false,
			Indicators: editor.DiffSolidBars,
			Theme:      sh.editorTheme,
		}
	}
	return sh.diffState
}

func (sh *Shell) Settings() config.Settings {
	sh.mu.RLock()
	defer sh.mu.RUnlock()
	return sh.settings
}

func (sh *Shell) Translator() *i18n.Translator { return sh.tr }

func (sh *Shell) T(key i18n.Key) string {
	if sh.tr != nil {
		return sh.tr.T(key)
	}
	return i18n.T(i18n.LocaleEN, key)
}

func (sh *Shell) Tf(key i18n.Key, args ...any) string {
	if sh.tr != nil {
		return sh.tr.Tf(key, args...)
	}
	return i18n.Tf(i18n.LocaleEN, key, args...)
}

func (sh *Shell) Tokens() kit.Tokens {
	sh.mu.RLock()
	defer sh.mu.RUnlock()
	return sh.tokens
}

func (sh *Shell) CrashReporter() diag.Reporter { return sh.crashReporter }

func (sh *Shell) Mode() ViewMode { return sh.mode.Peek() }

// SetMode switches top-level view mode and immediately detaches hidden terminal views.
func (sh *Shell) SetMode(mode ViewMode) {
	wasSplitPreview := sh.mode.Peek() == ModeSplit && sh.inspector.Peek() == PanePreview
	if mode == ModeSplit && sh.inspector.Peek() == PaneChat {
		sh.ensureSplitChatSession("")
	}
	sh.mode.Set(mode)
	if mode != ModeSplit {
		sh.releaseSplitChatSession()
		if wasSplitPreview {
			if sh.wb != nil && sh.wb.previewState != nil {
				sh.wb.previewState.ClearPreview()
			}
			sh.scheduleMemoryReclaim()
		}
	}
	if sh.workspace != nil {
		if mode != ModeSplit && mode != ModeTerminal {
			sh.workspace.DetachActiveTab()
		} else if mode != ModeSplit && (sh.ActiveChatTabID() != "" || sh.ActiveBlankTabID() != "") {
			sh.workspace.DetachActiveTab()
		}
	}
	sh.syncFindActivePane()
	sh.syncGitReviewAutoRefresh()
	sh.syncBotHomeOpenIndicators()
}

func (sh *Shell) Inspector() InspectorPane { return sh.inspector.Peek() }

func (sh *Shell) SetInspector(pane InspectorPane) {
	prev := sh.inspector.Peek()
	if pane == PaneChat {
		if sh.mode.Peek() == ModeSplit {
			sh.ensureSplitChatSession("")
		}
	} else {
		sh.releaseSplitChatSession()
	}
	if prev == PanePreview && pane != PanePreview {
		if sh.wb != nil && sh.wb.previewState != nil {
			sh.wb.previewState.ClearPreview()
		}
		sh.scheduleMemoryReclaim()
	}
	sh.inspector.Set(pane)
	if pane == PaneReview && sh.wb != nil && sh.wb.reviewState != nil && sh.isGitReviewVisible() {
		if root := sh.wb.reviewState.RepoRoot(); root != "" {
			sh.runGitRefresh(root, "", true)
		}
		sh.syncReviewToolChanges(false)
	}
	sh.syncGitReviewAutoRefresh()
}

func (sh *Shell) OpenCommandPalette() {
	if sh.newMenuOpen != nil {
		sh.newMenuOpen.Set(false)
	}
	sh.paletteState.OpenPalette()
}

func (sh *Shell) CloseCommandPalette() { sh.paletteState.ClosePalette() }

func (sh *Shell) CommandPaletteOpen() bool { return sh.paletteState.IsOpen() }

func (sh *Shell) SetTheme(ref config.ThemeRef) error {
	resolved, _, importErr := ResolveThemeWithDataDir(ref, sh.cfg.DataDir)
	sh.mu.Lock()
	sh.settings.Theme = ref
	sh.resolvedTheme = resolved
	tb := buildThemeBundle(resolved, sh.settings)
	sh.tokens = tb.tokens
	sh.uiTheme = tb.uiTheme
	sh.editorTheme = tb.editorTheme
	if sh.editorState != nil {
		sh.editorState.Theme = tb.editorTheme
	}
	if sh.diffState != nil {
		sh.diffState.Theme = tb.editorTheme
	}
	tokensCopy := tb.tokens
	settingsCopy := sh.settings
	sh.mu.Unlock()

	sh.applyWorkbenchTokensAndPersist(tokensCopy, settingsCopy)

	if sh.workspace != nil {
		sh.workspace.SetTheme(resolved)
	}
	sh.syncWindowAppearance()
	sh.bumpChrome()
	return importErr
}

// CustomThemes returns a snapshot of discovered custom themes from <dataDir>/themes/*.json.
func (sh *Shell) CustomThemes() []theme.CustomThemeEntry {
	if sh == nil {
		return nil
	}
	sh.mu.RLock()
	out := slices.Clone(sh.customThemes)
	sh.mu.RUnlock()
	return out
}

func (sh *Shell) SetLocale(loc config.Locale) {
	norm := i18n.NormalizeLocale(string(loc))
	sh.tr.SetLocale(norm)
	sh.mu.Lock()
	sh.settings.Locale = norm
	sh.tokens.Locale = norm
	tokensCopy := sh.tokens
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if sh.workspace != nil {
		sh.workspace.SetLocale(norm)
	}
	sh.applyWorkbenchTokensAndPersist(tokensCopy, settingsCopy)
	sh.bumpChrome()
}

func (sh *Shell) InputMode() config.InputMode {
	sh.mu.RLock()
	defer sh.mu.RUnlock()
	return sh.settings.EffectiveInputMode()
}

func (sh *Shell) SetInputMode(mode config.InputMode) {
	if !mode.Valid() {
		mode = config.InputModeWarp
	}
	sh.mu.Lock()
	sh.settings.InputMode = mode
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if sh.workspace != nil {
		sh.workspace.SetInputMode(mode)
	}
	if sh.store != nil {
		_ = sh.saveSettings(context.Background(), settingsCopy)
	}
	sh.bumpChrome()
}

func (sh *Shell) RunCommandInActivePane(cmd string) bool {
	if strings.TrimSpace(cmd) == "" || sh.workspace == nil {
		return false
	}
	if paneID := sh.workspace.ActivePaneID(); paneID != "" {
		return sh.workspace.SubmitCommand(paneID, cmd)
	}
	return false
}

func (sh *Shell) NewTab(ctx context.Context) (termcontract.TabState, error) {
	if sh.workspace == nil {
		return termcontract.TabState{}, fmt.Errorf("desktop: workspace unavailable")
	}
	tab, err := sh.workspace.OpenTab(ctx, sh.defaultLaunchSpec())
	if err != nil {
		return termcontract.TabState{}, err
	}
	sh.settingsState.Active.Set(false)
	sh.clearFactoryTabActive()
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	sh.insertTabInOrder(tab.ID, "")
	sh.syncActiveContextFromCurrentTab(false)
	sh.syncActiveTabMetadata()
	sh.syncFindActivePane()
	sh.postUI(sh.focusActiveTerminal)
	return tab, nil
}

func (sh *Shell) SelectTab(tabID string) error {
	if sh.workspace == nil {
		return fmt.Errorf("desktop: workspace unavailable")
	}
	sh.dismissSplitTerminal()
	if err := sh.workspace.SelectTab(tabID); err != nil {
		return err
	}
	sh.settingsState.Active.Set(false)
	sh.clearFactoryTabActive()
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	sh.syncActiveContextFromCurrentTab(false)
	sh.syncActiveTabMetadataMode(false)
	sh.syncFindActivePane()
	if paneID := sh.workspace.ActivePaneID(); paneID != "" {
		sh.nudgePaneSwarmDiscovery(paneID)
	}
	sh.nudgeFilesPoller()
	sh.postUI(sh.focusActiveTerminal)
	return nil
}

func (sh *Shell) syncFindActivePane() {
	if sh == nil || sh.mode == nil || sh.findState == nil {
		return
	}
	sh.SyncFindActivePane()
}

func (sh *Shell) finishRemovedTerminalTab(tabID string, focusTerminal bool) {
	sh.deleteTerminalTabBinding(tabID)
	sh.removeTabFromOrder(tabID)
	sh.scheduleMemoryReclaim()
	sh.syncActiveTabMetadataMode(false)
	sh.syncFindActivePane()
	if len(sh.workspace.Tabs()) == 0 {
		if sh.isSplitTerminalVisible() {
			if sh.ActiveChatTabID() != "" || sh.ActiveBlankTabID() != "" || sh.FactoryTabActive() {
				sh.inspector.Set(PaneBlank)
			} else {
				sh.dismissSplitTerminal()
			}
		}
		if !sh.SettingsActive() && !sh.FactoryTabActive() && sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" {
			if sh.chatTabs != nil && len(sh.chatTabs.Peek()) > 0 {
				sh.ActivateChatTab(sh.chatTabs.Peek()[0].ID)
			} else if sh.blankTabs != nil && len(sh.blankTabs.Peek()) > 0 {
				sh.ActivateBlankTab(sh.blankTabs.Peek()[0].ID)
			} else if sh.FactoryTabOpen() {
				sh.ActivateFactoryTab()
			} else if sh.SettingsOpen() {
				sh.settingsState.Active.Set(true)
			} else if sh.ensureBlankTabIfEmpty() {
				return
			}
		}
		sh.syncActiveContextFromCurrentTab(false)
		sh.bumpTabs()
		return
	}
	sh.syncActiveContextFromCurrentTab(false)
	sh.bumpTabs()
	if focusTerminal && !sh.SettingsActive() && !sh.FactoryTabActive() && sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" {
		sh.postUI(sh.focusActiveTerminal)
	}
}

func (sh *Shell) CloseTab(tabID string) error {
	if sh.workspace == nil {
		return fmt.Errorf("desktop: workspace unavailable")
	}
	var closedPaneIDs []string
	tab, existedBefore := sh.workspace.Manager().Tab(tabID)
	if existedBefore {
		closedPaneIDs = collectPaneIDs(tab.Root)
	}
	closeErr := sh.workspace.CloseTab(tabID)
	if closeErr != nil {
		if !existedBefore {
			return closeErr
		}
		if _, stillExists := sh.workspace.Manager().Tab(tabID); stillExists {
			return closeErr
		}
	}
	for _, pid := range closedPaneIDs {
		sh.stopPaneSwarm(pid)
	}
	sh.finishRemovedTerminalTab(tabID, true)
	return closeErr
}

func (sh *Shell) UndoCloseTab(ctx context.Context) (termcontract.TabState, error) {
	if sh.workspace == nil {
		return termcontract.TabState{}, fmt.Errorf("desktop: workspace unavailable")
	}
	tab, err := sh.workspace.UndoCloseTab(ctx)
	if err != nil {
		return termcontract.TabState{}, err
	}
	sh.settingsState.Active.Set(false)
	sh.clearFactoryTabActive()
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	sh.insertTabInOrder(tab.ID, "")
	sh.syncActiveContextFromCurrentTab(false)
	sh.syncActiveTabMetadata()
	sh.syncFindActivePane()
	sh.postUI(sh.focusActiveTerminal)
	return tab, nil
}

func isValidSplitDir(dir termcontract.SplitDirection) bool {
	return dir == termcontract.SplitHorizontal || dir == termcontract.SplitVertical
}

func normalizeSplitDir(dir termcontract.SplitDirection) termcontract.SplitDirection {
	if dir == termcontract.SplitVertical {
		return termcontract.SplitVertical
	}
	return termcontract.SplitHorizontal
}

func (sh *Shell) SplitDirection() termcontract.SplitDirection {
	if sh == nil || sh.splitDir == nil {
		return termcontract.SplitHorizontal
	}
	return normalizeSplitDir(sh.splitDir.Peek())
}

func (sh *Shell) SplitSwapped() bool {
	return sh != nil && sh.splitSwapped != nil && sh.splitSwapped.Peek()
}

func (sh *Shell) isSplitTerminalVisible() bool {
	return sh != nil &&
		sh.mode != nil && sh.mode.Peek() == ModeSplit &&
		sh.inspector != nil && sh.inspector.Peek() == PaneTerminal
}

func (sh *Shell) dismissSplitTerminal() {
	if sh.isSplitTerminalVisible() {
		sh.inspector.Set(PaneEditor)
		sh.mode.Set(ModeTerminal)
	}
}

func (sh *Shell) openBlankSplitPane(dir termcontract.SplitDirection) {
	dir = normalizeSplitDir(dir)
	alreadyBlank := sh.mode != nil && sh.mode.Peek() == ModeSplit &&
		sh.inspector != nil && sh.inspector.Peek() == PaneBlank
	if sh.splitDir != nil {
		sh.splitDir.Set(dir)
	}
	if !alreadyBlank && sh.splitSwapped != nil {
		sh.splitSwapped.Set(false)
	}
	sh.openInspectorPane(PaneBlank)
	sh.refreshNewTabEnvironmentsAsync()
	sh.bumpTabs()
}

func (sh *Shell) CanSwapSplitPanes() bool {
	if sh == nil || sh.SettingsActive() {
		return false
	}
	if sh.mode != nil && sh.mode.Peek() == ModeSplit {
		return true
	}
	if sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" && sh.workspace != nil {
		if tab, ok := sh.workspace.Manager().Tab(sh.workspace.ActiveTabID()); ok && tab.Root != nil {
			return !tab.Root.IsLeaf()
		}
	}
	return false
}

func (sh *Shell) SwapSplitPanes() bool {
	if sh == nil || sh.SettingsActive() {
		return false
	}
	if sh.mode != nil && sh.mode.Peek() == ModeSplit {
		if sh.splitSwapped != nil {
			sh.splitSwapped.Set(!sh.splitSwapped.Peek())
		}
		if sh.splitPercent != nil {
			pct := sh.splitPercent.Peek()
			if pct > 10 && pct < 90 {
				sh.splitPercent.Set(100 - pct)
			}
		}
		return true
	}
	if sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" && sh.workspace != nil {
		if paneID := sh.workspace.ActivePaneID(); paneID != "" {
			if err := sh.workspace.SwapPaneSibling(paneID); err == nil {
				return true
			}
		}
	}
	return false
}

func (sh *Shell) SplitActivePane(
	ctx context.Context,
	dir termcontract.SplitDirection,
) (termcontract.TabState, error) {
	if sh.workspace == nil {
		return termcontract.TabState{}, fmt.Errorf("desktop: workspace unavailable")
	}
	dir = normalizeSplitDir(dir)
	if sh.SettingsActive() {
		sh.settingsState.Active.Set(false)
	}
	if sh.ActiveChatTabID() != "" || sh.ActiveBlankTabID() != "" {
		sh.openBlankSplitPane(dir)
		return termcontract.TabState{}, nil
	}
	tab, ok := sh.workspace.Manager().Tab(sh.workspace.ActiveTabID())
	if !ok {
		sh.OpenBlankTab()
		sh.openBlankSplitPane(dir)
		return termcontract.TabState{}, nil
	}
	if sh.mode != nil && sh.mode.Peek() != ModeTerminal && sh.mode.Peek() != ModeSplit {
		sh.SetMode(ModeTerminal)
	}
	return sh.splitPaneByID(ctx, tab.ActivePaneID, dir)
}

func (sh *Shell) splitPaneByID(
	ctx context.Context,
	paneID string,
	dir termcontract.SplitDirection,
) (termcontract.TabState, error) {
	if sh.workspace == nil {
		return termcontract.TabState{}, fmt.Errorf("desktop: workspace unavailable")
	}
	updated, err := sh.workspace.SplitPane(ctx, paneID, dir, termcontract.SessionLaunchSpec{})
	if err != nil {
		return termcontract.TabState{}, err
	}
	sh.syncActiveTabMetadataMode(false)
	sh.syncFindActivePane()
	sh.bumpTabs()
	return updated, nil
}

func paneNodeContainsAndCount(n *termcontract.PaneNode, paneID string) (bool, int) {
	if n == nil {
		return false, 0
	}
	if n.IsLeaf() {
		return n.ID == paneID, 1
	}
	f1, c1 := paneNodeContainsAndCount(n.First, paneID)
	f2, c2 := paneNodeContainsAndCount(n.Second, paneID)
	return f1 || f2, c1 + c2
}

func (sh *Shell) closeTerminalPane(paneID string, focusTerminal bool) error {
	if sh.workspace == nil {
		return fmt.Errorf("desktop: workspace unavailable")
	}
	var ownerTabID string
	for _, tab := range sh.workspace.Tabs() {
		if found, leaves := paneNodeContainsAndCount(tab.Root, paneID); found {
			if leaves <= 1 {
				return sh.CloseTab(tab.ID)
			}
			ownerTabID = tab.ID
			break
		}
	}
	closeErr := sh.workspace.ClosePane(paneID)
	if closeErr != nil {
		if ownerTabID == "" || sh.workspace.HasLivePane(paneID) {
			return closeErr
		}
	}
	sh.stopPaneSwarm(paneID)
	if ownerTabID != "" {
		if _, stillExists := sh.workspace.Manager().Tab(ownerTabID); !stillExists {
			sh.finishRemovedTerminalTab(ownerTabID, focusTerminal)
			return closeErr
		}
	}
	sh.syncActiveTabMetadataMode(false)
	sh.syncFindActivePane()
	sh.bumpTabs()
	if focusTerminal {
		sh.postUI(sh.focusActiveTerminal)
	}
	return closeErr
}

func (sh *Shell) CloseActivePane() error {
	if sh.mode != nil && sh.mode.Peek() == ModeSplit &&
		(sh.ActiveChatTabID() != "" || sh.ActiveBlankTabID() != "") {
		if sh.inspector != nil && sh.inspector.Peek() == PaneChat {
			sh.CloseSplitChat()
		} else {
			sh.SetMode(ModeTerminal)
		}
		return nil
	}
	if sh.workspace == nil {
		return fmt.Errorf("desktop: workspace unavailable")
	}
	tab, ok := sh.workspace.Manager().Tab(sh.workspace.ActiveTabID())
	if !ok {
		return session.ErrTabNotFound
	}
	return sh.closeTerminalPane(tab.ActivePaneID, true)
}

func (sh *Shell) CycleTab(delta int) {
	sh.mu.RLock()
	order := append([]string(nil), sh.tabOrder...)
	sh.mu.RUnlock()
	if sh.workspace != nil {
		present := make(map[string]bool, len(order))
		for _, id := range order {
			present[id] = true
		}
		for _, tab := range sh.workspace.Tabs() {
			if !present[tab.ID] {
				order = append(order, tab.ID)
				present[tab.ID] = true
			}
		}
	}
	if sh.settingsState.Open.Peek() {
		order = append(order, settingsui.TabID)
	}
	if len(order) <= 1 {
		return
	}
	cur := sh.activeTabIDPeek()
	idx := 0
	for i, id := range order {
		if id == cur {
			idx = i
			break
		}
	}
	next := (idx + delta) % len(order)
	if next < 0 {
		next += len(order)
	}
	target := order[next]
	switch {
	case target == settingsui.TabID:
		sh.OpenSettings()
	case target == factoryTabID:
		sh.ActivateFactoryTab()
	case strings.HasPrefix(target, chatTabPrefix):
		sh.ActivateChatTab(target)
	case strings.HasPrefix(target, blankTabPrefix):
		sh.ActivateBlankTab(target)
	default:
		sh.settingsState.Active.Set(false)
		_ = sh.SelectTab(target)
	}
}

func (sh *Shell) activeTabIDPeek() string {
	if sh.SettingsActive() {
		return settingsui.TabID
	}
	if sh.FactoryTabActive() {
		return factoryTabID
	}
	if chatID := sh.ActiveChatTabID(); chatID != "" {
		return chatID
	}
	if blankID := sh.ActiveBlankTabID(); blankID != "" {
		return blankID
	}
	if sh.workspace != nil {
		return sh.workspace.ActiveTabID()
	}
	return ""
}

func (sh *Shell) bumpTabs() {
	sh.tabsRev.Set(sh.tabsRev.Peek() + 1)
	sh.bumpActiveTab()
}

func (sh *Shell) bumpActiveTab() {
	if sh.activeTabRev != nil {
		sh.activeTabRev.Set(sh.activeTabRev.Peek() + 1)
	}
	sh.syncReviewToolChanges(false)
}

func (sh *Shell) bumpChrome() {
	sh.chromeRev.Set(sh.chromeRev.Peek() + 1)
}

func (sh *Shell) activeChatSessionForShortcuts() *chatui.SessionState {
	if sh.SettingsActive() {
		return nil
	}
	if chatTabID := sh.ActiveChatTabID(); chatTabID != "" {
		return sh.ChatSessionForTab(chatTabID)
	}
	if !sh.hasTerminalVisible() && sh.mode != nil && sh.mode.Peek() == ModeSplit &&
		sh.inspector != nil && sh.inspector.Peek() == PaneChat {
		return sh.SplitChatSession()
	}
	return nil
}

func (sh *Shell) stepActiveChatEffort(delta int) bool {
	sess := sh.activeChatSessionForShortcuts()
	if sess == nil {
		return false
	}
	if sess.Lightbox != nil && sess.Lightbox.Peek() != nil {
		return false
	}
	if sess.ActiveSubagentID != nil && strings.TrimSpace(sess.ActiveSubagentID.Peek()) != "" {
		return false
	}
	chatui.StepReasoningEffort(sess, sh.chatActionsFor(sess, ""), delta)
	return true
}

func (sh *Shell) stepActiveFontSize(termDelta float32, chatDelta int, reset bool) {
	if sess := sh.activeChatSessionForShortcuts(); sess != nil {
		var next int
		if reset {
			next = sess.ResetFontScale()
		} else {
			next = sess.StepFontScale(chatDelta)
		}
		sh.mutateChatSettings(func(st *config.Settings) {
			st.ChatFontScale = next
		})
		return
	}
	if reset {
		sh.resetTerminalFontSize()
		return
	}
	sh.adjustTerminalFontSize(termDelta)
}

func (sh *Shell) hasTerminalVisible() bool {
	if sh.isSplitTerminalVisible() {
		return sh.workspace != nil && len(sh.workspace.Tabs()) > 0
	}
	if sh.FactoryTabActive() || sh.ActiveChatTabID() != "" || sh.ActiveBlankTabID() != "" {
		return false
	}
	m := sh.mode.Peek()
	return m == ModeSplit || m == ModeTerminal
}

type shellShortcut struct {
	mods ui.Modifiers
	key  ui.Key
	run  func(*Shell)
}

func (sh *Shell) handleTerminalKey(mods ui.Modifiers, key ui.Key) bool {
	for _, sc := range sh.resolvedShortcuts(true) {
		if sc.mods == mods && sc.key == key {
			if sh.newMenuOpen != nil {
				sh.newMenuOpen.Set(false)
			}
			sc.run(sh)
			return true
		}
	}
	return false
}

func (sh *Shell) totalOpenTabs() int {
	total := 0
	if sh.workspace != nil {
		total += len(sh.workspace.Tabs())
	} else {
		total++
	}
	if sh.chatTabs != nil {
		total += len(sh.chatTabs.Peek())
	}
	if sh.blankTabs != nil {
		total += len(sh.blankTabs.Peek())
	}
	if sh.FactoryTabOpen() {
		total++
	}
	if sh.settingsState != nil && sh.settingsState.IsOpen() {
		total++
	}
	return total
}

func (sh *Shell) ensureBlankTabIfEmpty() bool {
	if sh.totalOpenTabs() > 0 {
		return false
	}
	return sh.OpenBlankTab() != ""
}

func (sh *Shell) closeActiveTabOrSettings() {
	if sh.SettingsActive() {
		sh.CloseSettings()
		return
	}
	if sh.FactoryTabActive() {
		sh.CloseFactoryPane()
		return
	}
	if blankID := sh.ActiveBlankTabID(); blankID != "" {
		sh.CloseBlankTab(blankID)
		return
	}
	if chatID := sh.ActiveChatTabID(); chatID != "" {
		sh.CloseChatTab(chatID)
		return
	}
	if sh.workspace == nil || len(sh.workspace.Tabs()) == 0 {
		return
	}
	_ = sh.CloseTab(sh.workspace.ActiveTabID())
}

// MainWindowOptions builds MyGo WindowOptions after asserting the zero-WebView boundary.
func MainWindowOptions(sh *Shell) (mygo.WindowOptions, error) {
	if err := EnsureZeroWebView(); err != nil {
		return mygo.WindowOptions{}, err
	}
	if sh == nil {
		return mygo.WindowOptions{}, fmt.Errorf("neowarp: nil shell")
	}
	sh.mu.RLock()
	ruler := sh.tokens.Ruler
	bgHex := sh.tokens.Palette.Raw.Background.Hex()
	layout := sh.settings.Layout
	opacity := sh.settings.EffectiveWindowOpacity()
	customSize := sh.settings.OpenWindowsAtCustomSize
	customCols := sh.settings.EffectiveCustomWindowCols()
	customRows := sh.settings.EffectiveCustomWindowRows()
	termFont := sh.tokens.TerminalFont
	sh.mu.RUnlock()

	w := layout.Width
	if w <= 0 {
		w = DefaultWindowWidth
	}
	h := layout.Height
	if h <= 0 {
		h = DefaultWindowHeight
	}
	if customSize {
		cellW := max(termFont.Size*0.6, 7)
		cellH := max(termFont.Size*termFont.LineHeight, 14)
		w = max(int(float32(customCols)*cellW)+32, 640)
		h = max(int(float32(customRows)*cellH)+kit.WindowTitleBarHeight(ruler)+48, 420)
	}
	opts := mygo.WindowOptions{
		Title:           sh.tr.T(i18n.KeyAppName),
		Width:           w,
		Height:          h,
		MinWidth:        640,
		MinHeight:       420,
		BackgroundColor: bgHex,
		Opacity:         float64(opacity) / 100.0,
		TitleBarStyle:   mygo.TitleBarHidden,
		TitleBarHeight:  kit.WindowTitleBarHeight(ruler),
		Content:         NewWindowContent(sh.View),
	}
	if sh.incomingSwap != nil {
		sw := sh.incomingSwap.manifest.Window
		opts.Hidden = true
		if sw.DIPW >= 640 {
			opts.Width = sw.DIPW
		}
		if sw.DIPH >= 420 {
			opts.Height = sw.DIPH
		}
		opts.Position = &mygo.Point{X: sw.DIPX, Y: sw.DIPY}
		opts.Maximized = sw.Maximized && !sw.FullScreen
		return opts, nil
	}
	opts.Maximized = layout.Maximized
	if layout.X != 0 || layout.Y != 0 {
		opts.Position = &mygo.Point{X: layout.X, Y: layout.Y}
	}
	return opts, nil
}

// AttachWindow binds the OS window for appearance, opacity, OS theme sync, and close confirmation.
func (sh *Shell) AttachWindow(win *mygo.Window) {
	if win == nil {
		return
	}
	sh.mu.Lock()
	sh.win = win
	syncOS := sh.settings.SyncThemeWithOS
	sh.mu.Unlock()

	sh.syncWindowAppearance()
	win.OnClose(func(e *mygo.CloseEvent) {
		if sh.forceClose.Load() || !sh.Settings().ConfirmBeforeClosing {
			return
		}
		e.PreventDefault()
		sh.postUI(func() {
			sh.confirmCloseOpen.Set(true)
		})
	})
	scheduleGitRefresh := func() {
		sh.postUI(func() { sh.scheduleGitReviewRefresh(100 * time.Millisecond) })
	}
	setWinPaused := func(paused bool) {
		sh.setWindowInactive(paused)
		sh.postWindowPausedUI(paused)
		if paused {
			sh.scheduleBackgroundMemoryReclaim()
			return
		}
		scheduleGitRefresh()
	}
	sh.scheduleStartupWorkingSetTrim()
	if win.IsMinimized() {
		setWinPaused(true)
	}
	winLifeUnsubs := []func(){
		win.OnMinimize(func() { setWinPaused(true) }),
		win.OnHide(func() { setWinPaused(true) }),
		win.OnRestore(func() { setWinPaused(false) }),
		win.OnShow(func() { setWinPaused(false) }),
		win.OnFocus(func() {
			sh.setWindowInactive(false)
			scheduleGitRefresh()
		}),
		win.OnBlur(func() { sh.setWindowInactive(true) }),
	}
	unsub := mygo.Theme.OnUpdated(func() {
		if !sh.Settings().SyncThemeWithOS {
			return
		}
		sh.syncThemeToOSNow()
	})
	sh.mu.Lock()
	prevOS := sh.unsubOSTheme
	prevLife := sh.unsubWinLife
	sh.unsubOSTheme = unsub
	sh.unsubWinLife = winLifeUnsubs
	sh.mu.Unlock()
	if prevOS != nil {
		prevOS()
	}
	for _, off := range prevLife {
		if off != nil {
			off()
		}
	}
	if syncOS {
		sh.syncThemeToOSNow()
	}
}

func (sh *Shell) syncThemeToOSNow() {
	sh.mu.RLock()
	hasWin := sh.win != nil
	lightRef := sh.settings.EffectiveLightTheme()
	darkRef := sh.settings.EffectiveDarkTheme()
	sh.mu.RUnlock()
	if !hasWin {
		return
	}
	targetRef := lightRef
	if mygo.Theme.IsDark() {
		targetRef = darkRef
	}
	sh.postUI(func() {
		sh.mu.RLock()
		curRef := sh.settings.Theme
		sh.mu.RUnlock()
		if curRef != targetRef {
			_ = sh.SetTheme(targetRef)
		}
	})
}

func (sh *Shell) syncWindowAppearance() {
	sh.mu.RLock()
	win := sh.win
	isLight := sh.resolvedTheme != nil && sh.resolvedTheme.IsLight()
	bgHex := sh.tokens.Palette.Raw.Background.Hex()
	opacity := sh.settings.EffectiveWindowOpacity()
	sh.mu.RUnlock()
	if win == nil || win.IsDestroyed() {
		return
	}
	if isLight {
		win.SetWindowButtonsTheme(mygo.ThemeLight)
	} else {
		win.SetWindowButtonsTheme(mygo.ThemeDark)
	}
	_ = win.SetBackgroundColor(bgHex)
	win.SetOpacity(float64(opacity) / 100.0)
}

// RecoverPanic records any active panic to reporter before re-panicking for a non-zero exit.
func RecoverPanic(reporter diag.Reporter) {
	recovered := recover()
	if recovered == nil {
		return
	}
	if reporter != nil {
		_, _ = reporter.RecordPanic(context.Background(), recovered, debug.Stack())
	}
	panic(recovered)
}

// Run enforces zero-WebView startup, initializes config/diagnostics, and runs MyGo.
func Run(cfg ShellConfig) error {
	if err := EnsureZeroWebView(); err != nil {
		return err
	}

	dataDir := resolveDataDir(cfg.DataDir)
	cfg.DataDir = dataDir

	reporter := cfg.CrashReporter
	if reporter == nil {
		if r, err := diag.NewFileReporter(dataDir, diag.WithAppVersion(cfg.AppVersion)); err == nil {
			reporter = r
			cfg.CrashReporter = r
		}
	}
	if reporter != nil {
		if uninstall, err := reporter.InstallNativeHandler(); err == nil && uninstall != nil {
			defer uninstall()
		}
		defer RecoverPanic(reporter)
	}

	if cfg.ConfigStore == nil && dataDir != "" {
		if fs, err := config.NewFileStore(dataDir); err == nil {
			cfg.ConfigStore = fs
		}
	}
	if cfg.BootstrapDir == "" && dataDir != "" {
		termshell.SetBootstrapOverlayDir(dataDir)
		bootDir := filepath.Join(dataDir, "bootstrap")
		if _, err := termshell.StageBootstrapScripts(bootDir); err == nil {
			cfg.BootstrapDir = bootDir
		}
	}

	if hasIncomingHotSwapEnv() {
		incoming, err := acceptIncomingHotSwap(context.Background())
		if err != nil {
			return err
		}
		cfg.incomingSwap = incoming
	}
	sh, err := NewShell(cfg)
	if err != nil {
		if cfg.incomingSwap != nil {
			_ = cfg.incomingSwap.SendReadyAck(false, err.Error())
		}
		return err
	}
	winMgr := NewWindowManager(cfg)
	winMgr.RegisterPrimary(sh)
	applyGraphicsBackendRuntime(sh.Settings())
	winOpts, err := MainWindowOptions(sh)
	if err != nil {
		if cfg.incomingSwap != nil {
			_ = cfg.incomingSwap.SendReadyAck(false, err.Error())
		}
		_ = sh.Close()
		winMgr.Unregister(sh)
		return err
	}

	mygo.App.WhenReady(func() {
		if usesBundledHackFont(sh.Settings()) {
			_ = RegisterBundledFonts()
		}
		if iconPNG := appicons.AppIconPNG(); len(iconPNG) > 0 {
			_ = mygo.App.Dock.SetIcon(iconPNG)
		}
		win := mygo.NewWindow(winOpts)
		if iconPNG := appicons.AppIconPNG(); len(iconPNG) > 0 {
			_ = win.SetIcon(iconPNG)
		}
		sh.AttachWindow(win)
		if sh.incomingSwap != nil {
			sh.finishIncomingSwapOnWindow(win)
		} else {
			win.OnReadyToShow(func() {
				sh.recordHealthyFirstFrame(false)
			})
		}
		win.OnClosed(func() {
			_ = sh.Close()
			winMgr.Unregister(sh)
		})
	})
	if err := mygo.App.Run(); err != nil {
		_ = sh.Close()
		winMgr.Unregister(sh)
		return err
	}
	return nil
}

func motionSettingFromConfig(mode config.MotionMode) ui.MotionSetting {
	switch mode {
	case config.MotionModeFull:
		return ui.MotionFull
	case config.MotionModeReduced:
		return ui.MotionReduced
	default:
		return ui.MotionSystem
	}
}

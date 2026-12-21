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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/preview"
	settingsui "github.com/Rycen7822/NeoWarp/internal/desktop/settings"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/internal/diag"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
	termshell "github.com/Rycen7822/NeoWarp/internal/terminal/shell"
	termssh "github.com/Rycen7822/NeoWarp/internal/terminal/ssh"
	wscontract "github.com/Rycen7822/NeoWarp/internal/workspace"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	// DefaultTerminalScrollback caps per-terminal scrollback at 4 MiB.
	DefaultTerminalScrollback = termcontract.DefaultPerTerminalScrollbackBytes

	// DefaultTerminalImageLimit disables Kitty graphics image storage by default.
	DefaultTerminalImageLimit int64 = termcontract.DefaultImageLimitBytes

	// DefaultWindowWidth and DefaultWindowHeight align with Rust 0.2.0 geometry.
	DefaultWindowWidth  = 1280
	DefaultWindowHeight = 800

	defaultSplitPercent float32 = 55
)

// ViewMode selects the top-level layout hosted inside the NeoWarp native shell.
type ViewMode string

const (
	ModeSplit    ViewMode = "split"
	ModeTerminal ViewMode = "terminal"
	ModeEditor   ViewMode = "editor"
	ModeDiff     ViewMode = "diff"
)

// InspectorPane selects the secondary pane shown beside the terminal in ModeSplit.
type InspectorPane string

const (
	PaneEditor InspectorPane = "editor"
	PaneDiff   InspectorPane = "diff"
)

type ShellConfig struct {
	// AppVersion stamps crash reports and startup diagnostics.
	AppVersion string
	// DataDir overrides the isolated NeoWarp ADE local data directory.
	DataDir string
	// BootstrapDir overrides the staged shell-integration scripts directory.
	BootstrapDir string
	// Settings overrides loaded local JSON settings when non-nil.
	Settings *config.Settings
	// ConfigStore persists local JSON settings and window/tab layout when non-nil.
	ConfigStore config.ConfigStore
	// CrashReporter records sanitized Go panic and native FFI crash diagnostics.
	CrashReporter diag.Reporter
	// Budget overrides the global scrollback budget manager (defaults to 4 MiB / 256 MiB LRU).
	Budget *session.BudgetManager
	// ShowPromptIndicator toggles the subtle 1px OSC 133 top indicator (nil -> true).
	ShowPromptIndicator *bool
	// LeftSidebarOpen overrides saved left sidebar open state when non-nil.
	LeftSidebarOpen *bool
	// GitService optionally overrides the default local GitService (e.g. WSL/tests).
	GitService wscontract.GitService
	// ExternalOpener optionally overrides OS default-app launch for Ctrl/Cmd+Click links.
	ExternalOpener func(preview.ResolvedLink) error
	// ClipboardCopy optionally intercepts clipboard writes in panels and tests.
	ClipboardCopy func(string) error

	// Terminal reuses a caller-provided terminal instance when non-nil (legacy/tests).
	Terminal *terminal.Terminal
	// TerminalConn attaches the first workspace session to a custom stream (tests).
	TerminalConn io.ReadWriteCloser
	// ConnFactory supplies custom streams for multi-tab / split tests or runners.
	ConnFactory     func(ctx context.Context, spec termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error)
	TerminalCommand []string
	TerminalDir     string
	// InitialMode sets the starting view mode (defaults to ModeSplit).
	InitialMode ViewMode
	// EditorText seeds the code editor buffer (uses a default sample when empty).
	EditorText string
	// DiffOld and DiffNew seed the DiffView buffers (use default samples when empty).
	DiffOld string
	DiffNew string

	// Optional on-demand ADE module configuration (zero startup overhead in basic mode).
	DeclarativeCallbacks declarative.HostCallbacks
	PolicyEngine         *policy.Engine
	DaemonDialer         DaemonDialFunc
	DaemonSpawner        DaemonSpawnFunc
	DaemonClientConfig   ipc.ClientConfig
	BotsActions          botsui.BotActions
}

// Shell owns the reactive UI state, multi-tab terminal workspace, design-system
// theme/icons/kit chrome, local config/keymap/i18n state, and crash reporter.
type Shell struct {
	cfg           ShellConfig
	store         config.ConfigStore
	crashReporter diag.Reporter
	bootstrapper  *termshell.Bootstrapper

	mu            sync.RWMutex
	settings      config.Settings
	keymap        *config.Keymap
	resolvedTheme *theme.ResolvedTheme
	tokens        kit.Tokens
	uiTheme       *ui.Theme
	termTheme     *terminal.Theme
	editorTheme   *editor.Theme
	tr            *i18n.Translator

	workspace    *workspace.Workspace
	legacyTerm   *terminal.Terminal
	wb           *workbench
	editorState  *editor.State
	diffState    *editor.DiffState
	inspectorURI string

	mode         *ui.Signal[ViewMode]
	inspector    *ui.Signal[InspectorPane]
	splitPercent *ui.Signal[float32]
	tabsRev      *ui.Signal[uint64]
	activeTabRev *ui.Signal[uint64]
	chromeRev    *ui.Signal[uint64]
	uiZoomSig    *ui.Signal[float32]
	motionSig    *ui.Signal[ui.MotionSetting]

	findState         *kit.FindBarState
	paletteState      *kit.CommandPaletteState
	focusTerm         func()
	newMenuOpen       *ui.Signal[bool]
	settingsState     *settingsui.State
	confirmCloseOpen  *ui.Signal[bool]
	gitDiffRev        *ui.Signal[uint64]
	activeCWD         *ui.Signal[string]
	chatTabs          *ui.Signal[[]chatTabEntry]
	activeChatTab     *ui.Signal[string]
	blankTabs         *ui.Signal[[]blankTabEntry]
	activeBlankTab    *ui.Signal[string]
	newTabScope       *ui.Signal[string]
	splitChatID       string
	tabWorkspace      map[string]tabWorkspaceBinding
	chatBindings      map[string]tabWorkspaceBinding
	tabOrder          []string
	lastGroupCtx      newTabGroupContext
	botsEnabledSig    *ui.Signal[bool]
	botsRev           *ui.Signal[uint64]
	chatSeq           atomic.Uint64
	blankSeq          atomic.Uint64
	paneCovers        map[string]*chatui.SessionState
	termBackMu        sync.Mutex
	termBack          map[string]*paneTermBackController
	botMetaMu         sync.RWMutex
	botMeta           map[string]rpcv1.BotRecord
	fileIndex         workspaceFileIndex
	uiCtx             kit.ContextBinder
	toasts            *kit.ToastHost
	statusPills       *kit.StatusPillStore
	bridge            *DesktopBridge
	selfControlSyncMu sync.Mutex

	win          *mygo.Window
	lifeCtx      context.Context
	lifeCancel   context.CancelFunc
	wakeDone     chan struct{}
	wakeConnect  atomic.Bool
	closed       atomic.Bool
	forceClose   atomic.Bool
	unsubOSTheme func()
	reclaimMu    sync.Mutex
	reclaimTimer *time.Timer
}

const memoryReclaimDebounce = 2 * time.Second

func (sh *Shell) scheduleMemoryReclaim() {
	if sh.closed.Load() {
		return
	}
	sh.reclaimMu.Lock()
	defer sh.reclaimMu.Unlock()
	if sh.closed.Load() {
		return
	}
	if sh.reclaimTimer != nil {
		sh.reclaimTimer.Reset(memoryReclaimDebounce)
		return
	}
	sh.reclaimTimer = time.AfterFunc(memoryReclaimDebounce, func() {
		if sh.closed.Load() {
			return
		}
		runtime.GC()
		debug.FreeOSMemory()
	})
}

func (sh *Shell) stopMemoryReclaim() {
	sh.reclaimMu.Lock()
	tm := sh.reclaimTimer
	sh.reclaimTimer = nil
	sh.reclaimMu.Unlock()
	if tm != nil {
		tm.Stop()
	}
}

// DefaultTerminalOptions returns the baseline NeoWarp terminal configuration:
// Campbell theme, 4 MiB scrollback budget, and ImageLimit disabled (-1).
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

// NewShell constructs the P1a native desktop shell integrating theme, icons,
// kit chrome, multi-tab/split workspace, shell/SSH launch helpers, config,
// keymap, i18n, and crash diagnostics.
func NewShell(cfg ShellConfig) (*Shell, error) {
	_ = RegisterBundledFonts()
	cfg.DataDir = absIfSet(cfg.DataDir)
	cfg.BootstrapDir = absIfSet(cfg.BootstrapDir)
	cfg.TerminalDir = absIfSet(cfg.TerminalDir)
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

	km, err := config.NewKeymap(settings.Keybindings)
	if err != nil {
		km, _ = config.NewKeymap(nil)
	}

	resolvedTheme, _, _ := ResolveTheme(settings.Theme)
	tb := buildThemeBundle(resolvedTheme, settings)

	mode := cfg.InitialMode
	if mode == "" {
		mode = ModeTerminal
	}
	initialDir := resolveInitialDir(cfg.TerminalDir)
	editorText := cfg.EditorText
	if editorText == "" {
		editorText = defaultEditorSample
	}
	diffOld, diffNew := cfg.DiffOld, cfg.DiffNew
	if diffOld == "" && diffNew == "" {
		diffOld = defaultDiffOldSample
		diffNew = defaultDiffNewSample
	}

	lifeCtx, lifeCancel := context.WithCancel(context.Background())

	sh := &Shell{
		cfg:           cfg,
		store:         cfg.ConfigStore,
		crashReporter: cfg.CrashReporter,
		bootstrapper:  termshell.NewBootstrapper(cfg.BootstrapDir),
		lifeCtx:       lifeCtx,
		lifeCancel:    lifeCancel,
		settings:      settings,
		keymap:        km,
		resolvedTheme: resolvedTheme,
		tokens:        tb.tokens,
		uiTheme:       tb.uiTheme,
		termTheme:     tb.termTheme,
		editorTheme:   tb.editorTheme,
		tr:            i18n.NewTranslator(settings.Locale),
		editorState:   &editor.State{Buffer: editor.NewBuffer(editorText), Theme: tb.editorTheme},
		diffState: &editor.DiffState{
			Old:      editor.NewBuffer(diffOld),
			New:      editor.NewBuffer(diffNew),
			Layout:   editor.DiffSplit,
			Editable: false,
			Theme:    tb.editorTheme,
		},
		inspectorURI:     "internal/desktop/shell.go",
		mode:             ui.NewSignal(mode),
		inspector:        ui.NewSignal(PaneEditor),
		splitPercent:     ui.NewSignal(defaultSplitPercent),
		tabsRev:          ui.NewSignal[uint64](0),
		activeTabRev:     ui.NewSignal[uint64](0),
		chromeRev:        ui.NewSignal[uint64](0),
		uiZoomSig:        ui.NewSignal(settings.UIZoomFactor()),
		motionSig:        ui.NewSignal(motionSettingFromConfig(settings.EffectiveMotionMode())),
		findState:        kit.NewFindBarState(),
		paletteState:     kit.NewCommandPaletteState(),
		newMenuOpen:      ui.NewSignal(false),
		settingsState:    settingsui.NewState(settings),
		confirmCloseOpen: ui.NewSignal(false),
		gitDiffRev:       ui.NewSignal[uint64](0),
		activeCWD:        ui.NewSignal(initialDir),
		chatTabs:         ui.NewSignalFunc[[]chatTabEntry](nil, nil),
		activeChatTab:    ui.NewSignal(""),
		blankTabs:        ui.NewSignalFunc[[]blankTabEntry](nil, nil),
		activeBlankTab:   ui.NewSignal(""),
		newTabScope:      ui.NewSignal(newTabScopeStandalone),
		botsEnabledSig:   ui.NewSignal(settings.BotsEnabled),
		botsRev:          ui.NewSignal[uint64](0),
		toasts:           kit.NewToastHost(kit.ToastHostConfig{DefaultTTL: kit.DefaultToastTTL}),
		statusPills:      kit.NewStatusPillStore(),
	}
	sh.toasts.SetPostUI(sh.uiCtx.Post)
	sh.statusPills.SetPostUI(sh.uiCtx.Post)

	if err := sh.initWorkbench(ctx); err != nil {
		sh.closed.Store(true)
		lifeCancel()
		return nil, err
	}
	sh.syncSanitizerSettings()
	sh.startUIWakeListener()

	if cfg.Terminal != nil {
		sh.legacyTerm = cfg.Terminal
		return sh, nil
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
		OnSearch: func(_ string, status terminal.SearchStatus) {
			sh.HandleSearchStatus(status)
		},
		OnMetadataChange: func() {
			sh.syncActiveTabMetadata()
		},
		OnFocusChange: func(_ string) {
			sh.syncActiveTabMetadata()
		},
		OnClickCWD: func(_, cwd string) {
			if sh.wb == nil {
				return
			}
			if strings.TrimSpace(cwd) != "" {
				_ = sh.SetWorkspaceRoot(context.Background(), cwd)
			}
			sh.ToggleLeftPane(LeftFiles)
		},
		OnClickGit: func(_, cwd string) {
			if sh.wb == nil {
				return
			}
			if strings.TrimSpace(cwd) != "" {
				_ = sh.SetWorkspaceRoot(context.Background(), cwd)
			}
			sh.ToggleGitReview()
		},
		OnSplitPane: func(paneID string, dir termcontract.SplitDirection) {
			_, _ = sh.splitPaneByID(context.Background(), paneID, dir)
		},
		OnCopyPath: func(path string) {
			sh.copyToClipboard(path)
		},
		OnCommandSubmitted: func(_, cmd, cwd string) {
			if sh.wb != nil && sh.wb.toolbeltState != nil {
				sh.wb.toolbeltState.DetectCommand(cmd, domain.ShellKind(""), domain.Host{}, cwd)
			}
		},
		OnCommandFinished: func(paneID string) {
			if sh.wb != nil && sh.wb.toolbeltState != nil && sh.wb.toolbeltState.IsAgentActive() {
				sh.wb.toolbeltState.Deactivate()
			}
			if sh.wb != nil && sh.usesLiveLocalWorkspace() && sh.workspace != nil {
				cwd := strings.TrimSpace(sh.workspace.ActivePaneCWD())
				spec, _ := sh.workspace.ActivePaneLaunchSpec()
				if hostDir, ok := resolvePaneGitDir(spec, cwd); ok {
					sh.refreshGitAsync(hostDir, paneID)
				}
			}
		},
		OnPaneCoverCleared: func(paneID string) {
			sh.handlePaneCoverCleared(paneID)
		},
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
	if hasSavedLayout && settings.RestoreSessionEnabled() {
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
	return sh, nil
}

type shellThemeBundle struct {
	tokens      kit.Tokens
	uiTheme     *ui.Theme
	termTheme   *terminal.Theme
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
		termTheme:   theme.ToTerminalTheme(tokens.Palette),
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
	return sh.cfg.ConnFactory == nil && sh.cfg.TerminalConn == nil && sh.cfg.Terminal == nil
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
		return
	}
	if sh.focusTerm != nil {
		sh.focusTerm()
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
		if sh.wb != nil && sh.usesLiveLocalWorkspace() {
			spec, _ := sh.workspace.ActivePaneLaunchSpec()
			if hostDir, ok := resolvePaneGitDir(spec, cwd); ok {
				_ = sh.SetWorkspaceRoot(context.Background(), hostDir)
				sh.refreshGitAsync(hostDir, tab.ActivePaneID)
			} else if tab.ActivePaneID != "" {
				sh.workspace.SetPaneGitInfo(tab.ActivePaneID, workspace.PaneGitInfo{})
			}
		}
	} else if sh.wb != nil && tab.ActivePaneID != "" {
		spec, _ := sh.workspace.ActivePaneLaunchSpec()
		if _, ok := resolvePaneGitDir(spec, cwd); ok {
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
	clean := strings.TrimSpace(cwd)
	if clean == "" {
		return "", false
	}
	if spec.Host != termcontract.HostWSL && !strings.HasPrefix(clean, "/") {
		return clean, true
	}
	if runtime.GOOS != "windows" {
		return clean, true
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

// PrepareLaunchSpec resolves native OpenSSH argv (via internal/terminal/ssh)
// or local/WSL shell bootstrap settings (via internal/terminal/shell) cleanly.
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

// Close persists workspace layout (when configured) and releases all workspace
// tabs, native FFI handles, foreground Job Objects, and scrollback budgets.
func (sh *Shell) Close() error {
	sh.closed.Store(true)
	sh.stopMemoryReclaim()
	if sh.toasts != nil {
		sh.toasts.Close()
	}
	if sh.bridge != nil {
		sh.bridge.Close()
	}
	if sh.lifeCancel != nil {
		sh.lifeCancel()
	}
	sh.waitUIWakeListener()
	sh.mu.Lock()
	unsub := sh.unsubOSTheme
	sh.unsubOSTheme = nil
	sh.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	if sh.store != nil && sh.workspace != nil {
		sh.saveLayoutSnapshot(context.Background())
	}
	sh.clearAllTerminalChatCovers()
	sh.closeWorkbench()
	if sh.workspace != nil {
		return sh.workspace.Close()
	}
	return nil
}

func (sh *Shell) ToastHost() *kit.ToastHost { return sh.toasts }

func (sh *Shell) StatusPills() *kit.StatusPillStore { return sh.statusPills }

func (sh *Shell) DesktopBridge() *DesktopBridge { return sh.bridge }

func (sh *Shell) startUIWakeListener() {
	dataDir := strings.TrimSpace(sh.cfg.DataDir)
	if dataDir == "" || sh.closed.Load() {
		return
	}
	done := make(chan struct{})
	sh.wakeDone = done
	wakeCtx := sh.lifeCtx
	go func() {
		defer close(done)
		_ = ipc.WaitUIWake(wakeCtx, dataDir, sh.handleUIWakeSignal)
	}()
}

func (sh *Shell) waitUIWakeListener() {
	if sh.wakeDone != nil {
		<-sh.wakeDone
	}
}

func (sh *Shell) handleUIWakeSignal() {
	if sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	st := sh.Settings()
	if !st.BotsEnabled && !st.AgentSelfControlPluginEnabled {
		return
	}
	if sh.wb.ade.DaemonConnected() {
		return
	}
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

	if win != nil && !win.IsDestroyed() && !win.IsMaximized() && !win.IsMinimized() {
		if w, h := win.Size(); w >= 640 && h >= 420 {
			layout.Width = w
			layout.Height = h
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
	if sh.wb != nil && sh.wb.leftSidebar != nil {
		layout.SidebarOpen = sh.wb.leftSidebar.IsOpen()
		layout.SidebarWidth = int(sh.wb.leftSidebar.CurrentWidth())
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
	_ = sh.store.Save(ctx, settingsCopy)
}

// Workspace returns the multi-tab/split native terminal workspace (nil when a
// legacy single Terminal was injected via ShellConfig.Terminal).
func (sh *Shell) Workspace() *workspace.Workspace { return sh.workspace }

// Terminal returns the active tab's focused native terminal instance.
func (sh *Shell) Terminal() *terminal.Terminal {
	if sh.workspace != nil {
		return sh.workspace.ActiveTerminal()
	}
	return sh.legacyTerm
}

func (sh *Shell) EditorState() *editor.State { return sh.editorState }

func (sh *Shell) DiffState() *editor.DiffState { return sh.diffState }

// Settings returns a snapshot of the active local Settings.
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

// SetMode switches the active top-level view mode, detaching terminal views
// immediately when hidden behind a non-terminal mode.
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
				sh.wb.previewState.ClosePreview()
			}
			sh.scheduleMemoryReclaim()
		}
	}
	if sh.workspace != nil && mode != ModeSplit && mode != ModeTerminal {
		sh.workspace.DetachActiveTab()
	}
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
			sh.wb.previewState.ClosePreview()
		}
		sh.scheduleMemoryReclaim()
	}
	sh.inspector.Set(pane)
	if pane == PaneReview && sh.mode.Peek() == ModeSplit && sh.wb != nil && sh.wb.reviewState != nil {
		if root := sh.wb.reviewState.RepoRoot(); root != "" {
			sh.runGitRefresh(root, "", true)
		}
	}
}

func (sh *Shell) OpenCommandPalette() {
	if sh.newMenuOpen != nil {
		sh.newMenuOpen.Set(false)
	}
	sh.paletteState.OpenPalette()
}

func (sh *Shell) CloseCommandPalette() { sh.paletteState.ClosePalette() }

func (sh *Shell) CommandPaletteOpen() bool { return sh.paletteState.IsOpen() }

// SetTheme switches the active theme across UI chrome, kit tokens, workspace,
// terminal canvases, and code/diff editors, persisting Settings when configured.
func (sh *Shell) SetTheme(ref config.ThemeRef) error {
	resolved, _, importErr := ResolveTheme(ref)
	sh.mu.Lock()
	sh.settings.Theme = ref
	sh.resolvedTheme = resolved
	tb := buildThemeBundle(resolved, sh.settings)
	sh.tokens = tb.tokens
	sh.uiTheme = tb.uiTheme
	sh.termTheme = tb.termTheme
	sh.editorTheme = tb.editorTheme
	sh.editorState.Theme = tb.editorTheme
	sh.diffState.Theme = tb.editorTheme
	tokensCopy := tb.tokens
	settingsCopy := sh.settings
	sh.mu.Unlock()

	sh.applyWorkbenchTokensAndPersist(tokensCopy, settingsCopy)

	if sh.workspace != nil {
		sh.workspace.SetTheme(resolved)
	} else if sh.legacyTerm != nil {
		sh.legacyTerm.SetTheme(sh.termTheme, sh.termTheme)
	}
	sh.syncWindowAppearance()
	sh.bumpChrome()
	return importErr
}

// SetLocale switches the display language (en / zh-CN) across UI chrome and
// persists Settings when a ConfigStore is attached.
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

// SetInputMode switches between Rust Warp's bottom prompt+editor dock and
// classic inline Shell (PS1) mode live and persists the choice when configured.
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
		_ = sh.store.Save(context.Background(), settingsCopy)
	}
	sh.bumpChrome()
}

// RunCommandInActivePane executes cmd in the active terminal pane (honoring
// Warp input framing when active).
func (sh *Shell) RunCommandInActivePane(cmd string) bool {
	if strings.TrimSpace(cmd) == "" {
		return false
	}
	if sh.workspace != nil {
		if paneID := sh.workspace.ActivePaneID(); paneID != "" {
			return sh.workspace.SubmitCommand(paneID, cmd)
		}
	}
	if sh.legacyTerm != nil {
		sh.legacyTerm.Send([]byte(cmd + "\r"))
		return true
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
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	sh.insertTabInOrder(tab.ID, "")
	sh.syncActiveTabMetadata()
	sh.postUI(sh.focusActiveTerminal)
	return tab, nil
}

// SelectTab activates tabID (detaching previous tab's views immediately).
func (sh *Shell) SelectTab(tabID string) error {
	if sh.workspace == nil {
		return fmt.Errorf("desktop: workspace unavailable")
	}
	if err := sh.workspace.SelectTab(tabID); err != nil {
		return err
	}
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	if b, ok := sh.terminalTabBinding(tabID); ok {
		sh.syncActiveWorkspaceFromBinding(b, "")
	}
	sh.syncActiveTabMetadataMode(false)
	sh.postUI(sh.focusActiveTerminal)
	return nil
}

// CloseTab closes tabID and pushes its snapshot onto the bounded UndoCloseStack.
func (sh *Shell) CloseTab(tabID string) error {
	if sh.workspace == nil {
		return fmt.Errorf("desktop: workspace unavailable")
	}
	if err := sh.workspace.CloseTab(tabID); err != nil {
		return err
	}
	sh.deleteTerminalTabBinding(tabID)
	sh.removeTabFromOrder(tabID)
	sh.scheduleMemoryReclaim()
	sh.syncActiveTabMetadata()
	if len(sh.workspace.Tabs()) == 0 {
		if !sh.SettingsActive() && sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" {
			if sh.chatTabs != nil && len(sh.chatTabs.Peek()) > 0 {
				sh.ActivateChatTab(sh.chatTabs.Peek()[0].ID)
			} else if sh.blankTabs != nil && len(sh.blankTabs.Peek()) > 0 {
				sh.ActivateBlankTab(sh.blankTabs.Peek()[0].ID)
			} else if sh.SettingsOpen() {
				sh.settingsState.Active.Set(true)
			} else if sh.ensureBlankTabIfEmpty() {
				return nil
			}
		}
		sh.bumpTabs()
		return nil
	}
	sh.bumpTabs()
	if !sh.SettingsActive() && sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" {
		sh.postUI(sh.focusActiveTerminal)
	}
	return nil
}

func (sh *Shell) UndoCloseTab(ctx context.Context) (termcontract.TabState, error) {
	if sh.workspace == nil {
		return termcontract.TabState{}, fmt.Errorf("desktop: workspace unavailable")
	}
	tab, err := sh.workspace.UndoCloseTab(ctx)
	if err != nil {
		return termcontract.TabState{}, err
	}
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	sh.insertTabInOrder(tab.ID, "")
	sh.syncActiveTabMetadata()
	sh.postUI(sh.focusActiveTerminal)
	return tab, nil
}

func (sh *Shell) SplitActivePane(
	ctx context.Context,
	dir termcontract.SplitDirection,
) (termcontract.TabState, error) {
	if sh.workspace == nil {
		return termcontract.TabState{}, fmt.Errorf("desktop: workspace unavailable")
	}
	if (sh.activeChatTab != nil && sh.activeChatTab.Peek() != "") ||
		(sh.activeBlankTab != nil && sh.activeBlankTab.Peek() != "") {
		if sh.activeChatTab != nil {
			sh.activeChatTab.Set("")
		}
		if sh.activeBlankTab != nil {
			sh.activeBlankTab.Set("")
		}
		sh.reattachActiveTerminalTab()
	}
	tab, ok := sh.workspace.Manager().Tab(sh.workspace.ActiveTabID())
	if !ok {
		return termcontract.TabState{}, session.ErrTabNotFound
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
	updated, err := sh.workspace.SplitPane(ctx, paneID, dir, sh.defaultLaunchSpec())
	if err != nil {
		return termcontract.TabState{}, err
	}
	sh.syncActiveTabMetadata()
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
	for _, tab := range sh.workspace.Tabs() {
		if found, leaves := paneNodeContainsAndCount(tab.Root, paneID); found {
			if leaves <= 1 {
				return sh.CloseTab(tab.ID)
			}
			break
		}
	}
	if err := sh.workspace.ClosePane(paneID); err != nil {
		return err
	}
	sh.syncActiveTabMetadata()
	sh.bumpTabs()
	if focusTerminal {
		sh.postUI(sh.focusActiveTerminal)
	}
	return nil
}

// CloseActivePane closes the active tab's focused pane (promoting its sibling).
func (sh *Shell) CloseActivePane() error {
	if sh.workspace == nil {
		return fmt.Errorf("desktop: workspace unavailable")
	}
	tab, ok := sh.workspace.Manager().Tab(sh.workspace.ActiveTabID())
	if !ok {
		return session.ErrTabNotFound
	}
	return sh.closeTerminalPane(tab.ActivePaneID, true)
}

// CycleTab activates the next (delta > 0) or previous (delta < 0) open tab
// across Terminal, Chat, Bot Chat, Blank, and Settings tabs in tab-bar order.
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
	if sh.workspace != nil {
		paneID := sh.workspace.ActivePaneID()
		if paneID != "" && sh.workspace.HasPaneCover(paneID) {
			sh.mu.RLock()
			sess := sh.paneCovers[paneID]
			sh.mu.RUnlock()
			if sess != nil {
				return sess
			}
		}
	}
	if !sh.hasTerminalVisible() && sh.mode != nil && sh.mode.Peek() == ModeSplit &&
		sh.inspector != nil && sh.inspector.Peek() == PaneChat {
		return sh.SplitChatSession()
	}
	return nil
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
	if sh.ActiveChatTabID() != "" || sh.ActiveBlankTabID() != "" || sh.ActivePaneHasChatCover() {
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

var shellShortcuts = []shellShortcut{
	{ui.Cmd | ui.Shift, ui.KeyP, (*Shell).OpenCommandPalette},
	{ui.Cmd | ui.Shift, ui.KeyT, func(sh *Shell) {
		sh.settingsState.Active.Set(false)
		_, _ = sh.NewTab(context.Background())
	}},
	{ui.Cmd | ui.Shift, ui.KeyW, (*Shell).closeActiveTabOrSettings},
	{ui.Ctrl | ui.Alt, ui.KeyT, func(sh *Shell) {
		sh.settingsState.Active.Set(false)
		_, _ = sh.UndoCloseTab(context.Background())
	}},
	{ui.Ctrl | ui.Alt | ui.Shift, ui.KeyT, func(sh *Shell) {
		sh.settingsState.Active.Set(false)
		_, _ = sh.UndoCloseTab(context.Background())
	}},
	{ui.Cmd | ui.Shift, ui.KeyD, func(sh *Shell) {
		sh.settingsState.Active.Set(false)
		_, _ = sh.SplitActivePane(context.Background(), termcontract.SplitHorizontal)
	}},
	{ui.Cmd | ui.Shift, ui.KeyE, func(sh *Shell) {
		sh.settingsState.Active.Set(false)
		_, _ = sh.SplitActivePane(context.Background(), termcontract.SplitVertical)
	}},
	{ui.Cmd | ui.Shift, ui.KeyX, func(sh *Shell) { _ = sh.CloseActivePane() }},
	{ui.Ctrl | ui.Alt, ui.KeyW, func(sh *Shell) { _ = sh.CloseActivePane() }},
	{ui.Cmd, ui.KeyComma, func(sh *Shell) {
		if sh.SettingsActive() {
			sh.CloseSettings()
		} else {
			sh.OpenSettings()
		}
	}},
	{ui.Cmd, ui.KeyB, func(sh *Shell) {
		if sh.wb != nil {
			sh.ToggleSidebar()
		}
	}},
	{ui.Ctrl, ui.KeyTab, func(sh *Shell) { sh.CycleTab(1) }},
	{ui.Ctrl | ui.Shift, ui.KeyTab, func(sh *Shell) { sh.CycleTab(-1) }},
	{ui.Cmd, ui.KeyEqual, func(sh *Shell) { sh.stepActiveFontSize(1, 5, false) }},
	{ui.Cmd, ui.KeyMinus, func(sh *Shell) { sh.stepActiveFontSize(-1, -5, false) }},
	{ui.Cmd, ui.Key0, func(sh *Shell) { sh.stepActiveFontSize(0, 0, true) }},
	{ui.Cmd | ui.Shift, ui.KeyJ, func(sh *Shell) { sh.ToggleTerminalChatCover() }},
	{ui.Cmd | ui.Shift, ui.KeyN, func(sh *Shell) { sh.OpenNewWorkspaceDialog("", "") }},
}

func (sh *Shell) handleTerminalKey(mods ui.Modifiers, key ui.Key) bool {
	if kit.IsFindShortcut(mods, key) {
		if sh.newMenuOpen != nil {
			sh.newMenuOpen.Set(false)
		}
		sh.OpenFind()
		return true
	}
	for _, sc := range shellShortcuts {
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

// MainWindowOptions builds the MyGo WindowOptions for NeoWarp's main window.
// It asserts the zero-WebView invariant and strictly sets Content: ui.View(...).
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
	return mygo.WindowOptions{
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
	}, nil
}

// AttachWindow binds the live OS mygo.Window so theme caption button contrast,
// native background color, live window opacity, OS appearance sync, and
// confirm-before-closing hooks stay synchronized with Shell settings.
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
	unsub := mygo.Theme.OnUpdated(func() {
		if !sh.Settings().SyncThemeWithOS {
			return
		}
		sh.syncThemeToOSNow()
	})
	sh.mu.Lock()
	sh.unsubOSTheme = unsub
	sh.mu.Unlock()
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

// RecoverPanic captures any active Go panic into reporter as a sanitized JSON
// crash report before re-panicking so process exit status remains non-zero.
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

// Run verifies the zero-WebView startup boundary, initializes isolated config
// and sanitized crash diagnostics, stages embedded shell bootstrap scripts,
// loads libghostty-vt, builds the P1a native shell, and runs MyGo's event loop.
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
		bootDir := filepath.Join(dataDir, "bootstrap")
		if _, err := termshell.StageBootstrapScripts(bootDir); err == nil {
			cfg.BootstrapDir = bootDir
		}
	}

	if err := RegisterBundledFonts(); err != nil {
		return err
	}
	if cfg.Terminal == nil {
		if err := terminal.Load(); err != nil {
			return fmt.Errorf("load libghostty-vt: %w", err)
		}
	}
	sh, err := NewShell(cfg)
	if err != nil {
		return err
	}
	applyGraphicsBackendRuntime(sh.Settings())
	winOpts, err := MainWindowOptions(sh)
	if err != nil {
		_ = sh.Close()
		return err
	}

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(winOpts)
		sh.AttachWindow(win)
		win.OnClosed(func() {
			_ = sh.Close()
		})
	})
	if err := mygo.App.Run(); err != nil {
		_ = sh.Close()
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

func (sh *Shell) View() {
	c := ui.Current()
	c.SetTooltipStyle(kit.TooltipMotion())
	ui.OnCleanup(sh.uiCtx.Bind(c))
	if sh.workspace != nil {
		sh.uiCtx.Post(sh.workspace.FlushPendingUI)
	}
	sh.uiCtx.Post(sh.flushAllPendingChatUI)
	ui.Effect(func() {
		c.SetZoom(sh.uiZoomSig.Get())
	})
	ui.Effect(func() {
		c.SetMotion(sh.motionSig.Get())
	})

	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		ui.Dynamic(func() {
			_ = sh.chromeRev.Get()
			ui.Untrack(func() struct{} {
				sh.renderShellRoot()
				return struct{}{}
			})
		})
	})
}

func (sh *Shell) renderShellRoot() {
	sh.mu.RLock()
	uiTheme := sh.uiTheme
	tokens := sh.tokens
	sh.mu.RUnlock()

	ui.Themed(uiTheme).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	).Children(func() {
		ui.Shortcut(ui.Cmd, ui.KeyF, func() {
			if sh.SettingsActive() {
				return
			}
			if sess := sh.activeChatSessionForShortcuts(); sess != nil {
				if sh.newMenuOpen != nil {
					sh.newMenuOpen.Set(false)
				}
				sess.ToggleFind(true)
				return
			}
			if sh.hasTerminalVisible() {
				if sh.newMenuOpen != nil {
					sh.newMenuOpen.Set(false)
				}
				sh.OpenFind()
			}
		})
		for _, sc := range shellShortcuts {
			run := sc.run
			ui.Shortcut(sc.mods, sc.key, func() {
				if sh.newMenuOpen != nil {
					sh.newMenuOpen.Set(false)
				}
				run(sh)
			})
		}

		sh.renderTitleBar(tokens)

		ui.Box().Style(
			s.Position(s.Relative),
			s.Grow(1),
			s.Width(s.Fill),
			s.MinWidth(0),
			s.MinHeight(0),
			s.Background(s.Palette.Background),
		).Children(func() {
			ui.Dynamic(func() {
				showSettings := sh.settingsState.IsVisible()
				ui.Untrack(func() struct{} {
					if showSettings {
						sh.renderSettingsView(tokens)
						return struct{}{}
					}
					sh.renderWorkspaceBody(tokens)
					return struct{}{}
				})
			})
			sh.renderNewTabMenuPopover(tokens)
			if sh.toasts != nil {
				kit.ToastHostView(kit.ToastHostProps{
					Tokens: tokens,
					Host:   sh.toasts,
					OnJumpTab: func(tabID string) {
						sh.jumpToTab(tabID)
					},
				})
			}
			sh.renderCollapsedStatusPillsOverlay(tokens)
		})

		sh.renderCommandPalette(tokens)
		sh.renderConfirmCloseDialog(tokens)
		sh.renderNewBotWizardOverlay(tokens)
	})
}

func (sh *Shell) renderCollapsedStatusPillsOverlay(tokens kit.Tokens) {
	if sh.statusPills == nil {
		return
	}
	ui.Box().Style(
		s.Position(s.Absolute),
		s.Left(12),
		s.Bottom(12),
		s.MaxWidth(320),
		s.ZIndex(44),
		s.NoShrink(true),
	).Children(func() {
		ui.Dynamic(func() {
			sidebarOpen := sh.wb != nil && sh.wb.leftSidebar != nil && sh.wb.leftSidebar.Open.Get()
			_ = sh.statusPills.Rev().Get()
			empty := sh.statusPills.Empty()
			ui.Untrack(func() struct{} {
				if sidebarOpen || empty {
					return struct{}{}
				}
				p := tokens.Palette
				sep := float32(tokens.Ruler.PanelSeparatorWidth)
				ui.Box().Style(
					s.Radius(kit.RadiusMD),
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(sep),
					s.BorderColor(kit.PopoverBorder(p)),
					kit.PopoverShadow(p),
				).Children(func() {
					kit.StatusPillStrip(kit.StatusPillStripProps{
						Tokens:     tokens,
						Store:      sh.statusPills,
						Compact:    true,
						Borderless: true,
					})
				})
				return struct{}{}
			})
		})
	})
}

func (sh *Shell) renderConfirmCloseDialog(tokens kit.Tokens) {
	p := tokens.Palette

	ui.DialogBase(sh.confirmCloseOpen, func(backdrop, panel ui.Element) {
		kit.StyleDialog(tokens, backdrop, panel, sh.T(i18n.KeyShellConfirmClose), 380)
		closeDlg := func() {
			sh.confirmCloseOpen.Set(false)
			sh.postUI(sh.focusActiveTerminal)
		}
		kit.DialogHeader(
			tokens,
			icons.Warning,
			sh.T(i18n.KeyShellCloseNeowarp),
			sh.T(i18n.KeyShellCloseDialog),
			closeDlg,
		)
		ui.Text(sh.T(i18n.KeyShellActiveTerminalSessionsInThis)).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
		)
		kit.DialogFooter(tokens, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    sh.T(i18n.KeyCommonCancel),
				Label:   sh.T(i18n.KeyCommonCancel),
				Variant: kit.ButtonGhost,
				OnClick: closeDlg,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    sh.T(i18n.KeyCommonClose),
				Label:   sh.T(i18n.KeyShellCloseWindow),
				Variant: kit.ButtonDanger,
				OnClick: func() {
					sh.confirmCloseOpen.Set(false)
					sh.forceClose.Store(true)
					sh.mu.RLock()
					win := sh.win
					sh.mu.RUnlock()
					if win != nil && !win.IsDestroyed() {
						win.Close()
					}
				},
			})
		})
	})
}

func (sh *Shell) renderWorkspaceBody(tokens kit.Tokens) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(s.Palette.Background),
	).Children(func() {
		if sh.wb != nil {
			sh.renderLeftSidebar(tokens)
		}
		ui.Box().Style(
			s.Grow(1),
			s.Height(s.Fill),
			s.MinWidth(0),
			s.MinHeight(0),
			s.Background(s.Palette.Background),
		).Children(func() {
			ui.Dynamic(func() {
				mode := sh.mode.Get()
				activeChat := sh.activeChatTab.Get()
				activeBlank := sh.activeBlankTab.Get()
				insp := sh.inspector.Get()
				ui.Untrack(func() struct{} {
					if activeBlank != "" {
						if mode == ModeSplit && insp != PaneChat {
							sh.renderMainSplit(tokens, func() { sh.renderBlankTabPane(tokens, activeBlank) })
							return struct{}{}
						}
						sh.renderBlankTabPane(tokens, activeBlank)
						return struct{}{}
					}
					if activeChat != "" {
						if mode == ModeSplit && insp != PaneChat {
							sh.renderMainSplit(tokens, func() { sh.renderChatTabPane(tokens, activeChat) })
							return struct{}{}
						}
						sh.renderChatTabPane(tokens, activeChat)
						return struct{}{}
					}
					switch mode {
					case ModeTerminal:
						sh.renderTerminalPane(tokens)
					case ModeEditor:
						sh.renderEditorPane()
					case ModeDiff:
						sh.renderDiffPane()
					default:
						sh.renderMainSplit(tokens, func() { sh.renderTerminalPane(tokens) })
					}
					return struct{}{}
				})
			})
		})
	})
}

func (sh *Shell) renderMainSplit(tokens kit.Tokens, first func()) {
	ui.SplitPercent(
		sh.splitPercent,
		first,
		func() { sh.renderInspectorPane(tokens) },
	).Limits(ui.SplitLimits{
		FirstMin:  240,
		SecondMin: 320,
	}).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
	)
}

func (sh *Shell) renderTitleBar(tokens kit.Tokens) {
	iconSize := kit.IconSizeChrome
	tabIcon := kit.IconSizeControl
	microIcon := kit.IconSizeMicro
	sh.mu.RLock()
	closeLeft := sh.settings.EffectiveTabClosePosition() == config.TabCloseLeft
	hideIndicators := !sh.settings.ShowTabIndicatorsEnabled()
	sh.mu.RUnlock()
	kit.TitleTabBar(kit.TitleTabBarProps{
		Tokens:            tokens,
		Label:             sh.tr.T(i18n.KeyAppName),
		NewTabLabel:       sh.tr.T(i18n.KeyTabsNew),
		CloseButtonOnLeft: closeLeft,
		HideTabIndicators: hideIndicators,
		Tabs:              sh.titleBarTabs,
		ActiveID: func() string {
			_ = sh.activeTabRev.Get()
			if sh.settingsState.IsVisible() {
				return settingsui.TabID
			}
			if blankID := sh.activeBlankTab.Get(); blankID != "" {
				return blankID
			}
			if chatID := sh.activeChatTab.Get(); chatID != "" {
				return chatID
			}
			if sh.workspace == nil {
				return "legacy"
			}
			return sh.workspace.ActiveTabID()
		},
		Leading: func() {
			if sh.wb != nil {
				sh.renderTitleIconAction(tokens, "Toggle Sidebar", func() bool {
					return sh.wb.leftSidebar.IsOpen()
				}, func() {
					sh.newMenuOpen.Set(false)
					sh.ToggleSidebar()
				}, func() {
					ui.Dynamic(func() {
						if sh.wb.leftSidebar.Open.Get() {
							icons.Render(icons.SidebarClose, iconSize)
							return
						}
						icons.Render(icons.Sidebar, iconSize)
					})
				})
			}
		},
		RenderTabIcon: func(tab kit.TabItem) {
			if tab.ID == settingsui.TabID {
				return
			}
			if strings.HasPrefix(tab.ID, blankTabPrefix) {
				icons.Render(icons.Plus, tabIcon)
				return
			}
			if strings.HasPrefix(tab.ID, chatTabPrefix) {
				icons.Render(icons.Agent, tabIcon)
				return
			}
			icons.Render(icons.Terminal, tabIcon)
		},
		RenderNewTab: func() {
			icons.Render(icons.Plus, tabIcon)
		},
		AfterNewTab: func() {
			r := tokens.Ruler
			menuBtn := ui.ButtonBase().Label("New Tab Menu").OnClick(func() {
				next := !sh.newMenuOpen.Peek()
				if next {
					sh.syncNewTabScopeDefault()
				}
				sh.newMenuOpen.Set(next)
			}).Style(s.Dynamic(func() s.Attr {
				return titleBarActionStyle(
					tokens,
					sh.newMenuOpen.Get(),
					s.Width(26),
					s.Height(float32(r.IconButtonSize)),
					s.Justify(s.Center),
				)
			}))
			menuBtn.Children(func() {
				icons.Render(icons.ChevronDown, microIcon)
			})
			ui.PopoverBase(menuBtn, sh.newMenuOpen, func(panel ui.Element) {
				sh.renderNewTabMenuContent(tokens, panel)
			}, ui.Placement{Side: ui.SideBottom, Align: s.Start, Offset: 4})
		},
		RenderCloseTab: func() {
			icons.Render(icons.Close, microIcon)
		},
		OnSelect: func(id string) {
			sh.newMenuOpen.Set(false)
			if id == settingsui.TabID {
				sh.settingsState.Active.Set(true)
				sh.bumpTabs()
				return
			}
			if strings.HasPrefix(id, blankTabPrefix) {
				sh.ActivateBlankTab(id)
				return
			}
			if strings.HasPrefix(id, chatTabPrefix) {
				sh.ActivateChatTab(id)
				return
			}
			sh.settingsState.Active.Set(false)
			sh.activeChatTab.Set("")
			sh.activeBlankTab.Set("")
			_ = sh.SelectTab(id)
		},
		OnClose: func(id string) {
			if id == settingsui.TabID {
				sh.CloseSettings()
				return
			}
			if strings.HasPrefix(id, blankTabPrefix) {
				sh.CloseBlankTab(id)
				return
			}
			if strings.HasPrefix(id, chatTabPrefix) {
				sh.CloseChatTab(id)
				return
			}
			_ = sh.CloseTab(id)
		},
		OnNewTab: func() {
			sh.newMenuOpen.Set(false)
			sh.OpenBlankTab()
		},
		OnMoveTab: sh.MoveTab,
		Trailing: func() {
			if sh.wb != nil {
				sh.renderTitleGitReviewButton(tokens)
			}
			sh.renderTitleIconAction(tokens, "Open Settings", func() bool {
				return sh.settingsState.IsVisible()
			}, func() {
				sh.newMenuOpen.Set(false)
				if sh.SettingsActive() {
					sh.CloseSettings()
					return
				}
				sh.OpenSettings()
			}, func() {
				icons.Render(icons.Settings, iconSize)
			})
		},
	})
}

func titleBarActionStyle(tokens kit.Tokens, active bool, extra ...s.Attr) s.Attr {
	p := tokens.Palette
	r := tokens.Ruler
	bg := s.Transparent
	fg := p.TextSub
	if active {
		bg = kit.Color(p.Surface2)
		fg = p.TextMain
	}
	attrs := make([]s.Attr, 0, len(extra)+11)
	attrs = append(attrs, extra...)
	attrs = append(attrs,
		s.Align(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(s.Transparent),
		s.TextColor(kit.Color(fg)),
		s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
		s.Pressed(s.Background(kit.Color(p.Surface3)), s.Scale(0.95)),
		kit.ButtonPressMotion(),
		kit.FocusRing(tokens),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	)
	return s.Of(attrs...)
}

func (sh *Shell) renderTitleIconAction(
	tokens kit.Tokens,
	label string,
	activeFn func() bool,
	onClick func(),
	content func(),
) {
	btnSize := float32(tokens.Ruler.IconButtonSize)
	ui.ButtonBase().Label(label).OnClick(onClick).Style(s.Dynamic(func() s.Attr {
		active := activeFn != nil && activeFn()
		return titleBarActionStyle(tokens, active, s.Size(btnSize), s.Justify(s.Center))
	})).Children(content)
}

func (sh *Shell) renderTitleGitReviewButton(tokens kit.Tokens) {
	r := tokens.Ruler
	iconSz := kit.IconSizeControl
	ui.ButtonBase().Label("Toggle Git Review").OnClick(func() {
		sh.newMenuOpen.Set(false)
		sh.settingsState.Active.Set(false)
		sh.ToggleGitReview()
	}).Style(s.Dynamic(func() s.Attr {
		active := sh.mode.Get() == ModeSplit && sh.inspector.Get() == PaneReview
		return titleBarActionStyle(tokens, active, s.Height(float32(r.IconButtonSize)), s.Padding(0, 6), s.Gap(2))
	})).Children(func() {
		icons.Render(icons.GitDiff, iconSz)
		ui.Dynamic(func() {
			_ = sh.gitDiffRev.Get()
			_, _, added, deleted := sh.gitDiffSummary()
			ui.Untrack(func() struct{} {
				if added > 0 || deleted > 0 {
					kit.DiffStatsBadge(tokens, added, deleted)
				}
				return struct{}{}
			})
		})
	})
}

func (sh *Shell) renderNewTabMenuPopover(_ kit.Tokens) {
	ui.Show(sh.newMenuOpen.Get, func() {
		ui.ButtonBase().Label("Dismiss menu").OnClick(func() {
			sh.newMenuOpen.Set(false)
		}).Style(
			s.Position(s.Absolute),
			s.Insets(0),
			s.ZIndex(40),
			s.Background(s.Transparent),
		)
	})
}

func (sh *Shell) renderMenuItem(tokens kit.Tokens, iconName, label, shortcut string, onClick func()) {
	p := tokens.Palette
	r := tokens.Ruler
	hoverBg := kit.Color(p.Surface3)
	if p.Raw.IsLight {
		hoverBg = kit.Color(p.Surface2)
	}
	ui.ButtonBase().Label(label).OnClick(func() {
		sh.newMenuOpen.Set(false)
		if onClick != nil {
			onClick()
		}
	}).Style(
		s.Width(s.Fill),
		s.Height(32),
		s.Padding(0, 10),
		s.Gap(10),
		s.Align(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(s.Transparent),
		s.Hover(s.Background(hoverBg)),
		s.Pressed(s.Background(kit.Color(p.Surface3))),
		kit.FocusRing(tokens),
		s.Cursor(s.CursorPointer),
	).Children(func() {
		if iconName != "" {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 15)
			})
		}
		ui.Text(label).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontSize(kit.CompactFontSize(tokens.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)
		if shortcut != "" {
			ui.Text(shortcut).Style(
				kit.MonoMicroAttrs(tokens, shortcut),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoWrap(true),
				s.NoShrink(true),
			)
		}
	})
}

func renderMenuSeparator(tokens kit.Tokens) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(float32(tokens.Ruler.PanelSeparatorWidth)),
		s.Margin(4, 0),
		s.Background(kit.Color(tokens.Palette.Outline)),
	)
}

func (sh *Shell) titleBarTabs() []kit.TabItem {
	_ = sh.tabsRev.Get()
	settingsOpen := sh.settingsState.Open.Get()
	chatEntries := sh.chatTabs.Get()
	var blankEntries []blankTabEntry
	if sh.blankTabs != nil {
		blankEntries = sh.blankTabs.Get()
	}
	projectByID := make(map[string]struct{ name, color string })
	if sh.wb != nil && sh.wb.projectsState != nil && sh.wb.projectsState.Catalog != nil {
		snap := sh.wb.projectsState.Catalog.Get()
		for _, p := range snap.Projects {
			projectByID[p.ID] = struct{ name, color string }{name: p.DisplayName, color: p.BadgeColor}
		}
	}
	groupForProject := func(projectID string) (string, string, string) {
		if projectID == "" {
			return "", "", ""
		}
		if meta, ok := projectByID[projectID]; ok {
			return projectID, meta.name, meta.color
		}
		return projectID, "", ""
	}

	termCount := 1
	var raw []termcontract.TabState
	if sh.workspace != nil {
		raw = sh.workspace.Tabs()
		termCount = len(raw)
	}
	totalTabs := termCount + len(chatEntries) + len(blankEntries)
	if settingsOpen {
		totalTabs++
	}
	canCloseBlank := totalTabs > 1

	byID := make(map[string]kit.TabItem, totalTabs)
	present := make([]string, 0, totalTabs)
	addItem := func(it kit.TabItem) {
		byID[it.ID] = it
		present = append(present, it.ID)
	}

	if sh.workspace == nil {
		addItem(kit.TabItem{
			ID:       "legacy",
			Title:    sh.fallbackTabTitle(0, sh.activeCWD.Peek()),
			Closable: false,
		})
	} else {
		for i, tab := range raw {
			title := strings.TrimSpace(tab.Title)
			if isGenericShellTitle(title) {
				title = sh.fallbackTabTitle(i, tab.CWD)
			}
			var gid, glabel, gcolor string
			if b, ok := sh.terminalTabBinding(tab.ID); ok && b.ProjectID != "" {
				gid, glabel, gcolor = groupForProject(b.ProjectID)
			}
			addItem(kit.TabItem{
				ID:         tab.ID,
				Title:      title,
				Closable:   true,
				GroupID:    gid,
				GroupLabel: glabel,
				GroupColor: gcolor,
			})
		}
	}
	for _, c := range chatEntries {
		gid, glabel, gcolor := groupForProject(c.ProjectID)
		if isBotChatSessionID(c.SessionID) && glabel == "" {
			glabel = sh.botNameForSessionID(c.SessionID)
		}
		addItem(kit.TabItem{
			ID:         c.ID,
			Title:      c.Title,
			Closable:   true,
			GroupID:    gid,
			GroupLabel: glabel,
			GroupColor: gcolor,
		})
	}
	for _, b := range blankEntries {
		gid, glabel, gcolor := groupForProject(b.ProjectID)
		addItem(kit.TabItem{
			ID:         b.ID,
			Title:      b.Title,
			Closable:   canCloseBlank,
			GroupID:    gid,
			GroupLabel: glabel,
			GroupColor: gcolor,
		})
	}

	sh.mu.Lock()
	orderedIDs := sh.syncTabOrderLocked(present, func(id string) string {
		return byID[id].GroupID
	})
	sh.mu.Unlock()

	items := make([]kit.TabItem, 0, len(orderedIDs)+1)
	for _, id := range orderedIDs {
		if it, ok := byID[id]; ok {
			items = append(items, it)
		}
	}
	if settingsOpen {
		items = append(items, kit.TabItem{
			ID:       settingsui.TabID,
			Title:    sh.tr.T(i18n.KeySettingsTitle),
			Closable: true,
		})
	}
	return items
}

func (sh *Shell) fallbackTabTitle(idx int, cwd string) string {
	clean := strings.TrimSpace(cwd)
	if clean == "" {
		clean = strings.TrimSpace(sh.activeCWD.Peek())
	}
	if clean != "" {
		base := filepath.Base(clean)
		if base != "" && base != "." && base != string(filepath.Separator) {
			return base
		}
		return clean
	}
	return fmt.Sprintf("%s %d", sh.tr.T(i18n.KeyTabsUntitled), idx+1)
}

func isGenericShellTitle(title string) bool {
	if title == "" {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(title))
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(low, `\`, "/")))
	switch base {
	case "terminal", "pwsh", "pwsh.exe", "powershell", "powershell.exe",
		"cmd", "cmd.exe", "bash", "zsh", "fish", "sh":
		return true
	}
	return strings.HasPrefix(low, "windows powershell") || strings.HasPrefix(low, "powershell ")
}

func (sh *Shell) renderTerminalPane(tokens kit.Tokens) {
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		sh.renderFindBar(tokens)
		switch {
		case sh.workspace != nil:
			ui.Box().Style(
				s.Grow(1),
				s.Width(s.Fill),
				s.MinHeight(0),
			).Children(func() {
				sh.workspace.View()
			})
		case sh.legacyTerm == nil:
			ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.Padding(12)).Children(func() {
				ui.Text(sh.tr.T(i18n.KeySplitsTerminalUnavailable)).Style(
					s.TextColor(s.Palette.TextMuted),
				)
			})
		default:
			tv := terminal.View(sh.legacyTerm).Style(
				s.Grow(1),
				s.Width(s.Fill),
				s.MinHeight(0),
			)
			sh.focusTerm = func() { tv.Focus() }
			ui.OnCleanup(func() { sh.focusTerm = nil })
		}
		if sh.wb != nil {
			sh.renderToolbelt(tokens)
		}
	})
}

func (sh *Shell) renderInspectorPane(tokens kit.Tokens) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.BorderWidth(0, 0, 0, float32(tokens.Ruler.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(tokens.Palette.Outline)),
	).Children(func() {
		ui.Dynamic(func() {
			pane := sh.inspector.Get()
			ui.Untrack(func() struct{} {
				switch pane {
				case PanePreview:
					if sh.wb != nil {
						sh.renderPreviewPane(tokens)
						return struct{}{}
					}
				case PaneReview:
					if sh.wb != nil {
						sh.renderReviewPane()
						return struct{}{}
					}
				case PaneDeclarative:
					if sh.wb != nil {
						sh.renderDeclarativePane()
						return struct{}{}
					}
				case PaneApprovals:
					if sh.wb != nil {
						sh.renderApprovalsPane(tokens)
						return struct{}{}
					}
				case PaneChat:
					if sh.wb != nil {
						sh.renderSplitChatPane(tokens)
						return struct{}{}
					}
				case PaneBotHome:
					if sh.wb != nil && sh.BotsEnabled() {
						sh.renderBotHomePane(tokens)
						return struct{}{}
					}
				case PaneDiff:
					sh.renderClosableInspector(tokens, sh.inspectorURI, icons.GitDiff, sh.renderDiffPane)
					return struct{}{}
				}
				sh.renderClosableInspector(tokens, sh.inspectorURI, icons.FileCode, sh.renderEditorPane)
				return struct{}{}
			})
		})
	})
}

func (sh *Shell) renderClosableInspector(
	tokens kit.Tokens,
	title, iconName string,
	body func(),
) {
	sh.renderClosableInspectorWithClose(tokens, title, iconName, func() {
		sh.SetMode(ModeTerminal)
	}, body)
}

func (sh *Shell) renderClosableInspectorWithClose(
	tokens kit.Tokens,
	title, iconName string,
	onClose func(),
	body func(),
) {
	iconSize := kit.IconSizeControl
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		kit.PanelHeader(kit.PanelHeaderProps{
			Tokens: tokens,
			Title:  title,
			Leading: func() {
				icons.Render(iconName, iconSize)
			},
			Actions: func() {
				kit.CloseButton(tokens, "Close panel", kit.IconButtonStandard, func() {
					if onClose != nil {
						onClose()
					}
				})
			},
		})
		ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(body)
	})
}

func (sh *Shell) renderEditorPane() {
	editor.View(sh.editorState).Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	)
}

func (sh *Shell) renderDiffPane() {
	editor.DiffView(sh.diffState).Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	)
}

func (sh *Shell) renderCommandPalette(tokens kit.Tokens) {
	kit.CommandPalette(kit.CommandPaletteProps{
		Tokens:      tokens,
		State:       sh.paletteState,
		Label:       sh.tr.T(i18n.KeyPaletteTitle),
		Placeholder: sh.tr.T(i18n.KeyPalettePlaceholder),
		EmptyText:   sh.tr.T(i18n.KeyPaletteNoResults),
		Items:       sh.commandItems,
		OnExecute:   sh.executeCommand,
		OnClose: func() {
			sh.postUI(sh.focusActiveTerminal)
		},
	})
}

func (sh *Shell) shortcutFor(action string) string {
	sh.mu.RLock()
	km := sh.keymap
	sh.mu.RUnlock()
	if km == nil {
		return ""
	}
	if kb, ok := km.BindingFor(action); ok {
		return kb.Chord
	}
	return ""
}

func (sh *Shell) commandItems() []kit.CommandItem {
	items := []kit.CommandItem{
		{
			ID:       config.ActionNewTab,
			Title:    sh.tr.T(i18n.KeyTabsNew),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTabs),
			Shortcut: sh.shortcutFor(config.ActionNewTab),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionCloseTab,
			Title:    sh.tr.T(i18n.KeyTabsClose),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTabs),
			Shortcut: sh.shortcutFor(config.ActionCloseTab),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionUndoCloseTab,
			Title:    sh.tr.T(i18n.KeyTabsUndoClose),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTabs),
			Shortcut: sh.shortcutFor(config.ActionUndoCloseTab),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionSplitV,
			Title:    sh.tr.T(i18n.KeySplitsVertical),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryPanes),
			Shortcut: sh.shortcutFor(config.ActionSplitV),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionSplitH,
			Title:    sh.tr.T(i18n.KeySplitsHorizontal),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryPanes),
			Shortcut: sh.shortcutFor(config.ActionSplitH),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionClosePane,
			Title:    sh.tr.T(i18n.KeySplitsClosePane),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryPanes),
			Shortcut: sh.shortcutFor(config.ActionClosePane),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionFindBar,
			Title:    sh.tr.T(i18n.KeyFindTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTerminal),
			Shortcut: sh.shortcutFor(config.ActionFindBar),
		},
		{
			ID:       "workbench.files",
			Title:    sh.tr.T(i18n.KeyFilesTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryView),
			Keywords: "files sidebar tree explorer",
		},
		{
			ID:       "workbench.projects",
			Title:    sh.tr.T(i18n.KeyProjectsTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryProjects),
			Keywords: "projects sessions resume",
		},
		{
			ID:       "workbench.preview",
			Title:    sh.tr.T(i18n.KeyFilesPreviewTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryView),
			Keywords: "preview file image markdown",
		},
		{
			ID:       "workbench.review",
			Title:    sh.tr.T(i18n.KeyGitReviewTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryGit),
			Keywords: "git review diff worktree",
		},
		{
			ID:       config.ActionSettings,
			Title:    sh.T(i18n.KeyShellOpenSettings),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "settings preferences appearance theme font input 设置 偏好",
			Shortcut: sh.shortcutFor(config.ActionSettings),
		},
		{
			ID:       "chat.new",
			Title:    sh.tr.T(i18n.KeyChatNewTab),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTabs),
			Keywords: "chat native agent conversation 对话 聊天",
		},
		{
			ID:       "chat.split",
			Title:    sh.tr.T(i18n.KeyChatSplitRight),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryPanes),
			Keywords: "chat split right btw 对话 分屏",
		},
		{
			ID:       "chat.toggle_terminal_cover",
			Title:    sh.tr.T(i18n.KeyChatToggleTerminalCover),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTerminal),
			Keywords: "chat terminal cover overlay pty 终端 覆盖",
			Shortcut: "Ctrl+Shift+J",
			Disabled: sh.workspace == nil,
		},
		{
			ID:       "bots.home",
			Title:    sh.tr.T(i18n.KeyBotsHome),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryView),
			Keywords: "bots home assistant plugin 机器人 主页",
			Disabled: !sh.BotsEnabled(),
		},
		{
			ID:       "bots.chief_of_staff",
			Title:    sh.tr.T(i18n.KeyBotsChiefOfStaff),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryView),
			Keywords: "bots chief of staff digest needs you 机器人 总管 简报",
			Disabled: !sh.BotsEnabled(),
		},
		{
			ID:       "ade.approvals",
			Title:    sh.T(i18n.KeyShellAdeApprovalsPanel),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryView),
			Keywords: "ade approvals policy l2 l3 审批",
		},
		{
			ID:       "ade.deactivate_optional",
			Title:    sh.T(i18n.KeyShellAdeDeactivateOptionalModules),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "ade deactivate baseline terminal zero overhead 停用",
		},
		{
			ID:       config.ActionRichInput,
			Title:    sh.tr.T(i18n.KeyToolbeltRichInputTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTerminal),
			Shortcut: sh.shortcutFor(config.ActionRichInput),
		},
		{
			ID:       "theme.campbell",
			Title:    sh.T(i18n.KeyShellThemeWindowsTerminalCampbell),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "theme dark campbell default 主题 深色",
		},
		{
			ID:       "theme.dark",
			Title:    sh.T(i18n.KeyShellThemeDark),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "theme dark 主题 深色",
		},
		{
			ID:       "theme.light",
			Title:    sh.T(i18n.KeyShellThemeLight),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "theme light 主题 浅色",
		},
		{
			ID:       "locale.en",
			Title:    sh.T(i18n.KeyShellLanguageEnglishEn),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "locale language english 语言 英文",
		},
		{
			ID:       "locale.zh-CN",
			Title:    sh.T(i18n.KeyShellLanguageZhCn),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "locale language chinese zh 语言 中文",
		},
		{
			ID:       "project.new_workspace",
			Title:    sh.T(i18n.KeyCommonNewWorkspace),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryProjects),
			Keywords: "workspace worktree project new create 工作区 项目",
			Shortcut: "Ctrl+Shift+N",
		},
		{
			ID:       "project.add",
			Title:    sh.T(i18n.KeyProjectsNewProject),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryProjects),
			Keywords: "project repo folder clone add 项目 仓库",
		},
	}
	if sh.wb != nil && sh.wb.projectsState != nil && sh.wb.projectsState.Catalog != nil {
		snap := sh.wb.projectsState.Catalog.Peek()
		projNames := make(map[string]string, len(snap.Projects))
		for _, p := range snap.Projects {
			projNames[p.ID] = p.DisplayName
		}
		for _, ws := range snap.Workspaces {
			if ws.ArchivedAt != nil && strings.TrimSpace(*ws.ArchivedAt) != "" {
				continue
			}
			pName := projNames[ws.ProjectID]
			wsLabel := firstNonEmptyString(ws.DisplayName, ws.Branch, ws.Path)
			items = append(items, kit.CommandItem{
				ID:       "jump.workspace:" + ws.ProjectID + ":" + ws.ID,
				Title:    pName + " / " + wsLabel,
				Subtitle: sh.T(i18n.KeyShellWorkspace2) + " · " + ws.EnvID,
				Keywords: strings.Join([]string{pName, ws.Branch, ws.DisplayName, ws.Path, ws.EnvID}, " "),
			})
			for _, cs := range ws.ChatSessions {
				items = append(items, kit.CommandItem{
					ID:       "jump.chat:" + ws.ProjectID + ":" + ws.ID + ":" + cs.SessionID,
					Title:    firstNonEmptyString(cs.Title, cs.Agent),
					Subtitle: pName + " / " + wsLabel + " · " + cs.Agent,
					Keywords: strings.Join([]string{pName, wsLabel, cs.Title, cs.Agent, cs.Status}, " "),
				})
			}
		}
	}
	if sh.BotsEnabled() && sh.wb != nil && sh.wb.ade != nil {
		if mod := sh.wb.ade.BotsModule(); mod != nil {
			for _, b := range mod.State.Bots.Peek() {
				items = append(items, kit.CommandItem{
					ID:       "jump.bot:" + b.ID,
					Title:    b.Name,
					Subtitle: sh.T(i18n.KeyBotsTitle) + " · " + b.Agent,
					Keywords: strings.Join([]string{"bot", b.Name, b.Slug, b.Agent, b.Model}, " "),
				})
				for _, ch := range b.Chats {
					if ch.IsDefault || strings.EqualFold(ch.ID, "default") {
						continue
					}
					chatLbl := botsui.FormatBotSessionTitle(sh.Tokens(), ch.Title)
					items = append(items, kit.CommandItem{
						ID:       "jump.bot_chat:" + b.ID + ":" + ch.ID,
						Title:    b.Name + " · " + chatLbl,
						Subtitle: sh.T(i18n.KeyBotsTitle),
						Keywords: strings.Join([]string{"bot", "session", b.Name, ch.Title, chatLbl}, " "),
					})
				}
			}
		}
	}
	return items
}

func (sh *Shell) executeCommand(item kit.CommandItem) {
	ctx := context.Background()
	switch item.ID {
	case config.ActionNewTab:
		sh.settingsState.Active.Set(false)
		_, _ = sh.NewTab(ctx)
	case config.ActionCloseTab:
		sh.closeActiveTabOrSettings()
	case config.ActionUndoCloseTab:
		sh.settingsState.Active.Set(false)
		_, _ = sh.UndoCloseTab(ctx)
	case config.ActionSplitV:
		sh.settingsState.Active.Set(false)
		_, _ = sh.SplitActivePane(ctx, termcontract.SplitHorizontal)
	case config.ActionSplitH:
		sh.settingsState.Active.Set(false)
		_, _ = sh.SplitActivePane(ctx, termcontract.SplitVertical)
	case config.ActionClosePane:
		_ = sh.CloseActivePane()
	case config.ActionFindBar:
		sh.settingsState.Active.Set(false)
		sh.OpenFind()
	case config.ActionSettings:
		sh.OpenSettings()
	case "workbench.files":
		if sh.wb != nil {
			sh.settingsState.Active.Set(false)
			sh.ToggleLeftPane(LeftFiles)
		}
	case "workbench.projects":
		if sh.wb != nil {
			sh.settingsState.Active.Set(false)
			sh.ToggleLeftPane(LeftProjects)
		}
	case "workbench.preview":
		sh.settingsState.Active.Set(false)
		sh.openInspectorPane(PanePreview)
	case "workbench.review":
		sh.settingsState.Active.Set(false)
		sh.ToggleGitReview()
	case "chat.new":
		sh.OpenChatTab("")
	case "chat.split":
		sh.OpenSplitChat("")
	case "chat.toggle_terminal_cover":
		sh.ToggleTerminalChatCover()
	case "bots.home":
		sh.OpenBotHomePane("")
	case "bots.chief_of_staff":
		sh.OpenChiefOfStaffPane()
	case "ade.approvals":
		sh.settingsState.Active.Set(false)
		sh.OpenApprovalsPane()
	case "ade.deactivate_optional":
		_ = sh.DeactivateAllOptional(ctx)
		sh.postUI(sh.focusActiveTerminal)
	case config.ActionRichInput:
		if sh.wb != nil {
			sh.wb.toolbeltState.ToggleRichInput()
		}
	case "theme.campbell":
		_ = sh.SetTheme(config.ThemeRef{ID: theme.CampbellThemeID})
		sh.postUI(sh.focusActiveTerminal)
	case "theme.dark":
		_ = sh.SetTheme(config.ThemeRef{ID: theme.DarkThemeID})
		sh.postUI(sh.focusActiveTerminal)
	case "theme.light":
		_ = sh.SetTheme(config.ThemeRef{ID: theme.LightThemeID})
		sh.postUI(sh.focusActiveTerminal)
	case "locale.en":
		sh.SetLocale(config.LocaleEN)
		sh.postUI(sh.focusActiveTerminal)
	case "locale.zh-CN":
		sh.SetLocale(config.LocaleZhCN)
		sh.postUI(sh.focusActiveTerminal)
	case "project.new_workspace":
		sh.OpenNewWorkspaceDialog("", "")
	case "project.add":
		sh.OpenAddProjectDialog("", "", "")
	default:
		if rest, ok := strings.CutPrefix(item.ID, "jump.workspace:"); ok {
			if pid, wid, split := strings.Cut(rest, ":"); split {
				sh.activateProjectWorkspace(pid, wid)
			}
		} else if rest, ok := strings.CutPrefix(item.ID, "jump.chat:"); ok {
			parts := strings.SplitN(rest, ":", 3)
			if len(parts) == 3 {
				sh.activateWorkspaceChatSession(parts[0], parts[1], parts[2])
			}
		} else if botID, ok := strings.CutPrefix(item.ID, "jump.bot:"); ok {
			sh.SelectBotFromUI(botID)
		} else if rest, ok := strings.CutPrefix(item.ID, "jump.bot_chat:"); ok {
			if botID, chatID, split := strings.Cut(rest, ":"); split {
				sh.OpenBotChatTab(botID, chatID, "", true)
			}
		}
	}
}

const defaultEditorSample = `package desktop

// NeoWarp ADE P1a native desktop shell.
const (
	TitleBarHeight    = 34
	TerminalScrollMiB = 4
)
`

const defaultDiffOldSample = `package desktop

// Legacy baseline configuration.
const (
	TitleBarHeight    = 32
	TerminalScrollMiB = 10
	ImageLimit        = 0
)
`

const defaultDiffNewSample = `package desktop

// NeoWarp ADE P1a native verification baseline.
const (
	TitleBarHeight    = 34
	TerminalScrollMiB = 4
	ImageLimit        = -1
)
`

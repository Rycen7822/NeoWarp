package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/egoist/mygo/ui"
)

func init() {
	registerTarget("shell_remount", newShellRemountTarget)
	registerTarget("shell_scroll_focus", newShellScrollFocusTarget)
}

type shellRemountAction struct {
	Op      string `json:"op"`
	Section string `json:"section,omitempty"`
	ThemeID string `json:"themeId,omitempty"`
	Locale  string `json:"locale,omitempty"`
	Enabled bool   `json:"enabled,omitempty"`
	Title   string `json:"title,omitempty"`
}

type shellRemountReply struct {
	OK               bool   `json:"ok"`
	Error            string `json:"error,omitempty"`
	DiskMatchesLive  bool   `json:"diskMatchesLive"`
	DiskMismatchNote string `json:"diskMismatchNote,omitempty"`
}

type shellRemountSnap struct {
	SettingsActive     bool `json:"settingsActive"`
	BotsEnabled        bool `json:"botsEnabled"`
	TermTabCount       int  `json:"termTabCount"`
	ActivePaneCount    int  `json:"activePaneCount"`
	ChatTabCount       int  `json:"chatTabCount"`
	HasSplitChat       bool `json:"hasSplitChat"`
	HasTermCover       bool `json:"hasTermCover"`
	BasicModeClean     bool `json:"basicModeClean"`
	UntrackedCount     int  `json:"untrackedCount"`
	OwnedWritesCount   int  `json:"ownedWritesCount"`
	StaticEffectsCount int  `json:"staticEffectsCount"`
	ChatCtxMounted     bool `json:"chatCtxMounted"`
}

type shellRemountTarget struct {
	mu      sync.Mutex
	dir     string
	ownDir  bool
	bugMode string
	store   *config.FileStore
	shell   *desktop.Shell
	tester  *ui.Tester
}

func newShellRemountTarget(_ context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	termDir := filepath.Join(dir, "ws")
	if err := os.MkdirAll(termDir, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	store, err := config.NewFileStore(dir)
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	sh, err := desktop.NewShell(desktop.ShellConfig{
		AppVersion:  "tear-shell-remount",
		DataDir:     dir,
		ConfigStore: store,
		TerminalDir: termDir,
		InitialMode: desktop.ModeTerminal,
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newNoopPipeConn(), nil
		},
	})
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	uiThreadMu.Lock()
	tt := ui.NewTester(sh.View, 1440, 860)
	tt.Frame()
	uiThreadMu.Unlock()
	return &shellRemountTarget{
		dir:     dir,
		ownDir:  ownDir,
		bugMode: req.Bug,
		store:   store,
		shell:   sh,
		tester:  tt,
	}, nil
}

func (t *shellRemountTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	var a shellRemountAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}

	switch a.Op {
	case "open_settings":
		t.shell.OpenSettings()
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "close_settings":
		t.shell.CloseSettings()
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "select_section":
		if err := t.tester.Click(a.Section); err != nil {
			return shellRemountReply{OK: false, Error: "click section " + a.Section + ": " + err.Error()}, nil
		}
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "scroll_settings":
		t.tester.Scroll(ui.Point{X: 800, Y: 400}, 0, 420)
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "set_theme":
		if err := t.shell.SetTheme(config.ThemeRef{ID: a.ThemeID}); err != nil {
			return shellRemountReply{OK: false, Error: err.Error()}, nil
		}
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "set_locale":
		t.shell.SetLocale(config.Locale(a.Locale))
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "set_bots_enabled":
		if err := t.shell.SetBotsEnabled(a.Enabled); err != nil {
			return shellRemountReply{OK: false, Error: err.Error()}, nil
		}
		if a.Enabled {
			t.shell.OpenLeftPane(desktop.LeftBots)
		}
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "open_tab":
		if _, err := t.shell.NewTab(ctx); err != nil {
			return shellRemountReply{OK: false, Error: err.Error()}, nil
		}
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "close_active_tab":
		tabs := t.shell.Workspace().Tabs()
		if len(tabs) > 1 {
			if err := t.shell.CloseTab(t.shell.Workspace().ActiveTabID()); err != nil {
				return shellRemountReply{OK: false, Error: err.Error()}, nil
			}
			t.tester.Frame()
		}
		return t.makeReply(ctx, true, ""), nil

	case "undo_close_tab":
		_, _ = t.shell.UndoCloseTab(ctx)
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "split_pane":
		if _, err := t.shell.SplitActivePane(ctx, termcontract.SplitVertical); err != nil {
			return shellRemountReply{OK: false, Error: err.Error()}, nil
		}
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "close_pane":
		_ = t.shell.CloseActivePane()
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "open_chat_tab":
		title := a.Title
		if title == "" {
			title = "Audit Chat"
		}
		_ = t.shell.OpenChatTab(title)
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "close_chat_tab":
		ids := t.shell.ChatTabIDs()
		if len(ids) > 0 {
			if t.bugMode != "leak_chat_tab" {
				t.shell.CloseChatTab(ids[len(ids)-1])
			}
			t.tester.Frame()
		}
		return t.makeReply(ctx, true, ""), nil

	case "open_split_chat":
		t.shell.OpenSplitChat("Split Chat")
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "close_split_chat":
		t.shell.CloseSplitChat()
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	case "toggle_term_cover":
		t.shell.ToggleTerminalChatCover()
		t.tester.Frame()
		return t.makeReply(ctx, true, ""), nil

	default:
		return nil, fmt.Errorf("unknown shell_remount op %q", a.Op)
	}
}

func (t *shellRemountTarget) makeReply(ctx context.Context, ok bool, errText string) shellRemountReply {
	live := t.shell.Settings()
	diskOK := true
	mismatch := ""
	loaded, err := t.store.Load(ctx)
	if err != nil {
		diskOK = false
		mismatch = err.Error()
	} else if loaded.Theme.ID != live.Theme.ID ||
		loaded.Locale != live.Locale ||
		loaded.EffectiveUIZoom() != live.EffectiveUIZoom() ||
		loaded.OpenWindowsAtCustomSize != live.OpenWindowsAtCustomSize ||
		loaded.BotsEnabled != live.BotsEnabled {
		diskOK = false
		mismatch = fmt.Sprintf(
			"disk(theme=%s locale=%s zoom=%d custom=%v bots=%v) != live(theme=%s locale=%s zoom=%d custom=%v bots=%v)",
			loaded.Theme.ID, loaded.Locale, loaded.EffectiveUIZoom(), loaded.OpenWindowsAtCustomSize, loaded.BotsEnabled,
			live.Theme.ID, live.Locale, live.EffectiveUIZoom(), live.OpenWindowsAtCustomSize, live.BotsEnabled,
		)
	}
	return shellRemountReply{
		OK:               ok,
		Error:            errText,
		DiskMatchesLive:  diskOK,
		DiskMismatchNote: mismatch,
	}
}

func (t *shellRemountTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.tester.Frame()
	diag := t.shell.ADEDiagnostics()
	panes := 0
	if tab, okTab := t.shell.Workspace().Manager().Tab(t.shell.Workspace().ActiveTabID()); okTab {
		panes = countPaneLeaves(tab.Root)
	}
	chatMounted := false
	if id := t.shell.ActiveChatTabID(); id != "" {
		if sess := t.shell.ChatSessionForTab(id); sess != nil {
			chatMounted = sess.HasMountedContext()
		}
	} else if sess := t.shell.SplitChatSession(); sess != nil {
		chatMounted = sess.HasMountedContext()
	}
	hasAnyCover := false
	for _, tab := range t.shell.Workspace().Tabs() {
		for _, pid := range collectPaneLeaves(tab.Root) {
			if t.shell.HasTerminalChatCover(pid) {
				hasAnyCover = true
				break
			}
		}
		if hasAnyCover {
			break
		}
	}
	return shellRemountSnap{
		SettingsActive:     t.shell.SettingsActive(),
		BotsEnabled:        t.shell.BotsEnabled(),
		TermTabCount:       len(t.shell.Workspace().Tabs()),
		ActivePaneCount:    panes,
		ChatTabCount:       len(t.shell.ChatTabIDs()),
		HasSplitChat:       t.shell.SplitChatSession() != nil,
		HasTermCover:       hasAnyCover,
		BasicModeClean:     diag.BasicModeClean,
		UntrackedCount:     len(t.tester.Untracked()),
		OwnedWritesCount:   len(t.tester.OwnedWrites()),
		StaticEffectsCount: len(t.tester.StaticEffects()),
		ChatCtxMounted:     chatMounted,
	}, nil
}

func (t *shellRemountTarget) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	if t.shell != nil {
		_ = t.shell.Close()
		t.shell = nil
	}
	uiThreadMu.Unlock()
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}

func collectPaneLeaves(n *termcontract.PaneNode) []string {
	if n == nil {
		return nil
	}
	if n.First == nil && n.Second == nil {
		if n.ID != "" {
			return []string{n.ID}
		}
		return nil
	}
	out := collectPaneLeaves(n.First)
	out = append(out, collectPaneLeaves(n.Second)...)
	return out
}

func countPaneLeaves(n *termcontract.PaneNode) int {
	if n == nil {
		return 0
	}
	if n.First == nil && n.Second == nil {
		return 1
	}
	return countPaneLeaves(n.First) + countPaneLeaves(n.Second)
}

type shellScrollFocusAction struct {
	Op      string `json:"op"`
	ThemeID string `json:"themeId,omitempty"`
	Locale  string `json:"locale,omitempty"`
	Enabled bool   `json:"enabled,omitempty"`
}

type shellScrollFocusReply struct {
	OK                 bool    `json:"ok"`
	Error              string  `json:"error,omitempty"`
	CustomToggleY      float32 `json:"customToggleY"`
	WarpFocusedTyped   bool    `json:"warpFocusedTyped"`
	UntrackedCount     int     `json:"untrackedCount"`
	OwnedWritesCount   int     `json:"ownedWritesCount"`
	StaticEffectsCount int     `json:"staticEffectsCount"`
}

type shellScrollFocusSnap struct {
	SettingsActive     bool    `json:"settingsActive"`
	CustomToggleY      float32 `json:"customToggleY"`
	UntrackedCount     int     `json:"untrackedCount"`
	OwnedWritesCount   int     `json:"ownedWritesCount"`
	StaticEffectsCount int     `json:"staticEffectsCount"`
}

type shellScrollFocusTarget struct {
	mu      sync.Mutex
	dir     string
	ownDir  bool
	bugMode string
	shell   *desktop.Shell
	tester  *ui.Tester
}

func newShellScrollFocusTarget(_ context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	termDir := filepath.Join(dir, "ws")
	if err := os.MkdirAll(termDir, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	st := config.DefaultSettings()
	st.InputMode = config.InputModeWarp
	sh, err := desktop.NewShell(desktop.ShellConfig{
		AppVersion:  "tear-scroll-focus",
		DataDir:     dir,
		TerminalDir: termDir,
		Settings:    &st,
		InitialMode: desktop.ModeTerminal,
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newNoopPipeConn(), nil
		},
	})
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	uiThreadMu.Lock()
	tt := ui.NewTester(sh.View, 1440, 860)
	tt.Frame()
	uiThreadMu.Unlock()
	return &shellScrollFocusTarget{
		dir:     dir,
		ownDir:  ownDir,
		bugMode: req.Bug,
		shell:   sh,
		tester:  tt,
	}, nil
}

func (t *shellScrollFocusTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	var a shellScrollFocusAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}

	switch a.Op {
	case "open_settings_and_scroll":
		t.shell.OpenSettings()
		t.tester.Frame()
		if y := t.customToggleY(); y < 0 || y > 480 {
			t.tester.Scroll(ui.Point{X: 800, Y: 400}, 0, 420)
			t.tester.Frame()
		}
		return t.makeReply(true, "", false), nil

	case "click_custom_size_toggle":
		if err := t.tester.Click("Open new windows with custom size"); err != nil {
			return shellScrollFocusReply{OK: false, Error: "click toggle: " + err.Error()}, nil
		}
		t.tester.Frame()
		return t.makeReply(true, "", false), nil

	case "set_theme":
		if err := t.shell.SetTheme(config.ThemeRef{ID: a.ThemeID}); err != nil {
			return shellScrollFocusReply{OK: false, Error: err.Error()}, nil
		}
		t.tester.Frame()
		return t.makeReply(true, "", false), nil

	case "set_locale":
		t.shell.SetLocale(config.Locale(a.Locale))
		t.tester.Frame()
		return t.makeReply(true, "", false), nil

	case "set_bots_enabled":
		if err := t.shell.SetBotsEnabled(a.Enabled); err != nil {
			return shellScrollFocusReply{OK: false, Error: err.Error()}, nil
		}
		t.tester.Frame()
		return t.makeReply(true, "", false), nil

	case "close_settings_and_check_warp_focus":
		t.shell.CloseSettings()
		t.tester.Frame()
		paneID := t.shell.Workspace().ActivePaneID()
		ed := t.shell.Workspace().PaneInputEditor(paneID)
		if ed == nil {
			return shellScrollFocusReply{OK: false, Error: "pane input editor nil"}, nil
		}
		_ = t.shell.SetTheme(config.ThemeRef{ID: "dark"})
		t.tester.Frame()
		ed.Buffer.Set("")
		if t.bugMode == "skip_focus" {
			return t.makeReply(true, "", false), nil
		}
		t.shell.Workspace().FocusActivePane()
		t.tester.Frame()
		t.tester.Type("focus_ok")
		t.tester.Frame()
		typed := ed.Buffer.String() == "focus_ok"
		return t.makeReply(true, "", typed), nil

	default:
		return nil, fmt.Errorf("unknown shell_scroll_focus op %q", a.Op)
	}
}

func (t *shellScrollFocusTarget) customToggleY() float32 {
	if rect, ok := t.tester.Find("Open new windows with custom size"); ok {
		return rect.Y
	}
	return -1
}

func (t *shellScrollFocusTarget) makeReply(ok bool, errText string, warpTyped bool) shellScrollFocusReply {
	return shellScrollFocusReply{
		OK:                 ok,
		Error:              errText,
		CustomToggleY:      t.customToggleY(),
		WarpFocusedTyped:   warpTyped,
		UntrackedCount:     len(t.tester.Untracked()),
		OwnedWritesCount:   len(t.tester.OwnedWrites()),
		StaticEffectsCount: len(t.tester.StaticEffects()),
	}
}

func (t *shellScrollFocusTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.tester.Frame()
	return shellScrollFocusSnap{
		SettingsActive:     t.shell.SettingsActive(),
		CustomToggleY:      t.customToggleY(),
		UntrackedCount:     len(t.tester.Untracked()),
		OwnedWritesCount:   len(t.tester.OwnedWrites()),
		StaticEffectsCount: len(t.tester.StaticEffects()),
	}, nil
}

func (t *shellScrollFocusTarget) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	if t.shell != nil {
		_ = t.shell.Close()
		t.shell = nil
	}
	uiThreadMu.Unlock()
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}

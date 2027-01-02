package desktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/core/domain"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	wscontract "github.com/Rycen7822/NeoWarp/core/workspace"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	swarmui "github.com/Rycen7822/NeoWarp/desktop/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/files"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/preview"
	"github.com/Rycen7822/NeoWarp/desktop/review"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/desktop/toolbelt"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/diag"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/sxs"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

type pipeConn struct {
	mu      sync.Mutex
	written bytes.Buffer
	closed  chan struct{}
}

func newPipeConn() *pipeConn {
	return &pipeConn{closed: make(chan struct{})}
}

func (p *pipeConn) Read([]byte) (int, error) {
	<-p.closed
	return 0, io.EOF
}

func (p *pipeConn) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.written.Write(b)
}

func (p *pipeConn) Close() error {
	select {
	case <-p.closed:
	default:
		close(p.closed)
	}
	return nil
}

func pipeConnFactory(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
	return newPipeConn(), nil
}

func loadGhosttyForTest(t *testing.T) {
	t.Helper()
	if err := terminal.Load(); err != nil {
		t.Fatalf("terminal.Load failed (set MYGO_GHOSTTY_VT): %v", err)
	}
}

func TestDefaultTerminalOptionsAndCampbellTheme(t *testing.T) {
	pal := theme.Campbell().Palette()
	opts := DefaultTerminalOptions(nil, nil)
	if opts.Scrollback != 4*1024*1024 {
		t.Fatalf("Scrollback = %d, want %d (4 MiB)", opts.Scrollback, 4*1024*1024)
	}
	if opts.ImageLimit != -1 {
		t.Fatalf("ImageLimit = %d, want -1", opts.ImageLimit)
	}
	if opts.InputQueueLimit != termcontract.DefaultInputQueueBytes {
		t.Fatalf("InputQueueLimit = %d, want %d", opts.InputQueueLimit, termcontract.DefaultInputQueueBytes)
	}
	if opts.Theme == nil {
		t.Fatal("DefaultTerminalOptions().Theme is nil")
	}
	if opts.Theme.Background != theme.ToStyleColor(pal.Raw.Background.Solid()) {
		t.Fatalf("terminal background mismatch: got %+v", opts.Theme.Background)
	}
	if opts.Theme.Foreground != theme.ToStyleColor(pal.Raw.Foreground.Solid()) {
		t.Fatalf("terminal foreground mismatch: got %+v", opts.Theme.Foreground)
	}

	uiTheme := theme.ToUITheme(pal)
	if uiTheme.Background != theme.ToStyleColor(pal.Raw.Background.Solid()) ||
		uiTheme.Text != theme.ToStyleColor(pal.TextMain) ||
		uiTheme.Accent != theme.ToStyleColor(pal.Raw.Accent.Solid()) {
		t.Fatalf("ToUITheme mismatch: bg=%+v fg=%+v accent=%+v",
			uiTheme.Background, uiTheme.Text, uiTheme.Accent)
	}

	edTheme := theme.ToEditorTheme(pal, uiTheme)
	if edTheme.Background != theme.ToStyleColor(pal.Raw.Background.Solid()) ||
		edTheme.Cursor != theme.ToStyleColor(pal.Raw.EffectiveCursor().Solid()) {
		t.Fatalf("ToEditorTheme mismatch: bg=%+v cursor=%+v", edTheme.Background, edTheme.Cursor)
	}
}

func TestNoHardcodedRGBHexInDesktopShell(t *testing.T) {
	hexRe := regexp.MustCompile(`#[0-9A-Fa-f]{6}\b`)
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read internal/desktop dir: %v", err)
	}
	scanned := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if m := hexRe.Find(data); m != nil {
			t.Fatalf("%s contains hardcoded RGB hex literal %q; must derive via internal/desktop/theme", name, m)
		}
	}
	if scanned == 0 {
		t.Fatal("expected at least one non-test .go file in internal/desktop")
	}
}

func TestMainWindowOptionsNativeOnly(t *testing.T) {
	loadGhosttyForTest(t)
	sh, err := NewShell(ShellConfig{ConnFactory: pipeConnFactory})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	opts, err := MainWindowOptions(sh)
	if err != nil {
		t.Fatalf("MainWindowOptions: %v", err)
	}
	if opts.Content == nil {
		t.Fatal("WindowOptions.Content is nil; must strictly use ui.View(...)")
	}
	if opts.URL != "" {
		t.Fatalf("WindowOptions must not set URL (%q)", opts.URL)
	}
	if opts.TitleBarStyle != mygo.TitleBarHidden {
		t.Fatalf("TitleBarStyle = %v, want TitleBarHidden", opts.TitleBarStyle)
	}
	if opts.TitleBarHeight != TitleBarHeight {
		t.Fatalf("TitleBarHeight = %d, want %d", opts.TitleBarHeight, TitleBarHeight)
	}
}

func TestShellRust020ChromeAndSettingsTab(t *testing.T) {
	loadGhosttyForTest(t)
	if err := RegisterBundledFonts(); err != nil {
		t.Fatalf("RegisterBundledFonts: %v", err)
	}
	hasHack := false
	for _, fam := range ui.FontFamilies() {
		if fam.Registered && strings.EqualFold(fam.Name, "Hack") {
			hasHack = true
			break
		}
	}
	if !hasHack {
		t.Fatal("expected bundled Hack font family to be registered with MyGo")
	}

	sh, err := NewShell(ShellConfig{
		ConnFactory: pipeConnFactory,
		TerminalDir: t.TempDir(),
		EditorText:  "package demo\nfunc hello() {}\n",
		DiffOld:     "alpha\nbeta\ngamma\n",
		DiffNew:     "alpha\nbeta-changed\ngamma\n",
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 800)
	tt.Frame()

	if sh.Mode() != ModeTerminal {
		t.Fatalf("initial mode = %q, want %q", sh.Mode(), ModeTerminal)
	}
	if sh.LeftSidebarState().IsOpen() {
		t.Fatal("left sidebar should default closed on clean launch")
	}
	for _, forbidden := range []string{
		"View Split", "View Terminal", "View Editor", "View Diff",
		"Find in Terminal", "Command Palette", "Toggle Files", "Toggle Projects",
	} {
		if _, ok := tt.Find(forbidden); ok {
			t.Fatalf("titlebar must not contain debug button %q", forbidden)
		}
	}

	cols, rows := sh.Terminal().Size()
	zoom := float64(sh.Settings().UIZoomFactor())
	effWidth := 1280.0 / zoom
	t.Logf("terminal grid (1280x800 @ %.0f%%, Hack 16px): cols=%d rows=%d estCellW=%.2fpx",
		zoom*100, cols, rows, effWidth/float64(max(cols, 1)))
	if minCols := int(110.0 / zoom); cols < minCols {
		t.Fatalf("monospace cols=%d on %.0fpx effective width is too narrow (estCellW=%.2fpx); font fallback bug?",
			cols, effWidth, effWidth/float64(max(cols, 1)))
	}

	if err := tt.Click("Toggle Sidebar"); err != nil {
		t.Fatalf("click Toggle Sidebar: %v", err)
	}
	tt.Frame()
	if !sh.LeftSidebarState().IsOpen() {
		t.Fatal("expected Toggle Sidebar to open left sidebar")
	}
	if err := tt.Click("Close sidebar"); err != nil {
		t.Fatalf("click Close sidebar: %v", err)
	}
	tt.Frame()
	if sh.LeftSidebarState().IsOpen() {
		t.Fatal("expected Close sidebar to collapse left sidebar")
	}

	if err := tt.Click("New Tab Menu"); err != nil {
		t.Fatalf("click New Tab Menu: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("New tab menu"); !ok {
		t.Fatal("expected New tab menu popover to open")
	}
	if err := tt.Click("Dismiss menu"); err != nil {
		t.Fatalf("click Dismiss menu: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Open Settings"); err != nil {
		t.Fatalf("click Open Settings: %v", err)
	}
	tt.Frame()
	if !sh.SettingsOpen() || !sh.SettingsActive() {
		t.Fatal("expected Settings tab open and active")
	}
	if !tt.HasText("Interface language") {
		t.Fatal("expected Appearance settings content to render")
	}
	if err := tt.Click("Close Settings"); err != nil {
		t.Fatalf("click Close Settings: %v", err)
	}
	tt.Frame()
	if sh.SettingsOpen() || sh.SettingsActive() {
		t.Fatal("expected Settings tab closed")
	}

	sh.SetInspector(PaneDiff)
	sh.SetMode(ModeSplit)
	tt.Frame()
	if sh.Inspector() != PaneDiff || sh.Mode() != ModeSplit {
		t.Fatalf("inspector=%q mode=%q, want diff/split", sh.Inspector(), sh.Mode())
	}
	if hs := sh.DiffState().Hunks(); len(hs) != 1 {
		t.Fatalf("DiffState().Hunks() = %+v, want 1 hunk", hs)
	}

	assertReactiveClean(t, tt)
}

func TestShellFindBarTerminalSearchLifecycle(t *testing.T) {
	loadGhosttyForTest(t)
	sh, err := NewShell(ShellConfig{
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1200, 560)
	tt.Frame()

	var out strings.Builder
	out.WriteString("first NEEDLE line\r\n")
	for range 30 {
		out.WriteString("filler output row\r\n")
	}
	out.WriteString("second needle line\r\n")
	out.WriteString("third Needle prompt\r\n")
	sh.Terminal().Feed([]byte(out.String()))
	tt.Frame()

	if err := tt.Focus("Terminal"); err != nil {
		t.Fatalf("focus Terminal: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !sh.FindOpen() {
		t.Fatal("FindBar did not open on Cmd/Ctrl+F")
	}

	tt.Type("needle")
	for range 40 {
		tt.Frame()
		st := sh.Terminal().SearchStatus()
		if !st.Searching && st.Total == 3 && st.Selected > 0 {
			break
		}
	}
	tt.Frame()

	st := sh.Terminal().SearchStatus()
	if st.Text != "needle" || st.Total != 3 || st.Selected != 1 {
		t.Fatalf("initial search status = %+v, want Text=needle Total=3 Selected=1", st)
	}
	if !tt.HasText("1/3") {
		t.Fatalf("kit.FindBar tabular status missing '1/3'; texts=%v", tt.Texts())
	}

	if err := tt.Click(sh.tr.T(i18n.KeyFindNext)); err != nil {
		t.Fatalf("click Next: %v", err)
	}
	tt.Frame()
	if got := sh.Terminal().SearchStatus().Selected; got != 2 {
		t.Fatalf("after Next, Selected = %d, want 2", got)
	}
	if !tt.HasText("2/3") {
		t.Fatalf("kit.FindBar status missing '2/3'; texts=%v", tt.Texts())
	}

	if err := tt.Click(sh.tr.T(i18n.KeyFindPrevious)); err != nil {
		t.Fatalf("click Prev: %v", err)
	}
	tt.Frame()
	if got := sh.Terminal().SearchStatus().Selected; got != 1 {
		t.Fatalf("after Prev, Selected = %d, want 1", got)
	}

	queryLabel := sh.tr.T(i18n.KeyFindTitle) + " query"
	if err := tt.Focus(queryLabel); err != nil {
		t.Fatalf("focus Find input %q: %v", queryLabel, err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := sh.Terminal().SearchStatus().Selected; got != 2 {
		t.Fatalf("after Enter, Selected = %d, want 2", got)
	}
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Frame()
	if got := sh.Terminal().SearchStatus().Selected; got != 1 {
		t.Fatalf("after Shift+Enter, Selected = %d, want 1", got)
	}
	tt.Key(0, ui.KeyF3)
	tt.Frame()
	if got := sh.Terminal().SearchStatus().Selected; got != 2 {
		t.Fatalf("after F3, Selected = %d, want 2", got)
	}
	tt.Key(ui.Shift, ui.KeyF3)
	tt.Frame()
	if got := sh.Terminal().SearchStatus().Selected; got != 1 {
		t.Fatalf("after Shift+F3, Selected = %d, want 1", got)
	}

	sh.SetFindQuery("definitely-not-present-token")
	for range 20 {
		tt.Frame()
		if !sh.Terminal().SearchStatus().Searching {
			break
		}
	}
	tt.Frame()
	if !tt.HasText("0/0") {
		t.Fatalf("kit.FindBar missing '0/0' indicator; texts=%v", tt.Texts())
	}

	if err := tt.Focus(queryLabel); err != nil {
		t.Fatalf("refocus Find input: %v", err)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if sh.FindOpen() {
		t.Fatal("FindBar remained open after Escape")
	}
	if endSt := sh.Terminal().SearchStatus(); endSt != (terminal.SearchStatus{}) {
		t.Fatalf("after CloseFind, SearchStatus = %+v, want zero value", endSt)
	}

	sh.OpenFind()
	tt.Frame()
	if !sh.FindOpen() {
		t.Fatal("FindBar did not reopen via OpenFind")
	}
	if err := tt.Click(sh.tr.T(i18n.KeyFindClose)); err != nil {
		t.Fatalf("click Close button: %v", err)
	}
	tt.Frame()
	if sh.FindOpen() {
		t.Fatal("FindBar remained open after Close button")
	}

	assertReactiveClean(t, tt)
}

func TestShellP1aTabsSplitsPaletteThemeLocaleConfigAndDiag(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()
	dataDir := t.TempDir()

	store, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	reporter, err := diag.NewFileReporter(dataDir, diag.WithAppVersion("1.0.0-test"))
	if err != nil {
		t.Fatalf("NewFileReporter: %v", err)
	}

	sh, err := NewShell(ShellConfig{
		AppVersion:    "1.0.0-test",
		DataDir:       dataDir,
		ConfigStore:   store,
		CrashReporter: reporter,
		ConnFactory:   pipeConnFactory,
		InitialMode:   ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}

	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()

	tab2, err := sh.NewTab(ctx)
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	tt.Frame()
	if got := len(sh.Workspace().Tabs()); got != 2 {
		t.Fatalf("tabs count = %d, want 2", got)
	}
	if _, err := sh.SplitActivePane(ctx, termcontract.SplitVertical); err != nil {
		t.Fatalf("SplitActivePane: %v", err)
	}
	tt.Frame()
	if err := sh.CloseTab(tab2.ID); err != nil {
		t.Fatalf("CloseTab: %v", err)
	}
	tt.Frame()
	if got := len(sh.Workspace().Tabs()); got != 1 {
		t.Fatalf("tabs after close = %d, want 1", got)
	}
	if _, err := sh.UndoCloseTab(ctx); err != nil {
		t.Fatalf("UndoCloseTab: %v", err)
	}
	tt.Frame()
	if got := len(sh.Workspace().Tabs()); got != 2 {
		t.Fatalf("tabs after undo-close = %d, want 2", got)
	}

	sh.OpenCommandPalette()
	tt.Frame()
	if !sh.CommandPaletteOpen() {
		t.Fatal("CommandPalette did not open")
	}
	sh.CloseCommandPalette()
	tt.Frame()

	if err := sh.SetTheme(config.ThemeRef{ID: theme.LightThemeID}); err != nil {
		t.Fatalf("SetTheme(light): %v", err)
	}
	sh.SetLocale(config.LocaleZhCN)
	tt.Frame()
	if !sh.Tokens().Palette.Raw.IsLight {
		t.Fatal("expected Light theme after SetTheme(light)")
	}
	if got := sh.Translator().Locale(); got != config.LocaleZhCN {
		t.Fatalf("locale = %q, want %q", got, config.LocaleZhCN)
	}

	sshSpec, err := sh.PrepareLaunchSpec(ctx, termcontract.SessionLaunchSpec{
		SSH: &termcontract.SSHSpec{Host: "prod.example.com", User: "alice", Port: 2222},
	})
	if err != nil {
		t.Fatalf("PrepareLaunchSpec(SSH): %v", err)
	}
	if len(sshSpec.Command) < 4 || sshSpec.Command[0] != "ssh" {
		t.Fatalf("unexpected SSH argv: %v", sshSpec.Command)
	}

	wslSpec, err := sh.PrepareLaunchSpec(ctx, termcontract.SessionLaunchSpec{
		Host:             termcontract.HostWSL,
		WSLDistro:        "Ubuntu-24.04",
		Shell:            termcontract.ShellZsh,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("PrepareLaunchSpec(WSL): %v", err)
	}
	if len(wslSpec.Command) == 0 || wslSpec.Command[0] != "wsl.exe" {
		t.Fatalf("unexpected WSL argv: %v", wslSpec.Command)
	}

	assertReactiveClean(t, tt)

	if err := sh.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	sh2, err := NewShell(ShellConfig{
		DataDir:       dataDir,
		ConfigStore:   store,
		CrashReporter: reporter,
		ConnFactory:   pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("reopen NewShell: %v", err)
	}
	defer func() { _ = sh2.Close() }()

	if sh2.Settings().Theme.ID != theme.LightThemeID || sh2.Settings().Locale != config.LocaleZhCN {
		t.Fatalf("reopened settings = %+v, want light + zh-CN", sh2.Settings())
	}
	if got := len(sh2.Workspace().Tabs()); got != 2 {
		t.Fatalf("restored tabs = %d, want 2", got)
	}
	if got := sh2.Workspace().CreatedTerminalCount(); got != 1 {
		t.Fatalf("CreatedTerminalCount = %d, want 1 (inactive restored tab must stay dormant)", got)
	}
	restoredTabs := sh2.Workspace().Tabs()
	otherID := restoredTabs[0].ID
	if otherID == sh2.Workspace().ActiveTabID() {
		otherID = restoredTabs[1].ID
	}
	if err := sh2.SelectTab(otherID); err != nil {
		t.Fatalf("SelectTab(dormant): %v", err)
	}
	if got := sh2.Workspace().CreatedTerminalCount(); got != 2 {
		t.Fatalf("CreatedTerminalCount after activating dormant tab = %d, want 2", got)
	}

	secret := "sk-proj-neowarp-panic-canary-1234567890"
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected RecoverPanic to re-panic")
			}
		}()
		defer RecoverPanic(reporter)
		panic("fatal token leak " + secret)
	}()

	entries, err := os.ReadDir(reporter.CrashDir())
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected crash report in %s: entries=%d err=%v", reporter.CrashDir(), len(entries), err)
	}
	raw, err := os.ReadFile(filepath.Join(reporter.CrashDir(), entries[0].Name()))
	if err != nil {
		t.Fatalf("read crash report: %v", err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("crash report leaked raw secret: %s", string(raw))
	}
	var report diag.CrashReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("parse crash report JSON: %v", err)
	}
	if report.Kind != diag.CrashKindGoPanic || !report.Sanitized {
		t.Fatalf("unexpected crash report metadata: %+v", report)
	}
}

func runGitForShellTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestShellP1bThreePaneWorkbench(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	repoDir := t.TempDir()

	runGitForShellTest(t, repoDir, "init")
	runGitForShellTest(t, repoDir, "config", "user.email", "test@neowarp.dev")
	runGitForShellTest(t, repoDir, "config", "user.name", "NeoWarp Test")
	sampleFile := filepath.Join(repoDir, "hello.go")
	if err := os.WriteFile(sampleFile, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write initial file: %v", err)
	}
	runGitForShellTest(t, repoDir, "add", "hello.go")
	runGitForShellTest(t, repoDir, "commit", "-m", "init")
	if err := os.WriteFile(sampleFile, []byte("package main\nfunc main() { println(\"hi\") }\n"), 0o644); err != nil {
		t.Fatalf("modify file: %v", err)
	}

	store, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	var externalOpened []preview.ResolvedLink
	var pipeMu sync.Mutex
	var firstPipe *pipeConn
	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConfigStore: store,
		TerminalDir: repoDir,
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			p := newPipeConn()
			pipeMu.Lock()
			if firstPipe == nil {
				firstPipe = p
			}
			pipeMu.Unlock()
			return p, nil
		},
		ExternalOpener: func(link preview.ResolvedLink) error {
			externalOpened = append(externalOpened, link)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}

	if got := sh.LSPManager().ActiveCount(); got != 0 {
		t.Fatalf("startup LSP ActiveCount = %d, want 0", got)
	}
	if sh.PathMapper() == nil || sh.GitService() == nil {
		t.Fatal("workbench services must be wired")
	}

	tt := ui.NewTester(sh.View, 1440, 800)
	tt.Frame()

	sh.OpenLeftPane(LeftFiles)
	sh.LeftSidebarState().Width.Set(360)
	tt.Frame()
	if !sh.LeftSidebarState().IsOpen() || sh.LeftPane() != LeftFiles {
		t.Fatalf("expected left sidebar open on Files, open=%v pane=%q", sh.LeftSidebarState().IsOpen(), sh.LeftPane())
	}
	sh.OpenLeftPane(LeftProjects)
	tt.Frame()
	if sh.LeftPane() != LeftWorkspace || sh.LeftSidebarState().CurrentWidth() != 360 {
		t.Fatalf("expected shared width 360 on unified Workspace pane, got pane=%q w=%.0f",
			sh.LeftPane(), sh.LeftSidebarState().CurrentWidth())
	}

	act, err := sh.HandleTerminalLink(ctx, "hello.go:2:1", repoDir, 0)
	if err != nil || act != preview.ActionOpenPreview {
		t.Fatalf("HandleTerminalLink(left) = (%v, %v), want ActionOpenPreview", act, err)
	}
	if sh.Inspector() != PanePreview || sh.PreviewState().Mode() != preview.ModeText {
		t.Fatalf("expected right PanePreview in text mode, got inspector=%q mode=%v",
			sh.Inspector(), sh.PreviewState().Mode())
	}
	tt.Frame()

	actExt, err := sh.HandleTerminalLink(ctx, "hello.go:2:1", repoDir, ui.Cmd)
	if err != nil || actExt != preview.ActionOpenExternal || len(externalOpened) != 1 {
		t.Fatalf("HandleTerminalLink(Cmd+Click) = (%v, %v, opened=%d)", actExt, err, len(externalOpened))
	}

	if err := sh.OpenChatFileExternal(nil, `/C:/Users/Alice/.gemini/antigravity-cli/brain/id/plan.json`); err != nil {
		t.Fatalf("OpenChatFileExternal(/C:/...) failed: %v", err)
	}
	if len(externalOpened) != 2 || externalOpened[1].NativePath != `C:\Users\Alice\.gemini\antigravity-cli\brain\id\plan.json` {
		t.Fatalf("OpenChatFileExternal target = %+v, want C:\\Users\\Alice\\.gemini\\antigravity-cli\\brain\\id\\plan.json", externalOpened)
	}

	if err := sh.RefreshGitReview(ctx); err != nil {
		t.Fatalf("RefreshGitReview: %v", err)
	}
	sh.ReviewState().AppendToolChange(domain.ToolChange{
		Path:      "claimed.go",
		Diff:      "@@ -1 +1 @@\n-old\n+new\n",
		Additions: 1,
		Deletions: 1,
	})
	sh.SetInspector(PaneReview)
	tt.Frame()
	if got := len(sh.ReviewState().WorktreeCards()); got != 1 {
		t.Fatalf("WorktreeCards = %d, want 1", got)
	}
	if got := len(sh.ReviewState().ToolCards()); got != 1 {
		t.Fatalf("ToolCards = %d, want 1", got)
	}
	sh.ReviewState().SetViewMode(review.ViewToolClaimedEdits)
	tt.Frame()

	sh.ToolbeltState().Activate(toolbelt.AgentSession{
		Provider: domain.ProviderCodex,
		Title:    "Codex CLI",
	})
	sh.ToolbeltState().OpenRichInput()
	sh.ToolbeltState().SetDraftText("explain diff")
	tt.Frame()
	if !sh.ToolbeltState().IsAgentActive() || !sh.ToolbeltState().IsRichInputOpen() {
		t.Fatal("expected CLI Toolbelt active with Rich Input open")
	}
	sent := sh.ToolbeltState().SendDraft(func(text string) {
		if term := sh.Terminal(); term != nil {
			term.Send([]byte(text))
		}
	})
	if !sent {
		t.Fatal("expected Toolbelt SendDraft to return true")
	}
	sh.ToolbeltState().Deactivate()
	tt.Frame()
	if sh.ToolbeltState().IsAgentActive() {
		t.Fatal("expected Toolbelt deactivated")
	}

	assertReactiveClean(t, tt)

	if err := sh.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	sh2, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConfigStore: store,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("reopen NewShell: %v", err)
	}
	defer func() { _ = sh2.Close() }()
	if !sh2.LeftSidebarState().IsOpen() || sh2.LeftSidebarState().CurrentWidth() != 360 {
		t.Fatalf("restored sidebar = (open=%v, width=%.0f), want (true, 360)",
			sh2.LeftSidebarState().IsOpen(), sh2.LeftSidebarState().CurrentWidth())
	}
}

func TestShellWarpInputModePersistenceAndThemeRemount(t *testing.T) {
	loadGhosttyForTest(t)
	dataDir := t.TempDir()
	store, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConfigStore: store,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	tt := ui.NewTester(sh.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	if sh.InputMode() != config.InputModeWarp {
		t.Fatalf("default InputMode = %q, want warp", sh.InputMode())
	}
	paneID := sh.Workspace().ActivePaneID()
	if !tt.HasText("Warp input " + paneID) {
		t.Fatal("expected Warp bottom input dock on default shell launch")
	}

	if err := sh.SetTheme(config.ThemeRef{ID: theme.LightThemeID}); err != nil {
		t.Fatalf("SetTheme(light): %v", err)
	}
	tt.Frame()
	newDir := t.TempDir()
	sh.Workspace().HandleOSC7(paneID, termcontract.OSC7Event{Path: newDir})
	tt.Frame()
	if got := sh.Workspace().ActivePaneCWD(); got != newDir {
		t.Fatalf("ActivePaneCWD after theme remount = %q, want %q", got, newDir)
	}

	sh.SetInputMode(config.InputModeShell)
	tt.Frame()
	if tt.HasText("Warp input " + paneID) {
		t.Fatal("expected Warp input dock hidden in Shell (PS1) mode")
	}
	assertReactiveClean(t, tt)
	if err := sh.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	sh2, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConfigStore: store,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("reopen NewShell: %v", err)
	}
	defer func() { _ = sh2.Close() }()
	if sh2.InputMode() != config.InputModeShell {
		t.Fatalf("persisted InputMode = %q, want shell", sh2.InputMode())
	}
}

func TestShellExpandedSettingsSectionsRuntimeAndKeybindings(t *testing.T) {
	dataDir := t.TempDir()
	store, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		AppVersion:  "1.0.0-test",
		ConfigStore: store,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.OpenSettings()
	tt := ui.NewTester(sh.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	for _, sec := range []settingsui.Section{
		settingsui.SectionAppearance,
		settingsui.SectionCode,
		settingsui.SectionFeatures,
		settingsui.SectionKeybindings,
		settingsui.SectionADE,
		settingsui.SectionPrivacy,
		settingsui.SectionAbout,
	} {
		sh.settingsState.Section.Set(sec)
		tt.Frame()
	}
	assertReactiveClean(t, tt)

	sh.toggleOpenWindowsAtCustomSize()
	sh.adjustCustomWindowCols(20)
	opts, err := MainWindowOptions(sh)
	if err != nil || opts.Width <= 640 {
		t.Fatalf("MainWindowOptions custom size = (%+v, %v)", opts, err)
	}

	sh.setInputPosition(config.InputPositionTop)
	if sh.Workspace().TerminalPrefs().InputPosition != config.InputPositionTop {
		t.Fatal("expected InputPositionTop propagated to workspace")
	}

	sh.setEditorLineNumbers(config.LineNumbersRelative)
	if sh.wb.previewState.LineNumbers() != editor.LineNumbersRelative {
		t.Fatalf("preview LineNumbers = %v, want Relative", sh.wb.previewState.LineNumbers())
	}
	sh.setAutoCollapseDiffLines(0)
	if sh.wb.reviewState.AutoCollapseLines() != 0 {
		t.Fatalf("review AutoCollapseLines = %d, want 0", sh.wb.reviewState.AutoCollapseLines())
	}

	if err := sh.UpdateKeybinding(config.ActionNewTab, "Ctrl+Alt+N"); err != nil {
		t.Fatalf("UpdateKeybinding: %v", err)
	}
	if got := sh.shortcutFor(config.ActionNewTab); got != "Ctrl+Alt+N" {
		t.Fatalf("updated ActionNewTab chord = %q, want Ctrl+Alt+N", got)
	}
	if err := sh.UpdateKeybinding(config.ActionNewTab, "NotAValidKey+++"); err == nil {
		t.Fatal("expected error for invalid keybinding chord")
	}
	sh.ResetKeybinding(config.ActionNewTab)
	if got := sh.shortcutFor(config.ActionNewTab); got == "Ctrl+Alt+N" {
		t.Fatal("expected ResetKeybinding to restore OS default")
	}

	if err := sh.addCustomSecretPattern("Bad", "[unclosed"); err == nil {
		t.Fatal("expected error for invalid secret regex")
	}
	if err := sh.addCustomSecretPattern("Corp", `CORP_[0-9]+`); err != nil {
		t.Fatalf("addCustomSecretPattern: %v", err)
	}
	if len(sh.Settings().CustomSecretPatterns) != 1 {
		t.Fatalf("CustomSecretPatterns len = %d, want 1", len(sh.Settings().CustomSecretPatterns))
	}

	monoFonts := AvailableFontFamilies(true)
	allFonts := AvailableFontFamilies(false)
	if len(monoFonts) == 0 || len(allFonts) < len(monoFonts) {
		t.Fatalf("unexpected font lists: mono=%d all=%d", len(monoFonts), len(allFonts))
	}
	filtered := settingsui.FilterFontOptions([]string{"Cascadia Mono", "Consolas", "Hack", "JetBrains Mono"}, "co")
	if len(filtered) != 1 || filtered[0] != "Consolas" {
		t.Fatalf("FilterFontOptions('co') = %v, want [Consolas]", filtered)
	}
	filteredSub := settingsui.FilterFontOptions([]string{"Cascadia Mono", "Monospace", "JetBrains Mono"}, "mono")
	if len(filteredSub) != 3 || filteredSub[0] != "Monospace" {
		t.Fatalf("FilterFontOptions('mono') prefix ranking failed: %v", filteredSub)
	}

	sh.settingsState.Section.Set(settingsui.SectionAppearance)
	tt.Frame()
	if err := tt.Click("Interface language selector"); err != nil {
		t.Fatalf("open language dropdown: %v", err)
	}
	tt.Frame()
	if err := tt.Click("简体中文"); err != nil {
		t.Fatalf("select zh-CN from dropdown: %v", err)
	}
	tt.Frame()
	if sh.Settings().Locale != config.LocaleZhCN {
		t.Fatalf("Locale after dropdown selection = %q, want zh-CN", sh.Settings().Locale)
	}
	if sh.Settings().EffectiveUIZoom() != config.DefaultUIZoom || sh.uiZoomSig.Peek() != 1.0 {
		t.Fatalf("default UIZoom = %d (%v), want 100 (1.0)", sh.Settings().EffectiveUIZoom(), sh.uiZoomSig.Peek())
	}
	sh.setUIZoomPercent(150)
	tt.Frame()
	if sh.Settings().EffectiveUIZoom() != 150 || sh.uiZoomSig.Peek() != 1.5 {
		t.Fatalf("updated UIZoom = %d (%v), want 150 (1.5)", sh.Settings().EffectiveUIZoom(), sh.uiZoomSig.Peek())
	}
	sh.resetUIZoom()
	tt.Frame()
	if sh.Settings().EffectiveUIZoom() != config.DefaultUIZoom || sh.uiZoomSig.Peek() != 1.0 {
		t.Fatalf("reset UIZoom = %d (%v), want 100 (1.0)", sh.Settings().EffectiveUIZoom(), sh.uiZoomSig.Peek())
	}

	tt.Scroll(ui.Point{X: 800, Y: 400}, 0, 420)
	beforeY := sh.settingsState.Scroll.Y()
	if beforeY < 200 {
		t.Fatalf("settingsScroll.Y() after wheel scroll = %v, want >= 200", beforeY)
	}
	if err := tt.Click("Open new windows with custom size"); err != nil {
		t.Fatalf("click Open new windows with custom size while scrolled: %v", err)
	}
	tt.Frame()
	if afterY := sh.settingsState.Scroll.Y(); afterY != beforeY {
		t.Fatalf("settingsScroll.Y() after clicking toggle = %v, want %v (jumped to top)", afterY, beforeY)
	}
	sh.settingsState.SelectSection(settingsui.SectionFeatures)
	tt.Frame()
	if switchedY := sh.settingsState.Scroll.Y(); switchedY != 0 {
		t.Fatalf("settingsScroll.Y() after section switch = %v, want 0", switchedY)
	}
	sh.setGraphicsBackend(config.GraphicsBackendD3D11WARP)
	tt.Frame()
	if sh.Settings().EffectiveGraphicsBackend() != config.GraphicsBackendD3D11WARP {
		t.Fatalf("GraphicsBackend = %q, want d3d11_warp", sh.Settings().EffectiveGraphicsBackend())
	}
	if !tt.HasText("图形后端修改将在重启 NeoWarp 后生效。") {
		t.Fatalf("expected restart notice immediately after unbatched setGraphicsBackend")
	}
	t.Setenv("MYGO_GPU", "")
	t.Setenv("MYGO_D3D11_MODE", "")
	_ = os.Unsetenv("MYGO_GPU")
	_ = os.Unsetenv("MYGO_D3D11_MODE")
	applyGraphicsBackendRuntime(sh.Settings())
	if runtime.GOOS == "windows" && os.Getenv("MYGO_D3D11_MODE") != "warp" {
		t.Fatalf("MYGO_D3D11_MODE = %q, want warp", os.Getenv("MYGO_D3D11_MODE"))
	}
	if sh.Settings().TerminalFontLigaturesEnabled() {
		t.Fatalf("TerminalFontLigaturesEnabled default = true, want false")
	}
	sh.toggleTerminalFontLigatures()
	tt.Frame()
	if !sh.Settings().TerminalFontLigaturesEnabled() {
		t.Fatalf("TerminalFontLigaturesEnabled after toggle = false, want true")
	}
	sh.toggleTerminalFontLigatures()
	tt.Frame()
	if sh.Settings().TerminalFontLigaturesEnabled() {
		t.Fatalf("TerminalFontLigaturesEnabled after second toggle = true, want false")
	}
	assertReactiveClean(t, tt)
}

func TestNewShellFallsBackWhenRestoreFails(t *testing.T) {
	loadGhosttyForTest(t)
	st := config.DefaultSettings()
	st.Layout.Tabs = []config.TabLayout{
		{Title: "stale", Host: "local", Shell: "pwsh", CWD: filepath.Join(t.TempDir(), "missing")},
	}
	attempts := 0
	sh, err := NewShell(ShellConfig{
		Settings:    &st,
		TerminalDir: t.TempDir(),
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			attempts++
			if attempts == 1 {
				return nil, os.ErrNotExist
			}
			return newPipeConn(), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell should fall back when restore fails: %v", err)
	}
	defer func() { _ = sh.Close() }()
	if attempts != 2 {
		t.Fatalf("ConnFactory attempts = %d, want 2 (1 failed restore + 1 fallback)", attempts)
	}
	if tabs := sh.Workspace().Tabs(); len(tabs) != 1 {
		t.Fatalf("fallback tab count = %d, want 1", len(tabs))
	}
}

func assertReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static reactive effects: %v", got)
	}
}

func TestShellNativeChatTabsSplitAndTerminalCover(t *testing.T) {
	loadGhosttyForTest(t)
	dataDir := t.TempDir()
	wsDir := t.TempDir()

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1440, 860)
	defer tt.Close()
	tt.Frame()
	assertReactiveClean(t, tt)

	if d := sh.ADEDiagnostics(); !d.BasicModeClean || d.ChatActive || d.BotsActive {
		t.Fatalf("expected clean baseline at startup, got %+v", d)
	}
	if sh.BotsEnabled() {
		t.Fatal("expected BotsEnabled=false by default")
	}

	if activeTerm := sh.Workspace().ActiveTerminal(); activeTerm == nil || !activeTerm.Diagnostics().ViewAttached {
		t.Fatal("expected active terminal view attached before opening Chat tab")
	}

	tabID := sh.OpenChatTab("Design Chat")
	tt.Frame()
	if tabID == "" || sh.ActiveChatTabID() != tabID {
		t.Fatalf("ActiveChatTabID = %q, want %q", sh.ActiveChatTabID(), tabID)
	}
	if sh.ChatSessionForTab(tabID) == nil || !sh.ADEDiagnostics().ChatActive {
		t.Fatal("expected active chat session bound to opened chat tab")
	}
	if activeTerm := sh.Workspace().ActiveTerminal(); activeTerm != nil && activeTerm.Diagnostics().ViewAttached {
		t.Fatal("expected active terminal detached while native Chat tab is active")
	}
	if !tt.HasText("Design Chat") {
		t.Fatal("expected opened chat tab title rendered in shell")
	}
	if !sh.CloseChatTab(tabID) {
		t.Fatalf("CloseChatTab(%q) = false, want true", tabID)
	}
	tt.Frame()
	if sh.ActiveChatTabID() != "" || sh.ADEDiagnostics().ChatActive {
		t.Fatalf("expected chat tab closed and cleaned up, active=%q diag=%+v",
			sh.ActiveChatTabID(), sh.ADEDiagnostics())
	}
	if activeTerm := sh.Workspace().ActiveTerminal(); activeTerm == nil || !activeTerm.Diagnostics().ViewAttached {
		t.Fatal("expected active terminal view re-attached after closing Chat tab")
	}

	sh.SetInspector(PaneChat)
	sh.SetMode(ModeSplit)
	tt.Frame()
	if sh.SplitChatSession() == nil {
		t.Fatal("expected PaneChat fallback render to populate SplitChatSession")
	}
	if err := tt.Click("Close panel"); err != nil {
		t.Fatalf("click Close panel on PaneChat: %v", err)
	}
	tt.Frame()
	if sh.SplitChatSession() != nil || sh.ADEDiagnostics().ChatActive || !sh.ADEDiagnostics().BasicModeClean {
		t.Fatalf("expected closing PaneChat to release split chat session, sess=%v diag=%+v",
			sh.SplitChatSession() != nil, sh.ADEDiagnostics())
	}

	splitSess := sh.OpenSplitChat("Sidekick")
	tt.Frame()
	if splitSess == nil || sh.Mode() != ModeSplit || sh.Inspector() != PaneChat {
		t.Fatalf("expected ModeSplit + PaneChat, mode=%q insp=%q sess=%v",
			sh.Mode(), sh.Inspector(), splitSess != nil)
	}
	if sh.SplitChatSession() != splitSess {
		t.Fatal("SplitChatSession mismatch")
	}
	sh.CloseSplitChat()
	tt.Frame()
	if sh.SplitChatSession() != nil || sh.ADEDiagnostics().ChatActive {
		t.Fatalf("expected CloseSplitChat to release session, diag=%+v", sh.ADEDiagnostics())
	}

	sh.SetMode(ModeTerminal)
	tt.Frame()
	if sh.handleTerminalKey(ui.Cmd|ui.Shift, ui.KeyJ) {
		t.Fatal("removed Ctrl/Cmd+Shift+J terminal chat cover shortcut must not be handled")
	}
	assertReactiveClean(t, tt)
}

func TestShellBotsToggleSettingsAndGentleUIActions(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	wsDir := t.TempDir()
	store, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConfigStore: store,
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1440, 860)
	defer tt.Close()
	tt.Frame()

	sh.OpenLeftPane(LeftBots)
	if sh.LeftPane() == LeftBots {
		t.Fatal("LeftBots must not open while BotsEnabled is false")
	}
	if sh.OpenBotHomePane("bot-1") != nil {
		t.Fatal("OpenBotHomePane must return nil while BotsEnabled is false")
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("expected BasicModeClean=true when BotsEnabled=false, got %+v", d)
	}

	sh.OpenSettings()
	sh.settingsState.SelectSection(settingsui.SectionADE)
	tt.Frame()
	if !tt.HasText("Native Chat") || !tt.HasText("Bots Plugin") {
		t.Fatal("expected Native Chat and Bots Plugin headings in Settings > ADE & Plugins")
	}

	chatTab := sh.OpenChatTab("Settings Sync Chat")
	sh.setChatDefaultAgent("codex")
	sh.toggleChatQueueFollowUps()
	sh.setChatContentWidth(config.ChatContentWidthWide)
	sh.setChatStepsExpandHeight(config.ChatExpandHeightFull)
	sh.setChatThinkingExpandHeight(config.ChatExpandHeightFull)
	sh.setChatToolOutputExpandHeight(config.ChatExpandHeightCompact)
	sh.setChatInlineDiffExpandHeight(config.ChatExpandHeightFull)
	sh.adjustChatFontScale(10)
	tt.Frame()

	gotSettings := sh.Settings()
	if gotSettings.EffectiveChatDefaultAgent() != "codex" ||
		gotSettings.ChatQueueFollowUpsEnabled() ||
		gotSettings.EffectiveChatContentWidth() != config.ChatContentWidthWide ||
		gotSettings.EffectiveChatStepsExpandHeight() != config.ChatExpandHeightFull ||
		gotSettings.EffectiveChatThinkingExpandHeight() != config.ChatExpandHeightLarge ||
		gotSettings.EffectiveChatToolOutputExpandHeight() != config.ChatExpandHeightCompact ||
		gotSettings.EffectiveChatInlineDiffExpandHeight() != config.ChatExpandHeightLarge ||
		gotSettings.EffectiveChatFontScale() != 110 {
		t.Fatalf("unexpected persisted chat settings: %+v", gotSettings)
	}
	wantExpand := chatui.ExpandHeights{
		Steps:      chatui.ExpandHeightFull,
		Thinking:   chatui.ExpandHeightLarge,
		ToolOutput: chatui.ExpandHeightCompact,
		InlineDiff: chatui.ExpandHeightLarge,
	}
	if sess := sh.ChatSessionForTab(chatTab); sess == nil ||
		sess.FontScale.Peek() != 110 ||
		string(sess.ContentWidth.Peek()) != config.ChatContentWidthWide ||
		sess.ExpandHeights.Peek() != wantExpand ||
		sess.QueueFollowUps.Peek() {
		t.Fatalf("expected chat settings propagated to open session")
	}
	sh.CloseChatTab(chatTab)

	sh.toggleBotsEnabled()
	sh.toggleBotsKeepDaemonAlive()
	sh.toggleBotsAutoApproveUIActions()
	tt.Frame()

	loaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	if !loaded.BotsEnabled || !loaded.BotsKeepDaemonAlive || !loaded.BotsAutoApproveUIActions {
		t.Fatalf("expected bots settings persisted, got %+v", loaded)
	}
	if !sh.ADE().BotsKeepDaemonAlive() {
		t.Fatal("expected BotsKeepDaemonAlive propagated to ADEHost")
	}

	sh.CloseSettings()
	sh.OpenLeftPane(LeftBots)
	tt.Frame()
	if sh.LeftPane() != LeftWorkspace || !tt.HasText("Bots") {
		t.Fatalf("expected unified Workspace sidebar showing Bots, pane=%q", sh.LeftPane())
	}

	mod := sh.OpenBotHomePane("bot-1")
	tt.Frame()
	if mod == nil || sh.Inspector() != PaneBotHome {
		t.Fatalf("expected PaneBotHome open, mod=%v insp=%q", mod != nil, sh.Inspector())
	}
	sh.OpenChiefOfStaffPane()
	tt.Frame()
	if !tt.HasText("Chief of Staff") {
		t.Fatal("expected Chief of Staff view inside PaneBotHome")
	}

	mod.State.WizardOpen.Set(true)
	tt.Frame()
	if !tt.HasText("Create New Bot") {
		t.Fatal("expected CreationWizardView overlay rendered when WizardOpen=true")
	}
	mod.State.WizardOpen.Set(false)
	tt.Frame()

	activeTermTab := sh.Workspace().ActiveTabID()
	bgChatTab := sh.OpenBotChatTab("bot-1", "thread-1", "Bot Thread", false)
	if bgChatTab == "" || sh.ActiveChatTabID() != "" {
		t.Fatalf("background OpenBotChatTab must not steal active tab, bg=%q active=%q",
			bgChatTab, sh.ActiveChatTabID())
	}
	bgTermTab, err := sh.OpenBotWorkerTerminal("bot-1", "worker-1", wsDir, false)
	if err != nil || bgTermTab == "" {
		t.Fatalf("OpenBotWorkerTerminal(focus=false): tab=%q err=%v", bgTermTab, err)
	}
	if sh.Workspace().ActiveTabID() != activeTermTab {
		t.Fatalf("background worker terminal stole active tab: got %q want %q",
			sh.Workspace().ActiveTabID(), activeTermTab)
	}
	sh.CloseChatTab(bgChatTab)

	if err := sh.SetBotsEnabled(false); err != nil {
		t.Fatalf("SetBotsEnabled(false): %v", err)
	}
	tt.Frame()
	if sh.BotsEnabled() {
		t.Fatal("expected BotsEnabled=false after disabling")
	}
	if sh.LeftPane() != LeftWorkspace {
		t.Fatalf("expected LeftPane to stay on unified Workspace pane after disabling Bots, got %q", sh.LeftPane())
	}
	if sh.Inspector() == PaneBotHome {
		t.Fatal("expected PaneBotHome closed after disabling Bots")
	}
	if sh.ADE().BotsModule() != nil {
		t.Fatal("expected ADEHost BotsModule cleared after disabling Bots")
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("expected BasicModeClean=true after disabling Bots, got %+v", d)
	}
	assertReactiveClean(t, tt)
}

func TestShellSplitChatCleanup(t *testing.T) {
	loadGhosttyForTest(t)
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	sh.inspector.Set(PaneChat)
	sh.mode.Set(ModeSplit)
	tt.Frame()
	if sh.SplitChatSession() != nil || len(sh.ADE().ChatSessionIDs()) != 0 {
		t.Fatalf("renderSplitChatPane must not create chat session during render, ids=%v", sh.ADE().ChatSessionIDs())
	}

	sh.SetInspector(PaneChat)
	tt.Frame()
	if sh.SplitChatSession() == nil || len(sh.ADE().ChatSessionIDs()) != 1 {
		t.Fatalf("expected split chat session created by SetInspector(PaneChat)")
	}
	sh.SetInspector(PaneEditor)
	tt.Frame()
	if sh.SplitChatSession() != nil || len(sh.ADE().ChatSessionIDs()) != 0 {
		t.Fatalf("SetInspector away from PaneChat leaked session: ids=%v", sh.ADE().ChatSessionIDs())
	}

	sh.SetInspector(PaneChat)
	tt.Frame()
	sh.SetMode(ModeTerminal)
	tt.Frame()
	if sh.SplitChatSession() != nil || len(sh.ADE().ChatSessionIDs()) != 0 {
		t.Fatalf("SetMode(ModeTerminal) leaked split chat session: ids=%v", sh.ADE().ChatSessionIDs())
	}
	assertReactiveClean(t, tt)
}

type blockingGitService struct {
	started  chan struct{}
	release  chan struct{}
	canceled chan struct{}
	once     sync.Once
}

func (g *blockingGitService) Status(ctx context.Context, _ string) (wscontract.RepoStatus, error) {
	g.once.Do(func() { close(g.started) })
	select {
	case <-ctx.Done():
		close(g.canceled)
		return wscontract.RepoStatus{}, ctx.Err()
	case <-g.release:
		return wscontract.RepoStatus{Branch: "main"}, nil
	}
}

func (g *blockingGitService) DiffWorktree(_ context.Context, _ string) ([]wscontract.FileDiff, error) {
	return nil, nil
}

func (g *blockingGitService) DiffMergeBase(_ context.Context, _, _ string) ([]wscontract.FileDiff, error) {
	return nil, nil
}

func (g *blockingGitService) ShowBlob(_ context.Context, _, _ string) ([]byte, error) {
	return nil, nil
}

func TestShellPathBInspectorSplitChatAndCloseCancelsRefreshGit(t *testing.T) {
	loadGhosttyForTest(t)
	gitSvc := &blockingGitService{
		started:  make(chan struct{}),
		release:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}

	tt := ui.NewTester(sh.View, 1280, 760)
	tt.Frame()

	sh.SetInspector(PaneChat)
	tt.Frame()
	if sh.SplitChatSession() != nil || len(sh.ADE().ChatSessionIDs()) != 0 || !sh.ADEDiagnostics().BasicModeClean {
		t.Fatalf("SetInspector(PaneChat) outside ModeSplit leaked session: ids=%v diag=%+v",
			sh.ADE().ChatSessionIDs(), sh.ADEDiagnostics())
	}

	sh.OpenSplitChat("Sidekick")
	tt.Frame()
	if sh.SplitChatSession() == nil {
		t.Fatal("expected split chat session open")
	}
	sh.ToggleGitReview()
	tt.Frame()
	if sh.SplitChatSession() != nil || len(sh.ADE().ChatSessionIDs()) != 0 {
		t.Fatalf("openInspectorPane away from PaneChat leaked split chat: ids=%v", sh.ADE().ChatSessionIDs())
	}

	select {
	case <-gitSvc.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for refreshGitAsync to start")
	}

	revBeforeClose := sh.gitDiffRev.Peek()
	tt.Close()
	if err := sh.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-gitSvc.canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("Shell.Close must cancel in-flight refreshGitAsync context")
	}

	ranAfterClose := false
	sh.postUI(func() { ranAfterClose = true })
	if ranAfterClose {
		t.Fatal("postUI must not execute callbacks after Shell.Close / unmount")
	}
	if sh.gitDiffRev.Peek() != revBeforeClose {
		t.Fatalf("gitDiffRev mutated after Close: before=%d after=%d", revBeforeClose, sh.gitDiffRev.Peek())
	}
}

func TestBuildThemeBundleDangerContrast(t *testing.T) {
	st := config.DefaultSettings()
	for _, resolved := range []*theme.ResolvedTheme{theme.Campbell(), theme.Dark(), theme.Light()} {
		tb := buildThemeBundle(resolved, st)
		d := tb.uiTheme.Danger
		dangerRGBA := theme.RGBA{R: d.R, G: d.G, B: d.B, A: d.A}
		f := tb.uiTheme.Focus
		focusRGBA := theme.RGBA{R: f.R, G: f.G, B: f.B, A: f.A}
		for _, surface := range []struct {
			name string
			bg   theme.RGBA
		}{
			{name: "Surface1", bg: tb.tokens.Palette.Surface1},
			{name: "Surface2", bg: tb.tokens.Palette.Surface2},
		} {
			got := theme.ContrastRatio(theme.Blend(surface.bg, dangerRGBA), surface.bg)
			if got < theme.MinContrastText {
				t.Fatalf("%s uiTheme.Danger on %s contrast = %.2f, want >= %.1f",
					resolved.ID(), surface.name, got, theme.MinContrastText)
			}
			focusCR := theme.ContrastRatio(theme.Blend(surface.bg, focusRGBA), surface.bg)
			if focusCR < theme.MinContrastNonText {
				t.Fatalf("%s uiTheme.Focus on %s contrast = %.2f, want >= %.1f",
					resolved.ID(), surface.name, focusCR, theme.MinContrastNonText)
			}
		}
		if resolved.IsLight() {
			p := tb.tokens.Palette
			hintRatio := theme.ContrastRatio(theme.Blend(p.Surface1, p.TextHint), p.Surface1)
			if hintRatio < theme.MinContrastText {
				t.Fatalf("%s Light TextHint on Surface1 contrast = %.2f, want >= %.1f",
					resolved.ID(), hintRatio, theme.MinContrastText)
			}
			if p.Raw.Background.Hex() != "#F9F9F9" || p.Surface1.Hex() != "#F3F1EE" || p.Outline.Hex() != "#D6D3D2" {
				t.Fatalf("expected warmed Light alabaster palette, got bg=%s s1=%s out=%s",
					p.Raw.Background.Hex(), p.Surface1.Hex(), p.Outline.Hex())
			}
		} else {
			p := tb.tokens.Palette
			if p.Surface1.Hex() != "#101010" || p.Surface2.Hex() != "#1A1918" || p.Outline.Hex() != "#2A2827" {
				t.Fatalf("expected warmed Dark obsidian palette for %s, got s1=%s s2=%s out=%s",
					resolved.ID(), p.Surface1.Hex(), p.Surface2.Hex(), p.Outline.Hex())
			}
			subRatio := theme.ContrastRatio(p.TextSub, p.Surface2)
			if subRatio < theme.MinContrastText {
				t.Fatalf("%s TextSub on Surface2 contrast = %.2f, want >= %.1f",
					resolved.ID(), subRatio, theme.MinContrastText)
			}
		}
		primaryCR := theme.ContrastRatio(tb.tokens.Palette.UIPrimaryFill(), tb.tokens.Palette.UIPrimaryOnFill())
		if primaryCR < theme.MinContrastText {
			t.Fatalf("%s UIPrimaryFill/OnFill contrast = %.2f, want >= %.1f",
				resolved.ID(), primaryCR, theme.MinContrastText)
		}
	}

	customIn := theme.CampbellInput()
	customIn.ID = "custom_midnight"
	customIn.Background = theme.RGB(0x14, 0x16, 0x1E)
	customResolved := theme.NewTheme(customIn)
	customTB := buildThemeBundle(customResolved, st)
	if customTB.tokens.Palette.Surface1 != customResolved.Palette().Surface1 {
		t.Fatalf("EnhanceFactoryWarmPalette mutated custom theme Surface1: got %s want %s",
			customTB.tokens.Palette.Surface1.Hex(), customResolved.Palette().Surface1.Hex())
	}
}

func TestClosingSoleTerminalTabWhenChatTabOpen(t *testing.T) {
	loadGhosttyForTest(t)
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1440, 860)
	defer tt.Close()
	tt.Frame()

	termTabs := sh.Workspace().Tabs()
	if len(termTabs) != 1 {
		t.Fatalf("initial terminal tabs = %d, want 1", len(termTabs))
	}
	termID := termTabs[0].ID
	if tabs := sh.titleBarTabs(); len(tabs) != 1 || !tabs[0].Closable {
		t.Fatalf("sole terminal tab should be closable, got %+v", tabs)
	}

	chatID := sh.OpenChatTab("Agent chat")
	tt.Frame()
	if chatID == "" {
		t.Fatal("OpenChatTab returned empty id")
	}
	tabs := sh.titleBarTabs()
	if len(tabs) != 2 {
		t.Fatalf("expected 2 tabs (terminal + chat), got %d", len(tabs))
	}
	for _, tb := range tabs {
		if !tb.Closable {
			t.Fatalf("tab %q should be closable when 2 total tabs exist", tb.ID)
		}
	}

	if err := sh.CloseTab(termID); err != nil {
		t.Fatalf("CloseTab(%q) failed: %v", termID, err)
	}
	tt.Frame()
	if got := len(sh.Workspace().Tabs()); got != 0 {
		t.Fatalf("remaining terminal tabs = %d, want 0", got)
	}
	if sh.ActiveChatTabID() != chatID {
		t.Fatalf("ActiveChatTabID = %q, want %q", sh.ActiveChatTabID(), chatID)
	}
	after := sh.titleBarTabs()
	if len(after) != 1 || after[0].ID != chatID || !after[0].Closable {
		t.Fatalf("sole remaining chat tab state = %+v, want closable %q", after, chatID)
	}

	chat2 := sh.OpenChatTab("Second chat")
	tt.Frame()
	if len(sh.titleBarTabs()) != 2 {
		t.Fatalf("expected 2 chat tabs, got %d", len(sh.titleBarTabs()))
	}
	sh.CloseChatTab(chat2)
	tt.Frame()
	if sh.ActiveChatTabID() != chatID {
		t.Fatalf("after closing active chat2 with 0 terminal tabs, active = %q, want %q",
			sh.ActiveChatTabID(), chatID)
	}

	sh.closeActiveTabOrSettings()
	tt.Frame()
	if sh.ActiveChatTabID() != "" {
		t.Fatalf("closing last chat tab should clear ActiveChatTabID, got %q", sh.ActiveChatTabID())
	}
	blankID := sh.ActiveBlankTabID()
	if blankID == "" {
		t.Fatal("closing last chat tab must leave an active blank tab")
	}
	soleBlank := sh.titleBarTabs()
	if len(soleBlank) != 1 || soleBlank[0].ID != blankID || soleBlank[0].Closable {
		t.Fatalf("sole remaining blank tab = %+v, want non-closable %q", soleBlank, blankID)
	}
	if sh.CloseBlankTab(blankID) {
		t.Fatal("CloseBlankTab must refuse closing the sole remaining blank tab")
	}
	sh.closeActiveTabOrSettings()
	tt.Frame()
	if sh.ActiveBlankTabID() != blankID || len(sh.titleBarTabs()) != 1 {
		t.Fatalf("Ctrl+W on sole blank tab must keep %q, got active=%q tabs=%+v",
			blankID, sh.ActiveBlankTabID(), sh.titleBarTabs())
	}

	sh.OpenSettings()
	tt.Frame()
	if !sh.CloseBlankTab(blankID) {
		t.Fatal("blank tab should be closable when Settings tab is also open")
	}
	tt.Frame()
	soleSettings := sh.titleBarTabs()
	if len(soleSettings) != 1 || soleSettings[0].ID != settingsui.TabID || !soleSettings[0].Closable {
		t.Fatalf("sole Settings tab = %+v, want closable Settings", soleSettings)
	}
	sh.CloseSettings()
	tt.Frame()
	if sh.SettingsOpen() || sh.ActiveBlankTabID() == "" {
		t.Fatalf("closing last Settings tab must leave a blank tab (settingsOpen=%v blank=%q)",
			sh.SettingsOpen(), sh.ActiveBlankTabID())
	}
	reopened, err := sh.UndoCloseTab(context.Background())
	if err != nil {
		t.Fatalf("UndoCloseTab: %v", err)
	}
	tt.Frame()
	if !sh.CloseBlankTab(sh.BlankTabIDs()[0]) {
		t.Fatal("blank tab should be closable after reopening terminal tab")
	}
	tt.Frame()
	if err := sh.CloseTab(reopened.ID); err != nil {
		t.Fatalf("CloseTab sole terminal tab: %v", err)
	}
	tt.Frame()
	finalTabs := sh.titleBarTabs()
	if len(sh.Workspace().Tabs()) != 0 || sh.ActiveBlankTabID() == "" ||
		len(finalTabs) != 1 || finalTabs[0].ID != sh.ActiveBlankTabID() || finalTabs[0].Closable {
		t.Fatalf("closing sole terminal tab must leave 1 non-closable blank tab, got active=%q tabs=%+v",
			sh.ActiveBlankTabID(), finalTabs)
	}
	assertReactiveClean(t, tt)
}

func TestResolveInheritedEnvCondaUVNpmAndDedupe(t *testing.T) {
	projDir := t.TempDir()
	condaDir := filepath.Join(projDir, ".conda")
	venvDir := filepath.Join(projDir, ".venv")
	nmBin := filepath.Join(projDir, "node_modules", ".bin")
	nvmBin := filepath.Join(t.TempDir(), "nvm-node-bin")
	pnpmHome := filepath.Join(t.TempDir(), "pnpm-home")
	voltaHome := filepath.Join(t.TempDir(), "volta")
	voltaBin := filepath.Join(voltaHome, "bin")
	baseBin := filepath.Join(t.TempDir(), "sysbin")

	for _, d := range []string{condaDir, venvDir, nmBin, nvmBin, pnpmHome, voltaBin, baseBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(projDir, "uv.lock"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatalf("write uv.lock: %v", err)
	}

	dupNM := nmBin
	if runtime.GOOS == "windows" {
		dupNM = strings.ToUpper(nmBin)
	}
	basePath := strings.Join([]string{baseBin, dupNM, baseBin}, string(os.PathListSeparator))
	baseEnv := map[string]string{
		"PATH":              basePath,
		"NODE_ENV":          "development",
		"NPM_CONFIG_PREFIX": filepath.Join(projDir, ".npm-global"),
		"GOROOT":            filepath.Join(projDir, "go"),
	}
	liveEnv := map[string]string{
		"CONDA_PREFIX":      condaDir,
		"CONDA_DEFAULT_ENV": "ml",
		"NVM_BIN":           nvmBin,
		"PNPM_HOME":         pnpmHome,
		"VOLTA_HOME":        voltaHome,
		"RUSTUP_TOOLCHAIN":  "stable",
	}

	got, badges := ResolveInheritedEnv(projDir, termcontract.HostLocal, liveEnv, baseEnv)
	if got["CONDA_PREFIX"] != condaDir || got["CONDA_DEFAULT_ENV"] != "ml" || got["CONDA_SHLVL"] != "1" {
		t.Fatalf("unexpected conda env: %+v", got)
	}
	if got["VIRTUAL_ENV"] != venvDir || got["UV_PROJECT_ENVIRONMENT"] != venvDir {
		t.Fatalf("unexpected uv/.venv env: VIRTUAL_ENV=%q UV_PROJECT_ENVIRONMENT=%q",
			got["VIRTUAL_ENV"], got["UV_PROJECT_ENVIRONMENT"])
	}
	if got["NODE_ENV"] != "development" || got["RUSTUP_TOOLCHAIN"] != "stable" ||
		got["GOROOT"] != baseEnv["GOROOT"] || got["NPM_CONFIG_PREFIX"] != baseEnv["NPM_CONFIG_PREFIX"] {
		t.Fatalf("expected preserved toolchain vars, got %+v", got)
	}

	parts := strings.Split(got["PATH"], string(os.PathListSeparator))
	var wantPrefix []string
	if runtime.GOOS == "windows" {
		wantPrefix = []string{
			condaDir,
			filepath.Join(condaDir, "Scripts"),
			filepath.Join(condaDir, "Library", "bin"),
			filepath.Join(venvDir, "Scripts"),
			nmBin,
			nvmBin,
			pnpmHome,
			voltaBin,
			baseBin,
		}
	} else {
		wantPrefix = []string{
			filepath.Join(condaDir, "bin"),
			filepath.Join(venvDir, "bin"),
			nmBin,
			nvmBin,
			pnpmHome,
			voltaBin,
			baseBin,
		}
	}
	if len(parts) != len(wantPrefix) {
		t.Fatalf("deduped PATH len = %d (%v), want %d (%v)", len(parts), parts, len(wantPrefix), wantPrefix)
	}
	for i, want := range wantPrefix {
		if filepath.Clean(parts[i]) != filepath.Clean(want) {
			t.Fatalf("PATH[%d] = %q, want %q (all=%v)", i, parts[i], want, parts)
		}
	}
	for _, wantBadge := range []string{"conda:ml", "uv/.venv", "npm", "nvm", "pnpm", "volta"} {
		found := false
		for _, b := range badges {
			if b == wantBadge {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing badge %q in %v", wantBadge, badges)
		}
	}

	wslOut, wslBadges := ResolveInheritedEnv("/home/dev/app", termcontract.HostWSL, map[string]string{
		"CONDA_DEFAULT_ENV": "py312",
		"VIRTUAL_ENV":       "/home/dev/app/.venv",
		"PNPM_HOME":         "/home/dev/.pnpm",
		"NPM_CONFIG_PREFIX": `D:\dev\tool_home\npm\global`,
		"IGNORED_SECRET":    "nope",
	}, nil)
	if wslOut["CONDA_DEFAULT_ENV"] != "py312" || wslOut["VIRTUAL_ENV"] != "/home/dev/app/.venv" {
		t.Fatalf("unexpected WSL inherited env: %+v", wslOut)
	}
	if _, leaked := wslOut["NPM_CONFIG_PREFIX"]; leaked || strings.Contains(wslOut["WSLENV"], "NPM_CONFIG_PREFIX") {
		t.Fatalf("Windows drive path must not leak into WSL env: %+v", wslOut)
	}
	if _, leaked := wslOut["IGNORED_SECRET"]; leaked {
		t.Fatal("non-allowlisted var leaked into WSL inherited env")
	}
	if !strings.Contains(wslOut["WSLENV"], "CONDA_DEFAULT_ENV/u") || !strings.Contains(wslOut["WSLENV"], "VIRTUAL_ENV/u") {
		t.Fatalf("expected WSLENV forwarding entries, got %q", wslOut["WSLENV"])
	}
	if len(wslBadges) < 3 {
		t.Fatalf("expected WSL badges (conda/venv/pnpm), got %v", wslBadges)
	}

	st := config.DefaultSettings()
	st.CustomShellPath = "/custom/mysh"
	profiles := DetectLocalShellProfiles(st)
	if len(profiles) == 0 || profiles[len(profiles)-1].ID != "custom" {
		t.Fatalf("expected custom shell profile at end, got %+v", profiles)
	}
	st.WorkingDirMode = config.WorkingDirCustom
	st.CustomWorkingDir = projDir
	if gotHome := standaloneHomeDir(st); gotHome != projDir {
		t.Fatalf("standaloneHomeDir(custom) = %q, want %q", gotHome, projDir)
	}
}

func TestBlankTabOpenReplaceInPlaceAndStandaloneVsGroup(t *testing.T) {
	loadGhosttyForTest(t)
	projDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projDir, ".venv"), 0o755); err != nil {
		t.Fatalf("mkdir .venv: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "uv.lock"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatalf("write uv.lock: %v", err)
	}
	condaDir := filepath.Join(t.TempDir(), "ml-conda")
	if err := os.MkdirAll(condaDir, 0o755); err != nil {
		t.Fatalf("mkdir conda: %v", err)
	}

	var specMu sync.Mutex
	var launchedSpecs []termcontract.SessionLaunchSpec
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		InitialMode: ModeTerminal,
		ConnFactory: func(fctx context.Context, spec termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			specMu.Lock()
			launchedSpecs = append(launchedSpecs, spec)
			specMu.Unlock()
			return pipeConnFactory(fctx, spec)
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	projA := rpcv1.Project{
		ID:          "proj-a",
		DisplayName: "Alpha",
		Kind:        "git",
		BadgeColor:  "#8b5cf6",
	}
	wsA := rpcv1.Workspace{
		ID:        "ws-a",
		ProjectID: projA.ID,
		EnvID:     "local",
		Path:      projDir,
		Branch:    "main",
		IsMain:    true,
	}
	envLocal := rpcv1.Environment{ID: "local", Kind: "local", Label: "Local"}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{envLocal},
		Projects:     []rpcv1.Project{projA},
		Workspaces:   []rpcv1.Workspace{wsA},
	})

	tt := ui.NewTester(sh.View, 1360, 820)
	defer tt.Close()
	tt.Frame()

	termA, err := sh.OpenTerminalTabForWorkspace(projA, wsA, envLocal, "")
	if err != nil || termA == "" {
		t.Fatalf("OpenTerminalTabForWorkspace: id=%q err=%v", termA, err)
	}
	paneA := sh.Workspace().ActivePaneID()
	sh.Workspace().HandleEnv(paneA, map[string]string{
		"CONDA_PREFIX":      condaDir,
		"CONDA_DEFAULT_ENV": "ml",
	})
	tt.Frame()

	specMu.Lock()
	specsBeforeBlank := len(launchedSpecs)
	specMu.Unlock()

	if err := tt.Click(sh.tr.T(i18n.KeyTabsNew)); err != nil {
		t.Fatalf("click '+' new tab button: %v", err)
	}
	tt.Frame()

	blankID := sh.ActiveBlankTabID()
	if blankID == "" {
		t.Fatal("clicking '+' must open and activate a blank tab")
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("opening blank tab violated BasicModeClean: %+v", d)
	}
	specMu.Lock()
	specsAfterBlank := len(launchedSpecs)
	specMu.Unlock()
	if specsAfterBlank != specsBeforeBlank {
		t.Fatalf("opening blank tab spawned PTY: before=%d after=%d", specsBeforeBlank, specsAfterBlank)
	}
	if sh.NewTabScope() != newTabScopeGroup {
		t.Fatalf("NewTabScope = %q, want %q", sh.NewTabScope(), newTabScopeGroup)
	}
	if activeTerm := sh.Workspace().ActiveTerminal(); activeTerm != nil && activeTerm.Diagnostics().ViewAttached {
		t.Fatal("expected active terminal view detached while blank tab is active")
	}
	if !tt.HasText("conda:ml") || !tt.HasText("uv/.venv") {
		t.Fatalf("expected inherited toolchain badges on blank tab, texts=%v", tt.Texts())
	}

	tabsWithBlank := sh.titleBarTabs()
	blankSlot := -1
	for i, tb := range tabsWithBlank {
		if tb.ID == blankID {
			blankSlot = i
			break
		}
	}
	if blankSlot != len(tabsWithBlank)-1 {
		t.Fatalf("expected blank tab at right edge, slot=%d tabs=%+v", blankSlot, tabsWithBlank)
	}

	prof := LocalShellProfile{ID: "test-sh", Label: "Test Shell", Kind: termcontract.ShellBash, Command: []string{"bash"}}
	groupTabID, err := sh.LaunchProfileTab(prof, newTabScopeGroup, blankID)
	if err != nil || groupTabID == "" {
		t.Fatalf("LaunchProfileTab(group): id=%q err=%v", groupTabID, err)
	}
	tt.Frame()
	if sh.ActiveBlankTabID() != "" || len(sh.BlankTabIDs()) != 0 {
		t.Fatalf("expected blank tab replaced in-place, active=%q blanks=%v", sh.ActiveBlankTabID(), sh.BlankTabIDs())
	}
	tabsAfterGroup := sh.titleBarTabs()
	if len(tabsAfterGroup) != len(tabsWithBlank) || tabsAfterGroup[blankSlot].ID != groupTabID ||
		tabsAfterGroup[blankSlot].GroupID != projA.ID {
		t.Fatalf("expected group tab at slot %d bound to %q, got %+v", blankSlot, projA.ID, tabsAfterGroup)
	}

	specMu.Lock()
	groupSpec := launchedSpecs[len(launchedSpecs)-1]
	specMu.Unlock()
	if groupSpec.CWD != projDir {
		t.Fatalf("group launch CWD = %q, want %q", groupSpec.CWD, projDir)
	}
	hasConda, hasVenv := false, false
	for _, kv := range groupSpec.Env {
		if kv == "CONDA_PREFIX="+condaDir {
			hasConda = true
		}
		if kv == "VIRTUAL_ENV="+filepath.Join(projDir, ".venv") {
			hasVenv = true
		}
	}
	if !hasConda || !hasVenv {
		t.Fatalf("expected inherited conda + venv env in group spec, got %v", groupSpec.Env)
	}

	blank2 := sh.OpenBlankTab()
	sh.SetNewTabScope(newTabScopeGroup)
	tt.Resize(1920, 1080)
	tt.Frame()
	groupHeading, okGroup := tt.AccessByRole(ui.RoleHeading, "NeoWarp")
	if !okGroup {
		t.Fatal("expected NeoWarp heading on blank tab in group scope")
	}
	paletteRect, okPalette := tt.Find(sh.tr.T(i18n.KeyPaletteTitle))
	if !okPalette {
		t.Fatal("expected Command Palette row on blank tab")
	}
	midY := (groupHeading.Bounds.Y + paletteRect.Y + paletteRect.H) / 2
	paneCenterY := float32(42 + (1080-42)/2)
	if groupHeading.Bounds.Y < 180 || midY < paneCenterY-32 || midY > paneCenterY+32 {
		t.Fatalf("blank tab content not vertically centered at 1920x1080: top=%.1f bottom=%.1f mid=%.1f want~%.1f",
			groupHeading.Bounds.Y, paletteRect.Y+paletteRect.H, midY, paneCenterY)
	}
	sh.SetNewTabScope(newTabScopeStandalone)
	tt.Frame()
	standaloneHeading, okStandalone := tt.AccessByRole(ui.RoleHeading, "NeoWarp")
	if !okStandalone {
		t.Fatal("expected NeoWarp heading on blank tab in standalone scope")
	}
	if groupHeading.Bounds != standaloneHeading.Bounds {
		t.Fatalf("NeoWarp heading shifted across scope switch: group=%+v standalone=%+v",
			groupHeading.Bounds, standaloneHeading.Bounds)
	}
	tt.Resize(1440, 860)
	tt.Frame()
	tabsWithBlank2 := sh.titleBarTabs()
	blank2Slot := len(tabsWithBlank2) - 1
	standaloneID, err := sh.LaunchProfileTab(prof, newTabScopeStandalone, blank2)
	if err != nil || standaloneID == "" {
		t.Fatalf("LaunchProfileTab(standalone): id=%q err=%v", standaloneID, err)
	}
	tt.Frame()
	tabsAfterStandalone := sh.titleBarTabs()
	if tabsAfterStandalone[blank2Slot].ID != standaloneID || tabsAfterStandalone[blank2Slot].GroupID != "" {
		t.Fatalf("expected ungrouped standalone tab at slot %d, got %+v", blank2Slot, tabsAfterStandalone)
	}
	specMu.Lock()
	standaloneSpec := launchedSpecs[len(launchedSpecs)-1]
	specMu.Unlock()
	wantHome := standaloneHomeDir(sh.Settings())
	if standaloneSpec.CWD != wantHome {
		t.Fatalf("standalone CWD = %q, want %q", standaloneSpec.CWD, wantHome)
	}
	for _, kv := range standaloneSpec.Env {
		if strings.HasPrefix(kv, "CONDA_PREFIX=") || strings.HasPrefix(kv, "VIRTUAL_ENV=") {
			t.Fatalf("standalone tab must not inherit project/live env, got %v", standaloneSpec.Env)
		}
	}

	if err := tt.Click("New Tab Menu"); err != nil {
		t.Fatalf("click New Tab Menu: %v", err)
	}
	tt.Frame()
	if !tt.HasText("LOCAL SHELLS") || !tt.HasText("AI & TABS") || !tt.HasText("SPLIT") {
		t.Fatalf("expected refactored v-menu sections, texts=%v", tt.Texts())
	}
	for _, removed := range []string{
		sh.tr.T(i18n.KeyFilesTitle),
		sh.tr.T(i18n.KeyGitReviewTitle),
		sh.tr.T(i18n.KeyFindTitle),
		sh.tr.T(i18n.KeyPaletteTitle),
	} {
		if _, found := tt.Find(removed); found {
			t.Fatalf("v-menu must not contain removed item %q", removed)
		}
	}
	if err := tt.Click("Dismiss menu"); err != nil {
		t.Fatalf("click Dismiss menu: %v", err)
	}
	tt.Frame()
	assertReactiveClean(t, tt)
}

func TestMoveTabJoinLeaveAndReorderGroups(t *testing.T) {
	loadGhosttyForTest(t)
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		InitialMode: ModeTerminal,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	projA := rpcv1.Project{ID: "proj-a", DisplayName: "Alpha", Kind: "git", BadgeColor: "#8b5cf6"}
	projB := rpcv1.Project{ID: "proj-b", DisplayName: "Beta", Kind: "folder", BadgeColor: "#22c55e"}
	wsA := rpcv1.Workspace{ID: "ws-a", ProjectID: projA.ID, EnvID: "local", Path: t.TempDir(), IsMain: true}
	wsB := rpcv1.Workspace{ID: "ws-b", ProjectID: projB.ID, EnvID: "local", Path: t.TempDir(), IsMain: true}
	envLocal := rpcv1.Environment{ID: "local", Kind: "local", Label: "Local"}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{envLocal},
		Projects:     []rpcv1.Project{projA, projB},
		Workspaces:   []rpcv1.Workspace{wsA, wsB},
	})

	tt := ui.NewTester(sh.View, 1360, 820)
	defer tt.Close()
	tt.Frame()

	t0 := sh.Workspace().Tabs()[0].ID
	a1, err := sh.OpenTerminalTabForWorkspace(projA, wsA, envLocal, "")
	if err != nil {
		t.Fatalf("OpenTerminalTabForWorkspace(A): %v", err)
	}
	b1, err := sh.OpenTerminalTabForWorkspace(projB, wsB, envLocal, "")
	if err != nil {
		t.Fatalf("OpenTerminalTabForWorkspace(B): %v", err)
	}
	u2 := sh.OpenBlankTab()
	tt.Frame()

	assertTabIDs := func(want []string, label string) []kit.TabItem {
		t.Helper()
		gotTabs := sh.titleBarTabs()
		if len(gotTabs) != len(want) {
			t.Fatalf("%s: tab count = %d (%+v), want %d (%v)", label, len(gotTabs), gotTabs, len(want), want)
		}
		for i, id := range want {
			if gotTabs[i].ID != id {
				t.Fatalf("%s: tab[%d] = %q, want %q (all=%+v)", label, i, gotTabs[i].ID, id, gotTabs)
			}
		}
		return gotTabs
	}

	assertTabIDs([]string{t0, a1, b1, u2}, "initial order without teleporting ungrouped tab to left")

	sh.MoveTab(u2, 1, projA.ID)
	tt.Frame()
	joined := assertTabIDs([]string{t0, u2, a1, b1}, "after dragging ungrouped tab into proj-a")
	if joined[1].GroupID != projA.ID || joined[1].GroupColor != projA.BadgeColor ||
		joined[2].GroupID != projA.ID {
		t.Fatalf("expected u2 and a1 contiguously in proj-a with color, got %+v", joined)
	}

	sh.MoveTab(a1, 3, "")
	tt.Frame()
	left := assertTabIDs([]string{t0, u2, b1, a1}, "after dragging a1 out of proj-a")
	if left[3].GroupID != "" || left[3].GroupColor != "" {
		t.Fatalf("expected a1 ungrouped after leaving proj-a, got %+v", left[3])
	}
	if left[1].GroupID != projA.ID || left[2].GroupID != projB.ID {
		t.Fatalf("expected remaining groups intact, got %+v", left)
	}

	assertReactiveClean(t, tt)
}

func TestMyGoVendoredBaseline(t *testing.T) {
	const wantVersion = "1.0.0-beta.11"
	if got := MyGoVersion(); got != wantVersion {
		t.Fatalf("MyGoVersion() = %q, want %q", got, wantVersion)
	}
	if content := NewWindowContent(func() {}); content == nil {
		t.Fatal("NewWindowContent returned nil")
	}
}

func TestZeroWebViewStartupInvariant(t *testing.T) {
	if mygo.WebViewAvailable() {
		t.Fatal("mygo.WebViewAvailable() = true, want false under -tags mygo_nowebview")
	}
	if err := EnsureZeroWebView(); err != nil {
		t.Fatalf("EnsureZeroWebView() returned unexpected error: %v", err)
	}
	err := CheckZeroWebView(func() bool { return true })
	if !errors.Is(err, ErrWebViewEnabled) {
		t.Fatalf("CheckZeroWebView(true) = %v, want ErrWebViewEnabled", err)
	}
	if err := CheckZeroWebView(func() bool { return false }); err != nil {
		t.Fatalf("CheckZeroWebView(false) = %v, want nil", err)
	}
}

func stageFakeSxSVersion(t *testing.T, appRoot, ver string) sxs.CurrentPointer {
	t.Helper()
	verDir := filepath.Join(appRoot, sxs.VersionsDirName, ver)
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", verDir, err)
	}
	if err := os.WriteFile(filepath.Join(verDir, sxs.DefaultTargetExe), []byte("exe-"+ver), 0o755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	if err := os.WriteFile(filepath.Join(verDir, sxs.DefaultGhosttyVTDLL), []byte("dll-"+ver), 0o644); err != nil {
		t.Fatalf("write dll: %v", err)
	}
	ptr, err := sxs.SwitchVersion(appRoot, ver, sxs.SwitchOptions{})
	if err != nil {
		t.Fatalf("SwitchVersion(%s): %v", ver, err)
	}
	return ptr
}

func TestHotUpdateControllerWatchVerifyPoisonAndRollback(t *testing.T) {
	loadGhosttyForTest(t)

	appRoot := t.TempDir()
	stageFakeSxSVersion(t, appRoot, "1.0.0")
	stageFakeSxSVersion(t, appRoot, "1.1.0")

	sh, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	hc := sh.HotUpdate()
	hc.mu.Lock()
	hc.appRoot = appRoot
	hc.activeVersion = "1.0.0"
	hc.activeExeHashed = true
	hc.activeExeHash = strings.Repeat("1", 64)
	hc.swapTimeout = 600 * time.Millisecond
	hc.visualSettleFn = func() {}
	hc.rollbackRunner = func(string) error { return nil }
	hc.mu.Unlock()

	avail, err := hc.CheckNow()
	if err != nil || !avail {
		t.Fatalf("CheckNow() = (%v, %v), want (true, nil)", avail, err)
	}
	if ok, ver := hc.UpdateAvailable(); !ok || ver != "1.1.0" {
		t.Fatalf("UpdateAvailable() = (%v, %q), want (true, 1.1.0)", ok, ver)
	}

	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()

	hc.mu.Lock()
	hc.spawnChild = func(_ string, _ []string) (<-chan swapChildExit, error) {
		ch := make(chan swapChildExit, 1)
		ch <- swapChildExit{code: 1}
		close(ch)
		return ch, nil
	}
	hc.mu.Unlock()

	hc.StartHotSwap()
	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		if hc.IsVersionFailed("1.1.0") && !sh.ADE().IsDrainingForSwap() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !hc.IsVersionFailed("1.1.0") {
		t.Fatal("expected failed version 1.1.0 recorded in failedVersions after early exit")
	}
	if sh.ADE().IsDrainingForSwap() {
		t.Fatal("expected drainingForSwap cleared on rollback")
	}
	if avail2, _ := hc.CheckNow(); avail2 {
		t.Fatal("poison-version guard must suppress retrying failed version 1.1.0")
	}

	stageFakeSxSVersion(t, appRoot, "1.2.0")
	avail3, err := hc.CheckNow()
	if err != nil || !avail3 {
		t.Fatalf("CheckNow(1.2.0) = (%v, %v), want (true, nil)", avail3, err)
	}

	chatTabID := sh.OpenChatTab("Swap Chat")
	sess := sh.ChatSessionForTab(chatTabID)
	sess.Draft.Set("unsent draft text")
	sess.SetActiveSecret(&chatui.SecretRequest{Key: "API_KEY", Title: "API Key"})
	sh.SetRightBoardOpen(true)

	var closedForSwap atomic.Bool
	var receivedManifest HotSwapManifest
	var rejectedBadToken atomic.Bool

	hc.mu.Lock()
	hc.swapTimeout = 5 * time.Second
	hc.closeForSwapFn = func() error {
		closedForSwap.Store(true)
		sh.closingForHotSwap.Store(true)
		return nil
	}
	hc.spawnChild = func(_ string, env []string) (<-chan swapChildExit, error) {
		var pipeAddr, token string
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, EnvSwapPipe+"="); ok {
				pipeAddr = v
			} else if v, ok := strings.CutPrefix(kv, EnvSwapToken+"="); ok {
				token = v
			}
		}
		go func() {
			badConn, derr := dialSwapEndpoint(context.Background(), pipeAddr)
			if derr == nil {
				_ = writeSwapJSONLine(badConn, swapAuthRequest{Token: "wrong-token", PID: 123})
				var dummy swapManifestEnvelope
				if readSwapJSONLine(bufio.NewReader(badConn), &dummy) != nil {
					rejectedBadToken.Store(true)
				}
				_ = badConn.Close()
			}
			conn, derr := dialSwapEndpoint(context.Background(), pipeAddr)
			if derr != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_ = writeSwapJSONLine(conn, swapAuthRequest{Token: token, PID: os.Getpid()})
			var envMsg swapManifestEnvelope
			if readSwapJSONLine(bufio.NewReaderSize(conn, 64<<10), &envMsg) == nil && envMsg.OK {
				receivedManifest = envMsg.Manifest
				_ = writeSwapJSONLine(conn, swapReadyAck{OK: true, PID: os.Getpid()})
			}
		}()
		ch := make(chan swapChildExit, 1)
		ch <- swapChildExit{code: 0}
		close(ch)
		return ch, nil
	}
	hc.mu.Unlock()

	hc.StartHotSwap()
	dl = time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		if closedForSwap.Load() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !closedForSwap.Load() || !sh.IsClosingForHotSwap() {
		t.Fatal("expected CloseForHotSwap invoked after valid v2 Ready ACK")
	}
	if !rejectedBadToken.Load() {
		t.Fatal("expected spoofed swap token connection to be rejected")
	}
	rawManifest, err := json.Marshal(receivedManifest)
	if err != nil {
		t.Fatalf("marshal received manifest: %v", err)
	}
	if strings.Contains(string(rawManifest), "API_KEY") {
		t.Fatal("HotSwapManifest must never serialize ActiveSecret")
	}
	if gotDraft := receivedManifest.ChatSessions[sess.SessionID].DraftText; gotDraft != "unsent draft text" {
		t.Fatalf("manifest chat draft = %q, want %q", gotDraft, "unsent draft text")
	}
	if !receivedManifest.RightOpen || receivedManifest.RightPane != RightBoard {
		t.Fatalf("manifest right board state not preserved: open=%v pane=%q",
			receivedManifest.RightOpen, receivedManifest.RightPane)
	}

	gotEnv := buildSwapChildEnv([]string{"PATH=C:\\bin"}, "pipe-1", "tok-1", 42, 99, `D:\custom-data`)
	foundDataDir := ""
	for _, kv := range gotEnv {
		if v, ok := strings.CutPrefix(kv, config.EnvDataDir+"="); ok {
			foundDataDir = v
		}
	}
	if foundDataDir != `D:\custom-data` {
		t.Fatalf("buildSwapChildEnv did not propagate %s: got %q", config.EnvDataDir, foundDataDir)
	}

	shSplitSrc, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell split src: %v", err)
	}
	defer func() { _ = shSplitSrc.Close() }()
	shSplitSrc.OpenBlankTab()
	if _, err := shSplitSrc.SplitActivePane(context.Background(), termcontract.SplitVertical); err != nil {
		t.Fatalf("SplitActivePane vertical: %v", err)
	}
	if !shSplitSrc.SwapSplitPanes() {
		t.Fatal("SwapSplitPanes failed")
	}
	shSplitSrc.SetRightBoardOpen(true)
	splitManifest := shSplitSrc.captureHotSwapManifest()

	shSplitDst, err := NewShell(ShellConfig{
		AppVersion:   "1.2.0",
		DataDir:      t.TempDir(),
		ConnFactory:  pipeConnFactory,
		incomingSwap: &incomingHotSwap{manifest: splitManifest},
	})
	if err != nil {
		t.Fatalf("NewShell split dst: %v", err)
	}
	defer func() { _ = shSplitDst.Close() }()
	if shSplitDst.Mode() != ModeSplit || shSplitDst.Inspector() != PaneBlank ||
		shSplitDst.SplitDirection() != termcontract.SplitVertical || !shSplitDst.SplitSwapped() {
		t.Fatalf("restored split state = (mode=%q insp=%q dir=%q swapped=%v), want (split, blank, vertical, true)",
			shSplitDst.Mode(), shSplitDst.Inspector(), shSplitDst.SplitDirection(), shSplitDst.SplitSwapped())
	}
	if !shSplitDst.wb.boardsHydrated.Load() || !shSplitDst.ADE().HasDaemonDemand() {
		t.Fatalf("expected RightBoard activation hydrated=%v demand=%v",
			shSplitDst.wb.boardsHydrated.Load(), shSplitDst.ADE().HasDaemonDemand())
	}

	t.Setenv(EnvSwapPipe, `\\.\pipe\neowarp-swap-nonexistent-dead-pipe-test`)
	t.Setenv(EnvSwapToken, "dead-token")
	badCtx, badCancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer badCancel()
	if _, err := acceptIncomingHotSwap(badCtx); err == nil {
		t.Fatal("expected acceptIncomingHotSwap to return error for dead v1 pipe")
	}
}

func TestHotUpdateTerminalActivityGuardAndDaemonLazyUpgrade(t *testing.T) {
	loadGhosttyForTest(t)

	sh, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	winOpts, err := MainWindowOptions(&Shell{
		tr:       sh.tr,
		tokens:   sh.tokens,
		settings: sh.settings,
		incomingSwap: &incomingHotSwap{manifest: HotSwapManifest{Window: swapWindowSnapshot{
			DIPX: 0, DIPY: 0, DIPW: 1111, DIPH: 777, Maximized: true,
		}}},
	})
	if err != nil {
		t.Fatalf("MainWindowOptions(swap): %v", err)
	}
	if !winOpts.Hidden || !winOpts.Maximized || winOpts.Position == nil ||
		winOpts.Position.X != 0 || winOpts.Position.Y != 0 || winOpts.Width != 1111 || winOpts.Height != 777 {
		t.Fatalf("unexpected swap MainWindowOptions: %+v", winOpts)
	}
	fsWinOpts, err := MainWindowOptions(&Shell{
		tr:       sh.tr,
		tokens:   sh.tokens,
		settings: sh.settings,
		incomingSwap: &incomingHotSwap{manifest: HotSwapManifest{Window: swapWindowSnapshot{
			DIPX: 0, DIPY: 0, DIPW: 1111, DIPH: 777, Maximized: true, FullScreen: true,
		}}},
	})
	if err != nil {
		t.Fatalf("MainWindowOptions(swap fullscreen): %v", err)
	}
	if !fsWinOpts.Hidden || fsWinOpts.Maximized {
		t.Fatalf("fullscreen swap MainWindowOptions must not set Maximized: %+v", fsWinOpts)
	}

	paneID := sh.workspace.ActivePaneID()
	sh.workspace.HandleOSC133(paneID, termcontract.OSC133Event{Kind: termcontract.OSC133CommandExecuted})
	hc := sh.HotUpdate()
	hc.setPendingTarget(&sxs.ResolvedTarget{Version: "2.0.0"})

	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()
	if !tt.HasText(sh.T(i18n.KeyShellHotUpdateAvailable)) {
		t.Fatal("expected titlebar hot-update pill rendered when updateAvailable=true")
	}

	hc.TriggerHotSwap()
	tt.Frame()
	if !hc.terminalGuardOpen.Peek() {
		t.Fatal("expected Terminal Activity Guard modal open when terminal command is running")
	}
	if !tt.HasText(sh.T(i18n.KeyShellHotUpdateGuardConfirm)) || !tt.HasText(sh.T(i18n.KeyShellHotUpdateGuardLater)) {
		t.Fatal("expected Terminal Activity Guard modal buttons rendered")
	}
	hc.terminalGuardOpen.Set(false)
	tt.Frame()

	ctx := context.Background()
	var busyTurns atomic.Int32
	busyTurns.Store(2)
	var drainCalls atomic.Int32
	var curHash atomic.Value
	oldHash := strings.Repeat("1", 64)
	newHash := strings.Repeat("2", 64)
	curHash.Store(oldHash)

	var srvConnMu sync.Mutex
	var activeSrvConn net.Conn
	newSrv := func() *ipc.Server {
		s := ipc.NewServer(ipc.ServerConfig{
			Version:    "1.0.0",
			BinaryHash: curHash.Load().(string),
		})
		s.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"boards": []any{}}, nil
		})
		s.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"templates": []any{}}, nil
		})
		s.Register(rpcv1.MethodDaemonStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
			return rpcv1.DaemonStatusResult{
				BinaryHash:      curHash.Load().(string),
				ActiveChatTurns: int(busyTurns.Load()),
			}, nil
		})
		s.Register(rpcv1.MethodDaemonDrain, func(_ context.Context, _ json.RawMessage) (any, error) {
			drainCalls.Add(1)
			curHash.Store(newHash)
			go func() {
				time.Sleep(15 * time.Millisecond)
				srvConnMu.Lock()
				if activeSrvConn != nil {
					_ = activeSrvConn.Close()
				}
				srvConnMu.Unlock()
			}()
			return rpcv1.DaemonDrainResult{DrainedCleanly: true, WriterLockReleased: true}, nil
		})
		return s
	}

	sh2, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			return newFakeDaemonProc(nil), nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			cSide, sSide := net.Pipe()
			srvConnMu.Lock()
			activeSrvConn = sSide
			srvConnMu.Unlock()
			srvInst := newSrv()
			go func() {
				_ = srvInst.ServeConn(ctx, sSide)
			}()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell 2: %v", err)
	}
	defer func() { _ = sh2.Close() }()

	hc2 := sh2.HotUpdate()
	hc2.mu.Lock()
	hc2.daemonPollGap = 40 * time.Millisecond
	hc2.stagedDaemonHash = func() (string, error) { return newHash, nil }
	hc2.mu.Unlock()

	tt2 := ui.NewTester(sh2.View, 1280, 720)
	tt2.Frame()

	sh2.ADE().ActivateProjects()
	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-wp3-daemon-upgrade`}
	if _, err := sh2.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		tt2.Frame()
		if hc2.daemonUpgradePending.Peek() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !hc2.daemonUpgradePending.Peek() || drainCalls.Load() != 0 {
		t.Fatalf("expected busy daemon upgrade deferred with badge: pending=%v drains=%d",
			hc2.daemonUpgradePending.Peek(), drainCalls.Load())
	}
	if !tt2.HasText(sh2.T(i18n.KeyShellDaemonUpgradePending)) {
		t.Fatal("expected titlebar daemon-upgrade pending badge rendered")
	}

	busyTurns.Store(0)
	dl = time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		tt2.Frame()
		if drainCalls.Load() >= 1 && sh2.ADE().DaemonBinaryHash() == newHash && !hc2.daemonUpgradePending.Peek() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if drainCalls.Load() < 1 || sh2.ADE().DaemonBinaryHash() != newHash || hc2.daemonUpgradePending.Peek() {
		t.Fatalf("expected auto-drain & reconnect to new daemon once idle: drains=%d hash=%q pending=%v",
			drainCalls.Load(), sh2.ADE().DaemonBinaryHash(), hc2.daemonUpgradePending.Peek())
	}
}

func TestShellPaneSwarmAttachAndCleanup(t *testing.T) {
	sh := &Shell{
		swarmHintRev: ui.NewSignal[uint64](0),
	}
	sh.lifeCtx, sh.lifeCancel = context.WithCancel(context.Background())
	defer sh.lifeCancel()

	tt := ui.NewTester(func() {
		sh.uiCtx.Bind(ui.Current())
	}, 200, 100)
	tt.Frame()

	root := t.TempDir()
	sid := "cli-swarm-1"
	swarmDir := filepath.Join(root, "brain", sid, ".system_generated", "swarm")
	coordLogDir := filepath.Join(root, "brain", sid, ".system_generated", "logs")
	workerLogDir := filepath.Join(root, "brain", "cli-worker-1", ".system_generated", "logs")
	for _, d := range []string{swarmDir, coordLogDir, workerLogDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(swarmDir, "swarm.json"),
		[]byte(`{"version":1,"backend":"local","swarm_id":"cli-swarm-1","created_at":"2026-12-25T10:00:00Z"}`), 0o600)
	cliMembersJSON := `{"title":"CLI Swarm","members":{` +
		`"coordinator":{"conversation_id":"cli-swarm-1","role":"coordinator","phase":"RUNNING","wake_mode":"mentions"},` +
		`"worker-a":{"conversation_id":"cli-worker-1","role":"worker","phase":"RUNNING","wake_mode":"working","model":"gemini-4-neon-high"}}}`
	_ = os.WriteFile(filepath.Join(swarmDir, "members.json"), []byte(cliMembersJSON), 0o600)
	_ = os.WriteFile(filepath.Join(swarmDir, "board.jsonl"),
		[]byte(`{"seq":1,"agent":"coordinator","text":"@worker-a build","time":"2026-12-25 18:00:01","kind":"brief"}`+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(workerLogDir, "transcript.jsonl"),
		[]byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"CLI worker reply"}`+"\n"), 0o600)

	trPath := filepath.Join(coordLogDir, "transcript.jsonl")
	sh.attachPaneSwarmFromTranscript("pane-42", trPath)
	defer sh.closeAllPaneSwarms()

	st := sh.swarmStateIfExists(paneSwarmKey("pane-42"))
	if st == nil {
		t.Fatal("expected pane swarm PanelState to be created")
	}
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if st.Snapshot.Peek().HasSwarm {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if snap := st.Snapshot.Peek(); !snap.HasSwarm || snap.Title != "CLI Swarm" {
		t.Fatalf("unexpected pane swarm snapshot: %+v", snap)
	}

	st.SelectedWorker.Set("worker-a")
	sh.fetchPaneSwarmWorkerTranscriptAsync("pane-42", "worker-a")
	dl = time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if len(st.WorkerTranscript.Peek().Items) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	page := st.WorkerTranscript.Peek()
	if page.WorkerName != "worker-a" || len(page.Items) != 1 || page.Items[0].Text != "CLI worker reply" {
		t.Fatalf("unexpected pane worker transcript: %+v", page)
	}

	sh.stopPaneSwarm("pane-42")
	if sh.swarmStateIfExists(paneSwarmKey("pane-42")) != nil {
		t.Fatal("expected pane swarm state removed after stopPaneSwarm")
	}
}

func TestLeavingPreviewViaSetModeOrSetInspectorDoesNotClobberMode(t *testing.T) {
	dir := t.TempDir()
	sample := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(sample, []byte("hello preview\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: dir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if err := sh.OpenPreviewPath(context.Background(), sample, dir); err != nil {
		t.Fatalf("OpenPreviewPath: %v", err)
	}
	if sh.Mode() != ModeSplit || sh.Inspector() != PanePreview {
		t.Fatalf("after OpenPreviewPath: mode=%v inspector=%v, want ModeSplit/PanePreview", sh.Mode(), sh.Inspector())
	}

	sh.SetInspector(PaneEditor)
	if sh.Mode() != ModeSplit || sh.Inspector() != PaneEditor {
		t.Fatalf("SetInspector(PaneEditor) clobbered state: mode=%v inspector=%v, want ModeSplit/PaneEditor", sh.Mode(), sh.Inspector())
	}
	if sh.PreviewState().Mode() != preview.ModeEmpty {
		t.Fatalf("PreviewState().Mode() = %v after leaving PanePreview, want ModeEmpty", sh.PreviewState().Mode())
	}

	if err := sh.OpenPreviewPath(context.Background(), sample, dir); err != nil {
		t.Fatalf("second OpenPreviewPath: %v", err)
	}
	sh.SetMode(ModeEditor)
	if sh.Mode() != ModeEditor {
		t.Fatalf("SetMode(ModeEditor) clobbered mode to %v, want ModeEditor", sh.Mode())
	}
	if sh.PreviewState().Mode() != preview.ModeEmpty {
		t.Fatalf("PreviewState().Mode() = %v after SetMode(ModeEditor), want ModeEmpty", sh.PreviewState().Mode())
	}
}

func TestCloseTabCoverClearAndChatReleaseCleanupSwarmWatchers(t *testing.T) {
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "swarm-cleanup-test"})
	defer srv.CloseConnections()

	unwatchedCh := make(chan string, 4)
	srv.Register(rpcv1.MethodChatSwarmUnwatch, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &req)
		unwatchedCh <- req.SessionID
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatUnsubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	appData := t.TempDir()
	coordDir := filepath.Join(appData, "brain", "cleanup-swarm-1")
	swarmDir := filepath.Join(coordDir, ".swarm")
	logDir := filepath.Join(coordDir, ".system_generated", "logs")
	for _, d := range []string{swarmDir, logDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(swarmDir, "swarm.json"),
		[]byte(`{"version":1,"backend":"local","swarm_id":"cleanup-swarm-1","created_at":"2026-12-25T10:00:00Z"}`), 0o600)
	_ = os.WriteFile(filepath.Join(swarmDir, "members.json"),
		[]byte(`{"title":"Cleanup Swarm","members":{"coordinator":{"conversation_id":"cleanup-swarm-1","role":"coordinator","phase":"RUNNING"}}}`), 0o600)
	trPath := filepath.Join(logDir, "transcript.jsonl")
	_ = os.WriteFile(trPath, []byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"ok"}`+"\n"), 0o600)

	tab2, err := sh.NewTab(context.Background())
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	pane2 := tab2.ActivePaneID
	sh.attachPaneSwarmFromTranscript(pane2, trPath)
	if sh.swarmStateIfExists(paneSwarmKey(pane2)) == nil {
		t.Fatal("expected pane2 swarm state before CloseTab")
	}
	if err := sh.CloseTab(tab2.ID); err != nil {
		t.Fatalf("CloseTab: %v", err)
	}
	if sh.swarmStateIfExists(paneSwarmKey(pane2)) != nil {
		t.Fatal("CloseTab leaked pane swarm state")
	}

	tab3, err := sh.NewTab(context.Background())
	if err != nil {
		t.Fatalf("NewTab 3: %v", err)
	}
	pane3 := tab3.ActivePaneID
	sh.swarmMu.Lock()
	sh.paneSwarmWatchers[paneSwarmKey(pane3)] = &paneSwarmEntry{agyCmdSeen: true}
	sh.swarmMu.Unlock()
	sh.attachPaneSwarmFromTranscript(pane3, trPath)
	if sh.swarmStateIfExists(paneSwarmKey(pane3)) == nil {
		t.Fatal("expected pane3 live agy swarm state before CloseTab")
	}
	if err := sh.CloseTab(tab3.ID); err != nil {
		t.Fatalf("CloseTab(tab3): %v", err)
	}
	if sh.swarmStateIfExists(paneSwarmKey(pane3)) != nil {
		t.Fatal("CloseTab(tab3) leaked live agy pane swarm state")
	}

	chatTabID := sh.OpenChatTab("Swarm Chat")
	_ = sh.OpenChatTab("Keep Alive Chat")
	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon before CloseChatTab: %v", err)
	}
	sess := sh.ChatSessionForTab(chatTabID)
	if sess == nil {
		t.Fatal("expected chat session")
	}
	sessID := sess.SessionID
	_ = sh.swarmStateFor(sessID)
	sh.swarmMu.Lock()
	if sh.swarmWatched == nil {
		sh.swarmWatched = make(map[string]bool)
	}
	sh.swarmWatched[sessID] = true
	sh.swarmMu.Unlock()

	if !sh.CloseChatTab(chatTabID) {
		t.Fatal("CloseChatTab returned false")
	}
	select {
	case gotID := <-unwatchedCh:
		if gotID != sessID {
			t.Fatalf("chat.swarm.unwatch session_id = %q, want %q", gotID, sessID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chat.swarm.unwatch RPC on CloseChatTab")
	}
	if sh.swarmStateIfExists(sessID) != nil {
		t.Fatal("CloseChatTab leaked chat swarm state")
	}
	sh.swarmMu.Lock()
	stillWatched := sh.swarmWatched[sessID]
	sh.swarmMu.Unlock()
	if stillWatched {
		t.Fatal("CloseChatTab leaked swarmWatched entry")
	}
}

func TestSplitPaneInheritsTargetWSLSSHAndCWD(t *testing.T) {
	ctx := context.Background()
	var (
		mu    sync.Mutex
		specs []termcontract.SessionLaunchSpec
	)
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: func(fctx context.Context, spec termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			mu.Lock()
			specs = append(specs, spec.Clone())
			mu.Unlock()
			return pipeConnFactory(fctx, spec)
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	wslTab, err := sh.Workspace().OpenTab(ctx, termcontract.SessionLaunchSpec{
		Host:      termcontract.HostWSL,
		WSLDistro: "Ubuntu-24.04",
		Shell:     termcontract.ShellZsh,
		CWD:       "/home/dev/app",
	})
	if err != nil {
		t.Fatalf("OpenTab(WSL): %v", err)
	}
	if _, err := sh.SplitActivePane(ctx, termcontract.SplitVertical); err != nil {
		t.Fatalf("SplitActivePane(WSL): %v", err)
	}
	mu.Lock()
	wslSplit := specs[len(specs)-1]
	mu.Unlock()
	if wslSplit.Host != termcontract.HostWSL || wslSplit.WSLDistro != "Ubuntu-24.04" ||
		wslSplit.Shell != termcontract.ShellZsh || wslSplit.CWD != "/home/dev/app" {
		t.Fatalf("WSL split did not inherit target spec: %+v", wslSplit)
	}

	sshTab, err := sh.Workspace().OpenTab(ctx, termcontract.SessionLaunchSpec{
		Host: termcontract.HostLocal,
		SSH: &termcontract.SSHSpec{
			Host:      "prod.example",
			User:      "ops",
			Port:      2222,
			RemoteDir: "/srv/app",
		},
	})
	if err != nil {
		t.Fatalf("OpenTab(SSH): %v", err)
	}
	if _, err := sh.SplitActivePane(ctx, termcontract.SplitHorizontal); err != nil {
		t.Fatalf("SplitActivePane(SSH): %v", err)
	}
	mu.Lock()
	sshSplit := specs[len(specs)-1]
	mu.Unlock()
	if sshSplit.SSH == nil || sshSplit.SSH.Host != "prod.example" ||
		sshSplit.SSH.User != "ops" || sshSplit.SSH.RemoteDir != "/srv/app" {
		t.Fatalf("SSH split did not inherit target SSH spec: %+v", sshSplit)
	}

	if _, err := sh.splitPaneByID(ctx, wslTab.ActivePaneID, termcontract.SplitHorizontal); err != nil {
		t.Fatalf("splitPaneByID(inactive WSL): %v", err)
	}
	mu.Lock()
	inactiveWSLSplit := specs[len(specs)-1]
	mu.Unlock()
	if inactiveWSLSplit.Host != termcontract.HostWSL || inactiveWSLSplit.WSLDistro != "Ubuntu-24.04" ||
		inactiveWSLSplit.CWD != "/home/dev/app" {
		t.Fatalf("inactive pane split did not inherit target pane spec: %+v (sshTab=%s)", inactiveWSLSplit, sshTab.ID)
	}
}

func TestMultiPaneFindIsolationAndFocusSync(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1200, 600)
	defer tt.Close()
	tt.Frame()

	pane1 := sh.Workspace().ActivePaneID()
	tab, err := sh.SplitActivePane(ctx, termcontract.SplitHorizontal)
	if err != nil {
		t.Fatalf("SplitActivePane: %v", err)
	}
	pane2 := tab.ActivePaneID
	tt.Frame()

	sess1 := sh.Workspace().SessionForPane(pane1)
	sess2 := sh.Workspace().SessionForPane(pane2)
	if sess1 == nil || sess2 == nil {
		t.Fatalf("expected live sessions for both panes: sess1=%v sess2=%v", sess1, sess2)
	}
	sess1.Terminal().Feed([]byte("alpha needle line\r\n"))
	sess2.Terminal().Feed([]byte("beta other line\r\n"))

	if err := sh.Workspace().FocusPane(pane1); err != nil {
		t.Fatalf("FocusPane(pane1): %v", err)
	}
	tt.Frame()
	sh.OpenFind()
	sh.SetFindQuery("needle")
	for range 40 {
		tt.Frame()
		if st := sess1.Terminal().SearchStatus(); !st.Searching && st.Total == 1 {
			break
		}
	}
	if st := sess1.Terminal().SearchStatus(); st.Total != 1 {
		t.Fatalf("pane1 SearchStatus = %+v, want Total=1", st)
	}

	if err := sh.Workspace().FocusPane(pane2); err != nil {
		t.Fatalf("FocusPane(pane2): %v", err)
	}
	for range 20 {
		tt.Frame()
		if !sess2.Terminal().SearchStatus().Searching {
			break
		}
	}
	if st1 := sess1.Terminal().SearchStatus(); st1 != (terminal.SearchStatus{}) {
		t.Fatalf("pane1 SearchStatus leaked after focus moved to pane2: %+v", st1)
	}
	if match := sh.findState.Match.Peek(); match.Total != 0 {
		t.Fatalf("pane2 match count = %+v, want 0", match)
	}

	sh.HandleSearchStatusForSession(sess1.ID(), terminal.SearchStatus{Text: "needle", Total: 99, Selected: 1})
	if match := sh.findState.Match.Peek(); match.Total != 0 {
		t.Fatalf("stale pane1 OnSearch overwrote pane2 match counter: %+v", match)
	}

	sess2.Terminal().Feed([]byte("second needle in pane2\r\n"))
	sh.SetFindQuery("needle")
	for range 40 {
		tt.Frame()
		if st := sess2.Terminal().SearchStatus(); !st.Searching && st.Total == 1 {
			break
		}
	}
	if st := sess2.Terminal().SearchStatus(); st.Total != 1 {
		t.Fatalf("pane2 SearchStatus = %+v, want Total=1", st)
	}

	chatTabID := sh.OpenChatTab("Find Switch Chat")
	tt.Frame()
	if st2 := sess2.Terminal().SearchStatus(); st2 != (terminal.SearchStatus{}) {
		t.Fatalf("switching to chat tab %q leaked pane2 SearchStatus: %+v", chatTabID, st2)
	}

	if err := sh.SelectTab(tab.ID); err != nil {
		t.Fatalf("SelectTab(terminal): %v", err)
	}
	for range 40 {
		tt.Frame()
		if st := sess2.Terminal().SearchStatus(); !st.Searching && st.Total == 1 {
			break
		}
	}
	blankID := sh.OpenBlankTab()
	tt.Frame()
	if st2 := sess2.Terminal().SearchStatus(); st2 != (terminal.SearchStatus{}) {
		t.Fatalf("switching to blank tab %q leaked pane2 SearchStatus: %+v", blankID, st2)
	}
}

type failingCloseConn struct {
	*pipeConn
	failClose atomic.Bool
}

func (c *failingCloseConn) Close() error {
	_ = c.pipeConn.Close()
	if c.failClose.Load() {
		return errors.New("simulated handle close failure")
	}
	return nil
}

func TestCloseTabAndPaneCleanupAfterPartialRemovalError(t *testing.T) {
	ctx := context.Background()
	var (
		mu    sync.Mutex
		conns []*failingCloseConn
	)
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			c := &failingCloseConn{pipeConn: newPipeConn()}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			return c, nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tab1ID := sh.Workspace().ActiveTabID()
	tab2, err := sh.NewTab(ctx)
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	sh.setTerminalTabBinding(tab2.ID, tabWorkspaceBinding{
		ProjectID:    "proj-1",
		WorkspaceID:  "ws-1",
		WorkspaceDir: t.TempDir(),
	})

	mu.Lock()
	tab2Conn := conns[len(conns)-1]
	mu.Unlock()
	tab2Conn.failClose.Store(true)

	beforeRev := sh.tabsRev.Peek()
	if err := sh.CloseTab(tab2.ID); err == nil {
		t.Fatal("expected CloseTab to surface handle close error")
	}
	if _, ok := sh.terminalTabBinding(tab2.ID); ok {
		t.Fatal("CloseTab left stale terminalTabBinding after TabManager removed tab2")
	}
	sh.mu.RLock()
	inOrder := false
	for _, id := range sh.tabOrder {
		if id == tab2.ID {
			inOrder = true
			break
		}
	}
	sh.mu.RUnlock()
	if inOrder {
		t.Fatal("CloseTab left ghost tab2 entry in sh.tabOrder")
	}
	if sh.tabsRev.Peek() == beforeRev {
		t.Fatal("CloseTab did not bump tabsRev after partial-error removal")
	}

	splitTab, err := sh.SplitActivePane(ctx, termcontract.SplitVertical)
	if err != nil {
		t.Fatalf("SplitActivePane: %v", err)
	}
	pane2ID := splitTab.ActivePaneID
	mu.Lock()
	pane2Conn := conns[len(conns)-1]
	mu.Unlock()
	pane2Conn.failClose.Store(true)

	beforePaneRev := sh.tabsRev.Peek()
	if err := sh.closeTerminalPane(pane2ID, true); err == nil {
		t.Fatal("expected closeTerminalPane to surface handle close error")
	}
	if sh.Workspace().HasLivePane(pane2ID) {
		t.Fatal("expected pane2 removed from Workspace")
	}
	if sh.tabsRev.Peek() == beforePaneRev {
		t.Fatal("closeTerminalPane did not bump tabsRev after partial-error removal")
	}

	mu.Lock()
	tab1Conn := conns[0]
	mu.Unlock()
	tab1Conn.failClose.Store(true)
	if err := sh.CloseTab(tab1ID); err == nil {
		t.Fatal("expected CloseTab(last tab) to surface handle close error")
	}
	if sh.ActiveBlankTabID() == "" || len(sh.blankTabs.Peek()) == 0 {
		t.Fatalf("closing last terminal tab with close error did not create fallback blank tab: active=%q count=%d",
			sh.ActiveBlankTabID(), len(sh.blankTabs.Peek()))
	}
}

func TestChatSwarmClearedOnClearAndHarnessSwitchAndGuardedInSidebar(t *testing.T) {
	loadGhosttyForTest(t)

	srv := ipc.NewServer(ipc.ServerConfig{})
	unwatchedCh := make(chan string, 8)
	srv.Register(rpcv1.MethodChatSwarmWatch, func(_ context.Context, _ json.RawMessage) (any, error) {
		return swarmcore.Snapshot{HasSwarm: false}, nil
	})
	srv.Register(rpcv1.MethodChatSwarmUnwatch, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		unwatchedCh <- p.SessionID
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionClear, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"divider_item_id": "div-clear-1"}, nil
	})
	srv.Register(rpcv1.MethodChatSessionHandoff, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		DaemonDialer: func(ctx context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			cSide, sSide := net.Pipe()
			go func() { _ = srv.ServeConn(ctx, sSide) }()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	termTabID := sh.Workspace().ActiveTabID()
	paneID := sh.Workspace().ActivePaneID()
	chatTabID := sh.OpenChatTab("Agy Swarm")
	sess := sh.ChatSessionForTab(chatTabID)
	if sess == nil {
		t.Fatal("expected chat session")
	}
	sess.AgentID.Set("agy")
	sh.OpenRightSidebar(RightSubagent)
	tt.Frame()

	sh.handleSwarmEvent(sess.SessionID, swarmcore.Snapshot{
		HasSwarm:    true,
		Status:      swarmcore.StatusLive,
		Title:       "Old Swarm",
		ActiveCount: 2,
		Members:     []swarmcore.Member{{Name: "coordinator", Group: "working"}},
	})
	hasWidget := func(label string) bool {
		_, ok := tt.Find(label)
		return ok
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return hasWidget("Right Sidebar Subagent") && hasWidget("Right Sidebar Swarm") && sess.SwarmActive.Peek()
	}) {
		t.Fatal("expected separate Right Sidebar Subagent and Right Sidebar Swarm tabs with SwarmActive=true")
	}
	if err := tt.Click("Right Sidebar Swarm"); err != nil {
		t.Fatalf("Click(Right Sidebar Swarm): %v", err)
	}
	tt.Frame()
	if !hasWidget("Old Swarm") {
		t.Fatal("expected Old Swarm panel after clicking Right Sidebar Swarm")
	}

	drainUnwatched := func() {
		for {
			select {
			case <-unwatchedCh:
			default:
				return
			}
		}
	}
	drainUnwatched()

	sh.clearChatSessionAsync(sess)
	select {
	case gotID := <-unwatchedCh:
		if gotID != sess.SessionID {
			t.Fatalf("/clear unwatch session_id = %q, want %q", gotID, sess.SessionID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chat.swarm.unwatch on /clear")
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.swarmStateIfExists(sess.SessionID) == nil &&
			!sess.SwarmActive.Peek() &&
			hasWidget("Right Sidebar Subagent") &&
			!hasWidget("Right Sidebar Swarm") &&
			!hasWidget("Old Swarm")
	}) {
		t.Fatal("/clear did not clear Swarm state and restore Subagent sidebar")
	}

	sh.handleSwarmEvent(sess.SessionID, swarmcore.Snapshot{
		HasSwarm:    true,
		Status:      swarmcore.StatusLive,
		Title:       "Post Clear Swarm",
		ActiveCount: 1,
		Members:     []swarmcore.Member{{Name: "worker-1", Group: "working"}},
	})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return hasWidget("Right Sidebar Subagent") && hasWidget("Right Sidebar Swarm")
	}) {
		t.Fatal("expected new Swarm after /clear to show Right Sidebar Swarm alongside Subagent")
	}
	if err := tt.Click("Right Sidebar Swarm"); err != nil {
		t.Fatalf("Click(Right Sidebar Swarm) after /clear: %v", err)
	}
	tt.Frame()
	if !hasWidget("Post Clear Swarm") {
		t.Fatal("expected Post Clear Swarm panel after clicking Right Sidebar Swarm")
	}

	sh.swarmMu.Lock()
	delete(sh.swarmWatched, sess.SessionID)
	sh.swarmMu.Unlock()
	drainUnwatched()

	sess.AgentID.Set("claude")
	tt.Frame()
	if !hasWidget("Right Sidebar Subagent") || hasWidget("Right Sidebar Swarm") || hasWidget("Post Clear Swarm") {
		t.Fatal("stale Swarm state masked Claude Subagent sidebar before handoff cleanup")
	}

	sh.syncChatSessionAgentAsync(
		sess, "agy", "", "Default", "", false, chatui.PermissionAsk, false,
		"claude", "", "", false,
	)
	select {
	case gotID := <-unwatchedCh:
		if gotID != sess.SessionID {
			t.Fatalf("handoff unwatch session_id = %q, want %q", gotID, sess.SessionID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chat.swarm.unwatch on harness switch away from Antigravity")
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.swarmStateIfExists(sess.SessionID) == nil
	}) {
		t.Fatal("harness switch away from Antigravity leaked swarmStates entry")
	}

	sh.handleSwarmEvent(sess.SessionID, swarmcore.Snapshot{
		HasSwarm:    true,
		Status:      swarmcore.StatusLive,
		Title:       "Late Zombie Swarm",
		ActiveCount: 1,
	})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.swarmStateIfExists(sess.SessionID) == nil &&
			hasWidget("Right Sidebar Subagent") &&
			!hasWidget("Right Sidebar Swarm") &&
			!hasWidget("Late Zombie Swarm")
	}) {
		t.Fatal("late Swarm event resurrected Swarm state on Claude session")
	}

	if err := sh.SelectTab(termTabID); err != nil {
		t.Fatalf("SelectTab(term): %v", err)
	}
	paneSt := sh.swarmStateFor(paneSwarmKey(paneID))
	paneSt.ApplySnapshot(swarmcore.Snapshot{
		HasSwarm:    true,
		Status:      swarmcore.StatusLive,
		Title:       "Terminal Pane Swarm",
		ActiveCount: 1,
	})
	sh.bumpSwarmHint()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return hasWidget("Right Sidebar Swarm") && hasWidget("Terminal Pane Swarm")
	}) {
		t.Fatal("terminal pane Swarm state should still render Right Sidebar Swarm and panel")
	}
}

func TestSubagentSidebarMemoAvoidsRemountOnLiveSwarmTicks(t *testing.T) {
	loadGhosttyForTest(t)

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	termTabID := sh.Workspace().ActiveTabID()
	paneID := sh.Workspace().ActivePaneID()

	agyTabID := sh.OpenChatTab("Agy Live Swarm")
	agySess := sh.ChatSessionForTab(agyTabID)
	if agySess == nil {
		t.Fatal("expected Antigravity chat session")
	}
	agySess.AgentID.Set("agy")
	sh.OpenRightSidebar(RightSubagent)
	tt.Frame()

	hasWidget := func(label string) bool {
		_, ok := tt.Find(label)
		return ok
	}
	if !hasWidget("Right Sidebar Subagent") || hasWidget("Right Sidebar Swarm") {
		t.Fatal("expected initial Subagent sidebar before Swarm becomes active")
	}

	makeSnap := func(rev uint64, title string, active int, posts int) swarmcore.Snapshot {
		list := make([]swarmcore.Post, 0, posts)
		for i := 1; i <= posts; i++ {
			list = append(list, swarmcore.Post{
				Seq:   i,
				Agent: "worker-1",
				Text:  "progress update",
			})
		}
		return swarmcore.Snapshot{
			HasSwarm:    true,
			Revision:    rev,
			Status:      swarmcore.StatusLive,
			Title:       title,
			ActiveCount: active,
			TotalPosts:  posts,
			Members: []swarmcore.Member{
				{Name: "coordinator", Group: swarmcore.GroupCoordinator},
				{Name: "worker-1", Group: swarmcore.GroupActive},
			},
			Posts: list,
		}
	}

	agySt := sh.swarmStateFor(agySess.SessionID)
	agySt.Snapshot.Set(makeSnap(1, "Live Swarm", 2, 12))
	sh.bumpSwarmHint()
	tt.Frame()

	if !hasWidget("Right Sidebar Subagent") || !hasWidget("Right Sidebar Swarm") {
		t.Fatal("expected both Right Sidebar Subagent and Right Sidebar Swarm tabs after HasSwarm transitioned false -> true")
	}
	if err := tt.Click("Right Sidebar Swarm"); err != nil {
		t.Fatalf("Click(Right Sidebar Swarm): %v", err)
	}
	tt.Frame()
	if !hasWidget("Live Swarm") {
		t.Fatal("expected Live Swarm panel after selecting Right Sidebar Swarm")
	}

	agySt.GraphSpeed.Set(0.5)
	agySt.ActiveTab.Set(swarmui.TabGraph)
	tt.Frame()
	if err := tt.Click("Play or pause replay"); err != nil {
		t.Fatalf("Click(Play or pause replay): %v", err)
	}
	tt.Frame()
	if !agySt.GraphPlaying.Peek() {
		t.Fatal("expected Graph replay to start before live Swarm ticks")
	}
	if err := tt.Focus("Play or pause replay"); err != nil {
		t.Fatalf("Focus(Play or pause replay): %v", err)
	}
	tt.Frame()
	if !tt.Focused("Play or pause replay") {
		t.Fatal("expected Play or pause replay button to hold focus")
	}

	for rev := uint64(2); rev <= 4; rev++ {
		agySt.Snapshot.Set(makeSnap(rev, "Live Swarm Tick", 2, 12+int(rev)))
		sh.bumpSwarmHint()
		tt.Frame()
		if !agySt.GraphPlaying.Peek() {
			t.Fatalf("live Swarm tick rev=%d unmounted Graph tab and stopped playback", rev)
		}
		if !tt.Focused("Play or pause replay") {
			t.Fatalf("live Swarm tick rev=%d remounted Swarm panel and dropped focus", rev)
		}
	}
	if !hasWidget("Live Swarm Tick") {
		t.Fatal("expected in-place Swarm header update without remounting panel")
	}

	agySt.ActiveTab.Set(swarmui.TabBoard)
	tt.Frame()
	searchLabel := sh.T(i18n.KeyChatSwarmSearchPosts)
	if err := tt.Click(searchLabel); err != nil {
		t.Fatalf("Click(Board search input): %v", err)
	}
	tt.Type("abc")
	tt.Frame()
	if got := agySt.BoardQuery.Peek(); got != "abc" {
		t.Fatalf("BoardQuery before tick = %q, want %q", got, "abc")
	}
	agySt.Snapshot.Set(makeSnap(5, "Live Swarm Tick", 2, 17))
	sh.bumpSwarmHint()
	tt.Frame()
	tt.Type("def")
	tt.Frame()
	if got := agySt.BoardQuery.Peek(); got != "abcdef" {
		t.Fatalf("BoardQuery after live Swarm tick = %q, want %q (search focus lost due to remount)", got, "abcdef")
	}

	claudeTabID := sh.OpenChatTab("Claude Chat")
	claudeSess := sh.ChatSessionForTab(claudeTabID)
	if claudeSess == nil {
		t.Fatal("expected Claude chat session")
	}
	claudeSess.AgentID.Set("claude")
	claudeSess.Workers.Set([]chatui.WorkerEntry{
		{ID: "worker-claude-1", Name: "Researcher", Status: "running"},
	})
	tt.Frame()

	if !hasWidget("Right Sidebar Subagent") || !hasWidget("Stop all subagents") {
		t.Fatal("expected Claude Subagent panel with Stop all subagents button")
	}
	if err := tt.Focus("Stop all subagents"); err != nil {
		t.Fatalf("Focus(Stop all subagents): %v", err)
	}
	tt.Frame()
	if !tt.Focused("Stop all subagents") {
		t.Fatal("expected Stop all subagents button to hold focus before background Swarm ticks")
	}
	for rev := uint64(6); rev <= 8; rev++ {
		agySt.Snapshot.Set(makeSnap(rev, "Background Swarm Tick", 2, 18+int(rev)))
		sh.bumpSwarmHint()
		tt.Frame()
		if !tt.Focused("Stop all subagents") {
			t.Fatalf("background Antigravity Swarm tick rev=%d remounted Claude Subagent panel", rev)
		}
	}
	if err := tt.Focus("Right Sidebar Subagent"); err != nil {
		t.Fatalf("Focus(Right Sidebar Subagent): %v", err)
	}
	tt.Frame()
	agySt.Snapshot.Set(makeSnap(9, "Background Swarm Tick", 2, 27))
	sh.bumpSwarmHint()
	tt.Frame()
	if !tt.Focused("Right Sidebar Subagent") {
		t.Fatal("background Antigravity Swarm tick remounted Right Sidebar Subagent tab button")
	}

	if !sh.ActivateChatTab(agyTabID) {
		t.Fatalf("ActivateChatTab(%q) returned false", agyTabID)
	}
	tt.Frame()
	if !hasWidget("Right Sidebar Swarm") || !hasWidget("Background Swarm Tick") {
		t.Fatal("expected Swarm panel after switching back to Antigravity tab")
	}

	agySt.Snapshot.Set(swarmcore.Snapshot{HasSwarm: false, Revision: 10})
	tt.Frame()
	if !hasWidget("Right Sidebar Subagent") || hasWidget("Right Sidebar Swarm") || hasWidget("Background Swarm Tick") {
		t.Fatal("expected HasSwarm true -> false to switch cleanly back to Subagent panel")
	}

	agySt.Snapshot.Set(makeSnap(11, "Swarm Resumed", 1, 12))
	tt.Frame()
	if !hasWidget("Right Sidebar Swarm") || !hasWidget("Swarm Resumed") {
		t.Fatal("expected HasSwarm false -> true to switch cleanly to Swarm panel")
	}

	agySess.AgentID.Set("claude")
	tt.Frame()
	if !hasWidget("Right Sidebar Subagent") || hasWidget("Right Sidebar Swarm") || hasWidget("Swarm Resumed") {
		t.Fatal("expected harness switch away from Antigravity to switch cleanly to Subagent panel")
	}

	agySess.AgentID.Set("agy")
	tt.Frame()
	if !hasWidget("Right Sidebar Swarm") || !hasWidget("Swarm Resumed") {
		t.Fatal("expected harness switch back to Antigravity to restore Swarm panel")
	}

	if err := sh.SelectTab(termTabID); err != nil {
		t.Fatalf("SelectTab(term): %v", err)
	}
	paneSt := sh.swarmStateFor(paneSwarmKey(paneID))
	paneSt.Snapshot.Set(makeSnap(1, "Pane Swarm", 1, 12))
	sh.bumpSwarmHint()
	tt.Frame()
	if !hasWidget("Right Sidebar Swarm") || !hasWidget("Pane Swarm") {
		t.Fatal("expected terminal pane Swarm panel")
	}
	paneSt.GraphSpeed.Set(0.5)
	paneSt.ActiveTab.Set(swarmui.TabGraph)
	tt.Frame()
	if err := tt.Click("Play or pause replay"); err != nil {
		t.Fatalf("Click(Play or pause replay on pane): %v", err)
	}
	tt.Frame()
	if !paneSt.GraphPlaying.Peek() {
		t.Fatal("expected terminal pane Swarm Graph replay to start")
	}
	paneSt.Snapshot.Set(makeSnap(2, "Pane Swarm Tick", 1, 14))
	sh.bumpSwarmHint()
	tt.Frame()
	if !paneSt.GraphPlaying.Peek() {
		t.Fatal("live terminal pane Swarm tick unmounted Graph tab and stopped playback")
	}
	paneSt.Snapshot.Set(swarmcore.Snapshot{HasSwarm: false, Revision: 3})
	tt.Frame()
	if !hasWidget("Right Sidebar Subagent") || hasWidget("Right Sidebar Swarm") {
		t.Fatal("expected terminal pane HasSwarm true -> false to restore Subagent panel")
	}
}

func TestWindowManagerTearOutAndMergePreservesLiveTabs(t *testing.T) {
	loadGhosttyForTest(t)

	cfg := ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
	}
	shA, err := NewShell(cfg)
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	wm := NewWindowManager(cfg)
	wm.openWindowFn = func(*Shell, *mygo.Point, *mygo.Size) (*mygo.Window, error) { return nil, nil }
	wm.RegisterPrimary(shA)
	defer func() {
		for _, s := range wm.Shells() {
			_ = s.Close()
			wm.Unregister(s)
		}
	}()

	tab1ID := shA.Workspace().ActiveTabID()
	tab2, err := shA.NewTab(context.Background())
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	origSess := shA.Workspace().SessionForPane(tab2.ActivePaneID)
	if origSess == nil || origSess.Closed() {
		t.Fatal("expected live terminal session for tab2 before tear-out")
	}
	if !shA.CanTearOutTab(tab2.ID) {
		t.Fatal("expected tab2 detachable when window has 2 tabs")
	}

	shB, err := wm.TearOutTab(shA, tab2.ID, 40, false)
	if err != nil {
		t.Fatalf("TearOutTab(terminal): %v", err)
	}
	if len(shA.Workspace().Tabs()) != 1 || shA.Workspace().ActiveTabID() != tab1ID {
		t.Fatalf("source window tabs=%d active=%q, want 1/%q", len(shA.Workspace().Tabs()), shA.Workspace().ActiveTabID(), tab1ID)
	}
	if len(shB.Workspace().Tabs()) != 1 {
		t.Fatalf("detached window terminal tabs=%d, want 1", len(shB.Workspace().Tabs()))
	}
	movedTab := shB.Workspace().Tabs()[0]
	movedSess := shB.Workspace().SessionForPane(movedTab.ActivePaneID)
	if movedSess != origSess || movedSess.Closed() {
		t.Fatalf(
			"expected identical live TerminalSession after tear-out, got %p vs %p closed=%v",
			movedSess, origSess, movedSess == nil || movedSess.Closed(),
		)
	}
	if shB.Workspace().CreatedTerminalCount() != 0 {
		t.Fatalf("detached window should adopt existing terminal without spawning a new one, created=%d", shB.Workspace().CreatedTerminalCount())
	}
	if shB.Workspace().Budget() != shA.Workspace().Budget() {
		t.Fatal("detached window must share scrollback BudgetManager")
	}

	if err := wm.MergeTabIntoWindow(shB, shA, movedTab.ID, 0, ""); err != nil {
		t.Fatalf("MergeTabIntoWindow: %v", err)
	}
	if len(shA.Workspace().Tabs()) != 2 {
		t.Fatalf("merged window terminal tabs=%d, want 2", len(shA.Workspace().Tabs()))
	}
	if !shB.closed.Load() {
		t.Fatal("expected empty source window to close automatically after merging its sole tab")
	}
	if len(wm.Shells()) != 1 {
		t.Fatalf("live windows after merge=%d, want 1", len(wm.Shells()))
	}
	if origSess.Closed() {
		t.Fatal("live TerminalSession must remain open after round-trip tear-out and merge")
	}

	chatTabID := shA.OpenChatTab("Detached Chat")
	origChat := shA.ChatSessionForTab(chatTabID)
	if origChat == nil {
		t.Fatal("expected live ChatSession")
	}
	origChat.Draft.Set("keep draft across window")

	shChat, err := wm.TearOutTab(shA, chatTabID, 20, false)
	if err != nil {
		t.Fatalf("TearOutTab(chat): %v", err)
	}
	if got := shChat.ChatSessionForTab(chatTabID); got != origChat || got.Draft.String() != "keep draft across window" {
		t.Fatalf("expected live ChatSession + draft preserved across tear-out, got %p draft=%q", got, func() string {
			if got == nil {
				return ""
			}
			return got.Draft.String()
		}())
	}
	if err := wm.MergeTabIntoWindow(shChat, shA, chatTabID, 1, ""); err != nil {
		t.Fatalf("MergeTabIntoWindow(chat): %v", err)
	}
	if shA.ChatSessionForTab(chatTabID) != origChat || !shChat.closed.Load() {
		t.Fatal("expected chat tab merged back into shA and shChat closed")
	}

	shNew, err := wm.OpenNewWindow(shA, nil)
	if err != nil {
		t.Fatalf("OpenNewWindow: %v", err)
	}
	if len(shNew.Workspace().Tabs()) != 1 || len(wm.Shells()) != 2 {
		t.Fatalf("OpenNewWindow tabs=%d liveWindows=%d, want 1/2", len(shNew.Workspace().Tabs()), len(wm.Shells()))
	}
}

type stubWSLProbe struct {
	fn func(ctx context.Context) ([]coreprojects.DistroInfo, error)
}

func (s stubWSLProbe) ListDistros(ctx context.Context) ([]coreprojects.DistroInfo, error) {
	return s.fn(ctx)
}

func TestNewTabMenuAndBlankTabDiscoverWSL2WithoutDaemonAndStayReactive(t *testing.T) {
	loadGhosttyForTest(t)

	var (
		specMu        sync.Mutex
		launchedSpecs []termcontract.SessionLaunchSpec
		probeCalls    atomic.Int32
	)
	probeStarted := make(chan struct{}, 4)
	releaseProbe := make(chan struct{})
	var failFirst atomic.Bool
	failFirst.Store(true)

	probe := stubWSLProbe{
		fn: func(ctx context.Context) ([]coreprojects.DistroInfo, error) {
			n := probeCalls.Add(1)
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			if n == 1 && failFirst.Load() {
				return nil, errors.New("transient wsl probe error")
			}
			select {
			case <-releaseProbe:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []coreprojects.DistroInfo{
				{Name: "Ubuntu-24.04-F", State: coreprojects.DistroRunning, Version: "2", Default: true},
				{Name: "Debian", State: coreprojects.DistroStopped, Version: "2", Default: false},
				{Name: "LegacyWSL1", State: coreprojects.DistroStopped, Version: "1", Default: false},
				{Name: "docker-desktop", State: coreprojects.DistroRunning, Version: "2", Default: false},
			}, nil
		},
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		InitialMode: ModeTerminal,
		WSLProbe:    probe,
		ConnFactory: func(_ context.Context, spec termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			specMu.Lock()
			launchedSpecs = append(launchedSpecs, spec)
			specMu.Unlock()
			return newPipeConn(), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	select {
	case <-probeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for startup WSL probe")
	}

	tt := ui.NewTester(sh.View, 1360, 820)
	defer tt.Close()
	tt.Frame()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sh.wslProbeMu.Lock()
		inFly := sh.wslProbeInFly
		sh.wslProbeMu.Unlock()
		if !inFly {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := tt.Click("New Tab Menu"); err != nil {
		t.Fatalf("click New Tab Menu: %v", err)
	}
	tt.Frame()

	select {
	case <-probeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("expected New Tab Menu open to retry failed WSL probe")
	}

	close(releaseProbe)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return tt.HasText("Ubuntu-24.04-F") && tt.HasText("Debian")
	}) {
		t.Fatalf("expected open New Tab Menu to reactively show WSL 2 distros, texts=%v", tt.Texts())
	}
	if tt.HasText("LegacyWSL1") || tt.HasText("docker-desktop") {
		t.Fatalf("expected WSL 1 and docker-desktop excluded from menu, texts=%v", tt.Texts())
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("local WSL 2 discovery must preserve BasicModeClean, got %+v", d)
	}

	if err := tt.Click("Ubuntu-24.04-F"); err != nil {
		t.Fatalf("click Ubuntu-24.04-F in New Tab Menu: %v", err)
	}
	tt.Frame()
	specMu.Lock()
	gotWSLSpec := launchedSpecs[len(launchedSpecs)-1]
	specMu.Unlock()
	if gotWSLSpec.Host != termcontract.HostWSL || gotWSLSpec.WSLDistro != "Ubuntu-24.04-F" {
		t.Fatalf("launched WSL spec = %+v, want HostWSL/Ubuntu-24.04-F", gotWSLSpec)
	}

	if err := tt.Click(sh.tr.T(i18n.KeyTabsNew)); err != nil {
		t.Fatalf("click '+' new blank tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Ubuntu-24.04-F") || !tt.HasText("Debian") || !tt.HasText("WSL 2") {
		t.Fatalf("expected blank tab to immediately show locally discovered WSL 2 distros, texts=%v", tt.Texts())
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("opening blank tab with local WSL 2 distros violated BasicModeClean: %+v", d)
	}

	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local Windows"},
			{ID: "wsl:Ubuntu-24.04-F", Kind: coreprojects.EnvKindWSL, Label: "Ubuntu-24.04-F", WSLDistro: "Ubuntu-24.04-F"},
			{
				ID:        "ssh:prod",
				Kind:      coreprojects.EnvKindSSH,
				Label:     "prod-box",
				SSHConfig: &rpcv1.SSHConfig{Host: "prod.example.com"},
			},
		},
	})
	tt.Frame()

	merged := sh.availableRemoteEnvironments(false)
	if len(merged) != 3 {
		t.Fatalf("merged remote environments = %+v, want 3 deduplicated entries (2 WSL + 1 SSH)", merged)
	}
	if merged[0].ID != "wsl:Ubuntu-24.04-F" || merged[1].ID != "wsl:Debian" || merged[2].ID != "ssh:prod" {
		t.Fatalf("unexpected merged order/dedup: %+v", merged)
	}
	if !tt.HasText("prod-box") {
		t.Fatalf("expected blank tab to reactively show SSH env after SetCatalog, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestShellNonTerminalSplitBlankSwapAndCoverRemoved(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()
	st := config.DefaultSettings()
	st.Locale = config.Locale("zh-CN")

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	sh.OpenBlankTab()
	for _, tab := range sh.Workspace().Tabs() {
		if err := sh.CloseTab(tab.ID); err != nil {
			t.Fatalf("CloseTab(%q): %v", tab.ID, err)
		}
	}
	tt.Frame()
	if len(sh.Workspace().Tabs()) != 0 {
		t.Fatalf("expected 0 terminal tabs after closing initial tab, got %d", len(sh.Workspace().Tabs()))
	}

	if err := tt.Click("New Tab Menu"); err != nil {
		t.Fatalf("click New Tab Menu: %v", err)
	}
	tt.Frame()
	if !tt.HasText("左右分屏") || !tt.HasText("上下分屏") {
		t.Fatalf("expected renamed split items 左右分屏/上下分屏 in dropdown, texts=%v", tt.Texts())
	}
	if tt.HasText("向右分屏") || tt.HasText("向下分屏") || tt.HasText("终端对话浮层") {
		t.Fatalf("removed old split or cover labels must not appear in dropdown, texts=%v", tt.Texts())
	}
	if tt.HasText("交换分屏位置") {
		t.Fatalf("swap menu item should stay hidden before splitting, texts=%v", tt.Texts())
	}

	if err := tt.Click("左右分屏"); err != nil {
		t.Fatalf("click 左右分屏 on blank tab: %v", err)
	}
	tt.Frame()
	if sh.Mode() != ModeSplit || sh.Inspector() != PaneBlank || sh.SplitDirection() != termcontract.SplitHorizontal {
		t.Fatalf("expected ModeSplit+PaneBlank+Horizontal, got mode=%q insp=%q dir=%q",
			sh.Mode(), sh.Inspector(), sh.SplitDirection())
	}
	if sh.ActiveBlankTabID() == "" {
		t.Fatal("blank tab must stay active on left half when splitting")
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("blank split violated BasicModeClean: %+v", d)
	}

	swapBtnBefore, okSwap := tt.Find("Swap split panes")
	if !okSwap {
		t.Fatal("expected Swap split panes button in PaneBlank split header")
	}
	if swapBtnBefore.X < 640 {
		t.Fatalf("expected unswapped split header on right half (X>=640), got %+v", swapBtnBefore)
	}
	if err := tt.Click("Swap split panes"); err != nil {
		t.Fatalf("click Swap split panes (left/right): %v", err)
	}
	tt.Frame()
	if !sh.SplitSwapped() {
		t.Fatal("expected SplitSwapped=true after clicking Swap split panes")
	}
	swapBtnAfter, okSwap := tt.Find("Swap split panes")
	if !okSwap || swapBtnAfter.X >= 640 {
		t.Fatalf("expected swapped split header moved to left half (X<640), got %+v (ok=%v)", swapBtnAfter, okSwap)
	}

	if err := tt.Click("New Tab Menu"); err != nil {
		t.Fatalf("open New Tab Menu while split: %v", err)
	}
	tt.Frame()
	if !tt.HasText("交换分屏位置") {
		t.Fatalf("expected 交换分屏位置 visible in dropdown while split, texts=%v", tt.Texts())
	}
	if err := tt.Click("上下分屏"); err != nil {
		t.Fatalf("click 上下分屏: %v", err)
	}
	tt.Frame()
	if sh.SplitDirection() != termcontract.SplitVertical || sh.Inspector() != PaneBlank {
		t.Fatalf("expected vertical PaneBlank split, got dir=%q insp=%q", sh.SplitDirection(), sh.Inspector())
	}
	yBefore := swapBtnY(t, tt)
	if !sh.SwapSplitPanes() {
		t.Fatal("SwapSplitPanes vertical returned false")
	}
	tt.Frame()
	yAfter := swapBtnY(t, tt)
	if (yBefore < 380 && yAfter < 380) || (yBefore >= 380 && yAfter >= 380) {
		t.Fatalf("vertical swap did not move split pane across top/bottom halves: yBefore=%.1f yAfter=%.1f", yBefore, yAfter)
	}

	if sh.OpenSplitChat("Blank Sidekick") == nil {
		t.Fatal("OpenSplitChat on blank tab returned nil")
	}
	tt.Frame()
	if sh.ActiveBlankTabID() == "" || sh.Mode() != ModeSplit || sh.Inspector() != PaneChat {
		t.Fatalf("OpenSplitChat on blank tab must preserve blank tab alongside PaneChat: blank=%q mode=%q insp=%q",
			sh.ActiveBlankTabID(), sh.Mode(), sh.Inspector())
	}
	sh.CloseSplitChat()
	tt.Frame()

	chatTabID := sh.OpenChatTab("No-Term Chat")
	tt.Frame()
	if _, err := sh.SplitActivePane(ctx, termcontract.SplitHorizontal); err != nil {
		t.Fatalf("SplitActivePane on chat tab: %v", err)
	}
	tt.Frame()
	if sh.ActiveChatTabID() != chatTabID || sh.Mode() != ModeSplit || sh.Inspector() != PaneBlank {
		t.Fatalf("SplitActivePane on chat tab must keep chat tab + open PaneBlank: chat=%q mode=%q insp=%q",
			sh.ActiveChatTabID(), sh.Mode(), sh.Inspector())
	}

	if _, err := sh.launchProfileInSplitPane(LocalShellProfile{Kind: termcontract.ShellPwsh}, sh.NewTabScope()); err != nil {
		t.Fatalf("launchProfileInSplitPane: %v", err)
	}
	tt.Frame()
	if sh.Mode() != ModeSplit || sh.Inspector() != PaneTerminal || len(sh.Workspace().Tabs()) != 1 {
		t.Fatalf("launching shell inside PaneBlank must show PaneTerminal: mode=%q insp=%q tabs=%d",
			sh.Mode(), sh.Inspector(), len(sh.Workspace().Tabs()))
	}
	if sh.ActiveChatTabID() != chatTabID {
		t.Fatalf("launching shell inside PaneBlank must preserve primary chat tab %q, got %q",
			chatTabID, sh.ActiveChatTabID())
	}

	termTabID := sh.Workspace().Tabs()[0].ID
	if err := sh.SelectTab(termTabID); err != nil {
		t.Fatalf("SelectTab(termTabID): %v", err)
	}
	tt.Frame()
	if sh.Mode() != ModeTerminal {
		t.Fatalf("selecting terminal tab must leave PaneTerminal split to avoid double mount, mode=%q insp=%q",
			sh.Mode(), sh.Inspector())
	}

	if _, err := sh.SplitActivePane(ctx, termcontract.SplitHorizontal); err != nil {
		t.Fatalf("SplitActivePane on terminal tab: %v", err)
	}
	tt.Frame()
	tabBefore, _ := sh.Workspace().Manager().Tab(termTabID)
	firstBefore, secondBefore := tabBefore.Root.First.ID, tabBefore.Root.Second.ID
	if !sh.CanSwapSplitPanes() || !sh.SwapSplitPanes() {
		t.Fatal("SwapSplitPanes must swap active terminal split panes")
	}
	tt.Frame()
	tabAfter, _ := sh.Workspace().Manager().Tab(termTabID)
	if tabAfter.Root.First.ID != secondBefore || tabAfter.Root.Second.ID != firstBefore {
		t.Fatalf("terminal split swap order = (%q, %q), want (%q, %q)",
			tabAfter.Root.First.ID, tabAfter.Root.Second.ID, secondBefore, firstBefore)
	}

	sh.OpenSettings()
	if err := sh.CloseTab(termTabID); err != nil {
		t.Fatalf("CloseTab(termTabID): %v", err)
	}
	sh.CloseChatTab(chatTabID)
	sh.OpenSettings()
	tt.Frame()
	if _, err := sh.SplitActivePane(ctx, termcontract.SplitVertical); err != nil {
		t.Fatalf("SplitActivePane from settings with 0 terminal tabs: %v", err)
	}
	tt.Frame()
	if sh.SettingsActive() || sh.ActiveBlankTabID() == "" || sh.Mode() != ModeSplit ||
		sh.Inspector() != PaneBlank || sh.SplitDirection() != termcontract.SplitVertical {
		t.Fatalf("SplitActivePane from settings failed: settings=%v blank=%q mode=%q insp=%q dir=%q",
			sh.SettingsActive(), sh.ActiveBlankTabID(), sh.Mode(), sh.Inspector(), sh.SplitDirection())
	}
	assertReactiveClean(t, tt)
}

func swapBtnY(t *testing.T, tt *ui.Tester) float32 {
	t.Helper()
	r, ok := tt.Find("Swap split panes")
	if !ok {
		t.Fatal("Swap split panes button not found")
	}
	return r.Y
}

func TestChatTabTitleBarIconTracksHarness(t *testing.T) {
	loadGhosttyForTest(t)
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Harness Tab")
	sess := sh.ChatSessionForTab(tabID)
	if sess == nil {
		t.Fatal("expected chat session for tab")
	}

	cases := []struct {
		agent string
		want  string
	}{
		{"antigravity", icons.ProviderAntigravity},
		{"agy", icons.ProviderAntigravity},
		{"claude", icons.ProviderClaude},
		{"pi", icons.ProviderPi},
		{"codex", icons.ProviderCodex},
		{"hermes", icons.ProviderHermes},
		{"opencode", icons.CodeFile},
		{"agui", icons.Globe},
	}
	for _, tc := range cases {
		sess.AgentID.Set(tc.agent)
		tt.Frame()
		var gotIcon string
		ui.Untrack(func() struct{} {
			for _, it := range sh.titleBarTabs() {
				if it.ID == tabID {
					gotIcon = it.Icon
					break
				}
			}
			return struct{}{}
		})
		if gotIcon != tc.want {
			t.Fatalf("chat tab icon for agent %q = %q, want %q", tc.agent, gotIcon, tc.want)
		}
	}
	assertReactiveClean(t, tt)
}

func TestTearOutTabCleansSourceSwarmAndSessionMaps(t *testing.T) {
	cfg := ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
	}
	src, err := NewShell(cfg)
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	wm := NewWindowManager(cfg)
	wm.openWindowFn = func(_ *Shell, _ *mygo.Point, _ *mygo.Size) (*mygo.Window, error) { return nil, nil }
	wm.RegisterPrimary(src)
	defer func() {
		for _, sh := range wm.Shells() {
			_ = sh.Close()
			wm.Unregister(sh)
		}
	}()

	tab2, err := src.NewTab(context.Background())
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	src.swarmStateFor(paneSwarmKey(tab2.ActivePaneID))
	dstTerm, err := wm.TearOutTab(src, tab2.ID, 0, false)
	if err != nil {
		t.Fatalf("TearOutTab terminal: %v", err)
	}
	if src.swarmStateIfExists(paneSwarmKey(tab2.ActivePaneID)) != nil {
		t.Fatal("TearOutTab leaked pane swarm state in source shell")
	}

	chatTabID := src.OpenChatTab("Transfer Chat")
	chatSess := src.ChatSessionForTab(chatTabID)
	src.nextCanvasListSeq(chatSess.SessionID)
	src.swarmStateFor(chatSess.SessionID)
	dstChat, err := wm.TearOutTab(src, chatTabID, 0, false)
	if err != nil {
		t.Fatalf("TearOutTab chat: %v", err)
	}
	if src.swarmStateIfExists(chatSess.SessionID) != nil {
		t.Fatal("TearOutTab leaked chat swarm state in source shell")
	}
	if src.canvasListSeq(chatSess.SessionID) != 0 {
		t.Fatal("TearOutTab leaked sessionCanvas state in source shell")
	}
	if pendingChatUI.isClosed(chatSess) {
		t.Fatal("TearOutTab must not permanently close pendingChatUI for transferred session")
	}

	_ = dstTerm.Close()
	wm.Unregister(dstTerm)
	_ = dstChat.Close()
	wm.Unregister(dstChat)
	if err := src.Close(); err != nil {
		t.Fatalf("src.Close: %v", err)
	}
	src.mu.RLock()
	leakedTabs := len(src.tabWorkspace) + len(src.chatBindings) + len(src.tabOrder)
	src.mu.RUnlock()
	if leakedTabs != 0 {
		t.Fatalf("src.Close leaked tab maps/order: %d", leakedTabs)
	}
}

func TestAdaptiveBackoffSchedules(t *testing.T) {
	checkSeq := func(name string, base, maxInt time.Duration, want []time.Duration) {
		t.Helper()
		cur := base
		for i, w := range want {
			cur = nextAdaptiveInterval(cur, base, maxInt)
			if cur != w {
				t.Fatalf("%s step %d = %v, want %v", name, i, cur, w)
			}
		}
	}
	checkSeq("files-local", filesPollLocalBase, filesPollMaxInterval, []time.Duration{
		4 * time.Second, 8 * time.Second, 15 * time.Second, 15 * time.Second,
	})
	checkSeq("files-remote", filesPollRemoteBase, filesPollMaxInterval, []time.Duration{
		6 * time.Second, 12 * time.Second, 15 * time.Second, 15 * time.Second,
	})
	checkSeq("git-local", 1500*time.Millisecond, gitPollMaxInterval, []time.Duration{
		3 * time.Second, 6 * time.Second, 6 * time.Second,
	})
	checkSeq("git-wsl", 2*time.Second, gitPollMaxInterval, []time.Duration{
		4 * time.Second, 6 * time.Second, 6 * time.Second,
	})
	checkSeq("config-watch", defaultConfigWatchPeriod, defaultConfigWatchMaxPeriod, []time.Duration{
		5 * time.Second, 10 * time.Second, 10 * time.Second,
	})

	wantSwarm := []time.Duration{
		2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 20 * time.Second,
	}
	step := 0
	for i, w := range wantSwarm {
		var d time.Duration
		d, step = paneSwarmDiscoverDelay(step)
		if d != w {
			t.Fatalf("swarm step %d = %v, want %v", i, d, w)
		}
	}
}

func TestFilesAndGitPollersSuppressWhenWindowInactive(t *testing.T) {
	loadGhosttyForTest(t)

	wsDir := t.TempDir()
	gitSvc := &scriptedGitService{
		status: wscontract.RepoStatus{Branch: "main"},
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	var fileReads atomic.Int32
	sh.wb.filesModel.SetHost(sh.wb.host, sh.wb.mapper, files.DirReaderFunc(func(_ context.Context, _ string) ([]files.DirEntry, error) {
		fileReads.Add(1)
		return []files.DirEntry{{Name: "main.go"}}, nil
	}))
	if err := sh.wb.filesModel.SetRoot(context.Background(), wsDir); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}
	sh.wb.filesPollInterval = 25 * time.Millisecond
	sh.wb.gitPollInterval = 25 * time.Millisecond

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	sh.OpenLeftPane(LeftFiles)
	sh.ToggleGitReview()
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return fileReads.Load() >= 2 && gitSvc.callCount() >= 1 }) {
		t.Fatalf("pollers did not start while window active: files=%d git=%d", fileReads.Load(), gitSvc.callCount())
	}

	sh.setWindowInactive(true)
	tt.Frame()
	waitUntilFrame(tt, 2*time.Second, func() bool {
		sh.wb.gitRefreshMu.Lock()
		inFlight := sh.wb.gitRefreshInFlight
		sh.wb.gitRefreshMu.Unlock()
		return !inFlight && !sh.wb.filesRefreshInFlight.Load()
	})
	pausedFiles := fileReads.Load()
	pausedGit := gitSvc.callCount()
	time.Sleep(85 * time.Millisecond)
	tt.Frame()
	if got := fileReads.Load(); got != pausedFiles {
		t.Fatalf("files poller ran while window inactive: before=%d after=%d", pausedFiles, got)
	}
	if got := gitSvc.callCount(); got != pausedGit {
		t.Fatalf("git poller ran while window inactive: before=%d after=%d", pausedGit, got)
	}

	sh.setWindowInactive(false)
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return fileReads.Load() > pausedFiles && gitSvc.callCount() > pausedGit }) {
		t.Fatalf("pollers did not resume after window focus: files=%d/%d git=%d/%d",
			fileReads.Load(), pausedFiles, gitSvc.callCount(), pausedGit)
	}
}

func TestWindowPausedTriggersBackgroundReclaimAndTrimsIdleCaches(t *testing.T) {
	loadGhosttyForTest(t)

	wsDir := t.TempDir()
	samplePath := filepath.Join(wsDir, "sample.txt")
	if err := os.WriteFile(samplePath, []byte("hello idle trim\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	now := time.Now()
	sh.fileIndex.mu.Lock()
	sh.fileIndex.entries = map[string]*fileIndexEntry{
		"stale":    {items: []chatui.PickerItem{{ID: "f:a"}}, updatedAt: now.Add(-workspaceFileIndexTTL - time.Second)},
		"fresh":    {items: []chatui.PickerItem{{ID: "f:b"}}, updatedAt: now.Add(-time.Second)},
		"scanning": {scanning: true, updatedAt: now.Add(-time.Hour)},
	}
	sh.fileIndex.mu.Unlock()

	link, err := preview.ResolveLink(samplePath, wsDir, sh.wb.host, sh.wb.mapper)
	if err != nil {
		t.Fatalf("ResolveLink: %v", err)
	}
	if err := sh.wb.previewState.OpenLink(context.Background(), link); err != nil {
		t.Fatalf("OpenLink: %v", err)
	}
	if sh.wb.previewState.Mode() == preview.ModeEmpty {
		t.Fatal("expected previewState populated before trimIdleCaches")
	}

	sh.trimIdleCaches()
	tt.Frame()

	sh.fileIndex.mu.Lock()
	_, hasStale := sh.fileIndex.entries["stale"]
	_, hasFresh := sh.fileIndex.entries["fresh"]
	_, hasScanning := sh.fileIndex.entries["scanning"]
	sh.fileIndex.mu.Unlock()
	if hasStale || !hasFresh || !hasScanning {
		t.Fatalf("unexpected fileIndex entries after trimIdleCaches: stale=%v fresh=%v scanning=%v",
			hasStale, hasFresh, hasScanning)
	}
	if sh.wb.previewState.Mode() != preview.ModeEmpty {
		t.Fatalf("expected hidden preview buffer cleared by trimIdleCaches, got mode=%v", sh.wb.previewState.Mode())
	}

	if err := sh.OpenPreviewPath(context.Background(), samplePath, wsDir); err != nil {
		t.Fatalf("OpenPreviewPath: %v", err)
	}
	tt.Frame()
	sh.trimIdleCaches()
	tt.Frame()
	if sh.wb.previewState.Mode() == preview.ModeEmpty {
		t.Fatal("trimIdleCaches must not clear an actively visible preview pane")
	}

	sh.applyWindowPausedUI(true)
	sh.reclaimMu.Lock()
	hasTimer := sh.reclaimTimer != nil
	forceWS := sh.pendingForceWSTrim
	sh.reclaimMu.Unlock()
	if !hasTimer || !forceWS {
		t.Fatalf("applyWindowPausedUI(true) must schedule background memory reclaim: timer=%v forceWS=%v", hasTimer, forceWS)
	}
}

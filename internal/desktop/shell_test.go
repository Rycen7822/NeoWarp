package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/diag"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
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

	uiTheme := CampbellUITheme()
	if uiTheme.Background != theme.ToStyleColor(pal.Raw.Background.Solid()) ||
		uiTheme.Text != theme.ToStyleColor(pal.TextMain) ||
		uiTheme.Accent != theme.ToStyleColor(pal.Raw.Accent.Solid()) {
		t.Fatalf("CampbellUITheme mismatch: bg=%+v fg=%+v accent=%+v",
			uiTheme.Background, uiTheme.Text, uiTheme.Accent)
	}

	edTheme := CampbellEditorTheme(uiTheme)
	if edTheme.Background != theme.ToStyleColor(pal.Raw.Background.Solid()) ||
		edTheme.Cursor != theme.ToStyleColor(pal.Raw.EffectiveCursor().Solid()) {
		t.Fatalf("CampbellEditorTheme mismatch: bg=%+v cursor=%+v", edTheme.Background, edTheme.Cursor)
	}
}

func TestNoHardcodedRGBHexInDesktopShell(t *testing.T) {
	hexRe := regexp.MustCompile(`#[0-9A-Fa-f]{6}\b`)
	for _, name := range []string{"theme.go", "shell.go", "findbar.go"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if m := hexRe.Find(data); m != nil {
			t.Fatalf("%s contains hardcoded RGB hex literal %q; must derive via internal/desktop/theme", name, m)
		}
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

func TestShellViewSwitchSplitEditorDiff(t *testing.T) {
	loadGhosttyForTest(t)
	sh, err := NewShell(ShellConfig{
		ConnFactory: pipeConnFactory,
		EditorText:  "package demo\nfunc hello() {}\n",
		DiffOld:     "alpha\nbeta\ngamma\n",
		DiffNew:     "alpha\nbeta-changed\ngamma\n",
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1200, 640)
	tt.Frame()

	if sh.Mode() != ModeSplit {
		t.Fatalf("initial mode = %q, want %q", sh.Mode(), ModeSplit)
	}
	if !tt.HasText("NeoWarp") {
		t.Fatal("expected titlebar brand text 'NeoWarp'")
	}

	if err := tt.Click("DiffView"); err != nil {
		t.Fatalf("click DiffView: %v", err)
	}
	tt.Frame()
	if sh.Inspector() != PaneDiff {
		t.Fatalf("inspector = %q, want %q", sh.Inspector(), PaneDiff)
	}
	if hs := sh.DiffState().Hunks(); len(hs) != 1 {
		t.Fatalf("DiffState().Hunks() = %+v, want 1 hunk", hs)
	}

	for _, tc := range []struct {
		button string
		want   ViewMode
	}{
		{"View Terminal", ModeTerminal},
		{"View Editor", ModeEditor},
		{"View Diff", ModeDiff},
		{"View Split", ModeSplit},
	} {
		if err := tt.Click(tc.button); err != nil {
			t.Fatalf("click %q: %v", tc.button, err)
		}
		tt.Frame()
		if sh.Mode() != tc.want {
			t.Fatalf("mode after clicking %q = %q, want %q", tc.button, sh.Mode(), tc.want)
		}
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

	// Open FindBar with Cmd/Ctrl+F.
	if err := tt.Focus("Terminal"); err != nil {
		t.Fatalf("focus Terminal: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !sh.FindOpen() {
		t.Fatal("FindBar did not open on Cmd/Ctrl+F")
	}

	// Type search query into focused kit.FindBar input and settle search.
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

	// Non-matching query displays "0/0".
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

	if err := tt.Click(sh.tr.T(i18n.KeyFindTitle)); err != nil {
		t.Fatalf("click Find button: %v", err)
	}
	tt.Frame()
	if !sh.FindOpen() {
		t.Fatal("FindBar did not open via Find button")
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

	// 1. Multi-tab open, split, close, and undo-close inside Shell.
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

	// 2. CommandPalette opens and executes theme & locale switch cleanly.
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

	// 3. PrepareLaunchSpec wires native OpenSSH and WSL bootstrap cleanly.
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

	// 4. Closing shell persists layout.json + settings.json; reopening restores dormant tabs.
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
	// Activating the dormant restored tab materializes its terminal on demand.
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

	// 5. RecoverPanic writes sanitized crash JSON report without leaking secrets.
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

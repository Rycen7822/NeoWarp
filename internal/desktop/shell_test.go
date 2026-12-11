package desktop

import (
	"bytes"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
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

func loadGhosttyForTest(t *testing.T) {
	t.Helper()
	if err := terminal.Load(); err != nil {
		t.Fatalf("terminal.Load failed (set MYGO_GHOSTTY_VT): %v", err)
	}
}

func TestDefaultTerminalOptionsAndCampbellTheme(t *testing.T) {
	opts := DefaultTerminalOptions(nil, nil)
	if opts.Scrollback != 4*1024*1024 {
		t.Fatalf("Scrollback = %d, want %d (4 MiB)", opts.Scrollback, 4*1024*1024)
	}
	if opts.ImageLimit != -1 {
		t.Fatalf("ImageLimit = %d, want -1", opts.ImageLimit)
	}
	if opts.Theme == nil {
		t.Fatal("DefaultTerminalOptions().Theme is nil")
	}
	if opts.Theme.Background != s.Hex(CampbellBackground) {
		t.Fatalf("terminal background = %+v, want %s", opts.Theme.Background, CampbellBackground)
	}
	if opts.Theme.Foreground != s.Hex(CampbellForeground) {
		t.Fatalf("terminal foreground = %+v, want %s", opts.Theme.Foreground, CampbellForeground)
	}

	uiTheme := CampbellUITheme()
	if uiTheme.Background != s.Hex(CampbellBackground) ||
		uiTheme.Text != s.Hex(CampbellForeground) ||
		uiTheme.Accent != s.Hex(CampbellAccent) {
		t.Fatalf("CampbellUITheme mismatch: bg=%+v fg=%+v accent=%+v",
			uiTheme.Background, uiTheme.Text, uiTheme.Accent)
	}

	edTheme := CampbellEditorTheme(uiTheme)
	if edTheme.Background != s.Hex(CampbellBackground) || edTheme.Cursor != s.Hex(CampbellAccent) {
		t.Fatalf("CampbellEditorTheme mismatch: bg=%+v cursor=%+v", edTheme.Background, edTheme.Cursor)
	}
}

func TestMainWindowOptionsNativeOnly(t *testing.T) {
	loadGhosttyForTest(t)
	sh, err := NewShell(ShellConfig{TerminalConn: newPipeConn()})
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
		TerminalConn: newPipeConn(),
		EditorText:   "package demo\nfunc hello() {}\n",
		DiffOld:      "alpha\nbeta\ngamma\n",
		DiffNew:      "alpha\nbeta-changed\ngamma\n",
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1024, 640)
	tt.Frame()

	if sh.Mode() != ModeSplit {
		t.Fatalf("initial mode = %q, want %q", sh.Mode(), ModeSplit)
	}
	if !tt.HasText("NeoWarp") {
		t.Fatal("expected titlebar brand text 'NeoWarp'")
	}

	// Switch split inspector pane from Code to DiffView and verify diff hunks.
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

	// Cycle all top-level view modes: Terminal -> Editor -> Diff -> Split.
	for _, tc := range []struct {
		button string
		want   ViewMode
	}{
		{"Terminal", ModeTerminal},
		{"Editor", ModeEditor},
		{"Diff", ModeDiff},
		{"Split", ModeSplit},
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
		TerminalConn: newPipeConn(),
		InitialMode:  ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 800, 480)
	tt.Frame()

	// Feed terminal output containing 3 distinct case-insensitive matches.
	var out strings.Builder
	out.WriteString("first NEEDLE line\r\n")
	for range 30 {
		out.WriteString("filler output row\r\n")
	}
	out.WriteString("second needle line\r\n")
	out.WriteString("third Needle prompt\r\n")
	sh.Terminal().Feed([]byte(out.String()))
	tt.Frame()

	// Open FindBar with Ctrl+F (Windows/Linux) / Cmd+F (macOS) while terminal has focus.
	if err := tt.Focus("Terminal"); err != nil {
		t.Fatalf("focus Terminal: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !sh.FindOpen() {
		t.Fatal("FindBar did not open on Cmd/Ctrl+F")
	}

	// Type search query into focused FindBar input and drive frames until search settles.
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
	if !tt.HasText("1 of 3") {
		t.Fatalf("FindBar status text missing '1 of 3'; texts=%v", tt.Texts())
	}

	// SearchNext via Next button -> moves to match 2 of 3.
	if err := tt.Click("Next"); err != nil {
		t.Fatalf("click Next: %v", err)
	}
	tt.Frame()
	if got := sh.Terminal().SearchStatus().Selected; got != 2 {
		t.Fatalf("after Next, Selected = %d, want 2", got)
	}
	if !tt.HasText("2 of 3") {
		t.Fatalf("FindBar status text missing '2 of 3'; texts=%v", tt.Texts())
	}

	// SearchPrevious via Prev button -> returns to match 1 of 3.
	if err := tt.Click("Prev"); err != nil {
		t.Fatalf("click Prev: %v", err)
	}
	tt.Frame()
	if got := sh.Terminal().SearchStatus().Selected; got != 1 {
		t.Fatalf("after Prev, Selected = %d, want 1", got)
	}

	// Keyboard Enter -> Next (2 of 3), Shift+Enter -> Prev (1 of 3), F3 -> Next (2 of 3).
	if err := tt.Focus("Find in terminal"); err != nil {
		t.Fatalf("focus Find input: %v", err)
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

	// Non-matching query displays "No matches".
	sh.SetFindQuery("definitely-not-present-token")
	for range 20 {
		tt.Frame()
		if !sh.Terminal().SearchStatus().Searching {
			break
		}
	}
	tt.Frame()
	if !tt.HasText("No matches") {
		t.Fatalf("FindBar missing 'No matches' indicator; texts=%v", tt.Texts())
	}

	// Escape closes FindBar and calls terminal.EndSearch().
	if err := tt.Focus("Find in terminal"); err != nil {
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

	// Clicking Find button re-opens FindBar, and Close button closes it cleanly.
	if err := tt.Click("Find"); err != nil {
		t.Fatalf("click Find: %v", err)
	}
	tt.Frame()
	if !sh.FindOpen() {
		t.Fatal("FindBar did not open via Find button")
	}
	if err := tt.Click("Close"); err != nil {
		t.Fatalf("click Close: %v", err)
	}
	tt.Frame()
	if sh.FindOpen() {
		t.Fatal("FindBar remained open after Close button")
	}

	assertReactiveClean(t, tt)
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

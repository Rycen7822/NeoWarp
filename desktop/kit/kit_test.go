package kit

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func sampleCampbellTokens() Tokens {
	raw := theme.ThemeInput{
		ID:         theme.DefaultDarkThemeID,
		Name:       "Windows Terminal Campbell",
		IsLight:    false,
		Background: theme.RGB(0x0C, 0x0C, 0x0C),
		Foreground: theme.RGB(0xCC, 0xCC, 0xCC),
		Accent:     theme.RGB(0x3B, 0x78, 0xFF),
		Cursor:     theme.RGB(0xFF, 0xFF, 0xFF),
		ANSI: theme.Ansi16{
			Normal: theme.Ansi8{
				Black:   theme.RGB(0x0C, 0x0C, 0x0C),
				Red:     theme.RGB(0xC5, 0x0F, 0x1F),
				Green:   theme.RGB(0x13, 0xA1, 0x0E),
				Yellow:  theme.RGB(0xC1, 0x9C, 0x00),
				Blue:    theme.RGB(0x00, 0x37, 0xDA),
				Magenta: theme.RGB(0x88, 0x17, 0x98),
				Cyan:    theme.RGB(0x3A, 0x96, 0xDD),
				White:   theme.RGB(0xCC, 0xCC, 0xCC),
			},
			Bright: theme.Ansi8{
				Black:   theme.RGB(0x76, 0x76, 0x76),
				Red:     theme.RGB(0xE7, 0x48, 0x56),
				Green:   theme.RGB(0x16, 0xC6, 0x0C),
				Yellow:  theme.RGB(0xF9, 0xF1, 0xA5),
				Blue:    theme.RGB(0x3B, 0x78, 0xFF),
				Magenta: theme.RGB(0xB4, 0x00, 0x9E),
				Cyan:    theme.RGB(0x61, 0xD6, 0xD6),
				White:   theme.RGB(0xF2, 0xF2, 0xF2),
			},
		},
	}

	pal := theme.DerivedPalette{
		Surface1:            theme.RGB(0x15, 0x15, 0x15),
		Surface2:            theme.RGB(0x1F, 0x1F, 0x1F),
		Surface3:            theme.RGB(0x28, 0x28, 0x28),
		Neutral4:            theme.RGB(0x32, 0x32, 0x32),
		Neutral5:            theme.RGB(0x58, 0x58, 0x58),
		Neutral6:            theme.RGB(0x81, 0x81, 0x81),
		Neutral7:            theme.RGB(0xB8, 0xB8, 0xB8),
		TextMain:            theme.RGB(0xCC, 0xCC, 0xCC).WithAlpha(0xE5),
		TextSub:             theme.RGB(0xCC, 0xCC, 0xCC).WithAlpha(0x99),
		TextHint:            theme.RGB(0xCC, 0xCC, 0xCC).WithAlpha(0x66),
		TextDisabled:        theme.RGB(0xCC, 0xCC, 0xCC).WithAlpha(0x33),
		ButtonHover:         theme.RGB(0x52, 0x52, 0x52),
		ButtonActive:        theme.RGB(0x09, 0x09, 0x09),
		AccentHover:         theme.RGB(0x49, 0x80, 0xF9),
		AccentActive:        theme.RGB(0x2F, 0x60, 0xCC),
		AccentText:          theme.RGB(0x0C, 0x0C, 0x0C).WithAlpha(0xE5),
		AccentOverlay:       theme.RGB(0x3B, 0x78, 0xFF).WithAlpha(0x3F),
		TextSelection:       theme.RGB(0x76, 0xA7, 0xFA).WithAlpha(0x66),
		Outline:             theme.RGB(0xCC, 0xCC, 0xCC).WithAlpha(0x19),
		InactivePaneOverlay: theme.RGB(0xCC, 0xCC, 0xCC).WithAlpha(0x19),
		SplitPaneBorder:     theme.RGB(0xCC, 0xCC, 0xCC).WithAlpha(0x26),
		UnfocusedHeaderDim:  theme.RGB(0x0C, 0x0C, 0x0C).WithAlpha(0x72),
		StatusWarning:       theme.RGB(0xC2, 0x80, 0x00),
		StatusError:         theme.RGB(0xBC, 0x36, 0x2A),
		StatusYellow:        theme.RGB(0xE5, 0xA0, 0x1A),
		StatusGreen:         theme.RGB(0x1C, 0xA0, 0x5A),
		Diff:                theme.DarkDiffPalette(),
		Raw:                 raw,
	}

	return ResolveTokens(Tokens{
		Palette: pal,
		Ruler:   theme.DefaultLayoutRuler(),
	})
}

func assertReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
	if got := tt.StoreWrites(); len(got) > 0 {
		t.Errorf("store writes outside update: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static reactive effects: %v", got)
	}
}

func TestNoHardcodedHexColorsInKitSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir kit: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	checked := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		data, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(data)
		if strings.Contains(src, ".Hex(") || strings.Contains(src, "s.RGB(") || strings.Contains(src, "style.RGB(") {
			t.Errorf("%s contains hardcoded style RGB/Hex constructor; must derive from DerivedPalette", name)
		}
		if match := hexLiteral.FindString(src); match != "" {
			t.Errorf("%s contains hardcoded hex color literal %q; must derive from DerivedPalette", name, match)
		}
	}
	if checked == 0 {
		t.Fatal("checked zero kit source files")
	}
}

func TestResolveRulerHeaderMetricsAndColorConversion(t *testing.T) {
	r := ResolveRuler(theme.LayoutRuler{})
	if r.TitleBarHeight != 42 || r.TabBarHeight != 42 || r.PanelHeaderHeight != 42 {
		t.Fatalf("expected 42px header metrics, got title=%d tab=%d panel=%d",
			r.TitleBarHeight, r.TabBarHeight, r.PanelHeaderHeight)
	}
	if WindowTitleBarHeight(theme.LayoutRuler{}) != 42 {
		t.Fatalf("WindowTitleBarHeight = %d, want 42", WindowTitleBarHeight(theme.LayoutRuler{}))
	}
	if HeaderHeight(theme.LayoutRuler{}) != 42 || TabBarHeight(theme.LayoutRuler{}) != 42 {
		t.Fatalf("HeaderHeight/TabBarHeight must default to 42")
	}

	if got := Color(theme.RGBA{}); got != s.Transparent {
		t.Fatalf("zero alpha Color() = %+v, want Transparent", got)
	}
	translucent := theme.RGB(0x3B, 0x78, 0xFF).WithAlpha(0x3F)
	sc := Color(translucent)
	if sc.R != 0x3B || sc.G != 0x78 || sc.B != 0xFF || sc.A != 0x3F || !sc.IsSet() {
		t.Fatalf("Color(%+v) = %+v, want exact RGBA bytes", translucent, sc)
	}
}

func TestIndependentUIFontAndTerminalFont(t *testing.T) {
	uiSpec := config.FontSpec{Family: "Segoe UI", Size: 13, Weight: 500}
	termSpec := config.FontSpec{Family: "JetBrains Mono", Size: 16, Weight: 400, LineHeight: 1.25}

	normUI := NormalizeUIFont(uiSpec)
	normTerm := NormalizeTerminalFont(termSpec)
	if normUI.Family != "Segoe UI" || normUI.Size != 13 || normUI.Weight != 500 {
		t.Fatalf("unexpected NormalizeUIFont: %+v", normUI)
	}
	if normTerm.Family != "JetBrains Mono" || normTerm.Size != 16 || normTerm.LineHeight != 1.25 {
		t.Fatalf("unexpected NormalizeTerminalFont: %+v", normTerm)
	}

	defUI := NormalizeUIFont(config.FontSpec{})
	defTerm := NormalizeTerminalFont(config.FontSpec{})
	if defUI.Family != "" || defUI.Size != config.DefaultUIFontSize {
		t.Fatalf("default UI font = %+v, want empty family & size %v", defUI, config.DefaultUIFontSize)
	}
	wantTermSize := config.DefaultTerminalFontSizeUnix
	if runtime.GOOS == "windows" {
		wantTermSize = config.DefaultTerminalFontSizeWindows
	}
	if defTerm.Family != config.DefaultTerminalFontFamily ||
		defTerm.Size != wantTermSize ||
		defTerm.LineHeight != config.DefaultTerminalLineHeight {
		t.Fatalf("default terminal font = %+v, want Hack/%v/%v",
			defTerm, wantTermSize, config.DefaultTerminalLineHeight)
	}

	clampedUI := NormalizeUIFont(config.FontSpec{Size: 99, Weight: 1200})
	if clampedUI.Size != UIFontMaxSize || clampedUI.Weight != 900 {
		t.Fatalf("clampedUI = %+v, want size=%v weight=900", clampedUI, UIFontMaxSize)
	}
	clampedTerm := NormalizeTerminalFont(config.FontSpec{Size: 2, Weight: 50})
	if clampedTerm.Size != TerminalFontMinSize || clampedTerm.Weight != 100 {
		t.Fatalf("clampedTerm = %+v, want size=%v weight=100", clampedTerm, TerminalFontMinSize)
	}

	uiTh := ui.DarkTheme()
	ApplyUIFontTheme(uiTh, uiSpec)
	if uiTh.Font != "Segoe UI" || uiTh.FontSize != 13 {
		t.Fatalf("ApplyUIFontTheme wrote %q/%v", uiTh.Font, uiTh.FontSize)
	}
	tf := ToTerminalFont(termSpec)
	if tf.Family != "JetBrains Mono" || tf.Size != 16 || tf.LineHeight != 1.25 {
		t.Fatalf("ToTerminalFont = %+v", tf)
	}
}

func TestSnapRectAndHitTestMath(t *testing.T) {
	rect := RectPxFromDIPs(1000, 0, 46, 34, 1.5)
	if rect != (RectPx{Left: 1500, Top: 0, Right: 1569, Bottom: 51}) {
		t.Fatalf("RectPxFromDIPs @ 150%% = %+v, want {1500 0 1569 51}", rect)
	}
	if rect.Empty() {
		t.Fatal("non-empty rect reported Empty()")
	}
	if !(RectPx{}).Empty() {
		t.Fatal("zero rect must report Empty()")
	}

	if got := EvaluateMaximizeHitTest(HTClient, 1530, 25, rect); got != HTMaxButton {
		t.Fatalf("inside hit = %d, want HTMaxButton (%d)", got, HTMaxButton)
	}
	if got := EvaluateMaximizeHitTest(HTClient, 1569, 25, rect); got != HTClient {
		t.Fatalf("right-edge hit = %d, want HTClient (%d)", got, HTClient)
	}
	if got := EvaluateMaximizeHitTest(HTClient, 1530, 51, rect); got != HTClient {
		t.Fatalf("bottom-edge hit = %d, want HTClient (%d)", got, HTClient)
	}
	if got := EvaluateMaximizeHitTest(HTClose, 1530, 25, rect); got != HTClose {
		t.Fatalf("HTClose hit = %d, want HTClose (%d)", got, HTClose)
	}

	if _, err := AttachMaximizeSnapSubclass(0, rect); err != ErrInvalidHWND {
		t.Fatalf("AttachMaximizeSnapSubclass(0) err = %v, want ErrInvalidHWND", err)
	}
}

func TestElidePathStartAndWidth(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		maxRunes int
		want     string
	}{
		{
			name:     "fits unchanged",
			path:     "internal/desktop/kit/panel_header.go",
			maxRunes: 64,
			want:     "internal/desktop/kit/panel_header.go",
		},
		{
			name:     "posix preserves parent and filename",
			path:     "/home/alice/dev/neowarp/internal/desktop/kit/panel_header.go",
			maxRunes: 30,
			want:     "\u2026/desktop/kit/panel_header.go",
		},
		{
			name:     "windows backslash preserved",
			path:     `D:\dev\NeoWarp-go\internal\desktop\kit\panel_header.go`,
			maxRunes: 22,
			want:     "\u2026\\kit\\panel_header.go",
		},
		{
			name:     "narrower than filename preserves tail",
			path:     "/a/b/super_long_panel_header.go",
			maxRunes: 12,
			want:     "\u2026l_header.go",
		},
		{
			name:     "cjk rune safe parent preserved",
			path:     "/工作区/项目/终端界面/面板头部.go",
			maxRunes: 14,
			want:     "\u2026/终端界面/面板头部.go",
		},
		{
			name:     "cjk rune safe filename only",
			path:     "/工作区/项目/终端界面/面板头部.go",
			maxRunes: 12,
			want:     "\u2026/面板头部.go",
		},
		{
			name:     "single rune budget",
			path:     "/a/b/c.go",
			maxRunes: 1,
			want:     "\u2026",
		},
		{
			name:     "zero budget",
			path:     "/a/b/c.go",
			maxRunes: 0,
			want:     "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ElidePathStart(tc.path, tc.maxRunes)
			if got != tc.want {
				t.Fatalf("ElidePathStart(%q, %d) = %q, want %q", tc.path, tc.maxRunes, got, tc.want)
			}
			if n := len([]rune(got)); tc.maxRunes > 0 && n > tc.maxRunes {
				t.Fatalf("result %q rune len %d exceeds maxRunes %d", got, n, tc.maxRunes)
			}
		})
	}

	measure := func(str string) float32 {
		var w float32
		for _, r := range str {
			switch {
			case r == '\u2026':
				w += 10
			case r > 0x7F:
				w += 16
			default:
				w += 8
			}
		}
		return w
	}
	gotPx := ElidePathStartWidth("/home/user/repo/internal/kit/sidebar.go", 140, measure)
	if gotPx != "\u2026/kit/sidebar.go" {
		t.Fatalf("ElidePathStartWidth = %q, want %q", gotPx, "\u2026/kit/sidebar.go")
	}
	if measure(gotPx) > 140 {
		t.Fatalf("ElidePathStartWidth width %v exceeds 140px", measure(gotPx))
	}
}

func TestSidebarWidthClampingAndDragMath(t *testing.T) {
	r := theme.DefaultLayoutRuler()

	if got := ClampSidebarWidth(0, r, 0, 0, 0, 0); got != 400 {
		t.Fatalf("default sidebar width = %v, want 400", got)
	}
	if got := ClampSidebarWidth(120, r, 0, 0, 0, 0); got != 300 {
		t.Fatalf("min-clamped sidebar width = %v, want 300", got)
	}
	if got := ClampSidebarWidth(900, r, 0, 500, 1280, 240); got != 500 {
		t.Fatalf("explicit max-clamped width = %v, want 500", got)
	}
	if got := ClampSidebarWidth(600, r, 0, 0, 700, 240); got != 459 {
		t.Fatalf("container-clamped width = %v, want 459", got)
	}

	if got := SidebarDragWidth(400, 60, SidebarLeft, r, 0, 500, 1280, 240); got != 460 {
		t.Fatalf("left drag +60 = %v, want 460", got)
	}
	if got := SidebarDragWidth(400, -200, SidebarLeft, r, 0, 500, 1280, 240); got != 300 {
		t.Fatalf("left drag -200 = %v, want 300", got)
	}

	if got := SidebarDragWidth(400, -80, SidebarRight, r, 0, 500, 1280, 240); got != 480 {
		t.Fatalf("right drag -80 = %v, want 480", got)
	}
	if got := SidebarDragWidth(400, 150, SidebarRight, r, 0, 500, 1280, 240); got != 300 {
		t.Fatalf("right drag +150 = %v, want 300", got)
	}
}

func TestSplitRatioMath(t *testing.T) {
	if got := ComputeSplitRatio(0.5, 100, 1000, 200, 200); got != 0.6 {
		t.Fatalf("ratio +100/1000 = %v, want 0.6", got)
	}
	if got := ComputeSplitRatio(0.5, -450, 1000, 200, 200); got != 0.2 {
		t.Fatalf("ratio min clamp = %v, want 0.2", got)
	}
	if got := ComputeSplitRatio(0.5, 450, 1000, 200, 200); got != 0.8 {
		t.Fatalf("ratio max clamp = %v, want 0.8", got)
	}
	if got := ComputeSplitRatio(0.5, 50, 100, 80, 80); got != 0.5 {
		t.Fatalf("impossible min bounds fallback = %v, want 0.5", got)
	}
}

func TestFindBarFormattingAndShortcut(t *testing.T) {
	if !IsFindShortcut(ui.Cmd, ui.KeyF) {
		t.Fatal("IsFindShortcut(Cmd, KeyF) must be true")
	}
	if IsFindShortcut(ui.Cmd|ui.Shift, ui.KeyF) || IsFindShortcut(0, ui.KeyF) {
		t.Fatal("non-Find chords must return false")
	}

	cases := []struct {
		query string
		match FindMatchState
		want  string
	}{
		{"", FindMatchState{Current: 1, Total: 3}, ""},
		{"foo", FindMatchState{Invalid: true}, "Invalid"},
		{"foo", FindMatchState{Searching: true, Total: 0}, "..."},
		{"foo", FindMatchState{Current: 0, Total: 0}, "0/0"},
		{"foo", FindMatchState{Current: 2, Total: 15}, "2/15"},
		{"foo", FindMatchState{Current: 99, Total: 4}, "4/4"},
	}
	for _, tc := range cases {
		if got := FormatFindMatchCounter(tc.query, tc.match); got != tc.want {
			t.Fatalf("FormatFindMatchCounter(%q, %+v) = %q, want %q", tc.query, tc.match, got, tc.want)
		}
	}
}

func TestCommandPaletteFuzzyRankingAndSelectionMath(t *testing.T) {
	items := []CommandItem{
		{ID: "interior", Title: "Close All Tabs", Keywords: "window"},
		{ID: "word", Title: "Toggle Split View", Keywords: "pane"},
		{ID: "prefix", Title: "Split Pane Right", Shortcut: "Ctrl+D"},
		{ID: "exact", Title: "Split", Shortcut: "Ctrl+Shift+D"},
		{ID: "keyword", Title: "New Terminal", Keywords: "split"},
		{ID: "disabled", Title: "Split Disabled", Disabled: true},
	}

	ranked := FilterCommands(items, "split")
	if len(ranked) != 5 {
		t.Fatalf("FilterCommands(split) len = %d, want 5 (%+v)", len(ranked), ranked)
	}
	if ranked[0].Item.ID != "exact" {
		t.Fatalf("rank[0] = %q, want exact", ranked[0].Item.ID)
	}
	if ranked[1].Item.ID != "disabled" && ranked[1].Item.ID != "prefix" {
		t.Fatalf("rank[1] = %q, want prefix-tier match", ranked[1].Item.ID)
	}
	var prefixPos, wordPos, keyPos int
	for i, sc := range ranked {
		switch sc.Item.ID {
		case "prefix":
			prefixPos = i
		case "word":
			wordPos = i
		case "keyword":
			keyPos = i
		}
	}
	if !(prefixPos < wordPos && wordPos < keyPos) {
		t.Fatalf("expected prefix(%d) < word(%d) < keyword(%d); ranked=%+v",
			prefixPos, wordPos, keyPos, ranked)
	}

	sub := FilterCommands(items, "sp r")
	if len(sub) == 0 || sub[0].Item.ID != "prefix" {
		t.Fatalf("FilterCommands('sp r') = %+v, want prefix first", sub)
	}

	list := []ScoredCommand{
		{Item: CommandItem{ID: "a", Disabled: true}},
		{Item: CommandItem{ID: "b"}},
		{Item: CommandItem{ID: "c", Disabled: true}},
		{Item: CommandItem{ID: "d"}},
	}
	if first := FirstEnabledIndex(list); first != 1 {
		t.Fatalf("FirstEnabledIndex = %d, want 1", first)
	}
	if next := MoveSelection(list, 1, 1); next != 3 {
		t.Fatalf("MoveSelection(1, +1) = %d, want 3 (skipping disabled index 2)", next)
	}
	if clamped := MoveSelection(list, 3, 1); clamped != 3 {
		t.Fatalf("MoveSelection(3, +1) = %d, want 3 (no wrap)", clamped)
	}
	if prev := MoveSelection(list, 3, -1); prev != 1 {
		t.Fatalf("MoveSelection(3, -1) = %d, want 1", prev)
	}
	if clampedTop := MoveSelection(list, 1, -1); clampedTop != 1 {
		t.Fatalf("MoveSelection(1, -1) = %d, want 1 (skipping disabled index 0)", clampedTop)
	}
}

func TestTitleTabBarMetricsAndInteractions(t *testing.T) {
	toks := sampleCampbellTokens()
	tabs := ui.NewSignalFunc([]TabItem{
		{ID: "t1", Title: "Shell 1", Closable: true},
		{ID: "t2", Title: "Shell 2", Closable: true, Dirty: true},
	}, slices.Equal)
	active := ui.NewSignal("t1")
	focused := ui.NewSignal(true)
	maximized := ui.NewSignal(false)

	var selectedID, closedID string
	newTabCount := 0
	minClicks, maxClicks, closeWinClicks := 0, 0, 0

	tt := ui.NewTester(func() {
		TitleTabBar(TitleTabBarProps{
			Tokens:        toks,
			Tabs:          tabs.Get,
			ActiveID:      active.Get,
			WindowFocused: focused.Get,
			OnSelect: func(id string) {
				selectedID = id
				active.Set(id)
			},
			OnClose: func(id string) {
				closedID = id
			},
			OnNewTab: func() {
				newTabCount++
				cur := append([]TabItem(nil), tabs.Peek()...)
				cur = append(cur, TabItem{ID: "t3", Title: "Shell 3", Closable: true})
				tabs.Set(cur)
			},
			CustomControls: &CustomWindowControls{
				Enabled:    true,
				Maximized:  maximized.Get,
				OnMinimize: func() { minClicks++ },
				OnMaximize: func() { maxClicks++; maximized.Set(!maximized.Peek()) },
				OnClose:    func() { closeWinClicks++ },
			},
		})
	}, 960, 240)
	tt.Frame()

	barRect, ok := tt.Find("Title tab bar")
	if !ok {
		t.Fatal("TitleTabBar element not found")
	}
	if barRect.H != 42 {
		t.Fatalf("TitleTabBar height = %v, want exact 42 DIPs", barRect.H)
	}

	if err := tt.Click("Shell 2"); err != nil {
		t.Fatalf("click Shell 2: %v", err)
	}
	if selectedID != "t2" || active.Peek() != "t2" {
		t.Fatalf("selectedID=%q active=%q, want t2", selectedID, active.Peek())
	}

	selectedID = ""
	if err := tt.Click("Close Shell 1"); err != nil {
		t.Fatalf("click Close Shell 1: %v", err)
	}
	if closedID != "t1" {
		t.Fatalf("closedID = %q, want t1", closedID)
	}
	if selectedID != "" {
		t.Fatalf("closing Shell 1 unexpectedly triggered OnSelect(%q)", selectedID)
	}

	if err := tt.Click("New tab"); err != nil {
		t.Fatalf("click New tab: %v", err)
	}
	if newTabCount != 1 || !tt.HasText("Shell 3") {
		t.Fatalf("newTabCount=%d hasShell3=%v", newTabCount, tt.HasText("Shell 3"))
	}

	if err := tt.Click("Minimize"); err != nil {
		t.Fatalf("click Minimize: %v", err)
	}
	if err := tt.Click("Maximize"); err != nil {
		t.Fatalf("click Maximize: %v", err)
	}
	if err := tt.Click("Close window"); err != nil {
		t.Fatalf("click Close window: %v", err)
	}
	if minClicks != 1 || maxClicks != 1 || !maximized.Peek() || closeWinClicks != 1 {
		t.Fatalf("caption clicks min=%d max=%d maximized=%v close=%d",
			minClicks, maxClicks, maximized.Peek(), closeWinClicks)
	}

	focused.Set(false)
	tt.Frame()
	focused.Set(true)
	tt.Frame()

	tabs.Set([]TabItem{
		{ID: "t1", Title: "Shell 1 Updated", Closable: true},
		{ID: "t2", Title: "Shell 2", Closable: true, Dirty: true},
		{ID: "t3", Title: "Shell 3", Closable: true},
	})
	tt.Frame()
	if !tt.HasText("Shell 1 Updated") {
		t.Fatalf("updated tab title not reflected in place, texts=%v", tt.Texts())
	}
	if _, ok := tt.Find("Shell 1 Updated"); !ok {
		t.Fatalf("updated tab accessibility label not reflected")
	}
	if _, ok := tt.Find("Close Shell 1 Updated"); !ok {
		t.Fatalf("updated close button accessibility label not reflected")
	}

	many := make([]TabItem, 12)
	for i := range many {
		many[i] = TabItem{ID: fmt.Sprintf("m%d", i), Title: fmt.Sprintf("Tab %d", i), Closable: true}
	}
	tabs.Set(many)
	tt.Frame()
	tt.Frame()
	if r, ok := tt.Find("Tab 0"); !ok || r.W > 110 {
		t.Fatalf("overflow tab width = %v (ok=%v), want <= 110", r.W, ok)
	}
	tabs.Set(many[:2])
	tt.Frame()
	tt.Frame()
	if r, ok := tt.Find("Tab 0"); !ok || r.X < 0 || r.W < 150 {
		t.Fatalf("restored tab bounds = %+v (ok=%v), want visible full width", r, ok)
	}

	assertReactiveClean(t, tt)
}

func TestPanelHeaderMetricsAndRightPinnedActions(t *testing.T) {
	toks := sampleCampbellTokens()
	pathSig := ui.NewSignal("/workspace/neowarp/internal/desktop/kit/panel_header.go")
	actionClicks := 0

	tt := ui.NewTester(func() {
		PanelHeader(PanelHeaderProps{
			Tokens:       toks,
			Label:        "Preview header",
			PathFunc:     pathSig.Get,
			PathMaxRunes: 26,
			Actions: func() {
				DiffStatsBadge(toks, 42, 7)
				ui.Button("Copy").OnClick(func() { actionClicks++ })
			},
		})
	}, 420, 120)
	tt.Frame()

	hdrRect, ok := tt.Find("Preview header")
	if !ok {
		t.Fatal("PanelHeader not found")
	}
	if hdrRect.H != 42 {
		t.Fatalf("PanelHeader height = %v, want exact 42 DIPs", hdrRect.H)
	}
	if !tt.HasText("+42") || !tt.HasText("\u22127") {
		t.Fatalf("expected tabular diff stats '+42' and '−7', texts=%v", tt.Texts())
	}
	copyRect, ok := tt.Find("Copy")
	if !ok || copyRect.X+copyRect.W > hdrRect.X+hdrRect.W {
		t.Fatalf("right-pinned Copy action %+v overflowed header %+v", copyRect, hdrRect)
	}
	if err := tt.Click("Copy"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	if actionClicks != 1 {
		t.Fatalf("actionClicks = %d, want 1", actionClicks)
	}

	assertReactiveClean(t, tt)
}

func TestResizableSidebarDragAndCollapseReopenPreservesWidth(t *testing.T) {
	toks := sampleCampbellTokens()
	st := NewSidebarState(toks.Ruler, true, 0)
	var emitted []float32

	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ResizableSidebar(ResizableSidebarProps{
				Tokens:         toks,
				State:          st,
				Side:           SidebarLeft,
				MaxWidth:       480,
				ContainerWidth: func() float32 { return 1000 },
				OnWidthChange: func(w float32) {
					emitted = append(emitted, w)
				},
				Content: func() {
					ui.Text("Files Tree")
				},
			})
			ui.Box().Style(s.Grow(1), s.Height(s.Fill)).Children(func() {
				ui.Text("Main Workspace")
			})
		})
	}, 1000, 500)
	tt.Frame()

	boxRect, ok := tt.Find("Sidebar")
	if !ok {
		t.Fatal("Sidebar not rendered")
	}
	if boxRect.W != 400 {
		t.Fatalf("initial sidebar width = %v, want 400", boxRect.W)
	}

	handleRect, ok := tt.Find("Resize sidebar handle")
	if !ok {
		t.Fatal("Resize sidebar handle not found")
	}
	startPt := handleRect.Center()
	tt.Drag(startPt, ui.Point{X: startPt.X + 80, Y: startPt.Y})
	if st.CurrentWidth() != 480 {
		t.Fatalf("width after +80 drag = %v, want 480", st.CurrentWidth())
	}
	if len(emitted) == 0 || emitted[len(emitted)-1] != 480 {
		t.Fatalf("OnWidthChange emissions = %v, want last 480", emitted)
	}
	boxRect, _ = tt.Find("Sidebar")
	if boxRect.W != 480 {
		t.Fatalf("rendered sidebar width after drag = %v, want 480", boxRect.W)
	}

	st.SetOpen(false)
	tt.Frame()
	if _, visible := tt.Find("Sidebar"); visible {
		t.Fatal("collapsed sidebar must unmount")
	}
	if st.CurrentWidth() != 480 {
		t.Fatalf("collapsed sidebar mutated width to %v, want 480", st.CurrentWidth())
	}

	st.SetOpen(true)
	tt.Frame()
	reopenedRect, ok := tt.Find("Sidebar")
	if !ok || reopenedRect.W != 480 {
		t.Fatalf("reopened sidebar rect = %+v (ok=%v), want width 480", reopenedRect, ok)
	}

	handleRect, _ = tt.Find("Resize sidebar handle")
	startPt = handleRect.Center()
	tt.Drag(startPt, ui.Point{X: startPt.X - 300, Y: startPt.Y})
	if st.CurrentWidth() != 300 {
		t.Fatalf("min-clamped drag width = %v, want 300", st.CurrentWidth())
	}

	assertReactiveClean(t, tt)

	rightState := NewSidebarState(toks.Ruler, true, 320)
	rt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Box().Style(s.Grow(1), s.Height(s.Fill))
			ResizableSidebar(ResizableSidebarProps{
				Tokens:      toks,
				State:       rightState,
				Side:        SidebarRight,
				Label:       "Right Sidebar",
				HandleLabel: "Resize right sidebar",
				MaxWidth:    520,
				Content:     func() { ui.Text("Git Review") },
			})
		})
	}, 1000, 500)
	rt.Frame()
	rHandle, ok := rt.Find("Resize right sidebar handle")
	if !ok {
		t.Fatal("right sidebar handle not found")
	}
	rStart := rHandle.Center()
	rt.Drag(rStart, ui.Point{X: rStart.X - 60, Y: rStart.Y})
	if rightState.CurrentWidth() != 380 {
		t.Fatalf("right sidebar width after -60 drag = %v, want 380", rightState.CurrentWidth())
	}
	assertReactiveClean(t, rt)
}

func TestSplitDividerAndInactivePaneDimmer(t *testing.T) {
	toks := sampleCampbellTokens()
	paneActive := ui.NewSignal(false)
	paneClicked := false
	var startCount, endCount int
	var lastDelta float32

	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Box().Style(s.Width(300), s.Height(s.Fill)).Children(func() {
				InactivePaneDimmer(InactivePaneDimmerProps{
					Tokens: toks,
					Active: paneActive.Get,
				}, func() {
					ui.Button("Unfocused Action").OnClick(func() {
						paneClicked = true
						paneActive.Set(true)
					})
				})
			})
			SplitDivider(SplitDividerProps{
				Tokens:      toks,
				Orientation: SplitVertical,
				Label:       "Pane split",
				OnDragStart: func() { startCount++ },
				OnDragDelta: func(d float32) { lastDelta = d },
				OnDragEnd:   func() { endCount++ },
			})
			ui.Box().Style(s.Grow(1), s.Height(s.Fill)).Children(func() {
				ui.Text("Right Pane")
			})
		})
	}, 640, 360)
	tt.Frame()

	divRect, ok := tt.Find("Pane split")
	if !ok || divRect.W != 1 {
		t.Fatalf("SplitDivider rect = %+v (ok=%v), want width 1", divRect, ok)
	}
	handleRect, ok := tt.Find("Pane split handle")
	if !ok {
		t.Fatal("SplitDivider handle not found")
	}
	from := handleRect.Center()
	tt.Drag(from, ui.Point{X: from.X + 45, Y: from.Y})
	if startCount != 1 || endCount != 1 || lastDelta != 45 {
		t.Fatalf("split drag start=%d end=%d delta=%v, want 1/1/45", startCount, endCount, lastDelta)
	}

	if DimmerColor(toks.Palette, true) != s.Transparent {
		t.Fatal("active DimmerColor must be Transparent")
	}
	if DimmerColor(toks.Palette, false) != Color(toks.Palette.InactivePaneOverlay) {
		t.Fatal("inactive DimmerColor must equal Color(InactivePaneOverlay)")
	}
	if _, dimmed := tt.Find("Inactive pane dimmer"); !dimmed {
		t.Fatal("expected Inactive pane dimmer overlay while pane is unfocused")
	}
	if err := tt.Click("Unfocused Action"); err != nil {
		t.Fatalf("click through InactivePaneDimmer failed: %v", err)
	}
	if !paneClicked || !paneActive.Peek() {
		t.Fatal("click through dimmer did not reach underlying pane button")
	}
	if _, stillDimmed := tt.Find("Inactive pane dimmer"); stillDimmed {
		t.Fatal("Inactive pane dimmer remained visible after pane became active")
	}

	assertReactiveClean(t, tt)

	var hDelta float32
	ht := ui.NewTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Box().Style(s.Height(150), s.Width(s.Fill))
			SplitDivider(SplitDividerProps{
				Tokens:      toks,
				Orientation: SplitHorizontal,
				Label:       "Horizontal split",
				OnDragDelta: func(d float32) { hDelta = d },
			})
			ui.Box().Style(s.Grow(1), s.Width(s.Fill))
		})
	}, 400, 320)
	ht.Frame()
	hDiv, ok := ht.Find("Horizontal split")
	if !ok || hDiv.H != 1 {
		t.Fatalf("horizontal SplitDivider rect = %+v (ok=%v), want height 1", hDiv, ok)
	}
	hGrip, ok := ht.Find("Horizontal split handle")
	if !ok {
		t.Fatal("horizontal SplitDivider handle not found")
	}
	hStart := hGrip.Center()
	ht.Drag(hStart, ui.Point{X: hStart.X, Y: hStart.Y + 30})
	if hDelta != 30 {
		t.Fatalf("horizontal drag delta = %v, want 30", hDelta)
	}
	assertReactiveClean(t, ht)
}

func TestFindBarReactiveLifecycleTogglesAndShortcuts(t *testing.T) {
	toks := sampleCampbellTokens()
	st := NewFindBarState()

	var lastQuery string
	var lastCase, lastRegex bool
	nextCalls, prevCalls, closeCalls := 0, 0, 0

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			FindBar(FindBarProps{
				Tokens:       toks,
				State:        st,
				BindShortcut: true,
				OnQueryChange: func(q string, cs, rx bool) {
					lastQuery, lastCase, lastRegex = q, cs, rx
					if q == "[" && rx {
						st.SetMatch(FindMatchState{Invalid: true})
					} else if q != "" {
						st.SetMatch(FindMatchState{Current: 1, Total: 4})
					} else {
						st.SetMatch(FindMatchState{})
					}
				},
				OnNext: func() {
					nextCalls++
					cur := st.Match.Peek()
					if cur.Total > 0 {
						cur.Current = (cur.Current % cur.Total) + 1
						st.SetMatch(cur)
					}
				},
				OnPrev: func() {
					prevCalls++
					cur := st.Match.Peek()
					if cur.Total > 0 {
						cur.Current--
						if cur.Current < 1 {
							cur.Current = cur.Total
						}
						st.SetMatch(cur)
					}
				},
				OnClose: func() { closeCalls++ },
			})
			ui.Button("Canvas")
		})
	}, 760, 300)
	tt.Frame()

	tt.Key(ui.Cmd, ui.KeyF)
	if !st.IsOpen() {
		t.Fatal("FindBar did not open on Cmd/Ctrl+F")
	}
	barRect, ok := tt.Find("Find")
	if !ok || barRect.H != 42 {
		t.Fatalf("FindBar rect = %+v (ok=%v), want height 42", barRect, ok)
	}

	tt.Type("needle")
	if lastQuery != "needle" || lastCase || lastRegex {
		t.Fatalf("OnQueryChange = (%q, %v, %v), want (needle, false, false)", lastQuery, lastCase, lastRegex)
	}
	if !tt.HasText("1/4") {
		t.Fatalf("FindBar missing tabular '1/4' match counter; texts=%v", tt.Texts())
	}

	if err := tt.Click("Match case"); err != nil {
		t.Fatalf("click Match case: %v", err)
	}
	if !st.CaseSensitive.Peek() || !lastCase {
		t.Fatalf("Match case toggle did not activate: signal=%v cb=%v", st.CaseSensitive.Peek(), lastCase)
	}
	if err := tt.Click("Use regex"); err != nil {
		t.Fatalf("click Use regex: %v", err)
	}
	if !st.UseRegex.Peek() || !lastRegex {
		t.Fatalf("Use regex toggle did not activate: signal=%v cb=%v", st.UseRegex.Peek(), lastRegex)
	}

	if err := tt.Click("Next"); err != nil {
		t.Fatalf("click Next: %v", err)
	}
	if nextCalls != 1 || !tt.HasText("2/4") {
		t.Fatalf("after Next: calls=%d texts=%v", nextCalls, tt.Texts())
	}
	if err := tt.Click("Prev"); err != nil {
		t.Fatalf("click Prev: %v", err)
	}
	if prevCalls != 1 || !tt.HasText("1/4") {
		t.Fatalf("after Prev: calls=%d texts=%v", prevCalls, tt.Texts())
	}
	if err := tt.Focus("Find query"); err != nil {
		t.Fatalf("focus Find query: %v", err)
	}
	tt.Key(0, ui.KeyEnter)
	if nextCalls != 2 || !tt.HasText("2/4") {
		t.Fatalf("after Enter: calls=%d texts=%v", nextCalls, tt.Texts())
	}
	tt.Key(ui.Shift, ui.KeyEnter)
	if prevCalls != 2 || !tt.HasText("1/4") {
		t.Fatalf("after Shift+Enter: calls=%d texts=%v", prevCalls, tt.Texts())
	}

	st.SetQuery("[")
	tt.Frame()
	if !tt.HasText("Invalid") {
		t.Fatalf("expected 'Invalid' status on bad regex; texts=%v", tt.Texts())
	}

	tt.Key(0, ui.KeyEscape)
	if st.IsOpen() || closeCalls != 1 {
		t.Fatalf("after Escape: open=%v closeCalls=%d", st.IsOpen(), closeCalls)
	}

	assertReactiveClean(t, tt)
}

func TestCommandPaletteModalNavigationEnterAndEsc(t *testing.T) {
	toks := sampleCampbellTokens()
	st := NewCommandPaletteState()
	commands := ui.NewSignalFunc([]CommandItem{
		{ID: "new-tab", Title: "New Tab", Subtitle: "Terminal", Shortcut: "Ctrl+T"},
		{ID: "split-r", Title: "Split Right", Subtitle: "Layout", Shortcut: "Ctrl+D"},
		{ID: "split-disabled", Title: "Split Pane Locked", Disabled: true},
		{ID: "split-d", Title: "Split Pane Downward", Subtitle: "Layout", Shortcut: "Ctrl+Shift+D"},
	}, slices.Equal)

	var executed []string
	closeCount := 0

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Text("Workspace")
			CommandPalette(CommandPaletteProps{
				Tokens:    toks,
				State:     st,
				Items:     commands.Get,
				OnExecute: func(it CommandItem) { executed = append(executed, it.ID) },
				OnClose:   func() { closeCount++ },
			})
		})
	}, 900, 600)
	tt.Frame()

	st.OpenPalette()
	tt.Frame()
	if !tt.HasText("New Tab") || !tt.HasText("Ctrl+T") || !tt.HasText("Split Right") {
		t.Fatalf("palette missing expected items/shortcuts; texts=%v", tt.Texts())
	}

	tt.Type("split")
	if tt.HasText("New Tab") {
		t.Fatalf("non-matching 'New Tab' should be filtered out; texts=%v", tt.Texts())
	}

	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyUp)
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	if st.IsOpen() {
		t.Fatal("CommandPalette remained open after Enter")
	}
	if len(executed) != 1 || executed[0] != "split-d" {
		t.Fatalf("executed = %v, want [split-d]", executed)
	}
	if closeCount != 0 {
		t.Fatalf("OnClose fired %d times on Enter execute, want 0", closeCount)
	}
	if st.Query.Peek() != "" {
		t.Fatalf("Query not cleared on close: %q", st.Query.Peek())
	}

	st.OpenPalette()
	tt.Frame()
	tt.Type("tab")
	tt.Key(0, ui.KeyEscape)
	if st.IsOpen() {
		t.Fatal("CommandPalette remained open after Escape")
	}
	if closeCount != 1 {
		t.Fatalf("closeCount = %d after Escape, want 1", closeCount)
	}
	if len(executed) != 1 {
		t.Fatalf("Escape unexpectedly executed a command: %v", executed)
	}
	if st.Query.Peek() != "" {
		t.Fatalf("Query not cleared after Escape: %q", st.Query.Peek())
	}

	assertReactiveClean(t, tt)
}

func TestBadgeAndTabularTextRendering(t *testing.T) {
	toks := sampleCampbellTokens()
	count := ui.NewSignal("128")

	tt := ui.NewTester(func() {
		ui.Row().Style(s.Gap(8), s.Padding(8)).Children(func() {
			Badge(BadgeProps{Tokens: toks, Text: "READY", Tone: BadgeSuccess})
			Badge(BadgeProps{Tokens: toks, TextFunc: count.Get, Tone: BadgeAccent, Tabular: true})
			ShortcutBadge(toks, "Ctrl+Shift+P")
			DiffStatsBadge(toks, 15, 3)
			TabularText("00:42.5")
		})
	}, 600, 120)
	tt.Frame()

	for _, want := range []string{"READY", "128", "Ctrl+Shift+P", "+15", "\u22123", "00:42.5"} {
		if !tt.HasText(want) {
			t.Fatalf("missing expected badge/tabular text %q; texts=%v", want, tt.Texts())
		}
	}

	count.Set("256")
	tt.Frame()
	if !tt.HasText("256") {
		t.Fatalf("reactive tabular badge did not update to '256'; texts=%v", tt.Texts())
	}

	assertReactiveClean(t, tt)
}

func TestContextBinderCASAndZeroValueGuard(t *testing.T) {
	var b ContextBinder
	if b.Mounted() || b.Live() != nil || b.Post(func() {}) {
		t.Fatal("fresh ContextBinder must be unmounted and refuse Post")
	}

	var zeroCtx ui.Context
	u1 := b.Bind(&zeroCtx)
	if !b.Mounted() {
		t.Fatal("expected Mounted after Bind(&zeroCtx)")
	}
	if b.Live() != nil || b.Post(func() { t.Fatal("must not post to zero ui.Context") }) {
		t.Fatal("zero ui.Context must not be treated as Live")
	}

	u2 := b.Bind(&zeroCtx)
	u1()
	if !b.Mounted() {
		t.Fatal("stale unbind from prior mount must not clear newer mount binding")
	}
	u2()
	if b.Mounted() {
		t.Fatal("active unbind must clear ContextBinder")
	}

	var mb MultiContextBinder
	var ctxA, ctxB ui.Context
	mu1 := mb.Bind(&ctxA)
	mu2 := mb.Bind(&ctxB)
	if !mb.Mounted() || mb.Live() != nil || mb.Post(func() {}) {
		t.Fatal("MultiContextBinder with zero contexts must report Mounted without Live/Post")
	}
	mu1()
	if !mb.Mounted() {
		t.Fatal("removing first mount must keep MultiContextBinder mounted while second exists")
	}
	mb.Clear()
	if mb.Mounted() {
		t.Fatal("Clear must drop all MultiContextBinder slots")
	}
	mu2()

	posted := ui.NewSignal(false)
	var liveBinder ContextBinder
	var liveMulti MultiContextBinder
	tt := ui.NewTester(func() {
		c := ui.Current()
		ui.OnCleanup(liveBinder.Bind(c))
		ui.OnCleanup(liveMulti.Bind(c))
		ui.Text(func() string {
			if posted.Get() {
				return "posted"
			}
			return "idle"
		})
	}, 200, 80)
	tt.Frame()
	if liveBinder.Live() == nil || liveMulti.Live() == nil {
		t.Fatal("expected Live() non-nil inside mounted Tester")
	}
	if !liveBinder.Post(func() { posted.Set(true) }) {
		t.Fatal("expected live ContextBinder.Post to return true")
	}
	tt.Frame()
	if !tt.HasText("posted") {
		t.Fatal("expected posted UI callback to update signal")
	}
	tt.Close()
	if liveBinder.Mounted() || liveMulti.Mounted() {
		t.Fatal("expected both binders unmounted after Tester.Close")
	}
}

func TestIconButtonMetricsAndClick(t *testing.T) {
	toks := sampleCampbellTokens()
	clicks := 0
	tt := ui.NewTester(func() {
		IconButton(IconButtonProps{
			Tokens:  toks,
			Label:   "Refresh view",
			Tooltip: "Refresh",
			Active:  true,
			OnClick: func() { clicks++ },
			Content: func() { ui.Text("R") },
		})
	}, 200, 100)
	tt.Frame()

	rect, ok := tt.Find("Refresh view")
	if !ok {
		t.Fatal("IconButton not found")
	}
	if rect.W != 30 || rect.H != 30 {
		t.Fatalf("IconButton size = %vx%v, want 30x30", rect.W, rect.H)
	}
	if err := tt.Click("Refresh view"); err != nil {
		t.Fatalf("click IconButton: %v", err)
	}
	if clicks != 1 {
		t.Fatalf("clicks = %d, want 1", clicks)
	}
	assertReactiveClean(t, tt)
}

func TestTitleTabBarProjectColorGrouping(t *testing.T) {
	c, ok := ParseHexColor("#7C6BF0")
	if !ok || c.R != 0x7C || c.G != 0x6B || c.B != 0xF0 || c.A != 0xFF {
		t.Fatalf("ParseHexColor(#7C6BF0) = (%+v, %v), want 7C6BF0FF/true", c, ok)
	}
	c2, ok := ParseHexColor("  22c55e ")
	if !ok || c2.R != 0x22 || c2.G != 0xC5 || c2.B != 0x5E || c2.A != 0xFF {
		t.Fatalf("ParseHexColor(22c55e) = (%+v, %v), want 22C55EFF/true", c2, ok)
	}
	for _, bad := range []string{"", "#123", "#12345", "#12345678", "#GGGGGG", "##7C6BF0", "not-a-color"} {
		if _, ok := ParseHexColor(bad); ok {
			t.Fatalf("ParseHexColor(%q) unexpectedly succeeded", bad)
		}
	}

	toks := sampleCampbellTokens()
	tabs := ui.NewSignalFunc([]TabItem{
		{ID: "u1", Title: "Shell", Closable: true},
		{ID: "a1", Title: "Alpha 1", Closable: true, GroupID: "alpha", GroupLabel: "Alpha", GroupColor: "#7C6BF0"},
		{ID: "a2", Title: "Alpha 2", Closable: true, GroupID: "alpha", GroupLabel: "Alpha", GroupColor: "7c6bf0"},
		{ID: "b1", Title: "Beta 1", Closable: true, GroupID: "beta", GroupLabel: "Beta", GroupColor: "#22C55E"},
		{ID: "bad", Title: "Bad Hex", Closable: true, GroupID: "bad", GroupLabel: "Bad", GroupColor: "not-hex"},
		{ID: "cfg", Title: "Settings", Closable: true},
	}, slices.Equal)
	active := ui.NewSignal("a1")
	var selectedID, closedID string

	tt := ui.NewTester(func() {
		TitleTabBar(TitleTabBarProps{
			Tokens:   toks,
			Tabs:     tabs.Get,
			ActiveID: active.Get,
			OnSelect: func(id string) {
				selectedID = id
				active.Set(id)
			},
			OnClose: func(id string) {
				closedID = id
			},
		})
	}, 1280, 120)
	tt.Frame()

	mustRect := func(label string) ui.Rect {
		t.Helper()
		r, found := tt.Find(label)
		if !found {
			t.Fatalf("tab %q not found", label)
		}
		return r
	}
	rU1 := mustRect("Shell")
	rA1 := mustRect("Alpha 1")
	rA2 := mustRect("Alpha 2")
	rB1 := mustRect("Beta 1")
	rBad := mustRect("Bad Hex")
	rCfg := mustRect("Settings")

	if gap := rA1.X - (rU1.X + rU1.W); gap != 0 {
		t.Fatalf("gap Ungrouped->Alpha1 = %v, want 0", gap)
	}
	if gap := rA2.X - (rA1.X + rA1.W); gap != 0 {
		t.Fatalf("gap Alpha1->Alpha2 = %v, want 0", gap)
	}
	if gap := rB1.X - (rA2.X + rA2.W); gap != 0 {
		t.Fatalf("gap Alpha2->Beta1 = %v, want 0", gap)
	}
	if gap := rBad.X - (rB1.X + rB1.W); gap != 0 {
		t.Fatalf("gap Beta1->BadHex = %v, want 0", gap)
	}
	if gap := rCfg.X - (rBad.X + rBad.W); gap != 0 {
		t.Fatalf("gap BadHex->Settings = %v, want 0", gap)
	}

	img := tt.Image()
	topPx := func(r ui.Rect) (uint8, uint8, uint8) {
		px := img.RGBAAt(int(r.X+r.W/2), int(r.Y+1))
		return px.R, px.G, px.B
	}
	hasPurpleDot := func(r ui.Rect) bool {
		y := int(r.Y + r.H/2)
		for x := int(r.X + 4); x < int(r.X+r.W-26); x++ {
			px := img.RGBAAt(x, y)
			if px.B > 150 && px.R > 75 && int(px.B) > int(px.G)+40 {
				return true
			}
		}
		return false
	}

	a1R, a1G, a1B := topPx(rA1)
	if a1R != 0x7C || a1G != 0x6B || a1B != 0xF0 {
		t.Fatalf("active Alpha 1 top bar = (%02X,%02X,%02X), want (7C,6B,F0)", a1R, a1G, a1B)
	}
	seamPx := img.RGBAAt(int(rA1.X+rA1.W-1), int(rA1.Y+1))
	if seamPx.R != 0x7C || seamPx.G != 0x6B || seamPx.B != 0xF0 {
		t.Fatalf("in-group seam pixel between Alpha 1 and Alpha 2 = (%02X,%02X,%02X), want seamless (7C,6B,F0)",
			seamPx.R, seamPx.G, seamPx.B)
	}
	_, _, a2B := topPx(rA2)
	if a2B <= 0x30 || a2B >= a1B {
		t.Fatalf("inactive Alpha 2 top bar B=%d, want subtle tint between 48 and %d", a2B, a1B)
	}
	_, b1G, _ := topPx(rB1)
	if b1G <= 0x30 {
		t.Fatalf("inactive Beta 1 top bar G=%d, want visible green tint", b1G)
	}
	uR, uG, uB := topPx(rU1)
	badR, badG, badB := topPx(rBad)
	if uR != 0x0C || uG != 0x0C || uB != 0x0C {
		t.Fatalf("ungrouped top bar = (%02X,%02X,%02X), want background (0C,0C,0C)", uR, uG, uB)
	}
	if badR != 0x0C || badG != 0x0C || badB != 0x0C {
		t.Fatalf("invalid hex top bar = (%02X,%02X,%02X), want background (0C,0C,0C)", badR, badG, badB)
	}

	if !hasPurpleDot(rA1) {
		t.Fatal("expected 6px group color dot on groupStart tab Alpha 1")
	}
	if hasPurpleDot(rA2) {
		t.Fatal("did not expect group color dot on non-start tab Alpha 2")
	}

	if err := tt.Click("Beta 1"); err != nil {
		t.Fatalf("click Beta 1: %v", err)
	}
	if selectedID != "b1" || active.Peek() != "b1" {
		t.Fatalf("selectedID=%q active=%q, want b1", selectedID, active.Peek())
	}

	selectedID = ""
	if err := tt.Click("Close Alpha 2"); err != nil {
		t.Fatalf("click Close Alpha 2: %v", err)
	}
	if closedID != "a2" || selectedID != "" {
		t.Fatalf("closedID=%q selectedID=%q, want a2/empty", closedID, selectedID)
	}

	tabs.Set([]TabItem{
		{ID: "u1", Title: "Shell", Closable: true},
		{ID: "a2", Title: "Alpha 2", Closable: true, GroupID: "alpha", GroupLabel: "Alpha", GroupColor: "#7C6BF0"},
	})
	tt.Frame()
	img = tt.Image()
	rU1 = mustRect("Shell")
	rA2 = mustRect("Alpha 2")
	if gap := rA2.X - (rU1.X + rU1.W); gap != 0 {
		t.Fatalf("promoted groupStart Alpha 2 gap = %v, want 0", gap)
	}
	if !hasPurpleDot(rA2) {
		t.Fatal("expected promoted groupStart tab Alpha 2 to render 6px color dot")
	}

	assertReactiveClean(t, tt)
}

func TestFactoryTokensMicroTypographyAndCompactSidebar(t *testing.T) {
	if RadiusXS != 2 || RadiusSM != 3 || RadiusMD != 4 || RadiusLG != 6 {
		t.Fatalf("radius scale = (%v,%v,%v,%v), want (2,3,4,6)", RadiusXS, RadiusSM, RadiusMD, RadiusLG)
	}
	if !IsASCII("CPU 42%") || IsASCII("设置") || IsASCII("Agent 设置") {
		t.Fatal("IsASCII misclassified ASCII vs CJK input")
	}

	darkPal := theme.Campbell().Palette().EnhanceFactoryWarmPalette()
	if got := darkPal.UIPrimaryFill().Hex(); got != "#EEEEEE" {
		t.Fatalf("dark UIPrimaryFill = %s, want #EEEEEE", got)
	}
	if got := darkPal.UIPrimaryOnFill().Hex(); got != "#0A0A0A" {
		t.Fatalf("dark UIPrimaryOnFill = %s, want #0A0A0A", got)
	}
	if PrimaryFill(darkPal) != Color(darkPal.UIPrimaryFill()) ||
		PrimaryOnFill(darkPal) != Color(darkPal.UIPrimaryOnFill()) ||
		PrimaryHoverFill(darkPal) != Color(darkPal.UIPrimaryHoverFill()) ||
		PrimaryPressedFill(darkPal) != Color(darkPal.UIPrimaryPressedFill()) {
		t.Fatal("kit Primary* helpers drifted from DerivedPalette UIPrimary*")
	}

	lightPal := theme.Light().Palette().EnhanceFactoryWarmPalette()
	if got := lightPal.UIPrimaryFill().Hex(); got != "#111111" {
		t.Fatalf("light UIPrimaryFill = %s, want #111111", got)
	}
	if got := lightPal.UIPrimaryOnFill().Hex(); got != "#FFFFFF" {
		t.Fatalf("light UIPrimaryOnFill = %s, want #FFFFFF", got)
	}

	toks := ResolveTokens(Tokens{Palette: darkPal, Ruler: theme.DefaultLayoutRuler()})
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Padding(8), s.Gap(4)).Children(func() {
			MicroLabel(toks, "model & access")
			MicroLabel(toks, "界面语言")
			FieldLabel(toks, "bot name")
			Button(ButtonProps{Tokens: toks, Text: "Create", Variant: ButtonPrimary})
			SegmentedControl(SegmentedProps{
				Tokens:   toks,
				Label:    "Mode",
				Selected: "a",
				Options:  []SegmentedOption{{ID: "a", Label: "Pro"}, {ID: "b", Label: "Max"}},
			})
		})
	}, 400, 260)
	tt.Frame()
	if !tt.HasText("MODEL & ACCESS") || !tt.HasText("界面语言") || !tt.HasText("bot name") {
		t.Fatalf("MicroLabel/FieldLabel casing mismatch; texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)

	compact := NewSidebarState(toks.Ruler, true, 268)
	if compact.CurrentWidth() != 268 {
		t.Fatalf("compact sidebar width = %v, want 268", compact.CurrentWidth())
	}
	clamped := NewSidebarState(toks.Ruler, true, 180)
	if clamped.CurrentWidth() != SidebarCompactMinWidth {
		t.Fatalf("narrow sidebar width = %v, want %v", clamped.CurrentWidth(), SidebarCompactMinWidth)
	}
	rt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ResizableSidebar(ResizableSidebarProps{
				Tokens:  toks,
				State:   compact,
				Side:    SidebarLeft,
				Content: func() { ui.Text("Compact") },
			})
			ui.Box().Style(s.Grow(1), s.Height(s.Fill))
		})
	}, 1000, 400)
	rt.Frame()
	if rect, ok := rt.Find("Sidebar"); !ok || rect.W != 268 {
		t.Fatalf("compact ResizableSidebar rect = %+v (ok=%v), want width 268", rect, ok)
	}
	assertReactiveClean(t, rt)
}

func TestKitSizingContracts(t *testing.T) {
	if got := CompactFontSize(config.FontSpec{Size: 11}); got != MicroFontMinSize {
		t.Fatalf("CompactFontSize(11) = %v, want %v", got, MicroFontMinSize)
	}
	toks := sampleCampbellTokens()
	closeClicks := 0
	tt := ui.NewTester(func() {
		ui.Row().Style(s.Gap(8), s.Padding(8)).Children(func() {
			IconButton(IconButtonProps{Tokens: toks, Label: "Clamped icon", Size: 18, Icon: "plus"})
			CloseButton(toks, "Default close", 0, func() { closeClicks++ })
			CloseButton(toks, "Dialog close", IconButtonDialog, nil)
			Button(ButtonProps{Tokens: toks, Label: "Icon std", Icon: "plus"})
			Button(ButtonProps{Tokens: toks, Label: "Icon cmp", Icon: "plus", Compact: true})
		})
	}, 400, 120)
	tt.Frame()

	assertSquare := func(label string, want float32) {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok || r.W != want || r.H != want {
			t.Fatalf("%s rect = %+v (ok=%v), want %vx%v", label, r, ok, want, want)
		}
	}
	assertSquare("Clamped icon", 26)
	assertSquare("Default close", IconButtonStandard)
	assertSquare("Dialog close", IconButtonDialog)
	assertSquare("Icon std", ControlHeight)
	assertSquare("Icon cmp", IconButtonCompact)

	if err := tt.Click("Default close"); err != nil || closeClicks != 1 {
		t.Fatalf("CloseButton click err=%v clicks=%d, want nil/1", err, closeClicks)
	}
	assertReactiveClean(t, tt)
}

func TestComputeTabDropTarget(t *testing.T) {
	alphaCol, _ := ParseHexColor("#7C6BF0")
	betaCol, _ := ParseHexColor("#22C55E")
	rects := []TabDropRect{
		{ID: "u1", X: 0, W: 100},
		{ID: "a1", GroupID: "alpha", GroupColor: alphaCol, HasColor: true, X: 100, W: 100},
		{ID: "a2", GroupID: "alpha", GroupColor: alphaCol, HasColor: true, X: 200, W: 100},
		{ID: "b1", GroupID: "beta", GroupColor: betaCol, HasColor: true, X: 300, W: 100},
		{ID: "u2", X: 400, W: 100},
	}

	got := ComputeTabDropTarget(rects, "u1", 135)
	if !got.Valid || got.TargetIndex != 0 || got.TargetGroupID != "alpha" || !got.HasColor ||
		got.GroupColor != alphaCol || got.IndicatorX != 100 {
		t.Fatalf("ungrouped onto grouped inner-left = %+v, want idx=0 group=alpha ind=100", got)
	}

	got = ComputeTabDropTarget(rects, "u1", 175)
	if !got.Valid || got.TargetIndex != 1 || got.TargetGroupID != "alpha" || !got.HasColor ||
		got.GroupColor != alphaCol || got.IndicatorX != 200 {
		t.Fatalf("ungrouped between two group tabs (left) = %+v, want idx=1 group=alpha ind=200", got)
	}

	got = ComputeTabDropTarget(rects, "u1", 225)
	if !got.Valid || got.TargetIndex != 1 || got.TargetGroupID != "alpha" || !got.HasColor ||
		got.GroupColor != alphaCol || got.IndicatorX != 200 {
		t.Fatalf("ungrouped between two group tabs (right) = %+v, want idx=1 group=alpha ind=200", got)
	}

	got = ComputeTabDropTarget(rects, "u1", 110)
	if got.Valid {
		t.Fatalf("ungrouped onto outer-left of adjacent group (same pos) = %+v, want Valid=false", got)
	}

	got = ComputeTabDropTarget(rects, "a1", 265)
	if !got.Valid || got.TargetIndex != 2 || got.TargetGroupID != "alpha" || !got.HasColor ||
		got.IndicatorX != 300 {
		t.Fatalf("reorder within group a1->inner-right a2 = %+v, want idx=2 group=alpha ind=300", got)
	}

	got = ComputeTabDropTarget(rects, "a1", 290)
	if !got.Valid || got.TargetIndex != 2 || got.TargetGroupID != "" || got.HasColor ||
		got.IndicatorX != 300 {
		t.Fatalf("grouped past outer-right edge = %+v, want idx=2 ungrouped ind=300", got)
	}

	got = ComputeTabDropTarget(rects, "a1", 460)
	if !got.Valid || got.TargetIndex != 4 || got.TargetGroupID != "" || got.HasColor ||
		got.IndicatorX != 500 {
		t.Fatalf("grouped onto ungrouped region = %+v, want idx=4 ungrouped ind=500", got)
	}

	got = ComputeTabDropTarget(rects, "a1", 75)
	if !got.Valid || got.TargetIndex != 1 || got.TargetGroupID != "" || got.HasColor ||
		got.IndicatorX != 100 {
		t.Fatalf("grouped left onto ungrouped tab = %+v, want idx=1 ungrouped ind=100", got)
	}

	got = ComputeTabDropTarget(rects, "a1", 150)
	if got.Valid {
		t.Fatalf("self drop on own rect = %+v, want Valid=false", got)
	}

	got = ComputeTabDropTarget(rects, "a1", 220)
	if got.Valid {
		t.Fatalf("self drop onto sibling left half = %+v, want Valid=false", got)
	}

	got = ComputeTabDropTarget(rects, "b1", 520)
	if !got.Valid || got.TargetIndex != 4 || got.TargetGroupID != "" || got.IndicatorX != 500 {
		t.Fatalf("grouped past strip right edge = %+v, want idx=4 ungrouped ind=500", got)
	}

	onlyTwo := []TabDropRect{
		{ID: "a1", GroupID: "alpha", GroupColor: alphaCol, HasColor: true, X: 0, W: 100},
		{ID: "a2", GroupID: "alpha", GroupColor: alphaCol, HasColor: true, X: 100, W: 100},
	}
	got = ComputeTabDropTarget(onlyTwo, "a2", 220)
	if !got.Valid || got.TargetIndex != 1 || got.TargetGroupID != "" || got.IndicatorX != 200 {
		t.Fatalf("last grouped tab dragged past strip right = %+v, want idx=1 ungrouped ind=200", got)
	}

	if got := ComputeTabDropTarget(nil, "a1", 50); got.Valid {
		t.Fatalf("empty rects = %+v, want Valid=false", got)
	}
	if got := ComputeTabDropTarget(rects[:1], "u1", 50); got.Valid {
		t.Fatalf("single tab = %+v, want Valid=false", got)
	}
	if got := ComputeTabDropTarget(rects, "missing", 50); got.Valid {
		t.Fatalf("missing draggedID = %+v, want Valid=false", got)
	}
}

func TestTitleTabBarDragJoinLeaveAndReorder(t *testing.T) {
	toks := sampleCampbellTokens()
	tabs := ui.NewSignalFunc([]TabItem{
		{ID: "u1", Title: "Shell", Closable: true},
		{ID: "a1", Title: "Alpha 1", Closable: true, GroupID: "alpha", GroupLabel: "Alpha", GroupColor: "#7C6BF0"},
		{ID: "a2", Title: "Alpha 2", Closable: true, GroupID: "alpha", GroupLabel: "Alpha", GroupColor: "#7C6BF0"},
		{ID: "u2", Title: "Notes", Closable: true},
	}, slices.Equal)
	active := ui.NewSignal("u1")

	type moveCall struct {
		tabID         string
		targetIndex   int
		targetGroupID string
	}
	var moves []moveCall
	var selects []string
	var closes []string

	tt := ui.NewTester(func() {
		TitleTabBar(TitleTabBarProps{
			Tokens:   toks,
			Tabs:     tabs.Get,
			ActiveID: active.Get,
			OnSelect: func(id string) {
				selects = append(selects, id)
				active.Set(id)
			},
			OnClose: func(id string) {
				closes = append(closes, id)
			},
			OnMoveTab: func(tabID string, targetIndex int, targetGroupID string) {
				moves = append(moves, moveCall{
					tabID:         tabID,
					targetIndex:   targetIndex,
					targetGroupID: targetGroupID,
				})
			},
		})
	}, 1024, 120)
	tt.Frame()

	mustRect := func(label string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("element %q not found", label)
		}
		return r
	}

	if err := tt.Click("Alpha 1"); err != nil {
		t.Fatalf("click Alpha 1: %v", err)
	}
	if len(selects) != 1 || selects[0] != "a1" || len(moves) != 0 {
		t.Fatalf("normal click selects=%v moves=%v, want [a1]/empty", selects, moves)
	}

	selects = nil
	if err := tt.Click("Close Alpha 2"); err != nil {
		t.Fatalf("click Close Alpha 2: %v", err)
	}
	if len(closes) != 1 || closes[0] != "a2" || len(selects) != 0 || len(moves) != 0 {
		t.Fatalf("close click closes=%v selects=%v moves=%v, want [a2]/empty/empty", closes, selects, moves)
	}

	rU1 := mustRect("Shell")
	rA1 := mustRect("Alpha 1")
	rA2 := mustRect("Alpha 2")
	rU2 := mustRect("Notes")

	tinyStart := ui.Point{X: rU1.X + 40, Y: rU1.Center().Y}
	tt.Drag(tinyStart, ui.Point{X: tinyStart.X + 3, Y: tinyStart.Y})
	if len(moves) != 0 {
		t.Fatalf("sub-threshold drag fired OnMoveTab: %+v", moves)
	}

	selects = nil
	fromU1 := ui.Point{X: rU1.X + 40, Y: rU1.Center().Y}
	toA1Right := ui.Point{X: rA1.X + rA1.W*0.7, Y: rA1.Center().Y}
	tt.Press(fromU1, 0)
	tt.MoveTo(toA1Right)
	tt.Frame()
	if draggedRect, ok := tt.Find("Shell"); !ok || draggedRect.X <= rU1.X+10 {
		t.Fatalf("expected dragged tab Shell to follow pointer 1:1, before=%.1f during=%.1f", rU1.X, draggedRect.X)
	}
	if ind, ok := tt.Find("Tab drop indicator"); !ok || ind.W != 2.5 {
		t.Fatalf("expected visible 2.5px drop indicator during drag, got rect=%+v ok=%v", ind, ok)
	}
	tt.Release(toA1Right)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected dropped tab to settle smoothly with spring animation")
	}
	tt.Advance(500 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected dropped tab settle animation to converge cleanly")
	}
	if _, stillVisible := tt.Find("Tab drop indicator"); stillVisible {
		t.Fatal("drop indicator remained visible after release")
	}
	if len(moves) != 1 || moves[0] != (moveCall{tabID: "u1", targetIndex: 1, targetGroupID: "alpha"}) {
		t.Fatalf("drag ungrouped->grouped moves=%+v, want u1 idx=1 group=alpha", moves)
	}
	if len(selects) != 0 {
		t.Fatalf("drag unexpectedly fired OnSelect: %v", selects)
	}

	moves = nil
	selects = nil
	fromA1 := ui.Point{X: rA1.X + 40, Y: rA1.Center().Y}
	toU2 := ui.Point{X: rU2.X + rU2.W*0.7, Y: rU2.Center().Y}
	tt.Drag(fromA1, toU2)
	tt.Advance(500 * time.Millisecond)
	if len(moves) != 1 || moves[0] != (moveCall{tabID: "a1", targetIndex: 3, targetGroupID: ""}) {
		t.Fatalf("drag grouped->ungrouped moves=%+v, want a1 idx=3 group=''", moves)
	}
	if len(selects) != 0 {
		t.Fatalf("drag out unexpectedly fired OnSelect: %v", selects)
	}

	moves = nil
	toA2InnerRight := ui.Point{X: rA2.X + rA2.W*0.65, Y: rA2.Center().Y}
	tt.Drag(fromA1, toA2InnerRight)
	if len(moves) != 1 || moves[0] != (moveCall{tabID: "a1", targetIndex: 2, targetGroupID: "alpha"}) {
		t.Fatalf("drag reorder within group moves=%+v, want a1 idx=2 group=alpha", moves)
	}

	assertReactiveClean(t, tt)
}

func TestTokensLocaleHelpersAndCloseButtonTooltip(t *testing.T) {
	enToks := sampleCampbellTokens()
	if got := enToks.T(i18n.KeyCommonClose); got != "Close" {
		t.Fatalf("en T(KeyCommonClose) = %q, want Close", got)
	}
	if got := enToks.Plural(1, i18n.KeyKitCommandSingular, i18n.KeyKitCommandsPlural); got != "1 command" {
		t.Fatalf("en Plural(1) = %q, want '1 command'", got)
	}
	if got := enToks.Plural(3, i18n.KeyKitCommandSingular, i18n.KeyKitCommandsPlural); got != "3 commands" {
		t.Fatalf("en Plural(3) = %q, want '3 commands'", got)
	}
	if got := closeButtonTooltip(enToks, "Close pane p1"); got != "Close pane p1" {
		t.Fatalf("en closeButtonTooltip = %q", got)
	}

	zhToks := sampleCampbellTokens()
	zhToks.Locale = config.LocaleZhCN
	if got := zhToks.T(i18n.KeyCommonClose); got != "关闭" {
		t.Fatalf("zh T(KeyCommonClose) = %q, want '关闭'", got)
	}
	if got := zhToks.Plural(3, i18n.KeyKitCommandSingular, i18n.KeyKitCommandsPlural); got != "3 条命令" {
		t.Fatalf("zh Plural(3) = %q, want '3 条命令'", got)
	}
	if got := closeButtonTooltip(zhToks, "Close Git Review"); got != "关闭 Git 审查" {
		t.Fatalf("zh closeButtonTooltip(Close Git Review) = %q", got)
	}
	if got := closeButtonTooltip(zhToks, "Close pane p1"); got != "关闭分屏 p1" {
		t.Fatalf("zh closeButtonTooltip(Close pane p1) = %q", got)
	}
}

func TestTabTooltipIncludesTitleAndDeduplicatesBotHome(t *testing.T) {
	got := tabTooltipText(TabItem{GroupLabel: "Proj", Title: "main", Subtitle: "WSL"})
	if got != "Proj · main · WSL" {
		t.Fatalf("tabTooltipText with group+title+subtitle = %q, want %q", got, "Proj · main · WSL")
	}
	botSide := tabTooltipText(TabItem{GroupLabel: "test", Title: "Refactor chat"})
	if botSide != "test · Refactor chat" {
		t.Fatalf("bot side tab tooltip = %q, want %q", botSide, "test · Refactor chat")
	}
	botHome := tabTooltipText(TabItem{GroupLabel: "test", Title: "test"})
	if botHome != "test" {
		t.Fatalf("bot home tab tooltip = %q, want %q", botHome, "test")
	}
}

func TestMotionTokenBudgetsAndCurves(t *testing.T) {
	for name, ease := range map[string]ui.Easing{
		"EaseOut":    EaseOut,
		"EaseInOut":  EaseInOut,
		"EaseDrawer": EaseDrawer,
	} {
		if ease(0) != 0 || ease(1) != 1 {
			t.Errorf("%s endpoints = (%v, %v), want (0, 1)", name, ease(0), ease(1))
		}
		if mid := ease(0.5); mid <= 0 || mid >= 1 {
			t.Errorf("%s(0.5) = %v, want strictly inside (0, 1)", name, mid)
		}
	}
	if EaseOut(0.25) <= 0.5 {
		t.Errorf("EaseOut(0.25) = %v, want fast-start > 0.5", EaseOut(0.25))
	}

	uiTransitions := map[string]*ui.Transition{
		"Press":         PressTransition,
		"HoverColor":    HoverColorTransition,
		"HoverOpacity":  HoverOpacityTransition,
		"Popover":       PopoverTransition,
		"ModalBackdrop": ModalBackdropTransition,
		"ModalPanel":    ModalPanelTransition,
		"Sheet":         SheetTransition,
		"Collapse":      CollapseTransition,
		"Chevron":       ChevronTransition,
		"Float":         FloatTransition,
		"Tooltip":       TooltipTransition,
		"IconSwap":      IconSwapTransition,
		"Menu":          MenuTransition,
		"TrayFade":      TrayFadeTransition,
	}
	for name, tr := range uiTransitions {
		if tr.Animation.Duration <= 0 || tr.Animation.Duration > 300*time.Millisecond {
			t.Errorf("%s duration = %v, want in (0, 300ms]", name, tr.Animation.Duration)
		}
		if tr.ExitDuration > tr.Animation.Duration {
			t.Errorf("%s exit duration %v exceeds enter duration %v", name, tr.ExitDuration, tr.Animation.Duration)
		}
	}
	if !PopoverTransition.Flip || !TooltipTransition.Flip || !MenuTransition.Flip {
		t.Fatal("expected PopoverTransition, TooltipTransition, and MenuTransition to enable Flip")
	}
	if ListMoveAnimation.Duration != 160*time.Millisecond {
		t.Fatalf("ListMoveAnimation duration = %v, want 160ms", ListMoveAnimation.Duration)
	}
	if CopyConfirmDuration != 1500*time.Millisecond {
		t.Fatalf("CopyConfirmDuration = %v, want 1500ms", CopyConfirmDuration)
	}
	if cachedMatchedSlide("same", true, false) != cachedMatchedSlide("same", true, false) {
		t.Fatal("expected cachedMatchedSlide to return cached attr for identical key")
	}
	if cachedMatchedSlide(projectsActiveMatch{}, true, false) == cachedMatchedSlide(botsActiveMatch{}, true, false) {
		t.Fatal("expected Projects and Bots active slides to use distinct Match keys")
	}
	if MenuMotion(nil) != nil {
		t.Fatal("expected MenuMotion(nil) to return nil")
	}
}

func TestPopoverAndModalMotionAnimateAndSettleCleanly(t *testing.T) {
	open := ui.NewSignal(false)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Size(400, 300)).Children(func() {
			anchor := ui.ButtonBase().Label("Open").Style(s.Size(80, 30))
			ui.PopoverBase(anchor, open, func(panel ui.Element) {
				panel.Style(
					s.Size(160, 80),
					s.Background(s.RGB(38, 38, 38)),
					PopoverMotion(ui.SideBottom, s.Start),
				)
				ui.Text("Menu item")
			}, ui.Placement{Side: ui.SideBottom, Align: s.Start, Offset: 4})
		})
	}, 400, 300)
	defer tt.Close()

	tt.Frame()
	if tt.Animating() {
		t.Fatal("expected idle state before popover opens")
	}

	open.Set(true)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected popover enter transition to animate")
	}
	tt.Advance(250 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected popover enter transition to settle with zero idle animation")
	}

	open.Set(false)
	tt.Frame()
	if tt.HasText("Menu item") {
		t.Fatal("exiting popover content must be hidden from immediate text queries")
	}
	if !tt.Animating() {
		t.Fatal("expected popover exit transition to animate")
	}
	tt.Advance(200 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected popover exit transition to settle with zero idle animation")
	}

	tt.SetReduceMotion(true)
	open.Set(true)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected popover enter under ReduceMotion to settle cleanly")
	}
}

func TestSegmentedControlAndDialogMotionSettleCleanly(t *testing.T) {
	sel := ui.NewSignal("a")
	spacerH := ui.NewSignal(float32(0))
	dlgOpen := ui.NewSignal(false)
	toks := ResolveTokens(Tokens{Palette: theme.Campbell().Palette()})
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Size(480, 360), s.Padding(16), s.Background(Color(toks.Palette.Raw.Background))).Children(func() {
			ui.Dynamic(func() {
				if h := spacerH.Get(); h > 0 {
					ui.Box().Style(s.Height(h))
				}
				SegmentedControl(SegmentedProps{
					Tokens:   toks,
					Label:    "Mode",
					Selected: sel.Get(),
					Options: []SegmentedOption{
						{ID: "a", Label: "Alpha"},
						{ID: "b", Label: "Beta"},
					},
					OnSelect: func(id string) { sel.Set(id) },
				})
			})
			ui.DialogBase(dlgOpen, func(backdrop, panel ui.Element) {
				StyleDialog(toks, backdrop, panel, "Test dialog", 320)
				ui.Text("Dialog body")
			})
		})
	}, 480, 360)
	defer tt.Close()

	tt.Frame()
	if tt.FrameRequested() {
		t.Fatal("expected SegmentedControl to be at rest after initial paint")
	}
	sel.Set("b")
	tt.Frame()
	if !tt.FrameRequested() {
		t.Fatal("expected SegmentedControl local pill to animate on selection switch")
	}
	tt.Advance(240 * time.Millisecond)
	if tt.FrameRequested() {
		t.Fatal("expected SegmentedControl pill animation to settle")
	}

	beforeMode, ok := tt.Find("Mode")
	if !ok {
		t.Fatal("missing Mode segmented control")
	}
	spacerH.Set(96)
	tt.Frame()
	afterMode, ok := tt.Find("Mode")
	if !ok || afterMode.Y-beforeMode.Y < 90 {
		t.Fatalf("expected Mode control to shift down by ~96px, before=%+v after=%+v", beforeMode, afterMode)
	}
	if tt.FrameRequested() {
		t.Fatal("expected unchanged SegmentedControl not to animate on vertical layout shift")
	}
	img := tt.Image()
	oldPx := img.RGBAAt(int(beforeMode.X+beforeMode.W-5), int(beforeMode.Y+5))
	newPx := img.RGBAAt(int(afterMode.X+afterMode.W-5), int(afterMode.Y+5))
	if oldPx == newPx {
		t.Fatalf("expected active pill to move immediately with track, oldPx=%v newPx=%v", oldPx, newPx)
	}

	dlgOpen.Set(true)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected StyleDialog enter animation to run")
	}
	tt.Advance(280 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected StyleDialog enter animation to settle")
	}

	dlgOpen.Set(false)
	tt.Frame()
	if tt.HasText("Dialog body") {
		t.Fatal("exiting dialog content must be hidden from immediate text queries")
	}
	tt.Advance(220 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected StyleDialog exit animation to settle")
	}
}

func assertToggleAnimates(
	t *testing.T,
	name string,
	want bool,
	settle time.Duration,
	build func(open *ui.Signal[bool]),
) {
	t.Helper()
	open := ui.NewSignal(false)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Size(400, 300)).Children(func() { build(open) })
	}, 400, 300)
	defer tt.Close()

	tt.Frame()
	tt.Advance(300 * time.Millisecond)
	open.Set(true)
	tt.Frame()
	if got := tt.Animating(); got != want {
		t.Fatalf("%s: Animating() = %v, want %v", name, got, want)
	}
	if settle > 0 {
		tt.Advance(settle)
		if tt.Animating() {
			t.Fatalf("%s: expected animation to settle after %v", name, settle)
		}
	}
}

func TestMotionStructuralEnterChevronAndSwapRules(t *testing.T) {
	assertToggleAnimates(t, "R1 direct Show child enters", true, 240*time.Millisecond, func(open *ui.Signal[bool]) {
		ui.Show(open.Get, func() {
			ui.Box().Style(s.Size(32), s.Background(s.RGB(60, 60, 60)), FloatMotion(8))
		})
	})
	assertToggleAnimates(t, "R1 wrapped child Enter is inert", false, 0, func(open *ui.Signal[bool]) {
		ui.Show(open.Get, func() {
			ui.Row().Style(s.Position(s.Absolute), s.Left(0), s.Right(0)).Children(func() {
				ui.Box().Style(s.Size(32), s.Background(s.RGB(60, 60, 60)), FloatMotion(8))
			})
		})
	})
	assertToggleAnimates(t, "R2 stable Box with s.Dynamic Rotate animates", true, 240*time.Millisecond, func(open *ui.Signal[bool]) {
		ui.Box().Style(s.Size(12), ChevronMotion(), s.Dynamic(func() s.Attr {
			if open.Get() {
				return s.Rotate(180)
			}
			return s.Rotate(0)
		}))
	})
	assertToggleAnimates(t, "R2 Dynamic-rebuilt baked Rotate is inert", false, 0, func(open *ui.Signal[bool]) {
		ui.Dynamic(func() {
			rot := float32(0)
			if open.Get() {
				rot = 180
			}
			ui.Box().Style(s.Size(12), s.Rotate(rot), ChevronMotion())
		})
	})
	assertToggleAnimates(t, "IconSwapMotion animates and settles", true, 220*time.Millisecond, func(open *ui.Signal[bool]) {
		ui.Show(open.Get, func() {
			ui.Box().Style(s.Size(14), IconSwapMotion())
		})
	})
	assertToggleAnimates(t, "TrayFadeMotion animates and settles", true, 220*time.Millisecond, func(open *ui.Signal[bool]) {
		ui.Show(open.Get, func() {
			ui.Box().Style(s.Size(200, 32), TrayFadeMotion())
		})
	})

	active := ui.NewSignal(0)
	byPointer := ui.NewSignal(false)
	boxW := ui.NewSignal[float32](200)
	type testSlideKey struct{}
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(120)).Children(func() {
			for i := 0; i < 2; i++ {
				idx := i
				ui.Box().Style(s.Dynamic(func() s.Attr {
					return s.Size(boxW.Get(), 32)
				})).Children(func() {
					ui.Show(func() bool { return active.Get() == idx }, func() {
						ui.Box().Style(
							s.Width(s.Fill),
							s.Height(s.Fill),
							MatchedSlideFor(testSlideKey{}, fmt.Sprintf("item-%d", idx), byPointer.Get()),
						)
					})
				})
			}
		})
	}, 260, 120)
	defer tt.Close()

	tt.Frame()
	active.Set(1)
	tt.Frame()
	if tt.Animating() {
		t.Fatal("expected SlideMotionIf(false) to snap without animation")
	}

	byPointer.Set(true)
	active.Set(0)
	tt.Frame()
	active.Set(1)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected SlideMotionIf(true) to glide when switching by pointer")
	}
	tt.Advance(220 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected SlideMotionIf(true) to settle cleanly")
	}
	boxW.Set(240)
	tt.Frame()
	if tt.Animating() {
		t.Fatal("expected settled SlideMotionIf(true) indicator to track parent resize without lag animation")
	}

	busy := ui.NewSignal(false)
	var shown *ui.Signal[bool]
	dt := ui.NewTester(func() {
		shown = BindDelayedBool(busy.Get, LoadingRevealDelay)
		ui.Show(shown.Get, func() { ui.Text("Delayed loading") })
	}, 200, 80)
	defer dt.Close()
	dt.Frame()

	busy.Set(true)
	dt.Advance(80 * time.Millisecond)
	if dt.HasText("Delayed loading") {
		t.Fatal("expected BindDelayedBool to suppress sub-150ms loading flash")
	}
	busy.Set(false)
	dt.Advance(200 * time.Millisecond)
	if dt.HasText("Delayed loading") {
		t.Fatal("expected cancelled BindDelayedBool timer not to fire after reset")
	}

	busy.Set(true)
	dt.Advance(LoadingRevealDelay + 20*time.Millisecond)
	if !dt.HasText("Delayed loading") {
		t.Fatal("expected BindDelayedBool to reveal loading state after delay")
	}
}

func TestToastHostBoundedQueueDismissJumpAndZeroIdleTimers(t *testing.T) {
	tok := sampleCampbellTokens()
	tok.Locale = config.LocaleEN

	host := NewToastHost(ToastHostConfig{DefaultTTL: 0})
	defer host.Close()

	if host.HasActiveTimer() {
		t.Fatal("fresh ToastHost must have zero active timers")
	}
	if got := host.Visible(); len(got) != 0 {
		t.Fatalf("fresh ToastHost visible = %d, want 0", len(got))
	}

	var jumpedTo string
	tt := ui.NewTester(func() {
		ToastHostView(ToastHostProps{
			Tokens:    tok,
			Host:      host,
			OnJumpTab: func(tabID string) { jumpedTo = tabID },
		})
	}, 800, 600)
	defer tt.Close()

	tt.Frame()
	assertReactiveClean(t, tt)
	if tt.HasText(tok.T(i18n.KeyKitToastDismiss)) {
		t.Fatal("empty ToastHost must render no toast controls")
	}

	id1 := host.Push(ToastItem{Title: "First", Message: "m1", Tone: ToastInfo})
	_ = host.Push(ToastItem{Title: "Second", Message: "m2", Tone: ToastSuccess, TargetTabID: "tab-42"})
	_ = host.Push(ToastItem{Title: "Third", Message: "m3", Tone: ToastWarning})
	id4 := host.Push(ToastItem{Title: "Fourth", Message: "m4", Tone: ToastError})

	vis := host.Visible()
	if len(vis) != MaxVisibleToasts {
		t.Fatalf("visible count = %d, want %d", len(vis), MaxVisibleToasts)
	}
	if vis[0].Title != "Second" || vis[2].ID != id4 {
		t.Fatalf("expected newest 3 toasts [Second, Third, Fourth], got %+v", vis)
	}
	if host.Dismiss(id1) {
		t.Fatal("evicted toast id1 should not dismiss")
	}

	tt.Frame()
	assertReactiveClean(t, tt)
	if !tt.HasText("Second") || !tt.HasText("Fourth") || tt.HasText("First") {
		t.Fatal("ToastHostView did not render bounded newest 3 toasts")
	}

	jumpLabel := tok.T(i18n.KeyKitToastJumpToTab)
	if _, ok := tt.Find(jumpLabel); !ok {
		t.Fatal("expected jump-to-tab button on toast with TargetTabID")
	}
	if err := tt.Click(jumpLabel); err != nil {
		t.Fatalf("click jump button: %v", err)
	}
	tt.Frame()
	if jumpedTo != "tab-42" {
		t.Fatalf("jumpedTo = %q, want %q", jumpedTo, "tab-42")
	}

	for _, it := range host.Visible() {
		if !host.Dismiss(it.ID) {
			t.Fatalf("Dismiss(%q) returned false", it.ID)
		}
	}
	tt.Frame()
	assertReactiveClean(t, tt)
	if len(host.Visible()) != 0 || host.HasActiveTimer() {
		t.Fatalf("expected empty queue and zero timers, got visible=%d timer=%v",
			len(host.Visible()), host.HasActiveTimer())
	}
}

func TestToastHostBoundedAutoExpiryStopsTimerWhenEmpty(t *testing.T) {
	host := NewToastHost(ToastHostConfig{DefaultTTL: 40 * time.Millisecond})
	defer host.Close()

	if host.HasActiveTimer() {
		t.Fatal("idle ToastHost must not arm timer before Push")
	}
	host.Push(ToastItem{Title: "Transient", Message: "auto clear"})
	if !host.HasActiveTimer() {
		t.Fatal("expected one-shot expiry timer while expiring toast is active")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(host.Visible()) == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(host.Visible()) != 0 {
		t.Fatalf("expected toast to expire, still visible: %+v", host.Visible())
	}
	if host.HasActiveTimer() {
		t.Fatal("expected one-shot timer cleared when queue became empty")
	}
}

func TestStatusPillStoreDedupeBoundsAndRender(t *testing.T) {
	tok := sampleCampbellTokens()
	tok.Locale = config.LocaleEN

	store := NewStatusPillStore()
	if !store.Empty() || store.Len() != 0 {
		t.Fatal("fresh StatusPillStore must be empty")
	}

	pill := StatusPill{Scope: "ws-1", Key: "build", Label: "Building", Tone: "info", Priority: 10}
	if !store.SetPill(pill) {
		t.Fatal("first SetPill should report changed=true")
	}
	revAfterFirst := store.Rev().Peek()

	if !store.MatchesPill(pill) {
		t.Fatal("MatchesPill should return true for identical pill")
	}
	if store.SetPill(pill) {
		t.Fatal("identical SetPill must short-circuit and return false")
	}
	if store.Rev().Peek() != revAfterFirst {
		t.Fatalf("identical SetPill bumped rev %d -> %d", revAfterFirst, store.Rev().Peek())
	}

	prog := StatusProgress{Scope: "ws-1", Key: "build", Value: 0.42, Label: "Tests"}
	if !store.SetProgress(prog) {
		t.Fatal("first SetProgress should return true")
	}
	revAfterProg := store.Rev().Peek()
	if !store.MatchesProgress(prog) || store.SetProgress(prog) {
		t.Fatal("identical SetProgress must short-circuit")
	}
	if store.Rev().Peek() != revAfterProg {
		t.Fatalf("identical SetProgress bumped rev %d -> %d", revAfterProg, store.Rev().Peek())
	}

	if store.Len() != 1 {
		t.Fatalf("store.Len() = %d, want 1", store.Len())
	}

	tt := ui.NewTester(func() {
		StatusPillStrip(StatusPillStripProps{
			Tokens: tok,
			Store:  store,
		})
	}, 400, 200)
	defer tt.Close()
	tt.Frame()
	assertReactiveClean(t, tt)
	if !tt.HasText("Building") || !tt.HasText("Tests · 42%") {
		t.Fatal("StatusPillStrip missing expected pill or progress text")
	}

	if !store.SetPill(StatusPill{Scope: "ws-1", Key: "build", Label: ""}) {
		t.Fatal("clearing pill should report changed=true")
	}
	if !store.SetProgress(StatusProgress{Scope: "ws-1", Key: "build", Value: -1}) {
		t.Fatal("clearing progress should report changed=true")
	}
	if !store.Empty() {
		t.Fatalf("expected store empty after clearing both, len=%d", store.Len())
	}

	for i := 0; i < MaxStatusPillEntries+50; i++ {
		store.SetPill(StatusPill{
			Scope:    "global",
			Key:      fmt.Sprintf("k-%04d", i),
			Label:    fmt.Sprintf("Item %d", i),
			Priority: i % 5,
		})
	}
	if store.Len() != MaxStatusPillEntries {
		t.Fatalf("store.Len() = %d, want capped %d", store.Len(), MaxStatusPillEntries)
	}
}

func TestTitleTabBarTearOutSingleTabDragAndExternalDrop(t *testing.T) {
	toks := sampleCampbellTokens()
	tabs := ui.NewSignalFunc([]TabItem{
		{ID: "t1", Title: "Shell One", Closable: true},
		{ID: "t2", Title: "Shell Two", Closable: true},
		{ID: "settings", Title: "Settings", Closable: true},
	}, slices.Equal)
	active := ui.NewSignal("t1")
	dropCtl := NewTabBarDropController()

	var tornOut []string
	var singleDrags []string
	var moves []string
	var selects []string

	tt := ui.NewTester(func() {
		TitleTabBar(TitleTabBarProps{
			Tokens:         toks,
			Tabs:           tabs.Get,
			ActiveID:       active.Get,
			DropController: dropCtl,
			OnSelect:       func(id string) { selects = append(selects, id) },
			OnMoveTab:      func(id string, _ int, _ string) { moves = append(moves, id) },
			CanTearOutTab:  func(id string) bool { return id != "settings" },
			OnTearOutTab: func(id string, _ float32, _ ui.Point) {
				tornOut = append(tornOut, id)
			},
			OnDragSingleTab: func(id string, _ float32, _ ui.Point) {
				singleDrags = append(singleDrags, id)
			},
		})
	}, 900, 160)
	defer tt.Close()
	tt.Frame()

	rT2, ok := tt.Find("Shell Two")
	if !ok {
		t.Fatal("Shell Two tab not found")
	}
	start := ui.Point{X: rT2.X + 40, Y: rT2.Center().Y}
	tt.Press(start, 0)
	tt.MoveTo(ui.Point{X: start.X + 4, Y: start.Y + 48})
	tt.Release(ui.Point{X: start.X + 4, Y: start.Y + 48})
	tt.Frame()
	if len(tornOut) != 1 || tornOut[0] != "t2" {
		t.Fatalf("vertical drag tornOut=%v, want [t2]", tornOut)
	}
	if len(moves) != 0 || len(selects) != 0 {
		t.Fatalf("tear-out must not fire moves=%v or selects=%v", moves, selects)
	}

	tornOut = nil
	rSet, ok := tt.Find("Settings")
	if !ok {
		t.Fatal("Settings tab not found")
	}
	setStart := ui.Point{X: rSet.X + 30, Y: rSet.Center().Y}
	tt.Press(setStart, 0)
	tt.MoveTo(ui.Point{X: setStart.X, Y: setStart.Y + 50})
	tt.Release(ui.Point{X: setStart.X, Y: setStart.Y + 50})
	tt.Frame()
	if len(tornOut) != 0 {
		t.Fatalf("non-detachable tab fired OnTearOutTab: %v", tornOut)
	}

	tabs.Set([]TabItem{{ID: "t1", Title: "Shell One", Closable: true}})
	tt.Frame()
	rT1, ok := tt.Find("Shell One")
	if !ok {
		t.Fatal("Shell One tab not found")
	}
	sStart := ui.Point{X: rT1.X + 30, Y: rT1.Center().Y}
	tt.Press(sStart, 0)
	tt.MoveTo(ui.Point{X: sStart.X + 12, Y: sStart.Y + 10})
	tt.Release(ui.Point{X: sStart.X + 12, Y: sStart.Y + 10})
	tt.Frame()
	if len(singleDrags) != 1 || singleDrags[0] != "t1" {
		t.Fatalf("single-tab drag=%v, want [t1]", singleDrags)
	}
	if len(selects) != 0 {
		t.Fatalf("single-tab drag unexpectedly fired OnSelect: %v", selects)
	}

	res := dropCtl.SetExternalHover(rT1.X + rT1.W*0.75)
	tt.Frame()
	if !res.Valid || res.TargetIndex != 1 {
		t.Fatalf("SetExternalHover right half = %+v, want Valid TargetIndex=1", res)
	}
	if _, visible := tt.Find("Tab drop indicator"); !visible {
		t.Fatal("expected external Tab drop indicator visible")
	}
	dropCtl.ClearExternalHover()
	tt.Frame()
	if _, visible := tt.Find("Tab drop indicator"); visible {
		t.Fatal("expected external Tab drop indicator hidden after ClearExternalHover")
	}
	assertReactiveClean(t, tt)
}

func TestLocalAnimWeakContextCleanupAndMatchedSlideBound(t *testing.T) {
	var wp weak.Pointer[ui.Context]
	func() {
		ctx := new(ui.Context)
		wp = weak.Make(ctx)
		prepareLocalScalarAnim(ctx, "gc-cleanup-key", 1)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		localAnimMu.Lock()
		_, still := localAnimRegistered[wp]
		localAnimMu.Unlock()
		if !still {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	localAnimMu.Lock()
	_, still := localAnimRegistered[wp]
	localAnimMu.Unlock()
	if still {
		t.Fatal("expected localAnimRegistered entry cleaned up after *ui.Context GC")
	}

	type dynSlideKey int
	for i := 0; i < matchedSlideMaxEntries+20; i++ {
		_ = cachedMatchedSlide(dynSlideKey(i), true, false)
	}
	n := matchedSlideCache.len()
	if n > matchedSlideMaxEntries {
		t.Fatalf("matchedSlideCache len = %d, exceeds %d", n, matchedSlideMaxEntries)
	}
}

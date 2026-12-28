package markdown

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// A table's header cells are named by their text, and a link in one is
// in the tree too.
func TestViewTableHeaderLinks(t *testing.T) {
	src := "| [Name](https://go.dev) | Size |\n|---|---|\n| a.txt | 1 KB |\n"
	tt := ui.NewTester(func() { View(src, nil) }, 600, 400)
	for _, name := range []string{"Name", "Size"} {
		if _, ok := tt.AccessByRole(ui.RoleColumnHeader, name); !ok {
			t.Errorf("no column header named %q", name)
		}
	}
	if _, ok := tt.AccessByRole(ui.RoleLink, "Name"); !ok {
		t.Error("the header's link is not in the tree")
	}
}

// Text streamed again, after the view showed it whole and was emptied,
// fades in again.
func TestFadeReplayed(t *testing.T) {
	const src = "First paragraph here.\n\n1. An item\n2. Another\n\nLast one.\n"
	text, done := ui.NewSignal(src), ui.NewSignal(true)
	var v *ViewElement
	tt := ui.NewTester(func() {
		v = Stream(text, done, &Options{Reveal: &Reveal{Unit: ByParagraph}})
	}, 600, 400)
	text.Set("")
	done.Set(false)
	tt.Frame()
	text.Set(src)
	tt.Frame()
	faded := false
	for range 20 {
		tt.Advance(10 * time.Millisecond)
		for _, n := range v.st.elems {
			if n.row.pass != v.st.pass {
				continue
			}
			for _, sp := range n.row.para.spans {
				a := style.Resolve(sp.Style).TextColor().A
				faded = faded || style.Resolve(sp.Style).TextColor().IsSet() && a > 0 && a < 200
			}
		}
	}
	if !faded {
		t.Error("text streamed again did not fade in")
	}
}

// Without Theme.InlineCodeSize, a theme's CodeSize sets the size of
// inline code too, as it did before InlineCodeSize: relative to the text
// around it, a heading's included, with the code's font and background
// and the weight of bold around it.
func TestLegacyCodeSizeStillSetsInlineSize(t *testing.T) {
	o := &Options{Theme: &Theme{FontSize: 14, CodeSize: 12.0 / 14}}
	for _, dark := range []bool{false, true} {
		base := ui.LightTheme()
		if dark {
			base = ui.DarkTheme()
		}
		th := resolve(o.Theme, DefaultTheme(base))
		found := 0
		for _, sp := range spansOf(t, "已改成：**`安全设备统计.xlsx`** → `01-危险源`（17 项）\n\n# 标题 `heading`\n", o) {
			want := float32(12)
			switch sp.Text {
			case "安全设备统计.xlsx", "01-危险源":
			case "heading":
				want = th.em(th.Headings[0].Size) * (12.0 / 14)
			default:
				continue
			}
			found++
			if style.Resolve(sp.Style).FontSize() != want || style.Resolve(sp.Style).Font() != th.CodeFont {
				t.Errorf("dark %v: %q: %+v, want size %v in the code's font", dark, sp.Text, sp.Style, want)
			}
			if sp.Text == "安全设备统计.xlsx" && style.Resolve(sp.Style).FontWeight() != th.StrongWeight {
				t.Error("bold code lost weight")
			}
		}
		if found != 3 {
			t.Fatalf("found %d inline code spans", found)
		}
		if th.em(th.CodeSize) != 12 {
			t.Fatal("code block size changed")
		}
	}
	tt := ui.NewTester(func() { View("text\n\n```text\nblock\n```", o) }, 320, 300)
	if _, ok := tt.Find("block"); !ok {
		t.Fatal("code block missing")
	}
}

// Without a theme, or with one leaving it, inline code is 0.875 em.
func TestInlineCodeSizeWithoutTheme(t *testing.T) {
	for i, o := range []*Options{nil, {}} {
		th := DefaultTheme(ui.LightTheme())
		found := false
		for _, sp := range spansOf(t, "run `go test`", o) {
			if sp.Text == "go test" {
				found = true
				if want := th.em(0.875); style.Resolve(sp.Style).FontSize() != want {
					t.Errorf("options %d: code span size %v, want %v", i, style.Resolve(sp.Style).FontSize(), want)
				}
			}
		}
		if !found {
			t.Fatalf("options %d: no code span", i)
		}
	}
}

// OnLink handles every link, and an anchor it sets, read by Anchor, is
// scrolled to.
func TestViewOnLinkSetsAnchor(t *testing.T) {
	anchor := ui.NewSignal("")
	var clicked []string
	o := &Options{Anchor: anchor.Get, OnLink: func(dest string) {
		clicked = append(clicked, dest)
		if strings.HasPrefix(dest, "#") {
			anchor.Set(dest)
		}
	}}
	source := "[Jump](#target) [File](next.md)\n\n" + strings.Repeat("A paragraph before the destination.\n\n", 30) + "# Target\n\nDestination.\n"
	scroll := ui.NewScrollState()
	tt := ui.NewTester(func() {
		ui.ScrollView().TrackScroll(scroll).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			View(source, o)
		})
	}, 400, 160)
	clickText(t, tt, "Jump File", "File")
	clickText(t, tt, "Jump File", "Jump")
	tt.Advance(time.Second)
	if len(clicked) != 2 || clicked[0] != "next.md" || clicked[1] != "#target" {
		t.Fatalf("OnLink got %q, want next.md and #target", clicked)
	}
	if scroll.Y() <= 0 {
		t.Fatal("the anchor OnLink set did not reveal its heading")
	}
	if len(tt.OpenedURLs()) != 0 {
		t.Fatalf("links escaped to the system opener: %q", tt.OpenedURLs())
	}
}

// Code streamed in parts becomes a link once CodeLink takes it whole.
func TestViewCodeLinkStreaming(t *testing.T) {
	asked := 0
	var opened []string
	o := &Options{Reveal: &Reveal{Unit: AtOnce, Fade: -1},
		CodeLink: func(code string) (string, bool) {
			asked++
			return "file:" + code, strings.Contains(code, "/")
		},
		OnLink: func(dest string) { opened = append(opened, dest) },
	}
	src := ui.NewSignal("")
	tt := ui.NewTester(func() { Stream(src, false, o) }, 600, 400)
	for _, part := range []string{"Open `a/b", ".go` now", " and `c/d.go`."} {
		src.Set(src.Peek() + part)
		tt.Frame()
	}
	clickText(t, tt, "Open a/b.go now and c/d.go.", "c/d.go")
	clickText(t, tt, "Open a/b.go now and c/d.go.", "a/b.go")
	if want := []string{"file:c/d.go", "file:a/b.go"}; strings.Join(opened, " ") != strings.Join(want, " ") {
		t.Errorf("opened %q, want %q", opened, want)
	}
	if asked == 0 {
		t.Error("never asked")
	}
}

// Streaming later paragraphs and reveal fade ticks must not re-invoke CodeLink
// for already-resolved earlier paragraphs.
func TestStreamCodeLinkSkipsStableParagraphs(t *testing.T) {
	calls := map[string]int{}
	o := &Options{
		CodeLink: func(code string) (string, bool) {
			calls[code]++
			return "file:" + code, strings.HasSuffix(code, ".go")
		},
	}
	src := ui.NewSignal("First paragraph with `early.go`.\n\nSecond paragraph with `second.go`.\n\n")
	done := ui.NewSignal(false)
	tt := ui.NewTester(func() { Stream(src, done, o) }, 600, 400)
	// Reveal the first two paragraphs completely.
	for range 40 {
		tt.Advance(50 * time.Millisecond)
	}
	earlyBefore := calls["early.go"]
	secondBefore := calls["second.go"]
	if earlyBefore == 0 || secondBefore == 0 {
		t.Fatalf("expected initial CodeLink calls, got early=%d second=%d", earlyBefore, secondBefore)
	}
	// Stream 20 tokens into a third paragraph with reveal fade ticks running.
	tail := src.Peek() + "Third paragraph streaming"
	for range 20 {
		tail += " word"
		src.Set(tail)
		tt.Advance(16 * time.Millisecond)
	}
	done.Set(true)
	for range 20 {
		tt.Advance(16 * time.Millisecond)
	}
	if calls["early.go"] != earlyBefore {
		t.Errorf("early.go re-resolved during tail streaming: before=%d after=%d", earlyBefore, calls["early.go"])
	}
	if calls["second.go"] != secondBefore {
		t.Errorf("second.go re-resolved during tail streaming: before=%d after=%d", secondBefore, calls["second.go"])
	}
}

// A signal read by LinkColor still updates an earlier stable paragraph even
// after streaming additional paragraphs.
func TestStreamResolverSignalStillUpdatesEarlierParagraph(t *testing.T) {
	on := ui.NewSignal(false)
	o := &Options{
		Theme:     &Theme{Link: themeBlue},
		Reveal:    &Reveal{Unit: AtOnce, Fade: -1},
		LinkColor: asides(on),
	}
	src := ui.NewSignal("Paragraph one [aside](x:aside).\n\n")
	var v *ViewElement
	tt := ui.NewTester(func() { v = Stream(src, false, o) }, 600, 400)
	tt.Frame()
	src.Set(src.Peek() + "Paragraph two with plain text.\n\nParagraph three.\n")
	tt.Frame()
	if got := spanColors(t, v.st, 1)["aside"]; got != themeBlue {
		t.Fatalf("before toggle: color=%v, want %v", got, themeBlue)
	}
	on.Set(true)
	tt.Frame()
	if got := spanColors(t, v.st, 1)["aside"]; got != asideRed {
		t.Fatalf("after toggle: color=%v, want %v", got, asideRed)
	}
}

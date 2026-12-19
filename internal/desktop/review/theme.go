package review

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// DiffPaletteColors holds the resolved Codex CLI diff surface colors converted
// from theme.DerivedPalette.Diff into MyGo style.Color tokens.
type DiffPaletteColors struct {
	AddedLine     s.Color
	AddedInline   s.Color
	RemovedLine   s.Color
	RemovedInline s.Color
}

func DiffColors(tokens kit.Tokens) DiffPaletteColors {
	dp := kit.ResolveDiffPalette(tokens)
	return DiffPaletteColors{
		AddedLine:     kit.Color(dp.AddedLine),
		AddedInline:   kit.Color(dp.AddedInline),
		RemovedLine:   kit.Color(dp.RemovedLine),
		RemovedInline: kit.Color(dp.RemovedInline),
	}
}

func DiffViewFont(tokens kit.Tokens) editor.Font {
	norm := kit.NormalizeTerminalFont(tokens.TerminalFont)
	return editor.Font{
		Family: norm.Family,
		Size:   max(norm.Size-1, 12),
	}
}

func contrastDiffColors(p theme.DerivedPalette, bg theme.RGBA) (addFg, delFg theme.RGBA) {
	addFg = theme.ForegroundColorWithMinimumContrast(p.Raw.ANSI.Normal.Green, bg, theme.MinContrastText)
	delFg = theme.ForegroundColorWithMinimumContrast(p.Raw.ANSI.Normal.Red, bg, theme.MinContrastText)
	return addFg, delFg
}

func renderCompactDiffStats(t kit.Tokens, bg theme.RGBA, added, removed int) {
	if added <= 0 && removed <= 0 {
		return
	}
	p := t.Palette
	addFg, delFg := contrastDiffColors(p, bg)
	ui.Row().Style(
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(0, 4),
		s.NoShrink(true),
	).Children(func() {
		if added > 0 {
			kit.TabularText(
				kit.FormatDiffAddition(added),
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(addFg)),
			)
		}
		if removed > 0 {
			kit.TabularText(
				kit.FormatDiffDeletion(removed),
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(delFg)),
			)
		}
	})
}

// BuildDiffEditorTheme constructs an *editor.Theme for MyGo editor.DiffView
// derived exclusively from tokens.Palette and tokens.Palette.Diff.
func BuildDiffEditorTheme(tokens kit.Tokens) *editor.Theme {
	t := kit.ResolveTokens(tokens)
	uiTheme := theme.ToUIThemeWithRuler(t.Palette, t.Ruler)
	kit.ApplyUIFontTheme(uiTheme, t.UIFont)
	return theme.ToDiffEditorTheme(t.Palette, uiTheme)
}

func renderDiffSeparator(tokens kit.Tokens) func(sep ui.Element, ds *editor.DiffSeparator) {
	t := kit.ResolveTokens(tokens)
	p := t.Palette
	r := t.Ruler
	sepW := float32(r.PanelSeparatorWidth)
	monoSize := max(kit.NormalizeTerminalFont(t.TerminalFont).Size-2, 11)

	return func(sep ui.Element, ds *editor.DiffSeparator) {
		hdr := strings.TrimSpace(ds.Header)
		if ds.Blank || (ds.Lines == 0 && hdr == "") {
			sep.Style(s.Height(0), s.Overflow(s.Clip))
			return
		}
		topBorder := sepW
		if ds.First {
			topBorder = 0
		}
		if ds.Lines > 0 {
			sep.Style(s.Padding(0))
			bar := ui.Row().Style(
				s.Grow(1),
				s.Height(s.Fill),
				s.Align(s.Center),
				s.Padding(0, 10),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(topBorder, 0, sepW, 0),
				s.BorderColor(kit.Color(p.Outline)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface2))),
			).OnClick(ds.ExpandAll)
			bar.Children(func() {
				labelText := fmt.Sprintf("Expand %d unmodified lines", ds.Lines)
				kit.TabularText(
					labelText,
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
			return
		}

		sep.Style(s.Padding(0))
		ui.Row().Style(
			s.Grow(1),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Padding(0, 10),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(topBorder, 0, sepW, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(hdr).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.FontSize(monoSize),
				s.TextColor(kit.Color(p.TextSub)),
				s.SingleLine(true),
			)
		})
	}
}

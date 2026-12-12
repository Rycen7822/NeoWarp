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

// ResolveDiffPalette returns the active Codex CLI diff palette from tokens,
// selecting dark or light by background luminance if Diff was left zero-valued.
func ResolveDiffPalette(tokens kit.Tokens) theme.DiffPalette {
	return kit.ResolveDiffPalette(tokens)
}

// DiffColors converts the active theme.DerivedPalette.Diff into MyGo colors.
func DiffColors(tokens kit.Tokens) DiffPaletteColors {
	dp := ResolveDiffPalette(tokens)
	return DiffPaletteColors{
		AddedLine:     kit.Color(dp.AddedLine),
		AddedInline:   kit.Color(dp.AddedInline),
		RemovedLine:   kit.Color(dp.RemovedLine),
		RemovedInline: kit.Color(dp.RemovedInline),
	}
}

// DiffViewFont builds the independent monospace editor.Font from tokens.
func DiffViewFont(tokens kit.Tokens) editor.Font {
	norm := kit.NormalizeTerminalFont(tokens.TerminalFont)
	return editor.Font{
		Family: norm.Family,
		Size:   norm.Size,
	}
}

// BuildDiffEditorTheme constructs an *editor.Theme for MyGo editor.DiffView
// derived exclusively from tokens.Palette and tokens.Palette.Diff.
func BuildDiffEditorTheme(tokens kit.Tokens) *editor.Theme {
	t := kit.ResolveTokens(tokens)
	uiTheme := theme.ToUIThemeWithRuler(t.Palette, t.Ruler)
	kit.ApplyUIFontTheme(uiTheme, t.UIFont)
	return theme.ToDiffEditorTheme(t.Palette, uiTheme)
}

// renderDiffSeparator renders collapsed-line and multi-op separators inside
// editor.DiffView using strictly NeoWarp semantic tokens. Single-hunk "@@"
// headers with zero collapsed lines stay visually quiet to match Rust 0.2.0.
func renderDiffSeparator(tokens kit.Tokens) func(sep ui.Element, ds *editor.DiffSeparator) {
	t := kit.ResolveTokens(tokens)
	p := t.Palette
	r := t.Ruler
	pad := float32(r.ControlRadius)
	padH := float32(r.PanelRadius) + float32(r.ControlRadius)

	return func(sep ui.Element, ds *editor.DiffSeparator) {
		if ds.Blank || (ds.Lines == 0 && !strings.Contains(ds.Header, "tool operation")) {
			sep.Style(s.Height(0), s.Overflow(s.Clip))
			return
		}
		sep.Style(s.Padding(pad))
		bar := ui.Row().Style(
			s.Grow(1),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Gap(pad),
			s.Padding(0, padH),
			s.Radius(pad),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		)
		bar.Children(func() {
			if ds.Lines > 0 {
				labelText := fmt.Sprintf("Expand %d unmodified lines", ds.Lines)
				kit.TabularText(
					labelText,
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
					s.Cursor(s.CursorPointer),
				).OnClick(ds.ExpandAll)
				return
			}
			ui.Text(ds.Header).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.SingleLine(true),
			)
		})
	}
}

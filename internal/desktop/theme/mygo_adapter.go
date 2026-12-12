package theme

import (
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	defaultUIFontSizePX float32 = 12.0
	defaultUISpacingPX  float32 = 4.0
)

// ToStyleColor converts a pure theme RGBA token into a MyGo style.Color
// preserving exact 8-bit sRGB channels and alpha.
func ToStyleColor(c RGBA) style.Color {
	if c.A == 0 && c.R == 0 && c.G == 0 && c.B == 0 {
		return style.Transparent
	}
	if c.A == 255 {
		return style.RGB(c.R, c.G, c.B)
	}
	return style.RGBA(c.R, c.G, c.B, float32(c.A)/float32(255.0))
}

// ToUITheme converts DerivedPalette into a MyGo ui.Theme using DefaultLayoutRuler
// so window chrome, controls, and terminal canvas share identical colors.
func ToUITheme(p DerivedPalette) *ui.Theme {
	return ToUIThemeWithRuler(p, DefaultLayoutRuler())
}

// ToUIThemeWithRuler converts DerivedPalette and ruler into a MyGo ui.Theme.
func ToUIThemeWithRuler(p DerivedPalette, ruler LayoutRuler) *ui.Theme {
	base := ui.DarkTheme()
	if p.Raw.IsLight {
		base = ui.LightTheme()
	}
	bg := p.Raw.Background.Solid()
	accent := p.Raw.Accent.Solid()
	inverseText := PickBestForegroundColor(p.Neutral6, bg, p.Raw.Foreground, MinContrastText)

	radius := float32(ruler.ControlRadius)
	if radius <= 0 {
		radius = float32(DefaultLayoutRuler().ControlRadius)
	}

	base.Dark = !p.Raw.IsLight
	base.DisabledOpacity = float32(TextTierOpacity(TextTierDisabled)) / float32(100.0)
	base.Background = ToStyleColor(bg)
	base.Surface = ToStyleColor(p.Surface1)
	base.SurfaceHover = ToStyleColor(p.Surface2)
	base.SurfacePressed = ToStyleColor(p.Surface3)
	base.Border = ToStyleColor(p.Outline)
	base.BorderStrong = ToStyleColor(p.SplitPaneBorder)
	base.Text = ToStyleColor(p.TextMain)
	base.TextMuted = ToStyleColor(p.TextSub)
	base.Accent = ToStyleColor(accent)
	base.AccentHover = ToStyleColor(p.AccentHover)
	base.AccentPressed = ToStyleColor(p.AccentActive)
	base.AccentText = ToStyleColor(p.AccentText)
	base.InactiveAccent = ToStyleColor(p.Neutral5)
	base.Danger = ToStyleColor(p.StatusError)
	base.Warning = ToStyleColor(p.StatusWarning)
	base.Success = ToStyleColor(p.StatusGreen)
	base.Selection = ToStyleColor(p.TextSelection)
	base.Focus = ToStyleColor(p.AccentOverlayStep(4))
	base.Scrollbar = ToStyleColor(p.ForegroundOverlay(4))
	base.Inverse = ToStyleColor(p.Neutral6)
	base.InverseText = ToStyleColor(inverseText)
	base.Radius = radius
	base.FontSize = defaultUIFontSizePX
	base.Spacing = defaultUISpacingPX
	return base
}

// ToTerminalTheme converts DerivedPalette into a MyGo plugins/terminal.Theme
// synchronized with ToUITheme so canvas background, foreground, cursor,
// selection, search, and 16-color ANSI palette match the desktop chrome.
func ToTerminalTheme(p DerivedPalette) *terminal.Theme {
	bg := p.Raw.Background.Solid()
	fg := p.Raw.Foreground.Solid()
	cursor := p.Raw.EffectiveCursor().Solid()
	cursorText := PickBestForegroundColor(cursor, bg, fg, MinContrastText)
	searchText := PickBestForegroundColor(p.StatusYellow, bg, fg, MinContrastText)

	ansi := p.Raw.ANSI.Array()
	var palette [16]style.Color
	for i, c := range ansi {
		palette[i] = ToStyleColor(c.Solid())
	}

	return &terminal.Theme{
		Foreground:         ToStyleColor(fg),
		Background:         ToStyleColor(bg),
		Cursor:             ToStyleColor(cursor),
		CursorText:         ToStyleColor(cursorText),
		Selection:          ToStyleColor(p.TextSelection),
		Search:             ToStyleColor(WithOpacity(p.StatusYellow, 40)),
		SearchText:         ToStyleColor(searchText),
		SearchSelected:     ToStyleColor(p.Raw.Accent.Solid()),
		SearchSelectedText: ToStyleColor(p.AccentText),
		Palette:            palette,
	}
}

// ToEditorTheme converts DerivedPalette into a MyGo ui/editor.Theme aligned
// with ToUITheme and the theme's semantic diff/status tokens.
func ToEditorTheme(p DerivedPalette, uiTheme *ui.Theme) *editor.Theme {
	if uiTheme == nil {
		uiTheme = ToUITheme(p)
	}
	et := editor.DefaultTheme(uiTheme)
	add, remove, _ := p.DiffBadgeColors()

	et.Background = ToStyleColor(p.Raw.Background.Solid())
	et.Text = ToStyleColor(p.Raw.Foreground.Solid())
	et.Cursor = ToStyleColor(p.Raw.EffectiveCursor().Solid())
	et.Selection = ToStyleColor(p.TextSelection)
	et.Error = ToStyleColor(p.StatusError)
	et.Warning = ToStyleColor(p.StatusWarning)
	et.Added = ToStyleColor(add)
	et.Deleted = ToStyleColor(remove)
	et.Modified = ToStyleColor(p.Raw.Accent.Solid())
	return et
}

// ToDiffEditorTheme converts DerivedPalette into a MyGo ui/editor.Theme
// configured for diff views with line numbers, guides, inactive selection, and
// semantic diff badge/token colors.
func ToDiffEditorTheme(p DerivedPalette, uiTheme *ui.Theme) *editor.Theme {
	et := ToEditorTheme(p, uiTheme)
	addBadge, removeBadge, replaceBadge := p.DiffBadgeColors()

	et.LineNumber = ToStyleColor(p.TextHint)
	et.ActiveLineNumber = ToStyleColor(p.TextMain)
	et.ActiveLine = ToStyleColor(p.Surface1)
	et.InactiveSelection = ToStyleColor(WithOpacity(p.TextSelection, 60))
	et.IndentGuide = ToStyleColor(p.Outline)
	et.WrapGuide = ToStyleColor(p.Outline)
	et.Added = ToStyleColor(addBadge)
	et.Deleted = ToStyleColor(removeBadge)
	et.Modified = ToStyleColor(replaceBadge)
	et.Tokens[editor.TokenInserted].Color = ToStyleColor(addBadge)
	et.Tokens[editor.TokenDeleted].Color = ToStyleColor(removeBadge)
	return et
}

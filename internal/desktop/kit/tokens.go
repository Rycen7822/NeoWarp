package kit

import (
	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
)

const (
	InputHistoryMaxItems      = 500
	InputHistoryMaxBytes      = 4 << 20
	InputHistoryMaxEntryBytes = 64 << 10

	IconSizeMicro   float32 = 14
	IconSizeControl float32 = 16
	IconSizeChrome  float32 = 18

	IconButtonCompact  float32 = 28
	IconButtonStandard float32 = 30
	IconButtonDialog   float32 = 32

	ControlHeight        float32 = 34
	ControlHeightCompact float32 = 30

	MicroFontMinSize float32 = 12.0
)

// Tokens bundles the semantic palette, layout ruler, and independent font
// specifications consumed by every kit primitive.
type Tokens struct {
	Palette      theme.DerivedPalette
	Ruler        theme.LayoutRuler
	UIFont       config.FontSpec
	TerminalFont config.FontSpec
	Locale       config.Locale
}

func (t Tokens) T(key i18n.Key) string {
	return i18n.T(t.Locale, key)
}

func (t Tokens) Tf(key i18n.Key, args ...any) string {
	return i18n.Tf(t.Locale, key, args...)
}

func (t Tokens) Plural(n int, singular, plural i18n.Key) string {
	if n == 1 {
		return t.T(singular)
	}
	return t.Tf(plural, n)
}

func TokensFromTheme(th theme.Theme, uiFont, termFont config.FontSpec) Tokens {
	var t Tokens
	if th != nil {
		t.Palette = theme.EnhanceDarkUIText(th.Palette())
		t.Ruler = th.Ruler()
	}
	t.UIFont = uiFont
	t.TerminalFont = termFont
	return ResolveTokens(t)
}

// ResolveTokens fills any zero layout ruler dimensions with
// theme.DefaultLayoutRuler() and normalizes the independent UI and terminal
// font specifications.
func ResolveTokens(t Tokens) Tokens {
	t.Ruler = ResolveRuler(t.Ruler)
	t.UIFont = NormalizeUIFont(t.UIFont)
	t.TerminalFont = NormalizeTerminalFont(t.TerminalFont)
	return t
}

// ResolveRuler fills zero-valued LayoutRuler fields from
// theme.DefaultLayoutRuler so kit primitives always use valid ruler metrics.
func ResolveRuler(r theme.LayoutRuler) theme.LayoutRuler {
	def := theme.DefaultLayoutRuler()
	if r.TitleBarHeight <= 0 {
		r.TitleBarHeight = def.TitleBarHeight
	}
	if r.TabBarHeight <= 0 {
		r.TabBarHeight = def.TabBarHeight
	}
	if r.PanelHeaderHeight <= 0 {
		r.PanelHeaderHeight = def.PanelHeaderHeight
	}
	if r.SidebarDefaultWidth <= 0 {
		r.SidebarDefaultWidth = def.SidebarDefaultWidth
	}
	if r.SidebarMinWidth <= 0 {
		r.SidebarMinWidth = def.SidebarMinWidth
	}
	if r.SplitDividerWidth <= 0 {
		r.SplitDividerWidth = def.SplitDividerWidth
	}
	if r.SplitDividerHitPadding <= 0 {
		r.SplitDividerHitPadding = def.SplitDividerHitPadding
	}
	if r.PanelSeparatorWidth <= 0 {
		r.PanelSeparatorWidth = def.PanelSeparatorWidth
	}
	if r.ControlRadius <= 0 {
		r.ControlRadius = def.ControlRadius
	}
	if r.PanelRadius <= 0 {
		r.PanelRadius = def.PanelRadius
	}
	if r.IconButtonSize <= 0 {
		r.IconButtonSize = def.IconButtonSize
	}
	if r.IconGlyphSize <= 0 {
		r.IconGlyphSize = def.IconGlyphSize
	}
	if r.WindowDefaultWidth <= 0 {
		r.WindowDefaultWidth = def.WindowDefaultWidth
	}
	if r.WindowDefaultHeight <= 0 {
		r.WindowDefaultHeight = def.WindowDefaultHeight
	}
	if r.WindowMinWidth <= 0 {
		r.WindowMinWidth = def.WindowMinWidth
	}
	if r.WindowMinHeight <= 0 {
		r.WindowMinHeight = def.WindowMinHeight
	}
	return r
}

// Color converts a theme.RGBA token into a MyGo style.Color.
// Zero-alpha colors return style.Transparent.
func Color(c theme.RGBA) s.Color {
	if c.A == 0 {
		return s.Transparent
	}
	return s.RGBA(c.R, c.G, c.B, float32(c.A)/255.0)
}

// WindowTitleBarHeight returns the canonical hidden title bar height in DIPs
// for mygo.WindowOptions.TitleBarHeight.
func WindowTitleBarHeight(ruler theme.LayoutRuler) int {
	return ResolveRuler(ruler).TitleBarHeight
}

// HeaderHeight returns the canonical fixed header height in DIPs derived from
// the layout ruler.
func HeaderHeight(ruler theme.LayoutRuler) float32 {
	return float32(ResolveRuler(ruler).PanelHeaderHeight)
}

// TabBarHeight returns the canonical fixed tab bar height in DIPs derived from
// the layout ruler.
func TabBarHeight(ruler theme.LayoutRuler) float32 {
	return float32(ResolveRuler(ruler).TabBarHeight)
}

func gapSmall(r theme.LayoutRuler) float32 {
	return float32(r.ControlRadius)
}

func gapMedium(r theme.LayoutRuler) float32 {
	return float32(r.PanelRadius)
}

// CompactFontSize derives a secondary label font size from the UI font spec.
func CompactFontSize(f config.FontSpec) float32 {
	size := NormalizeUIFont(f).Size - 1
	if size < MicroFontMinSize {
		return MicroFontMinSize
	}
	return size
}

// ResolveDiffPalette returns the active Codex CLI diff palette from tokens,
// selecting dark or light by background luminance if Diff was left zero-valued.
func ResolveDiffPalette(tokens Tokens) theme.DiffPalette {
	dp := tokens.Palette.Diff
	if dp.AddedLine.A == 0 || dp.RemovedLine.A == 0 || dp.AddedInline.A == 0 || dp.RemovedInline.A == 0 {
		return theme.SelectDiffPalette(tokens.Palette.Raw.Background)
	}
	return dp
}

// ResolveTokensOrDefault resolves tokens, substituting Campbell defaults when
// the palette background and foreground are both zero-valued.
func ResolveTokensOrDefault(tokens Tokens) Tokens {
	if tokens.Palette.Raw.Background.A == 0 && tokens.Palette.Raw.Foreground.A == 0 {
		tokens.Palette = theme.EnhanceDarkUIText(theme.Campbell().Palette())
	}
	return ResolveTokens(tokens)
}

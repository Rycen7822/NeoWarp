// Package theme defines pure design-system color, palette, diff, and layout
// ruler contracts aligned with fixtures/ui-reference/ui-tokens.json and
// NeoWarp ADE §3.4. It carries zero UI backend imports so both derivation
// engines and UI kits share a single dependency-free token vocabulary.
package theme

import "fmt"

const (
	// DefaultDarkThemeID is the canonical default dark theme (Windows Terminal Campbell).
	DefaultDarkThemeID = "windows_terminal_campbell"
	// DefaultLightThemeID is the canonical default light theme.
	DefaultLightThemeID = "light"
	// FallbackThemeID is used when a configured theme ID cannot be resolved.
	FallbackThemeID = DefaultDarkThemeID

	// IconStrokeWidthPX is the uniform stroke width for linear 16px SVG icons.
	IconStrokeWidthPX float32 = 1.5
	// IconGridSizePX is the base grid size for NeoWarp linear SVG icons.
	IconGridSizePX = 16
)

// RGBA represents an 8-bit sRGB color with straight (non-premultiplied) alpha.
// The zero value (A == 0) denotes transparent or unset.
type RGBA struct {
	R uint8 `json:"r"`
	G uint8 `json:"g"`
	B uint8 `json:"b"`
	A uint8 `json:"a"`
}

// RGB constructs an opaque RGBA color (A == 255).
func RGB(r, g, b uint8) RGBA {
	return RGBA{R: r, G: g, B: b, A: 255}
}

// Solid returns c with alpha forced to 255 (opaque).
func (c RGBA) Solid() RGBA {
	c.A = 255
	return c
}

// WithAlpha returns a copy of c with alpha set to a.
func (c RGBA) WithAlpha(a uint8) RGBA {
	c.A = a
	return c
}

// Hex formats c as "#RRGGBB" when opaque or "#RRGGBBAA" when translucent.
func (c RGBA) Hex() string {
	if c.A == 255 {
		return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
	}
	return c.HexRGBA()
}

// HexRGBA always formats c as "#RRGGBBAA".
func (c RGBA) HexRGBA() string {
	return fmt.Sprintf("#%02X%02X%02X%02X", c.R, c.G, c.B, c.A)
}

// Ansi8 holds one 8-color ANSI bank (normal or bright).
type Ansi8 struct {
	Black   RGBA `json:"black"`
	Red     RGBA `json:"red"`
	Green   RGBA `json:"green"`
	Yellow  RGBA `json:"yellow"`
	Blue    RGBA `json:"blue"`
	Magenta RGBA `json:"magenta"`
	Cyan    RGBA `json:"cyan"`
	White   RGBA `json:"white"`
}

// Ansi16 holds the 16 standard terminal ANSI colors.
type Ansi16 struct {
	Normal Ansi8 `json:"normal"`
	Bright Ansi8 `json:"bright"`
}

// Array returns the 16 ANSI colors in standard xterm index order
// (0..7 normal, 8..15 bright).
func (a Ansi16) Array() [16]RGBA {
	return [16]RGBA{
		a.Normal.Black,
		a.Normal.Red,
		a.Normal.Green,
		a.Normal.Yellow,
		a.Normal.Blue,
		a.Normal.Magenta,
		a.Normal.Cyan,
		a.Normal.White,
		a.Bright.Black,
		a.Bright.Red,
		a.Bright.Green,
		a.Bright.Yellow,
		a.Bright.Blue,
		a.Bright.Magenta,
		a.Bright.Cyan,
		a.Bright.White,
	}
}

// ThemeInput is the minimal theme definition from which all UI surfaces,
// text ramps, borders, overlays, and diff palettes are derived (ADE §3.4).
type ThemeInput struct {
	ID         string `json:"id,omitempty"`
	Name       string `json:"name"`
	IsLight    bool   `json:"is_light"`
	Background RGBA   `json:"background"`
	Foreground RGBA   `json:"foreground"`
	Accent     RGBA   `json:"accent"`
	// Cursor overrides the terminal cursor color; zero alpha falls back to Accent.
	Cursor RGBA   `json:"cursor"`
	ANSI   Ansi16 `json:"ansi"`
}

// EffectiveCursor returns Cursor when set (A > 0), otherwise Accent per
// ui-tokens.json cursor_fallback_rule.
func (t ThemeInput) EffectiveCursor() RGBA {
	if t.Cursor.A == 0 {
		return t.Accent
	}
	return t.Cursor
}

// DiffPalette holds Codex CLI true-color diff background tokens.
type DiffPalette struct {
	AddedLine     RGBA `json:"added_line"`
	AddedInline   RGBA `json:"added_inline"`
	RemovedLine   RGBA `json:"removed_line"`
	RemovedInline RGBA `json:"removed_inline"`
}

// DarkDiffPalette returns the Codex CLI dark diff palette (luminance <= 0.5).
func DarkDiffPalette() DiffPalette {
	return DiffPalette{
		AddedLine:     RGB(0x21, 0x3A, 0x2B),
		AddedInline:   RGB(0x2F, 0x4B, 0x3A),
		RemovedLine:   RGB(0x4A, 0x22, 0x1D),
		RemovedInline: RGB(0x5E, 0x2D, 0x28),
	}
}

// LightDiffPalette returns the Codex CLI light diff palette (luminance > 0.5).
func LightDiffPalette() DiffPalette {
	return DiffPalette{
		AddedLine:     RGB(0xDA, 0xFB, 0xE1),
		AddedInline:   RGB(0xAC, 0xEE, 0xBB),
		RemovedLine:   RGB(0xFF, 0xEB, 0xE9),
		RemovedInline: RGB(0xFF, 0xCE, 0xCB),
	}
}

// LayoutRuler defines the canonical NeoWarp 0.2.0 aligned layout dimensions in
// logical DIPs so UI kit primitives never hardcode ad-hoc sizes.
type LayoutRuler struct {
	TitleBarHeight         int `json:"title_bar_height_px"`
	TabBarHeight           int `json:"tab_bar_height_px"`
	PanelHeaderHeight      int `json:"panel_header_height_px"`
	SidebarDefaultWidth    int `json:"sidebar_default_width_px"`
	SidebarMinWidth        int `json:"sidebar_min_width_px"`
	SplitDividerWidth      int `json:"split_divider_width_px"`
	SplitDividerHitPadding int `json:"split_divider_hit_padding_px"`
	PanelSeparatorWidth    int `json:"panel_separator_width_px"`
	ControlRadius          int `json:"control_border_radius_px"`
	PanelRadius            int `json:"panel_corner_radius_px"`
	IconButtonSize         int `json:"icon_button_size_px"`
	IconGlyphSize          int `json:"icon_glyph_size_px"`
	WindowDefaultWidth     int `json:"window_default_width_px"`
	WindowDefaultHeight    int `json:"window_default_height_px"`
	WindowMinWidth         int `json:"window_min_width_px"`
	WindowMinHeight        int `json:"window_min_height_px"`
}

// DefaultLayoutRuler returns the canonical NeoWarp ADE §3.4 layout ruler
// (34px chrome/headers, 320/240px resizable sidebar, 1px split divider).
func DefaultLayoutRuler() LayoutRuler {
	return LayoutRuler{
		TitleBarHeight:         34,
		TabBarHeight:           34,
		PanelHeaderHeight:      34,
		SidebarDefaultWidth:    320,
		SidebarMinWidth:        240,
		SplitDividerWidth:      1,
		SplitDividerHitPadding: 4,
		PanelSeparatorWidth:    1,
		ControlRadius:          4,
		PanelRadius:            8,
		IconButtonSize:         24,
		IconGlyphSize:          16,
		WindowDefaultWidth:     1280,
		WindowDefaultHeight:    800,
		WindowMinWidth:         480,
		WindowMinHeight:        192,
	}
}

// DerivedPalette holds all semantic UI, overlay, status, and diff colors
// derived from a single ThemeInput per fixtures/ui-reference/ui-tokens.json.
type DerivedPalette struct {
	// Surfaces and neutral steps blended from Background toward Foreground
	// at 5 / 10 / 15 / 20 / 40 / 60 / 90 percent.
	Surface1 RGBA `json:"surface_1"`
	Surface2 RGBA `json:"surface_2"`
	Surface3 RGBA `json:"surface_3"`
	Neutral4 RGBA `json:"neutral_4"`
	Neutral5 RGBA `json:"neutral_5"`
	Neutral6 RGBA `json:"neutral_6"`
	Neutral7 RGBA `json:"neutral_7"`

	// Four-tier text ramp on the primary background (90 / 60 / 40 / 20 percent).
	TextMain     RGBA `json:"text_main"`
	TextSub      RGBA `json:"text_sub"`
	TextHint     RGBA `json:"text_hint"`
	TextDisabled RGBA `json:"text_disabled"`

	// Interactive button and accent states (hover 10%, active 20%).
	ButtonHover   RGBA `json:"button_hover"`
	ButtonActive  RGBA `json:"button_active"`
	AccentHover   RGBA `json:"accent_hover"`
	AccentActive  RGBA `json:"accent_active"`
	AccentText    RGBA `json:"accent_text"`
	AccentOverlay RGBA `json:"accent_overlay"`
	TextSelection RGBA `json:"text_selection"`

	// Chrome borders and focus dimming overlays.
	Outline             RGBA `json:"outline"`
	InactivePaneOverlay RGBA `json:"inactive_pane_overlay"`
	SplitPaneBorder     RGBA `json:"split_pane_border"`
	UnfocusedHeaderDim  RGBA `json:"unfocused_header_dim"`

	// Fixed semantic status colors (#C28000 / #BC362A / #E5A01A / #1CA05A).
	StatusWarning RGBA `json:"status_warning"`
	StatusError   RGBA `json:"status_error"`
	StatusYellow  RGBA `json:"status_yellow"`
	StatusGreen   RGBA `json:"status_green"`

	// Diff holds the luminance-selected Codex CLI diff palette.
	Diff DiffPalette `json:"diff"`

	// Raw preserves the originating minimal theme input.
	Raw ThemeInput `json:"raw"`
}

// TextTier selects one of the four ADE §3.4 text opacity levels (90/60/40/20%).
type TextTier uint8

const (
	TextTierMain TextTier = iota
	TextTierSub
	TextTierHint
	TextTierDisabled
)

// Deriver computes a complete DerivedPalette from a minimal ThemeInput
// following the exact color math in fixtures/ui-reference/ui-tokens.json.
type Deriver interface {
	Derive(input ThemeInput) DerivedPalette
}

// DeriverFunc adapts a pure derivation function to the Deriver interface.
type DeriverFunc func(input ThemeInput) DerivedPalette

// Derive calls f(input).
func (f DeriverFunc) Derive(input ThemeInput) DerivedPalette {
	return f(input)
}

// Theme provides semantic color tokens, layout ruler dimensions, and
// contrast-aware text selection to desktop UI primitives.
type Theme interface {
	ID() string
	Name() string
	IsLight() bool
	Palette() DerivedPalette
	Ruler() LayoutRuler
	// TextOn picks the WCAG-compliant foreground color on surface at tier.
	TextOn(surface RGBA, tier TextTier) RGBA
}

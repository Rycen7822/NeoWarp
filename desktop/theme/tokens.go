// Package theme defines design-system color palettes, layout rulers, and MyGo theme adapters.
package theme

const hexDigits = "0123456789ABCDEF"

const (
	DefaultDarkThemeID  = "windows_terminal_campbell"
	DefaultLightThemeID = "light"
	FallbackThemeID     = DefaultDarkThemeID

	IconStrokeWidthPX float32 = 1.5
	IconGridSizePX            = 16
)

// RGBA is an 8-bit sRGB color with straight (non-premultiplied) alpha; A == 0 means transparent or unset.
type RGBA struct {
	R uint8 `json:"r"`
	G uint8 `json:"g"`
	B uint8 `json:"b"`
	A uint8 `json:"a"`
}

func RGB(r, g, b uint8) RGBA {
	return RGBA{R: r, G: g, B: b, A: 255}
}

func (c RGBA) Solid() RGBA {
	c.A = 255
	return c
}

func (c RGBA) WithAlpha(a uint8) RGBA {
	c.A = a
	return c
}

func (c RGBA) Hex() string {
	if c.A == 255 {
		buf := [7]byte{
			'#',
			hexDigits[c.R>>4], hexDigits[c.R&0xF],
			hexDigits[c.G>>4], hexDigits[c.G&0xF],
			hexDigits[c.B>>4], hexDigits[c.B&0xF],
		}
		return string(buf[:])
	}
	return c.HexRGBA()
}

func (c RGBA) HexRGBA() string {
	buf := [9]byte{
		'#',
		hexDigits[c.R>>4], hexDigits[c.R&0xF],
		hexDigits[c.G>>4], hexDigits[c.G&0xF],
		hexDigits[c.B>>4], hexDigits[c.B&0xF],
		hexDigits[c.A>>4], hexDigits[c.A&0xF],
	}
	return string(buf[:])
}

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

type Ansi16 struct {
	Normal Ansi8 `json:"normal"`
	Bright Ansi8 `json:"bright"`
}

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

func (t ThemeInput) EffectiveCursor() RGBA {
	if t.Cursor.A == 0 {
		return t.Accent
	}
	return t.Cursor
}

type DiffPalette struct {
	AddedLine     RGBA `json:"added_line"`
	AddedInline   RGBA `json:"added_inline"`
	RemovedLine   RGBA `json:"removed_line"`
	RemovedInline RGBA `json:"removed_inline"`
}

func DarkDiffPalette() DiffPalette {
	return DiffPalette{
		AddedLine:     RGB(0x21, 0x3A, 0x2B),
		AddedInline:   RGB(0x2F, 0x4B, 0x3A),
		RemovedLine:   RGB(0x4A, 0x22, 0x1D),
		RemovedInline: RGB(0x5E, 0x2D, 0x28),
	}
}

func LightDiffPalette() DiffPalette {
	return DiffPalette{
		AddedLine:     RGB(0xDA, 0xFB, 0xE1),
		AddedInline:   RGB(0xAC, 0xEE, 0xBB),
		RemovedLine:   RGB(0xFF, 0xEB, 0xE9),
		RemovedInline: RGB(0xFF, 0xCE, 0xCB),
	}
}

// LayoutRuler holds canonical layout dimensions in logical DIPs.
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

func DefaultLayoutRuler() LayoutRuler {
	return LayoutRuler{
		TitleBarHeight:         42,
		TabBarHeight:           42,
		PanelHeaderHeight:      42,
		SidebarDefaultWidth:    400,
		SidebarMinWidth:        300,
		SplitDividerWidth:      1,
		SplitDividerHitPadding: 5,
		PanelSeparatorWidth:    1,
		ControlRadius:          5,
		PanelRadius:            10,
		IconButtonSize:         30,
		IconGlyphSize:          20,
		WindowDefaultWidth:     1280,
		WindowDefaultHeight:    800,
		WindowMinWidth:         480,
		WindowMinHeight:        192,
	}
}

type DerivedPalette struct {
	Surface1 RGBA `json:"surface_1"`
	Surface2 RGBA `json:"surface_2"`
	Surface3 RGBA `json:"surface_3"`
	Neutral4 RGBA `json:"neutral_4"`
	Neutral5 RGBA `json:"neutral_5"`
	Neutral6 RGBA `json:"neutral_6"`
	Neutral7 RGBA `json:"neutral_7"`

	TextMain     RGBA `json:"text_main"`
	TextSub      RGBA `json:"text_sub"`
	TextHint     RGBA `json:"text_hint"`
	TextDisabled RGBA `json:"text_disabled"`

	ButtonHover   RGBA `json:"button_hover"`
	ButtonActive  RGBA `json:"button_active"`
	AccentHover   RGBA `json:"accent_hover"`
	AccentActive  RGBA `json:"accent_active"`
	AccentText    RGBA `json:"accent_text"`
	AccentOverlay RGBA `json:"accent_overlay"`
	TextSelection RGBA `json:"text_selection"`

	Outline             RGBA `json:"outline"`
	InactivePaneOverlay RGBA `json:"inactive_pane_overlay"`
	SplitPaneBorder     RGBA `json:"split_pane_border"`
	UnfocusedHeaderDim  RGBA `json:"unfocused_header_dim"`

	StatusWarning RGBA `json:"status_warning"`
	StatusError   RGBA `json:"status_error"`
	StatusYellow  RGBA `json:"status_yellow"`
	StatusGreen   RGBA `json:"status_green"`

	Diff DiffPalette `json:"diff"`

	Raw ThemeInput `json:"raw"`
}

type TextTier uint8

const (
	TextTierMain TextTier = iota
	TextTierSub
	TextTierHint
	TextTierDisabled
)

type Deriver interface {
	Derive(input ThemeInput) DerivedPalette
}

type DeriverFunc func(input ThemeInput) DerivedPalette

func (f DeriverFunc) Derive(input ThemeInput) DerivedPalette {
	return f(input)
}

type Theme interface {
	ID() string
	Name() string
	IsLight() bool
	Palette() DerivedPalette
	Ruler() LayoutRuler
	TextOn(surface RGBA, tier TextTier) RGBA
}

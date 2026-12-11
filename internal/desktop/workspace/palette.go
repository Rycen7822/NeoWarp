// Package workspace renders the active tab's binary SplitTree of native
// MyGo plugins/terminal views with 1px dividers, inactive pane dimming overlays,
// optional subtle 1px OSC 133 prompt status indicators, and strict hidden/closed
// tab resource lifecycle management (DetachView on hide; Close + Job Object +
// scrollback budget release on close).
package workspace

import (
	mygoterm "github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

// DefaultPalette returns the canonical Windows Terminal Campbell DerivedPalette
// aligned with fixtures/ui-reference/ui-tokens.json when no custom theme is provided.
func DefaultPalette() theme.DerivedPalette {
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
	return theme.DerivedPalette{
		Surface1:            theme.RGB(0x15, 0x15, 0x15),
		Surface2:            theme.RGB(0x1F, 0x1F, 0x1F),
		Surface3:            theme.RGB(0x28, 0x28, 0x28),
		Neutral4:            theme.RGB(0x32, 0x32, 0x32),
		Neutral5:            theme.RGB(0x58, 0x58, 0x58),
		Neutral6:            theme.RGB(0x81, 0x81, 0x81),
		Neutral7:            theme.RGB(0xB8, 0xB8, 0xB8),
		TextMain:            theme.RGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xE5},
		TextSub:             theme.RGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0x99},
		TextHint:            theme.RGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0x66},
		TextDisabled:        theme.RGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0x33},
		ButtonHover:         theme.RGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0x19},
		ButtonActive:        theme.RGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0x33},
		AccentHover:         theme.RGB(0x5B, 0x8F, 0xFF),
		AccentActive:        theme.RGB(0x2E, 0x63, 0xDB),
		AccentText:          theme.RGB(0x0C, 0x0C, 0x0C),
		AccentOverlay:       theme.RGBA{R: 0x3B, G: 0x78, B: 0xFF, A: 0x3F},
		TextSelection:       theme.RGBA{R: 0x76, G: 0xA7, B: 0xFA, A: 0x66},
		Outline:             theme.RGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0x19},
		InactivePaneOverlay: theme.RGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0x19},
		SplitPaneBorder:     theme.RGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0x26},
		UnfocusedHeaderDim:  theme.RGBA{R: 0x0C, G: 0x0C, B: 0x0C, A: 0x72},
		StatusWarning:       theme.RGB(0xC2, 0x80, 0x00),
		StatusError:         theme.RGB(0xBC, 0x36, 0x2A),
		StatusYellow:        theme.RGB(0xE5, 0xA0, 0x1A),
		StatusGreen:         theme.RGB(0x1C, 0xA0, 0x5A),
		Diff:                theme.DarkDiffPalette(),
		Raw:                 raw,
	}
}

// ResolvePaletteAndRuler extracts palette and layout ruler from th, falling
// back to Campbell defaults when th is nil or fields are unset.
func ResolvePaletteAndRuler(th theme.Theme) (theme.DerivedPalette, theme.LayoutRuler) {
	ruler := theme.DefaultLayoutRuler()
	if th == nil {
		return DefaultPalette(), ruler
	}
	pal := th.Palette()
	if r := th.Ruler(); r.SplitDividerWidth > 0 {
		ruler = r
	}
	def := DefaultPalette()
	if pal.InactivePaneOverlay.A == 0 {
		pal.InactivePaneOverlay = def.InactivePaneOverlay
	}
	if pal.SplitPaneBorder.A == 0 {
		pal.SplitPaneBorder = def.SplitPaneBorder
	}
	if pal.Outline.A == 0 {
		pal.Outline = def.Outline
	}
	if pal.StatusGreen.A == 0 {
		pal.StatusGreen = def.StatusGreen
	}
	if pal.StatusError.A == 0 {
		pal.StatusError = def.StatusError
	}
	if pal.StatusWarning.A == 0 {
		pal.StatusWarning = def.StatusWarning
	}
	if pal.StatusYellow.A == 0 {
		pal.StatusYellow = def.StatusYellow
	}
	if pal.Raw.Background.A == 0 {
		pal.Raw = def.Raw
	}
	return pal, ruler
}

// ToStyleColor converts a design-system theme.RGBA into a MyGo style.Color.
func ToStyleColor(c theme.RGBA) s.Color {
	if c.A == 0 {
		return s.Transparent
	}
	return s.RGBA(c.R, c.G, c.B, float32(c.A)/255.0)
}

// BuildWorkspaceUITheme builds a scoped MyGo ui.Theme whose Border token maps
// directly to DerivedPalette.SplitPaneBorder so native 1px split dividers match
// NeoWarp ADE §3.4 tokens without hardcoded RGBs.
func BuildWorkspaceUITheme(pal theme.DerivedPalette) *ui.Theme {
	t := ui.DarkTheme()
	if pal.Raw.IsLight {
		t = ui.LightTheme()
	}
	t.Dark = !pal.Raw.IsLight
	t.Background = ToStyleColor(pal.Raw.Background)
	t.Surface = ToStyleColor(pal.Surface1)
	t.SurfaceHover = ToStyleColor(pal.Surface2)
	t.SurfacePressed = ToStyleColor(pal.Surface3)
	t.Border = ToStyleColor(pal.SplitPaneBorder)
	t.Text = ToStyleColor(pal.TextMain)
	t.TextMuted = ToStyleColor(pal.TextSub)
	t.Accent = ToStyleColor(pal.Raw.Accent)
	t.AccentHover = ToStyleColor(pal.AccentHover)
	t.AccentPressed = ToStyleColor(pal.AccentActive)
	t.AccentText = ToStyleColor(pal.AccentText)
	t.Selection = ToStyleColor(pal.TextSelection)
	return t
}

// BuildTerminalTheme converts a theme.DerivedPalette into a synchronized MyGo
// plugins/terminal Theme so terminal canvases match the desktop chrome.
func BuildTerminalTheme(pal theme.DerivedPalette) *mygoterm.Theme {
	ansi := pal.Raw.ANSI.Array()
	var palette [16]s.Color
	for i, c := range ansi {
		palette[i] = ToStyleColor(c)
	}
	bg := ToStyleColor(pal.Raw.Background)
	fg := ToStyleColor(pal.Raw.Foreground)
	cursor := ToStyleColor(pal.Raw.EffectiveCursor())
	accent := ToStyleColor(pal.Raw.Accent)
	return &mygoterm.Theme{
		Foreground:         fg,
		Background:         bg,
		Cursor:             cursor,
		CursorText:         bg,
		Selection:          ToStyleColor(pal.TextSelection),
		Search:             ToStyleColor(pal.StatusYellow.WithAlpha(0x66)),
		SearchText:         bg,
		SearchSelected:     accent,
		SearchSelectedText: ToStyleColor(pal.AccentText),
		Palette:            palette,
	}
}

// PromptIndicatorColor resolves the subtle 1px OSC 133 top-edge status color
// for a pane. Returns zero alpha when no OSC 133 marker has been observed.
func PromptIndicatorColor(pal theme.DerivedPalette, st session.PanePromptState) theme.RGBA {
	switch st.Phase {
	case session.PromptPhaseUnknown:
		return theme.RGBA{}
	case session.PromptPhaseRunning:
		return pal.Raw.Accent
	case session.PromptPhaseFinished:
		if st.LastExitCode != nil && *st.LastExitCode != 0 {
			return pal.StatusError
		}
		return pal.StatusGreen
	case session.PromptPhasePrompt, session.PromptPhaseInput:
		if st.LastExitCode != nil {
			if *st.LastExitCode != 0 {
				return pal.StatusError
			}
			return pal.StatusGreen
		}
		return pal.Outline
	default:
		return theme.RGBA{}
	}
}

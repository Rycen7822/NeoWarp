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
	return theme.Campbell().Palette()
}

// ResolvePaletteAndRuler extracts palette and layout ruler from th, falling
// back to Campbell defaults when th is nil or fields are unset.
func ResolvePaletteAndRuler(th theme.Theme) (theme.DerivedPalette, theme.LayoutRuler) {
	ruler := theme.DefaultLayoutRuler()
	if th == nil {
		return theme.EnhanceDarkUIText(DefaultPalette()), ruler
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
	return theme.EnhanceDarkUIText(pal), ruler
}

// ToStyleColor converts a design-system theme.RGBA into a MyGo style.Color.
func ToStyleColor(c theme.RGBA) s.Color {
	if c.A == 0 {
		return s.Transparent
	}
	return theme.ToStyleColor(c)
}

// BuildWorkspaceUITheme builds a scoped MyGo ui.Theme whose Border token maps
// directly to DerivedPalette.SplitPaneBorder so native 1px split dividers match
// NeoWarp tokens without hardcoded RGBs.
func BuildWorkspaceUITheme(pal theme.DerivedPalette) *ui.Theme {
	t := theme.ToUITheme(pal)
	t.Border = ToStyleColor(pal.SplitPaneBorder)
	return t
}

// BuildTerminalTheme converts a theme.DerivedPalette into a synchronized MyGo
// plugins/terminal Theme so terminal canvases match the desktop chrome.
func BuildTerminalTheme(pal theme.DerivedPalette) *mygoterm.Theme {
	return theme.ToTerminalTheme(pal)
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

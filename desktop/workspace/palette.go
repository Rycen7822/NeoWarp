// Package workspace renders the active tab's SplitTree of native MyGo terminals with 1px dividers.
// Hidden tabs detach views immediately; closed tabs release native handles, jobs, and scrollback budgets.
package workspace

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
)

func DefaultPalette() theme.DerivedPalette {
	return theme.Campbell().Palette()
}

// ResolvePaletteAndRuler extracts palette and ruler from th, falling back to Campbell defaults when unset.
func ResolvePaletteAndRuler(th theme.Theme) (theme.DerivedPalette, theme.LayoutRuler) {
	ruler := theme.DefaultLayoutRuler()
	if th == nil {
		return theme.EnhanceDarkUIText(DefaultPalette()), ruler
	}
	pal := th.Palette()
	if r := th.Ruler(); r.SplitDividerWidth > 0 {
		ruler = r
	}
	if pal.InactivePaneOverlay.A == 0 ||
		pal.SplitPaneBorder.A == 0 ||
		pal.Outline.A == 0 ||
		pal.StatusGreen.A == 0 ||
		pal.StatusError.A == 0 ||
		pal.StatusWarning.A == 0 ||
		pal.StatusYellow.A == 0 ||
		pal.Raw.Background.A == 0 {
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
	}
	return theme.EnhanceDarkUIText(pal), ruler
}

func ToStyleColor(c theme.RGBA) s.Color {
	if c.A == 0 {
		return s.Transparent
	}
	return theme.ToStyleColor(c)
}

// BuildWorkspaceUITheme creates a scoped ui.Theme with Border mapped to pal.SplitPaneBorder.
func BuildWorkspaceUITheme(pal theme.DerivedPalette) *ui.Theme {
	t := theme.ToUITheme(pal)
	t.Border = ToStyleColor(pal.SplitPaneBorder)
	return t
}

// PromptIndicatorColor resolves the 1px OSC 133 top-edge color, or zero alpha when unobserved.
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

package kit

import (
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func DimmerColor(palette theme.DerivedPalette, active bool) s.Color {
	if active {
		return s.Transparent
	}
	return Color(palette.InactivePaneOverlay)
}

type InactivePaneDimmerProps struct {
	Tokens Tokens
	Active func() bool
	Label  string
}

// InactivePaneDimmer overlays InactivePaneOverlay with IgnoreInput(true) when Active() is false.
func InactivePaneDimmer(props InactivePaneDimmerProps, content func()) ui.Element {
	activeFn := props.Active
	if activeFn == nil {
		activeFn = func() bool { return true }
	}
	container := ui.Box().Style(
		s.Position(s.Relative),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	)
	if props.Label != "" {
		container.Label(props.Label)
	}
	container.Children(func() {
		if content != nil {
			content()
		}
		InactivePaneOverlay(props.Tokens, activeFn)
	})
	return container
}

func InactivePaneOverlay(tokens Tokens, active func() bool) {
	t := ResolveTokens(tokens)
	if active == nil {
		return
	}
	ui.Show(func() bool { return !active() }, func() {
		ui.Box().
			Label("Inactive pane dimmer").
			IgnoreInput(true).
			Style(
				s.Position(s.Absolute),
				s.Insets(0),
				s.ZIndex(1),
				s.Background(DimmerColor(t.Palette, false)),
			)
	})
}

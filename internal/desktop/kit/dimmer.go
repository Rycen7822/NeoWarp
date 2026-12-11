package kit

import (
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// DimmerColor returns style.Transparent when active is true, or
// Color(palette.InactivePaneOverlay) when unfocused.
func DimmerColor(palette theme.DerivedPalette, active bool) s.Color {
	if active {
		return s.Transparent
	}
	return Color(palette.InactivePaneOverlay)
}

// InactivePaneDimmerProps configures an InactivePaneDimmer wrapper around a
// split pane or panel container.
type InactivePaneDimmerProps struct {
	Tokens Tokens
	// Active reports whether the wrapped pane currently holds focus.
	Active func() bool
	Label  string
}

// InactivePaneDimmer wraps content in a fill container and draws
// DerivedPalette.InactivePaneOverlay over it whenever Active() returns false.
// The overlay uses IgnoreInput(true) so clicking or scrolling an unfocused
// pane passes straight through to focus or interact with it.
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

// InactivePaneOverlay renders the pass-through InactivePaneOverlay veil inside
// an existing positioned pane container when active() is false.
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

package kit

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// SplitOrientation defines the visual axis of a SplitDivider.
type SplitOrientation uint8

const (
	// SplitVertical draws a 1px vertical bar separating left/right panes,
	// dragged horizontally with CursorResizeEW.
	SplitVertical SplitOrientation = iota
	// SplitHorizontal draws a 1px horizontal bar separating top/bottom panes,
	// dragged vertically with CursorResizeNS.
	SplitHorizontal
)

// ComputeSplitRatio computes a clamped split ratio in (0, 1) after dragging a
// SplitDivider by deltaPx DIPs within totalPx available pixels, honoring
// minimum pane sizes on both sides.
func ComputeSplitRatio(startRatio, deltaPx, totalPx, minFirstPx, minSecondPx float32) float32 {
	if totalPx <= 0 {
		return clampFloat32(startRatio, 0, 1)
	}
	minRatio := float32(0)
	maxRatio := float32(1)
	if minFirstPx > 0 {
		minRatio = minFirstPx / totalPx
	}
	if minSecondPx > 0 {
		maxRatio = 1 - (minSecondPx / totalPx)
	}
	if minRatio > maxRatio {
		mid := float32(0.5)
		return mid
	}
	next := startRatio + (deltaPx / totalPx)
	return clampFloat32(next, minRatio, maxRatio)
}

// SplitDividerProps configures a 1px low-contrast pane divider with an expanded
// drag hit area and hover/active accent highlight.
type SplitDividerProps struct {
	Tokens      Tokens
	Orientation SplitOrientation
	Label       string
	OnDragStart func()
	// OnDragDelta receives the cumulative drag offset in DIPs since PointerPress.
	OnDragDelta func(delta float32)
	OnDragEnd   func()
	// OnReset runs when the user double-clicks the divider.
	OnReset func()
}

// SplitDivider renders a 1px divider using DerivedPalette.SplitPaneBorder with
// a centered interactive drag handle expanded by SplitDividerHitPadding.
func SplitDivider(props SplitDividerProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette

	label := props.Label
	if label == "" {
		label = "Split divider"
	}

	lineThickness := float32(r.SplitDividerWidth)
	hitThickness := lineThickness + float32(r.SplitDividerHitPadding)*2
	hitOffset := -(hitThickness - lineThickness) / 2
	stepPx := gapMedium(r)

	hovered := ui.NewSignal(false)
	dragging := ui.NewSignal(false)
	var dragActive bool
	var dragOrigin float32

	div := ui.Box().
		Focusable().
		Role(ui.RoleSplitter).
		Label(label).
		Style(s.Dynamic(func() s.Attr {
			col := p.SplitPaneBorder
			if hovered.Get() || dragging.Get() {
				col = p.Raw.Accent
			}
			base := s.Of(
				s.Position(s.Relative),
				s.NoShrink(true),
				s.Background(Color(col)),
			)
			if props.Orientation == SplitHorizontal {
				return s.Of(base, s.Width(s.Fill), s.Height(lineThickness))
			}
			return s.Of(base, s.Width(lineThickness), s.Height(s.Fill))
		}))

	div.OnKey(func(k ui.KeyEvent) bool {
		if k.Mods != 0 || props.OnDragDelta == nil {
			return false
		}
		var delta float32
		if props.Orientation == SplitHorizontal {
			switch k.Key {
			case ui.KeyDown:
				delta = stepPx
			case ui.KeyUp:
				delta = -stepPx
			default:
				return false
			}
		} else {
			switch k.Key {
			case ui.KeyRight:
				delta = stepPx
			case ui.KeyLeft:
				delta = -stepPx
			default:
				return false
			}
		}
		if props.OnDragStart != nil {
			props.OnDragStart()
		}
		props.OnDragDelta(delta)
		if props.OnDragEnd != nil {
			props.OnDragEnd()
		}
		return true
	})

	div.Children(func() {
		var gripStyle s.Attr
		if props.Orientation == SplitHorizontal {
			gripStyle = s.Of(
				s.Position(s.Absolute),
				s.Left(0),
				s.Right(0),
				s.Top(hitOffset),
				s.Height(hitThickness),
				s.ZIndex(2),
				s.Cursor(s.CursorResizeNS),
			)
		} else {
			gripStyle = s.Of(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(hitOffset),
				s.Width(hitThickness),
				s.ZIndex(2),
				s.Cursor(s.CursorResizeEW),
			)
		}

		grip := ui.Box().Label(label + " handle").Style(gripStyle)
		grip.OnHover(func(in bool) { hovered.Set(in) })
		grip.OnPointer(func(ev ui.PointerEvent) {
			if ev.Button != 0 && (ev.Kind == ui.PointerPress || ev.Kind == ui.PointerMove) {
				return
			}
			pos := ev.Window.X
			if props.Orientation == SplitHorizontal {
				pos = ev.Window.Y
			}
			switch ev.Kind {
			case ui.PointerPress:
				if ev.Clicks == 2 && props.OnReset != nil {
					props.OnReset()
					return
				}
				dragActive = true
				dragOrigin = pos
				dragging.Set(true)
				if props.OnDragStart != nil {
					props.OnDragStart()
				}
			case ui.PointerMove:
				if !dragActive {
					return
				}
				if props.OnDragDelta != nil {
					props.OnDragDelta(pos - dragOrigin)
				}
			case ui.PointerRelease, ui.PointerCancel:
				if dragActive {
					dragActive = false
					dragging.Set(false)
					if props.OnDragEnd != nil {
						props.OnDragEnd()
					}
				}
			}
		})
	})

	return div
}

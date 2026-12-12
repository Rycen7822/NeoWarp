package kit

import (
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// SidebarSide chooses which edge of the workspace hosts a ResizableSidebar.
type SidebarSide uint8

const (
	// SidebarLeft docks the sidebar on the left with its drag handle on the right.
	SidebarLeft SidebarSide = iota
	// SidebarRight docks the sidebar on the right with its drag handle on the left.
	SidebarRight
)

// SidebarState holds the reactive open/collapsed state and preserved width of a
// shared ResizableSidebar. Collapsing sets Open=false without mutating Width so
// reopening restores the exact previous width.
type SidebarState struct {
	Open     *ui.Signal[bool]
	Width    *ui.Signal[float32]
	Dragging *ui.Signal[bool]
}

// NewSidebarState initializes a SidebarState clamped against ruler defaults
// (320px default, 240px min).
func NewSidebarState(ruler theme.LayoutRuler, open bool, initialWidth float32) *SidebarState {
	r := ResolveRuler(ruler)
	w := ClampSidebarWidth(initialWidth, r, 0, 0, 0, 0)
	return &SidebarState{
		Open:     ui.NewSignal(open),
		Width:    ui.NewSignal(w),
		Dragging: ui.NewSignal(false),
	}
}

// IsOpen reports whether the sidebar is currently expanded.
func (st *SidebarState) IsOpen() bool {
	if st == nil || st.Open == nil {
		return false
	}
	return st.Open.Peek()
}

// SetOpen expands or collapses the sidebar while preserving Width unchanged.
func (st *SidebarState) SetOpen(open bool) {
	if st == nil || st.Open == nil {
		return
	}
	st.Open.Set(open)
}

// Toggle flips the sidebar open/collapsed state while preserving Width.
func (st *SidebarState) Toggle() bool {
	if st == nil || st.Open == nil {
		return false
	}
	next := !st.Open.Peek()
	st.Open.Set(next)
	return next
}

// CurrentWidth returns the preserved sidebar width in DIPs.
func (st *SidebarState) CurrentWidth() float32 {
	if st == nil || st.Width == nil {
		return float32(theme.DefaultLayoutRuler().SidebarDefaultWidth)
	}
	return st.Width.Peek()
}

// ClampSidebarWidth clamps width to [minWidth, effectiveMax], applying
// theme.LayoutRuler defaults (320px default, 240px min) and reserving
// minMainWidth when containerWidth > 0.
func ClampSidebarWidth(
	width float32,
	ruler theme.LayoutRuler,
	minWidth float32,
	maxWidth float32,
	containerWidth float32,
	minMainWidth float32,
) float32 {
	r := ResolveRuler(ruler)
	if minWidth <= 0 {
		minWidth = float32(r.SidebarMinWidth)
	}
	if width <= 0 {
		width = float32(r.SidebarDefaultWidth)
	}

	effectiveMax := maxWidth
	if containerWidth > 0 {
		reserve := minMainWidth
		if reserve <= 0 {
			reserve = float32(r.SidebarMinWidth)
		}
		avail := containerWidth - reserve - float32(r.PanelSeparatorWidth)
		if avail < minWidth {
			avail = minWidth
		}
		if effectiveMax <= 0 || avail < effectiveMax {
			effectiveMax = avail
		}
	}
	if effectiveMax <= 0 {
		// Default conservative upper bound derived from the layout ruler.
		effectiveMax = float32(r.WindowDefaultWidth) / 2
	}
	if effectiveMax < minWidth {
		effectiveMax = minWidth
	}
	return clampFloat32(width, minWidth, effectiveMax)
}

// SidebarDragWidth computes the next clamped sidebar width after dragging the
// resize handle by deltaX DIPs from startWidth.
func SidebarDragWidth(
	startWidth float32,
	deltaX float32,
	side SidebarSide,
	ruler theme.LayoutRuler,
	minWidth float32,
	maxWidth float32,
	containerWidth float32,
	minMainWidth float32,
) float32 {
	signed := deltaX
	if side == SidebarRight {
		signed = -deltaX
	}
	return ClampSidebarWidth(
		startWidth+signed,
		ruler,
		minWidth,
		maxWidth,
		containerWidth,
		minMainWidth,
	)
}

// ResizableSidebarProps configures a shared left/right ResizableSidebar.
type ResizableSidebarProps struct {
	Tokens Tokens
	State  *SidebarState
	Side   SidebarSide

	// Optional clamping overrides (zero uses theme.LayoutRuler defaults).
	MinWidth       float32
	MaxWidth       float32
	ContainerWidth func() float32
	MinMainWidth   float32

	Label         string
	HandleLabel   string
	OnWidthChange func(width float32)
	Content       func()
}

// ResizableSidebar renders a collapsible, edge-draggable left or right sidebar
// container backed by SidebarState and LayoutRuler metrics.
func ResizableSidebar(props ResizableSidebarProps) {
	t := ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	state := props.State
	if state == nil {
		state = NewSidebarState(r, true, float32(r.SidebarDefaultWidth))
	}

	sidebarLabel := props.Label
	if sidebarLabel == "" {
		sidebarLabel = "Sidebar"
	}
	handleLabel := props.HandleLabel
	if handleLabel == "" {
		handleLabel = "Resize sidebar"
	}

	clampCurrent := func(w float32) float32 {
		var cw float32
		if props.ContainerWidth != nil {
			cw = props.ContainerWidth()
		}
		return ClampSidebarWidth(w, r, props.MinWidth, props.MaxWidth, cw, props.MinMainWidth)
	}

	ui.Show(state.Open, func() {
		container := ui.Row().Role(ui.RoleRegion).Label(sidebarLabel).Style(s.Dynamic(func() s.Attr {
			w := clampCurrent(state.Width.Get())
			return s.Of(
				s.Width(w),
				s.Height(s.Fill),
				s.MinHeight(0),
				s.NoShrink(true),
				s.Background(Color(p.Raw.Background)),
				s.Overflow(s.Clip),
			)
		}))

		renderHandle := func() {
			var dragStartWidth float32
			var dragStartX float32
			var dragging bool
			hovered := ui.NewSignal(false)
			stepPx := gapMedium(r)

			applyWidth := func(next float32) {
				prev := state.Width.Peek()
				if next == prev {
					return
				}
				state.Width.Set(next)
				if props.OnWidthChange != nil {
					props.OnWidthChange(next)
				}
			}

			lineW := float32(r.SplitDividerWidth)
			hitW := lineW + float32(r.SplitDividerHitPadding)*2
			hitOffset := -(hitW - lineW) / 2

			div := ui.Box().
				Focusable().
				Role(ui.RoleSplitter).
				Label(handleLabel).
				Style(s.Dynamic(func() s.Attr {
					col := p.Outline
					if hovered.Get() || state.Dragging.Get() {
						col = p.Raw.Accent
					}
					return s.Of(
						s.Position(s.Relative),
						s.Width(lineW),
						s.Height(s.Fill),
						s.NoShrink(true),
						s.Background(Color(col)),
					)
				}))

			div.OnKey(func(k ui.KeyEvent) bool {
				if k.Mods != 0 {
					return false
				}
				var delta float32
				switch k.Key {
				case ui.KeyRight:
					delta = stepPx
				case ui.KeyLeft:
					delta = -stepPx
				default:
					return false
				}
				var cw float32
				if props.ContainerWidth != nil {
					cw = props.ContainerWidth()
				}
				next := SidebarDragWidth(
					state.Width.Peek(), delta, props.Side, r,
					props.MinWidth, props.MaxWidth, cw, props.MinMainWidth,
				)
				applyWidth(next)
				return true
			})

			div.Children(func() {
				grip := ui.Box().
					Label(handleLabel+" handle").
					Style(
						s.Position(s.Absolute),
						s.Top(0),
						s.Bottom(0),
						s.Left(hitOffset),
						s.Width(hitW),
						s.ZIndex(2),
						s.Cursor(s.CursorResizeEW),
					)
				grip.OnHover(func(in bool) { hovered.Set(in) })
				grip.OnPointer(func(ev ui.PointerEvent) {
					if ev.Button != 0 && (ev.Kind == ui.PointerPress || ev.Kind == ui.PointerMove) {
						return
					}
					switch ev.Kind {
					case ui.PointerPress:
						if ev.Clicks == 2 {
							applyWidth(clampCurrent(float32(r.SidebarDefaultWidth)))
							return
						}
						dragging = true
						dragStartWidth = state.Width.Peek()
						dragStartX = ev.Window.X
						state.Dragging.Set(true)
					case ui.PointerMove:
						if !dragging {
							return
						}
						var cw float32
						if props.ContainerWidth != nil {
							cw = props.ContainerWidth()
						}
						next := SidebarDragWidth(
							dragStartWidth,
							ev.Window.X-dragStartX,
							props.Side,
							r,
							props.MinWidth,
							props.MaxWidth,
							cw,
							props.MinMainWidth,
						)
						applyWidth(next)
					case ui.PointerRelease, ui.PointerCancel:
						if dragging {
							dragging = false
							state.Dragging.Set(false)
						}
					}
				})
			})
		}

		renderBody := func() {
			ui.Column().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.MinHeight(0),
				s.Height(s.Fill),
				s.Overflow(s.Clip),
			).Children(func() {
				if props.Content != nil {
					props.Content()
				}
			})
		}

		container.Children(func() {
			if props.Side == SidebarRight {
				renderHandle()
				renderBody()
			} else {
				renderBody()
				renderHandle()
			}
		})
	})
}

package kit

import (
	"fmt"
	"math"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	DefaultMinInlineZoom float32 = 0.5
	DefaultMaxInlineZoom float32 = 6.0
	zoomDragThresholdPX  float32 = 4.0
	zoomWheelStepFactor  float32 = 1.2
)

type ZoomPanValue struct {
	Scale float32
	X     float32
	Y     float32
}

type ZoomPanConfig struct {
	MinScale  float32
	MaxScale  float32
	PanMargin float32
}

func resolveZoomPanConfig(cfg ZoomPanConfig) ZoomPanConfig {
	if cfg.MinScale <= 0 {
		cfg.MinScale = DefaultMinInlineZoom
	}
	if cfg.MaxScale <= 0 || cfg.MaxScale < cfg.MinScale {
		cfg.MaxScale = max(DefaultMaxInlineZoom, cfg.MinScale)
	}
	if cfg.PanMargin < 0 {
		cfg.PanMargin = 0
	}
	return cfg
}

// ZoomWheelFactor converts a scroll delta into a multiplicative scale factor.
func ZoomWheelFactor(dy float32, precise bool) float32 {
	if dy == 0 || math.IsNaN(float64(dy)) || math.IsInf(float64(dy), 0) {
		return 1
	}
	if !precise {
		if dy < 0 {
			return zoomWheelStepFactor
		}
		return 1 / zoomWheelStepFactor
	}
	clamped := max(min(float64(-dy), 120), -120)
	return float32(math.Pow(1.005, clamped))
}

// ZoomAroundAnchor computes the pan offset that keeps the point under (anchorX, anchorY) fixed.
func ZoomAroundAnchor(
	oldScale, newScale float32,
	panX, panY float32,
	anchorX, anchorY float32,
	viewW, viewH float32,
) (float32, float32) {
	if oldScale <= 0 || newScale <= 0 || viewW <= 0 || viewH <= 0 {
		return panX, panY
	}
	ratio := newScale / oldScale
	cx := anchorX - viewW/2
	cy := anchorY - viewH/2
	return cx - (cx-panX)*ratio, cy - (cy-panY)*ratio
}

// ClampZoomPan clamps scale and pan offsets so scaled content stays reachable within the viewport.
func ClampZoomPan(val ZoomPanValue, baseW, baseH, viewW, viewH float32, cfg ZoomPanConfig) ZoomPanValue {
	cfg = resolveZoomPanConfig(cfg)
	sc := val.Scale
	if sc <= 0 || math.IsNaN(float64(sc)) || math.IsInf(float64(sc), 0) {
		sc = 1
	}
	sc = min(max(sc, cfg.MinScale), cfg.MaxScale)
	px, py := val.X, val.Y
	if math.IsNaN(float64(px)) || math.IsInf(float64(px), 0) {
		px = 0
	}
	if math.IsNaN(float64(py)) || math.IsInf(float64(py), 0) {
		py = 0
	}
	maxX, maxY := ZoomPanLimits(sc, baseW, baseH, viewW, viewH, cfg.PanMargin)
	return ZoomPanValue{
		Scale: sc,
		X:     min(max(px, -maxX), maxX),
		Y:     min(max(py, -maxY), maxY),
	}
}

// ZoomPanLimits returns the symmetric pan bounds for scaled content inside a viewport.
func ZoomPanLimits(scale, baseW, baseH, viewW, viewH, margin float32) (float32, float32) {
	if scale <= 0 || baseW <= 0 || baseH <= 0 || viewW <= 0 || viewH <= 0 {
		return 0, 0
	}
	var maxX, maxY float32
	if overX := baseW*scale - viewW; overX > 0.5 {
		maxX = overX/2 + max(margin, 0)
	}
	if overY := baseH*scale - viewH; overY > 0.5 {
		maxY = overY/2 + max(margin, 0)
	}
	return maxX, maxY
}

type ZoomPan struct {
	State         *ui.Signal[ZoomPanValue]
	Dragging      *ui.Signal[bool]
	cfg           ZoomPanConfig
	pressed       bool
	dragMoved     bool
	suppressClick bool
	startWin      ui.Point
	startX        float32
	startY        float32
}

func NewZoomPan(cfg ZoomPanConfig) *ZoomPan {
	return &ZoomPan{
		State:    ui.NewSignal(ZoomPanValue{Scale: 1}),
		Dragging: ui.NewSignal(false),
		cfg:      resolveZoomPanConfig(cfg),
	}
}

func (z *ZoomPan) Value() ZoomPanValue {
	if z == nil || z.State == nil {
		return ZoomPanValue{Scale: 1}
	}
	v := z.State.Peek()
	if v.Scale <= 0 {
		v.Scale = 1
	}
	return v
}

func (z *ZoomPan) IsModified() bool {
	v := z.Value()
	return math.Abs(float64(v.Scale-1)) > 0.01 || math.Abs(float64(v.X)) > 0.5 || math.Abs(float64(v.Y)) > 0.5
}

func (z *ZoomPan) IsModifiedReactive() bool {
	if z == nil || z.State == nil {
		return false
	}
	v := z.State.Get()
	if v.Scale <= 0 {
		v.Scale = 1
	}
	return math.Abs(float64(v.Scale-1)) > 0.01 || math.Abs(float64(v.X)) > 0.5 || math.Abs(float64(v.Y)) > 0.5
}

func (z *ZoomPan) CanPan(baseW, baseH, viewW, viewH float32) bool {
	v := z.Value()
	maxX, maxY := ZoomPanLimits(v.Scale, baseW, baseH, viewW, viewH, z.cfg.PanMargin)
	return maxX > 0.5 || maxY > 0.5
}

func (z *ZoomPan) Reset() {
	if z == nil {
		return
	}
	z.pressed = false
	z.dragMoved = false
	if z.Dragging != nil && z.Dragging.Peek() {
		z.Dragging.Set(false)
	}
	if z.State != nil {
		z.State.Set(ZoomPanValue{Scale: 1})
	}
}

func (z *ZoomPan) ZoomAt(factor, anchorX, anchorY, baseW, baseH, viewW, viewH float32) bool {
	if z == nil || z.State == nil || factor <= 0 || math.IsNaN(float64(factor)) || math.IsInf(float64(factor), 0) {
		return false
	}
	cur := z.Value()
	nextScale := min(max(cur.Scale*factor, z.cfg.MinScale), z.cfg.MaxScale)
	if math.Abs(float64(nextScale-1)) < 0.015 {
		nextScale = 1
	}
	nx, ny := ZoomAroundAnchor(cur.Scale, nextScale, cur.X, cur.Y, anchorX, anchorY, viewW, viewH)
	if nextScale == 1 && baseW <= viewW+0.5 && baseH <= viewH+0.5 {
		nx, ny = 0, 0
	}
	clamped := ClampZoomPan(ZoomPanValue{Scale: nextScale, X: nx, Y: ny}, baseW, baseH, viewW, viewH, z.cfg)
	z.State.Set(clamped)
	return true
}

func (z *ZoomPan) HandleScroll(ev ui.ScrollEvent, baseW, baseH, viewW, viewH float32) bool {
	if z == nil || ev.Mods&(ui.Ctrl|ui.Cmd) == 0 || ev.DY == 0 {
		return false
	}
	factor := ZoomWheelFactor(ev.DY, ev.Precise)
	if factor == 1 {
		return false
	}
	return z.ZoomAt(factor, ev.X, ev.Y, baseW, baseH, viewW, viewH)
}

func (z *ZoomPan) HandlePinch(p ui.Pinch, baseW, baseH, viewW, viewH float32) {
	if z == nil || p.Scale <= 0 || p.Scale == 1 {
		return
	}
	z.ZoomAt(p.Scale, p.X, p.Y, baseW, baseH, viewW, viewH)
}

func (z *ZoomPan) HandlePointer(ev ui.PointerEvent, baseW, baseH, viewW, viewH float32) (doubleClicked bool) {
	if z == nil || z.State == nil {
		return false
	}
	switch ev.Kind {
	case ui.PointerPress:
		if ev.Button != 0 {
			return false
		}
		z.suppressClick = false
		z.dragMoved = false
		if ev.Clicks >= 2 {
			z.pressed = false
			z.suppressClick = true
			if z.IsModified() {
				z.Reset()
			}
			return true
		}
		if z.CanPan(baseW, baseH, viewW, viewH) {
			cur := z.Value()
			z.pressed = true
			z.startWin = ev.Window
			z.startX = cur.X
			z.startY = cur.Y
		}
	case ui.PointerMove:
		if !z.pressed {
			return false
		}
		dx := ev.Window.X - z.startWin.X
		dy := ev.Window.Y - z.startWin.Y
		if !z.dragMoved {
			if math.Hypot(float64(dx), float64(dy)) < float64(zoomDragThresholdPX) {
				return false
			}
			z.dragMoved = true
			z.suppressClick = true
			if z.Dragging != nil {
				z.Dragging.Set(true)
			}
		}
		cur := z.Value()
		next := ClampZoomPan(
			ZoomPanValue{Scale: cur.Scale, X: z.startX + dx, Y: z.startY + dy},
			baseW, baseH, viewW, viewH, z.cfg,
		)
		z.State.Set(next)
	case ui.PointerRelease, ui.PointerCancel:
		z.pressed = false
		z.dragMoved = false
		if z.Dragging != nil && z.Dragging.Peek() {
			z.Dragging.Set(false)
		}
	}
	return false
}

func (z *ZoomPan) ConsumeClickSuppression() bool {
	if z == nil || !z.suppressClick {
		return false
	}
	z.suppressClick = false
	return true
}

func (z *ZoomPan) ZoomPercentText() string {
	v := z.Value()
	return fmt.Sprintf("%d%%", int(math.Round(float64(v.Scale)*100)))
}

// RenderZoomOverlay renders a compact floating zoom/reset badge when zp is zoomed or panned.
func RenderZoomOverlay(t Tokens, zp *ZoomPan, resetLabel, expandLabel string, onExpand func()) {
	if zp == nil {
		return
	}
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	pillBg := Color(p.Surface2).Alpha(0.90)
	if p.Raw.IsLight {
		pillBg = ElevatedSurface(p).Alpha(0.94)
	}
	ui.Show(zp.IsModifiedReactive, func() {
		ui.Row().Style(
			s.Position(s.Absolute),
			s.Top(8),
			s.Right(8),
			s.ZIndex(4),
			s.Align(s.Center),
			s.Gap(4),
			s.Padding(2, 4),
			s.Radius(RadiusSM),
			s.Background(pillBg),
			s.BorderWidth(sep),
			s.BorderColor(Color(p.Outline)),
		).Children(func() {
			resetBtn := ui.Row().Role(ui.RoleButton).Label(resetLabel).Tooltip(resetLabel).Focusable().
				OnClick(func() { zp.Reset() }).
				Style(
					s.Align(s.Center),
					s.Padding(2, 5),
					s.Radius(RadiusXS),
					s.Cursor(s.CursorPointer),
					s.TextColor(Color(p.TextMain)),
					s.Hover(s.Background(Color(p.Surface3))),
				)
			resetBtn.Children(func() {
				ui.Text(func() string {
					v := zp.State.Get()
					if v.Scale <= 0 {
						v.Scale = 1
					}
					return fmt.Sprintf("%d%%", int(math.Round(float64(v.Scale)*100)))
				}).Style(
					MonoMicroAttrs(t, "100%"),
					s.FontFeatures(TabularFeature),
					s.NoWrap(true),
				)
			})
			if onExpand != nil {
				expBtn := ui.Row().Role(ui.RoleButton).Label(expandLabel).Tooltip(expandLabel).Focusable().
					OnClick(onExpand).
					Style(
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Size(20),
						s.Radius(RadiusXS),
						s.Cursor(s.CursorPointer),
						s.TextColor(Color(p.TextSub)),
						s.Hover(s.Background(Color(p.Surface3)), s.TextColor(Color(p.TextMain))),
					)
				expBtn.Children(func() {
					icons.Render(icons.ExpandAll, 12)
				})
			}
		})
	})
}

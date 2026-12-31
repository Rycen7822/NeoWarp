package diagram

import (
	"fmt"
	"image/color"
	"math"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/desktop/declarative/svgview"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	bezierKappa             float32 = 0.5522847498
	minReadableDiagramScale float32 = 0.65
	nodePulsePeriodMS       int64   = 1600
	nodePulseFPS            float32 = 30
)

type Labels struct {
	Title       string
	DirectionTB string
	DirectionLR string
	Lightbox    string
	ResetZoom   string
	SummaryFmt  string
	Empty       string
	ErrorPrefix string
}

type DiagramState struct {
	mu             sync.Mutex
	tokens         kit.Tokens
	spec           DiagramSpec
	hasSpec        bool
	direction      Direction
	layout         DiagramLayout
	layoutGen      uint64
	layoutErr      error
	hoveredNodeID  string
	selectedNodeID string
	selectedGen    uint64
	nodeStates     map[string]NodeRunState
	nodeStatesGen  uint64
	hasPulsing     bool
	lastPointerX   float32
	lastPointerY   float32
	hasPointer     bool
	renderCache    *diagramRenderCache

	revision *ui.Signal[uint64]
	hoverSig *ui.Signal[uint64]
}

type edgeDraw struct {
	edgeIdx int
	edge    EdgeLayout
	col     theme.RGBA
	strokeW float32
	active  bool
	hovered bool
}

type textShapeKey struct {
	kind  uint8
	text  string
	width int32
}

type cachedShapedText struct {
	w    float32
	h    float32
	draw func(p *ui.Painter, x, y float32, col s.Color)
}

type diagramRenderCache struct {
	layoutGen       uint64
	palette         theme.DerivedPalette
	uiFont          config.FontSpec
	termFont        config.FontSpec
	scale           float32
	tones           [6]ToneColors
	edgeCurves      []*ui.Path
	edgeArrows      []*ui.Path
	edgePills       []*ui.Path
	nodeOutlines    []*ui.Path
	nodeDBCaps      []*ui.Path
	draws           []edgeDraw
	connected       map[string]bool
	textCache       map[textShapeKey]*cachedShapedText
	groupTitleStyle s.Attr
	edgeLabelStyle  s.Attr
	nodeTitleStyle  s.Attr
	nodeSubStyle    s.Attr
}

func NewDiagramState(tokens kit.Tokens) *DiagramState {
	tokens = kit.ResolveTokensOrDefault(tokens)
	return &DiagramState{
		tokens:    tokens,
		direction: DirectionTB,
		revision:  ui.NewSignal[uint64](1),
		hoverSig:  ui.NewSignal[uint64](0),
	}
}

func (ds *DiagramState) SetTokens(tokens kit.Tokens) {
	resolved := kit.ResolveTokensOrDefault(tokens)
	ds.mu.Lock()
	if ds.tokens == resolved {
		ds.mu.Unlock()
		return
	}
	paletteChanged := ds.tokens.Palette != resolved.Palette
	ds.tokens = resolved
	if ds.hasSpec && paletteChanged {
		active := ds.spec
		active.Direction = ds.direction
		ds.layout, ds.layoutErr = ComputeLayout(active, ds.tokens.Palette)
		ds.layoutGen++
	}
	ds.mu.Unlock()
	ds.bumpRevision()
}

func (ds *DiagramState) SetSpec(spec DiagramSpec) error {
	dir := ParseDirection(string(spec.Direction))
	ds.mu.Lock()
	active := spec
	active.Direction = dir
	layout, err := ComputeLayout(active, ds.tokens.Palette)
	if err != nil {
		ds.layoutErr = err
		ds.mu.Unlock()
		ds.bumpRevision()
		return err
	}
	ds.spec = spec
	ds.hasSpec = true
	ds.direction = dir
	ds.layout = layout
	ds.layoutGen++
	ds.layoutErr = nil
	ds.hoveredNodeID = ""
	ds.mu.Unlock()
	ds.bumpRevision()
	ds.bumpHover()
	return nil
}

func (ds *DiagramState) SetDirection(dir Direction) {
	dir = ParseDirection(string(dir))
	ds.mu.Lock()
	if ds.direction == dir {
		ds.mu.Unlock()
		return
	}
	ds.direction = dir
	if ds.hasSpec {
		active := ds.spec
		active.Direction = dir
		ds.layout, ds.layoutErr = ComputeLayout(active, ds.tokens.Palette)
		ds.layoutGen++
		ds.hoveredNodeID = ""
	}
	ds.mu.Unlock()
	ds.bumpRevision()
	ds.bumpHover()
}

func (ds *DiagramState) ToggleDirection() Direction {
	ds.mu.Lock()
	next := DirectionLR
	if ds.direction == DirectionLR {
		next = DirectionTB
	}
	ds.mu.Unlock()
	ds.SetDirection(next)
	return next
}

func (ds *DiagramState) Direction() Direction {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return ds.direction
}

func (ds *DiagramState) Layout() (DiagramLayout, error) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return ds.layout, ds.layoutErr
}

func (ds *DiagramState) HoveredNodeID() string {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return ds.hoveredNodeID
}

func (ds *DiagramState) SelectedNodeID() string {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return ds.selectedNodeID
}

func (ds *DiagramState) SetSelectedNodeID(nodeID string) {
	ds.mu.Lock()
	changed := ds.selectedNodeID != nodeID
	ds.selectedNodeID = nodeID
	ds.selectedGen++
	ds.mu.Unlock()
	if changed {
		ds.bumpHover()
	}
}

// SetNodeStates updates live per-node execution overlays and triggers a canvas repaint.
func (ds *DiagramState) SetNodeStates(states map[string]NodeRunState) {
	ds.mu.Lock()
	if nodeStatesEqualRaw(ds.nodeStates, states) {
		ds.mu.Unlock()
		return
	}
	ds.mu.Unlock()
	cloned := cloneNodeStates(states)
	pulsing := hasPulsingNodeState(cloned)
	ds.mu.Lock()
	if nodeStatesEqualNormalized(ds.nodeStates, cloned) {
		ds.mu.Unlock()
		return
	}
	ds.nodeStates = cloned
	ds.hasPulsing = pulsing
	ds.nodeStatesGen++
	ds.mu.Unlock()
	ds.bumpHover()
}

func nodeStatesEqualNormalized(a, b map[string]NodeRunState) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		if vb, ok := b[k]; !ok || va != vb {
			return false
		}
	}
	return true
}

func nodeStatesEqualRaw(cur, incoming map[string]NodeRunState) bool {
	if len(cur) == 0 && len(incoming) == 0 {
		return true
	}
	if len(cur) != len(incoming) {
		return false
	}
	for k, v := range incoming {
		if k == "" || strings.TrimSpace(k) != k {
			return false
		}
		existing, ok := cur[k]
		if !ok || existing != v {
			return false
		}
	}
	return true
}

// NodeStates returns a defensive copy of the current live per-node execution overlays.
func (ds *DiagramState) NodeStates() map[string]NodeRunState {
	ds.mu.Lock()
	out := cloneNodeStates(ds.nodeStates)
	ds.mu.Unlock()
	return out
}

func (ds *DiagramState) currentOverlayGens() (uint64, uint64) {
	ds.mu.Lock()
	sg, ng := ds.selectedGen, ds.nodeStatesGen
	ds.mu.Unlock()
	return sg, ng
}

func cloneNodeStates(in map[string]NodeRunState) map[string]NodeRunState {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]NodeRunState, len(in))
	for k, v := range in {
		id := strings.TrimSpace(k)
		if id == "" {
			continue
		}
		if v.Status != "" {
			if norm := ParseNodeStatus(string(v.Status)); norm != "" {
				v.Status = norm
			}
		}
		v.Badge = strings.TrimSpace(v.Badge)
		v.Detail = strings.TrimSpace(v.Detail)
		out[id] = v
	}
	return out
}

func (ds *DiagramState) SetHoverAt(x, y float32) (NodeLayout, bool) {
	ds.mu.Lock()
	ds.lastPointerX = x
	ds.lastPointerY = y
	ds.hasPointer = true
	if !ds.hasSpec {
		ds.mu.Unlock()
		return NodeLayout{}, false
	}
	node, ok := ds.layout.HitTestNode(x, y)
	nextID := ""
	if ok {
		nextID = node.ID
	}
	changed := ds.hoveredNodeID != nextID
	ds.hoveredNodeID = nextID
	ds.mu.Unlock()
	if changed {
		ds.bumpHover()
	}
	return node, ok
}

func (ds *DiagramState) ClearHover() {
	ds.mu.Lock()
	if ds.hoveredNodeID == "" {
		ds.mu.Unlock()
		return
	}
	ds.hoveredNodeID = ""
	ds.mu.Unlock()
	ds.bumpHover()
}

func (ds *DiagramState) HitClickAt(x, y float32) (NodeLayout, bool) {
	ds.mu.Lock()
	if !ds.hasSpec {
		ds.mu.Unlock()
		return NodeLayout{}, false
	}
	node, ok := ds.layout.HitTestNode(x, y)
	if !ok {
		ds.mu.Unlock()
		return NodeLayout{}, false
	}
	changed := ds.selectedNodeID != node.ID
	ds.selectedNodeID = node.ID
	ds.selectedGen++
	ds.mu.Unlock()
	if changed {
		ds.bumpHover()
	}
	return node, true
}

func (ds *DiagramState) ExportSVG() string {
	ds.mu.Lock()
	layout := ds.layout
	hasSpec := ds.hasSpec
	ds.mu.Unlock()
	if !hasSpec {
		return ""
	}
	return layout.ExportSVG()
}

func (ds *DiagramState) recordPointer(x, y float32) {
	ds.mu.Lock()
	ds.lastPointerX = x
	ds.lastPointerY = y
	ds.hasPointer = true
	ds.mu.Unlock()
}

func (ds *DiagramState) clickAtLastPointer() (NodeLayout, bool) {
	ds.mu.Lock()
	hasPtr := ds.hasPointer
	px, py := ds.lastPointerX, ds.lastPointerY
	ds.mu.Unlock()
	if !hasPtr {
		return NodeLayout{}, false
	}
	return ds.HitClickAt(px, py)
}

func (ds *DiagramState) bumpRevision() {
	ds.revision.Update(func(v uint64) uint64 { return v + 1 })
}

func (ds *DiagramState) bumpHover() {
	ds.hoverSig.Update(func(v uint64) uint64 { return v + 1 })
}

type Props struct {
	State          *DiagramState
	Label          string
	Labels         Labels
	Frameless      bool
	SelectedNodeID string
	NodeStates     map[string]NodeRunState
	OnNodeClick    func(nodeID string)
	OnSelectNode   func(nodeID string)
	OnOpenLightbox func(title string, doc *ui.SVG, rawPNG []byte, w, h float32)
}

// DiagramViewProps aliases Props for callers building interactive diagram views.
type DiagramViewProps = Props

func resolveLabels(in Labels) Labels {
	if strings.TrimSpace(in.Title) == "" {
		in.Title = "Architecture Diagram"
	}
	if strings.TrimSpace(in.DirectionTB) == "" {
		in.DirectionTB = "TB"
	}
	if strings.TrimSpace(in.DirectionLR) == "" {
		in.DirectionLR = "LR"
	}
	if strings.TrimSpace(in.Lightbox) == "" {
		in.Lightbox = "Expand"
	}
	if strings.TrimSpace(in.ResetZoom) == "" {
		in.ResetZoom = "Reset zoom to 100%"
	}
	if strings.TrimSpace(in.SummaryFmt) == "" {
		in.SummaryFmt = "%d nodes · %d edges"
	}
	if strings.TrimSpace(in.Empty) == "" {
		in.Empty = "No diagram specification loaded."
	}
	if strings.TrimSpace(in.ErrorPrefix) == "" {
		in.ErrorPrefix = "Diagram error: "
	}
	return in
}

func View(props Props) ui.Element {
	state := props.State
	if state == nil {
		state = NewDiagramState(kit.Tokens{})
	}
	labels := resolveLabels(props.Labels)
	rootLabel := strings.TrimSpace(props.Label)
	if rootLabel == "" {
		rootLabel = labels.Title
	}

	root := ui.Column().Label(rootLabel).Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		state.mu.Lock()
		t := state.tokens
		state.mu.Unlock()
		colors := ResolveDiagramColors(t.Palette)
		sep := float32(t.Ruler.PanelSeparatorWidth)
		if props.Frameless {
			return s.Of(
				s.Width(s.Fill),
				s.Gap(8),
				s.Padding(8, 10),
				s.Radius(kit.RadiusSM),
				s.Background(kit.Color(colors.CanvasBg)),
			)
		}
		return s.Of(
			s.Width(s.Fill),
			s.Gap(10),
			s.Padding(12),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(colors.CardBg)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(colors.Border)),
		)
	}))

	root.Children(func() {
		ui.Dynamic(func() {
			_ = state.revision.Get()
			state.mu.Lock()
			t := state.tokens
			layout := state.layout
			layoutErr := state.layoutErr
			hasSpec := state.hasSpec
			dir := state.direction
			state.mu.Unlock()

			if layoutErr != nil {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   labels.ErrorPrefix + layoutErr.Error(),
					Tone:   kit.BadgeError,
				})
				return
			}
			if !hasSpec {
				ui.Text(labels.Empty).Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(t.Palette.TextSub)),
				)
				return
			}

			title := layout.Title
			if title == "" {
				title = labels.Title
			}

			renderHeader(state, t, layout, title, dir, labels, props.OnOpenLightbox)
			renderCanvas(state, t, layout, title, labels.ResetZoom, props)
		})
	})

	return root
}

func renderHeader(
	state *DiagramState,
	t kit.Tokens,
	layout DiagramLayout,
	title string,
	dir Direction,
	labels Labels,
	onLightbox func(title string, doc *ui.SVG, rawPNG []byte, w, h float32),
) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Wrap(true),
		s.Gap(8),
	).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
				ui.Text(title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(layout.Colors.TitleText)),
				)
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf(labels.SummaryFmt, len(layout.Nodes), len(layout.Edges)),
					Tone:    kit.BadgeNeutral,
					Tabular: true,
				})
			})
			if layout.Subtitle != "" {
				ui.Text(layout.Subtitle).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(layout.Colors.SubText)),
				)
			}
		})

		renderDirectionButton(t, labels.DirectionTB, dir == DirectionTB, func() {
			state.SetDirection(DirectionTB)
		})
		renderDirectionButton(t, labels.DirectionLR, dir == DirectionLR, func() {
			state.SetDirection(DirectionLR)
		})

		if onLightbox != nil {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    labels.Lightbox,
				Label:   labels.Lightbox,
				Tooltip: labels.Lightbox,
				Icon:    icons.ExpandAll,
				Variant: kit.ButtonGhost,
				Compact: true,
				OnClick: func() {
					svgSrc := state.ExportSVG()
					if svgSrc == "" {
						return
					}
					doc, err := ui.ParseSVG([]byte(svgSrc))
					if err != nil {
						return
					}
					fg := color.NRGBA{
						R: t.Palette.TextMain.R,
						G: t.Palette.TextMain.G,
						B: t.Palette.TextMain.B,
						A: t.Palette.TextMain.A,
					}
					rawPNG, w, h := svgview.RenderPNGForLightbox(doc, fg)
					onLightbox(title, doc, rawPNG, w, h)
				},
			})
		}
	})
}

func renderDirectionButton(t kit.Tokens, label string, active bool, onClick func()) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	bg := s.Transparent
	border := s.Transparent
	fg := kit.Color(p.TextSub)
	weight := s.Regular
	if active {
		bg = kit.Color(p.Surface2)
		if p.Raw.IsLight {
			bg = kit.ElevatedSurface(p)
		}
		border = kit.Color(p.Outline)
		fg = kit.Color(p.TextMain)
		weight = s.Medium
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().OnClick(onClick).Style(
		s.Align(s.Center),
		s.Justify(s.Center),
		s.MinHeight(kit.ControlHeightCompact),
		s.Padding(3, 8),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(border),
		s.TextColor(fg),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	)
	btn.Children(func() {
		ui.Text(label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.FontWeight(weight),
			s.NoWrap(true),
		)
	})
}

func renderCanvas(
	state *DiagramState,
	t kit.Tokens,
	layout DiagramLayout,
	title string,
	resetZoomLabel string,
	props Props,
) {
	propsSelectedID := strings.TrimSpace(props.SelectedNodeID)
	propsNodeStates := cloneNodeStates(props.NodeStates)
	propsHasPulsing := hasPulsingNodeState(propsNodeStates)
	mountSelectedGen, mountStatesGen := state.currentOverlayGens()
	hasSelectHandler := props.OnNodeClick != nil || props.OnSelectNode != nil
	dispatchSelect := func(nodeID string) {
		if props.OnSelectNode != nil {
			props.OnSelectNode(nodeID)
		}
		if props.OnNodeClick != nil {
			props.OnNodeClick(nodeID)
		}
	}

	zp := kit.NewZoomPan(kit.ZoomPanConfig{})
	viewport := ui.Column().Style(
		s.Position(s.Relative),
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Overflow(s.Clip),
		s.Radius(kit.RadiusSM),
		s.Background(kit.Color(layout.Colors.CanvasBg)),
	)

	var scaleBits atomic.Uint32
	var offXBits atomic.Uint32
	var offYBits atomic.Uint32
	scaleBits.Store(math.Float32bits(1))

	baseScaleFor := func(boxW, boxH float32) float32 {
		sc := float32(1)
		if layout.Width > 0 && layout.Height > 0 && boxW > 0 && boxH > 0 {
			sc = min(float32(1), min(boxW/layout.Width, boxH/layout.Height))
		}
		if sc < minReadableDiagramScale && layout.Width > boxW {
			sc = minReadableDiagramScale
		}
		if sc <= 0 {
			sc = 1
		}
		return sc
	}

	toLayoutCoords := func(px, py float32) (float32, float32) {
		sc := math.Float32frombits(scaleBits.Load())
		if sc <= 0 {
			sc = 1
		}
		ox := math.Float32frombits(offXBits.Load())
		oy := math.Float32frombits(offYBits.Load())
		return (px - ox) / sc, (py - oy) / sc
	}

	aspect := layout.Width / max(layout.Height, 1)
	minH := min(layout.Height, max(layout.Height*minReadableDiagramScale, 140))
	viewport.Children(func() {
		var canvasBox ui.Element
		canvasDims := func() (float32, float32, float32, float32) {
			b := canvasBox.Bounds()
			baseSc := baseScaleFor(b.W, b.H)
			return layout.Width * baseSc, layout.Height * baseSc, b.W, b.H
		}

		attrs := []s.Attr{
			s.Width(s.Fill),
			s.MaxWidth(layout.Width),
			s.AspectRatio(aspect),
			s.MaxHeight(layout.Height),
			s.MinHeight(minH),
			s.Dynamic(func() s.Attr {
				v := zp.State.Get()
				baseW, baseH, viewW, viewH := canvasDims()
				cursor := s.CursorDefault
				if hasSelectHandler {
					cursor = s.CursorPointer
				}
				if zp.Dragging.Get() {
					cursor = s.CursorGrabbing
				} else if mx, my := kit.ZoomPanLimits(v.Scale, baseW, baseH, viewW, viewH, 0); mx > 0.5 || my > 0.5 {
					cursor = s.CursorGrab
				}
				return s.Of(s.Cursor(cursor))
			}),
		}
		canvasBox = ui.Box().Label(title + " Canvas").Style(attrs...)

		canvasBox.OnScroll(func(ev ui.ScrollEvent) bool {
			baseW, baseH, viewW, viewH := canvasDims()
			return zp.HandleScroll(ev, baseW, baseH, viewW, viewH)
		})
		canvasBox.OnPinch(func(p ui.Pinch) {
			baseW, baseH, viewW, viewH := canvasDims()
			zp.HandlePinch(p, baseW, baseH, viewW, viewH)
		})
		canvasBox.OnPointerMove(func(x, y float32) {
			if zp.Dragging.Peek() {
				return
			}
			lx, ly := toLayoutCoords(x, y)
			state.SetHoverAt(lx, ly)
		})
		canvasBox.OnHover(func(in bool) {
			if !in {
				state.ClearHover()
			}
		})
		canvasBox.OnPointer(func(ev ui.PointerEvent) {
			baseW, baseH, viewW, viewH := canvasDims()
			zp.HandlePointer(ev, baseW, baseH, viewW, viewH)
			if !zp.Dragging.Peek() && (ev.Kind == ui.PointerPress || ev.Kind == ui.PointerMove) {
				lx, ly := toLayoutCoords(ev.X, ev.Y)
				state.recordPointer(lx, ly)
			}
		})
		canvasBox.OnClick(func() {
			if zp.ConsumeClickSuppression() {
				return
			}
			if node, ok := state.clickAtLastPointer(); ok && hasSelectHandler {
				dispatchSelect(node.ID)
			}
		})

		var winHidden ui.Reader[bool]
		var winActive ui.Reader[bool]
		if curCtx := ui.Current(); curCtx != nil {
			winHidden = curCtx.WindowHidden()
			winActive = curCtx.WindowActive()
		}

		canvasBox.Draw(func(p *ui.Painter, box ui.Rect) {
			if box.W <= 0 || box.H <= 0 {
				return
			}
			state.mu.Lock()
			hoveredID := state.hoveredNodeID
			selectedID := state.selectedNodeID
			if state.selectedGen == mountSelectedGen && propsSelectedID != "" {
				selectedID = propsSelectedID
			}
			nodeStates := state.nodeStates
			pulsing := state.hasPulsing
			if state.nodeStatesGen == mountStatesGen && len(propsNodeStates) > 0 {
				nodeStates = propsNodeStates
				pulsing = propsHasPulsing
			}
			layoutGen := state.layoutGen
			rc := state.renderCache
			if rc == nil {
				rc = &diagramRenderCache{}
				state.renderCache = rc
			}
			state.mu.Unlock()

			reduceMotion := p.ReduceMotion()
			winPaused := (winHidden != nil && winHidden.Peek()) || (winActive != nil && !winActive.Peek())
			pulse := float32(0.5)
			if pulsing {
				if winPaused {
					pulse = 0.5
				} else {
					pulse = nodePulseProgress(p.Now().UnixMilli(), reduceMotion)
					if !reduceMotion {
						p.AnimationFrameRate(nodePulseFPS)
					}
				}
			}

			rc.sync(layout, layoutGen, t, p.Scale())

			v := zp.State.Peek()
			userSc := v.Scale
			if userSc <= 0 {
				userSc = 1
			}
			sc := baseScaleFor(box.W, box.H) * userSc
			drawW := layout.Width * sc
			drawH := layout.Height * sc
			offX := (box.W-drawW)/2 + v.X
			offY := (box.H-drawH)/2 + v.Y
			scaleBits.Store(math.Float32bits(sc))
			offXBits.Store(math.Float32bits(offX))
			offYBits.Store(math.Float32bits(offY))
			tx := box.X + offX
			ty := box.Y + offY
			if math.Abs(float64(sc-1)) > 0.001 || math.Abs(float64(tx)) > 0.001 || math.Abs(float64(ty)) > 0.001 {
				m := ui.Matrix{A: sc, D: sc, X: tx, Y: ty}
				p.Transform(m, func() {
					paintDiagram(
						p, ui.Rect{X: 0, Y: 0, W: layout.Width, H: layout.Height},
						t, layout, rc, hoveredID, selectedID, nodeStates, pulse, reduceMotion,
					)
				})
				return
			}
			paintDiagram(p, ui.Rect{X: 0, Y: 0, W: layout.Width, H: layout.Height}, t, layout, rc, hoveredID, selectedID, nodeStates, pulse, reduceMotion)
		})

		ui.Watch(state.hoverSig.Get, func(_, _ uint64) {
			canvasBox.Repaint()
		})
		ui.Watch(zp.State.Get, func(_, _ kit.ZoomPanValue) {
			canvasBox.Repaint()
		})
		if winHidden != nil {
			ui.Watch(winHidden.Get, func(hidden, prev bool) {
				if !hidden && prev {
					canvasBox.Repaint()
				}
			})
		}
		if winActive != nil {
			ui.Watch(winActive.Get, func(active, prev bool) {
				if active && !prev {
					canvasBox.Repaint()
				}
			})
		}
		kit.RenderZoomOverlay(t, zp, resetZoomLabel, "", nil)
	})
}

func nodePulseProgress(nowMS int64, reduceMotion bool) float32 {
	if reduceMotion {
		return 0.5
	}
	ms := nowMS % nodePulsePeriodMS
	if ms < 0 {
		ms += nodePulsePeriodMS
	}
	angle := (float64(ms) / float64(nodePulsePeriodMS)) * 2 * math.Pi
	return float32(0.5 - 0.5*math.Cos(angle))
}

func hasPulsingNodeState(states map[string]NodeRunState) bool {
	for _, st := range states {
		if st.Status == NodeStatusRunning || st.Status == NodeStatusWaitingHuman {
			return true
		}
	}
	return false
}

func resolveEdgeVisual(
	e EdgeLayout,
	states map[string]NodeRunState,
	hoveredID string,
	colors DiagramColors,
	pal theme.DerivedPalette,
) (theme.RGBA, float32, bool) {
	if hoveredID != "" && (e.From == hoveredID || e.To == hoveredID) {
		return colors.EdgeHighlight, 2.4, true
	}
	fromSt, hasFrom := states[e.From]
	toSt, hasTo := states[e.To]
	if e.Active || fromSt.ActiveEdge || toSt.ActiveEdge {
		return colors.EdgeHighlight, 2.2, true
	}
	if hasTo && (toSt.Status == NodeStatusRunning || toSt.Status == NodeStatusWaitingHuman) {
		if !hasFrom || fromSt.Status == "" || fromSt.Status == NodeStatusSucceeded || fromSt.Status == NodeStatusRunning {
			if toSt.Status == NodeStatusWaitingHuman {
				return ResolveToneColors(pal, ToneWarning).AccentBar, 2.2, true
			}
			return colors.EdgeHighlight, 2.2, true
		}
	}
	if hasFrom && hasTo && fromSt.Status == NodeStatusSucceeded && toSt.Status == NodeStatusSucceeded {
		return ResolveToneColors(pal, ToneSuccess).AccentBar, 1.85, true
	}
	if hasFrom && fromSt.Active && (!hasTo || toSt.Status != NodeStatusCancelled) {
		return colors.EdgeHighlight, 2.1, true
	}
	return e.Color, 1.5, false
}

func toneIndex(tone NodeTone) int {
	switch tone {
	case ToneAccent:
		return 1
	case ToneInfo:
		return 2
	case ToneSuccess:
		return 3
	case ToneWarning:
		return 4
	case ToneError:
		return 5
	default:
		return 0
	}
}

func (rc *diagramRenderCache) sync(layout DiagramLayout, layoutGen uint64, t kit.Tokens, scale float32) {
	if rc.palette != t.Palette {
		rc.palette = t.Palette
		rc.tones = [6]ToneColors{
			ResolveToneColors(t.Palette, ToneNeutral),
			ResolveToneColors(t.Palette, ToneAccent),
			ResolveToneColors(t.Palette, ToneInfo),
			ResolveToneColors(t.Palette, ToneSuccess),
			ResolveToneColors(t.Palette, ToneWarning),
			ResolveToneColors(t.Palette, ToneError),
		}
	}
	fontChanged := rc.uiFont != t.UIFont || rc.termFont != t.TerminalFont || rc.scale != scale
	if fontChanged {
		rc.uiFont = t.UIFont
		rc.termFont = t.TerminalFont
		rc.scale = scale
		rc.groupTitleStyle = s.Of(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.FontWeight(s.Semibold),
		)
		rc.edgeLabelStyle = s.Of(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(layoutEdgeFontSize),
			s.SingleLine(true),
			s.Ellipsis("\u2026"),
		)
		rc.nodeTitleStyle = s.Of(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(layoutLabelFontSize),
			s.FontWeight(s.Semibold),
			s.SingleLine(true),
			s.Ellipsis("\u2026"),
		)
		rc.nodeSubStyle = s.Of(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(layoutSubFontSize),
			s.SingleLine(true),
			s.Ellipsis("\u2026"),
		)
		clear(rc.textCache)
	}
	if rc.layoutGen == layoutGen && len(rc.edgeCurves) == len(layout.Edges) && len(rc.nodeOutlines) == len(layout.Nodes) {
		return
	}
	rc.layoutGen = layoutGen
	clear(rc.textCache)

	rc.edgeCurves = make([]*ui.Path, len(layout.Edges))
	rc.edgeArrows = make([]*ui.Path, len(layout.Edges))
	rc.edgePills = make([]*ui.Path, len(layout.Edges))
	for i, e := range layout.Edges {
		if len(e.Segments) > 0 {
			curve := &ui.Path{}
			first := e.Segments[0].P0
			curve.MoveTo(first.X, first.Y)
			for _, seg := range e.Segments {
				curve.CubeTo(seg.C1.X, seg.C1.Y, seg.C2.X, seg.C2.Y, seg.P3.X, seg.P3.Y)
			}
			if e.Style == EdgeDashed {
				curve.Dash(0, 5, 4)
			}
			rc.edgeCurves[i] = curve

			arrow := &ui.Path{}
			arrow.MoveTo(e.Arrow[0].X, e.Arrow[0].Y)
			arrow.LineTo(e.Arrow[1].X, e.Arrow[1].Y)
			arrow.LineTo(e.Arrow[2].X, e.Arrow[2].Y)
			arrow.Close()
			rc.edgeArrows[i] = arrow
		}
		if e.Label != "" && e.LabelRect.W > 0 {
			lr := ui.Rect{X: e.LabelRect.X, Y: e.LabelRect.Y, W: e.LabelRect.W, H: e.LabelRect.H}
			pill := &ui.Path{}
			addRoundedRectPath(pill, lr, lr.H/2)
			rc.edgePills[i] = pill
		}
	}

	rc.nodeOutlines = make([]*ui.Path, len(layout.Nodes))
	rc.nodeDBCaps = make([]*ui.Path, len(layout.Nodes))
	for i, n := range layout.Nodes {
		r := ui.Rect{X: n.Rect.X, Y: n.Rect.Y, W: n.Rect.W, H: n.Rect.H}
		switch n.Shape {
		case ShapeDiamond:
			poly := &ui.Path{}
			cx, cy := r.X+r.W/2, r.Y+r.H/2
			poly.MoveTo(cx, r.Y)
			poly.LineTo(r.X+r.W, cy)
			poly.LineTo(cx, r.Y+r.H)
			poly.LineTo(r.X, cy)
			poly.Close()
			rc.nodeOutlines[i] = poly
		case ShapeDatabase:
			ry := databaseCapRadiusY(r.H)
			rx := r.W / 2
			cx := r.X + rx
			topY := r.Y + ry
			botY := r.Y + r.H - ry
			body := &ui.Path{}
			body.MoveTo(r.X, topY)
			body.LineTo(r.X, botY)
			body.CubeTo(r.X, botY+ry*bezierKappa, cx-rx*bezierKappa, botY+ry, cx, botY+ry)
			body.CubeTo(cx+rx*bezierKappa, botY+ry, r.X+r.W, botY+ry*bezierKappa, r.X+r.W, botY)
			body.LineTo(r.X+r.W, topY)
			body.Close()
			rc.nodeOutlines[i] = body
			capEl := &ui.Path{}
			addEllipsePath(capEl, cx, topY, rx, ry)
			rc.nodeDBCaps[i] = capEl
		case ShapePill:
			outline := &ui.Path{}
			addRoundedRectPath(outline, r, r.H/2)
			rc.nodeOutlines[i] = outline
		case ShapeBox:
			outline := &ui.Path{}
			addRoundedRectPath(outline, r, 2)
			rc.nodeOutlines[i] = outline
		default:
			outline := &ui.Path{}
			addRoundedRectPath(outline, r, 6)
			rc.nodeOutlines[i] = outline
		}
	}
}

func (rc *diagramRenderCache) shapeText(p *ui.Painter, kind uint8, txt string, st s.Attr, width float32) *cachedShapedText {
	key := textShapeKey{kind: kind, text: txt, width: int32(width * 4)}
	if rc.textCache != nil {
		if entry, ok := rc.textCache[key]; ok {
			return entry
		}
	}
	tl := p.ShapeText(txt, st, width)
	var entry *cachedShapedText
	if tl != nil {
		entry = &cachedShapedText{
			w: tl.Width,
			h: tl.Height,
			draw: func(pa *ui.Painter, x, y float32, col s.Color) {
				pa.Text(tl, x, y, col)
			},
		}
	}
	if rc.textCache == nil {
		rc.textCache = make(map[textShapeKey]*cachedShapedText, 64)
	} else if len(rc.textCache) >= 512 {
		clear(rc.textCache)
	}
	rc.textCache[key] = entry
	return entry
}

func (rc *diagramRenderCache) shapeBadgeText(p *ui.Painter, t kit.Tokens, badge string, width float32) *cachedShapedText {
	key := textShapeKey{kind: 5, text: badge, width: int32(width * 4)}
	if rc.textCache != nil {
		if entry, ok := rc.textCache[key]; ok {
			return entry
		}
	}
	badgeStyle := s.Of(
		kit.MonoMicroAttrs(t, badge),
		s.FontSize(10),
		s.SingleLine(true),
		s.Ellipsis("\u2026"),
	)
	tl := p.ShapeText(badge, badgeStyle, width)
	var entry *cachedShapedText
	if tl != nil {
		entry = &cachedShapedText{
			w: tl.Width,
			h: tl.Height,
			draw: func(pa *ui.Painter, x, y float32, col s.Color) {
				pa.Text(tl, x, y, col)
			},
		}
	}
	if rc.textCache == nil {
		rc.textCache = make(map[textShapeKey]*cachedShapedText, 64)
	} else if len(rc.textCache) >= 512 {
		clear(rc.textCache)
	}
	rc.textCache[key] = entry
	return entry
}

func resolveEdgeVisualCached(
	e EdgeLayout,
	states map[string]NodeRunState,
	hoveredID string,
	colors DiagramColors,
	tones *[6]ToneColors,
) (theme.RGBA, float32, bool) {
	if hoveredID != "" && (e.From == hoveredID || e.To == hoveredID) {
		return colors.EdgeHighlight, 2.4, true
	}
	fromSt, hasFrom := states[e.From]
	toSt, hasTo := states[e.To]
	if e.Active || fromSt.ActiveEdge || toSt.ActiveEdge {
		return colors.EdgeHighlight, 2.2, true
	}
	if hasTo && (toSt.Status == NodeStatusRunning || toSt.Status == NodeStatusWaitingHuman) {
		if !hasFrom || fromSt.Status == "" || fromSt.Status == NodeStatusSucceeded || fromSt.Status == NodeStatusRunning {
			if toSt.Status == NodeStatusWaitingHuman {
				return tones[toneIndex(ToneWarning)].AccentBar, 2.2, true
			}
			return colors.EdgeHighlight, 2.2, true
		}
	}
	if hasFrom && hasTo && fromSt.Status == NodeStatusSucceeded && toSt.Status == NodeStatusSucceeded {
		return tones[toneIndex(ToneSuccess)].AccentBar, 1.85, true
	}
	if hasFrom && fromSt.Active && (!hasTo || toSt.Status != NodeStatusCancelled) {
		return colors.EdgeHighlight, 2.1, true
	}
	return e.Color, 1.5, false
}

func paintDiagram(
	p *ui.Painter,
	box ui.Rect,
	t kit.Tokens,
	layout DiagramLayout,
	rc *diagramRenderCache,
	hoveredID string,
	selectedID string,
	nodeStates map[string]NodeRunState,
	pulse float32,
	reduceMotion bool,
) {
	ox, oy := box.X, box.Y

	for _, g := range layout.Groups {
		paintGroupFrame(p, ox, oy, g)
	}

	var connected map[string]bool
	if hoveredID != "" {
		if rc.connected == nil {
			rc.connected = make(map[string]bool, 8)
		} else {
			clear(rc.connected)
		}
		connected = rc.connected
		connected[hoveredID] = true
		for _, e := range layout.Edges {
			if e.From == hoveredID || e.To == hoveredID {
				connected[e.From] = true
				connected[e.To] = true
			}
		}
	}

	draws := rc.draws[:0]
	hasActive := false
	hasHovered := false
	for i, e := range layout.Edges {
		col, sw, active := resolveEdgeVisualCached(e, nodeStates, hoveredID, layout.Colors, &rc.tones)
		hov := hoveredID != "" && (e.From == hoveredID || e.To == hoveredID)
		if active {
			hasActive = true
		}
		if hov {
			hasHovered = true
		}
		draws = append(draws, edgeDraw{edgeIdx: i, edge: e, col: col, strokeW: sw, active: active, hovered: hov})
	}
	rc.draws = draws

	for _, d := range draws {
		if d.active || d.hovered {
			continue
		}
		paintCachedEdge(p, rc, d.edgeIdx, kit.Color(d.col), d.strokeW)
	}
	if hasActive {
		for _, d := range draws {
			if !d.active || d.hovered {
				continue
			}
			paintCachedEdge(p, rc, d.edgeIdx, kit.Color(d.col), d.strokeW)
		}
	}
	if hasHovered {
		for _, d := range draws {
			if !d.hovered {
				continue
			}
			paintCachedEdge(p, rc, d.edgeIdx, kit.Color(d.col), d.strokeW)
		}
	}
	for _, g := range layout.Groups {
		paintGroupTitle(p, ox, oy, rc, g)
	}
	for _, d := range draws {
		if d.edge.Label != "" && d.edge.LabelRect.W > 0 {
			paintEdgeLabelPill(p, ox, oy, rc, layout.Colors, d.edgeIdx, d.edge, d.active || d.hovered)
		}
	}
	for i, n := range layout.Nodes {
		isHovered := n.ID == hoveredID
		isSelected := n.ID == selectedID
		isConnected := hoveredID == "" || connected[n.ID]
		st, hasState := nodeStates[n.ID]
		paintNode(p, ox, oy, t, layout.Colors, rc, i, n, st, hasState, isHovered, isSelected, isConnected, pulse, reduceMotion)
	}
}

func paintGroupFrame(p *ui.Painter, ox, oy float32, g GroupLayout) {
	rect := ui.Rect{X: ox + g.Rect.X, Y: oy + g.Rect.Y, W: g.Rect.W, H: g.Rect.H}
	p.Fill(rect, kit.Color(g.Colors.GroupBg), 6)
	p.StrokeDashed(rect, kit.Color(g.Colors.GroupBorder), 6, 1)
}

func paintGroupTitle(p *ui.Painter, ox, oy float32, rc *diagramRenderCache, g GroupLayout) {
	if g.Label == "" {
		return
	}
	tl := rc.shapeText(p, 1, g.Label, rc.groupTitleStyle, max(g.HeaderRect.W, 40))
	if tl == nil {
		return
	}
	tx := ox + g.HeaderRect.X
	ty := oy + g.HeaderRect.Y + (g.HeaderRect.H-tl.h)/2
	backdrop := ui.Rect{
		X: tx - 4,
		Y: ty - 2,
		W: tl.w + 8,
		H: tl.h + 4,
	}
	p.Fill(backdrop, kit.Color(g.Colors.GroupBg), 3)
	tl.draw(p, tx, ty, kit.Color(g.Colors.GroupTitle))
}

func paintCachedEdge(
	p *ui.Painter,
	rc *diagramRenderCache,
	idx int,
	col s.Color,
	strokeW float32,
) {
	curve := rc.edgeCurves[idx]
	if curve == nil {
		return
	}
	p.StrokePath(curve, strokeW, col)
	if arrow := rc.edgeArrows[idx]; arrow != nil {
		p.FillPath(arrow, col)
	}
}

func paintEdgeLabelPill(
	p *ui.Painter,
	ox, oy float32,
	rc *diagramRenderCache,
	colors DiagramColors,
	edgeIdx int,
	e EdgeLayout,
	highlighted bool,
) {
	lr := ui.Rect{X: ox + e.LabelRect.X, Y: oy + e.LabelRect.Y, W: e.LabelRect.W, H: e.LabelRect.H}
	p.Fill(lr, kit.Color(colors.EdgeLabelBg), lr.H/2)
	borderCol := kit.Color(colors.EdgeLabelBorder)
	if highlighted {
		borderCol = kit.Color(colors.EdgeHighlight)
	}
	if pill := rc.edgePills[edgeIdx]; pill != nil {
		p.StrokePath(pill, 1, borderCol)
	}

	tl := rc.shapeText(p, 2, e.Label, rc.edgeLabelStyle, max(lr.W-8, 20))
	if tl != nil {
		tx := lr.X + (lr.W-tl.w)/2
		ty := lr.Y + (lr.H-tl.h)/2
		tl.draw(p, tx, ty, kit.Color(colors.EdgeLabelText))
	}
}

func paintNode(
	p *ui.Painter,
	ox, oy float32,
	t kit.Tokens,
	colors DiagramColors,
	rc *diagramRenderCache,
	nodeIdx int,
	n NodeLayout,
	runState NodeRunState,
	hasState bool,
	isHovered bool,
	isSelected bool,
	isConnected bool,
	pulse float32,
	reduceMotion bool,
) {
	if hasState {
		if runState.Status != "" && runState.Status != NodeStatusPending {
			n.Colors = rc.tones[toneIndex(StatusTone(runState.Status))]
		}
		if runState.Badge != "" {
			n.Badge = runState.Badge
		}
		if runState.Detail != "" {
			n.SubtitleLine = runState.Detail
		}
	}

	r := ui.Rect{X: ox + n.Rect.X, Y: oy + n.Rect.Y, W: n.Rect.W, H: n.Rect.H}
	fillCol := kit.Color(n.Colors.Fill)
	borderCol := kit.Color(n.Colors.Border)
	strokeW := float32(1.5)
	if isHovered {
		borderCol = kit.Color(colors.HoverRing)
		strokeW = 2.25
	} else if isSelected {
		borderCol = kit.Color(colors.SelectedRing)
		strokeW = 2.15
	} else if hasState && runState.Status == NodeStatusCancelled {
		fillCol = fillCol.Alpha(0.68)
		borderCol = borderCol.Alpha(0.62)
	} else if !isConnected {
		fillCol = fillCol.Alpha(0.65)
		borderCol = borderCol.Alpha(0.55)
	}

	if hasState && (runState.Status == NodeStatusRunning || runState.Status == NodeStatusWaitingHuman) {
		paintNodePulseRing(p, r, n.Shape, kit.Color(n.Colors.AccentBar), pulse, reduceMotion)
	}

	outline := rc.nodeOutlines[nodeIdx]
	switch n.Shape {
	case ShapeDiamond:
		p.FillPath(outline, fillCol)
		p.StrokePath(outline, strokeW, borderCol)
	case ShapeDatabase:
		p.FillPath(outline, fillCol)
		p.StrokePath(outline, strokeW, borderCol)
		if capEl := rc.nodeDBCaps[nodeIdx]; capEl != nil {
			p.FillPath(capEl, fillCol)
			p.StrokePath(capEl, strokeW, borderCol)
		}
	case ShapePill:
		p.Fill(r, fillCol, r.H/2)
		p.StrokePath(outline, strokeW, borderCol)
	case ShapeBox:
		p.Fill(r, fillCol, 2)
		p.StrokePath(outline, strokeW, borderCol)
		paintNodeAccentBar(p, r, kit.Color(n.Colors.AccentBar))
	default:
		p.Fill(r, fillCol, 6)
		p.StrokePath(outline, strokeW, borderCol)
		paintNodeAccentBar(p, r, kit.Color(n.Colors.AccentBar))
	}

	hasDot := hasState && runState.Status != ""
	if hasDot {
		paintNodeStatusDot(p, r, t, n, runState.Status, pulse, reduceMotion)
	}
	paintNodeTextAndBadge(p, r, t, rc, n, isConnected && (!hasState || runState.Status != NodeStatusCancelled), hasDot)
}

func paintNodePulseRing(p *ui.Painter, r ui.Rect, shape NodeShape, accent s.Color, pulse float32, reduceMotion bool) {
	pad := float32(2.5)
	alpha := float32(0.36)
	if !reduceMotion {
		pad = 2.0 + pulse*2.5
		alpha = 0.16 + pulse*0.40
	}
	outer := ui.Rect{X: r.X - pad, Y: r.Y - pad, W: r.W + pad*2, H: r.H + pad*2}
	ringCol := accent.Alpha(alpha)
	var path ui.Path
	switch shape {
	case ShapeDiamond:
		cx, cy := outer.X+outer.W/2, outer.Y+outer.H/2
		path.MoveTo(cx, outer.Y)
		path.LineTo(outer.X+outer.W, cy)
		path.LineTo(cx, outer.Y+outer.H)
		path.LineTo(outer.X, cy)
		path.Close()
	case ShapePill:
		addRoundedRectPath(&path, outer, outer.H/2)
	case ShapeBox:
		addRoundedRectPath(&path, outer, 3)
	default:
		addRoundedRectPath(&path, outer, 6)
	}
	p.StrokePath(&path, 1.25, ringCol)
}

func paintNodeStatusDot(
	p *ui.Painter,
	r ui.Rect,
	t kit.Tokens,
	n NodeLayout,
	status NodeStatus,
	pulse float32,
	reduceMotion bool,
) {
	cx := r.X + 14
	cy := r.Y + 10
	if n.Shape == ShapeDatabase {
		cy = r.Y + databaseCapRadiusY(r.H)*1.4 + 6
	} else if n.Shape == ShapeDiamond {
		cx = r.X + r.W/2
		cy = r.Y + 9
	}
	rad := float32(3)
	if status == NodeStatusPending {
		var ring ui.Path
		addEllipsePath(&ring, cx, cy, rad, rad)
		p.StrokePath(&ring, 1.2, kit.Color(t.Palette.TextHint))
		return
	}
	dotCol := kit.Color(n.Colors.AccentBar)
	if status == NodeStatusCancelled {
		dotCol = kit.Color(t.Palette.TextHint)
	}
	if !reduceMotion && (status == NodeStatusRunning || status == NodeStatusWaitingHuman) {
		haloRad := rad + 1.5 + pulse*2.5
		var halo ui.Path
		addEllipsePath(&halo, cx, cy, haloRad, haloRad)
		p.StrokePath(&halo, 1.0, dotCol.Alpha(0.50-pulse*0.35))
	}
	p.Fill(ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}, dotCol, rad)
}

func paintNodeAccentBar(p *ui.Painter, r ui.Rect, accent s.Color) {
	barH := max(r.H-12, 8)
	p.Fill(ui.Rect{X: r.X + 4, Y: r.Y + (r.H-barH)/2, W: 3, H: barH}, accent, 1.5)
}

func paintNodeTextAndBadge(p *ui.Painter, r ui.Rect, t kit.Tokens, rc *diagramRenderCache, n NodeLayout, isConnected bool, hasStatusDot bool) {
	contentTop := r.Y
	contentH := r.H
	if n.Shape == ShapeDatabase {
		capOffset := databaseCapRadiusY(r.H) * 1.4
		contentTop += capOffset
		contentH = max(r.H-capOffset-4, 20)
	}
	if (n.Badge != "" || hasStatusDot) && n.Shape != ShapeDiamond {
		badgeFloor := r.Y + 16
		if contentTop < badgeFloor {
			contentH = max(contentH-(badgeFloor-contentTop), 20)
			contentTop = badgeFloor
		}
	}
	maxTextW := max(r.W-20, 48)
	if n.Shape == ShapeDiamond {
		maxTextW = max(r.W*0.54, 48)
	}
	titleCol := kit.Color(n.Colors.Text)
	subCol := kit.Color(n.Colors.SubText)
	if !isConnected {
		titleCol = titleCol.Alpha(0.70)
		subCol = subCol.Alpha(0.60)
	}

	lineCount := len(n.LabelLines)
	hasSub := n.SubtitleLine != ""
	totalH := float32(lineCount) * 16
	if hasSub {
		totalH += 15
	}
	curY := contentTop + (contentH-totalH)/2

	for _, line := range n.LabelLines {
		tl := rc.shapeText(p, 3, line, rc.nodeTitleStyle, maxTextW)
		if tl != nil {
			tl.draw(p, r.X+(r.W-tl.w)/2, curY, titleCol)
		}
		curY += 16
	}
	if hasSub {
		tl := rc.shapeText(p, 4, n.SubtitleLine, rc.nodeSubStyle, maxTextW)
		if tl != nil {
			tl.draw(p, r.X+(r.W-tl.w)/2, curY, subCol)
		}
	}

	if n.Badge != "" && n.Shape != ShapeDiamond {
		pillCap := max(r.W-20, 24)
		if hasStatusDot {
			pillCap = max(r.W-30, 24)
		}
		textCap := min(max(r.W*0.58, 36), max(pillCap-8, 16))
		tl := rc.shapeBadgeText(p, t, n.Badge, textCap)
		if tl != nil {
			bw := min(tl.w+8, pillCap)
			bh := float32(14)
			bx := r.X + r.W - bw - 5
			by := r.Y + 4
			p.Fill(ui.Rect{X: bx, Y: by, W: bw, H: bh}, kit.Color(n.Colors.AccentBar).Alpha(0.18), 3)
			tl.draw(p, bx+4, by+(bh-tl.h)/2, titleCol)
		}
	}
}

func addRoundedRectPath(path *ui.Path, r ui.Rect, radius float32) {
	rad := min(radius, min(r.W/2, r.H/2))
	if rad <= 0 {
		path.MoveTo(r.X, r.Y)
		path.LineTo(r.X+r.W, r.Y)
		path.LineTo(r.X+r.W, r.Y+r.H)
		path.LineTo(r.X, r.Y+r.H)
		path.Close()
		return
	}
	c := rad * bezierKappa
	x0, y0 := r.X, r.Y
	x1, y1 := r.X+r.W, r.Y+r.H
	path.MoveTo(x0+rad, y0)
	path.LineTo(x1-rad, y0)
	path.CubeTo(x1-rad+c, y0, x1, y0+rad-c, x1, y0+rad)
	path.LineTo(x1, y1-rad)
	path.CubeTo(x1, y1-rad+c, x1-rad+c, y1, x1-rad, y1)
	path.LineTo(x0+rad, y1)
	path.CubeTo(x0+rad-c, y1, x0, y1-rad+c, x0, y1-rad)
	path.LineTo(x0, y0+rad)
	path.CubeTo(x0, y0+rad-c, x0+rad-c, y0, x0+rad, y0)
	path.Close()
}

func addEllipsePath(path *ui.Path, cx, cy, rx, ry float32) {
	kx := rx * bezierKappa
	ky := ry * bezierKappa
	path.MoveTo(cx+rx, cy)
	path.CubeTo(cx+rx, cy+ky, cx+kx, cy+ry, cx, cy+ry)
	path.CubeTo(cx-kx, cy+ry, cx-rx, cy+ky, cx-rx, cy)
	path.CubeTo(cx-rx, cy-ky, cx-kx, cy-ry, cx, cy-ry)
	path.CubeTo(cx+kx, cy-ry, cx+rx, cy-ky, cx+rx, cy)
	path.Close()
}

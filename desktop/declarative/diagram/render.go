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
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	bezierKappa             float32 = 0.5522847498
	minReadableDiagramScale float32 = 0.65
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
	layoutErr      error
	hoveredNodeID  string
	selectedNodeID string
	lastPointerX   float32
	lastPointerY   float32
	hasPointer     bool

	revision *ui.Signal[uint64]
	hoverSig *ui.Signal[uint64]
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
	ds.mu.Lock()
	ds.tokens = kit.ResolveTokensOrDefault(tokens)
	if ds.hasSpec {
		active := ds.spec
		active.Direction = ds.direction
		ds.layout, ds.layoutErr = ComputeLayout(active, ds.tokens.Palette)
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
	if ds.selectedNodeID == nodeID {
		ds.mu.Unlock()
		return
	}
	ds.selectedNodeID = nodeID
	ds.mu.Unlock()
	ds.bumpHover()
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
	OnNodeClick    func(nodeID string)
	OnOpenLightbox func(title string, doc *ui.SVG, rawPNG []byte, w, h float32)
}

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
			renderCanvas(state, t, layout, title, labels.ResetZoom, props.OnNodeClick)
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
	onNodeClick func(nodeID string),
) {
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
				if onNodeClick != nil {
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
			if node, ok := state.clickAtLastPointer(); ok && onNodeClick != nil {
				onNodeClick(node.ID)
			}
		})

		canvasBox.Draw(func(p *ui.Painter, box ui.Rect) {
			state.mu.Lock()
			hoveredID := state.hoveredNodeID
			selectedID := state.selectedNodeID
			state.mu.Unlock()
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
			if math.Abs(float64(sc-1)) > 0.001 || math.Abs(float64(offX)) > 0.5 || math.Abs(float64(offY)) > 0.5 {
				m := ui.Matrix{A: sc, D: sc, X: box.X + offX, Y: box.Y + offY}
				p.Transform(m, func() {
					paintDiagram(p, ui.Rect{X: 0, Y: 0, W: layout.Width, H: layout.Height}, t, layout, hoveredID, selectedID)
				})
				return
			}
			paintDiagram(p, box, t, layout, hoveredID, selectedID)
		})

		ui.Watch(state.hoverSig.Get, func(_, _ uint64) {
			canvasBox.Repaint()
		})
		ui.Watch(zp.State.Get, func(_, _ kit.ZoomPanValue) {
			canvasBox.Repaint()
		})
		kit.RenderZoomOverlay(t, zp, resetZoomLabel, "", nil)
	})
}

func paintDiagram(
	p *ui.Painter,
	box ui.Rect,
	t kit.Tokens,
	layout DiagramLayout,
	hoveredID string,
	selectedID string,
) {
	ox, oy := box.X, box.Y

	for _, g := range layout.Groups {
		paintGroupFrame(p, ox, oy, g)
	}

	connected := make(map[string]bool)
	if hoveredID != "" {
		connected[hoveredID] = true
		for _, e := range layout.Edges {
			if e.From == hoveredID || e.To == hoveredID {
				connected[e.From] = true
				connected[e.To] = true
			}
		}
	}

	for _, e := range layout.Edges {
		if hoveredID != "" && (e.From == hoveredID || e.To == hoveredID) {
			continue
		}
		paintEdgeCurveAndArrow(p, ox, oy, e, kit.Color(e.Color), 1.5)
	}
	if hoveredID != "" {
		hiCol := kit.Color(layout.Colors.EdgeHighlight)
		for _, e := range layout.Edges {
			if e.From == hoveredID || e.To == hoveredID {
				paintEdgeCurveAndArrow(p, ox, oy, e, hiCol, 2.4)
			}
		}
	}
	for _, g := range layout.Groups {
		paintGroupTitle(p, ox, oy, t, g)
	}
	for _, e := range layout.Edges {
		if e.Label != "" && e.LabelRect.W > 0 {
			hi := hoveredID != "" && (e.From == hoveredID || e.To == hoveredID)
			paintEdgeLabelPill(p, ox, oy, t, layout.Colors, e, hi)
		}
	}
	for _, n := range layout.Nodes {
		isHovered := n.ID == hoveredID
		isSelected := n.ID == selectedID
		isConnected := hoveredID == "" || connected[n.ID]
		paintNode(p, ox, oy, t, layout.Colors, n, isHovered, isSelected, isConnected)
	}
}

func paintGroupFrame(p *ui.Painter, ox, oy float32, g GroupLayout) {
	rect := ui.Rect{X: ox + g.Rect.X, Y: oy + g.Rect.Y, W: g.Rect.W, H: g.Rect.H}
	p.Fill(rect, kit.Color(g.Colors.GroupBg), 6)
	p.StrokeDashed(rect, kit.Color(g.Colors.GroupBorder), 6, 1)
}

func paintGroupTitle(p *ui.Painter, ox, oy float32, t kit.Tokens, g GroupLayout) {
	if g.Label == "" {
		return
	}
	st := s.Of(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(kit.MicroFontMinSize),
		s.FontWeight(s.Semibold),
	)
	tl := p.ShapeText(g.Label, st, max(g.HeaderRect.W, 40))
	if tl == nil {
		return
	}
	tx := ox + g.HeaderRect.X
	ty := oy + g.HeaderRect.Y + (g.HeaderRect.H-tl.Height)/2
	backdrop := ui.Rect{
		X: tx - 4,
		Y: ty - 2,
		W: tl.Width + 8,
		H: tl.Height + 4,
	}
	p.Fill(backdrop, kit.Color(g.Colors.GroupBg), 3)
	p.Text(tl, tx, ty, kit.Color(g.Colors.GroupTitle))
}

func paintEdgeCurveAndArrow(
	p *ui.Painter,
	ox, oy float32,
	e EdgeLayout,
	col s.Color,
	strokeW float32,
) {
	if len(e.Segments) == 0 {
		return
	}
	var path ui.Path
	first := e.Segments[0].P0
	path.MoveTo(ox+first.X, oy+first.Y)
	for _, seg := range e.Segments {
		path.CubeTo(
			ox+seg.C1.X, oy+seg.C1.Y,
			ox+seg.C2.X, oy+seg.C2.Y,
			ox+seg.P3.X, oy+seg.P3.Y,
		)
	}
	if e.Style == EdgeDashed {
		path.Dash(0, 5, 4)
	}
	p.StrokePath(&path, strokeW, col)

	var arrow ui.Path
	arrow.MoveTo(ox+e.Arrow[0].X, oy+e.Arrow[0].Y)
	arrow.LineTo(ox+e.Arrow[1].X, oy+e.Arrow[1].Y)
	arrow.LineTo(ox+e.Arrow[2].X, oy+e.Arrow[2].Y)
	arrow.Close()
	p.FillPath(&arrow, col)
}

func paintEdgeLabelPill(
	p *ui.Painter,
	ox, oy float32,
	t kit.Tokens,
	colors DiagramColors,
	e EdgeLayout,
	highlighted bool,
) {
	lr := ui.Rect{X: ox + e.LabelRect.X, Y: oy + e.LabelRect.Y, W: e.LabelRect.W, H: e.LabelRect.H}
	p.Fill(lr, kit.Color(colors.EdgeLabelBg), lr.H/2)
	borderCol := kit.Color(colors.EdgeLabelBorder)
	if highlighted {
		borderCol = kit.Color(colors.EdgeHighlight)
	}
	var pill ui.Path
	addRoundedRectPath(&pill, lr, lr.H/2)
	p.StrokePath(&pill, 1, borderCol)

	st := s.Of(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(layoutEdgeFontSize),
		s.SingleLine(true),
		s.Ellipsis("\u2026"),
	)
	tl := p.ShapeText(e.Label, st, max(lr.W-8, 20))
	if tl != nil {
		tx := lr.X + (lr.W-tl.Width)/2
		ty := lr.Y + (lr.H-tl.Height)/2
		p.Text(tl, tx, ty, kit.Color(colors.EdgeLabelText))
	}
}

func paintNode(
	p *ui.Painter,
	ox, oy float32,
	t kit.Tokens,
	colors DiagramColors,
	n NodeLayout,
	isHovered bool,
	isSelected bool,
	isConnected bool,
) {
	r := ui.Rect{X: ox + n.Rect.X, Y: oy + n.Rect.Y, W: n.Rect.W, H: n.Rect.H}
	fillCol := kit.Color(n.Colors.Fill)
	borderCol := kit.Color(n.Colors.Border)
	strokeW := float32(1.5)
	if isHovered {
		borderCol = kit.Color(colors.HoverRing)
		strokeW = 2.25
	} else if isSelected {
		borderCol = kit.Color(colors.SelectedRing)
		strokeW = 2.0
	} else if !isConnected {
		fillCol = fillCol.Alpha(0.65)
		borderCol = borderCol.Alpha(0.55)
	}

	switch n.Shape {
	case ShapeDiamond:
		var poly ui.Path
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		poly.MoveTo(cx, r.Y)
		poly.LineTo(r.X+r.W, cy)
		poly.LineTo(cx, r.Y+r.H)
		poly.LineTo(r.X, cy)
		poly.Close()
		p.FillPath(&poly, fillCol)
		p.StrokePath(&poly, strokeW, borderCol)
	case ShapeDatabase:
		paintDatabaseNode(p, r, fillCol, borderCol, strokeW)
	case ShapePill:
		rad := r.H / 2
		p.Fill(r, fillCol, rad)
		var outline ui.Path
		addRoundedRectPath(&outline, r, rad)
		p.StrokePath(&outline, strokeW, borderCol)
	case ShapeBox:
		p.Fill(r, fillCol, 2)
		var outline ui.Path
		addRoundedRectPath(&outline, r, 2)
		p.StrokePath(&outline, strokeW, borderCol)
		paintNodeAccentBar(p, r, kit.Color(n.Colors.AccentBar))
	default:
		p.Fill(r, fillCol, 6)
		var outline ui.Path
		addRoundedRectPath(&outline, r, 6)
		p.StrokePath(&outline, strokeW, borderCol)
		paintNodeAccentBar(p, r, kit.Color(n.Colors.AccentBar))
	}

	paintNodeTextAndBadge(p, r, t, n, isConnected)
}

func paintNodeAccentBar(p *ui.Painter, r ui.Rect, accent s.Color) {
	barH := max(r.H-12, 8)
	p.Fill(ui.Rect{X: r.X + 4, Y: r.Y + (r.H-barH)/2, W: 3, H: barH}, accent, 1.5)
}

func paintDatabaseNode(p *ui.Painter, r ui.Rect, fillCol, borderCol s.Color, strokeW float32) {
	ry := databaseCapRadiusY(r.H)
	rx := r.W / 2
	cx := r.X + rx
	topY := r.Y + ry
	botY := r.Y + r.H - ry

	var body ui.Path
	body.MoveTo(r.X, topY)
	body.LineTo(r.X, botY)
	body.CubeTo(r.X, botY+ry*bezierKappa, cx-rx*bezierKappa, botY+ry, cx, botY+ry)
	body.CubeTo(cx+rx*bezierKappa, botY+ry, r.X+r.W, botY+ry*bezierKappa, r.X+r.W, botY)
	body.LineTo(r.X+r.W, topY)
	body.Close()
	p.FillPath(&body, fillCol)
	p.StrokePath(&body, strokeW, borderCol)

	var capEllipse ui.Path
	addEllipsePath(&capEllipse, cx, topY, rx, ry)
	p.FillPath(&capEllipse, fillCol)
	p.StrokePath(&capEllipse, strokeW, borderCol)
}

func paintNodeTextAndBadge(p *ui.Painter, r ui.Rect, t kit.Tokens, n NodeLayout, isConnected bool) {
	contentTop := r.Y
	contentH := r.H
	if n.Shape == ShapeDatabase {
		capOffset := databaseCapRadiusY(r.H) * 1.4
		contentTop += capOffset
		contentH = max(r.H-capOffset-4, 20)
	}
	if n.Badge != "" && n.Shape != ShapeDiamond {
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

	titleStyle := s.Of(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(layoutLabelFontSize),
		s.FontWeight(s.Semibold),
	)
	subStyle := s.Of(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(layoutSubFontSize),
	)

	lineCount := len(n.LabelLines)
	hasSub := n.SubtitleLine != ""
	totalH := float32(lineCount) * 16
	if hasSub {
		totalH += 15
	}
	curY := contentTop + (contentH-totalH)/2

	for _, line := range n.LabelLines {
		tl := p.ShapeText(line, titleStyle, maxTextW)
		if tl != nil {
			p.Text(tl, r.X+(r.W-tl.Width)/2, curY, titleCol)
		}
		curY += 16
	}
	if hasSub {
		tl := p.ShapeText(n.SubtitleLine, subStyle, maxTextW)
		if tl != nil {
			p.Text(tl, r.X+(r.W-tl.Width)/2, curY, subCol)
		}
	}

	if n.Badge != "" && n.Shape != ShapeDiamond {
		badgeStyle := s.Of(kit.MonoMicroAttrs(t, n.Badge), s.FontSize(10))
		tl := p.ShapeText(n.Badge, badgeStyle, max(r.W*0.45, 32))
		if tl != nil {
			bw := tl.Width + 8
			bh := float32(14)
			bx := r.X + r.W - bw - 5
			by := r.Y + 4
			p.Fill(ui.Rect{X: bx, Y: by, W: bw, H: bh}, kit.Color(n.Colors.AccentBar).Alpha(0.18), 3)
			p.Text(tl, bx+4, by+(bh-tl.Height)/2, titleCol)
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

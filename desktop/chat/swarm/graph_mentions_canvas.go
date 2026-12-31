package swarm

import (
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"
	"sync/atomic"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type mentionPillLayout struct {
	node       swarmcore.MentionNode
	rect       ui.Rect
	cx         float32
	cy         float32
	borderPath ui.Path
	av         memberAvatarState
	memName    string
}

type mentionEdgeGeom struct {
	edge       swarmcore.MentionEdge
	p0x, p0y   float32
	c1x, c1y   float32
	c2x, c2y   float32
	p3x, p3y   float32
	midX, midY float32
	width      float32
	path       ui.Path
	arrow      ui.Path
	countLabel string
}

type mentionsLayout struct {
	width  float32
	height float32
	nodes  []mentionPillLayout
	edges  []mentionEdgeGeom
	byName map[string]mentionPillLayout
	labels map[graphLabelKey]shapedGraphLabel
}

func computeMentionsLayout(g swarmcore.MentionsGraph) mentionsLayout {
	n := len(g.Nodes)
	if n == 0 {
		return mentionsLayout{width: 320, height: 220, byName: map[string]mentionPillLayout{}}
	}
	const pillH float32 = 32
	rx := float32(182)
	ry := float32(138)
	if n > 7 {
		scale := float32(1) + float32(n-7)*0.08
		rx *= scale
		ry *= scale
	}

	nodes := make([]mentionPillLayout, 0, n)
	byName := make(map[string]mentionPillLayout, n)

	var coord *swarmcore.MentionNode
	var others []swarmcore.MentionNode
	for i := range g.Nodes {
		if g.Nodes[i].IsCoordinator {
			cp := g.Nodes[i]
			coord = &cp
		} else {
			others = append(others, g.Nodes[i])
		}
	}

	makePill := func(nd swarmcore.MentionNode, cx, cy float32) mentionPillLayout {
		lbl := truncateStr(nd.Name, 16)
		w := max(float32(108), min(float32(162), float32(len([]rune(lbl)))*7.4+44))
		return mentionPillLayout{
			node: nd,
			rect: ui.Rect{X: cx - w/2, Y: cy - pillH/2, W: w, H: pillH},
			cx:   cx,
			cy:   cy,
		}
	}

	if coord != nil {
		pl := makePill(*coord, 0, -ry)
		nodes = append(nodes, pl)
		byName[coord.Name] = pl
	}
	for i, nd := range others {
		var ang float64
		if len(others) == 1 {
			ang = math.Pi / 2
		} else {
			start := -0.22
			end := math.Pi + 0.22
			ang = start + (end-start)*float64(i)/float64(len(others)-1)
		}
		cx := rx * float32(math.Cos(ang))
		cy := ry * float32(math.Sin(ang))
		pl := makePill(nd, cx, cy)
		nodes = append(nodes, pl)
		byName[nd.Name] = pl
	}

	minX, maxX := float32(-120), float32(120)
	minY, maxY := float32(-100), float32(100)
	for _, nd := range nodes {
		minX = min(minX, nd.rect.X-12)
		maxX = max(maxX, nd.rect.X+nd.rect.W+12)
		minY = min(minY, nd.rect.Y-12)
		maxY = max(maxY, nd.rect.Y+nd.rect.H+12)
	}
	const pad float32 = 28
	sx, sy := -minX+pad, -minY+pad
	for i := range nodes {
		nodes[i].rect.X += sx
		nodes[i].rect.Y += sy
		nodes[i].cx += sx
		nodes[i].cy += sy
		byName[nodes[i].node.Name] = nodes[i]
	}

	edges := make([]mentionEdgeGeom, 0, len(g.Edges))
	for _, e := range g.Edges {
		src, okS := byName[e.From]
		dst, okD := byName[e.To]
		if !okS || !okD {
			continue
		}
		edges = append(edges, routeMentionEdge(e, src, dst))
	}

	return mentionsLayout{
		width:  maxX - minX + pad*2,
		height: maxY - minY + pad*2,
		nodes:  nodes,
		edges:  edges,
		byName: byName,
		labels: make(map[graphLabelKey]shapedGraphLabel, len(nodes)+len(edges)),
	}
}

func populateMentionsRenderCache(layout *mentionsLayout, snap swarmcore.Snapshot) {
	for i := range layout.nodes {
		pl := &layout.nodes[i]
		pl.borderPath = ui.Path{}
		addRoundedRectPath(&pl.borderPath, pl.rect, pl.rect.H/2)
		mem := resolveMemberOrDefault(snap, pl.node.Name, pl.node.Group)
		pl.memName = mem.Name
		pl.av = resolveAvatarState(mem)
	}
	for i := range layout.edges {
		eg := &layout.edges[i]
		eg.path = ui.Path{}
		eg.path.MoveTo(eg.p0x, eg.p0y)
		eg.path.CubeTo(eg.c1x, eg.c1y, eg.c2x, eg.c2y, eg.p3x, eg.p3y)
		if eg.edge.ViaAll {
			eg.path.Dash(0, 5, 4)
		}
		eg.arrow = buildArrowHeadPath(eg.c2x, eg.c2y, eg.p3x, eg.p3y, max(float32(6), eg.width+3))
		eg.countLabel = strconv.Itoa(eg.edge.Count)
	}
}

func routeMentionEdge(e swarmcore.MentionEdge, src, dst mentionPillLayout) mentionEdgeGeom {
	dx, dy := dst.cx-src.cx, dst.cy-src.cy
	dist := float32(math.Hypot(float64(dx), float64(dy)))
	if dist < 1 {
		dist = 1
	}
	nx, ny := -dy/dist, dx/dist
	bow := float32(16)
	if e.HasOppDir {
		bow = 28
	}
	if e.ViaAll {
		bow += 14
	}
	ctrlX := (src.cx+dst.cx)/2 + nx*bow
	ctrlY := (src.cy+dst.cy)/2 + ny*bow

	p0x, p0y := clipRayToRect(src.rect, src.cx, src.cy, ctrlX, ctrlY, 2)
	p3x, p3y := clipRayToRect(dst.rect, dst.cx, dst.cy, ctrlX, ctrlY, 4)

	c1x := p0x + (ctrlX-p0x)*0.66
	c1y := p0y + (ctrlY-p0y)*0.66
	c2x := p3x + (ctrlX-p3x)*0.66
	c2y := p3y + (ctrlY-p3y)*0.66

	midX := 0.125*p0x + 0.375*c1x + 0.375*c2x + 0.125*p3x
	midY := 0.125*p0y + 0.375*c1y + 0.375*c2y + 0.125*p3y

	w := min(float32(5.4), 1.2+float32(math.Log2(float64(e.Count)+1))*1.05)
	return mentionEdgeGeom{
		edge: e,
		p0x:  p0x, p0y: p0y,
		c1x: c1x, c1y: c1y,
		c2x: c2x, c2y: c2y,
		p3x: p3x, p3y: p3y,
		midX: midX, midY: midY,
		width: w,
	}
}

func clipRayToRect(r ui.Rect, cx, cy, tx, ty, margin float32) (float32, float32) {
	dx, dy := tx-cx, ty-cy
	hw, hh := r.W/2+margin, r.H/2+margin
	tMin := float32(1)
	if math.Abs(float64(dx)) > 0.001 {
		t := hw / float32(math.Abs(float64(dx)))
		if t < tMin {
			tMin = t
		}
	}
	if math.Abs(float64(dy)) > 0.001 {
		t := hh / float32(math.Abs(float64(dy)))
		if t < tMin {
			tMin = t
		}
	}
	return cx + dx*tMin, cy + dy*tMin
}

func (l mentionsLayout) hitTestNode(x, y float32) (string, bool) {
	for i := len(l.nodes) - 1; i >= 0; i-- {
		r := l.nodes[i].rect
		if x >= r.X && x <= r.X+r.W && y >= r.Y && y <= r.Y+r.H {
			return l.nodes[i].node.Name, true
		}
	}
	return "", false
}

func renderMentionsCanvas(t kit.Tokens, st *PanelState, actions Actions) {
	var scaleBits, offXBits, offYBits atomic.Uint32
	scaleBits.Store(math.Float32bits(1))
	var lastX, lastY float32
	var hasPtr bool

	toLayout := func(px, py float32) (float32, float32) {
		sc := math.Float32frombits(scaleBits.Load())
		if sc <= 0 {
			sc = 1
		}
		return (px - math.Float32frombits(offXBits.Load())) / sc,
			(py - math.Float32frombits(offYBits.Load())) / sc
	}

	type mentionsCacheKey struct {
		rev         uint64
		totalPosts  int
		memberCount int
		opts        swarmcore.GraphOptions
	}
	var (
		hasCache     bool
		cachedKey    mentionsCacheKey
		cachedLayout mentionsLayout
	)
	getMentionsLayout := func() *mentionsLayout {
		snap := st.Snapshot.Peek()
		opts := swarmcore.GraphOptions{
			MaxSeq:       st.GraphSeq.Peek(),
			HideInactive: st.GraphHideInactive.Peek(),
			ExpandAll:    st.GraphExpandAll.Peek(),
		}
		key := mentionsCacheKey{
			rev:         snap.Revision,
			totalPosts:  snap.TotalPosts,
			memberCount: len(snap.Members),
			opts:        opts,
		}
		if !hasCache || cachedKey != key {
			cachedLayout = computeMentionsLayout(swarmcore.BuildMentionsGraph(snap, opts))
			populateMentionsRenderCache(&cachedLayout, snap)
			cachedKey = key
			hasCache = true
		}
		return &cachedLayout
	}

	canvas := ui.Box().Role(ui.RoleRegion).Label("Swarm mentions graph").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Cursor(s.CursorPointer),
	)
	isPaused := bindWindowMotionPause(canvas)
	canvas.OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind == ui.PointerMove || ev.Kind == ui.PointerPress {
			lastX, lastY = ev.X, ev.Y
			hasPtr = true
			lx, ly := toLayout(ev.X, ev.Y)
			layout := getMentionsLayout()
			if hit, ok := layout.hitTestNode(lx, ly); ok {
				if st.GraphHoveredNode.Peek() != hit {
					st.GraphHoveredNode.Set(hit)
				}
			} else if st.GraphHoveredNode.Peek() != "" {
				st.GraphHoveredNode.Set("")
			}
		}
	})
	canvas.OnClick(func() {
		if !hasPtr {
			return
		}
		lx, ly := toLayout(lastX, lastY)
		layout := getMentionsLayout()
		if hit, ok := layout.hitTestNode(lx, ly); ok {
			selectWorkerAction(st, actions, hit)
		}
	})

	canvas.Draw(func(pa *ui.Painter, box ui.Rect) {
		layout := getMentionsLayout()
		hovered := st.GraphHoveredNode.Peek()
		sc := min(float32(1.05), min(box.W/max(layout.width, 1), box.H/max(layout.height, 1)))
		if sc <= 0 {
			sc = 1
		}
		offX := (box.W - layout.width*sc) / 2
		offY := (box.H - layout.height*sc) / 2
		scaleBits.Store(math.Float32bits(sc))
		offXBits.Store(math.Float32bits(offX))
		offYBits.Store(math.Float32bits(offY))

		paused := isPaused != nil && isPaused()
		m := ui.Matrix{A: sc, D: sc, X: box.X + offX, Y: box.Y + offY}
		pa.Transform(m, func() {
			paintMentionsScene(pa, t, layout, hovered, paused)
		})
	})

	ui.Watch(func() uint64 { return st.Snapshot.Get().Revision }, func(_, _ uint64) { canvas.Repaint() })
	ui.Watch(st.GraphSeq.Get, func(_, _ int) { canvas.Repaint() })
	ui.Watch(st.GraphHideInactive.Get, func(_, _ bool) { canvas.Repaint() })
	ui.Watch(st.GraphExpandAll.Get, func(_, _ bool) { canvas.Repaint() })
	ui.Watch(st.GraphHoveredNode.Get, func(_, _ string) { canvas.Repaint() })
}

func paintMentionsScene(pa *ui.Painter, t kit.Tokens, layout *mentionsLayout, hovered string, paused bool) {
	p := t.Palette
	subCol := kit.Color(p.TextSub)
	subBase := subCol.Alpha(0.55)
	subDim := subCol.Alpha(0.18)
	subDash := subCol.Alpha(0.45)
	warnCol := kit.Color(p.StatusWarning.Solid())
	accentCol := kit.Color(p.UIAccentFill().Solid())
	surfaceCol := kit.ChatSurface(p)
	outlineCol := kit.Color(p.Outline)
	greenCol := kit.Color(p.StatusGreen.Solid())
	mainCol := kit.Color(p.TextMain)

	for i := range layout.edges {
		eg := &layout.edges[i]
		isHi := eg.edge.JustSent || (hovered != "" && (eg.edge.From == hovered || eg.edge.To == hovered))
		col := subBase
		if hovered != "" && !isHi {
			col = subDim
		} else if eg.edge.JustSent {
			col = warnCol
		} else if isHi {
			col = accentCol
		}
		pa.StrokePath(&eg.path, eg.width, col)
		pa.FillPath(&eg.arrow, col)

		if eg.edge.Count > 1 || isHi {
			paintCachedCenteredLabel(pa, t, layout.labels, eg.countLabel, eg.midX, eg.midY-7, 36,
				kit.MicroFontMinSize, s.Medium, subCol)
		}
	}

	for i := range layout.nodes {
		pl := &layout.nodes[i]
		r := pl.rect
		rad := r.H / 2
		if pl.node.NoMentionPost {
			outer := ui.Rect{X: r.X - 4, Y: r.Y - 4, W: r.W + 8, H: r.H + 8}
			pa.StrokeDashed(outer, subDash, rad+4, 1)
		}
		pa.Fill(r, surfaceCol, rad)
		borderCol := outlineCol
		if pl.node.Name == hovered {
			borderCol = accentCol
		} else if pl.node.JustSent {
			borderCol = warnCol
		}
		pa.StrokePath(&pl.borderPath, 1.3, borderCol)

		paintAvatarResolved(pa, r.X+16, r.Y+r.H/2, 18, p, pl.memName, pl.av, false, paused)
		dotCol := subCol
		if pl.node.Group == swarmcore.GroupActive {
			dotCol = greenCol
		}
		pa.Fill(ui.Rect{X: r.X + 25, Y: r.Y + 6, W: 5, H: 5}, dotCol, 2.5)

		if entry, ok := shapeCachedGraphLabel(pa, t, layout.labels, pl.node.Name, max(r.W-40, 24),
			kit.MicroFontMinSize, s.Medium, true); ok {
			entry.draw(pa, r.X+33, r.Y+(r.H-entry.height)/2, mainCol)
		}
	}
}

// ExportMentionsSVG renders a standalone SVG snapshot of the Mentions graph.
func ExportMentionsSVG(g swarmcore.MentionsGraph, pal theme.DerivedPalette) string {
	layout := computeMentionsLayout(g)
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f">`,
		layout.width, layout.height, layout.width, layout.height)
	bg := pal.UIChatCanvas().Solid().Hex()
	fg := pal.TextMain.Solid().Hex()
	sub := pal.TextSub.Solid().Hex()
	surf := pal.UIChatSurface().Solid().Hex()
	outl := pal.Outline.Solid().Hex()
	fmt.Fprintf(&b, `<rect width="100%%" height="100%%" fill="%s"/>`, bg)
	for _, eg := range layout.edges {
		dash := ""
		if eg.edge.ViaAll {
			dash = ` stroke-dasharray="5 4"`
		}
		fmt.Fprintf(&b, `<path d="M %.1f %.1f C %.1f %.1f %.1f %.1f %.1f %.1f" fill="none" stroke="%s" stroke-width="%.1f"%s/>`,
			eg.p0x, eg.p0y, eg.c1x, eg.c1y, eg.c2x, eg.c2y, eg.p3x, eg.p3y, sub, eg.width, dash)
		if eg.edge.Count > 1 {
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="%s" font-size="11" text-anchor="middle">%d</text>`,
				eg.midX, eg.midY-4, sub, eg.edge.Count)
		}
	}
	for _, pl := range layout.nodes {
		r := pl.rect
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="%s" stroke="%s"/>`,
			r.X, r.Y, r.W, r.H, r.H/2, surf, outl)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="%s" font-size="12" text-anchor="middle" dominant-baseline="middle">%s</text>`,
			pl.cx, pl.cy, fg, html.EscapeString(pl.node.Name))
	}
	b.WriteString(`</svg>`)
	return b.String()
}

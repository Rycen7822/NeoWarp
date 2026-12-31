package swarm

import (
	"math"
	"strconv"
	"sync/atomic"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type hiveAxial struct{ q, r int }

type hiveHexHit struct {
	cellID        string
	cx, cy        float32
	radius        float32
	dots          []hiveDotHit
	hexPath       ui.Path
	progPath      ui.Path
	hasProg       bool
	titleLabel    string
	countLabel    string
	overflowLabel string
	coordState    memberAvatarState
	coordName     string
}

type hiveDotHit struct {
	name   string
	label  string
	cx, cy float32
	size   float32
	av     memberAvatarState
}

type hiveArcCache struct {
	path  ui.Path
	arrow ui.Path
}

type graphLabelKey struct {
	text     string
	maxW     int32
	fontSize int32
	weight   int
	mono     bool
}

type shapedGraphLabel struct {
	width  float32
	height float32
	draw   func(pa *ui.Painter, x, y float32, col s.Color)
}

type hiveLayout struct {
	width     float32
	height    float32
	cells     []hiveHexHit
	cellBy    map[string]hiveHexHit
	memberPos map[string][2]float32
	msgArcs   []hiveArcCache
	waitArcs  []hiveArcCache
	labels    map[graphLabelKey]shapedGraphLabel
}

func hiveAxialSlots(surrounding int) []hiveAxial {
	if surrounding <= 0 {
		return nil
	}
	switch surrounding {
	case 1:
		return []hiveAxial{{0, -1}}
	case 2:
		return []hiveAxial{{-1, 0}, {1, -1}}
	case 3:
		return []hiveAxial{{0, -1}, {-1, 1}, {1, 0}}
	case 4:
		return []hiveAxial{{-1, 0}, {1, -1}, {-1, 1}, {1, 0}}
	case 5:
		return []hiveAxial{{0, -1}, {1, -1}, {-1, 0}, {-1, 1}, {1, 0}}
	}
	out := make([]hiveAxial, 0, surrounding)
	dirs := [6]hiveAxial{{1, 0}, {0, 1}, {-1, 1}, {-1, 0}, {0, -1}, {1, -1}}
	for ring := 1; len(out) < surrounding; ring++ {
		q, r := 0, -ring
		for side := 0; side < 6 && len(out) < surrounding; side++ {
			for step := 0; step < ring && len(out) < surrounding; step++ {
				out = append(out, hiveAxial{q, r})
				q += dirs[side].q
				r += dirs[side].r
			}
		}
	}
	return out
}

func computeHiveLayout(g swarmcore.HiveGraph) hiveLayout {
	const hexR float32 = 88
	const gap float32 = 10
	sqrt3 := float32(math.Sqrt(3))
	ringDist := hexR*sqrt3 + gap
	surrounding := max(0, len(g.Cells)-1)
	slots := hiveAxialSlots(surrounding)

	raw := make([]hiveHexHit, 0, len(g.Cells))
	slotIdx := 0
	for i, c := range g.Cells {
		var cx, cy float32
		if i == 0 || c.IsCoordinator {
			cx, cy = 0, 0
		} else {
			ax := slots[slotIdx]
			slotIdx++
			cx = ringDist * (sqrt3 / 2) * float32(ax.q)
			cy = ringDist * (float32(ax.r) + float32(ax.q)/2)
		}
		h := hiveHexHit{cellID: c.ID, cx: cx, cy: cy, radius: hexR}
		if !c.IsCoordinator && len(c.Members) > 0 {
			h.dots = layoutHiveDots(cx, cy+10, c.Members, c.OverflowCount > 0)
		}
		raw = append(raw, h)
	}

	minX, maxX := float32(-hexR), float32(hexR)
	minY, maxY := float32(-hexR), float32(hexR)
	for _, h := range raw {
		minX = min(minX, h.cx-h.radius)
		maxX = max(maxX, h.cx+h.radius)
		minY = min(minY, h.cy-h.radius)
		maxY = max(maxY, h.cy+h.radius)
	}
	const pad float32 = 24
	shiftX := -minX + pad
	shiftY := -minY + pad
	byID := make(map[string]hiveHexHit, len(raw))
	memberPos := make(map[string][2]float32)
	for i := range raw {
		raw[i].cx += shiftX
		raw[i].cy += shiftY
		if raw[i].cellID == "coordinator" {
			memberPos["coordinator"] = [2]float32{raw[i].cx, raw[i].cy - 16}
		}
		for j := range raw[i].dots {
			raw[i].dots[j].cx += shiftX
			raw[i].dots[j].cy += shiftY
			memberPos[raw[i].dots[j].name] = [2]float32{raw[i].dots[j].cx, raw[i].dots[j].cy}
		}
		byID[raw[i].cellID] = raw[i]
	}
	return hiveLayout{
		width:     maxX - minX + pad*2,
		height:    maxY - minY + pad*2,
		cells:     raw,
		cellBy:    byID,
		memberPos: memberPos,
		labels:    make(map[graphLabelKey]shapedGraphLabel, len(raw)*4),
	}
}

func populateHiveRenderCache(layout *hiveLayout, snap swarmcore.Snapshot, g swarmcore.HiveGraph, t kit.Tokens) {
	for i, cell := range g.Cells {
		if i >= len(layout.cells) {
			break
		}
		h := &layout.cells[i]
		pts := flatTopHexVertices(h.cx, h.cy, h.radius)
		h.hexPath = ui.Path{}
		for k, pt := range pts {
			if k == 0 {
				h.hexPath.MoveTo(pt[0], pt[1])
			} else {
				h.hexPath.LineTo(pt[0], pt[1])
			}
		}
		h.hexPath.Close()
		h.hasProg = cell.Progress > 0
		if h.hasProg {
			h.progPath = buildHexProgressPath(pts, cell.Progress)
		}
		if cell.IsCoordinator {
			coord := resolveMemberOrDefault(snap, "coordinator", swarmcore.GroupCoordinator)
			h.coordName = coord.Name
			h.coordState = resolveAvatarState(coord)
			h.titleLabel = t.T(i18n.KeyChatSwarmCoordinator)
			h.countLabel = t.Tf(i18n.KeyChatSwarmDoneCountFmt, cell.Done, cell.Total)
			continue
		}
		h.titleLabel = truncateStr(cell.Title, 20)
		h.countLabel = strconv.Itoa(cell.Done) + "/" + strconv.Itoa(cell.Total)
		if cell.OverflowCount > 0 {
			h.overflowLabel = "+" + strconv.Itoa(cell.OverflowCount)
		}
		for j := range h.dots {
			if j >= len(cell.Members) {
				break
			}
			md := cell.Members[j]
			mem := resolveMemberOrDefault(snap, md.Name, md.Group)
			h.dots[j].label = truncateStr(md.Name, 9)
			h.dots[j].av = resolveAvatarState(mem)
		}
	}
	layout.msgArcs = make([]hiveArcCache, 0, len(g.MessageEdges))
	for idx, me := range g.MessageEdges {
		sx, sy, okS := layout.memberAnchor(me.FromMember, me.FromCellID)
		ex, ey, okE := layout.memberAnchor(me.ToMember, me.ToCellID)
		if okS && okE {
			if arc, ok := buildHiveCurvedArc(sx, sy, ex, ey, idx, false); ok {
				layout.msgArcs = append(layout.msgArcs, arc)
			}
		}
	}
	layout.waitArcs = make([]hiveArcCache, 0, len(g.WaitEdges))
	for idx, we := range g.WaitEdges {
		sx, sy, okS := layout.memberAnchor(we.FromMember, we.FromCellID)
		ex, ey, okE := layout.memberAnchor(we.ToMember, we.ToCellID)
		if okS && okE {
			if arc, ok := buildHiveCurvedArc(sx, sy, ex, ey, idx+1, true); ok {
				layout.waitArcs = append(layout.waitArcs, arc)
			}
		}
	}
}

func layoutHiveDots(cx, cy float32, members []swarmcore.HiveMemberDot, hasOverflow bool) []hiveDotHit {
	const dotSize float32 = 22
	const dy float32 = 38
	n := len(members)
	out := make([]hiveDotHit, 0, n)

	var topCount, botCount int
	var dx float32 = 48
	switch n {
	case 1, 2:
		topCount, botCount = n, 0
		dx = 52
	case 3:
		topCount, botCount = 2, 1
		dx = 52
	case 4:
		topCount, botCount = 2, 2
		dx = 50
	default:
		topCount = 3
		botCount = n - 3
		dx = 44
	}

	topY := cy
	if botCount > 0 {
		topY = cy - 12
	}
	for i := 0; i < topCount; i++ {
		off := (float32(i) - float32(topCount-1)/2) * dx
		out = append(out, hiveDotHit{name: members[i].Name, cx: cx + off, cy: topY, size: dotSize})
	}
	botShift := float32(0)
	if hasOverflow && botCount > 0 {
		botShift = -14
	}
	for i := 0; i < botCount; i++ {
		off := (float32(i)-float32(botCount-1)/2)*dx + botShift
		out = append(out, hiveDotHit{name: members[topCount+i].Name, cx: cx + off, cy: topY + dy, size: dotSize})
	}
	return out
}

func (l hiveLayout) hitTestMember(x, y float32) (string, bool) {
	for _, h := range l.cells {
		for _, d := range h.dots {
			half := d.size/2 + 6
			if x >= d.cx-half && x <= d.cx+half && y >= d.cy-half && y <= d.cy+half {
				return d.name, true
			}
		}
		if h.cellID == "coordinator" {
			dx, dy := x-h.cx, y-h.cy
			if dx*dx+dy*dy <= (h.radius*0.85)*(h.radius*0.85) {
				return "coordinator", true
			}
		}
	}
	return "", false
}

func (l hiveLayout) memberAnchor(member, cellID string) (float32, float32, bool) {
	if pos, ok := l.memberPos[member]; ok {
		return pos[0], pos[1], true
	}
	if h, ok := l.cellBy[cellID]; ok {
		return h.cx, h.cy, true
	}
	return 0, 0, false
}

type canvasTransform struct {
	scale atomic.Uint32
	offX  atomic.Uint32
	offY  atomic.Uint32
}

func (ct *canvasTransform) store(sc, ox, oy float32) {
	ct.scale.Store(math.Float32bits(sc))
	ct.offX.Store(math.Float32bits(ox))
	ct.offY.Store(math.Float32bits(oy))
}

func (ct *canvasTransform) toLayout(px, py float32) (float32, float32) {
	sc := math.Float32frombits(ct.scale.Load())
	if sc <= 0 {
		sc = 1
	}
	return (px - math.Float32frombits(ct.offX.Load())) / sc,
		(py - math.Float32frombits(ct.offY.Load())) / sc
}

func fitCanvasScale(boxW, boxH, contentW, contentH float32) float32 {
	sc := min(float32(1.05), min(boxW/max(contentW, 1), boxH/max(contentH, 1)))
	if sc <= 0 {
		return 1
	}
	return sc
}

func renderHiveCanvas(t kit.Tokens, st *PanelState, actions Actions) {
	p := t.Palette
	zp := kit.NewZoomPan(kit.ZoomPanConfig{})
	var xform canvasTransform
	var baseWBits, baseHBits, viewWBits, viewHBits atomic.Uint32
	var lastX, lastY float32
	var hasPtr bool

	canvasDims := func() (float32, float32, float32, float32) {
		return math.Float32frombits(baseWBits.Load()),
			math.Float32frombits(baseHBits.Load()),
			math.Float32frombits(viewWBits.Load()),
			math.Float32frombits(viewHBits.Load())
	}

	type hiveCacheKey struct {
		rev         uint64
		totalPosts  int
		memberCount int
		threadCount int
		seq         int
	}
	var (
		hasCache     bool
		cachedKey    hiveCacheKey
		cachedGraph  swarmcore.HiveGraph
		cachedLayout hiveLayout
	)
	getHive := func(snap swarmcore.Snapshot, seq int) (swarmcore.HiveGraph, hiveLayout) {
		key := hiveCacheKey{
			rev:         snap.Revision,
			totalPosts:  snap.TotalPosts,
			memberCount: len(snap.Members),
			threadCount: len(snap.Threads),
			seq:         seq,
		}
		if !hasCache || cachedKey != key {
			cachedGraph = swarmcore.BuildHiveGraph(snap, seq)
			cachedLayout = computeHiveLayout(cachedGraph)
			populateHiveRenderCache(&cachedLayout, snap, cachedGraph, t)
			cachedKey = key
			hasCache = true
		}
		return cachedGraph, cachedLayout
	}

	ui.Box().Style(
		s.Position(s.Relative),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Overflow(s.Clip),
	).Children(func() {
		canvas := ui.Box().Role(ui.RoleRegion).Label("Swarm hive graph").Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Cursor(s.CursorPointer),
		)
		isPaused := bindWindowMotionPause(canvas)
		canvas.OnScroll(func(ev ui.ScrollEvent) bool {
			bw, bh, vw, vh := canvasDims()
			return zp.HandleScroll(ev, bw, bh, vw, vh)
		})
		canvas.OnPinch(func(pinch ui.Pinch) {
			bw, bh, vw, vh := canvasDims()
			zp.HandlePinch(pinch, bw, bh, vw, vh)
		})
		canvas.OnPointer(func(ev ui.PointerEvent) {
			bw, bh, vw, vh := canvasDims()
			zp.HandlePointer(ev, bw, bh, vw, vh)
			if !zp.Dragging.Peek() && (ev.Kind == ui.PointerPress || ev.Kind == ui.PointerMove) {
				lastX, lastY = ev.X, ev.Y
				hasPtr = true
			}
		})
		canvas.OnClick(func() {
			if zp.ConsumeClickSuppression() || !hasPtr {
				return
			}
			snap := st.Snapshot.Peek()
			_, layout := getHive(snap, st.GraphSeq.Peek())
			lx, ly := xform.toLayout(lastX, lastY)
			if member, ok := layout.hitTestMember(lx, ly); ok {
				selectWorkerAction(st, actions, member)
			}
		})

		canvas.Draw(func(pa *ui.Painter, box ui.Rect) {
			snap := st.Snapshot.Peek()
			g, layout := getHive(snap, st.GraphSeq.Peek())
			v := zp.State.Peek()
			userSc := v.Scale
			if userSc <= 0 {
				userSc = 1
			}
			baseSc := fitCanvasScale(box.W, box.H, layout.width, layout.height)
			sc := baseSc * userSc
			offX := (box.W-layout.width*sc)/2 + v.X
			offY := (box.H-layout.height*sc)/2 + v.Y
			xform.store(sc, offX, offY)
			baseWBits.Store(math.Float32bits(layout.width * baseSc))
			baseHBits.Store(math.Float32bits(layout.height * baseSc))
			viewWBits.Store(math.Float32bits(box.W))
			viewHBits.Store(math.Float32bits(box.H))

			m := ui.Matrix{A: sc, D: sc, X: box.X + offX, Y: box.Y + offY}
			pa.Transform(m, func() {
				paintHiveScene(pa, t, g, &layout, isPaused())
			})
		})

		type hiveWatchKey struct {
			rev uint64
			seq int
			zp  kit.ZoomPanValue
		}
		ui.Watch(func() hiveWatchKey {
			return hiveWatchKey{
				rev: st.Snapshot.Get().Revision,
				seq: st.GraphSeq.Get(),
				zp:  zp.State.Get(),
			}
		}, func(_, _ hiveWatchKey) { canvas.Repaint() })

		ui.Row().Style(
			s.Position(s.Absolute),
			s.Top(8),
			s.Right(12),
			s.Align(s.Center),
			s.Gap(2),
			s.Padding(2, 4),
			s.Radius(kit.RadiusSM),
			s.Background(kit.ChatCanvas(p).Alpha(0.78)),
		).Children(func() {
			renderHiveZoomBtn(t, "Zoom out", icons.Minus, func() {
				bw, bh, vw, vh := canvasDims()
				zp.ZoomAt(0.8, vw/2, vh/2, bw, bh, vw, vh)
			})
			renderHiveZoomBtn(t, "Zoom in", icons.Plus, func() {
				bw, bh, vw, vh := canvasDims()
				zp.ZoomAt(1.25, vw/2, vh/2, bw, bh, vw, vh)
			})
			renderHiveZoomBtn(t, "Fit graph", icons.ExpandAll, func() {
				zp.Reset()
			})
		})
	})
}

func renderHiveZoomBtn(t kit.Tokens, label, iconName string, onClick func()) {
	p := t.Palette
	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Width(24),
		s.Height(24),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.TextColor(kit.Color(p.TextSub)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.ChatSurfaceHover(p)), s.TextColor(kit.Color(p.TextMain))),
	).Children(func() {
		icons.Render(iconName, 13)
	})
}

func paintHiveScene(pa *ui.Painter, t kit.Tokens, g swarmcore.HiveGraph, layout *hiveLayout, paused bool) {
	p := t.Palette
	surfaceCol := kit.ChatSurface(p)
	outlineCol := kit.Color(p.Outline)
	warnCol := kit.Color(p.StatusWarning.Solid())
	greenCol := kit.Color(p.StatusGreen.Solid())
	mainCol := kit.Color(p.TextMain)
	subCol := kit.Color(p.TextSub)
	compactSize := kit.CompactFontSize(t.UIFont)

	for i, cell := range g.Cells {
		if i >= len(layout.cells) {
			break
		}
		h := &layout.cells[i]
		pa.FillPath(&h.hexPath, surfaceCol)
		baseBorder := outlineCol
		if cell.JustSent {
			baseBorder = warnCol
		}
		pa.StrokePath(&h.hexPath, 1.4, baseBorder)

		if h.hasProg {
			pa.StrokePath(&h.progPath, 2.2, greenCol)
		}

		if cell.IsCoordinator {
			paintAvatarResolved(pa, h.cx, h.cy-16, 40, p, h.coordName, h.coordState, false, paused)
			paintCachedCenteredLabel(pa, t, layout.labels, h.titleLabel, h.cx, h.cy+16, h.radius*1.4,
				compactSize, s.Semibold, mainCol)
			paintCachedCenteredLabel(pa, t, layout.labels, h.countLabel, h.cx, h.cy+34, h.radius*1.4,
				kit.MicroFontMinSize, s.Regular, subCol)
			continue
		}

		paintCachedCenteredLabel(pa, t, layout.labels, h.titleLabel, h.cx, h.cy-h.radius*0.62, h.radius*1.3,
			kit.MicroFontMinSize, s.Semibold, mainCol)
		paintCachedCenteredLabel(pa, t, layout.labels, h.countLabel, h.cx, h.cy-h.radius*0.40, h.radius*1.2,
			kit.MicroFontMinSize, s.Regular, subCol)

		for j := range h.dots {
			dot := &h.dots[j]
			paintAvatarResolved(pa, dot.cx, dot.cy, dot.size, p, dot.name, dot.av, false, paused)
			paintCachedCenteredLabel(pa, t, layout.labels, dot.label, dot.cx, dot.cy+dot.size/2+7, 44,
				9.5, s.Regular, subCol)
		}
		if h.overflowLabel != "" {
			overflowX := h.cx + h.radius*0.44
			overflowY := h.cy + 34
			if len(h.dots) == 3 {
				overflowX = h.cx + h.radius*0.34
				overflowY = h.cy + 36
			}
			paintCachedCenteredLabel(pa, t, layout.labels, h.overflowLabel, overflowX, overflowY, 38,
				kit.MicroFontMinSize, s.Medium, subCol)
		}
	}

	msgCol := warnCol.Alpha(0.88)
	for i := range layout.msgArcs {
		pa.StrokePath(&layout.msgArcs[i].path, 1.6, msgCol)
		pa.FillPath(&layout.msgArcs[i].arrow, msgCol)
	}

	for i := range layout.waitArcs {
		pa.StrokePath(&layout.waitArcs[i].path, 1.6, warnCol)
		pa.FillPath(&layout.waitArcs[i].arrow, warnCol)
	}
}

func buildHiveCurvedArc(sx, sy, ex, ey float32, idx int, dashed bool) (hiveArcCache, bool) {
	dx, dy := ex-sx, ey-sy
	dist := float32(math.Hypot(float64(dx), float64(dy)))
	if dist < 24 {
		return hiveArcCache{}, false
	}
	ux, uy := dx/dist, dy/dist
	startPad := float32(18)
	endPad := float32(16)
	x0, y0 := sx+ux*startPad, sy+uy*startPad
	x1, y1 := ex-ux*endPad, ey-uy*endPad

	mx, my := (x0+x1)/2, (y0+y1)/2
	px, py := -uy, ux
	bend := min(float32(34), dist*0.18)
	if idx%2 == 1 {
		bend = -bend
	}
	cx, cy := mx+px*bend, my+py*bend

	var arc hiveArcCache
	arc.path.MoveTo(x0, y0)
	arc.path.QuadTo(cx, cy, x1, y1)
	if dashed {
		arc.path.Dash(0, 5, 4)
	}
	arc.arrow = buildArrowHeadPath(cx, cy, x1, y1, 6.5)
	return arc, true
}

func flatTopHexVertices(cx, cy, r float32) [6][2]float32 {
	var pts [6][2]float32
	for i := 0; i < 6; i++ {
		ang := float64(i)*math.Pi/3.0 - math.Pi/3.0
		pts[i] = [2]float32{cx + r*float32(math.Cos(ang)), cy + r*float32(math.Sin(ang))}
	}
	return pts
}

func buildHexProgressPath(pts [6][2]float32, progress float32) ui.Path {
	var path ui.Path
	prog := max(float32(0), min(float32(1), progress))
	if prog <= 0 {
		return path
	}
	totalSegs := float32(6) * prog
	path.MoveTo(pts[0][0], pts[0][1])
	for i := 0; i < 6 && totalSegs > 0; i++ {
		next := pts[(i+1)%6]
		if totalSegs >= 1 {
			path.LineTo(next[0], next[1])
			totalSegs -= 1
		} else {
			px := pts[i][0] + (next[0]-pts[i][0])*totalSegs
			py := pts[i][1] + (next[1]-pts[i][1])*totalSegs
			path.LineTo(px, py)
			totalSegs = 0
		}
	}
	return path
}

func shapeCachedGraphLabel(
	pa *ui.Painter,
	t kit.Tokens,
	cache map[graphLabelKey]shapedGraphLabel,
	lbl string,
	maxW, fontSize float32,
	weight s.Weight,
	mono bool,
) (shapedGraphLabel, bool) {
	w := max(maxW, 24)
	key := graphLabelKey{
		text:     lbl,
		maxW:     int32(math.Round(float64(w * 2))),
		fontSize: int32(math.Round(float64(fontSize * 4))),
		weight:   int(weight),
		mono:     mono,
	}
	if cache != nil {
		if entry, ok := cache[key]; ok {
			return entry, true
		}
	}
	fontAttr := kit.ApplyUIFont(t.UIFont)
	if mono {
		fontAttr = kit.ApplyTerminalFont(t.TerminalFont)
	}
	st := s.Of(
		fontAttr,
		s.FontSize(fontSize),
		s.FontWeight(weight),
		s.SingleLine(true),
		s.Ellipsis("…"),
	)
	tl := pa.ShapeText(lbl, st, w)
	if tl == nil {
		return shapedGraphLabel{}, false
	}
	entry := shapedGraphLabel{
		width:  tl.Width,
		height: tl.Height,
		draw: func(p *ui.Painter, x, y float32, col s.Color) {
			p.Text(tl, x, y, col)
		},
	}
	if cache != nil {
		cache[key] = entry
	}
	return entry, true
}

func paintCachedCenteredLabel(
	pa *ui.Painter,
	t kit.Tokens,
	cache map[graphLabelKey]shapedGraphLabel,
	lbl string,
	cx, cy, maxW, fontSize float32,
	weight s.Weight,
	col s.Color,
) {
	entry, ok := shapeCachedGraphLabel(pa, t, cache, lbl, maxW, fontSize, weight, false)
	if !ok {
		return
	}
	entry.draw(pa, cx-entry.width/2, cy-entry.height/2, col)
}

func buildArrowHeadPath(fx, fy, tx, ty, size float32) ui.Path {
	var tri ui.Path
	dx, dy := tx-fx, ty-fy
	dist := float32(math.Hypot(float64(dx), float64(dy)))
	if dist < 0.001 {
		return tri
	}
	ux, uy := dx/dist, dy/dist
	px, py := -uy, ux
	baseX, baseY := tx-ux*size, ty-uy*size
	half := size * 0.48
	tri.MoveTo(tx, ty)
	tri.LineTo(baseX+px*half, baseY+py*half)
	tri.LineTo(baseX-px*half, baseY-py*half)
	tri.Close()
	return tri
}

func truncateStr(text string, maxRunes int) string {
	r := []rune(text)
	if len(r) <= maxRunes || maxRunes <= 1 {
		return text
	}
	return string(r[:maxRunes-1]) + "…"
}

package swarm

import (
	"fmt"
	"math"
	"sync/atomic"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type hiveHexHit struct {
	cellID string
	cx, cy float32
	radius float32
	dots   []hiveDotHit
}

type hiveDotHit struct {
	name   string
	cx, cy float32
	size   float32
}

type hiveLayout struct {
	width  float32
	height float32
	cells  []hiveHexHit
	cellBy map[string]hiveHexHit
}

func computeHiveLayout(g swarmcore.HiveGraph) hiveLayout {
	const hexR float32 = 88
	const gap float32 = 10
	ring1Dist := hexR*float32(math.Sqrt(3)) + gap
	ring1Angles := []float64{-90, 150, 30, -30, -150, 90}

	raw := make([]hiveHexHit, 0, len(g.Cells))
	for i, c := range g.Cells {
		var cx, cy float32
		if i == 0 || c.IsCoordinator {
			cx, cy = 0, 0
		} else {
			idx := i - 1
			if idx < len(ring1Angles) {
				rad := ring1Angles[idx] * math.Pi / 180
				cx = ring1Dist * float32(math.Cos(rad))
				cy = ring1Dist * float32(math.Sin(rad))
			} else {
				ring2Idx := idx - len(ring1Angles)
				ang := float64(ring2Idx)*(360.0/12.0)*math.Pi/180 - math.Pi/2
				cx = ring1Dist * 2 * float32(math.Cos(ang))
				cy = ring1Dist * 2 * float32(math.Sin(ang))
			}
		}
		h := hiveHexHit{cellID: c.ID, cx: cx, cy: cy, radius: hexR}
		if !c.IsCoordinator && len(c.Members) > 0 {
			h.dots = layoutHiveDots(cx, cy+12, c.Members, c.OverflowCount > 0)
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
	for i := range raw {
		raw[i].cx += shiftX
		raw[i].cy += shiftY
		for j := range raw[i].dots {
			raw[i].dots[j].cx += shiftX
			raw[i].dots[j].cy += shiftY
		}
		byID[raw[i].cellID] = raw[i]
	}
	return hiveLayout{
		width:  maxX - minX + pad*2,
		height: maxY - minY + pad*2,
		cells:  raw,
		cellBy: byID,
	}
}

func layoutHiveDots(cx, cy float32, members []swarmcore.HiveMemberDot, hasOverflow bool) []hiveDotHit {
	const dotSize float32 = 22
	const dx float32 = 48
	const dy float32 = 38
	n := len(members)
	out := make([]hiveDotHit, 0, n)
	topCount := min(n, 3)
	botCount := n - topCount
	topY := cy
	if botCount > 0 {
		topY = cy - 13
	}
	for i := 0; i < topCount; i++ {
		off := (float32(i) - float32(topCount-1)/2) * dx
		out = append(out, hiveDotHit{name: members[i].Name, cx: cx + off, cy: topY, size: dotSize})
	}
	botShift := float32(0)
	if hasOverflow && botCount > 0 {
		botShift = -16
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

func renderHiveCanvas(t kit.Tokens, st *PanelState, actions Actions) {
	zp := kit.NewZoomPan(kit.ZoomPanConfig{})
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

	canvas := ui.Box().Role(ui.RoleRegion).Label("Swarm hive graph").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Cursor(s.CursorPointer),
	)
	canvas.OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind == ui.PointerPress || ev.Kind == ui.PointerMove {
			lastX, lastY = ev.X, ev.Y
			hasPtr = true
		}
	})
	canvas.OnClick(func() {
		if zp.ConsumeClickSuppression() || !hasPtr {
			return
		}
		snap := st.Snapshot.Peek()
		g := swarmcore.BuildHiveGraph(snap, st.GraphSeq.Peek())
		layout := computeHiveLayout(g)
		lx, ly := toLayout(lastX, lastY)
		if member, ok := layout.hitTestMember(lx, ly); ok {
			selectWorkerAction(st, actions, member)
		}
	})

	canvas.Draw(func(pa *ui.Painter, box ui.Rect) {
		snap := st.Snapshot.Peek()
		g := swarmcore.BuildHiveGraph(snap, st.GraphSeq.Peek())
		layout := computeHiveLayout(g)
		v := zp.State.Peek()
		userSc := v.Scale
		if userSc <= 0 {
			userSc = 1
		}
		baseSc := min(float32(1.05), min(box.W/max(layout.width, 1), box.H/max(layout.height, 1)))
		if baseSc <= 0 {
			baseSc = 1
		}
		sc := baseSc * userSc
		offX := (box.W-layout.width*sc)/2 + v.X
		offY := (box.H-layout.height*sc)/2 + v.Y
		scaleBits.Store(math.Float32bits(sc))
		offXBits.Store(math.Float32bits(offX))
		offYBits.Store(math.Float32bits(offY))

		m := ui.Matrix{A: sc, D: sc, X: box.X + offX, Y: box.Y + offY}
		pa.Transform(m, func() {
			paintHiveScene(pa, t, g, layout)
		})
	})

	ui.Watch(func() uint64 { return st.Snapshot.Get().Revision }, func(_, _ uint64) { canvas.Repaint() })
	ui.Watch(st.GraphSeq.Get, func(_, _ int) { canvas.Repaint() })
	ui.Watch(zp.State.Get, func(_, _ kit.ZoomPanValue) { canvas.Repaint() })
}

func paintHiveScene(pa *ui.Painter, t kit.Tokens, g swarmcore.HiveGraph, layout hiveLayout) {
	p := t.Palette
	for i, cell := range g.Cells {
		if i >= len(layout.cells) {
			break
		}
		h := layout.cells[i]
		pts := flatTopHexVertices(h.cx, h.cy, h.radius)

		var hexPath ui.Path
		for k, pt := range pts {
			if k == 0 {
				hexPath.MoveTo(pt[0], pt[1])
			} else {
				hexPath.LineTo(pt[0], pt[1])
			}
		}
		hexPath.Close()
		pa.FillPath(&hexPath, kit.Color(p.Surface1))
		baseBorder := kit.Color(p.Outline)
		if cell.JustSent {
			baseBorder = kit.Color(p.StatusWarning.Solid())
		}
		pa.StrokePath(&hexPath, 1.4, baseBorder)

		if cell.Progress > 0 {
			paintHexProgressStroke(pa, pts, cell.Progress, kit.Color(p.StatusGreen.Solid()), 2.2)
		}

		if cell.IsCoordinator {
			PaintAvatar(pa, h.cx, h.cy-16, 40, p, "coordinator", swarmcore.GroupCoordinator, false)
			paintCenteredLabel(pa, t, t.T(i18n.KeyChatSwarmCoordinator), h.cx, h.cy+16, h.radius*1.4,
				kit.CompactFontSize(t.UIFont), s.FontWeight(s.Semibold), kit.Color(p.TextMain))
			sub := t.Tf(i18n.KeyChatSwarmDoneCountFmt, cell.Done, cell.Total)
			paintCenteredLabel(pa, t, sub, h.cx, h.cy+34, h.radius*1.4,
				kit.MicroFontMinSize, s.FontWeight(s.Regular), kit.Color(p.TextSub))
			continue
		}

		paintCenteredLabel(pa, t, truncateStr(cell.Title, 20), h.cx, h.cy-h.radius*0.62, h.radius*1.3,
			kit.MicroFontMinSize, s.FontWeight(s.Semibold), kit.Color(p.TextMain))
		paintCenteredLabel(pa, t, fmt.Sprintf("%d/%d", cell.Done, cell.Total), h.cx, h.cy-h.radius*0.40, h.radius*1.2,
			kit.MicroFontMinSize, s.FontWeight(s.Regular), kit.Color(p.TextSub))

		for j, dot := range h.dots {
			if j >= len(cell.Members) {
				break
			}
			md := cell.Members[j]
			PaintAvatar(pa, dot.cx, dot.cy, dot.size, p, md.Name, md.Group, false)
			paintCenteredLabel(pa, t, truncateStr(md.Name, 9), dot.cx, dot.cy+dot.size/2+7, 44,
				9.5, s.FontWeight(s.Regular), kit.Color(p.TextSub))
		}
		if cell.OverflowCount > 0 {
			paintCenteredLabel(pa, t, fmt.Sprintf("+%d", cell.OverflowCount), h.cx+h.radius*0.46, h.cy+34, 34,
				kit.MicroFontMinSize, s.FontWeight(s.Medium), kit.Color(p.TextSub))
		}
	}

	warnCol := kit.Color(p.StatusWarning.Solid())
	for _, we := range g.WaitEdges {
		fromH, okF := layout.cellBy[we.FromCellID]
		toH, okT := layout.cellBy[we.ToCellID]
		if !okF || !okT {
			continue
		}
		dx, dy := toH.cx-fromH.cx, toH.cy-fromH.cy
		dist := float32(math.Hypot(float64(dx), float64(dy)))
		if dist < 1 {
			continue
		}
		ux, uy := dx/dist, dy/dist
		sx, sy := fromH.cx+ux*(fromH.radius*0.86), fromH.cy+uy*(fromH.radius*0.86)
		ex, ey := toH.cx-ux*(toH.radius*0.92), toH.cy-uy*(toH.radius*0.92)
		var ep ui.Path
		ep.MoveTo(sx, sy)
		ep.LineTo(ex, ey)
		ep.Dash(0, 5, 4)
		pa.StrokePath(&ep, 1.8, warnCol)
		paintArrowHead(pa, sx, sy, ex, ey, 7, warnCol)
	}
}

func flatTopHexVertices(cx, cy, r float32) [6][2]float32 {
	var pts [6][2]float32
	for i := 0; i < 6; i++ {
		ang := float64(i)*math.Pi/3.0 - math.Pi/3.0
		pts[i] = [2]float32{cx + r*float32(math.Cos(ang)), cy + r*float32(math.Sin(ang))}
	}
	return pts
}

func paintHexProgressStroke(pa *ui.Painter, pts [6][2]float32, progress float32, col s.Color, width float32) {
	prog := max(float32(0), min(float32(1), progress))
	if prog <= 0 {
		return
	}
	totalSegs := float32(6) * prog
	var path ui.Path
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
	pa.StrokePath(&path, width, col)
}

func paintCenteredLabel(
	pa *ui.Painter,
	t kit.Tokens,
	text string,
	cx, cy, maxW, fontSize float32,
	weightAttr s.Attr,
	col s.Color,
) {
	st := s.Of(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(fontSize),
		weightAttr,
		s.SingleLine(true),
		s.Ellipsis("…"),
	)
	tl := pa.ShapeText(text, st, max(maxW, 24))
	if tl == nil {
		return
	}
	pa.Text(tl, cx-tl.Width/2, cy-tl.Height/2, col)
}

func paintArrowHead(pa *ui.Painter, fx, fy, tx, ty, size float32, col s.Color) {
	dx, dy := tx-fx, ty-fy
	dist := float32(math.Hypot(float64(dx), float64(dy)))
	if dist < 0.001 {
		return
	}
	ux, uy := dx/dist, dy/dist
	px, py := -uy, ux
	baseX, baseY := tx-ux*size, ty-uy*size
	half := size * 0.48
	var tri ui.Path
	tri.MoveTo(tx, ty)
	tri.LineTo(baseX+px*half, baseY+py*half)
	tri.LineTo(baseX-px*half, baseY-py*half)
	tri.Close()
	pa.FillPath(&tri, col)
}

func truncateStr(text string, maxRunes int) string {
	r := []rune(text)
	if len(r) <= maxRunes || maxRunes <= 1 {
		return text
	}
	return string(r[:maxRunes-1]) + "…"
}

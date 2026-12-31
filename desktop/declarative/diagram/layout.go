package diagram

import (
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/desktop/theme"
)

const (
	layoutOuterPad       float32 = 28
	layoutNodeGap        float32 = 28
	layoutGroupGap       float32 = 56
	layoutLayerGapTB     float32 = 72
	layoutLayerGapLR     float32 = 88
	layoutGroupPadX      float32 = 16
	layoutGroupPadTop    float32 = 34
	layoutGroupPadBottom float32 = 14
	layoutBypassBase     float32 = 34
	layoutBypassStep     float32 = 36
	layoutArrowLen       float32 = 9
	layoutArrowHalfW     float32 = 4.2
	layoutLabelFontSize  float32 = 13
	layoutSubFontSize    float32 = 11
	layoutEdgeFontSize   float32 = 11
	barycenterPasses             = 3
)

type Point struct {
	X float32
	Y float32
}

type Rect struct {
	X float32
	Y float32
	W float32
	H float32
}

type CubicSegment struct {
	P0 Point
	C1 Point
	C2 Point
	P3 Point
}

type NodeLayout struct {
	ID           string
	Label        string
	Subtitle     string
	Badge        string
	Group        string
	Shape        NodeShape
	Tone         NodeTone
	Layer        int
	Order        int
	Rect         Rect
	Colors       ToneColors
	LabelLines   []string
	SubtitleLine string
}

type GroupLayout struct {
	ID         string
	Label      string
	Tone       NodeTone
	Rect       Rect
	HeaderRect Rect
	Colors     ToneColors
}

type EdgeLayout struct {
	Index      int
	From       string
	To         string
	Label      string
	Style      EdgeStyle
	Tone       NodeTone
	Active     bool
	IsBackEdge bool
	IsSelfLoop bool
	Segments   []CubicSegment
	Arrow      [3]Point
	LabelPos   Point
	LabelRect  Rect
	Color      theme.RGBA
}

type DiagramLayout struct {
	ID           string
	Title        string
	Subtitle     string
	Direction    Direction
	Width        float32
	Height       float32
	Nodes        []NodeLayout
	Edges        []EdgeLayout
	Groups       []GroupLayout
	SkippedEdges int
	Colors       DiagramColors
	nodeIndex    map[string]int
}

func (l DiagramLayout) HitTestNode(x, y float32) (NodeLayout, bool) {
	for i := len(l.Nodes) - 1; i >= 0; i-- {
		n := l.Nodes[i]
		if pointInNodeShape(n.Rect, n.Shape, x, y) {
			return n, true
		}
	}
	return NodeLayout{}, false
}

func (l DiagramLayout) NodeByID(id string) (NodeLayout, bool) {
	if l.nodeIndex != nil {
		if idx, ok := l.nodeIndex[id]; ok && idx >= 0 && idx < len(l.Nodes) {
			return l.Nodes[idx], true
		}
	}
	for _, n := range l.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return NodeLayout{}, false
}

type activeEdge struct {
	origIdx    int
	fromIdx    int
	toIdx      int
	spec       EdgeSpec
	isBack     bool
	isSelfLoop bool
}

// ComputeLayout runs deterministic Sugiyama layered layout on spec using theme palette pal.
func ComputeLayout(spec DiagramSpec, pal theme.DerivedPalette) (DiagramLayout, error) {
	if err := spec.Validate(); err != nil {
		return DiagramLayout{}, err
	}
	pal = resolvePalette(pal)
	dir := ParseDirection(string(spec.Direction))
	colors := ResolveDiagramColors(pal)

	nCount := len(spec.Nodes)
	nodeIndex := make(map[string]int, nCount)
	groupSpecByID := make(map[string]GroupSpec, len(spec.Groups))
	groupOrder := make(map[string]int, len(spec.Groups))
	for i, g := range spec.Groups {
		gid := strings.TrimSpace(g.ID)
		g.ID = gid
		g.Tone = ParseNodeTone(string(g.Tone))
		if strings.TrimSpace(g.Label) == "" {
			g.Label = gid
		}
		groupSpecByID[gid] = g
		groupOrder[gid] = i
	}

	nodes := make([]NodeLayout, nCount)
	for i, ns := range spec.Nodes {
		id := strings.TrimSpace(ns.ID)
		nodeIndex[id] = i
		label := strings.TrimSpace(ns.Label)
		if label == "" {
			label = id
		}
		gid := strings.TrimSpace(ns.Group)
		if _, ok := groupSpecByID[gid]; !ok {
			gid = ""
		}
		shape := ParseNodeShape(string(ns.Shape))
		tone := ParseNodeTone(string(ns.Tone))
		badge := strings.TrimSpace(ns.Badge)
		w, h, lines, sub := measureNodeBox(label, strings.TrimSpace(ns.Subtitle), badge, shape)
		nodes[i] = NodeLayout{
			ID:           id,
			Label:        label,
			Subtitle:     strings.TrimSpace(ns.Subtitle),
			Badge:        badge,
			Group:        gid,
			Shape:        shape,
			Tone:         tone,
			Rect:         Rect{W: w, H: h},
			Colors:       ResolveToneColors(pal, tone),
			LabelLines:   lines,
			SubtitleLine: sub,
		}
	}

	activeEdges := make([]activeEdge, 0, len(spec.Edges))
	skipped := 0
	for i, es := range spec.Edges {
		fromID := strings.TrimSpace(es.From)
		toID := strings.TrimSpace(es.To)
		u, okU := nodeIndex[fromID]
		v, okV := nodeIndex[toID]
		if !okU || !okV {
			skipped++
			continue
		}
		es.From = fromID
		es.To = toID
		es.Label = strings.TrimSpace(es.Label)
		es.Style = ParseEdgeStyle(string(es.Style))
		es.Tone = ParseNodeTone(string(es.Tone))
		activeEdges = append(activeEdges, activeEdge{
			origIdx:    i,
			fromIdx:    u,
			toIdx:      v,
			spec:       es,
			isSelfLoop: u == v,
		})
	}

	markBackEdgesDFS(nCount, activeEdges)
	ranks := assignLongestPathRanks(nCount, activeEdges)
	maxRank := 0
	for i, r := range ranks {
		nodes[i].Layer = r
		if r > maxRank {
			maxRank = r
		}
	}

	layers := buildInitialLayers(nCount, maxRank, ranks, nodes, groupOrder)
	reduceCrossingsBarycenter(layers, nodes, activeEdges, groupOrder)

	for r, layer := range layers {
		for ord, idx := range layer {
			nodes[idx].Layer = r
			nodes[idx].Order = ord
		}
	}

	groups := assignCoordinatesAndGroups(dir, layers, nodes, activeEdges, spec.Groups, groupSpecByID, pal)
	edgeLayouts := routeEdges(dir, nodes, groups, activeEdges, colors, pal)

	width, height := normalizeLayoutBounds(nodes, groups, edgeLayouts)

	return DiagramLayout{
		ID:           spec.ID,
		Title:        strings.TrimSpace(spec.Title),
		Subtitle:     strings.TrimSpace(spec.Subtitle),
		Direction:    dir,
		Width:        width,
		Height:       height,
		Nodes:        nodes,
		Edges:        edgeLayouts,
		Groups:       groups,
		SkippedEdges: skipped,
		Colors:       colors,
		nodeIndex:    nodeIndex,
	}, nil
}

func markBackEdgesDFS(nCount int, edges []activeEdge) {
	adj := make([][]int, nCount)
	for i := range edges {
		if edges[i].isSelfLoop {
			continue
		}
		adj[edges[i].fromIdx] = append(adj[edges[i].fromIdx], i)
	}
	state := make([]uint8, nCount)
	var dfs func(u int)
	dfs = func(u int) {
		state[u] = 1
		for _, ei := range adj[u] {
			v := edges[ei].toIdx
			switch state[v] {
			case 1:
				edges[ei].isBack = true
			case 0:
				dfs(v)
			}
		}
		state[u] = 2
	}
	for u := 0; u < nCount; u++ {
		if state[u] == 0 {
			dfs(u)
		}
	}
}

func assignLongestPathRanks(nCount int, edges []activeEdge) []int {
	out := make([][]int, nCount)
	inDeg := make([]int, nCount)
	for i := range edges {
		if edges[i].isSelfLoop || edges[i].isBack {
			continue
		}
		u, v := edges[i].fromIdx, edges[i].toIdx
		out[u] = append(out[u], v)
		inDeg[v]++
	}
	queue := make([]int, 0, nCount)
	for u := 0; u < nCount; u++ {
		if inDeg[u] == 0 {
			queue = append(queue, u)
		}
	}
	ranks := make([]int, nCount)
	for head := 0; head < len(queue); head++ {
		u := queue[head]
		for _, v := range out[u] {
			if ranks[u]+1 > ranks[v] {
				ranks[v] = ranks[u] + 1
			}
			inDeg[v]--
			if inDeg[v] == 0 {
				queue = append(queue, v)
			}
		}
	}
	return ranks
}

func buildInitialLayers(
	nCount, maxRank int,
	ranks []int,
	nodes []NodeLayout,
	groupOrder map[string]int,
) [][]int {
	layers := make([][]int, maxRank+1)
	for i := 0; i < nCount; i++ {
		layers[ranks[i]] = append(layers[ranks[i]], i)
	}
	for r := range layers {
		layers[r] = clusterLayerByGroup(layers[r], nodes, nil, groupOrder)
	}
	return layers
}

func reduceCrossingsBarycenter(
	layers [][]int,
	nodes []NodeLayout,
	edges []activeEdge,
	groupOrder map[string]int,
) {
	if len(layers) <= 1 {
		return
	}
	nCount := len(nodes)
	preds := make([][]int, nCount)
	succs := make([][]int, nCount)
	for i := range edges {
		if edges[i].isSelfLoop {
			continue
		}
		u, v := edges[i].fromIdx, edges[i].toIdx
		if edges[i].isBack {
			u, v = v, u
		}
		if nodes[v].Layer > nodes[u].Layer {
			preds[v] = append(preds[v], u)
			succs[u] = append(succs[u], v)
		}
	}

	pos := make([]float64, nCount)
	weights := make([]float64, nCount)
	updatePos := func() {
		for _, layer := range layers {
			for idx, u := range layer {
				pos[u] = float64(idx)
			}
		}
	}
	updatePos()

	for pass := 0; pass < barycenterPasses; pass++ {
		for r := 1; r < len(layers); r++ {
			for _, u := range layers[r] {
				weights[u] = barycenterWeight(preds[u], pos, pos[u])
			}
			layers[r] = clusterLayerByGroup(layers[r], nodes, weights, groupOrder)
			updatePos()
		}
		for r := len(layers) - 2; r >= 0; r-- {
			for _, u := range layers[r] {
				weights[u] = barycenterWeight(succs[u], pos, pos[u])
			}
			layers[r] = clusterLayerByGroup(layers[r], nodes, weights, groupOrder)
			updatePos()
		}
	}
}

func barycenterWeight(neighbors []int, pos []float64, fallback float64) float64 {
	if len(neighbors) == 0 {
		return fallback
	}
	sum := 0.0
	for _, nb := range neighbors {
		sum += pos[nb]
	}
	return sum / float64(len(neighbors))
}

type layerBlock struct {
	groupID   string
	members   []int
	weight    float64
	tieOrder  int
	groupRank int
}

func clusterLayerByGroup(
	layer []int,
	nodes []NodeLayout,
	weights []float64,
	groupOrder map[string]int,
) []int {
	if len(layer) <= 1 {
		return layer
	}
	hasGroup := false
	for _, u := range layer {
		if nodes[u].Group != "" {
			hasGroup = true
			break
		}
	}
	if !hasGroup {
		if weights != nil {
			sort.SliceStable(layer, func(i, j int) bool {
				wi, wj := weights[layer[i]], weights[layer[j]]
				if math.Abs(wi-wj) > 1e-6 {
					return wi < wj
				}
				return layer[i] < layer[j]
			})
		} else {
			sort.SliceStable(layer, func(i, j int) bool {
				return layer[i] < layer[j]
			})
		}
		return layer
	}
	grouped := make(map[string][]int)
	blocks := make([]layerBlock, 0, len(layer))
	for idx, u := range layer {
		gid := nodes[u].Group
		if gid == "" {
			w := float64(idx)
			if weights != nil {
				w = weights[u]
			}
			blocks = append(blocks, layerBlock{
				members:   []int{u},
				weight:    w,
				tieOrder:  u,
				groupRank: len(groupOrder) + u,
			})
			continue
		}
		grouped[gid] = append(grouped[gid], u)
	}

	groupIDs := make([]string, 0, len(grouped))
	for gid := range grouped {
		groupIDs = append(groupIDs, gid)
	}
	sort.Slice(groupIDs, func(i, j int) bool {
		return groupOrder[groupIDs[i]] < groupOrder[groupIDs[j]]
	})

	for _, gid := range groupIDs {
		members := grouped[gid]
		sort.SliceStable(members, func(i, j int) bool {
			wi := float64(members[i])
			wj := float64(members[j])
			if weights != nil {
				wi = weights[members[i]]
				wj = weights[members[j]]
			}
			if math.Abs(wi-wj) > 1e-6 {
				return wi < wj
			}
			return members[i] < members[j]
		})
		sum := 0.0
		minID := members[0]
		for _, m := range members {
			if m < minID {
				minID = m
			}
			if weights != nil {
				sum += weights[m]
			} else {
				sum += float64(m)
			}
		}
		blocks = append(blocks, layerBlock{
			groupID:   gid,
			members:   members,
			weight:    sum / float64(len(members)),
			tieOrder:  minID,
			groupRank: groupOrder[gid],
		})
	}

	sort.SliceStable(blocks, func(i, j int) bool {
		if weights != nil && math.Abs(blocks[i].weight-blocks[j].weight) > 1e-6 {
			return blocks[i].weight < blocks[j].weight
		}
		if blocks[i].groupRank != blocks[j].groupRank {
			return blocks[i].groupRank < blocks[j].groupRank
		}
		return blocks[i].tieOrder < blocks[j].tieOrder
	})

	out := make([]int, 0, len(layer))
	for _, b := range blocks {
		out = append(out, b.members...)
	}
	return out
}

func assignCoordinatesAndGroups(
	dir Direction,
	layers [][]int,
	nodes []NodeLayout,
	edges []activeEdge,
	groupSpecs []GroupSpec,
	groupSpecByID map[string]GroupSpec,
	pal theme.DerivedPalette,
) []GroupLayout {
	groupMinLayer := make(map[string]int, len(groupSpecs))
	groupMaxLayer := make(map[string]int, len(groupSpecs))
	for i := range nodes {
		gid := nodes[i].Group
		if gid == "" {
			continue
		}
		r := nodes[i].Layer
		if prev, ok := groupMinLayer[gid]; !ok || r < prev {
			groupMinLayer[gid] = r
		}
		if prev, ok := groupMaxLayer[gid]; !ok || r > prev {
			groupMaxLayer[gid] = r
		}
	}

	layerStartsGroup := make([]bool, len(layers))
	layerEndsGroup := make([]bool, len(layers))
	for _, r := range groupMinLayer {
		if r >= 0 && r < len(layers) {
			layerStartsGroup[r] = true
		}
	}
	for _, r := range groupMaxLayer {
		if r >= 0 && r < len(layers) {
			layerEndsGroup[r] = true
		}
	}

	if dir == DirectionTB {
		layoutLayersTB(layers, nodes, edges, layerStartsGroup, layerEndsGroup)
	} else {
		layoutLayersLR(layers, nodes, edges, layerStartsGroup, layerEndsGroup)
	}

	groups := make([]GroupLayout, 0, len(groupSpecs))
	for _, gs := range groupSpecs {
		gid := strings.TrimSpace(gs.ID)
		spec, ok := groupSpecByID[gid]
		if !ok {
			continue
		}
		first := true
		var minX, minY, maxX, maxY float32
		for _, n := range nodes {
			if n.Group != gid {
				continue
			}
			if first {
				minX, minY = n.Rect.X, n.Rect.Y
				maxX, maxY = n.Rect.X+n.Rect.W, n.Rect.Y+n.Rect.H
				first = false
				continue
			}
			minX = min(minX, n.Rect.X)
			minY = min(minY, n.Rect.Y)
			maxX = max(maxX, n.Rect.X+n.Rect.W)
			maxY = max(maxY, n.Rect.Y+n.Rect.H)
		}
		if first {
			continue
		}
		rect := Rect{
			X: minX - layoutGroupPadX,
			Y: minY - layoutGroupPadTop,
			W: (maxX - minX) + layoutGroupPadX*2,
			H: (maxY - minY) + layoutGroupPadTop + layoutGroupPadBottom,
		}
		groups = append(groups, GroupLayout{
			ID:    gid,
			Label: spec.Label,
			Tone:  spec.Tone,
			Rect:  rect,
			HeaderRect: Rect{
				X: rect.X + 10,
				Y: rect.Y + 6,
				W: max(rect.W-20, 40),
				H: 18,
			},
			Colors: ResolveToneColors(pal, spec.Tone),
		})
	}
	return groups
}

func layoutLayersTB(layers [][]int, nodes []NodeLayout, edges []activeEdge, startsGroup, endsGroup []bool) {
	selfLoopExtra := make([]float32, len(nodes))
	for _, ae := range edges {
		if !ae.isSelfLoop {
			continue
		}
		extra := float32(48)
		if ae.spec.Label != "" {
			disp := truncateTextLine(ae.spec.Label, 116, layoutEdgeFontSize)
			extra = max(extra, estimateTextWidth(disp, layoutEdgeFontSize)+34)
		}
		selfLoopExtra[ae.fromIdx] = max(selfLoopExtra[ae.fromIdx], extra)
	}

	rowWidths := make([]float32, len(layers))
	rowHeights := make([]float32, len(layers))
	var maxRowW float32
	for r, layer := range layers {
		var w, h float32
		for idx, u := range layer {
			if idx > 0 {
				prev := layer[idx-1]
				gap := siblingGap(nodes[prev].Group, nodes[u].Group)
				if idx-1 > 0 && selfLoopExtra[prev] > 0 {
					gap = max(gap, selfLoopExtra[prev])
				}
				w += gap
			}
			w += nodes[u].Rect.W
			if nodes[u].Rect.H > h {
				h = nodes[u].Rect.H
			}
		}
		rowWidths[r] = w
		rowHeights[r] = h
		if w > maxRowW {
			maxRowW = w
		}
	}

	y := layoutOuterPad
	for r, layer := range layers {
		if startsGroup[r] {
			y += layoutGroupPadTop
		}
		x := layoutOuterPad + (maxRowW-rowWidths[r])/2
		for idx, u := range layer {
			if idx > 0 {
				prev := layer[idx-1]
				gap := siblingGap(nodes[prev].Group, nodes[u].Group)
				if idx-1 > 0 && selfLoopExtra[prev] > 0 {
					gap = max(gap, selfLoopExtra[prev])
				}
				x += gap
			}
			nodes[u].Rect.X = x
			nodes[u].Rect.Y = y + (rowHeights[r]-nodes[u].Rect.H)/2
			x += nodes[u].Rect.W
		}
		y += rowHeights[r]
		if endsGroup[r] {
			y += layoutGroupPadBottom
		}
		if r < len(layers)-1 {
			y += layoutLayerGapTB
		}
	}
}

func layoutLayersLR(layers [][]int, nodes []NodeLayout, edges []activeEdge, startsGroup, endsGroup []bool) {
	colWidths := make([]float32, len(layers))
	colHeights := make([]float32, len(layers))
	var maxColH float32
	for r, layer := range layers {
		var w, h float32
		for idx, u := range layer {
			if idx > 0 {
				h += siblingGap(nodes[layer[idx-1]].Group, nodes[u].Group)
			}
			h += nodes[u].Rect.H
			if nodes[u].Rect.W > w {
				w = nodes[u].Rect.W
			}
		}
		colWidths[r] = w
		colHeights[r] = h
		if h > maxColH {
			maxColH = h
		}
	}

	gapAfter := make([]float32, max(len(layers)-1, 0))
	for i := range gapAfter {
		gapAfter[i] = layoutLayerGapLR
	}
	for _, ae := range edges {
		if !isDirectAdjacent(ae, nodes) || ae.spec.Label == "" {
			continue
		}
		r := nodes[ae.fromIdx].Layer
		if r >= 0 && r < len(gapAfter) {
			disp := truncateTextLine(ae.spec.Label, 116, layoutEdgeFontSize)
			pillW := clampF32(estimateTextWidth(disp, layoutEdgeFontSize)+18, 28, 136)
			gapAfter[r] = max(gapAfter[r], pillW+28)
		}
	}

	x := layoutOuterPad
	for r, layer := range layers {
		if startsGroup[r] {
			x += layoutGroupPadX
		}
		y := layoutOuterPad + layoutGroupPadTop + (maxColH-colHeights[r])/2
		for idx, u := range layer {
			if idx > 0 {
				y += siblingGap(nodes[layer[idx-1]].Group, nodes[u].Group)
			}
			nodes[u].Rect.X = x + (colWidths[r]-nodes[u].Rect.W)/2
			nodes[u].Rect.Y = y
			y += nodes[u].Rect.H
		}
		x += colWidths[r]
		if endsGroup[r] {
			x += layoutGroupPadX
		}
		if r < len(layers)-1 {
			x += gapAfter[r]
		}
	}
}

func siblingGap(prevGroup, nextGroup string) float32 {
	if prevGroup != nextGroup && (prevGroup != "" || nextGroup != "") {
		return layoutGroupGap
	}
	return layoutNodeGap
}

func routeEdges(
	dir Direction,
	nodes []NodeLayout,
	groups []GroupLayout,
	edges []activeEdge,
	colors DiagramColors,
	pal theme.DerivedPalette,
) []EdgeLayout {
	contentLeft, contentTop, contentRight, contentBottom := contentBounds(nodes, groups)
	centerX := (contentLeft + contentRight) / 2
	centerY := (contentTop + contentBottom) / 2

	outPortCount := make([]int, len(nodes))
	inPortCount := make([]int, len(nodes))
	for _, ae := range edges {
		if isDirectAdjacent(ae, nodes) {
			outPortCount[ae.fromIdx]++
			inPortCount[ae.toIdx]++
		}
	}
	outPortUsed := make([]int, len(nodes))
	inPortUsed := make([]int, len(nodes))

	rightLane := 0
	leftLane := 0
	bottomLane := 0
	topLane := 0

	out := make([]EdgeLayout, 0, len(edges))
	for _, ae := range edges {
		u := nodes[ae.fromIdx]
		v := nodes[ae.toIdx]
		style := ae.spec.Style
		if ae.isBack {
			style = EdgeDashed
		}
		edgeCol := resolveEdgeColor(ae.spec.Tone, colors, pal)

		var segs []CubicSegment
		var labelPos Point
		if ae.isSelfLoop {
			hasLeftSib := false
			for j, other := range nodes {
				if j != ae.fromIdx && other.Layer == u.Layer && other.Order < u.Order {
					hasLeftSib = true
					break
				}
			}
			segs, labelPos = routeSelfLoop(dir, u, !hasLeftSib)
		} else if isDirectAdjacent(ae, nodes) {
			outIdx := outPortUsed[ae.fromIdx]
			outPortUsed[ae.fromIdx]++
			inIdx := inPortUsed[ae.toIdx]
			inPortUsed[ae.toIdx]++
			segs, labelPos = routeAdjacentEdge(
				dir, u, v, outIdx, outPortCount[ae.fromIdx], inIdx, inPortCount[ae.toIdx],
			)
		} else if dir == DirectionTB {
			distLeft := (u.Rect.X - contentLeft) + (v.Rect.X - contentLeft)
			distRight := (contentRight - (u.Rect.X + u.Rect.W)) + (contentRight - (v.Rect.X + v.Rect.W))
			useLeft := distLeft < distRight
			if !ae.isBack && math.Abs(float64(distLeft-distRight)) < 12 {
				useLeft = (u.Rect.X+u.Rect.W/2+v.Rect.X+v.Rect.W/2)/2 < centerX
			}
			if useLeft {
				chanX := contentLeft - layoutBypassBase - float32(leftLane)*layoutBypassStep
				leftLane++
				segs, labelPos = routeBypassTB(u, v, chanX, true)
			} else {
				chanX := contentRight + layoutBypassBase + float32(rightLane)*layoutBypassStep
				rightLane++
				segs, labelPos = routeBypassTB(u, v, chanX, false)
			}
		} else {
			useTop := !ae.isBack && (u.Rect.Y+u.Rect.H/2+v.Rect.Y+v.Rect.H/2)/2 < centerY
			if useTop {
				chanY := contentTop - layoutBypassBase - float32(topLane)*layoutBypassStep
				topLane++
				segs, labelPos = routeBypassLR(u, v, chanY, true)
			} else {
				chanY := contentBottom + layoutBypassBase + float32(bottomLane)*layoutBypassStep
				bottomLane++
				segs, labelPos = routeBypassLR(u, v, chanY, false)
			}
		}

		arrow := computeArrowhead(segs[len(segs)-1])
		dispLabel := ""
		var labelRect Rect
		if ae.spec.Label != "" {
			dispLabel = truncateTextLine(ae.spec.Label, 116, layoutEdgeFontSize)
			pw := clampF32(estimateTextWidth(dispLabel, layoutEdgeFontSize)+18, 28, 136)
			ph := float32(20)
			labelRect = Rect{
				X: labelPos.X - pw/2,
				Y: labelPos.Y - ph/2,
				W: pw,
				H: ph,
			}
		}

		out = append(out, EdgeLayout{
			Index:      ae.origIdx,
			From:       ae.spec.From,
			To:         ae.spec.To,
			Label:      dispLabel,
			Style:      style,
			Tone:       ae.spec.Tone,
			Active:     ae.spec.Active,
			IsBackEdge: ae.isBack,
			IsSelfLoop: ae.isSelfLoop,
			Segments:   segs,
			Arrow:      arrow,
			LabelPos:   labelPos,
			LabelRect:  labelRect,
			Color:      edgeCol,
		})
	}
	return out
}

func isDirectAdjacent(ae activeEdge, nodes []NodeLayout) bool {
	if ae.isSelfLoop || ae.isBack {
		return false
	}
	return nodes[ae.toIdx].Layer == nodes[ae.fromIdx].Layer+1
}

func resolveEdgeColor(tone NodeTone, colors DiagramColors, pal theme.DerivedPalette) theme.RGBA {
	if tone == "" || tone == ToneNeutral {
		return colors.EdgeDefault
	}
	return ResolveToneColors(pal, tone).AccentBar
}

func routeSelfLoop(dir Direction, u NodeLayout, preferLeft bool) ([]CubicSegment, Point) {
	r := u.Rect
	if dir == DirectionTB {
		if preferLeft {
			p0 := Point{X: r.X, Y: r.Y + r.H*0.30}
			p3 := Point{X: r.X, Y: r.Y + r.H*0.72}
			reach := r.X - 38
			seg := CubicSegment{
				P0: p0,
				C1: Point{X: reach, Y: p0.Y - 12},
				C2: Point{X: reach, Y: p3.Y + 12},
				P3: p3,
			}
			mid := evalCubic(seg, 0.5)
			return []CubicSegment{seg}, Point{X: mid.X - 8, Y: mid.Y}
		}
		p0 := Point{X: r.X + r.W, Y: r.Y + r.H*0.30}
		p3 := Point{X: r.X + r.W, Y: r.Y + r.H*0.72}
		reach := r.X + r.W + 38
		seg := CubicSegment{
			P0: p0,
			C1: Point{X: reach, Y: p0.Y - 12},
			C2: Point{X: reach, Y: p3.Y + 12},
			P3: p3,
		}
		mid := evalCubic(seg, 0.5)
		return []CubicSegment{seg}, Point{X: mid.X + 8, Y: mid.Y}
	}
	p0 := Point{X: r.X + r.W*0.30, Y: r.Y}
	p3 := Point{X: r.X + r.W*0.72, Y: r.Y}
	reach := r.Y - 38
	seg := CubicSegment{
		P0: p0,
		C1: Point{X: p0.X - 12, Y: reach},
		C2: Point{X: p3.X + 12, Y: reach},
		P3: p3,
	}
	mid := evalCubic(seg, 0.5)
	return []CubicSegment{seg}, Point{X: mid.X, Y: mid.Y - 6}
}

func routeAdjacentEdge(
	dir Direction,
	u, v NodeLayout,
	outIdx, outTotal, inIdx, inTotal int,
) ([]CubicSegment, Point) {
	if dir == DirectionTB {
		p0 := nodePortTB(u, false, outIdx, outTotal)
		p3 := nodePortTB(v, true, inIdx, inTotal)
		dy := max((p3.Y-p0.Y)*0.38, 18)
		seg := CubicSegment{
			P0: p0,
			C1: Point{X: p0.X, Y: p0.Y + dy},
			C2: Point{X: p3.X, Y: p3.Y - dy},
			P3: p3,
		}
		return []CubicSegment{seg}, evalCubic(seg, 0.5)
	}
	p0 := nodePortLR(u, false, outIdx, outTotal)
	p3 := nodePortLR(v, true, inIdx, inTotal)
	dx := max((p3.X-p0.X)*0.48, 26)
	seg := CubicSegment{
		P0: p0,
		C1: Point{X: p0.X + dx, Y: p0.Y},
		C2: Point{X: p3.X - dx, Y: p3.Y},
		P3: p3,
	}
	return []CubicSegment{seg}, evalCubic(seg, 0.5)
}

func nodePortTB(n NodeLayout, isTop bool, idx, total int) Point {
	r := n.Rect
	y := r.Y + r.H
	if isTop {
		y = r.Y
	}
	if n.Shape == ShapeDiamond || total <= 1 {
		return Point{X: r.X + r.W/2, Y: y}
	}
	frac := float32(idx+1) / float32(total+1)
	margin := min(r.W*0.18, 20)
	return Point{X: r.X + margin + (r.W-2*margin)*frac, Y: y}
}

func nodePortLR(n NodeLayout, isLeft bool, idx, total int) Point {
	r := n.Rect
	x := r.X + r.W
	if isLeft {
		x = r.X
	}
	if n.Shape == ShapeDiamond || total <= 1 {
		return Point{X: x, Y: r.Y + r.H/2}
	}
	frac := float32(idx+1) / float32(total+1)
	margin := min(r.H*0.20, 12)
	return Point{X: x, Y: r.Y + margin + (r.H-2*margin)*frac}
}

func routeBypassTB(u, v NodeLayout, chanX float32, leftSide bool) ([]CubicSegment, Point) {
	p0 := Point{X: u.Rect.X + u.Rect.W, Y: u.Rect.Y + u.Rect.H/2}
	p3 := Point{X: v.Rect.X + v.Rect.W, Y: v.Rect.Y + v.Rect.H/2}
	if leftSide {
		p0.X = u.Rect.X
		p3.X = v.Rect.X
	}
	mid := Point{X: chanX, Y: (p0.Y + p3.Y) / 2}
	seg1 := CubicSegment{
		P0: p0,
		C1: Point{X: chanX, Y: p0.Y},
		C2: Point{X: chanX, Y: p0.Y + (mid.Y-p0.Y)*0.5},
		P3: mid,
	}
	seg2 := CubicSegment{
		P0: mid,
		C1: Point{X: chanX, Y: mid.Y + (p3.Y-mid.Y)*0.5},
		C2: Point{X: chanX, Y: p3.Y},
		P3: p3,
	}
	return []CubicSegment{seg1, seg2}, mid
}

func routeBypassLR(u, v NodeLayout, chanY float32, topSide bool) ([]CubicSegment, Point) {
	p0 := Point{X: u.Rect.X + u.Rect.W/2, Y: u.Rect.Y + u.Rect.H}
	p3 := Point{X: v.Rect.X + v.Rect.W/2, Y: v.Rect.Y + v.Rect.H}
	if topSide {
		p0.Y = u.Rect.Y
		p3.Y = v.Rect.Y
	}
	mid := Point{X: (p0.X + p3.X) / 2, Y: chanY}
	seg1 := CubicSegment{
		P0: p0,
		C1: Point{X: p0.X, Y: chanY},
		C2: Point{X: p0.X + (mid.X-p0.X)*0.5, Y: chanY},
		P3: mid,
	}
	seg2 := CubicSegment{
		P0: mid,
		C1: Point{X: mid.X + (p3.X-mid.X)*0.5, Y: chanY},
		C2: Point{X: p3.X, Y: chanY},
		P3: p3,
	}
	return []CubicSegment{seg1, seg2}, mid
}

func evalCubic(seg CubicSegment, t float32) Point {
	u := 1 - t
	u2 := u * u
	t2 := t * t
	b0 := u2 * u
	b1 := 3 * u2 * t
	b2 := 3 * u * t2
	b3 := t2 * t
	return Point{
		X: b0*seg.P0.X + b1*seg.C1.X + b2*seg.C2.X + b3*seg.P3.X,
		Y: b0*seg.P0.Y + b1*seg.C1.Y + b2*seg.C2.Y + b3*seg.P3.Y,
	}
}

func computeArrowhead(last CubicSegment) [3]Point {
	tip := last.P3
	tx := tip.X - last.C2.X
	ty := tip.Y - last.C2.Y
	if math.Hypot(float64(tx), float64(ty)) < 1e-3 {
		tx = tip.X - last.C1.X
		ty = tip.Y - last.C1.Y
	}
	if math.Hypot(float64(tx), float64(ty)) < 1e-3 {
		tx = tip.X - last.P0.X
		ty = tip.Y - last.P0.Y
	}
	dist := float32(math.Hypot(float64(tx), float64(ty)))
	if dist < 1e-3 {
		return [3]Point{tip, tip, tip}
	}
	ux, uy := tx/dist, ty/dist
	bx := tip.X - ux*layoutArrowLen
	by := tip.Y - uy*layoutArrowLen
	px, py := -uy*layoutArrowHalfW, ux*layoutArrowHalfW
	return [3]Point{
		tip,
		{X: bx + px, Y: by + py},
		{X: bx - px, Y: by - py},
	}
}

func contentBounds(nodes []NodeLayout, groups []GroupLayout) (minX, minY, maxX, maxY float32) {
	first := true
	expand := func(r Rect) {
		if first {
			minX, minY, maxX, maxY = r.X, r.Y, r.X+r.W, r.Y+r.H
			first = false
			return
		}
		minX = min(minX, r.X)
		minY = min(minY, r.Y)
		maxX = max(maxX, r.X+r.W)
		maxY = max(maxY, r.Y+r.H)
	}
	for _, n := range nodes {
		expand(n.Rect)
	}
	for _, g := range groups {
		expand(g.Rect)
	}
	return minX, minY, maxX, maxY
}

func normalizeLayoutBounds(
	nodes []NodeLayout,
	groups []GroupLayout,
	edges []EdgeLayout,
) (float32, float32) {
	minX, minY, maxX, maxY := contentBounds(nodes, groups)
	expandPt := func(pt Point) {
		minX = min(minX, pt.X)
		minY = min(minY, pt.Y)
		maxX = max(maxX, pt.X)
		maxY = max(maxY, pt.Y)
	}
	for _, e := range edges {
		for _, seg := range e.Segments {
			expandPt(seg.P0)
			expandPt(seg.C1)
			expandPt(seg.C2)
			expandPt(seg.P3)
		}
		for _, pt := range e.Arrow {
			expandPt(pt)
		}
		if e.LabelRect.W > 0 && e.LabelRect.H > 0 {
			expandPt(Point{X: e.LabelRect.X, Y: e.LabelRect.Y})
			expandPt(Point{X: e.LabelRect.X + e.LabelRect.W, Y: e.LabelRect.Y + e.LabelRect.H})
		}
	}

	dx := layoutOuterPad - minX
	dy := layoutOuterPad - minY
	if dx != 0 || dy != 0 {
		for i := range nodes {
			nodes[i].Rect.X += dx
			nodes[i].Rect.Y += dy
		}
		for i := range groups {
			groups[i].Rect.X += dx
			groups[i].Rect.Y += dy
			groups[i].HeaderRect.X += dx
			groups[i].HeaderRect.Y += dy
		}
		for i := range edges {
			for j := range edges[i].Segments {
				edges[i].Segments[j].P0.X += dx
				edges[i].Segments[j].P0.Y += dy
				edges[i].Segments[j].C1.X += dx
				edges[i].Segments[j].C1.Y += dy
				edges[i].Segments[j].C2.X += dx
				edges[i].Segments[j].C2.Y += dy
				edges[i].Segments[j].P3.X += dx
				edges[i].Segments[j].P3.Y += dy
			}
			for j := range edges[i].Arrow {
				edges[i].Arrow[j].X += dx
				edges[i].Arrow[j].Y += dy
			}
			edges[i].LabelPos.X += dx
			edges[i].LabelPos.Y += dy
			if edges[i].LabelRect.W > 0 {
				edges[i].LabelRect.X += dx
				edges[i].LabelRect.Y += dy
			}
		}
		maxX += dx
		maxY += dy
	}

	return max(maxX+layoutOuterPad, MinNodeWidth+layoutOuterPad*2),
		max(maxY+layoutOuterPad, MinNodeHeight+layoutOuterPad*2)
}

func measureNodeBox(label, subtitle, badge string, shape NodeShape) (float32, float32, []string, string) {
	if shape == ShapeDiamond {
		maxInner := MaxNodeWidth * 0.54
		labelW := estimateTextWidth(label, layoutLabelFontSize)
		subW := estimateTextWidth(subtitle, layoutSubFontSize)
		w := clampF32(max(labelW, subW)/0.54+18, MinNodeWidth+24, MaxNodeWidth)
		innerW := clampF32(w*0.54, 64, maxInner)
		lines := wrapTextLines(label, innerW, layoutLabelFontSize, 2)
		subLine := ""
		if subtitle != "" {
			subLine = truncateTextLine(subtitle, innerW*0.92, layoutSubFontSize)
		}
		h := float32(28) + float32(len(lines))*16
		if subLine != "" {
			h += 14
		}
		h = clampF32(h, MinNodeHeight+14, MaxNodeHeight)
		return w, h, lines, subLine
	}

	padH := float32(26)
	if shape == ShapePill {
		padH = 32
	}
	labelW := estimateTextWidth(label, layoutLabelFontSize)
	subW := estimateTextWidth(subtitle, layoutSubFontSize)
	w := clampF32(max(labelW, subW)+padH, MinNodeWidth, MaxNodeWidth)
	innerW := max(w-padH, 68)

	lines := wrapTextLines(label, innerW, layoutLabelFontSize, 2)
	subLine := ""
	if subtitle != "" {
		subLine = truncateTextLine(subtitle, innerW, layoutSubFontSize)
	}

	h := float32(22) + float32(len(lines))*17
	if subLine != "" {
		h += 16
	}
	if shape == ShapeDatabase {
		h += 12
	}
	if badge != "" {
		h += 12
	}
	h = clampF32(h, MinNodeHeight, MaxNodeHeight)
	return w, h, lines, subLine
}

func estimateRuneWidth(r rune, fontSize float32) float32 {
	if isWideRune(r) {
		return fontSize * 1.02
	}
	switch r {
	case 'i', 'l', 'I', '1', '.', ',', ':', ';', '!', '|', '\'', '`', ' ':
		return fontSize * 0.36
	case 'M', 'W', 'Q', '@', '%', '#':
		return fontSize * 0.74
	default:
		if unicode.IsUpper(r) {
			return fontSize * 0.66
		}
		return fontSize * 0.56
	}
}

func isWideRune(r rune) bool {
	if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hangul, r) ||
		unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
		return true
	}
	return (r >= 0x3000 && r <= 0x303F) || (r >= 0xFF00 && r <= 0xFFEF)
}

func estimateTextWidth(s string, fontSize float32) float32 {
	var total float32
	for _, r := range s {
		total += estimateRuneWidth(r, fontSize)
	}
	return total
}

func wrapTextLines(text string, maxW, fontSize float32, maxLines int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return []string{""}
	}
	if estimateTextWidth(text, fontSize) <= maxW || maxLines <= 1 {
		return []string{truncateTextLine(text, maxW, fontSize)}
	}

	runes := []rune(text)
	var lines []string
	start := 0
	for start < len(runes) && len(lines) < maxLines {
		if len(lines) == maxLines-1 {
			rem := strings.TrimSpace(string(runes[start:]))
			lines = append(lines, truncateTextLine(rem, maxW, fontSize))
			break
		}
		var w float32
		lastBreak := -1
		end := start
		for end < len(runes) {
			rw := estimateRuneWidth(runes[end], fontSize)
			if w+rw > maxW && end > start {
				break
			}
			w += rw
			if runes[end] == ' ' || runes[end] == '/' || runes[end] == '-' || isWideRune(runes[end]) {
				lastBreak = end
			}
			end++
		}
		if end == len(runes) {
			lines = append(lines, strings.TrimSpace(string(runes[start:end])))
			break
		}
		cut := end
		if lastBreak > start {
			if runes[lastBreak] == ' ' {
				cut = lastBreak
			} else {
				cut = lastBreak + 1
			}
		}
		line := strings.TrimSpace(string(runes[start:cut]))
		if line != "" {
			lines = append(lines, line)
		}
		start = cut
		for start < len(runes) && runes[start] == ' ' {
			start++
		}
	}
	if len(lines) == 0 {
		return []string{truncateTextLine(text, maxW, fontSize)}
	}
	return lines
}

func truncateTextLine(text string, maxW, fontSize float32) string {
	if estimateTextWidth(text, fontSize) <= maxW {
		return text
	}
	ellipsis := "…"
	ellW := estimateTextWidth(ellipsis, fontSize)
	budget := maxW - ellW
	if budget <= 0 {
		return ellipsis
	}
	var b strings.Builder
	var w float32
	for _, r := range text {
		rw := estimateRuneWidth(r, fontSize)
		if w+rw > budget {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	return strings.TrimRight(b.String(), " ") + ellipsis
}

func pointInNodeShape(r Rect, shape NodeShape, x, y float32) bool {
	if x < r.X || x > r.X+r.W || y < r.Y || y > r.Y+r.H {
		return false
	}
	if shape == ShapeDiamond {
		rx := r.W / 2
		ry := r.H / 2
		if rx <= 0 || ry <= 0 {
			return false
		}
		dx := float32(math.Abs(float64(x - (r.X + rx))))
		dy := float32(math.Abs(float64(y - (r.Y + ry))))
		return (dx/rx + dy/ry) <= 1.0
	}
	return true
}

func clampF32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

package openui

import (
	"fmt"
	"math"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func parseOpenUIChartKind(raw string) (chart.SeriesKind, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "bar":
		return chart.SeriesBar, true
	case "line":
		return chart.SeriesLine, true
	case "area":
		return chart.SeriesArea, true
	case "pie":
		return chart.SeriesPie, true
	case "donut", "doughnut":
		return chart.SeriesDonut, true
	case "horizontal_bar", "hbar", "horizontal-bar":
		return chart.SeriesHorizontalBar, true
	case "scatter":
		return chart.SeriesScatter, true
	case "radar":
		return chart.SeriesRadar, true
	case "radial":
		return chart.SeriesRadial, true
	case "gauge":
		return chart.SeriesGauge, true
	case "funnel":
		return chart.SeriesFunnel, true
	case "waterfall":
		return chart.SeriesWaterfall, true
	case "heatmap":
		return chart.SeriesHeatmap, true
	case "gantt":
		return chart.SeriesGantt, true
	default:
		return "", false
	}
}

func (rc *renderCtx) resolveChartTypeRaw(node *ComponentNode) string {
	if raw := strings.TrimSpace(propString(node, "type")); raw != "" {
		return raw
	}
	if ex := rc.propExpr(node, "type"); ex != nil {
		v := rc.evalLive(ex, node.StatementID, node.locals)
		if v != nil && v != omitted {
			return strings.TrimSpace(toStringJS(v))
		}
	}
	return ""
}

func (rc *renderCtx) mountChartSpec(title string, spec chart.ChartSpec) {
	t := rc.t
	cs := chart.NewChartState(t)
	errSig := ui.NewSignal("")
	ui.Watch(
		func() uint64 { return rc.rt.DocRevision().Get() },
		func(_, _ uint64) {
			if err := cs.SetSpec(spec, chart.LayoutOptions{}); err != nil {
				errSig.Set(err.Error())
			} else if errSig.Peek() != "" {
				errSig.Set("")
			}
		},
	)
	ui.Show(
		func() bool { return errSig.Get() != "" },
		func() { renderErrorBadge(t, errSig.Peek()) },
		func() { chart.View(chart.Props{State: cs, Label: "OpenUI chart " + title}) },
	)
}

func (rc *renderCtx) renderChartNode(node *ComponentNode) {
	t := rc.t
	ot := rc.ot
	title := propString(node, "title")
	if title == "" {
		title = node.Type
	}
	switch node.Type {
	case "Gauge":
		rc.renderGaugeNode(node)
		return
	case "Sparkline":
		rc.renderSparklineNode(node)
		return
	case "ChecksRing":
		rc.renderChecksRingNode(node)
		return
	case "PieChart":
		rc.renderPieChartNode(node)
		return
	case "SingleStackedBarChart":
		rc.renderSingleStackedBarNode(node)
		return
	case "WaterfallChart":
		rc.renderWaterfallNode(node)
		return
	case "FunnelChart":
		rc.renderFunnelNode(node)
		return
	case "Heatmap":
		rc.renderHeatmapNode(node)
		return
	case "Gantt":
		rc.renderGanttNode(node)
		return
	case "DistributionChart":
		rc.renderDistributionNode(node)
		return
	case "DumbbellChart":
		rc.renderDumbbellNode(node)
		return
	case "IntervalsChart":
		rc.renderIntervalsNode(node)
		return
	case "StatusTimeline":
		rc.renderStatusTimelineNode(node)
		return
	case "Leaderboard":
		rc.renderLeaderboardNode(node)
		return
	case "RadialChart":
		rc.renderRadialChartNode(node)
		return
	}

	kind := chart.SeriesBar
	switch node.Type {
	case "LineChart":
		kind = chart.SeriesLine
	case "AreaChart":
		kind = chart.SeriesArea
	case "HorizontalBarChart":
		kind = chart.SeriesHorizontalBar
	case "RadarChart":
		kind = chart.SeriesRadar
	case "BarChart":
		kind = chart.SeriesBar
	case "Chart":
		rawType := rc.resolveChartTypeRaw(node)
		parsed, ok := parseOpenUIChartKind(rawType)
		if !ok {
			renderErrorBadge(t, fmt.Sprintf("Unsupported chart type %q", rawType))
			return
		}
		kind = parsed
	}

	if kind == chart.SeriesHeatmap {
		rc.renderGenericHeatmapChart(node, title)
		return
	}
	if kind == chart.SeriesGantt {
		rc.renderGenericGanttChart(node, title)
		return
	}

	labels, _ := node.Props["labels"].([]any)
	rawSeries, _ := node.Props["series"].([]any)
	if (kind == chart.SeriesPie || kind == chart.SeriesDonut || kind == chart.SeriesFunnel ||
		kind == chart.SeriesWaterfall || kind == chart.SeriesRadial) && isScalarOrSliceList(rawSeries) {
		pts, catLabels := extractSlicesOrScalars(labels, rawSeries)
		if len(pts) == 0 {
			ui.Text(title).Style(ot.sansAttrs(ot.uiSize, s.Regular, ot.mutedInk)...)
			return
		}
		spec := chart.ChartSpec{
			ID:              "openui-" + node.StatementID + "-" + string(kind),
			Title:           title,
			XAxis:           chart.AxisSpec{Label: "X", Scale: chart.AxisLinear, Categories: catLabels},
			YAxis:           chart.AxisSpec{Label: "Y", Scale: chart.AxisLinear},
			Series:          []chart.ChartSeries{{ID: "s1", Label: title, Kind: kind, Points: pts}},
			HideAxisSummary: true,
		}
		if kind == chart.SeriesDonut {
			spec.InnerRadiusRatio = 0.56
		}
		rc.mountChartSpec(title, spec)
		return
	}

	series := rc.extractChartSeries(rawSeries, labels, kind)
	if len(series) == 0 {
		ui.Text(title).Style(ot.sansAttrs(ot.uiSize, s.Regular, ot.mutedInk)...)
		return
	}
	catLabels := extractStringList(labels)
	spec := chart.ChartSpec{
		ID:              "openui-" + node.StatementID + "-" + string(kind),
		Title:           title,
		XAxis:           chart.AxisSpec{Label: "X", Scale: chart.AxisLinear, Categories: catLabels},
		YAxis:           chart.AxisSpec{Label: "Y", Scale: chart.AxisLinear},
		Series:          series,
		HideAxisSummary: true,
	}
	if kind == chart.SeriesDonut {
		spec.InnerRadiusRatio = 0.56
	}
	if stacked := strings.ToLower(strings.TrimSpace(propString(node, "stacked"))); stacked != "" {
		switch stacked {
		case "stacked", "normal", "true":
			spec.Stacked = chart.StackNormal
		case "percent", "100%":
			spec.Stacked = chart.StackPercent
		}
	}
	if ff, ok := stdNum(node.Props["forecastFrom"]); ok {
		spec.ForecastFrom = &ff
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) extractChartSeries(rawSeries, labels []any, kind chart.SeriesKind) []chart.ChartSeries {
	t := rc.t
	var series []chart.ChartSeries
	for si, rs := range rawSeries {
		sName := t.Tf(i18n.KeyChatSeriesD, si+1)
		var vals, lows, highs []any
		colorToken := ""
		switch x := rs.(type) {
		case *ComponentNode:
			if n := propString(x, "name"); n != "" {
				sName = n
			}
			vals, _ = x.Props["values"].([]any)
			lows, _ = x.Props["lows"].([]any)
			highs, _ = x.Props["highs"].([]any)
			colorToken = propString(x, "colorToken")
		case map[string]any:
			if n, ok := x["name"].(string); ok && n != "" {
				sName = n
			}
			vals, _ = x["values"].([]any)
			lows, _ = x["lows"].([]any)
			highs, _ = x["highs"].([]any)
			colorToken, _ = x["colorToken"].(string)
		}
		if rc.doc != nil && rc.doc.Streaming {
			vals = SettleStreamingRows(vals, true)
		}
		pts := make([]chart.ChartPoint, 0, len(vals))
		for vi, v := range vals {
			lbl := ""
			if vi < len(labels) {
				lbl = toStringJS(labels[vi])
			}
			pt := chart.ChartPoint{X: float64(vi), Label: lbl}
			if v == nil {
				pt.NonFinite = true
			} else if n, ok := stdNum(v); ok {
				y := n
				pt.Y = &y
			} else {
				pt.NonFinite = true
			}
			if vi < len(lows) && lows[vi] != nil {
				if lo, ok := stdNum(lows[vi]); ok {
					pt.Low = &lo
				}
			}
			if vi < len(highs) && highs[vi] != nil {
				if hi, ok := stdNum(highs[vi]); ok {
					pt.High = &hi
				}
			}
			pts = append(pts, pt)
		}
		if len(pts) > 0 {
			series = append(series, chart.ChartSeries{
				ID:         fmt.Sprintf("s%d", si+1),
				Label:      sName,
				Kind:       kind,
				ColorToken: colorToken,
				Points:     pts,
			})
		}
	}
	return series
}

func isScalarOrSliceList(items []any) bool {
	if len(items) == 0 {
		return false
	}
	switch x := items[0].(type) {
	case float64, int, int64:
		return true
	case *ComponentNode:
		return x.Type == "Slice"
	case map[string]any:
		_, hasVals := x["values"]
		_, hasVal := x["value"]
		return hasVal && !hasVals
	}
	return false
}

func extractSlicesOrScalars(labels, values []any) ([]chart.ChartPoint, []string) {
	var pts []chart.ChartPoint
	var cats []string
	source := values
	if len(source) == 0 && len(labels) > 0 && isScalarOrSliceList(labels) {
		source = labels
		labels = nil
	}
	for i, item := range source {
		var lbl string
		var val float64
		var tok string
		switch x := item.(type) {
		case *ComponentNode:
			if x.Type == "Slice" {
				lbl = propString(x, "label")
				val = toNumber(x.Props["value"])
				tok = propString(x, "colorToken")
			} else if x.Type == "Series" {
				if sub, ok := x.Props["values"].([]any); ok && len(sub) > 0 {
					return extractSlicesOrScalars(labels, sub)
				}
				continue
			}
		case map[string]any:
			if l, ok := x["label"].(string); ok {
				lbl = l
			} else if k, ok := x["key"]; ok {
				lbl = toStringJS(k)
			}
			val = toNumber(x["value"])
			tok, _ = x["colorToken"].(string)
		default:
			val = toNumber(item)
		}
		if lbl == "" && i < len(labels) {
			lbl = toStringJS(labels[i])
		}
		if lbl == "" {
			lbl = fmt.Sprintf("#%d", i+1)
		}
		y := val
		pts = append(pts, chart.ChartPoint{X: float64(i), Y: &y, Label: lbl, ColorToken: tok})
		cats = append(cats, lbl)
	}
	return pts, cats
}

func extractStringList(raw []any) []string {
	out := make([]string, 0, len(raw))
	for _, el := range raw {
		out = append(out, toStringJS(el))
	}
	return out
}

func (rc *renderCtx) renderPieChartNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Pie"
	}
	kind := chart.SeriesPie
	if strings.EqualFold(strings.TrimSpace(propString(node, "variant")), "donut") {
		kind = chart.SeriesDonut
	}
	labels, _ := node.Props["labels"].([]any)
	values, _ := node.Props["values"].([]any)
	if len(values) > 0 {
		if firstSeries, ok := values[0].(*ComponentNode); ok && firstSeries.Type == "Series" {
			series := rc.extractChartSeries(values, labels, kind)
			if len(series) > 0 {
				spec := chart.ChartSpec{
					ID:              "openui-pie-" + node.StatementID,
					Title:           title,
					XAxis:           chart.AxisSpec{Categories: extractStringList(labels)},
					Series:          series,
					HideAxisSummary: true,
				}
				if kind == chart.SeriesDonut {
					spec.InnerRadiusRatio = 0.56
				}
				rc.mountChartSpec(title, spec)
				return
			}
		}
	}
	pts, cats := extractSlicesOrScalars(labels, values)
	if len(pts) == 0 {
		ui.Text(title).Style(rc.ot.sansAttrs(rc.ot.uiSize, s.Regular, rc.ot.mutedInk)...)
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-pie-" + node.StatementID,
		Title:           title,
		XAxis:           chart.AxisSpec{Categories: cats},
		Series:          []chart.ChartSeries{{ID: "s1", Label: title, Kind: kind, Points: pts}},
		HideAxisSummary: true,
	}
	if kind == chart.SeriesDonut {
		spec.InnerRadiusRatio = 0.56
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderRadialChartNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Radial"
	}
	labels, _ := node.Props["labels"].([]any)
	values, _ := node.Props["values"].([]any)
	pts, cats := extractSlicesOrScalars(labels, values)
	if len(pts) == 0 {
		ui.Text(title).Style(rc.ot.sansAttrs(rc.ot.uiSize, s.Regular, rc.ot.mutedInk)...)
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-radial-" + node.StatementID,
		Title:           title,
		XAxis:           chart.AxisSpec{Categories: cats},
		Series:          []chart.ChartSeries{{ID: "s1", Label: title, Kind: chart.SeriesRadial, Points: pts}},
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderGaugeNode(node *ComponentNode) {
	label := propString(node, "label")
	if label == "" {
		label = "Gauge"
	}
	val := toNumber(node.Props["value"])
	maxVal := 100.0
	if mv, ok := stdNum(node.Props["max"]); ok && mv > 0 {
		maxVal = mv
	}
	minVal := 0.0
	if mv, ok := stdNum(node.Props["min"]); ok && mv < maxVal {
		minVal = mv
	}
	unit := propString(node, "unit")
	tone := propString(node, "tone")
	y := val
	centerVal := formatGroupedNumber(val, 0, 1)
	if unit != "" {
		centerVal += unit
	}
	spec := chart.ChartSpec{
		ID:              "openui-gauge-" + node.StatementID,
		Title:           label,
		GaugeMin:        &minVal,
		GaugeMax:        &maxVal,
		CenterLabel:     label,
		CenterValue:     centerVal,
		HideAxisSummary: true,
		Series: []chart.ChartSeries{{
			ID:         "g1",
			Label:      label,
			Kind:       chart.SeriesGauge,
			ColorToken: tone,
			Points:     []chart.ChartPoint{{X: 0, Y: &y, Label: label, ColorToken: tone}},
		}},
	}
	rc.mountChartSpec(label, spec)
}

func (rc *renderCtx) renderSparklineNode(node *ComponentNode) {
	rawVals, _ := node.Props["values"].([]any)
	if rc.doc != nil && rc.doc.Streaming {
		rawVals = SettleStreamingRows(rawVals, true)
	}
	vals := make([]float64, 0, len(rawVals))
	for _, v := range rawVals {
		if n, ok := stdNum(v); ok {
			vals = append(vals, n)
		}
	}
	if len(vals) == 0 {
		return
	}
	h := propFloat32(node, "height", 28)
	w := propFloat32(node, "width", 120)
	chart.RenderSparkline(chart.SparklineProps{
		Tokens:     rc.t,
		Values:     vals,
		ColorToken: propString(node, "tone"),
		Width:      w,
		Height:     h,
		ShowArea:   true,
		ShowDot:    true,
		Label:      "OpenUI sparkline",
	})
}

func (rc *renderCtx) renderSingleStackedBarNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Breakdown"
	}
	items, _ := node.Props["items"].([]any)
	values, _ := node.Props["values"].([]any)
	pts, cats := extractSlicesOrScalars(items, values)
	if len(pts) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-ssb-" + node.StatementID,
		Title:           title,
		XAxis:           chart.AxisSpec{Categories: cats},
		Series:          []chart.ChartSeries{{ID: "s1", Label: title, Kind: chart.SeriesSingleStackedBar, Points: pts}},
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderWaterfallNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Waterfall"
	}
	labels, _ := node.Props["labels"].([]any)
	values, _ := node.Props["values"].([]any)
	totalsRaw, _ := node.Props["totals"].([]any)
	totalIdx := make(map[int]bool)
	for i, tv := range totalsRaw {
		if isTot, ok := tv.(bool); ok {
			if isTot {
				totalIdx[i] = true
			}
			continue
		}
		if idx, ok := stdNum(tv); ok {
			totalIdx[int(math.Trunc(idx))] = true
		}
	}
	pts, cats := extractSlicesOrScalars(labels, values)
	for i := range pts {
		if totalIdx[i] {
			pts[i].IsTotal = true
		}
	}
	if len(pts) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-wf-" + node.StatementID,
		Title:           title,
		XAxis:           chart.AxisSpec{Label: "Step", Scale: chart.AxisLinear, Categories: cats},
		YAxis:           chart.AxisSpec{Label: "Value", Scale: chart.AxisLinear},
		Series:          []chart.ChartSeries{{ID: "s1", Label: title, Kind: chart.SeriesWaterfall, Points: pts}},
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderFunnelNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Funnel"
	}
	labels, _ := node.Props["labels"].([]any)
	values, _ := node.Props["values"].([]any)
	pts, cats := extractSlicesOrScalars(labels, values)
	if len(pts) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-funnel-" + node.StatementID,
		Title:           title,
		XAxis:           chart.AxisSpec{Categories: cats},
		Series:          []chart.ChartSeries{{ID: "s1", Label: title, Kind: chart.SeriesFunnel, Points: pts}},
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderHeatmapNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Heatmap"
	}
	rowLabels := extractStringList(asAnySlice(node.Props["rowLabels"]))
	colLabels := extractStringList(asAnySlice(node.Props["colLabels"]))
	rawCells := asAnySlice(node.Props["cells"])
	cells := extractHeatCells(rawCells)
	if len(cells) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-heat-" + node.StatementID,
		Title:           title,
		RowLabels:       rowLabels,
		ColLabels:       colLabels,
		HeatCells:       cells,
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderGenericHeatmapChart(node *ComponentNode, title string) {
	colLabels := extractStringList(asAnySlice(node.Props["labels"]))
	rawSeries := asAnySlice(node.Props["series"])
	var rowLabels []string
	var cells []chart.HeatCell
	for ri, rs := range rawSeries {
		var vals []any
		rName := fmt.Sprintf("R%d", ri+1)
		switch x := rs.(type) {
		case *ComponentNode:
			if n := propString(x, "name"); n != "" {
				rName = n
			}
			vals = asAnySlice(x.Props["values"])
		case map[string]any:
			if n, ok := x["name"].(string); ok && n != "" {
				rName = n
			}
			vals = asAnySlice(x["values"])
		case []any:
			vals = x
		}
		rowLabels = append(rowLabels, rName)
		for ci, v := range vals {
			hc := chart.HeatCell{Row: ri, Col: ci}
			if n, ok := stdNum(v); ok {
				val := n
				hc.Value = &val
			}
			cells = append(cells, hc)
		}
	}
	if len(cells) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-heat-" + node.StatementID,
		Title:           title,
		RowLabels:       rowLabels,
		ColLabels:       colLabels,
		HeatCells:       cells,
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func extractHeatCells(raw []any) []chart.HeatCell {
	var out []chart.HeatCell
	for ri, el := range raw {
		switch x := el.(type) {
		case []any:
			for ci, v := range x {
				hc := chart.HeatCell{Row: ri, Col: ci}
				if n, ok := stdNum(v); ok {
					val := n
					hc.Value = &val
				}
				out = append(out, hc)
			}
		case map[string]any:
			hc := chart.HeatCell{
				Row:   int(toNumber(x["row"])),
				Col:   int(toNumber(x["col"])),
				Label: concatStringJS(x["label"]),
			}
			if n, ok := stdNum(x["value"]); ok {
				val := n
				hc.Value = &val
			}
			out = append(out, hc)
		}
	}
	return out
}

func (rc *renderCtx) renderGanttNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Gantt"
	}
	items := asAnySlice(node.Props["items"])
	rc.mountGanttItems(node.StatementID, title, items)
}

func (rc *renderCtx) renderGenericGanttChart(node *ComponentNode, title string) {
	items := asAnySlice(node.Props["series"])
	rc.mountGanttItems(node.StatementID, title, items)
}

func (rc *renderCtx) mountGanttItems(stmtID, title string, items []any) {
	var pts []chart.ChartPoint
	var cats []string
	for i, el := range items {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		lbl := concatStringJS(m["label"])
		if lbl == "" {
			lbl = concatStringJS(m["name"])
		}
		st := toNumber(m["start"])
		en := toNumber(m["end"])
		pt := chart.ChartPoint{
			X:     float64(i),
			Label: lbl,
			Range: &chart.RangePoint{Start: st, End: en},
		}
		if p, ok := stdNum(m["progress"]); ok {
			pt.Progress = &p
		}
		pts = append(pts, pt)
		cats = append(cats, lbl)
	}
	if len(pts) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-gantt-" + stmtID,
		Title:           title,
		XAxis:           chart.AxisSpec{Label: "Time", Scale: chart.AxisLinear},
		YAxis:           chart.AxisSpec{Label: "Task", Scale: chart.AxisLinear, Categories: cats},
		Series:          []chart.ChartSeries{{ID: "g1", Label: title, Kind: chart.SeriesGantt, Points: pts}},
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderDistributionNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Distribution"
	}
	items := asAnySlice(node.Props["items"])
	var pts []chart.ChartPoint
	var cats []string
	for i, el := range items {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		lbl := concatStringJS(m["label"])
		if lbl == "" {
			lbl = fmt.Sprintf("#%d", i+1)
		}
		bp := chart.BoxPoint{
			Min:    toNumber(m["min"]),
			Q1:     toNumber(m["q1"]),
			Median: toNumber(m["median"]),
			Q3:     toNumber(m["q3"]),
			Max:    toNumber(m["max"]),
		}
		pts = append(pts, chart.ChartPoint{X: float64(i), Label: lbl, Box: &bp})
		cats = append(cats, lbl)
	}
	if len(pts) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-dist-" + node.StatementID,
		Title:           title,
		XAxis:           chart.AxisSpec{Label: "Group", Scale: chart.AxisLinear, Categories: cats},
		YAxis:           chart.AxisSpec{Label: "Value", Scale: chart.AxisLinear},
		Series:          []chart.ChartSeries{{ID: "d1", Label: title, Kind: chart.SeriesDistribution, Points: pts}},
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderDumbbellNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Comparison"
	}
	items := asAnySlice(node.Props["items"])
	var pts []chart.ChartPoint
	var cats []string
	for i, el := range items {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		lbl := concatStringJS(m["label"])
		st := toNumber(m["start"])
		en := toNumber(m["end"])
		pts = append(pts, chart.ChartPoint{
			X:     float64(i),
			Label: lbl,
			Range: &chart.RangePoint{Start: st, End: en},
		})
		cats = append(cats, lbl)
	}
	if len(pts) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-dumb-" + node.StatementID,
		Title:           title,
		XAxis:           chart.AxisSpec{Label: "Value", Scale: chart.AxisLinear},
		YAxis:           chart.AxisSpec{Label: "Item", Scale: chart.AxisLinear, Categories: cats},
		Series:          []chart.ChartSeries{{ID: "db1", Label: title, Kind: chart.SeriesDumbbell, Points: pts}},
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderIntervalsNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Intervals"
	}
	items := asAnySlice(node.Props["items"])
	var pts []chart.ChartPoint
	var cats []string
	for i, el := range items {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		lbl := concatStringJS(m["label"])
		v := toNumber(m["value"])
		lo := toNumber(m["low"])
		hi := toNumber(m["high"])
		pts = append(pts, chart.ChartPoint{
			X:     float64(i),
			Y:     &v,
			Low:   &lo,
			High:  &hi,
			Label: lbl,
		})
		cats = append(cats, lbl)
	}
	if len(pts) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-int-" + node.StatementID,
		Title:           title,
		XAxis:           chart.AxisSpec{Label: "Estimate", Scale: chart.AxisLinear},
		YAxis:           chart.AxisSpec{Label: "Item", Scale: chart.AxisLinear, Categories: cats},
		Series:          []chart.ChartSeries{{ID: "iv1", Label: title, Kind: chart.SeriesIntervals, Points: pts}},
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderStatusTimelineNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Status Timeline"
	}
	rawRows := asAnySlice(node.Props["rows"])
	var series []chart.ChartSeries
	var flatCells []chart.StatusCell
	for ri, el := range rawRows {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		if cellsRaw, hasCells := m["cells"].([]any); hasCells {
			lbl := concatStringJS(m["label"])
			if lbl == "" {
				lbl = fmt.Sprintf("Service %d", ri+1)
			}
			var pts []chart.ChartPoint
			for ci, ce := range cellsRaw {
				if cm, ok := ce.(map[string]any); ok {
					pts = append(pts, chart.ChartPoint{
						X:     float64(ci),
						Label: concatStringJS(cm["label"]),
						State: concatStringJS(cm["state"]),
					})
				} else if cs, ok := ce.(string); ok {
					pts = append(pts, chart.ChartPoint{X: float64(ci), State: cs})
				}
			}
			if len(pts) > 0 {
				series = append(series, chart.ChartSeries{
					ID:     fmt.Sprintf("st%d", ri+1),
					Label:  lbl,
					Kind:   chart.SeriesStatusTimeline,
					Points: pts,
				})
			}
			continue
		}
		if st := concatStringJS(m["state"]); st != "" {
			flatCells = append(flatCells, chart.StatusCell{
				Label: concatStringJS(m["label"]),
				State: st,
				Value: concatStringJS(m["value"]),
			})
		}
	}
	if len(series) == 0 && len(flatCells) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-status-" + node.StatementID,
		Title:           title,
		Series:          series,
		StatusCells:     flatCells,
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderLeaderboardNode(node *ComponentNode) {
	title := propString(node, "title")
	if title == "" {
		title = "Leaderboard"
	}
	items := asAnySlice(node.Props["items"])
	var pts []chart.ChartPoint
	var cats []string
	for i, el := range items {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		lbl := concatStringJS(m["label"])
		v := toNumber(m["value"])
		pt := chart.ChartPoint{X: float64(i), Y: &v, Label: lbl}
		if d, ok := stdNum(m["delta"]); ok {
			pt.Delta = &d
		}
		pts = append(pts, pt)
		cats = append(cats, lbl)
	}
	if len(pts) == 0 {
		return
	}
	spec := chart.ChartSpec{
		ID:              "openui-lb-" + node.StatementID,
		Title:           title,
		XAxis:           chart.AxisSpec{Categories: cats, Unit: propString(node, "unit")},
		Series:          []chart.ChartSeries{{ID: "lb1", Label: title, Kind: chart.SeriesLeaderboard, Points: pts}},
		HideAxisSummary: true,
	}
	rc.mountChartSpec(title, spec)
}

func (rc *renderCtx) renderChecksRingNode(node *ComponentNode) {
	rawItems := asAnySlice(node.Props["items"])
	items := make([]chart.ChecksRingItem, 0, len(rawItems))
	for _, el := range rawItems {
		if m, ok := el.(map[string]any); ok {
			items = append(items, chart.ChecksRingItem{
				State:      concatStringJS(m["state"]),
				Count:      toNumber(m["count"]),
				ColorToken: concatStringJS(m["colorToken"]),
			})
		}
	}
	if len(items) == 0 {
		return
	}
	chart.RenderChecksRing(chart.ChecksRingProps{
		Tokens: rc.t,
		Items:  items,
		Size:   propFloat32(node, "size", 24),
		Label:  propString(node, "label"),
	})
}

func asAnySlice(v any) []any {
	arr, _ := v.([]any)
	return arr
}

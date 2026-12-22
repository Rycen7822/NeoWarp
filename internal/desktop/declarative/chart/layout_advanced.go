package chart

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	mychart "github.com/egoist/mygo/ui/chart"
)

// AreaSegmentLayout describes one contiguous historical or forecast area band.
type AreaSegmentLayout struct {
	Top        []PointF
	Bottom     []PointF
	IsForecast bool
}

// AreaSeriesLayout describes one area series with optional confidence bands.
type AreaSeriesLayout struct {
	SeriesID  string
	Label     string
	RunID     string
	Color     theme.RGBA
	FillColor theme.RGBA
	BandColor theme.RGBA
	Width     float32
	Segments  []AreaSegmentLayout
	Bands     []AreaSegmentLayout
}

// ConnectorLineLayout draws a dashed horizontal or vertical connector (e.g. Waterfall).
type ConnectorLineLayout struct {
	Start  PointF
	End    PointF
	Color  theme.RGBA
	Dashed bool
}

// SegmentedBarSegment describes one proportional segment of a SingleStackedBar.
type SegmentedBarSegment struct {
	SeriesID string
	Index    int
	Label    string
	Value    float64
	Percent  float64
	Rect     RectF
	Color    theme.RGBA
	TextCol  theme.RGBA
	Unit     string
}

// FunnelStageLayout describes one centered trapezoid stage of a Funnel chart.
type FunnelStageLayout struct {
	Index       int
	Label       string
	Value       float64
	StepPct     float64
	TotalPct    float64
	TopLeft     PointF
	TopRight    PointF
	BottomRight PointF
	BottomLeft  PointF
	Bounds      RectF
	Color       theme.RGBA
	TextColor   theme.RGBA
	Unit        string
}

// HeatmapCellLayout describes one cell of a 2D Heatmap matrix.
type HeatmapCellLayout struct {
	Row       int
	Col       int
	RowLabel  string
	ColLabel  string
	Value     *float64
	Norm      float64
	Rect      RectF
	Color     theme.RGBA
	TextColor theme.RGBA
	Text      string
}

// HeatmapLayout holds complete grid geometry and axis labels for a Heatmap.
type HeatmapLayout struct {
	Rows      int
	Cols      int
	MinValue  float64
	MaxValue  float64
	RowLabels []TickLayout
	ColLabels []TickLayout
	Cells     []HeatmapCellLayout
}

// GanttItemLayout describes one horizontal task span and optional progress overlay.
type GanttItemLayout struct {
	SeriesID     string
	Index        int
	Label        string
	Start        float64
	End          float64
	Progress     float64
	Rect         RectF
	ProgressRect *RectF
	Color        theme.RGBA
	TrackColor   theme.RGBA
	Unit         string
}

// BoxWhiskerLayout describes one five-number distribution box and whiskers.
type BoxWhiskerLayout struct {
	SeriesID string
	Index    int
	Label    string
	Box      BoxPoint
	CenterX  float32
	MinY     float32
	Q1Y      float32
	MedianY  float32
	Q3Y      float32
	MaxY     float32
	BoxRect  RectF
	Color    theme.RGBA
	Fill     theme.RGBA
	Unit     string
}

// DumbbellItemLayout describes one before/after comparison dumbbell row.
type DumbbellItemLayout struct {
	SeriesID   string
	Index      int
	Label      string
	StartVal   float64
	EndVal     float64
	StartPos   PointF
	EndPos     PointF
	StartColor theme.RGBA
	EndColor   theme.RGBA
	LineColor  theme.RGBA
	Bounds     RectF
	Unit       string
}

// IntervalItemLayout describes one confidence interval row in a forest plot.
type IntervalItemLayout struct {
	SeriesID string
	Index    int
	Label    string
	Low      float64
	Center   float64
	High     float64
	LowPos   PointF
	CenterPt PointF
	HighPos  PointF
	Color    theme.RGBA
	Bounds   RectF
	Unit     string
}

// StatusCellLayout describes one colored status slot in a StatusTimeline row.
type StatusCellLayout struct {
	Index int
	Label string
	State string
	Value string
	Rect  RectF
	Color theme.RGBA
}

// StatusTimelineRow describes one service/target strip and its availability percent.
type StatusTimelineRow struct {
	SeriesID        string
	Label           string
	AvailabilityPct float64
	AvailabilityStr string
	Cells           []StatusCellLayout
	LabelY          float32
}

// LeaderboardRowLayout describes one ranked horizontal bar row with optional delta.
type LeaderboardRowLayout struct {
	Rank       int
	Label      string
	Value      float64
	Delta      *float64
	DeltaText  string
	DeltaColor theme.RGBA
	TrackRect  RectF
	FillRect   RectF
	Color      theme.RGBA
	ValueText  string
	Unit       string
}

// SparklineLayout describes a compact axis-free trend polyline and optional area.
type SparklineLayout struct {
	Points    []PointF
	Area      []PointF
	Color     theme.RGBA
	FillColor theme.RGBA
	MinVal    float64
	MaxVal    float64
	LastVal   float64
	LastPoint *PointF
}

func effectiveAxisScale(s AxisScale) AxisScale {
	if s == AxisLog {
		return AxisLog
	}
	return AxisLinear
}

func estimateLeftLabelPadding(labels []string, minPad, maxPad float32) float32 {
	longest := 0
	for _, lbl := range labels {
		w := 0
		for _, r := range lbl {
			if r > 0x7f {
				w += 2
			} else {
				w++
			}
		}
		if w > longest {
			longest = w
		}
	}
	est := float32(longest)*6.8 + 18
	return clampF32(est, minPad, maxPad)
}

type areaSample struct {
	x      float64
	top    PointF
	bottom PointF
	lowPt  *PointF
	highPt *PointF
}

func computeAreaLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
	tickCountX, tickCountY int,
	lineWidth float32,
) {
	layout.PrimaryKind = SeriesArea
	setCartesianPlotRect(layout, defaultPaddingLeft)

	stacked := spec.Stacked == StackNormal || spec.Stacked == StackPercent
	isPercent := spec.Stacked == StackPercent

	var activeSeries []ChartSeries
	var activeCols []theme.RGBA
	for idx, s := range spec.Series {
		col := ResolveSeriesColor(palette, s.ColorToken, idx)
		hidden := opts.HiddenSeries[s.ID]
		layout.Legend = append(layout.Legend, LegendEntry{
			SeriesID: s.ID,
			Label:    s.Label,
			Kind:     s.Kind,
			RunID:    s.RunID,
			Color:    col,
			Hidden:   hidden,
		})
		if !hidden {
			activeSeries = append(activeSeries, s)
			activeCols = append(activeCols, col)
		}
	}

	var xs, ys []float64
	maxLen := 0
	for _, s := range activeSeries {
		if len(s.Points) > maxLen {
			maxLen = len(s.Points)
		}
		for _, pt := range s.Points {
			if pt.NonFinite || pt.Y == nil {
				layout.NonFiniteCount++
				continue
			}
			xs = append(xs, pt.X)
			if !stacked {
				ys = append(ys, *pt.Y)
				if pt.Low != nil {
					ys = append(ys, *pt.Low)
				}
				if pt.High != nil {
					ys = append(ys, *pt.High)
				}
			}
		}
	}

	var stackSegs [][]mychart.Segment
	if stacked && len(activeSeries) > 0 && maxLen > 0 {
		matrix := make([][]float64, len(activeSeries))
		for si, s := range activeSeries {
			row := make([]float64, maxLen)
			for i := 0; i < maxLen; i++ {
				if i < len(s.Points) && !s.Points[i].NonFinite && s.Points[i].Y != nil {
					row[i] = *s.Points[i].Y
				} else {
					row[i] = math.NaN()
				}
			}
			matrix[si] = row
		}
		how := mychart.StackStandard
		if isPercent {
			how = mychart.StackNormalized
		}
		stackSegs = mychart.Stack(matrix, how)
		for si := range stackSegs {
			for i := range stackSegs[si] {
				seg := stackSegs[si][i]
				if isPercent {
					ys = append(ys, seg.Lo*100, seg.Hi*100)
				} else {
					ys = append(ys, seg.Lo, seg.Hi)
				}
			}
		}
	}

	for _, m := range spec.BaselineMarkers {
		if m.Axis == MarkerAxisX {
			xs = append(xs, m.Value)
		} else {
			ys = append(ys, m.Value)
		}
	}
	if spec.ForecastFrom != nil {
		xs = append(xs, *spec.ForecastFrom)
	}

	xSpec := spec.XAxis
	xSpec.Scale = effectiveAxisScale(xSpec.Scale)
	ySpec := spec.YAxis
	ySpec.Scale = effectiveAxisScale(ySpec.Scale)
	if isPercent {
		zero, hundred := 0.0, 100.0
		ySpec.Min = &zero
		ySpec.Max = &hundred
		if ySpec.Unit == "" {
			ySpec.Unit = "%"
		}
	}

	xMin, xMax := resolveDomain(xSpec, xs, false, false)
	yMin, yMax := resolveDomain(ySpec, ys, ySpec.Scale != AxisLog, false)
	xMapper := newAxisMapper(xSpec.Scale, xMin, xMax)
	yMapper := newAxisMapper(ySpec.Scale, yMin, yMax)

	layout.XAxis = buildAxisLayout(xSpec, xMapper, tickCountX, layout.PlotRect, true)
	applyCategoricalXTicks(&layout.XAxis, xSpec.Categories, activeSeries, xMapper, layout.PlotRect)
	layout.YAxis = buildAxisLayout(ySpec, yMapper, tickCountY, layout.PlotRect, false)
	addBaselineGeometry(layout, spec, opts, xMapper, yMapper)

	if spec.ForecastFrom != nil {
		fx := mapX(layout.PlotRect, xMapper.at(*spec.ForecastFrom))
		layout.BaselineLines = append(layout.BaselineLines, BaselineLineLayout{
			BaselineMarker: BaselineMarker{
				ID:    "forecast-split",
				Label: "Forecast",
				Axis:  MarkerAxisX,
				Value: *spec.ForecastFrom,
			},
			Start:  PointF{X: fx, Y: layout.PlotRect.Y},
			End:    PointF{X: fx, Y: layout.PlotRect.Y + layout.PlotRect.H},
			Color:  layout.Colors.BaselineMuted,
			Dashed: true,
		})
	}

	baseZeroY := mapY(layout.PlotRect, yMapper.at(clampBaselineZero(yMapper)))
	fillPct := uint8(24)
	if stacked {
		fillPct = 52
	}

	primaryBaselineY := findPrimaryBaselineY(spec.BaselineMarkers)

	for si, s := range activeSeries {
		col := activeCols[si]
		unit := firstNonEmpty(s.Unit, ySpec.Unit)
		as := AreaSeriesLayout{
			SeriesID:  s.ID,
			Label:     s.Label,
			RunID:     s.RunID,
			Color:     col,
			FillColor: AreaFillColor(col, fillPct),
			BandColor: AreaFillColor(col, 16),
			Width:     lineWidth,
		}

		var run []areaSample
		flushRun := func() {
			if len(run) == 0 {
				return
			}
			appendAreaRun(&as, run, spec.ForecastFrom, xMapper, layout.PlotRect)
			run = nil
		}

		for pi, pt := range s.Points {
			if pt.NonFinite || pt.Y == nil {
				flushRun()
				continue
			}
			yTopVal := *pt.Y
			yBotVal := clampBaselineZero(yMapper)
			if stacked && si < len(stackSegs) && pi < len(stackSegs[si]) {
				seg := stackSegs[si][pi]
				if isPercent {
					yBotVal = seg.Lo * 100
					yTopVal = seg.Hi * 100
				} else {
					yBotVal = seg.Lo
					yTopVal = seg.Hi
				}
			}
			fx := xMapper.at(pt.X)
			fyTop := yMapper.at(yTopVal)
			fyBot := yMapper.at(yBotVal)
			if math.IsNaN(float64(fx)) || math.IsNaN(float64(fyTop)) || math.IsNaN(float64(fyBot)) {
				flushRun()
				continue
			}
			px := mapX(layout.PlotRect, fx)
			topPt := PointF{X: px, Y: mapY(layout.PlotRect, fyTop)}
			botY := baseZeroY
			if stacked {
				botY = mapY(layout.PlotRect, fyBot)
			}
			botPt := PointF{X: px, Y: botY}
			sample := areaSample{x: pt.X, top: topPt, bottom: botPt}
			if !stacked && pt.Low != nil && pt.High != nil {
				loP := PointF{X: px, Y: mapY(layout.PlotRect, yMapper.at(*pt.Low))}
				hiP := PointF{X: px, Y: mapY(layout.PlotRect, yMapper.at(*pt.High))}
				sample.lowPt = &loP
				sample.highPt = &hiP
			}
			run = append(run, sample)

			hitPt := pt
			if isPercent {
				v := yTopVal - yBotVal
				hitPt.Y = &v
			}
			layout.HitTargets = append(layout.HitTargets, makeHitTarget(
				s, pi, hitPt, unit, topPt, nil, col, primaryBaselineY,
			))
		}
		flushRun()
		layout.Areas = append(layout.Areas, as)
	}
}

func appendAreaRun(
	as *AreaSeriesLayout,
	run []areaSample,
	forecastFrom *float64,
	xMapper axisMapper,
	plot RectF,
) {
	var histTop, histBot, foreTop, foreBot []PointF
	var bandTop, bandBot []PointF

	for i, cur := range run {
		if cur.lowPt != nil && cur.highPt != nil {
			bandTop = append(bandTop, *cur.highPt)
			bandBot = append(bandBot, *cur.lowPt)
		}
		if forecastFrom == nil {
			histTop = append(histTop, cur.top)
			histBot = append(histBot, cur.bottom)
			continue
		}
		splitX := *forecastFrom
		if i > 0 {
			prev := run[i-1]
			if prev.x < splitX && cur.x > splitX {
				t := float32((splitX - prev.x) / (cur.x - prev.x))
				ix := mapX(plot, xMapper.at(splitX))
				midTop := PointF{X: ix, Y: prev.top.Y + t*(cur.top.Y-prev.top.Y)}
				midBot := PointF{X: ix, Y: prev.bottom.Y + t*(cur.bottom.Y-prev.bottom.Y)}
				histTop = append(histTop, midTop)
				histBot = append(histBot, midBot)
				foreTop = append(foreTop, midTop)
				foreBot = append(foreBot, midBot)
			}
		}
		if cur.x < splitX {
			histTop = append(histTop, cur.top)
			histBot = append(histBot, cur.bottom)
		} else if cur.x == splitX {
			histTop = append(histTop, cur.top)
			histBot = append(histBot, cur.bottom)
			foreTop = append(foreTop, cur.top)
			foreBot = append(foreBot, cur.bottom)
		} else {
			foreTop = append(foreTop, cur.top)
			foreBot = append(foreBot, cur.bottom)
		}
	}

	if len(histTop) > 0 {
		as.Segments = append(as.Segments, AreaSegmentLayout{Top: histTop, Bottom: histBot, IsForecast: false})
	}
	if len(foreTop) > 0 {
		as.Segments = append(as.Segments, AreaSegmentLayout{Top: foreTop, Bottom: foreBot, IsForecast: true})
	}
	if len(bandTop) >= 2 {
		as.Bands = append(as.Bands, AreaSegmentLayout{Top: bandTop, Bottom: bandBot})
	}
}

func computeHorizontalBarLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
	tickCountX int,
) {
	layout.PrimaryKind = SeriesHorizontalBar
	var activeSeries []ChartSeries
	var activeCols []theme.RGBA
	for idx, s := range spec.Series {
		col := ResolveSeriesColor(palette, s.ColorToken, idx)
		hidden := opts.HiddenSeries[s.ID]
		layout.Legend = append(layout.Legend, LegendEntry{
			SeriesID: s.ID,
			Label:    s.Label,
			Kind:     SeriesHorizontalBar,
			RunID:    s.RunID,
			Color:    col,
			Hidden:   hidden,
		})
		if !hidden {
			activeSeries = append(activeSeries, s)
			activeCols = append(activeCols, col)
		}
	}

	rowCount := len(spec.YAxis.Categories)
	if len(spec.XAxis.Categories) > rowCount {
		rowCount = len(spec.XAxis.Categories)
	}
	for _, s := range activeSeries {
		if len(s.Points) > rowCount {
			rowCount = len(s.Points)
		}
	}
	catLabels := resolveRowCategoryLabels(spec, activeSeries, rowCount)
	padLeft := estimateLeftLabelPadding(catLabels, defaultPaddingLeft, 132)
	_, plotH := setCartesianPlotRect(layout, padLeft)

	var vals []float64
	for _, s := range activeSeries {
		for _, pt := range s.Points {
			if pt.NonFinite || pt.Y == nil {
				layout.NonFiniteCount++
				continue
			}
			vals = append(vals, *pt.Y)
		}
	}
	for _, m := range spec.BaselineMarkers {
		if m.Axis == MarkerAxisX {
			vals = append(vals, m.Value)
		}
	}

	xSpec := spec.XAxis
	xSpec.Scale = effectiveAxisScale(xSpec.Scale)
	xMin, xMax := resolveDomain(xSpec, vals, xSpec.Scale != AxisLog, false)
	xMapper := newAxisMapper(xSpec.Scale, xMin, xMax)
	layout.XAxis = buildAxisLayout(xSpec, xMapper, tickCountX, layout.PlotRect, true)

	yTicks := make([]TickLayout, 0, rowCount)
	rowStep := plotH / float32(max(rowCount, 1))
	for i := 0; i < rowCount; i++ {
		cy := layout.PlotRect.Y + (float32(i)+0.5)*rowStep
		yTicks = append(yTicks, TickLayout{
			Value: float64(i),
			At:    1 - (float32(i)+0.5)/float32(max(rowCount, 1)),
			Pos:   cy,
			Label: catLabels[i],
		})
	}
	layout.YAxis = AxisLayout{
		Label:       spec.YAxis.Label,
		Unit:        spec.YAxis.Unit,
		Scale:       AxisLinear,
		Min:         0,
		Max:         float64(max(rowCount-1, 0)),
		FormatHint:  NumberFormatTabular,
		Categorical: true,
		Ticks:       yTicks,
	}

	zeroX := mapX(layout.PlotRect, xMapper.at(clampBaselineZero(xMapper)))
	layout.BaselineLines = append(layout.BaselineLines, BaselineLineLayout{
		BaselineMarker: BaselineMarker{ID: "hbar-zero", Label: "0", Axis: MarkerAxisX, Value: 0},
		Start:          PointF{X: zeroX, Y: layout.PlotRect.Y},
		End:            PointF{X: zeroX, Y: layout.PlotRect.Y + layout.PlotRect.H},
		Color:          layout.Colors.AxisLine,
		Dashed:         false,
	})

	seriesCount := max(len(activeSeries), 1)
	groupH := min(rowStep*0.74, 48)
	slotH := groupH / float32(seriesCount)
	barH := max(slotH*0.82, min(8, slotH))

	for si, s := range activeSeries {
		col := activeCols[si]
		unit := firstNonEmpty(s.Unit, spec.XAxis.Unit)
		for pi, pt := range s.Points {
			if pt.NonFinite || pt.Y == nil || pi >= rowCount {
				continue
			}
			val := *pt.Y
			barCol := col
			if pt.ColorToken != "" {
				barCol = ResolveSeriesColor(palette, pt.ColorToken, pi)
			}
			endX := mapX(layout.PlotRect, xMapper.at(val))
			xLo, xHi := min(zeroX, endX), max(zeroX, endX)
			cy := layout.PlotRect.Y + (float32(pi)+0.5)*rowStep
			yTop := cy - groupH/2 + float32(si)*slotH + (slotH-barH)/2
			rect := RectF{X: xLo, Y: yTop, W: max(xHi-xLo, 2), H: barH}
			layout.Bars = append(layout.Bars, BarItemLayout{
				SeriesID:   s.ID,
				Label:      s.Label,
				RunID:      s.RunID,
				PointIndex: pi,
				X:          val,
				Y:          float64(pi),
				Rect:       rect,
				Color:      barCol,
			})
			rectCopy := rect
			lbl := catLabels[pi]
			layout.HitTargets = append(layout.HitTargets, HitTarget{
				SeriesID:    s.ID,
				SeriesLabel: s.Label,
				Kind:        SeriesHorizontalBar,
				RunID:       s.RunID,
				PointIndex:  pi,
				X:           val,
				Y:           val,
				PointLabel:  lbl,
				Unit:        unit,
				Screen:      PointF{X: endX, Y: yTop + barH/2},
				Bounds:      &rectCopy,
				Color:       barCol,
				DetailLines: []string{
					fmt.Sprintf("%s: %s", lbl, FormatTickValue(val, unit)),
				},
			})
		}
	}
}

func computeSingleStackedBarLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
) {
	initAxislessPlot(layout, SeriesSingleStackedBar)

	inputs, nonFinite := collectPolarSliceInputs(spec, opts.HiddenSeries)
	layout.NonFiniteCount = nonFinite

	total := 0.0
	for _, in := range inputs {
		if !in.hidden && in.value > 0 {
			total += in.value
		}
	}

	barH := clampF32(layout.PlotRect.H*0.52, 20, 40)
	barY := layout.PlotRect.Y + (layout.PlotRect.H-barH)/2
	curX := layout.PlotRect.X

	for _, in := range inputs {
		col := ResolveSeriesColor(palette, in.colorToken, in.sliceIndex)
		pct := 0.0
		if !in.hidden && total > 0 {
			pct = (in.value / total) * 100
		}
		layout.Legend = append(layout.Legend, LegendEntry{
			SeriesID: in.key,
			Label:    fmt.Sprintf("%s \u00b7 %s (%.1f%%)", in.label, FormatTickValue(in.value, in.unit), pct),
			Kind:     SeriesSingleStackedBar,
			Color:    col,
			Hidden:   in.hidden,
		})
		if in.hidden || in.value <= 0 || total <= 0 {
			continue
		}
		w := layout.PlotRect.W * float32(in.value/total)
		rect := RectF{X: curX, Y: barY, W: max(w-1, 1), H: barH}
		curX += w
		layout.SegmentedBar = append(layout.SegmentedBar, SegmentedBarSegment{
			SeriesID: in.key,
			Index:    in.sliceIndex,
			Label:    in.label,
			Value:    in.value,
			Percent:  pct,
			Rect:     rect,
			Color:    col,
			TextCol:  ContrastingLabelColor(palette, col),
			Unit:     in.unit,
		})
		rectCopy := rect
		pctCopy := pct
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    in.key,
			SeriesLabel: in.label,
			Kind:        SeriesSingleStackedBar,
			PointIndex:  in.sliceIndex,
			X:           float64(in.sliceIndex),
			Y:           in.value,
			PointLabel:  in.label,
			Unit:        in.unit,
			Screen:      PointF{X: rect.X + rect.W/2, Y: rect.Y + rect.H/2},
			Bounds:      &rectCopy,
			Color:       col,
			Percent:     &pctCopy,
			DetailLines: []string{
				fmt.Sprintf("%s (%.1f%%)", FormatTickValue(in.value, in.unit), pct),
			},
		})
	}
}

func computeWaterfallLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	tickCountY int,
) {
	layout.PrimaryKind = SeriesWaterfall
	plotW, _ := setCartesianPlotRect(layout, defaultPaddingLeft)

	s := spec.Series[0]
	unit := firstNonEmpty(s.Unit, spec.YAxis.Unit)
	type wfItem struct {
		idx     int
		label   string
		delta   float64
		start   float64
		end     float64
		isTotal bool
		col     theme.RGBA
	}
	var items []wfItem
	running := 0.0
	ys := []float64{0}
	for i, pt := range s.Points {
		if pt.NonFinite {
			layout.NonFiniteCount++
			continue
		}
		if pt.Y == nil && !pt.IsTotal {
			continue
		}
		lbl := resolvePointLabel(pt.Label, spec.XAxis.Categories, i, fmt.Sprintf("#%d", i+1))
		var startV, endV, deltaV float64
		var col theme.RGBA
		if pt.IsTotal {
			startV = 0
			endV = running
			if pt.Y != nil && *pt.Y != 0 {
				endV = *pt.Y
				running = endV
			}
			deltaV = endV
			col = resolvePalette(palette).Raw.Accent.Solid()
		} else {
			deltaV = *pt.Y
			startV = running
			endV = running + deltaV
			running = endV
			col = ResolveDeltaColor(palette, deltaV, spec.GoodWhen)
		}
		if pt.ColorToken != "" {
			col = ResolveSeriesColor(palette, pt.ColorToken, i)
		}
		ys = append(ys, startV, endV)
		items = append(items, wfItem{
			idx:     i,
			label:   lbl,
			delta:   deltaV,
			start:   startV,
			end:     endV,
			isTotal: pt.IsTotal,
			col:     col,
		})
	}

	ySpec := spec.YAxis
	ySpec.Scale = effectiveAxisScale(ySpec.Scale)
	yMin, yMax := resolveDomain(ySpec, ys, true, false)
	yMapper := newAxisMapper(ySpec.Scale, yMin, yMax)
	layout.YAxis = buildAxisLayout(ySpec, yMapper, tickCountY, layout.PlotRect, false)

	n := max(len(items), 1)
	stepW := plotW / float32(n)
	barW := clampF32(stepW*0.64, min(10, stepW*0.85), 56)

	xTicks := make([]TickLayout, 0, len(items))
	for i, it := range items {
		cx := layout.PlotRect.X + (float32(i)+0.5)*stepW
		xTicks = append(xTicks, TickLayout{
			Value: float64(i),
			At:    (float32(i) + 0.5) / float32(n),
			Pos:   cx,
			Label: it.label,
		})
		yStart := mapY(layout.PlotRect, yMapper.at(it.start))
		yEnd := mapY(layout.PlotRect, yMapper.at(it.end))
		yLo, yHi := min(yStart, yEnd), max(yStart, yEnd)
		rect := RectF{X: cx - barW/2, Y: yLo, W: barW, H: max(yHi-yLo, 2)}
		layout.Bars = append(layout.Bars, BarItemLayout{
			SeriesID:   s.ID,
			Label:      it.label,
			PointIndex: it.idx,
			X:          float64(i),
			Y:          it.delta,
			Rect:       rect,
			Color:      it.col,
		})
		if i+1 < len(items) {
			nextCx := layout.PlotRect.X + (float32(i+1)+0.5)*stepW
			layout.Connectors = append(layout.Connectors, ConnectorLineLayout{
				Start:  PointF{X: rect.X + rect.W, Y: yEnd},
				End:    PointF{X: nextCx - barW/2, Y: yEnd},
				Color:  layout.Colors.AxisLine,
				Dashed: true,
			})
		}
		rectCopy := rect
		detail := fmt.Sprintf("Delta: %s | Total: %s", formatSigned(it.delta, unit), FormatTickValue(it.end, unit))
		if it.isTotal {
			detail = fmt.Sprintf("Total: %s", FormatTickValue(it.end, unit))
		}
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    s.ID,
			SeriesLabel: it.label,
			Kind:        SeriesWaterfall,
			PointIndex:  it.idx,
			X:           float64(i),
			Y:           it.delta,
			PointLabel:  it.label,
			Unit:        unit,
			Screen:      PointF{X: cx, Y: yEnd},
			Bounds:      &rectCopy,
			Color:       it.col,
			DetailLines: []string{detail},
		})
	}

	layout.XAxis = AxisLayout{
		Label:       spec.XAxis.Label,
		Scale:       AxisLinear,
		Min:         0,
		Max:         float64(max(len(items)-1, 0)),
		FormatHint:  NumberFormatTabular,
		Categorical: true,
		Ticks:       xTicks,
	}

	zeroY := mapY(layout.PlotRect, yMapper.at(clampBaselineZero(yMapper)))
	layout.BaselineLines = append(layout.BaselineLines, BaselineLineLayout{
		BaselineMarker: BaselineMarker{ID: "wf-zero", Label: "0", Axis: MarkerAxisY, Value: 0},
		Start:          PointF{X: layout.PlotRect.X, Y: zeroY},
		End:            PointF{X: layout.PlotRect.X + layout.PlotRect.W, Y: zeroY},
		Color:          layout.Colors.AxisLine,
		Dashed:         false,
	})
}

func computeFunnelLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
) {
	initAxislessPlot(layout, SeriesFunnel)

	s := spec.Series[0]
	unit := firstNonEmpty(s.Unit, spec.YAxis.Unit)
	type stage struct {
		idx   int
		label string
		val   float64
		col   theme.RGBA
	}
	var stages []stage
	maxVal := 0.0
	for i, pt := range s.Points {
		if pt.NonFinite || pt.Y == nil {
			layout.NonFiniteCount++
			continue
		}
		v := max(*pt.Y, 0)
		if v > maxVal {
			maxVal = v
		}
		lbl := resolvePointLabel(pt.Label, spec.XAxis.Categories, i, fmt.Sprintf("Stage %d", i+1))
		col := ResolveSeriesColor(palette, pt.ColorToken, i)
		stages = append(stages, stage{idx: i, label: lbl, val: v, col: col})
	}
	if len(stages) == 0 {
		return
	}
	if maxVal <= 0 {
		maxVal = 1
	}

	cx := layout.PlotRect.X + layout.PlotRect.W/2
	maxStageW := layout.PlotRect.W * 0.88
	gap := float32(4)
	stageH := max((layout.PlotRect.H-gap*float32(len(stages)-1))/float32(len(stages)), 16)
	firstVal := stages[0].val

	for i, st := range stages {
		topW := maxStageW * float32(max(st.val/maxVal, 0.14))
		botW := topW
		if i+1 < len(stages) {
			botW = maxStageW * float32(max(stages[i+1].val/maxVal, 0.14))
		} else {
			botW = topW * 0.88
		}
		y0 := layout.PlotRect.Y + float32(i)*(stageH+gap)
		y1 := y0 + stageH

		totalPct := 0.0
		if firstVal > 0 {
			totalPct = (st.val / firstVal) * 100
		}
		stepPct := 100.0
		if i > 0 {
			if stages[i-1].val > 0 {
				stepPct = (st.val / stages[i-1].val) * 100
			} else {
				stepPct = 0
			}
		}

		maxW := max(topW, botW)
		bounds := RectF{X: cx - maxW/2, Y: y0, W: maxW, H: stageH}
		layout.Funnel = append(layout.Funnel, FunnelStageLayout{
			Index:       st.idx,
			Label:       st.label,
			Value:       st.val,
			StepPct:     stepPct,
			TotalPct:    totalPct,
			TopLeft:     PointF{X: cx - topW/2, Y: y0},
			TopRight:    PointF{X: cx + topW/2, Y: y0},
			BottomRight: PointF{X: cx + botW/2, Y: y1},
			BottomLeft:  PointF{X: cx - botW/2, Y: y1},
			Bounds:      bounds,
			Color:       st.col,
			TextColor:   ContrastingLabelColor(palette, st.col),
			Unit:        unit,
		})
		boundsCopy := bounds
		totCopy := totalPct
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    s.ID,
			SeriesLabel: st.label,
			Kind:        SeriesFunnel,
			PointIndex:  st.idx,
			X:           float64(i),
			Y:           st.val,
			PointLabel:  st.label,
			Unit:        unit,
			Screen:      PointF{X: cx, Y: (y0 + y1) / 2},
			Bounds:      &boundsCopy,
			Color:       st.col,
			Percent:     &totCopy,
			DetailLines: []string{
				fmt.Sprintf("%s | Step: %.1f%% | Total: %.1f%%", FormatTickValue(st.val, unit), stepPct, totalPct),
			},
		})
	}
}

func computeHeatmapLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
) {
	layout.PrimaryKind = SeriesHeatmap
	layout.HideAxes = true
	layout.HideAxisSummary = true

	var cells []HeatCell
	if len(spec.HeatCells) > 0 {
		cells = append(cells, spec.HeatCells...)
	} else {
		for si, s := range spec.Series {
			for pi, pt := range s.Points {
				r, c := pt.Row, pt.Col
				if r == 0 && c == 0 && (si > 0 || pi > 0) {
					r = si
					c = pi
				}
				var val *float64
				if !pt.NonFinite && pt.Y != nil {
					v := *pt.Y
					val = &v
				}
				cells = append(cells, HeatCell{Row: r, Col: c, Value: val, Label: pt.Label})
			}
		}
	}

	rows := len(spec.RowLabels)
	cols := len(spec.ColLabels)
	if len(spec.YAxis.Categories) > rows {
		rows = len(spec.YAxis.Categories)
	}
	if len(spec.XAxis.Categories) > cols {
		cols = len(spec.XAxis.Categories)
	}
	for _, cell := range cells {
		if cell.Row+1 > rows {
			rows = cell.Row + 1
		}
		if cell.Col+1 > cols {
			cols = cell.Col + 1
		}
	}
	if rows == 0 || cols == 0 {
		layout.Heatmap = &HeatmapLayout{}
		return
	}

	rowNames := make([]string, rows)
	for r := 0; r < rows; r++ {
		switch {
		case r < len(spec.RowLabels) && spec.RowLabels[r] != "":
			rowNames[r] = spec.RowLabels[r]
		case r < len(spec.YAxis.Categories) && spec.YAxis.Categories[r] != "":
			rowNames[r] = spec.YAxis.Categories[r]
		case r < len(spec.Series) && spec.Series[r].Label != "":
			rowNames[r] = spec.Series[r].Label
		default:
			rowNames[r] = fmt.Sprintf("R%d", r+1)
		}
	}
	colNames := make([]string, cols)
	for c := 0; c < cols; c++ {
		switch {
		case c < len(spec.ColLabels) && spec.ColLabels[c] != "":
			colNames[c] = spec.ColLabels[c]
		case c < len(spec.XAxis.Categories) && spec.XAxis.Categories[c] != "":
			colNames[c] = spec.XAxis.Categories[c]
		default:
			colNames[c] = fmt.Sprintf("C%d", c+1)
		}
	}

	padLeft := estimateLeftLabelPadding(rowNames, 44, 116)
	padTop := float32(26)
	plotW := max(layout.Width-padLeft-defaultPaddingRight, minPlotExtentDIP)
	plotH := max(layout.Height-padTop-defaultPaddingTop, minPlotExtentDIP)
	layout.PlotRect = RectF{X: padLeft, Y: padTop, W: plotW, H: plotH}

	minV, maxV := math.MaxFloat64, -math.MaxFloat64
	hasVal := false
	cellMap := make(map[[2]int]HeatCell, len(cells))
	for _, cell := range cells {
		cellMap[[2]int{cell.Row, cell.Col}] = cell
		if cell.Value != nil {
			hasVal = true
			if *cell.Value < minV {
				minV = *cell.Value
			}
			if *cell.Value > maxV {
				maxV = *cell.Value
			}
		}
	}
	if !hasVal {
		minV, maxV = 0, 1
	}

	cellW := plotW / float32(cols)
	cellH := plotH / float32(rows)
	gap := float32(2)

	hm := &HeatmapLayout{
		Rows:     rows,
		Cols:     cols,
		MinValue: minV,
		MaxValue: maxV,
	}
	for r := 0; r < rows; r++ {
		hm.RowLabels = append(hm.RowLabels, TickLayout{
			Value: float64(r),
			Pos:   layout.PlotRect.Y + (float32(r)+0.5)*cellH,
			Label: rowNames[r],
		})
	}
	for c := 0; c < cols; c++ {
		hm.ColLabels = append(hm.ColLabels, TickLayout{
			Value: float64(c),
			Pos:   layout.PlotRect.X + (float32(c)+0.5)*cellW,
			Label: colNames[c],
		})
	}

	unit := spec.YAxis.Unit
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			hc, exists := cellMap[[2]int{r, c}]
			rect := RectF{
				X: layout.PlotRect.X + float32(c)*cellW + gap/2,
				Y: layout.PlotRect.Y + float32(r)*cellH + gap/2,
				W: max(cellW-gap, 2),
				H: max(cellH-gap, 2),
			}
			var fill theme.RGBA
			var norm float64
			var text string
			var valCopy *float64
			var hitY float64
			if exists && hc.Value != nil {
				v := *hc.Value
				valCopy = &v
				hitY = v
				if maxV > minV {
					norm = (v - minV) / (maxV - minV)
				} else {
					norm = 0.5
				}
				fill = ResolveHeatmapColor(palette, norm)
				text = FormatTickValue(v, "")
			} else {
				fill = ResolveHeatmapEmptyColor(palette)
				text = "\u2014"
			}
			textCol := ContrastingLabelColor(palette, fill)
			hm.Cells = append(hm.Cells, HeatmapCellLayout{
				Row:       r,
				Col:       c,
				RowLabel:  rowNames[r],
				ColLabel:  colNames[c],
				Value:     valCopy,
				Norm:      norm,
				Rect:      rect,
				Color:     fill,
				TextColor: textCol,
				Text:      text,
			})
			rectCopy := rect
			detail := fmt.Sprintf("%s \u00d7 %s: %s", rowNames[r], colNames[c], text)
			if valCopy != nil && unit != "" {
				detail = fmt.Sprintf("%s \u00d7 %s: %s", rowNames[r], colNames[c], FormatTickValue(*valCopy, unit))
			}
			layout.HitTargets = append(layout.HitTargets, HitTarget{
				SeriesID:    "heatmap",
				SeriesLabel: rowNames[r],
				Kind:        SeriesHeatmap,
				PointIndex:  r*cols + c,
				X:           float64(c),
				Y:           hitY,
				PointLabel:  colNames[c],
				Unit:        unit,
				Screen:      PointF{X: rect.X + rect.W/2, Y: rect.Y + rect.H/2},
				Bounds:      &rectCopy,
				Color:       fill,
				DetailLines: []string{detail},
			})
		}
	}

	layout.Heatmap = hm
}

func computeGanttLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
	tickCountX int,
) {
	layout.PrimaryKind = SeriesGantt
	type task struct {
		seriesID string
		idx      int
		label    string
		start    float64
		end      float64
		progress float64
		col      theme.RGBA
		unit     string
	}
	var tasks []task
	var xs []float64
	for si, s := range spec.Series {
		col := ResolveSeriesColor(palette, s.ColorToken, si)
		hidden := opts.HiddenSeries[s.ID]
		if len(spec.Series) > 1 {
			layout.Legend = append(layout.Legend, LegendEntry{
				SeriesID: s.ID,
				Label:    s.Label,
				Kind:     SeriesGantt,
				RunID:    s.RunID,
				Color:    col,
				Hidden:   hidden,
			})
		}
		if hidden {
			continue
		}
		unit := firstNonEmpty(s.Unit, spec.XAxis.Unit)
		for pi, pt := range s.Points {
			if pt.NonFinite {
				layout.NonFiniteCount++
				continue
			}
			var startV, endV float64
			if pt.Range != nil {
				startV, endV = pt.Range.Start, pt.Range.End
			} else if pt.Y != nil {
				startV = pt.X
				if *pt.Y > pt.X {
					endV = *pt.Y
				} else {
					endV = pt.X + max(*pt.Y, 0)
				}
			} else {
				continue
			}
			if endV < startV {
				startV, endV = endV, startV
			}
			prog := 0.0
			if pt.Progress != nil {
				prog = *pt.Progress
				if prog > 1 {
					prog = prog / 100
				}
				prog = clamp01(prog)
			}
			lbl := resolvePointLabel(pt.Label, spec.YAxis.Categories, pi, fmt.Sprintf("%s #%d", s.Label, pi+1))
			tCol := col
			if pt.ColorToken != "" {
				tCol = ResolveSeriesColor(palette, pt.ColorToken, len(tasks))
			} else if len(spec.Series) == 1 {
				tCol = ResolveSeriesColor(palette, "", len(tasks))
			}
			xs = append(xs, startV, endV)
			tasks = append(tasks, task{
				seriesID: s.ID,
				idx:      pi,
				label:    lbl,
				start:    startV,
				end:      endV,
				progress: prog,
				col:      tCol,
				unit:     unit,
			})
		}
	}

	rowLabels := make([]string, len(tasks))
	for i, t := range tasks {
		rowLabels[i] = t.label
	}
	padLeft := estimateLeftLabelPadding(rowLabels, defaultPaddingLeft, 136)
	_, plotH := setCartesianPlotRect(layout, padLeft)

	xSpec := spec.XAxis
	xSpec.Scale = effectiveAxisScale(xSpec.Scale)
	xMin, xMax := resolveDomain(xSpec, xs, false, false)
	xMapper := newAxisMapper(xSpec.Scale, xMin, xMax)
	layout.XAxis = buildAxisLayout(xSpec, xMapper, tickCountX, layout.PlotRect, true)

	rowStep := plotH / float32(max(len(tasks), 1))
	barH := clampF32(rowStep*0.58, 10, 26)
	yTicks := make([]TickLayout, 0, len(tasks))

	for i, tk := range tasks {
		cy := layout.PlotRect.Y + (float32(i)+0.5)*rowStep
		yTicks = append(yTicks, TickLayout{Value: float64(i), Pos: cy, Label: tk.label})
		x0 := mapX(layout.PlotRect, xMapper.at(tk.start))
		x1 := mapX(layout.PlotRect, xMapper.at(tk.end))
		rect := RectF{X: x0, Y: cy - barH/2, W: max(x1-x0, 4), H: barH}
		var progRect *RectF
		if tk.progress > 0 {
			pr := RectF{X: rect.X, Y: rect.Y, W: max(rect.W*float32(tk.progress), 2), H: rect.H}
			progRect = &pr
		}
		trackCol := AreaFillColor(tk.col, 32)
		if progRect == nil {
			trackCol = tk.col
		}
		layout.Gantt = append(layout.Gantt, GanttItemLayout{
			SeriesID:     tk.seriesID,
			Index:        tk.idx,
			Label:        tk.label,
			Start:        tk.start,
			End:          tk.end,
			Progress:     tk.progress,
			Rect:         rect,
			ProgressRect: progRect,
			Color:        tk.col,
			TrackColor:   trackCol,
			Unit:         tk.unit,
		})
		rectCopy := rect
		detail := fmt.Sprintf("%s \u2192 %s", FormatTickValue(tk.start, tk.unit), FormatTickValue(tk.end, tk.unit))
		if tk.progress > 0 {
			detail += fmt.Sprintf(" (%.0f%%)", tk.progress*100)
		}
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    tk.seriesID,
			SeriesLabel: tk.label,
			Kind:        SeriesGantt,
			PointIndex:  tk.idx,
			X:           tk.start,
			Y:           tk.end - tk.start,
			PointLabel:  tk.label,
			Unit:        tk.unit,
			Screen:      PointF{X: rect.X + rect.W/2, Y: cy},
			Bounds:      &rectCopy,
			Color:       tk.col,
			DetailLines: []string{detail},
		})
	}

	layout.YAxis = AxisLayout{
		Label:       spec.YAxis.Label,
		Scale:       AxisLinear,
		Categorical: true,
		Ticks:       yTicks,
	}
}

func computeDistributionLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
	tickCountY int,
) {
	layout.PrimaryKind = SeriesDistribution
	plotW, _ := setCartesianPlotRect(layout, defaultPaddingLeft)

	type boxItem struct {
		seriesID string
		idx      int
		label    string
		box      BoxPoint
		col      theme.RGBA
		unit     string
	}
	var items []boxItem
	var ys []float64

	for si, s := range spec.Series {
		col := ResolveSeriesColor(palette, s.ColorToken, si)
		hidden := opts.HiddenSeries[s.ID]
		if len(spec.Series) > 1 {
			layout.Legend = append(layout.Legend, LegendEntry{
				SeriesID: s.ID,
				Label:    s.Label,
				Kind:     SeriesDistribution,
				RunID:    s.RunID,
				Color:    col,
				Hidden:   hidden,
			})
		}
		if hidden {
			continue
		}
		unit := firstNonEmpty(s.Unit, spec.YAxis.Unit)
		hasExplicitBox := false
		for _, pt := range s.Points {
			if pt.Box != nil {
				hasExplicitBox = true
				break
			}
		}
		if hasExplicitBox {
			for pi, pt := range s.Points {
				if pt.Box == nil {
					continue
				}
				lbl := resolvePointLabel(pt.Label, spec.XAxis.Categories, pi, fmt.Sprintf("Group %d", pi+1))
				bCol := col
				if pt.ColorToken != "" {
					bCol = ResolveSeriesColor(palette, pt.ColorToken, len(items))
				} else if len(spec.Series) == 1 {
					bCol = ResolveSeriesColor(palette, "", len(items))
				}
				ys = append(ys, pt.Box.Min, pt.Box.Max)
				items = append(items, boxItem{
					seriesID: s.ID, idx: pi, label: lbl, box: *pt.Box, col: bCol, unit: unit,
				})
			}
		} else {
			var samples []float64
			for _, pt := range s.Points {
				if pt.NonFinite || pt.Y == nil {
					layout.NonFiniteCount++
					continue
				}
				samples = append(samples, *pt.Y)
			}
			if len(samples) > 0 {
				bp := computeBoxQuartiles(samples)
				ys = append(ys, bp.Min, bp.Max)
				items = append(items, boxItem{
					seriesID: s.ID, idx: si, label: s.Label, box: bp, col: col, unit: unit,
				})
			}
		}
	}

	ySpec := spec.YAxis
	ySpec.Scale = effectiveAxisScale(ySpec.Scale)
	yMin, yMax := resolveDomain(ySpec, ys, false, false)
	yMapper := newAxisMapper(ySpec.Scale, yMin, yMax)
	layout.YAxis = buildAxisLayout(ySpec, yMapper, tickCountY, layout.PlotRect, false)

	n := max(len(items), 1)
	stepW := plotW / float32(n)
	boxW := clampF32(stepW*0.48, 12, 46)
	xTicks := make([]TickLayout, 0, len(items))

	for i, it := range items {
		cx := layout.PlotRect.X + (float32(i)+0.5)*stepW
		xTicks = append(xTicks, TickLayout{Value: float64(i), Pos: cx, Label: it.label})
		minY := mapY(layout.PlotRect, yMapper.at(it.box.Min))
		q1Y := mapY(layout.PlotRect, yMapper.at(it.box.Q1))
		medY := mapY(layout.PlotRect, yMapper.at(it.box.Median))
		q3Y := mapY(layout.PlotRect, yMapper.at(it.box.Q3))
		maxY := mapY(layout.PlotRect, yMapper.at(it.box.Max))
		rect := RectF{X: cx - boxW/2, Y: q3Y, W: boxW, H: max(q1Y-q3Y, 2)}
		layout.Distributions = append(layout.Distributions, BoxWhiskerLayout{
			SeriesID: it.seriesID,
			Index:    it.idx,
			Label:    it.label,
			Box:      it.box,
			CenterX:  cx,
			MinY:     minY,
			Q1Y:      q1Y,
			MedianY:  medY,
			Q3Y:      q3Y,
			MaxY:     maxY,
			BoxRect:  rect,
			Color:    it.col,
			Fill:     AreaFillColor(it.col, 28),
			Unit:     it.unit,
		})
		hitBounds := RectF{X: cx - boxW/2, Y: maxY, W: boxW, H: max(minY-maxY, 4)}
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    it.seriesID,
			SeriesLabel: it.label,
			Kind:        SeriesDistribution,
			PointIndex:  it.idx,
			X:           float64(i),
			Y:           it.box.Median,
			PointLabel:  it.label,
			Unit:        it.unit,
			Screen:      PointF{X: cx, Y: medY},
			Bounds:      &hitBounds,
			Color:       it.col,
			DetailLines: []string{
				fmt.Sprintf("Min %s | Q1 %s | Med %s",
					FormatTickValue(it.box.Min, it.unit),
					FormatTickValue(it.box.Q1, it.unit),
					FormatTickValue(it.box.Median, it.unit)),
				fmt.Sprintf("Q3 %s | Max %s",
					FormatTickValue(it.box.Q3, it.unit),
					FormatTickValue(it.box.Max, it.unit)),
			},
		})
	}

	layout.XAxis = AxisLayout{
		Label:       spec.XAxis.Label,
		Scale:       AxisLinear,
		Categorical: true,
		Ticks:       xTicks,
	}
}

func computeBoxQuartiles(vals []float64) BoxPoint {
	sorted := append([]float64(nil), vals...)
	sort.Float64s(sorted)
	q := func(p float64) float64 {
		if len(sorted) == 1 {
			return sorted[0]
		}
		pos := p * float64(len(sorted)-1)
		lo := int(math.Floor(pos))
		hi := int(math.Ceil(pos))
		if lo == hi {
			return sorted[lo]
		}
		frac := pos - float64(lo)
		return sorted[lo]*(1-frac) + sorted[hi]*frac
	}
	return BoxPoint{
		Min:    sorted[0],
		Q1:     q(0.25),
		Median: q(0.5),
		Q3:     q(0.75),
		Max:    sorted[len(sorted)-1],
	}
}

func computeDumbbellLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	tickCountX int,
) {
	layout.PrimaryKind = SeriesDumbbell
	s := spec.Series[0]
	unit := firstNonEmpty(s.Unit, spec.XAxis.Unit)
	type item struct {
		idx   int
		label string
		start float64
		end   float64
	}
	var items []item
	var xs []float64
	for i, pt := range s.Points {
		if pt.NonFinite {
			layout.NonFiniteCount++
			continue
		}
		var startV, endV float64
		switch {
		case pt.Range != nil:
			startV, endV = pt.Range.Start, pt.Range.End
		case pt.Low != nil && pt.High != nil:
			startV, endV = *pt.Low, *pt.High
		case pt.Y != nil:
			startV, endV = pt.X, *pt.Y
		default:
			continue
		}
		lbl := resolvePointLabel(pt.Label, spec.YAxis.Categories, i, fmt.Sprintf("Item %d", i+1))
		xs = append(xs, startV, endV)
		items = append(items, item{idx: i, label: lbl, start: startV, end: endV})
	}

	labels := make([]string, len(items))
	for i, it := range items {
		labels[i] = it.label
	}
	padLeft := estimateLeftLabelPadding(labels, defaultPaddingLeft, 132)
	_, plotH := setCartesianPlotRect(layout, padLeft)

	xSpec := spec.XAxis
	xSpec.Scale = effectiveAxisScale(xSpec.Scale)
	xMin, xMax := resolveDomain(xSpec, xs, false, false)
	xMapper := newAxisMapper(xSpec.Scale, xMin, xMax)
	layout.XAxis = buildAxisLayout(xSpec, xMapper, tickCountX, layout.PlotRect, true)

	rowStep := plotH / float32(max(len(items), 1))
	yTicks := make([]TickLayout, 0, len(items))
	startCol := resolvePalette(palette).Neutral6.Solid()

	for i, it := range items {
		cy := layout.PlotRect.Y + (float32(i)+0.5)*rowStep
		yTicks = append(yTicks, TickLayout{Value: float64(i), Pos: cy, Label: it.label})
		sx := mapX(layout.PlotRect, xMapper.at(it.start))
		ex := mapX(layout.PlotRect, xMapper.at(it.end))
		delta := it.end - it.start
		endCol := ResolveDeltaColor(palette, delta, spec.GoodWhen)
		if spec.GoodWhen == GoodWhenNeutral {
			endCol = resolvePalette(palette).Raw.Accent.Solid()
		}
		lineCol := AreaFillColor(endCol, 70)
		bounds := RectF{X: min(sx, ex) - 6, Y: cy - 8, W: max(float32(math.Abs(float64(ex-sx)))+12, 12), H: 16}
		layout.Dumbbells = append(layout.Dumbbells, DumbbellItemLayout{
			SeriesID:   s.ID,
			Index:      it.idx,
			Label:      it.label,
			StartVal:   it.start,
			EndVal:     it.end,
			StartPos:   PointF{X: sx, Y: cy},
			EndPos:     PointF{X: ex, Y: cy},
			StartColor: startCol,
			EndColor:   endCol,
			LineColor:  lineCol,
			Bounds:     bounds,
			Unit:       unit,
		})
		boundsCopy := bounds
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    s.ID,
			SeriesLabel: it.label,
			Kind:        SeriesDumbbell,
			PointIndex:  it.idx,
			X:           it.start,
			Y:           it.end,
			PointLabel:  it.label,
			Unit:        unit,
			Screen:      PointF{X: ex, Y: cy},
			Bounds:      &boundsCopy,
			Color:       endCol,
			DetailLines: []string{
				fmt.Sprintf("%s \u2192 %s (%s)",
					FormatTickValue(it.start, unit),
					FormatTickValue(it.end, unit),
					formatSigned(delta, unit)),
			},
		})
	}
	layout.YAxis = AxisLayout{Label: spec.YAxis.Label, Scale: AxisLinear, Categorical: true, Ticks: yTicks}
}

func computeIntervalsLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
	tickCountX int,
) {
	layout.PrimaryKind = SeriesIntervals
	type item struct {
		seriesID string
		idx      int
		label    string
		low      float64
		center   float64
		high     float64
		col      theme.RGBA
		unit     string
	}
	var items []item
	var xs []float64
	for si, s := range spec.Series {
		col := ResolveSeriesColor(palette, s.ColorToken, si)
		hidden := opts.HiddenSeries[s.ID]
		if len(spec.Series) > 1 {
			layout.Legend = append(layout.Legend, LegendEntry{
				SeriesID: s.ID, Label: s.Label, Kind: SeriesIntervals, Color: col, Hidden: hidden,
			})
		}
		if hidden {
			continue
		}
		unit := firstNonEmpty(s.Unit, spec.XAxis.Unit)
		for pi, pt := range s.Points {
			if pt.NonFinite {
				layout.NonFiniteCount++
				continue
			}
			var lo, mid, hi float64
			switch {
			case pt.Low != nil && pt.High != nil:
				lo, hi = *pt.Low, *pt.High
				if pt.Y != nil {
					mid = *pt.Y
				} else {
					mid = (lo + hi) / 2
				}
			case pt.Range != nil:
				lo, hi = min(pt.Range.Start, pt.Range.End), max(pt.Range.Start, pt.Range.End)
				if pt.Y != nil {
					mid = *pt.Y
				} else {
					mid = (lo + hi) / 2
				}
			case pt.Y != nil:
				lo, mid, hi = *pt.Y, *pt.Y, *pt.Y
			default:
				continue
			}
			lbl := resolvePointLabel(pt.Label, spec.YAxis.Categories, pi, fmt.Sprintf("Row %d", len(items)+1))
			c := col
			if pt.ColorToken != "" {
				c = ResolveSeriesColor(palette, pt.ColorToken, len(items))
			}
			xs = append(xs, lo, mid, hi)
			items = append(items, item{
				seriesID: s.ID, idx: pi, label: lbl, low: lo, center: mid, high: hi, col: c, unit: unit,
			})
		}
	}
	for _, m := range spec.BaselineMarkers {
		if m.Axis == MarkerAxisX {
			xs = append(xs, m.Value)
		}
	}

	labels := make([]string, len(items))
	for i, it := range items {
		labels[i] = it.label
	}
	padLeft := estimateLeftLabelPadding(labels, defaultPaddingLeft, 132)
	_, plotH := setCartesianPlotRect(layout, padLeft)

	xSpec := spec.XAxis
	xSpec.Scale = effectiveAxisScale(xSpec.Scale)
	xMin, xMax := resolveDomain(xSpec, xs, false, false)
	xMapper := newAxisMapper(xSpec.Scale, xMin, xMax)
	layout.XAxis = buildAxisLayout(xSpec, xMapper, tickCountX, layout.PlotRect, true)

	for _, m := range spec.BaselineMarkers {
		if m.Axis == MarkerAxisX {
			px := mapX(layout.PlotRect, xMapper.at(m.Value))
			layout.BaselineLines = append(layout.BaselineLines, BaselineLineLayout{
				BaselineMarker: m,
				Start:          PointF{X: px, Y: layout.PlotRect.Y},
				End:            PointF{X: px, Y: layout.PlotRect.Y + layout.PlotRect.H},
				Color:          layout.Colors.BaselineLine,
				Dashed:         !m.IsPrimary,
			})
		}
	}

	rowStep := plotH / float32(max(len(items), 1))
	yTicks := make([]TickLayout, 0, len(items))
	for i, it := range items {
		cy := layout.PlotRect.Y + (float32(i)+0.5)*rowStep
		yTicks = append(yTicks, TickLayout{Value: float64(i), Pos: cy, Label: it.label})
		lx := mapX(layout.PlotRect, xMapper.at(it.low))
		cx := mapX(layout.PlotRect, xMapper.at(it.center))
		hx := mapX(layout.PlotRect, xMapper.at(it.high))
		bounds := RectF{X: lx - 4, Y: cy - 8, W: max(hx-lx+8, 12), H: 16}
		layout.Intervals = append(layout.Intervals, IntervalItemLayout{
			SeriesID: it.seriesID,
			Index:    it.idx,
			Label:    it.label,
			Low:      it.low,
			Center:   it.center,
			High:     it.high,
			LowPos:   PointF{X: lx, Y: cy},
			CenterPt: PointF{X: cx, Y: cy},
			HighPos:  PointF{X: hx, Y: cy},
			Color:    it.col,
			Bounds:   bounds,
			Unit:     it.unit,
		})
		boundsCopy := bounds
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    it.seriesID,
			SeriesLabel: it.label,
			Kind:        SeriesIntervals,
			PointIndex:  it.idx,
			X:           it.center,
			Y:           it.center,
			PointLabel:  it.label,
			Unit:        it.unit,
			Screen:      PointF{X: cx, Y: cy},
			Bounds:      &boundsCopy,
			Color:       it.col,
			DetailLines: []string{
				fmt.Sprintf("%s [%s .. %s]",
					FormatTickValue(it.center, it.unit),
					FormatTickValue(it.low, it.unit),
					FormatTickValue(it.high, it.unit)),
			},
		})
	}
	layout.YAxis = AxisLayout{Label: spec.YAxis.Label, Scale: AxisLinear, Categorical: true, Ticks: yTicks}
}

func computeStatusTimelineLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
) {
	layout.PrimaryKind = SeriesStatusTimeline
	layout.HideAxes = true
	layout.HideAxisSummary = true

	type rawRow struct {
		id    string
		label string
		cells []StatusCell
	}
	var rows []rawRow
	if len(spec.Series) > 0 {
		for _, s := range spec.Series {
			cells := make([]StatusCell, 0, len(s.Points))
			for i, pt := range s.Points {
				st := pt.State
				if st == "" && pt.Y != nil {
					if *pt.Y >= 1 {
						st = "ok"
					} else if *pt.Y > 0 {
						st = "degraded"
					} else {
						st = "down"
					}
				}
				lbl := pt.Label
				if lbl == "" && i < len(spec.XAxis.Categories) {
					lbl = spec.XAxis.Categories[i]
				}
				if lbl == "" {
					lbl = fmt.Sprintf("#%d", i+1)
				}
				val := ""
				if pt.Y != nil {
					val = FormatTickValue(*pt.Y, s.Unit)
				}
				cells = append(cells, StatusCell{Label: lbl, State: st, Value: val})
			}
			if len(cells) == 0 && len(spec.StatusCells) > 0 {
				cells = append(cells, spec.StatusCells...)
			}
			rows = append(rows, rawRow{id: s.ID, label: s.Label, cells: cells})
		}
	} else if len(spec.StatusCells) > 0 {
		rows = append(rows, rawRow{id: "status", label: spec.Title, cells: spec.StatusCells})
	}

	if len(rows) == 0 {
		return
	}
	labels := make([]string, len(rows))
	for i, r := range rows {
		labels[i] = r.label
	}
	padLeft := estimateLeftLabelPadding(labels, 56, 128)
	padRight := float32(62)
	plotW := max(layout.Width-padLeft-padRight, minPlotExtentDIP)
	plotH := max(layout.Height-2*defaultPaddingTop, minPlotExtentDIP)
	layout.PlotRect = RectF{X: padLeft, Y: defaultPaddingTop, W: plotW, H: plotH}

	rowStep := plotH / float32(len(rows))
	barH := clampF32(rowStep*0.62, 14, 28)

	for ri, r := range rows {
		cy := layout.PlotRect.Y + (float32(ri)+0.5)*rowStep
		n := max(len(r.cells), 1)
		gap := float32(2)
		if n > 40 {
			gap = 1
		}
		cellW := max((plotW-gap*float32(n-1))/float32(n), 2)
		okCount := 0
		rowOut := StatusTimelineRow{
			SeriesID: r.id,
			Label:    r.label,
			LabelY:   cy,
		}
		for ci, c := range r.cells {
			if checksSeverityRank(c.State) == 3 {
				okCount++
			}
			col := ResolveStatusColor(palette, c.State)
			rect := RectF{
				X: layout.PlotRect.X + float32(ci)*(cellW+gap),
				Y: cy - barH/2,
				W: cellW,
				H: barH,
			}
			rowOut.Cells = append(rowOut.Cells, StatusCellLayout{
				Index: ci,
				Label: c.Label,
				State: c.State,
				Value: c.Value,
				Rect:  rect,
				Color: col,
			})
			rectCopy := rect
			detail := fmt.Sprintf("%s: %s", c.Label, c.State)
			if c.Value != "" {
				detail += " (" + c.Value + ")"
			}
			layout.HitTargets = append(layout.HitTargets, HitTarget{
				SeriesID:    r.id,
				SeriesLabel: r.label,
				Kind:        SeriesStatusTimeline,
				PointIndex:  ci,
				X:           float64(ci),
				Y:           float64(checksSeverityRank(c.State)),
				PointLabel:  c.Label,
				Screen:      PointF{X: rect.X + rect.W/2, Y: cy},
				Bounds:      &rectCopy,
				Color:       col,
				DetailLines: []string{detail},
			})
		}
		avail := 0.0
		if len(r.cells) > 0 {
			avail = float64(okCount) / float64(len(r.cells)) * 100
		}
		rowOut.AvailabilityPct = avail
		rowOut.AvailabilityStr = fmt.Sprintf("%.1f%%", avail)
		layout.StatusRows = append(layout.StatusRows, rowOut)
	}
}

func computeLeaderboardLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
) {
	layout.PrimaryKind = SeriesLeaderboard
	layout.HideAxes = true
	layout.HideAxisSummary = true

	s := spec.Series[0]
	unit := firstNonEmpty(s.Unit, spec.XAxis.Unit)
	type entry struct {
		idx   int
		label string
		val   float64
		delta *float64
		col   theme.RGBA
	}
	var entries []entry
	maxVal := 0.0
	for i, pt := range s.Points {
		if pt.NonFinite || pt.Y == nil {
			layout.NonFiniteCount++
			continue
		}
		v := max(*pt.Y, 0)
		if v > maxVal {
			maxVal = v
		}
		lbl := strings.TrimSpace(pt.Label)
		if lbl == "" && i < len(spec.XAxis.Categories) {
			lbl = spec.XAxis.Categories[i]
		}
		if lbl == "" {
			lbl = fmt.Sprintf("#%d", i+1)
		}
		col := ResolveSeriesColor(palette, firstNonEmpty(pt.ColorToken, s.ColorToken), i)
		entries = append(entries, entry{idx: i, label: lbl, val: v, delta: pt.Delta, col: col})
	}
	if len(entries) == 0 {
		return
	}
	if maxVal <= 0 {
		maxVal = 1
	}

	labels := make([]string, len(entries))
	for i, e := range entries {
		labels[i] = fmt.Sprintf("#%d %s", i+1, e.label)
	}
	padLeft := estimateLeftLabelPadding(labels, 76, 152)
	padRight := float32(96)
	plotW := max(layout.Width-padLeft-padRight, minPlotExtentDIP)
	plotH := max(layout.Height-2*defaultPaddingTop, minPlotExtentDIP)
	layout.PlotRect = RectF{X: padLeft, Y: defaultPaddingTop, W: plotW, H: plotH}

	rowStep := plotH / float32(len(entries))
	barH := clampF32(rowStep*0.48, 10, 20)

	for i, e := range entries {
		cy := layout.PlotRect.Y + (float32(i)+0.5)*rowStep
		track := RectF{X: layout.PlotRect.X, Y: cy - barH/2, W: plotW, H: barH}
		fillW := max(plotW*float32(e.val/maxVal), 2)
		fill := RectF{X: track.X, Y: track.Y, W: fillW, H: barH}
		valText := FormatTickValue(e.val, unit)
		deltaText := ""
		deltaCol := layout.Colors.SubText
		if e.delta != nil {
			deltaText = formatSigned(*e.delta, "")
			deltaCol = ResolveDeltaColor(palette, *e.delta, spec.GoodWhen)
		}
		layout.Leaderboard = append(layout.Leaderboard, LeaderboardRowLayout{
			Rank:       i + 1,
			Label:      e.label,
			Value:      e.val,
			Delta:      e.delta,
			DeltaText:  deltaText,
			DeltaColor: deltaCol,
			TrackRect:  track,
			FillRect:   fill,
			Color:      e.col,
			ValueText:  valText,
			Unit:       unit,
		})
		trackCopy := track
		detail := fmt.Sprintf("#%d %s: %s", i+1, e.label, valText)
		if deltaText != "" {
			detail += " (" + deltaText + ")"
		}
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    s.ID,
			SeriesLabel: e.label,
			Kind:        SeriesLeaderboard,
			PointIndex:  e.idx,
			X:           float64(i + 1),
			Y:           e.val,
			PointLabel:  e.label,
			Unit:        unit,
			Screen:      PointF{X: fill.X + fill.W, Y: cy},
			Bounds:      &trackCopy,
			Color:       e.col,
			DetailLines: []string{detail},
		})
	}
}

func computeSparklineLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
) {
	layout.PrimaryKind = SeriesSparkline
	layout.HideAxes = true
	layout.HideAxisSummary = true
	pad := float32(8)
	layout.PlotRect = RectF{
		X: pad,
		Y: pad,
		W: max(layout.Width-2*pad, minPlotExtentDIP),
		H: max(layout.Height-2*pad, minPlotExtentDIP),
	}

	s := spec.Series[0]
	col := ResolveSeriesColor(palette, s.ColorToken, 0)
	unit := firstNonEmpty(s.Unit, spec.YAxis.Unit)
	var xs, ys []float64
	var validPts []ChartPoint
	for _, pt := range s.Points {
		if pt.NonFinite || pt.Y == nil {
			layout.NonFiniteCount++
			continue
		}
		xs = append(xs, pt.X)
		ys = append(ys, *pt.Y)
		validPts = append(validPts, pt)
	}
	if len(validPts) == 0 {
		layout.Sparkline = &SparklineLayout{Color: col, FillColor: AreaFillColor(col, 22)}
		return
	}

	minX, maxX := mychart.Extent(xs...)
	if minX == maxX {
		maxX = minX + 1
	}
	minY, maxY := mychart.Extent(ys...)
	if minY == maxY {
		minY -= 1
		maxY += 1
	}
	xMapper := newAxisMapper(AxisLinear, minX, maxX)
	yMapper := newAxisMapper(AxisLinear, minY, maxY)

	pts := make([]PointF, 0, len(validPts))
	for i, pt := range validPts {
		p := PointF{
			X: mapX(layout.PlotRect, xMapper.at(pt.X)),
			Y: mapY(layout.PlotRect, yMapper.at(*pt.Y)),
		}
		pts = append(pts, p)
		lbl := pt.Label
		if lbl == "" {
			lbl = FormatTickValue(pt.X, "")
		}
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    s.ID,
			SeriesLabel: s.Label,
			Kind:        SeriesSparkline,
			PointIndex:  i,
			X:           pt.X,
			Y:           *pt.Y,
			PointLabel:  lbl,
			Unit:        unit,
			Screen:      p,
			Color:       col,
			DetailLines: []string{fmt.Sprintf("%s: %s", lbl, FormatTickValue(*pt.Y, unit))},
		})
	}
	area := make([]PointF, 0, len(pts)+2)
	area = append(area, pts...)
	bottomY := layout.PlotRect.Y + layout.PlotRect.H
	area = append(area, PointF{X: pts[len(pts)-1].X, Y: bottomY}, PointF{X: pts[0].X, Y: bottomY})
	last := pts[len(pts)-1]
	layout.Sparkline = &SparklineLayout{
		Points:    pts,
		Area:      area,
		Color:     col,
		FillColor: AreaFillColor(col, 22),
		MinVal:    minY,
		MaxVal:    maxY,
		LastVal:   *validPts[len(validPts)-1].Y,
		LastPoint: &last,
	}
}

func resolveRowCategoryLabels(spec ChartSpec, series []ChartSeries, n int) []string {
	labels := make([]string, n)
	for i := 0; i < n; i++ {
		switch {
		case i < len(spec.YAxis.Categories) && strings.TrimSpace(spec.YAxis.Categories[i]) != "":
			labels[i] = strings.TrimSpace(spec.YAxis.Categories[i])
		case i < len(spec.XAxis.Categories) && strings.TrimSpace(spec.XAxis.Categories[i]) != "":
			labels[i] = strings.TrimSpace(spec.XAxis.Categories[i])
		default:
			for _, s := range series {
				if i < len(s.Points) && strings.TrimSpace(s.Points[i].Label) != "" {
					labels[i] = strings.TrimSpace(s.Points[i].Label)
					break
				}
			}
			if labels[i] == "" {
				labels[i] = fmt.Sprintf("#%d", i+1)
			}
		}
	}
	return labels
}

func formatSigned(v float64, unit string) string {
	if v > 0 {
		return "+" + FormatTickValue(v, unit)
	}
	if v < 0 {
		return "\u2212" + FormatTickValue(-v, unit)
	}
	return FormatTickValue(0, unit)
}

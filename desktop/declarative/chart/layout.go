package chart

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	mychart "github.com/egoist/mygo/ui/chart"
)

const (
	defaultChartWidthDIP  float32 = 560
	defaultChartHeightDIP float32 = 260
	defaultPaddingLeft    float32 = 56
	defaultPaddingRight   float32 = 18
	defaultPaddingTop     float32 = 14
	defaultPaddingBottom  float32 = 34
	defaultTickCount              = 5
	defaultPointRadiusDIP float32 = 4.0
	defaultLineWidthDIP   float32 = 2.0
	defaultHitRadiusDIP   float32 = 16.0
	minPlotExtentDIP      float32 = 24.0
)

type RectF struct {
	X float32
	Y float32
	W float32
	H float32
}

func (r RectF) Contains(px, py float32) bool {
	return px >= r.X && px <= r.X+r.W && py >= r.Y && py <= r.Y+r.H
}

type PointF struct {
	X float32
	Y float32
}

type BaselineBand struct {
	ID       string
	Label    string
	Axis     MarkerAxis
	MinValue float64
	MaxValue float64
	RunID    string
}

func (b BaselineBand) Validate() error {
	if strings.TrimSpace(b.ID) == "" {
		return fmt.Errorf("%w: baseline band id is required", ErrInvalidChartSpec)
	}
	if !b.Axis.Valid() {
		return fmt.Errorf("%w: baseline band %q invalid axis %q", ErrInvalidChartSpec, b.ID, b.Axis)
	}
	if !isFinite64(b.MinValue) || !isFinite64(b.MaxValue) {
		return fmt.Errorf("%w: baseline band %q bounds must be finite", ErrInvalidChartSpec, b.ID)
	}
	if b.MinValue > b.MaxValue {
		return fmt.Errorf("%w: baseline band %q min %v > max %v", ErrInvalidChartSpec, b.ID, b.MinValue, b.MaxValue)
	}
	return nil
}

type LayoutOptions struct {
	Width         float32
	Height        float32
	TickCountX    int
	TickCountY    int
	PointRadius   float32
	LineWidth     float32
	BaselineBands []BaselineBand
	ForceFallback bool
	HiddenSeries  map[string]bool
}

type TickLayout struct {
	Value float64
	At    float32 // fraction in [0, 1] along axis
	Pos   float32 // logical DIP coordinate inside chart viewport
	Label string
}

type AxisLayout struct {
	Label       string
	Unit        string
	Scale       AxisScale
	Min         float64
	Max         float64
	FormatHint  string
	Categorical bool
	Ticks       []TickLayout
}

type LineSegmentLayout struct {
	Points []PointF
}

type LineSeriesLayout struct {
	SeriesID string
	Label    string
	RunID    string
	Color    theme.RGBA
	Width    float32
	Segments []LineSegmentLayout
}

type BarItemLayout struct {
	SeriesID   string
	Label      string
	RunID      string
	PointIndex int
	X          float64
	Y          float64
	Rect       RectF
	Color      theme.RGBA
}

type ScatterPointLayout struct {
	SeriesID   string
	Label      string
	RunID      string
	PointIndex int
	X          float64
	Y          float64
	Center     PointF
	Radius     float32
	Color      theme.RGBA
}

type BaselineLineLayout struct {
	BaselineMarker
	Start  PointF
	End    PointF
	Color  theme.RGBA
	Dashed bool
}

type BaselineBandLayout struct {
	ID       string
	Label    string
	Axis     MarkerAxis
	MinValue float64
	MaxValue float64
	RunID    string
	Rect     RectF
	Color    theme.RGBA
}

type LegendEntry struct {
	SeriesID string
	Label    string
	Kind     SeriesKind
	RunID    string
	Color    theme.RGBA
	Hidden   bool
}

type HitTarget struct {
	SeriesID      string
	SeriesLabel   string
	Kind          SeriesKind
	RunID         string
	PointIndex    int
	X             float64
	Y             float64
	Step          *int64
	PointLabel    string
	Unit          string
	Screen        PointF
	Bounds        *RectF
	Color         theme.RGBA
	BaselineDelta *float64
	Percent       *float64
	DetailLines   []string
}

type HoverHit struct {
	Target       HitTarget
	Distance     float32
	TooltipTitle string
	TooltipLines []string
}

type ArtifactFallbackModel struct {
	ArtifactFallback
}

type ChartLayout struct {
	ID              string
	Title           string
	Subtitle        string
	Mode            ChartRenderMode
	PrimaryKind     SeriesKind
	Width           float32
	Height          float32
	PlotRect        RectF
	Colors          ChartColors
	XAxis           AxisLayout
	YAxis           AxisLayout
	Legend          []LegendEntry
	Lines           []LineSeriesLayout
	Areas           []AreaSeriesLayout
	Bars            []BarItemLayout
	Scatter         []ScatterPointLayout
	BaselineLines   []BaselineLineLayout
	BaselineBands   []BaselineBandLayout
	Connectors      []ConnectorLineLayout
	Polar           *PolarLayout
	Radar           *RadarLayout
	Radial          *RadialLayout
	SegmentedBar    []SegmentedBarSegment
	Funnel          []FunnelStageLayout
	Heatmap         *HeatmapLayout
	Gantt           []GanttItemLayout
	Distributions   []BoxWhiskerLayout
	Dumbbells       []DumbbellItemLayout
	Intervals       []IntervalItemLayout
	StatusRows      []StatusTimelineRow
	Leaderboard     []LeaderboardRowLayout
	Sparkline       *SparklineLayout
	HitTargets      []HitTarget
	NonFiniteCount  int
	Fallback        *ArtifactFallbackModel
	HideAxisSummary bool
	HideAxes        bool
}

func (l ChartLayout) IsPolar() bool {
	return l.Polar != nil || l.Radar != nil || l.Radial != nil
}

func resolvePrimaryKind(spec ChartSpec) SeriesKind {
	if len(spec.Series) > 0 {
		return spec.Series[0].Kind
	}
	if len(spec.HeatCells) > 0 {
		return SeriesHeatmap
	}
	if len(spec.StatusCells) > 0 {
		return SeriesStatusTimeline
	}
	return SeriesLine
}

func defaultHeightForSpec(spec ChartSpec, kind SeriesKind) float32 {
	switch kind {
	case SeriesSingleStackedBar:
		return 76
	case SeriesSparkline:
		return 72
	case SeriesGauge:
		return 190
	case SeriesChecksRing:
		return 180
	case SeriesStatusTimeline:
		rows := max(len(spec.Series), 1)
		return max(84, float32(rows)*38+24)
	case SeriesLeaderboard:
		rows := 0
		if len(spec.Series) > 0 {
			rows = len(spec.Series[0].Points)
		}
		return max(120, float32(max(rows, 1))*34+20)
	case SeriesHorizontalBar, SeriesGantt, SeriesDumbbell, SeriesIntervals:
		rows := 0
		for _, s := range spec.Series {
			if len(s.Points) > rows {
				rows = len(s.Points)
			}
		}
		if rows > 6 {
			return max(defaultChartHeightDIP, float32(rows)*28+52)
		}
	}
	return defaultChartHeightDIP
}

func ComputeLayout(
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
) (ChartLayout, error) {
	if err := spec.Validate(); err != nil {
		return ChartLayout{}, err
	}
	for _, band := range opts.BaselineBands {
		if err := band.Validate(); err != nil {
			return ChartLayout{}, err
		}
	}

	kind := resolvePrimaryKind(spec)
	width := opts.Width
	if width <= 0 {
		width = defaultChartWidthDIP
	}
	height := opts.Height
	if height <= 0 {
		height = defaultHeightForSpec(spec, kind)
	}
	tickCountX := opts.TickCountX
	if tickCountX <= 0 {
		tickCountX = defaultTickCount
	}
	tickCountY := opts.TickCountY
	if tickCountY <= 0 {
		tickCountY = defaultTickCount
	}
	ptRadius := opts.PointRadius
	if ptRadius <= 0 {
		ptRadius = defaultPointRadiusDIP
	}
	lineWidth := opts.LineWidth
	if lineWidth <= 0 {
		lineWidth = defaultLineWidthDIP
	}

	colors := ResolveChartColors(palette)
	mode := spec.EffectiveMode()
	if opts.ForceFallback && spec.ArtifactFallback != nil {
		mode = RenderModeArtifactFallback
	}

	layout := ChartLayout{
		ID:              spec.ID,
		Title:           spec.Title,
		Subtitle:        spec.Subtitle,
		Mode:            mode,
		PrimaryKind:     kind,
		Width:           width,
		Height:          height,
		Colors:          colors,
		HideAxisSummary: spec.HideAxisSummary || kind.OmitsAxes(),
	}

	if spec.ArtifactFallback != nil {
		layout.Fallback = &ArtifactFallbackModel{ArtifactFallback: *spec.ArtifactFallback}
	}

	if mode == RenderModeArtifactFallback {
		return layout, nil
	}

	switch kind {
	case SeriesPie, SeriesDonut:
		computePieDonutLayout(&layout, spec, palette, opts)
		return layout, nil
	case SeriesChecksRing:
		computeChecksRingLayout(&layout, spec, palette, opts)
		return layout, nil
	case SeriesRadar:
		computeRadarLayout(&layout, spec, palette, opts)
		return layout, nil
	case SeriesRadial, SeriesGauge:
		computeRadialGaugeLayout(&layout, spec, palette, opts)
		return layout, nil
	case SeriesArea:
		computeAreaLayout(&layout, spec, palette, opts, tickCountX, tickCountY, lineWidth)
		return layout, nil
	case SeriesHorizontalBar:
		computeHorizontalBarLayout(&layout, spec, palette, opts, tickCountX)
		return layout, nil
	case SeriesSingleStackedBar:
		computeSingleStackedBarLayout(&layout, spec, palette, opts)
		return layout, nil
	case SeriesWaterfall:
		computeWaterfallLayout(&layout, spec, palette, tickCountY)
		return layout, nil
	case SeriesFunnel:
		computeFunnelLayout(&layout, spec, palette)
		return layout, nil
	case SeriesHeatmap:
		computeHeatmapLayout(&layout, spec, palette)
		return layout, nil
	case SeriesGantt:
		computeGanttLayout(&layout, spec, palette, opts, tickCountX)
		return layout, nil
	case SeriesDistribution:
		computeDistributionLayout(&layout, spec, palette, opts, tickCountY)
		return layout, nil
	case SeriesDumbbell:
		computeDumbbellLayout(&layout, spec, palette, tickCountX)
		return layout, nil
	case SeriesIntervals:
		computeIntervalsLayout(&layout, spec, palette, opts, tickCountX)
		return layout, nil
	case SeriesStatusTimeline:
		computeStatusTimelineLayout(&layout, spec, palette)
		return layout, nil
	case SeriesLeaderboard:
		computeLeaderboardLayout(&layout, spec, palette)
		return layout, nil
	case SeriesSparkline:
		computeSparklineLayout(&layout, spec, palette)
		return layout, nil
	}

	computeCartesianLayout(&layout, spec, palette, opts, tickCountX, tickCountY, ptRadius, lineWidth)
	return layout, nil
}

func computeCartesianLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
	tickCountX, tickCountY int,
	ptRadius, lineWidth float32,
) {
	setCartesianPlotRect(layout, defaultPaddingLeft)

	hasBar := false
	hasScatter := false
	barSeriesCount := 0
	var activeSeries []ChartSeries
	var activeIndices []int
	var xs, ys []float64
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
		if hidden {
			continue
		}
		activeSeries = append(activeSeries, s)
		activeIndices = append(activeIndices, idx)
		if s.Kind == SeriesBar {
			hasBar = true
			barSeriesCount++
		} else if s.Kind == SeriesScatter {
			hasScatter = true
		}
		for _, pt := range s.Points {
			if pt.NonFinite || pt.Y == nil {
				layout.NonFiniteCount++
				continue
			}
			xs = append(xs, pt.X)
			ys = append(ys, *pt.Y)
			if s.Kind == SeriesLine {
				if pt.Low != nil && isFinite64(*pt.Low) {
					ys = append(ys, *pt.Low)
				}
				if pt.High != nil && isFinite64(*pt.High) {
					ys = append(ys, *pt.High)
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
	for _, b := range opts.BaselineBands {
		if b.Axis == MarkerAxisX {
			xs = append(xs, b.MinValue, b.MaxValue)
		} else {
			ys = append(ys, b.MinValue, b.MaxValue)
		}
	}

	xMin, xMax := resolveDomain(spec.XAxis, xs, false, hasBar || hasScatter)
	yMin, yMax := resolveDomain(spec.YAxis, ys, hasBar && spec.YAxis.Scale != AxisLog, false)

	xMapper := newAxisMapper(spec.XAxis.Scale, xMin, xMax)
	yMapper := newAxisMapper(spec.YAxis.Scale, yMin, yMax)

	layout.XAxis = buildAxisLayout(spec.XAxis, xMapper, tickCountX, layout.PlotRect, true)
	applyCategoricalXTicks(&layout.XAxis, spec.XAxis.Categories, activeSeries, xMapper, layout.PlotRect)
	layout.YAxis = buildAxisLayout(spec.YAxis, yMapper, tickCountY, layout.PlotRect, false)

	addBaselineGeometry(layout, spec, opts, xMapper, yMapper)
	primaryBaselineY := findPrimaryBaselineY(spec.BaselineMarkers)

	barGroupWidth := computeBarGroupWidth(activeSeries, layout.PlotRect.W, xMapper)
	barZeroY := mapY(layout.PlotRect, yMapper.at(clampBaselineZero(yMapper)))
	barSeriesOrd := 0

	for ai, s := range activeSeries {
		col := ResolveSeriesColor(palette, s.ColorToken, activeIndices[ai])
		unit := firstNonEmpty(s.Unit, spec.YAxis.Unit)

		switch s.Kind {
		case SeriesLine:
			ls := LineSeriesLayout{
				SeriesID: s.ID,
				Label:    s.Label,
				RunID:    s.RunID,
				Color:    col,
				Width:    lineWidth,
			}
			var cur []PointF
			var bands []AreaSegmentLayout
			var bandTop, bandBot []PointF
			flushBand := func() {
				if len(bandTop) >= 2 {
					bands = append(bands, AreaSegmentLayout{Top: bandTop, Bottom: bandBot})
				}
				bandTop, bandBot = nil, nil
			}
			for pi, pt := range s.Points {
				fx, fy, ok := mapSeriesPoint(pt, xMapper, yMapper)
				if !ok {
					if len(cur) > 0 {
						ls.Segments = append(ls.Segments, LineSegmentLayout{Points: cur})
						cur = nil
					}
					flushBand()
					continue
				}
				px := mapX(layout.PlotRect, fx)
				p := PointF{X: px, Y: mapY(layout.PlotRect, fy)}
				cur = append(cur, p)
				if pt.Low != nil && pt.High != nil && isFinite64(*pt.Low) && isFinite64(*pt.High) {
					bandTop = append(bandTop, PointF{X: px, Y: mapY(layout.PlotRect, yMapper.at(*pt.High))})
					bandBot = append(bandBot, PointF{X: px, Y: mapY(layout.PlotRect, yMapper.at(*pt.Low))})
				} else {
					flushBand()
				}
				layout.HitTargets = append(layout.HitTargets, makeHitTarget(
					s, pi, pt, unit, p, nil, col, primaryBaselineY,
				))
			}
			if len(cur) > 0 {
				ls.Segments = append(ls.Segments, LineSegmentLayout{Points: cur})
			}
			flushBand()
			if len(bands) > 0 {
				layout.Areas = append(layout.Areas, AreaSeriesLayout{
					SeriesID:  s.ID,
					Label:     s.Label,
					RunID:     s.RunID,
					Color:     col,
					BandColor: AreaFillColor(col, 18),
					Bands:     bands,
				})
			}
			layout.Lines = append(layout.Lines, ls)

		case SeriesBar:
			slotW := barGroupWidth / float32(max(barSeriesCount, 1))
			barW := max(slotW*0.82, min(8.0, slotW*0.95))
			groupStartOffset := -barGroupWidth / 2
			slotCenterOffset := groupStartOffset + (float32(barSeriesOrd)+0.5)*slotW
			barSeriesOrd++

			for pi, pt := range s.Points {
				fx, fy, ok := mapSeriesPoint(pt, xMapper, yMapper)
				if !ok {
					continue
				}
				cx := mapX(layout.PlotRect, fx) + slotCenterOffset
				topY := mapY(layout.PlotRect, fy)
				yLo := min(topY, barZeroY)
				yHi := max(topY, barZeroY)
				h := max(yHi-yLo, 1.0)
				rect := RectF{
					X: cx - barW/2,
					Y: yLo,
					W: barW,
					H: h,
				}
				layout.Bars = append(layout.Bars, BarItemLayout{
					SeriesID:   s.ID,
					Label:      s.Label,
					RunID:      s.RunID,
					PointIndex: pi,
					X:          pt.X,
					Y:          *pt.Y,
					Rect:       rect,
					Color:      col,
				})
				rectCopy := rect
				anchor := PointF{X: cx, Y: topY}
				layout.HitTargets = append(layout.HitTargets, makeHitTarget(
					s, pi, pt, unit, anchor, &rectCopy, col, primaryBaselineY,
				))
			}

		case SeriesScatter:
			for pi, pt := range s.Points {
				fx, fy, ok := mapSeriesPoint(pt, xMapper, yMapper)
				if !ok {
					continue
				}
				center := PointF{X: mapX(layout.PlotRect, fx), Y: mapY(layout.PlotRect, fy)}
				layout.Scatter = append(layout.Scatter, ScatterPointLayout{
					SeriesID:   s.ID,
					Label:      s.Label,
					RunID:      s.RunID,
					PointIndex: pi,
					X:          pt.X,
					Y:          *pt.Y,
					Center:     center,
					Radius:     ptRadius,
					Color:      col,
				})
				layout.HitTargets = append(layout.HitTargets, makeHitTarget(
					s, pi, pt, unit, center, nil, col, primaryBaselineY,
				))
			}
		}
	}
}

func addBaselineGeometry(
	layout *ChartLayout,
	spec ChartSpec,
	opts LayoutOptions,
	xMapper, yMapper axisMapper,
) {
	colors := layout.Colors
	for _, band := range opts.BaselineBands {
		bl := BaselineBandLayout{
			ID:       band.ID,
			Label:    band.Label,
			Axis:     band.Axis,
			MinValue: band.MinValue,
			MaxValue: band.MaxValue,
			RunID:    band.RunID,
			Color:    colors.BaselineBand,
		}
		if band.Axis == MarkerAxisX {
			x0 := mapX(layout.PlotRect, xMapper.at(band.MinValue))
			x1 := mapX(layout.PlotRect, xMapper.at(band.MaxValue))
			lo, hi := min(x0, x1), max(x0, x1)
			bl.Rect = RectF{X: lo, Y: layout.PlotRect.Y, W: max(hi-lo, 1), H: layout.PlotRect.H}
		} else {
			y0 := mapY(layout.PlotRect, yMapper.at(band.MinValue))
			y1 := mapY(layout.PlotRect, yMapper.at(band.MaxValue))
			lo, hi := min(y0, y1), max(y0, y1)
			bl.Rect = RectF{X: layout.PlotRect.X, Y: lo, W: layout.PlotRect.W, H: max(hi-lo, 1)}
		}
		layout.BaselineBands = append(layout.BaselineBands, bl)
	}

	for _, m := range spec.BaselineMarkers {
		col := colors.BaselineMuted
		dashed := true
		if m.IsPrimary {
			col = colors.BaselineLine
			dashed = false
		}
		line := BaselineLineLayout{
			BaselineMarker: m,
			Color:          col,
			Dashed:         dashed,
		}
		if m.Axis == MarkerAxisX {
			px := mapX(layout.PlotRect, xMapper.at(m.Value))
			line.Start = PointF{X: px, Y: layout.PlotRect.Y}
			line.End = PointF{X: px, Y: layout.PlotRect.Y + layout.PlotRect.H}
		} else {
			py := mapY(layout.PlotRect, yMapper.at(m.Value))
			line.Start = PointF{X: layout.PlotRect.X, Y: py}
			line.End = PointF{X: layout.PlotRect.X + layout.PlotRect.W, Y: py}
		}
		layout.BaselineLines = append(layout.BaselineLines, line)
	}
}

// HitTest finds the closest datum to (x, y) within radius DIPs (or inside a bar/slice/cell).
func (l ChartLayout) HitTest(x, y, radius float32) (HoverHit, bool) {
	if l.Mode != RenderModeNative || len(l.HitTargets) == 0 {
		return HoverHit{}, false
	}
	if radius <= 0 {
		radius = defaultHitRadiusDIP
	}

	if l.Polar != nil && len(l.Polar.RawSlices) > 0 {
		dx := x - l.Polar.Center.X
		dy := y - l.Polar.Center.Y
		idx, ok := mychart.SliceAt(
			l.Polar.RawSlices, dx, dy,
			l.Polar.InnerRadius, l.Polar.OuterRadius+defaultPolarHoverOffset,
		)
		if ok && idx >= 0 && idx < len(l.HitTargets) {
			tgt := l.HitTargets[idx]
			return HoverHit{
				Target:       tgt,
				Distance:     0,
				TooltipTitle: formatTooltipTitle(tgt),
				TooltipLines: formatTooltipLines(tgt, l.XAxis.Label, l.YAxis.Label),
			}, true
		}
		return HoverHit{}, false
	}

	if l.Radial != nil && len(l.Radial.Rings) > 0 {
		dx := x - l.Radial.Center.X
		dy := y - l.Radial.Center.Y
		d := float32(math.Hypot(float64(dx), float64(dy)))
		for i, ring := range l.Radial.Rings {
			if d >= ring.InnerRadius-2 && d <= ring.OuterRadius+2 && i < len(l.HitTargets) {
				if l.Radial.Kind == SeriesGauge && dy > 6 {
					continue
				}
				tgt := l.HitTargets[i]
				return HoverHit{
					Target:       tgt,
					Distance:     0,
					TooltipTitle: formatTooltipTitle(tgt),
					TooltipLines: formatTooltipLines(tgt, l.XAxis.Label, l.YAxis.Label),
				}, true
			}
		}
		return HoverHit{}, false
	}

	bestIdx := -1
	bestDist := float32(math.MaxFloat32)

	for i, tgt := range l.HitTargets {
		if tgt.Bounds != nil && tgt.Bounds.Contains(x, y) {
			dx := x - tgt.Screen.X
			dy := y - tgt.Screen.Y
			d := float32(math.Hypot(float64(dx), float64(dy)))
			if bestIdx < 0 || d < bestDist {
				bestIdx = i
				bestDist = d
			}
		}
	}

	if bestIdx < 0 {
		for i, tgt := range l.HitTargets {
			dx := x - tgt.Screen.X
			dy := y - tgt.Screen.Y
			d := float32(math.Hypot(float64(dx), float64(dy)))
			if d <= radius && d < bestDist {
				bestIdx = i
				bestDist = d
			}
		}
	}

	if bestIdx < 0 {
		return HoverHit{}, false
	}

	tgt := l.HitTargets[bestIdx]
	return HoverHit{
		Target:       tgt,
		Distance:     bestDist,
		TooltipTitle: formatTooltipTitle(tgt),
		TooltipLines: formatTooltipLines(tgt, l.XAxis.Label, l.YAxis.Label),
	}, true
}

func FromViewsChartSpec(id string, v viewsv1.ChartSpec) (ChartSpec, error) {
	if err := v.Validate(); err != nil {
		return ChartSpec{}, err
	}
	if strings.TrimSpace(id) == "" {
		id = "view-chart"
	}
	title := strings.TrimSpace(v.Title)
	if title == "" {
		title = id
	}
	kind := SeriesKind(v.Type)
	xLabel := strings.TrimSpace(v.XAxis.Label)
	if xLabel == "" && !kind.OmitsAxes() {
		xLabel = "X"
	}
	yLabel := strings.TrimSpace(v.YAxis.Label)
	if yLabel == "" && !kind.OmitsAxes() {
		yLabel = "Y"
	}

	series := make([]ChartSeries, 0, len(v.Series))
	for i, s := range v.Series {
		pts := make([]ChartPoint, 0, len(s.Points))
		for _, pt := range s.Points {
			y := pt.Y
			pts = append(pts, ChartPoint{
				X:     pt.X,
				Y:     &y,
				Label: pt.Label,
			})
		}
		series = append(series, ChartSeries{
			ID:     fmt.Sprintf("series-%d", i+1),
			Label:  s.Name,
			Kind:   kind,
			Unit:   v.YAxis.Unit,
			RunID:  s.RunID,
			Points: pts,
		})
	}

	spec := ChartSpec{
		ID:    id,
		Title: title,
		XAxis: AxisSpec{
			Label:      xLabel,
			Unit:       v.XAxis.Unit,
			Scale:      AxisLinear,
			FormatHint: NumberFormatTabular,
		},
		YAxis: AxisSpec{
			Label:      yLabel,
			Unit:       v.YAxis.Unit,
			Scale:      AxisLinear,
			FormatHint: NumberFormatTabular,
		},
		Series: series,
	}
	if err := spec.Validate(); err != nil {
		return ChartSpec{}, err
	}
	return spec, nil
}

// NewArtifactFallbackSpec builds a validated ChartSpec in RenderModeArtifactFallback (PNG/SVG only).
func NewArtifactFallbackSpec(
	id, title, subtitle string,
	fallback ArtifactFallback,
) (ChartSpec, error) {
	fbCopy := fallback
	spec := ChartSpec{
		ID:               id,
		Title:            title,
		Subtitle:         subtitle,
		ArtifactFallback: &fbCopy,
	}
	if err := spec.Validate(); err != nil {
		return ChartSpec{}, err
	}
	return spec, nil
}

func FormatTickValue(v float64, unit string) string {
	if !isFinite64(v) {
		return "NaN"
	}
	if v == 0 {
		v = 0
	}
	absV := math.Abs(v)
	var num string
	switch {
	case absV == 0:
		num = "0"
	case absV >= 1e5 || absV < 1e-3:
		num = strconv.FormatFloat(v, 'g', 3, 64)
	case absV >= 100:
		num = strconv.FormatFloat(v, 'f', 0, 64)
	case absV >= 1:
		num = strings.TrimRight(strings.TrimRight(strconv.FormatFloat(v, 'f', 2, 64), "0"), ".")
	default:
		num = strings.TrimRight(strings.TrimRight(strconv.FormatFloat(v, 'f', 4, 64), "0"), ".")
	}
	if unit != "" {
		return num + " " + unit
	}
	return num
}

type axisMapper struct {
	scale  AxisScale
	linear mychart.Linear
	log    mychart.Log
}

func newAxisMapper(scale AxisScale, lo, hi float64) axisMapper {
	if scale == AxisLog && lo > 0 && hi > 0 {
		lg := mychart.NewLog(lo, hi)
		return axisMapper{scale: AxisLog, log: lg}
	}
	lin := mychart.NewLinear(lo, hi)
	return axisMapper{scale: AxisLinear, linear: lin}
}

func (m axisMapper) domain() (float64, float64) {
	if m.scale == AxisLog {
		return m.log.Lo, m.log.Hi
	}
	return m.linear.Lo, m.linear.Hi
}

func (m axisMapper) at(v float64) float32 {
	if m.scale == AxisLog {
		return m.log.At(v)
	}
	return m.linear.At(v)
}

func (m axisMapper) ticks(count int) []mychart.Tick {
	if m.scale == AxisLog {
		ts := m.log.Ticks(count)
		if len(ts) > 0 {
			return ts
		}
	}
	return m.linear.Ticks(count)
}

func resolveDomain(
	axis AxisSpec,
	values []float64,
	includeZero bool,
	padForBars bool,
) (float64, float64) {
	if axis.Scale == AxisLog {
		var pos []float64
		for _, v := range values {
			if isFinite64(v) && v > 0 {
				pos = append(pos, v)
			}
		}
		lo, hi := 1.0, 10.0
		if len(pos) > 0 {
			lo, hi = mychart.Extent(pos...)
		}
		if axis.Min != nil && *axis.Min > 0 {
			lo = *axis.Min
		}
		if axis.Max != nil && *axis.Max > 0 {
			hi = *axis.Max
		}
		if lo <= 0 {
			lo = 1e-3
		}
		if hi <= lo {
			hi = lo * 10
		}
		if axis.Min == nil && axis.Max == nil {
			nice := mychart.NewLog(lo, hi).Nice()
			return nice.Lo, nice.Hi
		}
		return lo, hi
	}

	lo, hi := 0.0, 1.0
	if len(values) > 0 {
		lo, hi = mychart.Extent(values...)
	}
	if includeZero {
		lo = min(lo, 0)
		hi = max(hi, 0)
	}
	if axis.Min != nil {
		lo = *axis.Min
	}
	if axis.Max != nil {
		hi = *axis.Max
	}
	if lo == hi {
		delta := math.Abs(lo) * 0.1
		if delta == 0 {
			delta = 1
		}
		lo -= delta
		hi += delta
	}
	if padForBars && axis.Min == nil && axis.Max == nil {
		span := hi - lo
		pad := span * 0.12
		if pad == 0 {
			pad = 0.5
		}
		lo -= pad
		hi += pad
		return lo, hi
	}
	if axis.Min == nil && axis.Max == nil {
		nice := mychart.NewLinear(lo, hi).Nice(defaultTickCount)
		return nice.Lo, nice.Hi
	}
	return lo, hi
}

func buildAxisLayout(
	spec AxisSpec,
	mapper axisMapper,
	tickCount int,
	plot RectF,
	isX bool,
) AxisLayout {
	lo, hi := mapper.domain()
	rawTicks := mapper.ticks(tickCount)
	ticks := make([]TickLayout, 0, len(rawTicks))
	for _, tk := range rawTicks {
		if tk.At < -0.01 || tk.At > 1.01 {
			continue
		}
		pos := mapY(plot, tk.At)
		if isX {
			pos = mapX(plot, tk.At)
		}
		label := tk.Label
		if label == "" {
			label = FormatTickValue(tk.Value, "")
		}
		ticks = append(ticks, TickLayout{
			Value: tk.Value,
			At:    tk.At,
			Pos:   pos,
			Label: label,
		})
	}
	hint := spec.FormatHint
	if hint == "" {
		hint = NumberFormatTabular
	}
	return AxisLayout{
		Label:      spec.Label,
		Unit:       spec.Unit,
		Scale:      spec.Scale,
		Min:        lo,
		Max:        hi,
		FormatHint: hint,
		Ticks:      ticks,
	}
}

type catXEntry struct {
	x     float64
	label string
}

func applyCategoricalXTicks(
	ax *AxisLayout,
	categories []string,
	series []ChartSeries,
	mapper axisMapper,
	plot RectF,
) {
	var entries []catXEntry
	if len(categories) > 0 {
		for i, cat := range categories {
			lbl := strings.TrimSpace(cat)
			if lbl == "" {
				continue
			}
			entries = append(entries, catXEntry{x: float64(i), label: lbl})
		}
	} else {
		seen := make(map[float64]bool)
		for _, s := range series {
			for _, pt := range s.Points {
				lbl := strings.TrimSpace(pt.Label)
				if lbl == "" || !isFinite64(pt.X) || seen[pt.X] {
					continue
				}
				seen[pt.X] = true
				entries = append(entries, catXEntry{x: pt.X, label: lbl})
			}
		}
	}
	if len(entries) == 0 {
		return
	}
	ticks := make([]TickLayout, 0, len(entries))
	for _, ent := range entries {
		at := mapper.at(ent.x)
		if at < -0.01 || at > 1.01 {
			continue
		}
		ticks = append(ticks, TickLayout{
			Value: ent.x,
			At:    at,
			Pos:   mapX(plot, at),
			Label: ent.label,
		})
	}
	if len(ticks) > 0 {
		ax.Ticks = ticks
		ax.Categorical = true
	}
}

func computeBarGroupWidth(series []ChartSeries, plotW float32, xMapper axisMapper) float32 {
	var xs []float32
	for _, s := range series {
		if s.Kind != SeriesBar {
			continue
		}
		for _, pt := range s.Points {
			if pt.NonFinite || pt.Y == nil {
				continue
			}
			fx := xMapper.at(pt.X)
			if !math.IsNaN(float64(fx)) {
				xs = append(xs, fx*plotW)
			}
		}
	}
	if len(xs) <= 1 {
		return clampF32(plotW*0.35, 20, 64)
	}
	minStep := float32(math.MaxFloat32)
	for i := 0; i < len(xs); i++ {
		for j := i + 1; j < len(xs); j++ {
			d := float32(math.Abs(float64(xs[i] - xs[j])))
			if d > 1e-3 && d < minStep {
				minStep = d
			}
		}
	}
	if minStep == math.MaxFloat32 {
		return clampF32(plotW*0.35, 20, 64)
	}
	return clampF32(minStep*0.72, min(16, minStep*0.92), 72)
}

func clampBaselineZero(m axisMapper) float64 {
	lo, hi := m.domain()
	if m.scale == AxisLog {
		return lo
	}
	if 0 >= lo && 0 <= hi {
		return 0
	}
	return lo
}

func makeHitTarget(
	s ChartSeries,
	idx int,
	pt ChartPoint,
	unit string,
	screen PointF,
	bounds *RectF,
	col theme.RGBA,
	baselineY *float64,
) HitTarget {
	var delta *float64
	if baselineY != nil && pt.Y != nil && isFinite64(*baselineY) {
		d := *pt.Y - *baselineY
		delta = &d
	}
	var stepCopy *int64
	if pt.Step != nil {
		v := *pt.Step
		stepCopy = &v
	}
	return HitTarget{
		SeriesID:      s.ID,
		SeriesLabel:   s.Label,
		Kind:          s.Kind,
		RunID:         s.RunID,
		PointIndex:    idx,
		X:             pt.X,
		Y:             *pt.Y,
		Step:          stepCopy,
		PointLabel:    pt.Label,
		Unit:          unit,
		Screen:        screen,
		Bounds:        bounds,
		Color:         col,
		BaselineDelta: delta,
	}
}

func formatTooltipTitle(t HitTarget) string {
	if t.RunID != "" {
		return fmt.Sprintf("%s (%s)", t.SeriesLabel, t.RunID)
	}
	return t.SeriesLabel
}

func formatTooltipLines(t HitTarget, xLabel, yLabel string) []string {
	if len(t.DetailLines) > 0 {
		return append([]string(nil), t.DetailLines...)
	}
	lines := make([]string, 0, 4)
	if t.PointLabel != "" {
		lines = append(lines, t.PointLabel)
	}
	if xLabel == "" {
		xLabel = "X"
	}
	if yLabel == "" {
		yLabel = "Y"
	}
	lines = append(lines, fmt.Sprintf("%s: %s", xLabel, FormatTickValue(t.X, "")))
	lines = append(lines, fmt.Sprintf("%s: %s", yLabel, FormatTickValue(t.Y, t.Unit)))
	if t.Step != nil {
		lines = append(lines, fmt.Sprintf("Step: %d", *t.Step))
	}
	if t.BaselineDelta != nil {
		sign := "+"
		val := *t.BaselineDelta
		if val < 0 {
			sign = "\u2212"
			val = -val
		}
		lines = append(lines, fmt.Sprintf("\u0394 baseline: %s%s", sign, FormatTickValue(val, t.Unit)))
	}
	return lines
}

func mapSeriesPoint(pt ChartPoint, xMapper, yMapper axisMapper) (float32, float32, bool) {
	if pt.NonFinite || pt.Y == nil {
		return 0, 0, false
	}
	fx := xMapper.at(pt.X)
	fy := yMapper.at(*pt.Y)
	if math.IsNaN(float64(fx)) || math.IsNaN(float64(fy)) {
		return 0, 0, false
	}
	return fx, fy, true
}

func mapX(plot RectF, f float32) float32 {
	return plot.X + clampF32(f, 0, 1)*plot.W
}

func mapY(plot RectF, f float32) float32 {
	return plot.Y + (1-clampF32(f, 0, 1))*plot.H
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

func setCartesianPlotRect(layout *ChartLayout, padLeft float32) (float32, float32) {
	plotW := max(layout.Width-padLeft-defaultPaddingRight, minPlotExtentDIP)
	plotH := max(layout.Height-defaultPaddingTop-defaultPaddingBottom, minPlotExtentDIP)
	layout.PlotRect = RectF{X: padLeft, Y: defaultPaddingTop, W: plotW, H: plotH}
	return plotW, plotH
}

func initAxislessPlot(layout *ChartLayout, kind SeriesKind) {
	layout.PrimaryKind = kind
	layout.HideAxes = true
	layout.HideAxisSummary = true
	layout.PlotRect = RectF{
		X: defaultPaddingRight,
		Y: defaultPaddingTop,
		W: max(layout.Width-2*defaultPaddingRight, minPlotExtentDIP),
		H: max(layout.Height-2*defaultPaddingTop, minPlotExtentDIP),
	}
}

func findPrimaryBaselineY(markers []BaselineMarker) *float64 {
	var primary *float64
	for _, m := range markers {
		if m.Axis == MarkerAxisY && (m.IsPrimary || primary == nil) {
			v := m.Value
			primary = &v
		}
	}
	return primary
}

func resolvePointLabel(ptLabel string, cats []string, idx int, fallback string) string {
	if lbl := strings.TrimSpace(ptLabel); lbl != "" {
		return lbl
	}
	if idx >= 0 && idx < len(cats) {
		if lbl := strings.TrimSpace(cats[idx]); lbl != "" {
			return lbl
		}
	}
	return fallback
}

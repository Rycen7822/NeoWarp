package chart

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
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

// ErrUnsupportedNativeChart indicates a chart type requires ArtifactFallback.
var ErrUnsupportedNativeChart = errors.New("chart: unsupported native chart type; use artifact_fallback")

// RectF represents a logical DIP rectangle inside the chart viewport.
type RectF struct {
	X float32
	Y float32
	W float32
	H float32
}

// Contains reports whether (px, py) lies within r.
func (r RectF) Contains(px, py float32) bool {
	return px >= r.X && px <= r.X+r.W && py >= r.Y && py <= r.Y+r.H
}

// PointF represents a 2D logical DIP coordinate.
type PointF struct {
	X float32
	Y float32
}

// BaselineBand defines an optional shaded tolerance/reference band on an axis.
type BaselineBand struct {
	ID       string
	Label    string
	Axis     researchv1.MarkerAxis
	MinValue float64
	MaxValue float64
	RunID    string
}

// Validate verifies BaselineBand invariants.
func (b BaselineBand) Validate() error {
	if strings.TrimSpace(b.ID) == "" {
		return fmt.Errorf("%w: baseline band id is required", researchv1.ErrInvalidChartSpec)
	}
	if !b.Axis.Valid() {
		return fmt.Errorf("%w: baseline band %q invalid axis %q", researchv1.ErrInvalidChartSpec, b.ID, b.Axis)
	}
	if !isFinite64(b.MinValue) || !isFinite64(b.MaxValue) {
		return fmt.Errorf("%w: baseline band %q bounds must be finite", researchv1.ErrInvalidChartSpec, b.ID)
	}
	if b.MinValue > b.MaxValue {
		return fmt.Errorf("%w: baseline band %q min %v > max %v", researchv1.ErrInvalidChartSpec, b.ID, b.MinValue, b.MaxValue)
	}
	return nil
}

// LayoutOptions configures native chart geometry, tick density, and bands.
type LayoutOptions struct {
	Width         float32
	Height        float32
	TickCountX    int
	TickCountY    int
	PointRadius   float32
	LineWidth     float32
	BaselineBands []BaselineBand
	ForceFallback bool
}

// TickLayout is one positioned, formatted tick mark along an axis.
type TickLayout struct {
	Value float64
	At    float32 // fraction in [0, 1] along axis
	Pos   float32 // logical DIP coordinate inside chart viewport
	Label string
}

// AxisLayout holds resolved domain, scale, and ticks for one axis.
type AxisLayout struct {
	Label      string
	Unit       string
	Scale      researchv1.AxisScale
	Min        float64
	Max        float64
	FormatHint string
	Ticks      []TickLayout
}

// LineSegmentLayout is one contiguous finite polyline run for a line series.
type LineSegmentLayout struct {
	Points []PointF
}

// LineSeriesLayout holds geometry and theme color for a native line series.
type LineSeriesLayout struct {
	SeriesID string
	Label    string
	RunID    string
	Color    theme.RGBA
	Width    float32
	Segments []LineSegmentLayout
}

// BarItemLayout holds geometry and theme color for one bar mark.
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

// ScatterPointLayout holds geometry and theme color for one scatter dot.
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

// BaselineLineLayout positions a BaselineMarker across the plot area.
type BaselineLineLayout struct {
	ID        string
	Label     string
	Axis      researchv1.MarkerAxis
	Value     float64
	Unit      string
	RunID     string
	IsPrimary bool
	Start     PointF
	End       PointF
	Color     theme.RGBA
	Dashed    bool
}

// BaselineBandLayout positions a shaded BaselineBand inside the plot area.
type BaselineBandLayout struct {
	ID       string
	Label    string
	Axis     researchv1.MarkerAxis
	MinValue float64
	MaxValue float64
	RunID    string
	Rect     RectF
	Color    theme.RGBA
}

// LegendEntry pairs a series label with its theme-resolved swatch color.
type LegendEntry struct {
	SeriesID string
	Label    string
	Kind     researchv1.SeriesKind
	RunID    string
	Color    theme.RGBA
}

// HitTarget indexes one rendered datum for hover/tooltip hit-testing.
type HitTarget struct {
	SeriesID      string
	SeriesLabel   string
	Kind          researchv1.SeriesKind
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
}

// HoverHit is the result of hit-testing a pointer location on ChartLayout.
type HoverHit struct {
	Target       HitTarget
	Distance     float32
	TooltipTitle string
	TooltipLines []string
}

// ArtifactFallbackModel describes a static PNG/SVG fallback card.
type ArtifactFallbackModel struct {
	ArtifactID string
	Format     researchv1.ArtifactImageFormat
	Path       string
	SHA256     string
	WidthPx    int
	HeightPx   int
	ByteSize   int64
	AltText    string
	Reason     string
}

// ChartLayout is the deterministic geometry, palette, and hit-test model for a
// validated researchv1.ChartSpec.
type ChartLayout struct {
	ID             string
	Title          string
	Subtitle       string
	Mode           researchv1.ChartRenderMode
	Width          float32
	Height         float32
	PlotRect       RectF
	Colors         ChartColors
	XAxis          AxisLayout
	YAxis          AxisLayout
	Legend         []LegendEntry
	Lines          []LineSeriesLayout
	Bars           []BarItemLayout
	Scatter        []ScatterPointLayout
	BaselineLines  []BaselineLineLayout
	BaselineBands  []BaselineBandLayout
	HitTargets     []HitTarget
	NonFiniteCount int
	Fallback       *ArtifactFallbackModel
}

// ComputeLayout validates spec and builds a complete deterministic ChartLayout
// using strictly theme.DerivedPalette colors.
func ComputeLayout(
	spec researchv1.ChartSpec,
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

	width := opts.Width
	if width <= 0 {
		width = defaultChartWidthDIP
	}
	height := opts.Height
	if height <= 0 {
		height = defaultChartHeightDIP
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
		mode = researchv1.RenderModeArtifactFallback
	}

	layout := ChartLayout{
		ID:       spec.ID,
		Title:    spec.Title,
		Subtitle: spec.Subtitle,
		Mode:     mode,
		Width:    width,
		Height:   height,
		Colors:   colors,
	}

	if spec.ArtifactFallback != nil {
		fb := spec.ArtifactFallback
		layout.Fallback = &ArtifactFallbackModel{
			ArtifactID: fb.ArtifactID,
			Format:     fb.Format,
			Path:       fb.Path,
			SHA256:     fb.SHA256,
			WidthPx:    fb.WidthPx,
			HeightPx:   fb.HeightPx,
			ByteSize:   fb.ByteSize,
			AltText:    fb.AltText,
			Reason:     fb.Reason,
		}
	}

	if mode == researchv1.RenderModeArtifactFallback {
		return layout, nil
	}

	plotW := max(width-defaultPaddingLeft-defaultPaddingRight, minPlotExtentDIP)
	plotH := max(height-defaultPaddingTop-defaultPaddingBottom, minPlotExtentDIP)
	layout.PlotRect = RectF{
		X: defaultPaddingLeft,
		Y: defaultPaddingTop,
		W: plotW,
		H: plotH,
	}

	hasBar := false
	barSeriesCount := 0
	var xs, ys []float64
	for _, s := range spec.Series {
		if s.Kind == researchv1.SeriesBar {
			hasBar = true
			barSeriesCount++
		}
		for _, pt := range s.Points {
			if pt.NonFinite || pt.Y == nil {
				layout.NonFiniteCount++
				continue
			}
			xs = append(xs, pt.X)
			ys = append(ys, *pt.Y)
		}
	}
	for _, m := range spec.BaselineMarkers {
		if m.Axis == researchv1.MarkerAxisX {
			xs = append(xs, m.Value)
		} else {
			ys = append(ys, m.Value)
		}
	}
	for _, b := range opts.BaselineBands {
		if b.Axis == researchv1.MarkerAxisX {
			xs = append(xs, b.MinValue, b.MaxValue)
		} else {
			ys = append(ys, b.MinValue, b.MaxValue)
		}
	}

	xMin, xMax := resolveDomain(spec.XAxis, xs, false, hasBar)
	yMin, yMax := resolveDomain(spec.YAxis, ys, hasBar && spec.YAxis.Scale != researchv1.AxisLog, false)

	xMapper := newAxisMapper(spec.XAxis.Scale, xMin, xMax, tickCountX)
	yMapper := newAxisMapper(spec.YAxis.Scale, yMin, yMax, tickCountY)

	layout.XAxis = buildAxisLayout(spec.XAxis, xMapper, tickCountX, layout.PlotRect, true)
	layout.YAxis = buildAxisLayout(spec.YAxis, yMapper, tickCountY, layout.PlotRect, false)

	var primaryBaselineY *float64
	for _, m := range spec.BaselineMarkers {
		if m.Axis == researchv1.MarkerAxisY && (m.IsPrimary || primaryBaselineY == nil) {
			v := m.Value
			primaryBaselineY = &v
		}
	}

	// Build baseline bands first so painters draw them beneath series geometry.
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
		if band.Axis == researchv1.MarkerAxisX {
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

	// Build baseline reference lines.
	for _, m := range spec.BaselineMarkers {
		col := colors.BaselineMuted
		dashed := true
		if m.IsPrimary {
			col = colors.BaselineLine
			dashed = false
		}
		line := BaselineLineLayout{
			ID:        m.ID,
			Label:     m.Label,
			Axis:      m.Axis,
			Value:     m.Value,
			Unit:      m.Unit,
			RunID:     m.RunID,
			IsPrimary: m.IsPrimary,
			Color:     col,
			Dashed:    dashed,
		}
		if m.Axis == researchv1.MarkerAxisX {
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

	// Compute bar geometry parameters when bar series exist.
	barGroupWidth := computeBarGroupWidth(spec.Series, layout.PlotRect.W, xMapper)
	barZeroY := mapY(layout.PlotRect, yMapper.at(clampBaselineZero(yMapper)))
	barSeriesOrd := 0

	for idx, s := range spec.Series {
		col := ResolveSeriesColor(palette, s.ColorToken, idx)
		layout.Legend = append(layout.Legend, LegendEntry{
			SeriesID: s.ID,
			Label:    s.Label,
			Kind:     s.Kind,
			RunID:    s.RunID,
			Color:    col,
		})

		unit := s.Unit
		if unit == "" {
			unit = spec.YAxis.Unit
		}

		switch s.Kind {
		case researchv1.SeriesLine:
			ls := LineSeriesLayout{
				SeriesID: s.ID,
				Label:    s.Label,
				RunID:    s.RunID,
				Color:    col,
				Width:    lineWidth,
			}
			var cur []PointF
			for pi, pt := range s.Points {
				if pt.NonFinite || pt.Y == nil {
					if len(cur) > 0 {
						ls.Segments = append(ls.Segments, LineSegmentLayout{Points: cur})
						cur = nil
					}
					continue
				}
				fx := xMapper.at(pt.X)
				fy := yMapper.at(*pt.Y)
				if math.IsNaN(float64(fx)) || math.IsNaN(float64(fy)) {
					if len(cur) > 0 {
						ls.Segments = append(ls.Segments, LineSegmentLayout{Points: cur})
						cur = nil
					}
					continue
				}
				p := PointF{X: mapX(layout.PlotRect, fx), Y: mapY(layout.PlotRect, fy)}
				cur = append(cur, p)
				layout.HitTargets = append(layout.HitTargets, makeHitTarget(
					s, pi, pt, unit, p, nil, col, primaryBaselineY,
				))
			}
			if len(cur) > 0 {
				ls.Segments = append(ls.Segments, LineSegmentLayout{Points: cur})
			}
			layout.Lines = append(layout.Lines, ls)

		case researchv1.SeriesBar:
			slotW := barGroupWidth / float32(max(barSeriesCount, 1))
			barW := max(slotW*0.82, 4.0)
			groupStartOffset := -barGroupWidth / 2
			slotCenterOffset := groupStartOffset + (float32(barSeriesOrd)+0.5)*slotW
			barSeriesOrd++

			for pi, pt := range s.Points {
				if pt.NonFinite || pt.Y == nil {
					continue
				}
				fx := xMapper.at(pt.X)
				fy := yMapper.at(*pt.Y)
				if math.IsNaN(float64(fx)) || math.IsNaN(float64(fy)) {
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

		case researchv1.SeriesScatter:
			for pi, pt := range s.Points {
				if pt.NonFinite || pt.Y == nil {
					continue
				}
				fx := xMapper.at(pt.X)
				fy := yMapper.at(*pt.Y)
				if math.IsNaN(float64(fx)) || math.IsNaN(float64(fy)) {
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

	return layout, nil
}

// HitTest finds the closest rendered datum to (x, y) within radius DIPs (or
// directly inside a bar's bounding box) and formats tooltip lines.
func (l ChartLayout) HitTest(x, y, radius float32) (HoverHit, bool) {
	if l.Mode != researchv1.RenderModeNative || len(l.HitTargets) == 0 {
		return HoverHit{}, false
	}
	if radius <= 0 {
		radius = defaultHitRadiusDIP
	}

	bestIdx := -1
	bestDist := float32(math.MaxFloat32)

	// First check exact bar rectangle containment.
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

	// Otherwise find nearest target within radius.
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

// FromViewsChartSpec adapts a declarative protocol/viewsv1.ChartSpec into a
// researchv1.ChartSpec so both declarative views and Vibe Research panels share
// a single native chart engine.
func FromViewsChartSpec(id string, v viewsv1.ChartSpec) (researchv1.ChartSpec, error) {
	if err := v.Validate(); err != nil {
		return researchv1.ChartSpec{}, err
	}
	if strings.TrimSpace(id) == "" {
		id = "view-chart"
	}
	title := strings.TrimSpace(v.Title)
	if title == "" {
		title = id
	}
	xLabel := strings.TrimSpace(v.XAxis.Label)
	if xLabel == "" {
		xLabel = "X"
	}
	yLabel := strings.TrimSpace(v.YAxis.Label)
	if yLabel == "" {
		yLabel = "Y"
	}

	series := make([]researchv1.ChartSeries, 0, len(v.Series))
	for i, s := range v.Series {
		pts := make([]researchv1.ChartPoint, 0, len(s.Points))
		for _, pt := range s.Points {
			y := pt.Y
			pts = append(pts, researchv1.ChartPoint{
				X:     pt.X,
				Y:     &y,
				Label: pt.Label,
			})
		}
		series = append(series, researchv1.ChartSeries{
			ID:     fmt.Sprintf("series-%d", i+1),
			Label:  s.Name,
			Kind:   researchv1.SeriesKind(v.Type),
			Unit:   v.YAxis.Unit,
			RunID:  s.RunID,
			Points: pts,
		})
	}

	spec := researchv1.ChartSpec{
		Version:       researchv1.Version1,
		SchemaVersion: researchv1.SchemaVersion,
		ID:            id,
		Title:         title,
		XAxis: researchv1.AxisSpec{
			Label:      xLabel,
			Unit:       v.XAxis.Unit,
			Scale:      researchv1.AxisLinear,
			FormatHint: researchv1.NumberFormatTabular,
		},
		YAxis: researchv1.AxisSpec{
			Label:      yLabel,
			Unit:       v.YAxis.Unit,
			Scale:      researchv1.AxisLinear,
			FormatHint: researchv1.NumberFormatTabular,
		},
		Series: series,
	}
	if err := spec.Validate(); err != nil {
		return researchv1.ChartSpec{}, err
	}
	return spec, nil
}

// NewArtifactFallbackSpec constructs a validated ChartSpec in explicit
// RenderModeArtifactFallback for complex chart types (e.g. heatmap, 3D surface,
// violin plot) that must render via static PNG/SVG without WebView.
func NewArtifactFallbackSpec(
	id, title, subtitle string,
	fallback researchv1.ArtifactFallback,
) (researchv1.ChartSpec, error) {
	fbCopy := fallback
	spec := researchv1.ChartSpec{
		Version:          researchv1.Version1,
		SchemaVersion:    researchv1.SchemaVersion,
		ID:               id,
		Title:            title,
		Subtitle:         subtitle,
		ArtifactFallback: &fbCopy,
	}
	if err := spec.Validate(); err != nil {
		return researchv1.ChartSpec{}, err
	}
	return spec, nil
}

// FormatTickValue formats a tick value concisely for OpenType tabular display.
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
	scale  researchv1.AxisScale
	linear mychart.Linear
	log    mychart.Log
}

func newAxisMapper(scale researchv1.AxisScale, lo, hi float64, tickCount int) axisMapper {
	if scale == researchv1.AxisLog && lo > 0 && hi > 0 {
		lg := mychart.NewLog(lo, hi)
		return axisMapper{scale: researchv1.AxisLog, log: lg}
	}
	lin := mychart.NewLinear(lo, hi)
	return axisMapper{scale: researchv1.AxisLinear, linear: lin}
}

func (m axisMapper) domain() (float64, float64) {
	if m.scale == researchv1.AxisLog {
		return m.log.Lo, m.log.Hi
	}
	return m.linear.Lo, m.linear.Hi
}

func (m axisMapper) at(v float64) float32 {
	if m.scale == researchv1.AxisLog {
		return m.log.At(v)
	}
	return m.linear.At(v)
}

func (m axisMapper) ticks(count int) []mychart.Tick {
	if m.scale == researchv1.AxisLog {
		ts := m.log.Ticks(count)
		if len(ts) > 0 {
			return ts
		}
	}
	return m.linear.Ticks(count)
}

func resolveDomain(
	axis researchv1.AxisSpec,
	values []float64,
	includeZero bool,
	padForBars bool,
) (float64, float64) {
	if axis.Scale == researchv1.AxisLog {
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
	spec researchv1.AxisSpec,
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
		hint = researchv1.NumberFormatTabular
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

func computeBarGroupWidth(series []researchv1.ChartSeries, plotW float32, xMapper axisMapper) float32 {
	var xs []float32
	for _, s := range series {
		if s.Kind != researchv1.SeriesBar {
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
		return clampF32(plotW*0.35, 16, 64)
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
		return clampF32(plotW*0.35, 16, 64)
	}
	return clampF32(minStep*0.68, 12, 72)
}

func clampBaselineZero(m axisMapper) float64 {
	lo, hi := m.domain()
	if m.scale == researchv1.AxisLog {
		return lo
	}
	if 0 >= lo && 0 <= hi {
		return 0
	}
	return lo
}

func makeHitTarget(
	s researchv1.ChartSeries,
	idx int,
	pt researchv1.ChartPoint,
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

func isFinite64(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

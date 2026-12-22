package chart

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	mychart "github.com/egoist/mygo/ui/chart"
)

const (
	defaultDonutInnerRatio   float32 = 0.56
	defaultChecksInnerRatio  float32 = 0.62
	defaultPieSlicePadRad    float64 = 0.025
	defaultPieLabelMinPct    float64 = 6.0
	defaultPolarHoverOffset  float32 = 4.0
	defaultRadarRings                = 4
	defaultChecksMinArcRad   float64 = 0.22
	defaultGaugeStartAngle   float64 = -math.Pi / 2
	defaultGaugeEndAngle     float64 = math.Pi / 2
	defaultRadialStartAngle  float64 = 0
	defaultRadialFullAngle   float64 = 2 * math.Pi
	defaultChecksRingSizeDIP float32 = 20.0
)

// PolarSliceLayout describes one rendered pie, donut, or checks-ring slice.
type PolarSliceLayout struct {
	SeriesID   string
	SliceIndex int
	Label      string
	State      string
	Value      float64
	Percent    float64
	Slice      mychart.Slice
	Color      theme.RGBA
	LabelPos   PointF
	ShowLabel  bool
	Unit       string
}

// PolarLayout holds deterministic polar geometry for Pie, Donut, and ChecksRing charts.
type PolarLayout struct {
	Kind        SeriesKind
	Center      PointF
	OuterRadius float32
	InnerRadius float32
	Total       float64
	Slices      []PolarSliceLayout
	RawSlices   []mychart.Slice
	CenterTitle string
	CenterValue string
}

// RadarAxisLayout describes one radial spoke and its label anchor on a Radar chart.
type RadarAxisLayout struct {
	Index    int
	Label    string
	Angle    float64
	End      PointF
	LabelPos PointF
}

// RadarPolygonLayout describes one closed series polygon on a Radar chart.
type RadarPolygonLayout struct {
	SeriesID  string
	Label     string
	RunID     string
	Color     theme.RGBA
	FillColor theme.RGBA
	Points    []PointF
	Values    []float64
}

// RadarLayout holds concentric polygon grid geometry and series polygons.
type RadarLayout struct {
	Center   PointF
	Radius   float32
	Rings    int
	MaxValue float64
	Axes     []RadarAxisLayout
	Polygons []RadarPolygonLayout
}

// RadialRingLayout describes one concentric arc bar or gauge arc.
type RadialRingLayout struct {
	SeriesID    string
	Index       int
	Label       string
	Value       float64
	Min         float64
	Max         float64
	Ratio       float64
	InnerRadius float32
	OuterRadius float32
	StartAngle  float64
	EndAngle    float64
	TrackEnd    float64
	Color       theme.RGBA
	TrackColor  theme.RGBA
	Unit        string
}

// RadialLayout holds geometry for Radial concentric arcs and Gauge dials.
type RadialLayout struct {
	Kind        SeriesKind
	Center      PointF
	OuterRadius float32
	InnerRadius float32
	Rings       []RadialRingLayout
	CenterTitle string
	CenterValue string
}

type polarSliceInput struct {
	key        string
	sliceIndex int
	label      string
	state      string
	value      float64
	colorToken string
	unit       string
	hidden     bool
}

func collectPolarSliceInputs(
	spec ChartSpec,
	hidden map[string]bool,
) ([]polarSliceInput, int) {
	nonFinite := 0
	var out []polarSliceInput
	if len(spec.Series) == 0 {
		return out, 0
	}
	if len(spec.Series) == 1 || len(spec.Series[0].Points) > 1 {
		s := spec.Series[0]
		unit := firstNonEmpty(s.Unit, spec.YAxis.Unit)
		for i, pt := range s.Points {
			if pt.NonFinite || pt.Y == nil {
				nonFinite++
				continue
			}
			key := fmt.Sprintf("%s#%d", s.ID, i)
			lbl := resolvePointLabel(pt.Label, spec.XAxis.Categories, i, fmt.Sprintf("Slice %d", i+1))
			val := max(*pt.Y, 0)
			out = append(out, polarSliceInput{
				key:        key,
				sliceIndex: i,
				label:      lbl,
				state:      pt.State,
				value:      val,
				colorToken: pt.ColorToken,
				unit:       unit,
				hidden:     hidden[key] || hidden[s.ID],
			})
		}
		return out, nonFinite
	}

	for i, s := range spec.Series {
		unit := firstNonEmpty(s.Unit, spec.YAxis.Unit)
		val := 0.0
		state := ""
		token := s.ColorToken
		if len(s.Points) > 0 {
			pt := s.Points[0]
			if pt.NonFinite || pt.Y == nil {
				nonFinite++
				continue
			}
			val = max(*pt.Y, 0)
			state = pt.State
			if pt.ColorToken != "" {
				token = pt.ColorToken
			}
		}
		out = append(out, polarSliceInput{
			key:        s.ID,
			sliceIndex: i,
			label:      s.Label,
			state:      state,
			value:      val,
			colorToken: token,
			unit:       unit,
			hidden:     hidden[s.ID],
		})
	}
	return out, nonFinite
}

func computePieDonutLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
) {
	kind := spec.Series[0].Kind
	initAxislessPlot(layout, kind)

	inputs, nonFinite := collectPolarSliceInputs(spec, opts.HiddenSeries)
	layout.NonFiniteCount = nonFinite

	activeTotal := 0.0
	positiveActive := 0
	for _, in := range inputs {
		if !in.hidden && in.value > 0 {
			activeTotal += in.value
			positiveActive++
		}
	}

	activeInputs := make([]polarSliceInput, 0, len(inputs))
	activeVals := make([]float64, 0, len(inputs))
	for _, in := range inputs {
		col := ResolveSeriesColor(palette, in.colorToken, in.sliceIndex)
		pct := 0.0
		if !in.hidden && activeTotal > 0 {
			pct = (in.value / activeTotal) * 100
		}
		legendLabel := fmt.Sprintf("%s \u00b7 %s (%.1f%%)", in.label, FormatTickValue(in.value, in.unit), pct)
		layout.Legend = append(layout.Legend, LegendEntry{
			SeriesID: in.key,
			Label:    legendLabel,
			Kind:     kind,
			Color:    col,
			Hidden:   in.hidden,
		})
		if !in.hidden && in.value > 0 {
			activeInputs = append(activeInputs, in)
			activeVals = append(activeVals, in.value)
		}
	}

	cx := layout.Width / 2
	cy := layout.PlotRect.Y + layout.PlotRect.H/2
	outerR := max(min(layout.PlotRect.W, layout.PlotRect.H)*0.44, 24)
	innerR := float32(0)
	if kind == SeriesDonut {
		ratio := defaultDonutInnerRatio
		if spec.InnerRadiusRatio > 0 && spec.InnerRadiusRatio < 0.9 {
			ratio = spec.InnerRadiusRatio
		}
		innerR = outerR * ratio
	}

	pad := defaultPieSlicePadRad
	if positiveActive <= 1 {
		pad = 0
	}
	rawSlices := mychart.Pie(activeVals, pad)

	unit := ""
	if len(spec.Series) > 0 {
		unit = firstNonEmpty(spec.Series[0].Unit, spec.YAxis.Unit)
	}
	centerTitle := spec.CenterLabel
	if centerTitle == "" && kind == SeriesDonut {
		if len(spec.Series) > 0 && spec.Series[0].Label != "" {
			centerTitle = spec.Series[0].Label
		} else {
			centerTitle = "Total"
		}
	}
	centerValue := spec.CenterValue
	if centerValue == "" && kind == SeriesDonut {
		centerValue = FormatTickValue(activeTotal, unit)
	}

	polar := &PolarLayout{
		Kind:        kind,
		Center:      PointF{X: cx, Y: cy},
		OuterRadius: outerR,
		InnerRadius: innerR,
		Total:       activeTotal,
		RawSlices:   rawSlices,
		CenterTitle: centerTitle,
		CenterValue: centerValue,
	}

	labelR := outerR * 0.65
	if innerR > 0 {
		labelR = (innerR + outerR) / 2
	}

	for i, in := range activeInputs {
		sl := rawSlices[i]
		col := ResolveSeriesColor(palette, in.colorToken, in.sliceIndex)
		pct := 0.0
		if activeTotal > 0 {
			pct = (in.value / activeTotal) * 100
		}
		lx, ly := mychart.Polar(cx, cy, labelR, sl.Mid())
		polar.Slices = append(polar.Slices, PolarSliceLayout{
			SeriesID:   in.key,
			SliceIndex: in.sliceIndex,
			Label:      in.label,
			State:      in.state,
			Value:      in.value,
			Percent:    pct,
			Slice:      sl,
			Color:      col,
			LabelPos:   PointF{X: lx, Y: ly},
			ShowLabel:  pct >= defaultPieLabelMinPct,
			Unit:       in.unit,
		})
		pctCopy := pct
		valText := FormatTickValue(in.value, in.unit)
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    in.key,
			SeriesLabel: in.label,
			Kind:        kind,
			PointIndex:  in.sliceIndex,
			X:           float64(in.sliceIndex),
			Y:           in.value,
			PointLabel:  in.label,
			Unit:        in.unit,
			Screen:      PointF{X: lx, Y: ly},
			Color:       col,
			Percent:     &pctCopy,
			DetailLines: []string{
				fmt.Sprintf("%s (%.1f%%)", valText, pct),
			},
		})
	}

	layout.Polar = polar
}

func checksSeverityRank(state string) int {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "fail", "failed", "error", "down", "critical", "outage", "red":
		return 0
	case "warn", "warning", "degraded", "partial", "yellow", "amber":
		return 1
	case "pending", "running", "in_progress", "info", "active", "accent", "blue":
		return 2
	case "pass", "passed", "ok", "up", "healthy", "success", "operational", "green":
		return 3
	default:
		return 4
	}
}

type rankedCheck struct {
	in   polarSliceInput
	rank int
}

func computeChecksRingLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
) {
	initAxislessPlot(layout, SeriesChecksRing)

	inputs, nonFinite := collectPolarSliceInputs(spec, opts.HiddenSeries)
	layout.NonFiniteCount = nonFinite

	ranked := make([]rankedCheck, 0, len(inputs))
	for _, in := range inputs {
		st := in.state
		if st == "" {
			st = in.label
		}
		in.state = st
		ranked = append(ranked, rankedCheck{in: in, rank: checksSeverityRank(st)})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		return ranked[i].rank < ranked[j].rank
	})

	activeTotal := 0.0
	passCount := 0.0
	failCount := 0.0
	var active []rankedCheck
	for _, rc := range ranked {
		if !rc.in.hidden && rc.in.value > 0 {
			activeTotal += rc.in.value
			active = append(active, rc)
			if rc.rank == 3 {
				passCount += rc.in.value
			} else if rc.rank == 0 {
				failCount += rc.in.value
			}
		}
	}

	for _, rc := range ranked {
		col := ResolveStatusColor(palette, rc.in.state)
		if rc.in.colorToken != "" {
			col = ResolveSeriesColor(palette, rc.in.colorToken, rc.in.sliceIndex)
		}
		pct := 0.0
		if !rc.in.hidden && activeTotal > 0 {
			pct = (rc.in.value / activeTotal) * 100
		}
		layout.Legend = append(layout.Legend, LegendEntry{
			SeriesID: rc.in.key,
			Label:    fmt.Sprintf("%s \u00b7 %s (%.1f%%)", rc.in.label, FormatTickValue(rc.in.value, rc.in.unit), pct),
			Kind:     SeriesChecksRing,
			Color:    col,
			Hidden:   rc.in.hidden,
		})
	}

	cx := layout.Width / 2
	cy := layout.PlotRect.Y + layout.PlotRect.H/2
	outerR := max(min(layout.PlotRect.W, layout.PlotRect.H)*0.44, 8)
	ratio := defaultChecksInnerRatio
	if spec.InnerRadiusRatio > 0 && spec.InnerRadiusRatio < 0.9 {
		ratio = spec.InnerRadiusRatio
	}
	innerR := outerR * ratio

	rawSlices := buildMinArcSlices(active, activeTotal)
	centerVal := spec.CenterValue
	if centerVal == "" {
		if failCount > 0 {
			centerVal = fmt.Sprintf("%s/%s", FormatTickValue(passCount, ""), FormatTickValue(activeTotal, ""))
		} else {
			centerVal = FormatTickValue(activeTotal, "")
		}
	}
	centerTitle := spec.CenterLabel
	if centerTitle == "" {
		if failCount > 0 {
			centerTitle = fmt.Sprintf("%s fail", FormatTickValue(failCount, ""))
		} else {
			centerTitle = "checks"
		}
	}

	polar := &PolarLayout{
		Kind:        SeriesChecksRing,
		Center:      PointF{X: cx, Y: cy},
		OuterRadius: outerR,
		InnerRadius: innerR,
		Total:       activeTotal,
		RawSlices:   rawSlices,
		CenterTitle: centerTitle,
		CenterValue: centerVal,
	}

	midR := (innerR + outerR) / 2
	for i, rc := range active {
		sl := rawSlices[i]
		col := ResolveStatusColor(palette, rc.in.state)
		if rc.in.colorToken != "" {
			col = ResolveSeriesColor(palette, rc.in.colorToken, rc.in.sliceIndex)
		}
		pct := 0.0
		if activeTotal > 0 {
			pct = (rc.in.value / activeTotal) * 100
		}
		lx, ly := mychart.Polar(cx, cy, midR, sl.Mid())
		polar.Slices = append(polar.Slices, PolarSliceLayout{
			SeriesID:   rc.in.key,
			SliceIndex: rc.in.sliceIndex,
			Label:      rc.in.label,
			State:      rc.in.state,
			Value:      rc.in.value,
			Percent:    pct,
			Slice:      sl,
			Color:      col,
			LabelPos:   PointF{X: lx, Y: ly},
			ShowLabel:  false,
			Unit:       rc.in.unit,
		})
		pctCopy := pct
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    rc.in.key,
			SeriesLabel: rc.in.label,
			Kind:        SeriesChecksRing,
			PointIndex:  rc.in.sliceIndex,
			X:           float64(rc.in.sliceIndex),
			Y:           rc.in.value,
			PointLabel:  rc.in.label,
			Unit:        rc.in.unit,
			Screen:      PointF{X: lx, Y: ly},
			Color:       col,
			Percent:     &pctCopy,
			DetailLines: []string{
				fmt.Sprintf("%s: %s (%.1f%%)", rc.in.state, FormatTickValue(rc.in.value, rc.in.unit), pct),
			},
		})
	}

	layout.Polar = polar
}

func buildMinArcSlices(active []rankedCheck, total float64) []mychart.Slice {
	n := len(active)
	if n == 0 || total <= 0 {
		return nil
	}
	pad := defaultPieSlicePadRad
	if n == 1 {
		pad = 0
	}
	avail := 2*math.Pi - float64(n)*pad
	minArc := defaultChecksMinArcRad
	if float64(n)*minArc > avail*0.65 {
		minArc = (avail * 0.65) / float64(n)
	}
	if n == 1 {
		minArc = 0
	}
	extra := max(avail-float64(n)*minArc, 0)
	slices := make([]mychart.Slice, n)
	angle := 0.0
	for i, item := range active {
		span := minArc + extra*(item.in.value/total)
		end := angle + span + pad
		slices[i] = mychart.Slice{Start: angle, End: end, Pad: pad}
		angle = end
	}
	return slices
}

func computeRadarLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
) {
	initAxislessPlot(layout, SeriesRadar)

	axisCount := len(spec.XAxis.Categories)
	for _, s := range spec.Series {
		if len(s.Points) > axisCount {
			axisCount = len(s.Points)
		}
	}
	if axisCount < 3 {
		axisCount = 3
	}

	axisLabels := make([]string, axisCount)
	for i := 0; i < axisCount; i++ {
		if i < len(spec.XAxis.Categories) && strings.TrimSpace(spec.XAxis.Categories[i]) != "" {
			axisLabels[i] = strings.TrimSpace(spec.XAxis.Categories[i])
			continue
		}
		for _, s := range spec.Series {
			if i < len(s.Points) && strings.TrimSpace(s.Points[i].Label) != "" {
				axisLabels[i] = strings.TrimSpace(s.Points[i].Label)
				break
			}
		}
		if axisLabels[i] == "" {
			axisLabels[i] = fmt.Sprintf("A%d", i+1)
		}
	}

	maxVal := 0.0
	for _, s := range spec.Series {
		if opts.HiddenSeries[s.ID] {
			continue
		}
		for _, pt := range s.Points {
			if pt.NonFinite || pt.Y == nil {
				layout.NonFiniteCount++
				continue
			}
			if *pt.Y > maxVal {
				maxVal = *pt.Y
			}
		}
	}
	if spec.YAxis.Max != nil && *spec.YAxis.Max > 0 {
		maxVal = *spec.YAxis.Max
	}
	if maxVal <= 0 {
		maxVal = 1
	}

	cx := layout.Width / 2
	cy := layout.PlotRect.Y + layout.PlotRect.H/2
	radius := max(min(layout.PlotRect.W, layout.PlotRect.H)*0.36, 28)

	radar := &RadarLayout{
		Center:   PointF{X: cx, Y: cy},
		Radius:   radius,
		Rings:    defaultRadarRings,
		MaxValue: maxVal,
	}

	for i := 0; i < axisCount; i++ {
		a := 2 * math.Pi * float64(i) / float64(axisCount)
		ex, ey := mychart.Polar(cx, cy, radius, a)
		lx, ly := mychart.Polar(cx, cy, radius+16, a)
		radar.Axes = append(radar.Axes, RadarAxisLayout{
			Index:    i,
			Label:    axisLabels[i],
			Angle:    a,
			End:      PointF{X: ex, Y: ey},
			LabelPos: PointF{X: lx, Y: ly},
		})
	}

	for idx, s := range spec.Series {
		col := ResolveSeriesColor(palette, s.ColorToken, idx)
		hidden := opts.HiddenSeries[s.ID]
		layout.Legend = append(layout.Legend, LegendEntry{
			SeriesID: s.ID,
			Label:    s.Label,
			Kind:     SeriesRadar,
			RunID:    s.RunID,
			Color:    col,
			Hidden:   hidden,
		})
		if hidden {
			continue
		}
		unit := firstNonEmpty(s.Unit, spec.YAxis.Unit)
		poly := RadarPolygonLayout{
			SeriesID:  s.ID,
			Label:     s.Label,
			RunID:     s.RunID,
			Color:     col,
			FillColor: AreaFillColor(col, 24),
			Points:    make([]PointF, axisCount),
			Values:    make([]float64, axisCount),
		}
		for i := 0; i < axisCount; i++ {
			v := 0.0
			if i < len(s.Points) && !s.Points[i].NonFinite && s.Points[i].Y != nil {
				v = max(*s.Points[i].Y, 0)
			}
			r := radius * float32(min(v/maxVal, 1))
			px, py := mychart.Polar(cx, cy, r, radar.Axes[i].Angle)
			poly.Points[i] = PointF{X: px, Y: py}
			poly.Values[i] = v
			layout.HitTargets = append(layout.HitTargets, HitTarget{
				SeriesID:    s.ID,
				SeriesLabel: s.Label,
				Kind:        SeriesRadar,
				RunID:       s.RunID,
				PointIndex:  i,
				X:           float64(i),
				Y:           v,
				PointLabel:  axisLabels[i],
				Unit:        unit,
				Screen:      PointF{X: px, Y: py},
				Color:       col,
				DetailLines: []string{
					fmt.Sprintf("%s: %s", axisLabels[i], FormatTickValue(v, unit)),
				},
			})
		}
		radar.Polygons = append(radar.Polygons, poly)
	}

	layout.Radar = radar
}

func computeRadialGaugeLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	opts LayoutOptions,
) {
	kind := spec.Series[0].Kind
	initAxislessPlot(layout, kind)

	inputs, nonFinite := collectPolarSliceInputs(spec, opts.HiddenSeries)
	layout.NonFiniteCount = nonFinite

	if kind == SeriesGauge {
		computeGaugeLayout(layout, spec, palette, inputs)
		return
	}

	cx := layout.Width / 2
	cy := layout.PlotRect.Y + layout.PlotRect.H/2
	outerR := max(min(layout.PlotRect.W, layout.PlotRect.H)*0.44, 28)

	maxVal := 100.0
	if spec.GaugeMax != nil {
		maxVal = *spec.GaugeMax
	} else if spec.YAxis.Max != nil {
		maxVal = *spec.YAxis.Max
	} else {
		peak := 0.0
		for _, in := range inputs {
			if !in.hidden && in.value > peak {
				peak = in.value
			}
		}
		if peak > 0 && peak <= 1 {
			maxVal = 1
		} else if peak > 100 {
			maxVal = peak
		}
	}
	minVal := 0.0
	if spec.GaugeMin != nil {
		minVal = *spec.GaugeMin
	} else if spec.YAxis.Min != nil {
		minVal = *spec.YAxis.Min
	}

	var active []polarSliceInput
	for _, in := range inputs {
		col := ResolveSeriesColor(palette, in.colorToken, in.sliceIndex)
		ratio := clamp01((in.value - minVal) / max(maxVal-minVal, 1e-9))
		layout.Legend = append(layout.Legend, LegendEntry{
			SeriesID: in.key,
			Label:    fmt.Sprintf("%s \u00b7 %s (%.0f%%)", in.label, FormatTickValue(in.value, in.unit), ratio*100),
			Kind:     SeriesRadial,
			Color:    col,
			Hidden:   in.hidden,
		})
		if !in.hidden {
			active = append(active, in)
		}
	}

	n := max(len(active), 1)
	innerLimit := outerR * 0.28
	bandSpan := (outerR - innerLimit) / float32(n)
	gap := min(bandSpan*0.24, 5)
	thickness := max(bandSpan-gap, 4)

	radial := &RadialLayout{
		Kind:        SeriesRadial,
		Center:      PointF{X: cx, Y: cy},
		OuterRadius: outerR,
		InnerRadius: innerLimit,
		CenterTitle: spec.CenterLabel,
		CenterValue: spec.CenterValue,
	}

	for i, in := range active {
		col := ResolveSeriesColor(palette, in.colorToken, in.sliceIndex)
		ratio := clamp01((in.value - minVal) / max(maxVal-minVal, 1e-9))
		rOut := outerR - float32(i)*bandSpan
		rIn := max(rOut-thickness, 2)
		endA := defaultRadialStartAngle + ratio*defaultRadialFullAngle
		radial.Rings = append(radial.Rings, RadialRingLayout{
			SeriesID:    in.key,
			Index:       in.sliceIndex,
			Label:       in.label,
			Value:       in.value,
			Min:         minVal,
			Max:         maxVal,
			Ratio:       ratio,
			InnerRadius: rIn,
			OuterRadius: rOut,
			StartAngle:  defaultRadialStartAngle,
			EndAngle:    endA,
			TrackEnd:    defaultRadialFullAngle,
			Color:       col,
			TrackColor:  layout.Colors.TrackFill,
			Unit:        in.unit,
		})
		midR := (rIn + rOut) / 2
		hx, hy := mychart.Polar(cx, cy, midR, max(endA/2, 0.25))
		pct := ratio * 100
		layout.HitTargets = append(layout.HitTargets, HitTarget{
			SeriesID:    in.key,
			SeriesLabel: in.label,
			Kind:        SeriesRadial,
			PointIndex:  in.sliceIndex,
			X:           float64(in.sliceIndex),
			Y:           in.value,
			PointLabel:  in.label,
			Unit:        in.unit,
			Screen:      PointF{X: hx, Y: hy},
			Color:       col,
			Percent:     &pct,
			DetailLines: []string{
				fmt.Sprintf("%s / %s (%.1f%%)", FormatTickValue(in.value, in.unit), FormatTickValue(maxVal, in.unit), pct),
			},
		})
	}

	layout.Radial = radial
}

func computeGaugeLayout(
	layout *ChartLayout,
	spec ChartSpec,
	palette theme.DerivedPalette,
	inputs []polarSliceInput,
) {
	val := 0.0
	label := spec.Title
	unit := spec.YAxis.Unit
	colorTok := ""
	key := "gauge-0"
	if len(spec.Series) > 0 {
		if spec.Series[0].Label != "" {
			label = spec.Series[0].Label
		}
		if spec.Series[0].Unit != "" {
			unit = spec.Series[0].Unit
		}
		colorTok = spec.Series[0].ColorToken
		key = spec.Series[0].ID
	}
	if len(inputs) > 0 {
		val = inputs[0].value
		if inputs[0].label != "" {
			label = inputs[0].label
		}
		if inputs[0].unit != "" {
			unit = inputs[0].unit
		}
		if inputs[0].colorToken != "" {
			colorTok = inputs[0].colorToken
		}
		key = inputs[0].key
	}

	minVal := 0.0
	maxVal := 100.0
	if spec.GaugeMin != nil {
		minVal = *spec.GaugeMin
	} else if spec.YAxis.Min != nil {
		minVal = *spec.YAxis.Min
	}
	if spec.GaugeMax != nil {
		maxVal = *spec.GaugeMax
	} else if spec.YAxis.Max != nil {
		maxVal = *spec.YAxis.Max
	} else if val >= 0 && val <= 1 {
		maxVal = 1
	} else if val > 100 {
		maxVal = val
	}

	ratio := clamp01((val - minVal) / max(maxVal-minVal, 1e-9))
	col := ResolveSeriesColor(palette, colorTok, 0)

	cx := layout.Width / 2
	cy := layout.PlotRect.Y + layout.PlotRect.H*0.78
	outerR := max(min(layout.PlotRect.W*0.44, layout.PlotRect.H*0.72), 34)
	innerR := outerR * 0.66
	endA := defaultGaugeStartAngle + ratio*(defaultGaugeEndAngle-defaultGaugeStartAngle)

	centerVal := spec.CenterValue
	if centerVal == "" {
		if maxVal == 1 && unit == "" {
			centerVal = fmt.Sprintf("%.0f%%", ratio*100)
		} else {
			centerVal = FormatTickValue(val, unit)
		}
	}
	centerTitle := spec.CenterLabel
	if centerTitle == "" {
		centerTitle = label
	}

	ring := RadialRingLayout{
		SeriesID:    key,
		Index:       0,
		Label:       label,
		Value:       val,
		Min:         minVal,
		Max:         maxVal,
		Ratio:       ratio,
		InnerRadius: innerR,
		OuterRadius: outerR,
		StartAngle:  defaultGaugeStartAngle,
		EndAngle:    endA,
		TrackEnd:    defaultGaugeEndAngle,
		Color:       col,
		TrackColor:  layout.Colors.TrackFill,
		Unit:        unit,
	}

	layout.Radial = &RadialLayout{
		Kind:        SeriesGauge,
		Center:      PointF{X: cx, Y: cy},
		OuterRadius: outerR,
		InnerRadius: innerR,
		Rings:       []RadialRingLayout{ring},
		CenterTitle: centerTitle,
		CenterValue: centerVal,
	}

	midR := (innerR + outerR) / 2
	hx, hy := mychart.Polar(cx, cy, midR, (defaultGaugeStartAngle+endA)/2)
	pct := ratio * 100
	layout.HitTargets = append(layout.HitTargets, HitTarget{
		SeriesID:    key,
		SeriesLabel: label,
		Kind:        SeriesGauge,
		PointIndex:  0,
		X:           0,
		Y:           val,
		PointLabel:  label,
		Unit:        unit,
		Screen:      PointF{X: hx, Y: hy},
		Color:       col,
		Percent:     &pct,
		DetailLines: []string{
			fmt.Sprintf("%s (%.1f%% of [%s..%s])",
				FormatTickValue(val, unit), pct, FormatTickValue(minVal, ""), FormatTickValue(maxVal, "")),
		},
	})
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

package chart

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

const NumberFormatTabular = "tnum"

var (
	ErrInvalidChartSpec        = errors.New("chart: invalid chart spec")
	ErrForbiddenWebViewContent = errors.New("chart: webview/html/js content is forbidden")
)

type SeriesKind string

const (
	SeriesLine             SeriesKind = "line"
	SeriesBar              SeriesKind = "bar"
	SeriesScatter          SeriesKind = "scatter"
	SeriesArea             SeriesKind = "area"
	SeriesPie              SeriesKind = "pie"
	SeriesDonut            SeriesKind = "donut"
	SeriesHorizontalBar    SeriesKind = "horizontal_bar"
	SeriesRadar            SeriesKind = "radar"
	SeriesRadial           SeriesKind = "radial"
	SeriesGauge            SeriesKind = "gauge"
	SeriesSingleStackedBar SeriesKind = "single_stacked_bar"
	SeriesSparkline        SeriesKind = "sparkline"
	SeriesWaterfall        SeriesKind = "waterfall"
	SeriesFunnel           SeriesKind = "funnel"
	SeriesHeatmap          SeriesKind = "heatmap"
	SeriesGantt            SeriesKind = "gantt"
	SeriesDistribution     SeriesKind = "distribution"
	SeriesDumbbell         SeriesKind = "dumbbell"
	SeriesIntervals        SeriesKind = "intervals"
	SeriesStatusTimeline   SeriesKind = "status_timeline"
	SeriesLeaderboard      SeriesKind = "leaderboard"
	SeriesChecksRing       SeriesKind = "checks_ring"
)

func (k SeriesKind) Valid() bool {
	switch k {
	case SeriesLine, SeriesBar, SeriesScatter, SeriesArea, SeriesPie, SeriesDonut,
		SeriesHorizontalBar, SeriesRadar, SeriesRadial, SeriesGauge,
		SeriesSingleStackedBar, SeriesSparkline, SeriesWaterfall, SeriesFunnel,
		SeriesHeatmap, SeriesGantt, SeriesDistribution, SeriesDumbbell,
		SeriesIntervals, SeriesStatusTimeline, SeriesLeaderboard, SeriesChecksRing:
		return true
	}
	return false
}

// IsPolar reports whether this series kind uses polar/circular coordinates.
func (k SeriesKind) IsPolar() bool {
	switch k {
	case SeriesPie, SeriesDonut, SeriesRadar, SeriesRadial, SeriesGauge, SeriesChecksRing:
		return true
	}
	return false
}

// OmitsAxes reports whether this series kind renders without Cartesian X/Y axes.
func (k SeriesKind) OmitsAxes() bool {
	if k.IsPolar() {
		return true
	}
	switch k {
	case SeriesSingleStackedBar, SeriesSparkline, SeriesFunnel,
		SeriesHeatmap, SeriesStatusTimeline, SeriesLeaderboard:
		return true
	}
	return false
}

func (k SeriesKind) isClassicCartesian() bool {
	return k == SeriesLine || k == SeriesBar || k == SeriesScatter
}

// StackedMode controls how multi-series area or bar charts stack values.
type StackedMode string

const (
	StackNone    StackedMode = ""
	StackNormal  StackedMode = "stacked"
	StackPercent StackedMode = "percent"
)

func (m StackedMode) Valid() bool {
	switch m {
	case StackNone, "normal", StackNormal, StackPercent:
		return true
	}
	return false
}

// GoodWhen indicates whether positive or negative deltas represent improvement.
type GoodWhen string

const (
	GoodWhenNeutral GoodWhen = ""
	GoodWhenUp      GoodWhen = "up"
	GoodWhenDown    GoodWhen = "down"
)

func (g GoodWhen) Valid() bool {
	switch g {
	case GoodWhenNeutral, "neutral", GoodWhenUp, GoodWhenDown:
		return true
	}
	return false
}

type AxisScale string

const (
	AxisLinear AxisScale = "linear"
	AxisLog    AxisScale = "log"
)

func (s AxisScale) Valid() bool {
	return s == AxisLinear || s == AxisLog
}

type MarkerAxis string

const (
	MarkerAxisX MarkerAxis = "x"
	MarkerAxisY MarkerAxis = "y"
)

func (a MarkerAxis) Valid() bool {
	return a == MarkerAxisX || a == MarkerAxisY
}

// ArtifactImageFormat enumerates static image formats permitted for complex
// plot fallbacks. HTML, JS, or interactive WebView bundles are strictly forbidden.
type ArtifactImageFormat string

const (
	ArtifactFormatPNG ArtifactImageFormat = "png"
	ArtifactFormatSVG ArtifactImageFormat = "svg"
)

func (f ArtifactImageFormat) Valid() bool {
	return f == ArtifactFormatPNG || f == ArtifactFormatSVG
}

type ChartRenderMode string

const (
	RenderModeNative           ChartRenderMode = "native"
	RenderModeArtifactFallback ChartRenderMode = "artifact_fallback"
)

type AxisSpec struct {
	Label      string    `json:"label"`
	Unit       string    `json:"unit,omitempty"`
	Scale      AxisScale `json:"scale"`
	Min        *float64  `json:"min,omitempty"`
	Max        *float64  `json:"max,omitempty"`
	FormatHint string    `json:"format_hint,omitempty"`
	Categories []string  `json:"categories,omitempty"`
}

func (a AxisSpec) Validate() error {
	if strings.TrimSpace(a.Label) == "" {
		return fmt.Errorf("%w: axis label is required", ErrInvalidChartSpec)
	}
	if !a.Scale.Valid() {
		return fmt.Errorf("%w: unsupported axis scale %q", ErrInvalidChartSpec, a.Scale)
	}
	return validateAxisBounds(a)
}

func validateOptionalAxis(a AxisSpec) error {
	if a.Scale != "" && !a.Scale.Valid() {
		return fmt.Errorf("%w: unsupported axis scale %q", ErrInvalidChartSpec, a.Scale)
	}
	return validateAxisBounds(a)
}

func validateAxisBounds(a AxisSpec) error {
	if a.Min != nil && !isFinite64(*a.Min) {
		return fmt.Errorf("%w: axis min must be finite", ErrInvalidChartSpec)
	}
	if a.Max != nil && !isFinite64(*a.Max) {
		return fmt.Errorf("%w: axis max must be finite", ErrInvalidChartSpec)
	}
	if a.Min != nil && a.Max != nil && *a.Min >= *a.Max {
		return fmt.Errorf("%w: axis min %v must be less than max %v", ErrInvalidChartSpec, *a.Min, *a.Max)
	}
	if a.Scale == AxisLog && a.Min != nil && *a.Min <= 0 {
		return fmt.Errorf("%w: log axis min %v must be > 0", ErrInvalidChartSpec, *a.Min)
	}
	if a.FormatHint != "" && a.FormatHint != NumberFormatTabular {
		return fmt.Errorf("%w: unsupported axis format hint %q", ErrInvalidChartSpec, a.FormatHint)
	}
	return nil
}

// RangePoint encodes a start-to-end span for Gantt and Dumbbell charts.
type RangePoint struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

func (r RangePoint) Validate() error {
	if !isFinite64(r.Start) || !isFinite64(r.End) {
		return fmt.Errorf("%w: range start/end must be finite", ErrInvalidChartSpec)
	}
	return nil
}

// BoxPoint encodes five-number summary quartiles for Distribution box-whisker plots.
type BoxPoint struct {
	Min    float64 `json:"min"`
	Q1     float64 `json:"q1"`
	Median float64 `json:"median"`
	Q3     float64 `json:"q3"`
	Max    float64 `json:"max"`
}

func (b BoxPoint) Validate() error {
	if !isFinite64(b.Min) || !isFinite64(b.Q1) || !isFinite64(b.Median) ||
		!isFinite64(b.Q3) || !isFinite64(b.Max) {
		return fmt.Errorf("%w: box summary values must be finite", ErrInvalidChartSpec)
	}
	if b.Min > b.Q1 || b.Q1 > b.Median || b.Median > b.Q3 || b.Q3 > b.Max {
		return fmt.Errorf("%w: box summary must satisfy min <= q1 <= median <= q3 <= max", ErrInvalidChartSpec)
	}
	return nil
}

// HeatCell encodes one matrix entry in a Heatmap; nil Value marks an empty/null cell.
type HeatCell struct {
	Row   int      `json:"row"`
	Col   int      `json:"col"`
	Value *float64 `json:"value,omitempty"`
	Label string   `json:"label,omitempty"`
}

func (h HeatCell) Validate() error {
	if h.Row < 0 || h.Col < 0 {
		return fmt.Errorf("%w: heat cell row/col must be non-negative", ErrInvalidChartSpec)
	}
	if h.Value != nil && !isFinite64(*h.Value) {
		return fmt.Errorf("%w: heat cell value must be finite", ErrInvalidChartSpec)
	}
	return nil
}

// StatusCell encodes one discrete operational status interval for StatusTimeline.
type StatusCell struct {
	Label string `json:"label,omitempty"`
	State string `json:"state"`
	Value string `json:"value,omitempty"`
}

// ChartPoint is one datum in a native ChartSeries. Non-finite observations must
// be encoded with NonFinite set to true and Y omitted/nil so JSON stays valid.
type ChartPoint struct {
	X          float64     `json:"x"`
	Y          *float64    `json:"y,omitempty"`
	Step       *int64      `json:"step,omitempty"`
	Label      string      `json:"label,omitempty"`
	NonFinite  bool        `json:"non_finite,omitempty"`
	Low        *float64    `json:"low,omitempty"`
	High       *float64    `json:"high,omitempty"`
	Range      *RangePoint `json:"range,omitempty"`
	Box        *BoxPoint   `json:"box,omitempty"`
	Progress   *float64    `json:"progress,omitempty"`
	Delta      *float64    `json:"delta,omitempty"`
	IsTotal    bool        `json:"is_total,omitempty"`
	State      string      `json:"state,omitempty"`
	ColorToken string      `json:"color_token,omitempty"`
	Row        int         `json:"row,omitempty"`
	Col        int         `json:"col,omitempty"`
}

func (p ChartPoint) Validate() error {
	if !isFinite64(p.X) {
		return fmt.Errorf("%w: point x must be finite", ErrInvalidChartSpec)
	}
	if p.Low != nil && !isFinite64(*p.Low) {
		return fmt.Errorf("%w: point low must be finite", ErrInvalidChartSpec)
	}
	if p.High != nil && !isFinite64(*p.High) {
		return fmt.Errorf("%w: point high must be finite", ErrInvalidChartSpec)
	}
	if p.Low != nil && p.High != nil && *p.Low > *p.High {
		return fmt.Errorf("%w: point low %v must be <= high %v", ErrInvalidChartSpec, *p.Low, *p.High)
	}
	if p.Range != nil {
		if err := p.Range.Validate(); err != nil {
			return err
		}
	}
	if p.Box != nil {
		if err := p.Box.Validate(); err != nil {
			return err
		}
	}
	if p.Progress != nil && !isFinite64(*p.Progress) {
		return fmt.Errorf("%w: point progress must be finite", ErrInvalidChartSpec)
	}
	if p.Delta != nil && !isFinite64(*p.Delta) {
		return fmt.Errorf("%w: point delta must be finite", ErrInvalidChartSpec)
	}
	if p.NonFinite {
		if p.Y != nil {
			return fmt.Errorf("%w: non-finite point must omit numeric y", ErrInvalidChartSpec)
		}
		return nil
	}
	if p.Y != nil {
		if !isFinite64(*p.Y) {
			return fmt.Errorf("%w: point y must be finite (set non_finite=true instead)", ErrInvalidChartSpec)
		}
		return nil
	}
	if p.Range != nil || p.Box != nil || strings.TrimSpace(p.State) != "" || (p.Low != nil && p.High != nil) {
		return nil
	}
	return fmt.Errorf("%w: finite point requires y value", ErrInvalidChartSpec)
}

type ChartSeries struct {
	ID         string       `json:"id"`
	Label      string       `json:"label"`
	Kind       SeriesKind   `json:"kind"`
	Unit       string       `json:"unit,omitempty"`
	RunID      string       `json:"run_id,omitempty"`
	ColorToken string       `json:"color_token,omitempty"`
	Points     []ChartPoint `json:"points"`
}

func (s ChartSeries) Validate() error {
	if strings.TrimSpace(s.ID) == "" {
		return fmt.Errorf("%w: series id is required", ErrInvalidChartSpec)
	}
	if strings.TrimSpace(s.Label) == "" {
		return fmt.Errorf("%w: series %q label is required", ErrInvalidChartSpec, s.ID)
	}
	if !s.Kind.Valid() {
		return fmt.Errorf("%w: series %q unsupported kind %q", ErrInvalidChartSpec, s.ID, s.Kind)
	}
	for i, pt := range s.Points {
		if err := pt.Validate(); err != nil {
			return fmt.Errorf("series %q point[%d]: %w", s.ID, i, err)
		}
	}
	return nil
}

// BaselineMarker draws a reference threshold or baseline run line on an axis.
type BaselineMarker struct {
	ID        string     `json:"id"`
	Label     string     `json:"label"`
	Axis      MarkerAxis `json:"axis"`
	Value     float64    `json:"value"`
	Unit      string     `json:"unit,omitempty"`
	RunID     string     `json:"run_id,omitempty"`
	IsPrimary bool       `json:"is_primary,omitempty"`
}

func (m BaselineMarker) Validate() error {
	if strings.TrimSpace(m.ID) == "" {
		return fmt.Errorf("%w: baseline marker id is required", ErrInvalidChartSpec)
	}
	if strings.TrimSpace(m.Label) == "" {
		return fmt.Errorf("%w: baseline marker %q label is required", ErrInvalidChartSpec, m.ID)
	}
	if !m.Axis.Valid() {
		return fmt.Errorf("%w: baseline marker %q invalid axis %q", ErrInvalidChartSpec, m.ID, m.Axis)
	}
	if !isFinite64(m.Value) {
		return fmt.Errorf("%w: baseline marker %q value must be finite", ErrInvalidChartSpec, m.ID)
	}
	return nil
}

// ArtifactFallback points to a pre-rendered static PNG or SVG artifact for
// complex plots without introducing any WebView or HTML/JS runtime.
type ArtifactFallback struct {
	ArtifactID string              `json:"artifact_id"`
	Format     ArtifactImageFormat `json:"format"`
	Path       string              `json:"path"`
	SHA256     string              `json:"sha256"`
	WidthPx    int                 `json:"width_px"`
	HeightPx   int                 `json:"height_px"`
	ByteSize   int64               `json:"byte_size"`
	AltText    string              `json:"alt_text,omitempty"`
	Reason     string              `json:"reason,omitempty"`
}

func (f ArtifactFallback) Validate() error {
	if strings.TrimSpace(f.ArtifactID) == "" {
		return fmt.Errorf("%w: artifact fallback id is required", ErrInvalidChartSpec)
	}
	if isForbiddenWebFormat(string(f.Format)) {
		return fmt.Errorf("%w: artifact fallback format %q", ErrForbiddenWebViewContent, f.Format)
	}
	if !f.Format.Valid() {
		return fmt.Errorf("%w: unsupported artifact fallback format %q", ErrInvalidChartSpec, f.Format)
	}
	if err := validateSafeArtifactPath(f.Path); err != nil {
		return err
	}
	lowerPath := strings.ToLower(f.Path)
	if strings.HasSuffix(lowerPath, ".html") || strings.HasSuffix(lowerPath, ".htm") ||
		strings.HasSuffix(lowerPath, ".js") || strings.HasSuffix(lowerPath, ".mjs") {
		return fmt.Errorf("%w: artifact fallback path %q", ErrForbiddenWebViewContent, f.Path)
	}
	wantExt := "." + string(f.Format)
	if !strings.HasSuffix(lowerPath, wantExt) {
		return fmt.Errorf("%w: artifact fallback path %q must end with %s", ErrInvalidChartSpec, f.Path, wantExt)
	}
	if !isValidSHA256Hex(f.SHA256) {
		return fmt.Errorf("%w: artifact fallback sha256 must be 64 lowercase hex chars", ErrInvalidChartSpec)
	}
	if f.WidthPx <= 0 || f.HeightPx <= 0 {
		return fmt.Errorf("%w: artifact fallback dimensions must be positive", ErrInvalidChartSpec)
	}
	if f.ByteSize <= 0 {
		return fmt.Errorf("%w: artifact fallback byte_size must be positive", ErrInvalidChartSpec)
	}
	return nil
}

// ChartSpec is the native chart specification rendered directly by MyGo
// canvas primitives, or via a verified PNG/SVG ArtifactFallback when complex
// plotting is required. Zero WebView rendering is permitted.
type ChartSpec struct {
	ID               string            `json:"id"`
	Title            string            `json:"title"`
	Subtitle         string            `json:"subtitle,omitempty"`
	XAxis            AxisSpec          `json:"x_axis"`
	YAxis            AxisSpec          `json:"y_axis"`
	Series           []ChartSeries     `json:"series,omitempty"`
	BaselineMarkers  []BaselineMarker  `json:"baseline_markers,omitempty"`
	ArtifactFallback *ArtifactFallback `json:"artifact_fallback,omitempty"`
	HideAxisSummary  bool              `json:"hide_axis_summary,omitempty"`
	Stacked          StackedMode       `json:"stacked,omitempty"`
	ForecastFrom     *float64          `json:"forecast_from,omitempty"`
	GoodWhen         GoodWhen          `json:"good_when,omitempty"`
	HeatCells        []HeatCell        `json:"heat_cells,omitempty"`
	StatusCells      []StatusCell      `json:"status_cells,omitempty"`
	RowLabels        []string          `json:"row_labels,omitempty"`
	ColLabels        []string          `json:"col_labels,omitempty"`
	GaugeMin         *float64          `json:"gauge_min,omitempty"`
	GaugeMax         *float64          `json:"gauge_max,omitempty"`
	CenterLabel      string            `json:"center_label,omitempty"`
	CenterValue      string            `json:"center_value,omitempty"`
	InnerRadiusRatio float32           `json:"inner_radius_ratio,omitempty"`
	ShowValues       bool              `json:"show_values,omitempty"`
}

func (c ChartSpec) EffectiveMode() ChartRenderMode {
	if len(c.Series) == 0 && len(c.HeatCells) == 0 && len(c.StatusCells) == 0 && c.ArtifactFallback != nil {
		return RenderModeArtifactFallback
	}
	return RenderModeNative
}

// Validate verifies ChartSpec invariants. Either at least one native series
// (or matrix/status cells) or a verified PNG/SVG ArtifactFallback must be present.
func (c ChartSpec) Validate() error {
	if strings.TrimSpace(c.ID) == "" {
		return fmt.Errorf("%w: chart id is required", ErrInvalidChartSpec)
	}
	if strings.TrimSpace(c.Title) == "" {
		return fmt.Errorf("%w: chart title is required", ErrInvalidChartSpec)
	}
	if !c.Stacked.Valid() {
		return fmt.Errorf("%w: unsupported stacked mode %q", ErrInvalidChartSpec, c.Stacked)
	}
	if !c.GoodWhen.Valid() {
		return fmt.Errorf("%w: unsupported good_when %q", ErrInvalidChartSpec, c.GoodWhen)
	}
	if c.ForecastFrom != nil && !isFinite64(*c.ForecastFrom) {
		return fmt.Errorf("%w: forecast_from must be finite", ErrInvalidChartSpec)
	}
	if c.GaugeMin != nil && !isFinite64(*c.GaugeMin) {
		return fmt.Errorf("%w: gauge_min must be finite", ErrInvalidChartSpec)
	}
	if c.GaugeMax != nil && !isFinite64(*c.GaugeMax) {
		return fmt.Errorf("%w: gauge_max must be finite", ErrInvalidChartSpec)
	}
	if c.GaugeMin != nil && c.GaugeMax != nil && *c.GaugeMin >= *c.GaugeMax {
		return fmt.Errorf("%w: gauge_min must be < gauge_max", ErrInvalidChartSpec)
	}
	if c.InnerRadiusRatio < 0 || c.InnerRadiusRatio >= 1 {
		return fmt.Errorf("%w: inner_radius_ratio must be in [0, 1)", ErrInvalidChartSpec)
	}
	for i, hc := range c.HeatCells {
		if err := hc.Validate(); err != nil {
			return fmt.Errorf("heat_cells[%d]: %w", i, err)
		}
	}

	hasNativeData := len(c.Series) > 0 || len(c.HeatCells) > 0 || len(c.StatusCells) > 0
	if !hasNativeData && c.ArtifactFallback == nil {
		return fmt.Errorf("%w: chart must define native series or artifact_fallback", ErrInvalidChartSpec)
	}

	if len(c.Series) > 0 {
		hasPolar := false
		hasCartesian := false
		allClassic := true
		var polarKind SeriesKind
		seenSeries := make(map[string]struct{}, len(c.Series))
		for _, s := range c.Series {
			if err := s.Validate(); err != nil {
				return err
			}
			if _, dup := seenSeries[s.ID]; dup {
				return fmt.Errorf("%w: duplicate series id %q", ErrInvalidChartSpec, s.ID)
			}
			seenSeries[s.ID] = struct{}{}
			if s.Kind.IsPolar() {
				if hasPolar && s.Kind != polarKind {
					return fmt.Errorf("%w: cannot mix polar series kinds %q and %q",
						ErrInvalidChartSpec, polarKind, s.Kind)
				}
				hasPolar = true
				polarKind = s.Kind
			} else {
				hasCartesian = true
			}
			if !s.Kind.isClassicCartesian() {
				allClassic = false
			}
		}
		if hasPolar && hasCartesian {
			return fmt.Errorf("%w: cannot mix polar and cartesian series", ErrInvalidChartSpec)
		}
		if allClassic {
			if err := c.XAxis.Validate(); err != nil {
				return fmt.Errorf("x_axis: %w", err)
			}
			if err := c.YAxis.Validate(); err != nil {
				return fmt.Errorf("y_axis: %w", err)
			}
		} else {
			if err := validateOptionalAxis(c.XAxis); err != nil {
				return fmt.Errorf("x_axis: %w", err)
			}
			if err := validateOptionalAxis(c.YAxis); err != nil {
				return fmt.Errorf("y_axis: %w", err)
			}
		}
	} else if hasNativeData {
		if err := validateOptionalAxis(c.XAxis); err != nil {
			return fmt.Errorf("x_axis: %w", err)
		}
		if err := validateOptionalAxis(c.YAxis); err != nil {
			return fmt.Errorf("y_axis: %w", err)
		}
	}

	seenMarkers := make(map[string]struct{}, len(c.BaselineMarkers))
	for _, m := range c.BaselineMarkers {
		if err := m.Validate(); err != nil {
			return err
		}
		if _, dup := seenMarkers[m.ID]; dup {
			return fmt.Errorf("%w: duplicate baseline marker id %q", ErrInvalidChartSpec, m.ID)
		}
		seenMarkers[m.ID] = struct{}{}
	}
	if c.ArtifactFallback != nil {
		if err := c.ArtifactFallback.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func isForbiddenWebFormat(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	switch lower {
	case "html", "htm", "js", "javascript", "webview", "iframe", "text/html", "application/javascript":
		return true
	}
	return strings.Contains(lower, "html") || strings.Contains(lower, "javascript") || strings.Contains(lower, "webview")
}

func validateSafeArtifactPath(p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("%w: empty artifact path", ErrInvalidChartSpec)
	}
	if strings.ContainsAny(p, "\x00\r\n") {
		return fmt.Errorf("%w: artifact path contains control characters", ErrInvalidChartSpec)
	}
	norm := strings.ReplaceAll(p, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: path traversal in artifact path %q", ErrInvalidChartSpec, p)
		}
	}
	return nil
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isFinite64(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

package researchv1

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// Chart validation errors.
var (
	ErrInvalidChartSpec        = errors.New("researchv1: invalid chart spec")
	ErrForbiddenWebViewContent = errors.New("researchv1: webview/html/js content is forbidden")
)

// SeriesKind selects a native chart series renderer (zero WebView).
type SeriesKind string

const (
	SeriesLine    SeriesKind = "line"
	SeriesBar     SeriesKind = "bar"
	SeriesScatter SeriesKind = "scatter"
)

// Valid reports whether k is a supported native series kind.
func (k SeriesKind) Valid() bool {
	switch k {
	case SeriesLine, SeriesBar, SeriesScatter:
		return true
	}
	return false
}

// AxisScale configures linear or logarithmic scaling on a chart axis.
type AxisScale string

const (
	AxisLinear AxisScale = "linear"
	AxisLog    AxisScale = "log"
)

// Valid reports whether s is a supported axis scale.
func (s AxisScale) Valid() bool {
	return s == AxisLinear || s == AxisLog
}

// MarkerAxis identifies which axis a BaselineMarker is anchored to.
type MarkerAxis string

const (
	MarkerAxisX MarkerAxis = "x"
	MarkerAxisY MarkerAxis = "y"
)

// Valid reports whether a is a valid marker axis.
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

// Valid reports whether f is a permitted static image fallback format.
func (f ArtifactImageFormat) Valid() bool {
	return f == ArtifactFormatPNG || f == ArtifactFormatSVG
}

// ChartRenderMode identifies how the native client renders a ChartSpec.
type ChartRenderMode string

const (
	RenderModeNative           ChartRenderMode = "native"
	RenderModeArtifactFallback ChartRenderMode = "artifact_fallback"
)

// AxisSpec describes one native chart axis with label, unit, and optional bounds.
type AxisSpec struct {
	Label      string    `json:"label"`
	Unit       string    `json:"unit,omitempty"`
	Scale      AxisScale `json:"scale"`
	Min        *float64  `json:"min,omitempty"`
	Max        *float64  `json:"max,omitempty"`
	FormatHint string    `json:"format_hint,omitempty"`
}

// Validate checks axis invariants and rejects non-finite or inverted bounds.
func (a AxisSpec) Validate() error {
	if strings.TrimSpace(a.Label) == "" {
		return fmt.Errorf("%w: axis label is required", ErrInvalidChartSpec)
	}
	if !a.Scale.Valid() {
		return fmt.Errorf("%w: unsupported axis scale %q", ErrInvalidChartSpec, a.Scale)
	}
	if a.Min != nil && !isFinite(*a.Min) {
		return fmt.Errorf("%w: axis min must be finite", ErrInvalidChartSpec)
	}
	if a.Max != nil && !isFinite(*a.Max) {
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

// ChartPoint is one datum in a native ChartSeries. Non-finite observations must
// be encoded with NonFinite set to true and Y omitted/nil so JSON stays valid.
type ChartPoint struct {
	X         float64  `json:"x"`
	Y         *float64 `json:"y,omitempty"`
	Step      *int64   `json:"step,omitempty"`
	Label     string   `json:"label,omitempty"`
	NonFinite bool     `json:"non_finite,omitempty"`
}

// Validate checks point finiteness and consistency with NonFinite.
func (p ChartPoint) Validate() error {
	if !isFinite(p.X) {
		return fmt.Errorf("%w: point x must be finite", ErrInvalidChartSpec)
	}
	if p.NonFinite {
		if p.Y != nil {
			return fmt.Errorf("%w: non-finite point must omit numeric y", ErrInvalidChartSpec)
		}
		return nil
	}
	if p.Y == nil {
		return fmt.Errorf("%w: finite point requires y value", ErrInvalidChartSpec)
	}
	if !isFinite(*p.Y) {
		return fmt.Errorf("%w: point y must be finite (set non_finite=true instead)", ErrInvalidChartSpec)
	}
	return nil
}

// ChartSeries represents a single line, bar, or scatter series on a ChartSpec.
type ChartSeries struct {
	ID         string       `json:"id"`
	Label      string       `json:"label"`
	Kind       SeriesKind   `json:"kind"`
	Unit       string       `json:"unit,omitempty"`
	RunID      string       `json:"run_id,omitempty"`
	ColorToken string       `json:"color_token,omitempty"`
	Points     []ChartPoint `json:"points"`
}

// Validate checks series metadata and all contained points.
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

// Validate checks marker identifiers, axis, and value finiteness.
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
	if !isFinite(m.Value) {
		return fmt.Errorf("%w: baseline marker %q value must be finite", ErrInvalidChartSpec, m.ID)
	}
	return nil
}

// ArtifactFallback points to a pre-rendered static PNG or SVG artifact for
// complex plots (heatmaps, 3D surfaces, custom Matplotlib figures) without
// introducing any WebView or HTML/JS runtime.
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

// Validate enforces static PNG/SVG-only fallback rules and rejects WebView/HTML/JS
// paths or invalid checksums.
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

// ChartSpec is the versioned native chart contract rendered directly by MyGo
// canvas primitives, or via a verified PNG/SVG ArtifactFallback when complex
// plotting is required. Zero WebView rendering is permitted.
type ChartSpec struct {
	Version          uint8             `json:"version"`
	SchemaVersion    string            `json:"schema_version"`
	ID               string            `json:"id"`
	Title            string            `json:"title"`
	Subtitle         string            `json:"subtitle,omitempty"`
	XAxis            AxisSpec          `json:"x_axis"`
	YAxis            AxisSpec          `json:"y_axis"`
	Series           []ChartSeries     `json:"series,omitempty"`
	BaselineMarkers  []BaselineMarker  `json:"baseline_markers,omitempty"`
	ArtifactFallback *ArtifactFallback `json:"artifact_fallback,omitempty"`
}

// EffectiveMode reports whether the chart renders natively or via static image fallback.
func (c ChartSpec) EffectiveMode() ChartRenderMode {
	if len(c.Series) == 0 && c.ArtifactFallback != nil {
		return RenderModeArtifactFallback
	}
	return RenderModeNative
}

func validateVersionHeader(version uint8, schemaVersion string, sentinel error) error {
	if version != Version1 {
		return fmt.Errorf("%w: unsupported version %d", sentinel, version)
	}
	if schemaVersion != SchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version %q", sentinel, schemaVersion)
	}
	return nil
}

// Validate verifies versioned ChartSpec invariants. Either at least one native
// series or a verified PNG/SVG ArtifactFallback must be present.
func (c ChartSpec) Validate() error {
	if err := validateVersionHeader(c.Version, c.SchemaVersion, ErrInvalidChartSpec); err != nil {
		return err
	}
	if strings.TrimSpace(c.ID) == "" {
		return fmt.Errorf("%w: chart id is required", ErrInvalidChartSpec)
	}
	if strings.TrimSpace(c.Title) == "" {
		return fmt.Errorf("%w: chart title is required", ErrInvalidChartSpec)
	}
	if len(c.Series) == 0 && c.ArtifactFallback == nil {
		return fmt.Errorf("%w: chart must define native series or artifact_fallback", ErrInvalidChartSpec)
	}
	if len(c.Series) > 0 {
		if err := c.XAxis.Validate(); err != nil {
			return fmt.Errorf("x_axis: %w", err)
		}
		if err := c.YAxis.Validate(); err != nil {
			return fmt.Errorf("y_axis: %w", err)
		}
		seenSeries := make(map[string]struct{}, len(c.Series))
		for _, s := range c.Series {
			if err := s.Validate(); err != nil {
				return err
			}
			if _, dup := seenSeries[s.ID]; dup {
				return fmt.Errorf("%w: duplicate series id %q", ErrInvalidChartSpec, s.ID)
			}
			seenSeries[s.ID] = struct{}{}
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

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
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

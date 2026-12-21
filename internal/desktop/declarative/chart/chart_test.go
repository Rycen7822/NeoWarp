package chart

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
)

func testTokens(dark bool) kit.Tokens {
	var th theme.Theme = theme.Campbell()
	if !dark {
		th = theme.Light()
	}
	return kit.TokensFromTheme(th, config.FontSpec{}, config.FontSpec{})
}

func f64Ptr(v float64) *float64 { return &v }
func i64Ptr(v int64) *int64     { return &v }

func makeTestPNG(t *testing.T, w, h int) ([]byte, string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 8), G: uint8(y * 10), B: 140, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func makeTestSVG() ([]byte, string) {
	raw := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="120" height="80" viewBox="0 0 120 80">` +
		`<rect x="4" y="4" width="112" height="72" fill="#3B78FF"/></svg>`)
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func assertReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
	if got := tt.StoreWrites(); len(got) > 0 {
		t.Errorf("store writes outside update: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static reactive effects: %v", got)
	}
}

func TestNoHardcodedRGBOrWebViewInChartSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir chart: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	forbiddenCalls := []string{".Hex(", "s.RGB(", "style.RGB(", "s.RGBA(", "style.RGBA(", "theme.RGB("}
	checked := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		data, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(data)
		for _, bad := range forbiddenCalls {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains hardcoded color constructor %q; must use theme.DerivedPalette", name, bad)
			}
		}
		if match := hexLiteral.FindString(src); match != "" {
			t.Errorf("%s contains hardcoded hex color %q; must use theme.DerivedPalette", name, match)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, data, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			p := strings.ToLower(imp.Path.Value)
			if strings.Contains(p, "webview") || strings.Contains(p, "webkit") {
				t.Errorf("%s imports forbidden webview package %s", name, imp.Path.Value)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "WebView" || sel.Sel.Name == "NewWebView" {
					t.Errorf("%s references forbidden WebView symbol .%s", name, sel.Sel.Name)
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("checked zero chart source files")
	}
}

func TestLineChartLayoutBaselineAndNaNGaps(t *testing.T) {
	pal := theme.Campbell().Palette()
	spec := ChartSpec{
		ID:       "loss-curve",
		Title:    "Validation Loss vs Step",
		Subtitle: "Experiment sweep #12",
		XAxis: AxisSpec{
			Label:      "Step",
			Scale:      AxisLinear,
			FormatHint: NumberFormatTabular,
		},
		YAxis: AxisSpec{
			Label:      "Loss",
			Unit:       "nats",
			Scale:      AxisLinear,
			FormatHint: NumberFormatTabular,
		},
		Series: []ChartSeries{
			{
				ID:         "run-1",
				Label:      "Candidate LR=1e-3",
				Kind:       SeriesLine,
				RunID:      "exp-001",
				ColorToken: "accent",
				Points: []ChartPoint{
					{X: 0, Y: f64Ptr(2.4), Step: i64Ptr(0)},
					{X: 100, Y: f64Ptr(1.8), Step: i64Ptr(100)},
					{X: 200, NonFinite: true, Step: i64Ptr(200)},
					{X: 300, Y: f64Ptr(1.2), Step: i64Ptr(300)},
					{X: 400, Y: f64Ptr(0.95), Step: i64Ptr(400)},
				},
			},
		},
		BaselineMarkers: []BaselineMarker{
			{
				ID:        "base-loss",
				Label:     "Baseline Best",
				Axis:      MarkerAxisY,
				Value:     1.1,
				Unit:      "nats",
				RunID:     "exp-base",
				IsPrimary: true,
			},
		},
	}

	opts := LayoutOptions{
		Width:  600,
		Height: 280,
		BaselineBands: []BaselineBand{
			{
				ID:       "base-ci",
				Label:    "Baseline 95% CI",
				Axis:     MarkerAxisY,
				MinValue: 1.05,
				MaxValue: 1.15,
				RunID:    "exp-base",
			},
		},
	}

	layout, err := ComputeLayout(spec, pal, opts)
	if err != nil {
		t.Fatalf("ComputeLayout: %v", err)
	}
	if layout.Mode != RenderModeNative {
		t.Fatalf("mode = %q, want native", layout.Mode)
	}
	if layout.NonFiniteCount != 1 {
		t.Fatalf("NonFiniteCount = %d, want 1", layout.NonFiniteCount)
	}
	if len(layout.Lines) != 1 {
		t.Fatalf("len(Lines) = %d, want 1", len(layout.Lines))
	}
	if len(layout.Lines[0].Segments) != 2 {
		t.Fatalf("line segments = %d, want 2 (split by NaN gap)", len(layout.Lines[0].Segments))
	}
	if len(layout.Lines[0].Segments[0].Points) != 2 || len(layout.Lines[0].Segments[1].Points) != 2 {
		t.Fatalf("unexpected segment point counts: %d, %d",
			len(layout.Lines[0].Segments[0].Points), len(layout.Lines[0].Segments[1].Points))
	}
	if layout.Lines[0].Color != pal.Raw.Accent.Solid() {
		t.Fatalf("series color = %+v, want theme accent %+v", layout.Lines[0].Color, pal.Raw.Accent.Solid())
	}
	if len(layout.BaselineLines) != 1 || layout.BaselineLines[0].Dashed {
		t.Fatalf("expected 1 solid primary baseline line, got %+v", layout.BaselineLines)
	}
	if len(layout.BaselineBands) != 1 || layout.BaselineBands[0].Rect.H <= 0 {
		t.Fatalf("expected 1 baseline band with positive height, got %+v", layout.BaselineBands)
	}
	if len(layout.XAxis.Ticks) == 0 || len(layout.YAxis.Ticks) == 0 {
		t.Fatalf("expected non-empty axis ticks, got x=%d y=%d", len(layout.XAxis.Ticks), len(layout.YAxis.Ticks))
	}

	lastPt := layout.Lines[0].Segments[1].Points[1]
	hit, ok := layout.HitTest(lastPt.X+2, lastPt.Y-1, 12)
	if !ok {
		t.Fatalf("expected HitTest hit near (%v,%v)", lastPt.X, lastPt.Y)
	}
	if hit.Target.RunID != "exp-001" || math.Abs(hit.Target.Y-0.95) > 1e-6 {
		t.Fatalf("unexpected hit target: %+v", hit.Target)
	}
	if hit.Target.BaselineDelta == nil || math.Abs(*hit.Target.BaselineDelta-(-0.15)) > 1e-6 {
		t.Fatalf("expected baseline delta -0.15, got %v", hit.Target.BaselineDelta)
	}
	if _, ok := layout.HitTest(0, 0, 4); ok {
		t.Fatal("expected HitTest miss at (0,0) with radius 4")
	}
}

func TestBarAndScatterChartsAndLogScale(t *testing.T) {
	pal := theme.Light().Palette()
	barSpec := ChartSpec{
		ID:    "ablation-bar",
		Title: "Ablation Accuracy",
		XAxis: AxisSpec{Label: "Config", Scale: AxisLinear},
		YAxis: AxisSpec{Label: "Accuracy", Unit: "%", Scale: AxisLinear},
		Series: []ChartSeries{
			{
				ID:         "base",
				Label:      "Baseline",
				Kind:       SeriesBar,
				ColorToken: "green",
				Points: []ChartPoint{
					{X: 1, Y: f64Ptr(81.2), Label: "Small"},
					{X: 2, Y: f64Ptr(84.5), Label: "Large"},
				},
			},
			{
				ID:         "variant",
				Label:      "Variant",
				Kind:       SeriesBar,
				ColorToken: "cyan",
				Points: []ChartPoint{
					{X: 1, Y: f64Ptr(83.9), Label: "Small"},
					{X: 2, Y: f64Ptr(87.1), Label: "Large"},
				},
			},
		},
	}
	barLayout, err := ComputeLayout(barSpec, pal, LayoutOptions{Width: 500, Height: 240})
	if err != nil {
		t.Fatalf("bar ComputeLayout: %v", err)
	}
	if len(barLayout.Bars) != 4 {
		t.Fatalf("len(Bars) = %d, want 4", len(barLayout.Bars))
	}
	b0, b1 := barLayout.Bars[0].Rect, barLayout.Bars[2].Rect
	if b0.X+b0.W > b1.X+0.5 {
		t.Fatalf("grouped bars overlap: bar0=%+v bar1=%+v", b0, b1)
	}
	hit, ok := barLayout.HitTest(b1.X+b1.W/2, b1.Y+b1.H/2, 2)
	if !ok || hit.Target.SeriesID != "variant" {
		t.Fatalf("bar containment HitTest = (%+v, %v), want variant", hit, ok)
	}

	scatterSpec := ChartSpec{
		ID:    "latency-scatter",
		Title: "Throughput vs Latency",
		XAxis: AxisSpec{Label: "Batch", Scale: AxisLinear},
		YAxis: AxisSpec{Label: "Latency", Unit: "ms", Scale: AxisLog},
		Series: []ChartSeries{
			{
				ID:    "runs",
				Label: "Sweeps",
				Kind:  SeriesScatter,
				Points: []ChartPoint{
					{X: 8, Y: f64Ptr(1.0)},
					{X: 32, Y: f64Ptr(10.0)},
					{X: 128, Y: f64Ptr(100.0)},
				},
			},
		},
	}
	scLayout, err := ComputeLayout(scatterSpec, pal, LayoutOptions{Width: 500, Height: 240})
	if err != nil {
		t.Fatalf("scatter ComputeLayout: %v", err)
	}
	if len(scLayout.Scatter) != 3 {
		t.Fatalf("len(Scatter) = %d, want 3", len(scLayout.Scatter))
	}
	y0 := scLayout.Scatter[0].Center.Y
	y1 := scLayout.Scatter[1].Center.Y
	y2 := scLayout.Scatter[2].Center.Y
	mid := (y0 + y2) / 2
	if math.Abs(float64(y1-mid)) > 1.5 {
		t.Fatalf("log scale midpoint mismatch: y(1)=%v y(10)=%v y(100)=%v mid=%v", y0, y1, y2, mid)
	}
}

func TestArtifactFallbackPNGSVGAndRejectHTML(t *testing.T) {
	pngBytes, pngSum := makeTestPNG(t, 32, 24)
	svgBytes, svgSum := makeTestSVG()

	pngSpec, err := NewArtifactFallbackSpec(
		"heatmap-1",
		"Attention Weight Heatmap",
		"Complex 2D matrix rendered as static PNG",
		ArtifactFallback{
			ArtifactID: "art-png-1",
			Format:     ArtifactFormatPNG,
			Path:       "artifacts/exp-001/heatmap.png",
			SHA256:     pngSum,
			WidthPx:    32,
			HeightPx:   24,
			ByteSize:   int64(len(pngBytes)),
			AltText:    "Layer 12 attention heatmap",
			Reason:     "2D dense heatmap uses static PNG fallback (zero WebView)",
		},
	)
	if err != nil {
		t.Fatalf("NewArtifactFallbackSpec PNG: %v", err)
	}

	st := NewChartState(testTokens(true))
	if err := st.SetSpec(pngSpec, LayoutOptions{}); err != nil {
		t.Fatalf("SetSpec PNG fallback: %v", err)
	}
	layout, err := st.Layout()
	if err != nil || layout.Mode != RenderModeArtifactFallback {
		t.Fatalf("expected artifact_fallback mode, got %q err=%v", layout.Mode, err)
	}
	if err := st.LoadFallbackArtifact(pngBytes); err != nil {
		t.Fatalf("LoadFallbackArtifact PNG: %v", err)
	}
	if st.CachedFallbackBytes() != int64(len(pngBytes)) {
		t.Fatalf("CachedFallbackBytes = %d, want %d", st.CachedFallbackBytes(), len(pngBytes))
	}

	svgSpec, err := NewArtifactFallbackSpec(
		"surface-svg",
		"Loss Landscape Contour",
		"",
		ArtifactFallback{
			ArtifactID: "art-svg-1",
			Format:     ArtifactFormatSVG,
			Path:       "artifacts/exp-002/contour.svg",
			SHA256:     svgSum,
			WidthPx:    120,
			HeightPx:   80,
			ByteSize:   int64(len(svgBytes)),
			AltText:    "Contour SVG",
			Reason:     "Complex contour uses static SVG fallback",
		},
	)
	if err != nil {
		t.Fatalf("NewArtifactFallbackSpec SVG: %v", err)
	}
	if err := st.SetSpec(svgSpec, LayoutOptions{}); err != nil {
		t.Fatalf("SetSpec SVG fallback: %v", err)
	}
	if err := st.LoadFallbackArtifact(svgBytes); err != nil {
		t.Fatalf("LoadFallbackArtifact SVG: %v", err)
	}

	_, err = NewArtifactFallbackSpec(
		"bad-html",
		"Interactive Plot",
		"",
		ArtifactFallback{
			ArtifactID: "art-html",
			Format:     ArtifactImageFormat("html"),
			Path:       "artifacts/exp-003/plot.html",
			SHA256:     svgSum,
			WidthPx:    400,
			HeightPx:   300,
			ByteSize:   100,
		},
	)
	if !errors.Is(err, ErrForbiddenWebViewContent) {
		t.Fatalf("expected ErrForbiddenWebViewContent for html fallback, got %v", err)
	}

	if released := st.Close(); released != int64(len(svgBytes)) {
		t.Fatalf("Close released %d bytes, want %d", released, len(svgBytes))
	}
	if st.CachedFallbackBytes() != 0 {
		t.Fatalf("expected 0 cached bytes after Close, got %d", st.CachedFallbackBytes())
	}
}

func TestFromViewsChartSpecAndMyGoRender(t *testing.T) {
	vSpec := viewsv1.ChartSpec{
		Type:  viewsv1.ChartLine,
		Title: "Eval F1",
		XAxis: viewsv1.AxisSpec{Label: "Epoch"},
		YAxis: viewsv1.AxisSpec{Label: "F1", Unit: "pts"},
		Series: []viewsv1.ChartSeries{
			{
				Name:  "Run A",
				RunID: "run-a",
				Points: []viewsv1.ChartPoint{
					{X: 1, Y: 72.1},
					{X: 2, Y: 76.4},
					{X: 3, Y: 79.8},
				},
			},
		},
	}
	spec, err := FromViewsChartSpec("eval-f1", vSpec)
	if err != nil {
		t.Fatalf("FromViewsChartSpec: %v", err)
	}

	st := NewChartState(testTokens(true))
	if err := st.SetSpec(spec, LayoutOptions{Width: 480, Height: 220}); err != nil {
		t.Fatalf("SetSpec: %v", err)
	}

	tt := ui.NewTester(func() {
		View(Props{State: st, Label: "Eval Chart"})
	}, 800, 500)
	defer tt.Close()

	layout, _ := st.Layout()
	pt := layout.HitTargets[1].Screen
	if _, ok := st.SetHoverAt(pt.X, pt.Y); !ok {
		t.Fatal("expected hover hit on rendered point")
	}
	tt.Frame()
	if !tt.HasText("Eval F1") {
		t.Fatal("expected rendered chart title Eval F1")
	}
	if !tt.HasText("Run A (run-a)") {
		t.Fatal("expected rendered tooltip title Run A (run-a)")
	}

	st.ClearHover()
	tt.Frame()
	assertReactiveClean(t, tt)
	st.Close()
}

func TestCategoricalBarChartLabelsAndHideDebugAxisFooter(t *testing.T) {
	pal := theme.Campbell().Palette()
	cats := []string{"周一", "周二", "周三", "周四", "周五"}
	pts := make([]ChartPoint, len(cats))
	for i, c := range cats {
		y := float64((i + 1) * 7)
		pts[i] = ChartPoint{X: float64(i), Y: &y, Label: c}
	}
	spec := ChartSpec{
		ID:              "weekly-bar",
		Title:           "本周活跃度",
		XAxis:           AxisSpec{Label: "X", Scale: AxisLinear, Categories: cats},
		YAxis:           AxisSpec{Label: "Y", Scale: AxisLinear},
		Series:          []ChartSeries{{ID: "s1", Label: "事件数", Kind: SeriesBar, Points: pts}},
		HideAxisSummary: true,
	}
	layout, err := ComputeLayout(spec, pal, LayoutOptions{})
	if err != nil {
		t.Fatalf("ComputeLayout: %v", err)
	}
	if !layout.XAxis.Categorical || len(layout.XAxis.Ticks) != len(cats) {
		t.Fatalf("expected %d categorical X ticks, got categorical=%v ticks=%+v",
			len(cats), layout.XAxis.Categorical, layout.XAxis.Ticks)
	}
	for i, want := range cats {
		if layout.XAxis.Ticks[i].Label != want {
			t.Fatalf("XAxis.Ticks[%d].Label = %q, want %q", i, layout.XAxis.Ticks[i].Label, want)
		}
	}

	st := NewChartState(testTokens(true))
	if err := st.SetSpec(spec, LayoutOptions{}); err != nil {
		t.Fatalf("SetSpec: %v", err)
	}
	tt := ui.NewTester(func() {
		View(Props{State: st, Label: "Weekly Bar"})
	}, 760, 420)
	defer tt.Close()
	tt.Frame()

	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "[-0.48") || strings.Contains(txt, "X: X") {
			t.Fatalf("debug axis summary must not render for categorical chart, got text %q", txt)
		}
	}
	assertReactiveClean(t, tt)
	st.Close()
}

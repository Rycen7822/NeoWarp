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

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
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
	forbiddenCalls := []string{
		".Hex(", "s.RGB(", "style.RGB(", "s.RGBA(", "style.RGBA(", "theme.RGB(",
	}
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
			if cl, ok := n.(*ast.CompositeLit); ok {
				if sel, ok := cl.Type.(*ast.SelectorExpr); ok {
					if sel.Sel.Name == "RGBA" || sel.Sel.Name == "RGB" || sel.Sel.Name == "NRGBA" {
						t.Errorf("%s constructs hardcoded color literal %s{...}", name, sel.Sel.Name)
					}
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

func TestPieDonutPaletteRotationHitTestAndCenterSummary(t *testing.T) {
	pal := theme.Campbell().Palette()
	pieSpec := ChartSpec{
		ID:    "module-pie",
		Title: "Module Share",
		Series: []ChartSeries{{
			ID:    "s1",
			Label: "Modules",
			Kind:  SeriesPie,
			Points: []ChartPoint{
				{X: 0, Y: f64Ptr(45), Label: "Core"},
				{X: 1, Y: f64Ptr(30), Label: "UI"},
				{X: 2, Y: f64Ptr(15), Label: "CLI"},
				{X: 3, Y: f64Ptr(10), Label: "Docs"},
			},
		}},
	}
	pieLayout, err := ComputeLayout(pieSpec, pal, LayoutOptions{Width: 480, Height: 240})
	if err != nil {
		t.Fatalf("pie ComputeLayout: %v", err)
	}
	if pieLayout.Polar == nil || len(pieLayout.Polar.Slices) != 4 {
		t.Fatalf("expected 4 pie slices, got %+v", pieLayout.Polar)
	}
	if pieLayout.Polar.InnerRadius != 0 {
		t.Fatalf("pie InnerRadius = %v, want 0", pieLayout.Polar.InnerRadius)
	}
	seenColors := make(map[theme.RGBA]bool)
	for i, sl := range pieLayout.Polar.Slices {
		seenColors[sl.Color] = true
		if !strings.Contains(pieLayout.Legend[i].Label, "%") {
			t.Fatalf("pie legend[%d] = %q, expected percent", i, pieLayout.Legend[i].Label)
		}
	}
	if len(seenColors) != 4 {
		t.Fatalf("expected 4 distinct rotated colors for pie slices, got %d", len(seenColors))
	}

	s0 := pieLayout.Polar.Slices[0]
	hit, ok := pieLayout.HitTest(s0.LabelPos.X, s0.LabelPos.Y, 16)
	if !ok || hit.Target.PointLabel != "Core" {
		t.Fatalf("pie HitTest = (%+v, %v), want Core", hit, ok)
	}

	donutSpec := pieSpec
	donutSpec.ID = "module-donut"
	donutSpec.Series = []ChartSeries{{
		ID:     "s1",
		Label:  "Total",
		Kind:   SeriesDonut,
		Points: pieSpec.Series[0].Points,
	}}
	donutLayout, err := ComputeLayout(donutSpec, pal, LayoutOptions{Width: 480, Height: 240})
	if err != nil {
		t.Fatalf("donut ComputeLayout: %v", err)
	}
	wantInner := donutLayout.Polar.OuterRadius * 0.56
	if math.Abs(float64(donutLayout.Polar.InnerRadius-wantInner)) > 0.5 {
		t.Fatalf("donut InnerRadius = %v, want ~%v", donutLayout.Polar.InnerRadius, wantInner)
	}
	if donutLayout.Polar.CenterValue != "100" || donutLayout.Polar.CenterTitle != "Total" {
		t.Fatalf("donut center = (%q, %q), want (100, Total)",
			donutLayout.Polar.CenterValue, donutLayout.Polar.CenterTitle)
	}
	if _, ok := donutLayout.HitTest(donutLayout.Polar.Center.X, donutLayout.Polar.Center.Y, 16); ok {
		t.Fatal("expected donut center hole HitTest to miss")
	}
	d0 := donutLayout.Polar.Slices[0]
	if hit, ok := donutLayout.HitTest(d0.LabelPos.X, d0.LabelPos.Y, 16); !ok || hit.Target.PointLabel != "Core" {
		t.Fatalf("donut ring HitTest = (%+v, %v), want Core", hit, ok)
	}
}

func TestPolarRejectsMixedCartesianAndHandlesZeroes(t *testing.T) {
	pal := theme.Light().Palette()
	mixed := ChartSpec{
		ID:    "bad-mixed",
		Title: "Mixed",
		XAxis: AxisSpec{Label: "X", Scale: AxisLinear},
		YAxis: AxisSpec{Label: "Y", Scale: AxisLinear},
		Series: []ChartSeries{
			{ID: "p", Label: "Pie", Kind: SeriesPie, Points: []ChartPoint{{X: 0, Y: f64Ptr(10)}}},
			{ID: "l", Label: "Line", Kind: SeriesLine, Points: []ChartPoint{{X: 0, Y: f64Ptr(5)}}},
		},
	}
	if _, err := ComputeLayout(mixed, pal, LayoutOptions{}); !errors.Is(err, ErrInvalidChartSpec) {
		t.Fatalf("expected ErrInvalidChartSpec for mixed polar+cartesian, got %v", err)
	}

	zeroPie := ChartSpec{
		ID:    "zero-pie",
		Title: "All Zero",
		Series: []ChartSeries{{
			ID:    "z",
			Label: "Zeroes",
			Kind:  SeriesPie,
			Points: []ChartPoint{
				{X: 0, Y: f64Ptr(0), Label: "A"},
				{X: 1, Y: f64Ptr(-5), Label: "B"},
			},
		}},
	}
	zLayout, err := ComputeLayout(zeroPie, pal, LayoutOptions{})
	if err != nil {
		t.Fatalf("all-zero pie should gracefully succeed, got %v", err)
	}
	if zLayout.Polar == nil || len(zLayout.Polar.Slices) != 0 {
		t.Fatalf("expected 0 active slices for all-zero pie, got %+v", zLayout.Polar)
	}
}

func TestRadarRadialGaugeAndChecksRing(t *testing.T) {
	pal := theme.Campbell().Palette()
	radarSpec := ChartSpec{
		ID:    "skills-radar",
		Title: "Capabilities",
		XAxis: AxisSpec{Categories: []string{"Speed", "Safety", "Memory", "DX", "Tests"}},
		Series: []ChartSeries{
			{
				ID:    "v1",
				Label: "V1",
				Kind:  SeriesRadar,
				Points: []ChartPoint{
					{X: 0, Y: f64Ptr(80)},
					{X: 1, Y: f64Ptr(90)},
					{X: 2, Y: f64Ptr(70)},
					{X: 3, Y: f64Ptr(85)},
					{X: 4, Y: f64Ptr(95)},
				},
			},
		},
	}
	radarLayout, err := ComputeLayout(radarSpec, pal, LayoutOptions{})
	if err != nil || radarLayout.Radar == nil || len(radarLayout.Radar.Axes) != 5 || len(radarLayout.Radar.Polygons) != 1 {
		t.Fatalf("radar layout failed: err=%v radar=%+v", err, radarLayout.Radar)
	}

	radialSpec := ChartSpec{
		ID:       "goals-radial",
		Title:    "Sprint Goals",
		GaugeMax: f64Ptr(100),
		Series: []ChartSeries{{
			ID:    "g",
			Label: "Goals",
			Kind:  SeriesRadial,
			Points: []ChartPoint{
				{X: 0, Y: f64Ptr(82), Label: "Backend"},
				{X: 1, Y: f64Ptr(64), Label: "Desktop"},
			},
		}},
	}
	radLayout, err := ComputeLayout(radialSpec, pal, LayoutOptions{})
	if err != nil || radLayout.Radial == nil || len(radLayout.Radial.Rings) != 2 {
		t.Fatalf("radial layout failed: err=%v radial=%+v", err, radLayout.Radial)
	}

	gaugeSpec := ChartSpec{
		ID:    "cpu-gauge",
		Title: "CPU Load",
		Series: []ChartSeries{{
			ID:         "cpu",
			Label:      "CPU",
			Kind:       SeriesGauge,
			ColorToken: "warning",
			Points:     []ChartPoint{{X: 0, Y: f64Ptr(0.76), Label: "Load"}},
		}},
	}
	gLayout, err := ComputeLayout(gaugeSpec, pal, LayoutOptions{})
	if err != nil || gLayout.Radial == nil || len(gLayout.Radial.Rings) != 1 {
		t.Fatalf("gauge layout failed: err=%v radial=%+v", err, gLayout.Radial)
	}
	if gLayout.Radial.CenterValue != "76%" {
		t.Fatalf("gauge CenterValue = %q, want 76%%", gLayout.Radial.CenterValue)
	}

	checksSpec := ChartSpec{
		ID:    "ci-checks",
		Title: "CI Checks",
		Series: []ChartSeries{{
			ID:    "checks",
			Label: "Checks",
			Kind:  SeriesChecksRing,
			Points: []ChartPoint{
				{X: 0, Y: f64Ptr(99), Label: "Passed", State: "pass"},
				{X: 1, Y: f64Ptr(1), Label: "Failed", State: "fail"},
			},
		}},
	}
	cLayout, err := ComputeLayout(checksSpec, pal, LayoutOptions{})
	if err != nil || cLayout.Polar == nil || len(cLayout.Polar.Slices) != 2 {
		t.Fatalf("checks ring layout failed: err=%v polar=%+v", err, cLayout.Polar)
	}
	if cLayout.Polar.Slices[0].State != "fail" {
		t.Fatalf("checks ring must sort worst status first, got %q", cLayout.Polar.Slices[0].State)
	}
	failSpan := cLayout.Polar.Slices[0].Slice.End - cLayout.Polar.Slices[0].Slice.Start
	if failSpan < 0.18 {
		t.Fatalf("single failure arc too small: %v rad, want >= 0.18", failSpan)
	}
}

func TestAdvancedChartsLayoutsAndHeadlessRender(t *testing.T) {
	pal := theme.Campbell().Palette()
	forecastX := 2.0
	specs := []struct {
		name  string
		spec  ChartSpec
		check func(t *testing.T, l ChartLayout)
	}{
		{
			name: "area-forecast-band",
			spec: ChartSpec{
				ID:           "area-1",
				Title:        "Forecast Area",
				ForecastFrom: &forecastX,
				XAxis:        AxisSpec{Categories: []string{"Q1", "Q2", "Q3", "Q4"}},
				Series: []ChartSeries{{
					ID:    "rev",
					Label: "Revenue",
					Kind:  SeriesArea,
					Points: []ChartPoint{
						{X: 0, Y: f64Ptr(10), Low: f64Ptr(8), High: f64Ptr(12)},
						{X: 1, Y: f64Ptr(14), Low: f64Ptr(12), High: f64Ptr(16)},
						{X: 2, Y: f64Ptr(18), Low: f64Ptr(15), High: f64Ptr(21)},
						{X: 3, Y: f64Ptr(23), Low: f64Ptr(19), High: f64Ptr(27)},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.Areas) != 1 || len(l.Areas[0].Segments) != 2 || len(l.Areas[0].Bands) != 1 {
					t.Fatalf("expected historical+forecast area segments and band, got %+v", l.Areas)
				}
				if !l.Areas[0].Segments[1].IsForecast {
					t.Fatal("expected second segment to be marked forecast")
				}
			},
		},
		{
			name: "area-stacked-percent",
			spec: ChartSpec{
				ID:      "area-pct",
				Title:   "Traffic Mix",
				Stacked: StackPercent,
				Series: []ChartSeries{
					{ID: "a", Label: "Web", Kind: SeriesArea, Points: []ChartPoint{{X: 0, Y: f64Ptr(60)}, {X: 1, Y: f64Ptr(40)}}},
					{ID: "b", Label: "App", Kind: SeriesArea, Points: []ChartPoint{{X: 0, Y: f64Ptr(40)}, {X: 1, Y: f64Ptr(60)}}},
				},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.Areas) != 2 || l.YAxis.Max != 100 {
					t.Fatalf("expected 2 percent areas with Y max 100, got areas=%d yMax=%v", len(l.Areas), l.YAxis.Max)
				}
			},
		},
		{
			name: "horizontal-bar",
			spec: ChartSpec{
				ID:    "hbar",
				Title: "Delta by Service",
				Series: []ChartSeries{{
					ID:    "d",
					Label: "Delta",
					Kind:  SeriesHorizontalBar,
					Points: []ChartPoint{
						{X: 0, Y: f64Ptr(12), Label: "API"},
						{X: 1, Y: f64Ptr(-6), Label: "Worker"},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.Bars) != 2 || !l.YAxis.Categorical {
					t.Fatalf("expected 2 horizontal bars with categorical Y, got bars=%d", len(l.Bars))
				}
			},
		},
		{
			name: "single-stacked-bar",
			spec: ChartSpec{
				ID:    "sbar",
				Title: "Disk Usage",
				Series: []ChartSeries{{
					ID:    "disk",
					Label: "Disk",
					Kind:  SeriesSingleStackedBar,
					Points: []ChartPoint{
						{X: 0, Y: f64Ptr(50), Label: "Code"},
						{X: 1, Y: f64Ptr(30), Label: "Cache"},
						{X: 2, Y: f64Ptr(20), Label: "Logs"},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.SegmentedBar) != 3 {
					t.Fatalf("expected 3 segments, got %d", len(l.SegmentedBar))
				}
			},
		},
		{
			name: "waterfall",
			spec: ChartSpec{
				ID:    "wf",
				Title: "Cash Flow",
				Series: []ChartSeries{{
					ID:    "cf",
					Label: "Cash",
					Kind:  SeriesWaterfall,
					Points: []ChartPoint{
						{X: 0, Y: f64Ptr(100), Label: "Start"},
						{X: 1, Y: f64Ptr(-130), Label: "Spend"},
						{X: 2, Y: f64Ptr(50), Label: "Refund"},
						{X: 3, Y: f64Ptr(0), Label: "Net", IsTotal: true},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.Bars) != 4 || len(l.Connectors) != 3 {
					t.Fatalf("expected 4 waterfall bars and 3 connectors, got bars=%d conn=%d", len(l.Bars), len(l.Connectors))
				}
			},
		},
		{
			name: "funnel",
			spec: ChartSpec{
				ID:    "fn",
				Title: "Activation Funnel",
				Series: []ChartSeries{{
					ID:    "f",
					Label: "Users",
					Kind:  SeriesFunnel,
					Points: []ChartPoint{
						{X: 0, Y: f64Ptr(1000), Label: "Visit"},
						{X: 1, Y: f64Ptr(400), Label: "Signup"},
						{X: 2, Y: f64Ptr(100), Label: "Active"},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.Funnel) != 3 || math.Abs(l.Funnel[2].TotalPct-10) > 0.1 || math.Abs(l.Funnel[2].StepPct-25) > 0.1 {
					t.Fatalf("unexpected funnel conversion: %+v", l.Funnel)
				}
			},
		},
		{
			name: "heatmap",
			spec: ChartSpec{
				ID:        "hm",
				Title:     "Latency Matrix",
				RowLabels: []string{"US", "EU"},
				ColLabels: []string{"GET", "POST"},
				HeatCells: []HeatCell{
					{Row: 0, Col: 0, Value: f64Ptr(12)},
					{Row: 0, Col: 1, Value: nil},
					{Row: 1, Col: 0, Value: f64Ptr(24)},
					{Row: 1, Col: 1, Value: f64Ptr(48)},
				},
			},
			check: func(t *testing.T, l ChartLayout) {
				if l.Heatmap == nil || len(l.Heatmap.Cells) != 4 {
					t.Fatalf("expected 4 heatmap cells, got %+v", l.Heatmap)
				}
				if l.Heatmap.Cells[1].Value != nil || l.Heatmap.Cells[1].Text != "\u2014" {
					t.Fatalf("expected null cell placeholder, got %+v", l.Heatmap.Cells[1])
				}
			},
		},
		{
			name: "gantt",
			spec: ChartSpec{
				ID:    "gt",
				Title: "Release Plan",
				Series: []ChartSeries{{
					ID:    "plan",
					Label: "Tasks",
					Kind:  SeriesGantt,
					Points: []ChartPoint{
						{X: 0, Label: "Design", Range: &RangePoint{Start: 0, End: 4}, Progress: f64Ptr(1.0)},
						{X: 1, Label: "Build", Range: &RangePoint{Start: 3, End: 9}, Progress: f64Ptr(0.5)},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.Gantt) != 2 || l.Gantt[1].ProgressRect == nil {
					t.Fatalf("expected 2 gantt bars with progress overlay, got %+v", l.Gantt)
				}
			},
		},
		{
			name: "distribution",
			spec: ChartSpec{
				ID:    "dist",
				Title: "Latency Distribution",
				Series: []ChartSeries{{
					ID:    "lat",
					Label: "P50-P99",
					Kind:  SeriesDistribution,
					Points: []ChartPoint{
						{X: 0, Label: "v1", Box: &BoxPoint{Min: 10, Q1: 20, Median: 30, Q3: 45, Max: 80}},
						{X: 1, Label: "v2", Box: &BoxPoint{Min: 8, Q1: 15, Median: 22, Q3: 32, Max: 55}},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.Distributions) != 2 {
					t.Fatalf("expected 2 box-whisker layouts, got %d", len(l.Distributions))
				}
			},
		},
		{
			name: "dumbbell",
			spec: ChartSpec{
				ID:       "db",
				Title:    "Before vs After",
				GoodWhen: GoodWhenDown,
				Series: []ChartSeries{{
					ID:    "ms",
					Label: "Latency",
					Kind:  SeriesDumbbell,
					Points: []ChartPoint{
						{X: 0, Label: "Boot", Range: &RangePoint{Start: 420, End: 180}},
						{X: 1, Label: "Paint", Range: &RangePoint{Start: 16, End: 9}},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.Dumbbells) != 2 {
					t.Fatalf("expected 2 dumbbells, got %d", len(l.Dumbbells))
				}
			},
		},
		{
			name: "intervals",
			spec: ChartSpec{
				ID:    "iv",
				Title: "95% Confidence Intervals",
				Series: []ChartSeries{{
					ID:    "ci",
					Label: "Effect",
					Kind:  SeriesIntervals,
					Points: []ChartPoint{
						{X: 0, Y: f64Ptr(1.2), Low: f64Ptr(0.8), High: f64Ptr(1.6), Label: "Model A"},
						{X: 1, Y: f64Ptr(0.4), Low: f64Ptr(-0.1), High: f64Ptr(0.9), Label: "Model B"},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.Intervals) != 2 {
					t.Fatalf("expected 2 intervals, got %d", len(l.Intervals))
				}
			},
		},
		{
			name: "status-timeline",
			spec: ChartSpec{
				ID:    "st",
				Title: "Service Uptime",
				Series: []ChartSeries{{
					ID:    "api",
					Label: "API Gateway",
					Kind:  SeriesStatusTimeline,
					Points: []ChartPoint{
						{X: 0, State: "ok", Label: "Mon"},
						{X: 1, State: "ok", Label: "Tue"},
						{X: 2, State: "degraded", Label: "Wed"},
						{X: 3, State: "ok", Label: "Thu"},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.StatusRows) != 1 || math.Abs(l.StatusRows[0].AvailabilityPct-75) > 0.1 {
					t.Fatalf("expected 75%% availability, got %+v", l.StatusRows)
				}
			},
		},
		{
			name: "leaderboard",
			spec: ChartSpec{
				ID:    "lb",
				Title: "Top Contributors",
				Series: []ChartSeries{{
					ID:    "top",
					Label: "PRs",
					Kind:  SeriesLeaderboard,
					Points: []ChartPoint{
						{X: 0, Y: f64Ptr(42), Delta: f64Ptr(6), Label: "Alice"},
						{X: 1, Y: f64Ptr(31), Delta: f64Ptr(-2), Label: "Bob"},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if len(l.Leaderboard) != 2 || l.Leaderboard[0].Rank != 1 {
					t.Fatalf("expected 2 leaderboard rows, got %+v", l.Leaderboard)
				}
			},
		},
		{
			name: "sparkline",
			spec: ChartSpec{
				ID:    "sp",
				Title: "Latency Trend",
				Series: []ChartSeries{{
					ID:    "tr",
					Label: "Trend",
					Kind:  SeriesSparkline,
					Points: []ChartPoint{
						{X: 0, Y: f64Ptr(12)},
						{X: 1, Y: f64Ptr(18)},
						{X: 2, Y: f64Ptr(14)},
						{X: 3, Y: f64Ptr(22)},
					},
				}},
			},
			check: func(t *testing.T, l ChartLayout) {
				if l.Sparkline == nil || len(l.Sparkline.Points) != 4 || !l.HideAxes {
					t.Fatalf("unexpected sparkline layout: %+v", l.Sparkline)
				}
			},
		},
	}

	for _, tc := range specs {
		t.Run(tc.name, func(t *testing.T) {
			layout, err := ComputeLayout(tc.spec, pal, LayoutOptions{Width: 520})
			if err != nil {
				t.Fatalf("ComputeLayout(%s): %v", tc.name, err)
			}
			tc.check(t, layout)

			st := NewChartState(testTokens(true))
			if err := st.SetSpec(tc.spec, LayoutOptions{Width: 520}); err != nil {
				t.Fatalf("SetSpec(%s): %v", tc.name, err)
			}
			tt := ui.NewTester(func() {
				View(Props{State: st, Label: tc.name})
			}, 760, 440)
			tt.Frame()
			assertReactiveClean(t, tt)
			tt.Close()
			st.Close()
		})
	}
}

func TestLivePointerHoverAndLegendToggleInteractive(t *testing.T) {
	spec := ChartSpec{
		ID:    "interactive-donut",
		Title: "Components",
		Series: []ChartSeries{{
			ID:    "dist",
			Label: "All",
			Kind:  SeriesDonut,
			Points: []ChartPoint{
				{X: 0, Y: f64Ptr(60), Label: "Alpha"},
				{X: 1, Y: f64Ptr(40), Label: "Beta"},
			},
		}},
	}
	st := NewChartState(testTokens(true))
	if err := st.SetSpec(spec, LayoutOptions{Width: 480, Height: 240}); err != nil {
		t.Fatalf("SetSpec: %v", err)
	}

	tt := ui.NewTester(func() {
		View(Props{State: st, Label: "Interactive Donut"})
	}, 720, 480)
	defer tt.Close()
	tt.Frame()

	cb, found := tt.Find("Components Canvas")
	if !found {
		t.Fatal("expected Components Canvas element")
	}
	layout, _ := st.Layout()
	s0 := layout.Polar.Slices[0]
	liveX := cb.X + s0.LabelPos.X + (cb.W-layout.Width)/2
	liveY := cb.Y + s0.LabelPos.Y
	tt.MoveTo(ui.Point{X: liveX, Y: liveY})
	tt.Frame()
	hit, ok := st.Hovered()
	if !ok || hit.Target.PointLabel != "Alpha" {
		t.Fatalf("live pointer hover = (%+v, %v), want Alpha", hit, ok)
	}
	if !tt.HasText("Alpha") {
		t.Fatal("expected hover tooltip text Alpha")
	}

	tt.MoveTo(ui.Point{X: 2, Y: 2})
	tt.Frame()
	if _, ok := st.Hovered(); ok {
		t.Fatal("expected hover cleared after pointer leaves canvas")
	}

	alphaLegend := layout.Legend[0]
	tt.Click(alphaLegend.Label)
	tt.Frame()
	if !st.IsSeriesHidden(alphaLegend.SeriesID) {
		t.Fatalf("expected legend click to hide %q", alphaLegend.SeriesID)
	}
	afterHide, _ := st.Layout()
	if len(afterHide.Polar.Slices) != 1 || afterHide.Polar.Slices[0].Label != "Beta" {
		t.Fatalf("expected only Beta slice visible after hiding Alpha, got %+v", afterHide.Polar.Slices)
	}
	if math.Abs(afterHide.Polar.Slices[0].Percent-100) > 0.1 {
		t.Fatalf("expected remaining Beta slice to recompute to 100%%, got %.1f%%", afterHide.Polar.Slices[0].Percent)
	}

	tt.Click(afterHide.Legend[0].Label)
	tt.Frame()
	if st.IsSeriesHidden(alphaLegend.SeriesID) {
		t.Fatalf("expected second legend click to restore %q", alphaLegend.SeriesID)
	}
	assertReactiveClean(t, tt)
	st.Close()
}

func TestCompactSparklineAndChecksRingHelpers(t *testing.T) {
	toks := testTokens(true)
	tt := ui.NewTester(func() {
		ui.Row().Children(func() {
			RenderSparkline(SparklineProps{
				Tokens:     toks,
				Values:     []float64{10, 14, 11, 19, 25},
				ColorToken: "success",
				ShowArea:   true,
				ShowDot:    true,
				Label:      "Inline Sparkline",
			})
			RenderChecksRing(ChecksRingProps{
				Tokens: toks,
				Items: []ChecksRingItem{
					{State: "pass", Count: 18},
					{State: "fail", Count: 1},
				},
				Size:  20,
				Label: "Inline Checks",
			})
		})
	}, 320, 120)
	defer tt.Close()
	tt.Frame()
	if _, ok := tt.Find("Inline Sparkline"); !ok {
		t.Fatal("expected Inline Sparkline element")
	}
	if _, ok := tt.Find("Inline Checks"); !ok {
		t.Fatal("expected Inline Checks element")
	}
	assertReactiveClean(t, tt)
}

func TestFromViewsChartSpecAllProtocolChartTypes(t *testing.T) {
	pal := theme.Light().Palette()
	for _, ct := range viewsv1.AllChartTypes() {
		vSpec := viewsv1.ChartSpec{
			Type:  ct,
			Title: "Proto " + string(ct),
			XAxis: viewsv1.AxisSpec{Label: "X"},
			YAxis: viewsv1.AxisSpec{Label: "Y"},
			Series: []viewsv1.ChartSeries{{
				Name: "S1",
				Points: []viewsv1.ChartPoint{
					{X: 0, Y: 10, Label: "A"},
					{X: 1, Y: 25, Label: "B"},
					{X: 2, Y: 15, Label: "C"},
				},
			}},
		}
		spec, err := FromViewsChartSpec("proto-"+string(ct), vSpec)
		if err != nil {
			t.Fatalf("FromViewsChartSpec(%q): %v", ct, err)
		}
		if _, err := ComputeLayout(spec, pal, LayoutOptions{}); err != nil {
			t.Fatalf("ComputeLayout(%q): %v", ct, err)
		}
	}
}

func TestMultiSeriesLegendToggleAndDistributionQuartiles(t *testing.T) {
	spec := ChartSpec{
		ID:    "multi-line",
		Title: "Runs",
		XAxis: AxisSpec{Label: "Step", Scale: AxisLinear},
		YAxis: AxisSpec{Label: "Score", Scale: AxisLinear},
		Series: []ChartSeries{
			{ID: "r1", Label: "Run 1", Kind: SeriesLine, Points: []ChartPoint{{X: 0, Y: f64Ptr(10)}, {X: 1, Y: f64Ptr(20)}}},
			{ID: "r2", Label: "Run 2", Kind: SeriesLine, Points: []ChartPoint{{X: 0, Y: f64Ptr(50)}, {X: 1, Y: f64Ptr(100)}}},
		},
	}
	st := NewChartState(testTokens(false))
	if err := st.SetSpec(spec, LayoutOptions{}); err != nil {
		t.Fatalf("SetSpec: %v", err)
	}
	l0, _ := st.Layout()
	if len(l0.Lines) != 2 || l0.YAxis.Max < 100 {
		t.Fatalf("expected 2 lines and yMax>=100, got lines=%d yMax=%v", len(l0.Lines), l0.YAxis.Max)
	}
	st.ToggleSeries("r2")
	l1, _ := st.Layout()
	if len(l1.Lines) != 1 || l1.Lines[0].SeriesID != "r1" || l1.YAxis.Max >= 100 {
		t.Fatalf("expected r2 hidden and y-axis rescaled, got lines=%d yMax=%v", len(l1.Lines), l1.YAxis.Max)
	}
	if len(l1.Legend) != 2 || !l1.Legend[1].Hidden {
		t.Fatalf("expected hidden series kept dimmed in legend, got %+v", l1.Legend)
	}
	st.ResetHiddenSeries()
	l2, _ := st.Layout()
	if len(l2.Lines) != 2 {
		t.Fatalf("expected ResetHiddenSeries to restore 2 lines, got %d", len(l2.Lines))
	}
	st.Close()

	distSpec := ChartSpec{
		ID:    "raw-dist",
		Title: "Raw Samples",
		Series: []ChartSeries{{
			ID:    "lat",
			Label: "Samples",
			Kind:  SeriesDistribution,
			Points: []ChartPoint{
				{X: 0, Y: f64Ptr(10)},
				{X: 1, Y: f64Ptr(20)},
				{X: 2, Y: f64Ptr(30)},
				{X: 3, Y: f64Ptr(40)},
				{X: 4, Y: f64Ptr(50)},
			},
		}},
	}
	dl, err := ComputeLayout(distSpec, theme.Light().Palette(), LayoutOptions{})
	if err != nil || len(dl.Distributions) != 1 || dl.Distributions[0].Box.Median != 30 {
		t.Fatalf("expected computed median 30, got err=%v dist=%+v", err, dl.Distributions)
	}
}

func TestChartFramelessDarkAndLightRenderCleanly(t *testing.T) {
	spec := ChartSpec{
		ID:    "frameless-line",
		Title: "Throughput",
		XAxis: AxisSpec{Label: "Time", Scale: AxisLinear, Categories: []string{"T1", "T2", "T3"}},
		YAxis: AxisSpec{Label: "Rate", Scale: AxisLinear},
		Series: []ChartSeries{{
			ID:    "s1",
			Label: "calls/min",
			Kind:  SeriesLine,
			Points: []ChartPoint{
				{X: 0, Y: f64Ptr(120), Label: "T1"},
				{X: 1, Y: f64Ptr(240), Label: "T2"},
				{X: 2, Y: f64Ptr(180), Label: "T3"},
			},
		}},
	}
	for _, dark := range []bool{true, false} {
		toks := testTokens(dark)
		colors := ResolveChartColors(toks.Palette)
		if colors.Background == colors.EmbeddedBackground {
			t.Fatalf("dark=%v expected distinct Background vs EmbeddedBackground", dark)
		}
		st := NewChartState(toks)
		if err := st.SetSpec(spec, LayoutOptions{}); err != nil {
			t.Fatalf("dark=%v SetSpec: %v", dark, err)
		}
		tt := ui.NewTester(func() {
			View(Props{State: st, Label: "Frameless chart", Frameless: true})
		}, 560, 320)
		tt.Frame()
		assertReactiveClean(t, tt)
		if !tt.HasText("Throughput") || !tt.HasText("calls/min") {
			tt.Close()
			st.Close()
			t.Fatalf("dark=%v missing chart title/legend in frameless mode, texts=%v", dark, tt.Texts())
		}
		tt.Close()
		st.Close()
	}
}

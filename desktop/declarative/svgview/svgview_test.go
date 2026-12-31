package svgview

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func testTokens(dark bool) kit.Tokens {
	var th theme.Theme = theme.Campbell()
	if !dark {
		th = theme.Light()
	}
	return kit.TokensFromTheme(th, config.FontSpec{}, config.FontSpec{})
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

func TestNoForbiddenImportsOrHardcodedColorsAST(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir svgview: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	forbiddenSubstrs := []string{
		"s.RGB(", "style.RGB(", "s.RGBA(", "style.RGBA(", "theme.RGB(", "theme.RGBA{", ".Hex(",
	}
	forbiddenImports := []string{"webview", "webkit", "wails", "net/http", "os/exec"}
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
		for _, bad := range forbiddenSubstrs {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains forbidden hardcoded color pattern %q", name, bad)
			}
		}
		if m := hexLiteral.FindString(src); m != "" {
			t.Errorf("%s contains hardcoded hex literal %q", name, m)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, data, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			p := strings.ToLower(strings.Trim(imp.Path.Value, `"`))
			for _, bad := range forbiddenImports {
				if p == bad || strings.Contains(p, bad) {
					t.Errorf("%s imports forbidden package %s", name, imp.Path.Value)
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				if x.Sel.Name == "WebView" || x.Sel.Name == "NewWebView" {
					t.Errorf("%s references forbidden symbol .%s", name, x.Sel.Name)
				}
			case *ast.CompositeLit:
				if sel, ok := x.Type.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "theme" && sel.Sel.Name == "RGBA" {
						t.Errorf("%s constructs hardcoded theme.RGBA literal", name)
					}
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("checked zero svgview source files")
	}
}

func TestSanitizeSVGStripsDangerousContentAndPreservesInternalRefs(t *testing.T) {
	raw := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">` +
		`<svg width="240" height="120" viewBox="0 0 240 120" onload="alert(1)">` +
		`<defs>` +
		`<marker id="arrow" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto">` +
		`<path d="M 0 0 L 10 5 L 0 10 z" fill="currentColor"/>` +
		`</marker>` +
		`<linearGradient id="g1"><stop offset="0%" stop-color="#3b82f6"/><stop offset="100%" stop-color="#10b981"/></linearGradient>` +
		`</defs>` +
		`<style>@import url("https://evil.example/a.css"); ` +
		`.box { width: expression(alert(1)); fill: url(#g1); background: url(https://evil.example/x.png); }</style>` +
		`<script>alert("xss")</script>` +
		`<iframe src="https://evil.example"></iframe>` +
		`<object data="https://evil.example/x.swf"></object>` +
		`<embed src="https://evil.example/x.swf"/>` +
		`<foreignObject width="50" height="50"><div>html</div></foreignObject>` +
		`<image href="https://evil.example/pixel.png" width="10" height="10"/>` +
		`<audio src="https://evil.example/a.mp3"></audio>` +
		`<video src="https://evil.example/v.mp4"></video>` +
		`<rect x="10" y="10" width="80" height="40" class="box" onclick="steal()" style="stroke:url(file:///etc/passwd);stroke-width:2">` +
		`<animate attributeName="x" from="0" to="100" dur="2s"/>` +
		`<animateTransform attributeName="transform" type="rotate" from="0" to="360" dur="1s"/>` +
		`<set attributeName="fill" to="red"/>` +
		`</rect>` +
		`<line x1="90" y1="30" x2="200" y2="30" stroke="currentColor" stroke-width="2" marker-end="url(#arrow)"/>` +
		`<a href="javascript:alert(1)"><circle cx="120" cy="80" r="14" fill="url(#g1)"/></a>` +
		`<a xlink:href="data:text/html,%3Cscript%3Ealert(1)%3C/script%3E"><text x="20" y="90">Safe</text></a>` +
		`<a href="https://evil.example/link"><use xlink:href="#arrow"/></a>` +
		`<a href="vbscript:msgbox(1)"><circle cx="40" cy="80" r="6" fill="currentColor"/></a>` +
		`</svg>`

	res, err := SanitizeSVG(raw)
	if err != nil {
		t.Fatalf("SanitizeSVG: %v", err)
	}
	if !strings.Contains(res.Sanitized, `xmlns="http://www.w3.org/2000/svg"`) {
		t.Fatalf("missing auto-added svg xmlns: %s", res.Sanitized)
	}
	if !strings.Contains(res.Sanitized, `url(#arrow)`) {
		t.Fatalf("internal url(#arrow) ref was lost: %s", res.Sanitized)
	}
	if !strings.Contains(res.Sanitized, `url(#g1)`) {
		t.Fatalf("internal url(#g1) ref was lost: %s", res.Sanitized)
	}
	if !strings.Contains(res.Sanitized, `xlink:href="#arrow"`) {
		t.Fatalf("internal xlink:href=#arrow was lost: %s", res.Sanitized)
	}

	for _, forbidden := range []string{
		"<script", "<iframe", "<object", "<embed", "<foreignObject", "<image",
		"<audio", "<video", "<animate", "<set", "onload=", "onclick=",
		"evil.example", "file://", "javascript:", "vbscript:", "data:text/html",
	} {
		if strings.Contains(strings.ToLower(res.Sanitized), strings.ToLower(forbidden)) {
			t.Errorf("sanitized SVG still contains %q: %s", forbidden, res.Sanitized)
		}
	}

	if len(res.Stripped) < 10 {
		t.Fatalf("expected stripped diagnostics, got %v", res.Stripped)
	}

	prep := ParseAndPrepare(raw)
	if prep.ParseErr != nil {
		t.Fatalf("ParseAndPrepare error: %v", prep.ParseErr)
	}
	if prep.Doc == nil || prep.Width != 240 || prep.Height != 120 {
		t.Fatalf("unexpected prepared doc size: doc=%v %vx%v", prep.Doc != nil, prep.Width, prep.Height)
	}
	if len(prep.Warnings) == 0 {
		t.Fatal("expected merged Warnings for stripped elements")
	}
}

func TestSanitizeSVGRejectsNonSVGRootOversizeAndMalformed(t *testing.T) {
	if _, err := SanitizeSVG(""); !errors.Is(err, ErrEmptySVG) {
		t.Fatalf("empty err = %v, want ErrEmptySVG", err)
	}
	if _, err := SanitizeSVG("<html><body>nope</body></html>"); !errors.Is(err, ErrInvalidSVGRoot) {
		t.Fatalf("html root err = %v, want ErrInvalidSVGRoot", err)
	}
	if _, err := SanitizeSVG("<svg><rect"); !errors.Is(err, ErrMalformedSVG) {
		t.Fatalf("truncated err = %v, want ErrMalformedSVG", err)
	}
	huge := "<svg>" + strings.Repeat("<rect width=\"1\" height=\"1\"/>", (MaxSVGBytes/28)+64) + "</svg>"
	if _, err := SanitizeSVG(huge); !errors.Is(err, ErrOversizeSVG) {
		t.Fatalf("oversize err = %v, want ErrOversizeSVG", err)
	}
}

func TestRenderPNGForLightbox2xAndClamp2048(t *testing.T) {
	small := ParseAndPrepare(`<svg viewBox="0 0 160 80"><rect width="160" height="80" fill="currentColor"/></svg>`)
	if small.ParseErr != nil || small.Doc == nil {
		t.Fatalf("prepare small: %v", small.ParseErr)
	}
	rawPNG, w, h := RenderPNGForLightbox(small.Doc, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	if len(rawPNG) == 0 || w != 320 || h != 160 {
		t.Fatalf("small 2x PNG = (%d bytes, %vx%v), want 320x160", len(rawPNG), w, h)
	}
	decoded, err := png.Decode(bytes.NewReader(rawPNG))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if decoded.Bounds().Dx() != 320 || decoded.Bounds().Dy() != 160 {
		t.Fatalf("decoded bounds = %v, want 320x160", decoded.Bounds())
	}

	large := ParseAndPrepare(`<svg width="1800" height="900" viewBox="0 0 1800 900"><circle cx="900" cy="450" r="300" fill="red"/></svg>`)
	if large.ParseErr != nil || large.Doc == nil {
		t.Fatalf("prepare large: %v", large.ParseErr)
	}
	bigPNG, bw, bh := RenderPNGForLightbox(large.Doc, color.Black)
	if len(bigPNG) == 0 {
		t.Fatal("expected non-empty clamped PNG")
	}
	if bw > MaxLightboxSidePX || bh > MaxLightboxSidePX || bw != 2048 || bh != 1024 {
		t.Fatalf("clamped dimensions = %vx%v, want 2048x1024", bw, bh)
	}
}

func TestViewPreviewToggleCopyLightboxStreamingAndFallback(t *testing.T) {
	validSVG := `<svg width="200" height="100" viewBox="0 0 200 100">` +
		`<script>bad()</script><rect x="8" y="8" width="184" height="84" rx="8" fill="currentColor"/>` +
		`<text x="100" y="54" text-anchor="middle">Box</text></svg>`

	var copiedText string
	var lbTitle string
	var lbPNG []byte
	var lbW, lbH float32
	var lbDoc *ui.SVG

	tt := ui.NewTester(func() {
		View(Props{
			Tokens: testTokens(true),
			Source: validSVG,
			Title:  "System Vector",
			OnCopy: func(src string) { copiedText = src },
			OnOpenLightbox: func(title string, doc *ui.SVG, rawPNG []byte, w, h float32) {
				lbTitle = title
				lbDoc = doc
				lbPNG = rawPNG
				lbW, lbH = w, h
			},
		})
	}, 720, 520)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("System Vector") {
		t.Fatal("expected card title System Vector")
	}
	if !tt.HasText("SVG · 200x100") {
		t.Fatal("expected dimension badge SVG · 200x100")
	}
	if !tt.HasText("Sanitized (1)") {
		t.Fatal("expected warning badge Sanitized (1)")
	}
	if err := tt.Click("Source"); err != nil {
		t.Fatalf("click Source: %v", err)
	}
	if !tt.HasText("<rect x=\"8\"") {
		t.Fatal("expected raw SVG source text after toggling Source")
	}
	if err := tt.Click("Preview"); err != nil {
		t.Fatalf("click Preview: %v", err)
	}
	if err := tt.Click("Copy"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	if copiedText != validSVG {
		t.Fatalf("copiedText mismatch: got %d bytes", len(copiedText))
	}
	if err := tt.Click("Expand"); err != nil {
		t.Fatalf("click Expand: %v", err)
	}
	if lbTitle != "System Vector" || lbDoc == nil || len(lbPNG) == 0 || lbW != 400 || lbH != 200 {
		t.Fatalf("unexpected lightbox payload: title=%q doc=%v png=%d %vx%v", lbTitle, lbDoc != nil, len(lbPNG), lbW, lbH)
	}
	assertReactiveClean(t, tt)

	streamTT := ui.NewTester(func() {
		View(Props{
			Tokens:    testTokens(false),
			Source:    `<svg width="100"><rect x="1"`,
			Title:     "In Flight",
			Streaming: true,
		})
	}, 640, 360)
	defer streamTT.Close()
	streamTT.Frame()
	if !streamTT.HasText("Streaming SVG") || !streamTT.HasText(`<svg width="100">`) {
		t.Fatal("expected streaming holdback to display source and badge")
	}
	assertReactiveClean(t, streamTT)

	errTT := ui.NewTester(func() {
		View(Props{
			Tokens: testTokens(true),
			Source: `<div>not an svg</div>`,
			Title:  "Broken SVG",
		})
	}, 640, 360)
	defer errTT.Close()
	errTT.Frame()
	if !errTT.HasText("Invalid SVG") || !errTT.HasText("<div>not an svg</div>") {
		t.Fatal("expected parse error badge and graceful source fallback")
	}
	assertReactiveClean(t, errTT)
}

func TestViewInlineCtrlWheelZoomDragAndReset(t *testing.T) {
	validSVG := `<svg width="320" height="160" viewBox="0 0 320 160">` +
		`<rect x="8" y="8" width="304" height="144" rx="8" fill="currentColor"/></svg>`
	scroll := ui.NewScrollState()
	lbCalls := 0

	tt := ui.NewTester(func() {
		ui.ScrollView().TrackScroll(scroll).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(12)).Children(func() {
				View(Props{
					Tokens: testTokens(true),
					Source: validSVG,
					Title:  "Zoomable Vector",
					OnOpenLightbox: func(string, *ui.SVG, []byte, float32, float32) {
						lbCalls++
					},
				})
				ui.Box().Style(s.Width(s.Fill), s.Height(900), s.NoShrink(true))
			})
		})
	}, 640, 420)
	defer tt.Close()
	tt.Frame()

	previewRect, ok := tt.Find("Zoomable Vector Preview")
	if !ok {
		t.Fatal("could not find SVG preview frame")
	}
	pt := ui.Point{X: previewRect.X + previewRect.W*0.7, Y: previewRect.Y + previewRect.H*0.5}

	tt.Scroll(pt, 0, 60)
	if scroll.Y() <= 0 {
		t.Fatalf("plain wheel must scroll outer ScrollView, got scroll.Y=%v", scroll.Y())
	}
	scroll.ScrollTo(0, 0)
	tt.Frame()

	tt.HoldModifiers(ui.Ctrl)
	tt.Scroll(pt, 0, -80)
	tt.HoldModifiers(0)
	if scroll.Y() != 0 {
		t.Fatalf("Ctrl+wheel over SVG must not scroll outer ScrollView, got scroll.Y=%v", scroll.Y())
	}
	if _, ok := tt.Find("Reset zoom to 100%"); !ok {
		t.Fatal("expected floating zoom reset badge after Ctrl+wheel zoom")
	}

	tt.Drag(pt, ui.Point{X: pt.X - 30, Y: pt.Y - 20})
	if lbCalls != 0 {
		t.Fatalf("dragging zoomed SVG must not open Lightbox, got %d calls", lbCalls)
	}

	if err := tt.Click("Reset zoom to 100%"); err != nil {
		t.Fatalf("click zoom reset badge: %v", err)
	}
	if _, ok := tt.Find("Reset zoom to 100%"); ok {
		t.Fatal("zoom reset badge should disappear at 100%")
	}

	tt.ClickAt(pt)
	if lbCalls != 1 {
		t.Fatalf("single click at 100%% must still open Lightbox, got %d calls", lbCalls)
	}
	assertReactiveClean(t, tt)
}

func TestParseAndPrepareCacheBoundedAndIsolated(t *testing.T) {
	raw := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><script>x()</script><rect width="10" height="10"/></svg>`
	p1 := ParseAndPrepare(raw)
	if p1.ParseErr != nil || p1.Doc == nil || len(p1.Warnings) == 0 {
		t.Fatalf("unexpected initial ParseAndPrepare: err=%v warnings=%v", p1.ParseErr, p1.Warnings)
	}
	origWarn := p1.Warnings[0]
	p1.Warnings[0] = "mutated"

	p2 := ParseAndPrepare(raw)
	if p2.Doc != p1.Doc {
		t.Fatal("expected cached ParseAndPrepare hit to reuse immutable *ui.SVG doc")
	}
	if len(p2.Warnings) == 0 || p2.Warnings[0] != origWarn {
		t.Fatalf("mutating returned Warnings slice corrupted cache: got %v, want %q", p2.Warnings, origWarn)
	}

	for i := range maxPreparedSVGCacheEntries + 8 {
		pad := strings.Repeat(" ", i+1)
		_ = ParseAndPrepare(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10">` + pad + `<rect width="5" height="5"/></svg>`)
	}
	preparedSVGCacheMu.Lock()
	n := preparedSVGCacheOrder.Len()
	b := preparedSVGCacheBytes
	preparedSVGCacheMu.Unlock()
	if n > maxPreparedSVGCacheEntries || b > maxPreparedSVGCacheBytes {
		t.Fatalf("SVG cache exceeded bounds: entries=%d/%d bytes=%d/%d", n, maxPreparedSVGCacheEntries, b, maxPreparedSVGCacheBytes)
	}
}

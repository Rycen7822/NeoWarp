package previewcapture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/diagram"
)

func TestNoForbiddenImportsOrHardcodedColorsAST(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir previewcapture: %v", err)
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
		t.Fatal("checked zero previewcapture source files")
	}
}

func decodePNGSize(t *testing.T, data []byte) (int, int) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	return img.Bounds().Dx(), img.Bounds().Dy()
}

func TestCaptureAllKindsAndDiagnostics(t *testing.T) {
	ctx := context.Background()

	svgRes, err := Capture(ctx, CaptureRequest{
		Kind:   "svg",
		Source: `<svg width="200" height="100" viewBox="0 0 200 100"><script>bad()</script><rect width="200" height="100" fill="currentColor"/></svg>`,
		Width:  640,
		Height: 400,
		Dark:   true,
	})
	if err != nil {
		t.Fatalf("Capture svg: %v", err)
	}
	pw, ph := decodePNGSize(t, svgRes.PNG)
	if pw != svgRes.Width || ph != svgRes.Height || pw != 400 || ph != 200 {
		t.Fatalf("svg PNG = %dx%d (res %dx%d), want 400x200", pw, ph, svgRes.Width, svgRes.Height)
	}
	if len(svgRes.Diagnostics) == 0 {
		t.Fatal("expected sanitization diagnostics for stripped <script>")
	}

	diagSpec := diagram.DiagramSpec{
		Title:     "Service Flow",
		Direction: diagram.DirectionTB,
		Nodes: []diagram.NodeSpec{
			{ID: "a", Label: "Gateway", Tone: diagram.ToneAccent},
			{ID: "b", Label: "Database", Shape: diagram.ShapeDatabase, Tone: diagram.ToneSuccess},
		},
		Edges: []diagram.EdgeSpec{
			{From: "a", To: "b", Label: "SQL"},
			{From: "a", To: "ghost"},
		},
	}
	diagJSON, err := json.Marshal(diagSpec)
	if err != nil {
		t.Fatalf("json.Marshal diagram: %v", err)
	}
	diagRes, err := Capture(ctx, CaptureRequest{
		Kind:   "diagram",
		Source: string(diagJSON),
		Width:  800,
		Height: 600,
		Dark:   false,
	})
	if err != nil {
		t.Fatalf("Capture diagram: %v", err)
	}
	dpw, dph := decodePNGSize(t, diagRes.PNG)
	if dpw <= 0 || dph <= 0 || dpw > 800 || dph > 600 {
		t.Fatalf("unexpected diagram PNG size: %dx%d", dpw, dph)
	}
	if len(diagRes.Diagnostics) == 0 {
		t.Fatal("expected skipped dangling edge diagnostic")
	}

	mathRes, err := Capture(ctx, CaptureRequest{
		Kind:   "math",
		Source: `x = \frac{-b \pm \sqrt{b^2 - 4ac}}{2a}`,
		Width:  520,
		Height: 200,
		Dark:   true,
	})
	if err != nil {
		t.Fatalf("Capture math: %v", err)
	}
	mpw, mph := decodePNGSize(t, mathRes.PNG)
	if mpw != 520 || mph != 200 {
		t.Fatalf("math PNG = %dx%d, want 520x200", mpw, mph)
	}

	openuiSrc := `root = Card("Health", [Text("All services nominal"), Badge("OK", "success")])`
	ouiRes, err := Capture(ctx, CaptureRequest{
		Kind:   "openui",
		Source: openuiSrc,
		Width:  600,
		Height: 320,
		Dark:   true,
	})
	if err != nil {
		t.Fatalf("Capture openui: %v", err)
	}
	opw, oph := decodePNGSize(t, ouiRes.PNG)
	if opw != 600 || oph != 320 {
		t.Fatalf("openui PNG = %dx%d, want 600x320", opw, oph)
	}
}

func TestCaptureDimensionClampingOverflowAndErrorPaths(t *testing.T) {
	if w, h := clampCaptureDimensions(50, 20); w != MinCaptureWidth || h != MinCaptureHeight {
		t.Fatalf("min clamp = %dx%d, want %dx%d", w, h, MinCaptureWidth, MinCaptureHeight)
	}
	if w, h := clampCaptureDimensions(4000, 9999); w != MaxCaptureWidth || h != MaxCaptureHeight {
		t.Fatalf("max clamp = %dx%d, want %dx%d", w, h, MaxCaptureWidth, MaxCaptureHeight)
	}

	overflowRes, err := Capture(context.Background(), CaptureRequest{
		Kind:   "svg",
		Source: `<svg width="900" height="500" viewBox="0 0 900 500"><rect width="900" height="500" fill="currentColor"/></svg>`,
		Width:  300,
		Height: 200,
	})
	if err != nil {
		t.Fatalf("Capture overflow svg: %v", err)
	}
	if !overflowRes.OverflowHint {
		t.Fatal("expected OverflowHint=true when SVG exceeds requested bounds")
	}
	if overflowRes.Width > 300 || overflowRes.Height > 200 {
		t.Fatalf("oversize SVG must fit inside bounds, got %dx%d", overflowRes.Width, overflowRes.Height)
	}

	if _, err := Capture(context.Background(), CaptureRequest{Kind: "unknown", Source: "x"}); !errors.Is(err, ErrUnsupportedKind) {
		t.Fatalf("unknown kind err = %v, want ErrUnsupportedKind", err)
	}
	if _, err := Capture(context.Background(), CaptureRequest{Kind: "svg", Source: "   "}); !errors.Is(err, ErrEmptySource) {
		t.Fatalf("empty source err = %v, want ErrEmptySource", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Capture(canceled, CaptureRequest{Kind: "math", Source: `x^2`}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
}

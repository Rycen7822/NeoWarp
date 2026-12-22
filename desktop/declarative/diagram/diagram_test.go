package diagram

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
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
		t.Fatalf("readdir diagram: %v", err)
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
		t.Fatal("checked zero diagram source files")
	}
}

func sampleArchitectureSpec(dir Direction) DiagramSpec {
	return DiagramSpec{
		ID:        "arch-1",
		Title:     "NeoWarp 架构拓扑",
		Subtitle:  "3-tier interactive pipeline",
		Direction: dir,
		Groups: []GroupSpec{
			{ID: "client", Label: "桌面客户端", Tone: ToneInfo},
			{ID: "core", Label: "核心服务层", Tone: ToneAccent},
			{ID: "data", Label: "持久化存储", Tone: ToneSuccess},
		},
		Nodes: []NodeSpec{
			{ID: "ui", Label: "MyGo UI 桌面端", Subtitle: "Native Vector", Group: "client", Shape: ShapePill, Tone: ToneInfo},
			{ID: "router", Label: "意图路由网关", Subtitle: "Dispatch", Group: "core", Shape: ShapeDiamond, Tone: ToneWarning},
			{ID: "worker", Label: "Agent Worker", Subtitle: "Go Engine", Group: "core", Shape: ShapeRounded, Tone: ToneAccent, Badge: "v3"},
			{ID: "sqlite", Label: "SQLite 状态库", Subtitle: "WAL Mode", Group: "data", Shape: ShapeDatabase, Tone: ToneSuccess},
			{ID: "cache", Label: "LRU 缓存", Subtitle: "Bounded", Group: "data", Shape: ShapeBox, Tone: ToneNeutral},
		},
		Edges: []EdgeSpec{
			{From: "ui", To: "router", Label: "RPC"},
			{From: "router", To: "worker", Label: "Route"},
			{From: "worker", To: "sqlite", Label: "Write"},
			{From: "worker", To: "cache", Label: "Hot", Style: EdgeDashed},
			{From: "ui", To: "cache", Label: "Fast Read"},
			{From: "sqlite", To: "ui", Label: "Notify"},
			{From: "worker", To: "missing_stream_node", Label: "Dangling"},
		},
	}
}

func TestSugiyamaLayoutGroupsCyclesDanglingExportSVGAndHitTest(t *testing.T) {
	pal := theme.Campbell().Palette()
	spec := sampleArchitectureSpec(DirectionTB)

	layout1, err := ComputeLayout(spec, pal)
	if err != nil {
		t.Fatalf("ComputeLayout TB: %v", err)
	}
	layout2, err := ComputeLayout(spec, pal)
	if err != nil {
		t.Fatalf("ComputeLayout TB repeat: %v", err)
	}
	if layout1.Width != layout2.Width || layout1.Height != layout2.Height {
		t.Fatalf("layout is not deterministic: (%v,%v) vs (%v,%v)",
			layout1.Width, layout1.Height, layout2.Width, layout2.Height)
	}
	if layout1.SkippedEdges != 1 {
		t.Fatalf("SkippedEdges = %d, want 1", layout1.SkippedEdges)
	}
	if len(layout1.Groups) != 3 {
		t.Fatalf("len(Groups) = %d, want 3", len(layout1.Groups))
	}

	for _, n := range layout1.Nodes {
		if n.Rect.W < MinNodeWidth || n.Rect.W > MaxNodeWidth {
			t.Errorf("node %s width %v outside [%v, %v]", n.ID, n.Rect.W, MinNodeWidth, MaxNodeWidth)
		}
		if n.Rect.H < MinNodeHeight || n.Rect.H > MaxNodeHeight {
			t.Errorf("node %s height %v outside [%v, %v]", n.ID, n.Rect.H, MinNodeHeight, MaxNodeHeight)
		}
	}

	foundBackEdge := false
	foundCrossBypass := false
	for _, e := range layout1.Edges {
		if e.From == "sqlite" && e.To == "ui" {
			foundBackEdge = true
			if !e.IsBackEdge || e.Style != EdgeDashed {
				t.Errorf("cycle back-edge sqlite->ui must be marked back & dashed, got back=%v style=%q", e.IsBackEdge, e.Style)
			}
			if len(e.Segments) < 2 {
				t.Errorf("back-edge should route via outer bypass channel (segments=%d)", len(e.Segments))
			}
		}
		if e.From == "ui" && e.To == "cache" {
			foundCrossBypass = true
			if len(e.Segments) < 2 {
				t.Errorf("cross-layer skip edge ui->cache should route via outer bypass channel")
			}
		}
		if e.Label != "" && (e.LabelRect.W <= 0 || e.LabelRect.H <= 0) {
			t.Errorf("edge %s->%s missing label pill rect", e.From, e.To)
		}
	}
	if !foundBackEdge || !foundCrossBypass {
		t.Fatalf("expected back-edge (%v) and cross-layer bypass (%v)", foundBackEdge, foundCrossBypass)
	}

	routerNode, ok := layout1.NodeByID("router")
	if !ok {
		t.Fatal("missing router node")
	}
	cx := routerNode.Rect.X + routerNode.Rect.W/2
	cy := routerNode.Rect.Y + routerNode.Rect.H/2
	hit, ok := layout1.HitTestNode(cx, cy)
	if !ok || hit.ID != "router" {
		t.Fatalf("HitTestNode diamond center = (%q, %v), want router", hit.ID, ok)
	}
	if _, ok := layout1.HitTestNode(routerNode.Rect.X+1, routerNode.Rect.Y+1); ok {
		t.Fatal("diamond corner outside polygon must not hit")
	}

	svgMarkup := layout1.ExportSVG()
	doc, err := ui.ParseSVG([]byte(svgMarkup))
	if err != nil {
		t.Fatalf("ui.ParseSVG(ExportSVG()) failed: %v\n%s", err, svgMarkup)
	}
	if unsup := doc.Unsupported(); len(unsup) != 0 {
		t.Fatalf("ExportSVG() produced unsupported SVG features: %v", unsup)
	}
	sw, sh := doc.Size()
	if math.Abs(float64(sw-layout1.Width)) > 0.5 || math.Abs(float64(sh-layout1.Height)) > 0.5 {
		t.Fatalf("exported SVG size = %vx%v, want %vx%v", sw, sh, layout1.Width, layout1.Height)
	}

	lrLayout, err := ComputeLayout(sampleArchitectureSpec(DirectionLR), theme.Light().Palette())
	if err != nil {
		t.Fatalf("ComputeLayout LR: %v", err)
	}
	uiNode, _ := lrLayout.NodeByID("ui")
	dbNode, _ := lrLayout.NodeByID("sqlite")
	if dbNode.Rect.X <= uiNode.Rect.X {
		t.Fatalf("LR layout must place downstream node to the right: ui.X=%v db.X=%v", uiNode.Rect.X, dbNode.Rect.X)
	}
	if _, err := ui.ParseSVG([]byte(lrLayout.ExportSVG())); err != nil {
		t.Fatalf("ui.ParseSVG(LR ExportSVG()) failed: %v", err)
	}
}

func TestSpecValidationBudgetsAndSelfLoop(t *testing.T) {
	if err := (DiagramSpec{}).Validate(); !errors.Is(err, ErrEmptyDiagram) {
		t.Fatalf("empty validate = %v, want ErrEmptyDiagram", err)
	}
	dup := DiagramSpec{Nodes: []NodeSpec{{ID: "a"}, {ID: "a"}}}
	if err := dup.Validate(); !errors.Is(err, ErrInvalidDiagramSpec) {
		t.Fatalf("duplicate validate = %v, want ErrInvalidDiagramSpec", err)
	}
	tooMany := DiagramSpec{Nodes: make([]NodeSpec, MaxNodes+1)}
	for i := range tooMany.Nodes {
		tooMany.Nodes[i] = NodeSpec{ID: fmt.Sprintf("n%d", i)}
	}
	if err := tooMany.Validate(); !errors.Is(err, ErrDiagramBudgetExceeded) {
		t.Fatalf("budget validate = %v, want ErrDiagramBudgetExceeded", err)
	}

	selfSpec := DiagramSpec{
		Title: "Retry Loop",
		Nodes: []NodeSpec{{ID: "retry", Label: "Retry Worker"}},
		Edges: []EdgeSpec{{From: "retry", To: "retry", Label: "backoff"}},
	}
	lay, err := ComputeLayout(selfSpec, theme.Campbell().Palette())
	if err != nil {
		t.Fatalf("ComputeLayout self-loop: %v", err)
	}
	if len(lay.Edges) != 1 || !lay.Edges[0].IsSelfLoop {
		t.Fatalf("expected 1 self-loop edge, got %+v", lay.Edges)
	}
	if _, err := ui.ParseSVG([]byte(lay.ExportSVG())); err != nil {
		t.Fatalf("self-loop ExportSVG parse failed: %v", err)
	}
}

func TestViewDirectionToggleHoverClickAndLightbox(t *testing.T) {
	st := NewDiagramState(testTokens(true))
	if err := st.SetSpec(sampleArchitectureSpec(DirectionTB)); err != nil {
		t.Fatalf("SetSpec: %v", err)
	}

	var clickedNode string
	var lbTitle string
	var lbDoc *ui.SVG
	var lbPNG []byte

	tt := ui.NewTester(func() {
		View(Props{
			State:       st,
			Label:       "Arch View",
			OnNodeClick: func(nodeID string) { clickedNode = nodeID },
			OnOpenLightbox: func(title string, doc *ui.SVG, rawPNG []byte, w, h float32) {
				lbTitle = title
				lbDoc = doc
				lbPNG = rawPNG
			},
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("NeoWarp 架构拓扑") {
		t.Fatal("expected diagram title to render")
	}
	if !tt.HasText("5 nodes · 6 edges") {
		t.Fatal("expected node/edge count badge")
	}

	canvasRect, ok := tt.Find("NeoWarp 架构拓扑 Canvas")
	if !ok {
		t.Fatal("could not find diagram canvas element")
	}
	lay, _ := st.Layout()
	worker, _ := lay.NodeByID("worker")
	target := ui.Point{
		X: canvasRect.X + worker.Rect.X + worker.Rect.W/2,
		Y: canvasRect.Y + worker.Rect.Y + worker.Rect.H/2,
	}
	tt.MoveTo(target)
	if got := st.HoveredNodeID(); got != "worker" {
		t.Fatalf("HoveredNodeID after MoveTo = %q, want worker", got)
	}
	tt.ClickAt(target)
	if clickedNode != "worker" {
		t.Fatalf("OnNodeClick got %q, want worker", clickedNode)
	}
	if st.SelectedNodeID() != "worker" {
		t.Fatalf("SelectedNodeID = %q, want worker", st.SelectedNodeID())
	}
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	if got := st.HoveredNodeID(); got != "" {
		t.Fatalf("HoveredNodeID after leaving canvas = %q, want empty", got)
	}

	if err := tt.Click("LR"); err != nil {
		t.Fatalf("click LR toggle: %v", err)
	}
	if st.Direction() != DirectionLR {
		t.Fatalf("Direction after clicking LR = %q, want LR", st.Direction())
	}

	if err := tt.Click("Expand"); err != nil {
		t.Fatalf("click Expand: %v", err)
	}
	if lbTitle != "NeoWarp 架构拓扑" || lbDoc == nil || len(lbPNG) == 0 {
		t.Fatalf("unexpected Lightbox callback payload: title=%q doc=%v png=%d", lbTitle, lbDoc != nil, len(lbPNG))
	}

	assertReactiveClean(t, tt)
}

func TestViewInlineZoomPanAndHitTestAccuracy(t *testing.T) {
	st := NewDiagramState(testTokens(true))
	if err := st.SetSpec(sampleArchitectureSpec(DirectionTB)); err != nil {
		t.Fatalf("SetSpec: %v", err)
	}

	var clicked []string
	tt := ui.NewTester(func() {
		View(Props{
			State:       st,
			Label:       "Arch Zoom View",
			OnNodeClick: func(nodeID string) { clicked = append(clicked, nodeID) },
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	canvasRect, ok := tt.Find("NeoWarp 架构拓扑 Canvas")
	if !ok {
		t.Fatal("could not find diagram canvas")
	}
	lay, _ := st.Layout()
	worker, _ := lay.NodeByID("worker")
	target := ui.Point{
		X: canvasRect.X + worker.Rect.X + worker.Rect.W/2,
		Y: canvasRect.Y + worker.Rect.Y + worker.Rect.H/2,
	}

	tt.HoldModifiers(ui.Ctrl)
	tt.Scroll(target, 0, -100)
	tt.HoldModifiers(0)
	if _, ok := tt.Find("Reset zoom to 100%"); !ok {
		t.Fatal("expected zoom reset pill after Ctrl+wheel on diagram")
	}

	tt.MoveTo(target)
	if got := st.HoveredNodeID(); got != "worker" {
		t.Fatalf("cursor-anchored zoom drifted off worker node: hovered=%q", got)
	}
	tt.ClickAt(target)
	if len(clicked) != 1 || clicked[0] != "worker" {
		t.Fatalf("click after cursor-anchored zoom = %v, want [worker]", clicked)
	}

	tt.Drag(target, ui.Point{X: target.X + 40, Y: target.Y + 25})
	if len(clicked) != 1 {
		t.Fatalf("dragging diagram must suppress node click, got %v", clicked)
	}

	if err := tt.Click("Reset zoom to 100%"); err != nil {
		t.Fatalf("click zoom reset pill: %v", err)
	}
	if _, ok := tt.Find("Reset zoom to 100%"); ok {
		t.Fatal("zoom reset pill should hide after reset to 100%")
	}
	assertReactiveClean(t, tt)
}

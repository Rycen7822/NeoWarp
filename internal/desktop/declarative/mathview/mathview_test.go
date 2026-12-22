package mathview

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"image/color"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	mdparser "github.com/egoist/mygo/ui/markdown/parser"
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

func countNonUniformPixels(tt *ui.Tester, rect ui.Rect) int {
	img := tt.Image()
	b := img.Bounds()
	x0 := max(int(rect.X), b.Min.X)
	y0 := max(int(rect.Y), b.Min.Y)
	x1 := min(int(rect.X+rect.W), b.Max.X)
	y1 := min(int(rect.Y+rect.H), b.Max.Y)
	if x1 <= x0 || y1 <= y0 {
		return 0
	}
	bg := img.RGBAAt(x0, y0)
	diff := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if px := img.RGBAAt(x, y); px != bg && px != (color.RGBA{}) {
				diff++
			}
		}
	}
	return diff
}

func TestASTZeroWebViewNetworkExecAndHardcodedRGB(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir mathview: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	forbiddenCalls := []string{
		".Hex(",
		"s.RGB(",
		"style.RGB(",
		"s.RGBA(",
		"style.RGBA(",
		"theme.RGB(",
		"theme.RGBA{",
	}
	forbiddenImports := []string{
		"webview",
		"webkit",
		"wails",
		"net/http",
		"os/exec",
		"internal/i18n",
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
				t.Errorf("%s contains forbidden hardcoded color literal/call %q", name, bad)
			}
		}
		if match := hexLiteral.FindString(src); match != "" {
			t.Errorf("%s contains hardcoded hex color %q", name, match)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, data, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			raw := strings.Trim(imp.Path.Value, `"`)
			if raw == "C" {
				t.Errorf("%s imports forbidden CGo package %q", name, raw)
			}
			low := strings.ToLower(raw)
			for _, badImp := range forbiddenImports {
				if strings.Contains(low, badImp) {
					t.Errorf("%s imports forbidden package %s", name, imp.Path.Value)
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "WebView" || sel.Sel.Name == "NewWebView" {
					t.Errorf("%s references forbidden symbol .%s", name, sel.Sel.Name)
				}
			}
			if cl, ok := n.(*ast.CompositeLit); ok {
				if sel, ok := cl.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "RGBA" {
					t.Errorf("%s constructs hardcoded RGBA literal", name)
				}
			}
			return true
		})
	}
	if checked < 5 {
		t.Fatalf("checked %d source files, want >= 5", checked)
	}
}

func TestSymbolsAndUnicodeStyleTransforms(t *testing.T) {
	symCases := map[string]string{
		"alpha": "α", "omega": "ω", "varepsilon": "ε", "varphi": "φ",
		"Gamma": "Γ", "Delta": "Δ", "Omega": "Ω", "varSigma": "𝛴",
		"pm": "±", "times": "×", "cdot": "·", "oplus": "⊕", "otimes": "⊗",
		"neq": "≠", "le": "≤", "ge": "≥", "approx": "≈", "equiv": "≡",
		"in": "∈", "notin": "∉", "subseteq": "⊆", "cup": "∪", "cap": "∩",
		"forall": "∀", "exists": "∃", "neg": "¬", "land": "∧", "lor": "∨",
		"to": "→", "leftarrow": "←", "leftrightarrow": "↔", "Rightarrow": "⇒", "iff": "⟺",
		"ldots": "…", "cdots": "⋯", "vdots": "⋮", "ddots": "⋱", "infty": "∞", "partial": "∂",
	}
	for cmd, want := range symCases {
		got, ok := LookupSymbol(cmd)
		if !ok || got.Glyph != want {
			t.Errorf("LookupSymbol(%q) = (%q, %v), want (%q, true)", cmd, got.Glyph, ok, want)
		}
	}

	styleCases := []struct {
		style MathStyle
		in    string
		want  string
	}{
		{StyleBlackboard, "RNZQC", "ℝℕℤℚℂ"},
		{StyleBlackboard, "A0", "𝔸𝟘"},
		{StyleCalligraphic, "ABEFHLMR", "𝒜ℬℰℱℋℒℳℛ"},
		{StyleFraktur, "CHIRZ", "ℭℌℑℜℨ"},
		{StyleBold, "Ax1", "𝐀𝐱𝟏"},
		{StyleItalic, "Ahx", "𝐴ℎ𝑥"},
		{StyleSans, "Az9", "𝖠𝗓𝟫"},
		{StyleMono, "Az9", "𝙰𝚣𝟿"},
		{StyleRoman, "sin", "sin"},
		{StyleText, "for all", "for all"},
		{StyleOperator, "argmax", "argmax"},
	}
	for _, tc := range styleCases {
		if got := TransformStyle(tc.style, tc.in); got != tc.want {
			t.Errorf("TransformStyle(%d, %q) = %q, want %q", tc.style, tc.in, got, tc.want)
		}
	}
}

func TestParserConstructsAndStreamingErrors(t *testing.T) {
	validExprs := []string{
		`x_i^2 + y_j^3`,
		`x = \frac{-b \pm \sqrt{b^2 - 4ac}}{2a}`,
		`\dfrac{1}{2} + \tfrac{3}{4} + \binom{n}{k} + {a + b \over c + d}`,
		`\sqrt[3]{x^2 + 1}`,
		`\sum_{i=1}^{n} i^2 = \frac{n(n+1)(2n+1)}{6}`,
		`\prod\nolimits_{k=1}^m a_k + \coprod_{j} B_j`,
		`\int_0^\infty e^{-x^2}\,dx = \frac{\sqrt{\pi}}{2}`,
		`\iint_D f\,dA + \iiint_V g\,dV + \oint_C \vec{F}\cdot d\vec{r}`,
		`\lim_{x \to 0} \frac{\sin x}{x} = \max_{k} \min_{j} \sup_{t} \inf_{s} u`,
		`\left( \frac{x}{y} \right) + \left[ a \right] + \left\{ x \middle| x > 0 \right\}`,
		`\left\| \vec{v} \right\| + \left\langle u, v \right\rangle + \left\lfloor x \right\rfloor + \left\lceil y \right\rceil`,
		`\hat{x} + \widehat{ABC} + \tilde{y} + \widetilde{XYZ} + \bar{z} + \overline{a+b} + \underline{c} + \dot{q} + \ddot{q}`,
		`\overbrace{a + \cdots + a}^{n} + \underbrace{b + \cdots + b}_{m} + \overset{def}{=} + \underset{x\to 0}{\to} + \stackrel{!}{=}`,
		`\begin{pmatrix} 1 & 2 \\ 3 & 4 \end{pmatrix} + \begin{bmatrix} a \\ b \end{bmatrix} + \begin{Bmatrix} x & y \end{Bmatrix}`,
		`\begin{vmatrix} a & b \\ c & d \end{vmatrix} + \begin{Vmatrix} 1 & 0 \\ 0 & 1 \end{Vmatrix} + \begin{matrix} p & q \end{matrix}`,
		`f(x) = \begin{cases} x^2 & \text{if } x \ge 0 \\ -x & \text{otherwise} \end{cases}`,
		`\begin{aligned} a &= b + c \\ &= d + e \end{aligned}`,
		`\begin{align*} x + y &= 1 \\ x - y &= 0 \end{align*}`,
		`\begin{gather} a = b \\ c = d \end{gather}`,
		`\begin{gathered} u = 1 \\ v = 2 \end{gathered}`,
		`\begin{array}{c|lr} 1 & 2 & 3 \\ \hline 4 & 5 & 6 \end{array}`,
		`a\,b\:c\;d\quad e\qquad f\!g~h`,
		`{\color{red} x + y} + \textcolor{accent}{z} + \mathbb{R}^n + \mathcal{L} + \mathfrak{g}`,
		`\mathbf{A} + \mathit{v} + \mathrm{d}x + \operatorname*{arg\,max}_x + \mathsf{T} + \texttt{id}`,
	}
	for _, expr := range validExprs {
		node, err := Parse(expr)
		if err != nil || node == nil {
			t.Errorf("Parse(%q) failed: node=%v err=%v", expr, node, err)
		}
	}

	errCases := []struct {
		name string
		tex  string
		code ParseErrorCode
	}{
		{"empty", "   ", ErrCodeEmpty},
		{"too_large", strings.Repeat("x", MaxTeXBytes+1), ErrCodeInputTooLarge},
		{"too_deep", strings.Repeat("{", MaxNestingDepth+2) + "x" + strings.Repeat("}", MaxNestingDepth+2), ErrCodeNestingTooDeep},
		{"unclosed_brace", `\frac{a+b}{c`, ErrCodeUnclosedGroup},
		{"extra_brace", `a+b}`, ErrCodeUnclosedGroup},
		{"unclosed_left", `\left( x + 1`, ErrCodeUnmatchedDelim},
		{"stray_right", `x + 1 \right)`, ErrCodeUnmatchedDelim},
		{"unclosed_env", `\begin{pmatrix} 1 & 2`, ErrCodeUnclosedEnv},
		{"mismatched_env", `\begin{pmatrix} 1 \end{bmatrix}`, ErrCodeUnclosedEnv},
		{"unknown_env", `\begin{notarealenv} x \end{notarealenv}`, ErrCodeUnknownEnv},
		{"missing_frac_den", `\frac{a}`, ErrCodeMissingArg},
		{"dangling_sup", `x^`, ErrCodeMissingArg},
		{"dangling_sub", `x_`, ErrCodeMissingArg},
		{"double_sup", `x^2^3`, ErrCodeUnexpectedTok},
		{"double_sub", `x_1_2`, ErrCodeUnexpectedTok},
		{"unclosed_sqrt_idx", `\sqrt[3`, ErrCodeUnclosedGroup},
		{"trailing_backslash", `x + \`, ErrCodeUnexpectedTok},
		{"double_caret", `x^^2`, ErrCodeMissingArg},
	}
	for _, tc := range errCases {
		_, err := Parse(tc.tex)
		if err == nil {
			t.Errorf("%s: expected error %q, got nil", tc.name, tc.code)
			continue
		}
		var pe *ParseError
		if !errors.As(err, &pe) {
			t.Errorf("%s: expected *ParseError, got %T (%v)", tc.name, err, err)
			continue
		}
		if pe.Code != tc.code {
			t.Errorf("%s: ParseError.Code = %q, want %q (%v)", tc.name, pe.Code, tc.code, pe)
		}
	}

	streamSample := `x = \frac{-b \pm \sqrt[3]{b^2 - 4ac}}{2a} + \left(\sum_{i=1}^n \begin{pmatrix} a & b \\ c & d \end{pmatrix}\right)`
	for cut := 1; cut < len(streamSample); cut++ {
		_, _ = Parse(streamSample[:cut])
	}
}

func TestLayoutBoxMetricsAndLRUCache(t *testing.T) {
	ClearCache()
	tok := testTokens(true)

	inlineSubSup, err := Layout(`x_i^2`, 14, false, tok)
	if err != nil {
		t.Fatalf("Layout inline x_i^2: %v", err)
	}
	if inlineSubSup.Width <= 0 || inlineSubSup.Height <= 0 || inlineSubSup.Depth <= 0 {
		t.Fatalf("expected positive (W,H,D) for x_i^2, got (%v,%v,%v)",
			inlineSubSup.Width, inlineSubSup.Height, inlineSubSup.Depth)
	}

	quad, err := Layout(`x = \frac{-b \pm \sqrt{b^2 - 4ac}}{2a}`, 16, true, tok)
	if err != nil {
		t.Fatalf("Layout quadratic: %v", err)
	}
	if quad.Width <= inlineSubSup.Width || quad.TotalHeight() <= inlineSubSup.TotalHeight() {
		t.Fatalf("quadratic box (%vx%v) should exceed x_i^2 (%vx%v)",
			quad.Width, quad.TotalHeight(), inlineSubSup.Width, inlineSubSup.TotalHeight())
	}

	sumInline, err := Layout(`\sum_{i=1}^n x_i`, 16, false, tok)
	if err != nil {
		t.Fatalf("Layout inline sum: %v", err)
	}
	sumDisplay, err := Layout(`\sum_{i=1}^n x_i`, 16, true, tok)
	if err != nil {
		t.Fatalf("Layout display sum: %v", err)
	}
	if sumDisplay.TotalHeight() <= sumInline.TotalHeight() {
		t.Fatalf("display sum height %v should exceed inline sum height %v",
			sumDisplay.TotalHeight(), sumInline.TotalHeight())
	}

	complexCases := []string{
		`\begin{pmatrix} 1 & 2 \\ 3 & 4 \end{pmatrix}`,
		`f(x) = \begin{cases} x & \text{if } x \ge 0 \\ -x & \text{if } x < 0 \end{cases}`,
		`\begin{aligned} a &= b + c \\ &= d \end{aligned}`,
		`\int_0^\infty e^{-x}\,dx = 1`,
		`\left( \frac{\sqrt[3]{x + y}}{z} \right)`,
		`\widehat{xy} + \widetilde{ab} + \vec{v} + \overline{z} + \underline{w} + \ddot{q} + \overbrace{a+b}^{2} + \underbrace{c+d}_{2}`,
		`{\color{red} \alpha} + {\color{green} \beta} + {\color{blue} \gamma} + {\color{unknown} \delta}`,
	}
	for _, expr := range complexCases {
		b, err := Layout(expr, 15, true, tok)
		if err != nil {
			t.Fatalf("Layout(%q): %v", expr, err)
		}
		if b.Width <= 0 || b.Height <= 0 || b.OpCount() == 0 {
			t.Fatalf("Layout(%q) produced empty box: %+v", expr, b)
		}
	}

	ClearCache()
	b1, err := Layout(`E = mc^2`, 14, false, tok)
	if err != nil {
		t.Fatalf("Layout E=mc^2: %v", err)
	}
	b2, err := Layout(`E = mc^2`, 14, false, tok)
	if err != nil {
		t.Fatalf("Layout cached E=mc^2: %v", err)
	}
	if b1 != b2 {
		t.Fatal("expected LRU cache hit to return identical *LayoutBox pointer")
	}
	bDisp, err := Layout(`E = mc^2`, 14, true, tok)
	if err != nil {
		t.Fatalf("Layout display E=mc^2: %v", err)
	}
	if bDisp == b1 {
		t.Fatal("expected display=true to occupy distinct cache entry from display=false")
	}

	ClearCache()
	for i := 0; i < DefaultCacheCapacity+80; i++ {
		if _, err := Layout(fmt.Sprintf(`x_{%d} + %d`, i, i), 14, false, tok); err != nil {
			t.Fatalf("Layout item %d: %v", i, err)
		}
	}
	if got := CacheLen(); got != DefaultCacheCapacity {
		t.Fatalf("CacheLen() = %d, want bounded capacity %d", got, DefaultCacheCapacity)
	}

	withSpace, err := Layout(`\text{if } x`, 14, false, tok)
	if err != nil {
		t.Fatalf("Layout text with trailing space: %v", err)
	}
	noSpace, err := Layout(`\text{if} x`, 14, false, tok)
	if err != nil {
		t.Fatalf("Layout text without trailing space: %v", err)
	}
	if withSpace.Width <= noSpace.Width {
		t.Fatalf("expected \\text{if } x width (%v) > \\text{if} x width (%v)", withSpace.Width, noSpace.Width)
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for k := 0; k < 25; k++ {
				if _, err := Layout(fmt.Sprintf(`\frac{x_%d}{%d + 1}`, id, k), 14, k%2 == 0, tok); err != nil {
					t.Errorf("concurrent Layout failed: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestMyGoHeadlessInlineMarkdownAndBlockViews(t *testing.T) {
	darkTok := testTokens(true)
	lightTok := testTokens(false)

	var asked []string
	var drawnInline ui.Rect
	mdOpts := &markdown.Options{
		Extensions: mdparser.Default | mdparser.ExtDollarMath,
		InlineMath: func(tex string, size float32) (markdown.InlineObject, bool) {
			asked = append(asked, tex)
			obj, ok := InlineObject(tex, size, kit.Color(darkTok.Palette.TextMain), darkTok)
			if !ok {
				return markdown.InlineObject{}, false
			}
			origDraw := obj.Draw
			obj.Draw = func(p *ui.Painter, r ui.Rect) {
				if tex == `x_i^2` {
					drawnInline = r
				}
				origDraw(p, r)
			}
			return obj, true
		},
		Math: func(tex string) {
			BlockView(BlockProps{
				Tokens:      darkTok,
				TeX:         tex,
				CopyLabel:   "Copy TeX",
				SourceLabel: "Source",
				RenderLabel: "Render",
			})
		},
	}

	src := "Costs $100, inline $x_i^2$ and $\\frac{a}{b}$, bad $\\frac{a$.\n\n$$x = \\frac{-b \\pm \\sqrt{b^2-4ac}}{2a}$$\n"
	tt := ui.NewTester(func() {
		ui.Box().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Padding(12),
			s.Background(kit.Color(darkTok.Palette.Raw.Background)),
		).Children(func() {
			markdown.View(src, mdOpts)
		})
	}, 640, 360)
	tt.Frame()
	assertReactiveClean(t, tt)

	if drawnInline.W <= 0 || drawnInline.H <= 0 {
		t.Fatalf("expected inline math x_i^2 to draw with positive rect, got %+v (asked=%q)", drawnInline, asked)
	}
	if px := countNonUniformPixels(tt, drawnInline); px == 0 {
		t.Fatalf("expected painted pixels inside inline math rect %+v", drawnInline)
	}
	for _, q := range asked {
		if strings.Contains(q, "100") {
			t.Errorf("currency $100 should not be parsed as math, asked=%q", asked)
		}
	}

	var copiedTeX string
	texValid := `\begin{pmatrix} \alpha & \beta \\ \gamma & \delta \end{pmatrix}`
	ttBlock := ui.NewTester(func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Padding(12),
			s.Gap(10),
			s.Background(kit.Color(lightTok.Palette.Raw.Background)),
		).Children(func() {
			BlockView(BlockProps{
				Tokens:      lightTok,
				TeX:         texValid,
				Label:       "Matrix Card",
				CopyLabel:   "Copy Formula",
				SourceLabel: "Show TeX",
				RenderLabel: "Show Math",
				OnCopy: func(val string) {
					copiedTeX = val
				},
			})
			BlockView(BlockProps{
				Tokens: lightTok,
				TeX:    `\frac{unclosed`,
				Label:  "Broken Card",
			})
			InlineView(lightTok, `\sqrt{a^2 + b^2}`, 14)
			InlineView(lightTok, `\frac{bad`, 14)
		})
	}, 640, 420)
	ttBlock.Frame()
	assertReactiveClean(t, ttBlock)

	rMath, ok := ttBlock.Find("Rendered math")
	if !ok || rMath.W <= 0 || rMath.H <= 0 {
		t.Fatalf("expected rendered math box in BlockView, found=%v rect=%+v", ok, rMath)
	}
	if px := countNonUniformPixels(ttBlock, rMath); px == 0 {
		t.Fatalf("expected painted vector math pixels in BlockView rect %+v", rMath)
	}
	if !ttBlock.HasText(`\frac{unclosed`) {
		t.Fatalf("expected malformed BlockView to fall back to TeX source, texts=%q", ttBlock.Texts())
	}
	if !ttBlock.HasText(`\frac{bad`) {
		t.Fatalf("expected malformed InlineView to fall back to TeX source, texts=%q", ttBlock.Texts())
	}

	rSrcBtn, ok := ttBlock.Find("Show TeX")
	if !ok {
		t.Fatalf("expected Show TeX toggle button")
	}
	ttBlock.ClickAt(ui.Point{X: rSrcBtn.X + rSrcBtn.W/2, Y: rSrcBtn.Y + rSrcBtn.H/2})
	ttBlock.Frame()
	if !ttBlock.HasText(texValid) {
		t.Fatalf("expected TeX source visible after toggling Show TeX, texts=%q", ttBlock.Texts())
	}

	rRenderBtn, ok := ttBlock.Find("Show Math")
	if !ok {
		t.Fatalf("expected Show Math toggle button after entering source mode")
	}
	ttBlock.ClickAt(ui.Point{X: rRenderBtn.X + rRenderBtn.W/2, Y: rRenderBtn.Y + rRenderBtn.H/2})
	ttBlock.Frame()
	if _, ok := ttBlock.Find("Rendered math"); !ok {
		t.Fatalf("expected Rendered math canvas restored after toggling Show Math")
	}

	rCopyBtn, ok := ttBlock.Find("Copy Formula")
	if !ok {
		t.Fatalf("expected Copy Formula button")
	}
	ttBlock.ClickAt(ui.Point{X: rCopyBtn.X + rCopyBtn.W/2, Y: rCopyBtn.Y + rCopyBtn.H/2})
	ttBlock.Frame()
	if copiedTeX != texValid {
		t.Fatalf("OnCopy received %q, want %q", copiedTeX, texValid)
	}
	assertReactiveClean(t, ttBlock)
}

func TestResolveSemanticColorUsesPaletteOnly(t *testing.T) {
	pal := theme.Campbell().Palette()
	fallback := kit.Color(pal.TextMain)
	for _, name := range []string{"red", "green", "yellow", "blue", "accent", "cyan", "purple", "gray"} {
		got := ResolveSemanticColor(name, pal, fallback)
		if got == (s.Color{}) {
			t.Errorf("ResolveSemanticColor(%q) returned zero color", name)
		}
	}
	if got := ResolveSemanticColor("nonexistent", pal, fallback); got != fallback {
		t.Errorf("ResolveSemanticColor(nonexistent) = %+v, want fallback %+v", got, fallback)
	}
}

package chat

import (
	"context"
	"image"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

func TestSplitOpenUISegmentsNestedFencesAndQuotes(t *testing.T) {
	lib := openui.DefaultNeoWarpLibrary()

	cases := []struct {
		name         string
		raw          string
		wantKinds    []BodySegmentKind
		wantValidOUI bool
	}{
		{
			name: "multiline-double-quoted-nested-fence",
			raw:  "Intro\n```openui\nroot = Markdown(\"```go\nfmt.Println(1)\n```\")\n```\nOutro",
			wantKinds: []BodySegmentKind{
				BodySegmentMarkdown,
				BodySegmentOpenUI,
				BodySegmentMarkdown,
			},
			wantValidOUI: true,
		},
		{
			name: "standalone-fence-lines-inside-quoted-string",
			raw:  "Intro\n```openui\nroot = Markdown(\"\n```go\nfmt.Println(1)\n```\n\")\n```\nOutro",
			wantKinds: []BodySegmentKind{
				BodySegmentMarkdown,
				BodySegmentOpenUI,
				BodySegmentMarkdown,
			},
			wantValidOUI: true,
		},
		{
			name: "four-backtick-outer-openui-fence",
			raw:  "Before\n````openui\n// Don't break on apostrophe\nroot = Markdown(\"```go\nfmt.Println(2)\n```\")\n````\nAfter",
			wantKinds: []BodySegmentKind{
				BodySegmentMarkdown,
				BodySegmentOpenUI,
				BodySegmentMarkdown,
			},
			wantValidOUI: true,
		},
		{
			name: "four-backtick-markdown-fence-hides-openui-example",
			raw:  "````markdown\n```openui\nroot = Text(\"doc example\")\n```\n````",
			wantKinds: []BodySegmentKind{
				BodySegmentMarkdown,
			},
			wantValidOUI: false,
		},
		{
			name: "openui-js-block-stays-markdown",
			raw:  "```openui-js\nconst x = 1\n```\n```openui\nroot = Text(\"live\")\n```",
			wantKinds: []BodySegmentKind{
				BodySegmentMarkdown,
				BodySegmentOpenUI,
			},
			wantValidOUI: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			segs := SplitOpenUISegments(tc.raw)
			if len(segs) != len(tc.wantKinds) {
				t.Fatalf("segment count got %d want %d: %+v", len(segs), len(tc.wantKinds), segs)
			}
			ouiCount := 0
			for i, wantKind := range tc.wantKinds {
				if segs[i].Kind != wantKind {
					t.Fatalf("seg[%d].Kind got %v want %v (text=%q)", i, segs[i].Kind, wantKind, segs[i].Text)
				}
				if segs[i].Kind == BodySegmentOpenUI {
					ouiCount++
					doc := openui.ParseBatch(lib, segs[i].Text)
					if doc.Root == nil || doc.Incomplete || len(doc.Errors) > 0 {
						t.Fatalf("OpenUI segment failed parse: root=%+v incomplete=%v errs=%+v text=%q",
							doc.Root, doc.Incomplete, doc.Errors, segs[i].Text)
					}
				}
			}
			if tc.wantValidOUI && ouiCount == 0 {
				t.Fatalf("expected at least one OpenUI segment, got %+v", segs)
			}
		})
	}
}

func TestImageLRUByteCapAndMarkdownMetaWeakCleanup(t *testing.T) {
	opts := &markdown.Options{}
	lru := NewImageLRU(opts, 64)
	lru.SetMaxBytes(90_000)

	mkImg := func() ui.ImageSource {
		return ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 100, 100)))
	}
	lru.Put("img://1", mkImg())
	lru.Put("img://2", mkImg())
	if lru.Len() != 2 {
		t.Fatalf("Len after 2 images = %d, want 2", lru.Len())
	}
	evicted := lru.Put("img://3", mkImg())
	if lru.Len() != 2 || len(evicted) != 1 || evicted[0] != "img://1" {
		t.Fatalf("byte-cap eviction = (len=%d evicted=%v), want (len=2 evicted=[img://1])", lru.Len(), evicted)
	}
	lru.Put("img://huge", ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 200, 200))))
	if lru.Len() != 3 {
		t.Fatalf("Len with oversized image = %d, want 3", lru.Len())
	}
	lru.TrimIdle()
	if lru.Len() != 1 || lru.Get("img://huge") != nil || lru.Get("img://3") == nil {
		t.Fatalf("TrimIdle did not evict oversized/oldest entries: len=%d huge=%v newest=%v",
			lru.Len(), lru.Get("img://huge") != nil, lru.Get("img://3") != nil)
	}
	lru.Clear()
	if lru.Len() != 0 {
		t.Fatalf("Len after Clear = %d, want 0", lru.Len())
	}

	tok := testChatTokens()
	ct := resolveChatTokens(tok, DefaultFontScale)
	stCold := NewSessionState("s-cold-ui", "Cold UI")
	row := stCold.AppendRow(NewMessageRow("m1", "t1", RoleUser, "hello world", false))
	stCold.Scroll.ScrollTo(0, 120)
	stCold.Busy.Set(true)
	baseOpts, _ := BuildChatMarkdownOptions(tok, DefaultFontScale, nil, nil)
	_ = buildUserMarkdownOptions(tok, ct, baseOpts, stCold, nil)
	_ = buildReasoningMarkdownOptionsForSession(tok, ct, stCold, nil)
	stCold.OpenLightbox(&LightboxImage{Title: "snap.png", NaturalW: 100, NaturalH: 100})
	stCold.ToggleFind(true)
	stCold.Find.Result.Set(FindResult{Query: "hello", Total: 1, ActiveIndex: 0, Matches: []FindMatch{{MessageID: row.ID}}})
	stCold.Picker.Items.Set([]PickerItem{{ID: "p1", Label: "main.go"}})
	stCold.ReleaseColdUIState()
	stCold.mdCacheMu.Lock()
	uLen, rLen := len(stCold.userMdOpts), len(stCold.reasoningMdOpts)
	stCold.mdCacheMu.Unlock()
	if uLen != 0 || rLen != 0 {
		t.Fatalf("ReleaseColdUIState left cached markdown opts: user=%d reasoning=%d", uLen, rLen)
	}
	if stCold.Lightbox.Peek() != nil || stCold.Find.Open.Peek() || len(stCold.Find.Result.Peek().Matches) != 0 {
		t.Fatal("ReleaseColdUIState must clear transient lightbox and find results")
	}
	if len(stCold.Picker.Items.Peek()) != 0 {
		t.Fatal("ReleaseColdUIState must clear cached picker items")
	}
	if len(stCold.Rows.Peek()) != 1 || stCold.Rows.Peek()[0].Text.Peek() != "hello world" || !stCold.Busy.Peek() {
		t.Fatal("ReleaseColdUIState must preserve rows and active streaming state")
	}
	metaLen := func() int {
		chatMarkdownMetaMu.RLock()
		defer chatMarkdownMetaMu.RUnlock()
		return len(chatMarkdownMetas)
	}
	before := metaLen()
	for i := 0; i < 40; i++ {
		_ = buildReasoningMarkdownOptions(tok, ct, nil)
	}
	func() {
		for i := 0; i < 20; i++ {
			base, _ := BuildChatMarkdownOptions(tok, DefaultFontScale, nil, nil)
			_ = buildUserMarkdownOptions(tok, ct, base, nil, nil)
		}
		st := NewSessionState("s-meta-gc", "Meta GC")
		for i := 0; i < 20; i++ {
			base, _ := BuildChatMarkdownOptions(tok, DefaultFontScale, nil, nil)
			BindChatMarkdownLightbox(base, st)
			_ = buildUserMarkdownOptions(tok, ct, base, st, nil)
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if metaLen() <= before+2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if after := metaLen(); after > before+2 {
		t.Fatalf("chatMarkdownMetas leaked entries: before=%d after=%d", before, after)
	}
}

func TestInjectFindMarksPreservesCodeAndLinksAndTableWrapsCleanly(t *testing.T) {
	src := "Intro migration note with `migration.go` and [migration docs](https://example.com/migration)\n" +
		"```go\nvar migration = 1\n```\n" +
		"| Col A | Col B | Col C | Col D |\n|---|---|---|---|\n| row1 | migration hit | c3 | long fourth column text |"
	marked := injectFindMarks(src, "migration")
	if !strings.Contains(marked, "Intro <mark>migration</mark> note") {
		t.Fatalf("expected prose marked, got:\n%s", marked)
	}
	if !strings.Contains(marked, "`migration.go`") {
		t.Fatalf("inline code must not be corrupted by mark tags:\n%s", marked)
	}
	if !strings.Contains(marked, "](https://example.com/migration)") {
		t.Fatalf("link destination URL must not be corrupted:\n%s", marked)
	}
	if !strings.Contains(marked, "var migration = 1") {
		t.Fatalf("fenced code block must not be modified:\n%s", marked)
	}
	if !strings.Contains(marked, "| <mark>migration</mark> hit |") {
		t.Fatalf("expected table cell text marked, got:\n%s", marked)
	}

	state := NewSessionState("s-tbl", "Table Test")
	state.AppendRow(NewMessageRow("a1", "t1", RoleAssistant, src, false))
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 460, 640)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("Col D") || !tt.HasText("long fourth column text") {
		t.Fatalf("expected 4th column visible without clipping at 460px, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestInjectFindMarksSkipsInlineAndBlockMath(t *testing.T) {
	src := strings.Join([]string{
		"Alpha $alpha + beta$ and \\(alpha\\) cost $100 alpha.",
		"$$",
		"alpha = \\frac{1}{alpha}",
		"$$",
		"\\[",
		"alpha + 2",
		"\\]",
		"Final alpha line.",
	}, "\n")
	marked := injectFindMarks(src, "alpha")
	if !strings.Contains(marked, "<mark>Alpha</mark> $alpha + beta$") {
		t.Fatalf("expected inline $...$ untouched and prose marked:\n%s", marked)
	}
	if !strings.Contains(marked, `\(alpha\)`) {
		t.Fatalf("expected \\(...\\) untouched:\n%s", marked)
	}
	if !strings.Contains(marked, "$100 <mark>alpha</mark>.") {
		t.Fatalf("expected currency $100 not to swallow following prose:\n%s", marked)
	}
	if !strings.Contains(marked, "alpha = \\frac{1}{alpha}") {
		t.Fatalf("expected $$ block untouched:\n%s", marked)
	}
	if !strings.Contains(marked, "alpha + 2") {
		t.Fatalf("expected \\[ block untouched:\n%s", marked)
	}
	if !strings.Contains(marked, "Final <mark>alpha</mark> line.") {
		t.Fatalf("expected trailing prose marked:\n%s", marked)
	}
}

func TestChatAndDeclarativeLaTeXMathRegularAndBot(t *testing.T) {
	tok := testChatTokens()
	for _, enableOpenUI := range []bool{false, true} {
		state := NewSessionState("s-math", "Math Session")
		state.EnableOpenUI = enableOpenUI
		src := "Costs $100, inline $x_i^2$ and \\(\\alpha + \\beta\\).\n\n$$x = \\frac{-b \\pm \\sqrt{b^2-4ac}}{2a}$$\n"
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, src, false))

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state})
		}, 680, 520)
		tt.Frame()
		assertReactiveClean(t, tt)

		if _, ok := tt.Find("Rendered math"); !ok {
			t.Fatalf("enableOpenUI=%v: expected rendered display math canvas, texts=%q", enableOpenUI, tt.Texts())
		}
		if !tt.HasText("$100") {
			t.Fatalf("enableOpenUI=%v: expected currency $100 preserved as prose, texts=%q", enableOpenUI, tt.Texts())
		}
		tt.Close()
	}

	reg := declarative.DefaultRegistry()
	ttDecl := ui.NewTester(func() {
		reg.Render(declarative.RenderContext{
			Tokens:   tok,
			Envelope: viewsv1.ViewEnvelope{Kind: viewsv1.KindMarkdown},
			Spec: viewsv1.MarkdownSpec{
				Content: "Inline $E=mc^2$ and block:\n\n$$\\sum_{i=1}^n i = \\frac{n(n+1)}{2}$$\n",
			},
		})
	}, 640, 400)
	ttDecl.Frame()
	assertReactiveClean(t, ttDecl)
	if _, ok := ttDecl.Find("Rendered math"); !ok {
		t.Fatalf("expected declarative markdown to render display math via mathview")
	}
	ttDecl.Close()
}

func TestChatSVGFenceStreamingHoldbackAndLightbox(t *testing.T) {
	tok := testChatTokens()
	state := NewSessionState("s-svg", "SVG Test")
	svgSrc := "```svg\n<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"120\" height=\"60\" viewBox=\"0 0 120 60\">" +
		"<rect x=\"4\" y=\"4\" width=\"112\" height=\"52\" fill=\"currentColor\"/></svg>\n```"
	state.AppendRow(NewMessageRow("m-svg", "t1", RoleAssistant, svgSrc, false))

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: state})
	}, 720, 520)
	defer tt.Close()
	tt.Frame()
	assertReactiveClean(t, tt)

	expandTip := tok.T(i18n.KeyDeclarativeZoomLightbox)
	rBtn, ok := tt.Find(expandTip)
	if !ok {
		t.Fatalf("expected SVG lightbox expand button %q, texts=%q", expandTip, tt.Texts())
	}
	tt.ClickAt(ui.Point{X: rBtn.X + rBtn.W/2, Y: rBtn.Y + rBtn.H/2})
	tt.Frame()
	lb := state.Lightbox.Peek()
	if lb == nil || lb.Source == nil || len(lb.RawPNG) == 0 {
		t.Fatalf("expected SVG lightbox opened with Source and 2x RawPNG, got %+v", lb)
	}
	assertReactiveClean(t, tt)
}

func TestChatCarouselAlertsFollowUpAndTasks(t *testing.T) {
	slides := SplitCarouselSlides("Slide One\n<!-- slide -->\nSlide Two\n<!-- slide -->\nSlide Three")
	if len(slides) != 3 || slides[1] != "Slide Two" {
		t.Fatalf("SplitCarouselSlides = %q, want 3 slides", slides)
	}

	cleaned, chips := ParseFollowUpDirectives(
		`Pick next: :followup[Explain proof]{prompt="Explain step by step"} :followup[More examples]`,
	)
	if cleaned != "Pick next:" || len(chips) != 2 {
		t.Fatalf("ParseFollowUpDirectives = (%q, %+v)", cleaned, chips)
	}
	if chips[0].Label != "Explain proof" || chips[0].Prompt != "Explain step by step" {
		t.Fatalf("unexpected chip[0]: %+v", chips[0])
	}
	if chips[1].Label != "More examples" || chips[1].Prompt != "More examples" {
		t.Fatalf("unexpected chip[1]: %+v", chips[1])
	}

	if got := ToggleMarkdownTaskLine("- [ ] First\n- [x] Second", 1, true); got != "- [x] First\n- [x] Second" {
		t.Fatalf("ToggleMarkdownTaskLine check = %q", got)
	}
	if got := ToggleMarkdownTaskLine("- [x] First\n- [x] Second", 2, false); got != "- [x] First\n- [ ] Second" {
		t.Fatalf("ToggleMarkdownTaskLine uncheck = %q", got)
	}

	tok := testChatTokens()
	state := NewSessionState("s-rich", "Rich Markdown")
	var sentPrompt string
	var taskRow string
	var taskLine int
	var taskChecked bool
	actions := &CallbackActions{
		OnSendPrompt: func(prompt string) {
			sentPrompt = prompt
		},
		OnTaskToggle: func(rowID string, line int, checked bool) {
			taskRow = rowID
			taskLine = line
			taskChecked = checked
		},
	}

	richMD := strings.Join([]string{
		"> [!WARNING]",
		"> Watch out for **edge cases**.",
		"",
		"```carousel",
		"Alpha slide body",
		"<!-- slide -->",
		"Beta slide body",
		"```",
		"",
		"- [ ] Verify math rendering",
		"",
		`Next step: :followup[Run benchmark]{prompt="Run full benchmark suite"}`,
	}, "\n")
	row := NewMessageRow("m-rich", "t1", RoleAssistant, richMD, false)
	state.AppendRow(row)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: state, Actions: actions})
	}, 760, 720)
	defer tt.Close()
	tt.Frame()
	assertReactiveClean(t, tt)

	if !tt.HasText("Warning") || !tt.HasText("Alpha slide body") || !tt.HasText("1 / 2") {
		t.Fatalf("expected alert + carousel slide 1 visible, texts=%q", tt.Texts())
	}

	rNext, ok := tt.Find(tok.T(i18n.KeyChatNextImage))
	if !ok {
		t.Fatalf("expected carousel next button")
	}
	tt.ClickAt(ui.Point{X: rNext.X + rNext.W/2, Y: rNext.Y + rNext.H/2})
	tt.Frame()
	if !tt.HasText("Beta slide body") || !tt.HasText("2 / 2") {
		t.Fatalf("expected carousel slide 2 visible after click, texts=%q", tt.Texts())
	}

	rChip, ok := tt.Find("Run benchmark")
	if !ok {
		t.Fatalf("expected followup chip button, texts=%q", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: rChip.X + rChip.W/2, Y: rChip.Y + rChip.H/2})
	tt.Frame()
	if sentPrompt != "Run full benchmark suite" {
		t.Fatalf("followup sentPrompt = %q, want %q", sentPrompt, "Run full benchmark suite")
	}

	rTask, ok := tt.Find("Verify math rendering")
	if !ok {
		t.Fatalf("expected task checkbox control, texts=%q", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: rTask.X + 6, Y: rTask.Y + rTask.H/2})
	tt.Frame()
	if taskRow != "m-rich" || taskLine <= 0 || !taskChecked {
		t.Fatalf("expected OnTaskToggle called for m-rich checked=true, got row=%q line=%d checked=%v",
			taskRow, taskLine, taskChecked)
	}
	if !strings.Contains(row.Text.Peek(), "- [x] Verify math rendering") {
		t.Fatalf("expected row text updated with checked task, got:\n%s", row.Text.Peek())
	}
	assertReactiveClean(t, tt)
}

func TestChatCanvasPanelAndSecretRequestCard(t *testing.T) {
	tok := testChatTokens()
	state := NewSessionState("s-canvas", "Canvas & Secret")
	state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, "Ready.", false))

	var gotKey, gotVal, gotScope string
	state.OnSubmitSecret = func(key, value, scope string) {
		gotKey, gotVal, gotScope = key, value, scope
		state.ClearActiveSecret()
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: state})
	}, 960, 620)
	defer tt.Close()
	tt.Frame()
	assertReactiveClean(t, tt)

	state.OpenCanvas("surf-1", "Architecture Board", `root = Card("Board", [Text("Canvas v1")])`)
	tt.Frame()
	if !tt.HasText("Architecture Board") || !tt.HasText("Canvas v1") {
		t.Fatalf("expected Canvas panel rendered, texts=%q", tt.Texts())
	}

	if !state.UpdateCanvas("surf-1", `root = Card("Board", [Text("Canvas v2")])`) {
		t.Fatal("expected UpdateCanvas to match surf-1")
	}
	tt.Frame()
	if !tt.HasText("Canvas v2") {
		t.Fatalf("expected Canvas panel updated in-place to v2, texts=%q", tt.Texts())
	}

	if state.UpdateCanvas("other-surf", `root = Card("Wrong", [Text("Wrong")])`) {
		t.Fatal("expected UpdateCanvas to reject mismatched surface ID")
	}

	rClose, ok := tt.Find(tok.T(i18n.KeyChatCanvasClose))
	if !ok {
		t.Fatalf("expected Close Canvas button")
	}
	tt.ClickAt(ui.Point{X: rClose.X + rClose.W/2, Y: rClose.Y + rClose.H/2})
	tt.Frame()
	if state.CanvasOpen.Peek() {
		t.Fatal("expected Canvas closed after clicking Close button")
	}

	state.SetActiveSecret(&SecretRequest{
		ID:           "sec-1",
		Key:          "OPENAI_API_KEY",
		Title:        "Enter API Token",
		Description:  "Used for remote model requests.",
		DefaultScope: SecretScopeOnce,
	})
	tt.Frame()
	if !tt.HasText("Enter API Token") || !tt.HasText(tok.T(i18n.KeyChatSecretHint)) {
		t.Fatalf("expected SecretRequestCard visible, texts=%q", tt.Texts())
	}

	rScope, ok := tt.Find(tok.T(i18n.KeyChatSecretScopeSession))
	if !ok {
		t.Fatalf("expected session scope button")
	}
	tt.ClickAt(ui.Point{X: rScope.X + rScope.W/2, Y: rScope.Y + rScope.H/2})
	tt.Frame()

	rInput, ok := tt.Find("Secret value OPENAI_API_KEY")
	if !ok {
		t.Fatalf("expected masked secret input")
	}
	tt.ClickAt(ui.Point{X: rInput.X + 10, Y: rInput.Y + rInput.H/2})
	tt.Type("sk-super-secret-value")
	tt.Frame()

	rSubmit, ok := tt.Find(tok.T(i18n.KeyChatSecretSubmit))
	if !ok {
		t.Fatalf("expected secret submit button")
	}
	tt.ClickAt(ui.Point{X: rSubmit.X + rSubmit.W/2, Y: rSubmit.Y + rSubmit.H/2})
	tt.Frame()

	if gotKey != "OPENAI_API_KEY" || gotVal != "sk-super-secret-value" || gotScope != string(SecretScopeSession) {
		t.Fatalf("OnSubmitSecret = (%q, %q, %q), want (OPENAI_API_KEY, sk-super-secret-value, session)",
			gotKey, gotVal, gotScope)
	}
	if state.ActiveSecret.Peek() != nil {
		t.Fatal("expected ActiveSecret cleared after submission")
	}
	for _, r := range state.Rows.Peek() {
		if strings.Contains(r.Text.Peek(), "sk-super-secret-value") {
			t.Fatal("secret value must NEVER be stored in chat transcript rows")
		}
	}
	if strings.Contains(state.Draft.String(), "sk-super-secret-value") {
		t.Fatal("secret value must NEVER leak into composer draft")
	}
	assertReactiveClean(t, tt)
}

func TestOpenUIChatBridgeLightboxCanvasAnnotateAndNotDrawn(t *testing.T) {
	tok := testChatTokens()
	state := NewSessionState("s-bridge", "OpenUI Bridge")
	state.EnableOpenUI = true

	var notDrawnSurface string
	var notDrawnDiags []openui.Diagnostic
	notDrawnCount := 0
	state.OnReportNotDrawn = func(surfaceID string, diagnostics []openui.Diagnostic) {
		notDrawnCount++
		notDrawnSurface = surfaceID
		notDrawnDiags = diagnostics
	}

	ouiSource := strings.Join([]string{
		"```openui",
		`s1 = Svg([Rect(4, 4, 80, 40, 4, "accent")], "0 0 88 48", "Bridge SVG")`,
		`root = Card("Bridge Card", [Text("Bridge Body"), s1])`,
		"```",
	}, "\n")
	state.AppendRow(NewMessageRow("m-oui", "t1", RoleAssistant, ouiSource, false))
	state.AppendRow(NewMessageRow("m-bad", "t1", RoleAssistant, "```openui\nnot valid (\n```", false))

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()
	assertReactiveClean(t, tt)

	if notDrawnCount != 1 || notDrawnSurface != "m-bad:openui:0" || len(notDrawnDiags) == 0 {
		t.Fatalf("expected OnReportNotDrawn once for m-bad:openui:0, got count=%d surface=%q diags=%v",
			notDrawnCount, notDrawnSurface, notDrawnDiags)
	}

	state.StepFontScale(5)
	tt.Frame()
	state.ResetFontScale()
	tt.Frame()
	if notDrawnCount != 1 {
		t.Fatalf("expected OnReportNotDrawn deduplicated across FontScale re-renders, got count=%d", notDrawnCount)
	}

	expandLabel := tok.T(i18n.KeyDeclarativeZoomLightbox)
	rZoom, ok := tt.Find(expandLabel)
	if !ok {
		t.Fatalf("expected OpenUI Svg lightbox button %q, texts=%q", expandLabel, tt.Texts())
	}
	tt.ClickAt(ui.Point{X: rZoom.X + rZoom.W/2, Y: rZoom.Y + rZoom.H/2})
	tt.Frame()
	lb := state.Lightbox.Peek()
	if lb == nil || lb.Source == nil || len(lb.RawPNG) == 0 {
		t.Fatalf("expected OpenUI Svg to open SessionState.Lightbox, got %+v", lb)
	}
	state.CloseLightbox()
	tt.Frame()

	openCanvasLabel := tok.T(i18n.KeyChatCanvasOpen)
	rCanvas, ok := tt.Find(openCanvasLabel)
	if !ok {
		t.Fatalf("expected Open Canvas toolbar button %q, texts=%q", openCanvasLabel, tt.Texts())
	}
	tt.ClickAt(ui.Point{X: rCanvas.X + rCanvas.W/2, Y: rCanvas.Y + rCanvas.H/2})
	tt.Frame()
	if !state.CanvasOpen.Peek() || state.CanvasSurfaceID.Peek() != "m-oui:openui:0" {
		t.Fatalf("expected Open Canvas opened for m-oui:openui:0, open=%v sid=%q",
			state.CanvasOpen.Peek(), state.CanvasSurfaceID.Peek())
	}
	if !strings.Contains(state.CanvasSource.Peek(), "Bridge Card") {
		t.Fatalf("expected CanvasSource populated, got %q", state.CanvasSource.Peek())
	}
	state.CloseCanvas()
	tt.Frame()

	annotateLabel := tok.T(i18n.KeyChatOpenuiQuoteAnnotate)
	rAnn, ok := tt.Find(annotateLabel)
	if !ok {
		t.Fatalf("expected Quote & annotate button %q, texts=%q", annotateLabel, tt.Texts())
	}
	tt.ClickAt(ui.Point{X: rAnn.X + rAnn.W/2, Y: rAnn.Y + rAnn.H/2})
	tt.Frame()

	rNote, ok := tt.Find("Annotate note")
	if !ok {
		t.Fatalf("expected Annotate note input inside popover, texts=%q", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: rNote.X + 10, Y: rNote.Y + rNote.H/2})
	tt.Type("Please double check")
	tt.Frame()
	tt.ClickAt(ui.Point{X: rNote.X + 40, Y: rNote.Y + rNote.H + 14})
	tt.Frame()
	if got := state.Draft.String(); !strings.Contains(got, "m-oui:openui:0") || !strings.Contains(got, "Please double check") {
		t.Fatalf("expected default OnQuoteAnnotate to append structured quote+note into Draft, got %q", got)
	}

	var gotAnchor, gotSnippet, gotNote string
	state.OnQuoteAnnotate = func(anchor, snippet, note string) {
		gotAnchor, gotSnippet, gotNote = anchor, snippet, note
	}
	openUIQuoteAnnotateHandler(state)("m-oui:openui:0", "Card", "Check this chart")
	if gotAnchor != "m-oui:openui:0" || gotSnippet != "Card" || gotNote != "Check this chart" {
		t.Fatalf("custom OnQuoteAnnotate = (%q, %q, %q)", gotAnchor, gotSnippet, gotNote)
	}
	assertReactiveClean(t, tt)
}

func TestSyncCanvasPreservesRuntimeAndResetsOnDifferentID(t *testing.T) {
	tok := testChatTokens()
	state := NewSessionState("s-sync", "Sync Canvas")
	state.EnableOpenUI = true
	var toolCalls atomic.Int32
	state.OpenUIToolHandler = func(_ context.Context, _ string, _ map[string]any) (any, error) {
		n := toolCalls.Add(1)
		return map[string]any{"status": "live", "updated_at": "12:00:00", "val": n}, nil
	}
	hostPaused := ui.NewSignal(false)
	policySig := ui.NewSignal(openui.DefaultLivePolicy())
	state.OpenUIHostPaused = hostPaused
	state.OpenUILivePolicy = policySig

	srcV1 := strings.Join([]string{
		`$tab = "overview"`,
		`q = Query("stream.parse", {id: "run-1"}, {val: 0}, 2)`,
		`btn = Button("Switch Logs", @Set($tab, "logs"))`,
		`root = Card("Monitor", [Text("Rev 1"), Text("Tab: " + $tab), Text("Live: " + q.val), btn])`,
	}, "\n")
	srcV2 := strings.Join([]string{
		`$tab = "overview"`,
		`q = Query("stream.parse", {id: "run-1"}, {val: 0}, 2)`,
		`btn = Button("Switch Logs", @Set($tab, "logs"))`,
		`root = Card("Monitor", [Text("Rev 2"), Text("Tab: " + $tab), Text("Live: " + q.val), btn])`,
	}, "\n")
	srcOther := strings.Join([]string{
		`$tab = "overview"`,
		`root = Card("Other", [Text("Other Canvas"), Text("Tab: " + $tab)])`,
	}, "\n")

	state.SyncCanvas(bothome.CanvasRecord{
		ID:           "canvas-1",
		Title:        "Train Monitor",
		Revision:     1,
		OpenUISource: srcV1,
	}, true)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: state})
	}, 960, 620)
	defer tt.Close()
	tt.Frame()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if toolCalls.Load() >= 1 && tt.HasText("Live: 1") {
			break
		}
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	if !tt.HasText("Rev 1") || !tt.HasText("Tab: overview") || !tt.HasText("v1") || !tt.HasText("Live: 1") {
		t.Fatalf("expected Canvas v1 with live query rendered, texts=%q", tt.Texts())
	}

	rt1 := state.canvasRuntime("canvas-1")
	if err := tt.Click("Switch Logs"); err != nil {
		t.Fatalf("click Switch Logs: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Tab: logs") {
		t.Fatalf("expected $tab updated to logs, texts=%q", tt.Texts())
	}

	state.SyncCanvas(bothome.CanvasRecord{
		ID:           "canvas-1",
		Title:        "Train Monitor",
		Revision:     2,
		OpenUISource: srcV2,
		History:      []bothome.CanvasSnapshot{{Revision: 1, OpenUISource: srcV1}},
	}, true)
	tt.Frame()

	if gotRT := state.canvasRuntime("canvas-1"); gotRT != rt1 {
		t.Fatal("SyncCanvas on same CanvasID must reuse the exact same *openui.Runtime")
	}
	if !tt.HasText("Rev 2") || !tt.HasText("Tab: logs") || !tt.HasText("v2") {
		t.Fatalf("expected patched v2 preserving $tab=logs, texts=%q", tt.Texts())
	}
	if !state.CanvasCanUndo.Peek() {
		t.Fatal("expected CanvasCanUndo true when History is non-empty")
	}

	hostPaused.Set(true)
	tt.Frame()
	if tt.Timers() != 0 {
		t.Fatalf("expected 0 live timers when OpenUIHostPaused=true, got %d", tt.Timers())
	}
	hostPaused.Set(false)
	tt.Frame()

	state.SyncCanvas(bothome.CanvasRecord{
		ID:           "canvas-2",
		Title:        "Other Board",
		Revision:     1,
		OpenUISource: srcOther,
	}, true)
	tt.Frame()

	rt2 := state.canvasRuntime("canvas-2")
	if rt2 == rt1 {
		t.Fatal("SyncCanvas with a different CanvasID must create a fresh *openui.Runtime")
	}
	if !tt.HasText("Other Canvas") || !tt.HasText("Tab: overview") {
		t.Fatalf("expected fresh Canvas state after switching CanvasID, texts=%q", tt.Texts())
	}
	if state.CanvasCanUndo.Peek() {
		t.Fatal("expected CanvasCanUndo false for canvas-2 with empty History")
	}

	regState := NewSessionState("s-reg", "Regular")
	regState.EnableOpenUI = false
	regState.OpenUIToolHandler = state.OpenUIToolHandler
	if regState.activeOpenUIToolHandler() != nil {
		t.Fatal("regular Chat (EnableOpenUI=false) must never expose OpenUIToolHandler")
	}
	assertReactiveClean(t, tt)
}

func TestCanvasHeaderActionsSwitcherAndQuoteAnnotateFormat(t *testing.T) {
	tok := testChatTokens()
	state := NewSessionState("s-hdr", "Canvas Header")
	state.EnableOpenUI = true

	var (
		persistSurface, persistTitle, persistSrc string
		undoID                                   string
		pinCanvasID, pinBoardID, pinTitle        string
		pinSource                                string
		saveCanvasID, saveTitle, saveSource      string
		fromWarehouseCalls                       int
		selectedCanvasID                         string
	)
	state.OnCanvasPersistOpen = func(surfaceID, title, src string) {
		persistSurface, persistTitle, persistSrc = surfaceID, title, src
	}
	state.OnCanvasUndo = func(canvasID string) {
		undoID = canvasID
	}
	state.OnCanvasPinToBoard = func(canvasID, boardID, title, src string) {
		pinCanvasID, pinBoardID, pinTitle, pinSource = canvasID, boardID, title, src
	}
	state.OnCanvasSaveWarehouse = func(canvasID, title, src string) {
		saveCanvasID, saveTitle, saveSource = canvasID, title, src
	}
	state.OnCanvasFromWarehouse = func() {
		fromWarehouseCalls++
	}
	state.OnCanvasSelect = func(canvasID string) {
		selectedCanvasID = canvasID
	}

	inlineMsg := "```openui\nroot = Card(\"Inline\", [Text(\"Hello Inline\")])\n```"
	state.AppendRow(NewMessageRow("m-inline", "t1", RoleAssistant, inlineMsg, false))

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: state})
	}, 960, 620)
	defer tt.Close()
	tt.Frame()

	rOpen, ok := tt.Find(tok.T(i18n.KeyChatCanvasOpen))
	if !ok {
		t.Fatalf("expected inline Open Canvas button, texts=%q", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: rOpen.X + rOpen.W/2, Y: rOpen.Y + rOpen.H/2})
	tt.Frame()
	if !state.CanvasOpen.Peek() || persistSurface != "m-inline:openui:0" || persistTitle == "" || !strings.Contains(persistSrc, "Inline") {
		t.Fatalf("OnCanvasPersistOpen mismatch: open=%v surf=%q title=%q src=%q",
			state.CanvasOpen.Peek(), persistSurface, persistTitle, persistSrc)
	}

	canvasSrc := `root = Card("Monitor", [Text("Loss 0.25")])`
	state.SyncCanvas(bothome.CanvasRecord{
		ID:           "canvas-42",
		Title:        "Train Monitor",
		Revision:     3,
		OpenUISource: canvasSrc,
		History:      []bothome.CanvasSnapshot{{Revision: 2, OpenUISource: canvasSrc}},
	}, true)
	state.SetCanvasList([]bothome.CanvasSummary{
		{ID: "canvas-42", Title: "Train Monitor", Revision: 3, CanUndo: true},
		{ID: "canvas-99", Title: "Log Watch", Revision: 1},
	})
	tt.Frame()

	if !tt.HasText("v3") {
		t.Fatalf("expected revision badge v3, texts=%q", tt.Texts())
	}

	clickBtn := func(label string) {
		t.Helper()
		r, found := tt.Find(label)
		if !found {
			t.Fatalf("button %q not found, texts=%q", label, tt.Texts())
		}
		tt.ClickAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
		tt.Frame()
	}

	clickBtn(tok.T(i18n.KeyChatCanvasUndo))
	if undoID != "canvas-42" {
		t.Fatalf("OnCanvasUndo got %q, want canvas-42", undoID)
	}

	clickBtn(tok.T(i18n.KeyChatCanvasPinToBoard))
	if pinCanvasID != "canvas-42" || pinBoardID != "" || pinTitle != "Train Monitor" || pinSource != canvasSrc {
		t.Fatalf("PinToBoard mismatch: (%q, %q, %q, %q)", pinCanvasID, pinBoardID, pinTitle, pinSource)
	}

	state.SyncCanvas(bothome.CanvasRecord{
		ID:           "canvas-42",
		Title:        "Train Monitor",
		Revision:     4,
		BoardID:      "board-7",
		OpenUISource: canvasSrc,
		History:      []bothome.CanvasSnapshot{{Revision: 3, OpenUISource: canvasSrc}},
	}, true)
	tt.Frame()

	if _, stillPin := tt.Find(tok.T(i18n.KeyChatCanvasPinToBoard)); stillPin {
		t.Fatal("expected Pin to Board replaced by Update Board when CanvasBoardID is set")
	}
	clickBtn(tok.T(i18n.KeyChatCanvasUpdateBoard))
	if pinCanvasID != "canvas-42" || pinBoardID != "board-7" {
		t.Fatalf("UpdateBoard mismatch: (%q, %q)", pinCanvasID, pinBoardID)
	}

	clickBtn(tok.T(i18n.KeyChatCanvasSaveWarehouse))
	if saveCanvasID != "canvas-42" || saveTitle != "Train Monitor" || saveSource != canvasSrc {
		t.Fatalf("SaveWarehouse mismatch: (%q, %q, %q)", saveCanvasID, saveTitle, saveSource)
	}

	clickBtn(tok.T(i18n.KeyChatCanvasFromWarehouse))
	if fromWarehouseCalls != 1 {
		t.Fatalf("FromWarehouse calls = %d, want 1", fromWarehouseCalls)
	}

	clickBtn(tok.T(i18n.KeyChatCanvasSwitch))
	clickBtn("Log Watch")
	if selectedCanvasID != "canvas-99" {
		t.Fatalf("OnCanvasSelect got %q, want canvas-99", selectedCanvasID)
	}

	state.Draft.Set("")
	state.Clear()
	tt.Frame()

	clickBtn(tok.T(i18n.KeyChatOpenuiQuoteAnnotate))
	rNote, ok := tt.Find("Annotate note")
	if !ok {
		t.Fatalf("expected Annotate note input inside Canvas popover, texts=%q", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: rNote.X + 10, Y: rNote.Y + rNote.H/2})
	tt.Type("Add learning rate curve")
	tt.Frame()
	tt.ClickAt(ui.Point{X: rNote.X + 40, Y: rNote.Y + rNote.H + 14})
	tt.Frame()

	gotDraft := state.Draft.String()
	if !strings.Contains(gotDraft, "[canvas:canvas-42 rev=4]") || !strings.Contains(gotDraft, "Add learning rate curve") {
		t.Fatalf("expected Canvas quote annotate format [canvas:canvas-42 rev=4], got %q", gotDraft)
	}
	assertReactiveClean(t, tt)
}

func TestSplitOpenUIPatchFenceAndSingleFireDeduplication(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		wantKinds  []BodySegmentKind
		wantTarget string
		wantText   string
		wantClosed bool
	}{
		{
			name:       "patch-with-target",
			raw:        "Applying update:\n```openui-patch target=canvas-1\nroot = Text(\"v2\")\n```\nDone.",
			wantKinds:  []BodySegmentKind{BodySegmentMarkdown, BodySegmentOpenUIPatch, BodySegmentMarkdown},
			wantTarget: "canvas-1",
			wantText:   `root = Text("v2")`,
			wantClosed: true,
		},
		{
			name:       "patch-without-target",
			raw:        "```openui-patch\nchart = Text(\"next\")\n```",
			wantKinds:  []BodySegmentKind{BodySegmentOpenUIPatch},
			wantTarget: "",
			wantText:   `chart = Text("next")`,
			wantClosed: true,
		},
		{
			name:       "patch-quoted-target-nested-fence",
			raw:        "```openui-patch target=\"canvas-2\"\nroot = Markdown(\"```go\nfmt.Println(1)\n```\")\n```",
			wantKinds:  []BodySegmentKind{BodySegmentOpenUIPatch},
			wantTarget: "canvas-2",
			wantText:   "root = Markdown(\"```go\nfmt.Println(1)\n```\")",
			wantClosed: true,
		},
		{
			name:       "unclosed-aborted-patch-eof",
			raw:        "```openui-patch target=canvas-1\ntitle = Text(\"halfway\")\n",
			wantKinds:  []BodySegmentKind{BodySegmentOpenUIPatch},
			wantTarget: "canvas-1",
			wantText:   `title = Text("halfway")`,
			wantClosed: false,
		},
		{
			name:       "unclosed-four-backtick-patch-with-three-backticks",
			raw:        "````openui-patch target=canvas-1\nroot = Text(\"v2\")\n```",
			wantKinds:  []BodySegmentKind{BodySegmentOpenUIPatch},
			wantTarget: "canvas-1",
			wantText:   "root = Text(\"v2\")\n```",
			wantClosed: false,
		},
		{
			name:      "four-backtick-markdown-hides-patch-example",
			raw:       "````markdown\n```openui-patch target=canvas-1\nroot = Text(\"doc\")\n```\n````",
			wantKinds: []BodySegmentKind{BodySegmentMarkdown},
		},
		{
			name:      "openui-js-remains-markdown",
			raw:       "```openui-js\nconst a = 1\n```",
			wantKinds: []BodySegmentKind{BodySegmentMarkdown},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			segs := SplitOpenUISegments(tc.raw)
			if len(segs) != len(tc.wantKinds) {
				t.Fatalf("segment count got %d want %d: %+v", len(segs), len(tc.wantKinds), segs)
			}
			for i, wantKind := range tc.wantKinds {
				if segs[i].Kind != wantKind {
					t.Fatalf("seg[%d].Kind got %v want %v", i, segs[i].Kind, wantKind)
				}
				if wantKind == BodySegmentOpenUIPatch {
					if segs[i].TargetID != tc.wantTarget {
						t.Fatalf("seg[%d].TargetID got %q want %q", i, segs[i].TargetID, tc.wantTarget)
					}
					if segs[i].Text != tc.wantText {
						t.Fatalf("seg[%d].Text got %q want %q", i, segs[i].Text, tc.wantText)
					}
					if segs[i].Closed != tc.wantClosed {
						t.Fatalf("seg[%d].Closed got %v want %v", i, segs[i].Closed, tc.wantClosed)
					}
				}
			}
		})
	}

	tok := testChatTokens()
	state := NewSessionState("s-patch", "Patch Fence")
	state.EnableOpenUI = true
	state.SyncCanvas(bothome.CanvasRecord{
		ID:           "canvas-1",
		Title:        "Persisted Canvas",
		Revision:     5,
		OpenUISource: `root = Text("Persisted v5")`,
	}, true)

	var (
		patchCalls int
		lastTarget string
		lastPatch  string
	)
	state.OnOpenUIPatchFence = func(targetID, patchSource string) {
		patchCalls++
		lastTarget = targetID
		lastPatch = patchSource
		state.SyncCanvas(bothome.CanvasRecord{
			ID:           targetID,
			Title:        "Patched Canvas",
			Revision:     int64(5 + patchCalls),
			OpenUISource: patchSource,
		}, true)
	}

	histPatch := "```openui-patch target=canvas-1\nroot = Text(\"Historical stale patch\")\n```"
	state.AppendRow(NewMessageRow("m-patch-hist", "t0", RoleAssistant, histPatch, false))

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: state})
	}, 960, 620)
	defer tt.Close()
	tt.Frame()

	if patchCalls != 0 {
		t.Fatalf("historical completed row must NEVER auto-fire OnOpenUIPatchFence on mount, got %d calls", patchCalls)
	}
	if !tt.HasText("Persisted v5") || !tt.HasText("Historical stale patch") {
		t.Fatalf("expected persisted Canvas intact and historical patch card rendered, texts=%q", tt.Texts())
	}

	abortedPatch := "```openui-patch target=canvas-1\ntitle = Text(\"halfway\")\n"
	abortedRow := NewMessageRow("m-patch-abort", "t1", RoleAssistant, abortedPatch, true)
	state.AppendRow(abortedRow)
	tt.Frame()
	abortedRow.MarkDone()
	tt.Frame()
	if patchCalls != 0 {
		t.Fatalf("unclosed/aborted openui-patch fence must NEVER fire OnOpenUIPatchFence, got %d calls", patchCalls)
	}
	if !tt.HasText("Persisted v5") {
		t.Fatalf("aborted patch must not clobber Canvas, texts=%q", tt.Texts())
	}

	streamPatch := "```openui-patch target=canvas-2\nroot = Text(\"Patched stream\")\n```"
	streamRow := NewMessageRow("m-patch-live", "t2", RoleAssistant, streamPatch, true)
	state.AppendRow(streamRow)
	tt.Frame()
	if patchCalls != 0 {
		t.Fatalf("expected streaming openui-patch fence not fired before completion, got %d", patchCalls)
	}

	streamRow.MarkDone()
	tt.Frame()
	if patchCalls != 1 || lastTarget != "canvas-2" || lastPatch != `root = Text("Patched stream")` {
		t.Fatalf("live stream completion patch fire = (calls=%d target=%q patch=%q)", patchCalls, lastTarget, lastPatch)
	}
	if !tt.HasText("Patched stream") {
		t.Fatalf("expected synced canvas rendered, texts=%q", tt.Texts())
	}

	state.StepFontScale(5)
	tt.Frame()
	state.ResetFontScale()
	tt.Frame()
	if patchCalls != 1 {
		t.Fatalf("expected live patch fence deduplicated across re-renders, got %d", patchCalls)
	}
	assertReactiveClean(t, tt)

	ttReload := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: state})
	}, 960, 620)
	defer ttReload.Close()
	ttReload.Frame()
	if patchCalls != 1 {
		t.Fatalf("remounting ChatView must NEVER re-fire previously applied or historical patches, got %d", patchCalls)
	}
	assertReactiveClean(t, ttReload)
}

func TestMarkdownAuditRegressions(t *testing.T) {
	tok := testChatTokens()

	t.Run("streaming-openui-source-close-and-persisted-state", func(t *testing.T) {
		state := NewSessionState("s-stream-oui", "Stream OUI")
		part1 := strings.Join([]string{
			"```openui",
			`c1 = Collapsible("Details", [Text("item 1")], false)`,
			`t1 = Tabs([TabItem("a", "Tab A", [Text("Body A")]), TabItem("b", "Tab B", [Text("Body B")])])`,
			`root = Stack([c1, t1])`,
		}, "\n")
		row := NewMessageRow("m1", "t1", RoleAssistant, part1, true)
		state.AppendRow(row)

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state})
		}, 960, 720)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Details"); err != nil {
			t.Fatalf("click Details: %v", err)
		}
		if err := tt.Click("Tab Tab B"); err != nil {
			t.Fatalf("click Tab B: %v", err)
		}
		tt.Frame()

		row.AppendText("\ns = Svg([Rect(0, 0, 100, 50)], \"0 0 100 50\", \"MyDiagram\")\nroot = Stack([c1, t1, s])\n```\nTrailing prose...")
		tt.Frame()
		tt.Advance(60 * time.Millisecond)
		tt.Frame()

		if !tt.HasText("item 1") || !tt.HasText("Body B") || tt.HasText("Body A") {
			t.Fatalf("streaming chunk reset Collapsible/Tabs state: texts=%v", tt.Texts())
		}
		if !tt.HasText("MyDiagram") || tt.HasText(tok.T(i18n.KeyChatOpenuiStreaming)) {
			t.Fatalf("closed OpenUI fence remained locked in streaming mode: texts=%v", tt.Texts())
		}
		openLabel := tok.T(i18n.KeyChatCanvasOpen)
		rBtn, ok := tt.Find(openLabel)
		if !ok {
			t.Fatalf("expected Open Canvas button %q", openLabel)
		}
		tt.ClickAt(ui.Point{X: rBtn.X + rBtn.W/2, Y: rBtn.Y + rBtn.H/2})
		tt.Frame()
		if !strings.Contains(state.CanvasSource.Peek(), "MyDiagram") {
			t.Fatalf("CanvasSource frozen at stale chunk: %q", state.CanvasSource.Peek())
		}
		assertReactiveClean(t, tt)
	})

	t.Run("find-decoupled-from-openui-and-preserves-tables-math-links-utf8", func(t *testing.T) {
		state := NewSessionState("s-find-oui", "Find OUI")
		src := strings.Join([]string{
			"K中foo bar",
			"| Formula | Note | Link |",
			"| --- | --- | --- |",
			"| $x^2$ energy | plain energy | [Open](https://example.com) |",
			"```openui",
			`root = Table([Col("Name", ["Alpha", "Beta", "Gamma"])], true)`,
			"```",
		}, "\n")
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, src, false))

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state})
		}, 960, 720)
		defer tt.Close()
		tt.Frame()

		if err := tt.Focus("Search table"); err != nil {
			t.Fatalf("focus Search table: %v", err)
		}
		tt.Type("Gamma")
		tt.Frame()

		state.Find.Open.Set(true)
		state.Find.Query.Set("energy")
		tt.Frame()
		if tt.HasText("Beta") {
			t.Fatalf("Ctrl+F wiped OpenUI Table search filter")
		}
		for _, txt := range tt.Texts() {
			if strings.Contains(txt, "<mark>") || strings.Contains(txt, "</mark>") {
				t.Fatalf("leaked literal <mark> tag in table math cell: %q", txt)
			}
		}

		state.Find.Query.Set("-")
		tt.Frame()
		for _, txt := range tt.Texts() {
			if strings.Contains(txt, "| Formula |") {
				t.Fatalf("searching '-' destroyed Markdown table: %q", txt)
			}
		}

		state.Find.Query.Set("foo")
		tt.Frame()
		if !tt.HasText("K中foo bar") {
			t.Fatalf("UTF-8 case-folding corrupted text: %v", tt.Texts())
		}
		assertReactiveClean(t, tt)
	})

	t.Run("table-links-clickable-and-task-line-offsets", func(t *testing.T) {
		var opened string
		opts, _ := BuildChatMarkdownOptions(tok, DefaultFontScale, nil, nil)
		opts.OnLink = func(dest string) { opened = dest }
		ttLink := ui.NewTester(func() {
			markdown.View("| Col | Link |\n| --- | --- |\n| $x^2$ | [Docs](https://example.com) |", opts)
		}, 600, 260)
		ttLink.Frame()
		rLink, ok := ttLink.Find("Docs")
		if !ok {
			t.Fatalf("expected Docs link in table cell")
		}
		ttLink.ClickAt(ui.Point{X: rLink.X + rLink.W/2, Y: rLink.Y + rLink.H/2})
		ttLink.Frame()
		ttLink.Close()
		if opened != "https://example.com" {
			t.Fatalf("table link click got %q, want https://example.com", opened)
		}

		state := NewSessionState("s-task-off", "Task Offsets")
		src := strings.Join([]string{
			"- [ ] First",
			"```openui",
			`root = Text("card")`,
			"```",
			"- [ ] Second",
			"> [!NOTE]",
			"> - [ ] InAlert",
		}, "\n")
		row := NewMessageRow("m1", "t1", RoleAssistant, src, false)
		state.AppendRow(row)
		var toggled []int
		actions := &CallbackActions{
			OnTaskToggle: func(_ string, line int, _ bool) { toggled = append(toggled, line) },
		}
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state, Actions: actions})
		}, 960, 720)
		defer tt.Close()
		tt.Frame()

		if r, ok := tt.Find("Second"); ok {
			tt.ClickAt(ui.Point{X: r.X + 6, Y: r.Y + r.H/2})
			tt.Frame()
		}
		if r, ok := tt.Find("InAlert"); ok {
			tt.ClickAt(ui.Point{X: r.X + 6, Y: r.Y + r.H/2})
			tt.Frame()
		}
		if len(toggled) != 2 || toggled[0] != 5 || toggled[1] != 7 {
			t.Fatalf("expected task lines [5, 7], got %v\ntext:\n%s", toggled, row.Text.Peek())
		}
		assertReactiveClean(t, tt)
	})

	t.Run("lightbox-wheel-zoom-and-oversized-image-delivery-and-canvas-narrow-error", func(t *testing.T) {
		state := NewSessionState("s-lb-wheel", "Lightbox")
		bmp := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 300, 200)))
		state.OpenLightbox(&LightboxImage{Title: "small.png", Source: bmp, NaturalW: 300, NaturalH: 200})
		ttLB := ui.NewTester(func() {
			RenderImageLightbox(tok, state)
		}, 960, 720)
		ttLB.Frame()
		pt := ui.Point{X: 480, Y: 360}
		ttLB.Wheel(pt, 0, -120, false, 0)
		ttLB.Frame()
		z1 := state.LightboxZoom.Peek()
		ttLB.Wheel(pt, 0, -120, false, 0)
		ttLB.Frame()
		z2 := state.LightboxZoom.Peek()
		ttLB.Wheel(pt, 0, 120, false, 0)
		ttLB.Frame()
		z3 := state.LightboxZoom.Peek()
		ttLB.Close()
		if !(z1 > 1.0 && z2 > z1 && z3 < z2) {
			t.Fatalf("lightbox mouse wheel zoom trapped: z1=%.2f z2=%.2f z3=%.2f", z1, z2, z3)
		}

		_, lru := BuildChatMarkdownOptions(tok, DefaultFontScale, nil, nil)
		lru.SetMaxBytes(1024)
		var delivered ui.ImageSource
		_, unsub := lru.subscribeOrGet("mem://big.png", func(src ui.ImageSource) { delivered = src })
		defer unsub()
		big := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 64, 64)))
		lru.Put("mem://big.png", big)
		if delivered != big {
			t.Fatalf("oversized image was not delivered to subscriber")
		}

		cState := NewSessionState("s-narrow", "Narrow")
		var reported string
		cState.OnReportNotDrawn = func(surfaceID string, _ []openui.Diagnostic) { reported = surfaceID }
		cState.OpenCanvas("c1", "Broken", "x = UnknownComp(123)")
		cState.CanvasWidth.Set(700)
		ttC := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: cState})
		}, 500, 600)
		ttC.Frame()
		if reported != "canvas:c1" || ttC.HasText("x = UnknownComp(123)") {
			t.Fatalf("Canvas invalid OpenUI failed OnReportNotDrawn=%q or leaked source: texts=%v", reported, ttC.Texts())
		}
		rClose, ok := ttC.Find(tok.T(i18n.KeyChatCanvasClose))
		if !ok || rClose.X+rClose.W > 500 {
			t.Fatalf("narrow Canvas clipped Close button: ok=%v rect=%+v", ok, rClose)
		}
		ttC.Close()
	})
}

func TestCycle2MarkdownImageLRULightboxFindCodeWrapAndCanvasHeader(t *testing.T) {
	tok := testChatTokens()

	t.Run("canvas-markdown-keeps-shared-lru-bound-to-chat-opts", func(t *testing.T) {
		state := NewSessionState("s-canvas-lru", "Canvas LRU")
		opts, lru := BuildChatMarkdownOptions(tok, DefaultFontScale, nil, nil)
		BindChatMarkdownLightbox(opts, state)

		bmp1 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
		bmp2 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
		lru.SetMaxBytes(1024)
		lru.Put("img1.png", bmp1)

		state.OpenCanvas("c1", "Doc", "# Plain Markdown Heading\n\nJust markdown.")
		ttC := ui.NewTester(func() {
			RenderCanvasPanel(tok, state, nil)
		}, 500, 400)
		ttC.Frame()
		ttC.Close()

		evicted := lru.Put("img2.png", bmp2)
		if len(evicted) != 1 || evicted[0] != "img1.png" {
			t.Fatalf("expected img1.png evicted, got %v", evicted)
		}
		called := make(chan string, 1)
		opts.Block = nil
		opts.LoadImage = func(u string) (ui.ImageSource, error) {
			select {
			case called <- u:
			default:
			}
			return bmp1, nil
		}
		tt := ui.NewTester(func() {
			markdown.View("![one](img1.png)", opts)
		}, 400, 300)
		tt.Frame()
		select {
		case <-called:
		case <-time.After(time.Second):
			tt.Close()
			t.Fatalf("evicted img1.png leaked in main chat opts after Canvas Markdown opened")
		}
		tt.Close()
	})

	t.Run("oversized-image-cached-bounded-and-cleared", func(t *testing.T) {
		opts, lru := BuildChatMarkdownOptions(tok, DefaultFontScale, nil, nil)
		lru.SetMaxBytes(1024)
		big1 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 64, 64)))
		big2 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 64, 64)))
		big3 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 64, 64)))
		lru.Put("mem://huge1.png", big1)
		if lru.Get("mem://huge1.png") != big1 {
			t.Fatalf("oversized image must be retrievable via Get without re-decoding")
		}
		lru.Put("mem://huge2.png", big2)
		evicted := lru.Put("mem://huge3.png", big3)
		if len(evicted) != 1 || evicted[0] != "mem://huge1.png" {
			t.Fatalf("expected oldest oversized image evicted, got %v", evicted)
		}
		lru.Clear()
		if lru.Get("mem://huge3.png") != nil || lru.Len() != 0 {
			t.Fatalf("oversized image remained after Clear: len=%d", lru.Len())
		}
		called := make(chan string, 1)
		opts.Block = nil
		opts.LoadImage = func(u string) (ui.ImageSource, error) {
			select {
			case called <- u:
			default:
			}
			return big3, nil
		}
		tt := ui.NewTester(func() {
			markdown.View("![huge](mem://huge3.png)", opts)
		}, 400, 300)
		tt.Frame()
		select {
		case <-called:
		case <-time.After(time.Second):
			tt.Close()
			t.Fatalf("oversized image leaked in markdown.Options after Clear()")
		}
		tt.Close()
	})

	t.Run("lightbox-gallery-preload-guards-against-stale-gallery", func(t *testing.T) {
		state := NewSessionState("s-gal", "Gallery")
		gateA2 := make(chan struct{})
		bmpA1 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 20, 20)))
		bmpA2 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 22, 22)))
		bmpB1 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 30, 30)))
		bmpB2 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 32, 32)))
		loader := func(u string) (ui.ImageSource, error) {
			switch u {
			case "a1.png":
				return bmpA1, nil
			case "a2.png":
				<-gateA2
				return bmpA2, nil
			case "b1.png":
				return bmpB1, nil
			case "b2.png":
				return bmpB2, nil
			}
			return nil, context.Canceled
		}
		state.AppendRow(NewMessageRow("mA", "t1", RoleAssistant, "![A1](a1.png)\n![A2](a2.png)", false))
		state.AppendRow(NewMessageRow("mB", "t2", RoleAssistant, "![B1](b1.png)\n![B2](b2.png)", false))
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state, LoadImage: loader})
		}, 900, 700)
		defer tt.Close()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if _, ok := tt.Find("View image: A1"); ok {
				if _, ok2 := tt.Find("View image: B1"); ok2 {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := tt.Click("View image: A1"); err != nil {
			t.Fatalf("click A1: %v", err)
		}
		tt.Frame()
		state.CloseLightbox()
		tt.Frame()
		if err := tt.Click("View image: B1"); err != nil {
			t.Fatalf("click B1: %v", err)
		}
		tt.Frame()
		state.StepLightboxGallery(1)
		tt.Frame()
		close(gateA2)
		for range 8 {
			time.Sleep(15 * time.Millisecond)
			tt.Frame()
		}
		if got := state.Lightbox.Peek(); got == nil || got.Title != "B2" {
			t.Fatalf("stale A2 preload overwrote active Lightbox: got %+v, want B2", got)
		}
		if gal := state.Gallery.Peek(); len(gal) != 2 || gal[1].Title != "B2" {
			t.Fatalf("stale A2 preload overwrote active Gallery[1]: got %+v", gal)
		}
	})

	t.Run("find-marks-preserves-backslash-escapes-and-prose-angle-brackets", func(t *testing.T) {
		src := strings.Join([]string{
			"Compare: if a < b and c > d then ok",
			"| Expr | Val |",
			"| --- | --- |",
			`| a \| b | 1 |`,
			`Tag: <span class="x">and</span> <https://example.com/and>`,
		}, "\n")
		markedAnd := injectFindMarks(src, "and")
		if !strings.Contains(markedAnd, "a < b <mark>and</mark> c > d") {
			t.Fatalf("plain prose between < and > was skipped: %s", markedAnd)
		}
		if !strings.Contains(markedAnd, `<span class="x"><mark>and</mark></span>`) {
			t.Fatalf("HTML tag attributes or body mishandled: %s", markedAnd)
		}
		if !strings.Contains(markedAnd, `<https://example.com/and>`) {
			t.Fatalf("autolink was corrupted: %s", markedAnd)
		}
		markedSlash := injectFindMarks(src, `\`)
		if !strings.Contains(markedSlash, `| a \| b | 1 |`) {
			t.Fatalf("escaped pipe table cell was corrupted by backslash search: %s", markedSlash)
		}
		escMath := injectFindMarks(`Cost \$100 and foo`, "foo")
		if !strings.Contains(escMath, `\$100 and <mark>foo</mark>`) {
			t.Fatalf("escaped dollar triggered fake math skipping: %s", escMath)
		}
	})

	t.Run("code-wrap-key-uses-markdown-base-line-after-openui", func(t *testing.T) {
		state := NewSessionState("s-code-wrap", "Code Wrap")
		src := strings.Join([]string{
			"```go",
			"fmt.Println(1)",
			"```",
			"```openui",
			`root = Text("card")`,
			"```",
			"```go file=second.go",
			"fmt.Println(2)",
			"```",
		}, "\n")
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, src, false))
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state})
		}, 800, 600)
		defer tt.Close()
		tt.Frame()
		rWrap1, ok := tt.Find("Toggle line wrap")
		if !ok {
			t.Fatal("missing Toggle line wrap button")
		}
		rSecond, ok2 := tt.Find("second.go")
		if !ok2 {
			t.Fatal("missing second.go code block header")
		}
		tt.ClickAt(ui.Point{X: rWrap1.X + rWrap1.W/2, Y: rWrap1.Y + rWrap1.H/2})
		tt.Frame()
		sig1 := state.CodeWrapSignal("m1:code:1:go")
		sig7 := state.CodeWrapSignal("m1:code:7:go")
		if !sig1.Peek() || sig7.Peek() {
			t.Fatalf("after clicking block 1: sig1=%v sig7=%v, want true/false", sig1.Peek(), sig7.Peek())
		}
		tt.ClickAt(ui.Point{X: rWrap1.X + rWrap1.W/2, Y: rSecond.Y + rSecond.H/2})
		tt.Frame()
		if !sig1.Peek() || !sig7.Peek() {
			t.Fatalf("after clicking block 2: sig1=%v sig7=%v, want true/true", sig1.Peek(), sig7.Peek())
		}
	})

	t.Run("narrow-420px-multi-button-canvas-header-keeps-close-visible", func(t *testing.T) {
		state := NewSessionState("s-canvas-narrow", "Canvas Narrow")
		state.CanvasWidth.Set(420)
		state.OpenCanvas("c1", "Very Long Dashboard Title That Should Truncate", "# Report")
		state.CanvasID.Set("c1")
		state.CanvasRevision.Set(12)
		state.CanvasCanUndo.Set(true)
		state.SetCanvasList([]bothome.CanvasSummary{
			{ID: "c1", Title: "Report", Revision: 12},
			{ID: "c2", Title: "Other", Revision: 1},
		})
		state.OnCanvasUndo = func(string) {}
		state.OnCanvasPinToBoard = func(string, string, string, string) {}
		state.OnCanvasSaveWarehouse = func(string, string, string) {}
		state.OnCanvasFromWarehouse = func() {}
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state})
		}, 420, 600)
		defer tt.Close()
		tt.Frame()
		closeRect, ok := tt.Find(tok.T(i18n.KeyChatCanvasClose))
		if !ok || closeRect.X+closeRect.W > 420 {
			t.Fatalf("420px multi-button Canvas clipped Close button: ok=%v rect=%+v", ok, closeRect)
		}
		tt.ClickAt(ui.Point{X: closeRect.X + closeRect.W/2, Y: closeRect.Y + closeRect.H/2})
		tt.Frame()
		if state.CanvasOpen.Peek() {
			t.Fatalf("clicking Close Canvas at 420px did not close Canvas")
		}
	})
}

func TestCycle3MarkdownFindImageAndLightboxGalleryRemount(t *testing.T) {
	tok := testChatTokens()

	t.Run("find-marks-skip-markdown-image-alt-and-dest", func(t *testing.T) {
		src := "Intro foo ![diagram foo](d.png) and ![nested [foo] alt](img(foo).png) plus ![ref foo][r1] outro foo"
		marked := injectFindMarks(src, "foo")
		want := "Intro <mark>foo</mark> ![diagram foo](d.png) and ![nested [foo] alt](img(foo).png) plus ![ref foo][r1] outro <mark>foo</mark>"
		if marked != want {
			t.Fatalf("injectFindMarks corrupted image span:\n got: %s\nwant: %s", marked, want)
		}

		state := NewSessionState("s-find-img", "FindImg")
		bmp := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 24, 24)))
		loader := func(u string) (ui.ImageSource, error) { return bmp, nil }
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, "![diagram foo](d.png)\n\nPlain foo text", false))
		state.Find.Open.Set(true)
		state.Find.Query.Set("foo")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state, LoadImage: loader})
		}, 800, 600)
		defer tt.Close()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if _, ok := tt.Find("View image: diagram foo"); ok {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, ok := tt.Find("View image: diagram foo"); !ok {
			t.Fatalf("Find query broke image alt rendering: texts=%v", tt.Texts())
		}
	})

	t.Run("lightbox-gallery-survives-image-block-remount-while-open", func(t *testing.T) {
		state := NewSessionState("s-remount-lb", "RemountLB")
		gate2 := make(chan struct{})
		bmp1 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 24, 24)))
		bmp2 := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 32, 32)))
		loader := func(u string) (ui.ImageSource, error) {
			switch u {
			case "s1.png":
				return bmp1, nil
			case "s2.png":
				<-gate2
				return bmp2, nil
			}
			return nil, context.Canceled
		}
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, "![S1](s1.png)\n\n![S2](s2.png)", false))

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state, LoadImage: loader})
		}, 900, 700)
		defer tt.Close()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if _, ok := tt.Find("View image: S1"); ok {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := tt.Click("View image: S1"); err != nil {
			t.Fatalf("click S1: %v", err)
		}
		tt.Frame()
		if state.Lightbox.Peek() == nil {
			t.Fatal("expected lightbox to open")
		}

		state.StepFontScale(10)
		tt.Frame()

		close(gate2)
		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			gal := state.Gallery.Peek()
			if len(gal) == 2 && gal[1].Source != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		gal := state.Gallery.Peek()
		if len(gal) != 2 || gal[0].Source == nil || gal[1].Source == nil {
			t.Fatalf("open lightbox gallery preload dropped after FontScale remount: len=%d", len(gal))
		}
	})
}

func TestMarkdownLinkSafetyBlocksUnsafeSchemes(t *testing.T) {
	tok := testChatTokens()
	opts, _ := BuildChatMarkdownOptions(tok, DefaultFontScale, nil, nil)
	if opts == nil || opts.OnLink == nil {
		t.Fatal("expected opts.OnLink")
	}

	md := strings.Join([]string{
		"[Run Calc](calc.exe)",
		"",
		"[JS Link](javascript:alert(1))",
		"",
		"[Safe Web](https://example.com/docs)",
		"",
		"| Unsafe | UNC | Safe |",
		"| --- | --- | --- |",
		"| [Open CMD](file:///C:/Windows/System32/cmd.exe) | [Open UNC](\\\\host\\share\\x.exe) | [Mail](mailto:dev@example.com) |",
	}, "\n")

	tt := ui.NewTester(func() {
		markdown.View(md, opts)
	}, 720, 360)
	defer tt.Close()
	tt.Frame()

	for _, label := range []string{"Run Calc", "JS Link", "Open CMD", "Open UNC"} {
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing link %q in texts=%v", label, tt.Texts())
		}
		tt.ClickAt(ui.Point{X: r.X + min(r.W/2, 12), Y: r.Y + r.H/2})
		tt.Frame()
	}
	if opened := tt.OpenedURLs(); len(opened) != 0 {
		t.Fatalf("unsafe markdown links opened unexpectedly: %q", opened)
	}

	for _, label := range []string{"Safe Web", "Mail"} {
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing safe link %q in texts=%v", label, tt.Texts())
		}
		tt.ClickAt(ui.Point{X: r.X + min(r.W/2, 12), Y: r.Y + r.H/2})
		tt.Frame()
	}
	opened := tt.OpenedURLs()
	want := []string{"https://example.com/docs", "mailto:dev@example.com"}
	if len(opened) != len(want) || opened[0] != want[0] || opened[1] != want[1] {
		t.Fatalf("safe markdown links opened = %q, want %q", opened, want)
	}
}

func TestCycle5FindMarksSkipFollowUpAndGitHubAlerts(t *testing.T) {
	tok := testChatTokens()

	t.Run("followup-directive-survives-find-marks", func(t *testing.T) {
		src := "Fix the error first.\n\n:followup[Explain error]{prompt=\"Explain the error in detail\"} :followup[Followup now]"
		if got := injectFindMarks(src, "error"); !strings.Contains(got, "Fix the <mark>error</mark> first.") ||
			!strings.Contains(got, `:followup[Explain error]{prompt="Explain the error in detail"}`) {
			t.Fatalf("injectFindMarks(error) corrupted followup directive: %q", got)
		}
		if got := injectFindMarks(src, "followup"); !strings.Contains(got, ":followup[Explain error]") ||
			!strings.Contains(got, ":followup[Followup now]") {
			t.Fatalf("injectFindMarks(followup) broke directive prefix: %q", got)
		}

		state := NewSessionState("s-find-followup", "FindFollowUp")
		var gotPrompt string
		state.OnFollowUp = func(prompt string) { gotPrompt = prompt }
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, src, false))
		state.Find.Open.Set(true)
		state.Find.Query.Set("error")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state})
		}, 800, 600)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Explain error"); err != nil {
			t.Fatalf("click followup chip under Find: %v (texts=%v)", err, tt.Texts())
		}
		tt.Frame()
		if gotPrompt != "Explain the error in detail" {
			t.Fatalf("followup prompt got %q want %q", gotPrompt, "Explain the error in detail")
		}

		state.Find.Query.Set("followup")
		tt.Frame()
		if _, ok := tt.Find("Followup now"); !ok {
			t.Fatalf("searching followup destroyed directive chip: texts=%v", tt.Texts())
		}
	})

	t.Run("github-alert-markers-survive-find-marks", func(t *testing.T) {
		src := strings.Join([]string{
			"> [!NOTE]",
			"> Please note this detail.",
			"",
			">  [!warning]  ",
			"> A warning message.",
		}, "\n")
		markedNote := injectFindMarks(src, "note")
		if !strings.HasPrefix(markedNote, "> [!NOTE]\n> Please <mark>note</mark> this detail.") {
			t.Fatalf("injectFindMarks(note) corrupted alert marker: %q", markedNote)
		}
		markedWarn := injectFindMarks(src, "warning")
		if !strings.Contains(markedWarn, ">  [!warning]  \n> A <mark>warning</mark> message.") {
			t.Fatalf("injectFindMarks(warning) corrupted alert marker: %q", markedWarn)
		}

		state := NewSessionState("s-find-alert", "FindAlert")
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, "> [!NOTE]\n> Please note this detail.", false))
		state.Find.Open.Set(true)
		state.Find.Query.Set("note")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state})
		}, 800, 600)
		defer tt.Close()
		tt.Frame()

		if _, ok := tt.Find("Alert Note"); !ok {
			t.Fatalf("Find query collapsed GitHub Alert callout: texts=%v", tt.Texts())
		}
		if tt.HasText("[!NOTE]") {
			t.Fatalf("raw alert marker leaked into UI under Find: texts=%v", tt.Texts())
		}
	})
}

func TestCycle6FindMarksPreserveReferenceDefinitionsAndLinks(t *testing.T) {
	tok := testChatTokens()

	t.Run("reference-image-definition-survives-find", func(t *testing.T) {
		src := strings.Join([]string{
			"Discuss arch details:",
			"",
			"![architecture diagram][arch]",
			"",
			`[arch]: https://example.com/arch.png "Architecture"`,
		}, "\n")
		marked := injectFindMarks(src, "arch")
		if !strings.Contains(marked, "Discuss <mark>arch</mark> details:") {
			t.Fatalf("expected prose match marked, got:\n%s", marked)
		}
		if !strings.Contains(marked, "![architecture diagram][arch]") {
			t.Fatalf("reference image span corrupted:\n%s", marked)
		}
		if !strings.Contains(marked, `[arch]: https://example.com/arch.png "Architecture"`) {
			t.Fatalf("reference definition line corrupted:\n%s", marked)
		}

		state := NewSessionState("s-find-ref-img", "FindRefImg")
		bmp := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 24, 24)))
		loader := func(u string) (ui.ImageSource, error) { return bmp, nil }
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, src, false))
		state.Find.Open.Set(true)
		state.Find.Query.Set("arch")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state, LoadImage: loader})
		}, 800, 600)
		defer tt.Close()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if _, ok := tt.Find("View image: Architecture"); ok {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, ok := tt.Find("View image: Architecture"); !ok {
			t.Fatalf("Find broke reference image rendering: texts=%v", tt.Texts())
		}
		if !tt.HasText("architecture diagram") {
			t.Fatalf("missing rendered reference image alt caption: texts=%v", tt.Texts())
		}
		if tt.HasText("![architecture diagram][arch]") {
			t.Fatalf("raw reference image syntax leaked into UI under Find: texts=%v", tt.Texts())
		}
	})

	t.Run("reference-links-and-prose-colons-under-find", func(t *testing.T) {
		src := strings.Join([]string{
			"Read [the docs][my ref] and [my ref][] now.",
			"[Note]: remember to check my ref later.",
			"",
			"[my  ref]: https://example.com/docs",
		}, "\n")
		markedRef := injectFindMarks(src, "my ref")
		if !strings.Contains(markedRef, "Read [the docs][my ref] and [my ref][] now.") {
			t.Fatalf("reference link suffixes corrupted:\n%s", markedRef)
		}
		if !strings.Contains(markedRef, "[Note]: remember to check <mark>my ref</mark> later.") {
			t.Fatalf("prose line with bracketed colon should still highlight:\n%s", markedRef)
		}
		if !strings.Contains(markedRef, "[my  ref]: https://example.com/docs") {
			t.Fatalf("normalized reference definition corrupted:\n%s", markedRef)
		}
		markedDocs := injectFindMarks(src, "docs")
		if !strings.Contains(markedDocs, "Read [the <mark>docs</mark>][my ref]") {
			t.Fatalf("visible reference link text should highlight:\n%s", markedDocs)
		}
		if !strings.Contains(markedDocs, "[my  ref]: https://example.com/docs") {
			t.Fatalf("reference definition URL corrupted on docs query:\n%s", markedDocs)
		}

		state := NewSessionState("s-find-ref-link", "FindRefLink")
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, "[the docs][my ref]\n\n[my  ref]: https://example.com/docs", false))
		state.Find.Open.Set(true)
		state.Find.Query.Set("my ref")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state})
		}, 800, 600)
		defer tt.Close()
		tt.Frame()

		if tt.HasText("[the docs][my ref]") {
			t.Fatalf("Find broke reference link into raw syntax: texts=%v", tt.Texts())
		}
		r, ok := tt.Find("the docs")
		if !ok {
			t.Fatalf("missing rendered reference link text: texts=%v", tt.Texts())
		}
		tt.ClickAt(ui.Point{X: r.X + min(r.W/2, 12), Y: r.Y + r.H/2})
		tt.Frame()
		if opened := tt.OpenedURLs(); len(opened) != 1 || opened[0] != "https://example.com/docs" {
			t.Fatalf("reference link click under Find opened %q, want [https://example.com/docs]", opened)
		}
	})
}

func TestCycle7FindMarksShortcutRefsFootnotesAndMultilineDefs(t *testing.T) {
	tok := testChatTokens()

	t.Run("shortcut-ref-link-and-bracketed-prose-under-find", func(t *testing.T) {
		src := strings.Join([]string{
			"See [Go docs] and [other docs] plus plain docs.",
			"",
			"[go  docs]: https://go.dev/doc/",
		}, "\n")
		marked := injectFindMarks(src, "docs")
		if !strings.Contains(marked, "See [Go docs] and [other <mark>docs</mark>] plus plain <mark>docs</mark>.") {
			t.Fatalf("shortcut ref link or bracketed prose mishandled:\n%s", marked)
		}
		if !strings.Contains(marked, "[go  docs]: https://go.dev/doc/") {
			t.Fatalf("link ref def corrupted:\n%s", marked)
		}

		state := NewSessionState("s-find-shortcut-link", "FindShortcutLink")
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, "[Go docs]\n\n[go  docs]: https://go.dev/doc/", false))
		state.Find.Open.Set(true)
		state.Find.Query.Set("docs")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state})
		}, 800, 600)
		defer tt.Close()
		tt.Frame()

		if tt.HasText("[Go docs]") {
			t.Fatalf("shortcut ref link leaked raw syntax under Find: texts=%v", tt.Texts())
		}
		r, ok := tt.Find("Go docs")
		if !ok {
			t.Fatalf("missing rendered shortcut ref link text: texts=%v", tt.Texts())
		}
		tt.ClickAt(ui.Point{X: r.X + min(r.W/2, 12), Y: r.Y + r.H/2})
		tt.Frame()
		if opened := tt.OpenedURLs(); len(opened) != 1 || opened[0] != "https://go.dev/doc/" {
			t.Fatalf("shortcut ref link click under Find opened %q, want [https://go.dev/doc/]", opened)
		}
	})

	t.Run("shortcut-ref-image-and-multiline-link-def-under-find", func(t *testing.T) {
		src := strings.Join([]string{
			"Review arch below:",
			"",
			"![arch]",
			"",
			"[arch]:",
			"  https://example.com/arch.png",
			`  "Arch Diagram"`,
			"",
			"[Note]:",
			"Remember to inspect arch later.",
		}, "\n")
		marked := injectFindMarks(src, "arch")
		if !strings.Contains(marked, "Review <mark>arch</mark> below:") {
			t.Fatalf("expected prose match marked:\n%s", marked)
		}
		if !strings.Contains(marked, "\n![arch]\n") {
			t.Fatalf("shortcut ref image corrupted:\n%s", marked)
		}
		if !strings.Contains(marked, "[arch]:\n  https://example.com/arch.png\n  \"Arch Diagram\"") {
			t.Fatalf("multiline link ref def corrupted:\n%s", marked)
		}
		if !strings.Contains(marked, "Remember to inspect <mark>arch</mark> later.") {
			t.Fatalf("non-def prose after bracket-colon line should highlight:\n%s", marked)
		}

		state := NewSessionState("s-find-shortcut-img", "FindShortcutImg")
		bmp := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 24, 24)))
		loader := func(u string) (ui.ImageSource, error) { return bmp, nil }
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, src, false))
		state.Find.Open.Set(true)
		state.Find.Query.Set("arch")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state, LoadImage: loader})
		}, 800, 600)
		defer tt.Close()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if _, ok := tt.Find("View image: Arch Diagram"); ok {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, ok := tt.Find("View image: Arch Diagram"); !ok {
			t.Fatalf("Find broke shortcut ref image with multiline def: texts=%v", tt.Texts())
		}
		if tt.HasText("![arch]") {
			t.Fatalf("shortcut ref image leaked raw syntax under Find: texts=%v", tt.Texts())
		}
	})

	t.Run("footnote-ref-and-url-or-prose-defs-under-find", func(t *testing.T) {
		src := strings.Join([]string{
			"Read docs carefully[^docs][^extra] and check [^undef].",
			"",
			"[^docs]: https://go.dev/doc/",
			"[^extra]: Detailed docs explanation.",
		}, "\n")
		marked := injectFindMarks(src, "docs")
		if !strings.Contains(marked, "Read <mark>docs</mark> carefully[^docs][^extra] and check [^undef].") {
			t.Fatalf("footnote ref handling corrupted line:\n%s", marked)
		}
		if !strings.Contains(marked, "[^docs]: https://go.dev/doc/") {
			t.Fatalf("single-token URL footnote def corrupted:\n%s", marked)
		}
		if !strings.Contains(marked, "[^extra]: Detailed <mark>docs</mark> explanation.") {
			t.Fatalf("footnote body prose should still highlight:\n%s", marked)
		}
		markedUndef := injectFindMarks(src, "undef")
		if !strings.Contains(markedUndef, "check [^<mark>undef</mark>].") {
			t.Fatalf("undefined footnote-like brackets should still highlight:\n%s", markedUndef)
		}

		state := NewSessionState("s-find-footnote", "FindFootnote")
		state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, src, false))
		state.Find.Open.Set(true)
		state.Find.Query.Set("docs")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tok, State: state})
		}, 800, 600)
		defer tt.Close()
		tt.Frame()

		if tt.HasText("[^docs]") || tt.HasText("[^extra]") {
			t.Fatalf("defined footnote ref leaked raw syntax under Find: texts=%v", tt.Texts())
		}
		if !tt.HasText("https://go.dev/doc/") || !tt.HasText("Detailed docs explanation.") {
			t.Fatalf("expected footnote definitions rendered under Find: texts=%v", tt.Texts())
		}
	})
}

func TestChatMarkdownFileLinksLeftClickPreviewAndCtrlClickExternal(t *testing.T) {
	tok := testChatTokens()
	type fileCall struct {
		path string
		line int
	}
	var previewCalls []fileCall
	var externalCalls []string
	actions := &CallbackActions{
		OnOpenFile: func(p string, ln int) {
			previewCalls = append(previewCalls, fileCall{path: p, line: ln})
		},
		OnOpenFileExternal: func(p string) {
			externalCalls = append(externalCalls, p)
		},
	}
	opts, _ := BuildChatMarkdownOptions(tok, DefaultFontScale, actions, nil)

	md := strings.Join([]string{
		"[ipc_unix.go](file:///D:/dev/NeoWarp/platform/ipc/ipc_unix.go)",
		"",
		"[note.md](file:///D:/dev/NeoWarp/.work/note.md#L10-L20)",
		"",
		"[my doc.md](file:///D:/dev/NeoWarp/my%20doc.md#L42)",
		"",
		"[rel.go](platform/ipc/server.go#L7)",
		"",
		"`core/chat/live.go:55`",
		"",
		"[Evil Host](file://evil-host/share/x.txt)",
		"",
		"[Evil UNC](<\\\\evil\\share\\x.exe>)",
		"",
		"[Evil Backslash](\\evil\\share\\x.exe)",
		"",
		"[JS](javascript:alert(1))",
		"",
		"[Web](https://example.com)",
		"",
		"| File |",
		"| --- |",
		"| [table_file.go](file:///D:/dev/NeoWarp/table_file.go#L3-L9) |",
	}, "\n")

	tt := ui.NewTester(func() {
		markdown.View(md, opts)
	}, 820, 760)
	defer tt.Close()
	tt.Frame()

	clickLabel := func(label string, mod ui.Modifiers) {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing link %q in texts=%v", label, tt.Texts())
		}
		if mod != 0 {
			tt.HoldModifiers(mod)
			defer tt.HoldModifiers(0)
		}
		tt.ClickAt(ui.Point{X: r.X + min(r.W/2, 14), Y: r.Y + r.H/2})
		tt.Frame()
	}

	clickLabel("ipc_unix.go", 0)
	clickLabel("note.md", 0)
	clickLabel("my doc.md", 0)
	clickLabel("rel.go", 0)
	clickLabel("core/chat/live.go:55", 0)
	clickLabel("table_file.go", 0)

	wantPreview := []fileCall{
		{path: "D:/dev/NeoWarp/platform/ipc/ipc_unix.go", line: 0},
		{path: "D:/dev/NeoWarp/.work/note.md", line: 10},
		{path: "D:/dev/NeoWarp/my doc.md", line: 42},
		{path: "platform/ipc/server.go", line: 7},
		{path: "core/chat/live.go", line: 55},
		{path: "D:/dev/NeoWarp/table_file.go", line: 3},
	}
	if len(previewCalls) != len(wantPreview) {
		t.Fatalf("left-click previewCalls = %+v, want %+v", previewCalls, wantPreview)
	}
	for i := range wantPreview {
		if previewCalls[i] != wantPreview[i] {
			t.Fatalf("left-click previewCalls[%d] = %+v, want %+v", i, previewCalls[i], wantPreview[i])
		}
	}
	if len(externalCalls) != 0 {
		t.Fatalf("plain left-click must not open externally: %v", externalCalls)
	}

	clickLabel("ipc_unix.go", ui.Cmd)
	clickLabel("note.md", ui.Cmd)
	clickLabel("core/chat/live.go:55", ui.Cmd)
	clickLabel("table_file.go", ui.Cmd)

	wantExternal := []string{
		"D:/dev/NeoWarp/platform/ipc/ipc_unix.go",
		"D:/dev/NeoWarp/.work/note.md",
		"core/chat/live.go",
		"D:/dev/NeoWarp/table_file.go",
	}
	if len(externalCalls) != len(wantExternal) {
		t.Fatalf("ctrl/cmd-click externalCalls = %+v, want %+v", externalCalls, wantExternal)
	}
	for i := range wantExternal {
		if externalCalls[i] != wantExternal[i] {
			t.Fatalf("ctrl/cmd-click externalCalls[%d] = %q, want %q", i, externalCalls[i], wantExternal[i])
		}
	}
	if len(previewCalls) != len(wantPreview) {
		t.Fatalf("ctrl/cmd-click must not trigger previewCalls: %+v", previewCalls)
	}

	for _, unsafeLabel := range []string{"Evil Host", "Evil UNC", "Evil Backslash", "JS"} {
		clickLabel(unsafeLabel, 0)
		clickLabel(unsafeLabel, ui.Cmd)
	}
	if len(previewCalls) != len(wantPreview) || len(externalCalls) != len(wantExternal) || len(tt.OpenedURLs()) != 0 {
		t.Fatalf("unsafe links triggered open: preview=%+v external=%+v urls=%v", previewCalls, externalCalls, tt.OpenedURLs())
	}

	clickLabel("Web", 0)
	if urls := tt.OpenedURLs(); len(urls) != 1 || urls[0] != "https://example.com" {
		t.Fatalf("web link opened URLs = %v, want [https://example.com]", urls)
	}
}

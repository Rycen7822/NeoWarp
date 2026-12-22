package chat

import (
	"image"
	"runtime"
	"strings"
	"testing"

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
	lru.Clear()
	if lru.Len() != 0 {
		t.Fatalf("Len after Clear = %d, want 0", lru.Len())
	}

	tok := testChatTokens()
	ct := resolveChatTokens(tok, DefaultFontScale)
	metaLen := func() int {
		chatMarkdownMetaMu.RLock()
		defer chatMarkdownMetaMu.RUnlock()
		return len(chatMarkdownMetas)
	}
	before := metaLen()
	for i := 0; i < 40; i++ {
		_ = buildReasoningMarkdownOptions(tok, ct, nil)
	}
	for i := 0; i < 4; i++ {
		runtime.GC()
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

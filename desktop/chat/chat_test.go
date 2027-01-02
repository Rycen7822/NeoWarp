package chat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

func testChatTokens() kit.Tokens {
	pal := theme.DefaultDeriver().Derive(theme.CampbellInput())
	return kit.ResolveTokens(kit.Tokens{
		Palette: pal,
		Ruler:   theme.DefaultLayoutRuler(),
	})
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

func TestMessageRowPointerStabilityO1(t *testing.T) {
	state := NewSessionState("s1", "Native Chat")
	r1 := state.AppendRow(NewMessageRow("m1", "t1", RoleUser, "Hello agent", false))
	r2 := state.AppendRow(NewMessageRow("m2", "t1", RoleAssistant, "First reply", false))
	r3 := state.AppendRow(NewMessageRow("m3", "t2", RoleAssistant, "Streaming", true))

	mounts := make(map[string]int)
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens: testChatTokens(),
			State:  state,
			OnRowMounted: func(id string) {
				mounts[id]++
			},
		})
	}, 960, 720)
	tt.Frame()

	if mounts["m1"] != 1 || mounts["m2"] != 1 || mounts["m3"] != 1 {
		t.Fatalf("initial mount counts = %v, want 1 each", mounts)
	}

	r3.AppendText(" token1")
	tt.Frame()
	r3.AppendText(" token2")
	tt.Frame()

	if mounts["m1"] != 1 || mounts["m2"] != 1 || mounts["m3"] != 1 {
		t.Fatalf("streaming rebuilt rows: mounts = %v, want 1 each", mounts)
	}
	if state.Row("m1") != r1 || state.Row("m2") != r2 || state.Row("m3") != r3 {
		t.Fatal("MessageRow pointer identity changed")
	}

	r3.MarkDone()
	tt.Frame()
	if r3.Streaming.Peek() || !r3.Done.Peek() {
		t.Fatalf("after MarkDone: streaming=%v done=%v, want false/true", r3.Streaming.Peek(), r3.Done.Peek())
	}
	if mounts["m1"] != 1 || mounts["m2"] != 1 {
		t.Fatalf("siblings rebuilt after MarkDone: mounts = %v", mounts)
	}
	assertReactiveClean(t, tt)
}

func TestThreeLayerFoldingAndHoldPlace(t *testing.T) {
	blocks := []ToolBlock{
		{ID: "b1", Kind: "thinking", Name: "thinking", Status: ToolStatusDone},
		{ID: "b2", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusDone},
		{ID: "b3", Kind: "thinking", Name: "thinking", Status: ToolStatusRunning, ActiveThinking: true},
		{ID: "b4", Kind: "tool", Name: "ask", IsQuestion: true, Status: ToolStatusRunning},
		{ID: "b5", Kind: "tool", Name: "subagent", IsSubagent: true, Status: ToolStatusRunning},
		{ID: "b6", Kind: "tool", Name: "view_img", ViewedImage: "img.png", Status: ToolStatusDone},
		{ID: "b7", Kind: "tool", Name: "receipt", IsReceipt: true, Status: ToolStatusDone},
		{ID: "b8", Kind: "tool", Name: "grep", Status: ToolStatusDone},
		{ID: "b9", Kind: "tool", Name: "bash", Status: ToolStatusDone},
	}
	segs := GroupToolBlocks("m1", blocks)
	if len(segs) != 7 {
		t.Fatalf("GroupToolBlocks len = %d, want 7 (2 grouped runs + 5 non-foldable solos)", len(segs))
	}
	if !segs[0].Grouped || len(segs[0].Blocks) != 2 {
		t.Fatalf("segs[0] = %+v, want grouped run of 2", segs[0])
	}
	for i := 1; i <= 5; i++ {
		if segs[i].Grouped {
			t.Fatalf("segs[%d] (%s) must never fold", i, segs[i].Blocks[0].ID)
		}
	}
	if !segs[6].Grouped || len(segs[6].Blocks) != 2 {
		t.Fatalf("segs[6] = %+v, want grouped run of 2", segs[6])
	}

	u1 := NewMessageRow("u1", "t1", RoleUser, "Fix bug", false)
	w1 := NewMessageRow("w1", "t1", RoleTool, "", false)
	w2 := NewMessageRow("w2", "t1", RoleReasoning, "Checking files", false)
	sub := NewMessageRow("sub1", "t1", RoleAssistant, "Subagent spawned", false)
	sub.OutlivesTurn = true
	ans := NewMessageRow("a1", "t1", RoleAssistant, "Fixed the issue.", false)
	ans.TurnSummary = &TurnSummary{
		TurnID:         "t1",
		Duration:       12 * time.Second,
		Settled:        true,
		TotalAdditions: 3,
		TotalDeletions: 1,
		Files: []DiffFileSummary{{
			Path:      "main.go",
			Additions: 3,
			Deletions: 1,
			Patch:     "--- a/main.go\n+++ b/main.go\n@@ -1,2 +1,4 @@\n package main\n-var x = 1\n+var x = 2\n+var y = 3\n+var z = 4\n",
		}},
	}
	activeWork := NewMessageRow("w3", "t2", RoleTool, "", false)

	rows := []*MessageRow{u1, w1, w2, sub, ans, activeWork}
	settled := map[string]bool{"t1": true}
	expanded := map[string]bool{}
	fold := ComputeTurnFold(rows, settled, expanded)
	if !fold.FoldedRowIDs["w1"] || !fold.FoldedRowIDs["w2"] {
		t.Fatalf("expected w1 and w2 folded in settled turn, got %v", fold.FoldedRowIDs)
	}
	if fold.FoldedRowIDs["u1"] || fold.FoldedRowIDs["sub1"] || fold.FoldedRowIDs["a1"] || fold.FoldedRowIDs["w3"] {
		t.Fatalf("unexpected row folded: %v", fold.FoldedRowIDs)
	}
	anchor, ok := fold.AnchorsByRow["sub1"]
	if !ok || anchor.HiddenCount != 2 {
		t.Fatalf("expected turn anchor on sub1 with 2 hidden rows, got %+v (ok=%v)", anchor, ok)
	}

	if ShouldFoldUserMessage("short message") {
		t.Fatal("short message should not fold")
	}
	if !ShouldFoldUserMessage(strings.Repeat("a", UserMessageMaxUnfoldedRunes+1)) {
		t.Fatal(">600 rune user message must fold")
	}
	if !ShouldFoldUserMessage(strings.Repeat("line\n", UserMessageMaxUnfoldedLines)) {
		t.Fatal(">8 line user message must fold")
	}

	state := NewSessionState("s-fold", "Fold test")
	longUser := NewMessageRow("lu", "t0", RoleUser, strings.Repeat("line\n", 10)+"tail", false)
	state.AppendRow(longUser)
	state.AppendRow(u1)
	state.AppendRow(w1)
	state.AppendRow(w2)
	state.AppendRow(ans)
	state.SettledTurns.Add("t1")

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 960, 760)
	tt.Frame()

	if !tt.HasText("Show more") {
		t.Fatalf("expected Show more button, texts=%v", tt.Texts())
	}
	if err := tt.Click("Show more"); err != nil {
		t.Fatalf("click Show more: %v", err)
	}
	if !longUser.UserExpanded.Peek() || !tt.HasText("Show less") {
		t.Fatalf("expected user message expanded after click, texts=%v", tt.Texts())
	}
	if !tt.HasText("main.go") {
		t.Fatalf("expected open-by-default TurnDiffRollup to show main.go, texts=%v", tt.Texts())
	}
	if err := tt.Click("Diff main.go"); err != nil {
		t.Fatalf("click Diff main.go: %v", err)
	}
	if !ans.DiffOpen.Peek() {
		t.Fatal("expected inline diff drawer open after clicking Diff main.go")
	}
	if err := tt.Click("Worked for 12s"); err != nil {
		t.Fatalf("click Worked for disclosure: %v", err)
	}
	if !state.ExpandedTurns.PeekHas("t1") {
		t.Fatal("expected settled turn t1 expanded after click")
	}
	if got := VisibleRowIndex(state.Rows.Peek(), map[string]bool{"t1": true}, map[string]bool{}, "a1"); got != 2 {
		t.Fatalf("VisibleRowIndex(a1) folded = %d, want 2 (lu, u1, a1)", got)
	}
	if got := VisibleRowIndex(state.Rows.Peek(), map[string]bool{"t1": true}, map[string]bool{"t1": true}, "a1"); got != 4 {
		t.Fatalf("VisibleRowIndex(a1) expanded = %d, want 4", got)
	}
	assertReactiveClean(t, tt)
}

func TestSixLevelDockFit(t *testing.T) {
	base := DockFitInput{
		HeaderHeight:     42,
		MinTranscriptPX:  160,
		HasQueue:         true,
		QueueNaturalPX:   140,
		QueueCollapsedPX: 36,
		HasAttachments:   true,
		HasPromptCard:    true,
		CardNaturalPX:    260,
		CardCappedPX:     160,
		TrayNaturalPX:    40,
		ComposerNatural:  120,
		ComposerCapped:   76,
	}

	cases := []struct {
		name      string
		height    float32
		wantLevel DockFitLevel
		wantTok   string
	}{
		{"plenty", 900, DockFitNone, ""},
		{"fold queue", 690, DockFitQueue, "queue"},
		{"cap composer", 620, DockFitComposer, "queue composer"},
		{"scroll card", 520, DockFitCard, "queue composer card"},
		{"drop transcript floor", 400, DockFitTranscript, "queue composer card transcript"},
		{"scroll dock", 250, DockFitDock, "queue composer card transcript dock"},
	}

	for _, tc := range cases {
		in := base
		in.ContainerHeight = tc.height
		got := ComputeDockFit(in)
		if got.Level != tc.wantLevel || got.Tokens != tc.wantTok {
			t.Errorf("%s (H=%.0f): got level=%d (%q), want level=%d (%q)",
				tc.name, tc.height, got.Level, got.Tokens, tc.wantLevel, tc.wantTok)
		}
	}

	noExtras := DockFitInput{
		ContainerHeight: 280,
		HeaderHeight:    42,
		MinTranscriptPX: 160,
		ComposerNatural: 120,
	}
	got := ComputeDockFit(noExtras)
	if got.Level != DockFitTranscript {
		t.Fatalf("without queue/card/attachments expected skip directly to DockFitTranscript, got %d (%q)", got.Level, got.Tokens)
	}
}

func TestComposerKeysHistoryRingAndPicker(t *testing.T) {
	ring := NewHistoryRing(3, 30)
	ring.Push("first")
	ring.Push("second")
	ring.Push("third")
	ring.Push("fourth")
	if ring.Len() != 3 {
		t.Fatalf("ring len = %d, want 3", ring.Len())
	}
	v, ok := ring.Up("draft-now")
	if !ok || v != "fourth" {
		t.Fatalf("Up #1 = (%q, %v), want (fourth, true)", v, ok)
	}
	v, _ = ring.Up("")
	if v != "third" {
		t.Fatalf("Up #2 = %q, want third", v)
	}
	v, _ = ring.Down()
	if v != "fourth" {
		t.Fatalf("Down #1 = %q, want fourth", v)
	}
	v, _ = ring.Down()
	if v != "draft-now" || ring.Browsing() {
		t.Fatalf("Down past newest = (%q, browsing=%v), want (draft-now, false)", v, ring.Browsing())
	}

	byteRing := NewHistoryRing(500, 16)
	byteRing.Push("1234567890")
	byteRing.Push("abcdefghij")
	if byteRing.Len() != 1 || byteRing.Bytes() > 16 {
		t.Fatalf("byte-bounded ring = (len=%d, bytes=%d), want (1, <=16)", byteRing.Len(), byteRing.Bytes())
	}

	res := HandleComposerKey(ui.KeyEnter, ui.Shift, "hi", 2, false, true, ring, nil)
	if res.Action != ComposerKeyInsertNewline {
		t.Fatalf("Shift+Enter action = %v, want InsertNewline", res.Action)
	}
	res = HandleComposerKey(ui.KeyEnter, 0, "hi", 2, true, true, ring, nil)
	if res.Action != ComposerKeySubmit || res.DeliveryMode != DeliveryQueue {
		t.Fatalf("busy Enter (queue=true) = %+v, want Queue", res)
	}
	res = HandleComposerKey(ui.KeyEnter, ui.Ctrl, "hi", 2, true, true, ring, nil)
	if res.Action != ComposerKeySubmit || res.DeliveryMode != DeliverySteer {
		t.Fatalf("busy Ctrl+Enter (queue=true) = %+v, want Steer", res)
	}
	res = HandleComposerKey(ui.KeyEnter, ui.Ctrl, "hi", 2, true, false, ring, nil)
	if res.Action != ComposerKeySubmit || res.DeliveryMode != DeliveryQueue {
		t.Fatalf("busy Ctrl+Enter (queue=false) = %+v, want Queue", res)
	}

	res = HandleComposerKey(ui.KeyUp, 0, "", 0, false, true, ring, nil)
	if res.Action != ComposerKeyHistoryRecall || res.RecalledText != "fourth" {
		t.Fatalf("empty draft Up = %+v, want recall fourth", res)
	}
	ring.ResetCursor()
	res = HandleComposerKey(ui.KeyUp, 0, "line1\nline2", 8, false, true, ring, nil)
	if res.Action != ComposerKeyUnhandled {
		t.Fatalf("second-line Up should be unhandled, got %+v", res)
	}

	pills := ComputeComposerPillRanges("check @main.go and /plan now", testChatTokens())
	if len(pills) != 2 {
		t.Fatalf("ComputeComposerPillRanges len = %d, want 2", len(pills))
	}

	picker := NewPickerState()
	cands := make([]PickerItem, 25)
	for i := range cands {
		cands[i] = PickerItem{ID: "f", Kind: "file", Label: "file.go", InsertText: "@file.go"}
	}
	SyncPickerFromText(picker, "open @fi", 8, func(mode PickerMode, q string) []PickerItem {
		return cands
	})
	if !picker.Open.Peek() || len(picker.Items.Peek()) != MaxAtPickerResults {
		t.Fatalf("picker open=%v len=%d, want true/%d", picker.Open.Peek(), len(picker.Items.Peek()), MaxAtPickerResults)
	}
	res = HandleComposerKey(ui.KeyDown, 0, "open @fi", 8, false, true, ring, picker)
	if res.Action != ComposerKeyHandled || picker.SelectedIndex.Peek() != 1 {
		t.Fatalf("picker Down = %+v idx=%d", res, picker.SelectedIndex.Peek())
	}
	res = HandleComposerKey(ui.KeyTab, 0, "open @fi", 8, false, true, ring, picker)
	if res.Action != ComposerKeyPickerAccept || res.ReplaceStart != 5 || res.ReplaceEnd != 8 || picker.Open.Peek() {
		t.Fatalf("picker Tab = %+v open=%v", res, picker.Open.Peek())
	}
}

func TestPromptCardKeyRoutingAndReceipt(t *testing.T) {
	qReq := &PromptRequest{
		ID:    "q1",
		Kind:  "question",
		Title: "Configure build",
		Questions: []PromptQuestion{
			{
				ID:     "step1",
				Header: "Target",
				Prompt: "Choose target",
				Options: []PromptOption{
					{ID: "win", Label: "Windows"},
					{ID: "mac", Label: "macOS", Recommended: true},
				},
			},
			{
				ID:     "step2",
				Header: "Mode",
				Prompt: "Choose mode",
				Options: []PromptOption{
					{ID: "dev", Label: "Dev"},
					{ID: "prod", Label: "Prod"},
				},
			},
		},
	}
	cs := NewPromptCardState(qReq)

	out := HandlePromptKey(cs, ui.KeyEvent{Key: ui.Key9})
	if out.Handled {
		t.Fatal("out-of-range digit 9 must not be handled")
	}
	out = HandlePromptKey(cs, ui.KeyEvent{Key: ui.Key2})
	if !out.Handled || cs.StepIndex.Peek() != 1 || len(cs.Selected["step1"]) != 1 || cs.Selected["step1"][0] != "mac" {
		t.Fatalf("digit 2 pick failed: out=%+v step=%d sel=%v", out, cs.StepIndex.Peek(), cs.Selected)
	}
	out = HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyLeft})
	if !out.Handled || cs.StepIndex.Peek() != 0 {
		t.Fatalf("Left step failed: step=%d", cs.StepIndex.Peek())
	}
	out = HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyRight})
	if !out.Handled || cs.StepIndex.Peek() != 1 {
		t.Fatalf("Right step failed: step=%d", cs.StepIndex.Peek())
	}
	out = HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyDown})
	if !out.Handled || cs.FocusedOption.Peek() != 1 {
		t.Fatalf("Down option nav failed: focused=%d", cs.FocusedOption.Peek())
	}
	out = HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyEscape})
	if !out.Handled || !cs.Collapsed.Peek() {
		t.Fatalf("Esc collapse failed: collapsed=%v", cs.Collapsed.Peek())
	}
	HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyEscape})
	out = HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyEnter})
	if !out.Resolved || out.Resolution.Decision != "answer" || out.Resolution.Answers["step2"][0] != "prod" {
		t.Fatalf("Enter submit failed: %+v", out)
	}

	aReq := &PromptRequest{
		ID:           "a1",
		Kind:         "approval",
		Title:        "Run git push",
		RiskLevel:    "L2",
		AllowSession: true,
		AllowBot:     true,
	}
	acs := NewPromptCardState(aReq)
	botOut := HandlePromptKey(acs, ui.KeyEvent{Key: ui.Key3})
	if !botOut.Resolved || botOut.Resolution.Decision != "allow" || botOut.Resolution.Scope != "allow_bot" {
		t.Fatalf("digit 3 with AllowBot must allow_bot: %+v", botOut)
	}
	denyOut := HandlePromptKey(acs, ui.KeyEvent{Key: ui.Key4})
	if !denyOut.Resolved || denyOut.Resolution.Decision != "deny" {
		t.Fatalf("digit 4 with AllowSession+AllowBot must deny: %+v", denyOut)
	}
	acs.EditingText.Set(true)
	if out := HandlePromptKey(acs, ui.KeyEvent{Key: ui.Key1}); out.Handled {
		t.Fatal("digit 1 must not trigger approval while typing inside feedback input")
	}
	acs.DeclineFeedback.Set("Use another branch")
	out = HandlePromptKey(acs, ui.KeyEvent{Key: ui.KeyEnter})
	if !out.Resolved || out.Resolution.Decision != "deny" || out.Resolution.DeclineFeedback != "Use another branch" {
		t.Fatalf("decline-with-feedback Enter must deny: %+v", out)
	}

	tt := ui.NewTester(func() {
		ui.Column().Children(func() {
			RenderPromptCard(testChatTokens(), NewPromptCardState(aReq), func() float32 { return 220 }, nil)
			RenderResolutionReceipt(testChatTokens(), &ResolutionReceipt{
				ID:      "rcpt-1",
				Kind:    "approval",
				Summary: "Allowed git push",
				Answer:  "Allow once",
				Device:  "desktop",
			})
		})
	}, 720, 480)
	tt.Frame()
	if !tt.HasText("Run git push") || !tt.HasText("Allow for bot") ||
		!tt.HasText("Allow \u21b5") || !tt.HasText("Decline") || !tt.HasText("Allowed git push") {
		t.Fatalf("expected monochrome approval card with AllowBot and receipt text, got %v", tt.Texts())
	}
	assertReactiveClean(t, tt)

	dockState := NewSessionState("s-prompt-persist", "Prompt Persist")
	dockState.ActivePrompt.Set(qReq)
	tt2 := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: dockState})
	}, 960, 720)
	tt2.Frame()
	pcs := dockState.PromptCardStateFor(qReq)
	pcs.PickOption(1)
	pcs.Step(1)
	pcs.DeclineFeedback.Set("keep-me")
	dockState.Queue.Set([]QueuedMessage{{ID: "q1", Text: "Pending"}, {ID: "q2", Text: "Pending 2"}})
	dockState.ThreadGoal.Set("Resize dock height budget")
	tt2.Frame()
	if dockState.PromptCardStateFor(qReq) != pcs || pcs.StepIndex.Peek() != 1 ||
		len(pcs.Selected["step1"]) != 1 || pcs.Selected["step1"][0] != "mac" ||
		pcs.DeclineFeedback.Peek() != "keep-me" {
		t.Fatalf("dock fit change wiped PromptCardState: step=%d sel=%v fb=%q",
			pcs.StepIndex.Peek(), pcs.Selected, pcs.DeclineFeedback.Peek())
	}
	assertReactiveClean(t, tt2)
}

func TestReplyStripAndSelectionQuoteAvailability(t *testing.T) {
	state := NewSessionState("s-reply", "Reply test")
	state.AppendRow(NewMessageRow("m1", "t1", RoleUser, "Original prompt text", false))
	state.SetReplyTarget(&ReplyTarget{
		ID:        "r1",
		MessageID: "m1",
		Author:    RoleUser,
		Excerpt:   "Original prompt text",
		Linked:    true,
	})
	state.SetSelectionQuote(&SelectionQuote{
		ID:         "q1",
		SourcePath: "pkg/app.go",
		LineStart:  10,
		LineEnd:    14,
		Text:       "func run() {}",
	})

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 900, 640)
	tt.Frame()

	if !tt.HasText("Replying to your message") || !tt.HasText("pkg/app.go:L10-L14") {
		t.Fatalf("expected reply strip and selection quote, texts=%v", tt.Texts())
	}
	if tt.HasText("Message unavailable") {
		t.Fatal("available message should not show Message unavailable")
	}

	state.RemoveRowsAfter("m1", true)
	tt.Frame()
	if !tt.HasText("Message unavailable") {
		t.Fatalf("rewound reply target must downgrade to Message unavailable, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestSubagentSheetPreservesMainScrollAndCrossAgentBanner(t *testing.T) {
	if got := SubagentSheetHeightPercent(600); got != 80 {
		t.Fatalf("SubagentSheetHeightPercent(600) = %v, want 80", got)
	}
	if got := SubagentSheetHeightPercent(360); got != 100 {
		t.Fatalf("SubagentSheetHeightPercent(360) = %v, want 100", got)
	}

	mainState := NewSessionState("main", "Main Chat")
	mainState.AppendRow(NewMessageRow("m1", "t1", RoleUser, "Start work", false))
	w1State := NewSessionState("w1", "worker-1")
	w1State.AppendRow(NewMessageRow("wm1", "wt1", RoleAssistant, "Working on slice A", false))
	w2State := NewSessionState("w2", "worker-2")
	w2State.AppendRow(NewMessageRow("wm2", "wt2", RoleAssistant, "Waiting for approval", false))

	mainState.Workers.Set([]WorkerEntry{
		{ID: "w1", Name: "worker-1", Kind: "subagent", Status: "running", Transcript: w1State},
		{ID: "w2", Name: "worker-2", Kind: "subagent", Status: "needs-you", NeedsAttention: true, Transcript: w2State},
	})

	mounts := make(map[string]int)
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens: testChatTokens(),
			State:  mainState,
			OnRowMounted: func(id string) {
				mounts[id]++
			},
		})
	}, 960, 720)
	tt.Frame()

	mainState.OpenSubagent("w1")
	tt.Frame()

	if mounts["m1"] != 1 {
		t.Fatalf("opening subagent sheet remounted main transcript: mounts[m1]=%d", mounts["m1"])
	}
	if w1State.ListMountCount() != 1 {
		t.Fatalf("expected w1 transcript mounted once, got %d", w1State.ListMountCount())
	}
	if !tt.HasText("worker-2 needs you") {
		t.Fatalf("expected cross-agent needs-you banner, texts=%v", tt.Texts())
	}
	mainState.Workers.Set([]WorkerEntry{
		{ID: "w1", Name: "worker-1", Kind: "subagent", Status: "done", Transcript: w1State},
		{ID: "w2", Name: "worker-2", Kind: "subagent", Status: "running", Transcript: w2State},
	})
	mainState.ActivePrompt.Set(&PromptRequest{ID: "main-p1", Kind: "approval", Title: "Approve main"})
	tt.Frame()
	if w1State.ListMountCount() != 1 {
		t.Fatalf("worker status / main prompt update remounted subagent transcript: count=%d", w1State.ListMountCount())
	}
	if !tt.HasText("Main agent needs you") {
		t.Fatalf("expected Main agent needs you banner, texts=%v", tt.Texts())
	}
	mainState.Workers.Set([]WorkerEntry{
		{ID: "w1", Name: "worker-1", Kind: "subagent", Status: "running", Transcript: w1State},
		{ID: "w2", Name: "worker-2", Kind: "subagent", Status: "needs-you", NeedsAttention: true, Transcript: w2State},
	})
	tt.Frame()
	if err := tt.Click("Show worker-2"); err != nil {
		t.Fatalf("click Show worker-2: %v", err)
	}
	if mainState.ActiveSubagentID.Peek() != "w2" {
		t.Fatalf("active subagent = %q, want w2", mainState.ActiveSubagentID.Peek())
	}
	mainState.CloseSubagent()
	tt.Frame()
	if mounts["m1"] != 1 {
		t.Fatalf("closing subagent sheet remounted main transcript: mounts[m1]=%d", mounts["m1"])
	}
	assertReactiveClean(t, tt)
}

func TestTopLoaderAutoscrollAndImageLRU(t *testing.T) {
	if got := ClampHistoryPageLimit(500); got != MaxHistoryPageItems {
		t.Fatalf("ClampHistoryPageLimit(500) = %d, want %d", got, MaxHistoryPageItems)
	}
	if got := ClampHistoryPageLimit(0); got != DefaultHistoryPageItems {
		t.Fatalf("ClampHistoryPageLimit(0) = %d, want %d", got, DefaultHistoryPageItems)
	}

	calls := 0
	loader := NewTopLoader(500, func(cursor string, limit int) {
		if limit != MaxHistoryPageItems {
			t.Errorf("limit = %d, want %d", limit, MaxHistoryPageItems)
		}
		calls++
	})
	if !loader.MaybeTrigger(true, "c1", 100, 0, true) {
		t.Fatal("expected first top prefetch trigger")
	}
	if loader.MaybeTrigger(true, "c1", 100, 0, true) {
		t.Fatal("in-flight duplicate top prefetch must be suppressed")
	}
	loader.Finish()
	for range MaxAutoBackfillPages - 1 {
		if !loader.MaybeTrigger(true, "c2", 50, 0, true) {
			t.Fatal("expected backfill page trigger")
		}
		loader.Finish()
	}
	if loader.MaybeTrigger(true, "c5", 50, 0, true) {
		t.Fatal("backfill cap must stop auto-trigger loop")
	}
	if calls != MaxAutoBackfillPages {
		t.Fatalf("calls = %d, want %d", calls, MaxAutoBackfillPages)
	}

	if ShouldShowJumpToLatest(true, 0, 500) {
		t.Fatal("Jump to latest must hide when AtEnd")
	}
	if ShouldShowJumpToLatest(false, 460, 500) {
		t.Fatal("Jump to latest must hide within 48px threshold")
	}
	if !ShouldShowJumpToLatest(false, 400, 500) {
		t.Fatal("Jump to latest must show beyond 48px threshold")
	}
	if NextFollowingEnd(true, 500, 490, 500, false) {
		t.Fatal("upward non-programmatic scroll >4px from bottom must detach")
	}
	if !NextFollowingEnd(false, 490, 497, 500, false) {
		t.Fatal("downward scroll within 4px of bottom must rearm")
	}

	opts := &markdown.Options{}
	lru := NewImageLRU(opts, 2)
	svg, err := ui.ParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="8" height="8"></svg>`))
	if err != nil {
		t.Fatalf("ParseSVG: %v", err)
	}
	lru.Put("u1", svg)
	lru.Put("u2", svg)
	evicted := lru.Put("u3", svg)
	if len(evicted) != 1 || evicted[0] != "u1" || lru.Len() != 2 {
		t.Fatalf("ImageLRU eviction = (%v, len=%d), want ([u1], 2)", evicted, lru.Len())
	}
	wrapped := lru.WrapLoadImage(func(url string) (ui.ImageSource, error) { return svg, nil })
	if _, err := wrapped("u4"); err != nil || lru.Len() != 2 {
		t.Fatalf("WrapLoadImage err=%v len=%d, want nil/2", err, lru.Len())
	}
	lru.Clear()
	if lru.Len() != 0 {
		t.Fatalf("ImageLRU after Clear len = %d, want 0", lru.Len())
	}
}

func TestRecoveryBannerQueueContextRingAndClosePanel(t *testing.T) {
	state := NewSessionState("s-full", "Full Surface")
	state.RecoveryBanner.Set(RecoveryBannerState{
		Visible: true,
		Phase:   "offer",
		Sessions: []RecoverySession{
			{SessionID: "old-1", Title: "Refactor API", Status: "resumable"},
			{SessionID: "old-2", Title: "Approve deploy", Status: "needs-you"},
		},
	})
	state.Queue.Set([]QueuedMessage{
		{ID: "q1", Text: "First follow-up"},
		{ID: "q2", Text: "Second follow-up"},
	})
	state.QueuePause.Set(QueuePauseState{Paused: true, Reason: "failed"})
	state.ContextUsage.Set(&ContextUsage{
		UsedTokens:   45000,
		WindowTokens: 100000,
		Percentage:   45,
		Categories: []ContextUsageCategory{
			{Name: "Messages", Tokens: 30000, Percentage: 30},
			{Name: "Tools", Tokens: 15000, Percentage: 15},
		},
	})
	state.UsageLimit.Set(UsageLimitNotice{
		Interrupted:    true,
		Reason:         "Turn interrupted",
		CanContinue:    true,
		CanSwitchAgent: true,
	})

	var resumedIDs []string
	var sentAll, resumedQueue bool
	actions := &CallbackActions{
		OnResumeRecovery: func(ids []string) { resumedIDs = ids },
		OnSendAllQueued:  func() { sentAll = true },
		OnResumeQueue:    func() { resumedQueue = true },
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens:  testChatTokens(),
			State:   state,
			Actions: actions,
		})
	}, 960, 760)
	tt.Frame()

	if _, ok := tt.Find("Chat header"); ok {
		t.Fatal("regular ChatView must not render a top Chat header bar")
	}
	if !tt.HasText("2 chats interrupted before restart") || !tt.HasText("Paused: failed") {
		t.Fatalf("expected recovery and queue pause chrome, texts=%v", tt.Texts())
	}
	if err := tt.Click("Resume interrupted chats"); err != nil {
		t.Fatalf("click Resume interrupted chats: %v", err)
	}
	if len(resumedIDs) != 1 || resumedIDs[0] != "old-1" {
		t.Fatalf("resumedIDs = %v, want [old-1]", resumedIDs)
	}
	if err := tt.Click("Resume queue"); err != nil {
		t.Fatalf("click Resume queue: %v", err)
	}
	if !resumedQueue || state.QueuePause.Peek().Paused {
		t.Fatal("expected queue pause resumed")
	}
	if err := tt.Click("Send all queued messages"); err != nil {
		t.Fatalf("click Send all queued messages: %v", err)
	}
	if !sentAll {
		t.Fatal("expected SendAllQueued callback fired")
	}
	assertReactiveClean(t, tt)
}

func TestMountBindingCompareAndSwap(t *testing.T) {
	state := NewSessionState("s-cas", "CAS test")
	var fakeCtx ui.Context

	cleanup1 := state.BindContext(&fakeCtx)
	if !state.HasMountedContext() {
		t.Fatal("expected mounted context after mount 1")
	}
	cleanup2 := state.BindContext(&fakeCtx)
	cleanup1()
	if !state.HasMountedContext() {
		t.Fatal("stale mount 1 cleanup must not clear newer mount 2 binding on reused *ui.Context")
	}
	cleanup2()
	if state.HasMountedContext() {
		t.Fatal("mount 2 cleanup must clear active binding")
	}

	id1 := state.NextAttachmentID("img")
	id2 := state.NextAttachmentID("img")
	state.AddAttachment(Attachment{ID: id1, Name: "a.png"})
	state.AddAttachment(Attachment{ID: id2, Name: "b.png"})
	state.RemoveAttachment(id1)
	id3 := state.NextAttachmentID("img")
	state.AddAttachment(Attachment{ID: id3, Name: "c.png"})
	if id3 == id1 || id3 == id2 {
		t.Fatalf("monotonic attachment IDs collided: %q, %q, %q", id1, id2, id3)
	}
	state.RemoveAttachment(id3)
	if rem := state.Attachments.Peek(); len(rem) != 1 || rem[0].ID != id2 {
		t.Fatalf("remaining attachments = %+v, want only %q", rem, id2)
	}

	cjk := strings.Repeat("你好世界", 60)
	snip := firstSnippetLines(cjk, 1)
	if !utf8.ValidString(snip) {
		t.Fatalf("firstSnippetLines split UTF-8 rune: %q", snip)
	}
	if got := utf8.RuneCountInString(snip); got != 183 {
		t.Fatalf("firstSnippetLines CJK rune count = %d, want 183 (180 + ...)", got)
	}
}

func TestZeroWebViewAndNoHardcodedColorsAST(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir chat: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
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
		for _, forbidden := range []string{
			".Hex(", "s.RGB(", "style.RGB(", "theme.RGB(", "s.RGBA(", "style.RGBA(",
		} {
			if strings.Contains(src, forbidden) {
				t.Errorf("%s contains forbidden color literal token %q", name, forbidden)
			}
		}
		if match := hexLiteral.FindString(src); match != "" {
			t.Errorf("%s contains hardcoded hex color literal %q", name, match)
		}

		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, data, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(path, "webview") || strings.Contains(path, "webkit") {
				t.Errorf("%s imports forbidden webview package %q", name, path)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "WebView" || sel.Sel.Name == "NewWebView" {
					t.Errorf("%s references forbidden selector .%s", name, sel.Sel.Name)
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("checked zero source files")
	}
}

func TestTopLoaderSyncPrependAndFollowEndMount(t *testing.T) {
	state := NewSessionState("s-toploader", "TopLoader Integration")
	for i := 1; i <= 30; i++ {
		state.AppendRow(NewMessageRow(
			fmt.Sprintf("m-%02d", i),
			fmt.Sprintf("t-%02d", i),
			RoleAssistant,
			fmt.Sprintf("Message body line %d\nsecond line\nthird line", i),
			false,
		))
	}
	state.HasOlderHistory.Set(true)
	state.OlderCursor.Set("c1")

	loadCalls := 0
	actions := &CallbackActions{
		OnLoadOlderHistory: func(cursor string, limit int) {
			loadCalls++
			older := []*MessageRow{
				NewMessageRow("old-"+cursor+"-1", "t-old", RoleUser, "Older prompt "+cursor, false),
			}
			hasMore := cursor == "c1"
			nextCur := ""
			if hasMore {
				nextCur = "c2"
			}
			state.PrependHistory(older, hasMore, nextCur)
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 720, 480)
	defer tt.Close()
	tt.Frame()

	if loadCalls != 0 {
		t.Fatalf("expected zero spurious top prefetch calls when bottom-anchored on mount, got %d", loadCalls)
	}
	if state.LoadingOlder.Peek() {
		t.Fatal("expected LoadingOlder false when bottom-anchored")
	}

	tt.Close()
	ttRemount := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 360, 480)
	defer ttRemount.Close()
	ttRemount.Frame()
	ttRemount.Advance(50 * time.Millisecond)

	if loadCalls != 0 {
		t.Fatalf("expected zero spurious top prefetch calls when bottom-anchored ChatView remounts, got %d", loadCalls)
	}

	state.Scroll.ScrollTo(0, 0)
	ttRemount.Frame()
	ttRemount.Frame()

	if loadCalls != 2 {
		t.Fatalf("expected 2 synchronous older history pages loaded after scrolling to top, got %d", loadCalls)
	}
	if state.LoadingOlder.Peek() {
		t.Fatal("expected LoadingOlder cleared (not wedged) after synchronous PrependHistory")
	}
	if state.HasOlderHistory.Peek() {
		t.Fatal("expected HasOlderHistory false after exhausting pages")
	}
	assertReactiveClean(t, ttRemount)
}

func TestComposerEditClearsHistoryCursorAndPickerSelectionMaxCaret(t *testing.T) {
	state := NewSessionState("s-comp", "Composer")
	state.History.Push("first prompt")
	state.History.Push("second prompt")

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 900, 640)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if state.Draft.String() != "second prompt" || !state.History.Browsing() {
		t.Fatalf("expected Up to recall second prompt, got draft=%q browsing=%v",
			state.Draft.String(), state.History.Browsing())
	}
	tt.Type("-edited")
	tt.Frame()
	if state.History.Browsing() {
		t.Fatal("expected user edit to reset HistoryRing cursor")
	}
	edited := state.Draft.String()
	if !strings.Contains(edited, "second prompt") || !strings.Contains(edited, "-edited") {
		t.Fatalf("expected edited draft to contain recalled prompt and edit, got %q", edited)
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if state.Draft.String() != edited {
		t.Fatalf("expected Down after edit not to wipe draft, got %q want %q", state.Draft.String(), edited)
	}

	state.Draft.Set("open @fi")
	tt.Frame()
	SyncPickerFromText(state.Picker, "open @fi", 8, func(_ PickerMode, _ string) []PickerItem {
		return []PickerItem{{ID: "f1", Kind: "file", Label: "file.go", InsertText: "@file.go"}}
	})
	picker := state.Picker
	res := HandleComposerKey(ui.KeyTab, 0, "open @fi", max(5, 8), false, true, state.History, picker)
	if res.Action != ComposerKeyPickerAccept || res.ReplaceStart != 5 || res.ReplaceEnd != 8 {
		t.Fatalf("expected ReplaceEnd=max(5,8)=8, got %+v", res)
	}
	assertReactiveClean(t, tt)
}

func TestAppendRowUpdatesMetadataAndRevealRowAfterTurnExpand(t *testing.T) {
	state := NewSessionState("s-meta", "Meta")
	r1 := NewMessageRow("m1", "t1", RoleAssistant, "Initial", true)
	state.AppendRow(r1)

	updated := NewMessageRow("m1", "t1", RoleAssistant, "Final", false)
	updated.OutlivesTurn = true
	updated.ExplainsTurn = true
	updated.ReportsFailure = true
	updated.EndsAnswer = true
	updated.HasReceipt = true
	updated.Receipt = &ResolutionReceipt{ID: "rcpt-1", Kind: "approval", Summary: "Allowed", Answer: "Once"}
	updated.TurnSummary = &TurnSummary{TurnID: "t1", Settled: true, TotalAdditions: 5, TotalDeletions: 2}
	updated.OpenUISource.Set("root = Text(\"updated\")")

	got := state.AppendRow(updated)
	if got != r1 {
		t.Fatal("expected AppendRow to preserve pointer identity")
	}
	if !r1.OutlivesTurn || !r1.ExplainsTurn || !r1.ReportsFailure || !r1.EndsAnswer || !r1.HasReceipt {
		t.Fatalf("expected turn-folding flags updated on existing row: %+v", r1)
	}
	if r1.Receipt == nil || r1.Receipt.ID != "rcpt-1" {
		t.Fatalf("expected Receipt updated on existing row, got %+v", r1.Receipt)
	}
	if r1.TurnSummary == nil || r1.TurnSummary.TotalAdditions != 5 {
		t.Fatalf("expected TurnSummary updated on existing row, got %+v", r1.TurnSummary)
	}
	if r1.OpenUISource.Peek() != "root = Text(\"updated\")" {
		t.Fatalf("expected OpenUISource updated on existing row, got %q", r1.OpenUISource.Peek())
	}

	s2 := NewSessionState("s-reveal", "Reveal")
	s2.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Ask", false))
	s2.AppendRow(NewMessageRow("w1", "t1", RoleTool, "Hidden work step", false))
	ans := NewMessageRow("a1", "t1", RoleAssistant, "Answer", false)
	ans.EndsAnswer = true
	s2.AppendRow(ans)
	s2.SettledTurns.Add("t1")

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: s2})
	}, 800, 600)
	defer tt.Close()
	tt.Frame()

	if !s2.RevealRow("w1") {
		t.Fatal("expected RevealRow(w1) to return true")
	}
	tt.Frame()
	if !s2.ExpandedTurns.PeekHas("t1") || !tt.HasText("Hidden work step") {
		t.Fatalf("expected folded turn expanded and revealed, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestOrcaChatTokensRadiiAndDualModeContrast(t *testing.T) {
	if ComposerRadius != 6 || ComposerInnerRadius != 4 {
		t.Fatalf("composer radii = (%v, %v), want (6, 4)", ComposerRadius, ComposerInnerRadius)
	}
	if ChatRadiusXS != 2 || ChatRadiusSM != 3 || ChatRadiusMD != 4 || ChatRadiusLG != 6 || ChatRadiusXL != 6 {
		t.Fatalf(
			"chat architectural radii = (%v, %v, %v, %v, %v), want (2, 3, 4, 6, 6)",
			ChatRadiusXS, ChatRadiusSM, ChatRadiusMD, ChatRadiusLG, ChatRadiusXL,
		)
	}

	darkPal := theme.DefaultDeriver().Derive(theme.CampbellInput())
	darkCT := resolveChatTokens(kit.Tokens{Palette: darkPal, Ruler: theme.DefaultLayoutRuler()}, DefaultFontScale)
	wantCanvas := theme.RGBA{R: 0x1C, G: 0x1C, B: 0x1C, A: 255}
	if darkCT.CanvasRGBA != wantCanvas {
		t.Fatalf("dark CanvasRGBA = %+v, want #1C1C1C", darkCT.CanvasRGBA)
	}
	for name, col := range map[string]struct {
		got  uint8
		want uint8
	}{
		"SheetBG":      {darkCT.SheetBG.R, 0x22},
		"ComposerBG":   {darkCT.ComposerBG.R, 0x24},
		"PopoverBG":    {darkCT.PopoverBG.R, 0x26},
		"UserBubbleBG": {darkCT.UserBubbleBG.R, 0x2A},
	} {
		if col.got != col.want || col.got <= darkCT.CanvasRGBA.R {
			t.Errorf("dark %s red channel = 0x%02X, want lifted 0x%02X above 0x1C", name, col.got, col.want)
		}
	}

	lightPal := theme.DefaultDeriver().Derive(theme.LightInput())
	lightCT := resolveChatTokens(kit.Tokens{Palette: lightPal, Ruler: theme.DefaultLayoutRuler()}, DefaultFontScale)
	if !lightCT.IsLight || lightCT.CanvasRGBA != (theme.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 255}) {
		t.Fatalf("light CanvasRGBA = %+v (isLight=%v), want #FFFFFF", lightCT.CanvasRGBA, lightCT.IsLight)
	}

	if darkCT.BodySize != 15 || darkCT.UISize != 14 || darkCT.CaptionSize != 13 || darkCT.MicroSize != 12 || darkCT.CodeSize != 13.5 {
		t.Fatalf(
			"default 15px chat type scale = (body=%v ui=%v cap=%v micro=%v code=%v), want (15 14 13 12 13.5)",
			darkCT.BodySize, darkCT.UISize, darkCT.CaptionSize, darkCT.MicroSize, darkCT.CodeSize,
		)
	}
	largeTok := testChatTokens()
	largeTok.UIFont.Size = 18
	largeCT := resolveChatTokens(largeTok, DefaultFontScale)
	if largeCT.BodySize != 18 || largeCT.UISize != 17 || largeCT.CaptionSize != 16 || largeCT.MicroSize != 15 {
		t.Fatalf(
			"custom 18px UIFont chat scale = (body=%v ui=%v cap=%v micro=%v), want (18 17 16 15)",
			largeCT.BodySize, largeCT.UISize, largeCT.CaptionSize, largeCT.MicroSize,
		)
	}
	zoomedCT := resolveChatTokens(testChatTokens(), 120)
	if zoomedCT.BodySize != 18 || zoomedCT.MicroSize <= darkCT.MicroSize {
		t.Fatalf("120%% scaled chat sizes = (body=%v micro=%v), want body=18 micro>12", zoomedCT.BodySize, zoomedCT.MicroSize)
	}
	minCT := resolveChatTokens(testChatTokens(), MinFontScale)
	if minCT.BodySize < 12 || minCT.MicroSize < 11 {
		t.Fatalf("85%% min chat sizes below floor: body=%v micro=%v", minCT.BodySize, minCT.MicroSize)
	}

	for _, mode := range []struct {
		name string
		ct   chatTokens
	}{
		{"dark", darkCT},
		{"light", lightCT},
	} {
		for _, pair := range []struct {
			label string
			fg    theme.RGBA
		}{
			{"BodyInk", theme.RGB(mode.ct.BodyInk.R, mode.ct.BodyInk.G, mode.ct.BodyInk.B)},
			{"StrongInk", theme.RGB(mode.ct.StrongInk.R, mode.ct.StrongInk.G, mode.ct.StrongInk.B)},
			{"ErrorInk", theme.RGB(mode.ct.ErrorInk.R, mode.ct.ErrorInk.G, mode.ct.ErrorInk.B)},
			{"WarnInk", theme.RGB(mode.ct.WarnInk.R, mode.ct.WarnInk.G, mode.ct.WarnInk.B)},
			{"SuccessInk", theme.RGB(mode.ct.SuccessInk.R, mode.ct.SuccessInk.G, mode.ct.SuccessInk.B)},
			{"LinkInk", theme.RGB(mode.ct.LinkInk.R, mode.ct.LinkInk.G, mode.ct.LinkInk.B)},
		} {
			if r := theme.ContrastRatio(pair.fg, mode.ct.CanvasRGBA); r < theme.MinContrastText {
				t.Errorf("%s %s contrast on canvas = %.2f < %.1f", mode.name, pair.label, r, theme.MinContrastText)
			}
		}
	}
}

func TestOrcaChromelessChromeFindJumpAndRail(t *testing.T) {
	state := NewSessionState("s-chrome", "Chrome Parity")
	state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Single prompt for rail", false))
	for i := 1; i <= 24; i++ {
		state.AppendRow(NewMessageRow(
			fmt.Sprintf("a%02d", i),
			"t1",
			RoleAssistant,
			fmt.Sprintf("Reply paragraph %d with needle token\nsecond line\nthird line", i),
			false,
		))
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 960, 640)
	defer tt.Close()
	tt.Frame()

	if _, ok := tt.Find("Chat header"); ok {
		t.Fatal("regular ChatView must not render a top Chat header bar")
	}
	if _, ok := tt.Find("Toggle find in chat"); ok {
		t.Fatal("chromeless chat must not render Toggle find in chat button")
	}
	if _, ok := tt.Find("Active agent codex"); ok {
		t.Fatal("chromeless chat must not render duplicate Active agent pill")
	}
	if _, ok := tt.Find("Chat settings"); ok {
		t.Fatal("chromeless chat must not render removed Chat settings button")
	}
	if _, ok := tt.Find("Split Right"); ok {
		t.Fatal("chromeless chat must not render removed Split Right button")
	}

	railRect, ok := tt.Find("Message rail")
	if !ok || railRect.W != 24 {
		t.Fatalf("expected quiet 24px Message rail at >=1 prompt, rect=%+v ok=%v", railRect, ok)
	}
	if _, ok := tt.Find("Rail item u1"); !ok {
		t.Fatal("expected Rail item u1 with single prompt")
	}

	state.ToggleFind(true)
	tt.Frame()
	findRect, ok := tt.Find("Find in chat bar")
	if !ok || findRect.W < 338 || findRect.W > 342 || findRect.X < 500 || findRect.Y > 80 {
		t.Fatalf("floating Find bar rect = %+v (ok=%v), want ~340px near top-right", findRect, ok)
	}
	RunTwoPhaseFind(state, nil, "needle", "")
	tt.Frame()
	if !tt.HasText("1/24") {
		t.Fatalf("expected 1/24 match counter in floating Find bar, texts=%v", tt.Texts())
	}
	state.CloseFind()
	tt.Frame()

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus Message input: %v", err)
	}
	state.Scroll.ScrollTo(0, 0)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected Jump to latest button FloatMotion enter to animate")
	}
	tt.Advance(220 * time.Millisecond)
	jumpRect, ok := tt.Find("Jump to latest")
	if !ok || jumpRect.W != 32 || jumpRect.H != 32 {
		t.Fatalf("Jump to latest rect = %+v (ok=%v), want 32x32 circle", jumpRect, ok)
	}
	vpRect, _ := tt.Find("Chat transcript viewport")
	if diff := (jumpRect.X + jumpRect.W/2) - (vpRect.X + vpRect.W/2); diff < -40 || diff > 40 {
		t.Fatalf("Jump to latest center %.1f not centered in viewport center %.1f",
			jumpRect.X+jumpRect.W/2, vpRect.X+vpRect.W/2)
	}
	if err := tt.Click("Jump to latest"); err != nil {
		t.Fatalf("click Jump to latest: %v", err)
	}
	tt.Frame()
	tt.Type("kept")
	tt.Frame()
	if state.Draft.String() != "kept" {
		t.Fatalf("KeepFocus Jump button stole composer focus: draft=%q", state.Draft.String())
	}

	tt.Resize(480, 640)
	tt.Frame()
	if _, ok := tt.Find("Message rail"); ok {
		t.Fatal("Message rail must hide below 512px width")
	}
	assertReactiveClean(t, tt)
}

func TestOrcaRichMessagesToolsPromptsStopAndLightbox(t *testing.T) {
	state := NewSessionState("s-orca-rich", "Rich Surface")
	u0 := NewMessageRow("u0", "t0", RoleAssistant, "Earlier answer", false)
	u1 := NewMessageRow("u1", "t1", RoleUser, "Inspect screenshot and spec", false)
	u1.Attachments = []Attachment{
		{ID: "img-1", Name: "shot.png", Path: "/tmp/shot.png", MimeType: "image/png"},
		{ID: "img-2", Name: "shot2.png", Path: "/tmp/shot2.png", MimeType: "image/png"},
		{ID: "file-1", Name: "spec.md", Path: "/tmp/spec.md", SizeBytes: 2048},
	}
	u1.Reply = &ReplyTarget{ID: "r0", MessageID: "u0", Author: RoleAssistant, AgentLabel: "Codex", Excerpt: "Earlier answer"}

	a1 := NewMessageRow("a1", "t1", RoleAssistant, "Checked the build.", false)
	a1.Tools.Set([]ToolBlock{
		{ID: "think-1", Kind: "thinking", Name: "thinking", Output: "Hidden chain of thought", Status: ToolStatusDone},
		{ID: "bash-1", Kind: "tool", Name: "bash", Command: "go test ./...", Output: "ok hidden-tool-output", Status: ToolStatusDone},
	})
	files := make([]DiffFileSummary, 6)
	for i := range files {
		files[i] = DiffFileSummary{
			Path:      fmt.Sprintf("pkg/f%d.go", i+1),
			Additions: i + 1,
			Deletions: 1,
			Patch:     "--- a/f.go\n+++ b/f.go\n@@ -1 +1 @@\n-old\n+new\n",
		}
	}
	a1.TurnSummary = &TurnSummary{TurnID: "t1", Settled: true, TotalAdditions: 21, TotalDeletions: 6, Files: files}
	state.AppendRow(u0)
	state.AppendRow(u1)
	state.AppendRow(a1)

	var rewoundID, forkedID, downloadedTitle, copiedTitle string
	stopped := false
	state.OnForkFromRow = func(rowID string) { forkedID = rowID }
	state.OnDownloadImage = func(img LightboxImage) { downloadedTitle = img.Title }
	state.OnCopyImage = func(img LightboxImage) { copiedTitle = img.Title }
	actions := &CallbackActions{
		OnRewindToMessage: func(id string) { rewoundID = id },
		OnStop:            func() { stopped = true },
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 960, 760)
	defer tt.Close()
	tt.Frame()

	if _, ok := tt.Find("Preview shot.png"); !ok {
		t.Fatal("expected image attachment tile in user bubble")
	}
	if _, ok := tt.Find("Open attachment spec.md"); !ok {
		t.Fatal("expected file attachment card in user bubble")
	}
	if _, ok := tt.Find("Quoted message from Codex"); !ok {
		t.Fatal("expected reply quote chip in user bubble")
	}
	if _, ok := tt.Find("Rewind to a1"); ok {
		t.Fatal("Rewind action must NOT appear on Assistant row")
	}
	if err := tt.Hover("User message u1"); err != nil {
		t.Fatalf("hover User message u1: %v", err)
	}
	if err := tt.Click("Rewind to u1"); err != nil {
		t.Fatalf("click Rewind to u1: %v", err)
	}
	if rewoundID != "u1" {
		t.Fatalf("rewoundID = %q, want u1", rewoundID)
	}
	if err := tt.Click("Fork from a1"); err != nil {
		t.Fatalf("click Fork from a1: %v", err)
	}
	if forkedID != "a1" {
		t.Fatalf("forkedID = %q, want a1", forkedID)
	}

	if tt.HasText("Hidden chain of thought") || tt.HasText("ok hidden-tool-output") {
		t.Fatal("expected ReasoningRow and ToolLine collapsed by default")
	}
	if err := tt.Click("Tool run 1 thought \u00b7 Ran 1 command"); err != nil {
		t.Fatalf("expand ToolRun: %v", err)
	}
	tt.Advance(220 * time.Millisecond)
	if err := tt.Click("Thought"); err != nil {
		t.Fatalf("expand ReasoningRow: %v", err)
	}
	tt.Advance(220 * time.Millisecond)
	if err := tt.Click("Ran go test ./..."); err != nil {
		t.Fatalf("expand ToolLine: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Hidden chain of thought") || !tt.HasText("ok hidden-tool-output") {
		t.Fatalf("expected expanded reasoning and tool output, texts=%v", tt.Texts())
	}

	if !tt.HasText("6 files changed") || !tt.HasText("f1.go") || !tt.HasText("f5.go") || tt.HasText("f6.go") {
		t.Fatalf("expected open-by-default TurnDiffRollup capped at 5 files, texts=%v", tt.Texts())
	}
	state.ScrollToEnd()
	tt.Frame()
	if err := tt.Click("Show 1 more"); err != nil {
		t.Fatalf("click Show 1 more: %v", err)
	}
	tt.Frame()
	if !tt.HasText("f6.go") {
		t.Fatal("expected f6.go visible after clicking Show 1 more")
	}

	state.Busy.Set(true)
	tt.Frame()
	if _, ok := tt.Find("Send message"); ok {
		t.Fatal("busy empty composer must morph Send into Stop (no dual buttons)")
	}
	if stopRect, ok := tt.Find("Stop generation"); !ok || stopRect.W != 32 || stopRect.H != 32 {
		t.Fatalf("Stop generation rect = %+v (ok=%v), want 32x32", stopRect, ok)
	}
	if err := tt.Click("Stop generation"); err != nil {
		t.Fatalf("click Stop generation: %v", err)
	}
	if !stopped {
		t.Fatal("expected OnStop callback fired")
	}
	state.Draft.Set("steer now")
	tt.Frame()
	if _, ok := tt.Find("Stop generation"); ok {
		t.Fatal("busy composer with draft must morph Stop back into Send/Steer")
	}
	if _, ok := tt.Find("Send message"); !ok {
		t.Fatal("expected Send message button when busy with draft")
	}
	state.Draft.Set("")
	state.Busy.Set(false)

	approvalReq := &PromptRequest{ID: "ap-1", Kind: "approval", Title: "Write file", Summary: "Update config"}
	state.ActivePrompt.Set(approvalReq)
	tt.Frame()
	if !tt.HasText("Decline") || !tt.HasText("Allow \u21b5") {
		t.Fatalf("expected monochrome approval actions, texts=%v", tt.Texts())
	}
	state.PromptCardStateFor(approvalReq).DeclineFeedback.Set("Not now")
	tt.Frame()
	if !tt.HasText("Cancel Esc") || !tt.HasText("Decline \u21b5") || tt.HasText("Allow \u21b5") {
		t.Fatalf("expected typed decline feedback to swap approval footer, texts=%v", tt.Texts())
	}

	state.ActivePrompt.Set(&PromptRequest{
		ID:   "qu-1",
		Kind: "question",
		Questions: []PromptQuestion{
			{ID: "s1", Prompt: "First choice", Options: []PromptOption{{ID: "o1", Label: "One", Recommended: true}}},
			{ID: "s2", Prompt: "Second choice", Options: []PromptOption{{ID: "o2", Label: "Two"}}},
		},
	})
	tt.Frame()
	if !tt.HasText("1 of 2") || !tt.HasText("Recommended") {
		t.Fatalf("expected soft-header question card with 1 of 2 and Recommended, texts=%v", tt.Texts())
	}
	if err := tt.Click("Next question"); err != nil {
		t.Fatalf("click Next question: %v", err)
	}
	tt.Frame()
	if !tt.HasText("2 of 2") || !tt.HasText("Second choice") {
		t.Fatalf("expected step 2 of 2 after Next question, texts=%v", tt.Texts())
	}
	state.ActivePrompt.Set(nil)
	state.Scroll.ScrollTo(0, 0)
	tt.Frame()

	if err := tt.Click("Preview shot.png"); err != nil {
		t.Fatalf("open lightbox from user attachment: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Image lightbox"); !ok || !tt.HasText("1 / 2") {
		t.Fatalf("expected frameless lightbox gallery at 1 / 2, texts=%v", tt.Texts())
	}
	if err := tt.Click("Next image"); err != nil {
		t.Fatalf("click Next image: %v", err)
	}
	tt.Frame()
	if !tt.HasText("2 / 2") {
		t.Fatalf("expected gallery advanced to 2 / 2, texts=%v", tt.Texts())
	}
	if err := tt.Click("Download image"); err != nil {
		t.Fatalf("click Download image: %v", err)
	}
	if err := tt.Click("Copy image as PNG"); err != nil {
		t.Fatalf("click Copy image as PNG: %v", err)
	}
	if downloadedTitle != "shot2.png" || copiedTitle != "shot2.png" {
		t.Fatalf("lightbox actions = (download=%q, copy=%q), want shot2.png", downloadedTitle, copiedTitle)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if state.Lightbox.Peek() != nil {
		t.Fatal("expected Escape to close lightbox")
	}
	assertReactiveClean(t, tt)
}

func TestChatViewZhCNLocalizationIgnoresEnglishTitle(t *testing.T) {
	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN

	state := NewSessionState("s-zh", "NeoWarp · main")
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: zhToks, State: state})
	}, 960, 640)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Enter 发送 · @ 引用文件 · / 输入命令") || !tt.HasText("Codex · 默认") {
		t.Fatalf("expected zh-CN empty state hints despite English title; texts=%v", tt.Texts())
	}
	if _, ok := tt.Find("Chat header"); ok {
		t.Fatal("regular zh-CN ChatView must not render top Chat header bar")
	}

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("open model picker: %v", err)
	}
	tt.Frame()
	if !tt.HasText("默认") {
		t.Fatalf("expected zh-CN '默认' in model picker; texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestPromptCardD3ThreeScopeAndFeedbackBehavior(t *testing.T) {
	req := &PromptRequest{
		ID:             "prm-d3-1",
		Kind:           "approval",
		Title:          "Run tests",
		Summary:        "Execute go test on workspace",
		CommandPreview: "go test ./...",
		RiskLevel:      "L2",
		AllowSession:   true,
		AllowProject:   true,
	}

	cs := NewPromptCardState(req)
	if out := HandlePromptKey(cs, ui.KeyEvent{Key: ui.Key1}); !out.Resolved ||
		out.Resolution.Decision != "allow" || out.Resolution.Scope != PromptScopeOnce {
		t.Fatalf("digit 1 = %+v, want allow/once", out)
	}
	if out := HandlePromptKey(cs, ui.KeyEvent{Key: ui.Key2}); !out.Resolved ||
		out.Resolution.Decision != "allow" || out.Resolution.Scope != PromptScopeSession {
		t.Fatalf("digit 2 = %+v, want allow/session", out)
	}
	if out := HandlePromptKey(cs, ui.KeyEvent{Key: ui.Key3}); !out.Resolved ||
		out.Resolution.Decision != "allow" || out.Resolution.Scope != PromptScopeProject {
		t.Fatalf("digit 3 = %+v, want allow/project", out)
	}
	if out := HandlePromptKey(cs, ui.KeyEvent{Key: ui.Key4}); !out.Resolved ||
		out.Resolution.Decision != "deny" || out.Resolution.DeclineFeedback != "" {
		t.Fatalf("digit 4 = %+v, want empty-feedback deny", out)
	}

	var got []PromptResolution
	state := NewSessionState("s-d3", "D3 Chat")
	state.ActivePrompt.Set(req)
	actions := &CallbackActions{
		OnResolvePrompt: func(res PromptResolution) {
			got = append(got, res)
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	for _, want := range []string{"Decline", "This Session", "This Project", "Once"} {
		if !tt.HasText(want) {
			t.Fatalf("expected D3 scope button text %q, texts=%v", want, tt.Texts())
		}
	}

	if err := tt.Click("Allow for project"); err != nil {
		t.Fatalf("click Allow for project: %v", err)
	}
	tt.Frame()
	if len(got) != 1 || got[0].Decision != "allow" || got[0].Scope != PromptScopeProject || got[0].Prompt != req {
		t.Fatalf("project resolve = %+v, want allow/project with Prompt snapshot", got)
	}
	if state.ActivePrompt.Peek() != nil {
		t.Fatal("expected ActivePrompt cleared after resolve")
	}

	state.ActivePrompt.Set(req)
	tt.Frame()
	if err := tt.Click("Allow for session"); err != nil {
		t.Fatalf("click Allow for session: %v", err)
	}
	tt.Frame()
	if len(got) != 2 || got[1].Decision != "allow" || got[1].Scope != PromptScopeSession {
		t.Fatalf("session resolve = %+v, want allow/session", got)
	}

	state.ActivePrompt.Set(req)
	tt.Frame()
	if err := tt.Click("Decline prompt"); err != nil {
		t.Fatalf("click empty Decline prompt: %v", err)
	}
	tt.Frame()
	if len(got) != 3 || got[2].Decision != "deny" || got[2].DeclineFeedback != "" {
		t.Fatalf("empty decline = %+v, want deny with empty feedback", got)
	}

	state.ActivePrompt.Set(req)
	tt.Frame()
	state.PromptCardStateFor(req).DeclineFeedback.Set("use -short instead")
	tt.Frame()
	if err := tt.Click("Decline prompt"); err != nil {
		t.Fatalf("click feedback Decline prompt: %v", err)
	}
	tt.Frame()
	if len(got) != 4 || got[3].Decision != "deny" || got[3].DeclineFeedback != "use -short instead" {
		t.Fatalf("feedback decline = %+v, want deny with feedback", got)
	}
	assertReactiveClean(t, tt)

	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN
	zhState := NewSessionState("s-d3-zh", "D3 ZH")
	zhState.ActivePrompt.Set(req)
	ttZH := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: zhToks, State: zhState, Actions: actions})
	}, 960, 720)
	defer ttZH.Close()
	ttZH.Frame()
	for _, want := range []string{"拒绝", "本会话", "本项目", "仅这次"} {
		if !ttZH.HasText(want) {
			t.Fatalf("expected zh-CN D3 scope label %q, texts=%v", want, ttZH.Texts())
		}
	}
	if _, ok := ttZH.Find("Allow for project"); !ok {
		t.Fatal("expected English a11y label 'Allow for project' preserved in zh-CN")
	}
	assertReactiveClean(t, ttZH)
}

func TestCrossRowWorkRunFoldingAndPromptWizardAndToolCleanLabels(t *testing.T) {
	u1 := NewMessageRow("u1", "t1", RoleUser, "Inspect files", false)
	r1 := NewMessageRow("r1", "t1", RoleReasoning, "First thought", false)
	t1 := NewMessageRow("t1-1", "t1", RoleTool, "", false)
	t1.Tools.Set([]ToolBlock{{ID: "tb1", Kind: "tool", Name: "read_file", Summary: "read_file SKILL.md", Status: ToolStatusDone}})
	t2 := NewMessageRow("t1-2", "t1", RoleTool, "", false)
	t2.Tools.Set([]ToolBlock{{ID: "tb2", Kind: "tool", Name: "run_command", Command: "git status", Output: "err", Status: ToolStatusFailed}})
	a1 := NewMessageRow("a1", "t1", RoleAssistant, "Done checking.", false)

	rows := []*MessageRow{u1, r1, t1, t2, a1}
	fold := ComputeTurnFold(rows, nil, nil)
	if !fold.WorkRuns.HiddenRowIDs["t1-1"] || !fold.WorkRuns.HiddenRowIDs["t1-2"] {
		t.Fatalf("expected consecutive reasoning+tool rows collapsed into work run, hidden=%v", fold.WorkRuns.HiddenRowIDs)
	}
	grp, ok := fold.WorkRuns.RunsByAnchor["r1"]
	if !ok || len(grp.Rows) != 3 || len(grp.Blocks) != 3 {
		t.Fatalf("expected work run anchored on r1 with 3 rows/blocks, got %+v (ok=%v)", grp, ok)
	}
	if !fold.ActionHolderIDs["a1"] {
		t.Fatalf("expected a1 to hold turn action bar, holders=%v", fold.ActionHolderIDs)
	}

	target, _ := formatToolTarget("Reading", "正在读取", ToolBlock{Name: "read_file", Summary: "read_file SKILL.md"})
	if target != "SKILL.md" {
		t.Fatalf("formatToolTarget duplicated raw tool name: got %q want %q", target, "SKILL.md")
	}

	qReq := &PromptRequest{
		ID:   "q-skip",
		Kind: "question",
		Questions: []PromptQuestion{
			{ID: "q1", Prompt: "Step 1", Options: []PromptOption{{ID: "o1", Label: "A"}}},
			{ID: "q2", Prompt: "Step 2", Options: []PromptOption{{ID: "o2", Label: "B"}}},
			{ID: "q3", Prompt: "Step 3", Options: []PromptOption{{ID: "o3", Label: "C"}}},
		},
	}
	cs := NewPromptCardState(qReq)
	cs.PickOption(0)
	cs.Step(1)
	if cs.hasCurrentQuestionAnswer() {
		t.Fatal("unanswered step 2 must report hasCurrentQuestionAnswer() == false (show Skip, not Next)")
	}

	acs := NewPromptCardState(&PromptRequest{ID: "a-esc", Kind: "approval", Title: "Approve"})
	acs.DeclineFeedback.Set("wait")
	out := HandlePromptKey(acs, ui.KeyEvent{Key: ui.KeyEscape})
	if !out.Handled || acs.DeclineFeedback.Peek() != "" || acs.Collapsed.Peek() {
		t.Fatalf("Esc with decline feedback must clear feedback without collapsing: out=%+v fb=%q collapsed=%v",
			out, acs.DeclineFeedback.Peek(), acs.Collapsed.Peek())
	}
}

func TestSlashPickerGroupingSkillPrefixLimitAndUnixPathPills(t *testing.T) {
	mode, start, q, ok := DetectPickerTrigger("  /ctx", 6)
	if !ok || mode != PickerSlash || start != 2 || q != "ctx" {
		t.Fatalf("leading spaces before / must trigger PickerSlash: ok=%v mode=%v start=%d q=%q", ok, mode, start, q)
	}
	mode, start, q, ok = DetectPickerTrigger("/skill-a /", 10)
	if !ok || mode != PickerSlash || start != 9 || q != "" {
		t.Fatalf("chained / after skill must trigger PickerSlash: ok=%v mode=%v start=%d q=%q", ok, mode, start, q)
	}
	mode, start, q, ok = DetectPickerTrigger("/skill-a /deb", 13)
	if !ok || mode != PickerSlash || start != 9 || q != "deb" {
		t.Fatalf("chained /query after skill must trigger PickerSlash: ok=%v mode=%v start=%d q=%q", ok, mode, start, q)
	}
	midText := "请用 /code"
	mode, start, q, ok = DetectPickerTrigger(midText, len([]rune(midText)))
	if !ok || mode != PickerSlash || start != 3 || q != "code" {
		t.Fatalf("mid-sentence space+/ must trigger PickerSlash: ok=%v mode=%v start=%d q=%q", ok, mode, start, q)
	}
	for _, nonSlash := range []string{"check /etc/hosts", "/etc/hosts", "src/main.go", "https://example.com", "是/否"} {
		if m, _, _, trig := DetectPickerTrigger(nonSlash, len([]rune(nonSlash))); trig {
			t.Fatalf("path/URL/non-boundary %q must not trigger picker, got mode=%v", nonSlash, m)
		}
	}
	atPath := "open @src/main.go"
	mode, start, q, ok = DetectPickerTrigger(atPath, len([]rune(atPath)))
	if !ok || mode != PickerAt || start != 5 || q != "src/main.go" {
		t.Fatalf("@ path containing / must still trigger PickerAt: ok=%v mode=%v start=%d q=%q", ok, mode, start, q)
	}

	cands := make([]PickerItem, 0, 62)
	cands = append(cands,
		PickerItem{ID: "c1", Kind: "command", Label: "/compact", Detail: "Summarize"},
		PickerItem{ID: "c2", Kind: "command", Label: "/clear", Detail: "Reset"},
		PickerItem{ID: "e1", Kind: "extension", Label: "/context", Detail: "Inspect context"},
		PickerItem{ID: "e2", Kind: "extension", Label: "/metis-config", Detail: "Configure"},
		PickerItem{ID: "s1", Kind: "skill", Label: "/skill:code-review", Detail: "Review code"},
		PickerItem{ID: "s2", Kind: "skill", Label: "/skill:debugging", Detail: "Debug code"},
	)
	for i := 0; i < 56; i++ {
		cands = append(cands, PickerItem{
			ID: fmt.Sprintf("extra-%d", i), Kind: "skill",
			Label: fmt.Sprintf("/skill:extra-%02d", i), Detail: "Extra skill",
		})
	}
	all := FilterPickerItems(PickerSlash, "", cands)
	if len(all) != len(cands) {
		t.Fatalf("empty slash query truncated at %d, want all %d items", len(all), len(cands))
	}

	p := NewPickerState()
	prov := func(m PickerMode, _ string) []PickerItem {
		if m == PickerSlash {
			return cands[:6]
		}
		return nil
	}
	SyncPickerFromText(p, "check /", 7, prov)
	if !p.Open.Peek() || p.Mode.Peek() != PickerSlash || len(p.Items.Peek()) != 6 {
		t.Fatalf("mid-sentence space+/ must open slash picker: open=%v mode=%v items=%d",
			p.Open.Peek(), p.Mode.Peek(), len(p.Items.Peek()))
	}
	SyncPickerFromText(p, "check /etc", 10, prov)
	if p.Open.Peek() || p.Mode.Peek() != PickerNone {
		t.Fatalf("unmatched mid-sentence /etc must close picker cleanly: open=%v mode=%v", p.Open.Peek(), p.Mode.Peek())
	}
	SyncPickerFromText(p, "/skill:code-review /zzz", 23, prov)
	if !p.Open.Peek() || p.Mode.Peek() != PickerSlash || len(p.Items.Peek()) != 0 {
		t.Fatalf("chained leading slash query with no match must keep empty-state open: open=%v mode=%v items=%d",
			p.Open.Peek(), p.Mode.Peek(), len(p.Items.Peek()))
	}

	filtered := FilterPickerItems(PickerSlash, "co", cands)
	seenGroups := map[string]bool{}
	lastGroup := ""
	for _, it := range filtered {
		g := pickerSlashGroup(it.Kind)
		if g != lastGroup {
			if seenGroups[g] {
				t.Fatalf("duplicate slash picker group heading %q in filtered order: %+v", g, filtered)
			}
			seenGroups[g] = true
			lastGroup = g
		}
	}

	codeHits := FilterPickerItems(PickerSlash, "code", cands)
	if len(codeHits) < 2 || codeHits[0].Label != "/skill:code-review" {
		t.Fatalf("expected /skill:code-review prefix-ranked first on query 'code', got %+v", codeHits)
	}

	pathPills := ComputeComposerPillRanges("check /etc/hosts and /home/xu/a.go with /plan", testChatTokens())
	if len(pathPills) != 1 {
		t.Fatalf("Unix paths must not be highlighted as slash pills; got %d pills: %+v", len(pathPills), pathPills)
	}
}

func TestSkillReadPresentationAndIcon(t *testing.T) {
	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN
	enToks := testChatTokens()
	enToks.Locale = config.LocaleEN

	skillBlk := ToolBlock{
		ID:      "sk1",
		Kind:    "tool",
		Name:    "read_file",
		Path:    "/home/xu/.pi/agent/skills/github/SKILL.md",
		Summary: "read_file /home/xu/.pi/agent/skills/github/SKILL.md",
		Status:  ToolStatusDone,
	}
	pres := resolveToolBlockPresentation(zhToks, skillBlk)
	if pres.iconName != icons.Skill {
		t.Fatalf("skill read icon = %q, want %q", pres.iconName, icons.Skill)
	}
	if pres.displayVerb != "已读取SKILL" {
		t.Fatalf("zh skill read verb = %q, want %q", pres.displayVerb, "已读取SKILL")
	}
	if presEN := resolveToolBlockPresentation(enToks, skillBlk); presEN.displayVerb != "Read SKILL" {
		t.Fatalf("en skill read verb = %q, want %q", presEN.displayVerb, "Read SKILL")
	}
	if pres.linkLabel != "github" || pres.target != "github" {
		t.Fatalf("skill read label/target = (%q, %q), want (github, github)", pres.linkLabel, pres.target)
	}
	if pres.linkPath != skillBlk.Path {
		t.Fatalf("skill read linkPath = %q, want %q", pres.linkPath, skillBlk.Path)
	}

	fmBlk := ToolBlock{
		ID:     "sk2",
		Kind:   "tool",
		Name:   "read_file",
		Path:   `C:\Users\dev\.gemini\builtin\skills\antigravity_guide\SKILL.md`,
		Output: "1: ---\n2: name: \"antigravity-guide\"\n3: description: guide\n4: ---\n",
		Status: ToolStatusDone,
	}
	fmPres := resolveToolBlockPresentation(zhToks, fmBlk)
	if fmPres.linkLabel != "antigravity-guide" || fmPres.iconName != icons.Skill || fmPres.displayVerb != "已读取SKILL" {
		t.Fatalf("frontmatter skill = (%q, %q, %q)", fmPres.linkLabel, fmPres.iconName, fmPres.displayVerb)
	}

	liveBlk := skillBlk
	liveBlk.Status = ToolStatusRunning
	liveLbl, liveIcon := formatLiveStepStatus(zhToks, liveBlk)
	if liveLbl != "正在读取SKILL github" || liveIcon != icons.Skill {
		t.Fatalf("live skill status = (%q, %q), want (%q, %q)", liveLbl, liveIcon, "正在读取SKILL github", icons.Skill)
	}
	if liveEN, _ := formatLiveStepStatus(enToks, liveBlk); liveEN != "Reading SKILL github" {
		t.Fatalf("en live skill status = %q, want %q", liveEN, "Reading SKILL github")
	}

	editSkill := ToolBlock{ID: "ed1", Kind: "tool", Name: "edit_file", Path: skillBlk.Path, Status: ToolStatusDone}
	if got := toolBlockIcon(editSkill); got != icons.StepEdit {
		t.Fatalf("editing SKILL.md icon = %q, want %q", got, icons.StepEdit)
	}

	normalRead := ToolBlock{ID: "rd1", Kind: "tool", Name: "read_file", Path: "/repo/README.md", Status: ToolStatusDone}
	if got := toolBlockIcon(normalRead); got != icons.StepRead {
		t.Fatalf("normal read icon = %q, want %q", got, icons.StepRead)
	}

	repoRefRead := ToolBlock{
		ID:     "rd-ref",
		Kind:   "tool",
		Name:   "read_file",
		Path:   `D:\dev\NeoWarp\references\bloub\README.md`,
		Status: ToolStatusDone,
	}
	if pres := resolveToolBlockPresentation(zhToks, repoRefRead); pres.iconName != icons.StepRead || pres.linkLabel != "" {
		t.Fatalf("non-skill references read misclassified as skill: icon=%q label=%q", pres.iconName, pres.linkLabel)
	}

	skillRefBlk := ToolBlock{
		ID:      "sk-ref-1",
		Kind:    "tool",
		Name:    "read_file",
		Path:    "/home/xu/project/autoscientist/Kvasir-agent/skills/delphi-idea-spark/references/manual-flow.md",
		Summary: "read_file /home/xu/project/autoscientist/Kvasir-agent/skills/delphi-idea-spark/references/manual-flow.md",
		Line:    1,
		EndLine: 46,
		Output:  "1: ---\n2: name: wrong-frontmatter-override\n3: ---\n",
		Status:  ToolStatusDone,
	}
	refPres := resolveToolBlockPresentation(zhToks, skillRefBlk)
	if refPres.iconName != icons.Skill {
		t.Fatalf("skill reference icon = %q, want %q", refPres.iconName, icons.Skill)
	}
	if refPres.displayVerb != "已读取SKILL" {
		t.Fatalf("zh skill reference verb = %q, want %q", refPres.displayVerb, "已读取SKILL")
	}
	if refPresEN := resolveToolBlockPresentation(enToks, skillRefBlk); refPresEN.displayVerb != "Read SKILL" {
		t.Fatalf("en skill reference verb = %q, want %q", refPresEN.displayVerb, "Read SKILL")
	}
	wantRefLabel := "delphi-idea-spark: manual-flow.md"
	if refPres.linkLabel != wantRefLabel || refPres.target != wantRefLabel {
		t.Fatalf("skill reference label/target = (%q, %q), want (%q, %q)",
			refPres.linkLabel, refPres.target, wantRefLabel, wantRefLabel)
	}
	if refPres.linkPath != skillRefBlk.Path {
		t.Fatalf("skill reference linkPath = %q, want %q", refPres.linkPath, skillRefBlk.Path)
	}

	liveRefBlk := skillRefBlk
	liveRefBlk.Status = ToolStatusRunning
	if lbl, ic := formatLiveStepStatus(zhToks, liveRefBlk); lbl != "正在读取SKILL "+wantRefLabel || ic != icons.Skill {
		t.Fatalf("live skill reference = (%q, %q), want (%q, %q)", lbl, ic, "正在读取SKILL "+wantRefLabel, icons.Skill)
	}

	nestedWinRef := ToolBlock{
		ID:     "sk-ref-2",
		Kind:   "tool",
		Name:   "read_file",
		Path:   `C:\Users\dev\.codex\skills\.system\debugging\references\guides\runtime.md`,
		Status: ToolStatusDone,
	}
	nestedPres := resolveToolBlockPresentation(zhToks, nestedWinRef)
	if nestedPres.iconName != icons.Skill || nestedPres.linkLabel != "debugging: guides/runtime.md" {
		t.Fatalf("nested skill reference = (icon=%q, label=%q)", nestedPres.iconName, nestedPres.linkLabel)
	}

	editSkillRef := ToolBlock{ID: "ed-ref", Kind: "tool", Name: "edit_file", Path: skillRefBlk.Path, Status: ToolStatusDone}
	if got := toolBlockIcon(editSkillRef); got != icons.StepEdit {
		t.Fatalf("editing skill reference icon = %q, want %q", got, icons.StepEdit)
	}

	var opened string
	var openedLine int
	state := NewSessionState("s-skill-read", "Skill Read")
	row := NewMessageRow("t-skill", "turn-1", RoleTool, "", false)
	row.Tools.Set([]ToolBlock{skillBlk, skillRefBlk})
	state.AppendRow(row)
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens: zhToks,
			State:  state,
			Actions: &CallbackActions{
				OnOpenFile: func(p string, ln int) {
					opened = p
					openedLine = ln
				},
			},
		})
	}, 900, 600)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("Tool run Read 2 files"); err != nil {
		t.Fatalf("expand skill tool run: %v", err)
	}
	tt.Advance(500 * time.Millisecond)

	hasGithub := false
	hasRefLabel := false
	hasRawSkillMD := false
	hasBareRefDoc := false
	for _, txt := range tt.Texts() {
		switch txt {
		case "github":
			hasGithub = true
		case wantRefLabel:
			hasRefLabel = true
		case "SKILL.md":
			hasRawSkillMD = true
		case "manual-flow.md":
			hasBareRefDoc = true
		}
	}
	if !hasGithub || !hasRefLabel || hasRawSkillMD || hasBareRefDoc || !tt.HasText("已读取SKILL") {
		t.Fatalf("unexpected rendered skill texts (github=%v ref=%v rawSkill=%v bareRef=%v): %v",
			hasGithub, hasRefLabel, hasRawSkillMD, hasBareRefDoc, tt.Texts())
	}
	if err := tt.Click("Open " + skillBlk.Path); err != nil {
		t.Fatalf("click skill file link: %v", err)
	}
	if opened != skillBlk.Path {
		t.Fatalf("opened path = %q, want %q", opened, skillBlk.Path)
	}
	if err := tt.Click("Open " + skillRefBlk.Path); err != nil {
		t.Fatalf("click skill reference link: %v", err)
	}
	if opened != skillRefBlk.Path || openedLine != 1 {
		t.Fatalf("opened ref = (%q, %d), want (%q, 1)", opened, openedLine, skillRefBlk.Path)
	}
	assertReactiveClean(t, tt)
}

func TestSwarmStepVerbsIconsAndWaitingActivityLine(t *testing.T) {
	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN
	enToks := testChatTokens()
	enToks.Locale = config.LocaleEN

	for _, blk := range []ToolBlock{
		{ID: "sw-st-1", Kind: "tool", Name: "swarm_status", Summary: "swarm_status", Status: ToolStatusDone},
		{ID: "sw-st-2", Kind: "tool", Name: "swarm", Summary: "status", Status: ToolStatusDone},
		{ID: "sw-st-3", Kind: "tool", Name: "default_api:swarm", Summary: "swarm status", Status: ToolStatusDone},
	} {
		pZH := resolveToolBlockPresentation(zhToks, blk)
		if pZH.displayVerb != "已获取集群状态" || pZH.target != "" || pZH.iconName != icons.SwarmView {
			t.Fatalf("zh swarm status %s = %+v, want 已获取集群状态 / empty target / SwarmView", blk.ID, pZH)
		}
		pEN := resolveToolBlockPresentation(enToks, blk)
		if pEN.displayVerb != "Got swarm status" || pEN.target != "" || pEN.iconName != icons.SwarmView {
			t.Fatalf("en swarm status %s = %+v, want Got swarm status / empty target / SwarmView", blk.ID, pEN)
		}
		live := blk
		live.Status = ToolStatusRunning
		if lbl, ic := formatLiveStepStatus(zhToks, live); lbl != "正在获取集群状态" || ic != icons.SwarmView {
			t.Fatalf("zh live swarm status %s = (%q, %q)", blk.ID, lbl, ic)
		}
		if lbl, ic := formatLiveStepStatus(enToks, live); lbl != "Getting swarm status" || ic != icons.SwarmView {
			t.Fatalf("en live swarm status %s = (%q, %q)", blk.ID, lbl, ic)
		}
	}

	nonSwarmStatus := ToolBlock{ID: "git-st", Kind: "tool", Name: "status", Summary: "status", Status: ToolStatusDone}
	if p := resolveToolBlockPresentation(zhToks, nonSwarmStatus); p.displayVerb == "已获取集群状态" || p.iconName == icons.SwarmView {
		t.Fatalf("non-swarm status tool must not be treated as swarm status: %+v", p)
	}

	swarmCases := []struct {
		name     string
		wantZH   string
		wantEN   string
		wantIcon string
	}{
		{"read_board", "已读取消息板", "Read board", icons.SwarmView},
		{"default_api:read_board", "已读取消息板", "Read board", icons.SwarmView},
		{"post_message", "已发送到消息板", "Posted to board", icons.SwarmView},
		{"swarm_wait", "已等待集群", "Waited on swarm", icons.SwarmView},
		{"swarm", "已运行", "Ran", icons.SwarmView},
	}
	for _, tc := range swarmCases {
		blk := ToolBlock{ID: "sw-" + tc.name, Kind: "tool", Name: tc.name, Summary: tc.name, Status: ToolStatusDone}
		pZH := resolveToolBlockPresentation(zhToks, blk)
		pEN := resolveToolBlockPresentation(enToks, blk)
		if pZH.displayVerb != tc.wantZH || pEN.displayVerb != tc.wantEN || pZH.iconName != tc.wantIcon {
			t.Fatalf("%s presentation = zh(%q,%q) en(%q), want zh(%q,%q) en(%q)",
				tc.name, pZH.displayVerb, pZH.iconName, pEN.displayVerb, tc.wantZH, tc.wantIcon, tc.wantEN)
		}
	}

	state := NewSessionState("s-wait", "Wait")
	state.Busy.Set(true)
	ans := NewMessageRow("a1", "t1", RoleAssistant, "Swarm workers are running.", true)
	state.AppendRow(ans)
	if got := deriveActivityLine(zhToks, state); got != "处理中…" {
		t.Fatalf("without swarm/subagent, activity = %q, want 处理中…", got)
	}

	state.SwarmActive.Set(true)
	if got := deriveActivityLine(zhToks, state); got != "等待中…" {
		t.Fatalf("with SwarmActive, zh activity = %q, want 等待中…", got)
	}
	if got := deriveActivityLine(enToks, state); got != "Waiting…" {
		t.Fatalf("with SwarmActive, en activity = %q, want Waiting…", got)
	}

	toolRow := NewMessageRow("m-tool", "t1", RoleTool, "", true)
	toolRow.SetTools([]ToolBlock{{ID: "cmd-1", Kind: "tool", Name: "run_command", Command: "go test ./...", Status: ToolStatusRunning}})
	state.AppendRow(toolRow)
	if got := deriveActivityLine(zhToks, state); got != "正在运行 go test ./...…" {
		t.Fatalf("running normal tool while SwarmActive = %q, want 正在运行 go test ./...…", got)
	}

	state.SwarmActive.Set(false)
	toolRow.SetTools([]ToolBlock{{ID: "wait-1", Kind: "tool", Name: "swarm_wait", Summary: "swarm_wait", Status: ToolStatusRunning}})
	if got := deriveActivityLine(zhToks, state); got != "等待中…" {
		t.Fatalf("running swarm_wait activity = %q, want 等待中…", got)
	}

	toolRow.SetTools([]ToolBlock{{ID: "wait-1", Kind: "tool", Name: "swarm_wait", Summary: "swarm_wait", Status: ToolStatusDone}})
	state.Workers.Set([]WorkerEntry{{ID: "w1", Name: "auditor", Status: "running"}})
	if got := deriveActivityLine(zhToks, state); got != "等待中…" {
		t.Fatalf("running subagent worker activity = %q, want 等待中…", got)
	}
	if got := deriveActivityLine(enToks, state); got != "Waiting…" {
		t.Fatalf("running subagent worker en activity = %q, want Waiting…", got)
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: zhToks, State: state, Actions: &CallbackActions{}})
	}, 900, 600)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("等待中…") {
		t.Fatalf("expected ChatView status bar to render 等待中…, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestMetisThenRunPresentationLiveStatusAndDrawer(t *testing.T) {
	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN

	liveBlk := ToolBlock{
		ID:             "tr1",
		Kind:           "tool",
		Name:           "write",
		Path:           "/home/xu/project/harness/metis-pi/.work/release-notes-v1.1.3.md",
		ThenRunCommand: "sleep 60; gh run view 51313850193",
		ThenRunStatus:  "running",
		Output: "Successfully wrote to /home/xu/project/harness/metis-pi/.work/release-notes-v1.1.3.md\n" +
			"[then_run:running] sleep 60; gh run view 51313850193\n" +
			"status: in_progress",
		Status: ToolStatusRunning,
	}

	pres := resolveToolBlockPresentation(zhToks, liveBlk)
	if pres.displayVerb != "已编辑" || pres.mutationLive {
		t.Fatalf("expected completed edit verb during then_run phase, got verb=%q live=%v", pres.displayVerb, pres.mutationLive)
	}
	if pres.thenRunCmd != "sleep 60; gh run view 51313850193" || pres.thenRunStatus != "running" {
		t.Fatalf("unexpected thenRun presentation: cmd=%q status=%q", pres.thenRunCmd, pres.thenRunStatus)
	}

	liveLbl, liveIcon := formatLiveStepStatus(zhToks, liveBlk)
	if liveLbl != "正在运行 sleep 60; gh run view 51313850193" || liveIcon != icons.Terminal {
		t.Fatalf("live step status = (%q, %q), want running command + terminal icon", liveLbl, liveIcon)
	}

	stats := localizedToolRunStatsSummary(zhToks, []ToolBlock{liveBlk})
	if !strings.Contains(stats, "编辑 1 个文件") || !strings.Contains(stats, "运行 1 条命令") {
		t.Fatalf("expected fused step summary to count both edit and run, got %q", stats)
	}

	state := NewSessionState("s-then-run", "Then Run")
	state.Busy.Set(true)
	row := NewMessageRow("m-tr", "turn-1", RoleTool, "", true)
	row.Tools.Set([]ToolBlock{liveBlk})
	state.AppendRow(row)
	state.SetDisclosureOpenManual(toolBlockDisclosureKey(row, liveBlk), true)

	if got := deriveActivityLine(zhToks, state); got != "正在运行 sleep 60; gh run view 51313850193…" {
		t.Fatalf("activity line = %q, want running then_run command", got)
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens:  zhToks,
			State:   state,
			Actions: &CallbackActions{OnOpenFile: func(string, int) {}},
		})
	}, 960, 640)
	defer tt.Close()
	tt.Frame()

	texts := tt.Texts()
	if !tt.HasText("$ sleep 60; gh run view 51313850193") || !tt.HasText("status: in_progress") {
		t.Fatalf("expected structured then_run command & output in drawer, texts=%v", texts)
	}
	for _, txt := range texts {
		if strings.Contains(txt, "[then_run:") {
			t.Fatalf("raw [then_run:...] marker leaked into UI text: %q", txt)
		}
	}

	timedOutBlk := liveBlk
	timedOutBlk.Status = ToolStatusFailed
	timedOutBlk.ThenRunStatus = "timed_out"
	timedOutBlk.Output = "Successfully wrote to /home/xu/project/harness/metis-pi/.work/release-notes-v1.1.3.md\n" +
		"[then_run:timed_out] sleep 60; gh run view 51313850193\nExit code: 124\n"
	if lbl, isErr := toolMetaBadge(zhToks, timedOutBlk); lbl != "已超时" || !isErr {
		t.Fatalf("timed_out meta badge = (%q, %v), want (已超时, true)", lbl, isErr)
	}
	assertReactiveClean(t, tt)
}

func TestCompactingActivityLineShowsStatusAndLiveTimer(t *testing.T) {
	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN
	state := NewSessionState("s-compact-live", "Compact Live")
	state.SetCompacting(true)
	state.CompactingStartedAt.Set(time.Time{})
	if got := deriveActivityLine(zhToks, state); got != "正在压缩上下文…" {
		t.Fatalf("deriveActivityLine while compacting = %q, want 正在压缩上下文…", got)
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens:  zhToks,
			State:   state,
			Actions: &CallbackActions{},
		})
	}, 960, 640)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("正在压缩上下文…") || !tt.HasText("0s") {
		t.Fatalf("expected compacting status and initial 0s timer, texts=%v", tt.Texts())
	}
	for range 3 {
		tt.Advance(time.Second)
		tt.Frame()
	}
	if !tt.HasText("正在压缩上下文…") || !tt.HasText("3s") {
		t.Fatalf("expected compacting status and live timer 3s, texts=%v", tt.Texts())
	}

	state.SetCompacting(false)
	tt.Frame()
	if tt.HasText("正在压缩上下文…") {
		t.Fatalf("compacting status must clear after SetCompacting(false), texts=%v", tt.Texts())
	}

	priorStart := time.Now().Add(-25*time.Second - 250*time.Millisecond)
	state.SetCompactingWithStart(true, priorStart)
	tt.Frame()
	if !tt.HasText("25s") {
		t.Fatalf("expected restored compacting timer at 25s, texts=%v", tt.Texts())
	}
	for range 3 {
		tt.Advance(time.Second)
		tt.Frame()
	}
	if !tt.HasText("28s") {
		t.Fatalf("expected restored compacting timer to advance to 28s, texts=%v", tt.Texts())
	}

	state.SetCompactingWithStart(true, time.Time{})
	tt.Frame()
	if !tt.HasText("28s") {
		t.Fatalf("empty start timestamp must preserve existing compacting timer, texts=%v", tt.Texts())
	}

	serverStart := time.Now().Add(-42*time.Second - 250*time.Millisecond)
	state.SetCompactingWithStart(true, serverStart)
	tt.Frame()
	if !tt.HasText("42s") {
		t.Fatalf("authoritative start timestamp must immediately update timer to 42s, texts=%v", tt.Texts())
	}
	state.SetCompacting(false)
	tt.Frame()

	c0, o0, core0 := compactingPulseState(0)
	cPeak, oPeak, corePeak := compactingPulseState(compactingPulseDurMS * 0.49)
	if c0 != 0 || o0 < 0.44 || core0 != 0 {
		t.Fatalf("compactingPulseState(0) = (%v, %v, %v), want (0, 0.45, 0)", c0, o0, core0)
	}
	if cPeak != 1 || oPeak != 0 || corePeak < 0.99 {
		t.Fatalf("compactingPulseState(peak) = (%v, %v, %v), want (1, 0, 1)", cPeak, oPeak, corePeak)
	}
}

func TestThinkingBrainIconKeyframesAndLiveStaticRendering(t *testing.T) {
	st0 := thinkingBrainStateAt(0)
	if st0.rimGlowAlpha != 0 || st0.rimSharpAlpha != 0 || st0.haloAlpha != 0 || st0.coreAlpha < 0.27 || st0.coreAlpha > 0.29 {
		t.Fatalf("thinkingBrainStateAt(0) = %+v, want resting alphas", st0)
	}
	stCore := thinkingBrainStateAt(thinkingBrainCycleMS * 0.08)
	if stCore.haloAlpha < 0.30 || stCore.coreAlpha < 0.90 || stCore.coreR <= 1.2 {
		t.Fatalf("thinkingBrainStateAt(core peak) = %+v, want active core pulse", stCore)
	}
	stWave := thinkingBrainStateAt(thinkingBrainCycleMS * 0.30)
	if stWave.rimGlowAlpha < 0.35 || stWave.rimSharpAlpha < 0.99 {
		t.Fatalf("thinkingBrainStateAt(wave) rim = (%v, %v), want active rim wash", stWave.rimGlowAlpha, stWave.rimSharpAlpha)
	}
	for i, tier := range stWave.tiers {
		if tier.coreAlpha < 0.99 || tier.coreTo <= tier.coreFrom || tier.glowAlpha < 0.30 || tier.glowTo <= tier.glowFrom {
			t.Fatalf("thinkingBrainStateAt(wave) tier[%d] = %+v, want active pulse trim", i, tier)
		}
	}
	stRest := thinkingBrainStateAt(thinkingBrainCycleMS * 0.80)
	if stRest.rimGlowAlpha != 0 || stRest.rimSharpAlpha != 0 || stRest.tiers[0].coreAlpha != 0 {
		t.Fatalf("thinkingBrainStateAt(rest) = %+v, want dormant wave/pulses", stRest)
	}

	toks := testChatTokens()
	ct := resolveChatTokens(toks, DefaultFontScale)
	g := buildBrainRimWashGradient(
		ct.StrongInk,
		stWave.rimY1, stWave.rimY2, stWave.rimSharpAlpha,
		thinkingBrainMinY-1.175, thinkingBrainMaxY+1.175,
	)
	if len(g.Stops) < 3 || g.Stops[0].At != 0 || g.Stops[len(g.Stops)-1].At != 1 {
		t.Fatalf("rim wash gradient stops invalid: %+v", g.Stops)
	}
	for i := 1; i < len(g.Stops); i++ {
		if g.Stops[i].At < g.Stops[i-1].At {
			t.Fatalf("rim wash gradient stops out of order: %+v", g.Stops)
		}
	}

	liveSig := ui.NewSignal(true)
	var ctx *ui.Context
	tt := ui.NewTester(func() {
		ctx = ui.Current()
		ui.Box().Style(s.Background(ct.CanvasBG), s.Padding(4)).Children(func() {
			ui.Dynamic(func() {
				renderThinkingBrainIcon(thinkingBrainSize(ct), ct, liveSig.Get())
			})
		})
	}, 48, 48)
	defer tt.Close()

	advanceToPhase := func(targetMS int64) {
		cur := ctx.Now().UnixMilli() % int64(thinkingBrainCycleMS)
		if cur < 0 {
			cur += int64(thinkingBrainCycleMS)
		}
		d := targetMS - cur
		if d <= 0 {
			d += int64(thinkingBrainCycleMS)
		}
		tt.Advance(time.Duration(d) * time.Millisecond)
		tt.Frame()
	}

	tt.Frame()
	advanceToPhase(0)
	imgA := tt.Image()
	advanceToPhase(780)
	imgB := tt.Image()

	diffCount := func(a, b *image.RGBA) int {
		n := 0
		for i := 0; i < len(a.Pix) && i < len(b.Pix); i += 4 {
			if a.Pix[i] != b.Pix[i] || a.Pix[i+1] != b.Pix[i+1] || a.Pix[i+2] != b.Pix[i+2] {
				n++
			}
		}
		return n
	}
	if diffCount(imgA, imgB) == 0 {
		t.Fatal("expected live thinking brain icon pixels to animate across phases")
	}

	liveSig.Set(false)
	tt.Frame()
	staticA := tt.Image()
	tt.Advance(780 * time.Millisecond)
	tt.Frame()
	staticB := tt.Image()
	if diffCount(staticA, staticB) != 0 {
		t.Fatal("expected settled thinking brain icon pixels to remain static")
	}

	for _, scale := range []int{MinFontScale, DefaultFontScale, MaxFontScale} {
		sct := resolveChatTokens(toks, scale)
		slot := stepRowIconSlotSize(sct)
		if stepRowIconSize(sct) > slot || thinkingBrainSize(sct) > slot ||
			searchLensSize(sct) > slot || commandTerminalSize(sct) > slot ||
			activityMatrixSize(sct) > slot || compactingLoaderSize(sct) > slot {
			t.Fatalf("scale=%d icon sizes exceed shared slot %v (std=%v brain=%v search=%v term=%v matrix=%v compact=%v)",
				scale, slot, stepRowIconSize(sct), thinkingBrainSize(sct),
				searchLensSize(sct), commandTerminalSize(sct),
				activityMatrixSize(sct), compactingLoaderSize(sct))
		}
	}

	st := NewSessionState("align-test", "Align")
	row := NewMessageRow("m1", "t1", RoleAssistant, "", true)
	row.Tools.Set([]ToolBlock{
		{ID: "b1", Kind: "tool", Name: "read_file", Summary: "a.go", Path: "a.go", Output: "ok", Status: ToolStatusDone},
		{ID: "b2", Kind: "tool", Name: "run_command", Summary: "echo hi", Command: "echo hi", Output: "hi", Status: ToolStatusDone},
		{ID: "b3", Kind: "thinking", Name: "thinking", Output: "reason", DurationMs: 4000, Status: ToolStatusDone},
	})
	row.Text.Set("done")
	st.Rows.Set([]*MessageRow{row})
	st.SettledTurns.Add("t1")
	st.ExpandedToolRuns.Add("m1:seg:0")

	alignTT := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: toks, State: st})
	}, 640, 420)
	defer alignTT.Close()
	alignTT.Frame()
	if !alignTT.HasText("Thought") {
		if err := alignTT.Click("Tool run 1 thought \u00b7 Read 1 file \u00b7 Ran 1 command"); err != nil {
			t.Fatalf("expand step group: %v (texts=%v)", err, alignTT.Texts())
		}
		alignTT.Frame()
		alignTT.Advance(400 * time.Millisecond)
		alignTT.Frame()
	}
	readRect, okR := alignTT.Find("Read")
	ranRect, okC := alignTT.Find("Ran")
	thoughtTrig, okT := alignTT.Find("Thought")
	if !okR || !okC || !okT {
		t.Fatalf("expected Read/Ran/Thought step rows, got ok=(%v,%v,%v) texts=%v", okR, okC, okT, alignTT.Texts())
	}
	if readRect.X != ranRect.X {
		t.Fatalf("Read X=%v != Ran X=%v", readRect.X, ranRect.X)
	}
	wantThoughtTextX := thoughtTrig.X + stepRowTextIndent(ct)
	if readRect.X != wantThoughtTextX {
		t.Fatalf("Read X=%v != Thought text X=%v (trigger.X=%v indent=%v)",
			readRect.X, wantThoughtTextX, thoughtTrig.X, stepRowTextIndent(ct))
	}
	toolBlk, okTB := alignTT.Find("Tool block b1")
	if !okTB {
		t.Fatal("missing Tool block b1 for right-edge alignment check")
	}
	if thoughtRight, toolRight := thoughtTrig.X+thoughtTrig.W, toolBlk.X+toolBlk.W; thoughtRight != toolRight {
		t.Fatalf("Thought trigger right=%v != tool step right=%v", thoughtRight, toolRight)
	}
}

func TestSearchLensIconKeyframesAndLiveStaticRendering(t *testing.T) {
	stTop := searchLensStateAt(0)
	if stTop.scanDY > -6.99 || stTop.ringAngle != 0 || stTop.collarAlpha != 0 {
		t.Fatalf("searchLensStateAt(0) = %+v, want top scan and resting collar", stTop)
	}
	stBot := searchLensStateAt(searchLensScanMS * 0.5)
	if stBot.scanDY < 6.99 {
		t.Fatalf("searchLensStateAt(mid) scanDY = %v, want +7", stBot.scanDY)
	}
	stRing := searchLensStateAt(searchLensRingMS * 0.5)
	if stRing.ringAngle < 3.1 || stRing.ringAngle > 3.2 {
		t.Fatalf("searchLensStateAt(ring half) angle = %v, want ~pi", stRing.ringAngle)
	}
	for i, begin := range searchLensDotBeginsMS {
		peak := searchLensStateAt(begin + searchLensScanMS*0.14)
		if peak.dotAlphas[i] < 0.99 {
			t.Fatalf("dot[%d] peak alpha = %v, want 1", i, peak.dotAlphas[i])
		}
		rest := searchLensStateAt(begin + searchLensScanMS*0.70)
		if rest.dotAlphas[i] < 0.24 || rest.dotAlphas[i] > 0.26 {
			t.Fatalf("dot[%d] rest alpha = %v, want 0.25", i, rest.dotAlphas[i])
		}
	}
	collarPeak := searchLensStateAt(1100 + searchLensScanMS*0.15)
	if collarPeak.collarAlpha < 0.99 {
		t.Fatalf("collar peak alpha = %v, want 1", collarPeak.collarAlpha)
	}

	toks := testChatTokens()
	ct := resolveChatTokens(toks, DefaultFontScale)
	liveSig := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Background(ct.CanvasBG), s.Padding(4)).Children(func() {
			ui.Dynamic(func() {
				renderSearchLensIcon(searchLensSize(ct), ct, liveSig.Get(), s.Color{})
			})
		})
	}, 48, 48)
	defer tt.Close()

	diffCount := func(a, b *image.RGBA) int {
		n := 0
		for i := 0; i < len(a.Pix) && i < len(b.Pix); i += 4 {
			if a.Pix[i] != b.Pix[i] || a.Pix[i+1] != b.Pix[i+1] || a.Pix[i+2] != b.Pix[i+2] {
				n++
			}
		}
		return n
	}

	tt.Frame()
	imgA := tt.Image()
	tt.Advance(600 * time.Millisecond)
	tt.Frame()
	imgB := tt.Image()
	if diffCount(imgA, imgB) == 0 {
		t.Fatal("expected live search lens icon pixels to animate across phases")
	}

	liveSig.Set(false)
	tt.Frame()
	staticA := tt.Image()
	tt.Advance(600 * time.Millisecond)
	tt.Frame()
	staticB := tt.Image()
	if diffCount(staticA, staticB) != 0 {
		t.Fatal("expected settled search lens icon pixels to remain static")
	}

	st := NewSessionState("search-live", "Search")
	st.Busy.Set(true)
	row := NewMessageRow("m1", "t1", RoleAssistant, "", false)
	row.Tools.Set([]ToolBlock{
		{ID: "s1", Kind: "tool", Name: "grep_search", Summary: "renderSearchLensIcon", Status: ToolStatusRunning},
	})
	st.Rows.Set([]*MessageRow{row})

	rowTT := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: toks, State: st})
	}, 520, 260)
	defer rowTT.Close()
	rowTT.Frame()
	liveFrame1 := rowTT.Image()
	rowTT.Advance(500 * time.Millisecond)
	rowTT.Frame()
	liveFrame2 := rowTT.Image()
	if diffCount(liveFrame1, liveFrame2) == 0 {
		t.Fatal("expected running search tool row to animate")
	}

	row.Tools.Set([]ToolBlock{
		{ID: "s1", Kind: "tool", Name: "grep_search", Summary: "renderSearchLensIcon", Output: "hit", Status: ToolStatusDone},
	})
	row.Done.Set(true)
	row.Text.Set("found")
	st.Busy.Set(false)
	st.SettledTurns.Add("t1")
	rowTT.Frame()
	rowTT.Advance(500 * time.Millisecond)
	rowTT.Frame()
	doneFrame1 := rowTT.Image()
	rowTT.Advance(500 * time.Millisecond)
	rowTT.Frame()
	doneFrame2 := rowTT.Image()
	if diffCount(doneFrame1, doneFrame2) != 0 {
		t.Fatal("expected completed search tool row to remain static")
	}
}

func TestCommandTerminalIconKeyframesAndLiveStaticRendering(t *testing.T) {
	stPrompt := cmdTerminalStateAt(cmdTerminalCycleMS * 0.30)
	if stPrompt.prompt.coreAlpha < 0.99 || stPrompt.prompt.coreTo <= stPrompt.prompt.coreFrom ||
		stPrompt.prompt.glowAlpha < 0.30 || stPrompt.prompt.glowTo <= stPrompt.prompt.glowFrom {
		t.Fatalf("cmdTerminalStateAt(prompt) = %+v, want active prompt pulse", stPrompt.prompt)
	}
	stCurPeak := cmdTerminalStateAt(320 + cmdTerminalCycleMS*0.15)
	if stCurPeak.cursorCoreAlpha < 0.99 || stCurPeak.cursorX2 <= 35 {
		t.Fatalf("cmdTerminalStateAt(cursor peak) = (%v, %v), want active stretching cursor",
			stCurPeak.cursorCoreAlpha, stCurPeak.cursorX2)
	}
	stCurWide := cmdTerminalStateAt(320 + cmdTerminalCycleMS*0.35)
	if stCurWide.cursorX2 < 42.9 {
		t.Fatalf("cmdTerminalStateAt(cursor max) x2 = %v, want 43", stCurWide.cursorX2)
	}
	stOut1 := cmdTerminalStateAt(720 + cmdTerminalCycleMS*0.30)
	if stOut1.out1.coreAlpha < 0.99 || stOut1.out1.coreTo <= stOut1.out1.coreFrom {
		t.Fatalf("cmdTerminalStateAt(out1) = %+v, want active out1 pulse", stOut1.out1)
	}
	stOut2 := cmdTerminalStateAt(1050 + cmdTerminalCycleMS*0.30)
	if stOut2.out2.coreAlpha < 0.99 || stOut2.out2.coreTo <= stOut2.out2.coreFrom {
		t.Fatalf("cmdTerminalStateAt(out2) = %+v, want active out2 pulse", stOut2.out2)
	}

	toks := testChatTokens()
	ct := resolveChatTokens(toks, DefaultFontScale)
	liveSig := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Background(ct.CanvasBG), s.Padding(4)).Children(func() {
			ui.Dynamic(func() {
				renderCommandTerminalIcon(commandTerminalSize(ct), ct, liveSig.Get(), s.Color{})
			})
		})
	}, 48, 48)
	defer tt.Close()

	diffCount := func(a, b *image.RGBA) int {
		n := 0
		for i := 0; i < len(a.Pix) && i < len(b.Pix); i += 4 {
			if a.Pix[i] != b.Pix[i] || a.Pix[i+1] != b.Pix[i+1] || a.Pix[i+2] != b.Pix[i+2] {
				n++
			}
		}
		return n
	}

	tt.Frame()
	imgA := tt.Image()
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	imgB := tt.Image()
	if diffCount(imgA, imgB) == 0 {
		t.Fatal("expected live command terminal icon pixels to animate across phases")
	}

	liveSig.Set(false)
	tt.Frame()
	staticA := tt.Image()
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	staticB := tt.Image()
	if diffCount(staticA, staticB) != 0 {
		t.Fatal("expected settled command terminal icon pixels to remain static")
	}

	st := NewSessionState("cmd-live", "Command")
	st.Busy.Set(true)
	row := NewMessageRow("m1", "t1", RoleAssistant, "", false)
	row.Tools.Set([]ToolBlock{
		{ID: "c1", Kind: "tool", Name: "run_command", Summary: "go test ./...", Command: "go test ./...", Status: ToolStatusRunning},
	})
	st.Rows.Set([]*MessageRow{row})

	rowTT := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: toks, State: st})
	}, 520, 260)
	defer rowTT.Close()
	rowTT.Frame()
	liveFrame1 := rowTT.Image()
	rowTT.Advance(500 * time.Millisecond)
	rowTT.Frame()
	liveFrame2 := rowTT.Image()
	if diffCount(liveFrame1, liveFrame2) == 0 {
		t.Fatal("expected running command tool row to animate")
	}

	row.Tools.Set([]ToolBlock{
		{ID: "c1", Kind: "tool", Name: "run_command", Summary: "go test ./...", Command: "go test ./...", Output: "ok", Status: ToolStatusDone},
	})
	row.Done.Set(true)
	row.Text.Set("ok")
	st.Busy.Set(false)
	st.SettledTurns.Add("t1")
	rowTT.Frame()
	rowTT.Advance(500 * time.Millisecond)
	rowTT.Frame()
	doneFrame1 := rowTT.Image()
	rowTT.Advance(500 * time.Millisecond)
	rowTT.Frame()
	doneFrame2 := rowTT.Image()
	if diffCount(doneFrame1, doneFrame2) != 0 {
		t.Fatal("expected completed command tool row to remain static")
	}
}

func TestSessionHandoffSnapshotRoundTripAndNoSecretLeak(t *testing.T) {
	st1 := NewSessionState("sess-1", "Handoff Test")
	st1.Draft.Set("unfinished prompt draft")
	st1.AddAttachment(Attachment{
		ID:        "att-1",
		Name:      "shot.png",
		Path:      "D:/tmp/shot.png",
		MimeType:  "image/png",
		SizeBytes: 4,
		RawPNG:    []byte{0x89, 0x50, 0x4e, 0x47},
	})
	st1.SetReplyTarget(&ReplyTarget{ID: "r1", MessageID: "m1", Author: RoleAssistant, Excerpt: "quoted"})
	st1.SetSelectionQuote(&SelectionQuote{ID: "q1", SourcePath: "main.go", LineStart: 10, LineEnd: 12, Text: "return nil"})
	st1.History.Push("first prompt")
	st1.History.Push("second prompt")
	st1.FollowingEnd.Set(false)
	st1.ActiveOutlineID.Set("m2")
	st1.UnreadAnchorRowID.Set("m3")
	st1.ExpandedTurns.Add("turn-1")
	st1.ExpandedToolRuns.Add("workrun:m2")
	st1.SetDisclosureOpenManual("m2-reasoning", true)
	st1.ActiveSubagentID.Set("sub-1")
	st1.SelectedSidebarSubagent.Set("sub-2")
	st1.Find.Open.Set(true)
	st1.Find.Query.Set("needle")
	st1.AgentID.Set("claude")
	st1.ModelID.Set("claude-opus")
	st1.ModelLabel.Set("Opus")
	st1.Effort.Set("high")
	st1.FastMode.Set(true)
	st1.PermissionMode.Set(PermissionAuto)
	st1.PlanMode.Set(true)
	st1.ContentWidth.Set(ContentWidthWide)
	st1.ExpandHeights.Set(ExpandHeights{
		Steps:      ExpandHeightFull,
		Thinking:   ExpandHeightFull,
		ToolOutput: ExpandHeightCompact,
		InlineDiff: ExpandHeightFull,
	})
	st1.FontScale.Set(115)
	st1.QueueFollowUps.Set(false)
	compStart := time.Date(2027, 1, 2, 10, 11, 12, 123456000, time.UTC)
	st1.SetCompactingWithStart(true, compStart)

	st1.SetActiveSecret(&SecretRequest{
		ID:          "sec-1",
		Key:         "OPENAI_API_KEY",
		Title:       "SUPER_SECRET_TOKEN_DO_NOT_SERIALIZE",
		Description: "SECRET_DESC_999",
		Placeholder: "sk-secret-value",
	})

	st1.SyncCanvas(bothome.CanvasRecord{
		ID:           "canvas-1",
		Title:        "Live Dashboard",
		BoardID:      "board-9",
		Revision:     3,
		OpenUISource: `$count = 0` + "\n" + `root = TextContent($count)`,
		State:        map[string]any{"count": 7.0},
	}, true)
	st1.CanvasWidth.Set(520)
	st1.canvasRuntime("canvas-1").SetState("$count", 11.0)

	row := NewMessageRow("m-openui", "t1", RoleAssistant, "inline widget", false)
	st1.AppendRow(row)
	row.openuiRuntime(0, nil).SetState("$tab", "logs")

	snap := st1.ExportSessionSnapshot()
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal SessionHandoffSnapshot: %v", err)
	}
	rawStr := string(raw)
	for _, forbidden := range []string{"SUPER_SECRET_TOKEN_DO_NOT_SERIALIZE", "OPENAI_API_KEY", "sk-secret-value", "ActiveSecret", "active_secret"} {
		if strings.Contains(rawStr, forbidden) {
			t.Fatalf("snapshot leaked secret marker %q: %s", forbidden, rawStr)
		}
	}

	var decoded SessionHandoffSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal SessionHandoffSnapshot: %v", err)
	}

	st2 := NewSessionState("sess-1", "Handoff Test")
	st2.ApplySessionSnapshot(decoded)

	if st2.ActiveSecret.Peek() != nil {
		t.Fatal("ActiveSecret must remain nil after ApplySessionSnapshot")
	}
	if st2.Draft.String() != "unfinished prompt draft" {
		t.Fatalf("Draft = %q", st2.Draft.String())
	}
	if got := st2.Attachments.Peek(); len(got) != 1 || got[0].Path != "D:/tmp/shot.png" || len(got[0].RawPNG) != 4 {
		t.Fatalf("Attachments = %+v", got)
	}
	if rt := st2.ReplyTarget.Peek(); rt == nil || rt.MessageID != "m1" {
		t.Fatalf("ReplyTarget = %+v", rt)
	}
	if sq := st2.SelectionQuote.Peek(); sq == nil || sq.SourcePath != "main.go" {
		t.Fatalf("SelectionQuote = %+v", sq)
	}
	if hist := st2.History.Snapshot(); len(hist) != 2 || hist[0] != "first prompt" || hist[1] != "second prompt" {
		t.Fatalf("History = %v", hist)
	}
	if st2.FollowingEnd.Peek() || st2.ActiveOutlineID.Peek() != "m2" || st2.UnreadAnchorRowID.Peek() != "m3" {
		t.Fatalf("scroll/anchor state mismatch: follow=%v outline=%q unread=%q",
			st2.FollowingEnd.Peek(), st2.ActiveOutlineID.Peek(), st2.UnreadAnchorRowID.Peek())
	}
	if !st2.ExpandedTurns.PeekHas("turn-1") || !st2.ExpandedToolRuns.PeekHas("workrun:m2") || !st2.isDisclosureManuallyOpen("m2-reasoning") {
		t.Fatal("folding state not restored")
	}
	if st2.ActiveSubagentID.Peek() != "sub-1" || st2.SelectedSidebarSubagent.Peek() != "sub-2" {
		t.Fatalf("subagent selection mismatch: active=%q sidebar=%q", st2.ActiveSubagentID.Peek(), st2.SelectedSidebarSubagent.Peek())
	}
	if !st2.Find.Open.Peek() || st2.Find.Query.Peek() != "needle" {
		t.Fatalf("find state mismatch: open=%v query=%q", st2.Find.Open.Peek(), st2.Find.Query.Peek())
	}
	wantExpand := ExpandHeights{
		Steps:      ExpandHeightFull,
		Thinking:   ExpandHeightLarge,
		ToolOutput: ExpandHeightCompact,
		InlineDiff: ExpandHeightLarge,
	}
	if st2.AgentID.Peek() != "claude" || st2.ModelID.Peek() != "claude-opus" || st2.Effort.Peek() != "high" ||
		!st2.FastMode.Peek() || st2.PermissionMode.Peek() != PermissionAuto || !st2.PlanMode.Peek() ||
		st2.ContentWidth.Peek() != ContentWidthWide || st2.ExpandHeights.Peek() != wantExpand ||
		st2.FontScale.Peek() != 115 || st2.QueueFollowUps.Peek() {
		t.Fatal("unsent local session options not restored")
	}
	if !st2.Compacting.Peek() || !st2.CompactingStartedAt.Peek().Equal(compStart) {
		t.Fatalf("compacting handoff state mismatch: active=%v started=%v want=%v",
			st2.Compacting.Peek(), st2.CompactingStartedAt.Peek(), compStart)
	}
	if !st2.CanvasOpen.Peek() || st2.CanvasID.Peek() != "canvas-1" || st2.CanvasBoardID.Peek() != "board-9" ||
		st2.CanvasRevision.Peek() != 3 || st2.CanvasWidth.Peek() != 520 {
		t.Fatal("canvas metadata not restored")
	}
	if got := st2.canvasRuntime("canvas-1").GetState("$count"); got != 11.0 {
		t.Fatalf("canvasRuntime $count = %v, want 11", got)
	}

	row2 := st2.AppendRow(NewMessageRow("m-openui", "t1", RoleAssistant, "inline widget", false))
	if got := row2.openuiRuntime(0, nil).GetState("$tab"); got != "logs" {
		t.Fatalf("deferred inline openui $tab = %v, want logs", got)
	}
}

func TestCanvasHydratesRecordStateInSyncAndRender(t *testing.T) {
	st := NewSessionState("sess-canvas", "Canvas Hydration")
	st.SyncCanvas(bothome.CanvasRecord{
		ID:           "c-hyd",
		Title:        "Metrics",
		Revision:     2,
		OpenUISource: `$label = "Default"` + "\n" + `root = Stack([TextContent($label)])`,
		State:        map[string]any{"label": "HydratedAlpha"},
	}, true)

	if got := st.canvasRuntime("c-hyd").GetState("$label"); got != "HydratedAlpha" {
		t.Fatalf("SyncCanvas did not hydrate rec.State into canvasRT: got %v", got)
	}

	tt := ui.NewTester(func() {
		RenderCanvasPanel(testChatTokens(), st, &CallbackActions{})
	}, 640, 480)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("HydratedAlpha") {
		t.Fatalf("RenderCanvasPanel did not render hydrated rec.State: texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestCommandAndOutputSyntaxHighlighting(t *testing.T) {
	ct := resolveChatTokens(testChatTokens(), 100)
	pal := resolveCommandHighlightPalette(ct)

	joinSpans := func(spans []ui.Span) string {
		var b strings.Builder
		for _, sp := range spans {
			b.WriteString(sp.Text)
		}
		return b.String()
	}
	findSpan := func(spans []ui.Span, needle string) (ui.Span, bool) {
		for _, sp := range spans {
			if strings.Contains(sp.Text, needle) {
				return sp, true
			}
		}
		return ui.Span{}, false
	}

	cmd := `FOO=1 git log --oneline -n 5 | rg "hello $USER" # check`
	cmdSpans := highlightShellCommandSpans(ct, cmd, true)
	if got := joinSpans(cmdSpans); got != "$ "+cmd {
		t.Fatalf("highlightShellCommandSpans text = %q, want %q", got, "$ "+cmd)
	}
	wantCmdTokens := []struct {
		needle    string
		wantColor s.Color
		composite bool
	}{
		{"$ ", pal.prompt, true},
		{"FOO", pal.varCol, false},
		{"git", pal.cmd, false},
		{"--oneline", pal.flag, false},
		{"5", pal.num, false},
		{"|", pal.op, false},
		{"rg", pal.cmd, false},
		{"$USER", pal.varCol, false},
		{"# check", pal.comment, true},
	}
	for _, tc := range wantCmdTokens {
		sp, ok := findSpan(cmdSpans, tc.needle)
		if !ok {
			t.Fatalf("token %q missing from spans: %+v", tc.needle, cmdSpans)
		}
		if tc.composite {
			if sp.Style == (s.Attr{}) || sp.Style == s.TextColor(pal.arg) {
				t.Fatalf("token %q expected composite styled attr, got %+v", tc.needle, sp.Style)
			}
		} else if sp.Style != s.TextColor(tc.wantColor) {
			t.Fatalf("token %q span = %+v, want color %+v", tc.needle, sp, tc.wantColor)
		}
	}

	var cache toolOutputHighlightCache
	ansiIn := "\x1b]0;evil-title\x07\x1b[1;32mPASS\x1b[0m \x1b[38;2;220;80;80merr\x1b[0m\u202ehidden"
	ansiSpans := cache.build(ct, ansiIn, false)
	if got := joinSpans(ansiSpans); got != "PASS errhidden" {
		t.Fatalf("ANSI sanitized output = %q, want %q", got, "PASS errhidden")
	}
	if sp, ok := findSpan(ansiSpans, "PASS"); !ok || sp.Style == s.TextColor(ct.MutedInk) {
		t.Fatalf("ANSI PASS span lost SGR color/bold: %+v", sp)
	}

	diffIn := "diff --git a/a.go b/a.go\n@@ -1,2 +1,2 @@\n-old\n+new"
	diffSpans := cache.build(ct, diffIn, false)
	if detectToolOutputMode(diffIn) != toolOutputDiff || joinSpans(diffSpans) != diffIn {
		t.Fatalf("diff mode or text mismatch: mode=%v text=%q", detectToolOutputMode(diffIn), joinSpans(diffSpans))
	}
	if spAdd, ok := findSpan(diffSpans, "+new"); !ok || spAdd.Style != s.TextColor(ct.SuccessInk) {
		t.Fatalf("diff added line style = (%+v, %v), want SuccessInk", spAdd, ok)
	}
	if spDel, ok := findSpan(diffSpans, "-old"); !ok || spDel.Style != s.TextColor(ct.ErrorInk) {
		t.Fatalf("diff deleted line style = (%+v, %v), want ErrorInk", spDel, ok)
	}

	jsonIn := "{\"ok\": true, \"count\": 42}"
	jsonSpans := cache.build(ct, jsonIn, false)
	if detectToolOutputMode(jsonIn) != toolOutputJSON || joinSpans(jsonSpans) != jsonIn {
		t.Fatalf("json mode or text mismatch: mode=%v text=%q", detectToolOutputMode(jsonIn), joinSpans(jsonSpans))
	}
	if spNum, ok := findSpan(jsonSpans, "42"); !ok || spNum.Style != s.TextColor(pal.num) {
		t.Fatalf("json number style = (%+v, %v), want num color", spNum, ok)
	}

	semIn := "core/chat/live.go:42: WARN slow query\n--- PASS: TestFoo (0.01s)\n--- FAIL: TestBar (0.02s)"
	semSpans := cache.build(ct, semIn, false)
	if spLoc, ok := findSpan(semSpans, "core/chat/live.go:42:"); !ok || spLoc.Style != s.TextColor(pal.link) {
		t.Fatalf("semantic path:line style = (%+v, %v), want link color", spLoc, ok)
	}
	if spWarn, ok := findSpan(semSpans, "WARN"); !ok || spWarn.Style == s.TextColor(ct.MutedInk) {
		t.Fatalf("semantic WARN style = (%+v, %v), want distinct warn style", spWarn, ok)
	}
	if spPass, ok := findSpan(semSpans, "--- PASS:"); !ok || spPass.Style != s.TextColor(pal.success) {
		t.Fatalf("semantic PASS line style = (%+v, %v), want success", spPass, ok)
	}
	if spFail, ok := findSpan(semSpans, "--- FAIL:"); !ok || spFail.Style != s.TextColor(pal.errCol) {
		t.Fatalf("semantic FAIL line style = (%+v, %v), want error", spFail, ok)
	}

	findOverlaid := applyFindHighlightToSpans(cmdSpans, "git", ct.FindMatchBG)
	if joinSpans(findOverlaid) != "$ "+cmd {
		t.Fatalf("applyFindHighlightToSpans mutated text: %q", joinSpans(findOverlaid))
	}
	if spGit, ok := findSpan(findOverlaid, "git"); !ok || spGit.Style == s.TextColor(pal.cmd) {
		t.Fatalf("applyFindHighlightToSpans did not overlay FindMatchBG on git span: %+v", spGit)
	}

	st := NewSessionState("sess-cmd-hl", "Cmd Highlight")
	row := NewMessageRow("r-cmd", "t1", RoleTool, "", false)
	row.Done.Set(true)
	cmdBlk := ToolBlock{
		ID:      "tb-cmd",
		Kind:    "command",
		Name:    "bash",
		Command: cmd,
		Output:  semIn,
		Status:  ToolStatusDone,
	}
	row.Tools.Set([]ToolBlock{cmdBlk})
	st.AppendRow(row)
	st.SetDisclosureOpenManual(toolBlockDisclosureKey(row, cmdBlk), true)
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: st})
	}, 820, 640)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("$ "+cmd) || !tt.HasText("TestFoo") {
		t.Fatalf("expanded command drawer missing highlighted command/output text: %v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestCompactionNoticeDividerNeverFoldedInSettledTurns(t *testing.T) {
	u1 := NewMessageRow("u1", "t1", RoleUser, "/compact", false)
	cmp1 := NewMessageRow("cmp-1", "t1", RoleSystem, "", false)
	cmp1.NoticeKind = "compaction"
	cmp1.NoticeMeta = "103.5k tokens"

	u2 := NewMessageRow("u2", "t2", RoleUser, "continue work", false)
	think2 := NewMessageRow("th2", "t2", RoleReasoning, "thinking", false)
	cmp2 := NewMessageRow("cmp-2", "t2", RoleSystem, "", false)
	cmp2.NoticeKind = "compaction"
	asst2 := NewMessageRow("a2", "t2", RoleAssistant, "done", false)

	rows := []*MessageRow{u1, cmp1, u2, think2, cmp2, asst2}
	settled := map[string]bool{"t1": true, "t2": true}
	fold := ComputeTurnFold(rows, settled, map[string]bool{})

	if fold.FoldedRowIDs["cmp-1"] || fold.FoldedRowIDs["cmp-2"] {
		t.Fatalf("compaction divider rows must never be folded: folded=%+v", fold.FoldedRowIDs)
	}
	if _, hasAnchor := fold.AnchorsByRow["cmp-1"]; hasAnchor {
		t.Fatalf("standalone compaction turn must not attach fold anchor to divider: %+v", fold.AnchorsByRow)
	}
	if !fold.FoldedRowIDs["th2"] {
		t.Fatalf("intermediate reasoning row should still fold in settled turn: %+v", fold.FoldedRowIDs)
	}
}

func TestSubagentSpawnAndKillToolPresentation(t *testing.T) {
	enToks := testChatTokens()
	enToks.Locale = config.LocaleEN
	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN

	spawnDone := ToolBlock{
		ID:      "sp-1",
		Kind:    "tool",
		Name:    "spawn_subagent",
		Summary: "daemon-agent-audit",
		Status:  ToolStatusDone,
	}
	spawnLive := spawnDone
	spawnLive.Status = ToolStatusRunning
	killDone := ToolBlock{
		ID:      "kl-1",
		Kind:    "tool",
		Name:    "kill_subagent",
		Summary: "plugin-arch-verifier",
		Status:  ToolStatusDone,
	}

	pEN := resolveToolBlockPresentation(enToks, spawnDone)
	if pEN.displayVerb != "Spawned subagent" || pEN.target != "daemon-agent-audit" || pEN.iconName != icons.SubagentSpawn {
		t.Fatalf("en spawn done presentation = %+v", pEN)
	}
	pZH := resolveToolBlockPresentation(zhToks, spawnDone)
	if pZH.displayVerb != "已启动子代理" || pZH.target != "daemon-agent-audit" || pZH.iconName != icons.SubagentSpawn {
		t.Fatalf("zh spawn done presentation = %+v", pZH)
	}
	kEN := resolveToolBlockPresentation(enToks, killDone)
	if kEN.displayVerb != "Killed subagent" || kEN.target != "plugin-arch-verifier" || kEN.iconName != icons.SubagentKill {
		t.Fatalf("en kill done presentation = %+v", kEN)
	}
	kZH := resolveToolBlockPresentation(zhToks, killDone)
	if kZH.displayVerb != "已终止子代理" || kZH.target != "plugin-arch-verifier" || kZH.iconName != icons.SubagentKill {
		t.Fatalf("zh kill done presentation = %+v", kZH)
	}

	liveLbl, liveIcon := formatLiveStepStatus(zhToks, spawnLive)
	if liveLbl != "正在启动子代理 daemon-agent-audit" || liveIcon != icons.SubagentSpawn {
		t.Fatalf("zh spawn live status = (%q, %q)", liveLbl, liveIcon)
	}

	if ic := toolBlockIcon(ToolBlock{Kind: "tool", Name: "task_stop", Status: ToolStatusDone}); ic != icons.SubagentKill {
		t.Fatalf("task_stop icon = %q, want %q", ic, icons.SubagentKill)
	}

	st := NewSessionState("s-sub-verb", "Sub Verb")
	row := NewMessageRow("m-sub", "t1", RoleTool, "", false)
	row.SetTools([]ToolBlock{{
		ID:         "sub-1",
		Kind:       "subagent",
		Name:       "Codebase Researcher",
		Summary:    "Inspect auth flow",
		IsSubagent: true,
		Status:     ToolStatusDone,
	}})
	st.AppendRow(row)
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: zhToks, State: st})
	}, 820, 480)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("已启动子代理") || !tt.HasText("Codebase Researcher") {
		t.Fatalf("expected subagent run row to render spawn verb and name, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestSwarmBoardCLIHintReplacedBySidebarActionButton(t *testing.T) {
	cleaned, ok := extractSwarmBoardHint(
		"Swarm launched.\n\nRun /swarm board (default shortcut alt+s) to open the live board.\n",
	)
	if !ok || cleaned != "Swarm launched." {
		t.Fatalf("extractSwarmBoardHint = (%q, %v), want (%q, true)", cleaned, ok, "Swarm launched.")
	}

	fenced := "```text\nRun /swarm board (default shortcut alt+s) to open the live board.\n```"
	if got, matched := extractSwarmBoardHint(fenced); matched || got != fenced {
		t.Fatalf("fenced swarm hint must not be stripped: (%q, %v)", got, matched)
	}

	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN
	st := NewSessionState("s-swarm-cta", "Swarm CTA")
	row := NewMessageRow(
		"a-swarm",
		"t1",
		RoleAssistant,
		"Wave 1 已启动。\n\nRun /swarm board (default shortcut alt+s) to open the live board.\n",
		false,
	)
	row.Done.Set(true)
	st.AppendRow(row)

	opened := false
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens: zhToks,
			State:  st,
			Actions: &CallbackActions{
				OnOpenSwarmPanel: func() bool {
					opened = true
					return true
				},
			},
		})
	}, 820, 480)
	defer tt.Close()
	tt.Frame()

	if tt.HasText("Run /swarm board (default shortcut alt+s) to open the live board.") {
		t.Fatalf("raw CLI swarm board hint must be replaced by button, texts=%v", tt.Texts())
	}
	btnLabel := "在侧边栏打开 Swarm 视图"
	if !tt.HasText(btnLabel) {
		t.Fatalf("expected swarm sidebar button %q, texts=%v", btnLabel, tt.Texts())
	}
	if err := tt.Click(btnLabel); err != nil {
		t.Fatalf("click swarm sidebar button: %v", err)
	}
	if !opened {
		t.Fatal("clicking swarm sidebar button must invoke OpenSwarmPanel")
	}
	assertReactiveClean(t, tt)
}

func TestReadFileLineRangeDisplayAndFilenameOnlyLinkColor(t *testing.T) {
	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN

	if got := formatFileLineRange(100, 115); got != ": 100~115" {
		t.Fatalf("formatFileLineRange(100, 115) = %q, want %q", got, ": 100~115")
	}
	if got := formatFileLineRange(100, 100); got != ": 100" {
		t.Fatalf("formatFileLineRange(100, 100) = %q, want %q", got, ": 100")
	}
	if got := formatFileLineRange(100, 0); got != ": 100" {
		t.Fatalf("formatFileLineRange(100, 0) = %q, want %q", got, ": 100")
	}
	if got := formatFileLineRange(0, 115); got != "" {
		t.Fatalf("formatFileLineRange(0, 115) = %q, want empty", got)
	}

	rangeBlk := ToolBlock{
		ID:      "rd-range",
		Kind:    "tool",
		Name:    "read_file",
		Path:    "/repo/engine.go",
		Line:    100,
		EndLine: 115,
		Status:  ToolStatusDone,
	}
	singleBlk := ToolBlock{
		ID:     "rd-single",
		Kind:   "tool",
		Name:   "read_file",
		Path:   "/repo/go.mod",
		Line:   1,
		Status: ToolStatusDone,
	}
	liveBlk := rangeBlk
	liveBlk.Status = ToolStatusRunning
	if got, _ := formatLiveStepStatus(zhToks, liveBlk); got != "正在读取 engine.go: 100~115" {
		t.Fatalf("formatLiveStepStatus = %q, want %q", got, "正在读取 engine.go: 100~115")
	}

	var openedPath string
	var openedLine int
	st := NewSessionState("s-read-range", "Read Range")
	row := NewMessageRow("t-read", "turn-1", RoleTool, "", false)
	row.Tools.Set([]ToolBlock{rangeBlk, singleBlk})
	st.AppendRow(row)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens: zhToks,
			State:  st,
			Actions: &CallbackActions{
				OnOpenFile: func(p string, ln int) {
					openedPath = p
					openedLine = ln
				},
			},
		})
	}, 900, 400)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("Tool run Read 2 files"); err != nil {
		t.Fatalf("expand tool run: %v", err)
	}
	tt.Advance(500 * time.Millisecond)

	if !tt.HasExactText("engine.go") || !tt.HasExactText(": 100~115") {
		t.Fatalf("expected separate filename and line range texts, got %v", tt.Texts())
	}
	if tt.HasText("engine.go:100") {
		t.Fatalf("must not render legacy combined engine.go:100, texts=%v", tt.Texts())
	}
	if !tt.HasExactText("go.mod") || !tt.HasExactText(": 1") {
		t.Fatalf("expected single-line fallback go.mod + ': 1', got %v", tt.Texts())
	}

	nameRect, okName := tt.Find("engine.go")
	rangeRect, okRange := tt.Find(": 100~115")
	if !okName || !okRange {
		t.Fatalf("Find rects failed: okName=%v okRange=%v", okName, okRange)
	}
	gap := rangeRect.X - (nameRect.X + nameRect.W)
	if gap < -1 || gap > 2 {
		t.Fatalf("filename and range suffix must sit flush, gap=%.2f (name=%+v range=%+v)", gap, nameRect, rangeRect)
	}

	img := tt.Image()
	bg := img.RGBAAt(max(int(nameRect.X)-2, 0), max(int(nameRect.Y)-2, 0))
	bgLum := int(bg.R) + int(bg.G) + int(bg.B)
	avgBlueDelta := func(r ui.Rect) (avgDelta float64, litCount int) {
		x0 := max(int(r.X), 0)
		y0 := max(int(r.Y), 0)
		x1 := min(int(r.X+r.W), img.Bounds().Max.X)
		y1 := min(int(r.Y+r.H), img.Bounds().Max.Y)
		var sumDelta int
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				c := img.RGBAAt(x, y)
				if int(c.R)+int(c.G)+int(c.B) > bgLum+60 {
					sumDelta += int(c.B) - int(c.R)
					litCount++
				}
			}
		}
		if litCount == 0 {
			return 0, 0
		}
		return float64(sumDelta) / float64(litCount), litCount
	}
	nameBlue, nameLit := avgBlueDelta(nameRect)
	rangeBlue, rangeLit := avgBlueDelta(rangeRect)
	if nameLit == 0 || nameBlue < 35 {
		t.Fatalf("expected filename 'engine.go' to render in blue link ink, lit=%d avg(B-R)=%.1f", nameLit, nameBlue)
	}
	if rangeLit == 0 {
		t.Fatalf("expected range suffix ': 100~115' to render visible pixels, lit=%d", rangeLit)
	}
	if rangeBlue > 10 || rangeBlue < -10 {
		t.Fatalf("expected range suffix ': 100~115' to be neutral gray-white (not blue), lit=%d avg(B-R)=%.1f", rangeLit, rangeBlue)
	}

	if err := tt.Click("Open /repo/engine.go"); err != nil {
		t.Fatalf("click file link: %v", err)
	}
	if openedPath != "/repo/engine.go" || openedLine != 100 {
		t.Fatalf("OnOpenFile = (%q, %d), want (%q, 100)", openedPath, openedLine, "/repo/engine.go")
	}
	assertReactiveClean(t, tt)
}

func encodeSolidTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode(%dx%d): %v", w, h, err)
	}
	return buf.Bytes()
}

func TestUserMessageAttachmentLightboxLoadsOriginalResolution(t *testing.T) {
	dir := t.TempDir()
	raw1 := encodeSolidTestPNG(t, 640, 320, color.RGBA{R: 40, G: 120, B: 220, A: 255})
	raw2 := encodeSolidTestPNG(t, 800, 200, color.RGBA{R: 200, G: 90, B: 60, A: 255})
	rawMem := encodeSolidTestPNG(t, 500, 250, color.RGBA{R: 60, G: 180, B: 110, A: 255})

	path1 := filepath.Join(dir, "pasted-img-1.png")
	path2 := filepath.Join(dir, "pasted-img-2.png")
	if err := os.WriteFile(path1, raw1, 0o600); err != nil {
		t.Fatalf("WriteFile path1: %v", err)
	}
	if err := os.WriteFile(path2, raw2, 0o600); err != nil {
		t.Fatalf("WriteFile path2: %v", err)
	}
	thumb1, err := ui.DecodeBitmapScaled(raw1, AttachmentThumbMaxSidePX)
	if err != nil || thumb1 == nil {
		t.Fatalf("DecodeBitmapScaled thumb1: %v", err)
	}
	thumb2, err := ui.DecodeBitmapScaled(raw2, AttachmentThumbMaxSidePX)
	if err != nil || thumb2 == nil {
		t.Fatalf("DecodeBitmapScaled thumb2: %v", err)
	}
	thumbMem, err := ui.DecodeBitmapScaled(rawMem, AttachmentThumbMaxSidePX)
	if err != nil || thumbMem == nil {
		t.Fatalf("DecodeBitmapScaled thumbMem: %v", err)
	}

	st := NewSessionState("s-lb-orig", "Lightbox Original")
	uRow := NewMessageRow("u-img", "t1", RoleUser, "See screenshots", false)
	uRow.Attachments = []Attachment{
		{ID: "img-1", Name: "pasted-img-1.png", Path: path1, MimeType: "image/png", Thumb: thumb1},
		{ID: "img-2", Name: "pasted-img-2.png", Path: path2, MimeType: "image/png", Thumb: thumb2},
	}
	st.AppendRow(uRow)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: st})
	}, 1000, 720)
	defer tt.Close()
	tt.Frame()

	waitLightboxSize := func(wantW, wantH int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if cur := st.Lightbox.Peek(); cur != nil && cur.fullRes {
				if bmp, ok := cur.Source.(*ui.Bitmap); ok && bmp != nil {
					w, h := bmp.Size()
					if w == wantW && h == wantH {
						return
					}
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		cur := st.Lightbox.Peek()
		t.Fatalf("lightbox did not upgrade to %dx%d: cur=%+v texts=%v", wantW, wantH, cur, tt.Texts())
	}

	if err := tt.Click("Preview pasted-img-1.png"); err != nil {
		t.Fatalf("click user message image tile: %v", err)
	}
	waitLightboxSize(640, 320)
	tt.Frame()
	if !tt.HasText("640 \u00d7 320") {
		t.Fatalf("expected original dimensions '640 × 320' in lightbox title, texts=%v", tt.Texts())
	}
	if imgRect, ok := tt.Find("pasted-img-1.png"); !ok || imgRect.W < 500 {
		t.Fatalf("expected full-size fitted lightbox image (W>=500), ok=%v rect=%+v", ok, imgRect)
	}

	st.StepLightboxGallery(1)
	waitLightboxSize(800, 200)
	tt.Frame()
	if !tt.HasText("800 \u00d7 200") {
		t.Fatalf("expected second gallery image original '800 × 200', texts=%v", tt.Texts())
	}

	st.CloseLightbox()
	tt.Frame()
	st.AddAttachment(Attachment{
		ID:       "img-mem",
		Name:     "pasted-mem.png",
		MimeType: "image/png",
		Thumb:    thumbMem,
		RawPNG:   rawMem,
	})
	tt.Frame()
	if err := tt.Click("Preview pasted-mem.png"); err != nil {
		t.Fatalf("click composer attachment tile: %v", err)
	}
	waitLightboxSize(500, 250)
	tt.Frame()
	if !tt.HasText("500 \u00d7 250") {
		t.Fatalf("expected composer attachment original '500 × 250', texts=%v", tt.Texts())
	}
	st.CloseLightbox()
	tt.Frame()
	assertReactiveClean(t, tt)
}

func TestChatUIPerfInvariantsFoldToolsUsageThumbAndStepCap(t *testing.T) {
	t.Run("tools-and-context-usage-value-equality-and-fold-memo-stability", func(t *testing.T) {
		st := NewSessionState("s-perf-sig", "Perf")
		r1 := NewMessageRow("r1", "t1", RoleReasoning, "Thinking", true)
		r2 := NewMessageRow("r2", "t1", RoleTool, "", false)
		r2.SetTools([]ToolBlock{{ID: "b1", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusDone}})
		st.AppendRow(r1)
		st.AppendRow(r2)

		var toolWakes, usageWakes, foldRuns int
		tt := ui.NewTester(func() {
			ui.WatchFunc(func() []ToolBlock { return r2.Tools.Get() }, func(_, _ []ToolBlock) {
				toolWakes++
			}, nil)
			ui.WatchFunc(func() *ContextUsage { return st.ContextUsage.Get() }, func(_, _ *ContextUsage) {
				usageWakes++
			}, nil)
			foldMemo := ui.NewMemoFunc(func() TurnFoldResult {
				foldRuns++
				return computeTurnFoldReactive(st.Rows.Get(), setToMap(st.SettledTurns), setToMap(st.ExpandedTurns), true)
			}, turnFoldResultEqual)
			ui.Text(func() string { return fmt.Sprintf("%d", len(foldMemo.Get().WorkRuns.RunsByAnchor)) })
		}, 320, 120)
		defer tt.Close()
		tt.Frame()

		baseToolWakes := toolWakes
		baseFoldRuns := foldRuns
		for i := 0; i < 8; i++ {
			r1.AppendText(" token")
			dup := NewMessageRow("r2", "t1", RoleTool, "", false)
			dup.SetTools([]ToolBlock{{ID: "b1", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusDone}})
			st.AppendRow(dup)
			tt.Frame()
		}
		if toolWakes != baseToolWakes {
			t.Fatalf("unchanged Tools woke subscribers %d times, want 0", toolWakes-baseToolWakes)
		}
		if foldRuns != baseFoldRuns {
			t.Fatalf("streaming reasoning tokens recomputed foldMemo %d times, want 0", foldRuns-baseFoldRuns)
		}

		st.ContextUsage.Set(&ContextUsage{UsedTokens: 1000, WindowTokens: 10000, Percentage: 10})
		tt.Frame()
		baseUsageWakes := usageWakes
		st.ContextUsage.Set(&ContextUsage{UsedTokens: 1000, WindowTokens: 10000, Percentage: 10})
		tt.Frame()
		if usageWakes != baseUsageWakes {
			t.Fatalf("identical ContextUsage woke subscribers %d times, want 0", usageWakes-baseUsageWakes)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("viewed-image-thumb-decodes-scaled-and-opens-fullres-lightbox", func(t *testing.T) {
		dir := t.TempDir()
		raw := encodeSolidTestPNG(t, 640, 320, color.RGBA{R: 50, G: 140, B: 210, A: 255})
		imgPath := filepath.Join(dir, "viewed-shot.png")
		if err := os.WriteFile(imgPath, raw, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		st := NewSessionState("s-viewed-img", "Viewed Image")
		row := NewMessageRow("t-img", "t1", RoleTool, "", false)
		row.SetTools([]ToolBlock{{
			ID:          "view-1",
			Kind:        "tool",
			Name:        "view_file",
			Path:        imgPath,
			ViewedImage: imgPath,
			Status:      ToolStatusDone,
		}})
		st.AppendRow(row)

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: st})
		}, 900, 640)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Preview viewed-shot.png"); err != nil {
			t.Fatalf("click viewed image thumb: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		upgraded := false
		for time.Now().Before(deadline) {
			tt.Frame()
			if cur := st.Lightbox.Peek(); cur != nil && cur.fullRes {
				if bmp, ok := cur.Source.(*ui.Bitmap); ok && bmp != nil {
					w, h := bmp.Size()
					if w == 640 && h == 320 {
						upgraded = true
						break
					}
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !upgraded {
			t.Fatalf("viewed image lightbox did not upgrade to full-res 640x320: cur=%+v", st.Lightbox.Peek())
		}
		st.CloseLightbox()
		tt.Frame()
		assertReactiveClean(t, tt)
	})

	t.Run("huge-workrun-caps-initial-rendered-steps-and-expands-on-click", func(t *testing.T) {
		st := NewSessionState("s-huge-run", "Huge Run")
		for i := 0; i < 36; i++ {
			r := NewMessageRow(fmt.Sprintf("step-%02d", i), "t1", RoleTool, "", false)
			r.SetTools([]ToolBlock{{
				ID:      fmt.Sprintf("blk-%02d", i),
				Kind:    "tool",
				Name:    "read_file",
				Path:    fmt.Sprintf("file_%02d.go", i),
				Summary: fmt.Sprintf("file_%02d.go", i),
				Status:  ToolStatusDone,
			}})
			st.AppendRow(r)
		}
		st.ExpandedToolRuns.Add("workrun:step-00")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: st})
		}, 820, 720)
		defer tt.Close()
		tt.Frame()

		if tt.HasText("file_00.go") {
			t.Fatal("expected earliest step capped before clicking Show more")
		}
		if !tt.HasText("file_35.go") {
			t.Fatalf("expected latest step rendered, texts=%v", tt.Texts())
		}
		if err := tt.Click("Show 6 earlier steps"); err != nil {
			t.Fatalf("click show earlier steps: %v (texts=%v)", err, tt.Texts())
		}
		tt.Frame()
		if !tt.HasText("file_00.go") {
			t.Fatal("expected earliest step rendered after clicking Show earlier steps")
		}
		assertReactiveClean(t, tt)
	})

	t.Run("set-attachments-refreshes-user-row-with-unchanged-text", func(t *testing.T) {
		st := NewSessionState("s-att-rev", "Attachment Refresh")
		uRow := NewMessageRow("u-att", "t1", RoleUser, "same message body", false)
		st.AppendRow(uRow)

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: st})
		}, 820, 420)
		defer tt.Close()
		tt.Frame()
		if tt.HasText("echoed-spec.pdf") {
			t.Fatalf("unexpected attachment before SetAttachments: %v", tt.Texts())
		}
		uRow.SetAttachments([]Attachment{{ID: "att-1", Name: "echoed-spec.pdf", Path: "/tmp/echoed-spec.pdf", SizeBytes: 2048}})
		tt.Frame()
		if !tt.HasText("echoed-spec.pdf") {
			t.Fatalf("expected attachment rendered after SetAttachments with unchanged text, texts=%v", tt.Texts())
		}
		assertReactiveClean(t, tt)
	})

	t.Run("todo-step-renders-checklist-drawer-and-tray-counts-completed", func(t *testing.T) {
		zhToks := testChatTokens()
		zhToks.Locale = config.LocaleZhCN
		todoJSON := `[{"title":"Inspect parser","status":"completed"},` +
			`{"title":"Render checklist","status":"in_progress"},` +
			`{"title":"Run tests","status":"pending"}]`
		todoBlk := ToolBlock{
			ID:            "tb-todo",
			Kind:          "tool",
			Name:          "update_steps",
			Summary:       "1/3 \u00b7 Render checklist",
			Status:        ToolStatusDone,
			TodoStepsJSON: todoJSON,
		}
		pres := resolveToolBlockPresentation(zhToks, todoBlk)
		if pres.iconName != icons.TodoList || pres.displayVerb != "已更新任务清单" {
			t.Fatalf("update_steps presentation = %+v, want TodoList + 已更新任务清单", pres)
		}
		mtBlk := ToolBlock{
			ID:      "tb-mt",
			Kind:    "tool",
			Name:    "manage_task",
			Summary: "status \u00b7 task-4300",
			Status:  ToolStatusDone,
		}
		mtPres := resolveToolBlockPresentation(zhToks, mtBlk)
		if mtPres.iconName != icons.Terminal || mtPres.displayVerb != "后台任务" {
			t.Fatalf("manage_task presentation = %+v, want Terminal + 后台任务", mtPres)
		}
		wfRunBlk := ToolBlock{
			ID:      "tb-wf-run",
			Kind:    "tool",
			Name:    "run_workflow",
			Summary: "Delphi Idea-Spark",
			Status:  ToolStatusRunning,
		}
		wfRunPres := resolveToolBlockPresentation(zhToks, wfRunBlk)
		if wfRunPres.iconName != icons.Agent || wfRunPres.displayVerb != "正在运行工作流" {
			t.Fatalf("run_workflow running presentation = %+v, want Agent + 正在运行工作流", wfRunPres)
		}
		wfDoneBlk := ToolBlock{
			ID:      "tb-wf-done",
			Kind:    "tool",
			Name:    "run_workflow",
			Summary: "Delphi Idea-Spark",
			Status:  ToolStatusDone,
		}
		wfDonePres := resolveToolBlockPresentation(zhToks, wfDoneBlk)
		if wfDonePres.iconName != icons.Agent || wfDonePres.displayVerb != "已运行工作流" {
			t.Fatalf("run_workflow done presentation = %+v, want Agent + 已运行工作流", wfDonePres)
		}
		if stats := localizedToolRunStatsSummary(zhToks, []ToolBlock{wfDoneBlk}); stats != "1 次工具调用" {
			t.Fatalf("run_workflow tool-run stats = %q, want %q", stats, "1 次工具调用")
		}

		st := NewSessionState("s-todo-ui", "Todo UI")
		st.PlanSteps.Set([]PlanStep{
			{Title: "Tray Done", Status: "completed"},
			{Title: "Tray Active", Status: "in_progress"},
			{Title: "Tray Queued", Status: "pending"},
		})
		row := NewMessageRow("m-todo", "t1", RoleTool, "", false)
		row.SetTools([]ToolBlock{todoBlk, mtBlk})
		st.AppendRow(row)
		st.ExpandedToolRuns.Add("m-todo:run:tb-todo")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: zhToks, State: st})
		}, 900, 720)
		defer tt.Close()
		tt.Frame()

		if !tt.HasText("1/3") || !tt.HasText("Tray Active") {
			t.Fatalf("expected composer tray 1/3 and collapsed active preview, texts=%v", tt.Texts())
		}
		if !tt.HasText("已更新任务清单") || !tt.HasText("1/3 \u00b7 Render checklist") {
			t.Fatalf("expected inline todo step header, texts=%v", tt.Texts())
		}
		if !tt.HasText("后台任务") || !tt.HasText("status \u00b7 task-4300") {
			t.Fatalf("expected manage_task step row, texts=%v", tt.Texts())
		}
		if err := tt.Click("Updated tasks 1/3 \u00b7 Render checklist"); err != nil {
			t.Fatalf("click todo step drawer: %v (texts=%v)", err, tt.Texts())
		}
		tt.Advance(400 * time.Millisecond)
		tt.Frame()
		if !tt.HasText("Inspect parser") || !tt.HasText("Run tests") {
			t.Fatalf("expected expanded checklist items inside todo drawer, texts=%v", tt.Texts())
		}
		assertReactiveClean(t, tt)
	})
}

func TestToolBlockLoadFullOutputButtonReplacesOutputInPlace(t *testing.T) {
	st := NewSessionState("s-full-out", "Full Output")
	row := NewMessageRow("m-tool", "t1", RoleTool, "", false)
	row.SetTools([]ToolBlock{{
		ID:              "tc-trunc",
		Kind:            "tool",
		Name:            "run_command",
		Command:         "go test ./...",
		Output:          "head preview\n... [40000 bytes truncated] ...\ntail preview",
		OutputTruncated: true,
		Status:          ToolStatusDone,
	}})
	st.AppendRow(row)
	st.SetDisclosureOpenManual(toolBlockDisclosureKey(row, row.Tools.Peek()[0]), true)

	var requestedID string
	actions := &CallbackActions{
		OnLoadFullToolOutput: func(itemID string, done func(string, error)) {
			requestedID = itemID
			done("COMPLETE_UNTRUNCATED_OUTPUT_BODY", nil)
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens:  testChatTokens(),
			State:   st,
			Actions: actions,
		})
	}, 900, 720)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Load full output") {
		t.Fatalf("expected Load full output button for truncated tool, texts=%v", tt.Texts())
	}
	if err := tt.Click("Load full output"); err != nil {
		t.Fatalf("click Load full output: %v", err)
	}
	tt.Frame()

	if requestedID != "tc-trunc" {
		t.Fatalf("requested itemID = %q, want tc-trunc", requestedID)
	}
	if !tt.HasText("COMPLETE_UNTRUNCATED_OUTPUT_BODY") {
		t.Fatalf("expected replaced full output visible in drawer, texts=%v", tt.Texts())
	}
	if tt.HasText("Load full output") {
		t.Fatalf("Load full output button must disappear after loading full output")
	}
	if row.Tools.Peek()[0].OutputTruncated {
		t.Fatalf("ToolBlock.OutputTruncated must be cleared after load")
	}
	assertReactiveClean(t, tt)
}

func TestMCPToolBlockPresentationAndExpandableArgsOutput(t *testing.T) {
	inMap := map[string]any{
		"ServerName": "agy-app-bridge_74292f30",
		"ToolName":   "agy_bridge",
		"Arguments": map[string]any{
			"action": "read_tail",
			"params": map[string]any{
				"conversation_id": "bbf4c349-d38c-4b42-a400-596ee76eac16",
				"limit":           float64(3),
				"target":          "wsl:Ubuntu-24.04-F",
			},
		},
	}
	mcpName, argSum, argsJSON, ok := ParseMCPToolCall("call_mcp_tool", inMap)
	if !ok || mcpName != "agy-app-bridge/agy_bridge" {
		t.Fatalf("ParseMCPToolCall = (%q, %q, %q, %v), want agy-app-bridge/agy_bridge", mcpName, argSum, argsJSON, ok)
	}
	if !strings.Contains(argSum, "action=read_tail") || !strings.Contains(argSum, "limit=3") {
		t.Fatalf("argSummary = %q, want action=read_tail and limit=3", argSum)
	}
	if !strings.Contains(argsJSON, `"conversation_id": "bbf4c349-d38c-4b42-a400-596ee76eac16"`) {
		t.Fatalf("argsJSON = %q, want pretty-printed conversation_id", argsJSON)
	}

	if clName, clSum, _, clOK := ParseMCPToolCall("mcp__github__list_issues", map[string]any{"repo": "org/app", "state": "open"}); !clOK ||
		clName != "github/list_issues" || !strings.Contains(clSum, "repo=org/app") {
		t.Fatalf("claude MCP parse = (%q, %q, %v)", clName, clSum, clOK)
	}

	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN
	enToks := testChatTokens()
	enToks.Locale = config.LocaleEN

	blk := ToolBlock{
		ID:       "mcp-1",
		Kind:     "mcp",
		Name:     mcpName,
		Summary:  argSum,
		ArgsJSON: argsJSON,
		Output:   "{\n  \"ok\": true,\n  \"count\": 3\n}",
		Status:   ToolStatusDone,
	}
	pZH := resolveToolBlockPresentation(zhToks, blk)
	if pZH.displayVerb != "已运行 MCP" || pZH.target != "agy-app-bridge/agy_bridge" || pZH.targetDetail != argSum || pZH.iconName != icons.StepMCP {
		t.Fatalf("zh MCP presentation = %+v", pZH)
	}
	pEN := resolveToolBlockPresentation(enToks, blk)
	if pEN.displayVerb != "Ran MCP" || pEN.target != "agy-app-bridge/agy_bridge" || pEN.targetDetail != argSum {
		t.Fatalf("en MCP presentation = %+v", pEN)
	}
	liveBlk := blk
	liveBlk.Status = ToolStatusRunning
	if lbl, ic := formatLiveStepStatus(zhToks, liveBlk); !strings.HasPrefix(lbl, "正在运行 MCP agy-app-bridge/agy_bridge") || ic != icons.StepMCP {
		t.Fatalf("zh live MCP status = (%q, %q)", lbl, ic)
	}

	st := NewSessionState("s-mcp", "MCP")
	row := NewMessageRow("m-mcp", "t1", RoleTool, "", false)
	row.SetTools([]ToolBlock{blk})
	st.AppendRow(row)

	if hits := ScanRowMatches(row, "bbf4c349-d38c"); len(hits) == 0 {
		t.Fatalf("expected Find-in-Chat to match MCP ArgsJSON")
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: zhToks, State: st, Actions: &CallbackActions{}})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("已运行 MCP") || !tt.HasText("agy-app-bridge/agy_bridge") || !tt.HasText("action=read_tail") {
		t.Fatalf("expected collapsed MCP row to show verb, name, and arg summary, texts=%v", tt.Texts())
	}
	if tt.HasText("参数") {
		t.Fatalf("expected MCP drawer initially collapsed, texts=%v", tt.Texts())
	}
	if err := tt.Click("agy-app-bridge/agy_bridge"); err != nil {
		t.Fatalf("click MCP row to expand: %v", err)
	}
	tt.Frame()

	if !tt.HasText("参数") || !tt.HasText("bbf4c349-d38c-4b42-a400-596ee76eac16") ||
		!tt.HasText("输出") || !tt.HasText(`"count": 3`) {
		t.Fatalf("expected expanded MCP drawer to show args and output, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestPromptCardElicitationOptionsWhenRequiredSecretAndEmptyFallback(t *testing.T) {
	zhToks := testChatTokens()
	zhToks.Locale = "zh-CN"

	req := &PromptRequest{
		ID:    "elicit-1",
		Kind:  "form",
		Title: "Factory Setup",
		Questions: []PromptQuestion{
			{
				ID:           "q1",
				Prompt:       "1. 工厂和 Bots 关系？",
				Required:     true,
				FreeText:     true,
				OtherFieldID: "q1_other",
				Options: []PromptOption{
					{ID: "1", Label: "独立工厂", Recommended: true},
					{ID: "2", Label: "嵌入 Bots"},
				},
			},
			{
				ID:       "q_extra",
				Prompt:   "补充说明",
				Required: true,
				FreeText: true,
				Secret:   true,
				When:     []PromptWhenCondition{{Key: "q1", Op: "eq", Value: "2"}},
			},
			{
				ID:      "q_bool",
				Prompt:  "是否启用热备份？",
				Type:    "boolean",
				Default: true,
				Options: []PromptOption{{ID: "true", Label: "True"}, {ID: "false", Label: "False"}},
			},
		},
	}
	cs := NewPromptCardState(req)
	if !slices.Equal(cs.Selected["q_bool"], []string{"true"}) {
		t.Fatalf("boolean default not pre-selected: %+v", cs.Selected)
	}

	var gotRes *PromptResolution
	tt := ui.NewTester(func() {
		RenderPromptCard(zhToks, cs, nil, func(res PromptResolution) {
			cp := res
			gotRes = &cp
		})
	}, 760, 420)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("独立工厂") || !tt.HasText("推荐") || !tt.HasText("第 1 / 2 题") {
		t.Fatalf("expected 2 active questions (q_extra hidden by When) with option & badge, texts=%v", tt.Texts())
	}

	if err := tt.Click("Option 2 嵌入 Bots"); err != nil {
		t.Fatalf("click option 2: %v", err)
	}
	tt.Frame()
	if !tt.HasText("第 2 / 3 题") || !tt.HasText("补充说明 *") {
		t.Fatalf("selecting q1=2 must activate conditional required q_extra (step 2/3), texts=%v", tt.Texts())
	}

	if err := tt.Click("Skip question"); err != nil {
		t.Fatalf("step to boolean step 3/3: %v", err)
	}
	tt.Frame()
	if !tt.HasText("是") || !tt.HasText("否") {
		t.Fatalf("boolean options must render localized zh Yes/No labels, texts=%v", tt.Texts())
	}
	if err := tt.Click("Submit answer"); err != nil {
		t.Fatalf("click submit while required q_extra unanswered: %v", err)
	}
	tt.Frame()
	if gotRes != nil || cs.StepIndex.Peek() != 1 {
		t.Fatalf("submit with missing required q_extra must jump to step 1 without resolving: res=%+v step=%d",
			gotRes, cs.StepIndex.Peek())
	}

	cs.CustomAnswers["q_extra"].Set("secret-note")
	if err := tt.Click("Previous question"); err != nil {
		t.Fatalf("back to q1: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Option 1 独立工厂"); err != nil {
		t.Fatalf("switch back to option 1: %v", err)
	}
	tt.Frame()
	if !tt.HasText("第 2 / 2 题") {
		t.Fatalf("switching q1=1 must hide q_extra again (2/2), texts=%v", tt.Texts())
	}
	if err := tt.Click("Submit answer"); err != nil {
		t.Fatalf("click submit on final step: %v", err)
	}
	tt.Frame()
	if gotRes == nil || gotRes.Decision != "answer" || !slices.Equal(gotRes.Answers["q1"], []string{"1"}) {
		t.Fatalf("unexpected resolved prompt: %+v", gotRes)
	}
	if _, leaked := gotRes.CustomAnswers["q_extra"]; leaked {
		t.Fatalf("hidden conditional answer q_extra leaked into resolution: %+v", gotRes.CustomAnswers)
	}
	assertReactiveClean(t, tt)

	urlReq := &PromptRequest{
		ID:             "elicit-url",
		Kind:           "form",
		Title:          "External Auth",
		Summary:        "Complete OAuth in browser",
		CommandPreview: "https://github.com/login/device",
	}
	urlCS := NewPromptCardState(urlReq)
	var urlRes *PromptResolution
	ttURL := ui.NewTester(func() {
		RenderPromptCard(zhToks, urlCS, nil, func(res PromptResolution) {
			cp := res
			urlRes = &cp
		})
	}, 640, 260)
	defer ttURL.Close()
	ttURL.Frame()
	if !ttURL.HasText("https://github.com/login/device") {
		t.Fatalf("URL-mode elicitation fallback must render URL, texts=%v", ttURL.Texts())
	}
	if err := ttURL.Click("Submit answer"); err != nil {
		t.Fatalf("click continue on URL-mode elicitation: %v", err)
	}
	if urlRes == nil || urlRes.Decision != "answer" {
		t.Fatalf("URL-mode elicitation continue resolution = %+v", urlRes)
	}
	assertReactiveClean(t, ttURL)
}

func TestAskQuestionToolBlockDisplayStatsAndDrawer(t *testing.T) {
	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN
	enToks := testChatTokens()
	enToks.Locale = config.LocaleEN

	multiBlk := ToolBlock{
		ID:               "ask-1",
		Kind:             "tool",
		Name:             "ask_question",
		Summary:          "1. 产品定位：工厂和 Bots 怎么配合？",
		QuestionCount:    4,
		QuestionResolved: true,
		Output:           "Q1: 1. 产品定位：工厂和 Bots 怎么配合？\nA1: 独立模块，Bots 充当值班厂长",
		Status:           ToolStatusDone,
	}
	pZH := resolveToolBlockPresentation(zhToks, multiBlk)
	if pZH.displayVerb != "已提问" || pZH.target != "4 个问题" ||
		pZH.targetDetail != "1. 产品定位：工厂和 Bots 怎么配合？" || pZH.iconName != icons.ShieldQuestion {
		t.Fatalf("zh multi ask presentation = %+v", pZH)
	}
	pEN := resolveToolBlockPresentation(enToks, multiBlk)
	if pEN.displayVerb != "Asked" || pEN.target != "4 questions" ||
		pEN.targetDetail != "1. 产品定位：工厂和 Bots 怎么配合？" {
		t.Fatalf("en multi ask presentation = %+v", pEN)
	}

	singleBlk := ToolBlock{
		ID:            "ask-2",
		Kind:          "tool",
		Name:          "AskUserQuestion",
		Summary:       "Confirm release target?",
		QuestionCount: 1,
		Output:        "Q1: Confirm release target?",
		Status:        ToolStatusRunning,
	}
	if lbl, ic := formatLiveStepStatus(zhToks, singleBlk); lbl != "正在提问 Confirm release target?" || ic != icons.ShieldQuestion {
		t.Fatalf("zh live single ask = (%q, %q)", lbl, ic)
	}
	if lbl, ic := formatLiveStepStatus(enToks, singleBlk); lbl != "Asking Confirm release target?" || ic != icons.ShieldQuestion {
		t.Fatalf("en live single ask = (%q, %q)", lbl, ic)
	}

	statsZH := localizedToolRunStatsSummary(zhToks, []ToolBlock{multiBlk, singleBlk})
	if statsZH != "提问 2 次" {
		t.Fatalf("zh ask stats = %q, want %q", statsZH, "提问 2 次")
	}
	statsEN := localizedToolRunStatsSummary(enToks, []ToolBlock{multiBlk, singleBlk})
	if statsEN != "Asked 2 questions" {
		t.Fatalf("en ask stats = %q, want %q", statsEN, "Asked 2 questions")
	}

	st := NewSessionState("s-ask", "Ask")
	row := NewMessageRow("m-ask", "t1", RoleTool, "", false)
	row.SetTools([]ToolBlock{multiBlk})
	st.AppendRow(row)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: zhToks, State: st, Actions: &CallbackActions{}})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("已提问") || !tt.HasText("4 个问题") || !tt.HasText("1. 产品定位：工厂和 Bots 怎么配合？") {
		t.Fatalf("expected collapsed ask_question row to show verb, count, and summary, texts=%v", tt.Texts())
	}
	if tt.HasText("A1: 独立模块，Bots 充当值班厂长") {
		t.Fatalf("expected ask_question drawer initially collapsed, texts=%v", tt.Texts())
	}
	if err := tt.Click("4 个问题"); err != nil {
		t.Fatalf("click ask_question row to expand: %v", err)
	}
	tt.Frame()
	if !tt.HasText("A1: 独立模块，Bots 充当值班厂长") {
		t.Fatalf("expected expanded ask_question drawer to show Q&A output, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestIdleActivityLineAndHiddenWindowStopAnimFrames(t *testing.T) {
	toks := testChatTokens()
	st := NewSessionState("s-idle-anim", "IdleAnim")
	st.ActivityLine.Set("Waiting for review")
	st.Busy.Set(false)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: toks, State: st, Actions: &CallbackActions{}})
	}, 720, 480)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("Waiting for review") {
		t.Fatalf("expected explicit idle activity line to render, texts=%v", tt.Texts())
	}
	st.Busy.Set(true)
	tt.Frame()
	tt.SetWindowHidden(true)
	tt.Frame()
	tt.SetWindowHidden(false)
	tt.Frame()
	assertReactiveClean(t, tt)
}

func TestTextShimmerHighlightsGlyphsWhiteWithZeroBackgroundBox(t *testing.T) {
	darkCT := resolveChatTokens(testChatTokens(), DefaultFontScale)
	darkCT.IsLight = false
	cardBG := s.RGB(0x24, 0x24, 0x24)
	mutedText := s.RGB(130, 130, 130)

	var ctx *ui.Context
	tt := ui.NewTester(func() {
		ctx = ui.Current()
		ui.Box().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Background(cardBG),
			s.Padding(12),
		).Children(func() {
			el := ui.Text("MMMMMM Processing...").Style(
				darkCT.sansStyle(14, s.Medium),
				s.TextColor(mutedText),
				s.NoWrap(true),
			)
			applyStaticTextShimmer(el, true, darkCT)
		})
	}, 260, 56)
	defer tt.Close()
	tt.Frame()

	rect, ok := tt.Find("MMMMMM Processing...")
	if !ok {
		t.Fatal("expected shimmering text element")
	}
	cur := ctx.Now().UnixMilli() % textShimmerCycleMS
	if cur < 0 {
		cur += textShimmerCycleMS
	}
	d := int64(520) - cur
	if d <= 0 {
		d += textShimmerCycleMS
	}
	tt.Advance(time.Duration(d) * time.Millisecond)
	tt.Frame()
	img := tt.Image()

	x0, y0 := max(int(rect.X), 0), max(int(rect.Y), 0)
	x1, y1 := min(int(rect.X+rect.W), img.Bounds().Max.X), min(int(rect.Y+rect.H), img.Bounds().Max.Y)
	maxLuma := uint8(0)
	bgExact := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			o := img.PixOffset(x, y)
			r, g, b := img.Pix[o], img.Pix[o+1], img.Pix[o+2]
			if r < 0x24 || g < 0x24 || b < 0x24 {
				t.Fatalf("dark box artifact at (%d,%d): rgb=(%d,%d,%d) darker than card bg #242424", x, y, r, g, b)
			}
			if r == 0x24 && g == 0x24 && b == 0x24 {
				bgExact++
			}
			if r > maxLuma {
				maxLuma = r
			}
		}
	}
	if bgExact < 50 {
		t.Fatalf("expected untouched #242424 background pixels inside text box (no translucent rect), got only %d", bgExact)
	}
	if maxLuma < 200 {
		t.Fatalf("expected shimmering text glyphs to highlight white (>=200), got maxLuma=%d", maxLuma)
	}
}

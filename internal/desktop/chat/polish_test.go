package chat

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/egoist/mygo/ui"
)

func TestChatOpenUIRenderingAndActionForwarding(t *testing.T) {
	state := NewSessionState("s-openui", "OpenUI Chat")
	row := NewMessageRow("m-oui", "t1", RoleAssistant, strings.Join([]string{
		"Summary card:",
		"```openui",
		"$note = \"\"",
		"root = Stack([inp, live, btn])",
		"inp = Input(\"note\", \"Add note...\", $note)",
		"live = Text(\"Draft note: \" + $note)",
		"btn = Button(\"Approve Plan\", Action([@ToAssistant(\"Approved: \" + $note)]), \"primary\")",
		"```",
	}, "\n"), false)
	state.AppendRow(row)

	var gotMsgID string
	var gotEv openui.ActionEvent
	actions := &CallbackActions{
		OnOpenUIAction: func(msgID string, ev openui.ActionEvent) {
			gotMsgID = msgID
			gotEv = ev
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("note"); err != nil {
		t.Fatalf("focus embedded openui input: %v", err)
	}
	tt.Type("ship")
	tt.Frame()
	if !tt.HasText("Draft note: ship") {
		t.Fatalf("expected reactive embedded OpenUI text updated, texts=%v", tt.Texts())
	}
	if err := tt.Click("Approve Plan"); err != nil {
		t.Fatalf("click embedded openui button: %v", err)
	}
	tt.Frame()
	if gotMsgID != "m-oui" || gotEv.Type != "continue_conversation" || gotEv.HumanFriendlyMessage != "Approved: ship" {
		t.Fatalf("unexpected OpenUI action event: msg=%q ev=%+v", gotMsgID, gotEv)
	}
	assertReactiveClean(t, tt)
}

func TestChatOpenUIStreamingToCompletePreservesRuntimeState(t *testing.T) {
	state := NewSessionState("s-openui-stream", "Streaming OpenUI")
	part1 := strings.Join([]string{
		"```openui",
		"$note = \"\"",
		"root = Stack([inp, live, btn])",
		"inp = Input(\"note\", \"Add note...\", $note)",
		"live = Text(\"Draft note: \" + $note)",
		"btn = Button(\"Approve Plan\", Action([@ToAssistant(\"Approved: \" + $note)]), \"primary\")",
	}, "\n")
	row := NewMessageRow("m-stream", "t1", RoleAssistant, part1, true)
	state.AppendRow(row)

	var gotEv openui.ActionEvent
	actions := &CallbackActions{
		OnOpenUIAction: func(_ string, ev openui.ActionEvent) {
			gotEv = ev
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("note"); err != nil {
		t.Fatalf("focus streaming openui input: %v", err)
	}
	tt.Type("draft")
	tt.Frame()
	if !tt.HasText("Draft note: draft") {
		t.Fatalf("expected live streaming OpenUI text updated, texts=%v", tt.Texts())
	}

	row.AppendText("\n```\nDone.")
	row.MarkDone()
	tt.Frame()
	if !tt.HasText("Draft note: draft") {
		t.Fatalf("expected $note state preserved across streaming -> complete, texts=%v", tt.Texts())
	}
	if err := tt.Click("Approve Plan"); err != nil {
		t.Fatalf("click Approve Plan after MarkDone: %v", err)
	}
	tt.Frame()
	if gotEv.HumanFriendlyMessage != "Approved: draft" {
		t.Fatalf("expected action to carry preserved streaming $note, got %+v", gotEv)
	}
	assertReactiveClean(t, tt)
}

func TestMessageRailWidthHideAndKeyboardNavigation(t *testing.T) {
	state := NewSessionState("s-rail", "Rail Chat")
	var jumped OutlineEntry
	actions := &CallbackActions{
		OnJumpToOutline: func(e OutlineEntry) { jumped = e },
	}
	var entries []OutlineEntry
	for i := 1; i <= 15; i++ {
		id := fmt.Sprintf("u-%d", i)
		entries = append(entries, OutlineEntry{
			MessageID: id,
			Sequence:  int64(i),
			Role:      RoleUser,
			Title:     fmt.Sprintf("Topic %d", i),
			Preview:   fmt.Sprintf("Detailed body %d", i),
		})
	}
	state.Outline.Set(entries)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 480, 640)
	defer tt.Close()
	tt.Frame()

	if _, ok := tt.Find("Message rail"); ok {
		t.Fatal("expected MessageRail hidden below 512px width")
	}

	tt.Resize(760, 640)
	tt.Frame()
	if _, ok := tt.Find("Message rail"); !ok {
		t.Fatal("expected MessageRail visible at 760px width")
	}

	if err := tt.Focus("Message rail"); err != nil {
		t.Fatalf("focus message rail: %v", err)
	}
	tt.Key(0, ui.KeyEnd)
	tt.Frame()
	if _, ok := tt.Find("Rail jump list"); !ok {
		t.Fatal("expected searchable jump list opened for long chat (>12 items)")
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if jumped.MessageID != "u-15" {
		t.Fatalf("expected Enter after End to jump to u-15, got %+v", jumped)
	}

	r15AfterJump, ok := tt.Find("Rail tick u-15")
	if !ok || r15AfterJump.W < 15 {
		t.Fatalf("expected active rail tick u-15 highlighted (width=16), got %+v ok=%v", r15AfterJump, ok)
	}
	tt.Key(0, ui.KeyHome)
	tt.Frame()
	r1AfterHome, ok := tt.Find("Rail tick u-1")
	if !ok || r1AfterHome.W < 15 {
		t.Fatalf("expected Home after jump to move highlighted tick to u-1 (width=16), got %+v ok=%v", r1AfterHome, ok)
	}
	r15AfterHome, _ := tt.Find("Rail tick u-15")
	if r15AfterHome.W >= 15 {
		t.Fatalf("expected previous active tick u-15 unhighlighted after Home, got %+v", r15AfterHome)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if jumped.MessageID != "u-1" {
		t.Fatalf("expected Enter after Home to jump to u-1, got %+v", jumped)
	}
	assertReactiveClean(t, tt)
}

func TestTwoPhaseFindAndAutoExpandFolds(t *testing.T) {
	state := NewSessionState("s-find", "Find Chat")
	longUser := strings.Repeat("alpha context line\n", 12) + "needle-user-fold"
	u1 := NewMessageRow("u1", "t1", RoleUser, longUser, false)
	w1 := NewMessageRow("w1", "t1", RoleTool, "", false)
	w1.SetTools([]ToolBlock{
		{ID: "b1", Kind: "thinking", Name: "thinking", Summary: "plan step", Status: ToolStatusDone},
		{ID: "b2", Kind: "tool", Name: "grep", Output: "needle-tool-run", Status: ToolStatusDone},
	})
	a1 := NewMessageRow("a1", "t1", RoleAssistant, "Final answer", false)
	a1.EndsAnswer = true
	state.AppendRow(u1)
	state.AppendRow(w1)
	state.AppendRow(a1)
	state.SettledTurns.Add("t1")

	actions := &CallbackActions{
		OnSearchHistory: func(query, _ string) []FindMatch {
			if strings.Contains(strings.ToLower("needle-archived"), strings.ToLower(query)) {
				return []FindMatch{
					{MessageID: "archived-0", Sequence: 1, Occurrence: 0},
					{MessageID: "u1", Sequence: 2, Occurrence: 0},
					{MessageID: "w1", Sequence: 3, Occurrence: 0},
				}
			}
			return nil
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 760)
	defer tt.Close()
	tt.Frame()

	if tt.HasText("needle-tool-run") {
		t.Fatal("expected needle-tool-run initially hidden inside folded TurnFold/ToolRun")
	}

	res := RunTwoPhaseFind(state, actions, "needle", "w1")
	tt.Frame()
	if res.Phase != "complete" || res.Total != 3 {
		t.Fatalf("expected 3 total matches (1 host-backed + 2 loaded), got %+v", res)
	}
	if res.Matches[res.ActiveIndex].MessageID != "w1" {
		t.Fatalf("expected anchor-first match on w1, got %+v", res.Matches[res.ActiveIndex])
	}
	if !state.ExpandedTurns.PeekHas("t1") {
		t.Fatal("expected folded TurnFold auto-expanded when revealing w1")
	}
	if !state.ExpandedToolRuns.PeekHas("w1:run:b1") {
		t.Fatal("expected folded ToolRun w1:run:b1 auto-expanded when revealing match")
	}
	if !tt.HasText("needle-tool-run") {
		t.Fatalf("expected needle-tool-run visibly revealed in mounted transcript, texts=%v", tt.Texts())
	}

	mNext, ok := StepFindMatch(state, actions, -1)
	tt.Frame()
	if !ok || mNext.MessageID != "u1" {
		t.Fatalf("expected stepping backward to hit u1, got ok=%v match=%+v", ok, mNext)
	}
	if !u1.UserExpanded.Peek() {
		t.Fatal("expected long folded user message auto-expanded when revealing match")
	}
	assertReactiveClean(t, tt)
}

func TestImageLightboxZoomAndEscClose(t *testing.T) {
	state := NewSessionState("s-lb", "Lightbox Chat")
	state.AddAttachment(Attachment{
		ID:       "att-1",
		Name:     "diagram.png",
		Path:     "D:\\dev\\diagram.png",
		MimeType: "image/png",
	})

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 860, 680)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Preview diagram.png"); err != nil {
		t.Fatalf("click image attachment preview: %v", err)
	}
	tt.Frame()
	if state.Lightbox.Peek() == nil {
		t.Fatal("expected lightbox opened after clicking attachment preview")
	}
	if err := tt.Click("Lightbox zoom in"); err != nil {
		t.Fatalf("click zoom in: %v", err)
	}
	tt.Frame()
	if state.LightboxZoom.Peek() != 1.25 {
		t.Fatalf("expected zoom 1.25, got %v", state.LightboxZoom.Peek())
	}
	if err := tt.Click("Lightbox reset zoom"); err != nil {
		t.Fatalf("click reset zoom: %v", err)
	}
	tt.Frame()
	if state.LightboxZoom.Peek() != 1.0 {
		t.Fatalf("expected zoom reset to 1.0, got %v", state.LightboxZoom.Peek())
	}
	if err := tt.Focus("Image lightbox"); err != nil {
		t.Fatalf("focus lightbox: %v", err)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if state.Lightbox.Peek() != nil {
		t.Fatal("expected Esc to close image lightbox")
	}
	assertReactiveClean(t, tt)
}

func TestStartTwoPhaseFindAsyncAndGenerationGuard(t *testing.T) {
	state := NewSessionState("s-find-async", "Async Find")
	state.AppendRow(NewMessageRow("m1", "t1", RoleAssistant, "needle in loaded transcript", false))
	state.Find.Open.Set(true)

	q1Started := make(chan struct{})
	q1Gate := make(chan struct{})
	q2Gate := make(chan struct{})
	var mu sync.Mutex
	var queries []string

	actions := &CallbackActions{
		OnSearchHistory: func(query, _ string) []FindMatch {
			mu.Lock()
			queries = append(queries, query)
			mu.Unlock()
			switch query {
			case "needle":
				close(q1Started)
				<-q1Gate
				return []FindMatch{{MessageID: "old-1", Sequence: 1, Occurrence: 0}}
			case "needlex":
				<-q2Gate
				return []FindMatch{{MessageID: "old-2", Sequence: 2, Occurrence: 0}}
			default:
				return nil
			}
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 760)
	defer tt.Close()
	tt.Frame()

	res1 := StartTwoPhaseFind(state, actions, "needle", "m1")
	if res1.Phase != "anchor" || res1.Total != 1 {
		t.Fatalf("expected immediate anchor phase result, got %+v", res1)
	}
	select {
	case <-q1Started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async SearchHistory q1")
	}

	res2 := StartTwoPhaseFind(state, actions, "needlex", "m1")
	if res2.Phase != "anchor" || res2.Query != "needlex" {
		t.Fatalf("expected immediate anchor phase for q2, got %+v", res2)
	}

	close(q1Gate)
	time.Sleep(30 * time.Millisecond)
	tt.Frame()
	if cur := state.Find.Result.Peek(); cur.Query != "needlex" || cur.Phase != "anchor" {
		t.Fatalf("stale q1 completion overwrote newer q2 state: %+v", cur)
	}

	close(q2Gate)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if state.Find.Result.Peek().Phase == "complete" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	final := state.Find.Result.Peek()
	if final.Phase != "complete" || final.Query != "needlex" || final.Total != 1 || final.Matches[0].MessageID != "old-2" {
		t.Fatalf("expected q2 complete with old-2 match, got %+v", final)
	}
	assertReactiveClean(t, tt)
}

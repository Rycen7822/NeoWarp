package chat

import (
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/syntax"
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
	tt.Advance(200 * time.Millisecond)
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

func TestChatStateFindLightboxRailAndPickerRegressions(t *testing.T) {
	if got := ClampLightboxZoom(float32(math.NaN())); got != 1.0 {
		t.Fatalf("ClampLightboxZoom(NaN) = %v, want 1.0", got)
	}
	if got := ClampLightboxZoom(float32(math.Inf(1))); got != 1.0 {
		t.Fatalf("ClampLightboxZoom(+Inf) = %v, want 1.0", got)
	}
	if got := ClampLightboxZoom(float32(math.Inf(-1))); got != 1.0 {
		t.Fatalf("ClampLightboxZoom(-Inf) = %v, want 1.0", got)
	}

	state := NewSessionState("s-reg", "Regressions")
	state.QueueRevision.Set("rev-42")
	if got := state.QueueRevision.Peek(); got != "rev-42" {
		t.Fatalf("QueueRevision = %q, want rev-42", got)
	}
	if !HasQueueTray(nil, QueuePauseState{Paused: true, Reason: "limit"}) {
		t.Fatal("HasQueueTray must be true for paused empty queue")
	}
	if HasQueueTray(nil, QueuePauseState{}) {
		t.Fatal("HasQueueTray must be false for unpaused empty queue")
	}

	state.Find.Result.Set(FindResult{
		Query:       "x",
		Phase:       "complete",
		Total:       3,
		ActiveIndex: -1,
		Matches: []FindMatch{
			{MessageID: "m0", GlobalIndex: 0},
			{MessageID: "m1", GlobalIndex: 1},
			{MessageID: "m2", GlobalIndex: 2},
		},
	})
	mPrev, ok := StepFindMatch(state, nil, -1)
	if !ok || mPrev.MessageID != "m2" || state.Find.Result.Peek().ActiveIndex != 2 {
		t.Fatalf("StepFindMatch(-1) from -1 = (%+v, ok=%v, idx=%d), want m2/2",
			mPrev, ok, state.Find.Result.Peek().ActiveIndex)
	}

	entries := make([]OutlineEntry, 40)
	for i := range entries {
		entries[i] = OutlineEntry{MessageID: fmt.Sprintf("o-%d", i), Sequence: int64(i + 1), Role: RoleUser}
	}
	ticks := SelectRailTicks(entries, 1, 24)
	if len(ticks) > 24 || ticks[0] != 0 || ticks[len(ticks)-1] != 39 {
		t.Fatalf("SelectRailTicks(40, 1, 24) = %v (len=%d)", ticks, len(ticks))
	}
	foundActive := false
	for i, idx := range ticks {
		if idx == 1 {
			foundActive = true
		}
		if i > 0 && idx <= ticks[i-1] {
			t.Fatalf("SelectRailTicks not strictly sorted: %v", ticks)
		}
	}
	if !foundActive {
		t.Fatalf("SelectRailTicks omitted activeIdx=1: %v", ticks)
	}
	if got1 := SelectRailTicks(entries, 5, 1); len(got1) != 1 || got1[0] != 5 {
		t.Fatalf("SelectRailTicks(maxTicks=1) = %v, want [5]", got1)
	}
	if got2 := SelectRailTicks(entries, 5, 2); len(got2) != 2 || got2[0] != 0 || got2[1] != 39 {
		t.Fatalf("SelectRailTicks(maxTicks=2) = %v, want [0 39]", got2)
	}

	picker := NewPickerState()
	SyncPickerFromText(picker, "hello @main", 11, func(_ PickerMode, _ string) []PickerItem {
		return []PickerItem{{ID: "f1", Kind: "file", Label: "main.go", InsertText: "@main.go"}}
	})
	resCaretBefore := HandleComposerKey(ui.KeyEnter, 0, "hello @main", 3, false, true, state.History, picker)
	if resCaretBefore.Action != ComposerKeyHandled || picker.Open.Peek() {
		t.Fatalf("caret before TriggerStart must close picker without accept, got %+v open=%v",
			resCaretBefore, picker.Open.Peek())
	}

	state.AppendRow(NewMessageRow("msg-1", "t1", RoleUser, "first needle", false))
	state.AppendRow(NewMessageRow("msg-2", "t1", RoleAssistant, "second needle", false))
	state.Outline.Set([]OutlineEntry{
		{MessageID: "msg-1", Sequence: 1, Role: RoleUser, Title: "first"},
		{MessageID: "msg-2", Sequence: 2, Role: RoleUser, Title: "second"},
	})
	state.ToggleFind(true)
	RunTwoPhaseFind(state, nil, "needle", "")
	state.RemoveRowsAfter("msg-1", false)
	afterRewind := state.Find.Result.Peek()
	if afterRewind.Total != 1 || len(afterRewind.Matches) != 1 || afterRewind.Matches[0].MessageID != "msg-1" {
		t.Fatalf("RemoveRowsAfter left stale find matches: %+v", afterRewind)
	}
	if len(state.Outline.Peek()) != 1 || state.Outline.Peek()[0].MessageID != "msg-1" {
		t.Fatalf("RemoveRowsAfter left stale outline: %+v", state.Outline.Peek())
	}

	state.PrependHistory([]*MessageRow{NewMessageRow("hist-1", "t0", RoleUser, "older", false)}, false, "")
	autoRow := state.AppendRow(NewMessageRow("", "t2", RoleAssistant, "auto generated", false))
	if autoRow == nil || autoRow.ID == "msg-1" || autoRow.ID == "hist-1" || len(state.Rows.Peek()) != 3 {
		t.Fatalf("empty-ID AppendRow collided or overwrote row: row=%+v len=%d", autoRow, len(state.Rows.Peek()))
	}
	state.Clear()
	if len(state.Rows.Peek()) != 0 || state.Find.Result.Peek().Total != 0 || len(state.Outline.Peek()) != 0 {
		t.Fatalf("Clear did not reset rows/find/outline: rows=%d find=%+v outline=%d",
			len(state.Rows.Peek()), state.Find.Result.Peek(), len(state.Outline.Peek()))
	}

	conc := NewSessionState("s-conc", "Concurrency")
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 25 {
				id := fmt.Sprintf("w%d-%d", worker, i)
				conc.AppendRow(NewMessageRow(id, "t1", RoleAssistant, "x", false))
				if r := conc.Row(id); r != nil {
					r.AppendText("!")
				}
				if i%5 == 0 {
					conc.PrependHistory([]*MessageRow{
						NewMessageRow(fmt.Sprintf("h%d-%d", worker, i), "t0", RoleUser, "h", false),
					}, true, id)
				}
				if i%7 == 0 {
					rows := conc.Rows.Peek()
					if len(rows) > 1 && rows[0] != nil {
						conc.RemoveRowsAfter(rows[0].ID, false)
					}
				}
				attID := conc.NextAttachmentID("a")
				conc.AddAttachment(Attachment{ID: attID, Name: attID + ".png"})
				conc.RemoveAttachment(attID)
			}
		}(g)
	}
	wg.Wait()
	finalRows := conc.Rows.Peek()
	seen := make(map[string]bool, len(finalRows))
	for _, r := range finalRows {
		if r == nil || seen[r.ID] || conc.Row(r.ID) != r {
			t.Fatalf("Rows<->rowByID desync after concurrent mutations: row=%v", r)
		}
		seen[r.ID] = true
	}
}

func TestChatMountedRailQueueEditLightboxFindCancelAndDropOwnership(t *testing.T) {
	state := NewSessionState("s-mounted-reg", "Mounted Regressions")
	gate := make(chan struct{})
	var droppedByActions [][]string
	actions := &CallbackActions{
		OnSearchHistory: func(_, _ string) []FindMatch {
			<-gate
			return []FindMatch{{MessageID: "wf-1", TurnID: "turn-folded", Sequence: 1, Occurrence: 0}}
		},
		OnAttachFiles: func(paths []string) {
			droppedByActions = append(droppedByActions, paths)
			for _, p := range paths {
				state.AddAttachment(Attachment{ID: state.NextAttachmentID("act"), Name: baseName(p), Path: p})
			}
		},
	}

	wRow := NewMessageRow("wf-1", "turn-folded", RoleTool, "hidden secretwork", false)
	aRow := NewMessageRow("af-1", "turn-folded", RoleAssistant, "done", false)
	aRow.EndsAnswer = true
	state.AppendRow(wRow)
	state.AppendRow(aRow)
	state.SettledTurns.Add("turn-folded")

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 920, 720)
	defer tt.Close()
	tt.Frame()

	state.ToggleFind(true)
	StartTwoPhaseFind(state, actions, "nomatchlocal", "")
	state.ToggleFind(false)
	tt.Frame()
	close(gate)
	for range 15 {
		time.Sleep(5 * time.Millisecond)
		tt.Frame()
	}
	if state.Find.Result.Peek().Phase == "complete" || state.ExpandedTurns.PeekHas("turn-folded") {
		t.Fatalf("closed find applied stale async phase-2 result: res=%+v expanded=%v",
			state.Find.Result.Peek(), state.ExpandedTurns.PeekHas("turn-folded"))
	}

	shortEnts := make([]OutlineEntry, 4)
	for i := range shortEnts {
		shortEnts[i] = OutlineEntry{MessageID: fmt.Sprintf("r-%d", i+1), Sequence: int64(i + 1), Role: RoleUser, Title: "Short"}
	}
	state.Outline.Set(shortEnts)
	tt.Frame()
	if err := tt.Focus("Message rail"); err != nil {
		t.Fatalf("focus rail: %v", err)
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()

	longEnts := make([]OutlineEntry, 15)
	for i := range longEnts {
		longEnts[i] = OutlineEntry{MessageID: fmt.Sprintf("r-%d", i+1), Sequence: int64(i + 1), Role: RoleUser, Title: "Long"}
	}
	state.Outline.Set(longEnts)
	tt.Frame()
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	_, hasPrev := tt.Find("Rail preview")
	_, hasJump := tt.Find("Rail jump list")
	if hasPrev && hasJump {
		t.Fatal("Rail preview and Rail jump list must not be open simultaneously")
	}

	state.Queue.Set([]QueuedMessage{{ID: "q-edit", Text: "orig", DeliveryMode: DeliveryQueue}})
	tt.Frame()
	if err := tt.Click("Edit queued q-edit"); err == nil {
		t.Fatal("expected unhovered queued-row Edit button to ignore stray clicks")
	}
	if editRect, ok := tt.Find("Edit queued q-edit"); ok {
		tt.MoveTo(ui.Point{X: editRect.X + editRect.W/2, Y: editRect.Y + editRect.H/2})
		tt.Frame()
	}
	if err := tt.Click("Edit queued q-edit"); err != nil {
		t.Fatalf("click Edit queued q-edit after hover: %v", err)
	}
	tt.Frame()
	state.Queue.Set(nil)
	tt.Frame()
	state.Queue.Set([]QueuedMessage{{ID: "q-edit", Text: "fresh", DeliveryMode: DeliveryQueue}})
	tt.Frame()
	if _, stillEditing := tt.Find("Edit queued message"); stillEditing {
		t.Fatal("stale editingID remained open after queued item drained")
	}

	state.AddAttachment(Attachment{ID: "att-lb", Name: "pic.png", Path: "pic.png", MimeType: "image/png"})
	tt.Frame()
	if err := tt.Click("Preview pic.png"); err != nil {
		t.Fatalf("click Preview pic.png: %v", err)
	}
	tt.Frame()
	if state.Lightbox.Peek() == nil {
		t.Fatal("expected lightbox open")
	}
	state.RemoveAttachment("att-lb")
	tt.Frame()
	if state.Lightbox.Peek() != nil {
		t.Fatal("RemoveAttachment must close lightbox previewing removed attachment")
	}

	state.AddAttachment(Attachment{ID: "att-sub", Name: "pic2.png", Path: "pic2.png", MimeType: "image/png"})
	tt.Frame()
	if err := tt.Click("Preview pic2.png"); err != nil {
		t.Fatalf("click Preview pic2.png: %v", err)
	}
	tt.Frame()
	state.Draft.Set("send me")
	tt.Frame()
	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus Message input: %v", err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if state.Lightbox.Peek() != nil {
		t.Fatal("submitting draft must close attachment lightbox")
	}

	attachDroppedFiles(state, actions, "drop", []string{"D:/dev/one.txt"})
	if got := len(state.Attachments.Peek()); got != 1 || len(droppedByActions) != 1 {
		t.Fatalf("OnAttachFiles single-ownership violated: atts=%d calls=%d", got, len(droppedByActions))
	}
	state.ClearAttachments()
	attachDroppedFiles(state, &CallbackActions{}, "drop", []string{"D:/dev/two.txt"})
	if got := len(state.Attachments.Peek()); got != 1 {
		t.Fatalf("nil OnAttachFiles fallback must add 1 attachment, got %d", got)
	}

	assertReactiveClean(t, tt)
}

func TestModelSelectorSwitchAndFailureCard(t *testing.T) {
	state := NewSessionState("s-model-ui", "Model Chat")
	state.AgentID.Set("agy")
	state.AgentLabel.Set("Antigravity")

	var refreshed []string
	var setCalls int
	var chosenAgent, chosenModel, chosenEffort string
	actions := &CallbackActions{
		OnRefreshModels: func(agentID string, _ bool) {
			refreshed = append(refreshed, agentID)
			if agentID == "pi" {
				state.ModelsAgent.Set("pi")
				state.Models.Set([]ModelChoice{
					{
						AgentID:       "pi",
						AgentLabel:    "Pi",
						ModelID:       "anthropic/claude-sonnet-4",
						ModelLabel:    "Claude Sonnet 4",
						Efforts:       []string{"low", "medium", "high"},
						DefaultEffort: "medium",
					},
				})
			}
		},
		OnSetModel: func(agentID, modelID, effort string, _ bool) {
			setCalls++
			chosenAgent, chosenModel, chosenEffort = agentID, modelID, effort
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 680)
	defer tt.Close()
	tt.Frame()

	if _, ok := tt.Find("Chat empty state"); !ok {
		t.Fatal("expected empty state visible when transcript has 0 rows")
	}

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector: %v", err)
	}
	tt.Frame()
	if len(refreshed) == 0 || refreshed[0] != "agy" {
		t.Fatalf("expected RefreshModels('agy') on opening empty picker, got %v", refreshed)
	}

	if err := tt.Click("Agent pi"); err != nil {
		t.Fatalf("click Agent pi: %v", err)
	}
	tt.Frame()
	if setCalls != 0 {
		t.Fatalf("browsing agent rail tab must NOT commit live SetModel, got %d calls", setCalls)
	}
	if state.AgentID.Peek() != "agy" {
		t.Fatalf("browsing Pi tab mutated active AgentID to %q", state.AgentID.Peek())
	}
	if err := tt.Click("Model Claude Sonnet 4"); err != nil {
		t.Fatalf("click Model Claude Sonnet 4: %v", err)
	}
	tt.Frame()
	if setCalls != 1 || chosenAgent != "pi" || chosenModel != "anthropic/claude-sonnet-4" || chosenEffort != "medium" {
		t.Fatalf("unexpected model choice: calls=%d agent=%q model=%q effort=%q", setCalls, chosenAgent, chosenModel, chosenEffort)
	}

	errRow := NewMessageRow("err-1", "t1", RoleSystem, "start agy adapter failed", false)
	errRow.ReportsFailure = true
	state.AppendRow(errRow)
	tt.Frame()
	if _, ok := tt.Find("Error message err-1"); !ok {
		t.Fatal("expected ReportsFailure row rendered as Error message card")
	}
	if err := tt.Click("Switch model from error err-1"); err != nil {
		t.Fatalf("click Switch model from error: %v", err)
	}
	tt.Frame()
	if !state.ModelPickerOpen.Peek() {
		t.Fatal("expected clicking Switch CLI / Model on error card to open model selector")
	}
	assertReactiveClean(t, tt)
}

func TestChatPopoversDismissFindAutoFocusPickerAndLightContrast(t *testing.T) {
	if got := agentIconName(""); got != icons.ProviderCodex {
		t.Fatalf("agentIconName(\"\") = %q, want %q", got, icons.ProviderCodex)
	}

	lightPal := theme.DefaultDeriver().Derive(theme.LightInput())
	lightCC := buildChatCodeColors(lightPal)
	for _, tok := range []syntax.TokenKind{
		syntax.TokenKeyword, syntax.TokenType, syntax.TokenFunction,
		syntax.TokenNumber, syntax.TokenString, syntax.TokenRegexp,
		syntax.TokenProperty, syntax.TokenConstant, syntax.TokenLink,
	} {
		col := lightCC.Tokens[tok].Color
		gotRGBA := theme.RGB(col.R, col.G, col.B)
		if ratio := theme.ContrastRatio(gotRGBA, lightPal.Surface1); ratio < theme.MinContrastText {
			t.Fatalf("light code token %d contrast = %.2f < %.1f", tok, ratio, theme.MinContrastText)
		}
	}

	state := NewSessionState("s-popovers", "Popover Craft")
	actions := &CallbackActions{
		OnQueryPicker: func(mode PickerMode, _ string) []PickerItem {
			if mode == PickerSlash {
				return []PickerItem{{ID: "cmd-compact", Kind: "command", Label: "/compact", Detail: "Summarize", InsertText: "/compact"}}
			}
			return []PickerItem{{ID: "file:main.go", Kind: "file", Label: "main.go", Detail: "File", InsertText: "@main.go"}}
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Permission mode picker"); err != nil {
		t.Fatalf("open permission picker: %v", err)
	}
	tt.Frame()
	if !state.PermPickerOpen.Peek() {
		t.Fatal("expected permission picker open")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if state.PermPickerOpen.Peek() {
		t.Fatal("expected Escape to close permission picker")
	}

	if err := tt.Click("Chat settings"); err != nil {
		t.Fatalf("open chat settings: %v", err)
	}
	tt.Frame()
	if !state.SettingsOpen.Peek() {
		t.Fatal("expected chat settings open")
	}
	tt.ClickAt(ui.Point{X: 120, Y: 200})
	tt.Frame()
	if state.SettingsOpen.Peek() {
		t.Fatal("expected click outside to close chat settings")
	}

	if _, ok := tt.Find("Toggle find in chat"); ok {
		t.Fatal("expected chromeless header without Toggle find in chat button")
	}
	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus composer before Ctrl+F: %v", err)
	}
	tt.Key(ui.Ctrl, ui.KeyF)
	tt.Frame()
	if !state.Find.Open.Peek() {
		t.Fatal("expected Ctrl+F to open find bar")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if state.Find.Open.Peek() {
		t.Fatal("expected Escape on auto-focused find bar to close it")
	}

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if !state.Picker.Open.Peek() || !tt.HasText("/compact") {
		t.Fatalf("expected slash picker open with /compact, open=%v texts=%v", state.Picker.Open.Peek(), tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if state.Picker.Open.Peek() {
		t.Fatal("expected Escape to close slash picker")
	}

	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, ".git"), []byte("gitdir: ../.git/worktrees/wt\n"), 0o644); err != nil {
		t.Fatalf("write worktree .git file: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(tmpDir, "src"), 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write src/main.go: %v", err)
	}
	scanned := ScanWorkspacePickerItems(tmpDir)
	for _, it := range scanned {
		if it.Label == ".git" {
			t.Fatalf("ScanWorkspacePickerItems must skip worktree .git file, got %+v", scanned)
		}
	}
	if len(scanned) != 3 || scanned[0].Label != "README.md" {
		t.Fatalf("unexpected scanned workspace picker items: %+v", scanned)
	}
	assertReactiveClean(t, tt)
}

func TestChatSizingContracts(t *testing.T) {
	state := NewSessionState("s-sizing", "Sizing Chat")
	state.ContextUsage.Set(&ContextUsage{UsedTokens: 42000, WindowTokens: 100000, Percentage: 42})
	state.Find.Open.Set(true)
	state.ActivePrompt.Set(&PromptRequest{
		ID:    "p-steps",
		Kind:  "question",
		Title: "Pick options",
		Questions: []PromptQuestion{
			{ID: "q1", Header: "Step 1", Prompt: "First?", Options: []PromptOption{{ID: "a", Label: "Alpha"}}},
			{ID: "q2", Header: "Step 2", Prompt: "Second?", Options: []PromptOption{{ID: "b", Label: "Beta"}}},
		},
	})
	var entries []OutlineEntry
	for i := 1; i <= 14; i++ {
		entries = append(entries, OutlineEntry{
			MessageID: fmt.Sprintf("u-%d", i),
			Sequence:  int64(i),
			Role:      RoleUser,
			Title:     fmt.Sprintf("Prompt %d", i),
		})
	}
	state.Outline.Set(entries)
	a1 := NewMessageRow("a-1", "t-1", RoleAssistant, "Hello world", false)
	state.AppendRow(a1)

	actions := &CallbackActions{}
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens:  testChatTokens(),
			State:   state,
			Actions: actions,
			OnClose: func() {},
		})
	}, 760, 720)
	defer tt.Close()
	tt.Frame()

	assertMinBox := func(label string, minW, minH float32) ui.Rect {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing element %q", label)
		}
		if r.W < minW || r.H < minH {
			t.Fatalf("%q size = %.1fx%.1f, want >= %.1fx%.1f", label, r.W, r.H, minW, minH)
		}
		return r
	}

	assertMinBox("Chat settings", 24, 24)
	assertMinBox("Close panel", 24, 24)
	assertMinBox("Model selector", 40, 26)
	assertMinBox("Previous match", 24, 24)
	assertMinBox("Next match", 24, 24)
	assertMinBox("Close find bar", 24, 24)
	assertMinBox("Send message", 32, 32)
	assertMinBox("Context usage 42%", 28, 28)
	assertMinBox("Rail item u-1", 24, 11)
	assertMinBox("Copy Markdown a-1", 24, 24)
	assertMinBox("Previous question", 24, 24)
	assertMinBox("Next question", 24, 24)
	if !tt.HasText("1 of 2") {
		t.Fatalf("expected 1 of 2 question stepper header, texts=%v", tt.Texts())
	}

	tt.Resize(340, 720)
	tt.Frame()
	sendNarrow := assertMinBox("Send message", 32, 32)
	if sendNarrow.X+sendNarrow.W > 340.5 {
		t.Fatalf("narrow split Send message clipped past 340px: rect=%+v", sendNarrow)
	}

	baseTok := testChatTokens()
	scaledTok := scaledChatTokens(baseTok, 120)
	if scaledTok.UIFont.Size <= baseTok.UIFont.Size || scaledTok.TerminalFont.Size <= baseTok.TerminalFont.Size {
		t.Fatalf("expected scaledChatTokens(120) to scale fonts, base=(%.1f,%.1f) scaled=(%.1f,%.1f)",
			baseTok.UIFont.Size, baseTok.TerminalFont.Size, scaledTok.UIFont.Size, scaledTok.TerminalFont.Size)
	}
	assertReactiveClean(t, tt)
}

func TestChatM2ReasoningEffortSliderSendAndHoverIgnore(t *testing.T) {
	state := NewSessionState("s-m2", "M2")
	state.Models.Set([]ModelChoice{
		{
			AgentID:       "codex",
			ModelID:       "gpt-5",
			ModelLabel:    "GPT-5",
			Efforts:       []string{"low", "medium", "high", "xhigh"},
			DefaultEffort: "high",
			SupportsFast:  true,
		},
	})
	state.AgentID.Set("codex")
	state.ModelID.Set("gpt-5")
	state.ModelLabel.Set("GPT-5")
	state.Effort.Set("high")

	r1 := NewMessageRow("reason-1", "t1", RoleReasoning, "Step 1", true)
	r2 := NewMessageRow("reason-2", "t2", RoleReasoning, "Auto step", true)
	state.Busy.Set(true)
	state.AppendRow(r1)
	state.AppendRow(r2)

	tok := testChatTokens()
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: state, Actions: &CallbackActions{}, OnClose: func() {}})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()
	tt.Advance(300 * time.Millisecond)

	if !tt.HasText("Step 1") || !tt.HasText("Auto step") {
		t.Fatalf("expected streaming reasoning rows to start bounded-expanded by default, texts=%v", tt.Texts())
	}
	if !tt.HasText("0s") {
		t.Fatalf("expected live reasoning timer right beside Thinking, texts=%v", tt.Texts())
	}
	tt.Advance(2100 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("2s") {
		t.Fatalf("expected live reasoning timer to advance to 2s, texts=%v", tt.Texts())
	}
	if err := tt.Click("Thinking"); err != nil {
		t.Fatalf("collapse streaming reasoning row: %v", err)
	}
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected reasoning row collapse to animate")
	}
	tt.Advance(240 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected reasoning row collapse animation to settle")
	}
	if tt.HasText("Step 1") {
		t.Fatalf("expected manually collapsed reasoning row to hide Step 1, texts=%v", tt.Texts())
	}
	r1.Text.Set("Step 1\nStep 2 streamed token")
	tt.Frame()
	tt.Advance(240 * time.Millisecond)
	if tt.HasText("Step 2 streamed token") {
		t.Fatal("user-collapsed reasoning row reopened on new streamed token")
	}
	if !tt.HasText("Auto step") {
		t.Fatal("untouched streaming reasoning row r2 should remain open while thinking")
	}

	r1.Streaming.Set(false)
	r1.Done.Set(true)
	r2.Streaming.Set(false)
	r2.Done.Set(true)
	state.Busy.Set(false)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected reasoning auto-collapse and Stop->Send icon swap to animate")
	}
	tt.Advance(240 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected reasoning auto-collapse and Stop->Send icon swap to settle")
	}
	if tt.HasText("Auto step") {
		t.Fatalf("expected untouched reasoning row r2 to auto-collapse on completion, texts=%v", tt.Texts())
	}
	if tt.HasText("Thinking") || !tt.HasText("Thought") || !tt.HasText("3s") {
		t.Fatalf("expected settled reasoning rows to show Thought + frozen elapsed timer, texts=%v", tt.Texts())
	}

	state.Busy.Set(true)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected Send->Stop icon swap to animate")
	}
	tt.Advance(220 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected Send->Stop icon swap to settle")
	}
	state.Busy.Set(false)
	tt.Advance(220 * time.Millisecond)

	state.ModelPickerOpen.Set(true)
	tt.Frame()
	tt.Advance(220 * time.Millisecond)
	sr, ok := tt.Find("Reasoning effort")
	if !ok {
		t.Fatal("expected Reasoning effort slider inside model picker")
	}
	cy := sr.Y + sr.H/2
	const padX float32 = 6
	span := sr.W - 2*padX
	assertThumbFrac := func(label string, wantFrac float32) {
		t.Helper()
		img := tt.Image()
		gotX, found := findEffortThumbCenterX(img, sr)
		if !found {
			t.Fatalf("%s: could not locate rendered effort slider thumb in rect %+v", label, sr)
		}
		wantX := sr.X + padX + span*wantFrac
		if diff := math.Abs(float64(gotX - wantX)); diff > 4.0 {
			t.Fatalf("%s: rendered thumb center X=%.1f, want %.1f (frac=%.2f, rect=%+v)", label, gotX, wantX, wantFrac, sr)
		}
	}
	assertThumbFrac("initial high", 2.0/3.0)

	tt.PressButton(ui.Point{X: sr.X + padX, Y: cy}, 0, 1)
	tt.Frame()
	if got := state.Effort.Peek(); got != "low" {
		t.Fatalf("after pressing low effort = %q, want low", got)
	}
	assertThumbFrac("after press low", 0)

	tt.MoveTo(ui.Point{X: sr.X + padX + span*(1.0/3.0), Y: cy})
	tt.Frame()
	if got := state.Effort.Peek(); got != "medium" {
		t.Fatalf("after mid drag step effort = %q, want medium", got)
	}
	assertThumbFrac("after drag medium", 1.0/3.0)

	tt.MoveTo(ui.Point{X: sr.X + sr.W - padX, Y: cy})
	tt.Frame()
	if got := state.Effort.Peek(); got != "xhigh" {
		t.Fatalf("after continuous drag to end effort = %q, want xhigh", got)
	}
	assertThumbFrac("after drag xhigh", 1.0)
	tt.ReleaseButton(ui.Point{X: sr.X + sr.W - padX, Y: cy}, 0)
	tt.Frame()

	state.Effort.Set("low")
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected effort slider thumb to animate on non-drag effort change")
	}
	tt.Advance(240 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected effort slider thumb animation to settle")
	}
	assertThumbFrac("after animated set low", 0)
	assertReactiveClean(t, tt)
}

func findEffortThumbCenterX(img image.Image, sr ui.Rect) (float32, bool) {
	b := img.Bounds()
	y := int(math.Round(float64(sr.Y + sr.H/2 - 6)))
	if y < b.Min.Y || y >= b.Max.Y {
		return 0, false
	}
	x0 := max(b.Min.X, int(math.Floor(float64(sr.X))))
	x1 := min(b.Max.X-1, int(math.Ceil(float64(sr.X+sr.W))))
	minX, maxX := -1, -1
	for x := x0; x <= x1; x++ {
		r, g, bl, _ := img.At(x, y).RGBA()
		if r > 0x9000 && g > 0x9000 && bl > 0x9000 {
			if minX < 0 {
				minX = x
			}
			maxX = x
		}
	}
	if minX < 0 {
		return 0, false
	}
	return float32(minX+maxX) / 2.0, true
}

func TestChatM1OverlaysSheetPromptAndLightboxAnimateCleanly(t *testing.T) {
	state := NewSessionState("s-m1", "M1")
	state.Workers.Set([]WorkerEntry{
		{ID: "w-1", Name: "Worker A", Status: "running", Summary: "Working"},
		{ID: "w-2", Name: "Worker B", Status: "done", Summary: "Finished"},
	})
	tok := testChatTokens()
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: state, Actions: &CallbackActions{}, OnClose: func() {}})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()
	tt.Advance(300 * time.Millisecond)

	state.OpenSubagent("w-1")
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected Subagent sheet + scrim enter to animate")
	}
	tt.Advance(300 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected Subagent sheet enter to settle")
	}
	state.OpenSubagent("w-2")
	tt.Frame()
	if tt.Animating() {
		t.Fatal("expected switching subagents to keep scrim stable without re-animating")
	}
	state.CloseSubagent()
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected Subagent sheet + scrim exit to animate")
	}
	tt.Advance(260 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected Subagent sheet exit to settle")
	}

	state.ActivePrompt.Set(&PromptRequest{ID: "p-m1", Kind: "approval", Title: "Allow tool"})
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected prompt card FloatMotion enter to animate")
	}
	tt.Advance(240 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected prompt card enter to settle")
	}
	state.ActivePrompt.Set(nil)
	tt.Advance(240 * time.Millisecond)

	state.OpenLightboxGallery([]LightboxImage{
		{AttachmentID: "img-1", Title: "one.png"},
		{AttachmentID: "img-2", Title: "two.png"},
	}, 0)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected Lightbox modal panel + scrim enter to animate")
	}
	tt.Advance(260 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected Lightbox enter to settle")
	}
	state.StepLightboxGallery(1)
	tt.Frame()
	if tt.Animating() {
		t.Fatal("expected gallery step not to replay Lightbox/title FloatMotion")
	}
	state.CloseLightbox()
	tt.Advance(260 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected Lightbox exit to settle")
	}

	tt.SetReduceMotion(true)
	state.OpenSubagent("w-1")
	tt.Frame()
	tt.Advance(260 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected Subagent sheet under ReduceMotion to settle cleanly")
	}
	assertReactiveClean(t, tt)
}

func TestSolidBotHeaderLightboxOrderAndNarrowNoOverlap(t *testing.T) {
	state := NewSessionState("bot-s1", "Bot Chat")
	state.IsBotSession = true
	state.BotHomeName.Set("test")
	state.AgentID.Set("antigravity")
	state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Hello", false))

	lightboxRegisteredBeforeRow := false
	actions := &CallbackActions{
		OnHandOff:            func() {},
		OnContinueInTerminal: func() {},
		OnSplitRight:         func() {},
	}
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{
			Tokens:  testChatTokens(),
			State:   state,
			Actions: actions,
			OnRowMounted: func(_ string) {
				if lookupSessionByFontScale(state.FontScale) == state {
					lightboxRegisteredBeforeRow = true
				}
			},
		})
	}, 1280, 900)
	defer tt.Close()
	tt.Frame()

	if !lightboxRegisteredBeforeRow {
		t.Fatal("expected RenderImageLightbox mounted before RenderTranscript initial rows")
	}
	hdr, ok := tt.Find("Chat header")
	if !ok || hdr.H != chatHeaderHeightPX {
		t.Fatalf("Chat header rect = %+v (ok=%v), want H=%.0f", hdr, ok, chatHeaderHeightPX)
	}
	vp, ok := tt.Find("Chat transcript viewport")
	if !ok || vp.Y < hdr.Y+hdr.H-0.5 {
		t.Fatalf("transcript viewport Y=%.1f must sit below solid header bottom %.1f", vp.Y, hdr.Y+hdr.H)
	}
	pill, ok := tt.Find("Toggle Bot Home")
	if !ok || pill.X > 64 {
		t.Fatalf("expected top-left Bot Home pill, rect=%+v ok=%v", pill, ok)
	}
	if _, ok := tt.Find("Continue in terminal"); ok {
		t.Fatal("Bot chat header must hide Continue in terminal")
	}
	if _, ok := tt.Find("Split Right"); ok {
		t.Fatal("Bot chat header must hide duplicate Split Right toggle")
	}
	if _, ok := tt.Find("Hand off to agent"); !ok {
		t.Fatal("Bot chat header must keep Hand off to agent")
	}
	if _, ok := tt.Find("Chat settings"); !ok {
		t.Fatal("Bot chat header must keep Chat settings")
	}

	tt.Resize(460, 900)
	state.ToggleFind(true)
	tt.Frame()
	hdrN, _ := tt.Find("Chat header")
	findN, ok := tt.Find("Find in chat bar")
	if !ok || findN.Y < hdrN.Y+hdrN.H-0.5 {
		t.Fatalf("FindBar Y=%.1f overlaps header bottom %.1f at 460px", findN.Y, hdrN.Y+hdrN.H)
	}
	pillN, ok := tt.Find("Toggle Bot Home")
	if !ok || pillN.X+pillN.W > 380 {
		t.Fatalf("Bot Home pill collided with right icons at 460px: rect=%+v ok=%v", pillN, ok)
	}

	state.CloseFind()
	tt.Frame()
	if err := tt.Focus("Native chat view"); err != nil {
		t.Fatalf("focus Native chat view root: %v", err)
	}
	tt.Key(ui.Ctrl, ui.KeyF)
	tt.Frame()
	if !state.Find.Open.Peek() {
		t.Fatal("Ctrl+F on ChatView root must open FindBar")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	assertReactiveClean(t, tt)
}

func TestMessageRailActiveTrackingMarkdownStripAndFilterKeys(t *testing.T) {
	rawPreview := "See [internal/store/migrations/](file:///d:/dev/NeoWarp/m) and `rail.go` **bold**"
	if got := stripMarkdownForPreview(rawPreview); strings.Contains(got, "file:///") ||
		strings.Contains(got, "`") || strings.Contains(got, "**") || !strings.Contains(got, "internal/store/migrations/") {
		t.Fatalf("stripMarkdownForPreview leaked raw markdown: %q", got)
	}

	state := NewSessionState("s-rail-track", "Rail Tracking")
	for i := 1; i <= 15; i++ {
		uID := fmt.Sprintf("u-%d", i)
		aID := fmt.Sprintf("a-%d", i)
		tID := fmt.Sprintf("t-%d", i)
		state.AppendRow(NewMessageRow(uID, tID, RoleUser, fmt.Sprintf("Prompt %d line\nmore\nmore", i), false))
		state.AppendRow(NewMessageRow(aID, tID, RoleAssistant, fmt.Sprintf("Reply [doc%d](file:///tmp/d%d) `code%d`\nline2\nline3", i, i, i), false))
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: &CallbackActions{}})
	}, 900, 600)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	if got := state.ActiveOutlineID.Peek(); got != "u-15" {
		t.Fatalf("FollowEnd active outline = %q, want u-15 (not stuck at u-1)", got)
	}

	if err := tt.Click("Rail item u-1"); err != nil {
		t.Fatalf("click long-mode tick u-1: %v", err)
	}
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	if got := state.ActiveOutlineID.Peek(); got != "u-1" {
		t.Fatalf("long-mode tick click must jump to u-1, active=%q", got)
	}

	if err := tt.Focus("Message rail"); err != nil {
		t.Fatalf("focus Message rail: %v", err)
	}
	tt.Key(ui.Alt, ui.KeyDown)
	tt.Frame()
	if err := tt.Focus("Filter rail messages"); err != nil {
		t.Fatalf("focus rail filter input: %v", err)
	}
	tt.Type("Prompt 12")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := state.ActiveOutlineID.Peek(); got != "u-12" {
		t.Fatalf("rail filter Enter must jump to u-12, got %q", got)
	}
	assertReactiveClean(t, tt)
}

func TestComposerQueueSteerFitTogglePermFilterPickersAndRing(t *testing.T) {
	if got := agentIconName("agy"); got != icons.ProviderAntigravity {
		t.Fatalf("agentIconName(agy) = %q, want %q", got, icons.ProviderAntigravity)
	}
	if got := agentIconName("antigravity"); got != icons.ProviderAntigravity {
		t.Fatalf("agentIconName(antigravity) = %q, want %q", got, icons.ProviderAntigravity)
	}

	mode, start, q, ok := DetectPickerTrigger("请检查@dock.go", len([]rune("请检查@dock.go")))
	if !ok || mode != PickerAt || start != 3 || q != "dock.go" {
		t.Fatalf("CJK @ trigger = (%v,%d,%q,%v), want (At,3,dock.go,true)", mode, start, q, ok)
	}
	if _, _, _, emailOK := DetectPickerTrigger("user@example.com", 16); emailOK {
		t.Fatal("email address must not trigger @ picker")
	}
	if got := formatAtInsertText("my docs/spec v1.md"); got != `@"my docs/spec v1.md"` {
		t.Fatalf("formatAtInsertText with spaces = %q", got)
	}

	p := NewPickerState()
	prov := func(_ PickerMode, _ string) []PickerItem {
		return []PickerItem{{ID: "f1", Kind: "file", Label: "dock.go", InsertText: "@dock.go"}}
	}
	SyncPickerFromText(p, "open @do", 8, prov)
	if !p.Open.Peek() {
		t.Fatal("expected @ picker open")
	}
	HandleComposerKey(ui.KeyEscape, 0, "open @do", 8, false, true, nil, p)
	if p.Open.Peek() {
		t.Fatal("expected Esc to close picker")
	}
	SyncPickerFromText(p, "open @doc", 9, prov)
	if p.Open.Peek() {
		t.Fatal("Esc-dismissed picker must NOT resurrect on next keystroke in same token")
	}
	SyncPickerFromText(p, "open @doc @do", 13, prov)
	if !p.Open.Peek() {
		t.Fatal("new @ token must open picker again")
	}
	SyncPickerFromText(p, "open @zzz", 9, prov)
	if !p.Open.Peek() || len(p.Items.Peek()) != 0 {
		t.Fatalf("non-matching query must stay open for empty state: open=%v items=%d", p.Open.Peek(), len(p.Items.Peek()))
	}

	state := NewSessionState("s-dock-2c", "Dock 2C")
	state.Busy.Set(true)
	state.AgentID.Set("pi")
	state.Queue.Set([]QueuedMessage{{ID: "q-1", Text: "follow up one"}, {ID: "q-2", Text: "follow up two"}})
	state.QueuePause.Set(QueuePauseState{Paused: true, Reason: "paused"})
	state.ContextUsage.Set(&ContextUsage{UsedTokens: 12000, WindowTokens: 0, Percentage: 0})

	var steeredID string
	var removedIDs []string
	actions := &CallbackActions{
		OnSteerQueued:  func(id string) { steeredID = id },
		OnRemoveQueued: func(id string) { removedIDs = append(removedIDs, id) },
	}
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 360)
	defer tt.Close()
	tt.Frame()

	if tt.HasText("Paused: paused") {
		t.Fatalf("queue pause must not duplicate 'Paused: paused', texts=%v", tt.Texts())
	}
	if _, ok := tt.Find("Context usage 0%"); ok {
		t.Fatal("ContextUsageRing must hide when WindowTokens <= 0")
	}

	if err := tt.Click("Toggle queued messages"); err != nil {
		t.Fatalf("click Toggle queued messages when fit-collapsed: %v", err)
	}
	tt.Frame()
	if !tt.HasText("follow up one") {
		t.Fatalf("fit-collapsed queue tray failed to expand on manual click, texts=%v", tt.Texts())
	}

	if err := tt.Click("Steer queued q-1"); err != nil {
		t.Fatalf("click Steer queued q-1: %v", err)
	}
	tt.Frame()
	if steeredID != "q-1" || len(removedIDs) != 0 || len(state.Queue.Peek()) != 2 {
		t.Fatalf("Steer must call OnSteerQueued without local delete: steer=%q removed=%v queueLen=%d",
			steeredID, removedIDs, len(state.Queue.Peek()))
	}

	if err := tt.Click("Permission mode picker"); err != nil {
		t.Fatalf("open Permission mode picker: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Permission ask"); ok {
		t.Fatal("Pi permission picker must filter out unsupported 'ask' mode")
	}
	if _, ok := tt.Find("Permission full-access"); !ok {
		t.Fatal("Pi permission picker must show 'full-access'")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	nilState := NewSessionState("s-nil-act", "Nil Actions")
	nilState.Draft.Set("keep my draft")
	ttNil := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: nilState, Actions: nil})
	}, 720, 480)
	defer ttNil.Close()
	ttNil.Frame()
	if err := ttNil.Focus("Message input"); err != nil {
		t.Fatalf("focus Message input: %v", err)
	}
	ttNil.Key(0, ui.KeyEnter)
	ttNil.Frame()
	if got := nilState.Draft.String(); got != "keep my draft" {
		t.Fatalf("submitDraft with nil actions wiped draft: got %q", got)
	}
	assertReactiveClean(t, tt)
	assertReactiveClean(t, ttNil)
}

func TestInlineMarkdownImageCtrlWheelZoomDragAndLightbox(t *testing.T) {
	state := NewSessionState("s-img-zoom", "Inline Image Zoom")
	tok := testChatTokens()
	bmp := ui.NewBitmap(image.NewNRGBA(image.Rect(0, 0, 320, 180)))
	opts, cache := BuildChatMarkdownOptions(tok, DefaultFontScale, nil, nil)
	BindChatMarkdownLightbox(opts, state)
	cache.Put("diagram.png", bmp)
	scroll := ui.NewScrollState()

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Position(s.Relative)).Children(func() {
			ui.ScrollView().TrackScroll(scroll).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Padding(12), s.Gap(12)).Children(func() {
					markdown.View("![Arch Shot](diagram.png)", opts).Style(s.Width(s.Fill))
					ui.Box().Style(s.Width(s.Fill), s.Height(900), s.NoShrink(true))
				})
			})
			RenderImageLightbox(tok, state)
		})
	}, 640, 420)
	defer tt.Close()
	tt.Frame()

	imgRect, ok := tt.Find("View image: Arch Shot")
	if !ok {
		t.Fatal("could not find inline markdown image button")
	}
	pt := ui.Point{X: imgRect.X + imgRect.W*0.75, Y: imgRect.Y + imgRect.H*0.4}

	tt.Scroll(pt, 0, 60)
	if scroll.Y() <= 0 {
		t.Fatalf("plain wheel over inline image must scroll chat, got scroll.Y=%v", scroll.Y())
	}
	scroll.ScrollTo(0, 0)
	tt.Frame()

	tt.HoldModifiers(ui.Ctrl)
	tt.Scroll(pt, 0, -90)
	tt.HoldModifiers(0)
	if scroll.Y() != 0 {
		t.Fatalf("Ctrl+wheel over inline image must not scroll chat, got scroll.Y=%v", scroll.Y())
	}
	if _, ok := tt.Find("Reset zoom to 100%"); !ok {
		t.Fatal("expected inline zoom reset pill after Ctrl+wheel")
	}

	tt.Drag(pt, ui.Point{X: pt.X - 35, Y: pt.Y - 20})
	if state.Lightbox.Peek() != nil {
		t.Fatal("dragging zoomed inline image must not open Lightbox")
	}

	if err := tt.Click("Reset zoom to 100%"); err != nil {
		t.Fatalf("click inline zoom reset pill: %v", err)
	}
	if _, ok := tt.Find("Reset zoom to 100%"); ok {
		t.Fatal("inline zoom reset pill should hide after reset")
	}

	tt.ClickAt(pt)
	if state.Lightbox.Peek() == nil {
		t.Fatal("clicking unzoomed inline image must still open Lightbox")
	}

	tt.HoldModifiers(ui.Ctrl)
	tt.Scroll(ui.Point{X: 480, Y: 160}, 0, -80)
	tt.HoldModifiers(0)
	if z := state.LightboxZoom.Peek(); z <= 1.2 {
		t.Fatalf("expected Lightbox Ctrl+wheel zoom > 1.2, got %v", z)
	}
	tt.Key(0, ui.KeyEscape)
	if state.Lightbox.Peek() != nil {
		t.Fatal("Escape must close Lightbox")
	}
	assertReactiveClean(t, tt)
}

func TestLiveReasoningBlockAutoScrollsAndRespectsUserScroll(t *testing.T) {
	state := NewSessionState("s-reason-scroll", "Reasoning Scroll")
	state.Busy.Set(true)

	makeReasoningBody := func(lines int) string {
		var b strings.Builder
		for i := 1; i <= lines; i++ {
			fmt.Fprintf(&b, "Reasoning step %02d analyzing layout geometry and scroll metrics.\n\n", i)
		}
		return b.String()
	}

	makeThinkBlock := func(lines int) ToolBlock {
		return ToolBlock{
			ID:             "tb-think-1",
			Kind:           "thinking",
			Status:         ToolStatusRunning,
			ActiveThinking: true,
			Output:         makeReasoningBody(lines),
		}
	}

	row := NewMessageRow("m-asst-reason", "t1", RoleAssistant, "", true)
	row.Tools.Set([]ToolBlock{makeThinkBlock(2)})
	state.AppendRow(row)

	standRow := NewMessageRow("m-stand-reason", "t2", RoleReasoning, makeReasoningBody(2), true)
	state.AppendRow(standRow)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 760, 760)
	defer tt.Close()
	tt.Frame()

	row.Tools.Set([]ToolBlock{makeThinkBlock(14)})
	standRow.Text.Set(makeReasoningBody(14))
	tt.Frame()
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	tt.Frame()

	blkKey := toolBlockDisclosureKey(row, makeThinkBlock(14))
	blkEnt := state.reasoningScrollState(blkKey)
	if blkEnt.scroll.MaxY() <= 0 {
		t.Fatalf("expected inline reasoning block to overflow 148px box, got MaxY=%v", blkEnt.scroll.MaxY())
	}
	if math.Abs(float64(blkEnt.scroll.Y()-blkEnt.scroll.MaxY())) > 2 {
		t.Fatalf("inline reasoning block did not auto-scroll to bottom: Y=%v MaxY=%v", blkEnt.scroll.Y(), blkEnt.scroll.MaxY())
	}

	standKey := "m-stand-reason-reasoning"
	standEnt := state.reasoningScrollState(standKey)
	if standEnt.scroll.MaxY() <= 0 {
		t.Fatalf("expected standalone reasoning row to overflow 148px box, got MaxY=%v", standEnt.scroll.MaxY())
	}
	if math.Abs(float64(standEnt.scroll.Y()-standEnt.scroll.MaxY())) > 2 {
		t.Fatalf("standalone reasoning row did not auto-scroll to bottom: Y=%v MaxY=%v", standEnt.scroll.Y(), standEnt.scroll.MaxY())
	}

	blkEnt.scroll.ScrollTo(0, 0)
	tt.Frame()
	tt.Frame()
	if blkEnt.scroll.Y() != 0 {
		t.Fatalf("expected manual scroll to top (Y=0), got Y=%v", blkEnt.scroll.Y())
	}

	row.Tools.Set([]ToolBlock{makeThinkBlock(18)})
	tt.Frame()
	tt.Frame()
	if blkEnt.scroll.Y() > 2 {
		t.Fatalf("auto-scroll yanked user away from top after manual scroll up: Y=%v MaxY=%v", blkEnt.scroll.Y(), blkEnt.scroll.MaxY())
	}

	blkEnt.scroll.ScrollTo(0, blkEnt.scroll.MaxY())
	tt.Frame()
	tt.Frame()
	row.Tools.Set([]ToolBlock{makeThinkBlock(22)})
	tt.Frame()
	tt.Frame()
	if math.Abs(float64(blkEnt.scroll.Y()-blkEnt.scroll.MaxY())) > 2 {
		t.Fatalf("auto-scroll did not resume after returning to bottom: Y=%v MaxY=%v", blkEnt.scroll.Y(), blkEnt.scroll.MaxY())
	}
	assertReactiveClean(t, tt)
}

func TestExpandedWorkRunAndLiveToolDoNotCollapseOrFlickerDuringStreaming(t *testing.T) {
	state := NewSessionState("s-workrun-stable", "WorkRun Stability")
	state.Busy.Set(true)

	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("m-pad-%d", i)
		pad := NewMessageRow(id, fmt.Sprintf("t-pad-%d", i), RoleAssistant, strings.Repeat("Padding line.\n", 4), false)
		pad.Done.Set(true)
		state.AppendRow(pad)
	}

	rReason := NewMessageRow("r-reason", "t-prev", RoleReasoning, "Inspecting git refs before fetching tag.", false)
	rReason.Done.Set(true)
	rReason.DurationMs = 6000
	state.AppendRow(rReason)

	rCmd := NewMessageRow("r-cmd", "t-prev", RoleTool, "", false)
	rCmd.Done.Set(true)
	rCmd.Tools.Set([]ToolBlock{{
		ID:      "tb-done-1",
		Kind:    "tool",
		Name:    "bash",
		Summary: "Fetch v1.11.0 tag",
		Command: "git fetch origin tag v1.11.0",
		Output:  "From github.com/example/pi\n * [new tag] v1.11.0",
		Status:  ToolStatusDone,
	}})
	state.AppendRow(rCmd)

	rLive := NewMessageRow("r-live", "t-live", RoleTool, "", true)
	rLive.Tools.Set([]ToolBlock{{
		ID:      "tb-live-1",
		Kind:    "tool",
		Name:    "bash",
		Summary: "Inspect history truncation",
		Command: "git log --oneline -5",
		Output:  "step 0\n",
		Status:  ToolStatusRunning,
	}})
	state.AppendRow(rLive)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 760, 760)
	defer tt.Close()
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()

	if err := tt.Click("Work run 1 thought · Ran 1 command"); err != nil {
		t.Fatalf("click cross-row WorkRun trigger: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	workRect, ok := tt.Find("Message r-reason")
	if !ok {
		t.Fatal("expected expanded WorkRun anchor row")
	}
	workRunH := workRect.H
	if workRunH < 50 {
		t.Fatalf("expected expanded WorkRun row height >= 50px, got %v", workRunH)
	}

	state.ScrollToEnd()
	tt.Frame()
	if err := tt.Click("Running Inspect history truncation"); err != nil {
		t.Fatalf("click live running tool trigger: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	liveRect, ok := tt.Find("Message r-live")
	if !ok {
		t.Fatal("expected expanded live tool row")
	}
	liveRowH := liveRect.H
	if liveRowH < 60 {
		t.Fatalf("expected expanded live tool row height >= 60px, got %v", liveRowH)
	}

	var outBuf strings.Builder
	outBuf.WriteString("step 0\n")
	for step := 1; step <= 10; step++ {
		fmt.Fprintf(&outBuf, "step %d streaming output chunk\n", step)
		rLive.Tools.Set([]ToolBlock{{
			ID:      "tb-live-1",
			Kind:    "tool",
			Name:    "bash",
			Summary: "Inspect history truncation",
			Command: "git log --oneline -5",
			Output:  outBuf.String(),
			Status:  ToolStatusRunning,
		}})
		tt.Advance(20 * time.Millisecond)
		tt.Frame()

		curWork, ok := tt.Find("Message r-reason")
		if !ok || curWork.H < workRunH-1 {
			t.Fatalf("step %d: expanded WorkRun collapsed/flickered during streaming (ok=%v H=%v, want >= %v)", step, ok, curWork.H, workRunH-1)
		}
		curLive, ok := tt.Find("Message r-live")
		if !ok || curLive.H < liveRowH-1 {
			t.Fatalf("step %d: expanded live tool drawer collapsed/flickered during streaming (ok=%v H=%v, want >= %v)", step, ok, curLive.H, liveRowH-1)
		}
	}

	rJoined := NewMessageRow("r-cmd-2", "t-prev", RoleTool, "", false)
	rJoined.Done.Set(true)
	rJoined.Tools.Set([]ToolBlock{{
		ID:      "tb-done-2",
		Kind:    "tool",
		Name:    "bash",
		Summary: "Verify shallow history",
		Command: "git rev-list --count HEAD",
		Output:  "1\n",
		Status:  ToolStatusDone,
	}})
	rows := append([]*MessageRow(nil), state.Rows.Peek()...)
	rows = append(rows[:len(rows)-1], rJoined, rows[len(rows)-1])
	state.Rows.Set(rows)
	for frame := 0; frame < 5; frame++ {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
		curWork, ok := tt.Find("Message r-reason")
		if !ok || curWork.H < workRunH-1 {
			t.Fatalf("frame %d after 3rd member joined WorkRun: panel collapsed/flickered (ok=%v H=%v, want >= %v)", frame, ok, curWork.H, workRunH-1)
		}
	}
	assertReactiveClean(t, tt)
}

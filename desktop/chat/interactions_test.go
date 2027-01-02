package chat

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/syntax"

	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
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
	if HasQueueTray(nil, QueuePauseState{Paused: true, Reason: "stopped"}) {
		t.Fatal("HasQueueTray must be false for paused empty queue")
	}
	if !HasQueueTray([]QueuedMessage{{ID: "q1", Text: "next"}}, QueuePauseState{Paused: true, Reason: "stopped"}) {
		t.Fatal("HasQueueTray must be true for non-empty paused queue")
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
				return []PickerItem{
					{ID: "cmd-compact", Kind: "command", Label: "/compact", Detail: "Summarize", InsertText: "/compact"},
					{ID: "skill-review", Kind: "skill", Label: "/code-review", Detail: "Review code", InsertText: "/code-review"},
					{ID: "skill-debug", Kind: "skill", Label: "/debugging", Detail: "Debug issue", InsertText: "/debugging"},
				}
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

	if _, ok := tt.Find("Chat header"); ok {
		t.Fatal("expected chromeless chat without top Chat header bar")
	}
	if _, ok := tt.Find("Toggle find in chat"); ok {
		t.Fatal("expected chromeless chat without Toggle find in chat button")
	}
	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus composer before Ctrl+F: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyF)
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

	state.Draft.Set("")
	tt.Frame()
	tt.Type("/code")
	tt.Frame()
	if !state.Picker.Open.Peek() || !tt.HasText("/code-review") {
		t.Fatalf("expected first /skill picker open with /code-review, open=%v texts=%v", state.Picker.Open.Peek(), tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := state.Draft.String(); got != "/code-review " {
		t.Fatalf("after accepting first skill draft = %q, want %q", got, "/code-review ")
	}
	tt.Type("/")
	tt.Frame()
	if !state.Picker.Open.Peek() || state.Picker.Mode.Peek() != PickerSlash || !tt.HasText("/debugging") {
		t.Fatalf("second / after first skill must reopen slash picker, open=%v mode=%v texts=%v",
			state.Picker.Open.Peek(), state.Picker.Mode.Peek(), tt.Texts())
	}
	tt.Type("deb")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := state.Draft.String(); got != "/code-review /debugging " {
		t.Fatalf("after accepting second skill draft = %q, want %q", got, "/code-review /debugging ")
	}
	tt.Type("check /")
	tt.Frame()
	if !state.Picker.Open.Peek() || state.Picker.Mode.Peek() != PickerSlash {
		t.Fatalf("mid-sentence space+/ must open slash picker, open=%v mode=%v",
			state.Picker.Open.Peek(), state.Picker.Mode.Peek())
	}
	tt.Type("rev")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := state.Draft.String(); got != "/code-review /debugging check /code-review " {
		t.Fatalf("after mid-sentence skill accept draft = %q", got)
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

	if _, ok := tt.Find("Chat header"); ok {
		t.Fatal("regular ChatView must not render a top Chat header bar")
	}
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
		ChatView(ChatViewProps{Tokens: tok, State: state, Actions: &CallbackActions{}})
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
		curSR, foundRect := tt.Find("Reasoning effort")
		if !foundRect {
			t.Fatalf("%s: Reasoning effort slider missing", label)
		}
		curSpan := curSR.W - 2*padX
		img := tt.Image()
		gotX, found := findEffortThumbCenterX(img, curSR)
		if !found {
			t.Fatalf("%s: could not locate rendered effort slider thumb in rect %+v", label, curSR)
		}
		wantX := curSR.X + padX + curSpan*wantFrac
		if diff := math.Abs(float64(gotX - wantX)); diff > 4.0 {
			t.Fatalf("%s: rendered thumb center X=%.1f, want %.1f (frac=%.2f, rect=%+v)", label, gotX, wantX, wantFrac, curSR)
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
		ChatView(ChatViewProps{Tokens: tok, State: state, Actions: &CallbackActions{}})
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
	actions := &CallbackActions{}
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
	wantHeaderH := kit.HeaderHeight(testChatTokens().Ruler)
	hdr, ok := tt.Find("Chat header")
	if !ok || hdr.H != wantHeaderH {
		t.Fatalf("Chat header rect = %+v (ok=%v), want H=%.0f", hdr, ok, wantHeaderH)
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
		t.Fatal("Bot chat header must not render removed Split Right toggle")
	}
	if _, ok := tt.Find("Hand off to agent"); ok {
		t.Fatal("Chat header must not render removed Hand off to agent button")
	}
	if _, ok := tt.Find("Chat settings"); ok {
		t.Fatal("Bot chat header must not render removed Chat settings button")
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
	tt.Key(ui.Cmd, ui.KeyF)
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

func TestFollowEndRemountAndRevealRowDuringGlide(t *testing.T) {
	state := NewSessionState("s-follow-remount", "FollowEnd Remount")
	for i := 1; i <= 30; i++ {
		role := RoleUser
		if i%2 == 0 {
			role = RoleAssistant
		}
		state.AppendRow(NewMessageRow(
			fmt.Sprintf("m-%d", i),
			fmt.Sprintf("t-%d", (i+1)/2),
			role,
			fmt.Sprintf("Message %d line 1\nLine 2\nLine 3", i),
			false,
		))
	}

	tt1 := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 800, 400)
	tt1.Frame()
	listRect, ok := tt1.Find("Chat messages")
	if !ok {
		t.Fatal("Chat messages list not found")
	}
	cx, cy := listRect.X+listRect.W/2, listRect.Y+listRect.H/2
	for range 8 {
		tt1.Wheel(ui.Point{X: cx, Y: cy}, 0, -240, true, 0)
		tt1.Frame()
	}
	tt1.Advance(250 * time.Millisecond)
	if state.FollowingEnd.Peek() {
		t.Fatalf("expected FollowingEnd=false after scrolling up")
	}
	assertReactiveClean(t, tt1)
	tt1.Close()

	tt2 := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 800, 400)
	defer tt2.Close()
	tt2.Frame()
	tt2.Advance(200 * time.Millisecond)

	if err := tt2.Click("Jump to latest"); err != nil {
		t.Fatalf("click Jump to latest: %v", err)
	}
	tt2.Frame()
	tt2.Advance(250 * time.Millisecond)

	for i := 31; i <= 38; i++ {
		state.AppendRow(NewMessageRow(
			fmt.Sprintf("m-%d", i),
			fmt.Sprintf("t-%d", (i+1)/2),
			RoleAssistant,
			fmt.Sprintf("Streamed %d\nLine 2\nLine 3", i),
			false,
		))
		tt2.Frame()
	}
	tt2.Advance(600 * time.Millisecond)
	if dist := state.Scroll.MaxY() - state.Scroll.Y(); dist > 4 {
		t.Fatalf("FollowEnd stayed disabled after remount: dist=%.1f y=%.1f maxY=%.1f",
			dist, state.Scroll.Y(), state.Scroll.MaxY())
	}

	last := NewMessageRow("m-live", "t-live", RoleAssistant, "Streaming...", true)
	state.AppendRow(last)
	state.Busy.Set(true)
	tt2.Frame()
	last.AppendText(strings.Repeat("\nMore streamed content line.", 12))
	tt2.Frame()
	tt2.Advance(16 * time.Millisecond)

	state.RevealRowAnimated("m-1", false)
	tt2.Frame()
	tt2.Advance(300 * time.Millisecond)
	if state.Scroll.Y() > 200 {
		t.Fatalf("RevealRowAnimated(m-1, false) during FollowAnimation glide was yanked back: y=%.1f", state.Scroll.Y())
	}
	assertReactiveClean(t, tt2)
}

func TestToolDrawerScrollStabilityLayoutTransitionAndSoloUpgrade(t *testing.T) {
	state := NewSessionState("s-tool-stable", "Tool Stability")
	state.Busy.Set(true)
	row := NewMessageRow("m1", "t1", RoleAssistant, "", true)
	var out strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&out, "LINE_%03d: output body text\n", i)
	}
	row.SetTools([]ToolBlock{{
		ID:      "tb1",
		Kind:    "tool",
		Name:    "edit_file",
		Command: "apply patch",
		Summary: "editing...",
		Output:  out.String(),
		Status:  ToolStatusRunning,
	}})
	state.AppendRow(row)

	actions := &CallbackActions{OnOpenFile: func(string, int) {}}
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 700)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Editing editing..."); err != nil {
		t.Fatalf("click tool trigger: %v", err)
	}
	tt.Advance(300 * time.Millisecond)

	rBefore, ok := tt.Find("$ apply patch")
	if !ok {
		t.Fatal("expected command inside open drawer")
	}
	for range 10 {
		tt.Wheel(ui.Point{X: rBefore.X + 20, Y: rBefore.Y + 20}, 0, 120, true, 0)
		tt.Frame()
	}
	tt.Advance(200 * time.Millisecond)
	rScrolled, _ := tt.Find("$ apply patch")
	if rScrolled.Y >= rBefore.Y-5 {
		t.Fatalf("drawer did not scroll down: beforeY=%.1f afterY=%.1f", rBefore.Y, rScrolled.Y)
	}

	out.WriteString("LINE_041: streamed chunk\n")
	row.SetTools([]ToolBlock{{
		ID:      "tb1",
		Kind:    "tool",
		Name:    "edit_file",
		Command: "apply patch",
		Path:    "desktop/chat/rows.go",
		Output:  out.String(),
		Status:  ToolStatusRunning,
	}})
	tt.Frame()
	if tt.Animating() {
		t.Fatal("Path arrival on open tool block replayed CollapseMotion")
	}
	rAfter, _ := tt.Find("$ apply patch")
	if rAfter.Y > rScrolled.Y+5 {
		t.Fatalf("tool output drawer scroll reset on chunk: scrolledY=%.1f afterY=%.1f", rScrolled.Y, rAfter.Y)
	}

	row.SetTools([]ToolBlock{
		{
			ID: "tb1", Kind: "tool", Name: "edit_file", Command: "apply patch",
			Path: "desktop/chat/rows.go", Output: out.String(), Status: ToolStatusDone,
		},
		{ID: "tb2", Kind: "tool", Name: "read_file", Path: "main.go", Status: ToolStatusRunning},
	})
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	if !tt.HasText("$ apply patch") {
		t.Fatal("manually expanded solo tool vanished after upgrading into ToolRun group")
	}
	assertReactiveClean(t, tt)
}

func TestReasoningStreamIncrementalAndSmallUpwardScrollHold(t *testing.T) {
	state := NewSessionState("s-reason-inc", "Reasoning Incremental")
	state.Busy.Set(true)
	row := NewMessageRow("m1", "t1", RoleAssistant, "", true)
	var b strings.Builder
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&b, "Step %02d: reasoning paragraph.\n\n", i)
	}
	row.SetTools([]ToolBlock{{
		ID:             "r1",
		Kind:           "thinking",
		Name:           "thinking",
		Output:         b.String(),
		Status:         ToolStatusRunning,
		ActiveThinking: true,
	}})
	state.AppendRow(row)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 900, 700)
	defer tt.Close()
	tt.Frame()
	tt.Advance(250 * time.Millisecond)

	rBottom, ok := tt.Find("Step 24: reasoning paragraph.")
	if !ok {
		t.Fatal("expected Step 24 visible in live reasoning block")
	}
	tt.Wheel(ui.Point{X: rBottom.X + 20, Y: rBottom.Y}, 0, -20, true, 0)
	tt.Frame()
	rUp, ok := tt.Find("Step 24: reasoning paragraph.")
	if !ok || rUp.Y <= rBottom.Y+5 {
		t.Fatalf("expected small upward scroll to move Step 24 down: bottomY=%.1f upY=%.1f", rBottom.Y, rUp.Y)
	}

	madeBefore := tt.Stats().Made
	b.WriteString("Trailing token")
	row.SetTools([]ToolBlock{{
		ID:             "r1",
		Kind:           "thinking",
		Name:           "thinking",
		Output:         b.String(),
		Status:         ToolStatusRunning,
		ActiveThinking: true,
	}})
	tt.Frame()
	tt.Frame()
	if delta := tt.Stats().Made - madeBefore; delta >= 25 {
		t.Fatalf("reasoning block rebuilt full markdown.View on 1 token (MadeDelta=%d)", delta)
	}
	rAfter, ok := tt.Find("Step 24: reasoning paragraph.")
	if !ok || rAfter.Y < rUp.Y-5 {
		t.Fatalf("small upward scroll was yanked back on token: upY=%.1f afterY=%.1f", rUp.Y, rAfter.Y)
	}
	assertReactiveClean(t, tt)
}

func TestTopLoaderPrependLayoutGateAndOverlayClearance(t *testing.T) {
	state := NewSessionState("s-top-gate", "TopLoader Gate")
	for i := 101; i <= 140; i++ {
		state.AppendRow(NewMessageRow(
			fmt.Sprintf("m-%d", i),
			fmt.Sprintf("t-%d", i),
			RoleAssistant,
			fmt.Sprintf("Loaded %d\nLine 2\nLine 3", i),
			false,
		))
	}
	state.HasOlderHistory.Set(true)
	state.OlderCursor.Set("p1")

	calls := 0
	actions := &CallbackActions{
		OnLoadOlderHistory: func(cursor string, limit int) {
			calls++
			older := make([]*MessageRow, 0, limit)
			for i := 1; i <= limit; i++ {
				older = append(older, NewMessageRow(
					fmt.Sprintf("old-%d-%d", calls, i),
					fmt.Sprintf("ot-%d-%d", calls, i),
					RoleAssistant,
					fmt.Sprintf("Older %d-%d\nLine 2\nLine 3", calls, i),
					false,
				))
			}
			state.PrependHistory(older, true, fmt.Sprintf("p%d", calls+1))
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 800, 400)
	defer tt.Close()
	tt.Frame()

	state.Scroll.ScrollTo(0, 0)
	tt.Frame()
	tt.Frame()
	if calls != 1 {
		t.Fatalf("expected 1 page fetch on scroll-to-top before layout, got %d", calls)
	}
	assertReactiveClean(t, tt)

	state2 := NewSessionState("s-overlay-clear", "Overlay Clearance")
	for i := 1; i <= 25; i++ {
		state2.AppendRow(NewMessageRow(
			fmt.Sprintf("m-%d", i),
			fmt.Sprintf("t-%d", i),
			RoleAssistant,
			fmt.Sprintf("Message %d\nLine 2\nLine 3", i),
			false,
		))
	}
	state2.HasOlderHistory.Set(true)
	state2.OlderCursor.Set("c1")
	state2.Busy.Set(true)
	state2.ActivityLine.Set("Running build command...")
	actions2 := &CallbackActions{OnLoadOlderHistory: func(string, int) {}}

	tt2 := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state2, Actions: actions2})
	}, 640, 420)
	defer tt2.Close()
	tt2.Frame()

	state2.Scroll.ScrollTo(0, 0)
	tt2.Frame()
	tt2.Advance(300 * time.Millisecond)

	loaderRect, okL := tt2.Find("Older history sentinel")
	firstRowRect, okR := tt2.Find("Message m-1")
	if !okL || !okR {
		t.Fatalf("expected sentinel and first row visible: okL=%v okR=%v", okL, okR)
	}
	if loaderRect.Y+loaderRect.H > firstRowRect.Y {
		t.Fatalf("TopLoader (%+v) overlaps first row (%+v)", loaderRect, firstRowRect)
	}

	jumpRect, okJ := tt2.Find("Jump to latest")
	actRect, okA := tt2.Find("Turn activity")
	if !okJ || !okA {
		t.Fatalf("expected Jump to latest and Turn activity visible: okJ=%v okA=%v", okJ, okA)
	}
	if jumpRect.Y+jumpRect.H > actRect.Y {
		t.Fatalf("Jump to latest (%+v) overlaps Turn activity (%+v)", jumpRect, actRect)
	}
	assertReactiveClean(t, tt2)
}

func TestRailWorkRunAlignmentOutlineMemoAndTurnDiffStability(t *testing.T) {
	state := NewSessionState("s-rail-workrun", "Rail WorkRun")
	for turn := 1; turn <= 4; turn++ {
		tid := fmt.Sprintf("turn-%d", turn)
		state.AppendRow(NewMessageRow(
			fmt.Sprintf("u-%d", turn), tid, RoleUser,
			fmt.Sprintf("User prompt %d\nLine A\nLine B\nLine C", turn), false,
		))
		for j := 1; j <= 4; j++ {
			tr := NewMessageRow(fmt.Sprintf("tool-%d-%d", turn, j), tid, RoleTool, "", false)
			tr.SetTools([]ToolBlock{{
				ID:     fmt.Sprintf("tb-%d-%d", turn, j),
				Kind:   "tool",
				Name:   "read_file",
				Path:   fmt.Sprintf("file_%d_%d.go", turn, j),
				Status: ToolStatusDone,
			}})
			state.AppendRow(tr)
		}
		state.AppendRow(NewMessageRow(
			fmt.Sprintf("a-%d", turn), tid, RoleAssistant,
			fmt.Sprintf("Answer %d\nPara 1\nPara 2\nPara 3", turn), false,
		))
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 900, 320)
	defer tt.Close()
	tt.Frame()

	state.RevealRowAnimated("u-3", false)
	tt.Frame()
	tt.Advance(600 * time.Millisecond)
	listRect, _ := tt.Find("Chat messages")
	tt.Wheel(ui.Point{X: listRect.X + 40, Y: listRect.Y + 40}, 0, 4, true, 0)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)

	if got := state.ActiveOutlineID.Peek(); got != "u-3" {
		t.Fatalf("ActiveOutlineID = %q, want u-3", got)
	}
	tt.Focus("Native chat view")
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if got := state.Find.AnchorRowID.Peek(); !strings.HasSuffix(got, "-3") {
		t.Fatalf("Find AnchorRowID = %q, want turn-3 row", got)
	}
	state.CloseFind()
	tt.Frame()

	for i := 5; i <= 16; i++ {
		state.AppendRow(NewMessageRow(fmt.Sprintf("u-%d", i), fmt.Sprintf("t-%d", i), RoleUser, fmt.Sprintf("Prompt %d", i), false))
	}
	tt.Frame()
	tt.Focus("Native chat view")
	tt.Key(ui.Alt, ui.KeyDown)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	jumpU1, ok := tt.Find("Jump u-1")
	if !ok {
		t.Fatal("expected Jump u-1 in jump list")
	}
	for range 6 {
		tt.Wheel(ui.Point{X: jumpU1.X + 20, Y: jumpU1.Y + 20}, 0, 120, true, 0)
		tt.Frame()
	}
	beforeScroll, _ := tt.Find("Jump u-1")
	madeBefore := tt.Stats().Made
	state.AppendRow(NewMessageRow("tool-extra", "t-16", RoleTool, "extra", false))
	tt.Frame()
	afterScroll, _ := tt.Find("Jump u-1")
	if tt.Stats().Made-madeBefore > 80 || afterScroll.Y != beforeScroll.Y {
		t.Fatalf("non-user row append rebuilt rail/jump list: MadeDelta=%d Y %.1f->%.1f",
			tt.Stats().Made-madeBefore, beforeScroll.Y, afterScroll.Y)
	}
	assertReactiveClean(t, tt)

	sDiff := NewSessionState("s-diff-rollup", "Diff Rollup")
	dRow := NewMessageRow("m1", "t1", RoleAssistant, "Done.", false)
	files := make([]DiffFileSummary, 0, 7)
	for i := 1; i <= 7; i++ {
		files = append(files, DiffFileSummary{
			Path:      fmt.Sprintf("pkg/f%d.go", i),
			Additions: 1,
			Patch:     fmt.Sprintf("--- a/pkg/f%d.go\n+++ b/pkg/f%d.go\n@@ -1 +1,2 @@\n package pkg\n+var x%d = 1\n", i, i, i),
		})
	}
	dRow.TurnSummary = &TurnSummary{TurnID: "t1", Files: files, TotalAdditions: 7}
	sDiff.AppendRow(dRow)

	ttDiff := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: sDiff})
	}, 900, 700)
	defer ttDiff.Close()
	ttDiff.Frame()

	if err := ttDiff.Click("Diff pkg/f1.go"); err != nil {
		t.Fatalf("open diff f1: %v", err)
	}
	ttDiff.Advance(300 * time.Millisecond)
	if err := ttDiff.Click("Show 2 more"); err != nil {
		t.Fatalf("click Show 2 more: %v", err)
	}
	ttDiff.Frame()
	if ttDiff.Animating() {
		t.Fatal("clicking Show 2 more replayed CollapseMotion on open diff")
	}
	upd := NewMessageRow("m1", "t1", RoleAssistant, "Done.", false)
	upd.TurnSummary = &TurnSummary{
		TurnID: "t1",
		Files: append(files, DiffFileSummary{
			Path: "pkg/f8.go", Additions: 1, Patch: "--- a/pkg/f8.go\n+++ b/pkg/f8.go\n@@ -1 +1,2 @@\n package pkg\n+var x8 = 1\n",
		}),
		TotalAdditions: 8,
	}
	sDiff.AppendRow(upd)
	ttDiff.Frame()
	if ttDiff.Animating() {
		t.Fatal("updating TurnSummary replayed CollapseMotion on open diff")
	}
	assertReactiveClean(t, ttDiff)

	foldA := ComputeTurnFold(state.Rows.Peek(), nil, nil)
	foldB := ComputeTurnFold(state.Rows.Peek(), nil, nil)
	if !turnFoldResultEqual(foldA, foldB) {
		t.Fatal("expected identical TurnFoldResult snapshots to compare equal")
	}
}

func TestFindUTF8RangesPendingHistoryRevealAndNarrowCanvasMinWidth(t *testing.T) {
	cases := []struct {
		text  string
		query string
		want  string
	}{
		{"K中foo bar", "foo", "foo"},
		{"İstanbul foo", "foo", "foo"},
		{"Ⱥ中foo", "foo", "foo"},
		{"Kelvin", "k", "K"},
	}
	for _, tc := range cases {
		ranges := findAllSubstringRangesFold(tc.text, tc.query)
		if len(ranges) != 1 {
			t.Fatalf("findAllSubstringRangesFold(%q, %q) = %v, want 1 match", tc.text, tc.query, ranges)
		}
		got := tc.text[ranges[0][0]:ranges[0][1]]
		if !utf8.ValidString(got) || got != tc.want {
			t.Fatalf("slice for (%q, %q) = %q (valid=%v), want %q", tc.text, tc.query, got, utf8.ValidString(got), tc.want)
		}
		_, starts := findAllSubstringsFoldInto(tc.text, tc.query, isASCIIString(tc.query), nil)
		if len(starts) != 1 || starts[0] != ranges[0][0] {
			t.Fatalf("findAllSubstringsFoldInto(%q, %q) = %v, want [%d]", tc.text, tc.query, starts, ranges[0][0])
		}
	}

	state := NewSessionState("s-find-hist", "Find History Reveal")
	state.AppendRow(NewMessageRow("cur-1", "t-cur", RoleAssistant, "latest", false))
	longOld := strings.Repeat("history line\n", 12) + "needle-in-history"
	oldUser := NewMessageRow("old-u1", "t-old", RoleUser, longOld, false)
	oldTool := NewMessageRow("old-w1", "t-old", RoleTool, "", false)
	oldTool.SetTools([]ToolBlock{
		{ID: "b1", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusDone},
		{ID: "b2", Kind: "tool", Name: "grep", Output: "needle-tool-hist", Status: ToolStatusDone},
	})
	actions := &CallbackActions{
		OnJumpToOutline: func(ent OutlineEntry) {
			state.PrependHistory([]*MessageRow{oldUser, oldTool}, false, "")
		},
	}
	state.Find.Query.Set("needle")
	state.Find.Result.Set(FindResult{
		Query:       "needle",
		Phase:       "complete",
		Total:       2,
		ActiveIndex: 0,
		Matches: []FindMatch{
			{MessageID: "old-u1", Sequence: 1, Occurrence: 0},
			{MessageID: "old-w1", Sequence: 2, Occurrence: 0},
		},
	})
	if !RevealFindMatch(state, actions, FindMatch{MessageID: "old-u1", Sequence: 1, Occurrence: 0}) {
		t.Fatal("expected RevealFindMatch to trigger history load for old-u1")
	}
	if !oldUser.UserExpanded.Peek() {
		t.Fatal("expected UserExpanded=true after unloaded history match loaded")
	}
	if state.LandedRowID.Peek() != "old-u1" {
		t.Fatalf("LandedRowID = %q, want old-u1", state.LandedRowID.Peek())
	}

	state2 := NewSessionState("s-find-hist-tool", "Find History Tool Reveal")
	state2.AppendRow(NewMessageRow("cur-1", "t-cur", RoleAssistant, "latest", false))
	oldTool2 := NewMessageRow("old-w2", "t-old", RoleTool, "", false)
	oldTool2.SetTools([]ToolBlock{
		{ID: "b1", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusDone},
		{ID: "b2", Kind: "tool", Name: "grep", Output: "needle-tool-hist", Status: ToolStatusDone},
	})
	actions2 := &CallbackActions{
		OnJumpToOutline: func(OutlineEntry) {
			state2.PrependHistory([]*MessageRow{oldTool2}, false, "")
		},
	}
	state2.Find.Query.Set("needle-tool-hist")
	state2.Find.Result.Set(FindResult{
		Query:       "needle-tool-hist",
		Phase:       "complete",
		Total:       1,
		ActiveIndex: 0,
		Matches:     []FindMatch{{MessageID: "old-w2", Sequence: 1, Occurrence: 0}},
	})
	RevealFindMatch(state2, actions2, FindMatch{MessageID: "old-w2", Sequence: 1, Occurrence: 0})
	if !state2.ExpandedToolRuns.PeekHas("old-w2:run:b1") {
		t.Fatal("expected ExpandedToolRuns to expand old-w2:run:b1 after history load")
	}
	if state2.LandedRowID.Peek() != "old-w2" {
		t.Fatalf("LandedRowID = %q, want old-w2", state2.LandedRowID.Peek())
	}

	sCanvas := NewSessionState("s-canvas-narrow", "Canvas Narrow")
	sCanvas.CanvasWidth.Set(700)
	sCanvas.OpenCanvas("c1", "Report", "# Hello")
	ttC := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: sCanvas})
	}, 500, 600)
	defer ttC.Close()
	ttC.Frame()
	vpRect, ok := ttC.Find("Chat transcript viewport")
	if !ok || vpRect.W < 200 {
		t.Fatalf("narrow window with Canvas collapsed transcript width: rect=%+v ok=%v", vpRect, ok)
	}
	assertReactiveClean(t, ttC)
}

func TestTopLoaderShortAndFoldedViewportNoDeadlock(t *testing.T) {
	t.Run("short-viewport-backfill-and-cap-fallback", func(t *testing.T) {
		state := NewSessionState("s-top-short", "Short Viewport")
		state.AppendRow(NewMessageRow("m-1", "t-1", RoleAssistant, "Msg 1", false))
		state.HasOlderHistory.Set(true)
		state.OlderCursor.Set("c1")

		calls := 0
		actions := &CallbackActions{
			OnLoadOlderHistory: func(cursor string, limit int) {
				calls++
				older := []*MessageRow{
					NewMessageRow(
						fmt.Sprintf("old-%d", calls),
						fmt.Sprintf("ot-%d", calls),
						RoleAssistant,
						fmt.Sprintf("Old %d", calls),
						false,
					),
				}
				state.PrependHistory(older, true, fmt.Sprintf("c%d", calls+1))
			},
		}

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
		}, 800, 700)
		defer tt.Close()

		for range 12 {
			tt.Frame()
			tt.Advance(50 * time.Millisecond)
		}
		if calls != MaxAutoBackfillPages {
			t.Fatalf("calls = %d, want %d", calls, MaxAutoBackfillPages)
		}
		if !tt.HasText("Load earlier messages") {
			t.Fatal("expected manual fallback button once short-viewport backfill hits cap")
		}
		assertReactiveClean(t, tt)
	})

	t.Run("folded-turn-page-continues", func(t *testing.T) {
		state := NewSessionState("s-top-folded", "Folded Page")
		state.AppendRow(NewMessageRow("a-1", "t-1", RoleAssistant, "Final answer", false))
		state.SettledTurns.Add("t-1")
		state.HasOlderHistory.Set(true)
		state.OlderCursor.Set("c1")

		calls := 0
		actions := &CallbackActions{
			OnLoadOlderHistory: func(cursor string, limit int) {
				calls++
				if calls == 1 {
					older := make([]*MessageRow, 0, 4)
					for i := 1; i <= 4; i++ {
						tr := NewMessageRow(fmt.Sprintf("w-%d", i), "t-1", RoleTool, "", false)
						tr.SetTools([]ToolBlock{{
							ID:     fmt.Sprintf("tb-%d", i),
							Kind:   "tool",
							Name:   "read_file",
							Path:   "a.go",
							Status: ToolStatusDone,
						}})
						older = append(older, tr)
					}
					state.PrependHistory(older, true, "c2")
					return
				}
				state.PrependHistory([]*MessageRow{
					NewMessageRow("u-0", "t-0", RoleUser, "Earlier turn prompt", false),
				}, false, "")
			},
		}

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
		}, 800, 600)
		defer tt.Close()

		for range 8 {
			tt.Frame()
			tt.Advance(50 * time.Millisecond)
		}
		if calls != 2 || state.HasOlderHistory.Peek() {
			t.Fatalf("folded page wedged TopLoader: calls=%d hasOlder=%v", calls, state.HasOlderHistory.Peek())
		}
		assertReactiveClean(t, tt)
	})
}

func TestSingleToolBlockLongTargetPreservesTail(t *testing.T) {
	state := NewSessionState("s-tool-tail", "Tool Tail")
	state.Busy.Set(true)
	row := NewMessageRow("m1", "t1", RoleAssistant, "", true)
	longCmd := "go test -v -count=1 ./desktop/chat/... " + strings.Repeat("--very-long-flag ", 8)
	row.SetTools([]ToolBlock{
		{
			ID:      "tb1",
			Kind:    "tool",
			Name:    "bash",
			Command: longCmd,
			Summary: longCmd,
			Output:  "running...",
			Status:  ToolStatusRunning,
		},
		{
			ID:        "tb2",
			Kind:      "tool",
			Name:      "edit_file",
			Path:      "desktop/chat/very_long_subdir/super_long_component_filename_implementation.go",
			Additions: 123,
			Deletions: 45,
			DiffPatch: "--- a/x.go\n+++ b/x.go\n@@ -1 +1,2 @@\n a\n+b\n",
			Status:    ToolStatusFailed,
		},
	})
	state.AppendRow(row)
	state.ExpandedToolRuns.Add("m1:run:tb1")
	actions := &CallbackActions{OnOpenFile: func(string, int) {}}

	for _, winW := range []float32{900, 460} {
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
		}, winW, 600)
		tt.Frame()
		tt.Advance(250 * time.Millisecond)

		tb1, ok1 := tt.Find("Tool block tb1")
		runRect, okRun := tt.Find("running")
		if !ok1 || !okRun || runRect.X+runRect.W > tb1.X+tb1.W+1 || runRect.W < 20 {
			t.Fatalf("W=%.0f tb1=%+v running=%+v(ok=%v)", winW, tb1, runRect, okRun)
		}
		tb2, ok2 := tt.Find("Tool block tb2")
		failRect, okFail := tt.Find("failed")
		addRect, okAdd := tt.Find("+123")
		if !ok2 || !okFail || failRect.X+failRect.W > tb2.X+tb2.W+1 || failRect.W < 20 {
			t.Fatalf("W=%.0f tb2=%+v failed=%+v(ok=%v)", winW, tb2, failRect, okFail)
		}
		if !okAdd || addRect.X+addRect.W > tb2.X+tb2.W+1 {
			t.Fatalf("W=%.0f tb2=%+v +123=%+v(ok=%v)", winW, tb2, addRect, okAdd)
		}
		assertReactiveClean(t, tt)
		tt.Close()
	}
}

func TestTurnSummaryReactivityAndInPlaceClear(t *testing.T) {
	state := NewSessionState("s-fold-sum", "Fold Summary")
	state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Fix bug", false))
	tr := NewMessageRow("w1", "t1", RoleTool, "", false)
	tr.SetTools([]ToolBlock{{ID: "b1", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusDone}})
	state.AppendRow(tr)
	ans := NewMessageRow("a1", "t1", RoleAssistant, "Fixed it.", false)
	state.AppendRow(ans)
	state.SettledTurns.Add("t1")

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 800, 600)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("Worked") {
		t.Fatal("expected initial Worked disclosure")
	}

	upd := NewMessageRow("a1", "t1", RoleAssistant, "Fixed it.", false)
	upd.TurnSummary = &TurnSummary{
		TurnID:         "t1",
		Duration:       12 * time.Second,
		Settled:        true,
		TotalAdditions: 5,
		Files: []DiffFileSummary{{
			Path:      "foo.go",
			Additions: 5,
			Patch:     "--- a/foo.go\n+++ b/foo.go\n@@ -1 +1,2 @@\n a\n+b\n",
		}},
	}
	state.AppendRow(upd)
	tt.Frame()
	if !tt.HasText("Worked for 12s") || !tt.HasText("foo.go") {
		t.Fatalf("expected updated duration and diff rollup, texts=%v", tt.Texts())
	}

	ans.TurnSummary = nil
	state.AppendRow(ans)
	tt.Frame()
	if tt.HasText("foo.go") {
		t.Fatal("expected cleared TurnSummary on same pointer to unmount diff rollup")
	}
	assertReactiveClean(t, tt)
}

func TestReasoningStableRunKeyAndFindSummaryExpand(t *testing.T) {
	state := NewSessionState("s-reason-key", "Reasoning Stability")
	state.Busy.Set(true)
	row := NewMessageRow("m1", "t1", RoleAssistant, "", true)
	row.SetTools([]ToolBlock{{
		ID:             "r1",
		Kind:           "thinking",
		Name:           "thinking",
		Output:         "Analyzing invariants.",
		Status:         ToolStatusRunning,
		ActiveThinking: true,
	}})
	state.AppendRow(row)

	liveSegs := GroupToolBlocks("m1", row.Tools.Peek())
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 800, 600)
	defer tt.Close()
	tt.Frame()
	tt.Advance(250 * time.Millisecond)

	state.SetDisclosureOpenManual("m1:tool:r1", true)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)

	row.SetTools([]ToolBlock{{
		ID:             "r1",
		Kind:           "thinking",
		Name:           "thinking",
		Output:         "Analyzing invariants.",
		Status:         ToolStatusDone,
		ActiveThinking: false,
	}})
	doneSegs := GroupToolBlocks("m1", row.Tools.Peek())
	tt.Frame()
	if liveSegs[0].RunKey != doneSegs[0].RunKey {
		t.Fatalf("solo reasoning RunKey changed %q -> %q", liveSegs[0].RunKey, doneSegs[0].RunKey)
	}
	if tt.Animating() {
		t.Fatal("finishing manually-open solo reasoning block must not remount or animate")
	}
	assertReactiveClean(t, tt)

	state2 := NewSessionState("s-find-sum", "Find Summary")
	r2 := NewMessageRow("m2", "t2", RoleAssistant, "Answer", false)
	r2.SetTools([]ToolBlock{{
		ID:      "r2",
		Kind:    "thinking",
		Name:    "thinking",
		Summary: "hidden reasoning needle phrase",
		Status:  ToolStatusDone,
	}})
	state2.AppendRow(r2)
	tt2 := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state2})
	}, 800, 600)
	defer tt2.Close()
	tt2.Frame()
	if tt2.HasText("hidden reasoning needle phrase") {
		t.Fatal("expected reasoning block to start collapsed")
	}

	state2.ToggleFind(true)
	state2.Find.Query.Set("needle")
	res := RunTwoPhaseFind(state2, nil, "needle", "")
	tt2.Frame()
	tt2.Advance(250 * time.Millisecond)
	if res.Total == 0 || !tt2.HasText("hidden reasoning needle phrase") {
		t.Fatalf("expected Find match on reasoning Summary to expand block (total=%d)", res.Total)
	}
	assertReactiveClean(t, tt2)
}

func TestToolUpgradeSkipsInitialCollapseMotionAndStableOutputText(t *testing.T) {
	t.Run("solo-tool-to-toolrun", func(t *testing.T) {
		state := NewSessionState("s-solo-run", "Solo Run")
		state.Busy.Set(true)
		row := NewMessageRow("m1", "t1", RoleAssistant, "", true)
		row.SetTools([]ToolBlock{{
			ID: "tb1", Kind: "tool", Name: "bash", Command: "echo hi", Output: "hi\n", Status: ToolStatusDone,
		}})
		state.AppendRow(row)

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 800, 600)
		defer tt.Close()
		tt.Frame()
		if err := tt.Click("Ran echo hi"); err != nil {
			t.Fatalf("click tb1: %v", err)
		}
		tt.Advance(300 * time.Millisecond)

		row.SetTools([]ToolBlock{
			{ID: "tb1", Kind: "tool", Name: "bash", Command: "echo hi", Output: "hi\n", Status: ToolStatusDone},
			{ID: "tb2", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusRunning},
		})
		tt.Frame()
		if tt.Animating() {
			t.Fatal("upgrading already-open solo tool to ToolRun must not replay CollapseMotion")
		}

		madeBefore := tt.Stats().Made
		row.SetTools([]ToolBlock{
			{ID: "tb1", Kind: "tool", Name: "bash", Command: "echo hi", Output: "hi\nmore\n", Status: ToolStatusDone},
			{ID: "tb2", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusRunning},
		})
		tt.Frame()
		if delta := tt.Stats().Made - madeBefore; delta > 0 {
			t.Fatalf("streaming tool output without active Find rebuilt %d nodes, want 0", delta)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("solo-row-to-workrun-and-user-no-churn", func(t *testing.T) {
		state := NewSessionState("s-work-run", "WorkRun")
		state.Busy.Set(true)
		state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Hi 1", false))
		state.AppendRow(NewMessageRow("u2", "t1", RoleUser, "Hi 2", false))
		r1 := NewMessageRow("w1", "t1", RoleTool, "", false)
		r1.SetTools([]ToolBlock{{
			ID: "tb1", Kind: "tool", Name: "bash", Command: "echo hi", Output: "hi\n", Status: ToolStatusDone,
		}})
		state.AppendRow(r1)

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 800, 600)
		defer tt.Close()
		tt.Frame()
		made1 := tt.Stats().Made
		tt.Frame()
		if delta := tt.Stats().Made - made1; delta > 10 {
			t.Fatalf("short user rows rebuilt %d nodes on Frame 2", delta)
		}

		if err := tt.Click("Ran echo hi"); err != nil {
			t.Fatalf("click w1: %v", err)
		}
		tt.Advance(300 * time.Millisecond)

		r2 := NewMessageRow("w2", "t1", RoleTool, "", false)
		r2.SetTools([]ToolBlock{{
			ID: "tb2", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusDone,
		}})
		state.AppendRow(r2)
		tt.Frame()
		if tt.Animating() {
			t.Fatal("upgrading already-open solo tool row to WorkRun must not replay CollapseMotion")
		}
		assertReactiveClean(t, tt)
	})
}

func TestHoldPlaceFollowingEndAndSecretSubmitOwnership(t *testing.T) {
	state := NewSessionState("s-holdplace", "HoldPlace FollowingEnd")
	for i := 1; i <= 15; i++ {
		state.AppendRow(NewMessageRow(
			fmt.Sprintf("m-%d", i),
			fmt.Sprintf("t-%d", i),
			RoleAssistant,
			fmt.Sprintf("Msg %d\nLine 2\nLine 3", i),
			false,
		))
	}
	var out strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&out, "out line %d\n", i)
	}
	last := NewMessageRow("m-last", "t-last", RoleTool, "", false)
	last.SetTools([]ToolBlock{{
		ID: "tb-last", Kind: "tool", Name: "bash", Command: "run-big", Output: out.String(), Status: ToolStatusDone,
	}})
	state.AppendRow(last)

	tt1 := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 800, 400)
	tt1.Frame()
	tt1.Advance(200 * time.Millisecond)
	if err := tt1.Click("Ran run-big"); err != nil {
		t.Fatalf("click Ran run-big: %v", err)
	}
	tt1.Frame()
	tt1.Advance(300 * time.Millisecond)
	y1, maxY1 := state.Scroll.Y(), state.Scroll.MaxY()
	if maxY1-y1 <= FollowRearmPX {
		t.Fatalf("expected HoldPlace expand to detach from bottom: y=%.1f maxY=%.1f", y1, maxY1)
	}
	if state.FollowingEnd.Peek() {
		t.Fatalf("expected FollowingEnd=false after HoldPlace detached at dist=%.1f", maxY1-y1)
	}
	tt1.Close()

	tt2 := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 800, 400)
	defer tt2.Close()
	tt2.Frame()
	tt2.Advance(200 * time.Millisecond)
	if state.Scroll.MaxY()-state.Scroll.Y() < 10 {
		t.Fatalf("remount jumped back to bottom: y=%.1f maxY=%.1f", state.Scroll.Y(), state.Scroll.MaxY())
	}

	tok := testChatTokens()
	sSec := NewSessionState("s-sec-owner", "Secret Ownership")
	req := &SecretRequest{
		ID:          "sec-1",
		Key:         "API_TOKEN",
		Title:       "Enter Token",
		Description: "Needed for remote call",
	}
	sSec.SetActiveSecret(req)
	var seenReq *SecretRequest
	sSec.OnSubmitSecret = func(key, value, scope string) {
		seenReq = sSec.ActiveSecret.Peek()
	}
	ttS := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tok, State: sSec})
	}, 720, 480)
	defer ttS.Close()
	ttS.Frame()
	rIn, ok := ttS.Find("Secret value API_TOKEN")
	if !ok {
		t.Fatal("expected secret input")
	}
	ttS.ClickAt(ui.Point{X: rIn.X + 8, Y: rIn.Y + rIn.H/2})
	ttS.Type("secret-123")
	ttS.Frame()
	rSub, ok := ttS.Find(tok.T(i18n.KeyChatSecretSubmit))
	if !ok {
		t.Fatal("expected secret submit button")
	}
	ttS.ClickAt(ui.Point{X: rSub.X + rSub.W/2, Y: rSub.Y + rSub.H/2})
	ttS.Frame()
	if seenReq == nil || seenReq.Title != "Enter Token" || sSec.ActiveSecret.Peek() == nil {
		t.Fatalf("expected ActiveSecret preserved for wired OnSubmitSecret, seen=%+v cur=%+v",
			seenReq, sSec.ActiveSecret.Peek())
	}
	assertReactiveClean(t, ttS)
}

func chatRectsOverlap(a, b ui.Rect) bool {
	return a.X < b.X+b.W-0.5 && b.X < a.X+a.W-0.5 && a.Y < b.Y+b.H-0.5 && b.Y < a.Y+a.H-0.5
}

func assertChatRectInside(t *testing.T, label string, inner, outer ui.Rect) {
	t.Helper()
	if inner.W <= 0 || inner.H <= 0 {
		t.Fatalf("%s has empty rect: %+v (outer=%+v)", label, inner, outer)
	}
	if inner.X < outer.X-1 || inner.X+inner.W > outer.X+outer.W+1 {
		t.Fatalf("%s overflows horizontally: inner=%+v outer=%+v", label, inner, outer)
	}
}

func TestCanvasOpenUsesChatColumnWidthForRailAndHeader(t *testing.T) {
	t.Run("rail-follows-chat-column-width", func(t *testing.T) {
		state := NewSessionState("s-canvas-rail-col", "Canvas Rail")
		for i := 1; i <= 4; i++ {
			state.AppendRow(NewMessageRow(
				fmt.Sprintf("u-%d", i),
				fmt.Sprintf("t-%d", i),
				RoleUser,
				fmt.Sprintf("User prompt %d with enough text to test right alignment", i),
				false,
			))
		}
		state.CanvasWidth.Set(420)

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 700, 600)
		defer tt.Close()
		tt.Frame()

		if _, ok := tt.Find("Message rail"); !ok {
			t.Fatal("expected Message rail visible at W=700 with Canvas closed")
		}

		state.OpenCanvas("c1", "Preview", `root = Text("Hello")`)
		tt.Frame()
		tt.Advance(100 * time.Millisecond)

		vp, okVP := tt.Find("Chat transcript viewport")
		if !okVP || vp.W >= MessageRailMinWidthPX {
			t.Fatalf("expected narrow chat viewport with Canvas open, got %+v (ok=%v)", vp, okVP)
		}
		if railRect, ok := tt.Find("Message rail"); ok {
			t.Fatalf("expected Message rail hidden when chat viewport width %.1f < %.0f, got %+v",
				vp.W, MessageRailMinWidthPX, railRect)
		}

		tt.Resize(1000, 600)
		tt.Frame()
		tt.Advance(100 * time.Millisecond)
		if _, ok := tt.Find("Message rail"); !ok {
			t.Fatal("expected Message rail visible when Canvas open at W=1000 (chatCol=580 >= 512)")
		}

		tt.Resize(700, 600)
		state.CloseCanvas()
		tt.Frame()
		tt.Advance(100 * time.Millisecond)
		if _, ok := tt.Find("Message rail"); !ok {
			t.Fatal("expected Message rail restored after closing Canvas at W=700")
		}
		assertReactiveClean(t, tt)
	})

	t.Run("header-hides-bot-pill-by-chat-column-width", func(t *testing.T) {
		state := NewSessionState("s-canvas-hdr-col", "Canvas Header")
		state.BotHomeName.Set("Research Assistant Bot")
		state.BotHomeSummary.Set("3 active automations")
		state.CanvasWidth.Set(420)
		state.OpenCanvas("c1", "Preview", `root = Text("Hello")`)

		actions := &CallbackActions{}
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{
				Tokens:  testChatTokens(),
				State:   state,
				Actions: actions,
			})
		}, 500, 600)
		defer tt.Close()
		tt.Frame()

		hdr, okH := tt.Find("Chat header")
		if !okH {
			t.Fatalf("missing Bot chat header")
		}
		if hdr.W > 220 {
			t.Fatalf("expected chat header width <= 220 with Canvas open at W=500, got %.1f", hdr.W)
		}
		if pill, okP := tt.Find("Toggle Bot Home"); okP {
			t.Fatalf("expected Bot Home pill hidden when header width %.1f <= 220, got %+v", hdr.W, pill)
		}

		state.CloseCanvas()
		tt.Frame()
		if _, okP := tt.Find("Toggle Bot Home"); !okP {
			t.Fatal("expected Bot Home pill restored after closing Canvas at W=500")
		}
		assertReactiveClean(t, tt)
	})
}

func TestNarrowTurnDiffFileRowAndSubagentRowNoOverlap(t *testing.T) {
	longName := "super_long_component_filename_implementation_v2_final.go"
	longFile := "desktop/chat/very_long_directory_path/" + longName

	for _, patch := range []string{"--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n a\n+b\n", ""} {
		for _, winW := range []float32{360, 280} {
			mode := "patch"
			if patch == "" {
				mode = "nopatch"
			}
			t.Run(fmt.Sprintf("TurnDiffFileRow_%s_W=%.0f", mode, winW), func(t *testing.T) {
				state := NewSessionState("s-diff-narrow", "Diff Narrow")
				row := NewMessageRow("m1", "t1", RoleAssistant, "Done.", false)
				row.TurnSummary = &TurnSummary{
					TurnID:         "t1",
					TotalAdditions: 123,
					TotalDeletions: 45,
					Files: []DiffFileSummary{{
						Path:      longFile,
						Additions: 123,
						Deletions: 45,
						Patch:     patch,
					}},
				}
				state.AppendRow(row)

				tt := ui.NewTester(func() {
					ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
				}, winW, 600)
				defer tt.Close()
				tt.Frame()

				rollup, okR := tt.Find("Turn diff rollup")
				nameRect, okN := tt.Find(longName)
				addRect, okA := tt.Find("+123")
				delRect, okD := tt.Find("-45")
				if !okR || !okA || !okD {
					t.Fatalf("missing rollup=%v +123=%v -45=%v", okR, okA, okD)
				}
				assertChatRectInside(t, "+123", addRect, rollup)
				assertChatRectInside(t, "-45", delRect, rollup)
				if okN {
					assertChatRectInside(t, "filename", nameRect, rollup)
					if chatRectsOverlap(nameRect, addRect) {
						t.Fatalf("filename %+v overlaps +123 %+v", nameRect, addRect)
					}
				}
				assertReactiveClean(t, tt)
			})
		}
	}

	for _, summary := range []string{"Investigating call sites across desktop/chat", ""} {
		label := "with_summary"
		if summary == "" {
			label = "no_summary"
		}
		t.Run("SubagentRow_"+label+"_W=360", func(t *testing.T) {
			state := NewSessionState("s-sub-row-narrow", "Subagent Narrow")
			longSub := "very-long-subagent-specialist-researcher-name-here"
			row := NewMessageRow("m1", "t1", RoleAssistant, "", false)
			row.SetTools([]ToolBlock{{
				ID:         "sub1",
				Kind:       "subagent",
				Name:       longSub,
				Summary:    summary,
				IsSubagent: true,
				Status:     ToolStatusRunning,
			}})
			state.AppendRow(row)

			tt := ui.NewTester(func() {
				ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
			}, 360, 600)
			defer tt.Close()
			tt.Frame()

			vp, okVP := tt.Find("Chat transcript viewport")
			openRect, okO := tt.Find("Open")
			nameRect, okN := tt.Find(longSub)
			if !okVP || !okO {
				t.Fatalf("missing viewport=%v open=%v", okVP, okO)
			}
			assertChatRectInside(t, "Subagent Open", openRect, vp)
			if okN {
				assertChatRectInside(t, "Subagent name", nameRect, vp)
				if chatRectsOverlap(nameRect, openRect) {
					t.Fatalf("Subagent name %+v overlaps Open %+v", nameRect, openRect)
				}
			}
			assertReactiveClean(t, tt)
		})
	}
}

func TestEmptyStateModelSelectorButtonHitTest(t *testing.T) {
	state := NewSessionState("s-empty-hit", "Empty")
	state.ModelsError.Set("Failed to load models")

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: &CallbackActions{}})
	}, 700, 500)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Open model selector"); err != nil {
		t.Fatalf("click Open model selector failed: %v", err)
	}
	tt.Frame()
	if !state.ModelPickerOpen.Peek() {
		t.Fatal("expected ModelPickerOpen=true after clicking Open model selector in empty state")
	}
	assertReactiveClean(t, tt)
}

func TestWorkerDockRosterActivityLineAndJumpStackNoOverlap(t *testing.T) {
	for _, winW := range []float32{1200, 460, 280} {
		t.Run(fmt.Sprintf("W=%.0f", winW), func(t *testing.T) {
			state := NewSessionState(fmt.Sprintf("s-stack-%.0f", winW), "Stack")
			for i := 1; i <= 25; i++ {
				state.AppendRow(NewMessageRow(
					fmt.Sprintf("m-%d", i),
					fmt.Sprintf("t-%d", i),
					RoleAssistant,
					fmt.Sprintf("Message %d with body content to force vertical scrolling", i),
					false,
				))
			}
			state.Busy.Set(true)
			state.ActivityLine.Set("Running verification checks...")
			state.Workers.Set([]WorkerEntry{{ID: "w1", Name: "Worker", Status: "running", Summary: "Working"}})

			tt := ui.NewTester(func() {
				ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
			}, winW, 420)
			defer tt.Close()
			tt.Frame()
			state.RevealRowAnimated("m-1", false)
			tt.Frame()
			tt.Frame()

			actRect, okA := tt.Find("Turn activity")
			pillRect, okP := tt.Find("Worker dock roster")
			jumpRect, okJ := tt.Find("Jump to latest")
			if !okA || !okP || !okJ {
				t.Fatalf("missing act=%v pill=%v jump=%v", okA, okP, okJ)
			}
			if chatRectsOverlap(pillRect, actRect) {
				t.Fatalf("Worker dock roster %+v overlaps Turn activity %+v", pillRect, actRect)
			}
			if chatRectsOverlap(jumpRect, pillRect) {
				t.Fatalf("Jump to latest %+v overlaps Worker dock roster %+v", jumpRect, pillRect)
			}
			if chatRectsOverlap(jumpRect, actRect) {
				t.Fatalf("Jump to latest %+v overlaps Turn activity %+v", jumpRect, actRect)
			}
			assertReactiveClean(t, tt)
		})
	}
}

func TestFindBarReopenRefreshesStaleAndCancelledResults(t *testing.T) {
	t.Run("new-rows-while-closed", func(t *testing.T) {
		state := NewSessionState("s-find-reopen", "Find Reopen")
		state.AppendRow(NewMessageRow("m1", "t1", RoleUser, "initial text", false))

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: &CallbackActions{}})
		}, 700, 500)
		defer tt.Close()
		tt.Frame()

		state.ToggleFind(true)
		state.Find.Query.Set("needle")
		StartTwoPhaseFind(state, nil, "needle", "")
		tt.Frame()
		if got := state.Find.Result.Peek().Total; got != 0 {
			t.Fatalf("expected 0 initial matches, got %d", got)
		}

		state.CloseFind()
		tt.Frame()
		state.AppendRow(NewMessageRow("m2", "t1", RoleAssistant, "arrived needle match", false))
		tt.Frame()

		state.ToggleFind(true)
		tt.Frame()
		if got := state.Find.Result.Peek(); got.Total != 1 || got.Matches[0].MessageID != "m2" {
			t.Fatalf("expected reopened find to refresh matches, got %+v", got)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("cancelled-phase2-recovers-on-reopen", func(t *testing.T) {
		state := NewSessionState("s-find-p2-reopen", "Find P2")
		state.AppendRow(NewMessageRow("m1", "t1", RoleUser, "hello", false))
		gate := make(chan struct{})
		actions := &CallbackActions{
			OnSearchHistory: func(query, _ string) []FindMatch {
				<-gate
				return []FindMatch{{MessageID: "old-1", Occurrence: 0}}
			},
		}

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
		}, 700, 500)
		defer tt.Close()
		tt.Frame()

		state.ToggleFind(true)
		state.Find.Query.Set("archived")
		StartTwoPhaseFind(state, actions, "archived", "")
		state.CloseFind()
		close(gate)
		tt.Frame()
		tt.Advance(20 * time.Millisecond)

		state.ToggleFind(true)
		tt.Frame()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if got := state.Find.Result.Peek(); got.Total == 1 && got.Phase == "complete" {
				break
			}
			tt.Frame()
			time.Sleep(5 * time.Millisecond)
		}
		if got := state.Find.Result.Peek(); got.Total != 1 || got.Phase != "complete" {
			t.Fatalf("expected cancelled Phase 2 find to recover on reopen, got %+v", got)
		}
		assertReactiveClean(t, tt)
	})
}

func TestFindBarNarrowCanvasColumnNoOverflow(t *testing.T) {
	cases := []struct {
		winW  float32
		scale int
	}{
		{560, 130},
		{550, 130},
		{500, 100},
		{460, 130},
		{360, 100},
		{280, 100},
		{280, 130},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("W=%.0f_S=%d", tc.winW, tc.scale), func(t *testing.T) {
			state := NewSessionState(fmt.Sprintf("s-find-narrow-%.0f-%d", tc.winW, tc.scale), "Find Narrow")
			state.FontScale.Set(tc.scale)
			state.CanvasWidth.Set(420)
			state.OpenCanvas("c1", "Preview", `root = Text("Hello")`)
			state.AppendRow(NewMessageRow("m1", "t1", RoleUser, "hello world match one", false))
			state.AppendRow(NewMessageRow("m2", "t1", RoleAssistant, "hello world match two", false))

			tt := ui.NewTester(func() {
				ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: &CallbackActions{}})
			}, tc.winW, 600)
			defer tt.Close()
			tt.Frame()

			state.ToggleFind(true)
			state.Find.Query.Set("missing_query")
			RunTwoPhaseFind(state, nil, "missing_query", "")
			tt.Frame()
			tt.Frame()

			vp, okVP := tt.Find("Chat transcript viewport")
			fb, okFB := tt.Find("Find in chat bar")
			inp, okIn := tt.Find("Find in chat")
			if !okVP || !okFB || !okIn {
				t.Fatalf("missing vp=%v fb=%v inp=%v", okVP, okFB, okIn)
			}
			assertChatRectInside(t, "Find in chat bar", fb, vp)
			assertChatRectInside(t, "Find in chat input", inp, fb)
			if inp.W < 40 {
				t.Fatalf("expected Find in chat input width >= 40px, got %.1f (fb=%+v vp=%+v)", inp.W, fb, vp)
			}

			closeBtn, okClose := tt.Find("Close find bar")
			if !okClose {
				t.Fatalf("missing Close find bar at W=%.0f", tc.winW)
			}
			assertChatRectInside(t, "Close find bar", closeBtn, fb)
			assertChatRectInside(t, "Close find bar in viewport", closeBtn, vp)

			if vp.W >= 160 {
				for _, lbl := range []string{"Previous match", "Next match"} {
					btn, ok := tt.Find(lbl)
					if !ok {
						t.Fatalf("missing button %q at W=%.0f (vp.W=%.0f)", lbl, tc.winW, vp.W)
					}
					assertChatRectInside(t, lbl, btn, fb)
					assertChatRectInside(t, lbl+" in viewport", btn, vp)
				}
			} else {
				for _, lbl := range []string{"Previous match", "Next match"} {
					if _, ok := tt.Find(lbl); ok {
						t.Fatalf("expected %q collapsed at ultra-narrow vp.W=%.0f", lbl, vp.W)
					}
				}
				state.Find.Query.Set("hello")
				RunTwoPhaseFind(state, nil, "hello", "")
				tt.Frame()
				tt.Key(0, ui.KeyEnter)
				tt.Frame()
				if got := state.Find.Result.Peek().ActiveIndex; got != 1 {
					t.Fatalf("expected Enter to step to match 1 at ultra-narrow width, got %d", got)
				}
				tt.Key(ui.Shift, ui.KeyEnter)
				tt.Frame()
				if got := state.Find.Result.Peek().ActiveIndex; got != 0 {
					t.Fatalf("expected Shift+Enter to step back to match 0, got %d", got)
				}
			}
			assertReactiveClean(t, tt)
		})
	}
}

func TestFindBarCtrlFRefocusesWhenAlreadyOpen(t *testing.T) {
	state := NewSessionState("s-ctrlf-refocus", "CtrlF Refocus")
	state.AppendRow(NewMessageRow("m1", "t1", RoleUser, "hello world", false))

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: &CallbackActions{}})
	}, 700, 500)
	defer tt.Close()
	tt.Frame()

	state.ToggleFind(true)
	tt.Frame()
	if err := tt.Click("Native chat view"); err != nil {
		t.Fatalf("click chat view: %v", err)
	}
	tt.Frame()

	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	tt.Type("hello")
	tt.Frame()
	if got := state.Find.Query.Peek(); got != "hello" {
		t.Fatalf("expected Ctrl+F while open to refocus Find input, got Query=%q", got)
	}
	assertReactiveClean(t, tt)
}

func TestWorkerDockRosterResetOnDrainAndNarrowBounds(t *testing.T) {
	t.Run("popover-resets-across-drain-and-refill", func(t *testing.T) {
		state := NewSessionState("s-worker-drain", "Worker Drain")
		state.Workers.Set([]WorkerEntry{{ID: "w1", Name: "Alpha", Status: "running", Summary: "Working"}})

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: &CallbackActions{}})
		}, 700, 500)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Worker dock roster"); err != nil {
			t.Fatalf("click Worker dock roster: %v", err)
		}
		tt.Frame()
		if _, ok := tt.Find("Open worker Alpha"); !ok {
			t.Fatal("expected worker roster popover open")
		}

		state.Workers.Set(nil)
		tt.Frame()
		tt.Frame()
		state.Workers.Set([]WorkerEntry{{ID: "w2", Name: "Beta", Status: "running", Summary: "Fresh"}})
		tt.Frame()
		tt.Frame()
		if rect, ok := tt.Find("Open worker Beta"); ok {
			t.Fatalf("expected worker popover closed after drain and refill, got %+v", rect)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("pill-stays-inside-narrow-canvas-column", func(t *testing.T) {
		for _, tc := range []struct {
			winW  float32
			scale int
		}{
			{460, 130},
			{360, 100},
			{280, 130},
		} {
			state := NewSessionState(fmt.Sprintf("s-worker-narrow-%.0f-%d", tc.winW, tc.scale), "Worker Narrow")
			state.FontScale.Set(tc.scale)
			state.OpenCanvas("c1", "Doc", `root = Text("hi")`)
			state.Workers.Set([]WorkerEntry{
				{ID: "w1", Name: "Worker 1", Status: "needs-you", NeedsAttention: true},
				{ID: "w2", Name: "Worker 2", Status: "running"},
				{ID: "w3", Name: "Worker 3", Status: "running"},
			})

			tt := ui.NewTester(func() {
				ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
			}, tc.winW, 460)
			tt.Frame()
			tt.Frame()

			vp, okVP := tt.Find("Chat transcript viewport")
			pill, okP := tt.Find("Worker dock roster")
			if !okVP || !okP {
				tt.Close()
				t.Fatalf("W=%.0f S=%d missing vp=%v pill=%v", tc.winW, tc.scale, okVP, okP)
			}
			assertChatRectInside(t, fmt.Sprintf("Worker pill W=%.0f S=%d", tc.winW, tc.scale), pill, vp)
			assertReactiveClean(t, tt)
			tt.Close()
		}
	})

	t.Run("dismiss-hides-completed-keeps-running-until-done", func(t *testing.T) {
		state := NewSessionState("s-worker-dismiss", "Worker Dismiss")
		state.Workers.Set([]WorkerEntry{
			{ID: "w-done-1", Name: "Auditor 1", Status: "done", Summary: "Finished"},
			{ID: "w-done-2", Name: "Auditor 2", Status: "done", Summary: "Finished"},
			{ID: "w-run", Name: "Active", Status: "running", Summary: "Working"},
		})

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: &CallbackActions{}})
		}, 700, 500)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Worker dock roster"); err != nil {
			t.Fatalf("click Worker dock roster: %v", err)
		}
		tt.Frame()
		if _, ok := tt.Find("Open worker Auditor 1"); !ok {
			t.Fatal("expected Auditor 1 visible before dismiss")
		}

		state.DismissWorkerDock()
		tt.Frame()
		tt.Frame()
		if state.WorkerRosterOpen.Peek() {
			t.Fatal("expected WorkerRosterOpen closed after DismissWorkerDock")
		}
		if got := DockWorkers(state.Workers.Peek()); len(got) != 1 || got[0].ID != "w-run" {
			t.Fatalf("expected only running worker in dock after dismiss, got %+v", got)
		}
		if _, ok := tt.Find("Worker dock roster"); !ok {
			t.Fatal("expected dock pill still visible while w-run is running")
		}

		next := append([]WorkerEntry(nil), state.Workers.Peek()...)
		next[2].Status = "done"
		state.Workers.Set(next)
		tt.Frame()
		tt.Frame()
		if _, ok := tt.Find("Worker dock roster"); ok {
			t.Fatal("expected dock pill hidden once dismissed running worker finishes")
		}
		if len(state.Workers.Peek()) != 3 {
			t.Fatalf("expected session Workers preserved for inspection, got %d", len(state.Workers.Peek()))
		}
		assertReactiveClean(t, tt)
	})
}

func TestSubagentPanelReopenScrollsToBottom(t *testing.T) {
	parent := NewSessionState("s-sub-reopen", "Parent")
	sub := NewSessionState("sub-1", "Researcher")
	for i := 1; i <= 18; i++ {
		sub.AppendRow(NewMessageRow(
			fmt.Sprintf("sub-m-%d", i),
			fmt.Sprintf("t-%d", i),
			RoleAssistant,
			fmt.Sprintf("Subagent detailed finding paragraph %d with enough text to overflow the sidebar.", i),
			false,
		))
	}
	sub.AppendRow(NewMessageRow("sub-last", "t-last", RoleAssistant, "SUBAGENT_TAIL_MARKER", false))
	parent.Workers.Set([]WorkerEntry{{
		ID:         "w-sub-1",
		Name:       "Researcher",
		Status:     "done",
		Summary:    "Completed audit",
		Transcript: sub,
	}})

	tt := ui.NewTester(func() {
		RenderSubagentPanel(SubagentPanelProps{
			Tokens: testChatTokens(),
			State:  parent,
		})
	}, 420, 360)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Inspect subagent Researcher"); err != nil {
		t.Fatalf("open subagent: %v", err)
	}
	tt.Frame()
	tt.Frame()
	maxY := sub.Scroll.MaxY()
	if maxY <= 80 {
		t.Fatalf("expected scrollable subagent transcript, got maxY=%.1f", maxY)
	}
	if y := sub.Scroll.Y(); y < maxY-2 {
		t.Fatalf("expected initial subagent open at bottom: y=%.1f maxY=%.1f", y, maxY)
	}

	tt.Scroll(ui.Point{X: 200, Y: 200}, 0, -300)
	tt.Frame()
	tt.Frame()
	if sub.FollowingEnd.Peek() {
		t.Fatalf("expected scrolling up to pause subagent FollowingEnd")
	}

	if err := tt.Click("Back to subagents"); err != nil {
		t.Fatalf("back to subagents: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Inspect subagent Researcher"); err != nil {
		t.Fatalf("reopen subagent: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if y := sub.Scroll.Y(); y < sub.Scroll.MaxY()-2 {
		t.Fatalf("expected reopened subagent to sync back to bottom: y=%.1f maxY=%.1f", y, sub.Scroll.MaxY())
	}
	if !tt.HasText("SUBAGENT_TAIL_MARKER") {
		t.Fatalf("expected tail marker visible after reopen, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestMessageRailAltDownFocusAndHoverNoFocusSteal(t *testing.T) {
	t.Run("alt-down-focuses-filter-and-escape-dismisses", func(t *testing.T) {
		state := NewSessionState("s-rail-alt-focus", "Rail Alt")
		for i := 1; i <= 5; i++ {
			state.AppendRow(NewMessageRow(
				fmt.Sprintf("u-%d", i),
				fmt.Sprintf("t-%d", i),
				RoleUser,
				fmt.Sprintf("Topic %d alpha", i),
				false,
			))
		}

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 600)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Native chat view"); err != nil {
			t.Fatalf("click chat view: %v", err)
		}
		tt.Key(ui.Alt, ui.KeyDown)
		tt.Frame()
		if _, ok := tt.Find("Rail jump list"); !ok {
			t.Fatal("expected Rail jump list open after Alt+Down")
		}

		tt.Type("Topic 4")
		tt.Frame()
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if _, ok := tt.Find("Rail jump list"); !ok {
			t.Fatal("expected first Escape to clear filter query without closing dialog")
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if rect, ok := tt.Find("Rail jump list"); ok {
			t.Fatalf("expected second Escape to close Rail jump list, got %+v", rect)
		}

		tt.Key(ui.Alt, ui.KeyDown)
		tt.Frame()
		state.ActiveOutlineID.Set("")
		tt.Key(0, ui.KeyUp)
		tt.Frame()
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if got := state.ActiveOutlineID.Peek(); got != "u-4" {
			t.Fatalf("expected Up+Enter from active u-5 after Alt+Down to jump to u-4, got %q", got)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("hover-open-does-not-steal-focus", func(t *testing.T) {
		state := NewSessionState("s-rail-hover-nofocus", "Rail Hover")
		for i := 1; i <= 15; i++ {
			state.AppendRow(NewMessageRow(
				fmt.Sprintf("u-%d", i),
				fmt.Sprintf("t-%d", i),
				RoleUser,
				fmt.Sprintf("Prompt %d", i),
				false,
			))
		}

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: &CallbackActions{}})
		}, 760, 600)
		defer tt.Close()
		tt.Frame()

		state.ToggleFind(true)
		tt.Frame()
		rail, ok := tt.Find("Message rail")
		if !ok {
			t.Fatal("missing Message rail")
		}
		tt.MoveTo(ui.Point{X: rail.X + rail.W/2, Y: rail.Y + rail.H/2})
		tt.Frame()
		if _, ok := tt.Find("Rail jump list"); !ok {
			t.Fatal("expected Rail jump list open on hover")
		}
		tt.Type("kept")
		tt.Frame()
		if got := state.Find.Query.Peek(); got != "kept" {
			t.Fatalf("expected hover-opened jump list not to steal focus from Find input, got Query=%q", got)
		}
		assertReactiveClean(t, tt)
	})
}

func TestMessageRailOverlaysClearAcrossShowRailHideAndShow(t *testing.T) {
	state := NewSessionState("s-rail-clear", "Rail Clear")
	for i := 1; i <= 4; i++ {
		state.AppendRow(NewMessageRow(
			fmt.Sprintf("u-%d", i),
			fmt.Sprintf("t-%d", i),
			RoleUser,
			fmt.Sprintf("Prompt %d", i),
			false,
		))
	}
	state.CanvasWidth.Set(420)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 700, 600)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Native chat view"); err != nil {
		t.Fatalf("focus chat view: %v", err)
	}
	tt.Key(ui.Alt, ui.KeyDown)
	tt.Frame()
	if _, ok := tt.Find("Rail jump list"); !ok {
		t.Fatal("expected Rail jump list open after Alt+Down")
	}

	state.OpenCanvas("c1", "Doc", `root = Text("hi")`)
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Rail jump list"); ok {
		t.Fatal("expected Rail jump list hidden while rail is hidden")
	}

	state.CloseCanvas()
	tt.Frame()
	tt.Frame()
	if rect, ok := tt.Find("Rail jump list"); ok {
		t.Fatalf("expected Rail jump list to stay closed after rail remounts, got %+v", rect)
	}
	assertReactiveClean(t, tt)
}

func TestModalOverlayKeyboardIsolationAndEscapeDismissal(t *testing.T) {
	newState := func(id string) *SessionState {
		state := NewSessionState(id, "Modal Keys")
		for i := 1; i <= 4; i++ {
			state.AppendRow(NewMessageRow(
				fmt.Sprintf("u-%d", i),
				fmt.Sprintf("t-%d", i),
				RoleUser,
				fmt.Sprintf("Prompt %d", i),
				false,
			))
		}
		state.Workers.Set([]WorkerEntry{
			{ID: "w1", Name: "Worker 1", Status: "running", Summary: "Working"},
		})
		return state
	}

	t.Run("subagent-and-lightbox-escape-stack", func(t *testing.T) {
		state := newState("s-modal-esc")
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 560)
		defer tt.Close()
		tt.Frame()

		state.OpenSubagent("w1")
		tt.Frame()
		state.OpenLightbox(&LightboxImage{Title: "shot.png", Path: "D:\\dev\\shot.png"})
		tt.Frame()

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if state.Lightbox.Peek() != nil {
			t.Fatal("expected first Escape to close Lightbox")
		}
		if got := state.ActiveSubagentID.Peek(); got != "w1" {
			t.Fatalf("expected SubagentSheet still open after first Escape, got %q", got)
		}

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if got := state.ActiveSubagentID.Peek(); got != "" {
			t.Fatalf("expected second Escape to close SubagentSheet, got %q", got)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("subagent-sheet-blocks-find-and-rail", func(t *testing.T) {
		state := newState("s-subagent-keys")
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 560)
		defer tt.Close()
		tt.Frame()

		state.OpenSubagent("w1")
		tt.Frame()

		tt.Key(ui.Cmd, ui.KeyF)
		tt.Frame()
		tt.Type("abc")
		tt.Frame()
		if state.Find.Open.Peek() || state.Find.Query.Peek() != "" {
			t.Fatalf("expected Ctrl+F blocked under SubagentSheet, open=%v query=%q",
				state.Find.Open.Peek(), state.Find.Query.Peek())
		}

		tt.Key(ui.Alt, ui.KeyDown)
		tt.Frame()
		if _, ok := tt.Find("Rail jump list"); ok {
			t.Fatal("expected Alt+Down blocked under SubagentSheet")
		}

		tt.Key(ui.Ctrl, ui.KeyEqual)
		tt.Frame()
		if got := state.FontScale.Peek(); got != 105 {
			t.Fatalf("expected Ctrl+= still allowed under SubagentSheet, got FontScale=%d", got)
		}

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if got := state.ActiveSubagentID.Peek(); got != "" {
			t.Fatalf("expected Escape to dismiss SubagentSheet, got %q", got)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("lightbox-blocks-find-rail-and-font-scale", func(t *testing.T) {
		state := newState("s-lightbox-keys")
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 560)
		defer tt.Close()
		tt.Frame()

		state.OpenLightboxGallery([]LightboxImage{
			{Title: "a.png", Path: "D:\\dev\\a.png"},
			{Title: "b.png", Path: "D:\\dev\\b.png"},
		}, 0)
		tt.Frame()

		tt.Key(ui.Cmd, ui.KeyF)
		tt.Frame()
		if state.Find.Open.Peek() {
			t.Fatal("expected Ctrl+F blocked while Lightbox is open")
		}
		tt.Key(ui.Alt, ui.KeyDown)
		tt.Frame()
		if _, ok := tt.Find("Rail jump list"); ok {
			t.Fatal("expected Alt+Down blocked while Lightbox is open")
		}
		tt.Key(0, ui.KeyRight)
		tt.Frame()
		if got := state.LightboxIndex.Peek(); got != 1 {
			t.Fatalf("expected Right arrow to advance gallery while Lightbox keeps focus, got %d", got)
		}

		if err := tt.Focus("Native chat view"); err != nil {
			t.Fatalf("focus chat view: %v", err)
		}
		tt.Key(ui.Ctrl, ui.KeyEqual)
		tt.Key(ui.Ctrl, ui.KeyMinus)
		tt.Key(ui.Ctrl, ui.Key0)
		tt.Frame()
		if got := state.FontScale.Peek(); got != DefaultFontScale {
			t.Fatalf("expected Ctrl+/-/0 blocked on root while Lightbox is open, got FontScale=%d", got)
		}

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if state.Lightbox.Peek() != nil {
			t.Fatal("expected Escape on root to close Lightbox")
		}
		assertReactiveClean(t, tt)
	})
}

func TestWorkerRosterAndSubagentSwitcherPopoversScrollBounded(t *testing.T) {
	makeWorkers := func(n int) []WorkerEntry {
		ws := make([]WorkerEntry, 0, n)
		for i := 1; i <= n; i++ {
			ws = append(ws, WorkerEntry{
				ID:      fmt.Sprintf("w%d", i),
				Name:    fmt.Sprintf("Worker %d", i),
				Status:  "running",
				Summary: fmt.Sprintf("Task %d", i),
			})
		}
		return ws
	}

	t.Run("worker-dock-roster-scroll-bounded", func(t *testing.T) {
		state := NewSessionState("s-roster-scroll", "Roster Scroll")
		state.Workers.Set(makeWorkers(20))

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 700, 460)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Worker dock roster"); err != nil {
			t.Fatalf("click Worker dock roster: %v", err)
		}
		tt.Frame()
		tt.Advance(250 * time.Millisecond)

		stopAllBefore, okStop := tt.Find("Stop all workers")
		w1Before, okW1 := tt.Find("Open worker Worker 1")
		if !okStop || !okW1 {
			t.Fatalf("missing popover rows: stopAll=%v w1=%v", okStop, okW1)
		}
		if stopAllBefore.Y < 0 || w1Before.Y < stopAllBefore.Y {
			t.Fatalf("unexpected initial header/row order: stopAll=%+v w1=%+v", stopAllBefore, w1Before)
		}

		scrollPt := ui.Point{X: w1Before.X + 20, Y: w1Before.Y + 20}
		for range 12 {
			tt.Wheel(scrollPt, 0, 120, true, 0)
			tt.Frame()
		}

		stopAllAfter, _ := tt.Find("Stop all workers")
		if math.Abs(float64(stopAllAfter.Y-stopAllBefore.Y)) > 1 {
			t.Fatalf("expected Stop all header pinned while scrolling, Y %.1f->%.1f",
				stopAllBefore.Y, stopAllAfter.Y)
		}
		w20After, okW20 := tt.Find("Open worker Worker 20")
		if !okW20 || w20After.Y+w20After.H > 460 || w20After.Y < stopAllAfter.Y {
			t.Fatalf("expected Worker 20 scrolled into bounded viewport <=460, got ok=%v rect=%+v header=%+v",
				okW20, w20After, stopAllAfter)
		}
		if err := tt.Click("Open worker Worker 20"); err != nil {
			t.Fatalf("click scrolled Worker 20: %v", err)
		}
		tt.Frame()
		if got := state.ActiveSubagentID.Peek(); got != "w20" {
			t.Fatalf("expected clicking scrolled Worker 20 to open w20, got %q", got)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("subagent-sheet-switcher-scroll-bounded", func(t *testing.T) {
		state := NewSessionState("s-switcher-scroll", "Switcher Scroll")
		state.Workers.Set(makeWorkers(20))
		state.OpenSubagent("w1")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 700, 460)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Switch subagent"); err != nil {
			t.Fatalf("click Switch subagent: %v", err)
		}
		tt.Frame()
		tt.Advance(250 * time.Millisecond)

		mainBefore, okMain := tt.Find("Main agent")
		w1Before, okW1 := tt.Find("Worker 1")
		if !okMain || !okW1 {
			t.Fatalf("missing switcher items: main=%v w1=%v", okMain, okW1)
		}

		scrollPt := ui.Point{X: w1Before.X + 20, Y: w1Before.Y + 20}
		for range 12 {
			tt.Wheel(scrollPt, 0, 120, true, 0)
			tt.Frame()
		}

		mainAfter, _ := tt.Find("Main agent")
		if math.Abs(float64(mainAfter.Y-mainBefore.Y)) > 1 {
			t.Fatalf("expected Main agent header pinned while scrolling, Y %.1f->%.1f",
				mainBefore.Y, mainAfter.Y)
		}
		w20After, okW20 := tt.Find("Worker 20")
		if !okW20 || w20After.Y+w20After.H > 460 || w20After.Y < mainAfter.Y {
			t.Fatalf("expected Worker 20 scrolled into bounded viewport <=460, got ok=%v rect=%+v header=%+v",
				okW20, w20After, mainAfter)
		}
		if err := tt.Click("Worker 20"); err != nil {
			t.Fatalf("click scrolled Worker 20 in switcher: %v", err)
		}
		tt.Frame()
		if got := state.ActiveSubagentID.Peek(); got != "w20" {
			t.Fatalf("expected clicking scrolled Worker 20 to switch to w20, got %q", got)
		}
		assertReactiveClean(t, tt)
	})
}

func TestOverlayEscapeLayeringAndFocusPreservation(t *testing.T) {
	t.Run("subagent-switcher-escape-closes-popover-before-sheet", func(t *testing.T) {
		state := NewSessionState("s-switcher-esc", "Switcher Esc")
		state.Workers.Set([]WorkerEntry{
			{ID: "w1", Name: "Worker 1", Status: "running", Summary: "Task 1"},
			{ID: "w2", Name: "Worker 2", Status: "running", Summary: "Task 2"},
		})
		state.OpenSubagent("w1")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 560)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Switch subagent"); err != nil {
			t.Fatalf("click Switch subagent: %v", err)
		}
		tt.Frame()
		if !state.SubagentSwitcherOpen.Peek() {
			t.Fatal("expected SubagentSwitcherOpen true after clicking trigger")
		}

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if state.SubagentSwitcherOpen.Peek() {
			t.Fatal("expected first Escape to close switcher popover")
		}
		if got := state.ActiveSubagentID.Peek(); got != "w1" {
			t.Fatalf("expected SubagentSheet to remain open after closing switcher, got %q", got)
		}

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if got := state.ActiveSubagentID.Peek(); got != "" {
			t.Fatalf("expected second Escape to close SubagentSheet, got %q", got)
		}

		state.OpenSubagent("w1")
		tt.Frame()
		if err := tt.Click("Switch subagent"); err != nil {
			t.Fatalf("reopen Switch subagent: %v", err)
		}
		tt.Frame()
		if err := tt.Focus("Native chat view"); err != nil {
			t.Fatalf("focus root: %v", err)
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if state.SubagentSwitcherOpen.Peek() || state.ActiveSubagentID.Peek() != "w1" {
			t.Fatalf("expected root Escape to close switcher only, open=%v sub=%q",
				state.SubagentSwitcherOpen.Peek(), state.ActiveSubagentID.Peek())
		}
		assertReactiveClean(t, tt)
	})

	t.Run("worker-dock-roster-escape-closes-before-stop-and-find", func(t *testing.T) {
		state := NewSessionState("s-roster-esc", "Roster Esc")
		state.Busy.Set(true)
		state.Workers.Set([]WorkerEntry{
			{ID: "w1", Name: "Worker 1", Status: "running", Summary: "Working"},
		})
		stopCalls := 0
		actions := &CallbackActions{
			OnStop: func() { stopCalls++ },
		}

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
		}, 760, 560)
		defer tt.Close()
		tt.Frame()

		if err := tt.Focus("Message input"); err != nil {
			t.Fatalf("focus composer: %v", err)
		}
		if err := tt.Click("Worker dock roster"); err != nil {
			t.Fatalf("click Worker dock roster: %v", err)
		}
		tt.Frame()
		if !state.WorkerRosterOpen.Peek() {
			t.Fatal("expected WorkerRosterOpen true")
		}

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if state.WorkerRosterOpen.Peek() {
			t.Fatal("expected Escape from composer to close WorkerRosterOpen")
		}
		if stopCalls != 0 {
			t.Fatalf("expected Escape closing roster not to abort running turn, stopCalls=%d", stopCalls)
		}

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if stopCalls != 1 {
			t.Fatalf("expected second Escape from composer to stop turn, stopCalls=%d", stopCalls)
		}

		state.Busy.Set(false)
		state.ToggleFind(true)
		tt.Frame()
		if err := tt.Click("Worker dock roster"); err != nil {
			t.Fatalf("click Worker dock roster over Find: %v", err)
		}
		tt.Frame()
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if state.WorkerRosterOpen.Peek() {
			t.Fatal("expected Escape with Find focused to close WorkerRosterOpen first")
		}
		if !state.Find.Open.Peek() {
			t.Fatal("expected Find bar to remain open when Escape closes WorkerRosterOpen")
		}

		if err := tt.Focus("Native chat view"); err != nil {
			t.Fatalf("focus root with Find open: %v", err)
		}
		if err := tt.Click("Worker dock roster"); err != nil {
			t.Fatalf("click Worker dock roster from root over Find: %v", err)
		}
		tt.Frame()
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if state.WorkerRosterOpen.Peek() || !state.Find.Open.Peek() {
			t.Fatalf("expected root Escape to close roster before Find, roster=%v find=%v",
				state.WorkerRosterOpen.Peek(), state.Find.Open.Peek())
		}
		assertReactiveClean(t, tt)
	})

	t.Run("subagent-banner-switch-and-prompt-clear-preserve-escape", func(t *testing.T) {
		state := NewSessionState("s-sub-focus", "Subagent Focus")
		state.Workers.Set([]WorkerEntry{
			{ID: "w1", Name: "Worker 1", Status: "running", Summary: "Task 1"},
			{ID: "w2", Name: "Worker 2", Status: "needs-you", NeedsAttention: true, Summary: "Needs input"},
		})
		state.OpenSubagent("w1")

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 560)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Show Worker 2"); err != nil {
			t.Fatalf("click Show Worker 2: %v", err)
		}
		tt.Frame()
		if got := state.ActiveSubagentID.Peek(); got != "w2" {
			t.Fatalf("expected switched to w2, got %q", got)
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if got := state.ActiveSubagentID.Peek(); got != "" {
			t.Fatalf("expected Escape to close SubagentSheet after banner switch, got %q", got)
		}

		state.ActivePrompt.Set(&PromptRequest{
			ID:         "p-sub-1",
			Kind:       "approval",
			SubagentID: "w2",
			Title:      "Run command",
			Summary:    "echo hi",
		})
		state.OpenSubagent("w2")
		tt.Frame()
		tt.Advance(250 * time.Millisecond)

		if err := tt.Click("Allow once"); err != nil {
			t.Fatalf("click Allow once on subagent prompt: %v", err)
		}
		tt.Frame()
		if state.ActivePrompt.Peek() != nil {
			t.Fatal("expected subagent ActivePrompt cleared")
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if got := state.ActiveSubagentID.Peek(); got != "" {
			t.Fatalf("expected Escape to close SubagentSheet after prompt resolution, got %q", got)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("find-escape-restores-root-hotkeys", func(t *testing.T) {
		state := NewSessionState("s-find-focus", "Find Focus")
		state.AppendRow(NewMessageRow("m1", "t1", RoleUser, "hello world", false))

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 560)
		defer tt.Close()
		tt.Frame()

		if err := tt.Focus("Native chat view"); err != nil {
			t.Fatalf("focus root: %v", err)
		}
		tt.Key(ui.Cmd, ui.KeyF)
		tt.Frame()
		if !state.Find.Open.Peek() {
			t.Fatal("expected Ctrl+F to open Find")
		}

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if state.Find.Open.Peek() {
			t.Fatal("expected Escape to close Find")
		}

		tt.Key(ui.Cmd, ui.KeyF)
		tt.Frame()
		if !state.Find.Open.Peek() {
			t.Fatal("expected second Ctrl+F to reopen Find without clicking pane")
		}

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		tt.Key(ui.Ctrl, ui.KeyEqual)
		tt.Frame()
		if got := state.FontScale.Peek(); got != DefaultFontScale+5 {
			t.Fatalf("expected Ctrl+= to work after Find closes, got FontScale=%d", got)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("lightbox-next-image-on-last-slide-preserves-escape", func(t *testing.T) {
		state := NewSessionState("s-lb-focus", "Lightbox Focus")
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 560)
		defer tt.Close()
		tt.Frame()

		state.OpenLightboxGallery([]LightboxImage{
			{Title: "first.png", Path: "D:\\dev\\first.png"},
			{Title: "second.png", Path: "D:\\dev\\second.png"},
		}, 0)
		tt.Frame()

		if err := tt.Click("Next image"); err != nil {
			t.Fatalf("click Next image: %v", err)
		}
		tt.Frame()
		if got := state.LightboxIndex.Peek(); got != 1 {
			t.Fatalf("expected LightboxIndex=1 after clicking Next image, got %d", got)
		}

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if state.Lightbox.Peek() != nil {
			t.Fatal("expected Escape to close Lightbox after Next image becomes disabled")
		}

		state.OpenLightboxGallery([]LightboxImage{
			{Title: "first.png", Path: "D:\\dev\\first.png"},
			{Title: "second.png", Path: "D:\\dev\\second.png"},
		}, 0)
		tt.Frame()
		if err := tt.Focus("Next image"); err != nil {
			t.Fatalf("focus Next image: %v", err)
		}
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if got := state.LightboxIndex.Peek(); got != 1 {
			t.Fatalf("expected Enter on focused Next image to advance to 1, got %d", got)
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if state.Lightbox.Peek() != nil {
			t.Fatal("expected Escape to close Lightbox after keyboard Next image disables button")
		}
		assertReactiveClean(t, tt)
	})
}

func auditDockTokens() kit.Tokens {
	return kit.ResolveTokens(kit.Tokens{
		Palette: theme.Light().Palette(),
		Locale:  i18n.LocaleEN,
	})
}

func TestAudit25_QuestionWizardFreeTextPreservesFocusOnOptionChange(t *testing.T) {
	state := NewSessionState("s-q-audit", "Question")
	state.ActivePrompt.Set(&PromptRequest{
		ID:    "q-1",
		Kind:  "question",
		Title: "Pick strategy",
		Questions: []PromptQuestion{{
			ID:       "step1",
			Prompt:   "Choose strategy",
			FreeText: true,
			Options: []PromptOption{
				{ID: "opt1", Label: "Fast"},
				{ID: "opt2", Label: "Safe"},
			},
		}},
	})

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Option 1 Fast"); err != nil {
		t.Fatalf("click Option 1: %v", err)
	}
	tt.Frame()
	if err := tt.Focus("Custom answer"); err != nil {
		t.Fatalf("focus Custom answer: %v", err)
	}
	tt.Frame()
	tt.Type("h")
	tt.Frame()
	if !tt.Focused("Custom answer") {
		t.Fatal("Custom answer lost focus on first keystroke")
	}
	tt.Type("ello")
	tt.Frame()
	cs := state.PromptCardStateFor(state.ActivePrompt.Peek())
	if got := cs.CustomAnswers["step1"].Peek(); got != "hello" {
		t.Fatalf("CustomAnswers[step1] = %q, want hello", got)
	}
	if len(cs.Selected["step1"]) != 0 {
		t.Fatalf("single-select option should clear on custom text, got %v", cs.Selected["step1"])
	}
}

func TestAudit26_WorkerPopoverPreservesHoverOnLiveTick(t *testing.T) {
	state := NewSessionState("s-workers-audit", "Workers")
	state.Workers.Set([]WorkerEntry{
		{ID: "w1", Name: "Alpha", Status: "running", Summary: "step 1"},
		{ID: "w2", Name: "Beta", Status: "running", Summary: "step 1"},
	})
	var stopped string
	actions := &CallbackActions{
		OnStopWorker: func(id string) { stopped = id },
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Worker dock roster"); err != nil {
		t.Fatalf("click Worker dock roster: %v", err)
	}
	tt.Frame()
	if err := tt.Hover("Open worker Alpha"); err != nil {
		t.Fatalf("hover Alpha: %v", err)
	}
	tt.Frame()

	state.Workers.Set([]WorkerEntry{
		{ID: "w1", Name: "Alpha", Status: "running", Summary: "step 2"},
		{ID: "w2", Name: "Beta", Status: "running", Summary: "step 2"},
	})
	tt.Frame()
	if err := tt.Click("Stop worker w1"); err != nil {
		t.Fatalf("click Stop worker w1 after live tick: %v", err)
	}
	tt.Frame()
	if stopped != "w1" {
		t.Fatalf("stopped worker = %q, want w1", stopped)
	}
}

func TestAudit41_ModelPickerKeyboardAndSingleCheckmarkAndEffortSlider(t *testing.T) {
	state := NewSessionState("s-mp-audit", "Models")
	state.AgentID.Set("codex")
	state.ModelsAgent.Set("codex")
	state.ModelID.Set("gpt-5.4")
	state.ModelLabel.Set("GPT-5.4")
	state.Effort.Set("medium")
	state.Models.Set([]ModelChoice{
		{AgentID: "codex", ModelID: "gpt-5.4", ModelLabel: "GPT-5.4", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
		{AgentID: "codex", ModelID: "gpt-5.4-mini", ModelLabel: "GPT-5.4 Mini", Efforts: []string{"low", "high"}, DefaultEffort: "low"},
	})
	state.Draft.Set("unfinished draft")

	sent := false
	var pickedModel, pickedEffort string
	actions := &CallbackActions{
		OnSend: func(SendPayload) { sent = true },
		OnSetModel: func(_, modelID, effort string, _ bool) {
			pickedModel = modelID
			pickedEffort = effort
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus Message input: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector: %v", err)
	}
	tt.Frame()

	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if sent {
		t.Fatal("Enter while Model Picker open submitted composer draft")
	}
	if pickedModel != "gpt-5.4-mini" {
		t.Fatalf("pickedModel = %q, want gpt-5.4-mini", pickedModel)
	}
	if state.ModelPickerOpen.Peek() {
		t.Fatal("expected Model Picker closed after Enter selection")
	}

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("reopen Model selector: %v", err)
	}
	tt.Frame()
	if err := tt.Focus("Reasoning effort"); err != nil {
		t.Fatalf("effort slider must be keyboard focusable: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if pickedEffort != "high" {
		t.Fatalf("effort after Right arrow = %q, want high", pickedEffort)
	}
}

func TestAudit42_PickerClosesOnCaretMoveAndRejectsStaleClick(t *testing.T) {
	state := NewSessionState("s-picker-audit", "Picker")
	actions := &CallbackActions{
		OnQueryPicker: func(mode PickerMode, _ string) []PickerItem {
			if mode == PickerAt {
				return []PickerItem{{ID: "f1", Kind: "file", Label: "main.go", Detail: "File", InsertText: "@main.go"}}
			}
			return nil
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus: %v", err)
	}
	tt.Type(" hello world")
	tt.Frame()
	for i := 0; i < 12; i++ {
		tt.Key(0, ui.KeyLeft)
	}
	tt.Type("@ma")
	tt.Frame()
	if !state.Picker.Open.Peek() {
		t.Fatal("expected @ picker open")
	}
	for i := 0; i < 12; i++ {
		tt.Key(0, ui.KeyRight)
	}
	tt.Frame()
	if state.Picker.Open.Peek() {
		t.Fatal("expected @ picker to close after caret moved away from trigger")
	}
	if !strings.Contains(state.Draft.String(), "hello world") {
		t.Fatalf("draft text corrupted: %q", state.Draft.String())
	}
}

func TestAudit43_StaleActiveSubagentIDClearsAndRevealsPrompt(t *testing.T) {
	state := NewSessionState("s-sub-audit", "Subagent")
	state.Workers.Set([]WorkerEntry{{ID: "w-1", Name: "Worker 1", Status: "running"}})
	state.OpenSubagent("w-1")

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	state.Workers.Set(nil)
	state.ActivePrompt.Set(&PromptRequest{
		ID:    "appr-1",
		Kind:  "approval",
		Title: "Approve command",
	})
	tt.Frame()

	if state.ActiveSubagentID.Peek() != "" {
		t.Fatalf("stale ActiveSubagentID = %q, want empty", state.ActiveSubagentID.Peek())
	}
	if !tt.HasText("Approve command") {
		t.Fatal("main-agent approval card remained hidden after worker disappeared")
	}
}

func TestAudit44_ComposerTrayPreservesPlanCollapseAndQueueInlineEdit(t *testing.T) {
	state := NewSessionState("s-tray-audit", "Tray")
	state.Busy.Set(true)
	state.PlanSteps.Set([]PlanStep{{Title: "Step 1", Status: "in_progress"}})
	state.Queue.Set([]QueuedMessage{{ID: "qm-1", Text: "initial"}})

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Plan progress"); err != nil {
		t.Fatalf("click Plan progress: %v", err)
	}
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	planBefore, okBefore := tt.Find("Step 1")
	if !okBefore || planBefore.H <= 0 {
		t.Fatalf("expected expanded Step 1 visible, ok=%v rect=%+v", okBefore, planBefore)
	}

	if err := tt.Hover("initial"); err != nil {
		t.Fatalf("hover queued row: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Edit queued qm-1"); err != nil {
		t.Fatalf("click edit queued: %v", err)
	}
	tt.Frame()
	if err := tt.Focus("Edit queued message"); err != nil {
		t.Fatalf("focus inline edit: %v", err)
	}
	tt.Frame()
	for i := 0; i < 4; i++ {
		tt.Key(0, ui.KeyLeft)
	}
	tt.Type("X")
	tt.Frame()

	state.PlanSteps.Set([]PlanStep{
		{Title: "Step 1", Status: "done"},
		{Title: "Step 2", Status: "in_progress"},
	})
	state.Busy.Set(false)
	tt.Frame()
	planAfter, okAfter := tt.Find("Step 1")
	tt.Type("Y")
	tt.Frame()
	if err := tt.Click("Save queued edit"); err != nil {
		t.Fatalf("save queued edit: %v", err)
	}
	tt.Frame()
	if !okAfter || planAfter.H < planBefore.H*0.5 {
		t.Fatalf("Plan CollapseMotion replayed on PlanSteps update: before=%+v after=%+v", planBefore, planAfter)
	}
	if got := state.Queue.Peek()[0].Text; got != "iniXYtial" {
		t.Fatalf("inline edit caret lost across tray updates: got %q, want iniXYtial", got)
	}
}

func TestAuditC2_ApprovalEmptyDeclineEnterIMEAndQuestionStepReset(t *testing.T) {
	state := NewSessionState("s-c2-appr", "Approval")
	state.ActivePrompt.Set(&PromptRequest{
		ID:             "p-safe",
		Kind:           "approval",
		Title:          "Run command",
		CommandPreview: "rm -rf /tmp/demo",
	})
	resolved := false
	var got PromptResolution
	actions := &CallbackActions{
		OnResolvePrompt: func(res PromptResolution) {
			resolved = true
			got = res
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("Decline feedback"); err != nil {
		t.Fatalf("focus Decline feedback: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if resolved {
		t.Fatalf("Enter in empty Decline feedback box must not resolve prompt, got %+v", got)
	}
	tt.Compose("ね", 1)
	tt.Key(0, ui.KeyEscape)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if resolved || state.PromptCardStateFor(state.ActivePrompt.Peek()).Collapsed.Peek() {
		t.Fatalf("IME composing keys bubbled out of Decline feedback box: resolved=%v collapsed=%v",
			resolved, state.PromptCardStateFor(state.ActivePrompt.Peek()).Collapsed.Peek())
	}

	qReq := &PromptRequest{
		ID:   "q-c2",
		Kind: "question",
		Questions: []PromptQuestion{
			{ID: "q1", Prompt: "Step 1", FreeText: true, Options: []PromptOption{{ID: "a1", Label: "A1"}}},
			{ID: "q2", Prompt: "Step 2", Options: []PromptOption{{ID: "b1", Label: "B1"}, {ID: "b2", Label: "B2"}}},
		},
	}
	state.ActivePrompt.Set(qReq)
	tt.Frame()

	if err := tt.Focus("Custom answer"); err != nil {
		t.Fatalf("focus Custom answer: %v", err)
	}
	tt.Frame()
	tt.Compose("か", 1)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	cs := state.PromptCardStateFor(qReq)
	if cs.StepIndex.Peek() != 0 {
		t.Fatalf("IME Enter in FreeText prematurely stepped to %d", cs.StepIndex.Peek())
	}
	tt.Type("custom")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if cs.StepIndex.Peek() != 1 || cs.EditingText.Peek() {
		t.Fatalf("stepping out of FreeText left bad state: step=%d editing=%v", cs.StepIndex.Peek(), cs.EditingText.Peek())
	}
	_ = tt.Focus("Prompt card q-c2")
	tt.Frame()
	tt.Key(0, ui.Key1)
	tt.Frame()
	if len(cs.Selected["q2"]) != 1 || cs.Selected["q2"][0] != "b1" {
		t.Fatalf("digit shortcut broken on Step 2 after FreeText: selected=%v", cs.Selected["q2"])
	}
	tt.Key(0, ui.KeyLeft)
	tt.Frame()
	if cs.StepIndex.Peek() != 0 {
		t.Fatalf("Left shortcut broken on Step 2: step=%d", cs.StepIndex.Peek())
	}
}

func TestAuditC2_SubagentNeedsYouStopButtonsAndModelPickerImmediateEnter(t *testing.T) {
	state := NewSessionState("s-c2-sub", "Sub")
	state.AgentID.Set("codex")
	state.ModelsAgent.Set("codex")
	state.ModelID.Set("gpt-5.4")
	state.ModelLabel.Set("GPT-5.4")
	state.Models.Set([]ModelChoice{
		{AgentID: "codex", ModelID: "gpt-5.4", ModelLabel: "GPT-5.4"},
		{AgentID: "codex", ModelID: "gpt-5.4-mini", ModelLabel: "GPT-5.4 Mini"},
	})
	state.Workers.Set([]WorkerEntry{
		{ID: "w-need", Name: "Reviewer", Status: "needs-you", NeedsAttention: false, Summary: "waiting"},
	})
	setCalled := false
	stopped := ""
	actions := &CallbackActions{
		OnSetModel:   func(_, _, _ string, _ bool) { setCalled = true },
		OnStopWorker: func(id string) { stopped = id },
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector: %v", err)
	}
	tt.Frame()
	tt.Compose("み", 1)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !state.ModelPickerOpen.Peek() {
		t.Fatal("IME Escape closed Model Picker while composing")
	}
	tt.Type("")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if setCalled || state.ModelID.Peek() != "gpt-5.4" || state.ModelPickerOpen.Peek() {
		t.Fatalf("immediate Enter reset model: setCalled=%v model=%q open=%v",
			setCalled, state.ModelID.Peek(), state.ModelPickerOpen.Peek())
	}

	if err := tt.Click("Worker dock roster"); err != nil {
		t.Fatalf("open worker roster: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Stop worker w-need"); !ok {
		t.Fatal("needs-you worker missing per-row Stop button in popover")
	}
	state.OpenSubagent("w-need")
	tt.Frame()
	if err := tt.Click("Stop subagent w-need"); err != nil {
		t.Fatalf("needs-you worker missing Stop button in SubagentSheet header: %v", err)
	}
	if stopped != "w-need" {
		t.Fatalf("stopped = %q, want w-need", stopped)
	}
}

func TestAuditC3_DockOptionCallbacksDoNotPreMutateState(t *testing.T) {
	state := NewSessionState("s-c3-premut", "PreMut")
	state.AgentID.Set("codex")
	state.AgentLabel.Set("Codex")
	state.ModelID.Set("gpt-5.4")
	state.ModelLabel.Set("GPT-5.4")
	state.Effort.Set("medium")
	state.FastMode.Set(false)
	state.PermissionMode.Set(PermissionAsk)
	state.PlanMode.Set(true)
	state.ThreadGoal.Set("Ship v1")
	state.ModelsAgent.Set("claude")
	state.Models.Set([]ModelChoice{{
		AgentID:       "claude",
		AgentLabel:    "Claude",
		ModelID:       "claude-sonnet-4",
		ModelLabel:    "Claude Sonnet 4",
		Efforts:       []string{"low", "medium", "high"},
		DefaultEffort: "medium",
		SupportsFast:  true,
	}})

	var seenAgentInModel, seenPermInCB, seenGoalInCB string
	var seenPlanInCB bool
	actions := &CallbackActions{
		OnSetModel: func(agentID, modelID, _ string, _ bool) {
			seenAgentInModel = state.AgentID.Peek()
			state.AgentID.Set(agentID)
			state.ModelID.Set(modelID)
		},
		OnSetPermissionMode: func(mode PermissionMode) {
			seenPermInCB = string(state.PermissionMode.Peek())
			state.PermissionMode.Set(mode)
		},
		OnSetPlanMode: func(on bool) {
			seenPlanInCB = state.PlanMode.Peek()
			state.PlanMode.Set(on)
		},
		OnClearGoal: func() {
			seenGoalInCB = state.ThreadGoal.Peek()
			state.ThreadGoal.Set("")
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("open Model selector: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Agent claude"); err != nil {
		t.Fatalf("click Agent claude: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Model Claude Sonnet 4"); err != nil {
		t.Fatalf("click Model Claude Sonnet 4: %v", err)
	}
	tt.Frame()
	if seenAgentInModel != "codex" {
		t.Fatalf("OnSetModel saw pre-mutated AgentID %q, want codex", seenAgentInModel)
	}

	if err := tt.Click("Permission mode picker"); err != nil {
		t.Fatalf("open Permission mode picker: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Permission auto"); err != nil {
		t.Fatalf("click Permission auto: %v", err)
	}
	tt.Frame()
	if seenPermInCB != string(PermissionAsk) {
		t.Fatalf("OnSetPermissionMode saw pre-mutated %q, want %q", seenPermInCB, PermissionAsk)
	}

	if err := tt.Click("Toggle plan mode"); err != nil {
		t.Fatalf("click Toggle plan mode: %v", err)
	}
	tt.Frame()
	if !seenPlanInCB {
		t.Fatal("OnSetPlanMode saw pre-mutated PlanMode=false, want true")
	}

	if err := tt.Click("Clear thread goal"); err != nil {
		t.Fatalf("click Clear thread goal: %v", err)
	}
	tt.Frame()
	if seenGoalInCB != "Ship v1" {
		t.Fatalf("OnClearGoal saw pre-mutated ThreadGoal %q, want Ship v1", seenGoalInCB)
	}
}

func TestAuditC4_QueueActionsInvokeCallbacksBeforeOptimisticMutation(t *testing.T) {
	state := NewSessionState("s-c4-queue", "Queue")
	state.Queue.Set([]QueuedMessage{
		{ID: "q1", Text: "first"},
		{ID: "q2", Text: "second"},
	})
	state.QueuePause.Set(QueuePauseState{Paused: true, Reason: "stopped"})

	var (
		sawPausedOnResume bool
		sawOrderOnMove    []string
		sawTextOnEdit     string
		sawLenOnRemove    []int
	)
	actions := &CallbackActions{
		OnResumeQueue: func() {
			sawPausedOnResume = state.QueuePause.Peek().Paused
		},
		OnMoveQueued: func(id string, delta int) {
			for _, it := range state.Queue.Peek() {
				sawOrderOnMove = append(sawOrderOnMove, it.ID)
			}
		},
		OnEditQueued: func(id, _ string) {
			for _, it := range state.Queue.Peek() {
				if it.ID == id {
					sawTextOnEdit = it.Text
				}
			}
		},
		OnRemoveQueued: func(_ string) {
			sawLenOnRemove = append(sawLenOnRemove, len(state.Queue.Peek()))
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Resume queue"); err != nil {
		t.Fatalf("click Resume queue: %v", err)
	}
	tt.Frame()
	if !sawPausedOnResume || state.QueuePause.Peek().Paused {
		t.Fatalf("Resume queue pre-mutated or did not clear: sawPaused=%v paused=%v",
			sawPausedOnResume, state.QueuePause.Peek().Paused)
	}

	if err := tt.Hover("second"); err != nil {
		t.Fatalf("hover second row: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Move queued up q2"); err != nil {
		t.Fatalf("click Move queued up q2: %v", err)
	}
	tt.Frame()
	if len(sawOrderOnMove) != 2 || sawOrderOnMove[0] != "q1" || sawOrderOnMove[1] != "q2" {
		t.Fatalf("OnMoveQueued saw %v, want [q1 q2]", sawOrderOnMove)
	}
	if got := state.Queue.Peek(); len(got) != 2 || got[0].ID != "q2" || got[1].ID != "q1" {
		t.Fatalf("optimistic move failed: %+v", got)
	}

	if err := tt.Hover("second"); err != nil {
		t.Fatalf("hover second row for edit: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Edit queued q2"); err != nil {
		t.Fatalf("click Edit queued q2: %v", err)
	}
	tt.Frame()
	if err := tt.Focus("Edit queued message"); err != nil {
		t.Fatalf("focus Edit queued message: %v", err)
	}
	tt.Type("!")
	tt.Frame()
	if err := tt.Click("Save queued edit"); err != nil {
		t.Fatalf("click Save queued edit: %v", err)
	}
	tt.Frame()
	if sawTextOnEdit != "second" {
		t.Fatalf("OnEditQueued saw %q, want second", sawTextOnEdit)
	}
	if got := state.Queue.Peek()[0].Text; got != "second!" {
		t.Fatalf("optimistic edit text = %q, want second!", got)
	}

	if err := tt.Click("Clear all queued"); err != nil {
		t.Fatalf("click Clear all queued: %v", err)
	}
	tt.Frame()
	if len(sawLenOnRemove) != 2 || sawLenOnRemove[0] != 2 || sawLenOnRemove[1] != 2 {
		t.Fatalf("OnRemoveQueued during Clear all saw queue lens %v, want [2 2]", sawLenOnRemove)
	}
	if len(state.Queue.Peek()) != 0 {
		t.Fatalf("optimistic Clear all did not clear queue: %+v", state.Queue.Peek())
	}
}

func TestAuditC6_ModelPickerCrossAgentRefreshAndColdAtPickerClear(t *testing.T) {
	state := NewSessionState("s-c6-mp", "C6 Model Picker")
	state.AgentID.Set("codex")
	state.ModelsAgent.Set("claude")
	state.ModelsLoading.Set(true)

	var refreshed []string
	var sent []string
	actions := &CallbackActions{
		OnRefreshModels: func(agentID string, _ bool) {
			refreshed = append(refreshed, agentID)
		},
		OnQueryPicker: func(_ PickerMode, _ string) []PickerItem {
			return nil
		},
		OnSend: func(p SendPayload) {
			sent = append(sent, p.Text)
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector during cross-agent load: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 1 || refreshed[0] != "codex" {
		t.Fatalf("cross-agent load skipped refresh: refreshed=%v, want [codex]", refreshed)
	}

	state.ModelPickerOpen.Set(false)
	state.ModelsAgent.Set("codex")
	state.ModelsLoading.Set(true)
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector during same-agent load: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 1 {
		t.Fatalf("same-agent load triggered duplicate refresh: refreshed=%v", refreshed)
	}

	state.ModelPickerOpen.Set(false)
	state.ModelsLoading.Set(false)
	state.ModelsAgent.Set("claude")
	state.Models.Set([]ModelChoice{{AgentID: "claude", ModelID: "claude-sonnet", ModelLabel: "Claude Sonnet"}})
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector with stale agent models: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 2 || refreshed[1] != "codex" {
		t.Fatalf("stale models agent skipped refresh: refreshed=%v, want [codex codex]", refreshed)
	}
	state.ModelPickerOpen.Set(false)
	tt.Frame()

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus Message input: %v", err)
	}
	tt.Frame()
	tt.Type("@")
	tt.Frame()
	if state.Picker.Mode.Peek() != PickerAt || state.Picker.Open.Peek() {
		t.Fatalf("cold @ scan precondition mismatch: mode=%v open=%v", state.Picker.Mode.Peek(), state.Picker.Open.Peek())
	}
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if state.Picker.Mode.Peek() != PickerNone || state.Picker.Open.Peek() {
		t.Fatalf("deleting @ during cold scan left picker mode=%v open=%v",
			state.Picker.Mode.Peek(), state.Picker.Open.Peek())
	}

	if state.Picker.Mode.Peek() == PickerAt {
		state.Picker.Items.Set([]PickerItem{{ID: "f1", Kind: "file", Label: "main.go", InsertText: "@main.go"}})
		state.Picker.Open.Set(true)
	}
	tt.Type("hello")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(sent) != 1 || sent[0] != "hello" {
		t.Fatalf("cold @ scan ghost-swallowed Enter: sent=%v open=%v", sent, state.Picker.Open.Peek())
	}

	p := NewPickerState()
	p.Mode.Set(PickerAt)
	p.TriggerStart.Set(0)
	p.Dismiss()
	p.Mode.Set(PickerAt)
	SyncPickerFromText(p, "@", 1, nil)
	if p.Mode.Peek() != PickerNone || p.Open.Peek() {
		t.Fatalf("dismissed trigger failed to clear picker mode: mode=%v open=%v", p.Mode.Peek(), p.Open.Peek())
	}
}

func TestAuditC7_DefaultEmptyAgentModelPickerRefreshesCodex(t *testing.T) {
	state := NewSessionState("s-c7-mp", "C7 Model Picker")
	state.ModelsAgent.Set("claude")
	state.Models.Set([]ModelChoice{{AgentID: "claude", ModelID: "claude-sonnet", ModelLabel: "Claude Sonnet"}})

	var refreshed []string
	actions := &CallbackActions{
		OnRefreshModels: func(agentID string, _ bool) {
			refreshed = append(refreshed, agentID)
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector with stale claude models on default tab: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 1 || refreshed[0] != "codex" {
		t.Fatalf("stale claude models on empty AgentID skipped codex refresh: refreshed=%v", refreshed)
	}

	state.ModelPickerOpen.Set(false)
	state.ModelsAgent.Set("claude")
	state.ModelsLoading.Set(true)
	state.Models.Set(nil)
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector during claude load on default tab: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 2 || refreshed[1] != "codex" {
		t.Fatalf("in-flight claude load on empty AgentID skipped codex refresh: refreshed=%v", refreshed)
	}

	state.ModelPickerOpen.Set(false)
	state.ModelsAgent.Set("codex")
	state.ModelsLoading.Set(true)
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector during codex load on default tab: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 2 {
		t.Fatalf("same-agent codex load on empty AgentID triggered duplicate refresh: refreshed=%v", refreshed)
	}
}

func TestEffortLabelMatchesSliderWhenSavedEffortUnsupported(t *testing.T) {
	state := NewSessionState("s-effort-sync", "Effort Sync")
	state.AgentID.Set("pi")
	state.AgentLabel.Set("Pi")
	state.ModelID.Set("kimi-coding/k3.2-flash")
	state.ModelLabel.Set("Kimi K3.2 Flash")
	state.Effort.Set("medium")
	state.ModelsAgent.Set("pi")
	state.Models.Set([]ModelChoice{{
		AgentID:       "pi",
		ModelID:       "kimi-coding/k3.2-flash",
		ModelLabel:    "Kimi K3.2 Flash",
		Efforts:       []string{"low", "high", "max"},
		DefaultEffort: "high",
	}})
	state.ModelPickerOpen.Set(true)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	texts := strings.Join(tt.Texts(), "\n")
	if strings.Contains(texts, "Medium") {
		t.Fatalf("unsupported saved effort 'medium' must not display as Medium when model only supports [low high max]: %s", texts)
	}
	if !strings.Contains(texts, "Effort High") {
		t.Fatalf("expected effort footer label to resolve to default 'High', got: %s", texts)
	}
}

func TestModelPickerDefaultsToPreferredSubsetAndTogglesAllModels(t *testing.T) {
	state := NewSessionState("s-pref-models", "Preferred Models")
	state.AgentID.Set("pi")
	state.AgentLabel.Set("Pi")
	state.ModelID.Set("")
	state.ModelLabel.Set("Default")
	state.ModelsAgent.Set("pi")
	state.Models.Set([]ModelChoice{
		{AgentID: "pi", ModelID: "kimi-coding/k3", ModelLabel: "Kimi K3", Preferred: true},
		{AgentID: "pi", ModelID: "openai/gpt-6.2-sol", ModelLabel: "GPT-6.2 Sol", Preferred: true},
		{AgentID: "pi", ModelID: "google-ai-ultra/gemini-3.5-flash-lite", ModelLabel: "Gemini 3.5 Flash-Lite", Preferred: false},
	})
	state.ModelPickerOpen.Set(true)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	initial := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(initial, "Kimi K3  kimi-coding") || !strings.Contains(initial, "GPT-6.2 Sol  openai") {
		t.Fatalf("expected preferred models with providers visible by default: %s", initial)
	}
	if strings.Contains(initial, "Gemini 3.5 Flash-Lite") {
		t.Fatalf("non-preferred model must be hidden before toggling All: %s", initial)
	}

	if err := tt.Click("Toggle all models"); err != nil {
		t.Fatalf("click Toggle all models: %v", err)
	}
	tt.Frame()

	expanded := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(expanded, "Gemini 3.5 Flash-Lite  google-ai-ultra") {
		t.Fatalf("non-preferred model with provider must appear after toggling All: %s", expanded)
	}

	if err := tt.Click("Toggle all models"); err != nil {
		t.Fatalf("click Toggle all models to restore preferred view: %v", err)
	}
	tt.Frame()

	restored := strings.Join(tt.Texts(), "\n")
	if strings.Contains(restored, "Gemini 3.5 Flash-Lite") {
		t.Fatalf("non-preferred model must hide again after toggling back: %s", restored)
	}
}

func TestComposerShowsProviderAndContextUsageFromModelCatalog(t *testing.T) {
	state := NewSessionState("s-prov-ctx", "Provider & Context")
	state.AgentID.Set("pi")
	state.AgentLabel.Set("Pi")
	state.ModelID.Set("kimi-coding/k3.2-flash")
	state.ModelLabel.Set("Kimi K3.2 Flash")
	state.Effort.Set("high")
	state.ModelsAgent.Set("pi")
	state.Models.Set([]ModelChoice{{
		AgentID:       "pi",
		ModelID:       "kimi-coding/k3.2-flash",
		ModelLabel:    "Kimi K3.2 Flash",
		Efforts:       []string{"low", "high", "max"},
		DefaultEffort: "high",
		ContextWindow: 1048576,
	}})
	state.ContextUsage.Set(&ContextUsage{UsedTokens: 125829, WindowTokens: 0})

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	allTexts := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(allTexts, "Kimi K3.2 Flash") || !strings.Contains(allTexts, "kimi-coding") {
		t.Fatalf("composer pill must display provider alongside model name, texts=%s", allTexts)
	}
	if _, ok := tt.Find("Context usage 12%"); !ok {
		t.Fatalf("expected context usage ring resolved via active model ContextWindow (12%%), texts=%s", allTexts)
	}
	if !strings.Contains(allTexts, "12%") {
		t.Fatalf("expected visible context percentage text beside ring, texts=%s", allTexts)
	}

	state.ContextUsage.Set(&ContextUsage{
		UsedTokens:         377900,
		WindowTokens:       512000,
		InstructionsTokens: 31200,
		ConversationTokens: 346700,
		InputTokens:        120000,
		CacheWriteTokens:   45000,
		CacheReadTokens:    980000,
		OutputTokens:       18500,
		CacheHitPct:        89.2,
		HasCacheHitPct:     true,
		OutputTokensPerSec: 61.8,
		OutputSpeedKind:    "calibrated",
	})
	tt.Frame()
	if err := tt.Click("Context usage 74%"); err != nil {
		t.Fatalf("open context usage popover: %v", err)
	}
	tt.Frame()
	popTexts := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{
		"Context Window",
		"74% used",
		"377.9K of 512K tokens",
		"Instructions and tools",
		"31.2K",
		"Conversation",
		"346.7K",
		"Free",
		"134.1K",
		"Output speed",
		"61.8 tok/s",
		"Cache hit rate",
		"89.2%",
		"Input tokens",
		"120K",
		"Cache write",
		"45K",
		"Cached input",
		"980K",
		"Output tokens",
		"18.5K",
	} {
		if !strings.Contains(popTexts, want) {
			t.Fatalf("context usage popover missing %q, texts=%s", want, popTexts)
		}
	}

	state.ContextUsage.Set(&ContextUsage{
		UsedTokens:         450000,
		WindowTokens:       512000,
		Percentage:         43,
		InstructionsTokens: 20200,
		ConversationTokens: 429800,
	})
	tt.Frame()
	if _, ok := tt.Find("Context usage 88%"); !ok {
		t.Fatalf("ring must recompute percentage from used/window (88%%) instead of stale 43%%, texts=%s",
			strings.Join(tt.Texts(), "\n"))
	}
	popAgy := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"88% used", "450K of 512K tokens", "62K"} {
		if !strings.Contains(popAgy, want) {
			t.Fatalf("512K context popover missing %q, texts=%s", want, popAgy)
		}
	}

	state.AppendRow(NewMessageRow("u-est", "t-est", RoleUser, strings.Repeat("hello world ", 200), false))
	toolRow := NewMessageRow("tc-est", "t-est", RoleTool, "", false)
	toolRow.Tools.Set([]ToolBlock{{ID: "tb1", Name: "bash", Output: strings.Repeat("z", 12000)}})
	state.AppendRow(toolRow)
	instr, conv, free := resolveContextBreakdown(state, &ContextUsage{UsedTokens: 350000, WindowTokens: 1000000}, 350000, 1000000)
	if instr != 0 || conv != 350000 || free != 650000 {
		t.Fatalf("unknown-instructions breakdown = (%d, %d, %d), want (0, 350000, 650000)", instr, conv, free)
	}
	state.ContextUsage.Set(&ContextUsage{UsedTokens: 350000, WindowTokens: 1000000})
	tt.Frame()
	unknownTexts := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(unknownTexts, "—") || !strings.Contains(unknownTexts, "350K") {
		t.Fatalf("unknown instructions popover should display '—' and 350K conversation, texts=%s", unknownTexts)
	}

	state.ContextUsage.Set(&ContextUsage{
		UsedTokens:         20245,
		WindowTokens:       512000,
		InstructionsTokens: 20245,
		ConversationTokens: 0,
		ContextReset:       true,
	})
	tt.Frame()
	floorTexts := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"4% used", "20.2K of 512K tokens", "20.2K", "—", "491.8K"} {
		if !strings.Contains(floorTexts, want) {
			t.Fatalf("post-compaction instructions-floor popover missing %q, texts=%s", want, floorTexts)
		}
	}

	state.ContextUsage.Set(&ContextUsage{
		UsedTokens:   0,
		WindowTokens: 512000,
		ContextReset: true,
	})
	tt.Frame()
	resetUnknownTexts := strings.Join(tt.Texts(), "\n")
	if strings.Contains(resetUnknownTexts, "0% used") || !strings.Contains(resetUnknownTexts, "— of 512K tokens") {
		t.Fatalf("unknown post-compaction usage must avoid bogus 0%% and show '— of 512K tokens', texts=%s", resetUnknownTexts)
	}
}

func TestLiveWorkRunAndToolRunAutoExpandBoundedAndCollapseOnReply(t *testing.T) {
	t.Run("cross-row-workrun-bounded-live-and-collapse-on-text", func(t *testing.T) {
		state := NewSessionState("s-live-workrun", "Live WorkRun")
		state.ExpandHeights.Set(ExpandHeightsUniform(ExpandHeightCompact))
		state.Busy.Set(true)
		state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Inspect files", false))
		for i := 1; i <= 12; i++ {
			r := NewMessageRow(fmt.Sprintf("w%d", i), "t1", RoleTool, "", false)
			r.Done.Set(true)
			r.Tools.Set([]ToolBlock{{
				ID:     fmt.Sprintf("b%d", i),
				Kind:   "tool",
				Name:   "read_file",
				Path:   fmt.Sprintf("src/step-%02d.go", i),
				Status: ToolStatusDone,
			}})
			state.AppendRow(r)
		}

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 760)
		defer tt.Close()
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()

		if !tt.HasText("step-12.go") {
			t.Fatalf("live WorkRun before text reply must auto-expand showing step rows, texts=%v", tt.Texts())
		}
		expandedRect, ok := tt.Find("Message w1")
		if !ok {
			t.Fatal("expected live WorkRun anchor Message w1")
		}
		if expandedRect.H < 150 || expandedRect.H > WorkRunLiveMaxHeightPX+64 {
			t.Fatalf("live WorkRun height = %.1f, want bounded in [150, %.1f]",
				expandedRect.H, WorkRunLiveMaxHeightPX+64)
		}
		workScroll := state.reasoningScrollState("workrun:w1").scroll
		if workScroll.MaxY() <= 0 || workScroll.Y() < workScroll.MaxY()-2 {
			t.Fatalf("bounded live WorkRun should auto-scroll to latest step: y=%.1f maxY=%.1f",
				workScroll.Y(), workScroll.MaxY())
		}

		reply := NewMessageRow("a1", "t1", RoleAssistant, "Found the root cause.", true)
		state.AppendRow(reply)
		tt.Frame()
		tt.Advance(350 * time.Millisecond)
		tt.Frame()

		collapsedRect, ok := tt.Find("Message w1")
		if !ok {
			t.Fatal("expected collapsed WorkRun anchor Message w1 after text reply")
		}
		if collapsedRect.H >= 50 {
			t.Fatalf("WorkRun must auto-collapse when assistant text reply arrives: H=%.1f (want < 50)", collapsedRect.H)
		}

		for i := 13; i <= 14; i++ {
			r := NewMessageRow(fmt.Sprintf("w%d", i), "t1", RoleTool, "", false)
			r.Done.Set(true)
			r.Tools.Set([]ToolBlock{{
				ID:     fmt.Sprintf("b%d", i),
				Kind:   "tool",
				Name:   "read_file",
				Path:   fmt.Sprintf("src/step-%02d.go", i),
				Status: ToolStatusDone,
			}})
			state.AppendRow(r)
		}
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()

		if !tt.HasText("step-14.go") {
			t.Fatalf("second WorkRun after intermediate text must auto-expand while active, texts=%v", tt.Texts())
		}
		w1StillCollapsed, _ := tt.Find("Message w1")
		if w1StillCollapsed.H >= 50 {
			t.Fatalf("first WorkRun must stay collapsed after reply, H=%.1f", w1StillCollapsed.H)
		}

		finalReply := NewMessageRow("a2", "t1", RoleAssistant, "All checks verified.", false)
		finalReply.Done.Set(true)
		state.AppendRow(finalReply)
		state.Busy.Set(false)
		tt.Frame()
		tt.Advance(350 * time.Millisecond)
		tt.Frame()

		w13Collapsed, ok := tt.Find("Message w13")
		if !ok || w13Collapsed.H >= 50 {
			t.Fatalf("second WorkRun must collapse on final text reply: ok=%v H=%.1f", ok, w13Collapsed.H)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("grouped-toolrun-inside-assistant-row-collapses-on-text", func(t *testing.T) {
		state := NewSessionState("s-live-toolrun", "Live ToolRun")
		state.Busy.Set(true)
		row := NewMessageRow("a1", "t1", RoleAssistant, "", true)
		row.SetTools([]ToolBlock{
			{ID: "b1", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusDone},
			{ID: "b2", Kind: "tool", Name: "read_file", Path: "b.go", Status: ToolStatusRunning},
		})
		state.AppendRow(row)

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 600)
		defer tt.Close()
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()

		if !tt.HasText("a.go") || !tt.HasText("b.go") {
			t.Fatalf("live GroupedToolRun must auto-expand before assistant text, texts=%v", tt.Texts())
		}

		row.SetTools([]ToolBlock{
			{ID: "b1", Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusDone},
			{ID: "b2", Kind: "tool", Name: "read_file", Path: "b.go", Status: ToolStatusDone},
		})
		row.Text.Set("Here is the answer.")
		tt.Frame()
		tt.Advance(350 * time.Millisecond)
		tt.Frame()

		if tt.HasText("a.go") || tt.HasText("b.go") {
			t.Fatalf("GroupedToolRun must collapse once assistant text arrives, texts=%v", tt.Texts())
		}
		assertReactiveClean(t, tt)
	})

	t.Run("cross-row-workrun-collapses-and-exits-live-on-compaction-divider", func(t *testing.T) {
		state := NewSessionState("s-live-workrun-compact", "Live WorkRun Compaction")
		state.ExpandHeights.Set(ExpandHeightsUniform(ExpandHeightCompact))
		state.Busy.Set(true)
		state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Simplify commits", false))
		for i := 1; i <= 6; i++ {
			r := NewMessageRow(fmt.Sprintf("w%d", i), "t1", RoleTool, "", false)
			r.Done.Set(true)
			r.Tools.Set([]ToolBlock{{
				ID:     fmt.Sprintf("b%d", i),
				Kind:   "tool",
				Name:   "read_file",
				Path:   fmt.Sprintf("src/pre-%02d.go", i),
				Status: ToolStatusDone,
			}})
			state.AppendRow(r)
		}

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 760)
		defer tt.Close()
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()

		if !tt.HasText("pre-06.go") || !tt.HasExactText("Working") {
			t.Fatalf("pre-compaction live WorkRun must auto-expand with Working header, texts=%v", tt.Texts())
		}

		cmp := NewMessageRow("cmp-1", "t1", RoleSystem, "", false)
		cmp.NoticeKind = "compaction"
		cmp.NoticeMeta = "522.4k \u2192 45.1k tokens"
		state.AppendRow(cmp)
		tt.Frame()
		tt.Advance(350 * time.Millisecond)
		tt.Frame()

		collapsedRect, ok := tt.Find("Message w1")
		if !ok || collapsedRect.H >= 50 {
			t.Fatalf("WorkRun before compaction divider must auto-collapse without text reply: ok=%v H=%.1f", ok, collapsedRect.H)
		}
		if tt.HasText("pre-06.go") || tt.HasExactText("Working") || !tt.HasExactText("Read 6 files") {
			t.Fatalf("pre-compaction WorkRun must exit Working state and hide steps after compaction, texts=%v", tt.Texts())
		}

		for i := 7; i <= 8; i++ {
			r := NewMessageRow(fmt.Sprintf("w%d", i), "t1", RoleTool, "", false)
			r.Done.Set(true)
			r.Tools.Set([]ToolBlock{{
				ID:     fmt.Sprintf("b%d", i),
				Kind:   "tool",
				Name:   "read_file",
				Path:   fmt.Sprintf("src/post-%02d.go", i),
				Status: ToolStatusDone,
			}})
			state.AppendRow(r)
		}
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()

		if !tt.HasText("post-08.go") {
			t.Fatalf("post-compaction WorkRun must auto-expand while turn remains busy, texts=%v", tt.Texts())
		}
		w1StillCollapsed, _ := tt.Find("Message w1")
		if w1StillCollapsed.H >= 50 {
			t.Fatalf("pre-compaction WorkRun must stay collapsed while post-compaction WorkRun runs: H=%.1f", w1StillCollapsed.H)
		}
		assertReactiveClean(t, tt)
	})

	t.Run("grouped-toolrun-collapses-on-compaction-divider", func(t *testing.T) {
		state := NewSessionState("s-live-toolrun-compact", "Live ToolRun Compaction")
		state.Busy.Set(true)
		row := NewMessageRow("a1", "t1", RoleAssistant, "", false)
		row.SetTools([]ToolBlock{
			{ID: "b1", Kind: "tool", Name: "read_file", Path: "pre_a.go", Status: ToolStatusDone},
			{ID: "b2", Kind: "tool", Name: "read_file", Path: "pre_b.go", Status: ToolStatusDone},
		})
		state.AppendRow(row)

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
		}, 760, 600)
		defer tt.Close()
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()

		if !tt.HasText("pre_a.go") || !tt.HasText("pre_b.go") {
			t.Fatalf("live GroupedToolRun must auto-expand before compaction, texts=%v", tt.Texts())
		}

		cmp := NewMessageRow("cmp-1", "t1", RoleSystem, "", false)
		cmp.NoticeKind = "compaction"
		state.AppendRow(cmp)
		tt.Frame()
		tt.Advance(350 * time.Millisecond)
		tt.Frame()

		if tt.HasText("pre_a.go") || tt.HasText("pre_b.go") {
			t.Fatalf("GroupedToolRun must auto-collapse when compaction divider arrives, texts=%v", tt.Texts())
		}
		assertReactiveClean(t, tt)
	})
}

func TestStepGroupLiveHeaderTimerShimmerAndTransitions(t *testing.T) {
	state := NewSessionState("s-step-group-live", "Live Step Group")
	state.Busy.Set(true)
	base := time.Now().Add(-75 * time.Second)

	u1 := NewMessageRow("u1", "t1", RoleUser, "Inspect chat wire", false)
	u1.CreatedAt = base
	state.AppendRow(u1)

	r1 := NewMessageRow("r1", "t1", RoleReasoning, "Initial inspection.", false)
	r1.CreatedAt = base
	r1.CompletedAt = base.Add(15 * time.Second)
	r1.DurationMs = 15000
	state.AppendRow(r1)

	t1 := NewMessageRow("t1", "t1", RoleTool, "", true)
	t1.CreatedAt = base.Add(16 * time.Second)
	t1.Tools.Set([]ToolBlock{{
		ID:     "tb1",
		Kind:   "tool",
		Name:   "read_file",
		Path:   `D:\dev\NeoWarp\desktop\chat_wire.go`,
		Status: ToolStatusRunning,
	}})
	state.AppendRow(t1)

	var ctx *ui.Context
	tt := ui.NewTester(func() {
		ctx = ui.Current()
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 780, 620)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Reading chat_wire.go") {
		t.Fatalf("expected live header 'Reading chat_wire.go', texts=%v", tt.Texts())
	}
	if !tt.HasText("1 thought \u00b7 Read 1 file") {
		t.Fatalf("expected preserved step statistics in live header, texts=%v", tt.Texts())
	}
	if !tt.HasText("1m 15s") && !tt.HasText("1m 16s") {
		t.Fatalf("expected live elapsed duration around 1m 15s, texts=%v", tt.Texts())
	}

	t1.MarkDone()
	t1.CompletedAt = base.Add(40 * time.Second)
	t1.Tools.Set([]ToolBlock{{
		ID: "tb1", Kind: "tool", Name: "read_file",
		Path: `D:\dev\NeoWarp\desktop\chat_wire.go`, Status: ToolStatusDone,
	}})
	t2 := NewMessageRow("t2", "t1", RoleTool, "", true)
	t2.CreatedAt = base.Add(41 * time.Second)
	t2.Tools.Set([]ToolBlock{{
		ID:      "tb2",
		Kind:    "tool",
		Name:    "run_command",
		Summary: "Search toolSummary in ACP adapter",
		Command: `rg -n toolSummary core/chat/adapters/acp`,
		Status:  ToolStatusRunning,
	}})
	state.AppendRow(t2)
	tt.Frame()
	if !tt.HasText("Running Search toolSummary in ACP adapter") {
		t.Fatalf("expected live header to update to toolSummary, texts=%v", tt.Texts())
	}

	advanceToPhase := func(targetMS int64) {
		cur := ctx.Now().UnixMilli() % textShimmerCycleMS
		if cur < 0 {
			cur += textShimmerCycleMS
		}
		d := targetMS - cur
		if d <= 0 {
			d += textShimmerCycleMS
		}
		tt.Advance(time.Duration(d) * time.Millisecond)
		tt.Frame()
	}
	hdrRect, ok := tt.Find("Work run Working: 1 thought \u00b7 Read 1 file \u00b7 Ran 1 command")
	if !ok {
		t.Fatal("expected WorkRun trigger element")
	}
	advanceToPhase(220)
	imgA := tt.Image()
	advanceToPhase(780)
	imgB := tt.Image()
	diffPix := 0
	x0, y0 := int(hdrRect.X), int(hdrRect.Y)
	x1, y1 := min(int(hdrRect.X+hdrRect.W), imgA.Bounds().Max.X), min(int(hdrRect.Y+hdrRect.H), imgA.Bounds().Max.Y)
	for y := max(y0, 0); y < y1; y++ {
		for x := max(x0, 0); x < x1; x++ {
			o := imgA.PixOffset(x, y)
			if imgA.Pix[o] != imgB.Pix[o] || imgA.Pix[o+1] != imgB.Pix[o+1] || imgA.Pix[o+2] != imgB.Pix[o+2] {
				diffPix++
			}
		}
	}
	if diffPix == 0 {
		t.Fatal("expected live shimmer sweep to change header pixels between sweep phases")
	}

	t2.MarkDone()
	t2.CompletedAt = base.Add(77 * time.Second)
	t2.Tools.Set([]ToolBlock{{
		ID:      "tb2",
		Kind:    "tool",
		Name:    "run_command",
		Summary: "Search toolSummary in ACP adapter",
		Command: `rg -n toolSummary core/chat/adapters/acp`,
		Status:  ToolStatusDone,
	}})
	tt.Frame()
	if !tt.HasText("Working") {
		t.Fatalf("expected 'Working' header while waiting for model output, texts=%v", tt.Texts())
	}

	r2 := NewMessageRow("r2", "t1", RoleReasoning, "Drafting summary...", true)
	r2.CreatedAt = base.Add(78 * time.Second)
	state.AppendRow(r2)
	tt.Frame()
	if !tt.HasText("Thinking") || !tt.HasText("2 thoughts \u00b7 Read 1 file \u00b7 Ran 1 command") {
		t.Fatalf("expected 'Thinking' live header with updated stats, texts=%v", tt.Texts())
	}

	r2.MarkDone()
	r2.CompletedAt = base.Add(81 * time.Second)
	ans := NewMessageRow("a1", "t1", RoleAssistant, "Done inspecting chat_wire.go.", false)
	ans.Done.Set(true)
	state.AppendRow(ans)
	state.Busy.Set(false)
	tt.Frame()
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	if tt.HasText("Working") || tt.HasText("Thinking") {
		t.Fatalf("settled step group must not show live Working/Thinking status, texts=%v", tt.Texts())
	}
	if !tt.HasText("2 thoughts \u00b7 Read 1 file \u00b7 Ran 1 command") {
		t.Fatalf("settled step group must preserve step statistics, texts=%v", tt.Texts())
	}

	if histMs := workRunHistoricalDurationMs([]*MessageRow{r1, t1, t2, r2}, nil); histMs != 81000 {
		t.Fatalf("workRunHistoricalDurationMs = %d, want 81000", histMs)
	}
	if peak, low := matrixPulseProgress(720), matrixPulseProgress(0); peak <= 0.95 || low >= 0.05 {
		t.Fatalf("matrixPulseProgress out of bounds: peak=%v low=%v", peak, low)
	}
	assertReactiveClean(t, tt)
}

func TestModelPickerSearchFindsNonPreferredAndEnvFreshness(t *testing.T) {
	if got := AgentDisplayName("opencode"); got != "OpenCode" {
		t.Fatalf("AgentDisplayName(opencode) = %q, want OpenCode", got)
	}
	if got := agentIconName("opencode"); got != icons.CodeFile {
		t.Fatalf("agentIconName(opencode) = %q, want %q", got, icons.CodeFile)
	}

	state := NewSessionState("s-pi-search", "Pi Search")
	state.AgentID.Set("pi")
	state.AgentLabel.Set("Pi")
	state.EnvID.Set("wsl:Ubuntu-24.04")
	state.ModelsAgent.Set("pi")
	state.ModelsEnvID.Set("local")
	state.Models.Set([]ModelChoice{
		{AgentID: "pi", ModelID: "kimi-coding/k3.2-flash", ModelLabel: "Kimi K3.2 Flash", Preferred: false},
		{AgentID: "pi", ModelID: "kimi-coding/k3", ModelLabel: "Kimi K3", Preferred: true},
		{AgentID: "pi", ModelID: "openai/gpt-6.2-sol", ModelLabel: "GPT-6.2 Sol", Preferred: true},
		{AgentID: "pi", ModelID: "kimi-coding/k3.1-pro", ModelLabel: "Kimi K3.1 Pro", Preferred: true},
	})

	var refreshed []string
	actions := &CallbackActions{
		OnRefreshModels: func(agentID string, _ bool) {
			refreshed = append(refreshed, agentID)
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector with stale ModelsEnvID: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 1 || refreshed[0] != "pi" {
		t.Fatalf("stale ModelsEnvID skipped refresh: refreshed=%v, want [pi]", refreshed)
	}

	state.ModelsEnvID.Set("wsl:Ubuntu-24.04")
	initial := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(initial, "Kimi K3  kimi-coding") || !strings.Contains(initial, "Kimi K3.1 Pro  kimi-coding") {
		t.Fatalf("expected preferred Pi models visible by default: %s", initial)
	}
	if strings.Contains(initial, "Kimi K3.2 Flash") {
		t.Fatalf("non-preferred Kimi K3.2 Flash should be hidden before searching: %s", initial)
	}

	if err := tt.Focus("Filter models"); err != nil {
		t.Fatalf("focus Filter models: %v", err)
	}
	tt.Type("k3.2")
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "Kimi K3.2 Flash  kimi-coding") {
		t.Fatalf("search for 'k3.2' must find non-preferred kimi-coding/k3.2-flash, texts=%v", tt.Texts())
	}

	for range 4 {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Type("kimi")
	tt.Frame()
	prefRect, okPref := tt.Find("Model Kimi K3")
	nonPrefRect, okNonPref := tt.Find("Model Kimi K3.2 Flash")
	if !okPref || !okNonPref {
		t.Fatalf("expected both preferred and non-preferred Kimi matches: pref=%v nonPref=%v", okPref, okNonPref)
	}
	if prefRect.Y >= nonPrefRect.Y {
		t.Fatalf("preferred match must rank above non-preferred match: prefY=%.1f nonPrefY=%.1f", prefRect.Y, nonPrefRect.Y)
	}
	assertReactiveClean(t, tt)
}

func TestBottomNotificationTrayCollapsedExpandDedupeAndClear(t *testing.T) {
	state := NewSessionState("s-tray-notices", "Tray Notices")
	state.PushTrayNotice("info", "pruner: 10 turns queued — will evaluate packing")
	state.PushTrayNotice("info", "pruner: skipped pruning turn 21 (1 tool call)")
	state.PushTrayNotice("info", "pruner: skipped pruning turn 21 (1 tool call)")
	state.PushTrayNotice("warning", "pruner: 6 batch(es) retained pending")

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: &CallbackActions{}})
	}, 960, 680)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("pruner: 6 batch(es) retained pending") || !tt.HasText("4 notices") {
		t.Fatalf("expected collapsed summary with latest notice and count; texts=%v", tt.Texts())
	}
	if tt.HasText("pruner: 10 turns queued — will evaluate packing") {
		t.Fatalf("older notices must stay hidden while tray is collapsed; texts=%v", tt.Texts())
	}

	if err := tt.Click("Expand notifications"); err != nil {
		t.Fatalf("click Expand notifications: %v", err)
	}
	tt.Frame()
	if !tt.HasText("pruner: 10 turns queued — will evaluate packing") || !tt.HasText("×2") {
		t.Fatalf("expanded tray must list all notices and duplicate ×2 badge; texts=%v", tt.Texts())
	}

	if err := tt.Click("Clear tray notifications"); err != nil {
		t.Fatalf("click Clear tray notifications: %v", err)
	}
	tt.Frame()
	if len(state.TrayNotices.Peek()) != 0 || tt.HasText("4 notices") {
		t.Fatalf("clearing tray must empty notices and hide tray; texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestChatExpandHeightModesControlLiveWorkRunAndToolOutputHeight(t *testing.T) {
	state := NewSessionState("s-expand-height", "Expand Height")
	if got := state.ExpandHeights.Peek(); got != DefaultExpandHeights() {
		t.Fatalf("default ExpandHeights = %+v, want %+v", got, DefaultExpandHeights())
	}
	state.Busy.Set(true)
	state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Inspect files", false))
	var bigOut strings.Builder
	for i := 1; i <= 45; i++ {
		fmt.Fprintf(&bigOut, "output line %02d: checking workspace state\n", i)
	}
	for i := 1; i <= 24; i++ {
		r := NewMessageRow(fmt.Sprintf("w%d", i), "t1", RoleTool, "", false)
		r.Done.Set(true)
		out := ""
		if i == 1 {
			out = bigOut.String()
		}
		r.Tools.Set([]ToolBlock{{
			ID:      fmt.Sprintf("b%d", i),
			Kind:    "tool",
			Name:    "run_command",
			Command: fmt.Sprintf("echo step-%02d", i),
			Output:  out,
			Status:  ToolStatusDone,
		}})
		state.AppendRow(r)
	}

	actions := &CallbackActions{}
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 1400)
	defer tt.Close()

	measureWorkRun := func(mode ExpandHeight) float32 {
		cur := state.ExpandHeights.Peek()
		cur.Steps = mode
		state.ExpandHeights.Set(cur)
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()
		rect, ok := tt.Find("Message w1")
		if !ok {
			t.Fatalf("mode %q: expected Message w1", mode)
		}
		return rect.H
	}

	compactH := measureWorkRun(ExpandHeightCompact)
	midH := measureWorkRun(ExpandHeight("360"))
	largeH := measureWorkRun(ExpandHeightLarge)
	fullH := measureWorkRun(ExpandHeightFull)

	if compactH < 150 || compactH > WorkRunLiveMaxHeightPX+64 {
		t.Fatalf("compact WorkRun height = %.1f, want in [150, %.1f]", compactH, WorkRunLiveMaxHeightPX+64)
	}
	if midH <= compactH+60 || midH >= largeH-40 {
		t.Fatalf("mid(360px) WorkRun height = %.1f, want strictly between compact(%.1f) and large(%.1f)", midH, compactH, largeH)
	}
	if largeH <= compactH+120 || largeH > WorkRunLiveLargeMaxHeightPX+64 {
		t.Fatalf("large WorkRun height = %.1f, want > %.1f and <= %.1f", largeH, compactH+120, WorkRunLiveLargeMaxHeightPX+64)
	}
	if fullH <= largeH+80 {
		t.Fatalf("full WorkRun height = %.1f, want unbounded > %.1f", fullH, largeH+80)
	}
	if gotW := ContentWidthPX(ContentWidth("832")); gotW != 832 {
		t.Fatalf("ContentWidthPX(832) = %.1f, want 832", gotW)
	}
	if limMid := ExpandHeightLimitsFor(ExpandHeights{
		Steps:      "340",
		Thinking:   "440",
		ToolOutput: "568",
		InlineDiff: "416",
	}); limMid.WorkRunLive != 340 || limMid.Reasoning != 440 || limMid.ReasoningLive != 234 ||
		limMid.ToolOutput != 568 || limMid.DetailsDisclosure != 420 || limMid.InlineDiff != 416 {
		t.Fatalf("unexpected numeric ExpandHeightLimitsFor: %+v", limMid)
	}
	if limMax := ExpandHeightLimitsFor(ExpandHeights{
		Steps:      "800",
		Thinking:   "560",
		ToolOutput: "880",
		InlineDiff: "960",
	}); limMax.WorkRunLive != 800 || limMax.ToolOutput != 880 ||
		limMax.DetailsDisclosure != DetailsDisclosureLargeMaxHeightPX || limMax.InlineDiff != 960 {
		t.Fatalf("unexpected expanded max ExpandHeightLimitsFor: %+v", limMax)
	}

	if got := NormalizeBoundedExpandHeight(ExpandHeightFull); got != ExpandHeightLarge {
		t.Fatalf("NormalizeBoundedExpandHeight(full) = %q, want %q", got, ExpandHeightLarge)
	}

	single := NewSessionState("s-expand-single", "Expand Single")
	single.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Run script", false))
	toolRow := NewMessageRow("t-row", "t1", RoleTool, "", false)
	toolRow.Done.Set(true)
	toolRow.Tools.Set([]ToolBlock{{
		ID:      "blk-big",
		Kind:    "tool",
		Name:    "run_command",
		Command: "inspect-long",
		Output:  bigOut.String(),
		Status:  ToolStatusDone,
	}})
	single.AppendRow(toolRow)

	ttSingle := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: single, Actions: &CallbackActions{}})
	}, 900, 1600)
	defer ttSingle.Close()
	ttSingle.Frame()
	if err := ttSingle.Click("Ran inspect-long"); err != nil {
		t.Fatalf("expand single tool drawer: %v", err)
	}
	measureSingle := func(mode ExpandHeight) float32 {
		cur := single.ExpandHeights.Peek()
		cur.ToolOutput = mode
		single.ExpandHeights.Set(cur)
		ttSingle.Frame()
		ttSingle.Advance(250 * time.Millisecond)
		ttSingle.Frame()
		rect, ok := ttSingle.Find("Message t-row")
		if !ok {
			t.Fatalf("single mode %q: expected Message t-row", mode)
		}
		return rect.H
	}
	singleCompact := measureSingle(ExpandHeightCompact)
	singleLarge := measureSingle(ExpandHeightLarge)
	singleFull := measureSingle(ExpandHeightFull)
	if singleCompact < 200 || singleCompact > ToolOutputMaxHeightPX+80 {
		t.Fatalf("compact tool drawer height = %.1f, want in [200, %.1f]", singleCompact, ToolOutputMaxHeightPX+80)
	}
	if singleLarge <= singleCompact+150 || singleLarge > ToolOutputLargeMaxHeightPX+80 {
		t.Fatalf("large tool drawer height = %.1f, want > %.1f and <= %.1f",
			singleLarge, singleCompact+150, ToolOutputLargeMaxHeightPX+80)
	}
	if singleFull <= singleLarge+80 {
		t.Fatalf("full tool drawer height = %.1f, want unbounded > %.1f", singleFull, singleLarge+80)
	}
	assertReactiveClean(t, tt)
	assertReactiveClean(t, ttSingle)
}

func TestThinkingAlwaysBoundedAndAutoCollapsesWhenJoiningWorkRun(t *testing.T) {
	state := NewSessionState("s-think-autocollapse", "Thinking Auto Collapse")
	state.ExpandHeights.Set(ExpandHeights{
		Steps:      ExpandHeightFull,
		Thinking:   ExpandHeightFull,
		ToolOutput: ExpandHeightFull,
		InlineDiff: ExpandHeightFull,
	})
	if lim := ExpandHeightLimitsFor(state.ExpandHeights.Peek()); lim.WorkRunLive != 0 ||
		lim.ReasoningLive != ReasoningLiveLargeMaxHeightPX || lim.Reasoning != ReasoningLargeMaxHeightPX {
		t.Fatalf("thinking limits must remain bounded even when steps=full: %+v", lim)
	}

	var longThought strings.Builder
	for i := 1; i <= 32; i++ {
		fmt.Fprintf(&longThought, "Thought paragraph %02d analyzing dependency graph and invariants.\n\n", i)
	}

	state.Busy.Set(true)
	state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Check repo", false))
	thinkRow := NewMessageRow("th1", "t1", RoleReasoning, longThought.String(), true)
	state.AppendRow(thinkRow)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: &CallbackActions{}})
	}, 900, 1400)
	defer tt.Close()
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()

	liveRect, ok := tt.Find("Reasoning th1-reasoning")
	if !ok {
		t.Fatal("expected standalone live reasoning row")
	}
	if liveRect.H > ReasoningLiveLargeMaxHeightPX+64 {
		t.Fatalf("live thinking block must stay bounded even with steps=full, got H=%.1f (limit=%.1f)",
			liveRect.H, ReasoningLiveLargeMaxHeightPX+64)
	}
	if !tt.HasText("Thought paragraph 01") {
		t.Fatal("expected live reasoning block to be open while thinking")
	}

	thinkRow.MarkDone()
	toolRow := NewMessageRow("tool1", "t1", RoleTool, "", false)
	toolRow.Tools.Set([]ToolBlock{{
		ID:      "tb1",
		Kind:    "tool",
		Name:    "run_command",
		Command: "git status",
		Status:  ToolStatusRunning,
	}})
	state.AppendRow(toolRow)
	tt.Frame()
	tt.Advance(260 * time.Millisecond)
	tt.Frame()

	if tt.HasText("Thought paragraph 01") {
		t.Fatalf("reasoning row must auto-collapse when finishing and joining WorkRunGroup, texts=%v", tt.Texts())
	}
	if !tt.HasText("Thought") {
		t.Fatalf("expected collapsed Thought trigger inside open WorkRun, texts=%v", tt.Texts())
	}

	if err := tt.Click("Thought"); err != nil {
		t.Fatalf("re-open collapsed thought: %v", err)
	}
	tt.Frame()
	tt.Advance(260 * time.Millisecond)
	tt.Frame()
	openRect, ok := tt.Find("Reasoning th1-reasoning")
	if !ok {
		t.Fatal("expected manually expanded reasoning row")
	}
	if openRect.H > ReasoningLargeMaxHeightPX+64 {
		t.Fatalf("manually expanded thinking block must stay bounded, got H=%.1f (limit=%.1f)",
			openRect.H, ReasoningLargeMaxHeightPX+64)
	}
	assertReactiveClean(t, tt)
}

func TestGeminiArtifactTurnDiffSkipsInlineRenderAndOpensExternally(t *testing.T) {
	state := NewSessionState("s-gemini-artifact", "Gemini Artifact")
	rawGeminiPath := `/C:/Users/Alice/.gemini/antigravity-cli/brain/5e261d93/plan.json`
	wantPath := `C:/Users/Alice/.gemini/antigravity-cli/brain/5e261d93/plan.json`
	samplePatch := "--- /dev/null\n+++ b/" + wantPath + "\n@@ -0,0 +1,2 @@\n+{\n+}\n"

	toolRow := NewMessageRow("m-tool", "t1", RoleTool, "", false)
	toolRow.Done.Set(true)
	toolRow.Tools.Set([]ToolBlock{{
		ID:        "tb-plan",
		Kind:      "tool",
		Name:      "write_file",
		Path:      rawGeminiPath,
		DiffPatch: samplePatch,
		Additions: 2,
		Status:    ToolStatusDone,
	}})
	ansRow := NewMessageRow("m-ans", "t1", RoleAssistant, "Plan written.", false)
	ansRow.Done.Set(true)
	ansRow.TurnSummary = &TurnSummary{
		TurnID:         "t1",
		Settled:        true,
		TotalAdditions: 2,
		Files: []DiffFileSummary{{
			Path:      rawGeminiPath,
			Additions: 2,
			Patch:     samplePatch,
		}},
	}
	state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Write plan", false))
	state.AppendRow(toolRow)
	state.AppendRow(ansRow)

	var openedPreview []string
	var openedExternal []string
	actions := &CallbackActions{
		OnOpenFile: func(p string, _ int) {
			openedPreview = append(openedPreview, p)
		},
		OnOpenFileExternal: func(p string) {
			openedExternal = append(openedExternal, p)
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 900)
	defer tt.Close()
	tt.Frame()
	tt.Advance(220 * time.Millisecond)
	tt.Frame()

	if _, ok := tt.Find("Diff " + wantPath); ok {
		t.Fatal(".gemini artifact row must not render an expandable inline diff trigger")
	}
	if _, ok := tt.Find("Inline diff " + wantPath); ok {
		t.Fatal(".gemini artifact row must not render an inline diff box")
	}
	if !tt.HasText("C:/Users/Alice/.gemini/antigravity-cli/brain/5e261d93") {
		t.Fatalf("expected normalized Windows path without leading slash, texts=%v", tt.Texts())
	}
	if err := tt.Click("Open externally " + wantPath); err != nil {
		t.Fatalf("click Open externally button for .gemini doc: %v", err)
	}
	tt.Frame()
	if len(openedExternal) != 1 || openedExternal[0] != wantPath || len(openedPreview) != 0 {
		t.Fatalf("external open = %v preview = %v, want external=[%q] preview=[]", openedExternal, openedPreview, wantPath)
	}
	if err := tt.Click("Open " + wantPath); err != nil {
		t.Fatalf("click tool row .gemini file link: %v", err)
	}
	tt.Frame()
	if len(openedExternal) != 2 || openedExternal[1] != wantPath || len(openedPreview) != 0 {
		t.Fatalf("tool link external open = %v preview = %v", openedExternal, openedPreview)
	}
	assertReactiveClean(t, tt)
}

func TestChatSendMessageJumpsImmediatelyToBottom(t *testing.T) {
	state := NewSessionState("s-send-scroll", "Send Scroll")
	for i := 1; i <= 24; i++ {
		role := RoleUser
		if i%2 == 0 {
			role = RoleAssistant
		}
		state.AppendRow(NewMessageRow(
			fmt.Sprintf("m-%d", i),
			fmt.Sprintf("t-%d", (i+1)/2),
			role,
			fmt.Sprintf("Historical message %d\nSecond line of message %d\nThird line.", i, i),
			false,
		))
	}

	sendSeq := 0
	actions := &CallbackActions{
		OnSend: func(p SendPayload) {
			sendSeq++
			id := fmt.Sprintf("u-sent-%d", sendSeq)
			state.AppendRow(NewMessageRow(id, "", RoleUser, p.Text, false))
			state.Busy.Set(true)
			state.ActivityLine.Set("处理中...")
			state.FollowingEnd.Set(true)
			state.ScrollToEnd()
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 620)
	defer tt.Close()
	tt.Frame()

	assertAtBottomWithRow := func(label, rowLabel string) {
		t.Helper()
		listRect, ok := tt.Find("Chat messages")
		if !ok {
			t.Fatalf("%s: Chat messages list not found", label)
		}
		rowRect, ok := tt.Find(rowLabel)
		if !ok {
			t.Fatalf("%s: sent row %q not rendered in viewport (y=%.1f maxY=%.1f)",
				label, rowLabel, state.Scroll.Y(), state.Scroll.MaxY())
		}
		if rowRect.Y+rowRect.H > listRect.Y+listRect.H+1 {
			t.Fatalf("%s: sent row %q bottom %.1f clipped below list bottom %.1f (y=%.1f maxY=%.1f)",
				label, rowLabel, rowRect.Y+rowRect.H, listRect.Y+listRect.H, state.Scroll.Y(), state.Scroll.MaxY())
		}
		if _, shown := tt.Find("Jump to latest"); shown {
			t.Fatalf("%s: Jump to latest button unexpectedly shown (y=%.1f maxY=%.1f)",
				label, state.Scroll.Y(), state.Scroll.MaxY())
		}
		if !state.FollowingEnd.Peek() {
			t.Fatalf("%s: expected FollowingEnd=true after send", label)
		}
		if dist := state.Scroll.MaxY() - state.Scroll.Y(); dist > 2 {
			t.Fatalf("%s: expected list at bottom after send, dist=%.1f (y=%.1f maxY=%.1f)",
				label, dist, state.Scroll.Y(), state.Scroll.MaxY())
		}
	}

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus Message input: %v", err)
	}
	state.Draft.Set("First freshly sent message\nwith a second line")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	assertAtBottomWithRow("at-bottom Enter send (1st frame)", "User message u-sent-1")

	reply := NewMessageRow("a-live-1", "t-live-1", RoleAssistant, "Starting reply...", true)
	state.AppendRow(reply)
	tt.Frame()
	reply.AppendText("\nLine 2\nLine 3\nLine 4\nLine 5\nLine 6")
	tt.Advance(time.Second)
	tt.Frame()
	assertAtBottomWithRow("streaming after send", "Message a-live-1")
	reply.MarkDone()
	state.Busy.Set(false)
	state.ActivityLine.Set("")
	tt.Frame()

	listRect, _ := tt.Find("Chat messages")
	cx, cy := listRect.X+listRect.W/2, listRect.Y+listRect.H/2
	for range 8 {
		tt.Wheel(ui.Point{X: cx, Y: cy}, 0, -240, true, 0)
		tt.Frame()
	}
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if state.FollowingEnd.Peek() {
		t.Fatal("expected FollowingEnd=false after scrolling up")
	}
	if _, shown := tt.Find("Jump to latest"); !shown {
		t.Fatal("expected Jump to latest button visible after scrolling up")
	}
	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("refocus Message input: %v", err)
	}
	state.Draft.Set("Second message sent while scrolled up")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	assertAtBottomWithRow("scrolled-up Enter send (1st frame)", "User message u-sent-2")
	state.Busy.Set(false)
	state.ActivityLine.Set("")
	tt.Frame()

	state.Draft.Set("Third message sent via click button")
	tt.Frame()
	if err := tt.Click("Send message"); err != nil {
		t.Fatalf("click Send message: %v", err)
	}
	assertAtBottomWithRow("at-bottom button send (1st frame)", "User message u-sent-3")
	assertReactiveClean(t, tt)
}

func TestTurnSummaryInlineDiffRendersFullWidthAndMergedHunks(t *testing.T) {
	var bodyA, bodyB strings.Builder
	bodyA.WriteString("--- a/pkg/demo.go\n+++ b/pkg/demo.go\n@@ -1,3 +1,33 @@\n package pkg\n")
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&bodyA, "+var lineA%02d = %d\n", i, i)
	}
	bodyA.WriteString(" func a() {}\n func b() {}\n")
	bodyB.WriteString("--- a/pkg/demo.go\n+++ b/pkg/demo.go\n@@ -60,2 +90,32 @@\n func c() {}\n")
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&bodyB, "+var lineB%02d = %d\n", i, i)
	}
	bodyB.WriteString(" func d() {}\n")
	multiPatch := bodyA.String() + "\n" + bodyB.String()

	tks := testChatTokens()
	ds := buildInlineDiffState(tks, resolveChatTokens(tks, DefaultFontScale), "pkg/demo.go", multiPatch)
	if ds == nil {
		t.Fatal("expected non-nil DiffState for multi-edit concatenated patch")
	}
	if len(ds.Hunks()) < 2 {
		t.Fatalf("merged patch hunks = %d, want >= 2", len(ds.Hunks()))
	}
	if lim := ExpandHeightLimitsFor(ExpandHeights{InlineDiff: ExpandHeightFull}); lim.InlineDiff != InlineDiffLargeMaxHeightPX {
		t.Fatalf("InlineDiff full must clamp to bounded large limit %.0f, got %.1f", InlineDiffLargeMaxHeightPX, lim.InlineDiff)
	}

	sampleColors := func(tt *ui.Tester, boxRect, listRect ui.Rect) int {
		img := tt.Image()
		x0 := max(int(boxRect.X)+10, int(listRect.X)+10)
		x1 := min(int(boxRect.X+boxRect.W)-10, int(listRect.X+listRect.W)-10)
		y0 := max(int(boxRect.Y)+10, int(listRect.Y)+10)
		y1 := min(int(boxRect.Y+boxRect.H)-10, int(listRect.Y+listRect.H)-10)
		colors := make(map[color.RGBA]struct{}, 32)
		for y := y0; y < y1; y += 2 {
			for x := x0; x < x1; x += 2 {
				colors[color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)] = struct{}{}
			}
		}
		return len(colors)
	}

	var compactH, largeH, fullClampedH float32
	for _, mode := range []ExpandHeight{ExpandHeightCompact, ExpandHeightLarge, ExpandHeightFull} {
		state := NewSessionState("s-diff-"+string(mode), "Inline Diff Mode")
		state.ExpandHeights.Set(ExpandHeights{
			Steps:      ExpandHeightLarge,
			Thinking:   ExpandHeightCompact,
			ToolOutput: ExpandHeightFull,
			InlineDiff: mode,
		})
		for i := 1; i <= 8; i++ {
			state.AppendRow(NewMessageRow(fmt.Sprintf("u-%d", i), fmt.Sprintf("t-%d", i), RoleUser, fmt.Sprintf("Prompt %d", i), false))
			state.AppendRow(NewMessageRow(fmt.Sprintf("a-%d", i), fmt.Sprintf("t-%d", i), RoleAssistant, fmt.Sprintf("Reply %d\nLine 2", i), false))
		}
		ans := NewMessageRow("a1", "t-last", RoleAssistant, "Updated demo.", false)
		ans.Done.Set(true)
		ans.TurnSummary = &TurnSummary{
			TurnID:         "t-last",
			Settled:        true,
			TotalAdditions: 60,
			Files: []DiffFileSummary{{
				Path:      "pkg/demo.go",
				Additions: 60,
				Patch:     multiPatch,
			}},
		}
		state.AppendRow(ans)

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: tks, State: state})
		}, 960, 1200)
		tt.Frame()
		if err := tt.Click("Diff pkg/demo.go"); err != nil {
			tt.Close()
			t.Fatalf("mode %q: click Diff pkg/demo.go: %v", mode, err)
		}
		tt.Advance(300 * time.Millisecond)
		state.ScrollToEnd()
		tt.Frame()

		rollupRect, okR := tt.Find("Turn diff rollup")
		boxRect, okB := tt.Find("Inline diff pkg/demo.go")
		if !okR || !okB || boxRect.W < 200 || boxRect.H < 100 {
			tt.Close()
			t.Fatalf("mode %q: unexpected Inline diff box okR=%v okB=%v rollup=%+v box=%+v", mode, okR, okB, rollupRect, boxRect)
		}
		if boxRect.W < rollupRect.W-4 {
			tt.Close()
			t.Fatalf("mode %q: expected flush full-bleed inline diff inside Turn diff rollup (boxW=%.1f rollupW=%.1f)", mode, boxRect.W, rollupRect.W)
		}
		if tt.HasText("@@ -1,3") || tt.HasText("@@ -60,2") {
			texts := tt.Texts()
			tt.Close()
			t.Fatalf("mode %q: inline diff must not render raw @@ hunk headers, texts=%v", mode, texts)
		}
		wantCap := InlineDiffLargeMaxHeightPX
		if mode == ExpandHeightCompact {
			wantCap = InlineDiffMaxHeightPX
		}
		if boxRect.H > wantCap+4 {
			tt.Close()
			t.Fatalf("mode %q: inline diff height %.1f exceeded bounded scroll cap %.1f", mode, boxRect.H, wantCap)
		}
		diffRect, okD := tt.Find("New text")
		if !okD || diffRect.W < boxRect.W-16 {
			tt.Close()
			t.Fatalf("mode %q: DiffView collapsed width ok=%v diffRect=%+v boxRect=%+v", mode, okD, diffRect, boxRect)
		}
		listRect, _ := tt.Find("Chat messages")
		if cnt := sampleColors(tt, boxRect, listRect); cnt < 8 {
			tt.Close()
			t.Fatalf("mode %q: inline diff painted blank/flat surface (uniqueColors=%d, rect=%+v)", mode, cnt, boxRect)
		}

		diffScroll := state.toolScrollState("a1:diff:pkg/demo.go")
		if diffScroll.MaxY() <= 0 {
			tt.Close()
			t.Fatalf("mode %q: expected scrollable diff container (maxY=%.1f)", mode, diffScroll.MaxY())
		}
		outerBefore := state.Scroll.Y()
		wheelPt := ui.Point{
			X: boxRect.X + boxRect.W/2,
			Y: boxRect.Y + boxRect.H/2,
		}
		tt.Wheel(wheelPt, 0, 180, true, 0)
		tt.Frame()
		if diffScroll.Y() <= 0 {
			tt.Close()
			t.Fatalf("mode %q: wheel inside inline diff did not scroll internal box (diffY=%.1f box=%+v list=%+v)",
				mode, diffScroll.Y(), boxRect, listRect)
		}
		if math.Abs(float64(state.Scroll.Y()-outerBefore)) > 2 {
			tt.Close()
			t.Fatalf("mode %q: wheel inside inline diff yanked outer chat scroll %.1f -> %.1f", mode, outerBefore, state.Scroll.Y())
		}
		if cnt := sampleColors(tt, boxRect, listRect); cnt < 8 {
			tt.Close()
			t.Fatalf("mode %q: scrolled inline diff painted blank (uniqueColors=%d)", mode, cnt)
		}

		switch mode {
		case ExpandHeightCompact:
			compactH = boxRect.H
		case ExpandHeightLarge:
			largeH = boxRect.H
		case ExpandHeightFull:
			fullClampedH = boxRect.H
		}
		assertReactiveClean(t, tt)
		tt.Close()
	}
	if largeH <= compactH+150 {
		t.Fatalf("expected large mode height %.1f > compact mode %.1f + 150", largeH, compactH)
	}
	if math.Abs(float64(fullClampedH-largeH)) > 2 {
		t.Fatalf("expected full mode height %.1f clamped to large mode %.1f", fullClampedH, largeH)
	}
}

func TestWorkRunScrollbarDoesNotOverlapStepChevrons(t *testing.T) {
	runCase := func(t *testing.T, crossRow bool) {
		state := NewSessionState("s-workrun-sb", "WorkRun Scrollbar Clearance")
		state.ExpandHeights.Set(ExpandHeightsUniform(ExpandHeightCompact))
		state.Busy.Set(true)
		state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Check files", false))
		blocks := make([]ToolBlock, 0, 12)
		for i := 1; i <= 12; i++ {
			blocks = append(blocks, ToolBlock{
				ID:     fmt.Sprintf("b%d", i),
				Kind:   "tool",
				Name:   "read_file",
				Path:   fmt.Sprintf("src/file-%02d.go", i),
				Line:   i * 10,
				Output: fmt.Sprintf("output-marker-%02d", i),
				Status: ToolStatusDone,
			})
		}
		var scrollKey, hdrLabel string
		if crossRow {
			for i, b := range blocks {
				r := NewMessageRow(fmt.Sprintf("w%d", i+1), "t1", RoleTool, "", false)
				r.Done.Set(true)
				r.Tools.Set([]ToolBlock{b})
				state.AppendRow(r)
			}
			scrollKey = "workrun:w1"
			hdrLabel = "Work run Read 12 files"
		} else {
			r := NewMessageRow("w1", "t1", RoleAssistant, "", true)
			r.SetTools(blocks)
			state.AppendRow(r)
			scrollKey = GroupToolBlocks("w1", blocks)[0].RunKey
			hdrLabel = "Tool run Read 12 files"
		}

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{
				Tokens:  testChatTokens(),
				State:   state,
				Actions: &CallbackActions{OnOpenFile: func(string, int) {}},
			})
		}, 960, 760)
		defer tt.Close()
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()

		workScroll := state.reasoningScrollState(scrollKey).scroll
		if workScroll.MaxY() <= 0 {
			t.Fatalf("expected scrollable bounded WorkRun (maxY=%.1f)", workScroll.MaxY())
		}
		hdrRect, okHdr := tt.Find(hdrLabel)
		rowRect, okRow := tt.Find("Tool block b12")
		if !okHdr || !okRow {
			t.Fatalf("Find failed: okHdr=%v okRow=%v texts=%v", okHdr, okRow, tt.Texts())
		}
		hdrRight := hdrRect.X + hdrRect.W
		rowRight := rowRect.X + rowRect.W
		if inset := hdrRight - rowRight; inset < workRunContentRightInsetPX-0.5 {
			t.Fatalf("step chevron row must be inset left of header edge by >= %.1fpx, got %.2f (hdrRight=%.1f rowRight=%.1f)",
				workRunContentRightInsetPX, inset, hdrRight, rowRight)
		}

		chevronPt := ui.Point{X: rowRight - 6, Y: rowRect.Y + rowRect.H/2}
		tt.MoveTo(chevronPt)
		tt.Frame()
		tt.ClickAt(chevronPt)
		tt.Advance(200 * time.Millisecond)
		tt.Frame()
		if !tt.HasText("output-marker-12") {
			t.Fatalf("clicking step chevron at (%.1f, %.1f) while scrollbar is shown must expand tool output, texts=%v",
				chevronPt.X, chevronPt.Y, tt.Texts())
		}
		tt.ClickAt(chevronPt)
		tt.Advance(200 * time.Millisecond)
		tt.Frame()

		scrollBefore := workScroll.Y()
		barX := hdrRight + workRunScrollbarRightOutsetPX - workRunScrollbarTrackWidthPX/2
		barTopY := hdrRect.Y + hdrRect.H + 14
		tt.MoveTo(ui.Point{X: barX, Y: barTopY})
		tt.Frame()
		tt.ClickAt(ui.Point{X: barX, Y: barTopY})
		tt.Frame()
		if workScroll.Y() >= scrollBefore-0.5 {
			t.Fatalf("clicking outset scrollbar track at x=%.1f (hdrRight=%.1f) did not scroll up: before=%.1f after=%.1f",
				barX, hdrRight, scrollBefore, workScroll.Y())
		}

		if err := tt.Click("Expand all steps"); err != nil {
			t.Fatalf("click Expand all steps: %v", err)
		}
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()
		unboundedRowRect, okUnb := tt.Find("Tool block b12")
		if !okUnb {
			t.Fatalf("Find Tool block b12 after unbounding failed")
		}
		if diff := math.Abs(float64((unboundedRowRect.X + unboundedRowRect.W) - rowRight)); diff > 0.5 {
			t.Fatalf("step row right edge shifted when toggling bounded->unbounded: bounded=%.2f unbounded=%.2f",
				rowRight, unboundedRowRect.X+unboundedRowRect.W)
		}
		assertReactiveClean(t, tt)
	}

	t.Run("cross-row-workrun", func(t *testing.T) { runCase(t, true) })
	t.Run("single-row-toolrun", func(t *testing.T) { runCase(t, false) })
}

func TestWorkRunRemainsBoundedAfterCloseReopenAndExpandAllSteps(t *testing.T) {
	zhToks := testChatTokens()
	zhToks.Locale = config.LocaleZhCN

	runCase := func(t *testing.T, crossRow bool) {
		state := NewSessionState("s-workrun-reopen", "WorkRun Reopen Bounded")
		state.ExpandHeights.Set(ExpandHeightsUniform(ExpandHeightCompact))
		state.Busy.Set(true)
		state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Inspect files", false))
		blocks := make([]ToolBlock, 0, 20)
		for i := 1; i <= 20; i++ {
			blocks = append(blocks, ToolBlock{
				ID:     fmt.Sprintf("b%d", i),
				Kind:   "tool",
				Name:   "read_file",
				Path:   fmt.Sprintf("src/step-%02d.go", i),
				Line:   i * 10,
				Output: fmt.Sprintf("out-%02d", i),
				Status: ToolStatusDone,
			})
		}
		var hdrLabel, msgLabel string
		if crossRow {
			for i, b := range blocks {
				r := NewMessageRow(fmt.Sprintf("w%d", i+1), "t1", RoleTool, "", false)
				r.Done.Set(true)
				r.Tools.Set([]ToolBlock{b})
				state.AppendRow(r)
			}
			hdrLabel = "Work run Read 20 files"
			msgLabel = "Message w1"
		} else {
			r := NewMessageRow("w1", "t1", RoleAssistant, "", true)
			r.SetTools(blocks)
			state.AppendRow(r)
			hdrLabel = "Tool run Read 20 files"
			msgLabel = "Message w1"
		}

		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{
				Tokens:  zhToks,
				State:   state,
				Actions: &CallbackActions{OnOpenFile: func(string, int) {}},
			})
		}, 900, 1400)
		defer tt.Close()
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()

		if !tt.HasExactText("展开全部步骤") {
			t.Fatalf("expected '展开全部步骤' below overflowing steps, texts=%v", tt.Texts())
		}
		expandBtnRect, okBtn := tt.Find("Expand all steps")
		lastRowRect, okLast := tt.Find("Tool block b20")
		if !okBtn || !okLast || expandBtnRect.Y < lastRowRect.Y {
			t.Fatalf("expected '展开全部步骤' below bottom-most step: btn=(%v,%+v) last=(%v,%+v)",
				okBtn, expandBtnRect, okLast, lastRowRect)
		}

		if err := tt.Click(hdrLabel); err != nil {
			t.Fatalf("close step summary: %v", err)
		}
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
		if err := tt.Click(hdrLabel); err != nil {
			t.Fatalf("reopen step summary: %v", err)
		}
		tt.Advance(300 * time.Millisecond)
		tt.Frame()

		reopenedCompact, ok := tt.Find(msgLabel)
		if !ok || reopenedCompact.H > WorkRunLiveMaxHeightPX+96 {
			t.Fatalf("reopened step run must remain bounded at compact height, ok=%v H=%.1f (limit=%.1f)",
				ok, reopenedCompact.H, WorkRunLiveMaxHeightPX+96)
		}
		if !tt.HasExactText("展开全部步骤") {
			t.Fatalf("reopened bounded step run must show '展开全部步骤', texts=%v", tt.Texts())
		}

		cur := state.ExpandHeights.Peek()
		cur.Steps = ExpandHeightLarge
		state.ExpandHeights.Set(cur)
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()
		reopenedLarge, ok := tt.Find(msgLabel)
		if !ok || reopenedLarge.H <= reopenedCompact.H+100 || reopenedLarge.H > WorkRunLiveLargeMaxHeightPX+96 {
			t.Fatalf("changing Steps height after reopen must resize step list: compact=%.1f large=%.1f",
				reopenedCompact.H, reopenedLarge.H)
		}

		cur.Steps = ExpandHeightCompact
		state.ExpandHeights.Set(cur)
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()

		if err := tt.Click("Expand all steps"); err != nil {
			t.Fatalf("click Expand all steps: %v", err)
		}
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()
		fullRect, ok := tt.Find(msgLabel)
		if !ok || fullRect.H <= reopenedCompact.H+200 {
			t.Fatalf("clicking '展开全部步骤' must expand full list: compact=%.1f full=%.1f",
				reopenedCompact.H, fullRect.H)
		}
		if !tt.HasExactText("收起") {
			t.Fatalf("expected '收起' button after expanding all steps, texts=%v", tt.Texts())
		}

		if err := tt.Click("Collapse steps"); err != nil {
			t.Fatalf("click Collapse steps: %v", err)
		}
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()
		collapsedBack, _ := tt.Find(msgLabel)
		if collapsedBack.H > WorkRunLiveMaxHeightPX+96 || !tt.HasExactText("展开全部步骤") {
			t.Fatalf("clicking '收起' must restore bounded height: H=%.1f texts=%v", collapsedBack.H, tt.Texts())
		}

		if err := tt.Click("Expand all steps"); err != nil {
			t.Fatalf("re-expand all steps: %v", err)
		}
		tt.Frame()
		if err := tt.Click(hdrLabel); err != nil {
			t.Fatalf("close after full expand: %v", err)
		}
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
		if err := tt.Click(hdrLabel); err != nil {
			t.Fatalf("reopen after full expand: %v", err)
		}
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
		resetRect, _ := tt.Find(msgLabel)
		if resetRect.H > WorkRunLiveMaxHeightPX+96 {
			t.Fatalf("close+reopen after full expand must reset to bounded height: H=%.1f", resetRect.H)
		}
		assertReactiveClean(t, tt)
	}

	t.Run("cross-row-workrun", func(t *testing.T) { runCase(t, true) })
	t.Run("single-row-toolrun", func(t *testing.T) { runCase(t, false) })

	t.Run("short-run-hides-expand-all-button", func(t *testing.T) {
		state := NewSessionState("s-workrun-short", "Short WorkRun")
		state.ExpandHeights.Set(ExpandHeightsUniform(ExpandHeightCompact))
		state.Busy.Set(true)
		state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Quick check", false))
		for i := 1; i <= 2; i++ {
			r := NewMessageRow(fmt.Sprintf("w%d", i), "t1", RoleTool, "", false)
			r.Done.Set(true)
			r.Tools.Set([]ToolBlock{{ID: fmt.Sprintf("b%d", i), Kind: "tool", Name: "read_file", Path: "a.go", Status: ToolStatusDone}})
			state.AppendRow(r)
		}
		tt := ui.NewTester(func() {
			ChatView(ChatViewProps{Tokens: zhToks, State: state})
		}, 900, 600)
		defer tt.Close()
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()
		if tt.HasText("展开全部步骤") || tt.HasText("Expand all steps") {
			t.Fatalf("short non-overflowing step run must not show '展开全部步骤', texts=%v", tt.Texts())
		}
		assertReactiveClean(t, tt)
	})
}

func TestModelSelectorProviderIconsAlignWithModelLabel(t *testing.T) {
	toks := testChatTokens()
	toks.Locale = config.LocaleZhCN
	uiTheme := theme.ToUIThemeWithRuler(toks.Palette, toks.Ruler)
	kit.ApplyUIFontTheme(uiTheme, toks.UIFont)

	cases := []struct {
		agent string
		model string
	}{
		{"agy", "Gemini Neon"},
		{"codex", "GPT-5.4"},
		{"pi", "Claude Sonnet"},
		{"claude", "Claude Opus"},
		{"opencode", "OpenCode"},
		{"agui", "AG-UI Agent"},
	}

	absDelta := func(v int) int {
		if v < 0 {
			return -v
		}
		return v
	}

	for _, tc := range cases {
		t.Run(tc.agent, func(t *testing.T) {
			st := NewSessionState("s-align-"+tc.agent, "Align")
			st.AgentID.Set(tc.agent)
			st.ModelID.Set("m-" + tc.agent)
			st.ModelLabel.Set(tc.model)

			tt := ui.NewTester(func() {
				ui.Themed(uiTheme).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
					ChatView(ChatViewProps{Tokens: toks, State: st})
				})
			}, 760, 260)
			defer tt.Close()
			tt.Frame()

			rect, ok := tt.Find("Model selector")
			if !ok {
				t.Fatal("Model selector button not found")
			}
			img := tt.Image()
			bg := img.RGBAAt(int(rect.X)+1, int(rect.Y)+1)
			measureY := func(x0, x1 int) (int, int) {
				minY, maxY := int(rect.Y+rect.H), int(rect.Y)
				for x := x0; x <= x1; x++ {
					for y := int(rect.Y); y < int(rect.Y+rect.H); y++ {
						c := img.RGBAAt(x, y)
						d := absDelta(int(c.R)-int(bg.R)) + absDelta(int(c.G)-int(bg.G)) + absDelta(int(c.B)-int(bg.B))
						if d > 35 {
							minY = min(minY, y)
							maxY = max(maxY, y)
						}
					}
				}
				return minY, maxY
			}
			iy0, iy1 := measureY(int(rect.X)+7, int(rect.X)+22)
			ty0, ty1 := measureY(int(rect.X)+25, int(rect.X)+35)
			if iy1 < iy0 || ty1 < ty0 {
				t.Fatalf("missing rendered ink for %s: icon=[%d..%d] cap=[%d..%d]", tc.agent, iy0, iy1, ty0, ty1)
			}
			iconH := iy1 - iy0 + 1
			if iconH < 10 || iconH > 14 {
				t.Fatalf("%s provider icon ink height = %d, want optically balanced in [10, 14]", tc.agent, iconH)
			}
			iconCY := float64(iy0+iy1) / 2.0
			capCY := float64(ty0+ty1) / 2.0
			if iconCY-capCY > 0.5 || capCY-iconCY > 0.5 {
				t.Fatalf("%s icon center %.2f misaligned with cap-height center %.2f (icon=[%d..%d] cap=[%d..%d])",
					tc.agent, iconCY, capCY, iy0, iy1, ty0, ty1)
			}
			assertReactiveClean(t, tt)
		})
	}
}

func TestFullSessionOutlineTracksUnloadedPrefixAndLiveAppends(t *testing.T) {
	state := NewSessionState("s-full-outline", "Full Outline")
	entries := make([]OutlineEntry, 0, 20)
	baseTS := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	for i := 1; i <= 20; i++ {
		entries = append(entries, NewOutlineEntry(
			fmt.Sprintf("u-%d", i),
			int64(i*10),
			RoleUser,
			fmt.Sprintf("Question %d", i),
			baseTS.Add(time.Duration(i)*time.Minute),
		))
	}
	tail := NewMessageRow("a-14", "t-14", RoleAssistant, "Earlier reply tail", false)
	state.AppendRow(tail)
	for i := 15; i <= 20; i++ {
		state.AppendRow(NewMessageRow(fmt.Sprintf("u-%d", i), fmt.Sprintf("t-%d", i), RoleUser, fmt.Sprintf("Question %d", i), false))
		state.AppendRow(NewMessageRow(fmt.Sprintf("a-%d", i), fmt.Sprintf("t-%d", i), RoleAssistant, fmt.Sprintf("Answer %d", i), false))
	}
	state.SetHistoryOutline(entries)

	if got := len(EffectiveOutline(state)); got != 20 {
		t.Fatalf("EffectiveOutline len = %d, want 20", got)
	}
	if ts := findEntryTimestamp(testChatTokens(), state, entries[0]); ts == "" {
		t.Fatal("expected timestamp for unloaded outline entry from CreatedAtUnix")
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 760, 480)
	defer tt.Close()
	tt.Frame()

	state.Scroll.ScrollTo(0, 0)
	tt.Frame()
	tt.Frame()
	idx := resolveActiveOutlineIndex(state, entries, false, 0, 1000, false)
	if idx != 13 {
		t.Fatalf("resolveActiveOutlineIndex at pre-u-15 tail = %d, want 13 (u-14)", idx)
	}

	state.AppendRow(NewMessageRow("u-21", "t-21", RoleUser, "Live follow-up", false))
	tt.Frame()
	updated := EffectiveOutline(state)
	if len(updated) != 21 || updated[20].MessageID != "u-21" {
		t.Fatalf("live user append did not update Outline: len=%d last=%+v", len(updated), updated[len(updated)-1])
	}
	assertReactiveClean(t, tt)
}

func TestMessageRailJumpListTracksHoveredTickAndStaysPinnedOnPanelEnter(t *testing.T) {
	state := NewSessionState("s-rail-hover-sync", "Rail Hover Sync")
	var jumped OutlineEntry
	actions := &CallbackActions{
		OnJumpToOutline: func(e OutlineEntry) { jumped = e },
	}
	entries := make([]OutlineEntry, 0, 87)
	baseTS := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 87; i++ {
		entries = append(entries, NewOutlineEntry(
			fmt.Sprintf("u-%d", i),
			int64(i),
			RoleUser,
			fmt.Sprintf("Prompt number %d", i),
			baseTS.Add(time.Duration(i)*time.Minute),
		))
	}
	state.SetHistoryOutline(entries)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 640)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	assertVisibleInPanel := func(msgID string) ui.Rect {
		t.Helper()
		panel, ok := tt.Find("Rail jump list")
		if !ok {
			t.Fatalf("expected Rail jump list open while checking %s", msgID)
		}
		row, ok := tt.Find("Jump " + msgID)
		if !ok {
			t.Fatalf("missing row Jump %s", msgID)
		}
		if row.Y < panel.Y || row.Y+row.H > panel.Y+panel.H {
			t.Fatalf("Jump %s rect %+v outside panel %+v", msgID, row, panel)
		}
		return row
	}

	bottomTick, ok := tt.Find("Rail item u-87")
	if !ok {
		t.Fatal("missing bottom tick Rail item u-87")
	}
	tt.MoveTo(ui.Point{X: bottomTick.X + bottomTick.W/2, Y: bottomTick.Y + bottomTick.H/2})
	tt.Frame()
	assertVisibleInPanel("u-87")
	if panel, ok := tt.Find("Rail jump list"); ok {
		if firstRow, ok := tt.Find("Jump u-1"); ok && firstRow.Y >= panel.Y {
			t.Fatalf("hovering bottom tick must scroll past u-1: first=%+v panel=%+v", firstRow, panel)
		}
	}

	ticks := SelectRailTicks(entries, 0, MaxVisibleRailTicks)
	midID := entries[ticks[len(ticks)/2]].MessageID
	midTick, ok := tt.Find("Rail item " + midID)
	if !ok {
		t.Fatalf("missing middle tick Rail item %s", midID)
	}
	tt.MoveTo(ui.Point{X: midTick.X + midTick.W/2, Y: midTick.Y + midTick.H/2})
	tt.Frame()
	midRow := assertVisibleInPanel(midID)

	tt.MoveTo(ui.Point{X: midRow.X + midRow.W/2, Y: midRow.Y + midRow.H/2})
	tt.Frame()
	assertVisibleInPanel(midID)
	if err := tt.Click("Jump " + midID); err != nil {
		t.Fatalf("click Jump %s: %v", midID, err)
	}
	tt.Frame()
	if jumped.MessageID != midID {
		t.Fatalf("expected click to jump to %s, got %+v", midID, jumped)
	}

	topTick, ok := tt.Find("Rail item u-1")
	if !ok {
		t.Fatal("missing top tick Rail item u-1")
	}
	tt.MoveTo(ui.Point{X: topTick.X + topTick.W/2, Y: topTick.Y + topTick.H/2})
	tt.Frame()
	assertVisibleInPanel("u-1")
	assertReactiveClean(t, tt)
}

func TestChatAltCommaPeriodStepsReasoningEffort(t *testing.T) {
	state := NewSessionState("s-effort-keys", "Effort Keys")
	state.AgentID.Set("codex")
	state.ModelID.Set("gpt-5.4")
	state.ModelLabel.Set("GPT-5.4")
	state.Effort.Set("medium")
	state.Models.Set([]ModelChoice{{
		AgentID:       "codex",
		ModelID:       "gpt-5.4",
		ModelLabel:    "GPT-5.4",
		Efforts:       []string{"low", "medium", "high", "xhigh"},
		DefaultEffort: "medium",
	}})
	var calls []string
	actions := &CallbackActions{
		OnSetModel: func(_, _, effort string, _ bool) {
			calls = append(calls, effort)
			state.Effort.Set(effort)
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 860, 600)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Key(ui.Alt, ui.KeyPeriod)
	tt.Frame()
	if got := state.Effort.Peek(); got != "high" {
		t.Fatalf("Alt+. from medium = %q, want high", got)
	}
	tt.Key(ui.Alt, ui.KeyPeriod)
	tt.Frame()
	if got := state.Effort.Peek(); got != "xhigh" {
		t.Fatalf("second Alt+. = %q, want xhigh", got)
	}
	tt.Key(ui.Alt, ui.KeyPeriod)
	tt.Frame()
	if got := state.Effort.Peek(); got != "xhigh" || len(calls) != 2 {
		t.Fatalf("Alt+. at max effort changed state: got=%q calls=%v", got, calls)
	}

	tt.Key(ui.Alt, ui.KeyComma)
	tt.Frame()
	if got := state.Effort.Peek(); got != "high" {
		t.Fatalf("Alt+, from xhigh = %q, want high", got)
	}
	tt.Key(ui.Alt, ui.KeyComma)
	tt.Frame()
	tt.Key(ui.Alt, ui.KeyComma)
	tt.Frame()
	if got := state.Effort.Peek(); got != "low" {
		t.Fatalf("Alt+, to min = %q, want low", got)
	}
	tt.Key(ui.Alt, ui.KeyComma)
	tt.Frame()
	if got := state.Effort.Peek(); got != "low" || len(calls) != 5 {
		t.Fatalf("Alt+, at min effort changed state: got=%q calls=%v", got, calls)
	}

	if !tt.CodeDown(ui.Alt, ui.CodePeriod) {
		t.Fatal("expected physical Alt+CodePeriod to be handled")
	}
	tt.Frame()
	if got := state.Effort.Peek(); got != "medium" {
		t.Fatalf("physical CodePeriod from low = %q, want medium", got)
	}
	if !tt.CodeDown(ui.Alt, ui.CodeComma) {
		t.Fatal("expected physical Alt+CodeComma to be handled")
	}
	tt.Frame()
	if got := state.Effort.Peek(); got != "low" {
		t.Fatalf("physical CodeComma from medium = %q, want low", got)
	}

	agyState := NewSessionState("s-effort-agy", "AGY Effort")
	agyState.AgentID.Set("agy")
	agyState.ModelID.Set("gemini-neon:high")
	agyState.Models.Set([]ModelChoice{{
		AgentID:       "agy",
		ModelID:       "gemini-neon",
		ModelLabel:    "Gemini Neon",
		Efforts:       []string{"low", "medium", "high", "xhigh"},
		DefaultEffort: "medium",
	}})
	var gotModel, gotEff string
	agyActions := &CallbackActions{
		OnSetModel: func(_, modelID, effort string, _ bool) {
			gotModel, gotEff = modelID, effort
			agyState.ModelID.Set(modelID)
			agyState.Effort.Set(effort)
		},
	}
	if eff, ok := StepReasoningEffort(agyState, agyActions, -1); !ok || eff != "medium" || gotModel != "gemini-neon" || gotEff != "medium" {
		t.Fatalf("suffixed AGY step = (%q, %v) model=%q eff=%q, want (medium, true) gemini-neon", eff, ok, gotModel, gotEff)
	}

	coldState := NewSessionState("s-effort-cold", "Cold Effort")
	coldState.AgentID.Set("agy")
	refreshed := false
	coldActions := &CallbackActions{
		OnRefreshModels: func(agentID string, _ bool) {
			refreshed = agentID == "agy"
		},
	}
	if _, ok := StepReasoningEffort(coldState, coldActions, 1); ok {
		t.Fatal("expected StepReasoningEffort on empty Models to defer until catalog arrives")
	}
	if !refreshed || coldState.TakePendingEffortStep() != 1 {
		t.Fatalf("cold effort step did not refresh/queue: refreshed=%v", refreshed)
	}
	assertReactiveClean(t, tt)
}

func TestSubagentNewestFirstOrderingAndLiveStepSummaryPopoverAndCards(t *testing.T) {
	tk := testChatTokens()
	sub1 := NewSessionState("sub-1", "Older Worker")
	sub2 := NewSessionState("sub-2", "Newer Worker")
	sub2.AppendRow(NewMessageRow("u1", "t0", RoleUser, "Initial long prompt text", false))

	workers := []WorkerEntry{
		{ID: "w-old", Name: "Older Worker", Status: "done", Summary: "Finished old task", Transcript: sub1},
		{ID: "w-new", Name: "Newer Worker", Status: "running", Summary: "Initial long prompt text", Transcript: sub2},
	}

	tree := buildWorkerTreeRows(workers)
	if len(tree) != 2 || tree[0].entry.ID != "w-new" || tree[1].entry.ID != "w-old" {
		t.Fatalf("buildWorkerTreeRows must order newest first, got %+v", tree)
	}
	grouped := orderWorkersGrouped([]WorkerEntry{
		{ID: "r1", Name: "First Running", Status: "running"},
		{ID: "r2", Name: "Second Running", Status: "running"},
	})
	if len(grouped) != 2 || grouped[0].ID != "r2" || grouped[1].ID != "r1" {
		t.Fatalf("orderWorkersGrouped must order newest first within running group, got %+v", grouped)
	}

	if got := deriveWorkerStepSummary(tk, workers[1]); got == "" || got == "Running" {
		t.Fatalf("running worker step summary should show active working label, got %q", got)
	}
	if got := deriveWorkerCardSubtitle(tk, workers[1]); got == "Initial long prompt text" {
		t.Fatalf("running worker card subtitle should show live working step, not raw initial prompt: %q", got)
	}

	toolRow := NewMessageRow("tc-1", "t1", RoleTool, "", false)
	toolRow.SetTools([]ToolBlock{{
		ID:     "tc-1",
		Name:   "read_file",
		Path:   "auth/token.go",
		Status: ToolStatusRunning,
	}})
	sub2.AppendRow(toolRow)

	state := NewSessionState("s-sub-live-ui", "Parent")
	state.Workers.Set(workers)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: tk, State: state})
	}, 900, 560)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Worker dock roster"); err != nil {
		t.Fatalf("click Worker dock roster: %v", err)
	}
	tt.Frame()
	if !tt.HasText("token.go") {
		t.Fatalf("expected dock popover to display live tool step target token.go, texts=%v", tt.Texts())
	}
	if tt.HasText("Running") {
		t.Fatalf("dock popover should replace generic Running text with live step summary, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)

	ttPanel := ui.NewTester(func() {
		RenderSubagentPanel(SubagentPanelProps{Tokens: tk, State: state})
	}, 420, 420)
	defer ttPanel.Close()
	ttPanel.Frame()

	newRect, okNew := ttPanel.Find("Inspect subagent Newer Worker")
	oldRect, okOld := ttPanel.Find("Inspect subagent Older Worker")
	if !okNew || !okOld || newRect.Y >= oldRect.Y {
		t.Fatalf("expected Newer Worker card above Older Worker card: new=%+v(%v) old=%+v(%v)", newRect, okNew, oldRect, okOld)
	}
	if !ttPanel.HasText("token.go") {
		t.Fatalf("expected sidebar card subtitle to show live tool step token.go, texts=%v", ttPanel.Texts())
	}
	assertReactiveClean(t, ttPanel)
}

func TestToolOutputExpandStaysAnchoredAndBottomCollapseFoldsBack(t *testing.T) {
	makeBigOutput := func(lines int) string {
		var b strings.Builder
		for i := 1; i <= lines; i++ {
			fmt.Fprintf(&b, "line %03d: command output payload\n", i)
		}
		return b.String()
	}

	state := NewSessionState("s-tool-anchor", "Tool Anchor")
	state.Busy.Set(true)
	state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "run checks", false))
	for i := 1; i <= 6; i++ {
		r := NewMessageRow(fmt.Sprintf("w%d", i), "t1", RoleTool, "", false)
		r.SetTools([]ToolBlock{{
			ID:      fmt.Sprintf("tb%d", i),
			Kind:    "tool",
			Name:    "bash",
			Command: fmt.Sprintf("cmd-%d", i),
			Output:  makeBigOutput(45),
			Status:  ToolStatusDone,
		}})
		state.AppendRow(r)
	}
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 900, 700)
	defer tt.Close()
	tt.Frame()
	tt.Advance(200 * time.Millisecond)

	before, ok := tt.Find("Ran cmd-5")
	if !ok {
		t.Fatalf("expected Ran cmd-5 trigger before expand, texts=%v", tt.Texts())
	}
	if err := tt.Click("Ran cmd-5"); err != nil {
		t.Fatalf("click Ran cmd-5: %v", err)
	}
	tt.Advance(350 * time.Millisecond)
	after, ok := tt.Find("Ran cmd-5")
	if !ok || math.Abs(float64(after.Y-before.Y)) > 1 {
		t.Fatalf("expanding command output shifted trigger from Y=%.1f to Y=%.1f (ok=%v)", before.Y, after.Y, ok)
	}
	workScroll := state.reasoningScrollState("workrun:w1").scroll
	if workScroll.Y() > 1 {
		t.Fatalf("expected live WorkRun scroll to stay anchored at top, got Y=%.1f MaxY=%.1f", workScroll.Y(), workScroll.MaxY())
	}
	workScroll.ScrollTo(0, workScroll.MaxY())
	state.Scroll.ScrollTo(0, state.Scroll.MaxY())
	tt.Frame()
	if _, okBtn := tt.Find("Collapse output tb5"); !okBtn {
		t.Fatalf("expected bottom Collapse output tb5 button inside expanded drawer, texts=%v", tt.Texts())
	}
	if err := tt.Click("Collapse output tb5"); err != nil {
		t.Fatalf("click bottom Collapse output tb5: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	if _, okBtn := tt.Find("Collapse output tb5"); okBtn {
		t.Fatal("expected command output drawer to collapse after clicking bottom Collapse button")
	}
	trAfterWorkCollapse, okAfterWork := tt.Find("Ran cmd-5")
	if !okAfterWork || trAfterWorkCollapse.Y < 0 || trAfterWorkCollapse.Y > 650 {
		t.Fatalf("expected bottom Collapse in WorkRun to keep Ran cmd-5 in view, got ok=%v rect=%+v", okAfterWork, trAfterWorkCollapse)
	}
	assertReactiveClean(t, tt)

	fullState := NewSessionState("s-tool-full-collapse", "Full Collapse")
	fullState.ExpandHeights.Set(ExpandHeights{
		Steps:      ExpandHeightFull,
		Thinking:   ExpandHeightCompact,
		ToolOutput: ExpandHeightFull,
		InlineDiff: ExpandHeightLarge,
	})
	fullState.AppendRow(NewMessageRow("u1", "t1", RoleUser, "run huge", false))
	bigRow := NewMessageRow("w1", "t1", RoleTool, "", false)
	bigRow.SetTools([]ToolBlock{{
		ID:      "tb-big",
		Kind:    "tool",
		Name:    "bash",
		Command: "huge-cmd",
		Output:  makeBigOutput(100),
		Status:  ToolStatusDone,
	}})
	fullState.AppendRow(bigRow)
	for i := 1; i <= 12; i++ {
		fullState.AppendRow(NewMessageRow(
			fmt.Sprintf("a%d", i),
			fmt.Sprintf("t%d", i+1),
			RoleAssistant,
			fmt.Sprintf("follow-up %d\nline 2\nline 3", i),
			false,
		))
	}
	ttFull := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: fullState})
	}, 900, 700)
	defer ttFull.Close()
	ttFull.Frame()
	fullState.Scroll.ScrollTo(0, 0)
	ttFull.Frame()
	if err := ttFull.Click("Ran huge-cmd"); err != nil {
		t.Fatalf("click Ran huge-cmd: %v", err)
	}
	ttFull.Advance(300 * time.Millisecond)
	btnRect, okBtn := ttFull.Find("Collapse output tb-big")
	for step := 0; step < 60 && (!okBtn || btnRect.Y > 450 || btnRect.Y < 40); step++ {
		fullState.Scroll.ScrollTo(0, fullState.Scroll.Y()+120)
		ttFull.Frame()
		btnRect, okBtn = ttFull.Find("Collapse output tb-big")
	}
	if !okBtn {
		t.Fatal("failed to scroll bottom Collapse output tb-big button into view")
	}
	if err := ttFull.Click("Collapse output tb-big"); err != nil {
		t.Fatalf("click bottom Collapse output tb-big: %v", err)
	}
	ttFull.Advance(300 * time.Millisecond)
	if _, stillOpen := ttFull.Find("Collapse output tb-big"); stillOpen {
		t.Fatal("expected full-height output drawer to collapse after bottom button click")
	}
	trAfter, okTr := ttFull.Find("Ran huge-cmd")
	if !okTr || trAfter.Y < 0 || trAfter.Y > 650 {
		t.Fatalf("expected bottom Collapse to restore Ran huge-cmd into view, got ok=%v rect=%+v", okTr, trAfter)
	}
	assertReactiveClean(t, ttFull)
}

func TestStepDiffCountsClickOpensDiffWithoutTriggeringPreview(t *testing.T) {
	state := NewSessionState("s-step-diff", "Step Diff")
	path := `D:\dev\NeoWarp\desktop\workbench.go`
	row := NewMessageRow("a-edit", "t1", RoleAssistant, "", false)
	row.SetTools([]ToolBlock{{
		ID:        "tb-edit-1",
		Name:      "edit_file",
		Status:    ToolStatusDone,
		Path:      path,
		Additions: 12,
		Deletions: 4,
		DiffPatch: "--- a/desktop/workbench.go\n+++ b/desktop/workbench.go\n@@ -1,2 +1,2 @@\n-old\n+new\n",
	}})
	state.AppendRow(NewMessageRow("u1", "t1", RoleUser, "Edit file", false))
	state.AppendRow(row)

	var openedFiles []string
	var openedDiffs []string
	actions := &CallbackActions{
		OnOpenFile: func(p string, _ int) { openedFiles = append(openedFiles, p) },
		OnOpenDiff: func(p string) { openedDiffs = append(openedDiffs, p) },
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 600)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Open diff " + path); err != nil {
		t.Fatalf("click diff counts button: %v", err)
	}
	tt.Frame()
	if len(openedDiffs) != 1 || openedDiffs[0] != path || len(openedFiles) != 0 {
		t.Fatalf("diff click = diffs:%v files:%v, want diffs:[%q] files:[]", openedDiffs, openedFiles, path)
	}

	if err := tt.Click("Open " + path); err != nil {
		t.Fatalf("click file preview button: %v", err)
	}
	tt.Frame()
	if len(openedFiles) != 1 || openedFiles[0] != path || len(openedDiffs) != 1 {
		t.Fatalf("file click = diffs:%v files:%v, want diffs:[%q] files:[%q]", openedDiffs, openedFiles, path, path)
	}
	assertReactiveClean(t, tt)
}

func TestDeferOlderAutoLoadShowsManualButtonAndResumesNormalPaging(t *testing.T) {
	state := NewSessionState("s-defer-tail", "Resumed")
	state.DeferOlderAutoLoad.Set(true)
	rows := []*MessageRow{
		NewMessageRow("m1", "t1", RoleAssistant, "Msg 1", false),
		NewMessageRow("m2", "t2", RoleUser, "Msg 2", false),
		NewMessageRow("m3", "t2", RoleAssistant, "Msg 3", false),
		NewMessageRow("m4", "t3", RoleUser, "Msg 4", false),
		NewMessageRow("m5", "t3", RoleAssistant, "Msg 5", false),
	}
	state.PrependHistory(rows, true, "42")

	var calls []string
	actions := &CallbackActions{
		OnLoadOlderHistory: func(cursor string, limit int) {
			calls = append(calls, fmt.Sprintf("%s:%d", cursor, limit))
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state, Actions: actions})
	}, 900, 680)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	if len(calls) != 0 {
		t.Fatalf("DeferOlderAutoLoad must suppress initial auto backfill, got calls=%v", calls)
	}
	if _, ok := tt.Find("Load earlier messages"); !ok {
		t.Fatalf("expected manual Load earlier messages button while deferred; texts=%v", tt.Texts())
	}

	if err := tt.Click("Load earlier messages"); err != nil {
		t.Fatalf("click Load earlier messages: %v", err)
	}
	tt.Frame()
	if state.DeferOlderAutoLoad.Peek() {
		t.Fatal("expected DeferOlderAutoLoad cleared after clicking Load earlier messages")
	}
	wantCall := fmt.Sprintf("42:%d", DefaultHistoryPageItems)
	if len(calls) != 1 || calls[0] != wantCall {
		t.Fatalf("older load calls = %v, want [%s]", calls, wantCall)
	}
	assertReactiveClean(t, tt)
}

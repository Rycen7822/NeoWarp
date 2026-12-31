package swarm

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"weak"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/chat/swarm/bloub"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/egoist/mygo/ui"
)

func sampleSwarmSnapshot() swarmcore.Snapshot {
	return swarmcore.Snapshot{
		HasSwarm:        true,
		Revision:        3,
		Version:         1,
		SwarmID:         "swarm-ui-test",
		Title:           "Pure Go Super-Swarm Refactor",
		Status:          swarmcore.StatusLive,
		HasPlan:         true,
		Goal:            swarmcore.Goal{Title: "Pure Go v2", Line: "Clean-room rewrite with parity."},
		TasksDone:       2,
		TasksTotal:      4,
		InReviewCount:   1,
		OpenThreads:     1,
		ActiveCount:     1,
		StandingByCount: 1,
		RetiredCount:    2,
		TotalPosts:      4,
		DurationSec:     3665,
		AllMentionPosts: 1,
		Threads: []swarmcore.Thread{
			{
				ID:        "t-wave3",
				Title:     "Wave 3 Finish",
				Goal:      "Land embedded WebUI.",
				Status:    "moving",
				Done:      0,
				Total:     2,
				NowAction: "Read server.go",
				Tasks: []swarmcore.TaskItem{
					{Member: "w3-web", Title: "Build WebUI", Status: "running", InReview: true, CurrentAction: "Read server.go"},
					{Member: "merge-shepherd", Title: "Merge worktrees", Status: "standing_by"},
				},
			},
			{
				ID:      "other",
				Title:   "Other",
				Status:  "done",
				Done:    2,
				Total:   2,
				IsOther: true,
				Tasks: []swarmcore.TaskItem{
					{Member: "old-a", Title: "Core schema", Status: "done"},
					{Member: "old-b", Title: "CLI flags", Status: "done"},
				},
			},
		},
		Members: []swarmcore.Member{
			{
				Name: "coordinator", ConversationID: "c-0", Role: "coordinator",
				Group: swarmcore.GroupCoordinator, Model: "gemini-4-neon-xhigh",
				LastPostSeq: 4, LastReadSeq: 2, LastPostPreview: "Assigned wave 3",
			},
			{
				Name: "w3-web", ConversationID: "c-1", Role: "worker",
				Group: swarmcore.GroupActive, Model: "gemini-4-neon-high",
				WorkspaceMode: "share", WorkspacePath: "…/8eda/swarm-w3-web",
				TaskTitle: "Build WebUI", CurrentAction: "Read server.go",
				InReview: true, LastPostSeq: 3,
			},
			{
				Name: "merge-shepherd", ConversationID: "c-2", Role: "worker",
				Group: swarmcore.GroupStandingBy, Model: "gemini-4-neon-high",
				TaskTitle: "Merge worktrees", LastPostSeq: 2, LastPostPreview: "[landed] core",
			},
			{
				Name: "old-a", ConversationID: "c-3", Role: "worker",
				Group: swarmcore.GroupRetired, Model: "gemini-4-neon-high",
				TaskTitle: "Core schema", LastPostSeq: 1,
			},
			{
				Name: "old-b", ConversationID: "c-4", Role: "worker",
				Group: swarmcore.GroupRetired, Model: "gemini-4-neon-high",
				TaskTitle: "CLI flags", LastPostSeq: 1,
			},
		},
		Posts: []swarmcore.Post{
			{
				Seq: 1, Agent: "coordinator", Recipients: []string{"w3-web"},
				Text: "@w3-web Build WebUI", Time: "2026-12-25 18:00:00", Kind: "brief",
			},
			{
				Seq: 2, Agent: "merge-shepherd", Recipients: []string{"coordinator"},
				Text: "@coordinator [landed] core", Time: "2026-12-25 18:30:00",
			},
			{
				Seq: 3, Agent: "w3-web", Recipients: []string{"merge-shepherd"},
				Text: "@merge-shepherd [ready] tests=PASS", Time: "2026-12-25 18:45:00",
			},
			{
				Seq: 4, Agent: "coordinator", Recipients: []string{"merge-shepherd"},
				Text: "@merge-shepherd @all ship it", Time: "2026-12-25 19:01:05", HasAllMention: true,
			},
		},
	}
}

func TestSwarmPanelRendersTabsAndOpensWorkerDetail(t *testing.T) {
	st := NewPanelState("sess-1")
	st.ApplySnapshot(sampleSwarmSnapshot())
	selected := ""

	tt := ui.NewTester(func() {
		RenderPanel(PanelProps{
			Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
			State:  st,
			Actions: Actions{
				OnSelectWorker: func(name string) { selected = name },
			},
		})
	}, 420, 760)
	tt.Frame()

	st.ActiveTab.Set(TabBoard)
	tt.Frame()

	st.ActiveTab.Set(TabMembers)
	st.RetiredExpanded.Set(true)
	tt.Frame()

	selectWorkerAction(st, Actions{OnSelectWorker: func(name string) { selected = name }}, "w3-web")
	st.WorkerTranscript.Set(swarmcore.WorkerTranscriptPage{
		WorkerID:   "c-1",
		WorkerName: "w3-web",
		Model:      "gemini-4-neon-high",
		Items: []swarmcore.WorkerStepItem{
			{StepIndex: 0, Kind: "assignment", Text: "Build WebUI"},
			{StepIndex: 1, Kind: "thinking", Thinking: "Checking handlers"},
			{StepIndex: 1, Kind: "tool_call", ToolName: "read_file", ToolInput: `{"Path":"server.go"}`},
			{StepIndex: 2, Kind: "tool_result", ToolOutput: "package server"},
			{StepIndex: 3, Kind: "message", Text: "Done."},
		},
	})
	tt.Frame()

	if selected != "w3-web" {
		t.Fatalf("selected worker = %q, want w3-web", selected)
	}
	st.CloseWorker()
	tt.Frame()
	if st.SelectedWorker.Peek() != "" {
		t.Fatalf("expected SelectedWorker cleared after CloseWorker")
	}

	st.ActiveTab.Set(TabGraph)
	st.GraphMode.Set(GraphHive)
	tt.Frame()

	st.GraphMode.Set(GraphMentions)
	st.GraphHideInactive.Set(false)
	st.GraphExpandAll.Set(true)
	st.GraphSeq.Set(3)
	st.GraphLive.Set(false)
	tt.Frame()

	snap := sampleSwarmSnapshot()
	hive := swarmcore.BuildHiveGraph(snap, 3)
	hl := computeHiveLayout(hive)
	if len(hl.cells) != 2 {
		t.Fatalf("hive layout cells at seq=3 = %d, want 2 (timeline growth)", len(hl.cells))
	}
	hiveFull := swarmcore.BuildHiveGraph(snap, 4)
	hlFull := computeHiveLayout(hiveFull)
	if len(hlFull.cells) != 3 {
		t.Fatalf("hive layout cells at full seq = %d, want 3", len(hlFull.cells))
	}
	if hit, ok := hlFull.hitTestMember(hlFull.cells[0].cx, hlFull.cells[0].cy); !ok || hit != "coordinator" {
		t.Fatalf("hive coordinator hit = (%q, %v), want coordinator", hit, ok)
	}

	for _, nThreads := range []int{1, 2, 3, 4, 5, 6, 7, 10} {
		g := swarmcore.HiveGraph{
			Cells: []swarmcore.HiveCell{{ID: "coordinator", IsCoordinator: true}},
		}
		for i := 0; i < nThreads; i++ {
			g.Cells = append(g.Cells, swarmcore.HiveCell{
				ID:    "t-" + string(rune('a'+i)),
				Title: "Thread",
				Members: []swarmcore.HiveMemberDot{
					{Name: "m1", Group: swarmcore.GroupActive},
					{Name: "m2", Group: swarmcore.GroupActive},
					{Name: "m3", Group: swarmcore.GroupActive},
				},
			})
		}
		ly := computeHiveLayout(g)
		if len(ly.cells) != nThreads+1 {
			t.Fatalf("nThreads=%d: got %d cells", nThreads, len(ly.cells))
		}
		for a := 0; a < len(ly.cells); a++ {
			for b := a + 1; b < len(ly.cells); b++ {
				dx := ly.cells[a].cx - ly.cells[b].cx
				dy := ly.cells[a].cy - ly.cells[b].cy
				if dx*dx+dy*dy < 150*150 {
					t.Fatalf("nThreads=%d: hexes %d and %d overlap (dist2=%.1f)", nThreads, a, b, dx*dx+dy*dy)
				}
			}
		}
		if len(ly.cells[1].dots) != 3 || ly.cells[1].dots[0].cy != ly.cells[1].dots[1].cy || ly.cells[1].dots[2].cy <= ly.cells[1].dots[0].cy {
			t.Fatalf("expected 3-member hex to use 2+1 triangle layout: %+v", ly.cells[1].dots)
		}
	}

	mg := swarmcore.BuildMentionsGraph(snap, swarmcore.GraphOptions{MaxSeq: 4, ExpandAll: true})
	ml := computeMentionsLayout(mg)
	if len(ml.nodes) != 5 || len(ml.edges) == 0 {
		t.Fatalf("mentions layout nodes=%d edges=%d", len(ml.nodes), len(ml.edges))
	}
	if hit, ok := ml.hitTestNode(ml.nodes[0].cx, ml.nodes[0].cy); !ok || hit != ml.nodes[0].node.Name {
		t.Fatalf("mentions hit = (%q, %v), want %q", hit, ok, ml.nodes[0].node.Name)
	}
	svg := ExportMentionsSVG(mg, kit.ResolveTokensOrDefault(kit.Tokens{}).Palette)
	if len(svg) < 60 || svg[:4] != "<svg" {
		t.Fatalf("unexpected exported SVG: %.60s", svg)
	}
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
}

func TestOpenWorkerClearsOnSwitchAndPreservesSameWorker(t *testing.T) {
	st := NewPanelState("sess-worker-switch")
	st.ApplySnapshot(sampleSwarmSnapshot())

	pageA := swarmcore.WorkerTranscriptPage{
		WorkerID:   "c-1",
		WorkerName: "w3-web",
		Model:      "gemini-4-neon-high",
		Items: []swarmcore.WorkerStepItem{
			{StepIndex: 1, Kind: "message", Text: "Worker A output marker"},
		},
	}

	tt := ui.NewTester(func() {
		RenderPanel(PanelProps{
			Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
			State:  st,
		})
	}, 420, 640)

	st.OpenWorker("w3-web")
	st.WorkerTranscript.Set(pageA)
	st.WorkerError.Set("temporary warning")
	tt.Frame()

	st.OpenWorker("w3-web")
	if got := st.WorkerTranscript.Peek(); len(got.Items) != 1 || got.WorkerName != "w3-web" {
		t.Fatalf("expected reopening same active worker to preserve transcript, got %+v", got)
	}
	if got := st.WorkerError.Peek(); got != "temporary warning" {
		t.Fatalf("expected reopening same active worker to preserve error, got %q", got)
	}

	st.CloseWorker()
	st.OpenWorker("w3-web")
	if got := st.WorkerTranscript.Peek(); len(got.Items) != 1 || got.WorkerName != "w3-web" {
		t.Fatalf("expected reopening same worker after close to preserve transcript, got %+v", got)
	}
	if got := st.WorkerError.Peek(); got != "temporary warning" {
		t.Fatalf("expected reopening same worker after close to preserve error, got %q", got)
	}

	st.WorkerError.Set("")
	tt.Frame()
	if !tt.HasText("Worker A output marker") {
		t.Fatalf("expected worker A transcript text rendered")
	}

	st.OpenWorker("merge-shepherd")
	if got := st.WorkerTranscript.Peek(); len(got.Items) != 0 || got.WorkerName != "" {
		t.Fatalf("expected switching worker to clear WorkerTranscript, got %+v", got)
	}
	if got := st.WorkerError.Peek(); got != "" {
		t.Fatalf("expected switching worker to clear WorkerError, got %q", got)
	}
	st.WorkerError.Set("transcript load failed")
	tt.Frame()
	if tt.HasText("Worker A output marker") {
		t.Fatalf("stale transcript from previous worker must not remain visible after switch/error")
	}
	if !tt.HasText("transcript load failed") {
		t.Fatalf("expected WorkerError text rendered after load failure")
	}

	st.CloseWorker()
	st.OpenWorker("old-a")
	if got := st.WorkerError.Peek(); got != "" {
		t.Fatalf("expected switching worker after close to clear WorkerError, got %q", got)
	}

	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
}

func TestBoardAutoFollowPausesOnScrollUpAndShowMoreDoesNotYank(t *testing.T) {
	st := NewPanelState("sess-board-scroll")
	snap := sampleSwarmSnapshot()
	snap.Posts = nil
	longBody := strings.Repeat("Detailed board update line for testing scroll stability. ", 12) + "EXPANDED_TAIL_MARKER"
	for i := 1; i <= 12; i++ {
		body := fmt.Sprintf("Board post number %d with enough text to occupy vertical space in the viewport.", i)
		if i == 2 || i == 11 {
			body = longBody
		}
		snap.Posts = append(snap.Posts, swarmcore.Post{
			Seq:   i,
			Agent: "w3-web",
			Text:  body,
			Time:  fmt.Sprintf("2026-12-25 18:%02d:00", i),
		})
	}
	snap.TotalPosts = len(snap.Posts)
	st.ApplySnapshot(snap)
	st.ActiveTab.Set(TabBoard)

	tt := ui.NewTester(func() {
		RenderPanel(PanelProps{
			Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
			State:  st,
		})
	}, 420, 360)
	tt.Frame()
	tt.Frame()

	maxY := st.BoardScroll.MaxY()
	if maxY <= 120 {
		t.Fatalf("expected scrollable board overflow, got maxY=%.1f", maxY)
	}
	if y := st.BoardScroll.Y(); y < maxY-1 {
		t.Fatalf("expected initial BoardFollow to scroll to bottom: y=%.1f maxY=%.1f", y, maxY)
	}
	if !st.BoardFollow.Peek() {
		t.Fatal("expected BoardFollow initially true")
	}

	tt.Scroll(ui.Point{X: 200, Y: 220}, 0, -140)
	tt.Frame()
	if st.BoardFollow.Peek() {
		t.Fatalf("expected scrolling up to pause BoardFollow (y=%.1f maxY=%.1f)", st.BoardScroll.Y(), st.BoardScroll.MaxY())
	}
	anchorBefore, okAnchor := tt.Find("#10 · 18:10")
	if !okAnchor {
		t.Fatalf("expected visible post #10 meta while scrolled up, texts=%v", tt.Texts())
	}

	snap.Revision++
	snap.Posts = append(snap.Posts, swarmcore.Post{
		Seq:   13,
		Agent: "coordinator",
		Text:  "New live post while scrolled up",
		Time:  "2026-12-25 18:13:00",
	})
	snap.TotalPosts = len(snap.Posts)
	st.ApplySnapshot(snap)
	tt.Frame()
	tt.Frame()
	anchorAfter, okAnchorAfter := tt.Find("#10 · 18:10")
	if !okAnchorAfter || math.Abs(float64(anchorAfter.Y-anchorBefore.Y)) > 1 {
		t.Fatalf("new post yanked scrolled-up board: before=%+v after=%+v (ok=%v)", anchorBefore, anchorAfter, okAnchorAfter)
	}
	if st.BoardFollow.Peek() {
		t.Fatal("expected BoardFollow to remain paused while scrolled up")
	}

	tt.Scroll(ui.Point{X: 200, Y: 220}, 0, 2000)
	tt.Frame()
	if !st.BoardFollow.Peek() {
		t.Fatalf("expected scrolling back to bottom to resume BoardFollow (y=%.1f maxY=%.1f)", st.BoardScroll.Y(), st.BoardScroll.MaxY())
	}

	post11Before, okP11 := tt.Find("#11 · 18:11")
	if !okP11 {
		t.Fatalf("expected post #11 meta visible before expand, texts=%v", tt.Texts())
	}
	if err := tt.Click("Toggle post #11"); err != nil {
		t.Fatalf("click Toggle post #11: %v", err)
	}
	tt.Frame()
	if !st.ExpandedPosts.Peek()[11] {
		t.Fatal("expected post #11 expanded after clicking Show more")
	}
	if !tt.HasText("EXPANDED_TAIL_MARKER") {
		t.Fatal("expected expanded post tail text to render")
	}
	post11After, okP11After := tt.Find("#11 · 18:11")
	if !okP11After || math.Abs(float64(post11After.Y-post11Before.Y)) > 1 {
		t.Fatalf("expanding Show more yanked scroll: before=%+v after=%+v (ok=%v)", post11Before, post11After, okP11After)
	}

	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
}

func TestBoardBriefsOnlyCheckboxUpdatesImmediatelyInPopover(t *testing.T) {
	st := NewPanelState("sess-board-briefs")
	st.ApplySnapshot(sampleSwarmSnapshot())
	st.ActiveTab.Set(TabBoard)

	tt := ui.NewTester(func() {
		RenderPanel(PanelProps{
			Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
			State:  st,
		})
	}, 420, 640)
	tt.Frame()

	if err := tt.Click("Filter board"); err != nil {
		t.Fatalf("open filter popover: %v", err)
	}
	tt.Frame()
	if !st.BoardFilterOpen.Peek() {
		t.Fatal("expected filter popover open")
	}
	if tt.Checked("Briefs only") {
		t.Fatal("expected Briefs only initially unchecked")
	}
	if _, ok := tt.Find("Briefs only checkmark"); ok {
		t.Fatal("expected Briefs only checkmark hidden initially")
	}

	if err := tt.Click("Briefs only"); err != nil {
		t.Fatalf("toggle Briefs only on: %v", err)
	}
	tt.Frame()
	if !st.BoardFilterOpen.Peek() {
		t.Fatal("expected filter popover to stay open after toggling Briefs only")
	}
	if !st.BoardBriefOnly.Peek() {
		t.Fatal("expected BoardBriefOnly true after click")
	}
	if !tt.Checked("Briefs only") {
		t.Fatal("expected Briefs only checked immediately without reopening popover")
	}
	if _, ok := tt.Find("Briefs only checkmark"); !ok {
		t.Fatal("expected Briefs only checkmark visible immediately without reopening popover")
	}
	if tt.HasText("ship it") {
		t.Fatal("expected non-brief post hidden when Briefs only is enabled")
	}

	if err := tt.Click("Briefs only"); err != nil {
		t.Fatalf("toggle Briefs only off: %v", err)
	}
	tt.Frame()
	if st.BoardBriefOnly.Peek() {
		t.Fatal("expected BoardBriefOnly false after second click")
	}
	if tt.Checked("Briefs only") {
		t.Fatal("expected Briefs only unchecked immediately")
	}
	if _, ok := tt.Find("Briefs only checkmark"); ok {
		t.Fatal("expected Briefs only checkmark hidden immediately after toggling off")
	}

	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
}

func TestTaskSpinnerStartAngleRotatesAndHonorsReduceMotion(t *testing.T) {
	a0 := taskSpinnerStartAngle(0, false)
	aQuarter := taskSpinnerStartAngle(taskSpinnerPeriodMS/4, false)
	aWrap := taskSpinnerStartAngle(taskSpinnerPeriodMS, false)
	if math.Abs((aQuarter-a0)-math.Pi/2) > 1e-6 {
		t.Fatalf("quarter revolution delta = %f, want pi/2", aQuarter-a0)
	}
	if math.Abs(aWrap-a0) > 1e-6 {
		t.Fatalf("full revolution did not wrap cleanly: a0=%f aWrap=%f", a0, aWrap)
	}
	if r := taskSpinnerStartAngle(taskSpinnerPeriodMS/3, true); math.Abs(r-(-math.Pi/2)) > 1e-6 {
		t.Fatalf("reduceMotion must keep spinner angle fixed at -pi/2, got %f", r)
	}
}

func TestGraphElapsedDurationTicksLiveAndFreezesWhenEnded(t *testing.T) {
	st := NewPanelState("sess-live-dur")
	snap := sampleSwarmSnapshot()
	start := time.Now().Add(-65 * time.Second).Truncate(time.Second)
	snap.Status = swarmcore.StatusLive
	snap.CreatedAt = start.UTC().Format(time.RFC3339)
	snap.DurationSec = 30
	snap.Posts = []swarmcore.Post{
		{Seq: 1, Agent: "coordinator", Text: "start", UnixSec: start.Add(10 * time.Second).Unix()},
		{Seq: 2, Agent: "w3-web", Text: "update", UnixSec: start.Add(30 * time.Second).Unix()},
	}
	snap.TotalPosts = 2
	st.ApplySnapshot(snap)
	st.ActiveTab.Set(TabGraph)

	tt := ui.NewTester(func() {
		RenderPanel(PanelProps{
			Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
			State:  st,
		})
	}, 420, 480)
	defer tt.Close()
	tt.Frame()

	initial := ""
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "posts over") {
			initial = txt
			break
		}
	}
	if initial == "" || strings.Contains(initial, "30s") {
		t.Fatalf("expected live elapsed duration beyond frozen 30s, got %q (texts=%v)", initial, tt.Texts())
	}

	tt.Advance(3 * time.Second)
	tt.Frame()
	afterTick := ""
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "posts over") {
			afterTick = txt
			break
		}
	}
	if afterTick == "" || afterTick == initial {
		t.Fatalf("expected live elapsed duration to tick forward: before=%q after=%q", initial, afterTick)
	}

	snap.Revision++
	snap.Status = swarmcore.StatusDone
	st.ApplySnapshot(snap)
	tt.Frame()
	tt.Advance(3 * time.Second)
	tt.Frame()
	if !tt.HasText("2 posts over 30s") {
		t.Fatalf("expected ended swarm elapsed duration to freeze at 30s, texts=%v", tt.Texts())
	}

	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
}

func TestWorkerDetailOpensAtBottomFoldsLikeMainChatAndPausesOnScrollUp(t *testing.T) {
	st := NewPanelState("sess-worker-chat-parity")
	st.ApplySnapshot(sampleSwarmSnapshot())

	exitZero := 0
	exitOne := 1
	items := []swarmcore.WorkerStepItem{
		{StepIndex: 0, Kind: "assignment", Role: "system", Text: "Verify performance commits and run all tests."},
	}
	for i := 1; i <= 8; i++ {
		base := i * 10
		ec := &exitZero
		if i%2 == 1 {
			ec = &exitOne
		}
		items = append(items,
			swarmcore.WorkerStepItem{
				StepIndex: base,
				Kind:      "thinking",
				Role:      "reasoning",
				Thinking:  fmt.Sprintf("Inspecting package batch %d carefully before running checks.", i),
			},
			swarmcore.WorkerStepItem{
				StepIndex: base,
				Kind:      "tool_call",
				Role:      "assistant",
				CallID:    fmt.Sprintf("%d:0", base),
				ToolName:  "read_file",
				ToolInput: fmt.Sprintf(`{"Path":"D:/dev/NeoWarp/file_%d.go","StartLine":10,"EndLine":45}`, i),
			},
			swarmcore.WorkerStepItem{
				StepIndex: base,
				Kind:      "tool_call",
				Role:      "assistant",
				CallID:    fmt.Sprintf("%d:1", base),
				ToolName:  "run_command",
				ToolInput: fmt.Sprintf(`{"CommandLine":"go test ./pkg%d/..."}`, i),
			},
			swarmcore.WorkerStepItem{
				StepIndex:  base + 1,
				Kind:       "tool_result",
				Role:       "tool",
				CallID:     fmt.Sprintf("%d", base+1),
				ToolOutput: fmt.Sprintf("package pkg%d contents", i),
			},
			swarmcore.WorkerStepItem{
				StepIndex:  base + 2,
				Kind:       "tool_result",
				Role:       "tool",
				CallID:     fmt.Sprintf("%d", base+2),
				ToolOutput: fmt.Sprintf("Command exited with code %d", i%2),
				ExitCode:   ec,
				IsError:    i%2 == 1,
			},
			swarmcore.WorkerStepItem{
				StepIndex: base + 3,
				Kind:      "message",
				Role:      "assistant",
				Text:      fmt.Sprintf("### Batch %d Summary\n\nVerified slice %d with full checks and zero regressions.", i, i),
			},
		)
	}
	items = append(items, swarmcore.WorkerStepItem{
		StepIndex: 999,
		Kind:      "message",
		Role:      "assistant",
		Text:      "FINAL_BOTTOM_WORKER_MARKER",
	})

	page := swarmcore.WorkerTranscriptPage{
		WorkerID:   "c-2",
		WorkerName: "merge-shepherd",
		Model:      "gemini-4-neon-high",
		Items:      items,
	}

	tt := ui.NewTester(func() {
		RenderPanel(PanelProps{
			Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
			State:  st,
		})
	}, 420, 360)
	defer tt.Close()

	st.OpenWorker("merge-shepherd")
	st.WorkerTranscript.Set(page)
	tt.Frame()
	tt.Frame()

	if gotRows := len(st.WorkerSession.Rows.Peek()); gotRows != 34 {
		t.Fatalf("expected 34 paired main-chat rows, got %d", gotRows)
	}
	if !tt.HasText("FINAL_BOTTOM_WORKER_MARKER") {
		t.Fatalf("expected bottom assistant message visible on open, texts=%v", tt.Texts())
	}
	maxY := st.WorkerScroll.MaxY()
	if maxY <= 80 {
		t.Fatalf("expected scrollable worker transcript, got maxY=%.1f", maxY)
	}
	if y := st.WorkerScroll.Y(); y < maxY-2 {
		t.Fatalf("expected worker detail to open scrolled to bottom: y=%.1f maxY=%.1f", y, maxY)
	}
	if !st.WorkerSession.FollowingEnd.Peek() {
		t.Fatal("expected WorkerSession.FollowingEnd true on open")
	}

	tt.Scroll(ui.Point{X: 200, Y: 200}, 0, -240)
	tt.Frame()
	tt.Frame()
	if st.WorkerSession.FollowingEnd.Peek() {
		t.Fatalf("expected scrolling up to pause worker FollowingEnd (y=%.1f maxY=%.1f)",
			st.WorkerScroll.Y(), st.WorkerScroll.MaxY())
	}
	yScrolledUp := st.WorkerScroll.Y()

	updated := page
	updated.Items = append(append([]swarmcore.WorkerStepItem(nil), page.Items...), swarmcore.WorkerStepItem{
		StepIndex: 1000,
		Kind:      "message",
		Role:      "assistant",
		Text:      "LATE_LIVE_WORKER_MESSAGE",
	})
	st.WorkerTranscript.Set(updated)
	tt.Frame()
	tt.Frame()
	if st.WorkerSession.FollowingEnd.Peek() {
		t.Fatal("expected FollowingEnd to stay paused while scrolled up on live update")
	}
	if st.WorkerScroll.Y() > yScrolledUp+40 {
		t.Fatalf("expected scrolled-up worker transcript not to yank to bottom: before=%.1f after=%.1f maxY=%.1f",
			yScrolledUp, st.WorkerScroll.Y(), st.WorkerScroll.MaxY())
	}

	st.CloseWorker()
	tt.Frame()
	st.OpenWorker("merge-shepherd")
	tt.Frame()
	tt.Frame()
	reopenMaxY := st.WorkerScroll.MaxY()
	if y := st.WorkerScroll.Y(); y < reopenMaxY-2 {
		t.Fatalf("expected reopening worker detail to sync back to bottom: y=%.1f maxY=%.1f", y, reopenMaxY)
	}
	if !tt.HasText("LATE_LIVE_WORKER_MESSAGE") {
		t.Fatalf("expected latest worker message visible after reopen, texts=%v", tt.Texts())
	}

	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
}

func TestBloubMatrixAvatarIdentityStatesAndAutoCycling(t *testing.T) {
	shapes := make(map[bloub.ShapeID]bool)
	colors := make(map[bloub.ColorID]bool)
	for _, nm := range []string{"coordinator", "worker-1", "worker-2", "worker-3", "audit-arch", "audit-core", "w3-web", "merge-shepherd"} {
		sh, col := memberIdentity(nm)
		shapes[sh] = true
		colors[col] = true
	}
	if len(shapes) < 4 || len(colors) < 4 {
		t.Fatalf("expected diverse random shape/color combinations across subagents, got shapes=%d colors=%d", len(shapes), len(colors))
	}
	shA, colA := memberIdentity("w3-web")
	shB, colB := memberIdentity(" W3-WEB ")
	if shA != shB || colA != colB {
		t.Fatalf("expected deterministic identity for normalized name: (%q,%q) vs (%q,%q)", shA, colA, shB, colB)
	}

	cases := []struct {
		name string
		m    swarmcore.Member
		want bloub.StateID
	}{
		{"working-default", swarmcore.Member{Name: "w1", Group: swarmcore.GroupActive, CurrentAction: "Edit server.go"}, bloub.StateWork},
		{"working-think", swarmcore.Member{Name: "w2", Group: swarmcore.GroupActive, CurrentAction: "Search docs"}, bloub.StateThink},
		{"working-in-review", swarmcore.Member{Name: "w2b", Group: swarmcore.GroupActive, InReview: true}, bloub.StateThink},
		{"working-speak", swarmcore.Member{Name: "w3", Group: swarmcore.GroupActive, CurrentAction: "Post to board"}, bloub.StateSpeak},
		{"standing-wait", swarmcore.Member{Name: "w4", Group: swarmcore.GroupStandingBy, WakeMode: "waiting", WaitSince: 3}, bloub.StateListen},
		{"standing-idle", swarmcore.Member{Name: "w5", Group: swarmcore.GroupStandingBy}, bloub.StateIdle},
		{"retired-sleep", swarmcore.Member{Name: "w6", Group: swarmcore.GroupRetired}, bloub.StateSleep},
		{"killed-sleep", swarmcore.Member{Name: "w7", Group: swarmcore.GroupActive, Killed: true}, bloub.StateSleep},
		{"coord-waiting", swarmcore.Member{Name: "coordinator", Group: swarmcore.GroupCoordinator, WakeMode: "waiting"}, bloub.StateListen},
		{"coord-working", swarmcore.Member{Name: "coordinator", Group: swarmcore.GroupCoordinator, WakeMode: "working"}, bloub.StateWork},
	}
	for _, tc := range cases {
		if got := memberAgentState(tc.m); got != tc.want {
			t.Fatalf("%s: memberAgentState = %q, want %q", tc.name, got, tc.want)
		}
	}

	actor := newAvatarActor("w3-web", bloub.StateWork, 0, 0)
	seenExpr := map[bloub.ExpressionID]bool{actor.engine.Expression(): true}
	seenView := map[bloub.ViewID]bool{actor.engine.View(): true}
	gestureTriggered := false
	for step := 1; step <= 40; step++ {
		nowSec := float64(step) * 0.5
		prevAct := actor.nextActionSec
		actor.advance(nowSec, bloub.StateWork, true, false)
		seenExpr[actor.engine.Expression()] = true
		seenView[actor.engine.View()] = true
		if prevAct > 0 && actor.nextActionSec > prevAct {
			gestureTriggered = true
		}
	}
	if len(seenExpr) < 2 {
		t.Fatalf("expected working subagent to auto-switch expressions, saw %v", seenExpr)
	}
	if len(seenView) < 2 {
		t.Fatalf("expected working subagent to auto-switch gaze views, saw %v", seenView)
	}
	if !gestureTriggered {
		t.Fatal("expected working subagent to auto-trigger gestures")
	}

	actor.advance(25.0, bloub.StateSleep, false, false)
	if actor.engine.State() != bloub.StateSleep || actor.engine.Expression() != bloub.ExprDrowsy {
		t.Fatalf("expected sleep transition to reset to sleep/drowsy, got state=%q expr=%q",
			actor.engine.State(), actor.engine.Expression())
	}

	cache := &avatarCache{actors: make(map[string]*avatarActor), sprites: make(map[spriteKey]*spriteSlot)}
	retiredAv := resolveAvatarState(swarmcore.Member{Name: "old-a", Group: swarmcore.GroupRetired})
	bmpSleep, fpsSleep := cache.renderSprite("old-a", retiredAv, 40, 80, true, 1000, false)
	if bmpSleep == nil || fpsSleep != 0 {
		t.Fatalf("retired sleeping avatar should render once at 0 FPS: bmp=%v fps=%v", bmpSleep != nil, fpsSleep)
	}
	activeAv := resolveAvatarState(swarmcore.Member{Name: "w3-web", Group: swarmcore.GroupActive})
	bmpReduce, fpsReduce := cache.renderSprite("w3-web", activeAv, 40, 80, true, 1000, true)
	if bmpReduce == nil || fpsReduce != 0 {
		t.Fatalf("reduceMotion avatar must freeze at 0 FPS: bmp=%v fps=%v", bmpReduce != nil, fpsReduce)
	}
	bmpWork, fpsWork := cache.renderSprite("w3-web", activeAv, 40, 80, true, 2000, false)
	if bmpWork == nil || fpsWork != avatarActiveFPS {
		t.Fatalf("active working avatar should animate at %.0f FPS: bmp=%v fps=%v", avatarActiveFPS, bmpWork != nil, fpsWork)
	}
	idleAv := resolveAvatarState(swarmcore.Member{Name: "merge-shepherd", Group: swarmcore.GroupStandingBy})
	bmpIdle, fpsIdle := cache.renderSprite("merge-shepherd", idleAv, 40, 80, true, 2000, false)
	if bmpIdle == nil || fpsIdle != avatarIdleFPS {
		t.Fatalf("visible idle avatar must stay at %.0f FPS: bmp=%v fps=%v", avatarIdleFPS, bmpIdle != nil, fpsIdle)
	}
	bmpPaused, _, fpsPaused := cache.renderSpritePaused("w3-web", activeAv, 40, 80, true, 2100, false, true)
	if bmpPaused != bmpWork || fpsPaused != 0 {
		t.Fatalf("paused avatar must reuse cached bitmap at 0 FPS: same=%v fps=%v", bmpPaused == bmpWork, fpsPaused)
	}

	for i := 0; i < 24; i++ {
		nm := fmt.Sprintf("worker-trim-%d", i)
		cache.renderSprite(nm, activeAv, 40, 80, true, int64(2200+i*10), false)
	}
	cache.trimIdle(2500)
	if len(cache.sprites) > idleCachedSprites {
		t.Fatalf("expected trimIdle to cap sprites <= %d, got %d", idleCachedSprites, len(cache.sprites))
	}
	for _, slot := range cache.sprites {
		if slot.bufs[0] != nil || slot.bufs[1] != nil {
			t.Fatal("expected trimIdle to release double-buffered RGBA staging buffers")
		}
	}
	TrimAvatarCaches()

	ctx := new(ui.Context)
	wp := weak.Make(ctx)
	cache.ctxs = map[weak.Pointer[ui.Context]]struct{}{wp: {}}
	cache.onContextGC(wp, 3000)
	if len(cache.sprites) != 0 || len(cache.actors) != 0 {
		t.Fatalf("expected avatarCache cleared after last context GC, got sprites=%d actors=%d",
			len(cache.sprites), len(cache.actors))
	}
}

func TestSwarmBatchAvatarDiversityAndStability(t *testing.T) {
	cache := &avatarCache{
		actors:     make(map[string]*avatarActor),
		sprites:    make(map[spriteKey]*spriteSlot),
		identities: make(map[string]avatarIdentity),
	}

	members := []swarmcore.Member{
		{Name: "coordinator", Group: swarmcore.GroupCoordinator, SpawnStepIndex: 0},
		{Name: "perf-chat-diff", Group: swarmcore.GroupActive, SpawnStepIndex: 1},
		{Name: "perf-core-daemon", Group: swarmcore.GroupActive, SpawnStepIndex: 2},
		{Name: "perf-factory", Group: swarmcore.GroupActive, SpawnStepIndex: 3},
		{Name: "perf-shell-win", Group: swarmcore.GroupActive, SpawnStepIndex: 4},
		{Name: "perf-swarm-icons", Group: swarmcore.GroupActive, SpawnStepIndex: 5},
		{Name: "monitor", Group: swarmcore.GroupStandingBy, SpawnStepIndex: 6},
		{Name: "verifier-perf", Group: swarmcore.GroupActive, SpawnStepIndex: 7},
	}
	for i := 0; i < 20; i++ {
		members = append(members, swarmcore.Member{
			Name:           fmt.Sprintf("retired-%d", i),
			Group:          swarmcore.GroupRetired,
			Killed:         true,
			SpawnStepIndex: i + 1,
		})
	}

	preAv := resolveAvatarState(members[1])
	cache.renderSprite(members[1].Name, preAv, 40, 80, true, 1000, false)

	snap := swarmcore.Snapshot{
		HasSwarm: true,
		Revision: 1,
		SwarmID:  "swarm-diversity-alpha",
		Members:  members,
	}
	cache.syncRosterIdentities(snap)

	liveShapes := make(map[bloub.ShapeID]bool)
	liveColors := make(map[bloub.ColorID]bool)
	liveColorFams := make(map[int]bool)
	liveShapeFams := make(map[int]bool)
	initialAssigned := make(map[string]avatarIdentity, 8)
	for _, m := range members[:8] {
		key := normalizeMemberKey(m.Name)
		id, ok := cache.identities[key]
		if !ok {
			t.Fatalf("missing assigned identity for %q", key)
		}
		initialAssigned[key] = id
		liveShapes[id.shape] = true
		liveColors[id.color] = true
		liveColorFams[colorPerceptualFamily(id.color)] = true
		liveShapeFams[shapePerceptualFamily(id.shape)] = true
	}
	if len(liveShapes) != 8 {
		t.Fatalf("expected 8 distinct shapes for 8 live members, got %d", len(liveShapes))
	}
	if len(liveColors) != 8 {
		t.Fatalf("expected 8 distinct colors for 8 live members, got %d", len(liveColors))
	}
	if len(liveColorFams) != numColorFamilies {
		t.Fatalf("expected all %d perceptual hue families represented across 8 live members, got %d",
			numColorFamilies, len(liveColorFams))
	}
	if len(liveShapeFams) != numShapeFamilies {
		t.Fatalf("expected all %d perceptual silhouette families represented across 8 live members, got %d",
			numShapeFamilies, len(liveShapeFams))
	}

	fbSh, fbCol := memberIdentity(members[1].Name)
	assigned := initialAssigned[normalizeMemberKey(members[1].Name)]
	if (assigned.shape != fbSh || assigned.color != fbCol) && cache.actors[normalizeMemberKey(members[1].Name)] != nil {
		t.Fatal("expected pre-existing actor with stale fallback identity to be invalidated on roster sync")
	}

	snap2 := snap
	snap2.Revision = 2
	snap2.Members = append(slices.Clone(members),
		swarmcore.Member{Name: "verifier-perf-2", Group: swarmcore.GroupActive, SpawnStepIndex: 8},
		swarmcore.Member{Name: "helper-a", Group: swarmcore.GroupActive, SpawnStepIndex: 9},
		swarmcore.Member{Name: "helper-b", Group: swarmcore.GroupActive, SpawnStepIndex: 10},
	)
	cache.syncRosterIdentities(snap2)

	for key, want := range initialAssigned {
		if got := cache.identities[key]; got != want {
			t.Fatalf("existing member %q identity drifted on roster growth: %+v -> %+v", key, want, got)
		}
	}
	all11Colors := make(map[bloub.ColorID]bool)
	all11Shapes := make(map[bloub.ShapeID]bool)
	for _, m := range snap2.Members {
		if isMemberRetired(m) {
			continue
		}
		id := cache.identities[normalizeMemberKey(m.Name)]
		all11Colors[id.color] = true
		all11Shapes[id.shape] = true
	}
	if len(all11Colors) != len(bloub.AllColors) || len(all11Shapes) != 11 {
		t.Fatalf("expected 11/11 unique colors & shapes for 11 live members, got colors=%d shapes=%d",
			len(all11Colors), len(all11Shapes))
	}

	snap3 := snap2
	snap3.Revision = 3
	snap3.Members = append(slices.Clone(snap2.Members),
		swarmcore.Member{Name: "helper-c", Group: swarmcore.GroupActive, SpawnStepIndex: 11},
		swarmcore.Member{Name: "helper-d", Group: swarmcore.GroupActive, SpawnStepIndex: 12},
		swarmcore.Member{Name: "helper-e", Group: swarmcore.GroupActive, SpawnStepIndex: 13},
	)
	cache.syncRosterIdentities(snap3)
	all14Shapes := make(map[bloub.ShapeID]bool)
	type scPair struct {
		sh  bloub.ShapeID
		col bloub.ColorID
	}
	all14Pairs := make(map[scPair]bool)
	for _, m := range snap3.Members {
		if isMemberRetired(m) {
			continue
		}
		id := cache.identities[normalizeMemberKey(m.Name)]
		all14Shapes[id.shape] = true
		all14Pairs[scPair{id.shape, id.color}] = true
	}
	if len(all14Shapes) != len(bloub.AllShapeIDs) || len(all14Pairs) != 14 {
		t.Fatalf("expected 14/14 unique shapes & pairs for 14 live members, got shapes=%d pairs=%d",
			len(all14Shapes), len(all14Pairs))
	}

	otherCache := &avatarCache{
		actors:     make(map[string]*avatarActor),
		sprites:    make(map[spriteKey]*spriteSlot),
		identities: make(map[string]avatarIdentity),
	}
	otherSnap := snap
	otherSnap.SwarmID = "swarm-diversity-beta"
	otherCache.syncRosterIdentities(otherSnap)
	diffs := 0
	for _, m := range members[:8] {
		key := normalizeMemberKey(m.Name)
		a := cache.identities[key]
		b := otherCache.identities[key]
		if a.shape != b.shape || a.color != b.color {
			diffs++
		}
	}
	if diffs < 4 {
		t.Fatalf("expected different swarms to randomize assignments, only %d/8 differed", diffs)
	}
}

func TestOverviewProgressSummaryBarExpandsTaskListOnClick(t *testing.T) {
	st := NewPanelState("sess-progress")
	snap := sampleSwarmSnapshot()
	snap.TasksDone = 2
	snap.TasksTotal = 4
	snap.Threads = []swarmcore.Thread{
		{
			ID:      "t-done",
			Title:   "Other",
			Status:  "done",
			Done:    2,
			Total:   2,
			IsOther: true,
			Tasks: []swarmcore.TaskItem{
				{Member: "audit-arch", Title: "Audit architecture", Status: "done"},
				{Member: "audit-core", Title: "Audit core", Status: "done"},
			},
		},
		{
			ID:     "t-live",
			Title:  "Live Thread",
			Status: "moving",
			Done:   0,
			Total:  2,
			Tasks: []swarmcore.TaskItem{
				{Member: "merge-shepherd", Title: "Wait for review", Status: "standing_by"},
				{Member: "w3-web", Title: "Build WebUI", Status: "running"},
			},
		},
	}
	st.ApplySnapshot(snap)

	ordered := collectOrderedOverviewTasks(snap.Threads)
	if len(ordered) != 4 || ordered[0].Status != "running" || ordered[1].Status != "standing_by" || ordered[2].Status != "done" {
		t.Fatalf("unexpected task ordering: %+v", ordered)
	}

	selected := ""
	tt := ui.NewTester(func() {
		RenderPanel(PanelProps{
			Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
			State:  st,
			Actions: Actions{
				OnSelectWorker: func(name string) { selected = name },
			},
		})
	}, 420, 760)
	tt.Frame()

	if st.ProgressExpanded.Peek() {
		t.Fatal("progress summary should start collapsed")
	}
	if _, ok := tt.Find("Inspect audit-arch"); ok {
		t.Fatal("completed task row should be hidden while progress summary and Other thread are collapsed")
	}
	if err := tt.Click("2 of 4 tasks done"); err != nil {
		t.Fatalf("click progress summary to expand: %v", err)
	}
	tt.Frame()
	if !st.ProgressExpanded.Peek() {
		t.Fatal("clicking progress summary should expand task list")
	}
	if _, ok := tt.Find("Inspect audit-arch"); !ok {
		t.Fatal("expected expanded progress list to render completed task rows")
	}
	if err := tt.Click("Inspect audit-arch"); err != nil {
		t.Fatalf("click expanded task row: %v", err)
	}
	tt.Frame()
	if selected != "audit-arch" {
		t.Fatalf("clicking expanded task row selected %q, want audit-arch", selected)
	}
	st.CloseWorker()
	tt.Frame()

	if err := tt.Click("2 of 4 tasks done"); err != nil {
		t.Fatalf("click progress summary to collapse: %v", err)
	}
	tt.Frame()
	if st.ProgressExpanded.Peek() {
		t.Fatal("clicking progress summary again should collapse task list")
	}
	if _, ok := tt.Find("Inspect audit-arch"); ok {
		t.Fatal("completed task row should disappear after collapsing progress summary")
	}
}

func TestBoardPostFadeTriggerAndExpandCollapse(t *testing.T) {
	if boardPostNeedsFade("resume") {
		t.Fatal("short single-line board post must not fade")
	}
	if !boardPostNeedsFade("line1\nline2\nline3\nline4\nline5") {
		t.Fatal("multi-line board post (>=4 newlines) must trigger fade")
	}

	st := NewPanelState("sess-board-fade")
	snap := sampleSwarmSnapshot()
	snap.Posts = []swarmcore.Post{
		{Seq: 1, Agent: "coordinator", Text: "resume", Time: "2026-12-25 18:00:00"},
		{
			Seq:   2,
			Agent: "coordinator",
			Text:  strings.Repeat("Audit scope line with details. ", 16) + "FULL_FADE_TAIL",
			Time:  "2026-12-25 18:01:00",
		},
	}
	snap.TotalPosts = 2
	st.ApplySnapshot(snap)
	st.ActiveTab.Set(TabBoard)

	tt := ui.NewTester(func() {
		RenderPanel(PanelProps{Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}), State: st})
	}, 420, 480)
	defer tt.Close()
	tt.Frame()

	if _, ok := tt.Find("Toggle post #1"); ok {
		t.Fatal("short post #1 should not render a collapse/fade toggle")
	}
	if tt.HasText("FULL_FADE_TAIL") {
		t.Fatal("long post #2 tail must remain hidden while collapsed with fade")
	}
	if err := tt.Click("Toggle post #2"); err != nil {
		t.Fatalf("click collapsed faded post #2: %v", err)
	}
	tt.Frame()
	if !st.ExpandedPosts.Peek()[2] || !tt.HasText("FULL_FADE_TAIL") {
		t.Fatal("expected post #2 expanded with full tail visible after click")
	}
	if err := tt.Click("Toggle post #2"); err != nil {
		t.Fatalf("collapse expanded post #2: %v", err)
	}
	tt.Frame()
	if st.ExpandedPosts.Peek()[2] || tt.HasText("FULL_FADE_TAIL") {
		t.Fatal("expected post #2 collapsed again after clicking Show less")
	}
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
}

func TestSwarmBoardScrollPerformanceAndGranularUpdates(t *testing.T) {
	multiLine := "L1\nL2\nL3\nL4\nL5\nL6\nL7\nL8"
	if got := truncateBoardPreview(multiLine); strings.Contains(got, "L7") || !strings.HasSuffix(got, "…") {
		t.Fatalf("truncateBoardPreview multi-line = %q, want <=6 lines with ellipsis", got)
	}
	openFence := "head\n```go\nfmt.Println(1)\nfmt.Println(2)\nfmt.Println(3)\nfmt.Println(4)\nfmt.Println(5)\n```"
	if got := truncateBoardPreview(openFence); strings.Count(got, "```")%2 != 0 {
		t.Fatalf("truncateBoardPreview must close truncated code fence, got %q", got)
	}

	baseSnap := sampleSwarmSnapshot()
	posts := make([]swarmcore.Post, 0, 60)
	for i := 1; i <= 60; i++ {
		posts = append(posts, swarmcore.Post{
			Seq:   i,
			Agent: "coordinator",
			Text: fmt.Sprintf(
				"Post #%d header\n- detail A for item %d\n- detail B\n- detail C\n- detail D\n- detail E\n- tail-%d",
				i, i, i,
			),
			Time: "2026-12-25 18:00:00",
		})
	}
	baseSnap.Posts = posts
	baseSnap.TotalPosts = len(posts)

	st := NewPanelState("sess-board-perf")
	st.ApplySnapshot(baseSnap)
	st.ActiveTab.Set(TabBoard)

	sig2 := st.PostExpandedSignal(2)
	sig5 := st.PostExpandedSignal(5)
	st.TogglePostExpanded(2)
	if !sig2.Peek() || sig5.Peek() || !st.ExpandedPosts.Peek()[2] {
		t.Fatalf("granular post expansion mismatch: sig2=%v sig5=%v map=%v", sig2.Peek(), sig5.Peek(), st.ExpandedPosts.Peek())
	}
	exported := st.ExportSnapshot()
	restored := NewPanelState("sess-board-perf-restored")
	restored.ImportSnapshot(exported)
	if !restored.PostExpandedSignal(2).Peek() || restored.PostExpandedSignal(5).Peek() {
		t.Fatalf("ImportSnapshot did not sync per-post expansion signals")
	}

	postOnlySnap := baseSnap
	postOnlySnap.Revision++
	postOnlySnap.TotalPosts++
	postOnlySnap.Posts = append(append([]swarmcore.Post(nil), baseSnap.Posts...), swarmcore.Post{
		Seq: 61, Agent: "coordinator", Text: "extra post", Time: "2026-12-25 19:10:00",
	})
	if !sameOverviewSnapshot(baseSnap, postOnlySnap) {
		t.Fatal("adding a board post alone must not invalidate overview snapshot memo")
	}

	tt := ui.NewTester(func() {
		RenderPanel(PanelProps{Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}), State: st})
	}, 420, 600)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	for step := 0; step < 8; step++ {
		tt.Scroll(ui.Point{X: 200, Y: 300}, 0, -180)
		tt.Frame()
	}
	if st.BoardFollow.Peek() {
		t.Fatal("expected upward scroll on board to pause BoardFollow")
	}
	if img := tt.Image(); img == nil || img.Bounds().Empty() {
		t.Fatal("expected non-empty rendered board image after scrolling")
	}
	tt.MoveTo(ui.Point{X: 200, Y: 240})
	tt.Frame()

	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads during board scroll: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes during board scroll: %v", got)
	}
}

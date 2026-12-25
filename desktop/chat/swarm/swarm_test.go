package swarm

import (
	"testing"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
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

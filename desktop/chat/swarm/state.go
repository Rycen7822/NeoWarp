// Package swarm implements NeoWarp's native MyGo read-only Swarm sidebar UI
// matching Antigravity App's Overview, Board, Members, Graph, and Worker views.
package swarm

import (
	"slices"
	"strings"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/egoist/mygo/ui"
)

type Tab string

const (
	TabOverview Tab = "overview"
	TabBoard    Tab = "board"
	TabMembers  Tab = "members"
	TabGraph    Tab = "graph"
)

type GraphMode string

const (
	GraphHive     GraphMode = "hive"
	GraphMentions GraphMode = "mentions"
)

type PacingMode string

const (
	PacingEven     PacingMode = "even"
	PacingRealtime PacingMode = "realtime"
)

type PanelState struct {
	SessionID string

	Snapshot         *ui.Signal[swarmcore.Snapshot]
	ActiveTab        *ui.Signal[Tab]
	SelectedWorker   *ui.Signal[string]
	WorkerTranscript *ui.Signal[swarmcore.WorkerTranscriptPage]
	WorkerLoading    *ui.Signal[bool]

	BoardQuery       *ui.Signal[string]
	BoardFilterActor *ui.Signal[string]
	BoardBriefOnly   *ui.Signal[bool]
	BoardFollow      *ui.Signal[bool]
	BoardFilterOpen  *ui.Signal[bool]
	ExpandedPosts    *ui.Signal[map[int]bool]

	MembersQuery    *ui.Signal[string]
	RetiredExpanded *ui.Signal[bool]

	ProgressExpanded *ui.Signal[bool]
	ThreadOpen       map[string]*ui.Signal[bool]

	GraphMode         *ui.Signal[GraphMode]
	GraphSeq          *ui.Signal[int]
	GraphLive         *ui.Signal[bool]
	GraphPlaying      *ui.Signal[bool]
	GraphHideInactive *ui.Signal[bool]
	GraphExpandAll    *ui.Signal[bool]
	GraphPacing       *ui.Signal[PacingMode]
	GraphSpeed        *ui.Signal[float32]
	GraphHoveredNode  *ui.Signal[string]

	OverviewScroll *ui.ScrollState
	BoardScroll    *ui.ScrollState
	MembersScroll  *ui.ScrollState
	WorkerScroll   *ui.ScrollState
}

func NewPanelState(sessionID string) *PanelState {
	return &PanelState{
		SessionID:         sessionID,
		Snapshot:          ui.NewSignalFunc(swarmcore.Snapshot{}, sameSnapshotSummaryAndRev),
		ActiveTab:         ui.NewSignal(TabOverview),
		SelectedWorker:    ui.NewSignal(""),
		WorkerTranscript:  ui.NewSignalFunc(swarmcore.WorkerTranscriptPage{}, nil),
		WorkerLoading:     ui.NewSignal(false),
		BoardQuery:        ui.NewSignal(""),
		BoardFilterActor:  ui.NewSignal(""),
		BoardBriefOnly:    ui.NewSignal(false),
		BoardFollow:       ui.NewSignal(true),
		BoardFilterOpen:   ui.NewSignal(false),
		ExpandedPosts:     ui.NewSignalFunc(map[int]bool{}, nil),
		MembersQuery:      ui.NewSignal(""),
		RetiredExpanded:   ui.NewSignal(false),
		ProgressExpanded:  ui.NewSignal(false),
		ThreadOpen:        make(map[string]*ui.Signal[bool]),
		GraphMode:         ui.NewSignal(GraphHive),
		GraphSeq:          ui.NewSignal(0),
		GraphLive:         ui.NewSignal(true),
		GraphPlaying:      ui.NewSignal(false),
		GraphHideInactive: ui.NewSignal(true),
		GraphExpandAll:    ui.NewSignal(false),
		GraphPacing:       ui.NewSignal(PacingEven),
		GraphSpeed:        ui.NewSignal[float32](1),
		GraphHoveredNode:  ui.NewSignal(""),
		OverviewScroll:    ui.NewScrollState(),
		BoardScroll:       ui.NewScrollState(),
		MembersScroll:     ui.NewScrollState(),
		WorkerScroll:      ui.NewScrollState(),
	}
}

func sameSnapshotSummaryAndRev(a, b swarmcore.Snapshot) bool {
	return a.HasSwarm == b.HasSwarm &&
		a.Revision == b.Revision &&
		a.TotalPosts == b.TotalPosts &&
		a.ActiveCount == b.ActiveCount &&
		a.StandingByCount == b.StandingByCount &&
		a.RetiredCount == b.RetiredCount &&
		a.Title == b.Title &&
		a.Status == b.Status &&
		len(a.Members) == len(b.Members) &&
		len(a.Threads) == len(b.Threads)
}

func (st *PanelState) ThreadOpenSignal(threadID string, defaultOpen bool) *ui.Signal[bool] {
	if st == nil {
		return ui.NewSignal(defaultOpen)
	}
	if st.ThreadOpen == nil {
		st.ThreadOpen = make(map[string]*ui.Signal[bool])
	}
	if sig, ok := st.ThreadOpen[threadID]; ok {
		return sig
	}
	sig := ui.NewSignal(defaultOpen)
	st.ThreadOpen[threadID] = sig
	return sig
}

func (st *PanelState) ApplySnapshot(snap swarmcore.Snapshot) {
	if st == nil {
		return
	}
	st.Snapshot.Set(snap)
	if st.GraphLive != nil && st.GraphLive.Peek() {
		st.GraphSeq.Set(snap.TotalPosts)
	} else if st.GraphSeq != nil && st.GraphSeq.Peek() > snap.TotalPosts {
		st.GraphSeq.Set(snap.TotalPosts)
	}
}

func (st *PanelState) OpenWorker(memberName string) {
	if st == nil {
		return
	}
	clean := strings.TrimSpace(memberName)
	if clean == "" {
		return
	}
	st.SelectedWorker.Set(clean)
}

func (st *PanelState) CloseWorker() {
	if st == nil {
		return
	}
	st.SelectedWorker.Set("")
}

func (st *PanelState) TogglePostExpanded(seq int) {
	if st == nil || st.ExpandedPosts == nil {
		return
	}
	cur := st.ExpandedPosts.Peek()
	next := make(map[int]bool, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	next[seq] = !next[seq]
	st.ExpandedPosts.Set(next)
}

func (st *PanelState) IsPostExpanded(seq int) bool {
	if st == nil || st.ExpandedPosts == nil {
		return false
	}
	return st.ExpandedPosts.Get()[seq]
}

func findMember(snap swarmcore.Snapshot, nameOrID string) (swarmcore.Member, bool) {
	needle := strings.TrimSpace(nameOrID)
	for _, m := range snap.Members {
		if strings.EqualFold(m.Name, needle) || (m.ConversationID != "" && m.ConversationID == needle) {
			return m, true
		}
	}
	return swarmcore.Member{}, false
}

func coordinatorLastReadSeq(snap swarmcore.Snapshot) int {
	for _, m := range snap.Members {
		if m.Group == swarmcore.GroupCoordinator {
			return m.LastReadSeq
		}
	}
	return 0
}

func filterBoardPosts(posts []swarmcore.Post, query, actor string, briefOnly bool) []swarmcore.Post {
	q := strings.ToLower(strings.TrimSpace(query))
	a := strings.ToLower(strings.TrimSpace(actor))
	if q == "" && a == "" && !briefOnly {
		return posts
	}
	out := make([]swarmcore.Post, 0, len(posts))
	for _, p := range posts {
		if briefOnly && !strings.EqualFold(p.Kind, "brief") {
			continue
		}
		if a != "" {
			matchActor := strings.EqualFold(p.Agent, a)
			if !matchActor {
				for _, r := range p.Recipients {
					if strings.EqualFold(r, a) {
						matchActor = true
						break
					}
				}
			}
			if !matchActor {
				continue
			}
		}
		if q != "" {
			if !strings.Contains(strings.ToLower(p.Text), q) &&
				!strings.Contains(strings.ToLower(p.Agent), q) &&
				!slices.ContainsFunc(p.Recipients, func(r string) bool {
					return strings.Contains(strings.ToLower(r), q)
				}) {
				continue
			}
		}
		out = append(out, p)
	}
	return out
}

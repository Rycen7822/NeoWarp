// Package swarm implements NeoWarp's native MyGo read-only Swarm sidebar UI
// matching Antigravity App's Overview, Board, Members, Graph, and Worker views.
package swarm

import (
	"maps"
	"slices"
	"strings"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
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
	WorkerError      *ui.Signal[string]
	lastWorker       string

	BoardQuery       *ui.Signal[string]
	BoardFilterActor *ui.Signal[string]
	BoardBriefOnly   *ui.Signal[bool]
	BoardFollow      *ui.Signal[bool]
	BoardFilterOpen  *ui.Signal[bool]
	ExpandedPosts    *ui.Signal[map[int]bool]
	postExpandedSigs map[int]*ui.Signal[bool]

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
	WorkerSession  *chatui.SessionState
}

func NewPanelState(sessionID string) *PanelState {
	workerSess := chatui.NewSessionState("swarm:"+strings.TrimSpace(sessionID), "Swarm")
	return &PanelState{
		SessionID:         sessionID,
		Snapshot:          ui.NewSignalFunc(swarmcore.Snapshot{}, sameSnapshotSummaryAndRev),
		ActiveTab:         ui.NewSignal(TabOverview),
		SelectedWorker:    ui.NewSignal(""),
		WorkerTranscript:  ui.NewSignalFunc(swarmcore.WorkerTranscriptPage{}, sameWorkerTranscriptPage),
		WorkerLoading:     ui.NewSignal(false),
		WorkerError:       ui.NewSignal(""),
		BoardQuery:        ui.NewSignal(""),
		BoardFilterActor:  ui.NewSignal(""),
		BoardBriefOnly:    ui.NewSignal(false),
		BoardFollow:       ui.NewSignal(true),
		BoardFilterOpen:   ui.NewSignal(false),
		ExpandedPosts:     ui.NewSignalFunc(map[int]bool{}, nil),
		postExpandedSigs:  make(map[int]*ui.Signal[bool]),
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
		WorkerScroll:      workerSess.Scroll,
		WorkerSession:     workerSess,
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
	swarmAvatars.syncRosterIdentities(snap)
	st.Snapshot.Set(snap)
	if st.GraphLive != nil && st.GraphLive.Peek() {
		st.GraphSeq.Set(snap.TotalPosts)
	} else if st.GraphSeq != nil && st.GraphSeq.Peek() > snap.TotalPosts {
		st.GraphSeq.Set(snap.TotalPosts)
	}
}

func sameWorkerStepItem(a, b swarmcore.WorkerStepItem) bool {
	if a.StepIndex != b.StepIndex ||
		a.Kind != b.Kind ||
		a.Role != b.Role ||
		a.TimestampMs != b.TimestampMs ||
		a.Model != b.Model ||
		a.Thinking != b.Thinking ||
		a.Text != b.Text ||
		a.ToolName != b.ToolName ||
		a.ToolInput != b.ToolInput ||
		a.ToolOutput != b.ToolOutput ||
		a.IsError != b.IsError ||
		a.Status != b.Status {
		return false
	}
	if (a.ExitCode == nil) != (b.ExitCode == nil) {
		return false
	}
	if a.ExitCode != nil && *a.ExitCode != *b.ExitCode {
		return false
	}
	return true
}

func sameWorkerTranscriptPage(a, b swarmcore.WorkerTranscriptPage) bool {
	return a.WorkerID == b.WorkerID &&
		a.WorkerName == b.WorkerName &&
		a.Model == b.Model &&
		a.Status == b.Status &&
		a.WorkspaceMode == b.WorkspaceMode &&
		a.WorkspacePath == b.WorkspacePath &&
		a.TotalSteps == b.TotalSteps &&
		a.LastStepIndex == b.LastStepIndex &&
		a.HasMore == b.HasMore &&
		a.Usage == b.Usage &&
		slices.EqualFunc(a.Items, b.Items, sameWorkerStepItem)
}

func matchesWorkerPage(page swarmcore.WorkerTranscriptPage, memberName string) bool {
	clean := strings.TrimSpace(memberName)
	if clean == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(page.WorkerName), clean) ||
		(page.WorkerID != "" && strings.EqualFold(strings.TrimSpace(page.WorkerID), clean))
}

func (st *PanelState) MatchesWorkerTranscript(memberName string) bool {
	if st == nil || st.WorkerTranscript == nil {
		return false
	}
	return matchesWorkerPage(st.WorkerTranscript.Peek(), memberName)
}

func (st *PanelState) HasTranscriptFor(memberName string) bool {
	if st == nil || st.WorkerTranscript == nil {
		return false
	}
	page := st.WorkerTranscript.Peek()
	if !matchesWorkerPage(page, memberName) {
		return false
	}
	return len(page.Items) > 0 || strings.TrimSpace(page.WorkerID) != ""
}

func (st *PanelState) ensureWorkerSession() *chatui.SessionState {
	if st == nil {
		return nil
	}
	if st.WorkerSession == nil {
		st.WorkerSession = chatui.NewSessionState("swarm:"+strings.TrimSpace(st.SessionID), "Swarm")
		if st.WorkerScroll != nil {
			st.WorkerSession.Scroll = st.WorkerScroll
		} else {
			st.WorkerScroll = st.WorkerSession.Scroll
		}
	}
	return st.WorkerSession
}

func (st *PanelState) OpenWorker(memberName string) {
	if st == nil {
		return
	}
	clean := strings.TrimSpace(memberName)
	if clean == "" {
		return
	}
	prev := ""
	if st.SelectedWorker != nil {
		prev = strings.TrimSpace(st.SelectedWorker.Peek())
	}
	sameWorker := strings.EqualFold(prev, clean)
	if !sameWorker && prev == "" {
		sameWorker = strings.EqualFold(st.lastWorker, clean) || st.MatchesWorkerTranscript(clean)
	}
	ws := st.ensureWorkerSession()
	if !sameWorker {
		if st.WorkerTranscript != nil {
			st.WorkerTranscript.Set(swarmcore.WorkerTranscriptPage{})
		}
		if st.WorkerError != nil {
			st.WorkerError.Set("")
		}
		if ws != nil {
			ws.Clear()
			ws.SettledTurns.Clear()
		}
	}
	if ws != nil && !strings.EqualFold(prev, clean) {
		ws.ScrollToEnd()
	}
	st.lastWorker = clean
	st.SelectedWorker.Set(clean)
}

func (st *PanelState) CloseWorker() {
	if st == nil {
		return
	}
	st.SelectedWorker.Set("")
}

func (st *PanelState) PostExpandedSignal(seq int) *ui.Signal[bool] {
	if st == nil {
		return ui.NewSignal(false)
	}
	if st.postExpandedSigs == nil {
		st.postExpandedSigs = make(map[int]*ui.Signal[bool])
	}
	if sig, ok := st.postExpandedSigs[seq]; ok {
		return sig
	}
	initVal := false
	if st.ExpandedPosts != nil {
		initVal = st.ExpandedPosts.Peek()[seq]
	}
	sig := ui.NewSignal(initVal)
	st.postExpandedSigs[seq] = sig
	return sig
}

func (st *PanelState) TogglePostExpanded(seq int) {
	if st == nil || st.ExpandedPosts == nil {
		return
	}
	cur := st.ExpandedPosts.Peek()
	nextVal := !cur[seq]
	next := make(map[int]bool, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	if nextVal {
		next[seq] = true
	} else {
		delete(next, seq)
	}
	st.ExpandedPosts.Set(next)
	st.PostExpandedSignal(seq).Set(nextVal)
}

func (st *PanelState) IsPostExpanded(seq int) bool {
	if st == nil {
		return false
	}
	return st.PostExpandedSignal(seq).Get()
}

// PanelSnapshot captures JSON-serializable Swarm sidebar UI state across hot swaps.
type PanelSnapshot struct {
	ActiveTab         Tab             `json:"active_tab,omitempty"`
	SelectedWorker    string          `json:"selected_worker,omitempty"`
	BoardQuery        string          `json:"board_query,omitempty"`
	BoardFilterActor  string          `json:"board_filter_actor,omitempty"`
	BoardBriefOnly    bool            `json:"board_brief_only,omitempty"`
	BoardFollow       bool            `json:"board_follow"`
	ExpandedPosts     map[int]bool    `json:"expanded_posts,omitempty"`
	MembersQuery      string          `json:"members_query,omitempty"`
	RetiredExpanded   bool            `json:"retired_expanded,omitempty"`
	ProgressExpanded  bool            `json:"progress_expanded,omitempty"`
	ThreadOpen        map[string]bool `json:"thread_open,omitempty"`
	GraphMode         GraphMode       `json:"graph_mode,omitempty"`
	GraphSeq          int             `json:"graph_seq,omitempty"`
	GraphLive         bool            `json:"graph_live"`
	GraphHideInactive bool            `json:"graph_hide_inactive"`
	GraphExpandAll    bool            `json:"graph_expand_all,omitempty"`
	GraphPacing       PacingMode      `json:"graph_pacing,omitempty"`
	GraphSpeed        float32         `json:"graph_speed,omitempty"`
	OverviewScrollY   float32         `json:"overview_scroll_y,omitempty"`
	BoardScrollY      float32         `json:"board_scroll_y,omitempty"`
	MembersScrollY    float32         `json:"members_scroll_y,omitempty"`
	WorkerScrollY     float32         `json:"worker_scroll_y,omitempty"`
}

// ExportSnapshot serializes the current Swarm panel tab, filters, disclosures, graph controls, and scroll offsets.
func (st *PanelState) ExportSnapshot() PanelSnapshot {
	if st == nil {
		return PanelSnapshot{BoardFollow: true, GraphLive: true, GraphHideInactive: true}
	}
	snap := PanelSnapshot{
		BoardFollow:       true,
		GraphLive:         true,
		GraphHideInactive: true,
	}
	if st.ActiveTab != nil {
		snap.ActiveTab = st.ActiveTab.Peek()
	}
	if st.SelectedWorker != nil {
		snap.SelectedWorker = st.SelectedWorker.Peek()
	}
	if st.BoardQuery != nil {
		snap.BoardQuery = st.BoardQuery.Peek()
	}
	if st.BoardFilterActor != nil {
		snap.BoardFilterActor = st.BoardFilterActor.Peek()
	}
	if st.BoardBriefOnly != nil {
		snap.BoardBriefOnly = st.BoardBriefOnly.Peek()
	}
	if st.BoardFollow != nil {
		snap.BoardFollow = st.BoardFollow.Peek()
	}
	if st.ExpandedPosts != nil {
		if cur := st.ExpandedPosts.Peek(); len(cur) > 0 {
			snap.ExpandedPosts = maps.Clone(cur)
		}
	}
	if st.MembersQuery != nil {
		snap.MembersQuery = st.MembersQuery.Peek()
	}
	if st.RetiredExpanded != nil {
		snap.RetiredExpanded = st.RetiredExpanded.Peek()
	}
	if st.ProgressExpanded != nil {
		snap.ProgressExpanded = st.ProgressExpanded.Peek()
	}
	if len(st.ThreadOpen) > 0 {
		snap.ThreadOpen = make(map[string]bool, len(st.ThreadOpen))
		for k, sig := range st.ThreadOpen {
			if sig != nil {
				snap.ThreadOpen[k] = sig.Peek()
			}
		}
	}
	if st.GraphMode != nil {
		snap.GraphMode = st.GraphMode.Peek()
	}
	if st.GraphSeq != nil {
		snap.GraphSeq = st.GraphSeq.Peek()
	}
	if st.GraphLive != nil {
		snap.GraphLive = st.GraphLive.Peek()
	}
	if st.GraphHideInactive != nil {
		snap.GraphHideInactive = st.GraphHideInactive.Peek()
	}
	if st.GraphExpandAll != nil {
		snap.GraphExpandAll = st.GraphExpandAll.Peek()
	}
	if st.GraphPacing != nil {
		snap.GraphPacing = st.GraphPacing.Peek()
	}
	if st.GraphSpeed != nil {
		snap.GraphSpeed = st.GraphSpeed.Peek()
	}
	if st.OverviewScroll != nil {
		snap.OverviewScrollY = ui.Untrack(func() float32 { return st.OverviewScroll.Y() })
	}
	if st.BoardScroll != nil {
		snap.BoardScrollY = ui.Untrack(func() float32 { return st.BoardScroll.Y() })
	}
	if st.MembersScroll != nil {
		snap.MembersScrollY = ui.Untrack(func() float32 { return st.MembersScroll.Y() })
	}
	if st.WorkerScroll != nil {
		snap.WorkerScrollY = ui.Untrack(func() float32 { return st.WorkerScroll.Y() })
	}
	return snap
}

// ImportSnapshot restores previously exported Swarm panel state onto st.
func (st *PanelState) ImportSnapshot(snap PanelSnapshot) {
	if st == nil {
		return
	}
	if st.ActiveTab != nil && snap.ActiveTab != "" {
		st.ActiveTab.Set(snap.ActiveTab)
	}
	if st.SelectedWorker != nil {
		st.SelectedWorker.Set(strings.TrimSpace(snap.SelectedWorker))
		st.lastWorker = strings.TrimSpace(snap.SelectedWorker)
	}
	if st.BoardQuery != nil {
		st.BoardQuery.Set(snap.BoardQuery)
	}
	if st.BoardFilterActor != nil {
		st.BoardFilterActor.Set(snap.BoardFilterActor)
	}
	if st.BoardBriefOnly != nil {
		st.BoardBriefOnly.Set(snap.BoardBriefOnly)
	}
	if st.BoardFollow != nil {
		st.BoardFollow.Set(snap.BoardFollow)
	}
	if st.ExpandedPosts != nil && len(snap.ExpandedPosts) > 0 {
		cloned := maps.Clone(snap.ExpandedPosts)
		st.ExpandedPosts.Set(cloned)
		for seq, sig := range st.postExpandedSigs {
			sig.Set(cloned[seq])
		}
		for seq, open := range cloned {
			if open {
				st.PostExpandedSignal(seq).Set(true)
			}
		}
	}
	if st.MembersQuery != nil {
		st.MembersQuery.Set(snap.MembersQuery)
	}
	if st.RetiredExpanded != nil {
		st.RetiredExpanded.Set(snap.RetiredExpanded)
	}
	if st.ProgressExpanded != nil {
		st.ProgressExpanded.Set(snap.ProgressExpanded)
	}
	for k, open := range snap.ThreadOpen {
		st.ThreadOpenSignal(k, open).Set(open)
	}
	if st.GraphMode != nil && snap.GraphMode != "" {
		st.GraphMode.Set(snap.GraphMode)
	}
	if st.GraphSeq != nil && snap.GraphSeq >= 0 {
		st.GraphSeq.Set(snap.GraphSeq)
	}
	if st.GraphLive != nil {
		st.GraphLive.Set(snap.GraphLive)
	}
	if st.GraphHideInactive != nil {
		st.GraphHideInactive.Set(snap.GraphHideInactive)
	}
	if st.GraphExpandAll != nil {
		st.GraphExpandAll.Set(snap.GraphExpandAll)
	}
	if st.GraphPacing != nil && snap.GraphPacing != "" {
		st.GraphPacing.Set(snap.GraphPacing)
	}
	if st.GraphSpeed != nil && snap.GraphSpeed > 0 {
		st.GraphSpeed.Set(snap.GraphSpeed)
	}
	if st.OverviewScroll != nil && snap.OverviewScrollY > 0 {
		st.OverviewScroll.ScrollTo(0, snap.OverviewScrollY)
	}
	if st.BoardScroll != nil && snap.BoardScrollY > 0 {
		st.BoardScroll.ScrollTo(0, snap.BoardScrollY)
	}
	if st.MembersScroll != nil && snap.MembersScrollY > 0 {
		st.MembersScroll.ScrollTo(0, snap.MembersScrollY)
	}
	if st.WorkerScroll != nil && snap.WorkerScrollY > 0 {
		if st.WorkerSession != nil && st.WorkerSession.FollowingEnd != nil {
			st.WorkerSession.FollowingEnd.Set(false)
		}
		st.WorkerScroll.ScrollTo(0, snap.WorkerScrollY)
	}
}

func containsFold(haystack, lowerNeedle string) bool {
	if lowerNeedle == "" {
		return true
	}
	if len(lowerNeedle) > len(haystack) {
		return false
	}
	for i := 0; i < len(lowerNeedle); i++ {
		if lowerNeedle[i] >= 0x80 {
			return strings.Contains(strings.ToLower(haystack), lowerNeedle)
		}
	}
	first := lowerNeedle[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	limit := len(haystack) - len(lowerNeedle)
	for i := 0; i <= limit; i++ {
		c := haystack[i]
		if c != first && c != firstUpper {
			continue
		}
		matched := true
		for j := 1; j < len(lowerNeedle); j++ {
			hc := haystack[i+j]
			if hc >= 'A' && hc <= 'Z' {
				hc += 'a' - 'A'
			}
			if hc != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func findMember(snap swarmcore.Snapshot, nameOrID string) (swarmcore.Member, bool) {
	needle := strings.TrimSpace(nameOrID)
	for _, m := range snap.Members {
		if m.Name == needle || (m.ConversationID != "" && m.ConversationID == needle) {
			return m, true
		}
	}
	for _, m := range snap.Members {
		if strings.EqualFold(m.Name, needle) {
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
	a := strings.TrimSpace(actor)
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
			if !containsFold(p.Text, q) &&
				!containsFold(p.Agent, q) &&
				!slices.ContainsFunc(p.Recipients, func(r string) bool {
					return containsFold(r, q)
				}) {
				continue
			}
		}
		out = append(out, p)
	}
	return out
}

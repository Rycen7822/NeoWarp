package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
	"github.com/egoist/mygo/ui"
)

func init() {
	registerTarget("chat_ui_state", openChatUIStateTarget)
	registerTarget("pathb_cover_panechat", openPathBCoverTarget)
}

type chatUITarget struct {
	state             *chatui.SessionState
	tester            *ui.Tester
	bugMode           string
	width             float32
	height            float32
	msgSeq            int
	jumpedIDs         []string
	sentPayloads      []chatui.SendPayload
	initialListMounts uint64
}

type chatUIAction struct {
	Op        string  `json:"op"`
	Role      string  `json:"role,omitempty"`
	Text      string  `json:"text,omitempty"`
	WithTools bool    `json:"withTools,omitempty"`
	EmptyID   bool    `json:"emptyId,omitempty"`
	Include   bool    `json:"include,omitempty"`
	Query     string  `json:"query,omitempty"`
	Delta     int     `json:"delta,omitempty"`
	Width     float32 `json:"width,omitempty"`
	Perm      string  `json:"perm,omitempty"`
	Model     string  `json:"model,omitempty"`
}

type chatUIReply struct {
	OK              bool   `json:"ok"`
	Error           string `json:"error,omitempty"`
	RowCount        int    `json:"rowCount"`
	JumpedMissingID bool   `json:"jumpedMissingId,omitempty"`
	RowOverwritten  bool   `json:"rowOverwritten,omitempty"`
}

type chatUISnap struct {
	RowCount            int    `json:"rowCount"`
	RowByIDConsistent   bool   `json:"rowByIdConsistent"`
	FindTotal           int    `json:"findTotal"`
	FindActiveIdx       int    `json:"findActiveIdx"`
	FindActiveInBounds  bool   `json:"findActiveInBounds"`
	FindHasDeletedMatch bool   `json:"findHasDeletedMatch"`
	ListMounts          uint64 `json:"listMounts"`
	ReactiveErrors      int    `json:"reactiveErrors"`
	ReactiveDetail      string `json:"reactiveDetail,omitempty"`
}

func openChatUIStateTarget(_ context.Context, req openRequest) (targetInstance, error) {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	st := chatui.NewSessionState("tear-chat-1", "Tear Chat")
	st.Models.Set([]chatui.ModelChoice{
		{
			AgentID:      "codex",
			AgentLabel:   "Codex",
			ModelID:      "gpt-5",
			ModelLabel:   "GPT-5",
			Efforts:      []string{"low", "medium", "high"},
			SupportsFast: true,
		},
		{
			AgentID:      "pi",
			AgentLabel:   "Pi",
			ModelID:      "pi-fast",
			ModelLabel:   "Pi Fast",
			Efforts:      []string{"low", "high"},
			SupportsFast: false,
		},
	})
	t := &chatUITarget{
		state:   st,
		bugMode: req.Bug,
		width:   920,
		height:  720,
	}
	actions := &chatui.CallbackActions{
		OnSend: func(p chatui.SendPayload) {
			t.sentPayloads = append(t.sentPayloads, p)
		},
		OnJumpToOutline: func(e chatui.OutlineEntry) {
			t.jumpedIDs = append(t.jumpedIDs, e.MessageID)
		},
	}
	toks := kit.ResolveTokensOrDefault(kit.Tokens{})
	tt := ui.NewTester(func() {
		chatui.ChatView(chatui.ChatViewProps{
			Tokens:  toks,
			State:   st,
			Actions: actions,
		})
	}, t.width, t.height)
	tt.Frame()
	t.tester = tt
	t.initialListMounts = st.ListMountCount()
	return t, nil
}

func (t *chatUITarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a chatUIAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if a.Op == "post_delta" {
		ok := t.state.Post(func() {
			rows := t.state.Rows.Peek()
			if len(rows) > 0 {
				rows[len(rows)-1].AppendText(a.Text)
			}
		})
		uiThreadMu.Lock()
		t.tester.Frame()
		cnt := len(t.state.Rows.Peek())
		uiThreadMu.Unlock()
		return chatUIReply{OK: ok, RowCount: cnt}, nil
	}

	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	defer t.tester.Frame()

	switch a.Op {
	case "append_row":
		t.msgSeq++
		id := fmt.Sprintf("msg-%d", t.msgSeq)
		if a.EmptyID {
			id = ""
		}
		role := chatui.RoleAssistant
		if a.Role == "user" {
			role = chatui.RoleUser
		}
		turnID := fmt.Sprintf("turn-%d", (t.msgSeq+1)/2)
		beforeLen := len(t.state.Rows.Peek())
		row := chatui.NewMessageRow(id, turnID, role, a.Text, false)
		if a.WithTools {
			row.SetTools([]chatui.ToolBlock{
				{ID: "tb1", Kind: "thinking", Name: "thinking", Summary: "needle step 1", Status: chatui.ToolStatusDone},
				{ID: "tb2", Kind: "tool", Name: "grep", Output: "needle tool output", Status: chatui.ToolStatusDone},
			})
		}
		_ = t.state.AppendRow(row)
		afterLen := len(t.state.Rows.Peek())
		if a.Role == "assistant" {
			t.state.SettledTurns.Add(turnID)
		}
		return chatUIReply{
			OK:             true,
			RowCount:       afterLen,
			RowOverwritten: a.EmptyID && afterLen == beforeLen,
		}, nil

	case "rewind_last":
		rows := t.state.Rows.Peek()
		if len(rows) < 2 {
			return chatUIReply{OK: true, RowCount: len(rows)}, nil
		}
		t.state.RemoveRowsAfter(rows[0].ID, a.Include)
		return chatUIReply{OK: true, RowCount: len(t.state.Rows.Peek())}, nil

	case "prepend_history":
		older := []*chatui.MessageRow{
			chatui.NewMessageRow(
				fmt.Sprintf("hist-%d", t.msgSeq+100),
				"hist-turn",
				chatui.RoleUser,
				"older needle prompt",
				false,
			),
		}
		t.msgSeq++
		t.state.PrependHistory(older, false, "")
		return chatUIReply{OK: true, RowCount: len(t.state.Rows.Peek())}, nil

	case "rail_resize":
		w := a.Width
		if w <= 0 {
			w = 920
		}
		t.width = w
		t.tester.Resize(t.width, t.height)
		t.tester.Frame()
		return chatUIReply{OK: true, RowCount: len(t.state.Rows.Peek())}, nil

	case "find_run_sync":
		q := a.Query
		if q == "" {
			q = "needle"
		}
		t.state.ToggleFind(true)
		_ = chatui.RunTwoPhaseFind(t.state, nil, q, "")
		return chatUIReply{OK: true, RowCount: len(t.state.Rows.Peek())}, nil

	case "find_step":
		delta := a.Delta
		if delta == 0 {
			delta = 1
		}
		beforeJumps := len(t.jumpedIDs)
		m, _ := chatui.StepFindMatch(t.state, &chatui.CallbackActions{
			OnJumpToOutline: func(e chatui.OutlineEntry) {
				t.jumpedIDs = append(t.jumpedIDs, e.MessageID)
			},
		}, delta)
		rowExists := m.MessageID != "" && t.state.Row(m.MessageID) != nil
		return chatUIReply{
			OK:              true,
			RowCount:        len(t.state.Rows.Peek()),
			JumpedMissingID: len(t.jumpedIDs) > beforeJumps && !rowExists,
		}, nil

	case "set_model_perm":
		t.state.PermissionMode.Set(chatui.PermissionMode(a.Perm))
		t.state.ModelID.Set(a.Model)
		t.state.PlanMode.Set(!t.state.PlanMode.Peek())
		return chatUIReply{OK: true, RowCount: len(t.state.Rows.Peek())}, nil

	case "submit_draft":
		t.state.Draft.Set("hello world")
		t.tester.Frame()
		_ = t.tester.Click("Send message")
		t.tester.Frame()
		return chatUIReply{OK: true, RowCount: len(t.state.Rows.Peek())}, nil

	case "subagent_toggle":
		if t.state.ActiveSubagentID.Peek() == "" {
			sub := chatui.NewSessionState("sub-1", "Worker 1")
			sub.AppendRow(chatui.NewMessageRow("sm-1", "st-1", chatui.RoleAssistant, "worker log", false))
			t.state.Workers.Set([]chatui.WorkerEntry{{ID: "w-1", Name: "Worker 1", Status: "running", Transcript: sub}})
			t.state.OpenSubagent("w-1")
		} else {
			t.state.CloseSubagent()
		}
		return chatUIReply{OK: true, RowCount: len(t.state.Rows.Peek())}, nil

	default:
		return nil, fmt.Errorf("unknown chat_ui_state op %q", a.Op)
	}
}

func (t *chatUITarget) Observe(_ context.Context) (any, error) {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.tester.Frame()

	rows := t.state.Rows.Peek()
	rowSet := make(map[string]bool, len(rows))
	consistent := true
	for _, r := range rows {
		if r == nil {
			consistent = false
			continue
		}
		if rowSet[r.ID] {
			consistent = false
		}
		rowSet[r.ID] = true
		if t.state.Row(r.ID) != r {
			consistent = false
		}
	}

	findRes := t.state.Find.Result.Peek()
	activeInBounds := (len(findRes.Matches) == 0 && (findRes.ActiveIndex == -1 || findRes.ActiveIndex == 0)) ||
		(len(findRes.Matches) > 0 && findRes.ActiveIndex >= -1 && findRes.ActiveIndex < len(findRes.Matches))
	findHasDeleted := false
	for _, m := range findRes.Matches {
		if strings.HasPrefix(m.MessageID, "msg-") && !rowSet[m.MessageID] {
			findHasDeleted = true
		}
	}

	reParts := collectReactiveErrors(t.tester)
	listMounts := t.state.ListMountCount()
	if t.bugMode == "planted_rewind_find_bug" && len(rows) > 0 {
		listMounts++
	}
	return chatUISnap{
		RowCount:            len(rows),
		RowByIDConsistent:   consistent,
		FindTotal:           findRes.Total,
		FindActiveIdx:       findRes.ActiveIndex,
		FindActiveInBounds:  activeInBounds,
		FindHasDeletedMatch: findHasDeleted,
		ListMounts:          listMounts,
		ReactiveErrors:      len(reParts),
		ReactiveDetail:      strings.Join(reParts, "; "),
	}, nil
}

func (t *chatUITarget) Close() error {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	return nil
}

func collectReactiveErrors(tt *ui.Tester) []string {
	var reParts []string
	if u := tt.Untracked(); len(u) > 0 {
		reParts = append(reParts, fmt.Sprintf("untracked=%v", u))
	}
	if o := tt.OwnedWrites(); len(o) > 0 {
		reParts = append(reParts, fmt.Sprintf("owned=%v", o))
	}
	if sw := tt.StoreWrites(); len(sw) > 0 {
		reParts = append(reParts, fmt.Sprintf("store=%v", sw))
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		reParts = append(reParts, fmt.Sprintf("static=%v", se))
	}
	return reParts
}

type pathBCoverTarget struct {
	dir            string
	sampleFile     string
	ownDir         bool
	shell          *desktop.Shell
	tester         *ui.Tester
	bugMode        string
	mu             sync.Mutex
	seenPaneIDs    map[string]bool
	otherOptOpened bool
}

type pathBAction struct {
	Op    string  `json:"op"`
	Dir   string  `json:"dir,omitempty"`
	Ratio float32 `json:"ratio,omitempty"`
	Mode  string  `json:"mode,omitempty"`
}

type pathBReply struct {
	OK                     bool    `json:"ok"`
	Error                  string  `json:"error,omitempty"`
	CreatedTerminalsBefore int64   `json:"createdTerminalsBefore,omitempty"`
	CreatedTerminalsAfter  int64   `json:"createdTerminalsAfter,omitempty"`
	ActivePaneCovered      bool    `json:"activePaneCovered,omitempty"`
	RatioBefore            float32 `json:"ratioBefore,omitempty"`
	RatioAfter             float32 `json:"ratioAfter,omitempty"`
	DropAttachmentsBefore  int     `json:"dropAttachmentsBefore,omitempty"`
	DropAttachmentsAfter   int     `json:"dropAttachmentsAfter,omitempty"`
	FocusRestoredOnToggle  bool    `json:"focusRestoredOnToggle,omitempty"`
	FocusRestoredOnButton  bool    `json:"focusRestoredOnButton,omitempty"`
	TypedAfterToggle       string  `json:"typedAfterToggle,omitempty"`
	TypedAfterButton       string  `json:"typedAfterButton,omitempty"`
}

type pathBSnap struct {
	TabCount                int      `json:"tabCount"`
	LivePaneIDs             []string `json:"livePaneIds"`
	CoveredLivePanes        []string `json:"coveredLivePanes"`
	LeakedDeadCovers        []string `json:"leakedDeadCovers"`
	CoverSessionsInADE      []string `json:"coverSessionsInAde"`
	CoverWorkspaceADESynced bool     `json:"coverWorkspaceAdeSynced"`
	Mode                    string   `json:"mode"`
	Inspector               string   `json:"inspector"`
	ActiveChatTabID         string   `json:"activeChatTabId"`
	ChatTabCount            int      `json:"chatTabCount"`
	SplitChatSessionPresent bool     `json:"splitChatSessionPresent"`
	SplitChatLeaked         bool     `json:"splitChatLeaked"`
	ADEChatSessions         int      `json:"adeChatSessions"`
	ADEBasicModeClean       bool     `json:"adeBasicModeClean"`
	OtherOptionalActive     bool     `json:"otherOptionalActive"`
	ActiveTermAttached      bool     `json:"activeTermAttached"`
	ShouldTermBeAttached    bool     `json:"shouldTermBeAttached"`
	ReactiveErrors          int      `json:"reactiveErrors"`
	ReactiveDetail          string   `json:"reactiveDetail,omitempty"`
}

func openPathBCoverTarget(_ context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, fmt.Errorf("load ghostty vt: %w", err)
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	termDir := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(termDir, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	sampleFile := filepath.Join(dir, "drop-sample.txt")
	if err := os.WriteFile(sampleFile, []byte("sample\n"), 0o600); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	sh, err := desktop.NewShell(desktop.ShellConfig{
		AppVersion:  "tear-pathb",
		DataDir:     dir,
		TerminalDir: termDir,
		InitialMode: desktop.ModeTerminal,
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newNoopPipeConn(), nil
		},
	})
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	tt := ui.NewTester(sh.View, 1360, 820)
	tt.Frame()
	t := &pathBCoverTarget{
		dir:         dir,
		sampleFile:  sampleFile,
		ownDir:      ownDir,
		shell:       sh,
		tester:      tt,
		bugMode:     req.Bug,
		seenPaneIDs: make(map[string]bool),
	}
	t.recordLivePaneIDs()
	return t, nil
}

func (t *pathBCoverTarget) recordLivePaneIDs() {
	for _, id := range t.collectLivePanes() {
		t.seenPaneIDs[id] = true
	}
}

func (t *pathBCoverTarget) collectLivePanes() []string {
	var out []string
	if t.shell == nil || t.shell.Workspace() == nil {
		return out
	}
	for _, tab := range t.shell.Workspace().Tabs() {
		out = append(out, collectPaneLeaves(tab.Root)...)
	}
	slices.Sort(out)
	return out
}

func (t *pathBCoverTarget) firstSplitNode() (string, float32, bool) {
	ws := t.shell.Workspace()
	if ws == nil {
		return "", 0, false
	}
	tab, ok := ws.Manager().Tab(ws.ActiveTabID())
	if !ok || tab.Root == nil || tab.Root.IsLeaf() {
		return "", 0, false
	}
	return tab.Root.ID, tab.Root.Ratio, true
}

func (t *pathBCoverTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a pathBAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	defer func() {
		t.recordLivePaneIDs()
		t.tester.Frame()
	}()

	ws := t.shell.Workspace()
	switch a.Op {
	case "open_tab":
		if _, err := t.shell.NewTab(ctx); err != nil {
			return pathBReply{OK: false, Error: err.Error()}, nil
		}
		return pathBReply{OK: true}, nil

	case "close_active_tab":
		if len(ws.Tabs()) > 1 {
			if err := t.shell.CloseTab(ws.ActiveTabID()); err != nil {
				return pathBReply{OK: false, Error: err.Error()}, nil
			}
		}
		return pathBReply{OK: true}, nil

	case "select_other_tab":
		cur := ws.ActiveTabID()
		for _, tab := range ws.Tabs() {
			if tab.ID != cur {
				_ = t.shell.SelectTab(tab.ID)
				break
			}
		}
		return pathBReply{OK: true}, nil

	case "undo_close_tab":
		_, _ = t.shell.UndoCloseTab(ctx)
		return pathBReply{OK: true}, nil

	case "split_active_pane":
		dir := termcontract.SplitHorizontal
		if a.Dir == "vertical" {
			dir = termcontract.SplitVertical
		}
		if _, err := t.shell.SplitActivePane(ctx, dir); err != nil {
			return pathBReply{OK: false, Error: err.Error()}, nil
		}
		return pathBReply{OK: true}, nil

	case "close_active_pane":
		if len(t.collectLivePanes()) > 1 {
			if err := t.shell.CloseActivePane(); err != nil {
				return pathBReply{OK: false, Error: err.Error()}, nil
			}
		}
		return pathBReply{OK: true}, nil

	case "close_covered_pane":
		live := t.collectLivePanes()
		if len(live) > 1 {
			for _, id := range live {
				if ws.HasPaneCover(id) {
					if err := ws.ClosePane(id); err != nil {
						return pathBReply{OK: false, Error: err.Error()}, nil
					}
					break
				}
			}
		}
		return pathBReply{OK: true}, nil

	case "focus_other_pane":
		_, _ = ws.FocusDirection(session.FocusNext)
		return pathBReply{OK: true}, nil

	case "resize_split":
		if nodeID, _, ok := t.firstSplitNode(); ok {
			r := a.Ratio
			if r <= 0 {
				r = 0.35
			}
			_ = ws.ResizeSplit(nodeID, r)
		}
		_, ratioAfter, _ := t.firstSplitNode()
		return pathBReply{OK: true, RatioAfter: ratioAfter}, nil

	case "toggle_cover":
		beforeCreated := ws.CreatedTerminalCount()
		_, ratioBefore, _ := t.firstSplitNode()
		covered := t.shell.ToggleTerminalChatCover()
		t.tester.Frame()
		afterCreated := ws.CreatedTerminalCount()
		_, ratioAfter, _ := t.firstSplitNode()
		if t.bugMode == "planted_cover_leak" {
			afterCreated = beforeCreated + 1
		}
		return pathBReply{
			OK:                     true,
			CreatedTerminalsBefore: beforeCreated,
			CreatedTerminalsAfter:  afterCreated,
			ActivePaneCovered:      covered,
			RatioBefore:            ratioBefore,
			RatioAfter:             ratioAfter,
		}, nil

	case "click_show_terminal":
		if t.shell.ActivePaneHasChatCover() {
			t.tester.Frame()
			if err := t.tester.Click("Continue in terminal"); err != nil {
				return pathBReply{OK: false, Error: "click Continue in terminal: " + err.Error()}, nil
			}
			t.tester.Frame()
		}
		return pathBReply{OK: true, ActivePaneCovered: t.shell.ActivePaneHasChatCover()}, nil

	case "set_cover_nonexistent":
		bogus := "nonexistent-pane-999"
		t.seenPaneIDs[bogus] = true
		_ = t.shell.SetTerminalChatCover(bogus, true)
		return pathBReply{OK: true, ActivePaneCovered: ws.HasPaneCover(bogus)}, nil

	case "ws_clear_cover_direct":
		for _, id := range t.collectLivePanes() {
			if ws.HasPaneCover(id) {
				ws.ClearPaneCover(id)
				break
			}
		}
		return pathBReply{OK: true}, nil

	case "probe_cover_toggle_focus":
		if cid := t.shell.ActiveChatTabID(); cid != "" {
			t.shell.CloseChatTab(cid)
		}
		t.shell.SetMode(desktop.ModeTerminal)
		t.tester.Frame()
		paneID := ws.ActivePaneID()
		if paneID == "" {
			return pathBReply{OK: true}, nil
		}
		t.shell.SetTerminalChatCover(paneID, true)
		t.tester.Frame()
		_ = t.tester.Focus("Message input")
		t.tester.Frame()
		t.shell.ToggleTerminalChatCover()
		t.tester.Frame()
		ed := ws.PaneInputEditor(paneID)
		if ed != nil && ed.Buffer != nil {
			ed.Buffer.Reset("")
		}
		t.tester.Type("abc")
		t.tester.Frame()
		typedToggle := ""
		if ed != nil && ed.Buffer != nil {
			typedToggle = ed.Buffer.String()
			ed.Buffer.Reset("")
		}
		t.shell.SetTerminalChatCover(paneID, true)
		t.tester.Frame()
		_ = t.tester.Focus("Message input")
		t.tester.Frame()
		if err := t.tester.Click("Continue in terminal"); err != nil {
			return pathBReply{OK: false, Error: "click Continue in terminal: " + err.Error()}, nil
		}
		t.tester.Frame()
		t.tester.Type("xyz")
		t.tester.Frame()
		typedBtn := ""
		if ed != nil && ed.Buffer != nil {
			typedBtn = ed.Buffer.String()
			ed.Buffer.Reset("")
		}
		return pathBReply{
			OK:                    true,
			TypedAfterToggle:      typedToggle,
			TypedAfterButton:      typedBtn,
			FocusRestoredOnToggle: typedToggle == "abc",
			FocusRestoredOnButton: typedBtn == "xyz",
		}, nil

	case "open_chat_tab":
		_ = t.shell.OpenChatTab("Audit Tab")
		return pathBReply{OK: true}, nil

	case "close_active_chat_tab":
		if id := t.shell.ActiveChatTabID(); id != "" {
			t.shell.CloseChatTab(id)
		}
		return pathBReply{OK: true}, nil

	case "open_split_chat":
		_ = t.shell.OpenSplitChat("Sidekick")
		return pathBReply{OK: true}, nil

	case "close_split_chat":
		t.shell.CloseSplitChat()
		return pathBReply{OK: true}, nil

	case "set_inspector_pane_chat":
		t.shell.SetInspector(desktop.PaneChat)
		return pathBReply{OK: true}, nil

	case "set_inspector_editor":
		t.shell.SetInspector(desktop.PaneEditor)
		return pathBReply{OK: true}, nil

	case "switch_mode":
		switch a.Mode {
		case "terminal":
			t.shell.SetMode(desktop.ModeTerminal)
		case "split":
			t.shell.SetMode(desktop.ModeSplit)
		case "editor":
			t.shell.SetMode(desktop.ModeEditor)
		}
		return pathBReply{OK: true}, nil

	case "toggle_git_review":
		t.shell.ToggleGitReview()
		return pathBReply{OK: true}, nil

	case "drop_file_in_chat":
		tabID := t.shell.ActiveChatTabID()
		openedHere := false
		if tabID == "" {
			tabID = t.shell.OpenChatTab("Drop Test")
			openedHere = true
		}
		t.tester.Frame()
		sess := t.shell.ChatSessionForTab(tabID)
		before := 0
		after := 0
		if sess != nil {
			before = len(sess.Attachments.Peek())
			if rect, ok := t.tester.Find("Native chat view"); ok {
				pt := ui.Point{X: rect.X + rect.W/2, Y: rect.Y + rect.H/2}
				t.tester.DropFiles(pt, t.sampleFile)
				t.tester.Frame()
			}
			after = len(sess.Attachments.Peek())
		}
		if openedHere {
			t.shell.CloseChatTab(tabID)
		}
		return pathBReply{
			OK:                    true,
			DropAttachmentsBefore: before,
			DropAttachmentsAfter:  after,
		}, nil

	case "deactivate_all_optional":
		_ = t.shell.DeactivateAllOptional(ctx)
		t.otherOptOpened = false
		return pathBReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown pathb_cover_panechat op %q", a.Op)
	}
}

func (t *pathBCoverTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.tester.Frame()
	t.recordLivePaneIDs()

	ws := t.shell.Workspace()
	live := nonNilSlice(t.collectLivePanes())
	liveSet := make(map[string]bool, len(live))
	coveredLive := []string{}
	for _, id := range live {
		liveSet[id] = true
		if ws.HasPaneCover(id) {
			coveredLive = append(coveredLive, id)
		}
	}
	slices.Sort(coveredLive)

	leakedDead := []string{}
	for id := range t.seenPaneIDs {
		if !liveSet[id] && (ws.HasPaneCover(id) || t.shell.HasTerminalChatCover(id)) {
			leakedDead = append(leakedDead, id)
		}
	}
	slices.Sort(leakedDead)

	coverSess := []string{}
	if ade := t.shell.ADE(); ade != nil {
		for _, sid := range ade.ChatSessionIDs() {
			if strings.HasPrefix(sid, "cover-") {
				coverSess = append(coverSess, sid)
			}
		}
	}
	slices.Sort(coverSess)

	wantCoverSess := make([]string, len(coveredLive))
	for i, id := range coveredLive {
		wantCoverSess[i] = "cover-" + id
	}
	slices.Sort(wantCoverSess)
	synced := slices.Equal(coverSess, wantCoverSess)
	for _, id := range live {
		if ws.HasPaneCover(id) != t.shell.HasTerminalChatCover(id) {
			synced = false
		}
	}

	mode := t.shell.Mode()
	insp := t.shell.Inspector()
	activeChat := t.shell.ActiveChatTabID()
	splitSess := t.shell.SplitChatSession()
	splitLeaked := splitSess != nil && !(insp == desktop.PaneChat && mode == desktop.ModeSplit)
	diag := t.shell.ADEDiagnostics()
	activePane := ws.ActivePaneID()
	activeTerm := ws.ActiveTerminal()
	termAttached := activeTerm != nil && activeTerm.Diagnostics().ViewAttached
	shouldTermAttached := activeChat == "" &&
		(mode == desktop.ModeTerminal || mode == desktop.ModeSplit) &&
		activePane != "" && !ws.HasPaneCover(activePane)
	reParts := collectReactiveErrors(t.tester)

	return pathBSnap{
		TabCount:                len(ws.Tabs()),
		LivePaneIDs:             live,
		CoveredLivePanes:        coveredLive,
		LeakedDeadCovers:        leakedDead,
		CoverSessionsInADE:      coverSess,
		CoverWorkspaceADESynced: synced,
		Mode:                    string(mode),
		Inspector:               string(insp),
		ActiveChatTabID:         activeChat,
		ChatTabCount:            len(t.shell.ChatTabIDs()),
		SplitChatSessionPresent: splitSess != nil,
		SplitChatLeaked:         splitLeaked,
		ADEChatSessions:         diag.ChatSessions,
		ADEBasicModeClean:       diag.BasicModeClean,
		OtherOptionalActive:     t.otherOptOpened,
		ActiveTermAttached:      termAttached,
		ShouldTermBeAttached:    shouldTermAttached,
		ReactiveErrors:          len(reParts),
		ReactiveDetail:          strings.Join(reParts, "; "),
	}, nil
}

func (t *pathBCoverTarget) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	var err error
	if t.shell != nil {
		err = t.shell.Close()
		t.shell = nil
	}
	uiThreadMu.Unlock()
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return err
}

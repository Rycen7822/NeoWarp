package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mygoterm "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
	"github.com/Rycen7822/NeoWarp/internal/terminal/shell"
)

type controllablePipeConn struct {
	mu         sync.Mutex
	cond       *sync.Cond
	paused     bool
	writeDelay time.Duration
	inFlight   atomic.Int32
	written    bytes.Buffer
	readCh     chan []byte
	closed     bool
	closedCh   chan struct{}
	closeOnce  sync.Once
}

func newControllablePipeConn() *controllablePipeConn {
	c := &controllablePipeConn{
		readCh:   make(chan []byte, 64),
		closedCh: make(chan struct{}),
	}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *controllablePipeConn) SetPaused(paused bool) {
	c.mu.Lock()
	c.paused = paused
	if !paused {
		c.cond.Broadcast()
	}
	c.mu.Unlock()
}

func (c *controllablePipeConn) SetWriteDelay(d time.Duration) {
	c.mu.Lock()
	c.writeDelay = d
	c.mu.Unlock()
}

func (c *controllablePipeConn) Read(p []byte) (int, error) {
	select {
	case chunk := <-c.readCh:
		return copy(p, chunk), nil
	case <-c.closedCh:
		return 0, io.EOF
	}
}

func (c *controllablePipeConn) Write(p []byte) (int, error) {
	c.inFlight.Add(1)
	defer c.inFlight.Add(-1)
	c.mu.Lock()
	for c.paused && !c.closed {
		c.cond.Wait()
	}
	if c.closed {
		c.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	d := c.writeDelay
	c.mu.Unlock()

	if d > 0 {
		time.Sleep(d)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	n, err := c.written.Write(p)
	c.mu.Unlock()
	return n, err
}

func (c *controllablePipeConn) WrittenString() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.written.String()
}

func (c *controllablePipeConn) ResetWritten() {
	c.mu.Lock()
	c.written.Reset()
	c.mu.Unlock()
}

func (c *controllablePipeConn) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.cond.Broadcast()
		c.mu.Unlock()
		close(c.closedCh)
	})
	return nil
}

type workspaceWarpTarget struct {
	dir       string
	ownDir    bool
	bug       string
	ws        *workspace.Workspace
	tester    *ui.Tester
	remount   *ui.Signal[int]
	qConn     *controllablePipeConn
	qTerm     *mygoterm.Terminal
	mu        sync.Mutex
	conns     map[string]*controllablePipeConn
	seq       atomic.Int64
	qBulkTags []string
	wsClosed  bool
}

type wsWarpAction struct {
	Op        string `json:"op"`
	TabID     string `json:"tabId,omitempty"`
	PaneID    string `json:"paneId,omitempty"`
	Text      string `json:"text,omitempty"`
	SizeBytes int    `json:"sizeBytes,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Key       string `json:"key,omitempty"`
	CancelMs  int    `json:"cancelMs,omitempty"`
	Paused    bool   `json:"paused,omitempty"`
	Tag       string `json:"tag,omitempty"`
	Burst     int    `json:"burst,omitempty"`
}

type wsWarpReply struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Handled bool   `json:"handled,omitempty"`
}

type wsWarpSnap struct {
	TabIDs               []string `json:"tabIds"`
	InputMode            string   `json:"inputMode"`
	EditorText           string   `json:"editorText"`
	EditorCanUndo        bool     `json:"editorCanUndo"`
	HistoryLen           int      `json:"historyLen"`
	HistoryBytes         int      `json:"historyBytes"`
	HistoryMaxEntryBytes int      `json:"historyMaxEntryBytes"`
	HistoryHasConsecDup  bool     `json:"historyHasConsecDup"`
	ReactiveWarnings     int      `json:"reactiveWarnings"`
	QQueueBytes          int      `json:"qQueueBytes"`
	QQueueItems          int      `json:"qQueueItems"`
	QPrioBytes           int      `json:"qPrioBytes"`
	QHasPending          bool     `json:"qHasPending"`
	QOpenPasteCount      int      `json:"qOpenPasteCount"`
	QClosePasteCount     int      `json:"qClosePasteCount"`
	QPasteNestingErr     bool     `json:"qPasteNestingErr"`
	QBulkInterleaved     bool     `json:"qBulkInterleaved"`
}

func init() {
	registerTarget("workspace_warp_osc", openWorkspaceWarpTarget)
}

func openWorkspaceWarpTarget(_ context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, fmt.Errorf("terminal.Load failed: %w", err)
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	workDir := filepath.Join(dir, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	t := &workspaceWarpTarget{
		dir:     workDir,
		ownDir:  ownDir,
		bug:     req.Bug,
		remount: ui.NewSignal(0),
		conns:   make(map[string]*controllablePipeConn),
	}

	t.qConn = newControllablePipeConn()
	t.qConn.SetWriteDelay(time.Millisecond)
	qTerm, err := mygoterm.New(mygoterm.Options{
		Conn:            t.qConn,
		InputQueueLimit: 8192,
		QueryQueueLimit: 4096,
		Scrollback:      64 << 10,
		ImageLimit:      -1,
		NoBlink:         true,
		NoExitMessage:   true,
	})
	if err != nil {
		_ = t.qConn.Close()
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	qTerm.Feed([]byte("\x1b[?2004h"))
	t.qTerm = qTerm

	bm := session.NewBudgetManager(
		terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 2 << 20,
			GlobalScrollbackBytes:      6 << 20,
			InputQueueBytes:            32 << 10,
			QueryQueueBytes:            8 << 10,
		},
		session.WithMaxPerTerminalScrollback(4<<20),
		session.WithOverflowPolicy(session.OverflowEvictLRU),
		session.WithEvictionProtection(func(sid string) bool {
			return t.ws != nil && t.ws.Manager().IsSessionVisible(sid)
		}),
		session.WithEvictionHandler(func(sid string, _ int) {
			if t.ws != nil {
				t.ws.Manager().SyncSessionScrollback(sid)
			}
		}),
	)

	t.ws = workspace.New(workspace.Config{
		InputMode: config.InputModeWarp,
		Budget:    bm,
		NoBlink:   true,
		ConnFactory: func(_ context.Context, spec terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			c := newControllablePipeConn()
			t.mu.Lock()
			t.conns[spec.SessionID] = c
			t.mu.Unlock()
			return c, nil
		},
		OSCParserFactory: func() terminal.OSCStreamParser {
			return shell.NewOSCParser()
		},
	})

	tab, err := t.ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		CWD:              workDir,
		ShellIntegration: true,
	})
	if err != nil {
		_ = t.Close()
		return nil, err
	}
	t.ws.HandleOSC133(tab.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})

	uiThreadMu.Lock()
	t.tester = ui.NewTester(func() {
		ui.Dynamic(func() {
			_ = t.remount.Get()
			ui.Untrack(func() struct{} {
				ui.Column().Children(func() {
					kit.TitleTabBar(kit.TitleTabBarProps{
						Tabs: func() []kit.TabItem {
							tabs := t.ws.Tabs()
							items := make([]kit.TabItem, len(tabs))
							for i, tb := range tabs {
								items[i] = kit.TabItem{ID: tb.ID, Title: tb.Title, Closable: true}
							}
							return items
						},
						ActiveID: t.ws.ActiveTabID,
					})
					t.ws.View()
				})
				return struct{}{}
			})
		})
	}, 960, 600)
	t.tester.Frame()
	uiThreadMu.Unlock()
	return t, nil
}

func (t *workspaceWarpTarget) activeConn() *controllablePipeConn {
	paneID := t.ws.ActivePaneID()
	if paneID == "" {
		return nil
	}
	sess := t.ws.SessionForPane(paneID)
	if sess == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.conns[sess.ID()]
}

func (t *workspaceWarpTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a wsWarpAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "submit_cmd":
		paneID := a.PaneID
		if paneID == "" {
			paneID = t.ws.ActivePaneID()
		}
		if paneID == "" {
			return wsWarpReply{OK: false, Error: "no active pane"}, nil
		}
		cmd := a.Text
		if a.SizeBytes > 0 {
			tag := fmt.Sprintf("CMD_%d_", t.seq.Add(1))
			padLen := max(a.SizeBytes-len(tag)-6, 1)
			cmd = "echo " + tag + strings.Repeat("x", padLen)
		}
		return wsWarpReply{OK: t.ws.SubmitCommand(paneID, cmd)}, nil

	case "submit_burst_history":
		paneID := t.ws.ActivePaneID()
		if paneID == "" {
			return wsWarpReply{OK: false, Error: "no active pane"}, nil
		}
		n := a.Burst
		if n <= 0 {
			n = 25
		}
		sz := a.SizeBytes
		if sz <= 0 {
			sz = 48 << 10
		}
		body := strings.Repeat("h", sz)
		for i := range n {
			t.ws.SubmitCommand(paneID, fmt.Sprintf("h%d_%s_%d", t.seq.Add(1), body, i))
		}
		return wsWarpReply{OK: true}, nil

	case "ed_set_draft":
		uiThreadMu.Lock()
		defer uiThreadMu.Unlock()
		paneID := t.ws.ActivePaneID()
		if paneID == "" {
			return wsWarpReply{OK: false}, nil
		}
		ed := t.ws.PaneInputEditor(paneID)
		if ed == nil {
			return wsWarpReply{OK: false}, nil
		}
		ed.Buffer.Set(a.Text)
		end := ed.Buffer.Len()
		ed.Select(end, end)
		return wsWarpReply{OK: true}, nil

	case "ed_key":
		uiThreadMu.Lock()
		defer uiThreadMu.Unlock()
		paneID := t.ws.ActivePaneID()
		if paneID == "" {
			return wsWarpReply{OK: false}, nil
		}
		ed := t.ws.PaneInputEditor(paneID)
		if ed == nil || ed.OnInput == nil {
			return wsWarpReply{OK: false}, nil
		}
		var ev editor.InputEvent
		switch a.Key {
		case "up":
			ev = editor.InputEvent{Kind: editor.InputKeyDown, Key: ui.KeyUp}
		case "down":
			ev = editor.InputEvent{Kind: editor.InputKeyDown, Key: ui.KeyDown}
		case "enter":
			ev = editor.InputEvent{Kind: editor.InputKeyDown, Key: ui.KeyEnter}
		case "ctrl_u":
			ev = editor.InputEvent{Kind: editor.InputKeyDown, Mods: ui.Ctrl, Key: ui.KeyU}
		case "ctrl_c":
			ev = editor.InputEvent{Kind: editor.InputKeyDown, Mods: ui.Ctrl, Key: ui.KeyC}
		case "ctrl_l":
			ev = editor.InputEvent{Kind: editor.InputKeyDown, Mods: ui.Ctrl, Key: ui.KeyL}
		case "text":
			ed.Insert(a.Text)
			ev = editor.InputEvent{Kind: editor.InputText, Text: a.Text}
		default:
			return wsWarpReply{OK: false, Error: "unknown key"}, nil
		}
		return wsWarpReply{OK: true, Handled: ed.OnInput(ev)}, nil

	case "set_input_mode":
		uiThreadMu.Lock()
		defer uiThreadMu.Unlock()
		mode := config.InputModeWarp
		if a.Mode == "shell" {
			mode = config.InputModeShell
		}
		t.ws.SetInputMode(mode)
		t.tester.Frame()
		return wsWarpReply{OK: true}, nil

	case "open_tab":
		uiThreadMu.Lock()
		defer uiThreadMu.Unlock()
		tab, err := t.ws.OpenTab(ctx, terminal.SessionLaunchSpec{
			Host:             terminal.HostLocal,
			Shell:            terminal.ShellPwsh,
			CWD:              t.dir,
			ShellIntegration: true,
		})
		if err != nil {
			return wsWarpReply{OK: false, Error: err.Error()}, nil
		}
		t.ws.HandleOSC133(tab.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
		return wsWarpReply{OK: true}, nil

	case "close_tab":
		uiThreadMu.Lock()
		defer uiThreadMu.Unlock()
		tid := a.TabID
		if tid == "" {
			tid = t.ws.ActiveTabID()
		}
		if tid == "" {
			return wsWarpReply{OK: false}, nil
		}
		if err := t.ws.CloseTab(tid); err != nil {
			return wsWarpReply{OK: false, Error: err.Error()}, nil
		}
		return wsWarpReply{OK: true}, nil

	case "select_tab":
		uiThreadMu.Lock()
		defer uiThreadMu.Unlock()
		if a.TabID == "" {
			return wsWarpReply{OK: false}, nil
		}
		if err := t.ws.SelectTab(a.TabID); err != nil {
			return wsWarpReply{OK: false, Error: err.Error()}, nil
		}
		return wsWarpReply{OK: true}, nil

	case "osc_storm":
		tabs := t.ws.Tabs()
		n := a.Burst
		if n <= 0 {
			n = 20
		}
		for i := range n {
			for _, tab := range tabs {
				t.ws.Manager().HandleTitle(tab.ActivePaneID, fmt.Sprintf("storm-%d-%s", i, tab.ID))
			}
		}
		return wsWarpReply{OK: true}, nil

	case "remount_view":
		uiThreadMu.Lock()
		defer uiThreadMu.Unlock()
		t.remount.Set(t.remount.Peek() + 1)
		t.tester.Frame()
		return wsWarpReply{OK: true}, nil

	case "q_pause":
		t.qConn.SetPaused(a.Paused)
		return wsWarpReply{OK: true}, nil

	case "q_send_bulk":
		tag := a.Tag
		if tag == "" {
			tag = fmt.Sprintf("B%d", t.seq.Add(1))
		}
		bodyLen := 14000
		if a.SizeBytes > 0 {
			bodyLen = a.SizeBytes
		}
		unit := tag + ","
		reps := bodyLen/len(unit) + 1
		payload := "<" + tag + ":" + strings.Repeat(unit, reps) + ":" + tag + ">"
		t.mu.Lock()
		t.qBulkTags = append(t.qBulkTags, tag)
		t.mu.Unlock()
		t.qTerm.Send([]byte(payload))
		return wsWarpReply{OK: true}, nil

	case "q_send_small":
		tag := a.Tag
		if tag == "" {
			tag = fmt.Sprintf("M%d", t.seq.Add(1))
		}
		t.qTerm.Send([]byte("[SM:" + tag + "]"))
		return wsWarpReply{OK: true}, nil

	case "q_paste_context":
		bodyLen := 14000
		if a.SizeBytes > 0 {
			bodyLen = a.SizeBytes
		}
		timeoutMs := a.CancelMs
		if timeoutMs <= 0 {
			timeoutMs = 80
		}
		pctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
		defer cancel()
		err := t.qTerm.PasteContext(pctx, strings.Repeat("P", bodyLen))
		if t.bug == "corrupt-paste-trailer" {
			t.qConn.mu.Lock()
			_, _ = t.qConn.written.Write([]byte("\x1b[200~UNCLOSED"))
			t.qConn.mu.Unlock()
		}
		if err != nil {
			return wsWarpReply{OK: false, Error: err.Error()}, nil
		}
		return wsWarpReply{OK: true}, nil

	case "q_cancel_input":
		_ = t.qTerm.CancelInput()
		return wsWarpReply{OK: true}, nil

	case "q_send_priority":
		return wsWarpReply{OK: t.qTerm.SendPriority([]byte{0x03})}, nil

	case "q_drain":
		t.qConn.SetPaused(false)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			d := t.qTerm.Diagnostics()
			if !t.qTerm.HasPendingInput() && d.InputQueueBytes == 0 && d.PriorityQueueBytes == 0 && t.qConn.inFlight.Load() == 0 {
				time.Sleep(2 * time.Millisecond)
				d2 := t.qTerm.Diagnostics()
				if !t.qTerm.HasPendingInput() && d2.InputQueueBytes == 0 && d2.PriorityQueueBytes == 0 && t.qConn.inFlight.Load() == 0 {
					break
				}
			}
			time.Sleep(2 * time.Millisecond)
		}
		return wsWarpReply{OK: true}, nil

	case "ws_submit_during_paste":
		paneID := t.ws.ActivePaneID()
		term := t.ws.TerminalForPane(paneID)
		conn := t.activeConn()
		if paneID == "" || term == nil || conn == nil {
			return wsWarpReply{OK: true}, nil
		}
		conn.ResetWritten()
		conn.SetPaused(true)
		pctx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
		defer cancel()
		pasteDone := make(chan error, 1)
		go func() {
			pasteDone <- term.PasteContext(pctx, strings.Repeat("P", 48<<10))
		}()
		waitStart := time.Now()
		for time.Since(waitStart) < 40*time.Millisecond && !term.HasPendingInput() {
			time.Sleep(time.Millisecond)
		}
		beforeDrop := term.Diagnostics().InputDroppedBytes
		ok := t.ws.SubmitCommand(paneID, fmt.Sprintf("echo WARP_KEEP_%d", t.seq.Add(1)))
		conn.SetPaused(false)
		<-pasteDone
		afterDrop := term.Diagnostics().InputDroppedBytes
		if ok && afterDrop > beforeDrop {
			return wsWarpReply{
				OK:    false,
				Error: fmt.Sprintf("SubmitCommand dropped %d bytes during PasteContext", afterDrop-beforeDrop),
			}, nil
		}
		return wsWarpReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown workspace_warp_osc op %q", a.Op)
	}
}

func checkBracketedPasteBalance(data string) (opens, closes int, nestingErr bool) {
	const openSeq = "\x1b[200~"
	const closeSeq = "\x1b[201~"
	depth := 0
	for i := 0; i < len(data); {
		if strings.HasPrefix(data[i:], openSeq) {
			opens++
			depth++
			if depth > 1 {
				nestingErr = true
			}
			i += len(openSeq)
			continue
		}
		if strings.HasPrefix(data[i:], closeSeq) {
			closes++
			depth--
			if depth < 0 {
				nestingErr = true
			}
			i += len(closeSeq)
			continue
		}
		i++
	}
	return opens, closes, nestingErr
}

func checkBulkInterleaving(data string, tags []string) bool {
	for _, tag := range tags {
		startTok := "<" + tag + ":"
		unit := tag + ","
		endTok := ":" + tag + ">"
		sIdx := strings.Index(data, startTok)
		if sIdx < 0 {
			continue
		}
		afterStart := sIdx + len(startTok)
		eIdx := strings.Index(data[afterStart:], endTok)
		var region string
		if eIdx >= 0 {
			region = data[afterStart : afterStart+eIdx]
		} else {
			lastUnit := strings.LastIndex(data[afterStart:], unit)
			if lastUnit < 0 {
				continue
			}
			region = data[afterStart : afterStart+lastUnit+len(unit)]
		}
		cleaned := strings.ReplaceAll(region, "\x03", "")
		if strings.Contains(cleaned, "[SM:") || strings.Contains(cleaned, "\x1b[200~") || strings.Contains(cleaned, "<B") {
			return true
		}
	}
	return false
}

func (t *workspaceWarpTarget) Observe(_ context.Context) (any, error) {
	tabs := t.ws.Tabs()
	tabIDs := make([]string, 0, len(tabs))
	for _, tb := range tabs {
		tabIDs = append(tabIDs, tb.ID)
	}

	activePane := t.ws.ActivePaneID()
	edText := ""
	canUndo := false
	histLen := 0
	histBytes := 0
	histMaxEntry := 0
	hasConsecDup := false
	if activePane != "" {
		uiThreadMu.Lock()
		if ed := t.ws.PaneInputEditor(activePane); ed != nil && ed.Buffer != nil {
			edText = ed.Buffer.String()
			canUndo = ed.Buffer.CanUndo()
		}
		uiThreadMu.Unlock()
		hist := t.ws.PaneInputHistory(activePane)
		histLen = len(hist)
		for i, h := range hist {
			histBytes += len(h)
			if len(h) > histMaxEntry {
				histMaxEntry = len(h)
			}
			if i > 0 && hist[i-1] == h {
				hasConsecDup = true
			}
		}
	}

	qDiag := t.qTerm.Diagnostics()
	qWritten := t.qConn.WrittenString()
	opens, closes, nestingErr := checkBracketedPasteBalance(qWritten)

	t.mu.Lock()
	bulkTags := append([]string(nil), t.qBulkTags...)
	t.mu.Unlock()
	bulkInterleaved := checkBulkInterleaving(qWritten, bulkTags)

	warnCount := 0
	uiThreadMu.Lock()
	if t.tester != nil {
		warnCount = len(t.tester.Untracked()) + len(t.tester.OwnedWrites()) + len(t.tester.StaticEffects())
	}
	uiThreadMu.Unlock()

	return wsWarpSnap{
		TabIDs:               tabIDs,
		InputMode:            string(t.ws.InputMode()),
		EditorText:           edText,
		EditorCanUndo:        canUndo,
		HistoryLen:           histLen,
		HistoryBytes:         histBytes,
		HistoryMaxEntryBytes: histMaxEntry,
		HistoryHasConsecDup:  hasConsecDup,
		ReactiveWarnings:     warnCount,
		QQueueBytes:          qDiag.InputQueueBytes,
		QQueueItems:          qDiag.InputQueueItems,
		QPrioBytes:           qDiag.PriorityQueueBytes,
		QHasPending:          t.qTerm.HasPendingInput(),
		QOpenPasteCount:      opens,
		QClosePasteCount:     closes,
		QPasteNestingErr:     nestingErr,
		QBulkInterleaved:     bulkInterleaved,
	}, nil
}

func (t *workspaceWarpTarget) Close() error {
	if t.qConn != nil {
		t.qConn.SetPaused(false)
	}
	if t.qTerm != nil {
		_ = t.qTerm.Close()
		t.qTerm = nil
	}
	if t.qConn != nil {
		_ = t.qConn.Close()
	}
	uiThreadMu.Lock()
	if t.ws != nil && !t.wsClosed {
		t.wsClosed = true
		_ = t.ws.Close()
	}
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	uiThreadMu.Unlock()
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(filepath.Dir(t.dir))
	}
	return nil
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

func init() {
	registerTarget("chat_state_cards_openui", openChatStateCardsTarget)
}

type cscTarget struct {
	bugMode string
	state   *chatui.SessionState
	tester  *ui.Tester
	width   float32
	height  float32

	mu              sync.Mutex
	seq             int
	trackedDiscKeys map[string]cscTrackedDisclosure

	lruMu       sync.Mutex
	lru         *chatui.ImageLRU
	lruOpts     *markdown.Options
	lruMaxBytes int64
	lruSeq      int

	dir             string
	ownDir          bool
	shell           *desktop.Shell
	shTester        *ui.Tester
	rpcSrv          *ipc.Server
	rpcCli          *ipc.Client
	rpcFail         atomic.Bool
	rpcCalls        atomic.Int32
	rpcGateMu       sync.Mutex
	rpcGatePromptID string
	rpcGateCh       chan struct{}
	rpcGateEntered  chan struct{}
	rpcFailPromptID string
	regTabID        string
	botTabID        string
}

type cscTrackedDisclosure struct {
	rowID           string
	key             string
	kind            string
	streaming       bool
	manuallyToggled bool
	expectedOpen    bool
}

type cscAction struct {
	Op          string  `json:"op"`
	Kind        string  `json:"kind,omitempty"`
	RowID       string  `json:"rowId,omitempty"`
	Text        string  `json:"text,omitempty"`
	Include     bool    `json:"include,omitempty"`
	StepDelta   int     `json:"stepDelta,omitempty"`
	OptIdx      int     `json:"optIdx,omitempty"`
	Feedback    string  `json:"feedback,omitempty"`
	CustomText  string  `json:"customText,omitempty"`
	FailRPC     bool    `json:"failRpc,omitempty"`
	Query       string  `json:"query,omitempty"`
	Width       float32 `json:"width,omitempty"`
	LRUOp       string  `json:"lruOp,omitempty"`
	URL         string  `json:"url,omitempty"`
	ImgSide     int     `json:"imgSide,omitempty"`
	NewLimitMB  int     `json:"newLimitMb,omitempty"`
	InPlaceDiff bool    `json:"inPlaceDiff,omitempty"`
	FileCount   int     `json:"fileCount,omitempty"`
	GateVariant string  `json:"gateVariant,omitempty"`
}

type cscReply struct {
	OK                       bool     `json:"ok"`
	Panicked                 bool     `json:"panicked,omitempty"`
	Panic                    string   `json:"panic,omitempty"`
	Error                    string   `json:"error,omitempty"`
	Detail                   string   `json:"detail,omitempty"`
	DisclosureOpen           *bool    `json:"disclosureOpen,omitempty"`
	ManualResetViolated      bool     `json:"manualResetViolated,omitempty"`
	AutoCollapseViolated     bool     `json:"autoCollapseViolated,omitempty"`
	StaleDisclosureMapLen    int      `json:"staleDisclosureMapLen,omitempty"`
	StaleDisclosureReused    bool     `json:"staleDisclosureReused,omitempty"`
	PromptStepHeader         string   `json:"promptStepHeader,omitempty"`
	PromptRollbackRestored   bool     `json:"promptRollbackRestored,omitempty"`
	PromptRollbackStateExact bool     `json:"promptRollbackStateExact,omitempty"`
	PromptStaleResurrected   bool     `json:"promptStaleResurrected,omitempty"`
	PromptFreeTextPolluted   bool     `json:"promptFreeTextPolluted,omitempty"`
	PromptD3ContractOK       bool     `json:"promptD3ContractOk,omitempty"`
	PromptD3Detail           string   `json:"promptD3Detail,omitempty"`
	MetaAllCollected         bool     `json:"metaAllCollected,omitempty"`
	MetaSurvivors            int      `json:"metaSurvivors,omitempty"`
	LRUTotalBytes            int64    `json:"lruTotalBytes,omitempty"`
	LRUMaxBytes              int64    `json:"lruMaxBytes,omitempty"`
	LRULen                   int      `json:"lruLen,omitempty"`
	LRUBytesExceeded         bool     `json:"lruBytesExceeded,omitempty"`
	LRUAccountingDrift       bool     `json:"lruAccountingDrift,omitempty"`
	FindThinkingOpened       bool     `json:"findThinkingOpened"`
	DiffRollupCountParity    bool     `json:"diffRollupCountParity,omitempty"`
	DiffRollupVisible        bool     `json:"diffRollupVisible,omitempty"`
	TokensMonotonicOK        bool     `json:"tokensMonotonicOk,omitempty"`
	RadiiPrecisionOK         bool     `json:"radiiPrecisionOk,omitempty"`
	ContrastOK               bool     `json:"contrastOk,omitempty"`
	TokenViolations          []string `json:"tokenViolations,omitempty"`
	OpenUIGateOK             bool     `json:"openuiGateOk,omitempty"`
	OpenUIGateDetail         string   `json:"openuiGateDetail,omitempty"`
}

type cscSnap struct {
	RowCount             int     `json:"rowCount"`
	RowMapConsistent     bool    `json:"rowMapConsistent"`
	DisclosureOpenLen    int     `json:"disclosureOpenLen"`
	DisclosureTouchedLen int     `json:"disclosureTouchedLen"`
	FindOpen             bool    `json:"findOpen"`
	FindTotal            int     `json:"findTotal"`
	FindActiveIdx        int     `json:"findActiveIdx"`
	FindActiveInBounds   bool    `json:"findActiveInBounds"`
	FindHasDeletedMatch  bool    `json:"findHasDeletedMatch"`
	OutlineLen           int     `json:"outlineLen"`
	UserRowCount         int     `json:"userRowCount"`
	OutlineParity        bool    `json:"outlineParity"`
	RailVisible          bool    `json:"railVisible"`
	Width                float32 `json:"width"`
	HasActivePrompt      bool    `json:"hasActivePrompt"`
	PromptKind           string  `json:"promptKind,omitempty"`
	PromptStepIdx        int     `json:"promptStepIdx"`
	LRUTotalBytes        int64   `json:"lruTotalBytes"`
	LRUMaxBytes          int64   `json:"lruMaxBytes"`
	LRULen               int     `json:"lruLen"`
	ReactiveErrors       int     `json:"reactiveErrors"`
	ReactiveDetail       string  `json:"reactiveDetail,omitempty"`
}

func cscUnexportedMapKeys(ptr any, field string) []string {
	v := reflect.ValueOf(ptr)
	if !v.IsValid() || v.IsNil() {
		return nil
	}
	f := v.Elem().FieldByName(field)
	if !f.IsValid() || f.IsNil() {
		return nil
	}
	rkeys := f.MapKeys()
	out := make([]string, 0, len(rkeys))
	for _, k := range rkeys {
		out = append(out, k.String())
	}
	return out
}

func cscStaleDisclosureCount(st *chatui.SessionState, field string) int {
	stale := 0
	for _, k := range cscUnexportedMapKeys(st, field) {
		rowID := k
		if prefix, _, ok := strings.Cut(k, ":tool:"); ok {
			rowID = prefix
		} else if prefix, _, ok := strings.Cut(k, ":diff:"); ok {
			rowID = prefix
		} else if prefix, ok := strings.CutSuffix(k, "-reasoning"); ok {
			rowID = prefix
		}
		if st.Row(rowID) == nil {
			stale++
		}
	}
	return stale
}

func cscUnexportedMapLen(ptr any, field string) int {
	v := reflect.ValueOf(ptr)
	if !v.IsValid() || v.IsNil() {
		return 0
	}
	f := v.Elem().FieldByName(field)
	if !f.IsValid() || f.IsNil() {
		return 0
	}
	return f.Len()
}

func cscUnexportedInt64(ptr any, field string) int64 {
	v := reflect.ValueOf(ptr)
	if !v.IsValid() || v.IsNil() {
		return 0
	}
	f := v.Elem().FieldByName(field)
	if !f.IsValid() {
		return 0
	}
	return f.Int()
}

func openChatStateCardsTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	termDir := filepath.Join(dir, "ws")
	if err := os.MkdirAll(termDir, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	t := &cscTarget{
		bugMode:         req.Bug,
		width:           960,
		height:          740,
		trackedDiscKeys: make(map[string]cscTrackedDisclosure),
		lruOpts:         &markdown.Options{},
		lruMaxBytes:     chatui.DefaultImageLRUBytes,
		dir:             dir,
		ownDir:          ownDir,
	}
	t.lru = chatui.NewImageLRU(t.lruOpts, chatui.DefaultImageLRUCapacity)

	st := chatui.NewSessionState("tear-chat-cards", "Tear Chat Cards")
	st.EnableOpenUI = true
	t.state = st

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "tear-chat-cards-rpc"})
	var modelsCalls atomic.Int32
	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, _ json.RawMessage) (any, error) {
		modelsCalls.Add(1)
		return map[string]any{"models": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatPromptResolve, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		pid, _ := p["prompt_id"].(string)

		t.rpcGateMu.Lock()
		gateCh := t.rpcGateCh
		enteredCh := t.rpcGateEntered
		gatePID := t.rpcGatePromptID
		failPID := t.rpcFailPromptID
		t.rpcGateMu.Unlock()

		if gatePID != "" && pid == gatePID && gateCh != nil {
			if enteredCh != nil {
				select {
				case enteredCh <- struct{}{}:
				default:
				}
			}
			<-gateCh
		}
		t.rpcCalls.Add(1)
		if (failPID != "" && pid == failPID) || t.rpcFail.Load() {
			return nil, errors.New("prompt expired on daemon")
		}
		return map[string]any{"prompt_id": pid, "decision": p["decision"]}, nil
	})
	t.rpcSrv = srv

	sh, err := desktop.NewShell(desktop.ShellConfig{
		AppVersion:  "tear-chat-cards",
		DataDir:     dir,
		TerminalDir: termDir,
		InitialMode: desktop.ModeTerminal,
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newNoopPipeConn(), nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		srv.CloseConnections()
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	t.shell = sh
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-chat-cards"}
	cli, err := sh.ADE().ConnectDaemon(ctx, &ep)
	if err != nil {
		_ = sh.Close()
		srv.CloseConnections()
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	t.rpcCli = cli

	uiThreadMu.Lock()
	toks := kit.ResolveTokensOrDefault(kit.Tokens{})
	tt := ui.NewTester(func() {
		chatui.ChatView(chatui.ChatViewProps{
			Tokens:  toks,
			State:   st,
			Actions: &chatui.CallbackActions{},
		})
	}, t.width, t.height)
	tt.Frame()
	t.tester = tt

	shTT := ui.NewTester(sh.View, 1280, 760)
	shTT.Frame()
	t.shTester = shTT

	waitModels := func(want int32) {
		deadline := time.Now().Add(200 * time.Millisecond)
		for time.Now().Before(deadline) {
			shTT.Frame()
			if modelsCalls.Load() >= want {
				shTT.Frame()
				return
			}
			time.Sleep(1 * time.Millisecond)
		}
	}

	beforeReg := modelsCalls.Load()
	t.regTabID = sh.OpenChatTab("Regular Gate")
	shTT.Frame()
	waitModels(beforeReg + 1)

	_ = sh.SetBotsEnabled(true)
	beforeBot := modelsCalls.Load()
	t.botTabID = sh.OpenBotChatTab("bot-gate", "default", "Gate Bot", true)
	shTT.Frame()
	waitModels(beforeBot + 1)

	sh.ActivateChatTab(t.regTabID)
	shTT.Frame()
	uiThreadMu.Unlock()

	return t, nil
}

func (t *cscTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a cscAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}

	switch a.Op {
	case "image_lru_op":
		return t.opImageLRU(a), nil
	case "check_tokens_matrix":
		return t.opCheckTokensMatrix(), nil
	case "markdown_meta_churn":
		return t.opMarkdownMetaChurn(), nil
	case "post_delta":
		ok := t.state.Post(func() {
			rows := t.state.Rows.Peek()
			if len(rows) > 0 {
				rows[len(rows)-1].AppendText(a.Text)
			}
		})
		uiThreadMu.Lock()
		t.tester.Frame()
		uiThreadMu.Unlock()
		return cscReply{OK: ok}, nil
	}

	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	switch a.Op {
	case "append_disclosure_row":
		return t.opAppendDisclosureRow(a), nil
	case "stream_token_delta":
		return t.opStreamTokenDelta(a), nil
	case "manual_toggle_disclosure":
		return t.opManualToggleDisclosure(), nil
	case "finish_stream_row":
		return t.opFinishStreamRow(), nil
	case "clear_or_rewind":
		return t.opClearOrRewind(a), nil
	case "set_prompt_approval":
		return t.opSetPromptApproval(), nil
	case "set_prompt_question":
		return t.opSetPromptQuestion(), nil
	case "prompt_step_nav":
		return t.opPromptStepNav(a.StepDelta), nil
	case "prompt_pick_or_freetext":
		return t.opPromptPickOrFreeText(a), nil
	case "prompt_d3_feedback":
		return t.opPromptD3Feedback(a), nil
	case "prompt_shell_rollback":
		return t.opPromptShellRollback(a.FailRPC), nil
	case "prompt_shell_stale_rollback_race":
		return t.opPromptShellStaleRollbackRace(), nil
	case "find_op":
		return t.opFind(a), nil
	case "rail_op":
		return t.opRail(a), nil
	case "turn_diff_rollup_op":
		return t.opTurnDiffRollup(a), nil
	case "check_openui_gate":
		return t.opCheckOpenUIGate(a.GateVariant), nil
	default:
		return nil, fmt.Errorf("unknown chat_state_cards_openui op %q", a.Op)
	}
}

func (t *cscTarget) opAppendDisclosureRow(a cscAction) cscReply {
	t.mu.Lock()
	t.seq++
	seq := t.seq
	t.mu.Unlock()

	rowID := a.RowID
	if rowID == "" {
		rowID = fmt.Sprintf("disc-%d", seq)
	}
	existedBefore := t.state.Row(rowID) != nil
	turnID := fmt.Sprintf("turn-%d", seq)
	kind := a.Kind
	if kind == "" {
		kind = "reasoning_row"
	}

	var key string
	var isStreaming bool
	initOpen := false
	switch kind {
	case "reasoning_row":
		t.state.Busy.Set(true)
		row := chatui.NewMessageRow(rowID, turnID, chatui.RoleReasoning, "Initial reasoning token", true)
		t.state.AppendRow(row)
		key = rowID + "-reasoning"
		isStreaming = true
		initOpen = true
	case "thinking_blk":
		t.state.Busy.Set(true)
		row := chatui.NewMessageRow(rowID, turnID, chatui.RoleAssistant, "Working...", true)
		row.SetTools([]chatui.ToolBlock{{
			ID:             "tb-think",
			Kind:           "thinking",
			Name:           "thinking",
			Output:         "needle thinking body",
			Status:         chatui.ToolStatusRunning,
			ActiveThinking: true,
		}})
		t.state.AppendRow(row)
		key = rowID + ":tool:tb-think"
		isStreaming = true
		initOpen = true
	case "reasoning_blk":
		t.state.Busy.Set(true)
		row := chatui.NewMessageRow(rowID, turnID, chatui.RoleAssistant, "Reasoning block...", true)
		row.SetTools([]chatui.ToolBlock{{
			ID:             "tb-reason",
			Kind:           "reasoning",
			Name:           "reasoning",
			Output:         "reasoning block body",
			Status:         chatui.ToolStatusRunning,
			ActiveThinking: true,
		}})
		t.state.AppendRow(row)
		key = rowID + ":tool:tb-reason"
		isStreaming = true
		initOpen = true
	case "diff_blk":
		row := chatui.NewMessageRow(rowID, turnID, chatui.RoleAssistant, "Edited file", false)
		row.SetTools([]chatui.ToolBlock{{
			ID:        "tb-diff",
			Kind:      "tool",
			Name:      "edit_file",
			Path:      "main.go",
			Output:    "edited",
			DiffPatch: "--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old\n+new\n",
			Additions: 1,
			Deletions: 1,
			Status:    chatui.ToolStatusDone,
		}})
		t.state.AppendRow(row)
		key = rowID + ":tool:tb-diff"
		isStreaming = false
	}

	t.tester.Frame()
	sig := t.state.DisclosureOpenSignal(key, initOpen)
	gotOpen := sig.Peek()
	findHit := false
	if t.state.Find != nil {
		res := t.state.Find.Result.Peek()
		if res.Total > 0 && res.ActiveIndex >= 0 && res.ActiveIndex < len(res.Matches) &&
			res.Matches[res.ActiveIndex].MessageID == rowID {
			findHit = true
		}
	}
	reused := !existedBefore && !findHit && gotOpen != initOpen

	t.mu.Lock()
	prev, hadPrev := t.trackedDiscKeys[key]
	if existedBefore && hadPrev {
		prev.streaming = isStreaming
		t.trackedDiscKeys[key] = prev
	} else {
		t.trackedDiscKeys[key] = cscTrackedDisclosure{
			rowID:           rowID,
			key:             key,
			kind:            kind,
			streaming:       isStreaming,
			manuallyToggled: false,
			expectedOpen:    gotOpen,
		}
	}
	t.mu.Unlock()

	return cscReply{
		OK:                    true,
		DisclosureOpen:        &gotOpen,
		StaleDisclosureReused: reused,
		Detail:                fmt.Sprintf("key=%s kind=%s gotOpen=%v initOpen=%v", key, kind, gotOpen, initOpen),
	}
}

func (t *cscTarget) opManualToggleDisclosure() cscReply {
	t.mu.Lock()
	var chosen *cscTrackedDisclosure
	keys := make([]string, 0, len(t.trackedDiscKeys))
	for k := range t.trackedDiscKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		td := t.trackedDiscKeys[k]
		if t.state.Row(td.rowID) != nil {
			cp := td
			chosen = &cp
			if td.streaming {
				break
			}
		}
	}
	t.mu.Unlock()

	if chosen == nil {
		return cscReply{OK: true}
	}
	sig := t.state.DisclosureOpenSignal(chosen.key, chosen.expectedOpen)
	next := !sig.Peek()
	t.state.SetDisclosureOpenManual(chosen.key, next)
	t.tester.Frame()

	t.mu.Lock()
	chosen.manuallyToggled = true
	chosen.expectedOpen = next
	t.trackedDiscKeys[chosen.key] = *chosen
	t.mu.Unlock()

	got := sig.Peek()
	return cscReply{
		OK:             true,
		DisclosureOpen: &got,
		Detail:         fmt.Sprintf("toggled key=%s to %v", chosen.key, got),
	}
}

func (t *cscTarget) opStreamTokenDelta(a cscAction) cscReply {
	t.mu.Lock()
	keys := make([]string, 0, len(t.trackedDiscKeys))
	for k := range t.trackedDiscKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var active []cscTrackedDisclosure
	for _, k := range keys {
		td := t.trackedDiscKeys[k]
		if td.streaming && t.state.Row(td.rowID) != nil {
			active = append(active, td)
		}
	}
	t.mu.Unlock()

	if len(active) == 0 {
		return cscReply{OK: true}
	}
	td := active[0]
	row := t.state.Row(td.rowID)
	beforeOpen := t.state.DisclosureOpenSignal(td.key, td.expectedOpen).Peek()
	delta := a.Text
	if delta == "" {
		delta = "\nmore streamed tokens"
	}
	switch td.kind {
	case "reasoning_row":
		row.AppendText(delta)
	case "thinking_blk", "reasoning_blk":
		blks := row.Tools.Peek()
		if len(blks) > 0 {
			blks[0].Output += delta
			row.SetTools(blks)
		}
		row.AppendText(" .")
	}

	if t.bugMode == "planted_chat_disclosure_bug" && td.manuallyToggled {
		sig := t.state.DisclosureOpenSignal(td.key, td.expectedOpen)
		sig.Set(!td.expectedOpen)
	}

	t.tester.Frame()
	got := t.state.DisclosureOpenSignal(td.key, td.expectedOpen).Peek()
	violated := td.manuallyToggled && (got != beforeOpen || (beforeOpen == td.expectedOpen && got != td.expectedOpen))
	return cscReply{
		OK:                  true,
		DisclosureOpen:      &got,
		ManualResetViolated: violated,
		Detail: fmt.Sprintf("key=%s manual=%v before=%v want=%v got=%v",
			td.key, td.manuallyToggled, beforeOpen, td.expectedOpen, got),
	}
}

func (t *cscTarget) opFinishStreamRow() cscReply {
	t.mu.Lock()
	keys := make([]string, 0, len(t.trackedDiscKeys))
	for k := range t.trackedDiscKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var target *cscTrackedDisclosure
	for _, k := range keys {
		td := t.trackedDiscKeys[k]
		if td.streaming && t.state.Row(td.rowID) != nil {
			cp := td
			target = &cp
			break
		}
	}
	t.mu.Unlock()

	if target == nil {
		return cscReply{OK: true}
	}
	row := t.state.Row(target.rowID)
	switch target.kind {
	case "reasoning_row":
		row.MarkDone()
	case "thinking_blk", "reasoning_blk":
		blks := row.Tools.Peek()
		if len(blks) > 0 {
			blks[0].ActiveThinking = false
			blks[0].Status = chatui.ToolStatusDone
			row.SetTools(blks)
		}
		row.MarkDone()
	}
	t.tester.Frame()
	t.tester.Advance(240 * time.Millisecond)

	got := t.state.DisclosureOpenSignal(target.key, false).Peek()
	findHoldingOpen := false
	if t.state.Find != nil {
		res := t.state.Find.Result.Peek()
		if res.Total > 0 && res.ActiveIndex >= 0 && res.ActiveIndex < len(res.Matches) &&
			res.Matches[res.ActiveIndex].MessageID == target.rowID {
			findHoldingOpen = true
		}
	}
	manualViolated := false
	autoViolated := false
	if target.manuallyToggled {
		if got != target.expectedOpen {
			manualViolated = true
		}
	} else if findHoldingOpen {
		if !got {
			autoViolated = true
		}
		target.expectedOpen = true
	} else {
		if got {
			autoViolated = true
		}
		target.expectedOpen = false
	}

	t.mu.Lock()
	target.streaming = false
	t.trackedDiscKeys[target.key] = *target
	t.mu.Unlock()

	return cscReply{
		OK:                   true,
		DisclosureOpen:       &got,
		ManualResetViolated:  manualViolated,
		AutoCollapseViolated: autoViolated,
		Detail: fmt.Sprintf("key=%s kind=%s manual=%v want=%v got=%v",
			target.key, target.kind, target.manuallyToggled, target.expectedOpen, got),
	}
}

func (t *cscTarget) opClearOrRewind(a cscAction) cscReply {
	rows := t.state.Rows.Peek()
	if len(rows) == 0 {
		return cscReply{OK: true}
	}
	if a.Include || len(rows) == 1 {
		t.state.Clear()
		t.mu.Lock()
		clear(t.trackedDiscKeys)
		t.mu.Unlock()
	} else {
		anchor := rows[0].ID
		t.state.RemoveRowsAfter(anchor, false)
		t.mu.Lock()
		for k, td := range t.trackedDiscKeys {
			if t.state.Row(td.rowID) == nil {
				delete(t.trackedDiscKeys, k)
			}
		}
		t.mu.Unlock()
	}
	t.tester.Frame()

	openLen := cscUnexportedMapLen(t.state, "disclosureOpen")
	touchedLen := cscUnexportedMapLen(t.state, "disclosureTouched")
	liveRows := len(t.state.Rows.Peek())
	stale := cscStaleDisclosureCount(t.state, "disclosureOpen") + cscStaleDisclosureCount(t.state, "disclosureTouched")
	return cscReply{
		OK:                    true,
		StaleDisclosureMapLen: stale,
		Detail:                fmt.Sprintf("liveRows=%d openLen=%d touchedLen=%d stale=%d", liveRows, openLen, touchedLen, stale),
	}
}

func (t *cscTarget) opSetPromptApproval() cscReply {
	req := &chatui.PromptRequest{
		ID:             "prm-approval-1",
		Kind:           "approval",
		Title:          "Run go test",
		Summary:        "Execute workspace tests",
		CommandPreview: "go test ./...",
		RiskLevel:      "L2",
		AllowSession:   true,
		AllowProject:   true,
	}
	t.state.ActivePrompt.Set(req)
	t.tester.Frame()
	return cscReply{OK: true}
}

func (t *cscTarget) opSetPromptQuestion() cscReply {
	req := &chatui.PromptRequest{
		ID:    "prm-question-1",
		Kind:  "question",
		Title: "Configure build",
		Questions: []chatui.PromptQuestion{
			{
				ID:     "q1",
				Header: "Step 1",
				Prompt: "Choose target?",
				Options: []chatui.PromptOption{
					{ID: "opt-a", Label: "Alpha", Recommended: true},
					{ID: "opt-b", Label: "Beta"},
				},
			},
			{
				ID:       "q2",
				Header:   "Step 2",
				Prompt:   "Custom flag?",
				FreeText: true,
				Options: []chatui.PromptOption{
					{ID: "default-flag", Label: "Default Flag"},
					{ID: "fast-flag", Label: "Fast Flag"},
				},
			},
			{
				ID:          "q3",
				Header:      "Step 3",
				Prompt:      "Select extras?",
				MultiSelect: true,
				Options: []chatui.PromptOption{
					{ID: "lint", Label: "Lint"},
					{ID: "race", Label: "Race"},
				},
			},
		},
	}
	t.state.ActivePrompt.Set(req)
	t.tester.Frame()
	header := ""
	for _, txt := range t.tester.Texts() {
		if strings.Contains(txt, " of ") {
			header = txt
			break
		}
	}
	return cscReply{OK: true, PromptStepHeader: header}
}

func (t *cscTarget) opPromptStepNav(delta int) cscReply {
	req := t.state.ActivePrompt.Peek()
	if req == nil || req.Kind != "question" {
		return cscReply{OK: true}
	}
	cs := t.state.PromptCardStateFor(req)
	if delta == 0 {
		delta = 1
	}
	if delta > 0 {
		chatui.HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyRight})
	} else {
		chatui.HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyLeft})
	}
	t.tester.Frame()
	header := ""
	for _, txt := range t.tester.Texts() {
		if strings.Contains(txt, " of ") {
			header = txt
			break
		}
	}
	return cscReply{
		OK:               true,
		PromptStepHeader: header,
		Detail:           fmt.Sprintf("step=%d/%d header=%q", cs.StepIndex.Peek()+1, len(req.Questions), header),
	}
}

func (t *cscTarget) opPromptPickOrFreeText(a cscAction) cscReply {
	req := t.state.ActivePrompt.Peek()
	if req == nil || req.Kind != "question" {
		return cscReply{OK: true}
	}
	cs := t.state.PromptCardStateFor(req)
	q, _, ok := cs.CurrentQuestion()
	if !ok {
		return cscReply{OK: true}
	}
	if a.CustomText != "" && q.FreeText {
		delete(cs.Selected, q.ID)
		cs.SelectionRev.Set(cs.SelectionRev.Peek() + 1)
		if sig := cs.CustomAnswers[q.ID]; sig != nil {
			sig.Set(a.CustomText)
		}
		t.tester.Frame()
		_ = chatui.HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyEnter})
		t.tester.Frame()
		polluted := len(cs.Selected[q.ID]) > 0
		return cscReply{
			OK:                     true,
			PromptFreeTextPolluted: polluted,
			Detail:                 fmt.Sprintf("q=%s custom=%q selected=%v", q.ID, a.CustomText, cs.Selected[q.ID]),
		}
	}
	idx := a.OptIdx
	if idx < 0 || idx >= len(q.Options) {
		idx = 0
	}
	cs.PickOption(idx)
	t.tester.Frame()
	return cscReply{OK: true}
}

func (t *cscTarget) opPromptD3Feedback(a cscAction) cscReply {
	req := &chatui.PromptRequest{
		ID:             "prm-d3-check",
		Kind:           "approval",
		Title:          "Run migration",
		Summary:        "Apply DB migration",
		CommandPreview: "migrate up",
		AllowSession:   true,
		AllowProject:   true,
	}
	t.state.ActivePrompt.Set(req)
	t.tester.Frame()
	cs := t.state.PromptCardStateFor(req)
	cs.DeclineFeedback.Set(a.Feedback)
	t.tester.Frame()

	fbTrim := strings.TrimSpace(a.Feedback)
	hasFB := cs.HasDeclineFeedback()
	contractOK := true
	var detail string

	if fbTrim == "" {
		if hasFB {
			contractOK = false
			detail = "HasDeclineFeedback=true for empty feedback"
		}
		outEnter := chatui.HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyEnter})
		outDigit4 := chatui.HandlePromptKey(cs, ui.KeyEvent{Key: ui.Key4})
		if !outEnter.Resolved || outEnter.Resolution.Decision != "allow" || outEnter.Resolution.Scope != chatui.PromptScopeOnce {
			contractOK = false
			detail = fmt.Sprintf("empty-fb Enter=%+v want allow/once", outEnter.Resolution)
		}
		if !outDigit4.Resolved || outDigit4.Resolution.Decision != "deny" || outDigit4.Resolution.DeclineFeedback != "" {
			contractOK = false
			detail = fmt.Sprintf("empty-fb digit4=%+v want deny/empty", outDigit4.Resolution)
		}
		if _, hasOnce := t.tester.Find("Allow once"); !hasOnce {
			contractOK = false
			detail = "Allow once button missing when DeclineFeedback is empty"
		}
	} else {
		if !hasFB {
			contractOK = false
			detail = "HasDeclineFeedback=false for non-empty feedback"
		}
		if _, hasOnce := t.tester.Find("Allow once"); hasOnce {
			contractOK = false
			detail = "Allow once button still visible when DeclineFeedback is non-empty"
		}
		outEnter := chatui.HandlePromptKey(cs, ui.KeyEvent{Key: ui.KeyEnter})
		outDigit1 := chatui.HandlePromptKey(cs, ui.KeyEvent{Key: ui.Key1})
		if !outEnter.Resolved || outEnter.Resolution.Decision != "deny" || outEnter.Resolution.DeclineFeedback != fbTrim {
			contractOK = false
			detail = fmt.Sprintf("fb Enter=%+v want deny/%q", outEnter.Resolution, fbTrim)
		}
		if !outDigit1.Resolved || outDigit1.Resolution.Decision != "deny" || outDigit1.Resolution.DeclineFeedback != fbTrim {
			contractOK = false
			detail = fmt.Sprintf("fb digit1=%+v want deny/%q", outDigit1.Resolution, fbTrim)
		}
	}
	return cscReply{
		OK:                 true,
		PromptD3ContractOK: contractOK,
		PromptD3Detail:     detail,
	}
}

func (t *cscTarget) ensureShellChatSession() (*chatui.SessionState, error) {
	if !t.shell.ADE().DaemonConnected() {
		ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-chat-cards"}
		cli, err := t.shell.ADE().ConnectDaemon(context.Background(), &ep)
		if err != nil {
			return nil, err
		}
		t.rpcCli = cli
	}
	t.shell.ActivateChatTab(t.regTabID)
	t.shTester.Frame()
	sess := t.shell.ChatSessionForTab(t.regTabID)
	if sess == nil {
		return nil, errors.New("missing shell chat session")
	}
	return sess, nil
}

func (t *cscTarget) opPromptShellRollback(failRPC bool) cscReply {
	sess, err := t.ensureShellChatSession()
	if err != nil {
		return cscReply{OK: false, Error: err.Error()}
	}

	t.rpcFail.Store(failRPC)
	beforeCalls := t.rpcCalls.Load()

	req := &chatui.PromptRequest{
		ID:             "prm-shell-rb",
		Kind:           "approval",
		Title:          "Shell rollback probe",
		CommandPreview: "rm -rf /tmp/x",
		AllowSession:   true,
		AllowProject:   true,
	}
	sess.Notice.Set("")
	sess.ActivePrompt.Set(req)
	t.shTester.Frame()

	cs := sess.PromptCardStateFor(req)
	cs.DeclineFeedback.Set("do not delete")
	t.shTester.Frame()

	if err := t.shTester.Click("Decline prompt"); err != nil {
		return cscReply{OK: false, Error: "click Decline prompt: " + err.Error()}
	}
	t.shTester.Frame()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		t.shTester.Frame()
		if t.rpcCalls.Load() > beforeCalls {
			if !failRPC {
				break
			}
			if sess.ActivePrompt.Peek() == req && strings.Contains(sess.Notice.Peek(), "prompt expired") {
				break
			}
		}
		time.Sleep(1 * time.Millisecond)
	}

	if !failRPC {
		restored := sess.ActivePrompt.Peek() == nil
		return cscReply{
			OK:                       true,
			PromptRollbackRestored:   restored,
			PromptRollbackStateExact: restored,
			Detail:                   fmt.Sprintf("success path activePromptNil=%v", restored),
		}
	}

	gotReq := sess.ActivePrompt.Peek()
	noticeSnap := sess.Notice.Peek()
	restored := gotReq == req && strings.Contains(noticeSnap, "prompt expired")
	exact := false
	if gotReq != nil {
		afterCS := sess.PromptCardStateFor(gotReq)
		exact = afterCS == cs && afterCS.DeclineFeedback.Peek() == "do not delete" && !afterCS.Collapsed.Peek()
	}
	sess.ActivePrompt.Set(nil)
	sess.Notice.Set("")
	t.shTester.Frame()
	return cscReply{
		OK:                       true,
		PromptRollbackRestored:   restored,
		PromptRollbackStateExact: exact,
		Detail: fmt.Sprintf("fail path restored=%v exact=%v notice=%q",
			restored, exact, noticeSnap),
	}
}

func (t *cscTarget) opPromptShellStaleRollbackRace() cscReply {
	sess, err := t.ensureShellChatSession()
	if err != nil {
		return cscReply{OK: false, Error: err.Error()}
	}

	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	t.rpcFail.Store(false)
	t.rpcGateMu.Lock()
	t.rpcGatePromptID = "prm-stale-A"
	t.rpcGateCh = gate
	t.rpcGateEntered = entered
	t.rpcFailPromptID = "prm-stale-A"
	t.rpcGateMu.Unlock()
	defer func() {
		t.rpcGateMu.Lock()
		t.rpcGatePromptID = ""
		t.rpcGateCh = nil
		t.rpcGateEntered = nil
		t.rpcFailPromptID = ""
		t.rpcGateMu.Unlock()
	}()

	promptA := &chatui.PromptRequest{
		ID:             "prm-stale-A",
		Kind:           "approval",
		Title:          "Old Prompt A",
		CommandPreview: "echo old-A",
		AllowSession:   true,
	}
	promptB := &chatui.PromptRequest{
		ID:             "prm-fresh-B",
		Kind:           "approval",
		Title:          "New Prompt B",
		CommandPreview: "echo new-B",
		AllowSession:   true,
	}

	sess.Notice.Set("")
	sess.ActivePrompt.Set(promptA)
	t.shTester.Frame()
	if err := t.shTester.Click("Allow once"); err != nil {
		close(gate)
		return cscReply{OK: false, Error: "click Allow once A: " + err.Error()}
	}
	t.shTester.Frame()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(gate)
		return cscReply{OK: false, Error: "RPC A did not enter gate"}
	}

	beforeB := t.rpcCalls.Load()
	sess.ActivePrompt.Set(promptB)
	t.shTester.Frame()
	if err := t.shTester.Click("Allow once"); err != nil {
		close(gate)
		return cscReply{OK: false, Error: "click Allow once B: " + err.Error()}
	}
	t.shTester.Frame()
	deadlineB := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadlineB) {
		t.shTester.Frame()
		if t.rpcCalls.Load() > beforeB {
			break
		}
		time.Sleep(1 * time.Millisecond)
	}

	beforeAFinish := t.rpcCalls.Load()
	close(gate)
	deadlineA := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadlineA) {
		t.shTester.Frame()
		if t.rpcCalls.Load() > beforeAFinish {
			break
		}
		time.Sleep(1 * time.Millisecond)
	}
	time.Sleep(5 * time.Millisecond)
	t.shTester.Frame()

	got := sess.ActivePrompt.Peek()
	resurrected := got != nil && got.ID == "prm-stale-A"
	gotID := ""
	if got != nil {
		gotID = got.ID
	}
	sess.ActivePrompt.Set(nil)
	sess.Notice.Set("")
	t.shTester.Frame()
	return cscReply{
		OK:                     true,
		PromptStaleResurrected: resurrected,
		Detail:                 fmt.Sprintf("after stale RPC A error activePromptID=%q", gotID),
	}
}

func (t *cscTarget) opMarkdownMetaChurn() cscReply {
	tok := kit.ResolveTokensOrDefault(kit.Tokens{})
	const n = 8
	ptrs := make([]weak.Pointer[markdown.Options], 0, n*2)
	for i := 0; i < n; i++ {
		st := chatui.NewSessionState(fmt.Sprintf("churn-%d", i), "Churn")
		opts, lru := chatui.BuildChatMarkdownOptions(tok, 100+(i%3)*5, nil, nil)
		chatui.BindChatMarkdownLightbox(opts, st)
		ptrs = append(ptrs, weak.Make(opts))
		if i%2 == 0 {
			lru.Clear()
		}
		plain := chatui.BuildChatPlainMarkdownOptions(tok, 100)
		ptrs = append(ptrs, weak.Make(plain))
	}
	for range 4 {
		runtime.GC()
	}
	survivors := 0
	for _, wp := range ptrs {
		if wp.Value() != nil {
			survivors++
		}
	}
	return cscReply{
		OK:               true,
		MetaAllCollected: survivors == 0,
		MetaSurvivors:    survivors,
		Detail:           fmt.Sprintf("created=%d survivors=%d", len(ptrs), survivors),
	}
}

func (t *cscTarget) opImageLRU(a cscAction) cscReply {
	t.lruMu.Lock()
	defer t.lruMu.Unlock()

	switch a.LRUOp {
	case "put":
		side := a.ImgSide
		if side <= 0 {
			side = 1024
		}
		url := a.URL
		if url == "" {
			t.lruSeq++
			url = fmt.Sprintf("img://item-%d", t.lruSeq)
		}
		bmp := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, side, side)))
		t.lru.Put(url, bmp)
	case "get":
		if a.URL != "" {
			_ = t.lru.Get(a.URL)
		}
	case "set_cap":
		mb := a.NewLimitMB
		if mb <= 0 {
			mb = 64
		}
		t.lruMaxBytes = int64(mb) << 20
		t.lru.SetMaxBytes(t.lruMaxBytes)
	case "clear":
		t.lru.Clear()
	}

	totalBytes := cscUnexportedInt64(t.lru, "totalBytes")
	l := t.lru.Len()
	drift := (l == 0 && totalBytes != 0) || totalBytes < 0
	exceeded := t.lruMaxBytes > 0 && totalBytes > t.lruMaxBytes
	return cscReply{
		OK:                 true,
		LRUTotalBytes:      totalBytes,
		LRUMaxBytes:        t.lruMaxBytes,
		LRULen:             l,
		LRUBytesExceeded:   exceeded,
		LRUAccountingDrift: drift,
		Detail:             fmt.Sprintf("op=%s len=%d total=%d max=%d", a.LRUOp, l, totalBytes, t.lruMaxBytes),
	}
}

func (t *cscTarget) opFind(a cscAction) cscReply {
	switch a.Kind {
	case "open_and_search":
		q := a.Query
		if q == "" {
			q = "needle"
		}
		t.state.ToggleFind(true)
		t.state.Find.Query.Set(q)
		_ = chatui.RunTwoPhaseFind(t.state, nil, q, "")
		t.tester.Frame()
		res := t.state.Find.Result.Peek()
		openedOK := true
		if res.ActiveIndex >= 0 && res.ActiveIndex < len(res.Matches) {
			m := res.Matches[res.ActiveIndex]
			if row := t.state.Row(m.MessageID); row != nil {
				for _, blk := range row.Tools.Peek() {
					if blk.Kind == "thinking" && !blk.ActiveThinking &&
						strings.Contains(strings.ToLower(blk.Output), strings.ToLower(q)) {
						key := row.ID + ":tool:" + blk.ID
						if !t.state.DisclosureOpenSignal(key, false).Peek() {
							openedOK = false
						}
					}
				}
			}
		}
		t.mu.Lock()
		for k, td := range t.trackedDiscKeys {
			if sig := t.state.DisclosureOpenSignal(k, td.expectedOpen); sig.Peek() && !td.expectedOpen {
				td.expectedOpen = true
				t.trackedDiscKeys[k] = td
			}
		}
		t.mu.Unlock()
		return cscReply{
			OK:                 true,
			FindThinkingOpened: openedOK,
			Detail:             fmt.Sprintf("q=%q total=%d active=%d thinkingOpened=%v", q, res.Total, res.ActiveIndex, openedOK),
		}
	case "find_then_rerender_thinking":
		t.mu.Lock()
		t.seq++
		seq := t.seq
		t.mu.Unlock()
		rowID := fmt.Sprintf("find-think-%d", seq)
		needle := fmt.Sprintf("unique_find_needle_%d", seq)
		row := chatui.NewMessageRow(rowID, fmt.Sprintf("tf-%d", seq), chatui.RoleAssistant, "working", true)
		row.SetTools([]chatui.ToolBlock{{
			ID:             "tb-fin",
			Kind:           "thinking",
			Name:           "thinking",
			Output:         needle + " inside finished thinking",
			Status:         chatui.ToolStatusDone,
			ActiveThinking: false,
		}})
		t.state.AppendRow(row)
		t.state.ScrollToEnd()
		t.tester.Frame()

		t.state.ToggleFind(true)
		t.state.Find.Query.Set(needle)
		res := chatui.RunTwoPhaseFind(t.state, nil, needle, "")
		t.tester.Frame()

		key := rowID + ":tool:tb-fin"
		openAfterFind := t.state.DisclosureOpenSignal(key, false).Peek()

		blks := append(row.Tools.Peek(), chatui.ToolBlock{
			ID:      "tb-run",
			Kind:    "tool",
			Name:    "bash",
			Command: "go test ./...",
			Output:  "running...",
			Status:  chatui.ToolStatusRunning,
		})
		row.SetTools(blks)
		t.tester.Frame()

		openAfterRerender := t.state.DisclosureOpenSignal(key, false).Peek()
		t.state.CloseFind()
		t.tester.Frame()
		return cscReply{
			OK:                 true,
			FindThinkingOpened: openAfterFind && openAfterRerender,
			Detail:             fmt.Sprintf("matches=%d openAfterFind=%v openAfterRerender=%v", res.Total, openAfterFind, openAfterRerender),
		}
	case "step":
		delta := a.StepDelta
		if delta == 0 {
			delta = 1
		}
		_, _ = chatui.StepFindMatch(t.state, nil, delta)
		t.tester.Frame()
		return cscReply{OK: true, FindThinkingOpened: true}
	case "close":
		t.state.CloseFind()
		t.tester.Frame()
		return cscReply{OK: true, FindThinkingOpened: true}
	}
	return cscReply{OK: true, FindThinkingOpened: true}
}

func (t *cscTarget) opRail(a cscAction) cscReply {
	switch a.Kind {
	case "append_user":
		t.mu.Lock()
		t.seq++
		seq := t.seq
		t.mu.Unlock()
		txt := a.Text
		if txt == "" {
			txt = fmt.Sprintf("User prompt %d needle", seq)
		}
		t.state.AppendRow(chatui.NewMessageRow(fmt.Sprintf("u-%d", seq), fmt.Sprintf("tu-%d", seq), chatui.RoleUser, txt, false))
	case "edit_last_user":
		rows := t.state.Rows.Peek()
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i] != nil && rows[i].Role == chatui.RoleUser {
				rows[i].Text.Set("Edited user prompt text")
				break
			}
		}
	case "resize":
		w := a.Width
		if w <= 0 {
			w = 960
		}
		t.width = w
		t.tester.Resize(t.width, t.height)
	case "select_ticks_check":
		entries := chatui.EffectiveOutline(t.state)
		for _, maxT := range []int{1, 2, 5, 24} {
			ticks := chatui.SelectRailTicks(entries, len(entries)/2, maxT)
			if len(entries) > 0 && len(ticks) > maxT {
				return cscReply{OK: false, Error: fmt.Sprintf("SelectRailTicks exceeded maxTicks=%d: %v", maxT, ticks)}
			}
		}
	}
	t.tester.Frame()
	return cscReply{OK: true}
}

func (t *cscTarget) opTurnDiffRollup(a cscAction) cscReply {
	t.mu.Lock()
	t.seq++
	seq := t.seq
	t.mu.Unlock()

	nFiles := a.FileCount
	if nFiles <= 0 || nFiles > 7 {
		nFiles = 2
	}
	files := make([]chatui.DiffFileSummary, nFiles)
	totalAdd, totalDel := 0, 0
	for i := 0; i < nFiles; i++ {
		add := i + 2
		del := i + 1
		totalAdd += add
		totalDel += del
		files[i] = chatui.DiffFileSummary{
			Path:      fmt.Sprintf("pkg/file_%d_%d.go", seq, i),
			Additions: add,
			Deletions: del,
			Patch:     fmt.Sprintf("--- a/pkg/file_%d_%d.go\n+++ b/pkg/file_%d_%d.go\n@@ -1 +1 @@\n-old\n+new\n", seq, i, seq, i),
		}
	}
	summary := &chatui.TurnSummary{
		TurnID:         fmt.Sprintf("turn-diff-%d", seq),
		Settled:        true,
		Files:          files,
		TotalAdditions: totalAdd,
		TotalDeletions: totalDel,
	}

	rowID := fmt.Sprintf("diff-row-%d", seq)
	if a.InPlaceDiff {
		initial := chatui.NewMessageRow(rowID, summary.TurnID, chatui.RoleAssistant, "Applying edits...", true)
		t.state.AppendRow(initial)
		t.tester.Frame()

		settled := chatui.NewMessageRow(rowID, summary.TurnID, chatui.RoleAssistant, "Edits complete.", false)
		settled.TurnSummary = summary
		t.state.AppendRow(settled)
		t.tester.Frame()
	} else {
		row := chatui.NewMessageRow(rowID, summary.TurnID, chatui.RoleAssistant, "Edits complete.", false)
		row.TurnSummary = summary
		t.state.AppendRow(row)
		t.state.ScrollToEnd()
		t.tester.Frame()
	}

	t.state.ScrollToEnd()
	t.tester.Frame()

	_, rollupFound := t.tester.Find("Turn diff rollup")
	addText := fmt.Sprintf("+%d", totalAdd)
	delText := fmt.Sprintf("-%d", totalDel)
	hasAdd := t.tester.HasText(addText)
	hasDel := t.tester.HasText(delText)
	hasFiles := nFiles == 1 || t.tester.HasText(fmt.Sprintf("%d files changed", nFiles))
	parity := rollupFound && hasAdd && hasDel && hasFiles
	return cscReply{
		OK:                    true,
		DiffRollupVisible:     rollupFound,
		DiffRollupCountParity: parity,
		Detail: fmt.Sprintf("inPlace=%v files=%d rollupFound=%v hasAdd(%s)=%v hasDel(%s)=%v hasFiles=%v",
			a.InPlaceDiff, nFiles, rollupFound, addText, hasAdd, delText, hasDel, hasFiles),
	}
}

func (t *cscTarget) opCheckTokensMatrix() cscReply {
	var violations []string
	radiiOK := true
	for name, r := range map[string]float32{
		"ChatRadiusXS":        chatui.ChatRadiusXS,
		"ChatRadiusSM":        chatui.ChatRadiusSM,
		"ChatRadiusMD":        chatui.ChatRadiusMD,
		"ChatRadiusLG":        chatui.ChatRadiusLG,
		"ChatRadiusXL":        chatui.ChatRadiusXL,
		"ComposerRadius":      chatui.ComposerRadius,
		"ComposerInnerRadius": chatui.ComposerInnerRadius,
		"kit.RadiusXS":        kit.RadiusXS,
		"kit.RadiusSM":        kit.RadiusSM,
		"kit.RadiusMD":        kit.RadiusMD,
		"kit.RadiusLG":        kit.RadiusLG,
	} {
		if r <= 0 || r > 6 {
			radiiOK = false
			violations = append(violations, fmt.Sprintf("%s=%.1f (>6px)", name, r))
		}
	}

	monotonicOK := true
	contrastOK := true
	themes := []struct {
		name string
		th   *theme.ResolvedTheme
		dark bool
	}{
		{"campbell", theme.Campbell(), true},
		{"dark", theme.Dark(), true},
		{"light", theme.Light(), false},
	}

	for _, tc := range themes {
		for _, scale := range []int{75, 100, 150} {
			var prevSize float32
			for _, fontSize := range []float32{12, 16, 20, 24} {
				tok := kit.TokensFromTheme(tc.th, config.FontSpec{Size: fontSize}, config.FontSpec{Size: 13})
				opts, lru := chatui.BuildChatMarkdownOptions(tok, scale, nil, nil)
				gotSize := opts.Theme.FontSize
				lru.Clear()
				if gotSize < prevSize {
					monotonicOK = false
					violations = append(violations, fmt.Sprintf("%s scale=%d font=%.0f->%.1f < %.1f",
						tc.name, scale, fontSize, gotSize, prevSize))
				}
				prevSize = gotSize
			}
		}
		for _, fontSize := range []float32{12, 16, 24} {
			var prevSize float32
			for _, scale := range []int{75, 100, 130, 150} {
				tok := kit.TokensFromTheme(tc.th, config.FontSpec{Size: fontSize}, config.FontSpec{Size: 13})
				opts, lru := chatui.BuildChatMarkdownOptions(tok, scale, nil, nil)
				gotSize := opts.Theme.FontSize
				lru.Clear()
				if gotSize < prevSize {
					monotonicOK = false
					violations = append(violations, fmt.Sprintf("%s font=%.0f scale=%d->%.1f < %.1f",
						tc.name, fontSize, scale, gotSize, prevSize))
				}
				prevSize = gotSize
			}
		}

		tok := kit.TokensFromTheme(tc.th, config.FontSpec{Size: 14}, config.FontSpec{Size: 13})
		opts, lru := chatui.BuildChatMarkdownOptions(tok, 100, nil, nil)
		mt := opts.Theme
		lru.Clear()

		canvas := theme.RGB(0x1C, 0x1C, 0x1C)
		if !tc.dark {
			canvas = theme.RGB(0xFF, 0xFF, 0xFF)
		}
		bodyRGBA := theme.RGB(mt.Text.R, mt.Text.G, mt.Text.B)
		mutedRGBA := theme.RGB(mt.Muted.R, mt.Muted.G, mt.Muted.B)
		codeBG := theme.RGB(mt.CodeBlockBackground.R, mt.CodeBlockBackground.G, mt.CodeBlockBackground.B)
		if r := theme.ContrastRatio(bodyRGBA, canvas); r < theme.MinContrastText {
			contrastOK = false
			violations = append(violations, fmt.Sprintf("%s body contrast=%.2f < %.1f", tc.name, r, theme.MinContrastText))
		}
		if r := theme.ContrastRatio(mutedRGBA, canvas); r < theme.MinContrastText {
			contrastOK = false
			violations = append(violations, fmt.Sprintf("%s muted contrast=%.2f < %.1f", tc.name, r, theme.MinContrastText))
		}
		if mt.CodeBlockRadius > 6 {
			radiiOK = false
			violations = append(violations, fmt.Sprintf("%s CodeBlockRadius=%.1f > 6", tc.name, mt.CodeBlockRadius))
		}
		if tc.dark && codeBG.R != 0x23 {
			violations = append(violations, fmt.Sprintf("%s expected dark CodeBG #232323, got #%02x%02x%02x",
				tc.name, codeBG.R, codeBG.G, codeBG.B))
		}
	}

	sort.Strings(violations)
	return cscReply{
		OK:                true,
		TokensMonotonicOK: monotonicOK,
		RadiiPrecisionOK:  radiiOK,
		ContrastOK:        contrastOK,
		TokenViolations:   violations,
	}
}

func (t *cscTarget) opCheckOpenUIGate(variant string) cscReply {
	ouiPayload := strings.Join([]string{
		"Intro text",
		"```openui",
		`root = Button("GateActionBtn", Action([@ToAssistant("Triggered")]), "primary")`,
		"```",
	}, "\n")

	switch variant {
	case "regular_chat":
		sess := t.shell.ChatSessionForTab(t.regTabID)
		if sess == nil {
			return cscReply{OK: false, Error: "regular chat session nil"}
		}
		if sess.EnableOpenUI {
			return cscReply{
				OK:               true,
				OpenUIGateOK:     false,
				OpenUIGateDetail: "regular chat session unexpectedly has EnableOpenUI=true",
			}
		}
		probeSess := chatui.NewSessionState("reg-gate-probe", "Regular Gate Probe")
		probeSess.EnableOpenUI = sess.EnableOpenUI
		var dispatched int
		row := chatui.NewMessageRow("reg-oui", "t1", chatui.RoleAssistant, ouiPayload, false)
		row.OpenUISource.Set(`root = Button("SideChannelBtn", Action([@ToAssistant("Leak")]))`)
		probeSess.AppendRow(row)
		tt := ui.NewTester(func() {
			chatui.ChatView(chatui.ChatViewProps{
				Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
				State:  probeSess,
				Actions: &chatui.CallbackActions{
					OnOpenUIAction: func(_ string, _ openui.ActionEvent) { dispatched++ },
				},
			})
		}, 900, 680)
		defer tt.Close()
		tt.Frame()

		_, hasFenceBtn := tt.Find("GateActionBtn")
		_, hasSideBtn := tt.Find("SideChannelBtn")
		_, hasOUIView := tt.Find("OpenUI native view")
		gateOK := !hasFenceBtn && !hasSideBtn && !hasOUIView && dispatched == 0
		return cscReply{
			OK:           true,
			OpenUIGateOK: gateOK,
			OpenUIGateDetail: fmt.Sprintf("regular EnableOpenUI=%v fenceBtn=%v sideBtn=%v ouiView=%v dispatched=%d",
				sess.EnableOpenUI, hasFenceBtn, hasSideBtn, hasOUIView, dispatched),
		}

	case "bot_chat":
		sess := t.shell.ChatSessionForTab(t.botTabID)
		if sess == nil {
			return cscReply{OK: false, Error: "bot chat session nil"}
		}
		probeSess := chatui.NewSessionState("bot-gate-probe", "Bot Gate Probe")
		probeSess.EnableOpenUI = sess.EnableOpenUI
		var dispatched int
		row := chatui.NewMessageRow("bot-oui", "t1", chatui.RoleAssistant, ouiPayload, false)
		probeSess.AppendRow(row)
		tt := ui.NewTester(func() {
			chatui.ChatView(chatui.ChatViewProps{
				Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
				State:  probeSess,
				Actions: &chatui.CallbackActions{
					OnOpenUIAction: func(_ string, ev openui.ActionEvent) {
						if ev.Type == "continue_conversation" {
							dispatched++
						}
					},
				},
			})
		}, 900, 680)
		defer tt.Close()
		tt.Frame()

		clickErr := tt.Click("GateActionBtn")
		tt.Frame()
		gateOK := sess.EnableOpenUI && clickErr == nil && dispatched == 1
		return cscReply{
			OK:               true,
			OpenUIGateOK:     gateOK,
			OpenUIGateDetail: fmt.Sprintf("bot EnableOpenUI=%v clickErr=%v dispatched=%d", sess.EnableOpenUI, clickErr, dispatched),
		}

	case "bot_home_note":
		var replies []string
		mod := botsui.NewModule(&botsui.CallbackActions{
			OnReplyWorkItem: func(botID, itemID, reply string) {
				replies = append(replies, botID+":"+itemID+":"+reply)
			},
		})
		mod.State.Bots.Set([]botsui.BotSummary{{ID: "b1", Name: "AlphaBot"}})
		mod.State.SelectedBotID.Set("b1")
		mod.State.WorkItems.Set([]botsui.WorkItemView{{
			ID:     "wi-1",
			BotID:  "b1",
			Number: 1,
			Title:  "Deploy",
			Status: "in-progress",
			Note: strings.Join([]string{
				"Status summary:",
				"```openui",
				`root = Button("BotNoteApprove", Action([@ToAssistant("ShipIt")]), "primary")`,
				"```",
			}, "\n"),
		}})
		mod.State.ActiveItemID.Set("wi-1")
		tt := ui.NewTester(func() {
			botsui.HomePanelView(botsui.HomePanelProps{
				Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
				Module: mod,
			})
		}, 820, 640)
		defer tt.Close()
		tt.Frame()

		clickErr := tt.Click("BotNoteApprove")
		tt.Frame()
		gateOK := clickErr == nil && len(replies) == 1 && replies[0] == "b1:wi-1:ShipIt"
		return cscReply{
			OK:               true,
			OpenUIGateOK:     gateOK,
			OpenUIGateDetail: fmt.Sprintf("bot_home_note clickErr=%v replies=%v", clickErr, replies),
		}

	case "bot_home_note_nested_fence":
		mod := botsui.NewModule(&botsui.CallbackActions{})
		mod.State.Bots.Set([]botsui.BotSummary{{ID: "b1", Name: "AlphaBot"}})
		mod.State.SelectedBotID.Set("b1")
		mod.State.WorkItems.Set([]botsui.WorkItemView{{
			ID:     "wi-nested",
			BotID:  "b1",
			Number: 2,
			Title:  "Nested Fence",
			Status: "in-progress",
			Note: strings.Join([]string{
				"````markdown",
				"```openui",
				`root = Button("ShouldNotRenderInMarkdownFence", Action([@ToAssistant("Bad")]))`,
				"```",
				"````",
				"```openui",
				`root = Stack([Markdown("` + "```go\nfmt.Println(1)\n```" + `"), Button("NestedValidBtn", Action([@ToAssistant("Good")]))])`,
				"```",
			}, "\n"),
		}})
		mod.State.ActiveItemID.Set("wi-nested")
		tt := ui.NewTester(func() {
			botsui.HomePanelView(botsui.HomePanelProps{
				Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
				Module: mod,
			})
		}, 820, 640)
		defer tt.Close()
		tt.Frame()

		_, badBtnRendered := tt.Find("ShouldNotRenderInMarkdownFence")
		_, goodBtnRendered := tt.Find("NestedValidBtn")
		gateOK := !badBtnRendered && goodBtnRendered
		return cscReply{
			OK:               true,
			OpenUIGateOK:     gateOK,
			OpenUIGateDetail: fmt.Sprintf("nested_fence badBtnRendered=%v goodBtnRendered=%v", badBtnRendered, goodBtnRendered),
		}

	case "bot_home_note_state_preserve":
		mod := botsui.NewModule(&botsui.CallbackActions{})
		mod.State.Bots.Set([]botsui.BotSummary{{ID: "b1", Name: "AlphaBot"}})
		mod.State.SelectedBotID.Set("b1")
		item1 := botsui.WorkItemView{
			ID:     "wi-state",
			BotID:  "b1",
			Number: 3,
			Title:  "Stateful Form",
			Status: "in-progress",
			Note: strings.Join([]string{
				"```openui",
				`$picked = "initial"`,
				`root = Stack([Text("NoteState=" + $picked), Button("SetNoteState", Action([@Set($picked, "edited")]))])`,
				"```",
			}, "\n"),
		}
		mod.State.WorkItems.Set([]botsui.WorkItemView{item1})
		mod.State.ActiveItemID.Set("wi-state")
		tt := ui.NewTester(func() {
			botsui.HomePanelView(botsui.HomePanelProps{
				Tokens: kit.ResolveTokensOrDefault(kit.Tokens{}),
				Module: mod,
			})
		}, 820, 640)
		defer tt.Close()
		tt.Frame()

		clickErr := tt.Click("SetNoteState")
		tt.Frame()
		editedBefore := tt.HasText("NoteState=edited")

		mod.State.WorkItems.Set([]botsui.WorkItemView{
			item1,
			{ID: "wi-other", BotID: "b1", Number: 4, Title: "Unrelated Item", Status: "planned"},
		})
		tt.Frame()
		editedAfter := tt.HasText("NoteState=edited")
		revertedToInit := tt.HasText("NoteState=initial")

		gateOK := clickErr == nil && editedBefore && editedAfter && !revertedToInit
		return cscReply{
			OK:           true,
			OpenUIGateOK: gateOK,
			OpenUIGateDetail: fmt.Sprintf("clickErr=%v editedBefore=%v editedAfter=%v revertedToInit=%v",
				clickErr, editedBefore, editedAfter, revertedToInit),
		}
	}
	return cscReply{OK: true, OpenUIGateOK: true}
}

func (t *cscTarget) Observe(_ context.Context) (any, error) {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.tester.Frame()

	rows := t.state.Rows.Peek()
	rowSet := make(map[string]bool, len(rows))
	consistent := true
	userCount := 0
	for _, r := range rows {
		if r == nil || rowSet[r.ID] || t.state.Row(r.ID) != r {
			consistent = false
		}
		if r != nil {
			rowSet[r.ID] = true
			if r.Role == chatui.RoleUser {
				userCount++
			}
		}
	}

	findRes := t.state.Find.Result.Peek()
	activeInBounds := (len(findRes.Matches) == 0 && (findRes.ActiveIndex == -1 || findRes.ActiveIndex == 0)) ||
		(len(findRes.Matches) > 0 && findRes.ActiveIndex >= -1 && findRes.ActiveIndex < len(findRes.Matches))
	findHasDeleted := false
	for _, m := range findRes.Matches {
		if m.MessageID != "" && !rowSet[m.MessageID] {
			findHasDeleted = true
		}
	}

	outline := chatui.EffectiveOutline(t.state)
	outlineParity := len(t.state.Outline.Peek()) > 0 || len(outline) == userCount
	_, railVis := t.tester.Find("Message rail")

	ap := t.state.ActivePrompt.Peek()
	promptKind := ""
	promptStep := -1
	if ap != nil {
		promptKind = ap.Kind
		promptStep = t.state.PromptCardStateFor(ap).StepIndex.Peek()
	}

	t.lruMu.Lock()
	lruTotal := cscUnexportedInt64(t.lru, "totalBytes")
	lruMax := t.lruMaxBytes
	lruLen := t.lru.Len()
	t.lruMu.Unlock()

	reParts := collectReactiveErrors(t.tester)
	reParts = append(reParts, collectReactiveErrors(t.shTester)...)

	return cscSnap{
		RowCount:             len(rows),
		RowMapConsistent:     consistent,
		DisclosureOpenLen:    cscUnexportedMapLen(t.state, "disclosureOpen"),
		DisclosureTouchedLen: cscUnexportedMapLen(t.state, "disclosureTouched"),
		FindOpen:             t.state.Find.Open.Peek(),
		FindTotal:            findRes.Total,
		FindActiveIdx:        findRes.ActiveIndex,
		FindActiveInBounds:   activeInBounds,
		FindHasDeletedMatch:  findHasDeleted,
		OutlineLen:           len(outline),
		UserRowCount:         userCount,
		OutlineParity:        outlineParity,
		RailVisible:          railVis,
		Width:                t.width,
		HasActivePrompt:      ap != nil,
		PromptKind:           promptKind,
		PromptStepIdx:        promptStep,
		LRUTotalBytes:        lruTotal,
		LRUMaxBytes:          lruMax,
		LRULen:               lruLen,
		ReactiveErrors:       len(reParts),
		ReactiveDetail:       strings.Join(reParts, "; "),
	}, nil
}

func (t *cscTarget) Close() error {
	uiThreadMu.Lock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	if t.shTester != nil {
		t.shTester.Close()
		t.shTester = nil
	}
	uiThreadMu.Unlock()
	if t.rpcCli != nil {
		_ = t.rpcCli.Close()
		t.rpcCli = nil
	}
	if t.shell != nil {
		_ = t.shell.Close()
		t.shell = nil
	}
	if t.rpcSrv != nil {
		t.rpcSrv.CloseConnections()
		t.rpcSrv = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}

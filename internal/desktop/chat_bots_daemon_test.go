package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

func TestSlugifyBotNameAndParseSnoozeDuration(t *testing.T) {
	cases := []struct {
		name     string
		fallback string
		want     string
	}{
		{name: "CON", fallback: "", want: "con-bot"},
		{name: "nul", fallback: "", want: "nul-bot"},
		{name: "COM1", fallback: "", want: "com1-bot"},
		{name: "LPT9", fallback: "", want: "lpt9-bot"},
		{name: "🎉🚀", fallback: "code_reviewer", want: "code-reviewer"},
		{name: "🎉🚀", fallback: "PRN", want: "prn-bot"},
		{name: "PR Reviewer", fallback: "", want: "pr-reviewer"},
	}
	for _, tc := range cases {
		if got := slugifyBotName(tc.name, tc.fallback); got != tc.want {
			t.Errorf("slugifyBotName(%q, %q) = %q, want %q", tc.name, tc.fallback, got, tc.want)
		}
	}

	durCases := []struct {
		raw  string
		want time.Duration
	}{
		{raw: "1h", want: time.Hour},
		{raw: "24h", want: 24 * time.Hour},
		{raw: "1d", want: 24 * time.Hour},
		{raw: "3d", want: 72 * time.Hour},
		{raw: "1w", want: 7 * 24 * time.Hour},
		{raw: "invalid", want: time.Hour},
	}
	for _, tc := range durCases {
		if got := parseSnoozeDuration(tc.raw); got != tc.want {
			t.Errorf("parseSnoozeDuration(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestDaemonBotActionsRPCContractsAndHydration(t *testing.T) {
	loadGhosttyForTest(t)

	dataDir := t.TempDir()
	wsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "bots", "seed-bot"), 0o755); err != nil {
		t.Fatalf("mkdir seed bot dir: %v", err)
	}

	var mu sync.Mutex
	botsMap := map[string]rpcv1.BotRecord{
		"bot-seed": {
			ID:                "bot-seed",
			Slug:              "seed-bot",
			Name:              "Seed Bot",
			Agent:             "codex",
			PermissionMode:    "ask",
			LookAroundEnabled: true,
		},
	}
	var createdSkills []string
	var createdSlug string
	var commentText string
	var approveReq map[string]any
	var denyReq map[string]any
	var snoozeReq map[string]any
	var failFirstSpawn atomic.Bool
	failFirstSpawn.Store(true)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-bots-contract"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"suspended": false}, nil
	})
	srv.Register(rpcv1.MethodDaemonShutdown, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotList, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		out := make([]rpcv1.BotRecord, 0, len(botsMap))
		for _, b := range botsMap {
			out = append(out, b)
		}
		return rpcv1.BotListResult{Bots: out}, nil
	})
	srv.Register(rpcv1.MethodBotGet, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotIDParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		rec, ok := botsMap[p.BotID]
		mu.Unlock()
		if !ok {
			return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "not found"}
		}
		return rec, nil
	})
	srv.Register(rpcv1.MethodBotCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotCreateParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		createdSlug = p.Slug
		createdSkills = append([]string(nil), p.SelectedSkills...)
		rec := rpcv1.BotRecord{ID: "bot-new", Slug: p.Slug, Name: p.Name, Agent: p.Agent}
		botsMap[rec.ID] = rec
		mu.Unlock()
		return rec, nil
	})
	srv.Register(rpcv1.MethodChatSessionCreate, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotUpdate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotUpdateParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		rec := botsMap[p.BotID]
		if p.Name != nil && *p.Name != "" {
			rec.Name = *p.Name
		}
		if p.LookAroundEnabled != nil {
			rec.LookAroundEnabled = *p.LookAroundEnabled
		}
		if p.TidyUpEnabled != nil {
			rec.TidyUpEnabled = *p.TidyUpEnabled
		}
		if p.SkillLearningEnabled != nil {
			rec.SkillLearningEnabled = *p.SkillLearningEnabled
		}
		botsMap[p.BotID] = rec
		mu.Unlock()
		return rec, nil
	})
	srv.Register(rpcv1.MethodBotDelete, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotDeleteParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		delete(botsMap, p.BotID)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotItemList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotItemListResult{Items: []rpcv1.BotItem{}}, nil
	})
	srv.Register(rpcv1.MethodBotItemShow, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotItemShowResult{Item: rpcv1.BotItem{UID: "it-1", Version: 4}}, nil
	})
	srv.Register(rpcv1.MethodBotItemComment, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		commentText, _ = p["text"].(string)
		mu.Unlock()
		if commentText == "" {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "text required"}
		}
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotItemSnooze, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		snoozeReq = p
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotSkillProposalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotSkillProposalListResult{Proposals: []rpcv1.SkillProposal{}}, nil
	})
	srv.Register(rpcv1.MethodApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"approvals": []map[string]any{{
				"request_id":     "appr-1",
				"bot_id":         "bot-seed",
				"action":         "network_pull",
				"required_level": "L2",
				"reason":         "Approval required",
				"preview": map[string]any{
					"summary":         "Pull remote changes",
					"command_preview": "git pull",
				},
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodApprovalResolve, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		if p["decision"] == "approve" {
			approveReq = p
		} else {
			denyReq = p
		}
		mu.Unlock()
		return map[string]any{"status": "ok"}, nil
	})
	defer srv.CloseConnections()

	var daemonUp atomic.Bool
	var lastProc atomic.Pointer[fakeDaemonProc]
	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			if failFirstSpawn.CompareAndSwap(true, false) {
				return nil, errors.New("transient spawn failure")
			}
			daemonUp.Store(true)
			p := newFakeDaemonProc(func() { daemonUp.Store(false) })
			lastProc.Store(p)
			return p, nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			if !daemonUp.Load() {
				return nil, io.EOF
			}
			c1, c2 := net.Pipe()
			go func() {
				_ = srv.ServeConn(context.Background(), c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 800)
	defer tt.Close()
	sh.OpenLeftPane(LeftBots)
	tt.Frame()
	time.Sleep(80 * time.Millisecond)
	tt.Frame()

	sh.OpenLeftPane(LeftFiles)
	tt.Frame()
	sh.OpenLeftPane(LeftBots)
	waitUntil := func(pred func() bool) bool {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if pred() {
				return true
			}
			time.Sleep(15 * time.Millisecond)
		}
		tt.Frame()
		return pred()
	}

	mod := sh.ADE().BotsModule()
	if mod == nil {
		t.Fatal("BotsModule nil")
	}
	if !waitUntil(func() bool { return mod.State.Settings.Peek().BotID == "bot-seed" }) {
		t.Fatalf("hydration retry did not populate Settings: bots=%+v settings=%+v",
			mod.State.Bots.Peek(), mod.State.Settings.Peek())
	}
	if !mod.State.Settings.Peek().LookAroundEnabled {
		t.Fatal("expected LookAroundEnabled hydrated true")
	}
	if len(mod.State.NeedsYou.Peek()) != 1 || mod.State.NeedsYou.Peek()[0].ApprovalID != "appr-1" {
		t.Fatalf("expected pending approval hydrated into NeedsYou, got %+v", mod.State.NeedsYou.Peek())
	}

	lastProc.Load().Crash()
	if !waitUntil(func() bool { return !sh.ADE().DaemonConnected() }) {
		t.Fatal("expected daemon crash to clear DaemonConnected")
	}
	mod.Actions.OpenChiefOfStaff()
	if !waitUntil(func() bool { return len(mod.State.ChiefOfStaff.Peek().Needs) == 1 }) {
		t.Fatalf("expected OpenChiefOfStaff to reconnect after crash and hydrate approvals, got %+v",
			mod.State.ChiefOfStaff.Peek())
	}

	updatedSettings := mod.State.Settings.Peek()
	updatedSettings.TidyUpEnabled = true
	updatedSettings.SkillLearningEnabled = true
	mod.Actions.SaveBotSettings(updatedSettings)
	if !waitUntil(func() bool {
		cur := mod.State.Settings.Peek()
		return cur.TidyUpEnabled && cur.SkillLearningEnabled
	}) {
		t.Fatalf("SaveBotSettings did not persist autonomy flags: %+v", mod.State.Settings.Peek())
	}

	mod.Actions.ReplyWorkItem("bot-seed", "it-1", "Ship it")
	mod.Actions.ApproveNeed("bot-seed", "appr-1")
	mod.Actions.DenyNeed("bot-seed", "appr-2")
	mod.Actions.SnoozeWorkItem("bot-seed", "it-1", "1d")
	if !waitUntil(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return commentText == "Ship it" && approveReq != nil && denyReq != nil && snoozeReq != nil
	}) {
		t.Fatal("timed out waiting for ReplyWorkItem/ApproveNeed/DenyNeed/SnoozeWorkItem RPCs")
	}

	mu.Lock()
	if approveReq["decision"] != "approve" || approveReq["actor"] != "owner" || approveReq["single_use"] != true {
		t.Fatalf("unexpected ApproveNeed params: %+v", approveReq)
	}
	if denyReq["decision"] != "deny" || denyReq["actor"] != "owner" {
		t.Fatalf("unexpected DenyNeed params: %+v", denyReq)
	}
	untilStr, _ := snoozeReq["snoozed_until"].(string)
	if _, err := time.Parse(time.RFC3339, untilStr); err != nil {
		t.Fatalf("invalid SnoozeWorkItem snoozed_until %q: %v", untilStr, err)
	}
	if ver, _ := snoozeReq["expected_version"].(float64); int64(ver) != 4 {
		t.Fatalf("SnoozeWorkItem expected_version = %v, want 4", snoozeReq["expected_version"])
	}
	mu.Unlock()

	mod.Actions.CreateBot(botsui.CreateBotRequest{
		Mode:           "template",
		Name:           "CON",
		Agent:          "codex",
		TemplateID:     "code-reviewer",
		SelectedSkills: []string{"pr-review", "test-triage"},
	})
	if !waitUntil(func() bool { return mod.State.SelectedBotID.Peek() == "bot-new" }) {
		t.Fatalf("CreateBot did not finish: kickoff=%+v", mod.State.Kickoff.Peek())
	}
	mu.Lock()
	if createdSlug != "con-bot" || !slices.Equal(createdSkills, []string{"pr-review", "test-triage"}) {
		t.Fatalf("CreateBot sent slug=%q skills=%v", createdSlug, createdSkills)
	}
	mu.Unlock()

	mod.State.ActiveItemID.Set("it-stale")
	mod.Actions.DeleteBot("bot-new")
	if !waitUntil(func() bool { return len(mod.State.Bots.Peek()) == 1 }) {
		t.Fatal("DeleteBot(bot-new) did not update bots list")
	}
	if mod.State.Settings.Peek().BotID != "bot-seed" || mod.State.ActiveItemID.Peek() != "" {
		t.Fatalf("DeleteBot left stale state: settings=%+v activeItem=%q",
			mod.State.Settings.Peek(), mod.State.ActiveItemID.Peek())
	}

	mod.Actions.DeleteBot("bot-seed")
	if !waitUntil(func() bool { return len(mod.State.Bots.Peek()) == 0 }) {
		t.Fatal("DeleteBot(bot-seed) did not clear bots list")
	}
	if mod.State.Settings.Peek().BotID != "" || len(mod.State.NeedsYou.Peek()) != 0 ||
		len(mod.State.WorkItems.Peek()) != 0 || mod.State.SelectedBotID.Peek() != "" {
		t.Fatalf("deleting last bot left stale UI state: settings=%+v needs=%d items=%d selected=%q",
			mod.State.Settings.Peek(), len(mod.State.NeedsYou.Peek()),
			len(mod.State.WorkItems.Peek()), mod.State.SelectedBotID.Peek())
	}
}

func TestShellChatQueueWizardAndCoverGuards(t *testing.T) {
	loadGhosttyForTest(t)

	dataDir := t.TempDir()
	wsDir := t.TempDir()
	var mu sync.Mutex
	queueOrder := []string{"q1", "q2"}
	var sendAllRev string
	var reorderOrder []string

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-queue-test"})
	srv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		cards := make([]map[string]any, 0, len(queueOrder))
		for _, id := range queueOrder {
			cards = append(cards, map[string]any{
				"message_id":    id,
				"state":         "waiting",
				"delivery_mode": "queue",
				"payload_json":  `{"text":"` + id + `"}`,
			})
		}
		mu.Unlock()
		return map[string]any{"queue_revision": "rev-99", "cards": cards}, nil
	})
	srv.Register(rpcv1.MethodChatQueueReorder, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			MessageIDs []string `json:"message_ids"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		queueOrder = append([]string(nil), p.MessageIDs...)
		reorderOrder = append([]string(nil), p.MessageIDs...)
		mu.Unlock()
		return map[string]any{"ok": true, "queue_revision": "rev-100"}, nil
	})
	srv.Register(rpcv1.MethodChatQueueSendAll, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ExpectedRevision string `json:"expected_revision"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.ExpectedRevision == "" {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "expected_revision required"}
		}
		mu.Lock()
		sendAllRev = p.ExpectedRevision
		queueOrder = nil
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"suspended": true}, nil
	})
	defer srv.CloseConnections()

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() {
				_ = srv.ServeConn(context.Background(), c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1360, 820)
	defer tt.Close()
	sh.OpenLeftPane(LeftBots)
	tt.Frame()

	if sh.SetTerminalChatCover("nonexistent-pane", true) {
		t.Fatal("SetTerminalChatCover must reject nonexistent pane")
	}
	if sh.HasTerminalChatCover("nonexistent-pane") || len(sh.ADE().ChatSessionIDs()) != 0 {
		t.Fatalf("nonexistent cover leaked state: ids=%v", sh.ADE().ChatSessionIDs())
	}

	paneID := sh.Workspace().ActivePaneID()
	if !sh.SetTerminalChatCover(paneID, true) {
		t.Fatal("expected live pane cover enabled")
	}
	tt.Frame()
	_ = tt.Focus("Message input")
	tt.Frame()
	if sh.ToggleTerminalChatCover() {
		t.Fatal("expected ToggleTerminalChatCover to close active cover")
	}
	tt.Frame()
	ed := sh.Workspace().PaneInputEditor(paneID)
	if ed != nil && ed.Buffer != nil {
		ed.Buffer.Reset("")
	}
	tt.Type("ok")
	tt.Frame()
	if ed == nil || ed.Buffer == nil || ed.Buffer.String() != "ok" {
		t.Fatalf("ToggleTerminalChatCover off lost terminal focus, got buffer=%q", ed.Buffer.String())
	}

	tabID := sh.OpenChatTab("Queue Tab")
	sess := sh.ChatSessionForTab(tabID)
	sess.Queue.Set([]chatui.QueuedMessage{
		{ID: "q1", Text: "first", DeliveryMode: chatui.DeliveryQueue, State: "waiting"},
		{ID: "q2", Text: "second", DeliveryMode: chatui.DeliveryQueue, State: "waiting"},
	})
	tt.Frame()
	if r, ok := tt.Find("Move queued up q2"); ok {
		tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
		tt.Frame()
	}
	if err := tt.Click("Move queued up q2"); err != nil {
		t.Fatalf("click Move queued up q2: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		done := slices.Equal(reorderOrder, []string{"q2", "q1"})
		mu.Unlock()
		if done && sess.QueueRevision.Peek() == "rev-99" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if !slices.Equal(reorderOrder, []string{"q2", "q1"}) {
		t.Fatalf("OnMoveQueued reorderOrder = %v, want [q2 q1]", reorderOrder)
	}
	mu.Unlock()

	sess.QueueRevision.Set("")
	if err := tt.Click("Send all queued messages"); err != nil {
		t.Fatalf("click Send all queued messages: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if len(sess.Queue.Peek()) == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if sendAllRev != "rev-99" {
		t.Fatalf("OnSendAllQueued expected_revision = %q, want rev-99", sendAllRev)
	}
	mu.Unlock()

	actions := sh.chatActionsFor(sess, "")
	actions.AttachFiles([]string{filepath.Join(wsDir, "a.txt"), filepath.Join(wsDir, "a.txt")})
	if got := sess.Attachments.Peek(); len(got) != 1 || got[0].Name != "a.txt" {
		t.Fatalf("OnAttachFiles dedup/basename failed: %+v", got)
	}
	sh.CloseChatTab(tabID)
	tt.Frame()

	mod := sh.ADE().BotsModule()
	var submittedName string
	mod.Actions = &botsui.CallbackActions{
		OnCreateBot: func(req botsui.CreateBotRequest) { submittedName = req.Name },
	}
	mod.State.WizardOpen.Set(true)
	tt.Frame()
	if err := tt.Click("Wizard bot name"); err != nil {
		t.Fatalf("click Wizard bot name: %v", err)
	}
	tt.Type("KeepDraft")
	tt.Frame()
	sh.bumpBots()
	tt.Frame()
	_ = sh.SetTheme(config.ThemeRef{ID: "dark"})
	tt.Frame()
	if err := tt.Click("Submit new bot"); err != nil {
		t.Fatalf("click Submit new bot: %v", err)
	}
	tt.Frame()
	if submittedName != "KeepDraft" {
		t.Fatalf("wizard lost draft across bumpBots/SetTheme: submittedName=%q", submittedName)
	}
	assertReactiveClean(t, tt)
}

func TestChatModelCatalogAndAgentSwitchRPC(t *testing.T) {
	dataDir := t.TempDir()
	wsDir := t.TempDir()

	var (
		mu             sync.Mutex
		listedAgents   []string
		handoffTargets []string
	)
	srv := ipc.NewServer(ipc.ServerConfig{})
	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			AgentKind string `json:"agent_kind"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		listedAgents = append(listedAgents, p.AgentKind)
		mu.Unlock()
		return map[string]any{
			"scope_key":     p.AgentKind,
			"agent_kind":    p.AgentKind,
			"status":        "ready",
			"default_model": "gpt-5.4",
			"models": []map[string]any{
				{
					"id":             "gpt-5.4",
					"display_name":   "GPT-5.4",
					"efforts":        []string{"low", "medium", "high"},
					"default_effort": "medium",
				},
			},
		}, nil
	})
	srv.Register(rpcv1.MethodChatSessionHandoff, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			TargetAgent string `json:"target_agent"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		handoffTargets = append(handoffTargets, p.TargetAgent)
		mu.Unlock()
		return map[string]any{"target_agent": p.TargetAgent}, nil
	})
	defer srv.CloseConnections()

	st := config.DefaultSettings()
	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() {
				_ = srv.ServeConn(context.Background(), c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 800)
	defer tt.Close()

	tabID := sh.OpenChatTab("Catalog Tab")
	sess := sh.ChatSessionForTab(tabID)
	tt.Frame()
	actions := sh.chatActionsFor(sess, "")
	actions.RefreshModels("codex", false)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if len(sess.Models.Peek()) == 1 && !sess.ModelsLoading.Peek() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := sess.Models.Peek(); len(got) != 1 || got[0].ModelID != "gpt-5.4" {
		t.Fatalf("expected catalog models populated via RPC, got %+v err=%q", got, sess.ModelsError.Peek())
	}
	if sess.ModelID.Peek() != "gpt-5.4" || sess.Effort.Peek() != "medium" {
		t.Fatalf("expected default model & effort selected, got model=%q effort=%q", sess.ModelID.Peek(), sess.Effort.Peek())
	}

	actions.SetModel("pi", "", "", false)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		hasHandoff := slices.Contains(handoffTargets, "pi")
		hasList := slices.Contains(listedAgents, "pi")
		mu.Unlock()
		if hasHandoff && hasList {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if !slices.Contains(handoffTargets, "pi") || !slices.Contains(listedAgents, "pi") {
		t.Fatalf("expected agent switch to handoff & refresh models, handoff=%v listed=%v", handoffTargets, listedAgents)
	}
	mu.Unlock()
	assertReactiveClean(t, tt)
}

func TestBotMultiSessionLifecycleAndForkPreservesBot(t *testing.T) {
	dataDir := t.TempDir()
	wsDir := t.TempDir()
	srv := ipc.NewServer(ipc.ServerConfig{})

	var mu sync.Mutex
	sessions := []rpcv1.BotSessionRecord{{
		BotID: "bot-ops", ChatID: "default", SessionID: "bot-bot-ops-default", Title: "Main chat", IsHome: true, Kind: "home",
	}}
	srv.Register(rpcv1.MethodBotList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotListResult{Bots: []rpcv1.BotRecord{{
			ID: "bot-ops", Slug: "ops", Name: "Ops", Agent: "codex", Folder: wsDir,
		}}}, nil
	})
	srv.Register(rpcv1.MethodBotSessionList, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return rpcv1.BotSessionListResult{Sessions: append([]rpcv1.BotSessionRecord(nil), sessions...)}, nil
	})
	srv.Register(rpcv1.MethodBotSessionCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotSessionCreateParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		defer mu.Unlock()
		chatID := p.ChatID
		if chatID == "" {
			chatID = fmt.Sprintf("s-%d", len(sessions)+1)
		}
		title := p.Title
		if title == "" {
			title = fmt.Sprintf("Session %d", len(sessions)+1)
		}
		rec := rpcv1.BotSessionRecord{
			BotID: p.BotID, ChatID: chatID, SessionID: "bot-" + p.BotID + "-" + chatID, Title: title, Kind: "chat",
		}
		sessions = append(sessions, rec)
		return rec, nil
	})
	srv.Register(rpcv1.MethodBotSessionDelete, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotSessionDeleteParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		defer mu.Unlock()
		filtered := sessions[:0]
		for _, s := range sessions {
			if s.ChatID != p.ChatID {
				filtered = append(filtered, s)
			}
		}
		sessions = filtered
		return map[string]any{"ok": true}, nil
	})
	defer srv.CloseConnections()

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() {
				_ = srv.ServeConn(context.Background(), c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 800)
	defer tt.Close()

	mod := sh.ensureBotsModule()
	if mod == nil {
		t.Fatal("expected bots module")
	}
	waitUntil := func(cond func() bool) bool {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if cond() {
				return true
			}
			time.Sleep(15 * time.Millisecond)
		}
		return false
	}

	mod.Actions.CreateChat("bot-ops")
	if !waitUntil(func() bool {
		return sh.ActiveChatTabID() == "chat:bot-bot-ops-s-2" &&
			len(mod.State.Bots.Peek()) == 1 && len(mod.State.Bots.Peek()[0].Chats) == 2
	}) {
		t.Fatalf("CreateChat did not open new bot session tab: active=%q bots=%+v",
			sh.ActiveChatTabID(), mod.State.Bots.Peek())
	}

	s2 := sh.ChatSessionForTab("chat:bot-bot-ops-s-2")
	if s2 == nil || !s2.EnableOpenUI || !s2.IsBotSession || s2.Title.Peek() != "Session 2" {
		t.Fatalf("unexpected side session state: %+v", s2)
	}
	foundBotTab := false
	for _, tab := range sh.titleBarTabs() {
		if tab.ID == "chat:bot-bot-ops-s-2" {
			foundBotTab = true
			if tab.Subtitle != "" || tab.GroupLabel != "Ops" || tab.Title != "Session 2" {
				t.Fatalf("unexpected bot tab chrome: %+v", tab)
			}
		}
	}
	if !foundBotTab {
		t.Fatal("missing bot side chat tab in titleBarTabs")
	}
	s2.AppendRow(chatui.NewMessageRow("r-1", "t-1", chatui.RoleUser, "investigate", false))

	sh.forkChatFromRow(s2, "r-1")
	tt.Frame()
	forkTab := sh.ActiveChatTabID()
	if !strings.HasPrefix(forkTab, "chat:bot-bot-ops-fork-") {
		t.Fatalf("forkChatFromRow detached from bot; active tab=%q", forkTab)
	}
	forkSess := sh.ChatSessionForTab(forkTab)
	if forkSess == nil || !forkSess.EnableOpenUI || forkSess.BotHomeName.Peek() != "Ops" {
		t.Fatalf("forked bot session lost bot properties: sess=%+v", forkSess)
	}

	mod.Actions.DeleteChat("bot-ops", "s-2")
	if !waitUntil(func() bool {
		return !slices.Contains(sh.ChatTabIDs(), "chat:bot-bot-ops-s-2") &&
			len(mod.State.Bots.Peek()) == 1 && len(mod.State.Bots.Peek()[0].Chats) == 2
	}) {
		t.Fatalf("DeleteChat did not close tab and refresh sidebar: tabs=%v bots=%+v",
			sh.ChatTabIDs(), mod.State.Bots.Peek())
	}
	assertReactiveClean(t, tt)
}

func TestBotUXChatFirstPillToggleCycleTabCloseAdjacentAndDisableClosesBotTabs(t *testing.T) {
	loadGhosttyForTest(t)

	dataDir := t.TempDir()
	wsDir := t.TempDir()
	st := config.DefaultSettings()
	st.BotsEnabled = true

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	mod := sh.ensureBotsModule()
	if mod == nil {
		t.Fatal("expected bots module")
	}
	mod.State.Bots.Set([]botsui.BotSummary{
		{
			ID:            "b1",
			Name:          "Alpha",
			Agent:         "codex",
			NeedsYouCount: 2,
			Chats: []botsui.BotChatNode{
				{ID: "default", Title: "Main chat", IsDefault: true},
				{ID: "s2", Title: "PR triage"},
			},
		},
		{
			ID:    "b2",
			Name:  "Beta",
			Agent: "claude",
			Chats: []botsui.BotChatNode{{ID: "default", Title: "Main chat", IsDefault: true}},
		},
	})
	tt.Frame()

	sh.SelectBotFromUI("b1")
	tt.Frame()
	if sh.ActiveChatTabID() != "chat:bot-b1-default" {
		t.Fatalf("SelectBotFromUI should focus Main chat, got %q", sh.ActiveChatTabID())
	}
	if sh.Mode() == ModeSplit {
		t.Fatal("SelectBotFromUI must stay chat-first and not force ModeSplit")
	}

	sess := sh.ChatSessionForTab("chat:bot-b1-default")
	if sess == nil || sess.OnToggleBotHome == nil {
		t.Fatal("expected OnToggleBotHome wired on Bot chat session")
	}
	sess.OnToggleBotHome()
	tt.Frame()
	if sh.Mode() != ModeSplit || sh.Inspector() != PaneBotHome || !sess.BotHomeOpen.Peek() {
		t.Fatalf("ToggleBotHome should open PaneBotHome; mode=%q insp=%q open=%v",
			sh.Mode(), sh.Inspector(), sess.BotHomeOpen.Peek())
	}

	sh.SelectBotFromUI("b2")
	tt.Frame()
	if mod.State.SelectedBotID.Peek() != "b2" {
		t.Fatalf("switching bot while PaneBotHome open should sync SelectedBotID to b2, got %q",
			mod.State.SelectedBotID.Peek())
	}

	sh.OpenBotChatTab("b1", "s2", "", true)
	tt.Frame()
	sh.setTabGroupMembership("chat:bot-b1-s2", "proj-1")
	if entries := sh.chatTabs.Peek(); len(entries) > 0 {
		for _, e := range entries {
			if e.ID == "chat:bot-b1-s2" && e.ProjectID != "" {
				t.Fatalf("Bot chat tab must refuse project group membership, got %q", e.ProjectID)
			}
		}
	}

	items := sh.commandItems()
	foundBot, foundSess := false, false
	for _, it := range items {
		if it.ID == "jump.bot:b1" {
			foundBot = true
		}
		if it.ID == "jump.bot_chat:b1:s2" {
			foundSess = true
		}
	}
	if !foundBot || !foundSess {
		t.Fatalf("command palette missing bot entries: bot=%v sess=%v", foundBot, foundSess)
	}

	sh.CycleTab(1)
	tt.Frame()
	afterCycle := sh.activeTabIDPeek()
	if afterCycle == "chat:bot-b1-s2" {
		t.Fatal("CycleTab must cycle across Terminal and Bot Chat tabs")
	}

	if !sh.ActivateChatTab("chat:bot-b1-s2") {
		t.Fatalf("ActivateChatTab(s2) failed; tabs=%v", sh.ChatTabIDs())
	}
	tt.Frame()
	sh.CloseChatTab("chat:bot-b1-s2")
	tt.Frame()
	if sh.ActiveChatTabID() != "chat:bot-b2-default" {
		t.Fatalf("closing chat tab should activate adjacent Bot chat tab, got %q (active=%q order=%v)",
			sh.ActiveChatTabID(), sh.activeTabIDPeek(), sh.tabOrder)
	}

	if err := sh.DisableBots(context.Background()); err != nil {
		t.Fatalf("DisableBots: %v", err)
	}
	tt.Frame()
	for _, id := range sh.ChatTabIDs() {
		if strings.HasPrefix(id, "chat:bot-") {
			t.Fatalf("DisableBots must close all bot-* chat tabs, remaining=%v", sh.ChatTabIDs())
		}
	}
	assertReactiveClean(t, tt)
}

package desktop

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/config"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

func TestChatAttachmentsUploadSendAndHandoffRPC(t *testing.T) {
	loadGhosttyForTest(t)

	wsDir := t.TempDir()
	attPath := filepath.Join(wsDir, "spec.md")
	if err := os.WriteFile(attPath, []byte("# Spec\nhello"), 0o600); err != nil {
		t.Fatalf("write attachment fixture: %v", err)
	}

	var mu sync.Mutex
	createdSessions := map[string]bool{}
	var uploadCalls []rpcv1.ChatAttachmentUploadParams
	var sendAttachments [][]rpcv1.ChatAttachmentRef
	var handoffSessionID string
	var handoffTargetAgent string
	var disableUpload atomic.Bool

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-chat-wire"})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		ok := createdSessions[p.SessionID]
		mu.Unlock()
		if !ok {
			return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "not found"}
		}
		return map[string]any{"session": map[string]any{"id": p.SessionID}}, nil
	})
	srv.Register(rpcv1.MethodChatSessionCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		createdSessions[p.ID] = true
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatAttachmentUpload, func(_ context.Context, raw json.RawMessage) (any, error) {
		if disableUpload.Load() {
			return nil, &rpcv1.Error{Code: rpcv1.CodeMethodNotFound, Message: "method not found"}
		}
		var p rpcv1.ChatAttachmentUploadParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		uploadCalls = append(uploadCalls, p)
		mu.Unlock()
		return rpcv1.ChatAttachmentUploadResult{
			Attachment: rpcv1.ChatAttachmentRef{
				ID:        "att-srv-1",
				Name:      p.Name,
				Path:      "/staged/" + p.Name,
				SizeBytes: 12,
			},
		}, nil
	})
	srv.Register(rpcv1.MethodChatSessionSend, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Attachments []rpcv1.ChatAttachmentRef `json:"attachments"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		sendAttachments = append(sendAttachments, p.Attachments)
		mu.Unlock()
		return map[string]any{"admission": map[string]any{"outcome": "immediate"}}, nil
	})
	srv.Register(rpcv1.MethodChatSessionHandoff, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID   string `json:"session_id"`
			TargetAgent string `json:"target_agent"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		handoffSessionID = p.SessionID
		handoffTargetAgent = p.TargetAgent
		mu.Unlock()
		return map[string]any{
			"session_id":   p.SessionID,
			"from_agent":   "codex",
			"target_agent": p.TargetAgent,
		}, nil
	})
	defer srv.CloseConnections()

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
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

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Attachments Tab")
	sess := sh.ChatSessionForTab(tabID)
	if sess == nil {
		t.Fatal("chat session nil")
	}
	sess.AgentID.Set("codex")
	sess.Draft.Set("draft text to clear")
	tt.Frame()

	actions := sh.chatActionsFor(sess, "")
	actions.AttachFiles([]string{attPath})
	if got := sess.Attachments.Peek(); len(got) != 1 {
		t.Fatalf("expected 1 attachment, got %+v", got)
	}
	actions.Send(chatui.SendPayload{
		Text:           "",
		Attachments:    sess.Attachments.Peek(),
		PermissionMode: chatui.PermissionAsk,
	})
	if sess.Draft.String() != "" {
		t.Fatalf("expected composer draft cleared, got %q", sess.Draft.String())
	}
	if len(sess.Attachments.Peek()) != 0 {
		t.Fatalf("expected composer attachments cleared, got %+v", sess.Attachments.Peek())
	}

	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(uploadCalls) == 1 && len(sendAttachments) == 1
	}) {
		t.Fatal("timed out waiting for chat.attachment.upload and chat.session.send")
	}
	mu.Lock()
	if uploadCalls[0].SessionID != sess.SessionID || uploadCalls[0].SourcePath != attPath || uploadCalls[0].Name != "spec.md" {
		t.Fatalf("unexpected upload params: %+v", uploadCalls[0])
	}
	if len(sendAttachments[0]) != 1 || sendAttachments[0][0].ID != "att-srv-1" || sendAttachments[0][0].Path != "/staged/spec.md" {
		t.Fatalf("unexpected send attachments: %+v", sendAttachments[0])
	}
	mu.Unlock()

	disableUpload.Store(true)
	actions.AttachFiles([]string{attPath})
	actions.Send(chatui.SendPayload{
		Text:           "fallback check",
		Attachments:    sess.Attachments.Peek(),
		PermissionMode: chatui.PermissionAsk,
	})
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sendAttachments) == 2
	}) {
		t.Fatal("timed out waiting for fallback attachment send")
	}
	mu.Lock()
	if len(sendAttachments[1]) != 1 || sendAttachments[1][0].Path != attPath || sendAttachments[1][0].Name != "spec.md" {
		t.Fatalf("unexpected fallback send attachments: %+v", sendAttachments[1])
	}
	mu.Unlock()

	actions.HandOff()
	if !sess.ModelPickerOpen.Peek() {
		t.Fatal("expected HandOff to open ModelPickerOpen instead of blind agent cycle")
	}
	mu.Lock()
	blindCalled := handoffSessionID != ""
	mu.Unlock()
	if blindCalled {
		t.Fatal("HandOff must not blindly fire chat.session.handoff before user picks an agent")
	}
	actions.SetModel("claude", "", "", false)
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return handoffSessionID == sess.SessionID && handoffTargetAgent == "claude"
	}) {
		t.Fatalf("SetModel agent switch did not call chat.session.handoff: target=%q agent=%q",
			handoffTargetAgent, sess.AgentID.Peek())
	}
	mu.Lock()
	if handoffTargetAgent != "claude" || sess.AgentID.Peek() != "claude" {
		t.Fatalf("unexpected handoff target: rpc=%q state=%q", handoffTargetAgent, sess.AgentID.Peek())
	}
	mu.Unlock()
	assertReactiveClean(t, tt)
}

func TestBotImportTriggerLookNowScheduleAndDigestHydration(t *testing.T) {
	loadGhosttyForTest(t)

	dataDir := t.TempDir()
	wsDir := t.TempDir()
	importDir := filepath.Join(t.TempDir(), "openclaw-bot")
	if err := os.MkdirAll(filepath.Join(dataDir, "bots", "seed-bot"), 0o755); err != nil {
		t.Fatalf("mkdir seed bot dir: %v", err)
	}
	if err := os.MkdirAll(importDir, 0o755); err != nil {
		t.Fatalf("mkdir import dir: %v", err)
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
	var importExecParams *rpcv1.BotImportExecuteParams
	var lookNowBotID string

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-bots-wire"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"suspended": false}, nil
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
	srv.Register(rpcv1.MethodBotItemList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotItemListResult{Items: []rpcv1.BotItem{}}, nil
	})
	srv.Register(rpcv1.MethodBotSkillProposalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotSkillProposalListResult{Proposals: []rpcv1.SkillProposal{}}, nil
	})
	srv.Register(rpcv1.MethodApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.ApprovalListResult{Approvals: []rpcv1.PendingApproval{}}, nil
	})
	srv.Register(rpcv1.MethodChatSessionCreate, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotImportDetect, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotImportDetectResult{
			Sources: []rpcv1.BotImportSource{{
				App:     "openclaw",
				Label:   "Molty",
				RootDir: importDir,
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodBotImportPlan, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotImportPlanParams
		_ = json.Unmarshal(raw, &p)
		return rpcv1.BotImportPlanResult{
			SourceKind:     p.App,
			RootDir:        p.RootDir,
			ProposedName:   "Molty",
			SkillsCount:    2,
			SchedulesCount: 1,
			RefusedSecrets: []string{".env"},
		}, nil
	})
	srv.Register(rpcv1.MethodBotImportExecute, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotImportExecuteParams
		_ = json.Unmarshal(raw, &p)
		cp := p
		rec := rpcv1.BotRecord{
			ID:    "bot-imported",
			Slug:  p.Slug,
			Name:  p.Name,
			Agent: p.Agent,
			Model: p.Model,
		}
		mu.Lock()
		importExecParams = &cp
		botsMap[rec.ID] = rec
		mu.Unlock()
		return rpcv1.BotImportExecuteResult{
			Bot:               rec,
			SkillsImported:    2,
			SchedulesImported: 1,
		}, nil
	})
	srv.Register(rpcv1.MethodBotLookNow, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotLookAroundRunParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		lookNowBotID = p.BotID
		mu.Unlock()
		return rpcv1.BotLookAroundRunResult{
			BotID:   p.BotID,
			Allowed: true,
			Status:  "ok",
			Summary: "2 PRs checked",
			RanAt:   time.Now().UTC().Format(time.RFC3339),
		}, nil
	})
	srv.Register(rpcv1.MethodBotScheduleList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotScheduleListParams
		_ = json.Unmarshal(raw, &p)
		return rpcv1.BotScheduleListResult{
			Schedules: []rpcv1.BotScheduleRecord{{
				TriggerID: "tr-1",
				BotID:     p.BotID,
				Name:      "Morning triage",
				Schedule:  "0 9 * * *",
				Enabled:   true,
				NextRunAt: "09:00",
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodBotChiefDigest, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotChiefDigestResult{
			GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
			NeedsYouCount: 1,
			NeedsYou: []rpcv1.BotChiefNeedsYou{{
				ID:      "ny-1",
				Kind:    "question",
				BotID:   "bot-seed",
				Summary: "Confirm release window",
				Urgency: "high",
			}},
			Highlights: []rpcv1.BotChiefEntry{{
				Section: "today",
				BotID:   "bot-seed",
				Summary: "Nightly CI green",
			}},
		}, nil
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
	sh.OpenLeftPane(LeftBots)
	tt.Frame()

	mod := sh.ADE().BotsModule()
	if mod == nil {
		t.Fatal("BotsModule nil")
	}

	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		plan := mod.State.ImportPlan.Peek()
		up := mod.State.Upcoming.Peek()
		return plan != nil && len(up) == 1
	}) {
		t.Fatalf("hydration did not populate ImportPlan/Upcoming: plan=%+v upcoming=%+v",
			mod.State.ImportPlan.Peek(), mod.State.Upcoming.Peek())
	}

	plan := mod.State.ImportPlan.Peek()
	if plan.SourceKind != "openclaw" || plan.SourcePath != importDir || plan.ProposedName != "Molty" ||
		plan.SkillsCount != 2 || plan.SchedulesCount != 1 {
		t.Fatalf("unexpected ImportPlan: %+v", plan)
	}
	up := mod.State.Upcoming.Peek()
	if up[0].ID != "tr-1" || up[0].Name != "Morning triage" || up[0].Schedule != "0 9 * * *" || up[0].Paused {
		t.Fatalf("unexpected UpcomingAutomation: %+v", up[0])
	}

	mod.Actions.TriggerLookNow("bot-seed")
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		mu.Lock()
		gotBot := lookNowBotID
		mu.Unlock()
		return gotBot == "bot-seed" && strings.Contains(mod.State.Notice.Peek(), "2 PRs checked")
	}) {
		t.Fatalf("TriggerLookNow did not finish: bot=%q notice=%q", lookNowBotID, mod.State.Notice.Peek())
	}

	mod.Actions.CreateBot(botsui.CreateBotRequest{
		Mode:         "import",
		Name:         "Molty Imported",
		Agent:        "agui",
		Model:        "agui-default",
		ImportSource: importDir,
	})
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		return mod.State.SelectedBotID.Peek() == "bot-imported"
	}) {
		t.Fatalf("import CreateBot did not finish: kickoff=%+v", mod.State.Kickoff.Peek())
	}
	mu.Lock()
	if importExecParams == nil || importExecParams.App != "openclaw" || importExecParams.RootDir != importDir ||
		importExecParams.Agent != "agui" || importExecParams.Name != "Molty Imported" {
		t.Fatalf("unexpected bot.import.execute params: %+v", importExecParams)
	}
	mu.Unlock()

	mod.Actions.OpenChiefOfStaff()
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		d := mod.State.ChiefOfStaff.Peek()
		return len(d.Needs) == 1 && len(d.Today) == 1
	}) {
		t.Fatalf("ChiefOfStaff digest not hydrated: %+v", mod.State.ChiefOfStaff.Peek())
	}
	digest := mod.State.ChiefOfStaff.Peek()
	if digest.Needs[0].Title != "Confirm release window" || digest.Today[0].Title != "Nightly CI green" {
		t.Fatalf("unexpected ChiefOfStaff entries: %+v", digest)
	}
	assertReactiveClean(t, tt)
}

func TestBotChatOpenUIActionsAndRegularChatOptOut(t *testing.T) {
	loadGhosttyForTest(t)

	segs := chatui.SplitOpenUISegments(home.OpenUIGuideExample())
	if len(segs) != 1 || segs[0].Kind != chatui.BodySegmentOpenUI {
		t.Fatalf("expected single OpenUI fenced segment in guide example, got %+v", segs)
	}
	doc := openui.ParseBatch(openui.DefaultNeoWarpLibrary(), segs[0].Text)
	if len(doc.Errors) != 0 || doc.Root == nil {
		t.Fatalf("OpenUIGuideExample failed to parse cleanly: errors=%+v root=%v", doc.Errors, doc.Root)
	}

	wsDir := t.TempDir()
	previewFile := filepath.Join(wsDir, "notes.txt")
	if err := os.WriteFile(previewFile, []byte("hello openui\n"), 0o600); err != nil {
		t.Fatalf("write preview file: %v", err)
	}

	var mu sync.Mutex
	var sentTexts []string
	var repliedItem, repliedAns string

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-bot-openui"})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{"session": map[string]any{"id": p.SessionID}}, nil
	})
	srv.Register(rpcv1.MethodChatSessionCreate, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionSend, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		sentTexts = append(sentTexts, p.Text)
		mu.Unlock()
		return map[string]any{"admission": map[string]any{"outcome": "immediate"}}, nil
	})
	srv.Register(rpcv1.MethodBotItemComment, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotItemCommentParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		repliedItem, repliedAns = p.ItemUID, p.Text
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	defer srv.CloseConnections()

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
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

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	regTabID := sh.OpenChatTab("Regular Chat")
	regSess := sh.ChatSessionForTab(regTabID)
	if regSess == nil || regSess.EnableOpenUI {
		t.Fatalf("regular chat must have EnableOpenUI=false, sess=%+v", regSess)
	}
	regSess.AppendRow(chatui.NewMessageRow("m-reg", "t1", chatui.RoleAssistant, "```openui\nroot = Card(\"Hidden\", [Text(\"Nope\")])\n```", false))
	sh.chatActionsFor(regSess, "").OpenUIAction("m-reg", openui.ActionEvent{
		Type:                 "continue_conversation",
		HumanFriendlyMessage: "should not send",
	})
	tt.Frame()
	mu.Lock()
	regSentCount := len(sentTexts)
	mu.Unlock()
	if regSentCount != 0 {
		t.Fatalf("regular chat must ignore OpenUI actions, sent=%v", sentTexts)
	}

	botTabID := sh.OpenBotChatTab("bot-alpha", "main", "Alpha Bot", true)
	botSess := sh.ChatSessionForTab(botTabID)
	if botSess == nil || !botSess.EnableOpenUI {
		t.Fatalf("bot chat must have EnableOpenUI=true, sess=%+v", botSess)
	}
	sh.ensureBotsModule().State.Bots.Set([]botsui.BotSummary{{ID: "bot-alpha", Name: "Alpha"}})
	tt.Frame()

	botActions := sh.chatActionsFor(botSess, "")
	botActions.OpenUIAction("m-bot", openui.ActionEvent{
		Type:                 "continue_conversation",
		HumanFriendlyMessage: "Ship release",
		FormState:            map[string]any{"env": "prod"},
	})
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sentTexts) == 1
	}) {
		t.Fatal("timed out waiting for Bot OpenUI continue_conversation send")
	}
	mu.Lock()
	if !strings.Contains(sentTexts[0], "Ship release") || !strings.Contains(sentTexts[0], "env: prod") {
		t.Fatalf("unexpected Bot OpenUI sent text: %q", sentTexts[0])
	}
	mu.Unlock()

	botActions.OpenUIAction("m-bot", openui.ActionEvent{
		Type:   "OpenDiff",
		Params: map[string]any{"path": "notes.txt"},
	})
	tt.Frame()
	if sh.Inspector() != PaneReview {
		t.Fatalf("OpenDiff must open PaneReview, got %q", sh.Inspector())
	}

	botActions.OpenUIAction("m-bot", openui.ActionEvent{
		Type:   "OpenFile",
		Params: map[string]any{"path": previewFile},
	})
	tt.Frame()
	if sh.Inspector() != PanePreview {
		t.Fatalf("OpenFile must open PanePreview, got %q", sh.Inspector())
	}

	botActions.OpenUIAction("m-bot", openui.ActionEvent{
		Type:   "ReplyItem",
		Params: map[string]any{"itemId": "it-9", "answer": "Approved"},
	})
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return repliedItem == "it-9" && repliedAns == "Approved"
	}) {
		t.Fatalf("ReplyItem RPC did not complete: item=%q ans=%q", repliedItem, repliedAns)
	}
	assertReactiveClean(t, tt)
}

package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/termback"
	"github.com/Rycen7822/NeoWarp/internal/config"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

func waitUntilFrame(tt *ui.Tester, timeout time.Duration, pred func() bool) bool {
	deadline := time.Now().Add(timeout)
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

func (p *pipeConn) snapshotWritten() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.written.String()
}

func TestPathBTermBackLiveCoverStreamSendStopAndCleanup(t *testing.T) {
	loadGhosttyForTest(t)

	wsDir := t.TempDir()
	var connMu sync.Mutex
	var activeConn *pipeConn
	connFactory := func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
		c := newPipeConn()
		connMu.Lock()
		activeConn = c
		connMu.Unlock()
		return c, nil
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
		ConnFactory: connFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	paneID := sh.Workspace().ActivePaneID()
	if got := sh.Workspace().PaneCWD(paneID); got != wsDir {
		t.Fatalf("PaneCWD(%q) = %q, want %q", paneID, got, wsDir)
	}
	if got := sh.Workspace().PaneCWD("nonexistent-pane"); got != "" {
		t.Fatalf("PaneCWD(nonexistent) = %q, want empty", got)
	}
	if err := sh.Workspace().WritePaneInput("nonexistent-pane", "x"); err == nil {
		t.Fatal("WritePaneInput(nonexistent) expected error")
	}

	transcriptPath := filepath.Join(t.TempDir(), "codex-live.jsonl")
	initialLines := strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-12-18T01:00:00Z","payload":{"type":"user_message","message":"hello from pty"}}`,
		`{"type":"event_msg","timestamp":"2026-12-18T01:00:01Z","payload":{"type":"agent_message","message":"reply from pty"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcriptPath, []byte(initialLines), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	if !sh.SetTerminalChatCover(paneID, true) {
		t.Fatal("SetTerminalChatCover(true) failed")
	}
	tt.Frame()

	wslPath := `\\wsl$\Ubuntu-24.04\home\me\.codex\sessions\stopped.jsonl`
	if err := sh.attachPaneTermBackTranscript(paneID, "codex", wslPath); !errors.Is(err, termback.ErrWSLDistroStopped) {
		t.Fatalf("attachPaneTermBackTranscript(WSL) err = %v, want ErrWSLDistroStopped", err)
	}

	if err := sh.attachPaneTermBackTranscript(paneID, "codex", transcriptPath); err != nil {
		t.Fatalf("attachPaneTermBackTranscript: %v", err)
	}
	sess := sh.ADE().ChatSession("cover-" + paneID)
	if sess == nil {
		t.Fatal("cover SessionState nil")
	}

	if !waitUntilFrame(tt, 3*time.Second, func() bool { return len(sess.Rows.Peek()) == 2 }) {
		t.Fatalf("expected 2 streamed transcript rows, got %d", len(sess.Rows.Peek()))
	}
	rows := sess.Rows.Peek()
	if rows[0].Role != chatui.RoleUser || rows[0].Text.Peek() != "hello from pty" ||
		rows[1].Role != chatui.RoleAssistant || rows[1].Text.Peek() != "reply from pty" {
		t.Fatalf("unexpected initial rows: [0]=(%v,%q) [1]=(%v,%q)",
			rows[0].Role, rows[0].Text.Peek(), rows[1].Role, rows[1].Text.Peek())
	}

	f, err := os.OpenFile(transcriptPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open transcript append: %v", err)
	}
	_, _ = f.WriteString(
		`{"type":"event_msg","timestamp":"2026-12-18T01:00:02Z","payload":{"type":"agent_message","message":"streamed follow-up"}}` + "\n",
	)
	_ = f.Close()
	if ctrl := sh.paneTermBackFor(paneID); ctrl != nil && ctrl.watcher != nil {
		ctrl.watcher.NotifyChange()
	}
	if !waitUntilFrame(tt, 3*time.Second, func() bool { return len(sess.Rows.Peek()) == 3 }) {
		t.Fatalf("expected 3 rows after append, got %d", len(sess.Rows.Peek()))
	}

	connMu.Lock()
	ptyPipe := activeConn
	connMu.Unlock()
	if ptyPipe == nil {
		t.Fatal("expected captured pipeConn")
	}

	actions := sh.chatActionsFor(sess, paneID)
	actions.Send(chatui.SendPayload{Text: "line1\nline2"})
	wantPaste := termback.BracketedPasteStart + "line1\rline2" + termback.BracketedPasteEnd + termback.EnterKey
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		return strings.Contains(ptyPipe.snapshotWritten(), wantPaste)
	}) {
		t.Fatalf("PTY did not receive bracketed paste %q, got %q", wantPaste, ptyPipe.snapshotWritten())
	}

	beforeStopLen := len(ptyPipe.snapshotWritten())
	actions.Stop()
	wantStop := strings.Join(termback.StopKeySequence("codex"), "")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		cur := ptyPipe.snapshotWritten()
		return len(cur) > beforeStopLen && strings.Contains(cur[beforeStopLen:], wantStop)
	}) {
		t.Fatalf("PTY did not receive StopKeySequence %q, got tail %q", wantStop, ptyPipe.snapshotWritten()[beforeStopLen:])
	}

	beforeApproveLen := len(ptyPipe.snapshotWritten())
	actions.ResolvePrompt(chatui.PromptResolution{Decision: "allow"})
	wantApprove := termback.ApprovalAcceptKey("codex")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		cur := ptyPipe.snapshotWritten()
		return len(cur) > beforeApproveLen && strings.Contains(cur[beforeApproveLen:], wantApprove)
	}) {
		t.Fatalf("PTY did not receive ApprovalAcceptKey %q, got tail %q", wantApprove, ptyPipe.snapshotWritten()[beforeApproveLen:])
	}

	if sh.SetTerminalChatCover(paneID, false) {
		t.Fatal("expected SetTerminalChatCover(false) to return false")
	}
	tt.Frame()
	if sh.paneTermBackFor(paneID) != nil {
		t.Fatal("expected paneTermBack controller removed on cover close")
	}
	if len(sh.ADE().ChatSessionIDs()) != 0 || !sh.ADEDiagnostics().BasicModeClean {
		t.Fatalf("cover close leaked ADE state: ids=%v diag=%+v", sh.ADE().ChatSessionIDs(), sh.ADEDiagnostics())
	}
	assertReactiveClean(t, tt)
}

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
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		mu.Lock()
		called := handoffSessionID == sess.SessionID && handoffTargetAgent != ""
		mu.Unlock()
		return called && strings.Contains(sess.Notice.Peek(), "Handed off to ")
	}) {
		t.Fatalf("HandOff did not complete: notice=%q agent=%q", sess.Notice.Peek(), sess.AgentID.Peek())
	}
	mu.Lock()
	if handoffTargetAgent == "codex" || sess.AgentID.Peek() != handoffTargetAgent {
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

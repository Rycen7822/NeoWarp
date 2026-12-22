package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

func TestBotUIRPCClientRoundTripAndSecretRedaction(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	botHome := t.TempDir()
	broker := control.NewUIPromptBroker(control.UIPromptBrokerOptions{
		ResolveHomeDir: func(string) string { return botHome },
		ListHomeDirs:   func() map[string]string { return map[string]string{"bot-1": botHome} },
	})
	vault := control.NewSecretVault()

	var rawSecretResp []byte
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-bot-ui-test"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"suspended": false}, nil
	})
	srv.Register(MethodBotWidgetList, func(_ context.Context, _ json.RawMessage) (any, error) {
		list, err := home.LoadWidgets(botHome)
		if err != nil {
			return nil, err
		}
		if list == nil {
			list = []home.HomeWidgetRecord{}
		}
		return map[string]any{"widgets": list}, nil
	})
	srv.Register(MethodBotWidgetUpsert, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Widget home.HomeWidgetRecord `json:"widget"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return home.UpsertWidget(botHome, p.Widget)
	})
	srv.Register(MethodBotWidgetEdit, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			WidgetID    string `json:"widget_id"`
			FieldKey    string `json:"field_key"`
			Value       any    `json:"value"`
			ExpectedRev int64  `json:"expected_rev"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		rec, err := home.ApplyWidgetEdit(botHome, p.WidgetID, p.FieldKey, p.Value, p.ExpectedRev)
		if errors.Is(err, home.ErrWidgetRevisionConflict) {
			return nil, &rpcv1.Error{Code: rpcv1.CodeStaleRevision, Message: err.Error()}
		}
		return rec, err
	})
	srv.Register(MethodBotWidgetDelete, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &p)
		ok, err := home.DeleteWidget(botHome, p.ID)
		return map[string]any{"ok": ok, "id": p.ID}, err
	})
	srv.Register(MethodBotTemplateList, func(_ context.Context, _ json.RawMessage) (any, error) {
		list, err := home.LoadTemplates(botHome)
		if err != nil {
			return nil, err
		}
		if list == nil {
			list = []home.SavedTemplate{}
		}
		return map[string]any{"templates": list}, nil
	})
	srv.Register(MethodBotTemplateSave, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Template home.SavedTemplate `json:"template"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return home.SaveTemplate(botHome, p.Template)
	})
	srv.Register(MethodBotTemplateDelete, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &p)
		ok, err := home.DeleteTemplate(botHome, p.ID)
		return map[string]any{"ok": ok, "id": p.ID}, err
	})
	srv.Register(MethodBotUIPromptCreate, func(c context.Context, raw json.RawMessage) (any, error) {
		var p BotUIPromptCreateRequest
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		src := strings.TrimSpace(p.OpenUISource)
		if src == "" && len(p.Schema) > 0 {
			built, err := control.BuildOpenUIFromJSONSchema(p.Title, p.Schema)
			if err != nil {
				return nil, err
			}
			src = built
		}
		return broker.Create(c, control.UIPromptRequest{
			ID:            p.ID,
			BotID:         p.BotID,
			SessionID:     p.SessionID,
			HomeDir:       botHome,
			Mode:          p.Mode,
			Title:         p.Title,
			OpenUISource:  src,
			AllowNoteOnly: p.AllowNoteOnly,
			TimeoutMs:     p.TimeoutMs,
			RetryOf:       p.RetryOf,
		})
	})
	srv.Register(MethodBotUIPromptSubmit, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID     string                 `json:"id"`
			Answer control.UIPromptAnswer `json:"answer"`
		}
		_ = json.Unmarshal(raw, &p)
		return broker.Submit(p.ID, p.Answer)
	})
	srv.Register(MethodBotUIPromptDecline, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID   string `json:"id"`
			Note string `json:"note"`
		}
		_ = json.Unmarshal(raw, &p)
		return broker.Decline(p.ID, p.Note)
	})
	srv.Register(MethodBotUIPromptNotDrawn, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID          string   `json:"id"`
			Diagnostics []string `json:"diagnostics"`
		}
		_ = json.Unmarshal(raw, &p)
		return broker.ReportNotDrawn(p.ID, p.Diagnostics)
	})
	srv.Register(MethodBotUIPromptList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			BotID     string `json:"bot_id"`
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		list := broker.ListPending(p.BotID, p.SessionID)
		if list == nil {
			list = []control.UIPromptRecord{}
		}
		return map[string]any{"prompts": list}, nil
	})
	srv.Register(MethodBotSecretSubmit, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p control.SecretStoreRequest
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		receipt, err := vault.Store(p)
		if err != nil {
			return nil, err
		}
		rawSecretResp, _ = json.Marshal(receipt)
		return receipt, nil
	})

	host, err := NewADEHost(ADEHostConfig{
		DataDir:       t.TempDir(),
		WorkspaceRoot: t.TempDir(),
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() {
				_ = srv.ServeConn(ctx, c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	host.EnableBots(nil)

	w, err := host.UpsertBotWidget(ctx, "bot-1", home.HomeWidgetRecord{
		ID:           "w-1",
		Title:        "Sprint Status",
		OpenUISource: `root = Card("Sprint")`,
		State:        map[string]any{"done": 1},
		Pinned:       true,
	})
	if err != nil || w.Revision != 1 {
		t.Fatalf("UpsertBotWidget = (%+v, %v)", w, err)
	}
	w2, err := host.EditBotWidget(ctx, "bot-1", "w-1", "done", 2, 1)
	if err != nil || w2.Revision != 2 || w2.State["done"] != float64(2) {
		t.Fatalf("EditBotWidget = (%+v, %v)", w2, err)
	}
	if _, err := host.EditBotWidget(ctx, "bot-1", "w-1", "done", 9, 1); err == nil {
		t.Fatal("expected stale revision error on conflicting edit")
	}
	widgets, err := host.ListBotWidgets(ctx, "bot-1")
	if err != nil || len(widgets) != 1 || widgets[0].ID != "w-1" {
		t.Fatalf("ListBotWidgets = (%+v, %v)", widgets, err)
	}
	if ok, err := host.DeleteBotWidget(ctx, "bot-1", "w-1"); err != nil || !ok {
		t.Fatalf("DeleteBotWidget = (%v, %v)", ok, err)
	}

	tpl, err := host.SaveBotTemplate(ctx, "bot-1", home.SavedTemplate{
		ID:              "tpl-1",
		Name:            "KPI Board",
		DataDescription: "Metrics list",
		OpenUISource:    `root = Card("KPI")`,
	})
	if err != nil || tpl.ID != "tpl-1" {
		t.Fatalf("SaveBotTemplate = (%+v, %v)", tpl, err)
	}
	tpls, err := host.ListBotTemplates(ctx, "bot-1")
	if err != nil || len(tpls) != 1 || tpls[0].Name != "KPI Board" {
		t.Fatalf("ListBotTemplates = (%+v, %v)", tpls, err)
	}
	if ok, err := host.DeleteBotTemplate(ctx, "bot-1", "tpl-1"); err != nil || !ok {
		t.Fatalf("DeleteBotTemplate = (%v, %v)", ok, err)
	}

	pOut, err := host.CreateBotUIPrompt(ctx, BotUIPromptCreateRequest{
		ID:        "p-1",
		BotID:     "bot-1",
		SessionID: "sess-1",
		Mode:      control.UIPromptModeAnswerLater,
		Title:     "Pick Target",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"env": map[string]any{"type": "string", "enum": []any{"staging", "prod"}},
			},
		},
	})
	if err != nil || pOut.Prompt.ID != "p-1" || !strings.Contains(pOut.Prompt.OpenUISource, `Select("env"`) {
		t.Fatalf("CreateBotUIPrompt = (%+v, %v)", pOut, err)
	}
	listed, err := host.ListBotUIPrompts(ctx, "bot-1", "sess-1")
	if err != nil || len(listed) != 1 || listed[0].ID != "p-1" {
		t.Fatalf("ListBotUIPrompts = (%+v, %v)", listed, err)
	}
	ndRes, err := host.ReportBotUIPromptNotDrawn(ctx, "p-1", []string{"bad layout"})
	if err != nil || !ndRes.CanRetry || ndRes.NotDrawnCount != 1 {
		t.Fatalf("ReportBotUIPromptNotDrawn = (%+v, %v)", ndRes, err)
	}
	subRec, err := host.SubmitBotUIPrompt(ctx, "p-1", control.UIPromptAnswer{Summary: "prod"})
	if err != nil || subRec.Status != "submitted" {
		t.Fatalf("SubmitBotUIPrompt = (%+v, %v)", subRec, err)
	}

	if _, err := host.CreateBotUIPrompt(ctx, BotUIPromptCreateRequest{
		ID:           "p-2",
		BotID:        "bot-1",
		Mode:         control.UIPromptModeAnswerLater,
		OpenUISource: `root = Card("Decline me")`,
	}); err != nil {
		t.Fatalf("CreateBotUIPrompt(p-2): %v", err)
	}
	decRec, err := host.DeclineBotUIPrompt(ctx, "p-2", "not now")
	if err != nil || decRec.Status != "declined" {
		t.Fatalf("DeclineBotUIPrompt = (%+v, %v)", decRec, err)
	}

	const secretVal = "sk-desktop-secret-never-echo"
	receipt, err := host.SubmitBotSecret(ctx, control.SecretStoreRequest{
		BotID:     "bot-1",
		SessionID: "sess-1",
		Key:       "TOKEN",
		Value:     secretVal,
		Scope:     control.SecretScopeOnce,
	})
	if err != nil || !receipt.OK || receipt.Key != "TOKEN" || receipt.Scope != control.SecretScopeOnce {
		t.Fatalf("SubmitBotSecret = (%+v, %v)", receipt, err)
	}
	if strings.Contains(string(rawSecretResp), secretVal) {
		t.Fatalf("secret RPC response echoed secret value: %s", string(rawSecretResp))
	}
	gotVal, gotScope, err := vault.Consume("bot-1", "sess-1", "TOKEN")
	if err != nil || gotVal != secretVal || gotScope != control.SecretScopeOnce {
		t.Fatalf("vault.Consume = (%q, %q, %v)", gotVal, gotScope, err)
	}

	var nilClient *BotUIRPCClient
	if _, err := nilClient.ListBotWidgets(ctx, "bot-1"); !errors.Is(err, errBotUIClientNil) {
		t.Fatalf("nil BotUIRPCClient err = %v, want errBotUIClientNil", err)
	}
	var nilHost *ADEHost
	if _, err := nilHost.ListBotWidgets(ctx, "bot-1"); !errors.Is(err, errBotUIHostNil) {
		t.Fatalf("nil ADEHost err = %v, want errBotUIHostNil", err)
	}
}

func TestOpenUICopyToClipboardRoutingAndRenderPromptPolicy(t *testing.T) {
	var copied []string
	sh := &Shell{
		wb: &workbench{
			onCopyText: func(text string) error {
				copied = append(copied, text)
				return nil
			},
		},
	}

	botSess := chatui.NewSessionState("bot-sess", "Bot")
	botSess.EnableOpenUI = true
	sh.handleBotOpenUIAction(botSess, openui.ActionEvent{
		Type:   "copy_to_clipboard",
		Params: map[string]any{"text": "copied snippet"},
	})
	if len(copied) != 1 || copied[0] != "copied snippet" {
		t.Fatalf("expected clipboard copy for Bot OpenUI session, got %v", copied)
	}

	sh.handleBotOpenUIAction(botSess, openui.ActionEvent{
		Type:   "copy_to_clipboard",
		Params: map[string]any{"text": ""},
	})
	if len(copied) != 1 {
		t.Fatalf("empty text must not trigger clipboard write, got %v", copied)
	}

	plainSess := chatui.NewSessionState("plain-sess", "Chat")
	plainSess.EnableOpenUI = false
	sh.handleBotOpenUIAction(plainSess, openui.ActionEvent{
		Type:   "copy_to_clipboard",
		Params: map[string]any{"text": "blocked"},
	})
	if len(copied) != 1 {
		t.Fatalf("regular chat session must not dispatch OpenUI copy action, got %v", copied)
	}

	bareShell := &Shell{}
	bareShell.handleBotOpenUIAction(botSess, openui.ActionEvent{
		Type:   "copy_to_clipboard",
		Params: map[string]any{"text": "headless-safe"},
	})
	var nilShell *Shell
	nilShell.handleBotOpenUIAction(botSess, openui.ActionEvent{
		Type:   "copy_to_clipboard",
		Params: map[string]any{"text": "nil-safe"},
	})

	engCfg := policy.DefaultEngineConfig()
	engCfg.Policy.DenyUnattendedL3 = true
	eng, err := policy.NewEngine(engCfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	var executed []control.UIActionRequest
	ctrl := control.NewUIActionController(control.UIActionConfig{
		AutoApproveUIActions: func() bool { return false },
		PolicyEngine:         eng,
		Executor: control.UIActionExecutorFunc(func(_ context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
			executed = append(executed, req)
			return control.UIActionReceipt{TabID: "prompt-tab", Focused: req.Focus}, nil
		}),
	})

	out, err := ctrl.Dispatch(context.Background(), control.UIActionRequest{
		Kind:        control.UIActionRenderPrompt,
		BotID:       "bot-1",
		SessionID:   "sess-1",
		Initiator:   policy.InitiatorPerson,
		PromptID:    "p-schema",
		PromptTitle: "Deploy",
		PromptSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"dry_run": map[string]any{"type": "boolean", "title": "Dry run"},
			},
		},
	})
	if err != nil || out.Status != control.UIStatusExecuted || len(executed) != 1 ||
		executed[0].Mode != control.UIPromptModeAwaitAnswer ||
		!strings.Contains(executed[0].OpenUISource, `Checkbox("dry_run"`) {
		t.Fatalf("Dispatch(ui.render_prompt schema) = (%+v, %v), executed=%+v", out, err, executed)
	}

	cardOut, err := ctrl.Dispatch(context.Background(), control.UIActionRequest{
		Kind:         control.UIActionRenderPrompt,
		BotID:        "bot-1",
		Initiator:    policy.InitiatorPerson,
		PromptTitle:  "Focus Prompt",
		OpenUISource: `root = Card("Hi")`,
		Focus:        true,
	})
	if err != nil || cardOut.Status != control.UIStatusConfirmationRequired || cardOut.Card == nil {
		t.Fatalf("focus ui.render_prompt with auto-approve off must require confirmation: (%+v, %v)", cardOut, err)
	}

	if _, err := ctrl.Dispatch(context.Background(), control.UIActionRequest{
		Kind:         control.UIActionRenderPrompt,
		BotID:        "bot-1",
		Initiator:    policy.InitiatorLookAround,
		OpenUISource: `root = Card("Hi")`,
	}); !errors.Is(err, control.ErrUIActionDenied) {
		t.Fatalf("look_around ui.render_prompt err = %v, want ErrUIActionDenied", err)
	}

	if _, err := ctrl.Dispatch(context.Background(), control.UIActionRequest{
		Kind:         control.UIActionRenderPrompt,
		BotID:        "bot-1",
		Initiator:    policy.InitiatorSchedule,
		OpenUISource: `root = Card("Hi")`,
		PolicyAction: policy.ActionMergePR,
	}); !errors.Is(err, control.ErrUnattendedL3Blocked) {
		t.Fatalf("unattended L3 ui.render_prompt err = %v, want ErrUnattendedL3Blocked", err)
	}

	if _, err := ctrl.Dispatch(context.Background(), control.UIActionRequest{
		Kind: control.UIActionRenderPrompt,
		Mode: "invalid_mode",
	}); !errors.Is(err, control.ErrInvalidArgument) {
		t.Fatalf("invalid mode ui.render_prompt err = %v, want ErrInvalidArgument", err)
	}
}

func TestDesktopShellGlueWidgetsSecretNotDrawnFollowUpAndPreviewCapture(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	botHome := t.TempDir()
	if _, err := home.UpsertWidget(botHome, home.HomeWidgetRecord{
		ID:           "w-home-1",
		Title:        "Deploy Widget",
		OpenUISource: `root = Card("Deploy", [Button("Copy", Action([@CopyToClipboard("w-copied")]), "secondary")])`,
		State:        map[string]any{"count": 1},
		Pinned:       true,
	}); err != nil {
		t.Fatalf("seed widget: %v", err)
	}

	vault := control.NewSecretVault()
	broker := control.NewUIPromptBroker(control.UIPromptBrokerOptions{
		ResolveHomeDir: func(string) string { return botHome },
		ListHomeDirs:   func() map[string]string { return map[string]string{"bot-1": botHome} },
	})
	if _, err := broker.Create(ctx, control.UIPromptRequest{
		ID:           "uip-live-1",
		BotID:        "bot-1",
		SessionID:    "bot-bot-1-main",
		HomeDir:      botHome,
		Mode:         control.UIPromptModeAnswerLater,
		Title:        "Broken Prompt",
		OpenUISource: `root = Card("x")`,
	}); err != nil {
		t.Fatalf("seed prompt: %v", err)
	}

	var mu sync.Mutex
	var secretSubmitted bool
	var notDrawnCalled bool
	var notDrawnDiags []string
	var sentText string

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-glue-test"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"suspended": false}, nil
	})
	srv.Register(MethodBotWidgetList, func(_ context.Context, _ json.RawMessage) (any, error) {
		list, err := home.LoadWidgets(botHome)
		if err != nil {
			return nil, err
		}
		if list == nil {
			list = []home.HomeWidgetRecord{}
		}
		return map[string]any{"widgets": list}, nil
	})
	srv.Register(MethodBotWidgetEdit, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			WidgetID    string `json:"widget_id"`
			FieldKey    string `json:"field_key"`
			Value       any    `json:"value"`
			ExpectedRev int64  `json:"expected_rev"`
		}
		_ = json.Unmarshal(raw, &p)
		return home.ApplyWidgetEdit(botHome, p.WidgetID, p.FieldKey, p.Value, p.ExpectedRev)
	})
	srv.Register(MethodBotWidgetDelete, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &p)
		ok, err := home.DeleteWidget(botHome, p.ID)
		return map[string]any{"ok": ok, "id": p.ID}, err
	})
	srv.Register(MethodBotSecretSubmit, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req control.SecretStoreRequest
		_ = json.Unmarshal(raw, &req)
		rec, err := vault.Store(req)
		if err == nil {
			mu.Lock()
			secretSubmitted = true
			mu.Unlock()
		}
		return rec, err
	})
	srv.Register(MethodBotUIPromptNotDrawn, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID          string   `json:"id"`
			Diagnostics []string `json:"diagnostics"`
		}
		_ = json.Unmarshal(raw, &p)
		res, err := broker.ReportNotDrawn(p.ID, p.Diagnostics)
		if err == nil {
			mu.Lock()
			notDrawnCalled = true
			notDrawnDiags = append([]string(nil), p.Diagnostics...)
			mu.Unlock()
		}
		return res, err
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{"session_id": p.SessionID, "provider_kind": "codex"}, nil
	})
	srv.Register(rpcv1.MethodChatSessionCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{"session_id": p.SessionID, "provider_kind": "codex"}, nil
	})
	srv.Register(rpcv1.MethodChatSessionSend, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		sentText = p.Text
		mu.Unlock()
		return map[string]any{"outcome": "started", "turn_running": true}, nil
	})

	host, err := NewADEHost(ADEHostConfig{
		DataDir:       t.TempDir(),
		WorkspaceRoot: t.TempDir(),
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() {
				_ = srv.ServeConn(ctx, c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	mod := host.EnableBots(nil)
	mod.State.Bots.Set([]botsui.BotSummary{{ID: "bot-1", Slug: "bot-1", Name: "Bot One"}})
	mod.State.SelectedBotID.Set("bot-1")

	var copied []string
	sh := &Shell{
		wb: &workbench{
			ade: host,
			onCopyText: func(text string) error {
				copied = append(copied, text)
				return nil
			},
		},
		botsEnabledSig: ui.NewSignal(true),
		activeChatTab:  ui.NewSignal(""),
		chatTabs:       ui.NewSignalFunc[[]chatTabEntry](nil, nil),
	}

	toks := kit.ResolveTokens(kit.Tokens{
		Palette: theme.DefaultDeriver().Derive(theme.CampbellInput()),
		Ruler:   theme.DefaultLayoutRuler(),
	})
	tt := ui.NewTester(func() {
		ui.OnCleanup(sh.uiCtx.Bind(ui.Current()))
		sh.renderBotHomePane(toks)
	}, 640, 480)
	t.Cleanup(tt.Close)
	tt.Frame()

	widgetsSig := sh.botHomeWidgetsSignal()
	waitUntil(t, func() bool {
		tt.Frame()
		return len(widgetsSig.Peek()) == 1
	})
	if widgetsSig.Peek()[0].ID != "w-home-1" {
		t.Fatalf("unexpected hydrated widgets: %+v", widgetsSig.Peek())
	}

	sh.handleBotHomeWidgetAction("bot-1", widgetsSig.Peek()[0], openui.ActionEvent{
		Type:   "copy_to_clipboard",
		Params: map[string]any{"text": "w-copied"},
	})
	if len(copied) != 1 || copied[0] != "w-copied" {
		t.Fatalf("OnWidgetAction failed to delegate copy_to_clipboard: %v", copied)
	}

	sh.editBotHomeWidgetAsync(mod, widgetsSig, "bot-1", "w-home-1", "count", 7, 1)
	waitUntil(t, func() bool {
		tt.Frame()
		cur := widgetsSig.Peek()
		return len(cur) == 1 && cur[0].Revision == 2 && cur[0].State["count"] == float64(7)
	})

	sh.deleteBotHomeWidgetAsync(mod, widgetsSig, "bot-1", "w-home-1")
	waitUntil(t, func() bool {
		tt.Frame()
		return len(widgetsSig.Peek()) == 0
	})
	assertReactiveClean(t, tt)

	botSess := sh.openConfiguredChatSession("bot-bot-1-main", "Bot One")
	botSess.SetActiveSecret(&chatui.SecretRequest{Key: "API_KEY", Title: "Enter API key"})
	botSess.OnSubmitSecret("API_KEY", "sk-glue-secret-999", "session")
	if botSess.ActiveSecret.Peek() != nil {
		t.Fatal("OnSubmitSecret must clear ActiveSecret immediately")
	}
	if len(botSess.Rows.Peek()) != 0 || botSess.Draft.String() != "" {
		t.Fatalf("OnSubmitSecret must never touch transcript or draft: rows=%d draft=%q", len(botSess.Rows.Peek()), botSess.Draft.String())
	}
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return secretSubmitted
	})
	gotSecret, gotScope, err := vault.Consume("bot-1", "bot-bot-1-main", "API_KEY")
	if err != nil || gotSecret != "sk-glue-secret-999" || gotScope != control.SecretScopeSession {
		t.Fatalf("secret vault mismatch: (%q, %q, %v)", gotSecret, gotScope, err)
	}

	sh.SetSessionActiveUIPromptID(botSess.SessionID, "uip-live-1")
	botSess.OnReportNotDrawn("m1:openui:0", []openui.Diagnostic{{Code: "parse", Message: "missing root"}})
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return notDrawnCalled
	})
	mu.Lock()
	gotDiags := append([]string(nil), notDrawnDiags...)
	mu.Unlock()
	if len(gotDiags) != 1 || gotDiags[0] != "missing root" {
		t.Fatalf("unexpected not_drawn diagnostics: %v", gotDiags)
	}

	botSess.OnFollowUp("Explain next steps")
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return sentText == "Explain next steps"
	})

	disconnectedShell := &Shell{}
	plainSess := chatui.NewSessionState("chat-plain", "Plain")
	disconnectedShell.bindChatSessionCallbacks(plainSess)
	plainSess.OnFollowUp("Draft fallback prompt")
	if plainSess.Draft.String() != "Draft fallback prompt" {
		t.Fatalf("disconnected OnFollowUp should populate Draft, got %q", plainSess.Draft.String())
	}

	bridge := &DesktopBridge{sh: sh}
	rawReq, _ := json.Marshal(control.UIActionRequest{
		Kind:          control.UIActionPreviewCapture,
		CaptureKind:   "svg",
		CaptureSource: `<svg xmlns="http://www.w3.org/2000/svg" width="120" height="80"><rect width="120" height="80" fill="#2563eb"/></svg>`,
		CaptureWidth:  320,
		CaptureHeight: 200,
		CaptureDark:   true,
	})
	rawRes, err := bridge.handleUIExecute(ctx, rawReq)
	if err != nil {
		t.Fatalf("handleUIExecute(ui.preview_capture): %v", err)
	}
	receipt, ok := rawRes.(control.UIActionReceipt)
	if !ok || receipt.Focused || receipt.CaptureWidth <= 0 || receipt.CaptureWidth > 320 ||
		receipt.CaptureHeight <= 0 || receipt.CaptureHeight > 200 || receipt.CapturePNGBase64 == "" {
		t.Fatalf("unexpected preview_capture bridge receipt: %#v", rawRes)
	}
	pngBytes, err := base64.StdEncoding.DecodeString(receipt.CapturePNGBase64)
	if err != nil || !bytes.HasPrefix(pngBytes, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		t.Fatalf("decoded preview_capture bytes are not valid PNG: len=%d err=%v", len(pngBytes), err)
	}

	badCapReq, _ := json.Marshal(control.UIActionRequest{
		Kind:          control.UIActionPreviewCapture,
		CaptureKind:   "unsupported",
		CaptureSource: "x",
	})
	if _, err := bridge.handleUIExecute(ctx, badCapReq); err == nil {
		t.Fatal("unsupported capture_kind must return invalid params error")
	}
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for async shell glue condition")
}

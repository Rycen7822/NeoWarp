package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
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

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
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
	if len(botSess.Rows.Peek()) != 0 || botSess.Draft.String() != "" {
		t.Fatalf("OnSubmitSecret must never touch transcript or draft: rows=%d draft=%q", len(botSess.Rows.Peek()), botSess.Draft.String())
	}
	waitUntil(t, func() bool {
		tt.Frame()
		mu.Lock()
		done := secretSubmitted
		mu.Unlock()
		return done && botSess.ActiveSecret.Peek() == nil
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

	actions.SwitchAgent()
	if !sess.ModelPickerOpen.Peek() {
		t.Fatal("expected SwitchAgent to open ModelPickerOpen instead of blind agent cycle")
	}
	mu.Lock()
	blindCalled := handoffSessionID != ""
	mu.Unlock()
	if blindCalled {
		t.Fatal("SwitchAgent must not blindly fire chat.session.handoff before user picks an agent")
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

func TestAuditBotCanvasPerSessionSeqAndSecretCancelAndError(t *testing.T) {
	ctx := context.Background()
	botAEntered := make(chan struct{}, 1)
	releaseBotA := make(chan struct{})
	botBDone := make(chan struct{}, 1)

	var mu sync.Mutex
	var declinedPromptID string
	var declinedNote string
	secretErr := errors.New("vault locked")

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "audit-bot-canvas-secret"})
	srv.Register(rpcv1.MethodChatSubscribe, func(context.Context, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil })
	srv.Register(rpcv1.MethodChatSessionGet, func(context.Context, json.RawMessage) (any, error) { return map[string]any{}, nil })
	srv.Register(rpcv1.MethodChatHistoryPage, func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"has_more_before": false, "items": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(context.Context, json.RawMessage) (any, error) { return map[string]any{"prompts": []any{}}, nil })
	srv.Register(rpcv1.MethodChatQueueList, func(context.Context, json.RawMessage) (any, error) { return map[string]any{"cards": []any{}}, nil })
	srv.Register(rpcv1.MethodChatModelsList, func(context.Context, json.RawMessage) (any, error) { return map[string]any{"models": []any{}}, nil })
	srv.Register(rpcv1.MethodBotGet, func(context.Context, json.RawMessage) (any, error) { return rpcv1.BotRecord{}, nil })
	srv.Register(rpcv1.MethodCanvasList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			BotID string `json:"bot_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.BotID == "botA" {
			select {
			case botAEntered <- struct{}{}:
			default:
			}
			<-releaseBotA
			return map[string]any{
				"canvases": []map[string]any{{"id": "c-a1", "bot_id": "botA", "title": "Bot A Canvas"}},
			}, nil
		}
		defer func() {
			select {
			case botBDone <- struct{}{}:
			default:
			}
		}()
		return map[string]any{
			"canvases": []map[string]any{{"id": "c-b1", "bot_id": "botB", "title": "Bot B Canvas"}},
		}, nil
	})
	srv.Register(MethodBotSecretSubmit, func(context.Context, json.RawMessage) (any, error) {
		return nil, secretErr
	})
	srv.Register(MethodBotUIPromptDecline, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID   string `json:"id"`
			Note string `json:"note"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		declinedPromptID = p.ID
		declinedNote = p.Note
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	defer srv.CloseConnections()

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-bot-canvas-secret"}
	if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tt := ui.NewTester(sh.View, 1024, 720)
	defer tt.Close()
	tt.Frame()

	tabA := sh.OpenBotChatTab("botA", "default", "Bot A", true)
	sessA := sh.ChatSessionForTab(tabA)
	<-botAEntered

	tabB := sh.OpenBotChatTab("botB", "default", "Bot B", true)
	sessB := sh.ChatSessionForTab(tabB)
	<-botBDone
	close(releaseBotA)

	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return len(sessA.CanvasList.Peek()) == 1 && len(sessB.CanvasList.Peek()) == 1
	}) {
		t.Fatalf("per-session canvas sync dropped Bot A or Bot B: A=%d B=%d",
			len(sessA.CanvasList.Peek()), len(sessB.CanvasList.Peek()))
	}

	sessA.SetActiveSecret(&chatui.SecretRequest{Key: "TOKEN", Title: "API Token"})
	sessA.OnSubmitSecret("TOKEN", "secret-val", "session")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return strings.Contains(sessA.Notice.Peek(), "vault locked")
	}) {
		t.Fatalf("SubmitBotSecret error was not surfaced in Notice: %q", sessA.Notice.Peek())
	}
	if sessA.ActiveSecret.Peek() == nil || sessA.ActiveSecret.Peek().Key != "TOKEN" {
		t.Fatalf("failed SubmitBotSecret cleared ActiveSecret: %+v", sessA.ActiveSecret.Peek())
	}

	sh.SetSessionActiveUIPromptID(sessA.SessionID, "uip-sec-7")
	sessA.OnCancelSecret("TOKEN")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return declinedPromptID == "uip-sec-7" && strings.Contains(declinedNote, "TOKEN")
	}) {
		t.Fatalf("OnCancelSecret did not notify daemon: id=%q note=%q", declinedPromptID, declinedNote)
	}
}

func TestBotChatForkOrderOptionPreservationAndBackgroundSnapshots(t *testing.T) {
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c2-bot-fork"})
	defer srv.CloseConnections()

	var mu sync.Mutex
	var callOrder []string
	var forkNewSessionID string
	var createdChatID string
	var renameCalled atomic.Int32
	var warehouseListed atomic.Int32

	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotRecord{
			ID: "b1", Slug: "helper", Name: "Helper", Agent: "codex",
			PermissionMode: "ask", Effort: "low",
		}, nil
	})
	srv.Register(rpcv1.MethodBotList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return []rpcv1.BotRecord{{ID: "b1", Slug: "helper", Name: "Helper", Agent: "codex"}}, nil
	})
	srv.Register(rpcv1.MethodBotSessionList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return []rpcv1.BotSessionRecord{}, nil
	})
	srv.Register(rpcv1.MethodChatSessionFork, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			NewSessionID string `json:"new_session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		callOrder = append(callOrder, rpcv1.MethodChatSessionFork)
		forkNewSessionID = p.NewSessionID
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotSessionCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotSessionCreateParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		callOrder = append(callOrder, rpcv1.MethodBotSessionCreate)
		createdChatID = p.ChatID
		mu.Unlock()
		return rpcv1.BotSessionRecord{
			BotID: p.BotID, ChatID: p.ChatID, SessionID: "bot-" + p.BotID + "-" + p.ChatID, Title: p.Title,
		}, nil
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		callOrder = append(callOrder, rpcv1.MethodChatSessionUpdate)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"session": map[string]any{"id": "bot-b1-s2", "provider_kind": "codex"},
		}, nil
	})
	srv.Register(rpcv1.MethodChatSessionSend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"turn_running": false}, nil
	})
	srv.Register(rpcv1.MethodBotSessionRename, func(_ context.Context, _ json.RawMessage) (any, error) {
		renameCalled.Add(1)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodWarehouseSave, func(_ context.Context, _ json.RawMessage) (any, error) {
		return home.WarehouseTemplate{ID: "tpl-1", Name: "T1"}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		warehouseListed.Add(1)
		return map[string]any{"templates": []home.WarehouseSummary{{ID: "tpl-1", Name: "T1"}}}, nil
	})

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-c2-bot-fork"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	mod := sh.ADE().EnableBots(nil)
	mod.State.Bots.Set([]botsui.BotSummary{{
		ID: "b1", Slug: "helper", Name: "Helper", Agent: "codex",
		Chats: []botsui.BotChatNode{{ID: "default", Title: "Main chat"}, {ID: "s2", Title: "s2"}},
	}})

	tt := ui.NewTester(sh.View, 960, 720)
	defer tt.Close()
	tt.Frame()

	srcTabID := sh.OpenBotChatTab("b1", "default", "Helper", true)
	src := sh.ChatSessionForTab(srcTabID)
	src.ModelID.Set("gpt-5.4")
	src.ModelLabel.Set("GPT-5.4")
	src.PermissionMode.Set(chatui.PermissionAuto)
	src.AppendRow(chatui.NewMessageRow("u-src-1", "t-1", chatui.RoleUser, "hello", false))

	sh.forkChatFromRow(src, "u-src-1")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(callOrder) >= 3
	}) {
		mu.Lock()
		got := slices.Clone(callOrder)
		mu.Unlock()
		t.Fatalf("expected fork -> bot.session.create -> session.update, got %v", got)
	}
	mu.Lock()
	orderCopy := slices.Clone(callOrder)
	gotForkID := forkNewSessionID
	gotChatID := createdChatID
	mu.Unlock()
	if orderCopy[0] != rpcv1.MethodChatSessionFork || orderCopy[1] != rpcv1.MethodBotSessionCreate {
		t.Fatalf("bot fork raced BotSessionCreate before ChatSessionFork: order=%v", orderCopy)
	}
	if gotForkID != "bot-b1-"+gotChatID {
		t.Fatalf("fork session id %q != bot-b1-%s", gotForkID, gotChatID)
	}
	dst := sh.ChatSessionForTab(sh.ActiveChatTabID())
	if dst == nil || dst.ModelID.Peek() != "gpt-5.4" || dst.PermissionMode.Peek() != chatui.PermissionAuto {
		t.Fatalf("forked bot session lost options: dst=%v", dst)
	}
	_, dstOpts := sh.snapshotChatSyncMeta(dst)
	if dstOpts.model == 0 || dstOpts.perm == 0 || dstOpts.agent == 0 {
		t.Fatalf("forkChatFromRow did not bump local optGens: %+v", dstOpts)
	}

	s2TabID := sh.OpenBotChatTab("b1", "s2", "s2", true)
	s2 := sh.ChatSessionForTab(s2TabID)
	sh.sendChatPayload(s2, chatui.SendPayload{Text: "Summarize deployment checklist", Mode: chatui.DeliverySend})
	sh.saveWarehouseTemplateAsync("b1", s2.SessionID, "tpl-1", "T1", "desc", []string{"ops"}, `Card("hi")`)
	mod.State.Bots.Set([]botsui.BotSummary{{ID: "b1", Slug: "helper", Name: "Helper", Agent: "codex", RunningCount: 2}})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return renameCalled.Load() > 0 && warehouseListed.Load() > 0
	}) {
		t.Fatalf("background auto-title or warehouse refresh did not finish: rename=%d warehouse=%d",
			renameCalled.Load(), warehouseListed.Load())
	}
}

func TestBotsC3_CreateBotSnapshotsWorkspaceRootOnUIThread(t *testing.T) {
	loadGhosttyForTest(t)

	var (
		mu             sync.Mutex
		gotSessionRoot string
		createEntered  = make(chan struct{})
		releaseCreate  = make(chan struct{})
	)
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c3-create-bot-wsroot"})
	srv.Register(rpcv1.MethodBotList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotListResult{}, nil
	})
	srv.Register(rpcv1.MethodBotCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotCreateParams
		_ = json.Unmarshal(raw, &p)
		close(createEntered)
		<-releaseCreate
		return rpcv1.BotRecord{ID: "bot-ws-1", Slug: p.Slug, Name: p.Name, Agent: p.Agent}, nil
	})
	srv.Register(rpcv1.MethodBotSessionCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotSessionCreateParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		gotSessionRoot = p.WorkspaceDir
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	defer srv.CloseConnections()

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 960, 720)
	defer tt.Close()
	tt.Frame()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-c3-wsroot"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	sh.wb.reviewState = nil
	expectedRoot := filepath.Join(t.TempDir(), "snap-root")
	sh.activeCWD.Set(expectedRoot)

	mod := sh.ensureBotsModule()
	mod.Actions.CreateBot(botsui.CreateBotRequest{Name: "Snap Bot", Agent: "codex"})
	<-createEntered
	for i := 0; i < 10; i++ {
		sh.activeCWD.Set(filepath.Join(t.TempDir(), fmt.Sprintf("mut-%d", i)))
	}
	close(releaseCreate)

	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return gotSessionRoot != ""
	}) {
		t.Fatal("BotSessionCreate was not called")
	}
	mu.Lock()
	got := gotSessionRoot
	mu.Unlock()
	if got != expectedRoot {
		t.Fatalf("BotSessionCreate workspace_dir = %q, want snapshotted %q", got, expectedRoot)
	}
}

func TestBotsC6_LookNowAndOpenSettingsClearLoadingOnDaemonFailure(t *testing.T) {
	loadGhosttyForTest(t)

	var spawnAttempts atomic.Int32
	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, _ ipc.ClientConfig) (*ipc.Client, error) {
			return nil, errors.New("dial refused")
		},
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			spawnAttempts.Add(1)
			return nil, errors.New("spawn refused")
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 960, 720)
	defer tt.Close()
	tt.Frame()

	mod := sh.ensureBotsModule()
	if mod == nil {
		t.Fatal("ensureBotsModule returned nil")
	}
	mod.State.Bots.Set([]botsui.BotSummary{{ID: "bot-1", Name: "Alpha"}})

	mod.Actions.TriggerLookNow("bot-1")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return spawnAttempts.Load() >= 1 && !mod.State.LookAroundRunning.Peek()
	}) {
		t.Fatalf("LookAroundRunning stayed stuck after EnsureDaemonRunning failure: running=%v spawns=%d",
			mod.State.LookAroundRunning.Peek(), spawnAttempts.Load())
	}

	beforeSpawns := spawnAttempts.Load()
	mod.Actions.OpenBotSettings("bot-1")
	if !mod.State.SettingsOpen.Peek() || !mod.State.SettingsLoading.Peek() {
		t.Fatalf("OpenBotSettings did not enter loading state: open=%v loading=%v",
			mod.State.SettingsOpen.Peek(), mod.State.SettingsLoading.Peek())
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return spawnAttempts.Load() > beforeSpawns && !mod.State.SettingsLoading.Peek()
	}) {
		t.Fatalf("SettingsLoading stayed stuck after EnsureDaemonRunning failure: loading=%v spawns=%d",
			mod.State.SettingsLoading.Peek(), spawnAttempts.Load())
	}

	mod.State.SelectedBotID.Set("")
	mod.State.Settings.Set(botsui.BotSettingsData{})
	beforeSpawns = spawnAttempts.Load()
	mod.Actions.OpenBotSettings("")
	if !mod.State.SettingsLoading.Peek() {
		t.Fatal("OpenBotSettings with fallback bot did not enter loading state")
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return spawnAttempts.Load() > beforeSpawns && !mod.State.SettingsLoading.Peek()
	}) {
		t.Fatalf("OpenBotSettings with fallback bot stayed loading: selected=%q loading=%v spawns=%d",
			mod.State.SelectedBotID.Peek(), mod.State.SettingsLoading.Peek(), spawnAttempts.Load())
	}
}

func TestHydratePerFieldLiveSeenMetadataAndIncludeLiveSnapshot(t *testing.T) {
	loadGhosttyForTest(t)

	var (
		mu              sync.Mutex
		subIncludeSnaps []bool
		injectUsageLive atomic.Bool
		returnLiveSnap  atomic.Bool
	)
	var sessRef atomic.Pointer[chatui.SessionState]
	var adeRef atomic.Pointer[ADEHost]

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "wp2-hydrate-test"})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.ChatSubscribeParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		subIncludeSnaps = append(subIncludeSnaps, p.IncludeLiveSnapshot)
		mu.Unlock()
		resp := map[string]any{"ok": true}
		if returnLiveSnap.Load() && p.IncludeLiveSnapshot {
			compacting := true
			resp["live_snapshot"] = &journal.WireEvent{
				Type:        journal.WireEventSnapshot,
				TurnRunning: true,
				Compacting:  &compacting,
				Items: []journal.WireItem{
					{
						ItemID:         "m-live",
						TurnItemID:     "turn-2",
						Kind:           journal.ItemKindMessage,
						Role:           "assistant",
						LifecycleState: "running",
						Text:           "streaming answer",
					},
					{
						ItemID:         "tool-live",
						TurnItemID:     "turn-2",
						Kind:           journal.ItemKindToolCall,
						ToolName:       "run_command",
						LifecycleState: "running",
						OutputHead:     "building...",
					},
				},
			}
		}
		return resp, nil
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		if s, ade := sessRef.Load(), adeRef.Load(); s != nil && ade != nil && !returnLiveSnap.Load() {
			ev := journal.WireEvent{
				Type:        journal.WireEventBatch,
				TurnRunning: true,
				Items: []journal.WireItem{{
					ItemID:         "m-delta",
					TurnItemID:     "turn-1",
					Kind:           journal.ItemKindMessage,
					Role:           "assistant",
					LifecycleState: "running",
					Text:           "mid-hydration delta",
				}},
			}
			if injectUsageLive.Load() {
				ev.ContextUsageJSON = `{"used_tokens":9999,"window_tokens":100000}`
			}
			ade.applyWireEventToChatSession(s, ev)
		}
		return map[string]any{
			"session":       map[string]any{"id": "s-hyd", "provider_kind": "codex"},
			"busy":          false,
			"context_usage": map[string]any{"used_tokens": 1234, "window_tokens": 100000},
			"plan_steps":    []map[string]any{{"title": "Step A", "status": "in_progress"}},
			"queue_pause":   map[string]any{"paused": true, "reason": "failed"},
		}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"has_more_before": false,
			"before_sequence": 0,
			"items": []map[string]any{{
				"item_id":         "m-old",
				"turn_item_id":    "turn-1",
				"kind":            "message",
				"role":            "user",
				"lifecycle_state": "completed",
				"payload_json":    `{"text":"earlier question"}`,
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"prompts": []map[string]any{{
				"prompt_id": "pr-1",
				"kind":      "approval",
				"status":    "pending",
				"title":     "Approve tool",
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"queue_revision": "r1", "cards": []any{}}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			sConn, cConn := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), sConn) }()
			return ipc.NewClient(cConn, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()
	sh.wb.ade.EnableBots(nil)
	if _, err := sh.wb.ade.EnsureDaemonRunning(context.Background(), nil); err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}
	adeRef.Store(sh.wb.ade)

	tt := ui.NewTester(sh.View, 960, 720)
	defer tt.Close()
	tt.Frame()

	sess1 := sh.wb.ade.OpenChatSession("s-hyd", "Hydrate")
	sessRef.Store(sess1)
	sh.hydrateChatHistoryForBotAsync(sess1, "")
	tt.Frame()

	if !sess1.Busy.Peek() {
		t.Fatal("mid-hydration live text delta Busy=true should not be overwritten by stale snap.Busy=false")
	}
	if u := sess1.ContextUsage.Peek(); u == nil || u.UsedTokens != 1234 {
		t.Fatalf("ContextUsage discarded by text delta: got %+v, want UsedTokens=1234", u)
	}
	if steps := sess1.PlanSteps.Peek(); len(steps) != 1 || steps[0].Title != "Step A" {
		t.Fatalf("PlanSteps discarded by text delta: got %+v", steps)
	}
	if qp := sess1.QueuePause.Peek(); !qp.Paused || qp.Reason != "failed" {
		t.Fatalf("QueuePause discarded by text delta: got %+v", qp)
	}
	if pr := sess1.ActivePrompt.Peek(); pr == nil || pr.ID != "pr-1" {
		t.Fatalf("ActivePrompt discarded by text delta: got %+v", pr)
	}

	injectUsageLive.Store(true)
	sess2 := sh.wb.ade.OpenChatSession("s-hyd-2", "Hydrate 2")
	sessRef.Store(sess2)
	sh.hydrateChatHistoryForBotAsync(sess2, "")
	tt.Frame()
	if u := sess2.ContextUsage.Peek(); u == nil || u.UsedTokens != 9999 {
		t.Fatalf("live ContextUsage overwritten by stale snap: got %+v, want UsedTokens=9999", u)
	}

	injectUsageLive.Store(false)
	returnLiveSnap.Store(true)
	sess3 := sh.wb.ade.OpenChatSession("s-hyd-snap", "Hydrate Snap")
	sessRef.Store(sess3)
	sh.hydrateChatHistoryForBotAsync(sess3, "")
	tt.Frame()

	rows := sess3.Rows.Peek()
	if len(rows) < 3 || rows[0].ID != "m-old" || rows[1].ID != "m-live" || rows[2].ID != "tool-live" {
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		t.Fatalf("expected history row before live snapshot rows, got %v", ids)
	}
	if !sess3.Compacting.Peek() || !sess3.Busy.Peek() {
		t.Fatalf("expected live_snapshot compacting=true busy=true, got compacting=%v busy=%v",
			sess3.Compacting.Peek(), sess3.Busy.Peek())
	}

	mu.Lock()
	gotSubs := slices.Clone(subIncludeSnaps)
	mu.Unlock()
	if len(gotSubs) != 3 || !gotSubs[0] || !gotSubs[1] || !gotSubs[2] {
		t.Fatalf("chat.subscribe include_live_snapshot flags = %v, want all true", gotSubs)
	}
}

func TestResyncRecalibratesWithLiveSnapshotWhenLiveGenAdvances(t *testing.T) {
	var (
		mu              sync.Mutex
		subIncludeSnaps []bool
		pageCalls       int
	)
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "wp2-resync-test"})
	ade, err := NewADEHost(ADEHostConfig{
		DataDir:       t.TempDir(),
		WorkspaceRoot: t.TempDir(),
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			sConn, cConn := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), sConn) }()
			return ipc.NewClient(cConn, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(context.Background()) }()
	sess := ade.OpenChatSession("s-resync", "Resync")
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.ChatSubscribeParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		subIncludeSnaps = append(subIncludeSnaps, p.IncludeLiveSnapshot)
		callNum := len(subIncludeSnaps)
		mu.Unlock()
		resp := map[string]any{"ok": true}
		if callNum >= 2 && p.IncludeLiveSnapshot {
			resp["live_snapshot"] = &journal.WireEvent{
				Type:        journal.WireEventSnapshot,
				TurnRunning: true,
				Items: []journal.WireItem{{
					ItemID:         "m-cal",
					TurnItemID:     "turn-cal",
					Kind:           journal.ItemKindMessage,
					Role:           "assistant",
					LifecycleState: "running",
					Text:           "calibrated text",
				}},
			}
		}
		return resp, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		pageCalls++
		n := pageCalls
		mu.Unlock()
		if n == 1 {
			ade.bumpChatLiveEventGen(sess)
		}
		return map[string]any{
			"has_more_before": false,
			"items": []map[string]any{{
				"item_id":         "m-hist",
				"turn_item_id":    "turn-0",
				"kind":            "message",
				"role":            "user",
				"lifecycle_state": "completed",
				"payload_json":    `{"text":"hi"}`,
			}},
		}, nil
	})

	cli, err := ade.EnsureDaemonRunning(context.Background(), nil)
	if err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}

	startGen := ade.chatLiveEventGen(sess)
	ade.resyncChatSessionFromHistoryAtGen("s-resync", sess, cli, startGen)

	mu.Lock()
	gotSubs := slices.Clone(subIncludeSnaps)
	mu.Unlock()
	if len(gotSubs) < 2 || !gotSubs[0] || !gotSubs[1] {
		t.Fatalf("expected resync retry with include_live_snapshot=true, got %v", gotSubs)
	}
	if r := sess.Row("m-cal"); r == nil || r.Text.Peek() != "calibrated text" {
		t.Fatalf("calibration snapshot row missing after resync: %+v", r)
	}
	if r := sess.Row("m-hist"); r == nil {
		t.Fatal("history row missing after resync")
	}
}

func TestFeedClientIDAndHotSwapLeaseReleaseSkip(t *testing.T) {
	loadGhosttyForTest(t)

	type feedCall struct {
		method   string
		clientID string
		feedID   string
	}
	var (
		mu    sync.Mutex
		calls []feedCall
	)
	recordCall := func(method string, raw json.RawMessage) (any, error) {
		var p struct {
			ClientID string `json:"client_id"`
			FeedID   string `json:"feed_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		calls = append(calls, feedCall{method: method, clientID: p.ClientID, feedID: p.FeedID})
		mu.Unlock()
		return map[string]any{"state": "running"}, nil
	}

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "wp2-feed-client-test"})
	srv.Register(rpcv1.MethodFeedLeaseAcquire, func(_ context.Context, raw json.RawMessage) (any, error) {
		return recordCall(rpcv1.MethodFeedLeaseAcquire, raw)
	})
	srv.Register(rpcv1.MethodFeedLeaseRelease, func(_ context.Context, raw json.RawMessage) (any, error) {
		return recordCall(rpcv1.MethodFeedLeaseRelease, raw)
	})
	srv.Register(rpcv1.MethodFeedStart, func(_ context.Context, raw json.RawMessage) (any, error) {
		return recordCall(rpcv1.MethodFeedStart, raw)
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			sConn, cConn := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), sConn) }()
			return ipc.NewClient(cConn, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()
	sh.wb.ade.EnableBots(nil)
	if _, err := sh.wb.ade.EnsureDaemonRunning(context.Background(), nil); err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}

	wantCID := sh.wb.ade.ClientID()
	if !strings.HasPrefix(wantCID, "desktop-") || wantCID == "desktop" {
		t.Fatalf("unexpected ADEHost.ClientID() = %q", wantCID)
	}

	ctx := context.Background()
	if _, err := sh.wb.ade.FeedLeaseAcquire(ctx, "board-1", "feed-1"); err != nil {
		t.Fatalf("FeedLeaseAcquire: %v", err)
	}
	if _, err := sh.wb.ade.FeedStart(ctx, "board-1", "feed-1"); err != nil {
		t.Fatalf("FeedStart: %v", err)
	}

	board := home.BoardRecord{
		ID:    "board-1",
		Feeds: []home.FeedSpec{{ID: "feed-1"}},
	}
	sh.closingForHotSwap.Store(true)
	sh.syncBoardFeedLeasesAsync(board, false)
	time.Sleep(80 * time.Millisecond)

	mu.Lock()
	gotDuringSwap := slices.Clone(calls)
	mu.Unlock()
	for _, c := range gotDuringSwap {
		if c.method == rpcv1.MethodFeedLeaseRelease {
			t.Fatalf("FeedLeaseRelease must be skipped when IsClosingForHotSwap is true: %+v", gotDuringSwap)
		}
	}

	sh.closingForHotSwap.Store(false)
	sh.syncBoardFeedLeasesAsync(board, false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	finalCalls := slices.Clone(calls)
	mu.Unlock()
	if len(finalCalls) != 3 {
		t.Fatalf("expected 3 feed calls (acquire, start, release), got %+v", finalCalls)
	}
	for _, c := range finalCalls {
		if c.clientID != wantCID {
			t.Fatalf("feed RPC %s sent client_id=%q, want %q", c.method, c.clientID, wantCID)
		}
	}
}

func TestColdStartPersistedRightBoardSpawnsDaemonAndAcquiresFeedLease(t *testing.T) {
	loadGhosttyForTest(t)

	dataDir := t.TempDir()
	store, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	st := config.DefaultSettings()
	st.BotsEnabled = false
	st.Layout.SidebarOpen = false
	st.Layout.RightBoardOpen = true
	st.Layout.RightBoardWidth = 420
	if err := store.Save(context.Background(), st); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	boardRec := home.BoardRecord{
		ID:    "board-cold-1",
		Title: "Cold Start Monitor",
		OpenUISource: `m = Query("feed.read", {id: "b:board-cold-1:demo"}, {status: "stopped", data: {val: "WAITING"}}, 3)
root = Stack([Text(@Default(m.data.val, "WAITING"))])`,
		Revision: 1,
		Feeds: []home.FeedSpec{{
			ID:      "b:board-cold-1:demo",
			Slug:    "demo",
			Mode:    home.FeedModeRPC,
			Command: []string{"python3", "demo.py"},
		}},
	}
	if _, err := home.PinBoard(dataDir, boardRec); err != nil {
		t.Fatalf("PinBoard: %v", err)
	}

	var (
		spawnCount  atomic.Int32
		leaseCount  atomic.Int32
		readCount   atomic.Int32
		daemonUp    atomic.Bool
		lastLeaseID atomic.Value
	)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "cold-start-board-feed-test"})
	srv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		list, _ := home.LoadBoards(dataDir)
		return map[string]any{"boards": list}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []home.WarehouseSummary{}}, nil
	})
	srv.Register(rpcv1.MethodFeedLeaseAcquire, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			FeedID string `json:"feed_id"`
		}
		_ = json.Unmarshal(raw, &p)
		lastLeaseID.Store(p.FeedID)
		leaseCount.Add(1)
		return map[string]any{"state": "running"}, nil
	})
	srv.Register(rpcv1.MethodFeedRead, func(_ context.Context, _ json.RawMessage) (any, error) {
		readCount.Add(1)
		return map[string]any{
			"feed_id": "b:board-cold-1:demo",
			"status":  "running",
			"seq":     1,
			"data":    map[string]any{"val": "COLD-LIVE-OK"},
		}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: t.TempDir(),
		ConfigStore: store,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			spawnCount.Add(1)
			daemonUp.Store(true)
			return io.NopCloser(strings.NewReader("")), nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			if !daemonUp.Load() {
				return nil, errors.New("daemon not started yet")
			}
			sConn, cConn := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), sConn) }()
			return ipc.NewClient(cConn, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 800)
	defer tt.Close()

	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		return tt.HasText("Cold Start Monitor")
	}) {
		t.Fatalf("cold-start persisted board did not render in gallery: texts=%v", tt.Texts())
	}
	if err := tt.Click("Cold Start Monitor"); err != nil {
		t.Fatalf("click Cold Start Monitor showcase card: %v", err)
	}
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		return spawnCount.Load() >= 1 && leaseCount.Load() >= 1 && readCount.Load() >= 1 && tt.HasText("COLD-LIVE-OK")
	}) {
		t.Fatalf("opened cold-start board did not spawn daemon/acquire feed lease: spawns=%d leases=%d reads=%d texts=%v",
			spawnCount.Load(), leaseCount.Load(), readCount.Load(), tt.Texts())
	}
	if got, _ := lastLeaseID.Load().(string); got != "b:board-cold-1:demo" {
		t.Fatalf("acquired feed_id = %q, want b:board-cold-1:demo", got)
	}
}

func TestFeedLeaseSerializationAndManualRefreshWakesStoppedVisibleBoard(t *testing.T) {
	var (
		mu             sync.Mutex
		order          []string
		feedRunning    bool
		seq            int
		sawRefresh     bool
		releaseStarted = make(chan struct{}, 1)
	)
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "feed-lease-serial-wake-test"})
	srv.Register(rpcv1.MethodFeedLeaseRelease, func(_ context.Context, _ json.RawMessage) (any, error) {
		select {
		case releaseStarted <- struct{}{}:
		default:
		}
		time.Sleep(60 * time.Millisecond)
		mu.Lock()
		feedRunning = false
		order = append(order, "release")
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodFeedLeaseAcquire, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		feedRunning = true
		seq++
		order = append(order, "acquire")
		mu.Unlock()
		return map[string]any{"state": "running"}, nil
	})
	srv.Register(rpcv1.MethodFeedRead, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Refresh bool `json:"refresh"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		defer mu.Unlock()
		if p.Refresh {
			sawRefresh = true
		}
		if !feedRunning {
			return map[string]any{
				"feed_id":    "b:board-ser:mon",
				"status":     "stopped",
				"seq":        seq,
				"updated_at": "16:48:25",
			}, nil
		}
		if p.Refresh {
			seq++
		}
		return map[string]any{
			"feed_id":    "b:board-ser:mon",
			"status":     "running",
			"seq":        seq,
			"updated_at": "16:53:10",
		}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			sConn, cConn := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), sConn) }()
			return ipc.NewClient(cConn, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()
	sh.wb.ade.EnableBots(nil)
	if _, err := sh.wb.ade.EnsureDaemonRunning(context.Background(), nil); err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}

	board := home.BoardRecord{
		ID:    "board-ser",
		Feeds: []home.FeedSpec{{ID: "b:board-ser:mon"}},
	}
	sh.syncBoardFeedLeasesAsync(board, false)
	select {
	case <-releaseStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for FeedLeaseRelease to start")
	}
	sh.syncBoardFeedLeasesAsync(board, true)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := len(order) >= 2
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	gotOrder := slices.Clone(order)
	mu.Unlock()
	if !slices.Equal(gotOrder, []string{"release", "acquire"}) {
		t.Fatalf("serialized lease order = %v, want [release acquire]", gotOrder)
	}

	mu.Lock()
	feedRunning = false
	mu.Unlock()

	resBG, err := sh.executeManagedFeedRead(context.Background(), map[string]any{"id": "b:board-ser:mon"})
	if err != nil {
		t.Fatalf("background executeManagedFeedRead: %v", err)
	}
	if got := resBG.(map[string]any)["status"]; got != "stopped" {
		t.Fatalf("background feed.read status = %v, want stopped", got)
	}

	resForced, err := sh.executeManagedFeedRead(
		openui.WithForcedRefresh(context.Background()),
		map[string]any{"id": "b:board-ser:mon"},
	)
	if err != nil {
		t.Fatalf("forced executeManagedFeedRead: %v", err)
	}
	mForced := resForced.(map[string]any)
	if mForced["status"] != "running" || mForced["updated_at"] != "16:53:10" {
		t.Fatalf("forced feed.read = %+v, want status=running updated_at=16:53:10", mForced)
	}
	mu.Lock()
	gotRefresh := sawRefresh
	mu.Unlock()
	if !gotRefresh {
		t.Fatal("expected forced feed.read to send refresh=true to daemon")
	}
}

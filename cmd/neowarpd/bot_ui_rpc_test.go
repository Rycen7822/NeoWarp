package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func TestBotWidgetsTemplatesAndSecretsRPCs(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "ui-bot", "name": "UI Bot", "agent": "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	var savedWidget home.HomeWidgetRecord
	if err := cli.Call(ctx, methodBotWidgetUpsert, map[string]any{
		"bot_id":        bot.ID,
		"id":            "w-kpi",
		"title":         "Release Metrics",
		"openui_source": `root = Card("Metrics")`,
		"state":         map[string]any{"count": 1, "env": "staging"},
		"pinned":        true,
	}, &savedWidget); err != nil {
		t.Fatalf("bot.widget.upsert: %v", err)
	}
	if savedWidget.ID != "w-kpi" || savedWidget.Revision != 1 {
		t.Fatalf("unexpected widget: %+v", savedWidget)
	}

	var edited home.HomeWidgetRecord
	if err := cli.Call(ctx, methodBotWidgetEdit, map[string]any{
		"bot_id":       bot.ID,
		"widget_id":    "w-kpi",
		"field_key":    "count",
		"value":        2,
		"expected_rev": 1,
	}, &edited); err != nil {
		t.Fatalf("bot.widget.edit: %v", err)
	}
	if edited.Revision != 2 || edited.State["count"] != float64(2) {
		t.Fatalf("unexpected edited widget: %+v", edited)
	}

	err := cli.Call(ctx, methodBotWidgetEdit, map[string]any{
		"bot_id":       bot.ID,
		"widget_id":    "w-kpi",
		"field_key":    "count",
		"value":        99,
		"expected_rev": 1,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeStaleRevision)

	var wList struct {
		Widgets []home.HomeWidgetRecord `json:"widgets"`
	}
	if err := cli.Call(ctx, methodBotWidgetList, map[string]any{"bot_id": bot.ID}, &wList); err != nil {
		t.Fatalf("bot.widget.list: %v", err)
	}
	if len(wList.Widgets) != 1 || wList.Widgets[0].Revision != 2 {
		t.Fatalf("unexpected widget list: %+v", wList)
	}

	var delRes map[string]any
	if err := cli.Call(ctx, methodBotWidgetDelete, map[string]any{"bot_id": bot.ID, "id": "w-kpi"}, &delRes); err != nil {
		t.Fatalf("bot.widget.delete: %v", err)
	}
	if delRes["ok"] != true {
		t.Fatalf("expected ok=true on widget delete, got %+v", delRes)
	}

	var savedTpl home.SavedTemplate
	if err := cli.Call(ctx, methodBotTemplateSave, map[string]any{
		"bot_id":           bot.ID,
		"id":               "tpl-1",
		"name":             "Deploy Board",
		"description":      "Status cards",
		"data_description": "Array of services",
		"openui_source":    `root = Card("Board")`,
	}, &savedTpl); err != nil {
		t.Fatalf("bot.template.save: %v", err)
	}
	var tplList struct {
		Templates []home.SavedTemplate `json:"templates"`
	}
	if err := cli.Call(ctx, methodBotTemplateList, map[string]any{"bot_id": bot.ID}, &tplList); err != nil {
		t.Fatalf("bot.template.list: %v", err)
	}
	if len(tplList.Templates) != 1 || tplList.Templates[0].ID != "tpl-1" {
		t.Fatalf("unexpected template list: %+v", tplList)
	}
	if err := cli.Call(ctx, methodBotTemplateDelete, map[string]any{"bot_id": bot.ID, "id": "tpl-1"}, &delRes); err != nil {
		t.Fatalf("bot.template.delete: %v", err)
	}
	if delRes["ok"] != true {
		t.Fatalf("expected ok=true on template delete, got %+v", delRes)
	}

	var rawReceipt json.RawMessage
	if err := cli.Call(ctx, methodBotSecretSubmit, map[string]any{
		"bot_id":     bot.ID,
		"session_id": "sess-sec",
		"key":        "OPENAI_API_KEY",
		"value":      "sk-top-secret-never-echo",
		"scope":      "once",
	}, &rawReceipt); err != nil {
		t.Fatalf("bot.secret.submit: %v", err)
	}
	if strings.Contains(string(rawReceipt), "sk-top-secret-never-echo") {
		t.Fatalf("bot.secret.submit echoed secret value: %s", string(rawReceipt))
	}
	var receipt control.SecretReceipt
	if err := json.Unmarshal(rawReceipt, &receipt); err != nil || !receipt.OK ||
		receipt.Key != "OPENAI_API_KEY" || receipt.Scope != control.SecretScopeOnce {
		t.Fatalf("unexpected secret receipt: %s (%v)", string(rawReceipt), err)
	}
	val, scope, err := d.botUIRuntime().secrets.Consume(bot.ID, "sess-sec", "OPENAI_API_KEY")
	if err != nil || val != "sk-top-secret-never-echo" || scope != control.SecretScopeOnce {
		t.Fatalf("vault.Consume(once) = (%q, %q, %v)", val, scope, err)
	}
	if _, _, err := d.botUIRuntime().secrets.Consume(bot.ID, "sess-sec", "OPENAI_API_KEY"); !errors.Is(err, control.ErrSecretNotFound) {
		t.Fatalf("once secret must be wiped after first Consume, got %v", err)
	}
}

func TestBotUIPromptsAwaitNotDrawnAndRestartPersistenceRPCs(t *testing.T) {
	dataDir := t.TempDir()
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	d1, err := newDaemonWithOptions(
		ctx1,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel1,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions(1): %v", err)
	}
	cliA := attachTestIPCClient(t, ctx1, d1, nil)
	cliB := attachTestIPCClient(t, ctx1, d1, nil)

	var bot bots.Bot
	if err := cliA.Call(ctx1, rpcv1.MethodBotCreate, map[string]any{
		"slug": "prompt-bot", "name": "Prompt Bot", "agent": "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	awaitDone := make(chan struct {
		out control.UIPromptOutcome
		err error
	}, 1)
	go func() {
		var out control.UIPromptOutcome
		cerr := cliA.Call(ctx1, methodBotUIPromptCreate, map[string]any{
			"id":         "uip-await-1",
			"bot_id":     bot.ID,
			"session_id": "sess-p",
			"mode":       control.UIPromptModeAwaitAnswer,
			"title":      "Deploy Confirm",
			"timeout_ms": 5000,
			"schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"env": map[string]any{"type": "string", "enum": []any{"staging", "prod"}},
				},
			},
		}, &out)
		awaitDone <- struct {
			out control.UIPromptOutcome
			err error
		}{out: out, err: cerr}
	}()

	waitForRPCPendingPrompt(t, ctx1, cliB, bot.ID, "uip-await-1")

	var ndRes control.NotDrawnResult
	if err := cliB.Call(ctx1, methodBotUIPromptNotDrawn, map[string]any{
		"id":          "uip-await-1",
		"diagnostics": []string{"layout overflow"},
	}, &ndRes); err != nil {
		t.Fatalf("bot.ui_prompt.not_drawn: %v", err)
	}
	if !ndRes.CanRetry || ndRes.NotDrawnCount != 1 {
		t.Fatalf("unexpected not_drawn result: %+v", ndRes)
	}

	firstCreate := <-awaitDone
	assertRPCErrorCode(t, firstCreate.err, rpcv1.CodeOperationConflict)

	go func() {
		var out control.UIPromptOutcome
		cerr := cliA.Call(ctx1, methodBotUIPromptCreate, map[string]any{
			"id":            "uip-await-2",
			"bot_id":        bot.ID,
			"session_id":    "sess-p",
			"mode":          control.UIPromptModeAwaitAnswer,
			"title":         "Deploy Confirm Retry",
			"openui_source": `root = Card("Fixed")`,
			"retry_of":      "uip-await-1",
			"timeout_ms":    5000,
		}, &out)
		awaitDone <- struct {
			out control.UIPromptOutcome
			err error
		}{out: out, err: cerr}
	}()
	waitForRPCPendingPrompt(t, ctx1, cliB, bot.ID, "uip-await-2")
	var subRec control.UIPromptRecord
	if err := cliB.Call(ctx1, methodBotUIPromptSubmit, map[string]any{
		"id":      "uip-await-2",
		"summary": "Confirmed",
		"data":    map[string]any{"env": "prod"},
	}, &subRec); err != nil {
		t.Fatalf("bot.ui_prompt.submit: %v", err)
	}
	retryCreate := <-awaitDone
	if retryCreate.err != nil || retryCreate.out.Answer == nil || retryCreate.out.Answer.Summary != "Confirmed" {
		t.Fatalf("retry Create = (%+v, %v)", retryCreate.out, retryCreate.err)
	}

	var deferredOut control.UIPromptOutcome
	if err := cliA.Call(ctx1, methodBotUIPromptCreate, map[string]any{
		"id":            "uip-later-1",
		"bot_id":        bot.ID,
		"session_id":    "sess-p",
		"mode":          control.UIPromptModeAnswerLater,
		"title":         "Async Feedback",
		"openui_source": `root = Card("Async")`,
	}, &deferredOut); err != nil {
		t.Fatalf("bot.ui_prompt.create(answer_later): %v", err)
	}
	d1.Close()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	d2, err := newDaemonWithOptions(
		ctx2,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel2,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions(2): %v", err)
	}
	defer d2.Close()
	cli2 := attachTestIPCClient(t, ctx2, d2, nil)

	var listRes struct {
		Prompts []control.UIPromptRecord `json:"prompts"`
	}
	if err := cli2.Call(ctx2, methodBotUIPromptList, map[string]any{"bot_id": bot.ID}, &listRes); err != nil {
		t.Fatalf("bot.ui_prompt.list after restart: %v", err)
	}
	if len(listRes.Prompts) != 1 || listRes.Prompts[0].ID != "uip-later-1" {
		t.Fatalf("deferred prompt did not survive daemon restart: %+v", listRes.Prompts)
	}

	var declinedRec control.UIPromptRecord
	if err := cli2.Call(ctx2, methodBotUIPromptDecline, map[string]any{
		"id":   "uip-later-1",
		"note": "skip for now",
	}, &declinedRec); err != nil {
		t.Fatalf("bot.ui_prompt.decline after restart: %v", err)
	}
	if declinedRec.Status != "declined" {
		t.Fatalf("unexpected declined record: %+v", declinedRec)
	}
	if err := cli2.Call(ctx2, methodBotUIPromptList, map[string]any{"bot_id": bot.ID}, &listRes); err != nil {
		t.Fatalf("bot.ui_prompt.list after decline: %v", err)
	}
	if len(listRes.Prompts) != 0 {
		t.Fatalf("declined deferred prompt must be cleared, got %+v", listRes.Prompts)
	}
}

func waitForRPCPendingPrompt(t *testing.T, ctx context.Context, cli interface {
	Call(context.Context, string, any, any) error
}, botID, wantID string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var listRes struct {
			Prompts []control.UIPromptRecord `json:"prompts"`
		}
		if err := cli.Call(ctx, methodBotUIPromptList, map[string]any{"bot_id": botID}, &listRes); err == nil {
			for _, p := range listRes.Prompts {
				if p.ID == wantID {
					return
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for RPC pending prompt %q", wantID)
}

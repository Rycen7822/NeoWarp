package control

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestUIPromptBrokerAwaitAnswerSubmitDeclineAndTimeout(t *testing.T) {
	broker := NewUIPromptBroker(UIPromptBrokerOptions{})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	doneCh := make(chan struct {
		out UIPromptOutcome
		err error
	}, 1)
	go func() {
		out, err := broker.Create(ctx, UIPromptRequest{
			ID:            "p-submit",
			BotID:         "bot-1",
			SessionID:     "sess-1",
			Mode:          UIPromptModeAwaitAnswer,
			Title:         "Confirm Deploy",
			OpenUISource:  `root = Form("f", [Input("env", "Env", $env = "prod")])`,
			AllowNoteOnly: true,
		})
		doneCh <- struct {
			out UIPromptOutcome
			err error
		}{out: out, err: err}
	}()

	waitForPending(t, broker, "bot-1", "sess-1", "p-submit")

	settled, err := broker.Submit("p-submit", UIPromptAnswer{
		Summary: "Deploy to prod",
		Data:    map[string]any{"env": "prod"},
		Note:    "go ahead",
	})
	if err != nil || settled.Status != uiPromptStatusSubmitted {
		t.Fatalf("Submit = (%+v, %v)", settled, err)
	}
	if _, err := broker.Submit("p-submit", UIPromptAnswer{Summary: "dup"}); !errors.Is(err, ErrUIPromptAlreadyResolved) {
		t.Fatalf("double Submit err = %v, want ErrUIPromptAlreadyResolved", err)
	}

	res := <-doneCh
	if res.err != nil || res.out.Answer == nil || res.out.Answer.Summary != "Deploy to prod" ||
		res.out.Answer.Data["env"] != "prod" || res.out.Answer.Note != "go ahead" {
		t.Fatalf("Create(submit) = (%+v, %v)", res.out, res.err)
	}

	declineCh := make(chan struct {
		out UIPromptOutcome
		err error
	}, 1)
	go func() {
		out, err := broker.Create(ctx, UIPromptRequest{
			ID:           "p-decline",
			BotID:        "bot-1",
			SessionID:    "sess-1",
			Mode:         UIPromptModeAwaitAnswer,
			Title:        "Approve Restart",
			OpenUISource: `root = Card("Restart")`,
		})
		declineCh <- struct {
			out UIPromptOutcome
			err error
		}{out: out, err: err}
	}()
	waitForPending(t, broker, "bot-1", "sess-1", "p-decline")
	if _, err := broker.Decline("p-decline", "not now"); err != nil {
		t.Fatalf("Decline: %v", err)
	}
	decRes := <-declineCh
	if decRes.err != nil || decRes.out.Answer == nil || !decRes.out.Answer.Declined || decRes.out.Answer.Note != "not now" {
		t.Fatalf("Create(decline) = (%+v, %v)", decRes.out, decRes.err)
	}

	_, err = broker.Create(context.Background(), UIPromptRequest{
		ID:           "p-timeout",
		BotID:        "bot-1",
		Mode:         UIPromptModeAwaitAnswer,
		Title:        "Slow Prompt",
		OpenUISource: `root = Card("Wait")`,
		Timeout:      30 * time.Millisecond,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Create(timeout) err = %v, want context.DeadlineExceeded", err)
	}
	if left := broker.ListPending("bot-1", ""); len(left) != 0 {
		t.Fatalf("timed-out prompt must be removed from pending, got %+v", left)
	}
}

func TestUIPromptBrokerNotDrawnRetryCapAndAnswerLaterPersistence(t *testing.T) {
	homeDir := t.TempDir()
	broker := NewUIPromptBroker(UIPromptBrokerOptions{
		ResolveHomeDir: func(botID string) string {
			if botID == "bot-1" {
				return homeDir
			}
			return ""
		},
	})

	runNotDrawn := func(id, retryOf string) (UIPromptOutcome, error) {
		ch := make(chan struct {
			out UIPromptOutcome
			err error
		}, 1)
		go func() {
			out, err := broker.Create(context.Background(), UIPromptRequest{
				ID:           id,
				BotID:        "bot-1",
				SessionID:    "sess-r",
				Mode:         UIPromptModeAwaitAnswer,
				Title:        "Retry Form",
				OpenUISource: `root = BadWidget()`,
				RetryOf:      retryOf,
				Timeout:      2 * time.Second,
			})
			ch <- struct {
				out UIPromptOutcome
				err error
			}{out: out, err: err}
		}()
		waitForPending(t, broker, "bot-1", "sess-r", id)
		_, _ = broker.ReportNotDrawn(id, []string{"unknown component BadWidget"})
		got := <-ch
		return got.out, got.err
	}

	out1, err1 := runNotDrawn("nd-1", "")
	if !errors.Is(err1, ErrNotDrawnRetry) || !out1.CanRetry || out1.Prompt.NotDrawnCount != 1 {
		t.Fatalf("attempt 1 = (%+v, %v), want ErrNotDrawnRetry count=1", out1, err1)
	}
	out2, err2 := runNotDrawn("nd-2", "nd-1")
	if !errors.Is(err2, ErrNotDrawnRetry) || !out2.CanRetry || out2.Prompt.NotDrawnCount != 2 {
		t.Fatalf("attempt 2 = (%+v, %v), want ErrNotDrawnRetry count=2", out2, err2)
	}
	out3, err3 := runNotDrawn("nd-3", "nd-2")
	if !errors.Is(err3, ErrNotDrawnRetriesExhausted) || out3.CanRetry || out3.Prompt.NotDrawnCount != 3 {
		t.Fatalf("attempt 3 = (%+v, %v), want ErrNotDrawnRetriesExhausted count=3", out3, err3)
	}
	if _, err4 := broker.Create(context.Background(), UIPromptRequest{
		ID:           "nd-4",
		BotID:        "bot-1",
		Mode:         UIPromptModeAwaitAnswer,
		OpenUISource: `root = Card("Too late")`,
		RetryOf:      "nd-3",
	}); !errors.Is(err4, ErrNotDrawnRetriesExhausted) {
		t.Fatalf("attempt 4 err = %v, want ErrNotDrawnRetriesExhausted", err4)
	}

	deferredOut, err := broker.Create(context.Background(), UIPromptRequest{
		ID:            "def-1",
		BotID:         "bot-1",
		SessionID:     "sess-d",
		Mode:          UIPromptModeAnswerLater,
		Title:         "Deferred Question",
		OpenUISource:  `root = Card("Later")`,
		AllowNoteOnly: true,
	})
	if err != nil || deferredOut.Prompt.ID != "def-1" {
		t.Fatalf("Create(answer_later) = (%+v, %v)", deferredOut, err)
	}

	restarted := NewUIPromptBroker(UIPromptBrokerOptions{
		ResolveHomeDir: func(botID string) string {
			if botID == "bot-1" {
				return homeDir
			}
			return ""
		},
		ListHomeDirs: func() map[string]string {
			return map[string]string{"bot-1": homeDir}
		},
	})
	listed := restarted.ListPending("bot-1", "sess-d")
	if len(listed) != 1 || listed[0].ID != "def-1" || !listed[0].AllowNoteOnly {
		t.Fatalf("restarted ListPending = %+v, want [def-1]", listed)
	}
	if _, err := restarted.Submit("def-1", UIPromptAnswer{Note: "answered after restart"}); err != nil {
		t.Fatalf("restarted Submit(def-1): %v", err)
	}

	restartedAgain := NewUIPromptBroker(UIPromptBrokerOptions{
		ResolveHomeDir: func(botID string) string { return homeDir },
	})
	if remaining := restartedAgain.ListPending("bot-1", ""); len(remaining) != 0 {
		t.Fatalf("submitted deferred prompt must be cleaned up on disk, got %+v", remaining)
	}
}

func TestBuildOpenUIFromJSONSchemaElicitation(t *testing.T) {
	schema := map[string]any{
		"type":        "object",
		"description": "Configure deployment target",
		"required":    []any{"env", "email"},
		"properties": map[string]any{
			"env": map[string]any{
				"title": "Target Environment",
				"oneOf": []any{
					map[string]any{"const": "staging", "title": "Staging"},
					map[string]any{"const": "prod", "title": "Production"},
					map[string]any{"const": "other", "title": "Other"},
				},
			},
			"env_other": map[string]any{
				"type":        "string",
				"title":       "Custom Environment",
				"description": "Enter cluster name",
			},
			"replicas": map[string]any{
				"type":    "integer",
				"title":   "Replicas",
				"minimum": 1,
				"maximum": 16,
				"default": 3,
			},
			"dry_run": map[string]any{
				"type":    "boolean",
				"title":   "Dry Run",
				"default": true,
			},
			"email": map[string]any{
				"type":      "string",
				"title":     "Owner \"Email\"\nLine2",
				"format":    "email",
				"minLength": 5,
			},
		},
	}

	src, err := BuildOpenUIFromJSONSchema("Deploy Settings", schema)
	if err != nil {
		t.Fatalf("BuildOpenUIFromJSONSchema: %v", err)
	}
	for _, want := range []string{
		`Form("elicitation"`,
		`Card("Deploy Settings", [form], "Configure deployment target")`,
		`Select("env", [SelectItem("staging", "Staging"), SelectItem("prod", "Production"), SelectItem("other", "Other")]`,
		`Input("env_other", "Enter cluster name"`,
		`NumberInput("replicas", 1, 16, 1, $replicas = 3`,
		`Checkbox("dry_run", "Dry Run", $dry_run = true)`,
		`Input("email", "", $email = "", {required: true, minLength: 5, email: true})`,
		`Buttons([Button("Submit", Action([@ToAssistant("Submit Deploy Settings")]), "primary")])`,
		`"Owner \"Email\"\nLine2"`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("generated OpenUI missing %q:\n%s", want, src)
		}
	}
	idxEnv := strings.Index(src, `Select("env"`)
	idxOther := strings.Index(src, `Input("env_other"`)
	if idxEnv < 0 || idxOther < idxEnv {
		t.Fatalf("env_other must appear right after env:\n%s", src)
	}

	if _, err := BuildOpenUIFromJSONSchema("Bad", map[string]any{"type": "string"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("non-object schema err = %v, want ErrInvalidArgument", err)
	}
	if _, err := BuildOpenUIFromJSONSchema("Empty", map[string]any{"type": "object"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty properties schema err = %v, want ErrInvalidArgument", err)
	}
}

func TestSecretVaultScopesPrecedenceWipeAndNoSerialization(t *testing.T) {
	vault := NewSecretVault()

	rBot, err := vault.Store(SecretStoreRequest{
		BotID: "bot-1",
		Key:   "API_TOKEN",
		Value: "bot-secret-value",
		Scope: SecretScopeBot,
	})
	if err != nil || !rBot.OK || rBot.Key != "API_TOKEN" || rBot.Scope != SecretScopeBot {
		t.Fatalf("Store(bot) = (%+v, %v)", rBot, err)
	}
	rawReceipt, _ := json.Marshal(rBot)
	if strings.Contains(string(rawReceipt), "bot-secret-value") {
		t.Fatalf("SecretReceipt leaked secret value: %s", string(rawReceipt))
	}

	if _, err := vault.Store(SecretStoreRequest{
		BotID:     "bot-1",
		SessionID: "sess-1",
		Key:       "API_TOKEN",
		Value:     "session-secret-value",
		Scope:     SecretScopeSession,
	}); err != nil {
		t.Fatalf("Store(session): %v", err)
	}
	if _, err := vault.Store(SecretStoreRequest{
		BotID:     "bot-1",
		SessionID: "sess-1",
		Key:       "API_TOKEN",
		Value:     "once-secret-value",
		Scope:     SecretScopeOnce,
	}); err != nil {
		t.Fatalf("Store(once): %v", err)
	}

	v1, s1, err := vault.Consume("bot-1", "sess-1", "API_TOKEN")
	if err != nil || v1 != "once-secret-value" || s1 != SecretScopeOnce {
		t.Fatalf("Consume(1) = (%q, %q, %v), want once", v1, s1, err)
	}
	v2, s2, err := vault.Consume("bot-1", "sess-1", "API_TOKEN")
	if err != nil || v2 != "session-secret-value" || s2 != SecretScopeSession {
		t.Fatalf("Consume(2) = (%q, %q, %v), want session after once wiped", v2, s2, err)
	}

	vault.ClearSession("sess-1")
	v3, s3, err := vault.Consume("bot-1", "sess-1", "API_TOKEN")
	if err != nil || v3 != "bot-secret-value" || s3 != SecretScopeBot {
		t.Fatalf("Consume(3 after ClearSession) = (%q, %q, %v), want bot fallback", v3, s3, err)
	}

	vault.ClearBot("bot-1")
	if _, _, err := vault.Consume("bot-1", "sess-1", "API_TOKEN"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("Consume(after ClearBot) err = %v, want ErrSecretNotFound", err)
	}

	if _, err := vault.Store(SecretStoreRequest{
		BotID: "bot-1",
		Key:   "BAD",
		Value: "super-secret-xyz",
		Scope: "forever",
	}); !errors.Is(err, ErrInvalidSecretScope) || strings.Contains(err.Error(), "super-secret-xyz") {
		t.Fatalf("invalid scope err = %v (must not leak secret)", err)
	}

	if _, err := json.Marshal(vault); err == nil {
		t.Fatal("SecretVault.MarshalJSON must fail to prevent accidental secret serialization")
	}
	if strings.Contains(vault.String(), "secret-value") {
		t.Fatalf("SecretVault.String leaked contents: %s", vault.String())
	}
}

func waitForPending(t *testing.T, broker *UIPromptBroker, botID, sessionID, wantID string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		for _, p := range broker.ListPending(botID, sessionID) {
			if p.ID == wantID {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pending prompt %q", wantID)
}

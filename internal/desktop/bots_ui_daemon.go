package desktop

import (
	"context"
	"errors"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
)

const (
	// MethodBotWidgetList lists persistent HomeWidgets for a bot.
	MethodBotWidgetList = "bot.widget.list"
	// MethodBotWidgetUpsert creates or updates a persistent HomeWidget.
	MethodBotWidgetUpsert = "bot.widget.upsert"
	// MethodBotWidgetEdit applies a conflict-safe field edit on a HomeWidget.
	MethodBotWidgetEdit = "bot.widget.edit"
	// MethodBotWidgetDelete removes a persistent HomeWidget by ID.
	MethodBotWidgetDelete = "bot.widget.delete"

	// MethodBotTemplateList lists reusable OpenUI templates for a bot.
	MethodBotTemplateList = "bot.template.list"
	// MethodBotTemplateSave creates or updates a reusable OpenUI template.
	MethodBotTemplateSave = "bot.template.save"
	// MethodBotTemplateDelete removes a reusable OpenUI template by ID.
	MethodBotTemplateDelete = "bot.template.delete"

	// MethodBotUIPromptCreate creates a blocking or deferred interactive UI prompt.
	MethodBotUIPromptCreate = "bot.ui_prompt.create"
	// MethodBotUIPromptSubmit submits a structured answer for a pending UI prompt.
	MethodBotUIPromptSubmit = "bot.ui_prompt.submit"
	// MethodBotUIPromptDecline declines a pending UI prompt with an optional note.
	MethodBotUIPromptDecline = "bot.ui_prompt.decline"
	// MethodBotUIPromptNotDrawn reports client render diagnostics on a UI prompt.
	MethodBotUIPromptNotDrawn = "bot.ui_prompt.not_drawn"
	// MethodBotUIPromptList lists active pending UI prompts.
	MethodBotUIPromptList = "bot.ui_prompt.list"

	// MethodBotSecretSubmit stores a scoped secret in the daemon vault without echoing it.
	MethodBotSecretSubmit = "bot.secret.submit"
)

var (
	errBotUIClientNil = errors.New("desktop: daemon IPC client is nil")
	errBotUIHostNil   = errors.New("desktop: ADEHost is nil")
)

// BotUIPromptCreateRequest carries parameters for bot.ui_prompt.create.
type BotUIPromptCreateRequest struct {
	ID            string         `json:"id,omitempty"`
	BotID         string         `json:"bot_id"`
	SessionID     string         `json:"session_id,omitempty"`
	Mode          string         `json:"mode,omitempty"`
	Title         string         `json:"title,omitempty"`
	OpenUISource  string         `json:"openui_source,omitempty"`
	Schema        map[string]any `json:"schema,omitempty"`
	AllowNoteOnly bool           `json:"allow_note_only,omitempty"`
	TimeoutMs     int64          `json:"timeout_ms,omitempty"`
	RetryOf       string         `json:"retry_of,omitempty"`
}

// BotUIRPCClient provides typed desktop RPC wrappers for neowarpd's Bot UI,
// persistent widget, template, prompt, and secret endpoints.
type BotUIRPCClient struct {
	client *ipc.Client
}

// NewBotUIRPCClient wraps an active neowarpd IPC client.
func NewBotUIRPCClient(client *ipc.Client) *BotUIRPCClient {
	return &BotUIRPCClient{client: client}
}

func (c *BotUIRPCClient) requireClient() (*ipc.Client, error) {
	if c == nil || c.client == nil {
		return nil, errBotUIClientNil
	}
	return c.client, nil
}

// ListBotWidgets fetches all persistent HomeWidgets for botID.
func (c *BotUIRPCClient) ListBotWidgets(ctx context.Context, botID string) ([]home.HomeWidgetRecord, error) {
	cli, err := c.requireClient()
	if err != nil {
		return nil, err
	}
	var res struct {
		Widgets []home.HomeWidgetRecord `json:"widgets"`
	}
	if err := cli.Call(ctx, MethodBotWidgetList, map[string]any{"bot_id": strings.TrimSpace(botID)}, &res); err != nil {
		return nil, err
	}
	return res.Widgets, nil
}

// UpsertBotWidget creates or updates a persistent HomeWidget for botID.
func (c *BotUIRPCClient) UpsertBotWidget(
	ctx context.Context,
	botID string,
	rec home.HomeWidgetRecord,
) (home.HomeWidgetRecord, error) {
	cli, err := c.requireClient()
	if err != nil {
		return home.HomeWidgetRecord{}, err
	}
	var out home.HomeWidgetRecord
	err = cli.Call(ctx, MethodBotWidgetUpsert, map[string]any{
		"bot_id": strings.TrimSpace(botID),
		"widget": &rec,
	}, &out)
	return out, err
}

// EditBotWidget applies an optimistic-concurrency field edit on widgetID.
func (c *BotUIRPCClient) EditBotWidget(
	ctx context.Context,
	botID, widgetID, fieldKey string,
	value any,
	expectedRev int64,
) (home.HomeWidgetRecord, error) {
	cli, err := c.requireClient()
	if err != nil {
		return home.HomeWidgetRecord{}, err
	}
	var out home.HomeWidgetRecord
	err = cli.Call(ctx, MethodBotWidgetEdit, map[string]any{
		"bot_id":       strings.TrimSpace(botID),
		"widget_id":    strings.TrimSpace(widgetID),
		"field_key":    fieldKey,
		"value":        value,
		"expected_rev": expectedRev,
	}, &out)
	return out, err
}

// DeleteBotWidget deletes widgetID from botID's persistent widgets store.
func (c *BotUIRPCClient) DeleteBotWidget(ctx context.Context, botID, widgetID string) (bool, error) {
	cli, err := c.requireClient()
	if err != nil {
		return false, err
	}
	var res struct {
		OK bool `json:"ok"`
	}
	err = cli.Call(ctx, MethodBotWidgetDelete, map[string]any{
		"bot_id": strings.TrimSpace(botID),
		"id":     strings.TrimSpace(widgetID),
	}, &res)
	return res.OK, err
}

// ListBotTemplates fetches all saved OpenUI templates for botID.
func (c *BotUIRPCClient) ListBotTemplates(ctx context.Context, botID string) ([]home.SavedTemplate, error) {
	cli, err := c.requireClient()
	if err != nil {
		return nil, err
	}
	var res struct {
		Templates []home.SavedTemplate `json:"templates"`
	}
	if err := cli.Call(ctx, MethodBotTemplateList, map[string]any{"bot_id": strings.TrimSpace(botID)}, &res); err != nil {
		return nil, err
	}
	return res.Templates, nil
}

// SaveBotTemplate creates or updates a reusable OpenUI template for botID.
func (c *BotUIRPCClient) SaveBotTemplate(
	ctx context.Context,
	botID string,
	tpl home.SavedTemplate,
) (home.SavedTemplate, error) {
	cli, err := c.requireClient()
	if err != nil {
		return home.SavedTemplate{}, err
	}
	var out home.SavedTemplate
	err = cli.Call(ctx, MethodBotTemplateSave, map[string]any{
		"bot_id":   strings.TrimSpace(botID),
		"template": &tpl,
	}, &out)
	return out, err
}

// DeleteBotTemplate deletes templateID from botID's saved templates store.
func (c *BotUIRPCClient) DeleteBotTemplate(ctx context.Context, botID, templateID string) (bool, error) {
	cli, err := c.requireClient()
	if err != nil {
		return false, err
	}
	var res struct {
		OK bool `json:"ok"`
	}
	err = cli.Call(ctx, MethodBotTemplateDelete, map[string]any{
		"bot_id": strings.TrimSpace(botID),
		"id":     strings.TrimSpace(templateID),
	}, &res)
	return res.OK, err
}

// CreateBotUIPrompt creates a blocking (await_answer) or deferred (answer_later) UI prompt.
func (c *BotUIRPCClient) CreateBotUIPrompt(
	ctx context.Context,
	req BotUIPromptCreateRequest,
) (control.UIPromptOutcome, error) {
	cli, err := c.requireClient()
	if err != nil {
		return control.UIPromptOutcome{}, err
	}
	var out control.UIPromptOutcome
	err = cli.Call(ctx, MethodBotUIPromptCreate, req, &out)
	return out, err
}

// SubmitBotUIPrompt resolves a pending UI prompt with a structured user answer.
func (c *BotUIRPCClient) SubmitBotUIPrompt(
	ctx context.Context,
	id string,
	answer control.UIPromptAnswer,
) (control.UIPromptRecord, error) {
	cli, err := c.requireClient()
	if err != nil {
		return control.UIPromptRecord{}, err
	}
	var out control.UIPromptRecord
	err = cli.Call(ctx, MethodBotUIPromptSubmit, map[string]any{
		"id":     strings.TrimSpace(id),
		"answer": &answer,
	}, &out)
	return out, err
}

// DeclineBotUIPrompt declines a pending UI prompt with an optional note.
func (c *BotUIRPCClient) DeclineBotUIPrompt(
	ctx context.Context,
	id, note string,
) (control.UIPromptRecord, error) {
	cli, err := c.requireClient()
	if err != nil {
		return control.UIPromptRecord{}, err
	}
	var out control.UIPromptRecord
	err = cli.Call(ctx, MethodBotUIPromptDecline, map[string]any{
		"id":   strings.TrimSpace(id),
		"note": note,
	}, &out)
	return out, err
}

// ReportBotUIPromptNotDrawn reports client rendering diagnostics on a pending UI prompt.
func (c *BotUIRPCClient) ReportBotUIPromptNotDrawn(
	ctx context.Context,
	id string,
	diagnostics []string,
) (control.NotDrawnResult, error) {
	cli, err := c.requireClient()
	if err != nil {
		return control.NotDrawnResult{}, err
	}
	var out control.NotDrawnResult
	err = cli.Call(ctx, MethodBotUIPromptNotDrawn, map[string]any{
		"id":          strings.TrimSpace(id),
		"diagnostics": diagnostics,
	}, &out)
	return out, err
}

// ListBotUIPrompts lists pending UI prompts filtered by optional botID and sessionID.
func (c *BotUIRPCClient) ListBotUIPrompts(
	ctx context.Context,
	botID, sessionID string,
) ([]control.UIPromptRecord, error) {
	cli, err := c.requireClient()
	if err != nil {
		return nil, err
	}
	var res struct {
		Prompts []control.UIPromptRecord `json:"prompts"`
	}
	err = cli.Call(ctx, MethodBotUIPromptList, map[string]any{
		"bot_id":     strings.TrimSpace(botID),
		"session_id": strings.TrimSpace(sessionID),
	}, &res)
	if err != nil {
		return nil, err
	}
	return res.Prompts, nil
}

// SubmitBotSecret sends a scoped secret directly to the daemon SecretVault and
// returns a redacted receipt without echoing the secret value.
func (c *BotUIRPCClient) SubmitBotSecret(
	ctx context.Context,
	req control.SecretStoreRequest,
) (control.SecretReceipt, error) {
	cli, err := c.requireClient()
	if err != nil {
		return control.SecretReceipt{}, err
	}
	var out control.SecretReceipt
	err = cli.Call(ctx, MethodBotSecretSubmit, req, &out)
	return out, err
}

func (h *ADEHost) botUIRPC(ctx context.Context) (*BotUIRPCClient, error) {
	if h == nil {
		return nil, errBotUIHostNil
	}
	cli, err := h.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		return nil, err
	}
	return NewBotUIRPCClient(cli), nil
}

// ListBotWidgets fetches all persistent HomeWidgets for botID via neowarpd.
func (h *ADEHost) ListBotWidgets(ctx context.Context, botID string) ([]home.HomeWidgetRecord, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ListBotWidgets(ctx, botID)
}

// UpsertBotWidget creates or updates a persistent HomeWidget for botID via neowarpd.
func (h *ADEHost) UpsertBotWidget(
	ctx context.Context,
	botID string,
	rec home.HomeWidgetRecord,
) (home.HomeWidgetRecord, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return home.HomeWidgetRecord{}, err
	}
	return cli.UpsertBotWidget(ctx, botID, rec)
}

// EditBotWidget applies a conflict-safe field edit on widgetID via neowarpd.
func (h *ADEHost) EditBotWidget(
	ctx context.Context,
	botID, widgetID, fieldKey string,
	value any,
	expectedRev int64,
) (home.HomeWidgetRecord, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return home.HomeWidgetRecord{}, err
	}
	return cli.EditBotWidget(ctx, botID, widgetID, fieldKey, value, expectedRev)
}

// DeleteBotWidget removes widgetID for botID via neowarpd.
func (h *ADEHost) DeleteBotWidget(ctx context.Context, botID, widgetID string) (bool, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return false, err
	}
	return cli.DeleteBotWidget(ctx, botID, widgetID)
}

// ListBotTemplates fetches all saved OpenUI templates for botID via neowarpd.
func (h *ADEHost) ListBotTemplates(ctx context.Context, botID string) ([]home.SavedTemplate, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ListBotTemplates(ctx, botID)
}

// SaveBotTemplate creates or updates a reusable OpenUI template for botID via neowarpd.
func (h *ADEHost) SaveBotTemplate(
	ctx context.Context,
	botID string,
	tpl home.SavedTemplate,
) (home.SavedTemplate, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return home.SavedTemplate{}, err
	}
	return cli.SaveBotTemplate(ctx, botID, tpl)
}

// DeleteBotTemplate removes templateID for botID via neowarpd.
func (h *ADEHost) DeleteBotTemplate(ctx context.Context, botID, templateID string) (bool, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return false, err
	}
	return cli.DeleteBotTemplate(ctx, botID, templateID)
}

// CreateBotUIPrompt creates a blocking or deferred UI prompt via neowarpd.
func (h *ADEHost) CreateBotUIPrompt(
	ctx context.Context,
	req BotUIPromptCreateRequest,
) (control.UIPromptOutcome, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return control.UIPromptOutcome{}, err
	}
	return cli.CreateBotUIPrompt(ctx, req)
}

// SubmitBotUIPrompt resolves a pending UI prompt via neowarpd.
func (h *ADEHost) SubmitBotUIPrompt(
	ctx context.Context,
	id string,
	answer control.UIPromptAnswer,
) (control.UIPromptRecord, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return control.UIPromptRecord{}, err
	}
	return cli.SubmitBotUIPrompt(ctx, id, answer)
}

// DeclineBotUIPrompt declines a pending UI prompt via neowarpd.
func (h *ADEHost) DeclineBotUIPrompt(
	ctx context.Context,
	id, note string,
) (control.UIPromptRecord, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return control.UIPromptRecord{}, err
	}
	return cli.DeclineBotUIPrompt(ctx, id, note)
}

// ReportBotUIPromptNotDrawn reports client render failure diagnostics via neowarpd.
func (h *ADEHost) ReportBotUIPromptNotDrawn(
	ctx context.Context,
	id string,
	diagnostics []string,
) (control.NotDrawnResult, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return control.NotDrawnResult{}, err
	}
	return cli.ReportBotUIPromptNotDrawn(ctx, id, diagnostics)
}

// ListBotUIPrompts lists active pending UI prompts via neowarpd.
func (h *ADEHost) ListBotUIPrompts(
	ctx context.Context,
	botID, sessionID string,
) ([]control.UIPromptRecord, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ListBotUIPrompts(ctx, botID, sessionID)
}

// SubmitBotSecret submits a scoped secret to neowarpd's in-memory SecretVault.
func (h *ADEHost) SubmitBotSecret(
	ctx context.Context,
	req control.SecretStoreRequest,
) (control.SecretReceipt, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return control.SecretReceipt{}, err
	}
	return cli.SubmitBotSecret(ctx, req)
}

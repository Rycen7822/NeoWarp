package desktop

import (
	"context"
	"errors"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	MethodBotWidgetList   = "bot.widget.list"
	MethodBotWidgetUpsert = "bot.widget.upsert"
	MethodBotWidgetEdit   = "bot.widget.edit"
	MethodBotWidgetDelete = "bot.widget.delete"

	MethodBotTemplateList   = "bot.template.list"
	MethodBotTemplateSave   = "bot.template.save"
	MethodBotTemplateDelete = "bot.template.delete"

	MethodBotUIPromptCreate   = "bot.ui_prompt.create"
	MethodBotUIPromptSubmit   = "bot.ui_prompt.submit"
	MethodBotUIPromptDecline  = "bot.ui_prompt.decline"
	MethodBotUIPromptNotDrawn = "bot.ui_prompt.not_drawn"
	MethodBotUIPromptList     = "bot.ui_prompt.list"

	MethodBotSecretSubmit = "bot.secret.submit"
)

var (
	errBotUIClientNil = errors.New("desktop: daemon IPC client is nil")
	errBotUIHostNil   = errors.New("desktop: ADEHost is nil")
)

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

type WarehouseSaveRequest struct {
	ID              string   `json:"id,omitempty"`
	Name            string   `json:"name,omitempty"`
	Description     string   `json:"description,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	DataDescription string   `json:"data_description,omitempty"`
	OpenUISource    string   `json:"openui_source,omitempty"`
	FromCanvasID    string   `json:"from_canvas_id,omitempty"`
	FromBoardID     string   `json:"from_board_id,omitempty"`
	BotID           string   `json:"bot_id,omitempty"`
	SessionID       string   `json:"session_id,omitempty"`
}

type CanvasCreateRequest struct {
	ID            string         `json:"id,omitempty"`
	BotID         string         `json:"bot_id,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	Title         string         `json:"title,omitempty"`
	Subtitle      string         `json:"subtitle,omitempty"`
	FromWarehouse string         `json:"from_warehouse,omitempty"`
	TemplateID    string         `json:"template_id,omitempty"`
	OpenUISource  string         `json:"openui_source,omitempty"`
	Patch         string         `json:"patch,omitempty"`
	BoardID       string         `json:"board_id,omitempty"`
	State         map[string]any `json:"state,omitempty"`
	Open          *bool          `json:"open,omitempty"`
}

type CanvasPatchRequest struct {
	ID          string `json:"id"`
	BotID       string `json:"bot_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	Patch       string `json:"patch"`
	Title       string `json:"title,omitempty"`
	ExpectedRev int64  `json:"expected_rev,omitempty"`
	Open        *bool  `json:"open,omitempty"`
}

type BoardPinRequest struct {
	ID             string         `json:"id,omitempty"`
	BoardID        string         `json:"board_id,omitempty"`
	BotID          string         `json:"bot_id,omitempty"`
	SessionID      string         `json:"session_id,omitempty"`
	CanvasID       string         `json:"canvas_id,omitempty"`
	SourceCanvasID string         `json:"source_canvas_id,omitempty"`
	FromWarehouse  string         `json:"from_warehouse,omitempty"`
	TemplateID     string         `json:"template_id,omitempty"`
	Title          string         `json:"title,omitempty"`
	Subtitle       string         `json:"subtitle,omitempty"`
	OpenUISource   string         `json:"openui_source,omitempty"`
	Patch          string         `json:"patch,omitempty"`
	State          map[string]any `json:"state,omitempty"`
	Collapsed      *bool          `json:"collapsed,omitempty"`
	Order          *int           `json:"order,omitempty"`
}

type BoardPatchRequest struct {
	ID          string `json:"id"`
	Patch       string `json:"patch"`
	Title       string `json:"title,omitempty"`
	ExpectedRev int64  `json:"expected_rev,omitempty"`
}

type BoardUpdateMetaRequest struct {
	ID        string  `json:"id"`
	Title     *string `json:"title,omitempty"`
	Collapsed *bool   `json:"collapsed,omitempty"`
	Order     *int    `json:"order,omitempty"`
}

// BotUIRPCClient wraps neowarpd's Bot UI widget, template, prompt, and secret RPCs.
type BotUIRPCClient struct {
	client *ipc.Client
}

func NewBotUIRPCClient(client *ipc.Client) *BotUIRPCClient {
	return &BotUIRPCClient{client: client}
}

func (c *BotUIRPCClient) requireClient() (*ipc.Client, error) {
	if c == nil || c.client == nil {
		return nil, errBotUIClientNil
	}
	return c.client, nil
}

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

// EditBotWidget applies an optimistic-concurrency field edit checked against expectedRev.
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

// SubmitBotSecret stores a scoped secret in the daemon vault and returns a redacted receipt.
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

func callBotUIRPC[T any](c *BotUIRPCClient, ctx context.Context, method string, params any) (T, error) {
	var out T
	cli, err := c.requireClient()
	if err != nil {
		return out, err
	}
	err = cli.Call(ctx, method, params, &out)
	return out, err
}

func callBotUIBoolOK(c *BotUIRPCClient, ctx context.Context, method string, params any) (bool, error) {
	res, err := callBotUIRPC[struct {
		OK bool `json:"ok"`
	}](c, ctx, method, params)
	return res.OK, err
}

func adeBotUICall[T any](h *ADEHost, ctx context.Context, fn func(*BotUIRPCClient) (T, error)) (T, error) {
	var zero T
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return zero, err
	}
	return fn(cli)
}

func (c *BotUIRPCClient) ListWarehouse(
	ctx context.Context,
	botID, query, tag string,
) ([]home.WarehouseSummary, error) {
	res, err := callBotUIRPC[struct {
		Templates []home.WarehouseSummary `json:"templates"`
	}](c, ctx, rpcv1.MethodWarehouseList, map[string]any{
		"bot_id": strings.TrimSpace(botID),
		"query":  strings.TrimSpace(query),
		"tag":    strings.TrimSpace(tag),
	})
	if err != nil {
		return nil, err
	}
	return res.Templates, nil
}

func (c *BotUIRPCClient) GetWarehouseTemplate(
	ctx context.Context,
	botID, id string,
) (home.WarehouseTemplate, []string, error) {
	res, err := callBotUIRPC[struct {
		home.WarehouseTemplate
		StatementNames []string `json:"statement_names"`
	}](c, ctx, rpcv1.MethodWarehouseGet, map[string]any{
		"bot_id": strings.TrimSpace(botID),
		"id":     strings.TrimSpace(id),
	})
	return res.WarehouseTemplate, res.StatementNames, err
}

func (c *BotUIRPCClient) SaveWarehouseTemplate(
	ctx context.Context,
	req WarehouseSaveRequest,
) (home.WarehouseTemplate, error) {
	return callBotUIRPC[home.WarehouseTemplate](c, ctx, rpcv1.MethodWarehouseSave, req)
}

func (c *BotUIRPCClient) DeleteWarehouseTemplate(ctx context.Context, id string) (bool, error) {
	return callBotUIBoolOK(c, ctx, rpcv1.MethodWarehouseDelete, map[string]any{"id": strings.TrimSpace(id)})
}

func (c *BotUIRPCClient) ListCanvases(
	ctx context.Context,
	botID, sessionID string,
) ([]home.CanvasSummary, error) {
	res, err := callBotUIRPC[struct {
		Canvases []home.CanvasSummary `json:"canvases"`
	}](c, ctx, rpcv1.MethodCanvasList, map[string]any{
		"bot_id":     strings.TrimSpace(botID),
		"session_id": strings.TrimSpace(sessionID),
	})
	if err != nil {
		return nil, err
	}
	return res.Canvases, nil
}

func (c *BotUIRPCClient) GetCanvas(
	ctx context.Context,
	botID, sessionID, id string,
) (home.CanvasRecord, []string, error) {
	res, err := callBotUIRPC[struct {
		home.CanvasRecord
		StatementNames []string `json:"statement_names"`
	}](c, ctx, rpcv1.MethodCanvasGet, map[string]any{
		"bot_id":     strings.TrimSpace(botID),
		"session_id": strings.TrimSpace(sessionID),
		"id":         strings.TrimSpace(id),
	})
	return res.CanvasRecord, res.StatementNames, err
}

func (c *BotUIRPCClient) CreateCanvas(
	ctx context.Context,
	req CanvasCreateRequest,
) (home.CanvasRecord, error) {
	res, err := callBotUIRPC[struct {
		home.CanvasRecord
		StatementNames []string `json:"statement_names"`
	}](c, ctx, rpcv1.MethodCanvasCreate, req)
	return res.CanvasRecord, err
}

func (c *BotUIRPCClient) PatchCanvas(
	ctx context.Context,
	req CanvasPatchRequest,
) (home.CanvasRecord, error) {
	res, err := callBotUIRPC[struct {
		home.CanvasRecord
		StatementNames []string `json:"statement_names"`
	}](c, ctx, rpcv1.MethodCanvasPatch, req)
	return res.CanvasRecord, err
}

func (c *BotUIRPCClient) UndoCanvas(
	ctx context.Context,
	botID, sessionID, id string,
	open *bool,
) (home.CanvasRecord, error) {
	params := map[string]any{
		"bot_id":     strings.TrimSpace(botID),
		"session_id": strings.TrimSpace(sessionID),
		"id":         strings.TrimSpace(id),
	}
	if open != nil {
		params["open"] = *open
	}
	res, err := callBotUIRPC[struct {
		home.CanvasRecord
		StatementNames []string `json:"statement_names"`
	}](c, ctx, rpcv1.MethodCanvasUndo, params)
	return res.CanvasRecord, err
}

func (c *BotUIRPCClient) DeleteCanvas(
	ctx context.Context,
	botID, sessionID, id string,
) (bool, error) {
	return callBotUIBoolOK(c, ctx, rpcv1.MethodCanvasDelete, map[string]any{
		"bot_id":     strings.TrimSpace(botID),
		"session_id": strings.TrimSpace(sessionID),
		"id":         strings.TrimSpace(id),
	})
}

func (c *BotUIRPCClient) ListBoards(ctx context.Context) ([]home.BoardRecord, error) {
	res, err := callBotUIRPC[struct {
		Boards []home.BoardRecord `json:"boards"`
	}](c, ctx, rpcv1.MethodBoardList, map[string]any{})
	if err != nil {
		return nil, err
	}
	return res.Boards, nil
}

func (c *BotUIRPCClient) GetBoard(ctx context.Context, id string) (home.BoardRecord, []string, error) {
	res, err := callBotUIRPC[struct {
		home.BoardRecord
		StatementNames []string `json:"statement_names"`
	}](c, ctx, rpcv1.MethodBoardGet, map[string]any{"id": strings.TrimSpace(id)})
	return res.BoardRecord, res.StatementNames, err
}

func (c *BotUIRPCClient) PinBoard(ctx context.Context, req BoardPinRequest) (home.BoardRecord, error) {
	res, err := callBotUIRPC[struct {
		home.BoardRecord
		StatementNames []string `json:"statement_names"`
	}](c, ctx, rpcv1.MethodBoardPin, req)
	return res.BoardRecord, err
}

func (c *BotUIRPCClient) PatchBoard(ctx context.Context, req BoardPatchRequest) (home.BoardRecord, error) {
	res, err := callBotUIRPC[struct {
		home.BoardRecord
		StatementNames []string `json:"statement_names"`
	}](c, ctx, rpcv1.MethodBoardPatch, req)
	return res.BoardRecord, err
}

func (c *BotUIRPCClient) EditBoard(
	ctx context.Context,
	boardID, fieldKey string,
	value any,
	expectedRev int64,
) (home.BoardRecord, error) {
	return callBotUIRPC[home.BoardRecord](c, ctx, rpcv1.MethodBoardEdit, map[string]any{
		"id":           strings.TrimSpace(boardID),
		"field_key":    fieldKey,
		"value":        value,
		"expected_rev": expectedRev,
	})
}

func (c *BotUIRPCClient) UpdateBoardMeta(
	ctx context.Context,
	req BoardUpdateMetaRequest,
) (home.BoardRecord, error) {
	return callBotUIRPC[home.BoardRecord](c, ctx, rpcv1.MethodBoardUpdateMeta, req)
}

func (c *BotUIRPCClient) UnpinBoard(ctx context.Context, id string) (bool, error) {
	return callBotUIBoolOK(c, ctx, rpcv1.MethodBoardUnpin, map[string]any{"id": strings.TrimSpace(id)})
}

func (h *ADEHost) botUIRPC(ctx context.Context) (*BotUIRPCClient, error) {
	if h == nil {
		return nil, errBotUIHostNil
	}
	if cli := h.DaemonClient(); cli != nil {
		return NewBotUIRPCClient(cli), nil
	}
	cli, err := h.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		return nil, err
	}
	return NewBotUIRPCClient(cli), nil
}

func (h *ADEHost) ListBotWidgets(ctx context.Context, botID string) ([]home.HomeWidgetRecord, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ListBotWidgets(ctx, botID)
}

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

func (h *ADEHost) DeleteBotWidget(ctx context.Context, botID, widgetID string) (bool, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return false, err
	}
	return cli.DeleteBotWidget(ctx, botID, widgetID)
}

func (h *ADEHost) ListBotTemplates(ctx context.Context, botID string) ([]home.SavedTemplate, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ListBotTemplates(ctx, botID)
}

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

func (h *ADEHost) DeleteBotTemplate(ctx context.Context, botID, templateID string) (bool, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return false, err
	}
	return cli.DeleteBotTemplate(ctx, botID, templateID)
}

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

func (h *ADEHost) ListWarehouse(ctx context.Context, botID, query, tag string) ([]home.WarehouseSummary, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) ([]home.WarehouseSummary, error) {
		return c.ListWarehouse(ctx, botID, query, tag)
	})
}

func (h *ADEHost) GetWarehouseTemplate(ctx context.Context, botID, id string) (home.WarehouseTemplate, []string, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return home.WarehouseTemplate{}, nil, err
	}
	return cli.GetWarehouseTemplate(ctx, botID, id)
}

func (h *ADEHost) SaveWarehouseTemplate(ctx context.Context, req WarehouseSaveRequest) (home.WarehouseTemplate, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (home.WarehouseTemplate, error) {
		return c.SaveWarehouseTemplate(ctx, req)
	})
}

func (h *ADEHost) DeleteWarehouseTemplate(ctx context.Context, id string) (bool, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (bool, error) { return c.DeleteWarehouseTemplate(ctx, id) })
}

func (h *ADEHost) ListCanvases(ctx context.Context, botID, sessionID string) ([]home.CanvasSummary, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) ([]home.CanvasSummary, error) {
		return c.ListCanvases(ctx, botID, sessionID)
	})
}

func (h *ADEHost) GetCanvas(ctx context.Context, botID, sessionID, id string) (home.CanvasRecord, []string, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return home.CanvasRecord{}, nil, err
	}
	return cli.GetCanvas(ctx, botID, sessionID, id)
}

func (h *ADEHost) CreateCanvas(ctx context.Context, req CanvasCreateRequest) (home.CanvasRecord, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (home.CanvasRecord, error) { return c.CreateCanvas(ctx, req) })
}

func (h *ADEHost) PatchCanvas(ctx context.Context, req CanvasPatchRequest) (home.CanvasRecord, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (home.CanvasRecord, error) { return c.PatchCanvas(ctx, req) })
}

func (h *ADEHost) UndoCanvas(ctx context.Context, botID, sessionID, id string, open *bool) (home.CanvasRecord, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (home.CanvasRecord, error) {
		return c.UndoCanvas(ctx, botID, sessionID, id, open)
	})
}

func (h *ADEHost) DeleteCanvas(ctx context.Context, botID, sessionID, id string) (bool, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (bool, error) {
		return c.DeleteCanvas(ctx, botID, sessionID, id)
	})
}

func (h *ADEHost) ListBoards(ctx context.Context) ([]home.BoardRecord, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) ([]home.BoardRecord, error) { return c.ListBoards(ctx) })
}

func (h *ADEHost) GetBoard(ctx context.Context, id string) (home.BoardRecord, []string, error) {
	cli, err := h.botUIRPC(ctx)
	if err != nil {
		return home.BoardRecord{}, nil, err
	}
	return cli.GetBoard(ctx, id)
}

func (h *ADEHost) PinBoard(ctx context.Context, req BoardPinRequest) (home.BoardRecord, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (home.BoardRecord, error) { return c.PinBoard(ctx, req) })
}

func (h *ADEHost) PatchBoard(ctx context.Context, req BoardPatchRequest) (home.BoardRecord, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (home.BoardRecord, error) { return c.PatchBoard(ctx, req) })
}

func (h *ADEHost) EditBoard(ctx context.Context, boardID, fieldKey string, value any, expectedRev int64) (home.BoardRecord, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (home.BoardRecord, error) {
		return c.EditBoard(ctx, boardID, fieldKey, value, expectedRev)
	})
}

func (h *ADEHost) UpdateBoardMeta(ctx context.Context, req BoardUpdateMetaRequest) (home.BoardRecord, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (home.BoardRecord, error) { return c.UpdateBoardMeta(ctx, req) })
}

func (h *ADEHost) UnpinBoard(ctx context.Context, id string) (bool, error) {
	return adeBotUICall(h, ctx, func(c *BotUIRPCClient) (bool, error) { return c.UnpinBoard(ctx, id) })
}

func (h *ADEHost) ensureFeedDaemonClient(ctx context.Context) (*ipc.Client, error) {
	if h == nil {
		return nil, errBotUIHostNil
	}
	if cli := h.DaemonClient(); cli != nil {
		return cli, nil
	}
	return h.EnsureDaemonRunning(ctx, nil)
}

func (h *ADEHost) FeedRead(ctx context.Context, feedID string, metrics []string) (map[string]any, error) {
	return h.FeedReadWithOptions(ctx, feedID, metrics, false)
}

func (h *ADEHost) FeedReadWithOptions(
	ctx context.Context,
	feedID string,
	metrics []string,
	refresh bool,
) (map[string]any, error) {
	cli, err := h.ensureFeedDaemonClient(ctx)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"feed_id": strings.TrimSpace(feedID),
		"metrics": metrics,
	}
	if refresh {
		payload["refresh"] = true
	}
	var res map[string]any
	if err := cli.Call(ctx, rpcv1.MethodFeedRead, payload, &res); err != nil {
		return nil, err
	}
	return res, nil
}

func (h *ADEHost) callFeedStateRPC(ctx context.Context, method string, payload map[string]any) (string, error) {
	cli, err := h.ensureFeedDaemonClient(ctx)
	if err != nil {
		return "", err
	}
	var res struct {
		State string `json:"state"`
	}
	if err := cli.Call(ctx, method, payload, &res); err != nil {
		return "", err
	}
	return res.State, nil
}

func (h *ADEHost) feedClientID() string {
	if h == nil {
		return "desktop"
	}
	if id := strings.TrimSpace(h.ClientID()); id != "" {
		return id
	}
	return "desktop"
}

func (h *ADEHost) FeedLeaseAcquire(ctx context.Context, ownerID, feedID string) (string, error) {
	return h.callFeedStateRPC(ctx, rpcv1.MethodFeedLeaseAcquire, map[string]any{
		"feed_id":    strings.TrimSpace(feedID),
		"client_id":  h.feedClientID(),
		"lease_kind": "owner",
		"owner_id":   strings.TrimSpace(ownerID),
	})
}

func (h *ADEHost) FeedLeaseRelease(ctx context.Context, ownerID, feedID string, immediate bool) error {
	_, err := h.FeedLeaseReleaseState(ctx, ownerID, feedID, immediate)
	if errors.Is(err, errBotUIClientNil) {
		return nil
	}
	return err
}

func (h *ADEHost) FeedLeaseReleaseState(ctx context.Context, ownerID, feedID string, immediate bool) (string, error) {
	if h == nil {
		return "", errBotUIHostNil
	}
	cli := h.DaemonClient()
	if cli == nil {
		return "", errBotUIClientNil
	}
	var res struct {
		State string `json:"state"`
	}
	if err := cli.Call(ctx, rpcv1.MethodFeedLeaseRelease, map[string]any{
		"feed_id":    strings.TrimSpace(feedID),
		"client_id":  h.feedClientID(),
		"lease_kind": "owner",
		"owner_id":   strings.TrimSpace(ownerID),
		"immediate":  immediate,
	}, &res); err != nil {
		return "", err
	}
	return strings.TrimSpace(res.State), nil
}

func (h *ADEHost) FeedStart(ctx context.Context, ownerID, feedID string) (string, error) {
	return h.callFeedStateRPC(ctx, rpcv1.MethodFeedStart, map[string]any{
		"feed_id":   strings.TrimSpace(feedID),
		"client_id": h.feedClientID(),
		"owner_id":  strings.TrimSpace(ownerID),
	})
}

func (h *ADEHost) FeedStop(ctx context.Context, feedID string) error {
	if h == nil {
		return errBotUIHostNil
	}
	cli := h.DaemonClient()
	if cli == nil {
		return errBotUIClientNil
	}
	return cli.Call(ctx, rpcv1.MethodFeedStop, map[string]any{
		"feed_id": strings.TrimSpace(feedID),
	}, nil)
}

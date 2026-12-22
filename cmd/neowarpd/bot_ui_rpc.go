package main

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync"
	"weak"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	botsservice "github.com/Rycen7822/NeoWarp/internal/bots/service"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	methodBotWidgetList   = "bot.widget.list"
	methodBotWidgetUpsert = "bot.widget.upsert"
	methodBotWidgetEdit   = "bot.widget.edit"
	methodBotWidgetDelete = "bot.widget.delete"

	methodBotTemplateList   = "bot.template.list"
	methodBotTemplateSave   = "bot.template.save"
	methodBotTemplateDelete = "bot.template.delete"

	methodBotUIPromptCreate   = "bot.ui_prompt.create"
	methodBotUIPromptSubmit   = "bot.ui_prompt.submit"
	methodBotUIPromptDecline  = "bot.ui_prompt.decline"
	methodBotUIPromptNotDrawn = "bot.ui_prompt.not_drawn"
	methodBotUIPromptList     = "bot.ui_prompt.list"

	methodBotSecretSubmit = "bot.secret.submit"
)

type botUIRuntime struct {
	prompts *control.UIPromptBroker
	secrets *control.SecretVault
}

var (
	botUIRuntimesMu sync.Mutex
	botUIRuntimes   = make(map[weak.Pointer[Daemon]]*botUIRuntime)
)

func (d *Daemon) botUIRuntime() *botUIRuntime {
	wp := weak.Make(d)
	botUIRuntimesMu.Lock()
	defer botUIRuntimesMu.Unlock()
	if rt, ok := botUIRuntimes[wp]; ok {
		return rt
	}
	rt := &botUIRuntime{
		prompts: control.NewUIPromptBroker(control.UIPromptBrokerOptions{
			ResolveHomeDir: d.resolveBotHomeDirForPrompts,
			ListHomeDirs:   d.listBotHomeDirsForPrompts,
		}),
		secrets: control.NewSecretVault(),
	}
	botUIRuntimes[wp] = rt
	runtime.AddCleanup(d, func(key weak.Pointer[Daemon]) {
		botUIRuntimesMu.Lock()
		if old, ok := botUIRuntimes[key]; ok {
			old.secrets.ClearAll()
			delete(botUIRuntimes, key)
		}
		botUIRuntimesMu.Unlock()
	}, wp)
	return rt
}

func (d *Daemon) clearBotSessionSecrets(sessionID string) {
	wp := weak.Make(d)
	botUIRuntimesMu.Lock()
	rt := botUIRuntimes[wp]
	botUIRuntimesMu.Unlock()
	if rt != nil {
		rt.secrets.ClearSession(sessionID)
	}
}

func (d *Daemon) clearBotSecrets(botID string) {
	wp := weak.Make(d)
	botUIRuntimesMu.Lock()
	rt := botUIRuntimes[wp]
	botUIRuntimesMu.Unlock()
	if rt != nil {
		rt.secrets.ClearBot(botID)
	}
}

func (d *Daemon) resolveBotHomeDirForPrompts(botID string) string {
	svc, err := d.ensureBotsService(context.Background())
	if err != nil {
		return ""
	}
	bot, err := svc.GetBot(context.Background(), botID)
	if err != nil {
		return ""
	}
	return bot.Folder
}

func (d *Daemon) listBotHomeDirsForPrompts() map[string]string {
	svc, err := d.ensureBotsService(context.Background())
	if err != nil {
		return nil
	}
	list, err := svc.ListBots(context.Background())
	if err != nil {
		return nil
	}
	out := make(map[string]string, len(list))
	for _, b := range list {
		if b.ID != "" && b.Folder != "" {
			out[b.ID] = b.Folder
		}
	}
	return out
}

func (d *Daemon) registerBotUIMethods() {
	_ = d.botUIRuntime()

	d.server.Register(methodBotWidgetList, d.handleBotWidgetList)
	d.registerActiveBot(methodBotWidgetUpsert, d.handleBotWidgetUpsert)
	d.registerActiveBot(methodBotWidgetEdit, d.handleBotWidgetEdit)
	d.registerActiveBot(methodBotWidgetDelete, d.handleBotWidgetDelete)

	d.server.Register(methodBotTemplateList, d.handleBotTemplateList)
	d.registerActiveBot(methodBotTemplateSave, d.handleBotTemplateSave)
	d.registerActiveBot(methodBotTemplateDelete, d.handleBotTemplateDelete)

	d.registerActiveBot(methodBotUIPromptCreate, d.handleBotUIPromptCreate)
	d.registerActiveBot(methodBotUIPromptSubmit, d.handleBotUIPromptSubmit)
	d.registerActiveBot(methodBotUIPromptDecline, d.handleBotUIPromptDecline)
	d.registerActiveBot(methodBotUIPromptNotDrawn, d.handleBotUIPromptNotDrawn)
	d.server.Register(methodBotUIPromptList, d.handleBotUIPromptList)

	d.registerActiveBot(methodBotSecretSubmit, d.handleBotSecretSubmit)
}

func (d *Daemon) resolveOwnedBotHome(ctx context.Context, botID string, assertOwnership bool) (string, string, error) {
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return "", "", err
	}
	bot, err := svc.GetBot(ctx, botID)
	if err != nil {
		return "", "", mapBotUIError(err)
	}
	if assertOwnership {
		if err := home.AssertBotOwnsHome(bot.Folder, bot.ID); err != nil {
			return "", "", mapBotUIError(err)
		}
	}
	return bot.ID, bot.Folder, nil
}

func (d *Daemon) handleBotWidgetList(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotIDParams](raw)
	if err != nil {
		return nil, err
	}
	_, folder, err := d.resolveOwnedBotHome(ctx, params.BotID, false)
	if err != nil {
		return nil, err
	}
	list, err := home.LoadWidgets(folder)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	if list == nil {
		list = []home.HomeWidgetRecord{}
	}
	return map[string]any{"widgets": list}, nil
}

func (d *Daemon) handleBotWidgetUpsert(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID        string                 `json:"bot_id"`
		Widget       *home.HomeWidgetRecord `json:"widget,omitempty"`
		ID           string                 `json:"id,omitempty"`
		Title        string                 `json:"title,omitempty"`
		Subtitle     string                 `json:"subtitle,omitempty"`
		OpenUISource string                 `json:"openui_source,omitempty"`
		SurfaceID    string                 `json:"surface_id,omitempty"`
		Revision     int64                  `json:"revision,omitempty"`
		State        map[string]any         `json:"state,omitempty"`
		Pinned       bool                   `json:"pinned,omitempty"`
		UpdatedAt    string                 `json:"updated_at,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	_, folder, err := d.resolveOwnedBotHome(ctx, params.BotID, true)
	if err != nil {
		return nil, err
	}
	rec := home.HomeWidgetRecord{
		ID:           params.ID,
		Title:        params.Title,
		Subtitle:     params.Subtitle,
		OpenUISource: params.OpenUISource,
		SurfaceID:    params.SurfaceID,
		Revision:     params.Revision,
		State:        params.State,
		Pinned:       params.Pinned,
		UpdatedAt:    params.UpdatedAt,
	}
	if params.Widget != nil {
		rec = *params.Widget
	}
	saved, err := home.UpsertWidget(folder, rec)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return saved, nil
}

func (d *Daemon) handleBotWidgetEdit(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID       string `json:"bot_id"`
		WidgetID    string `json:"widget_id,omitempty"`
		ID          string `json:"id,omitempty"`
		FieldKey    string `json:"field_key"`
		Value       any    `json:"value"`
		ExpectedRev int64  `json:"expected_rev"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	_, folder, err := d.resolveOwnedBotHome(ctx, params.BotID, true)
	if err != nil {
		return nil, err
	}
	widgetID := strings.TrimSpace(params.WidgetID)
	if widgetID == "" {
		widgetID = strings.TrimSpace(params.ID)
	}
	updated, err := home.ApplyWidgetEdit(folder, widgetID, params.FieldKey, params.Value, params.ExpectedRev)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return updated, nil
}

func (d *Daemon) handleBotWidgetDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID    string `json:"bot_id"`
		ID       string `json:"id,omitempty"`
		WidgetID string `json:"widget_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	_, folder, err := d.resolveOwnedBotHome(ctx, params.BotID, true)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(params.ID)
	if id == "" {
		id = strings.TrimSpace(params.WidgetID)
	}
	ok, err := home.DeleteWidget(folder, id)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return map[string]any{"ok": ok, "id": id}, nil
}

func (d *Daemon) handleBotTemplateList(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotIDParams](raw)
	if err != nil {
		return nil, err
	}
	_, folder, err := d.resolveOwnedBotHome(ctx, params.BotID, false)
	if err != nil {
		return nil, err
	}
	list, err := home.LoadTemplates(folder)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	if list == nil {
		list = []home.SavedTemplate{}
	}
	return map[string]any{"templates": list}, nil
}

func (d *Daemon) handleBotTemplateSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID           string              `json:"bot_id"`
		Template        *home.SavedTemplate `json:"template,omitempty"`
		ID              string              `json:"id,omitempty"`
		Name            string              `json:"name,omitempty"`
		Description     string              `json:"description,omitempty"`
		DataDescription string              `json:"data_description,omitempty"`
		OpenUISource    string              `json:"openui_source,omitempty"`
		UpdatedAt       string              `json:"updated_at,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	_, folder, err := d.resolveOwnedBotHome(ctx, params.BotID, true)
	if err != nil {
		return nil, err
	}
	tpl := home.SavedTemplate{
		ID:              params.ID,
		Name:            params.Name,
		Description:     params.Description,
		DataDescription: params.DataDescription,
		OpenUISource:    params.OpenUISource,
		UpdatedAt:       params.UpdatedAt,
	}
	if params.Template != nil {
		tpl = *params.Template
	}
	saved, err := home.SaveTemplate(folder, tpl)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return saved, nil
}

func (d *Daemon) handleBotTemplateDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID      string `json:"bot_id"`
		ID         string `json:"id,omitempty"`
		TemplateID string `json:"template_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	_, folder, err := d.resolveOwnedBotHome(ctx, params.BotID, true)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(params.ID)
	if id == "" {
		id = strings.TrimSpace(params.TemplateID)
	}
	ok, err := home.DeleteTemplate(folder, id)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return map[string]any{"ok": ok, "id": id}, nil
}

func (d *Daemon) handleBotUIPromptCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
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
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	botID, folder, err := d.resolveOwnedBotHome(ctx, params.BotID, true)
	if err != nil {
		return nil, err
	}
	source := strings.TrimSpace(params.OpenUISource)
	if source == "" && len(params.Schema) > 0 {
		built, berr := control.BuildOpenUIFromJSONSchema(params.Title, params.Schema)
		if berr != nil {
			return nil, mapBotUIError(berr)
		}
		source = built
	}
	out, err := d.botUIRuntime().prompts.Create(ctx, control.UIPromptRequest{
		ID:            params.ID,
		BotID:         botID,
		SessionID:     params.SessionID,
		HomeDir:       folder,
		Mode:          params.Mode,
		Title:         params.Title,
		OpenUISource:  source,
		AllowNoteOnly: params.AllowNoteOnly,
		TimeoutMs:     params.TimeoutMs,
		RetryOf:       params.RetryOf,
	})
	if err != nil {
		return nil, mapBotUIErrorWithData(err, out)
	}
	return out, nil
}

func (d *Daemon) handleBotUIPromptSubmit(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID       string                  `json:"id"`
		Answer   *control.UIPromptAnswer `json:"answer,omitempty"`
		Summary  string                  `json:"summary,omitempty"`
		Data     map[string]any          `json:"data,omitempty"`
		Note     string                  `json:"note,omitempty"`
		Declined bool                    `json:"declined,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	ans := control.UIPromptAnswer{
		Summary:  params.Summary,
		Data:     params.Data,
		Note:     params.Note,
		Declined: params.Declined,
	}
	if params.Answer != nil {
		ans = *params.Answer
	}
	rec, err := d.botUIRuntime().prompts.Submit(params.ID, ans)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return rec, nil
}

func (d *Daemon) handleBotUIPromptDecline(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID   string `json:"id"`
		Note string `json:"note,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	rec, err := d.botUIRuntime().prompts.Decline(params.ID, params.Note)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return rec, nil
}

func (d *Daemon) handleBotUIPromptNotDrawn(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID          string   `json:"id"`
		Diagnostics []string `json:"diagnostics,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	res, err := d.botUIRuntime().prompts.ReportNotDrawn(params.ID, params.Diagnostics)
	if err != nil {
		return nil, mapBotUIErrorWithData(err, res)
	}
	return res, nil
}

func (d *Daemon) handleBotUIPromptList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID     string `json:"bot_id,omitempty"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	if strings.TrimSpace(params.BotID) != "" {
		if _, _, err := d.resolveOwnedBotHome(ctx, params.BotID, false); err != nil {
			return nil, err
		}
	}
	list := d.botUIRuntime().prompts.ListPending(params.BotID, params.SessionID)
	if list == nil {
		list = []control.UIPromptRecord{}
	}
	return map[string]any{"prompts": list}, nil
}

func (d *Daemon) handleBotSecretSubmit(ctx context.Context, raw json.RawMessage) (any, error) {
	var params control.SecretStoreRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	if strings.TrimSpace(params.BotID) != "" {
		botID, _, err := d.resolveOwnedBotHome(ctx, params.BotID, false)
		if err != nil {
			return nil, err
		}
		params.BotID = botID
	}
	receipt, err := d.botUIRuntime().secrets.Store(params)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return receipt, nil
}

func mapBotUIError(err error) error {
	return mapBotUIErrorWithData(err, nil)
}

func mapBotUIErrorWithData(err error, data any) error {
	var rawData json.RawMessage
	if data != nil {
		if encoded, merr := json.Marshal(data); merr == nil {
			rawData = encoded
		}
	}
	switch {
	case errors.Is(err, home.ErrWidgetNotFound),
		errors.Is(err, control.ErrUIPromptNotFound),
		errors.Is(err, control.ErrSecretNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error(), Data: rawData}
	case errors.Is(err, home.ErrInvalidWidgetField),
		errors.Is(err, control.ErrInvalidSecretScope),
		errors.Is(err, botsservice.ErrInvalidArgument):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error(), Data: rawData}
	case errors.Is(err, home.ErrWidgetRevisionConflict):
		return &rpcv1.Error{Code: rpcv1.CodeStaleRevision, Message: err.Error(), Data: rawData}
	case errors.Is(err, control.ErrUIPromptAlreadyResolved),
		errors.Is(err, control.ErrNotDrawnRetry):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error(), Data: rawData}
	case errors.Is(err, control.ErrNotDrawnRetriesExhausted):
		return &rpcv1.Error{Code: rpcv1.CodeResourceExhausted, Message: err.Error(), Data: rawData}
	case errors.Is(err, context.DeadlineExceeded):
		return &rpcv1.Error{Code: rpcv1.CodeTimeout, Message: err.Error(), Data: rawData}
	case errors.Is(err, context.Canceled):
		return &rpcv1.Error{Code: rpcv1.CodeCancelled, Message: err.Error(), Data: rawData}
	default:
		return mapBotsError(err)
	}
}

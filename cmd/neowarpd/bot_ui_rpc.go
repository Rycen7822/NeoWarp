package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	botsservice "github.com/Rycen7822/NeoWarp/core/bots/service"
	"github.com/Rycen7822/NeoWarp/core/openuilang"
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

const (
	maxDesktopSyncQueue = 32
	desktopSyncTimeout  = 2 * time.Second
)

type desktopSyncMsg struct {
	method string
	raw    json.RawMessage
}

type botUIRuntime struct {
	prompts     *control.UIPromptBroker
	secrets     *control.SecretVault
	syncMu      sync.Mutex
	syncPending []desktopSyncMsg
	syncRunning bool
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

type botMetadata struct {
	ID         string
	Slug       string
	Folder     string
	EnvID      string
	WorkingDir string
	RuntimeEnv string
}

func (d *Daemon) lookupBotMetadata(ctx context.Context, botID string) (botMetadata, error) {
	clean := strings.TrimSpace(botID)
	if clean == "" {
		return botMetadata{}, fmt.Errorf("%w: bot_id is required", botsservice.ErrInvalidArgument)
	}
	if d.draining.Load() {
		return botMetadata{}, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	if rdb, err := d.readOnlyDB(ctx); err == nil && rdb != nil {
		var m botMetadata
		qerr := rdb.QueryRowContext(
			ctx,
			`SELECT id, slug, folder, env_id, working_dir, runtime_env FROM bots WHERE id = ? OR slug = ? LIMIT 1`,
			clean, clean,
		).Scan(&m.ID, &m.Slug, &m.Folder, &m.EnvID, &m.WorkingDir, &m.RuntimeEnv)
		if qerr == nil && strings.TrimSpace(m.ID) != "" {
			return m, nil
		}
	}
	if dataDir, err := d.surfaceDataDir(); err == nil && dataDir != "" {
		for _, m := range readBotMetadataFromDisk(dataDir) {
			if m.ID == clean || m.Slug == clean || filepath.Base(m.Folder) == clean {
				return m, nil
			}
		}
	}
	return botMetadata{}, bots.ErrBotNotFound
}

func (d *Daemon) listBotMetadata(ctx context.Context) []botMetadata {
	seen := make(map[string]botMetadata)
	var order []string
	add := func(m botMetadata) {
		key := strings.TrimSpace(m.ID)
		if key == "" {
			key = strings.TrimSpace(m.Slug)
		}
		if key == "" || strings.TrimSpace(m.Folder) == "" {
			return
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = m
		order = append(order, key)
	}
	if rdb, err := d.readOnlyDB(ctx); err == nil && rdb != nil {
		if rows, qerr := rdb.QueryContext(
			ctx,
			`SELECT id, slug, folder, env_id, working_dir, runtime_env FROM bots`,
		); qerr == nil {
			for rows.Next() {
				var m botMetadata
				if rows.Scan(&m.ID, &m.Slug, &m.Folder, &m.EnvID, &m.WorkingDir, &m.RuntimeEnv) == nil {
					add(m)
				}
			}
			_ = rows.Close()
		}
	}
	if dataDir, err := d.surfaceDataDir(); err == nil && dataDir != "" {
		for _, m := range readBotMetadataFromDisk(dataDir) {
			add(m)
		}
	}
	out := make([]botMetadata, 0, len(order))
	for _, k := range order {
		out = append(out, seen[k])
	}
	return out
}

func readBotMetadataFromDisk(dataDir string) []botMetadata {
	botsRoot := filepath.Join(strings.TrimSpace(dataDir), "bots")
	entries, err := os.ReadDir(botsRoot)
	if err != nil {
		return nil
	}
	out := make([]botMetadata, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		folder := filepath.Join(botsRoot, entry.Name())
		raw, rerr := os.ReadFile(filepath.Join(folder, "bot.json"))
		if rerr != nil {
			continue
		}
		var cfg home.BotConfig
		if json.Unmarshal(raw, &cfg) != nil {
			continue
		}
		id := strings.TrimSpace(cfg.ID)
		slug := firstNonEmptyStr(cfg.Slug, entry.Name())
		if id == "" {
			id = slug
		}
		out = append(out, botMetadata{
			ID:         id,
			Slug:       slug,
			Folder:     folder,
			EnvID:      strings.TrimSpace(cfg.EnvID),
			WorkingDir: strings.TrimSpace(cfg.WorkingDir),
			RuntimeEnv: strings.TrimSpace(cfg.RuntimeEnv),
		})
	}
	return out
}

func (d *Daemon) lookupBotForSessionReadOnly(ctx context.Context, sessionID string) (botMetadata, bool) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return botMetadata{}, false
	}
	if rdb, err := d.readOnlyDB(ctx); err == nil && rdb != nil {
		if row, ok := lookupBotForSession(ctx, rdb, sid); ok {
			return botMetadata{
				ID:         row.id,
				Slug:       row.slug,
				Folder:     row.folder,
				EnvID:      row.envID,
				WorkingDir: row.workingDir,
				RuntimeEnv: row.runtimeEnv,
			}, true
		}
	}
	if !strings.HasPrefix(sid, "bot-") {
		return botMetadata{}, false
	}
	var best botMetadata
	bestLen := -1
	for _, m := range d.listBotMetadata(ctx) {
		for _, cand := range []string{strings.TrimSpace(m.ID), strings.TrimSpace(m.Slug)} {
			if cand == "" {
				continue
			}
			if strings.HasPrefix(sid, "bot-"+cand+"-") && len(cand) > bestLen {
				best = m
				bestLen = len(cand)
			}
		}
	}
	return best, bestLen >= 0
}

func (d *Daemon) resolveBotHomeDirForPrompts(botID string) string {
	meta, err := d.lookupBotMetadata(context.Background(), botID)
	if err != nil {
		return ""
	}
	return meta.Folder
}

func (d *Daemon) listBotHomeDirsForPrompts() map[string]string {
	list := d.listBotMetadata(context.Background())
	if len(list) == 0 {
		return nil
	}
	out := make(map[string]string, len(list))
	for _, m := range list {
		if m.ID != "" && m.Folder != "" {
			out[m.ID] = m.Folder
		}
	}
	return out
}

func (d *Daemon) registerBotUIStatefulMethods() {
	_ = d.botUIRuntime()

	d.registerActiveBot(methodBotUIPromptCreate, d.handleBotUIPromptCreate)
	d.registerActiveBot(methodBotUIPromptSubmit, d.handleBotUIPromptSubmit)
	d.registerActiveBot(methodBotUIPromptDecline, d.handleBotUIPromptDecline)
	d.registerActiveBot(methodBotUIPromptNotDrawn, d.handleBotUIPromptNotDrawn)
	d.server.Register(methodBotUIPromptList, d.handleBotUIPromptList)

	d.registerActiveBot(methodBotSecretSubmit, d.handleBotSecretSubmit)
}

func (d *Daemon) registerBotUIStatelessMethods() {
	d.server.Register(methodBotWidgetList, d.handleBotWidgetList)
	d.registerActiveBot(methodBotWidgetUpsert, d.handleBotWidgetUpsert)
	d.registerActiveBot(methodBotWidgetEdit, d.handleBotWidgetEdit)
	d.registerActiveBot(methodBotWidgetDelete, d.handleBotWidgetDelete)

	d.server.Register(methodBotTemplateList, d.handleBotTemplateList)
	d.registerActiveBot(methodBotTemplateSave, d.handleBotTemplateSave)
	d.registerActiveBot(methodBotTemplateDelete, d.handleBotTemplateDelete)

	d.server.Register(rpcv1.MethodWarehouseList, d.handleWarehouseList)
	d.server.Register(rpcv1.MethodWarehouseGet, d.handleWarehouseGet)
	d.registerActiveBot(rpcv1.MethodWarehouseSave, d.handleWarehouseSave)
	d.registerActiveBot(rpcv1.MethodWarehouseDelete, d.handleWarehouseDelete)

	d.server.Register(rpcv1.MethodCanvasList, d.handleCanvasList)
	d.server.Register(rpcv1.MethodCanvasGet, d.handleCanvasGet)
	d.registerActiveBot(rpcv1.MethodCanvasCreate, d.handleCanvasCreate)
	d.registerActiveBot(rpcv1.MethodCanvasPatch, d.handleCanvasPatch)
	d.registerActiveBot(rpcv1.MethodCanvasUndo, d.handleCanvasUndo)
	d.registerActiveBot(rpcv1.MethodCanvasDelete, d.handleCanvasDelete)

	d.server.Register(rpcv1.MethodBoardList, d.handleBoardList)
	d.server.Register(rpcv1.MethodBoardGet, d.handleBoardGet)
	d.registerActiveBot(rpcv1.MethodBoardPin, d.handleBoardPin)
	d.registerActiveBot(rpcv1.MethodBoardPatch, d.handleBoardPatch)
	d.registerActiveBot(rpcv1.MethodBoardEdit, d.handleBoardEdit)
	d.registerActiveBot(rpcv1.MethodBoardUpdateMeta, d.handleBoardUpdateMeta)
	d.registerActiveBot(rpcv1.MethodBoardClaim, d.handleBoardClaim)
	d.registerActiveBot(rpcv1.MethodBoardUnpin, d.handleBoardUnpin)
}

func (d *Daemon) resolveOwnedBotHome(ctx context.Context, botID string, assertOwnership bool) (string, string, error) {
	meta, err := d.lookupBotMetadata(ctx, botID)
	if err != nil {
		return "", "", mapBotUIError(err)
	}
	if assertOwnership {
		if err := home.AssertBotOwnsHome(meta.Folder, meta.ID); err != nil {
			return "", "", mapBotUIError(err)
		}
	}
	return meta.ID, meta.Folder, nil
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
		errors.Is(err, home.ErrWarehouseTemplateNotFound),
		errors.Is(err, home.ErrCanvasNotFound),
		errors.Is(err, home.ErrBoardNotFound),
		errors.Is(err, control.ErrUIPromptNotFound),
		errors.Is(err, control.ErrSecretNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error(), Data: rawData}
	case errors.Is(err, home.ErrInvalidWidgetField),
		errors.Is(err, home.ErrInvalidWarehouseTemplate),
		errors.Is(err, home.ErrInvalidCanvasPatch),
		errors.Is(err, home.ErrInvalidFeedSpec),
		errors.Is(err, home.ErrCanvasNoUndo),
		errors.Is(err, openuilang.ErrEmptyPatch),
		errors.Is(err, openuilang.ErrMissingRoot),
		errors.Is(err, control.ErrInvalidSecretScope),
		errors.Is(err, botsservice.ErrInvalidArgument):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error(), Data: rawData}
	case errors.Is(err, home.ErrCrossSessionDeny),
		errors.Is(err, home.ErrBoardOwnerLocked):
		return &rpcv1.Error{Code: rpcv1.CodeCapabilityDenied, Message: err.Error(), Data: rawData}
	case errors.Is(err, home.ErrWidgetRevisionConflict),
		errors.Is(err, home.ErrCanvasRevisionConflict),
		errors.Is(err, home.ErrBoardRevisionConflict):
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

type warehouseGetResult struct {
	home.WarehouseTemplate
	StatementNames []string `json:"statement_names"`
}

type canvasGetResult struct {
	home.CanvasRecord
	StatementNames []string `json:"statement_names"`
}

type boardGetResult struct {
	home.BoardRecord
	StatementNames []string `json:"statement_names"`
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func (d *Daemon) surfaceDataDir() (string, error) {
	if dir := strings.TrimSpace(d.cfg.DataDir); dir != "" {
		return dir, nil
	}
	if strings.TrimSpace(d.dbPath) != "" {
		return filepath.Dir(d.dbPath), nil
	}
	return resolveDataDir("")
}

func resolveSurfaceBotID(explicit string) string {
	if id := strings.TrimSpace(explicit); id != "" {
		return id
	}
	return strings.TrimSpace(os.Getenv("NEOWARP_BOT_ID"))
}

func (d *Daemon) resolveOptionalBotHome(ctx context.Context, explicitBotID string) (string, string, error) {
	botID := resolveSurfaceBotID(explicitBotID)
	if botID == "" {
		return "", "", nil
	}
	return d.resolveOwnedBotHome(ctx, botID, false)
}

func (d *Daemon) resolveCanvasBotHome(
	ctx context.Context, explicitBotID, sessionID string, assertOwnership bool,
) (string, string, error) {
	botID := strings.TrimSpace(explicitBotID)
	if botID == "" && strings.TrimSpace(sessionID) != "" {
		if meta, ok := d.lookupBotForSessionReadOnly(ctx, strings.TrimSpace(sessionID)); ok {
			botID = meta.ID
		}
	}
	if botID == "" {
		botID = strings.TrimSpace(os.Getenv("NEOWARP_BOT_ID"))
	}
	if botID == "" {
		return "", "", invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.resolveOwnedBotHome(ctx, botID, assertOwnership)
}

func (d *Daemon) enqueueDesktopSync(method string, raw json.RawMessage) {
	if d.server == nil || !d.server.HasDesktop() || d.draining.Load() {
		return
	}
	rt := d.botUIRuntime()
	rt.syncMu.Lock()
	if method == rpcv1.MethodDesktopBoardSync {
		filtered := rt.syncPending[:0]
		for _, item := range rt.syncPending {
			if item.method != rpcv1.MethodDesktopBoardSync {
				filtered = append(filtered, item)
			}
		}
		rt.syncPending = filtered
	} else if len(rt.syncPending) >= maxDesktopSyncQueue {
		copy(rt.syncPending, rt.syncPending[1:])
		rt.syncPending = rt.syncPending[:len(rt.syncPending)-1]
	}
	rt.syncPending = append(rt.syncPending, desktopSyncMsg{method: method, raw: raw})
	startWorker := !rt.syncRunning
	if startWorker {
		rt.syncRunning = true
	}
	rt.syncMu.Unlock()
	if startWorker {
		go d.drainDesktopSync(rt)
	}
}

func (d *Daemon) drainDesktopSync(rt *botUIRuntime) {
	for {
		rt.syncMu.Lock()
		if len(rt.syncPending) == 0 {
			rt.syncRunning = false
			rt.syncMu.Unlock()
			return
		}
		msg := rt.syncPending[0]
		rt.syncPending[0] = desktopSyncMsg{}
		rt.syncPending = rt.syncPending[1:]
		rt.syncMu.Unlock()

		if d.draining.Load() || d.server == nil || !d.server.HasDesktop() {
			rt.syncMu.Lock()
			clear(rt.syncPending)
			rt.syncPending = nil
			rt.syncRunning = false
			rt.syncMu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), desktopSyncTimeout)
		_ = d.server.CallDesktop(ctx, msg.method, msg.raw, nil)
		cancel()
	}
}

func (d *Daemon) notifyDesktopCanvasSync(rec *home.CanvasRecord, deletedID, botID, sessionID string, open bool) {
	if d.server == nil || !d.server.HasDesktop() || d.draining.Load() {
		return
	}
	payload := map[string]any{"open": open}
	if rec != nil {
		payload["canvas"] = *rec
		if strings.TrimSpace(botID) == "" {
			botID = rec.BotID
		}
		if strings.TrimSpace(sessionID) == "" {
			sessionID = rec.SessionID
		}
	}
	if strings.TrimSpace(botID) != "" {
		payload["bot_id"] = strings.TrimSpace(botID)
	}
	if strings.TrimSpace(sessionID) != "" {
		payload["session_id"] = strings.TrimSpace(sessionID)
	}
	if strings.TrimSpace(deletedID) != "" {
		payload["deleted_id"] = strings.TrimSpace(deletedID)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	d.enqueueDesktopSync(rpcv1.MethodDesktopCanvasSync, json.RawMessage(raw))
}

func (d *Daemon) notifyDesktopBoardSync(boards []home.BoardRecord) {
	if d.server == nil || !d.server.HasDesktop() || d.draining.Load() {
		return
	}
	if boards == nil {
		boards = []home.BoardRecord{}
	}
	raw, err := json.Marshal(map[string]any{"boards": boards})
	if err != nil {
		return
	}
	d.enqueueDesktopSync(rpcv1.MethodDesktopBoardSync, json.RawMessage(raw))
}

func (d *Daemon) pushDesktopBoardSync() {
	if d.server == nil || !d.server.HasDesktop() || d.draining.Load() {
		return
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return
	}
	boards, err := home.LoadBoards(dataDir)
	if err != nil {
		return
	}
	d.notifyDesktopBoardSync(boards)
}

func (d *Daemon) handleWarehouseList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		Query string `json:"query,omitempty"`
		Tag   string `json:"tag,omitempty"`
		BotID string `json:"bot_id,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	_, botHome, err := d.resolveOptionalBotHome(ctx, params.BotID)
	if err != nil {
		return nil, err
	}
	list, err := home.ListWarehouse(dataDir, botHome, params.Query, params.Tag)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	if list == nil {
		list = []home.WarehouseSummary{}
	}
	return map[string]any{"templates": list}, nil
}

func (d *Daemon) handleWarehouseGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID    string `json:"id"`
		BotID string `json:"bot_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := strings.TrimSpace(params.ID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	_, botHome, err := d.resolveOptionalBotHome(ctx, params.BotID)
	if err != nil {
		return nil, err
	}
	tpl, names, err := home.GetWarehouseTemplate(dataDir, botHome, id)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return warehouseGetResult{WarehouseTemplate: tpl, StatementNames: nonNilStrings(names)}, nil
}

func (d *Daemon) handleWarehouseSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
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
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	fromCanvas := strings.TrimSpace(params.FromCanvasID)
	fromBoard := strings.TrimSpace(params.FromBoardID)
	if fromCanvas != "" && fromBoard != "" {
		return nil, invalidParamsErr(errors.New("specify either from_canvas_id or from_board_id, not both"))
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	source := params.OpenUISource
	name := strings.TrimSpace(params.Name)
	desc := strings.TrimSpace(params.Description)
	if fromCanvas != "" {
		_, botHome, err := d.resolveCanvasBotHome(ctx, params.BotID, params.SessionID, true)
		if err != nil {
			return nil, err
		}
		rec, _, err := home.GetCanvasForSession(botHome, params.SessionID, fromCanvas)
		if err != nil {
			return nil, mapBotUIError(err)
		}
		if strings.TrimSpace(source) == "" {
			source = rec.OpenUISource
		}
		if name == "" {
			name = rec.Title
		}
		if desc == "" {
			desc = rec.Subtitle
		}
	} else if fromBoard != "" {
		rec, _, err := home.GetBoard(dataDir, fromBoard)
		if err != nil {
			return nil, mapBotUIError(err)
		}
		if strings.TrimSpace(source) == "" {
			source = rec.OpenUISource
		}
		if name == "" {
			name = rec.Title
		}
		if desc == "" {
			desc = rec.Subtitle
		}
	}
	saved, err := home.SaveWarehouseTemplate(dataDir, home.WarehouseTemplate{
		ID:              params.ID,
		Name:            name,
		Description:     desc,
		Tags:            params.Tags,
		DataDescription: params.DataDescription,
		OpenUISource:    source,
	})
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return saved, nil
}

func (d *Daemon) handleWarehouseDelete(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := strings.TrimSpace(params.ID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	ok, err := home.DeleteWarehouseTemplate(dataDir, id)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return map[string]any{"ok": ok, "id": id}, nil
}

func (d *Daemon) handleCanvasList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID     string `json:"bot_id,omitempty"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	_, folder, err := d.resolveCanvasBotHome(ctx, params.BotID, params.SessionID, false)
	if err != nil {
		return nil, err
	}
	list, err := home.ListCanvasesForSession(folder, params.SessionID)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	if list == nil {
		list = []home.CanvasSummary{}
	}
	return map[string]any{"canvases": list}, nil
}

func (d *Daemon) handleCanvasGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID        string `json:"id"`
		BotID     string `json:"bot_id,omitempty"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := strings.TrimSpace(params.ID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	_, folder, err := d.resolveCanvasBotHome(ctx, params.BotID, params.SessionID, false)
	if err != nil {
		return nil, err
	}
	rec, names, err := home.GetCanvasForSession(folder, params.SessionID, id)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return canvasGetResult{CanvasRecord: rec, StatementNames: nonNilStrings(names)}, nil
}

func (d *Daemon) handleCanvasCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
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
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	botID, folder, err := d.resolveCanvasBotHome(ctx, params.BotID, params.SessionID, true)
	if err != nil {
		return nil, err
	}
	source := params.OpenUISource
	title := strings.TrimSpace(params.Title)
	subtitle := strings.TrimSpace(params.Subtitle)
	tplID := strings.TrimSpace(params.TemplateID)
	if fromTpl := strings.TrimSpace(params.FromWarehouse); fromTpl != "" {
		dataDir, err := d.surfaceDataDir()
		if err != nil {
			return nil, mapBotUIError(err)
		}
		tpl, _, err := home.GetWarehouseTemplate(dataDir, folder, fromTpl)
		if err != nil {
			return nil, mapBotUIError(err)
		}
		if strings.TrimSpace(source) == "" {
			source = tpl.OpenUISource
		}
		if title == "" {
			title = tpl.Name
		}
		if subtitle == "" {
			subtitle = tpl.Description
		}
		tplID = tpl.ID
	}
	saved, err := home.CreateCanvas(folder, home.CanvasRecord{
		ID:           params.ID,
		BotID:        botID,
		SessionID:    strings.TrimSpace(params.SessionID),
		Title:        title,
		Subtitle:     subtitle,
		TemplateID:   tplID,
		BoardID:      strings.TrimSpace(params.BoardID),
		OpenUISource: source,
		State:        params.State,
	}, params.Patch)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	openPanel := params.Open == nil || *params.Open
	d.notifyDesktopCanvasSync(&saved, "", botID, saved.SessionID, openPanel)
	return canvasGetResult{
		CanvasRecord:   saved,
		StatementNames: nonNilStrings(openuilang.StatementNames(saved.OpenUISource)),
	}, nil
}

func (d *Daemon) handleCanvasPatch(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID          string `json:"id"`
		BotID       string `json:"bot_id,omitempty"`
		SessionID   string `json:"session_id,omitempty"`
		Patch       string `json:"patch"`
		Title       string `json:"title,omitempty"`
		ExpectedRev int64  `json:"expected_rev,omitempty"`
		Open        *bool  `json:"open,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := strings.TrimSpace(params.ID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	botID, folder, err := d.resolveCanvasBotHome(ctx, params.BotID, params.SessionID, true)
	if err != nil {
		return nil, err
	}
	updated, err := home.PatchCanvasForSession(folder, params.SessionID, id, params.Patch, params.Title, params.ExpectedRev)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	openPanel := params.Open == nil || *params.Open
	d.notifyDesktopCanvasSync(&updated, "", botID, firstNonEmptyStr(updated.SessionID, params.SessionID), openPanel)
	return canvasGetResult{
		CanvasRecord:   updated,
		StatementNames: nonNilStrings(openuilang.StatementNames(updated.OpenUISource)),
	}, nil
}

func (d *Daemon) handleCanvasUndo(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID        string `json:"id"`
		BotID     string `json:"bot_id,omitempty"`
		SessionID string `json:"session_id,omitempty"`
		Open      *bool  `json:"open,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := strings.TrimSpace(params.ID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	botID, folder, err := d.resolveCanvasBotHome(ctx, params.BotID, params.SessionID, true)
	if err != nil {
		return nil, err
	}
	updated, err := home.UndoCanvasForSession(folder, params.SessionID, id)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	openPanel := params.Open == nil || *params.Open
	d.notifyDesktopCanvasSync(&updated, "", botID, firstNonEmptyStr(updated.SessionID, params.SessionID), openPanel)
	return canvasGetResult{
		CanvasRecord:   updated,
		StatementNames: nonNilStrings(openuilang.StatementNames(updated.OpenUISource)),
	}, nil
}

func (d *Daemon) handleCanvasDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID        string `json:"id"`
		BotID     string `json:"bot_id,omitempty"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := strings.TrimSpace(params.ID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	botID, folder, err := d.resolveCanvasBotHome(ctx, params.BotID, params.SessionID, true)
	if err != nil {
		return nil, err
	}
	prevCanvas, _, prevErr := home.GetCanvasForSession(folder, params.SessionID, id)
	ok, err := home.DeleteCanvasForSession(folder, params.SessionID, id)
	if err != nil {
		if errors.Is(err, home.ErrCanvasNotFound) {
			return map[string]any{"ok": false, "id": id}, nil
		}
		return nil, mapBotUIError(err)
	}
	if ok {
		deletedID := id
		sessionID := params.SessionID
		if prevErr == nil {
			d.onCanvasDeletedFeeds(prevCanvas, params.SessionID)
			deletedID = firstNonEmptyStr(prevCanvas.ID, id)
			sessionID = firstNonEmptyStr(prevCanvas.SessionID, params.SessionID)
		}
		d.notifyDesktopCanvasSync(nil, deletedID, botID, sessionID, false)
	}
	return map[string]any{"ok": ok, "id": id}, nil
}

func (d *Daemon) handleBoardList(_ context.Context, raw json.RawMessage) (any, error) {
	var unused map[string]any
	if err := decodeOptionalParams(raw, &unused); err != nil {
		return nil, err
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	list, err := home.LoadBoards(dataDir)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	if list == nil {
		list = []home.BoardRecord{}
	}
	return map[string]any{"boards": list}, nil
}

func (d *Daemon) handleBoardGet(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID      string `json:"id,omitempty"`
		BoardID string `json:"board_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := firstNonEmptyStr(params.ID, params.BoardID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	rec, names, err := home.GetBoard(dataDir, id)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	return boardGetResult{BoardRecord: rec, StatementNames: nonNilStrings(names)}, nil
}

func (d *Daemon) handleBoardPin(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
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
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	canvasID := firstNonEmptyStr(params.CanvasID, params.SourceCanvasID)
	fromWarehouse := strings.TrimSpace(params.FromWarehouse)
	if canvasID != "" && fromWarehouse != "" {
		return nil, invalidParamsErr(errors.New("specify either canvas_id or from_warehouse, not both"))
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	boardID := firstNonEmptyStr(params.ID, params.BoardID)
	botID := strings.TrimSpace(params.BotID)
	source := params.OpenUISource
	title := strings.TrimSpace(params.Title)
	subtitle := strings.TrimSpace(params.Subtitle)
	tplID := strings.TrimSpace(params.TemplateID)
	state := params.State
	canvasFolder := ""
	var srcCanvasRec home.CanvasRecord
	hasSrcCanvas := false

	if canvasID != "" {
		resolvedBot, folder, err := d.resolveCanvasBotHome(ctx, botID, params.SessionID, true)
		if err != nil {
			return nil, err
		}
		botID = resolvedBot
		canvasFolder = folder
		rec, _, err := home.GetCanvasForSession(folder, params.SessionID, canvasID)
		if err != nil {
			return nil, mapBotUIError(err)
		}
		canvasID = rec.ID
		srcCanvasRec = rec
		hasSrcCanvas = true
		if strings.TrimSpace(source) == "" {
			source = rec.OpenUISource
		}
		if title == "" {
			title = rec.Title
		}
		if subtitle == "" {
			subtitle = rec.Subtitle
		}
		if tplID == "" {
			tplID = rec.TemplateID
		}
		if state == nil {
			state = rec.State
		}
		if boardID == "" && strings.TrimSpace(rec.BoardID) != "" {
			boardID = strings.TrimSpace(rec.BoardID)
		}
	} else if fromWarehouse != "" {
		resolvedBot, botHome, err := d.resolveOptionalBotHome(ctx, botID)
		if err != nil {
			return nil, err
		}
		botID = resolvedBot
		tpl, _, err := home.GetWarehouseTemplate(dataDir, botHome, fromWarehouse)
		if err != nil {
			return nil, mapBotUIError(err)
		}
		if strings.TrimSpace(source) == "" {
			source = tpl.OpenUISource
		}
		if title == "" {
			title = tpl.Name
		}
		if subtitle == "" {
			subtitle = tpl.Description
		}
		tplID = tpl.ID
	} else {
		botID = resolveSurfaceBotID(botID)
	}

	if strings.TrimSpace(params.Patch) != "" {
		merged, _, err := openuilang.MergePatchChecked(source, params.Patch)
		if err != nil {
			return nil, mapBotUIError(fmt.Errorf("%w: %v", home.ErrInvalidCanvasPatch, err))
		}
		source = merged
	}
	var collapsed bool
	var order int
	var prevFeeds []home.FeedSpec
	var existingOwnerSessionID string
	callerSessionID := strings.TrimSpace(params.SessionID)
	d.feedBundleMu.Lock()
	if boardID != "" {
		if existing, _, gerr := home.GetBoard(dataDir, boardID); gerr == nil {
			if err := d.assertBoardMutationAllowed(ctx, existing, callerSessionID); err != nil {
				d.feedBundleMu.Unlock()
				return nil, mapBotUIError(err)
			}
			existingOwnerSessionID = strings.TrimSpace(existing.OwnerSessionID)
			prevFeeds = existing.Feeds
			if params.Collapsed == nil {
				collapsed = existing.Collapsed
			}
			if params.Order == nil {
				order = existing.Order
			}
		}
	}
	boardOwnerSessionID := firstNonEmptyStr(callerSessionID, existingOwnerSessionID)
	if params.Collapsed != nil {
		collapsed = *params.Collapsed
	}
	if params.Order != nil {
		order = *params.Order
	}
	var boardFeeds []home.FeedSpec
	if hasSrcCanvas {
		if len(srcCanvasRec.Feeds) > 0 || len(srcCanvasRec.ConsumedFeeds) > 0 {
			if boardID == "" {
				boardID = generateBoardID()
			}
			sup, serr := d.requireFeedSupervisor()
			if serr != nil {
				d.feedBundleMu.Unlock()
				return nil, serr
			}
			rewritten, clonedFeeds, ferr := d.cloneFeedsForBoardPin(
				sup, dataDir, botID, canvasFolder, boardID, boardOwnerSessionID, srcCanvasRec, source,
			)
			if ferr != nil {
				d.gcUnreferencedFeedBundlesLocked(dataDir)
				d.feedBundleMu.Unlock()
				return nil, mapFeedError(ferr)
			}
			source = rewritten
			boardFeeds = clonedFeeds
		} else {
			boardFeeds = []home.FeedSpec{}
		}
	}
	saved, err := home.PinBoard(dataDir, home.BoardRecord{
		ID:             boardID,
		Title:          title,
		Subtitle:       subtitle,
		BotID:          botID,
		OwnerSessionID: callerSessionID,
		SourceCanvasID: canvasID,
		TemplateID:     tplID,
		OpenUISource:   source,
		State:          state,
		Feeds:          boardFeeds,
		Collapsed:      collapsed,
		Order:          order,
	})
	if err != nil {
		if len(boardFeeds) > 0 {
			d.gcUnreferencedFeedBundlesLocked(dataDir)
		}
		d.feedBundleMu.Unlock()
		return nil, mapBotUIError(err)
	}
	d.syncBoardFeedsAfterPinLocked(saved, prevFeeds, dataDir)
	d.feedBundleMu.Unlock()
	if canvasID != "" && canvasFolder != "" {
		_ = home.SetCanvasBoardID(canvasFolder, canvasID, saved.ID)
	}
	d.syncEdgeBoardFeeds(ctx, "")
	d.pushDesktopBoardSync()
	return boardGetResult{
		BoardRecord:    saved,
		StatementNames: nonNilStrings(openuilang.StatementNames(saved.OpenUISource)),
	}, nil
}

func (d *Daemon) handleBoardPatch(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID          string `json:"id,omitempty"`
		BoardID     string `json:"board_id,omitempty"`
		SessionID   string `json:"session_id,omitempty"`
		Patch       string `json:"patch"`
		Title       string `json:"title,omitempty"`
		ExpectedRev int64  `json:"expected_rev,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := firstNonEmptyStr(params.ID, params.BoardID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	callerSessionID := strings.TrimSpace(params.SessionID)
	if existing, _, gerr := home.GetBoard(dataDir, id); gerr == nil {
		if err := d.assertBoardMutationAllowed(ctx, existing, callerSessionID); err != nil {
			return nil, mapBotUIError(err)
		}
		if callerSessionID != "" && params.ExpectedRev <= 0 {
			return nil, invalidParamsErr(errors.New("expected_rev > 0 is required for session board patches"))
		}
	}
	updated, err := home.PatchBoard(dataDir, id, params.Patch, params.Title, params.ExpectedRev)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	d.pushDesktopBoardSync()
	return boardGetResult{
		BoardRecord:    updated,
		StatementNames: nonNilStrings(openuilang.StatementNames(updated.OpenUISource)),
	}, nil
}

func (d *Daemon) handleBoardClaim(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID        string `json:"id,omitempty"`
		BoardID   string `json:"board_id,omitempty"`
		SessionID string `json:"session_id,omitempty"`
		Force     bool   `json:"force,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := firstNonEmptyStr(params.ID, params.BoardID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	d.feedBundleMu.Lock()
	existing, _, err := home.GetBoard(dataDir, id)
	if err != nil {
		d.feedBundleMu.Unlock()
		return nil, mapBotUIError(err)
	}
	newOwner := strings.TrimSpace(params.SessionID)
	if !params.Force && strings.TrimSpace(existing.OwnerSessionID) != "" &&
		strings.TrimSpace(existing.OwnerSessionID) != newOwner &&
		d.isBotSessionActive(ctx, existing.OwnerSessionID) {
		d.feedBundleMu.Unlock()
		return nil, mapBotUIError(fmt.Errorf(
			"%w: board %q is still owned by active session %q",
			home.ErrBoardOwnerLocked, id, existing.OwnerSessionID,
		))
	}
	updated, err := home.ClaimBoard(dataDir, id, newOwner)
	if err != nil {
		d.feedBundleMu.Unlock()
		return nil, mapBotUIError(err)
	}
	d.syncBoardFeedsAfterClaimLocked(updated)
	d.feedBundleMu.Unlock()
	d.pushDesktopBoardSync()
	return boardGetResult{
		BoardRecord:    updated,
		StatementNames: nonNilStrings(openuilang.StatementNames(updated.OpenUISource)),
	}, nil
}

func (d *Daemon) assertBoardMutationAllowed(ctx context.Context, board home.BoardRecord, callerSessionID string) error {
	caller := strings.TrimSpace(callerSessionID)
	owner := strings.TrimSpace(board.OwnerSessionID)
	if caller == "" || owner == "" || caller == owner {
		return nil
	}
	if d.isBotSessionActive(ctx, owner) {
		return fmt.Errorf(
			"%w: board %q is owned by session %q; clone into a new board or edit in the owner session",
			home.ErrBoardOwnerLocked, board.ID, owner,
		)
	}
	return fmt.Errorf(
		"%w: board %q was owned by deleted session %q; human claim is required before session %q can edit",
		home.ErrBoardOwnerLocked, board.ID, owner, caller,
	)
}

func (d *Daemon) isBotSessionActive(ctx context.Context, sessionID string) bool {
	clean := strings.TrimSpace(sessionID)
	if clean == "" {
		return false
	}
	db, err := d.readOnlyDB(ctx)
	if err != nil || db == nil {
		return true
	}
	var count int
	err = db.QueryRowContext(
		ctx,
		`SELECT COUNT(1) FROM bot_sessions bs
		 JOIN chat_sessions cs ON cs.id = bs.chat_session_id
		 WHERE bs.chat_session_id = ? AND cs.closed_at IS NULL`,
		clean,
	).Scan(&count)
	if err != nil {
		return true
	}
	return count > 0
}

func (d *Daemon) handleBoardEdit(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID          string `json:"id,omitempty"`
		BoardID     string `json:"board_id,omitempty"`
		FieldKey    string `json:"field_key"`
		Value       any    `json:"value"`
		ExpectedRev int64  `json:"expected_rev"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := firstNonEmptyStr(params.ID, params.BoardID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	updated, err := home.ApplyBoardEdit(dataDir, id, params.FieldKey, params.Value, params.ExpectedRev)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	d.pushDesktopBoardSync()
	return updated, nil
}

func (d *Daemon) handleBoardUpdateMeta(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID        string  `json:"id,omitempty"`
		BoardID   string  `json:"board_id,omitempty"`
		Title     *string `json:"title,omitempty"`
		Collapsed *bool   `json:"collapsed,omitempty"`
		Order     *int    `json:"order,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := firstNonEmptyStr(params.ID, params.BoardID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	updated, err := home.UpdateBoardMeta(dataDir, id, params.Title, params.Collapsed, params.Order)
	if err != nil {
		return nil, mapBotUIError(err)
	}
	d.pushDesktopBoardSync()
	return updated, nil
}

func (d *Daemon) handleBoardUnpin(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID        string `json:"id,omitempty"`
		BoardID   string `json:"board_id,omitempty"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	id := firstNonEmptyStr(params.ID, params.BoardID)
	if id == "" {
		return nil, invalidParamsErr(errors.New("id is required"))
	}
	dataDir, err := d.surfaceDataDir()
	if err != nil {
		return nil, mapBotUIError(err)
	}
	d.feedBundleMu.Lock()
	prevBoard, _, prevErr := home.GetBoard(dataDir, id)
	if prevErr == nil {
		if err := d.assertBoardMutationAllowed(ctx, prevBoard, params.SessionID); err != nil {
			d.feedBundleMu.Unlock()
			return nil, mapBotUIError(err)
		}
	}
	ok, err := home.UnpinBoard(dataDir, id)
	if err != nil {
		d.feedBundleMu.Unlock()
		return nil, mapBotUIError(err)
	}
	if ok {
		d.onBoardUnpinnedFeedsLocked(id, prevBoard.Feeds, dataDir)
	}
	d.feedBundleMu.Unlock()
	if ok {
		if prevErr == nil {
			srcCanvas := strings.TrimSpace(prevBoard.SourceCanvasID)
			botID := strings.TrimSpace(prevBoard.BotID)
			if srcCanvas != "" && botID != "" {
				if _, folder, rerr := d.resolveOwnedBotHome(ctx, botID, true); rerr == nil && folder != "" {
					if cur, _, cerr := home.GetCanvas(folder, srcCanvas); cerr == nil &&
						strings.TrimSpace(cur.BoardID) == id {
						_ = home.SetCanvasBoardID(folder, srcCanvas, "")
					}
				}
			}
		}
		d.syncEdgeBoardFeeds(ctx, id)
		d.pushDesktopBoardSync()
	}
	return map[string]any{"ok": ok, "id": id}, nil
}

func (d *Daemon) syncEdgeBoardFeeds(ctx context.Context, removedBoardID string) {
	cfg := d.resolveEdgeConfig()
	if !cfg.Enabled || !cfg.HasEndpoint {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if strings.TrimSpace(removedBoardID) != "" {
		_ = d.callExternalIPC(sctx, cfg.Endpoint, rpcv1.MethodEdgeFeedRemoveBoard, map[string]any{
			"board_id": strings.TrimSpace(removedBoardID),
		}, nil)
	}
	_ = d.callExternalIPC(sctx, cfg.Endpoint, rpcv1.MethodEdgeFeedSyncBoards, nil, nil)
}

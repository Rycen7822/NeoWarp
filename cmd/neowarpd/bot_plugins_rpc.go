package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/botplugins"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/protocol/botpluginv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func (d *Daemon) ensureBotPluginsHost() *botplugins.Host {
	d.botPluginsMu.Lock()
	defer d.botPluginsMu.Unlock()
	if d.botPlugins == nil {
		d.botPlugins = botplugins.NewHost(d.cfg.DataDir)
		_, _ = d.botPlugins.Reload()
	}
	return d.botPlugins
}

func (d *Daemon) reloadBotPluginManifests(_ string) (string, int, error) {
	h := d.ensureBotPluginsHost()
	n, err := h.Reload()
	return "bot-plugins", n, err
}

func (d *Daemon) loadBotPluginConfigs(ctx context.Context) map[string]config.BotPluginConfig {
	fs, err := config.NewFileStore(d.cfg.DataDir)
	if err != nil {
		return nil
	}
	s, err := fs.Load(ctx)
	if err != nil {
		return nil
	}
	return config.NormalizeBotPlugins(s.BotPlugins)
}

func (d *Daemon) resolveEnabledBotPluginMCPServers(
	ctx context.Context,
	botID, botName, sessionID string,
) []adapters.MCPServerSpec {
	if d == nil || d.botsSuspended.Load() {
		return nil
	}
	cfgs := d.loadBotPluginConfigs(ctx)
	if len(cfgs) == 0 {
		return nil
	}
	h := d.ensureBotPluginsHost()
	_, _ = h.Reload()
	return h.ResolveMCPServers(cfgs, botplugins.CallerContext{
		BotID:     botID,
		BotName:   botName,
		SessionID: sessionID,
	})
}

func (d *Daemon) resolveEnabledBotPluginSkillDirs(ctx context.Context) []string {
	if d == nil || d.botsSuspended.Load() {
		return nil
	}
	cfgs := d.loadBotPluginConfigs(ctx)
	if len(cfgs) == 0 {
		return nil
	}
	h := d.ensureBotPluginsHost()
	_, _ = h.Reload()
	return h.ResolveSkillDirs(cfgs)
}

func (d *Daemon) hasPersistedBots(ctx context.Context) bool {
	if d == nil || d.db == nil {
		return false
	}
	rdb, err := d.db.ReaderDB()
	if err != nil || rdb == nil {
		return false
	}
	var one int
	return rdb.QueryRowContext(ctx, `SELECT 1 FROM bots LIMIT 1`).Scan(&one) == nil && one == 1
}

func (d *Daemon) syncAllBotSkills(ctx context.Context) {
	if d == nil || d.draining.Load() || d.botsSuspended.Load() || d.cfg.Role == RoleTools {
		return
	}
	d.svcMu.Lock()
	svc := d.botsSvc
	d.svcMu.Unlock()
	if svc == nil {
		if !d.hasPersistedBots(ctx) {
			return
		}
		var err error
		svc, err = d.ensureBotsService(ctx)
		if err != nil || svc == nil {
			return
		}
	}
	svc.SyncAllSkills(ctx)
}

func (d *Daemon) reconcileBotPluginsOnStartup(ctx context.Context) {
	if d == nil || d.draining.Load() || d.cfg.Role == RoleTools {
		return
	}
	cfgs := d.loadBotPluginConfigs(ctx)
	if len(cfgs) == 0 {
		return
	}
	h := d.ensureBotPluginsHost()
	_, _ = h.Reload()
	hasSkillPlugin := false
	for _, m := range h.Manifests() {
		cfg := cfgs[m.ID]
		if !cfg.Enabled || d.draining.Load() {
			continue
		}
		if m.SkillDir != "" {
			hasSkillPlugin = true
		}
		st, err := h.Status(ctx, m, cfg)
		if err == nil && strings.EqualFold(strings.TrimSpace(st.State), "drifted") {
			if _, aerr := h.Apply(ctx, m, cfg, true); aerr != nil && d.logger != nil {
				d.logger.Warn("bot-plugin startup reconcile failed", "plugin", m.ID, "err", aerr)
			}
		}
	}
	if hasSkillPlugin && !d.draining.Load() {
		d.syncAllBotSkills(ctx)
	}
}

func buildBotPluginSummary(
	m botpluginv1.Manifest,
	cfg config.BotPluginConfig,
	st botpluginv1.StatusResult,
) rpcv1.BotPluginSummary {
	return rpcv1.BotPluginSummary{
		ID:           m.ID,
		DisplayName:  m.DisplayName,
		Description:  m.Description,
		Enabled:      cfg.Enabled,
		State:        st.State,
		Message:      st.Message,
		Error:        st.Error,
		Items:        st.Items,
		ConfigSchema: m.ConfigSchema,
		Settings:     maps.Clone(cfg.Settings),
	}
}

func (d *Daemon) handleBotPluginList(ctx context.Context, _ json.RawMessage) (any, error) {
	h := d.ensureBotPluginsHost()
	_, _ = h.Reload()
	cfgs := d.loadBotPluginConfigs(ctx)
	manifests := h.Manifests()
	out := make([]rpcv1.BotPluginSummary, 0, len(manifests))
	for _, m := range manifests {
		cfg := cfgs[m.ID]
		st, _ := h.Status(ctx, m, cfg)
		out = append(out, buildBotPluginSummary(m, cfg, st))
	}
	return rpcv1.BotPluginListResult{
		BotsEnabled: !d.botsSuspended.Load(),
		Plugins:     out,
	}, nil
}

func (d *Daemon) handleBotPluginStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotPluginStatusParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	id := strings.ToLower(strings.TrimSpace(params.PluginID))
	if id == "" {
		return nil, invalidParamsErr(errors.New("plugin_id is required"))
	}
	h := d.ensureBotPluginsHost()
	_, _ = h.Reload()
	m, ok := h.Get(id)
	if !ok {
		return nil, invalidParamsErr(fmt.Errorf("bot plugin %q not found", id))
	}
	cfg := d.loadBotPluginConfigs(ctx)[m.ID]
	st, _ := h.Status(ctx, m, cfg)
	return buildBotPluginSummary(m, cfg, st), nil
}

func (d *Daemon) handleBotPluginApply(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotPluginApplyParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	if d.draining.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	id := strings.ToLower(strings.TrimSpace(params.PluginID))
	if id == "" {
		return nil, invalidParamsErr(errors.New("plugin_id is required"))
	}
	h := d.ensureBotPluginsHost()
	_, _ = h.Reload()
	m, ok := h.Get(id)
	if !ok {
		return nil, invalidParamsErr(fmt.Errorf("bot plugin %q not found", id))
	}

	d.botPluginsApplyMu.Lock()
	defer d.botPluginsApplyMu.Unlock()

	fs, err := config.NewFileStore(d.cfg.DataDir)
	if err != nil {
		return nil, err
	}
	settings, lerr := fs.Load(ctx)
	if lerr != nil && !errors.Is(lerr, os.ErrNotExist) {
		if errors.Is(lerr, config.ErrCorruptFile) {
			return nil, invalidParamsErr(lerr)
		}
		return nil, lerr
	}

	curMap := config.NormalizeBotPlugins(settings.BotPlugins)
	if curMap == nil {
		curMap = make(map[string]config.BotPluginConfig)
	}
	next := curMap[m.ID].Clone()
	if params.Enabled != nil {
		next.Enabled = *params.Enabled
	}
	if len(params.Settings) > 0 {
		if next.Settings == nil {
			next.Settings = make(map[string]any, len(params.Settings))
		}
		for k, v := range params.Settings {
			if tk := strings.TrimSpace(k); tk != "" {
				next.Settings[tk] = v
			}
		}
	}
	next = next.Normalized()

	applyRes, _ := h.Apply(ctx, m, next, params.Reinstall)
	next.Enabled = applyRes.Enabled
	curMap[m.ID] = next
	settings.BotPlugins = config.NormalizeBotPlugins(curMap)
	if serr := fs.Save(ctx, settings); serr != nil {
		return nil, serr
	}
	d.syncAllBotSkills(ctx)

	st := botpluginv1.StatusResult{
		State:   applyRes.State,
		Message: applyRes.Message,
		Error:   applyRes.Error,
		Items:   applyRes.Items,
	}
	return rpcv1.BotPluginApplyResult{
		OK:     applyRes.OK,
		Plugin: buildBotPluginSummary(m, next, st),
	}, nil
}

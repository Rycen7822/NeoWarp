package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/botplugins"
	"github.com/Rycen7822/NeoWarp/core/bots/relay"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/factoryhost"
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
	return config.NormalizeBotPlugins(d.loadSettingsForDaemon(ctx).BotPlugins)
}

func isAntigravityProvider(provider string) bool {
	p := strings.TrimSpace(provider)
	return strings.EqualFold(p, "agy") || strings.EqualFold(p, "antigravity")
}

func (d *Daemon) ensureBotPluginBridge() *botplugins.StdioHTTPBridge {
	h := d.ensureBotPluginsHost()
	d.botPluginsMu.Lock()
	defer d.botPluginsMu.Unlock()
	if d.botPluginBridge == nil {
		d.botPluginBridge = botplugins.NewStdioHTTPBridge(h, d.loadBotPluginConfigs)
	}
	return d.botPluginBridge
}

func (d *Daemon) closeBotPluginBridge() {
	d.botPluginsMu.Lock()
	bridge := d.botPluginBridge
	d.botPluginBridge = nil
	d.botPluginsMu.Unlock()
	if bridge != nil {
		bridge.Close()
	}
	d.closeFactoryBotMCPBridge()
}

func (d *Daemon) invalidateBotPluginBridge(pluginID string) {
	d.botPluginsMu.Lock()
	bridge := d.botPluginBridge
	d.botPluginsMu.Unlock()
	if bridge != nil {
		bridge.InvalidatePlugin(pluginID)
	}
}

func (d *Daemon) markBotSessionsMCPDirty(botID string) {
	if d == nil {
		return
	}
	d.svcMu.Lock()
	chatSvc := d.chatSvc
	d.svcMu.Unlock()
	if chatSvc != nil {
		chatSvc.MarkBotSessionsMCPDirty(botID)
	}
}

func (d *Daemon) resolveEnabledBotPluginMCPServers(
	ctx context.Context,
	botID, botName, sessionID, provider string,
) []adapters.MCPServerSpec {
	if d == nil || d.botsSuspended.Load() {
		return nil
	}
	var out []adapters.MCPServerSpec
	cfgs := d.loadBotPluginConfigs(ctx)
	var enabled []botpluginv1.Manifest
	var h *botplugins.Host
	if len(cfgs) > 0 {
		h = d.ensureBotPluginsHost()
		_, _ = h.Reload()
		for _, m := range h.Manifests() {
			if m.MCP == nil || !cfgs[m.ID].Enabled {
				continue
			}
			if cmdPath, err := botplugins.ResolvePluginPath(d.cfg.DataDir, m.Command); err == nil {
				if info, serr := os.Stat(cmdPath); serr == nil && !info.IsDir() {
					enabled = append(enabled, m)
				}
			}
		}
	}

	factorySpec, hasFactoryMCP := d.resolveFactoryBotMCPSpec(ctx, botID, botName, sessionID)
	if len(enabled) == 0 && !hasFactoryMCP {
		return nil
	}

	if botSvc, err := d.ensureBotsService(ctx); err == nil && botSvc != nil {
		if hasFactoryMCP {
			botSvc.Relay().SetProcessHandler(d.serveBotOrFactoryProcessHTTP)
		}
		owner := "bot-plugin:" + strings.TrimSpace(botID)
		if owner == "bot-plugin:" {
			owner = "bot-plugin:global"
		}
		if grant, gerr := botSvc.GrantRelay(owner, relay.RelayFolders{Host: d.cfg.DataDir}, relay.GrantOptions{}); gerr == nil &&
			grant.Origin != "" && grant.Token != "" {
			isAgy := isAntigravityProvider(provider)
			buildHeaders := func() map[string]string {
				headers := map[string]string{
					"Authorization": "Bearer " + grant.Token,
				}
				if bid := strings.TrimSpace(botID); bid != "" {
					headers[botplugins.HeaderBotID] = bid
				}
				if bname := strings.TrimSpace(botName); bname != "" {
					headers[botplugins.HeaderBotName] = bname
				}
				if sid := strings.TrimSpace(sessionID); sid != "" {
					headers[botplugins.HeaderSessionID] = sid
				}
				return headers
			}
			for _, m := range enabled {
				out = append(out, adapters.MCPServerSpec{
					Name:    m.MCP.Name,
					URL:     relay.RelayProcessURL(grant.Origin, botplugins.ProcessIDForPlugin(m.ID), isAgy),
					Headers: buildHeaders(),
				})
			}
			if hasFactoryMCP {
				out = append(out, adapters.MCPServerSpec{
					Name:    factorySpec.Name,
					URL:     relay.RelayProcessURL(grant.Origin, factoryhost.BotMCPProcessID, isAgy),
					Headers: buildHeaders(),
				})
			}
			return out
		}
	}

	if h != nil && len(enabled) > 0 {
		out = append(out, h.ResolveMCPServers(cfgs, botplugins.CallerContext{
			BotID:     botID,
			BotName:   botName,
			SessionID: sessionID,
		})...)
	}
	if hasFactoryMCP {
		out = append(out, factorySpec)
	}
	return out
}

func (d *Daemon) resolveEnabledBotPluginSkillDirs(ctx context.Context) []string {
	if d == nil || d.botsSuspended.Load() {
		return nil
	}
	var out []string
	cfgs := d.loadBotPluginConfigs(ctx)
	if len(cfgs) > 0 {
		h := d.ensureBotPluginsHost()
		_, _ = h.Reload()
		out = append(out, h.ResolveSkillDirs(cfgs)...)
	}
	out = append(out, d.resolveFactoryBotSkillDirs(ctx)...)
	return out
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

func (d *Daemon) hasPersistedRelayGrants() bool {
	if d == nil || strings.TrimSpace(d.cfg.DataDir) == "" {
		return false
	}
	p := filepath.Join(d.cfg.DataDir, "run", "bot-relay-grants.json")
	info, err := os.Stat(p)
	return err == nil && !info.IsDir() && info.Size() > 24
}

func (d *Daemon) reconcileBotPluginsOnStartup(ctx context.Context) {
	if d == nil || d.draining.Load() || d.cfg.Role == RoleTools {
		return
	}
	hasRelayGrants := d.hasPersistedRelayGrants()
	cfgs := d.loadBotPluginConfigs(ctx)
	hasSkillPlugin := false
	hasMCPPlugin := false
	if len(cfgs) > 0 {
		h := d.ensureBotPluginsHost()
		_, _ = h.Reload()
		for _, m := range h.Manifests() {
			cfg := cfgs[m.ID]
			if !cfg.Enabled || d.draining.Load() {
				continue
			}
			if m.SkillDir != "" {
				hasSkillPlugin = true
			}
			if m.MCP != nil {
				hasMCPPlugin = true
			}
			st, err := h.Status(ctx, m, cfg)
			if err == nil && strings.EqualFold(strings.TrimSpace(st.State), "drifted") {
				if _, aerr := h.Apply(ctx, m, cfg, true); aerr != nil && d.logger != nil {
					d.logger.Warn("bot-plugin startup reconcile failed", "plugin", m.ID, "err", aerr)
				}
			}
		}
	}
	factoryOpts := d.factoryBotSupervisorOptions(ctx)
	if factoryOpts.FactoryEnabled {
		if len(d.resolveFactoryBotSkillDirs(ctx)) > 0 {
			hasSkillPlugin = true
		}
		if _, ok := d.resolveFactoryBotMCPSpec(ctx, "startup-probe", "", ""); ok {
			hasMCPPlugin = true
		}
	}
	if hasSkillPlugin && !d.draining.Load() {
		d.syncAllBotSkills(ctx)
	}
	if (hasMCPPlugin || hasRelayGrants) && !d.draining.Load() && !d.botsSuspended.Load() {
		if svc, err := d.ensureBotsService(ctx); err == nil && svc != nil {
			if factoryOpts.FactoryEnabled {
				svc.Relay().SetProcessHandler(d.serveBotOrFactoryProcessHTTP)
			}
			if hasMCPPlugin || svc.Relay().HasActiveGrants() {
				if localOrigin, lerr := svc.Relay().EnsureListening(); lerr == nil && localOrigin != "" {
					_ = d.resolveBotToolsRelayOrigin(ctx, localOrigin)
				}
			}
		}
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

func (d *Daemon) resolveBotPluginManifest(rawID string) (*botplugins.Host, botpluginv1.Manifest, error) {
	id := strings.ToLower(strings.TrimSpace(rawID))
	if id == "" {
		return nil, botpluginv1.Manifest{}, invalidParamsErr(errors.New("plugin_id is required"))
	}
	h := d.ensureBotPluginsHost()
	_, _ = h.Reload()
	m, ok := h.Get(id)
	if !ok {
		return nil, botpluginv1.Manifest{}, invalidParamsErr(fmt.Errorf("bot plugin %q not found", id))
	}
	return h, m, nil
}

func (d *Daemon) handleBotPluginStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotPluginStatusParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	h, m, err := d.resolveBotPluginManifest(params.PluginID)
	if err != nil {
		return nil, err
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
	h, m, err := d.resolveBotPluginManifest(params.PluginID)
	if err != nil {
		return nil, err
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
	d.invalidateBotPluginBridge(m.ID)
	d.syncAllBotSkills(ctx)
	d.markBotSessionsMCPDirty("")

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

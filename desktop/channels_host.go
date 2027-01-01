package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop/boards"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	MethodChannelList          = rpcv1.MethodChannelList
	MethodChannelConfigure     = rpcv1.MethodChannelConfigure
	MethodChannelTest          = rpcv1.MethodChannelTest
	MethodChannelPairingCreate = rpcv1.MethodChannelPairingCreate
	MethodChannelWatchStart    = rpcv1.MethodChannelWatchStart
	MethodChannelWatchStop     = rpcv1.MethodChannelWatchStop
	MethodChannelWatchList     = rpcv1.MethodChannelWatchList
	MethodChannelStatusEvent   = rpcv1.MethodChannelStatusEvent
	ChannelEventTopic          = "channel"
)

type (
	ChannelCapabilities        = channelv1.Capabilities
	ChannelLimits              = channelv1.Limits
	ChannelConfigField         = channelv1.ConfigField
	ChannelSummary             = rpcv1.ChannelSummary
	ChannelListResult          = rpcv1.ChannelListResult
	ChannelConfigureParams     = rpcv1.ChannelConfigureParams
	ChannelConfigureResult     = rpcv1.ChannelConfigureResult
	ChannelTestParams          = rpcv1.ChannelTestParams
	ChannelTestResult          = rpcv1.ChannelTestResult
	ChannelPairingCreateParams = rpcv1.ChannelPairingCreateParams
	ChannelPairingCreateResult = rpcv1.ChannelPairingCreateResult
	ChannelWatchStartParams    = rpcv1.ChannelWatchStartParams
	ChannelWatchStartResult    = rpcv1.ChannelWatchStartResult
	ChannelWatchStopParams     = rpcv1.ChannelWatchStopParams
	ChannelWatchStopResult     = rpcv1.ChannelWatchStopResult
	ChannelWatchListParams     = rpcv1.ChannelWatchListParams
	ChannelWatchSummary        = rpcv1.ChannelWatchSummary
	ChannelWatchListResult     = rpcv1.ChannelWatchListResult
	ChannelStatusEvent         = rpcv1.ChannelStatusEvent
)

// ChannelRPCClient wraps neowarpd's generic remote channel plugin RPCs.
type ChannelRPCClient struct {
	client *ipc.Client
}

func NewChannelRPCClient(client *ipc.Client) *ChannelRPCClient {
	return &ChannelRPCClient{client: client}
}

func (c *ChannelRPCClient) rawClient() *ipc.Client {
	if c == nil {
		return nil
	}
	return c.client
}

func callChannelIPC[Res any](cli *ipc.Client, ctx context.Context, method string, params any) (Res, error) {
	var res Res
	if cli == nil {
		return res, errDaemonClientNil
	}
	err := cli.Call(ctx, method, params, &res)
	return res, err
}

func (c *ChannelRPCClient) ListChannels(ctx context.Context) ([]ChannelSummary, error) {
	res, err := callChannelIPC[ChannelListResult](c.rawClient(), ctx, MethodChannelList, map[string]any{})
	return res.Channels, err
}

func (c *ChannelRPCClient) ConfigureChannel(
	ctx context.Context,
	params ChannelConfigureParams,
) (ChannelConfigureResult, error) {
	return callChannelIPC[ChannelConfigureResult](c.rawClient(), ctx, MethodChannelConfigure, params)
}

func (c *ChannelRPCClient) TestChannel(
	ctx context.Context,
	params ChannelTestParams,
) (ChannelTestResult, error) {
	return callChannelIPC[ChannelTestResult](c.rawClient(), ctx, MethodChannelTest, params)
}

func (c *ChannelRPCClient) CreateChannelPairing(
	ctx context.Context,
	channelID string,
) (ChannelPairingCreateResult, error) {
	return callChannelIPC[ChannelPairingCreateResult](c.rawClient(), ctx, MethodChannelPairingCreate, ChannelPairingCreateParams{
		ChannelID: strings.TrimSpace(channelID),
	})
}

func (c *ChannelRPCClient) StartChannelWatch(
	ctx context.Context,
	params ChannelWatchStartParams,
) (ChannelWatchStartResult, error) {
	return callChannelIPC[ChannelWatchStartResult](c.rawClient(), ctx, MethodChannelWatchStart, params)
}

func (c *ChannelRPCClient) StopChannelWatch(
	ctx context.Context,
	params ChannelWatchStopParams,
) (ChannelWatchStopResult, error) {
	return callChannelIPC[ChannelWatchStopResult](c.rawClient(), ctx, MethodChannelWatchStop, params)
}

func (c *ChannelRPCClient) ListChannelWatches(
	ctx context.Context,
	params ChannelWatchListParams,
) ([]ChannelWatchSummary, error) {
	res, err := callChannelIPC[ChannelWatchListResult](c.rawClient(), ctx, MethodChannelWatchList, params)
	return res.Watches, err
}

func (h *ADEHost) daemonClientOrSpawn(ctx context.Context, allowSpawn bool) (*ipc.Client, error) {
	if h == nil {
		return nil, errDaemonHostNil
	}
	if cli := h.DaemonClient(); cli != nil {
		return cli, nil
	}
	if !allowSpawn {
		return nil, errDaemonClientNil
	}
	return h.EnsureDaemonRunning(ctx, nil)
}

func callHostChannelRPC[Res any](
	h *ADEHost,
	ctx context.Context,
	allowSpawn bool,
	method string,
	params any,
) (Res, error) {
	var zero Res
	cli, err := h.daemonClientOrSpawn(ctx, allowSpawn)
	if err != nil {
		return zero, err
	}
	return callChannelIPC[Res](cli, ctx, method, params)
}

func (h *ADEHost) ListChannels(ctx context.Context, allowSpawn bool) ([]ChannelSummary, error) {
	res, err := callHostChannelRPC[ChannelListResult](h, ctx, allowSpawn, MethodChannelList, map[string]any{})
	return res.Channels, err
}

func (h *ADEHost) ConfigureChannel(
	ctx context.Context,
	params ChannelConfigureParams,
) (ChannelConfigureResult, error) {
	return callHostChannelRPC[ChannelConfigureResult](h, ctx, true, MethodChannelConfigure, params)
}

func (h *ADEHost) TestChannel(
	ctx context.Context,
	params ChannelTestParams,
) (ChannelTestResult, error) {
	return callHostChannelRPC[ChannelTestResult](h, ctx, true, MethodChannelTest, params)
}

func (h *ADEHost) CreateChannelPairing(
	ctx context.Context,
	channelID string,
) (ChannelPairingCreateResult, error) {
	return callHostChannelRPC[ChannelPairingCreateResult](h, ctx, true, MethodChannelPairingCreate, ChannelPairingCreateParams{
		ChannelID: strings.TrimSpace(channelID),
	})
}

func (h *ADEHost) StartChannelWatch(
	ctx context.Context,
	params ChannelWatchStartParams,
) (ChannelWatchStartResult, error) {
	return callHostChannelRPC[ChannelWatchStartResult](h, ctx, true, MethodChannelWatchStart, params)
}

func (h *ADEHost) StopChannelWatch(
	ctx context.Context,
	params ChannelWatchStopParams,
) (ChannelWatchStopResult, error) {
	return callHostChannelRPC[ChannelWatchStopResult](h, ctx, true, MethodChannelWatchStop, params)
}

func (h *ADEHost) ListChannelWatches(
	ctx context.Context,
	params ChannelWatchListParams,
	allowSpawn bool,
) ([]ChannelWatchSummary, error) {
	res, err := callHostChannelRPC[ChannelWatchListResult](h, ctx, allowSpawn, MethodChannelWatchList, params)
	return res.Watches, err
}

func (h *ADEHost) handleChannelStatusPayload(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var payload struct {
		ChannelStatusEvent
		Error string `json:"error,omitempty"`
	}
	if json.Unmarshal(raw, &payload) != nil || strings.TrimSpace(payload.ChannelID) == "" {
		return
	}
	ev := payload.ChannelStatusEvent
	if strings.TrimSpace(ev.StatusMessage) == "" && strings.TrimSpace(payload.Error) != "" {
		ev.StatusMessage = strings.TrimSpace(payload.Error)
	}
	if strings.TrimSpace(ev.State) == "" && strings.TrimSpace(ev.StatusMessage) == "" {
		return
	}
	h.notifyChannelStatusEvent(ev)
}

func toSettingsChannelSummaries(list []ChannelSummary) []settingsui.ChannelPluginSummary {
	out := make([]settingsui.ChannelPluginSummary, 0, len(list))
	for _, ch := range list {
		fields := make([]settingsui.ChannelConfigField, 0, len(ch.ConfigSchema))
		for _, f := range ch.ConfigSchema {
			fields = append(fields, settingsui.ChannelConfigField{
				Key:      f.Key,
				Type:     string(f.Type),
				Enum:     append([]string(nil), f.Enum...),
				Required: f.Required,
				Default:  f.Default,
				LabelKey: f.LabelKey,
			})
		}
		var settingsCopy map[string]any
		if len(ch.Settings) > 0 {
			settingsCopy = maps.Clone(ch.Settings)
		}
		out = append(out, settingsui.ChannelPluginSummary{
			ID:                  ch.ID,
			DisplayName:         ch.DisplayName,
			Enabled:             ch.Enabled,
			State:               ch.State,
			StatusMessage:       ch.StatusMessage,
			LatencyMs:           ch.LatencyMs,
			ConfigSchema:        fields,
			Settings:            settingsCopy,
			ConfiguredSecrets:   slices.Clone(ch.ConfiguredSecrets),
			AllowedSenders:      slices.Clone(ch.AllowedSenders),
			DefaultBotID:        strings.TrimSpace(ch.DefaultBotID),
			BotSessionMode:      strings.TrimSpace(ch.BotSessionMode),
			ReplyTimeoutMinutes: config.NormalizeChannelReplyTimeoutMinutes(ch.ReplyTimeoutMinutes),
			ActiveWatches:       ch.ActiveWatches,
		})
	}
	return out
}

func toBoardRemoteChannels(list []ChannelSummary) []boards.RemoteChannelOption {
	var out []boards.RemoteChannelOption
	for _, ch := range list {
		if !ch.Enabled {
			continue
		}
		out = append(out, boards.RemoteChannelOption{
			ID:             ch.ID,
			DisplayName:    ch.DisplayName,
			State:          ch.State,
			HasBoundThread: len(ch.AllowedSenders) > 0 || ch.ActiveWatches > 0,
		})
	}
	return out
}

func toBoardRemoteWatches(list []ChannelWatchSummary) []boards.RemoteWatchInfo {
	out := make([]boards.RemoteWatchInfo, 0, len(list))
	for _, w := range list {
		if w.SourceKind != "" && w.SourceKind != "board" {
			continue
		}
		out = append(out, boards.RemoteWatchInfo{
			WatchID:          w.WatchID,
			ChannelID:        w.ChannelID,
			SourceID:         w.SourceID,
			ExternalThreadID: w.ExternalThreadID,
			RefreshSec:       w.RefreshSec,
			Paused:           w.Paused,
		})
	}
	return out
}

func newChannelBotOption(id, slug, name, agent string, paused bool) settingsui.ChannelBotOption {
	return settingsui.ChannelBotOption{
		ID:     strings.TrimSpace(id),
		Slug:   strings.TrimSpace(slug),
		Name:   strings.TrimSpace(name),
		Agent:  strings.TrimSpace(agent),
		Paused: paused,
	}
}

func fetchChannelBotOptions(ctx context.Context, client *ipc.Client) ([]settingsui.ChannelBotOption, error) {
	if client == nil {
		return nil, errDaemonClientNil
	}
	var res rpcv1.BotListResult
	if err := client.Call(ctx, rpcv1.MethodBotList, nil, &res); err != nil {
		return nil, err
	}
	out := make([]settingsui.ChannelBotOption, 0, len(res.Bots))
	for _, b := range res.Bots {
		out = append(out, newChannelBotOption(b.ID, b.Slug, b.Name, b.Agent, b.Paused))
	}
	return out, nil
}

func (sh *Shell) activeADEHost() *ADEHost {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || sh.closed.Load() {
		return nil
	}
	return sh.wb.ade
}

func (sh *Shell) runADEAsync(timeout time.Duration, work func(ctx context.Context, ade *ADEHost)) {
	ade := sh.activeADEHost()
	if ade == nil {
		return
	}
	go func() {
		if sh.closed.Load() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		work(ctx, ade)
	}()
}

func (sh *Shell) refreshChannelsOnConnect(client *ipc.Client) {
	if sh == nil || client == nil || sh.closed.Load() {
		return
	}
	sh.refreshChannelsWithClient(func(context.Context) (*ipc.Client, error) {
		return client, nil
	}, 5*time.Second, false, false)
}

func (sh *Shell) refreshChannelsPassiveAsync() {
	if ade := sh.activeADEHost(); ade != nil && ade.DaemonClient() != nil {
		sh.refreshChannelsAsync(false, false)
	}
}

func (sh *Shell) refreshChannelsAsync(allowSpawn, forceHydrate bool) {
	ade := sh.activeADEHost()
	if ade == nil {
		return
	}
	sh.refreshChannelsWithClient(func(ctx context.Context) (*ipc.Client, error) {
		return ade.daemonClientOrSpawn(ctx, allowSpawn)
	}, 6*time.Second, forceHydrate, true)
}

func (sh *Shell) refreshChannelsWithClient(
	resolveClient func(context.Context) (*ipc.Client, error),
	timeout time.Duration,
	forceHydrate, reportErr bool,
) {
	seq := sh.channelsSeq.Add(1)
	wseq := sh.boardWatchesSeq.Add(1)
	go func() {
		if sh.closed.Load() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		client, err := resolveClient(ctx)
		var (
			channels []ChannelSummary
			watches  []ChannelWatchSummary
			botOpts  []settingsui.ChannelBotOption
			wErr     = errDaemonClientNil
			bErr     = errDaemonClientNil
		)
		if err == nil && client != nil {
			rpcCli := NewChannelRPCClient(client)
			channels, err = rpcCli.ListChannels(ctx)
			if err == nil || !reportErr {
				watches, wErr = rpcCli.ListChannelWatches(ctx, ChannelWatchListParams{SourceKind: "board"})
				botOpts, bErr = fetchChannelBotOptions(ctx, client)
			}
		}
		if sh.closed.Load() {
			return
		}
		sh.postSurfaceUI(func() {
			if reportErr && sh.channelsSeq.Load() != seq {
				return
			}
			if err != nil && reportErr {
				if sh.settingsState != nil && sh.settingsState.ChannelsError != nil {
					if errors.Is(err, errDaemonClientNil) {
						sh.settingsState.ChannelsError.Set(sh.T(i18n.KeySettingsChannelsDaemonOffline))
					} else {
						sh.settingsState.ChannelsError.Set(err.Error())
					}
				}
				return
			}
			if bErr == nil && sh.settingsState != nil {
				sh.settingsState.SyncChannelBotOptions(botOpts)
			}
			if err == nil && sh.channelsSeq.Load() == seq {
				sh.applyChannelsListUI(channels, forceHydrate)
			}
			if wErr == nil && sh.boardWatchesSeq.Load() == wseq && sh.boardRemoteWatchesSig != nil {
				sh.boardRemoteWatchesSig.Set(toBoardRemoteWatches(watches))
			}
		})
	}()
}

func (sh *Shell) applyChannelsListUI(channels []ChannelSummary, forceHydrate bool) {
	if sh.settingsState != nil {
		if sh.settingsState.ChannelsError != nil {
			sh.settingsState.ChannelsError.Set("")
		}
		if sh.settingsState.ChannelBotOptions != nil && len(sh.settingsState.ChannelBotOptions.Peek()) == 0 &&
			sh.wb != nil && sh.wb.ade != nil {
			if mod := sh.wb.ade.BotsModule(); mod != nil && mod.State != nil && mod.State.Bots != nil {
				if curBots := mod.State.Bots.Peek(); len(curBots) > 0 {
					opts := make([]settingsui.ChannelBotOption, 0, len(curBots))
					for _, b := range curBots {
						opts = append(opts, newChannelBotOption(b.ID, b.Slug, b.Name, b.Agent, b.Paused))
					}
					sh.settingsState.SyncChannelBotOptions(opts)
				}
			}
		}
		sh.settingsState.SyncChannels(toSettingsChannelSummaries(channels), forceHydrate)
	}
	if sh.remoteChannelsSig != nil {
		sh.remoteChannelsSig.Set(toBoardRemoteChannels(channels))
	}
}

func (sh *Shell) handleChannelStatusEvent(ev ChannelStatusEvent) {
	if sh == nil || sh.closed.Load() {
		return
	}
	sh.postSurfaceUI(func() {
		if sh.settingsState != nil {
			sh.settingsState.UpdateChannelStatus(ev.ChannelID, ev.State, ev.StatusMessage, ev.LatencyMs)
		}
		if sh.remoteChannelsSig != nil {
			cur := sh.remoteChannelsSig.Peek()
			if len(cur) > 0 {
				next := append([]boards.RemoteChannelOption(nil), cur...)
				changed := false
				for i := range next {
					if next[i].ID == ev.ChannelID && strings.TrimSpace(ev.State) != "" {
						next[i].State = strings.TrimSpace(ev.State)
						changed = true
					}
				}
				if changed {
					sh.remoteChannelsSig.Set(next)
				}
			}
		}
	})
}

func (sh *Shell) saveChannelConfigAsync(req settingsui.ChannelSaveRequest) {
	cid := strings.TrimSpace(req.ChannelID)
	if sh.activeADEHost() == nil || cid == "" {
		return
	}
	if sh.settingsState != nil {
		sh.settingsState.SetChannelBusy(cid, true)
		sh.settingsState.SetChannelFeedback(cid, sh.T(i18n.KeySettingsChannelsSaving), false)
	}
	sh.runADEAsync(8*time.Second, func(ctx context.Context, ade *ADEHost) {
		defaultBot := strings.TrimSpace(req.DefaultBotID)
		res, err := ade.ConfigureChannel(ctx, ChannelConfigureParams{
			ChannelID:           cid,
			Enabled:             req.Enabled,
			Settings:            req.Settings,
			Secrets:             req.Secrets,
			AllowedSenders:      slices.Clone(req.AllowedSenders),
			DefaultBotID:        &defaultBot,
			BotSessionMode:      strings.TrimSpace(req.BotSessionMode),
			ReplyTimeoutMinutes: config.NormalizeChannelReplyTimeoutMinutes(req.ReplyTimeoutMinutes),
		})
		if sh.closed.Load() {
			return
		}
		sh.postSurfaceUI(func() {
			if sh.settingsState != nil {
				sh.settingsState.SetChannelBusy(cid, false)
				if err != nil {
					sh.settingsState.SetChannelFeedback(cid, sh.Tf(i18n.KeySettingsChannelsSaveFailed, err.Error()), true)
					return
				}
				if !res.OK && strings.TrimSpace(res.Message) != "" {
					sh.settingsState.SetChannelFeedback(cid, sh.Tf(i18n.KeySettingsChannelsSaveFailed, res.Message), true)
					return
				}
				msg := firstNonEmptyString(res.Message, sh.T(i18n.KeySettingsChannelsSaved))
				sh.settingsState.SetChannelFeedback(cid, msg, false)
			}
			sh.refreshChannelsAsync(false, true)
		})
	})
}

func (sh *Shell) testChannelConnectionAsync(req settingsui.ChannelTestRequest) {
	cid := strings.TrimSpace(req.ChannelID)
	if sh.activeADEHost() == nil || cid == "" {
		return
	}
	if sh.settingsState != nil {
		sh.settingsState.SetChannelBusy(cid, true)
		sh.settingsState.SetChannelFeedback(cid, sh.T(i18n.KeySettingsChannelsTesting), false)
	}
	sh.runADEAsync(10*time.Second, func(ctx context.Context, ade *ADEHost) {
		res, err := ade.TestChannel(ctx, ChannelTestParams{
			ChannelID: cid,
			Settings:  req.Settings,
			Secrets:   req.Secrets,
		})
		if sh.closed.Load() {
			return
		}
		sh.postSurfaceUI(func() {
			if sh.settingsState == nil {
				return
			}
			sh.settingsState.SetChannelBusy(cid, false)
			if err != nil {
				sh.settingsState.SetChannelFeedback(cid, sh.Tf(i18n.KeySettingsChannelsTestFailed, err.Error()), true)
				return
			}
			if !res.OK {
				detail := firstNonEmptyString(res.Error, res.Message)
				sh.settingsState.SetChannelFeedback(cid, sh.Tf(i18n.KeySettingsChannelsTestFailed, detail), true)
				return
			}
			msg := firstNonEmptyString(res.Message, sh.T(i18n.KeySettingsChannelsTestOkSimple))
			if res.LatencyMs > 0 {
				msg = sh.Tf(i18n.KeySettingsChannelsTestOk, res.LatencyMs)
			}
			sh.settingsState.SetChannelFeedback(cid, msg, false)
		})
	})
}

func (sh *Shell) createChannelPairingAsync(channelID string) {
	cid := strings.TrimSpace(channelID)
	if sh.activeADEHost() == nil || cid == "" {
		return
	}
	sh.runADEAsync(6*time.Second, func(ctx context.Context, ade *ADEHost) {
		res, err := ade.CreateChannelPairing(ctx, cid)
		if sh.closed.Load() {
			return
		}
		sh.postSurfaceUI(func() {
			if sh.settingsState == nil {
				return
			}
			if err != nil {
				sh.settingsState.SetChannelFeedback(cid, sh.Tf(i18n.KeySettingsChannelsPairingFailed, err.Error()), true)
				return
			}
			sh.settingsState.SetChannelPairing(cid, settingsui.ChannelPairingResult{
				Code:      strings.TrimSpace(res.Code),
				ExpiresAt: strings.TrimSpace(res.ExpiresAt),
			})
		})
	})
}

func (sh *Shell) startBoardRemoteSyncAsync(board bothome.BoardRecord, channelID, externalThreadID string) {
	cid := strings.TrimSpace(channelID)
	bid := strings.TrimSpace(board.ID)
	if cid == "" || bid == "" {
		return
	}
	sh.runADEAsync(8*time.Second, func(ctx context.Context, ade *ADEHost) {
		_, err := ade.StartChannelWatch(ctx, ChannelWatchStartParams{
			ChannelID:        cid,
			SourceKind:       "board",
			SourceID:         bid,
			ExternalThreadID: strings.TrimSpace(externalThreadID),
		})
		if err == nil && !sh.closed.Load() {
			sh.refreshChannelsAsync(false, false)
		}
	})
}

func (sh *Shell) stopBoardRemoteSyncAsync(board bothome.BoardRecord, watchID, channelID string) {
	bid := strings.TrimSpace(board.ID)
	wid := strings.TrimSpace(watchID)
	if bid == "" && wid == "" {
		return
	}
	sh.runADEAsync(8*time.Second, func(ctx context.Context, ade *ADEHost) {
		_, err := ade.StopChannelWatch(ctx, ChannelWatchStopParams{
			WatchID:    wid,
			ChannelID:  strings.TrimSpace(channelID),
			SourceKind: "board",
			SourceID:   bid,
		})
		if err == nil && !sh.closed.Load() {
			sh.refreshChannelsAsync(false, false)
		}
	})
}

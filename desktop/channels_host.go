package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop/boards"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	MethodChannelList          = "channel.list"
	MethodChannelConfigure     = "channel.configure"
	MethodChannelTest          = "channel.test"
	MethodChannelPairingCreate = "channel.pairing.create"
	MethodChannelWatchStart    = "channel.watch.start"
	MethodChannelWatchStop     = "channel.watch.stop"
	MethodChannelWatchList     = "channel.watch.list"
	MethodChannelStatusEvent   = "channel.status"
	ChannelEventTopic          = "channel"
)

var (
	errChannelClientNil = errors.New("desktop: daemon IPC client is nil")
	errChannelHostNil   = errors.New("desktop: ADEHost is nil")
)

type ChannelCapabilities struct {
	RealtimeSurface bool `json:"realtime_surface,omitempty"`
	NativeChart     bool `json:"native_chart,omitempty"`
	StreamingChat   bool `json:"streaming_chat,omitempty"`
	ImageUpload     bool `json:"image_upload,omitempty"`
	ApprovalCard    bool `json:"approval_card,omitempty"`
}

type ChannelLimits struct {
	MinUpdateIntervalMs int `json:"min_update_interval_ms,omitempty"`
	MaxChartPoints      int `json:"max_chart_points,omitempty"`
	MaxChartsPerSurface int `json:"max_charts_per_surface,omitempty"`
	MaxTablesPerSurface int `json:"max_tables_per_surface,omitempty"`
}

type ChannelConfigField struct {
	Key      string   `json:"key"`
	Type     string   `json:"type"`
	Enum     []string `json:"enum,omitempty"`
	Required bool     `json:"required,omitempty"`
	Default  any      `json:"default,omitempty"`
	LabelKey string   `json:"label_key,omitempty"`
}

type ChannelSummary struct {
	ID                string               `json:"id"`
	DisplayName       string               `json:"display_name,omitempty"`
	Enabled           bool                 `json:"enabled"`
	State             string               `json:"state,omitempty"`
	StatusMessage     string               `json:"status_message,omitempty"`
	LatencyMs         int64                `json:"latency_ms,omitempty"`
	Capabilities      ChannelCapabilities  `json:"capabilities,omitempty"`
	Limits            ChannelLimits        `json:"limits,omitempty"`
	ConfigSchema      []ChannelConfigField `json:"config_schema,omitempty"`
	Settings          map[string]any       `json:"settings,omitempty"`
	ConfiguredSecrets []string             `json:"configured_secrets,omitempty"`
	AllowedSenders    []string             `json:"allowed_senders,omitempty"`
	DefaultBotID      string               `json:"default_bot_id,omitempty"`
	BotSessionMode    string               `json:"bot_session_mode,omitempty"`
	ActiveWatches     int                  `json:"active_watches,omitempty"`
}

type ChannelListResult struct {
	Channels []ChannelSummary `json:"channels"`
}

type ChannelConfigureParams struct {
	ChannelID      string            `json:"channel_id"`
	Enabled        bool              `json:"enabled"`
	Settings       map[string]any    `json:"settings,omitempty"`
	Secrets        map[string]string `json:"secrets,omitempty"`
	AllowedSenders []string          `json:"allowed_senders,omitempty"`
	DefaultBotID   *string           `json:"default_bot_id,omitempty"`
	BotSessionMode string            `json:"bot_session_mode,omitempty"`
}

type ChannelConfigureResult struct {
	OK      bool   `json:"ok"`
	State   string `json:"state,omitempty"`
	Message string `json:"message,omitempty"`
}

type ChannelTestParams struct {
	ChannelID string            `json:"channel_id"`
	Settings  map[string]any    `json:"settings,omitempty"`
	Secrets   map[string]string `json:"secrets,omitempty"`
}

type ChannelTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
	Message   string `json:"message,omitempty"`
	Error     string `json:"error,omitempty"`
}

type ChannelPairingCreateParams struct {
	ChannelID string `json:"channel_id"`
}

type ChannelPairingCreateResult struct {
	Code      string `json:"code"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

type ChannelWatchStartParams struct {
	ChannelID        string `json:"channel_id"`
	SourceKind       string `json:"source_kind"`
	SourceID         string `json:"source_id"`
	ExternalThreadID string `json:"external_thread_id,omitempty"`
	RefreshSec       int    `json:"refresh_sec,omitempty"`
}

type ChannelWatchStartResult struct {
	WatchID          string `json:"watch_id"`
	ExternalThreadID string `json:"external_thread_id,omitempty"`
	Active           bool   `json:"active"`
}

type ChannelWatchStopParams struct {
	WatchID    string `json:"watch_id,omitempty"`
	ChannelID  string `json:"channel_id,omitempty"`
	SourceKind string `json:"source_kind,omitempty"`
	SourceID   string `json:"source_id,omitempty"`
}

type ChannelWatchStopResult struct {
	OK      bool `json:"ok"`
	Stopped int  `json:"stopped,omitempty"`
}

type ChannelWatchListParams struct {
	ChannelID  string `json:"channel_id,omitempty"`
	SourceKind string `json:"source_kind,omitempty"`
	SourceID   string `json:"source_id,omitempty"`
}

type ChannelWatchSummary struct {
	WatchID          string `json:"watch_id"`
	ChannelID        string `json:"channel_id"`
	SourceKind       string `json:"source_kind"`
	SourceID         string `json:"source_id"`
	ExternalThreadID string `json:"external_thread_id,omitempty"`
	RefreshSec       int    `json:"refresh_sec,omitempty"`
	Paused           bool   `json:"paused,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
}

type ChannelWatchListResult struct {
	Watches []ChannelWatchSummary `json:"watches"`
}

type ChannelStatusEvent struct {
	ChannelID     string `json:"channel_id"`
	State         string `json:"state"`
	StatusMessage string `json:"status_message,omitempty"`
	LatencyMs     int64  `json:"latency_ms,omitempty"`
	Error         string `json:"error,omitempty"`
	Timestamp     string `json:"timestamp,omitempty"`
}

// ChannelRPCClient wraps neowarpd's generic remote channel plugin RPCs.
type ChannelRPCClient struct {
	client *ipc.Client
}

func NewChannelRPCClient(client *ipc.Client) *ChannelRPCClient {
	return &ChannelRPCClient{client: client}
}

func (c *ChannelRPCClient) requireClient() (*ipc.Client, error) {
	if c == nil || c.client == nil {
		return nil, errChannelClientNil
	}
	return c.client, nil
}

func (c *ChannelRPCClient) ListChannels(ctx context.Context) ([]ChannelSummary, error) {
	cli, err := c.requireClient()
	if err != nil {
		return nil, err
	}
	var res ChannelListResult
	if err := cli.Call(ctx, MethodChannelList, map[string]any{}, &res); err != nil {
		return nil, err
	}
	return res.Channels, nil
}

func (c *ChannelRPCClient) ConfigureChannel(
	ctx context.Context,
	params ChannelConfigureParams,
) (ChannelConfigureResult, error) {
	cli, err := c.requireClient()
	if err != nil {
		return ChannelConfigureResult{}, err
	}
	var res ChannelConfigureResult
	err = cli.Call(ctx, MethodChannelConfigure, params, &res)
	return res, err
}

func (c *ChannelRPCClient) TestChannel(
	ctx context.Context,
	params ChannelTestParams,
) (ChannelTestResult, error) {
	cli, err := c.requireClient()
	if err != nil {
		return ChannelTestResult{}, err
	}
	var res ChannelTestResult
	err = cli.Call(ctx, MethodChannelTest, params, &res)
	return res, err
}

func (c *ChannelRPCClient) CreateChannelPairing(
	ctx context.Context,
	channelID string,
) (ChannelPairingCreateResult, error) {
	cli, err := c.requireClient()
	if err != nil {
		return ChannelPairingCreateResult{}, err
	}
	var res ChannelPairingCreateResult
	err = cli.Call(ctx, MethodChannelPairingCreate, ChannelPairingCreateParams{
		ChannelID: strings.TrimSpace(channelID),
	}, &res)
	return res, err
}

func (c *ChannelRPCClient) StartChannelWatch(
	ctx context.Context,
	params ChannelWatchStartParams,
) (ChannelWatchStartResult, error) {
	cli, err := c.requireClient()
	if err != nil {
		return ChannelWatchStartResult{}, err
	}
	var res ChannelWatchStartResult
	err = cli.Call(ctx, MethodChannelWatchStart, params, &res)
	return res, err
}

func (c *ChannelRPCClient) StopChannelWatch(
	ctx context.Context,
	params ChannelWatchStopParams,
) (ChannelWatchStopResult, error) {
	cli, err := c.requireClient()
	if err != nil {
		return ChannelWatchStopResult{}, err
	}
	var res ChannelWatchStopResult
	err = cli.Call(ctx, MethodChannelWatchStop, params, &res)
	return res, err
}

func (c *ChannelRPCClient) ListChannelWatches(
	ctx context.Context,
	params ChannelWatchListParams,
) ([]ChannelWatchSummary, error) {
	cli, err := c.requireClient()
	if err != nil {
		return nil, err
	}
	var res ChannelWatchListResult
	if err := cli.Call(ctx, MethodChannelWatchList, params, &res); err != nil {
		return nil, err
	}
	return res.Watches, nil
}

func (h *ADEHost) channelRPC(ctx context.Context, allowSpawn bool) (*ChannelRPCClient, error) {
	if h == nil {
		return nil, errChannelHostNil
	}
	if cli := h.DaemonClient(); cli != nil {
		return NewChannelRPCClient(cli), nil
	}
	if !allowSpawn {
		return nil, errChannelClientNil
	}
	cli, err := h.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		return nil, err
	}
	return NewChannelRPCClient(cli), nil
}

func (h *ADEHost) ListChannels(ctx context.Context, allowSpawn bool) ([]ChannelSummary, error) {
	cli, err := h.channelRPC(ctx, allowSpawn)
	if err != nil {
		return nil, err
	}
	return cli.ListChannels(ctx)
}

func (h *ADEHost) ConfigureChannel(
	ctx context.Context,
	params ChannelConfigureParams,
) (ChannelConfigureResult, error) {
	cli, err := h.channelRPC(ctx, true)
	if err != nil {
		return ChannelConfigureResult{}, err
	}
	return cli.ConfigureChannel(ctx, params)
}

func (h *ADEHost) TestChannel(
	ctx context.Context,
	params ChannelTestParams,
) (ChannelTestResult, error) {
	cli, err := h.channelRPC(ctx, true)
	if err != nil {
		return ChannelTestResult{}, err
	}
	return cli.TestChannel(ctx, params)
}

func (h *ADEHost) CreateChannelPairing(
	ctx context.Context,
	channelID string,
) (ChannelPairingCreateResult, error) {
	cli, err := h.channelRPC(ctx, true)
	if err != nil {
		return ChannelPairingCreateResult{}, err
	}
	return cli.CreateChannelPairing(ctx, channelID)
}

func (h *ADEHost) StartChannelWatch(
	ctx context.Context,
	params ChannelWatchStartParams,
) (ChannelWatchStartResult, error) {
	cli, err := h.channelRPC(ctx, true)
	if err != nil {
		return ChannelWatchStartResult{}, err
	}
	return cli.StartChannelWatch(ctx, params)
}

func (h *ADEHost) StopChannelWatch(
	ctx context.Context,
	params ChannelWatchStopParams,
) (ChannelWatchStopResult, error) {
	cli, err := h.channelRPC(ctx, true)
	if err != nil {
		return ChannelWatchStopResult{}, err
	}
	return cli.StopChannelWatch(ctx, params)
}

func (h *ADEHost) ListChannelWatches(
	ctx context.Context,
	params ChannelWatchListParams,
	allowSpawn bool,
) ([]ChannelWatchSummary, error) {
	cli, err := h.channelRPC(ctx, allowSpawn)
	if err != nil {
		return nil, err
	}
	return cli.ListChannelWatches(ctx, params)
}

func (h *ADEHost) handleChannelStatusPayload(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var ev ChannelStatusEvent
	if json.Unmarshal(raw, &ev) != nil || strings.TrimSpace(ev.ChannelID) == "" {
		return
	}
	if strings.TrimSpace(ev.StatusMessage) == "" && strings.TrimSpace(ev.Error) != "" {
		ev.StatusMessage = strings.TrimSpace(ev.Error)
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
				Type:     f.Type,
				Enum:     append([]string(nil), f.Enum...),
				Required: f.Required,
				Default:  f.Default,
				LabelKey: f.LabelKey,
			})
		}
		var settingsCopy map[string]any
		if len(ch.Settings) > 0 {
			settingsCopy = make(map[string]any, len(ch.Settings))
			for k, v := range ch.Settings {
				settingsCopy[k] = v
			}
		}
		out = append(out, settingsui.ChannelPluginSummary{
			ID:                ch.ID,
			DisplayName:       ch.DisplayName,
			Enabled:           ch.Enabled,
			State:             ch.State,
			StatusMessage:     ch.StatusMessage,
			LatencyMs:         ch.LatencyMs,
			ConfigSchema:      fields,
			Settings:          settingsCopy,
			ConfiguredSecrets: append([]string(nil), ch.ConfiguredSecrets...),
			AllowedSenders:    append([]string(nil), ch.AllowedSenders...),
			DefaultBotID:      strings.TrimSpace(ch.DefaultBotID),
			BotSessionMode:    strings.TrimSpace(ch.BotSessionMode),
			ActiveWatches:     ch.ActiveWatches,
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

func fetchChannelBotOptions(ctx context.Context, client *ipc.Client) ([]settingsui.ChannelBotOption, error) {
	if client == nil {
		return nil, errChannelClientNil
	}
	var res rpcv1.BotListResult
	if err := client.Call(ctx, rpcv1.MethodBotList, nil, &res); err != nil {
		return nil, err
	}
	out := make([]settingsui.ChannelBotOption, 0, len(res.Bots))
	for _, b := range res.Bots {
		out = append(out, settingsui.ChannelBotOption{
			ID:     strings.TrimSpace(b.ID),
			Slug:   strings.TrimSpace(b.Slug),
			Name:   strings.TrimSpace(b.Name),
			Agent:  strings.TrimSpace(b.Agent),
			Paused: b.Paused,
		})
	}
	return out, nil
}

func (sh *Shell) refreshChannelsOnConnect(client *ipc.Client) {
	if sh == nil || client == nil || sh.closed.Load() {
		return
	}
	seq := sh.channelsSeq.Add(1)
	wseq := sh.boardWatchesSeq.Add(1)
	go func() {
		if sh.closed.Load() {
			return
		}
		rpcCli := NewChannelRPCClient(client)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		channels, chErr := rpcCli.ListChannels(ctx)
		watches, wErr := rpcCli.ListChannelWatches(ctx, ChannelWatchListParams{SourceKind: "board"})
		botOpts, bErr := fetchChannelBotOptions(ctx, client)
		if sh.closed.Load() {
			return
		}
		sh.postSurfaceUI(func() {
			if bErr == nil && sh.settingsState != nil {
				sh.settingsState.SyncChannelBotOptions(botOpts)
			}
			if chErr == nil && sh.channelsSeq.Load() == seq {
				sh.applyChannelsListUI(channels, false)
			}
			if wErr == nil && sh.boardWatchesSeq.Load() == wseq {
				if sh.boardRemoteWatchesSig != nil {
					sh.boardRemoteWatchesSig.Set(toBoardRemoteWatches(watches))
				}
			}
		})
	}()
}

func (sh *Shell) refreshChannelsPassiveAsync() {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || sh.closed.Load() {
		return
	}
	if sh.wb.ade.DaemonClient() == nil {
		return
	}
	sh.refreshChannelsAsync(false, false)
}

func (sh *Shell) refreshChannelsAsync(allowSpawn, forceHydrate bool) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || sh.closed.Load() {
		return
	}
	ade := sh.wb.ade
	seq := sh.channelsSeq.Add(1)
	wseq := sh.boardWatchesSeq.Add(1)
	go func() {
		if sh.closed.Load() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		channels, err := ade.ListChannels(ctx, allowSpawn)
		var watches []ChannelWatchSummary
		var wErr error
		var botOpts []settingsui.ChannelBotOption
		var bErr error
		if err == nil {
			watches, wErr = ade.ListChannelWatches(ctx, ChannelWatchListParams{SourceKind: "board"}, false)
			botOpts, bErr = fetchChannelBotOptions(ctx, ade.DaemonClient())
		}
		if sh.closed.Load() {
			return
		}
		sh.postSurfaceUI(func() {
			if sh.channelsSeq.Load() != seq {
				return
			}
			if err != nil {
				if sh.settingsState != nil && sh.settingsState.ChannelsError != nil {
					if errors.Is(err, errChannelClientNil) {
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
			sh.applyChannelsListUI(channels, forceHydrate)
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
						opts = append(opts, settingsui.ChannelBotOption{
							ID:     strings.TrimSpace(b.ID),
							Slug:   strings.TrimSpace(b.Slug),
							Name:   strings.TrimSpace(b.Name),
							Agent:  strings.TrimSpace(b.Agent),
							Paused: b.Paused,
						})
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
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || sh.closed.Load() {
		return
	}
	ade := sh.wb.ade
	cid := strings.TrimSpace(req.ChannelID)
	if cid == "" {
		return
	}
	if sh.settingsState != nil {
		sh.settingsState.SetChannelBusy(cid, true)
		sh.settingsState.SetChannelFeedback(cid, sh.T(i18n.KeySettingsChannelsSaving), false)
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		defaultBot := strings.TrimSpace(req.DefaultBotID)
		res, err := ade.ConfigureChannel(ctx, ChannelConfigureParams{
			ChannelID:      cid,
			Enabled:        req.Enabled,
			Settings:       req.Settings,
			Secrets:        req.Secrets,
			AllowedSenders: slices.Clone(req.AllowedSenders),
			DefaultBotID:   &defaultBot,
			BotSessionMode: strings.TrimSpace(req.BotSessionMode),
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
				msg := strings.TrimSpace(res.Message)
				if msg == "" {
					msg = sh.T(i18n.KeySettingsChannelsSaved)
				}
				sh.settingsState.SetChannelFeedback(cid, msg, false)
			}
			sh.refreshChannelsAsync(false, true)
		})
	}()
}

func (sh *Shell) testChannelConnectionAsync(req settingsui.ChannelTestRequest) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || sh.closed.Load() {
		return
	}
	ade := sh.wb.ade
	cid := strings.TrimSpace(req.ChannelID)
	if cid == "" {
		return
	}
	if sh.settingsState != nil {
		sh.settingsState.SetChannelBusy(cid, true)
		sh.settingsState.SetChannelFeedback(cid, sh.T(i18n.KeySettingsChannelsTesting), false)
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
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
				detail := strings.TrimSpace(res.Error)
				if detail == "" {
					detail = strings.TrimSpace(res.Message)
				}
				sh.settingsState.SetChannelFeedback(cid, sh.Tf(i18n.KeySettingsChannelsTestFailed, detail), true)
				return
			}
			var msg string
			if res.LatencyMs > 0 {
				msg = sh.Tf(i18n.KeySettingsChannelsTestOk, res.LatencyMs)
			} else if m := strings.TrimSpace(res.Message); m != "" {
				msg = m
			} else {
				msg = sh.T(i18n.KeySettingsChannelsTestOkSimple)
			}
			sh.settingsState.SetChannelFeedback(cid, msg, false)
		})
	}()
}

func (sh *Shell) createChannelPairingAsync(channelID string) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || sh.closed.Load() {
		return
	}
	ade := sh.wb.ade
	cid := strings.TrimSpace(channelID)
	if cid == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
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
	}()
}

func (sh *Shell) startBoardRemoteSyncAsync(board bothome.BoardRecord, channelID, externalThreadID string) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || sh.closed.Load() {
		return
	}
	ade := sh.wb.ade
	cid := strings.TrimSpace(channelID)
	bid := strings.TrimSpace(board.ID)
	if cid == "" || bid == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_, err := ade.StartChannelWatch(ctx, ChannelWatchStartParams{
			ChannelID:        cid,
			SourceKind:       "board",
			SourceID:         bid,
			ExternalThreadID: strings.TrimSpace(externalThreadID),
		})
		if err != nil || sh.closed.Load() {
			return
		}
		sh.refreshChannelsAsync(false, false)
	}()
}

func (sh *Shell) stopBoardRemoteSyncAsync(board bothome.BoardRecord, watchID, channelID string) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || sh.closed.Load() {
		return
	}
	ade := sh.wb.ade
	bid := strings.TrimSpace(board.ID)
	if bid == "" && strings.TrimSpace(watchID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_, err := ade.StopChannelWatch(ctx, ChannelWatchStopParams{
			WatchID:    strings.TrimSpace(watchID),
			ChannelID:  strings.TrimSpace(channelID),
			SourceKind: "board",
			SourceID:   bid,
		})
		if err != nil || sh.closed.Load() {
			return
		}
		sh.refreshChannelsAsync(false, false)
	}()
}

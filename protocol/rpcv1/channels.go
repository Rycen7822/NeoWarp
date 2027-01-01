package rpcv1

import "github.com/Rycen7822/NeoWarp/protocol/channelv1"

const (
	MethodChannelList          = "channel.list"
	MethodChannelConfigure     = "channel.configure"
	MethodChannelTest          = "channel.test"
	MethodChannelPairingCreate = "channel.pairing.create"
	MethodChannelWatchStart    = "channel.watch.start"
	MethodChannelWatchStop     = "channel.watch.stop"
	MethodChannelWatchList     = "channel.watch.list"
	MethodChannelStatusEvent   = "channel.status"
)

// ChannelSummary describes one discovered channel plugin and its live configuration and status.
type ChannelSummary struct {
	ID                  string                  `json:"id"`
	DisplayName         string                  `json:"display_name"`
	Enabled             bool                    `json:"enabled"`
	State               string                  `json:"state"`
	StatusMessage       string                  `json:"status_message,omitempty"`
	LatencyMs           int64                   `json:"latency_ms,omitempty"`
	Capabilities        channelv1.Capabilities  `json:"capabilities"`
	Limits              channelv1.Limits        `json:"limits"`
	ConfigSchema        []channelv1.ConfigField `json:"config_schema,omitempty"`
	Settings            map[string]any          `json:"settings,omitempty"`
	ConfiguredSecrets   []string                `json:"configured_secrets,omitempty"`
	AllowedSenders      []string                `json:"allowed_senders,omitempty"`
	DefaultBotID        string                  `json:"default_bot_id,omitempty"`
	BotSessionMode      string                  `json:"bot_session_mode,omitempty"`
	ReplyTimeoutMinutes int                     `json:"reply_timeout_minutes,omitempty"`
	ActiveWatches       int                     `json:"active_watches"`
}

// ChannelListResult is the response payload for channel.list.
type ChannelListResult struct {
	Channels []ChannelSummary `json:"channels"`
}

// ChannelConfigureParams configures a channel plugin, sealing secrets and updating settings.
type ChannelConfigureParams struct {
	ChannelID           string            `json:"channel_id"`
	Enabled             bool              `json:"enabled"`
	Settings            map[string]any    `json:"settings,omitempty"`
	Secrets             map[string]string `json:"secrets,omitempty"`
	AllowedSenders      []string          `json:"allowed_senders,omitempty"`
	DefaultBotID        *string           `json:"default_bot_id,omitempty"`
	BotSessionMode      string            `json:"bot_session_mode,omitempty"`
	ReplyTimeoutMinutes int               `json:"reply_timeout_minutes,omitempty"`
}

// ChannelConfigureResult reports the immediate outcome of channel.configure.
type ChannelConfigureResult struct {
	OK      bool   `json:"ok"`
	State   string `json:"state,omitempty"`
	Message string `json:"message,omitempty"`
}

// ChannelTestParams supplies candidate settings and secrets for channel.test.
type ChannelTestParams struct {
	ChannelID string            `json:"channel_id"`
	Settings  map[string]any    `json:"settings,omitempty"`
	Secrets   map[string]string `json:"secrets,omitempty"`
}

// ChannelTestResult reports channel connectivity test outcomes.
type ChannelTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
	Message   string `json:"message,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ChannelPairingCreateParams requests a one-time /bind pairing code for channel_id.
type ChannelPairingCreateParams struct {
	ChannelID string `json:"channel_id"`
}

// ChannelPairingCreateResult returns a 6-digit pairing code and its RFC3339 expiry.
type ChannelPairingCreateResult struct {
	Code      string `json:"code"`
	ExpiresAt string `json:"expires_at"`
}

// ChannelWatchStartParams starts syncing a board, widget, or adhoc surface to a remote thread.
type ChannelWatchStartParams struct {
	ChannelID        string `json:"channel_id"`
	SourceKind       string `json:"source_kind"`
	SourceID         string `json:"source_id"`
	ExternalThreadID string `json:"external_thread_id"`
	RefreshSec       int    `json:"refresh_sec,omitempty"`
}

// ChannelWatchStartResult returns the created or active watch handle.
type ChannelWatchStartResult struct {
	WatchID          string `json:"watch_id"`
	ExternalThreadID string `json:"external_thread_id"`
	Active           bool   `json:"active"`
}

// ChannelWatchStopParams stops one watch by watch_id or all watches matching channel/source filters.
type ChannelWatchStopParams struct {
	WatchID    string `json:"watch_id,omitempty"`
	ChannelID  string `json:"channel_id,omitempty"`
	SourceKind string `json:"source_kind,omitempty"`
	SourceID   string `json:"source_id,omitempty"`
}

// ChannelWatchStopResult reports how many surface watches were stopped.
type ChannelWatchStopResult struct {
	OK      bool `json:"ok"`
	Stopped int  `json:"stopped"`
}

// ChannelWatchListParams filters active watches by optional channel_id, source_kind, or source_id.
type ChannelWatchListParams struct {
	ChannelID  string `json:"channel_id,omitempty"`
	SourceKind string `json:"source_kind,omitempty"`
	SourceID   string `json:"source_id,omitempty"`
}

// ChannelWatchSummary describes one persisted remote surface watch.
type ChannelWatchSummary struct {
	WatchID          string `json:"watch_id"`
	ChannelID        string `json:"channel_id"`
	SourceKind       string `json:"source_kind"`
	SourceID         string `json:"source_id"`
	ExternalThreadID string `json:"external_thread_id"`
	RefreshSec       int    `json:"refresh_sec"`
	Paused           bool   `json:"paused"`
	UpdatedAt        string `json:"updated_at"`
}

// ChannelWatchListResult is the response payload for channel.watch.list.
type ChannelWatchListResult struct {
	Watches []ChannelWatchSummary `json:"watches"`
}

// ChannelStatusEvent is published on event topic "channel" with type "channel.status".
type ChannelStatusEvent struct {
	ChannelID     string `json:"channel_id"`
	State         string `json:"state"`
	StatusMessage string `json:"status_message,omitempty"`
	LatencyMs     int64  `json:"latency_ms,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

package channelv1

import "encoding/json"

// JSON-RPC 2.0 method and notification names for the channel.v1 wire protocol.
const (
	MethodChannelInitialize = "channel.initialize"
	MethodChannelConfigure  = "channel.configure"
	MethodChannelTest       = "channel.test"
	MethodSurfacePublish    = "surface.publish"
	MethodSurfaceUpdate     = "surface.update"
	MethodSurfaceAlert      = "surface.alert"
	MethodChatReply         = "chat.reply"
	MethodApprovalPrompt    = "approval.prompt"
	MethodChannelShutdown   = "channel.shutdown"

	NotificationChannelStatus = "channel.status"
	MethodInboundMessage      = "inbound.message"
	MethodInboundAction       = "inbound.action"
	MethodHostCapturePreview  = "host.capture_preview"

	MaxInboundAttachmentBytes      int64 = 25 << 20
	MaxInboundTotalAttachmentBytes int64 = 25 << 20
	MaxChannelRPCFrameBytes              = 48 << 20
)

// ConnectionState describes the plugin's live transport state reported via channel.status.
type ConnectionState string

const (
	StateDisconnected ConnectionState = "disconnected"
	StateConnecting   ConnectionState = "connecting"
	StateConnected    ConnectionState = "connected"
	StateError        ConnectionState = "error"
)

// Valid reports whether s is a recognized ConnectionState.
func (s ConnectionState) Valid() bool {
	switch s {
	case StateDisconnected, StateConnecting, StateConnected, StateError:
		return true
	default:
		return false
	}
}

// AlertSeverity classifies standalone surface.alert notifications.
type AlertSeverity string

const (
	AlertInfo     AlertSeverity = "info"
	AlertWarn     AlertSeverity = "warn"
	AlertError    AlertSeverity = "error"
	AlertCritical AlertSeverity = "critical"
)

// ChatReplyPhase identifies streaming lifecycle stages for chat.reply calls.
type ChatReplyPhase string

const (
	ChatReplyStart  ChatReplyPhase = "start"
	ChatReplyDelta  ChatReplyPhase = "delta"
	ChatReplyFinish ChatReplyPhase = "finish"
	ChatReplyError  ChatReplyPhase = "error"
)

// InitializeParams is sent by the host during channel.initialize handshake.
type InitializeParams struct {
	ProtocolVersion int    `json:"protocol_version"`
	Client          string `json:"client"`
	ClientVersion   string `json:"client_version,omitempty"`
}

// InitializeResult is returned by a channel plugin in response to channel.initialize.
type InitializeResult struct {
	ProtocolVersion int          `json:"protocol_version"`
	PluginID        string       `json:"plugin_id,omitempty"`
	PluginVersion   string       `json:"plugin_version,omitempty"`
	Capabilities    Capabilities `json:"capabilities,omitempty"`
	Limits          Limits       `json:"limits,omitempty"`
}

// ConfigureParams delivers non-secret settings and memory-only unsealed secrets to a plugin.
type ConfigureParams struct {
	Enabled  bool              `json:"enabled"`
	Settings map[string]any    `json:"settings,omitempty"`
	Secrets  map[string]string `json:"secrets,omitempty"`
}

// ConfigureResult reports the immediate outcome of channel.configure.
type ConfigureResult struct {
	OK      bool            `json:"ok"`
	State   ConnectionState `json:"state,omitempty"`
	Message string          `json:"message,omitempty"`
}

// TestParams supplies candidate settings and secrets for connectivity verification.
type TestParams struct {
	Settings map[string]any    `json:"settings,omitempty"`
	Secrets  map[string]string `json:"secrets,omitempty"`
}

// TestResult reports channel.test connectivity check outcomes.
type TestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
	BotName   string `json:"bot_name,omitempty"`
	Message   string `json:"message,omitempty"`
	Error     string `json:"error,omitempty"`
}

// SurfacePublishParams requests initial publication of a SurfaceSnapshot to a remote thread.
type SurfacePublishParams struct {
	SurfaceID        string          `json:"surface_id"`
	ExternalThreadID string          `json:"external_thread_id"`
	Snapshot         SurfaceSnapshot `json:"snapshot"`
}

// SurfacePublishResult returns the opaque external_ref persisted by the host.
type SurfacePublishResult struct {
	ExternalRef json.RawMessage `json:"external_ref"`
}

// SurfaceUpdateParams requests an in-place update of a previously published surface.
type SurfaceUpdateParams struct {
	SurfaceID        string          `json:"surface_id"`
	ExternalThreadID string          `json:"external_thread_id"`
	ExternalRef      json.RawMessage `json:"external_ref"`
	Snapshot         SurfaceSnapshot `json:"snapshot"`
}

// SurfaceUpdateResult returns the updated opaque external_ref (including after rollover).
type SurfaceUpdateResult struct {
	ExternalRef json.RawMessage `json:"external_ref,omitempty"`
	RolledOver  bool            `json:"rolled_over,omitempty"`
}

// SurfaceAlertParams sends a standalone anomaly or completion alert to a thread.
type SurfaceAlertParams struct {
	SurfaceID        string          `json:"surface_id"`
	ExternalThreadID string          `json:"external_thread_id"`
	ExternalRef      json.RawMessage `json:"external_ref,omitempty"`
	Severity         AlertSeverity   `json:"severity"`
	Title            string          `json:"title"`
	Message          string          `json:"message"`
	Code             string          `json:"code,omitempty"`
	Timestamp        string          `json:"timestamp,omitempty"`
}

// SurfaceAlertResult confirms alert delivery and optional external reference metadata.
type SurfaceAlertResult struct {
	Delivered   bool            `json:"delivered"`
	ExternalRef json.RawMessage `json:"external_ref,omitempty"`
}

// ChatReplyParams streams or finalizes an assistant reply to a remote thread.
type ChatReplyParams struct {
	ReplyID          string          `json:"reply_id"`
	ExternalThreadID string          `json:"external_thread_id"`
	ExternalRef      json.RawMessage `json:"external_ref,omitempty"`
	Phase            ChatReplyPhase  `json:"phase"`
	Text             string          `json:"text,omitempty"`
	Error            string          `json:"error,omitempty"`
}

// ChatReplyResult returns the opaque reply reference for subsequent streaming phases.
type ChatReplyResult struct {
	ExternalRef json.RawMessage `json:"external_ref,omitempty"`
}

// ApprovalPromptParams prompts a remote authorized user to approve or deny a risky action.
type ApprovalPromptParams struct {
	ApprovalID       string         `json:"approval_id"`
	ExternalThreadID string         `json:"external_thread_id"`
	Title            string         `json:"title"`
	Summary          string         `json:"summary"`
	RiskLevel        string         `json:"risk_level,omitempty"`
	ActionID         string         `json:"action_id,omitempty"`
	Params           map[string]any `json:"params,omitempty"`
	ExpiresAt        string         `json:"expires_at,omitempty"`
}

// ApprovalPromptResult returns the opaque reference for a posted approval prompt.
type ApprovalPromptResult struct {
	ExternalRef json.RawMessage `json:"external_ref,omitempty"`
}

// ShutdownParams instructs a channel plugin to disconnect cleanly before exit.
type ShutdownParams struct {
	Reason    string `json:"reason,omitempty"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// ShutdownResult acknowledges graceful plugin shutdown.
type ShutdownResult struct {
	OK bool `json:"ok"`
}

// ChannelStatusNotification is sent from plugin to host when connectivity state changes.
type ChannelStatusNotification struct {
	State     ConnectionState `json:"state"`
	LatencyMs int64           `json:"latency_ms,omitempty"`
	Error     string          `json:"error,omitempty"`
	Details   string          `json:"details,omitempty"`
	Timestamp string          `json:"timestamp,omitempty"`
}

// InboundAttachment carries a downloaded media attachment forwarded from a remote channel.
type InboundAttachment struct {
	Name       string `json:"name,omitempty"`
	MimeType   string `json:"mime_type,omitempty"`
	DataBase64 string `json:"data_base64,omitempty"`
	ByteLength int64  `json:"byte_length,omitempty"`
}

// InboundMessageParams forwards a user message from a remote channel to the host.
type InboundMessageParams struct {
	EventID     string              `json:"event_id"`
	ThreadID    string              `json:"thread_id"`
	SenderID    string              `json:"sender_id"`
	SenderName  string              `json:"sender_name,omitempty"`
	Text        string              `json:"text"`
	Attachments []InboundAttachment `json:"attachments,omitempty"`
	IsGroup     bool                `json:"is_group,omitempty"`
	Mentioned   bool                `json:"mentioned,omitempty"`
	Timestamp   string              `json:"timestamp,omitempty"`
}

// InboundMessageResult returns the host's routing decision and optional synchronous reply.
type InboundMessageResult struct {
	Accepted  bool   `json:"accepted"`
	ReplyText string `json:"reply_text,omitempty"`
	Error     string `json:"error,omitempty"`
}

// InboundActionParams forwards a card button or form interaction from a plugin to the host.
type InboundActionParams struct {
	EventID    string         `json:"event_id"`
	ThreadID   string         `json:"thread_id"`
	SurfaceID  string         `json:"surface_id,omitempty"`
	ActionID   string         `json:"action_id"`
	SenderID   string         `json:"sender_id"`
	FormValues map[string]any `json:"form_values,omitempty"`
	Params     map[string]any `json:"params,omitempty"`
	Timestamp  string         `json:"timestamp,omitempty"`
}

// InboundActionResult returns an immediate (<1.5s) acknowledgement or confirmation prompt.
type InboundActionResult struct {
	OK             bool   `json:"ok"`
	Toast          string `json:"toast,omitempty"`
	NeedsConfirm   bool   `json:"needs_confirm,omitempty"`
	ConfirmToken   string `json:"confirm_token,omitempty"`
	ConfirmTitle   string `json:"confirm_title,omitempty"`
	ConfirmMessage string `json:"confirm_message,omitempty"`
	Error          string `json:"error,omitempty"`
}

// CapturePreviewParams requests offscreen PNG rendering of a complex visual source.
type CapturePreviewParams struct {
	Kind       string `json:"kind"`
	Source     string `json:"source"`
	SourceHash string `json:"source_hash,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Theme      string `json:"theme,omitempty"`
}

// CapturePreviewResult returns a base64-encoded PNG image or an unavailability reason.
type CapturePreviewResult struct {
	Available bool   `json:"available"`
	MIMEType  string `json:"mime_type,omitempty"`
	PNGBase64 string `json:"png_base64,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

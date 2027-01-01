// Package main implements the standalone Feishu channel plugin speaking channel.v1 JSON-RPC 2.0 over stdio.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// ProtocolVersion is the channel.v1 wire protocol version implemented by this plugin.
	ProtocolVersion = 1
	// PluginID is the canonical channel identifier for this plugin.
	PluginID = "feishu"
	// PluginVersion is the semantic version reported in channel.initialize.
	PluginVersion = "0.1.0"

	defaultMaxLineBytes            = 48 << 20
	maxInboundAttachmentBytes      = int64(25 << 20)
	maxInboundTotalAttachmentBytes = int64(25 << 20)
)

// ErrWireClosed is returned when the stdio JSON-RPC peer has been closed.
var ErrWireClosed = errors.New("feishu: wire peer closed")

// RPCError is a standard JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error formats the RPC error for Go callers.
func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

// Capabilities declares the features supported by the Feishu channel plugin.
type Capabilities struct {
	RealtimeSurface bool `json:"realtime_surface"`
	NativeChart     bool `json:"native_chart"`
	StreamingChat   bool `json:"streaming_chat"`
	ImageUpload     bool `json:"image_upload"`
	ApprovalCard    bool `json:"approval_card"`
}

// Limits advertises the plugin's operational budgets to the host.
type Limits struct {
	MinUpdateIntervalMS int `json:"min_update_interval_ms"`
	MaxChartPoints      int `json:"max_chart_points"`
	MaxChartsPerSurface int `json:"max_charts_per_surface"`
	MaxTablesPerSurface int `json:"max_tables_per_surface"`
}

// InitializeParams carries the host handshake metadata.
type InitializeParams struct {
	ProtocolVersion int    `json:"protocol_version"`
	Client          string `json:"client,omitempty"`
	ClientVersion   string `json:"client_version,omitempty"`
	HostVersion     string `json:"host_version,omitempty"`
}

// InitializeResult reports plugin identity, protocol version, capabilities, and limits.
type InitializeResult struct {
	ProtocolVersion int          `json:"protocol_version"`
	ID              string       `json:"id"`
	PluginID        string       `json:"plugin_id"`
	PluginVersion   string       `json:"plugin_version"`
	DisplayName     string       `json:"display_name"`
	Version         string       `json:"version"`
	Capabilities    Capabilities `json:"capabilities"`
	Limits          Limits       `json:"limits"`
}

// ConfigureParams delivers channel enablement, non-secret settings, and in-memory secrets.
type ConfigureParams struct {
	Enabled  bool              `json:"enabled"`
	Settings map[string]any    `json:"settings,omitempty"`
	Secrets  map[string]string `json:"secrets,omitempty"`
}

// ConfigureResult acknowledges configuration application and reports connection status.
type ConfigureResult struct {
	OK      bool   `json:"ok"`
	State   string `json:"state"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

// TestParams optionally supplies override settings and secrets for connectivity testing.
type TestParams struct {
	Settings map[string]any    `json:"settings,omitempty"`
	Secrets  map[string]string `json:"secrets,omitempty"`
}

// TestResult reports connectivity test status and round-trip latency.
type TestResult struct {
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	Message   string `json:"message,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ShutdownParams requests graceful shutdown of external connections.
type ShutdownParams struct {
	Reason    string `json:"reason,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

// ShutdownResult confirms graceful plugin shutdown.
type ShutdownResult struct {
	OK bool `json:"ok"`
}

// ChannelStatusNotification reports live plugin connection state to the host.
type ChannelStatusNotification struct {
	State     string `json:"state"`
	Status    string `json:"status,omitempty"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Error     string `json:"error,omitempty"`
	Details   string `json:"details,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// SurfaceSnapshot is the platform-agnostic declarative UI IR received from the host.
type SurfaceSnapshot struct {
	SurfaceID   string         `json:"surface_id"`
	Title       string         `json:"title"`
	Subtitle    string         `json:"subtitle,omitempty"`
	Status      string         `json:"status,omitempty"`
	Revision    int64          `json:"revision"`
	UpdatedAt   string         `json:"updated_at,omitempty"`
	ContentHash string         `json:"content_hash,omitempty"`
	Blocks      []SurfaceBlock `json:"blocks"`
}

// SurfaceBlock represents one typed declarative block inside a SurfaceSnapshot.
type SurfaceBlock struct {
	NodeID      string               `json:"node_id"`
	Kind        string               `json:"kind"`
	Priority    int                  `json:"priority,omitempty"`
	Metrics     *MetricRowBlock      `json:"metrics,omitempty"`
	Progress    *ProgressBlock       `json:"progress,omitempty"`
	Markdown    *MarkdownBlock       `json:"markdown,omitempty"`
	Collapsible *CollapsibleBlock    `json:"collapsible,omitempty"`
	Table       *TableBlock          `json:"table,omitempty"`
	Chart       *ChartBlock          `json:"chart,omitempty"`
	Visual      *VisualFallbackBlock `json:"visual,omitempty"`
	Form        *FormBlock           `json:"form,omitempty"`
	Actions     *ActionsBlock        `json:"actions,omitempty"`
}

// MetricItem represents a single KPI metric card.
type MetricItem struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Delta string `json:"delta,omitempty"`
	Tone  string `json:"tone,omitempty"`
}

// MetricRowBlock holds a horizontal row of metric items and accepts array or object JSON.
type MetricRowBlock struct {
	Items []MetricItem `json:"items"`
}

// UnmarshalJSON accepts either an array of MetricItem or an object with items.
func (m *MetricRowBlock) UnmarshalJSON(data []byte) error {
	trimmed, ok := trimJSON(data)
	if !ok {
		return nil
	}
	if trimmed[0] == '[' {
		var items []MetricItem
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return err
		}
		m.Items = items
		return nil
	}
	type alias MetricRowBlock
	var obj alias
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*m = MetricRowBlock(obj)
	return nil
}

// ProgressBlock describes a progress indicator with optional current/total and ETA.
type ProgressBlock struct {
	Label   string  `json:"label,omitempty"`
	Percent float64 `json:"percent"`
	Current any     `json:"current,omitempty"`
	Total   any     `json:"total,omitempty"`
	Unit    string  `json:"unit,omitempty"`
	ETA     string  `json:"eta,omitempty"`
	Status  string  `json:"status,omitempty"`
}

// MarkdownBlock holds markdown content and accepts either string or object JSON.
type MarkdownBlock struct {
	Title   string `json:"title,omitempty"`
	Content string `json:"content"`
	Tone    string `json:"tone,omitempty"`
	IsLog   bool   `json:"is_log,omitempty"`
}

// UnmarshalJSON accepts either a plain JSON string or a structured MarkdownBlock object.
func (m *MarkdownBlock) UnmarshalJSON(data []byte) error {
	trimmed, ok := trimJSON(data)
	if !ok {
		return nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return err
		}
		m.Content = text
		return nil
	}
	type alias struct {
		Title   string `json:"title,omitempty"`
		Content string `json:"content,omitempty"`
		Text    string `json:"text,omitempty"`
		Tone    string `json:"tone,omitempty"`
		IsLog   bool   `json:"is_log,omitempty"`
	}
	var obj alias
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	m.Title = obj.Title
	m.Content = obj.Content
	if m.Content == "" {
		m.Content = obj.Text
	}
	m.Tone = obj.Tone
	m.IsLog = obj.IsLog
	return nil
}

// CollapsibleBlock wraps child blocks inside an expandable container.
type CollapsibleBlock struct {
	Title    string         `json:"title"`
	Expanded bool           `json:"expanded,omitempty"`
	Children []SurfaceBlock `json:"children,omitempty"`
	IsLog    bool           `json:"is_log,omitempty"`
}

// TableColumn describes one column of a TableBlock.
type TableColumn struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Align string `json:"align,omitempty"`
}

// TableBlock represents tabular data accepting positional string rows or keyed map rows.
type TableBlock struct {
	Title     string           `json:"title,omitempty"`
	Columns   []TableColumn    `json:"columns"`
	Rows      []map[string]any `json:"rows"`
	TotalRows int              `json:"total_rows,omitempty"`
}

// UnmarshalJSON accepts rows formatted as [][]string (channelv1) or []map[string]any.
func (t *TableBlock) UnmarshalJSON(data []byte) error {
	type rawTable struct {
		Title     string            `json:"title,omitempty"`
		Columns   []TableColumn     `json:"columns"`
		Rows      []json.RawMessage `json:"rows"`
		TotalRows int               `json:"total_rows,omitempty"`
	}
	var rt rawTable
	if err := json.Unmarshal(data, &rt); err != nil {
		return err
	}
	t.Title = rt.Title
	t.Columns = rt.Columns
	t.TotalRows = rt.TotalRows
	t.Rows = make([]map[string]any, 0, len(rt.Rows))
	for _, rawRow := range rt.Rows {
		trimmed, ok := trimJSON(rawRow)
		if !ok {
			continue
		}
		if trimmed[0] == '[' {
			var cells []any
			if err := json.Unmarshal(trimmed, &cells); err != nil {
				return err
			}
			rowMap := make(map[string]any, len(rt.Columns))
			for idx, col := range rt.Columns {
				key := firstNonEmpty(col.Key, fmt.Sprintf("col_%d", idx))
				if idx < len(cells) {
					rowMap[key] = cells[idx]
				} else {
					rowMap[key] = ""
				}
			}
			t.Rows = append(t.Rows, rowMap)
			continue
		}
		var rowMap map[string]any
		if err := json.Unmarshal(trimmed, &rowMap); err != nil {
			return err
		}
		t.Rows = append(t.Rows, rowMap)
	}
	return nil
}

// ChartPoint represents one data point in a chart series.
type ChartPoint struct {
	X     any     `json:"x"`
	Y     float64 `json:"y"`
	Label string  `json:"label,omitempty"`
	Alert bool    `json:"alert,omitempty"`
}

// ChartSeries holds one named series of numeric points.
type ChartSeries struct {
	Name   string       `json:"name"`
	Points []ChartPoint `json:"points"`
	Color  string       `json:"color,omitempty"`
}

// ChartBlock represents a declarative chart in Surface IR.
type ChartBlock struct {
	Title      string         `json:"title,omitempty"`
	ChartType  string         `json:"chart_type"`
	XLabel     string         `json:"x_label,omitempty"`
	YLabel     string         `json:"y_label,omitempty"`
	Series     []ChartSeries  `json:"series"`
	MaxPoints  int            `json:"max_points,omitempty"`
	CustomSpec map[string]any `json:"custom_spec,omitempty"`
}

// VisualFallbackBlock represents a complex graphic that can optionally render as a PNG preview.
type VisualFallbackBlock struct {
	Kind        string `json:"kind"`
	Title       string `json:"title,omitempty"`
	Source      string `json:"source"`
	SourceHash  string `json:"source_hash"`
	TextSummary string `json:"text_summary,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
}

// FormOption represents one selectable choice in a form select field.
type FormOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// UnmarshalJSON accepts either a plain string option (channelv1) or a {label,value} object.
func (o *FormOption) UnmarshalJSON(data []byte) error {
	trimmed, ok := trimJSON(data)
	if !ok {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		o.Label = s
		o.Value = s
		return nil
	}
	type alias FormOption
	var obj alias
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*o = FormOption(obj)
	return nil
}

// FormField represents one interactive input field in a FormBlock.
type FormField struct {
	Name         string       `json:"name"`
	Label        string       `json:"label,omitempty"`
	Kind         string       `json:"kind,omitempty"`
	Type         string       `json:"type,omitempty"`
	Placeholder  string       `json:"placeholder,omitempty"`
	Default      any          `json:"default,omitempty"`
	DefaultValue any          `json:"default_value,omitempty"`
	Required     bool         `json:"required,omitempty"`
	Options      []FormOption `json:"options,omitempty"`
}

// EffectiveKind returns the normalized field type from either Type (channelv1) or Kind.
func (f FormField) EffectiveKind() string {
	return firstNonEmpty(f.Type, f.Kind)
}

// EffectiveDefault returns the field's default value from DefaultValue (channelv1) or Default.
func (f FormField) EffectiveDefault() any {
	if f.DefaultValue != nil {
		return f.DefaultValue
	}
	return f.Default
}

// FormBlock describes an interactive form with fields and a submit action.
type FormBlock struct {
	FormID      string         `json:"form_id,omitempty"`
	Name        string         `json:"name,omitempty"`
	Title       string         `json:"title,omitempty"`
	SubmitLabel string         `json:"submit_label,omitempty"`
	ActionID    string         `json:"action_id"`
	Fields      []FormField    `json:"fields"`
	Params      map[string]any `json:"params,omitempty"`
}

// ActionButton describes a clickable card button.
type ActionButton struct {
	ActionID        string         `json:"action_id"`
	Label           string         `json:"label"`
	Style           string         `json:"style,omitempty"`
	RequiresConfirm bool           `json:"requires_confirm,omitempty"`
	ConfirmTitle    string         `json:"confirm_title,omitempty"`
	ConfirmMessage  string         `json:"confirm_message,omitempty"`
	ConfirmText     string         `json:"confirm_text,omitempty"`
	Params          map[string]any `json:"params,omitempty"`
}

// ActionsBlock groups quick-action buttons and accepts buttons, items, or array JSON.
type ActionsBlock struct {
	Items []ActionButton `json:"items"`
}

// UnmarshalJSON accepts a JSON array or an object with buttons (channelv1) or items.
func (a *ActionsBlock) UnmarshalJSON(data []byte) error {
	trimmed, ok := trimJSON(data)
	if !ok {
		return nil
	}
	if trimmed[0] == '[' {
		var items []ActionButton
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return err
		}
		a.Items = items
		return nil
	}
	var obj struct {
		Buttons []ActionButton `json:"buttons"`
		Items   []ActionButton `json:"items"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	if len(obj.Buttons) > 0 {
		a.Items = obj.Buttons
	} else {
		a.Items = obj.Items
	}
	return nil
}

// SurfacePublishParams requests initial publication of a monitoring surface card.
type SurfacePublishParams struct {
	SurfaceID        string          `json:"surface_id"`
	ThreadID         string          `json:"thread_id,omitempty"`
	ExternalThreadID string          `json:"external_thread_id,omitempty"`
	ReceiveIDType    string          `json:"receive_id_type,omitempty"`
	Snapshot         SurfaceSnapshot `json:"snapshot"`
}

// TargetThread returns the resolved external chat or receiver ID.
func (p SurfacePublishParams) TargetThread() string {
	return firstNonEmpty(p.ExternalThreadID, p.ThreadID)
}

// SurfaceUpdateParams requests an in-place update of a published monitoring card.
type SurfaceUpdateParams struct {
	SurfaceID        string          `json:"surface_id"`
	ThreadID         string          `json:"thread_id,omitempty"`
	ExternalThreadID string          `json:"external_thread_id,omitempty"`
	ReceiveIDType    string          `json:"receive_id_type,omitempty"`
	ExternalRefJSON  string          `json:"external_ref_json,omitempty"`
	ExternalRef      json.RawMessage `json:"external_ref,omitempty"`
	Snapshot         SurfaceSnapshot `json:"snapshot"`
}

// TargetThread returns the resolved external chat or receiver ID.
func (p SurfaceUpdateParams) TargetThread() string {
	return firstNonEmpty(p.ExternalThreadID, p.ThreadID)
}

// RawExternalRef returns the opaque external reference payload as a JSON string.
func (p SurfaceUpdateParams) RawExternalRef() string {
	return resolveRefPayload(p.ExternalRefJSON, p.ExternalRef)
}

// SurfaceRefResult returns the updated opaque external reference after publish or update.
type SurfaceRefResult struct {
	ExternalRefJSON string          `json:"external_ref_json"`
	ExternalRef     json.RawMessage `json:"external_ref,omitempty"`
	CardID          string          `json:"card_id,omitempty"`
	MessageID       string          `json:"message_id,omitempty"`
	Sequence        int32           `json:"sequence"`
	RolledOver      bool            `json:"rolled_over,omitempty"`
}

// SurfaceAlertParams requests a standalone anomaly alert card in the target thread.
type SurfaceAlertParams struct {
	SurfaceID        string          `json:"surface_id"`
	ThreadID         string          `json:"thread_id,omitempty"`
	ExternalThreadID string          `json:"external_thread_id,omitempty"`
	ReceiveIDType    string          `json:"receive_id_type,omitempty"`
	Severity         string          `json:"severity,omitempty"`
	Title            string          `json:"title"`
	Message          string          `json:"message"`
	Code             string          `json:"code,omitempty"`
	Timestamp        string          `json:"timestamp,omitempty"`
	Metric           string          `json:"metric,omitempty"`
	Value            string          `json:"value,omitempty"`
	ExternalRefJSON  string          `json:"external_ref_json,omitempty"`
	ExternalRef      json.RawMessage `json:"external_ref,omitempty"`
}

// TargetThread returns the resolved external chat or receiver ID.
func (p SurfaceAlertParams) TargetThread() string {
	return firstNonEmpty(p.ExternalThreadID, p.ThreadID)
}

// SurfaceAlertResult returns identifiers for the sent alert card.
type SurfaceAlertResult struct {
	Delivered   bool            `json:"delivered"`
	CardID      string          `json:"card_id"`
	MessageID   string          `json:"message_id"`
	ExternalRef json.RawMessage `json:"external_ref,omitempty"`
}

// ChatReplyParams requests creating, streaming, or closing a chat reply card.
type ChatReplyParams struct {
	ThreadID         string          `json:"thread_id,omitempty"`
	ExternalThreadID string          `json:"external_thread_id,omitempty"`
	ReceiveIDType    string          `json:"receive_id_type,omitempty"`
	ReplyToMessageID string          `json:"reply_to_message_id,omitempty"`
	Phase            string          `json:"phase"`
	Text             string          `json:"text"`
	Error            string          `json:"error,omitempty"`
	ExternalRefJSON  string          `json:"external_ref_json,omitempty"`
	ExternalRef      json.RawMessage `json:"external_ref,omitempty"`
}

// TargetThread returns the resolved external chat or receiver ID.
func (p ChatReplyParams) TargetThread() string {
	return firstNonEmpty(p.ExternalThreadID, p.ThreadID)
}

// RawExternalRef returns the opaque external reference payload as a JSON string.
func (p ChatReplyParams) RawExternalRef() string {
	return resolveRefPayload(p.ExternalRefJSON, p.ExternalRef)
}

// ChatReplyResult returns updated state after a chat.reply operation.
type ChatReplyResult struct {
	ExternalRefJSON string          `json:"external_ref_json"`
	ExternalRef     json.RawMessage `json:"external_ref,omitempty"`
	CardID          string          `json:"card_id,omitempty"`
	MessageID       string          `json:"message_id,omitempty"`
	Sequence        int32           `json:"sequence"`
	StreamingClosed bool            `json:"streaming_closed,omitempty"`
	Downgraded      bool            `json:"downgraded,omitempty"`
}

// ApprovalPromptParams requests sending a high-risk operation approval card.
type ApprovalPromptParams struct {
	ApprovalID       string         `json:"approval_id"`
	SurfaceID        string         `json:"surface_id,omitempty"`
	ThreadID         string         `json:"thread_id,omitempty"`
	ExternalThreadID string         `json:"external_thread_id,omitempty"`
	ReceiveIDType    string         `json:"receive_id_type,omitempty"`
	Title            string         `json:"title,omitempty"`
	Summary          string         `json:"summary"`
	RiskLevel        string         `json:"risk_level,omitempty"`
	ActionID         string         `json:"action_id,omitempty"`
	ExpiresAt        string         `json:"expires_at,omitempty"`
	Details          string         `json:"details,omitempty"`
	ApproveActionID  string         `json:"approve_action_id,omitempty"`
	RejectActionID   string         `json:"reject_action_id,omitempty"`
	Params           map[string]any `json:"params,omitempty"`
}

// TargetThread returns the resolved external chat or receiver ID.
func (p ApprovalPromptParams) TargetThread() string {
	return firstNonEmpty(p.ExternalThreadID, p.ThreadID)
}

// ApprovalPromptResult returns identifiers for the sent approval card.
type ApprovalPromptResult struct {
	CardID          string          `json:"card_id"`
	MessageID       string          `json:"message_id"`
	ExternalRefJSON string          `json:"external_ref_json"`
	ExternalRef     json.RawMessage `json:"external_ref,omitempty"`
}

// InboundAttachment carries a downloaded media attachment forwarded from Feishu to the host.
type InboundAttachment struct {
	Name       string `json:"name,omitempty"`
	MimeType   string `json:"mime_type,omitempty"`
	DataBase64 string `json:"data_base64,omitempty"`
	ByteLength int64  `json:"byte_length,omitempty"`
}

// InboundMessageParams forwards an external chat message from Feishu to the host.
type InboundMessageParams struct {
	EventID     string              `json:"event_id"`
	ThreadID    string              `json:"thread_id"`
	MessageID   string              `json:"message_id,omitempty"`
	SenderID    string              `json:"sender_id"`
	Text        string              `json:"text"`
	Attachments []InboundAttachment `json:"attachments,omitempty"`
	IsGroup     bool                `json:"is_group"`
	Mentioned   bool                `json:"mentioned"`
	Timestamp   string              `json:"timestamp,omitempty"`
}

// InboundMessageResult carries the host routing decision and optional synchronous reply text.
type InboundMessageResult struct {
	Accepted  bool   `json:"accepted"`
	ReplyText string `json:"reply_text,omitempty"`
	Error     string `json:"error,omitempty"`
}

// InboundActionParams forwards a Feishu card interaction callback to the host.
type InboundActionParams struct {
	EventID    string         `json:"event_id"`
	SurfaceID  string         `json:"surface_id,omitempty"`
	ThreadID   string         `json:"thread_id,omitempty"`
	MessageID  string         `json:"message_id,omitempty"`
	ActionID   string         `json:"action_id"`
	SenderID   string         `json:"sender_id"`
	FormValues map[string]any `json:"form_values,omitempty"`
	Params     map[string]any `json:"params,omitempty"`
	InputValue string         `json:"input_value,omitempty"`
	Option     string         `json:"option,omitempty"`
	Timestamp  string         `json:"timestamp,omitempty"`
}

// InboundActionResult carries the host's immediate toast acknowledgement for a card callback.
type InboundActionResult struct {
	OK             bool   `json:"ok,omitempty"`
	Toast          string `json:"toast,omitempty"`
	ToastType      string `json:"toast_type,omitempty"`
	Message        string `json:"message,omitempty"`
	NeedsConfirm   bool   `json:"needs_confirm,omitempty"`
	ConfirmToken   string `json:"confirm_token,omitempty"`
	ConfirmTitle   string `json:"confirm_title,omitempty"`
	ConfirmMessage string `json:"confirm_message,omitempty"`
	Error          string `json:"error,omitempty"`
}

// CapturePreviewParams requests offscreen PNG rendering from the host desktop bridge.
type CapturePreviewParams struct {
	SurfaceID  string `json:"surface_id,omitempty"`
	NodeID     string `json:"node_id,omitempty"`
	Kind       string `json:"kind"`
	Source     string `json:"source"`
	SourceHash string `json:"source_hash"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
}

// CapturePreviewResult contains either a base64-encoded PNG or an unavailable status.
type CapturePreviewResult struct {
	Available   bool   `json:"available,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
	PNGBase64   string `json:"png_base64,omitempty"`
	MimeType    string `json:"mime_type,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Error       string `json:"error,omitempty"`
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func cloneMap[K comparable, V any](src map[K]V) map[K]V {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[K]V, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func trimJSON(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	return trimmed, true
}

func resolveRefPayload(asString string, asRaw json.RawMessage) string {
	if s := strings.TrimSpace(asString); s != "" {
		return s
	}
	trimmed, ok := trimJSON(asRaw)
	if !ok {
		return ""
	}
	if trimmed[0] == '"' {
		var unquoted string
		if err := json.Unmarshal(trimmed, &unquoted); err == nil {
			return strings.TrimSpace(unquoted)
		}
	}
	return string(trimmed)
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcCallFrame struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcNotifyFrame struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResultFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result"`
}

type rpcErrorFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   *RPCError       `json:"error"`
}

type wireCallResult struct {
	result json.RawMessage
	err    *RPCError
}

// RequestHandler processes an inbound JSON-RPC 2.0 request from the host.
type RequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError)

// WirePeer implements bidirectional NDJSON JSON-RPC 2.0 framing compatible with core/chat/adapters/jsonlrpc.
type WirePeer struct {
	r       io.Reader
	w       io.Writer
	handler RequestHandler
	writeMu sync.Mutex
	nextID  atomic.Int64

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	closed  bool
	pending map[string]chan wireCallResult
	done    chan struct{}
	reqWG   sync.WaitGroup
}

// NewWirePeer creates a stdio JSON-RPC 2.0 peer without starting its read loop.
func NewWirePeer(r io.Reader, w io.Writer, handler RequestHandler) *WirePeer {
	ctx, cancel := context.WithCancel(context.Background())
	return &WirePeer{
		r:       r,
		w:       w,
		handler: handler,
		ctx:     ctx,
		cancel:  cancel,
		pending: make(map[string]chan wireCallResult),
		done:    make(chan struct{}),
	}
}

// Run reads NDJSON frames from r until EOF, error, or Close.
func (p *WirePeer) Run() error {
	defer func() {
		p.cancel()
		p.reqWG.Wait()
		p.closePending()
		close(p.done)
	}()

	reader := bufio.NewReaderSize(p.r, 64<<10)
	for {
		line, err := readBoundedNDJSONLine(reader, defaultMaxLineBytes)
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			p.dispatchLine(trimmed)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// Close cancels active requests and prevents further outbound writes.
func (p *WirePeer) Close() {
	p.closePending()
	p.cancel()
}

func (p *WirePeer) closePending() {
	p.mu.Lock()
	p.closed = true
	for k, ch := range p.pending {
		close(ch)
		delete(p.pending, k)
	}
	p.mu.Unlock()
}

// WaitRequests waits for in-flight RPC handler goroutines to flush responses or ctx to expire.
func (p *WirePeer) WaitRequests(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		p.reqWG.Wait()
		close(done)
	}()
	if ctx == nil {
		<-done
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// Notify sends a JSON-RPC 2.0 notification to the host.
func (p *WirePeer) Notify(method string, params any) error {
	return p.sendFrame(rpcNotifyFrame{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
}

// Call invokes a JSON-RPC 2.0 method on the host and waits for its response.
func (p *WirePeer) Call(ctx context.Context, method string, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := p.nextID.Add(1)
	idKey := strconv.FormatInt(id, 10)
	ch := make(chan wireCallResult, 1)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrWireClosed
	}
	p.pending[idKey] = ch
	p.mu.Unlock()

	if err := p.sendFrame(rpcCallFrame{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}); err != nil {
		p.mu.Lock()
		delete(p.pending, idKey)
		p.mu.Unlock()
		return err
	}

	select {
	case res, ok := <-ch:
		if !ok {
			return ErrWireClosed
		}
		if res.err != nil {
			return res.err
		}
		if trimmed, ok := trimJSON(res.result); out != nil && ok {
			if err := json.Unmarshal(trimmed, out); err != nil {
				return fmt.Errorf("feishu wire: decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.pending, idKey)
		p.mu.Unlock()
		return ctx.Err()
	case <-p.done:
		return ErrWireClosed
	}
}

func (p *WirePeer) sendFrame(v any) error {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrWireClosed
	}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if _, err := p.w.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("%w: %w", ErrWireClosed, err)
	}
	return nil
}

func (p *WirePeer) dispatchLine(line []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return
	}
	rawID, hasID := trimJSON(env.ID)
	if env.Method != "" {
		if !hasID {
			return
		}
		idCopy := append(json.RawMessage(nil), rawID...)
		paramsCopy := append(json.RawMessage(nil), env.Params...)
		p.reqWG.Add(1)
		go func() {
			defer p.reqWG.Done()
			var res any
			var rpcErr *RPCError
			if p.handler != nil {
				res, rpcErr = p.handler(p.ctx, env.Method, paramsCopy)
			} else {
				rpcErr = &RPCError{Code: -32601, Message: "method not found: " + env.Method}
			}
			if rpcErr != nil {
				_ = p.sendFrame(rpcErrorFrame{JSONRPC: "2.0", ID: idCopy, Error: rpcErr})
				return
			}
			if res == nil {
				res = struct{}{}
			}
			_ = p.sendFrame(rpcResultFrame{JSONRPC: "2.0", ID: idCopy, Result: res})
		}()
		return
	}
	if !hasID {
		return
	}
	idKey := normalizeWireIDKey(rawID)
	p.mu.Lock()
	ch := p.pending[idKey]
	delete(p.pending, idKey)
	p.mu.Unlock()
	if ch != nil {
		ch <- wireCallResult{result: env.Result, err: env.Error}
	}
}

func normalizeWireIDKey(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if unq, err := strconv.Unquote(s); err == nil {
		return unq
	}
	return s
}

func readBoundedNDJSONLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf)+len(chunk) > maxBytes {
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = r.ReadSlice('\n')
			}
			return nil, err
		}
		buf = append(buf, chunk...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

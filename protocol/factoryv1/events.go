package factoryv1

import "encoding/json"

// EventKind classifies plugin-to-host factory.event notifications.
type EventKind string

const (
	EventPluginStatus    EventKind = "plugin.status"
	EventRunUpdated      EventKind = "run.updated"
	EventStageUpdated    EventKind = "stage.updated"
	EventApprovalNeeded  EventKind = "approval.needed"
	EventApprovalDecided EventKind = "approval.decided"
	EventQuotaWarning    EventKind = "quota.warning"
	EventQuotaHardStop   EventKind = "quota.hard_stop"
	EventBrakeChanged    EventKind = "brake.changed"
	EventBoardSummary    EventKind = "board.summary"
)

// Valid reports whether k is a recognized EventKind.
func (k EventKind) Valid() bool {
	switch k {
	case EventPluginStatus, EventRunUpdated, EventStageUpdated,
		EventApprovalNeeded, EventApprovalDecided, EventQuotaWarning,
		EventQuotaHardStop, EventBrakeChanged, EventBoardSummary:
		return true
	default:
		return false
	}
}

// FactoryEventNotification streams run, stage, approval, quota, and brake updates to the host.
type FactoryEventNotification struct {
	Seq         int64           `json:"seq,omitempty"`
	Kind        EventKind       `json:"kind"`
	FactoryID   string          `json:"factory_id,omitempty"`
	RunID       string          `json:"run_id,omitempty"`
	StageRunID  string          `json:"stage_run_id,omitempty"`
	ApprovalID  string          `json:"approval_id,omitempty"`
	State       ConnectionState `json:"state,omitempty"`
	Summary     string          `json:"summary,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	TimestampMs int64           `json:"timestamp_ms,omitempty"`
}

// HostAgentEventNotification forwards native host agent session deltas back to the plugin.
type HostAgentEventNotification struct {
	SessionID   string          `json:"session_id"`
	Seq         int64           `json:"seq"`
	Kind        string          `json:"kind"`
	Text        string          `json:"text,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	TimestampMs int64           `json:"timestamp_ms,omitempty"`
}

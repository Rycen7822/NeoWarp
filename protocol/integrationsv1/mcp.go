package integrationsv1

import (
	"context"
	"errors"
	"strings"
	"time"
)

// MCPTaskOwner is the mandatory durable state owner for all negotiated MCP
// async tasks. Remote MCP servers execute tools and report progress only.
const MCPTaskOwner = "neowarpd"

// MCP async task negotiation errors.
var (
	ErrInvalidMCPTask        = errors.New("integrationsv1: invalid mcp task record")
	ErrMCPStateOwnerMismatch = errors.New("integrationsv1: mcp task state must be owned by neowarpd")
	ErrInvalidMCPTransition  = errors.New("integrationsv1: invalid mcp task state transition")
	ErrInvalidMCPNegotiation = errors.New("integrationsv1: invalid mcp async negotiation request")
)

// MCPExecutionMode is the negotiated execution mode for an MCP tool call.
type MCPExecutionMode string

const (
	MCPModeSync  MCPExecutionMode = "sync"
	MCPModeAsync MCPExecutionMode = "async"
)

// Valid reports whether m is a known MCP execution mode.
func (m MCPExecutionMode) Valid() bool {
	return m == MCPModeSync || m == MCPModeAsync
}

// MCPTaskState is the neowarpd-owned lifecycle state of an MCP async task.
type MCPTaskState string

const (
	MCPTaskPending         MCPTaskState = "pending"
	MCPTaskNegotiated      MCPTaskState = "negotiated"
	MCPTaskRunning         MCPTaskState = "running"
	MCPTaskWaitingApproval MCPTaskState = "waiting_approval"
	MCPTaskCompleted       MCPTaskState = "completed"
	MCPTaskFailed          MCPTaskState = "failed"
	MCPTaskCancelled       MCPTaskState = "cancelled"
	MCPTaskOutcomeUnknown  MCPTaskState = "outcome_unknown"
)

// Valid reports whether s is a known MCP task state.
func (s MCPTaskState) Valid() bool {
	switch s {
	case MCPTaskPending, MCPTaskNegotiated, MCPTaskRunning, MCPTaskWaitingApproval,
		MCPTaskCompleted, MCPTaskFailed, MCPTaskCancelled, MCPTaskOutcomeUnknown:
		return true
	}
	return false
}

// IsTerminal reports whether s is a terminal MCP task state.
func (s MCPTaskState) IsTerminal() bool {
	return s == MCPTaskCompleted || s == MCPTaskFailed || s == MCPTaskCancelled
}

// CanTransitionMCPTask reports whether neowarpd may transition a task from -> to.
func CanTransitionMCPTask(from, to MCPTaskState) bool {
	if !from.Valid() || !to.Valid() || from.IsTerminal() {
		return false
	}
	switch from {
	case MCPTaskPending:
		return to == MCPTaskNegotiated || to == MCPTaskWaitingApproval ||
			to == MCPTaskFailed || to == MCPTaskCancelled
	case MCPTaskWaitingApproval:
		return to == MCPTaskNegotiated || to == MCPTaskCancelled || to == MCPTaskFailed
	case MCPTaskNegotiated:
		return to == MCPTaskRunning || to == MCPTaskCompleted ||
			to == MCPTaskFailed || to == MCPTaskCancelled || to == MCPTaskOutcomeUnknown
	case MCPTaskRunning:
		return to == MCPTaskRunning || to == MCPTaskCompleted ||
			to == MCPTaskFailed || to == MCPTaskCancelled || to == MCPTaskOutcomeUnknown
	case MCPTaskOutcomeUnknown:
		return to == MCPTaskCompleted || to == MCPTaskFailed || to == MCPTaskCancelled
	default:
		return false
	}
}

// MCPAsyncCapability advertises async task support during MCP negotiation.
type MCPAsyncCapability struct {
	SupportsAsyncTasks   bool          `json:"supports_async_tasks"`
	SupportsProgress     bool          `json:"supports_progress"`
	SupportsCancellation bool          `json:"supports_cancellation"`
	MinPollInterval      time.Duration `json:"min_poll_interval,omitempty"`
	MaxPollInterval      time.Duration `json:"max_poll_interval,omitempty"`
	SuggestedTTL         time.Duration `json:"suggested_ttl,omitempty"`
}

// MCPNegotiationRequest initiates async task negotiation from neowarpd to an MCP server.
type MCPNegotiationRequest struct {
	TaskID             string             `json:"task_id"`
	StateOwner         string             `json:"state_owner"`
	ServerID           string             `json:"server_id"`
	ToolName           string             `json:"tool_name"`
	OperationID        string             `json:"operation_id"`
	FenceToken         uint64             `json:"fence_token"`
	ClientCapabilities MCPAsyncCapability `json:"client_capabilities"`
	Timeout            time.Duration      `json:"timeout"`
}

// Validate checks negotiation request invariants including neowarpd ownership.
func (r MCPNegotiationRequest) Validate() error {
	if r.StateOwner != MCPTaskOwner {
		return ErrMCPStateOwnerMismatch
	}
	if strings.TrimSpace(r.TaskID) == "" || strings.TrimSpace(r.ServerID) == "" ||
		strings.TrimSpace(r.ToolName) == "" || strings.TrimSpace(r.OperationID) == "" ||
		r.FenceToken == 0 || r.Timeout <= 0 {
		return ErrInvalidMCPNegotiation
	}
	return nil
}

// MCPNegotiationResponse reports the MCP server's negotiation decision.
type MCPNegotiationResponse struct {
	Accepted        bool             `json:"accepted"`
	Mode            MCPExecutionMode `json:"mode"`
	RemoteHandle    string           `json:"remote_handle,omitempty"`
	PollInterval    time.Duration    `json:"poll_interval,omitempty"`
	ExpiresAt       time.Time        `json:"expires_at,omitempty"`
	RejectionReason string           `json:"rejection_reason,omitempty"`
}

// Validate checks negotiation response consistency.
func (r MCPNegotiationResponse) Validate() error {
	if !r.Accepted {
		if strings.TrimSpace(r.RejectionReason) == "" {
			return ErrInvalidMCPNegotiation
		}
		return nil
	}
	if !r.Mode.Valid() {
		return ErrInvalidMCPNegotiation
	}
	if r.Mode == MCPModeAsync && (strings.TrimSpace(r.RemoteHandle) == "" || r.PollInterval <= 0) {
		return ErrInvalidMCPNegotiation
	}
	return nil
}

// MCPTaskRecord is the durable MCP task state record owned strictly by neowarpd.
type MCPTaskRecord struct {
	TaskID          string           `json:"task_id"`
	StateOwner      string           `json:"state_owner"`
	ServerID        string           `json:"server_id"`
	ToolName        string           `json:"tool_name"`
	OperationID     string           `json:"operation_id"`
	FenceToken      uint64           `json:"fence_token"`
	Mode            MCPExecutionMode `json:"mode"`
	RemoteHandle    string           `json:"remote_handle,omitempty"`
	State           MCPTaskState     `json:"state"`
	ProgressPercent int              `json:"progress_percent,omitempty"`
	StatusMessage   string           `json:"status_message,omitempty"`
	ResultDigest    string           `json:"result_digest,omitempty"`
	ErrorMessage    string           `json:"error_message,omitempty"`
	CreatedAt       time.Time        `json:"created_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
	ExpiresAt       time.Time        `json:"expires_at,omitempty"`
}

// Validate enforces that neowarpd owns state and all required fields are valid.
func (r MCPTaskRecord) Validate() error {
	if r.StateOwner != MCPTaskOwner {
		return ErrMCPStateOwnerMismatch
	}
	if strings.TrimSpace(r.TaskID) == "" || strings.TrimSpace(r.ServerID) == "" ||
		strings.TrimSpace(r.ToolName) == "" || strings.TrimSpace(r.OperationID) == "" ||
		r.FenceToken == 0 || !r.Mode.Valid() || !r.State.Valid() {
		return ErrInvalidMCPTask
	}
	if r.ProgressPercent < 0 || r.ProgressPercent > 100 {
		return ErrInvalidMCPTask
	}
	if r.Mode == MCPModeAsync && (r.State == MCPTaskNegotiated || r.State == MCPTaskRunning) &&
		strings.TrimSpace(r.RemoteHandle) == "" {
		return ErrInvalidMCPTask
	}
	return nil
}

// MCPAsyncCoordinator drives MCP async task negotiation and polling while
// persisting all authoritative state transitions inside neowarpd.
type MCPAsyncCoordinator interface {
	Negotiate(ctx context.Context, req MCPNegotiationRequest) (MCPNegotiationResponse, error)
	Poll(ctx context.Context, taskID string, fenceToken uint64) (MCPTaskRecord, error)
	Cancel(ctx context.Context, taskID string, fenceToken uint64, reason string) error
	Reconcile(ctx context.Context, taskID string) (MCPTaskRecord, error)
}

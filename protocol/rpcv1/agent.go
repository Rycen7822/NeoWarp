package rpcv1

import (
	"errors"
	"fmt"
	"strings"
)

// AgentProtocolTier ranks how an Agent adapter integrates with NeoWarp.
// ACP v1 and preview protocols are negotiated separately; PTY is the lowest tier.
type AgentProtocolTier string

const (
	ProtocolTierOfficialRPC AgentProtocolTier = "official_rpc"
	ProtocolTierACPv1       AgentProtocolTier = "acp_v1"
	ProtocolTierACPPreview  AgentProtocolTier = "acp_preview"
	ProtocolTierPTY         AgentProtocolTier = "pty"
)

// AllAgentProtocolTiers returns the tiers in preference order (highest first).
func AllAgentProtocolTiers() []AgentProtocolTier {
	return []AgentProtocolTier{
		ProtocolTierOfficialRPC,
		ProtocolTierACPv1,
		ProtocolTierACPPreview,
		ProtocolTierPTY,
	}
}

// Valid reports whether t is a recognized protocol tier.
func (t AgentProtocolTier) Valid() bool {
	switch t {
	case ProtocolTierOfficialRPC, ProtocolTierACPv1, ProtocolTierACPPreview, ProtocolTierPTY:
		return true
	}
	return false
}

// Priority returns the preference rank (1 = highest, 4 = lowest, 0 = invalid).
func (t AgentProtocolTier) Priority() int {
	switch t {
	case ProtocolTierOfficialRPC:
		return 1
	case ProtocolTierACPv1:
		return 2
	case ProtocolTierACPPreview:
		return 3
	case ProtocolTierPTY:
		return 4
	}
	return 0
}

// Canonical Agent capability wire names.
const (
	AgentCapNewSession       = "new_session"
	AgentCapResume           = "resume"
	AgentCapCancel           = "cancel"
	AgentCapStructuredEvents = "structured_events"
	AgentCapToolChanges      = "tool_changes"
	AgentCapApproval         = "approval"
	AgentCapUsage            = "usage"
	AgentCapCheckpoint       = "checkpoint"
	AgentCapMidTurnSteer     = "mid_turn_steer"
	AgentCapPlanMode         = "plan_mode"
	AgentCapRewindMode       = "rewind_mode"
	AgentCapReadOnlyGate     = "read_only_gate"
	AgentCapToolFreeMode     = "tool_free_mode"
	AgentCapMCPInjection     = "mcp_injection"
)

// AgentCapabilities declares the 8 core and 6 structured-chat/bot capabilities
// supported by an Agent adapter. Unsupported capabilities must be visibly
// disabled in the UI rather than faked by screen-scraping terminal output.
type AgentCapabilities struct {
	NewSession       bool `json:"new_session"`
	Resume           bool `json:"resume"`
	Cancel           bool `json:"cancel"`
	StructuredEvents bool `json:"structured_events"`
	ToolChanges      bool `json:"tool_changes"`
	Approval         bool `json:"approval"`
	Usage            bool `json:"usage"`
	Checkpoint       bool `json:"checkpoint"`
	MidTurnSteer     bool `json:"mid_turn_steer,omitempty"`
	PlanMode         bool `json:"plan_mode,omitempty"`
	RewindMode       bool `json:"rewind_mode,omitempty"`
	ReadOnlyGate     bool `json:"read_only_gate,omitempty"`
	ToolFreeMode     bool `json:"tool_free_mode,omitempty"`
	MCPInjection     bool `json:"mcp_injection,omitempty"`
}

// Supports reports whether the named capability is enabled.
func (c AgentCapabilities) Supports(name string) bool {
	switch name {
	case AgentCapNewSession:
		return c.NewSession
	case AgentCapResume:
		return c.Resume
	case AgentCapCancel:
		return c.Cancel
	case AgentCapStructuredEvents:
		return c.StructuredEvents
	case AgentCapToolChanges:
		return c.ToolChanges
	case AgentCapApproval:
		return c.Approval
	case AgentCapUsage:
		return c.Usage
	case AgentCapCheckpoint:
		return c.Checkpoint
	case AgentCapMidTurnSteer:
		return c.MidTurnSteer
	case AgentCapPlanMode:
		return c.PlanMode
	case AgentCapRewindMode:
		return c.RewindMode
	case AgentCapReadOnlyGate:
		return c.ReadOnlyGate
	case AgentCapToolFreeMode:
		return c.ToolFreeMode
	case AgentCapMCPInjection:
		return c.MCPInjection
	}
	return false
}

// Disabled returns the canonical wire names of capabilities that are false so
// UI surfaces can gray them out explicitly.
func (c AgentCapabilities) Disabled() []string {
	ordered := []struct {
		name string
		ok   bool
	}{
		{AgentCapNewSession, c.NewSession},
		{AgentCapResume, c.Resume},
		{AgentCapCancel, c.Cancel},
		{AgentCapStructuredEvents, c.StructuredEvents},
		{AgentCapToolChanges, c.ToolChanges},
		{AgentCapApproval, c.Approval},
		{AgentCapUsage, c.Usage},
		{AgentCapCheckpoint, c.Checkpoint},
	}
	var out []string
	for _, item := range ordered {
		if !item.ok {
			out = append(out, item.name)
		}
	}
	return out
}

// DisabledExtended returns canonical wire names of disabled structured-chat
// and bot extension capabilities.
func (c AgentCapabilities) DisabledExtended() []string {
	ordered := []struct {
		name string
		ok   bool
	}{
		{AgentCapMidTurnSteer, c.MidTurnSteer},
		{AgentCapPlanMode, c.PlanMode},
		{AgentCapRewindMode, c.RewindMode},
		{AgentCapReadOnlyGate, c.ReadOnlyGate},
		{AgentCapToolFreeMode, c.ToolFreeMode},
		{AgentCapMCPInjection, c.MCPInjection},
	}
	var out []string
	for _, item := range ordered {
		if !item.ok {
			out = append(out, item.name)
		}
	}
	return out
}

// AgentDescriptor advertises an adapter's negotiated protocol tier and
// capability matrix.
type AgentDescriptor struct {
	AdapterID           string            `json:"adapter_id"`
	Provider            string            `json:"provider"`
	ProtocolTier        AgentProtocolTier `json:"protocol_tier"`
	ProtocolVersion     string            `json:"protocol_version,omitempty"`
	Capabilities        AgentCapabilities `json:"capabilities"`
	SupportsSessionLoad bool              `json:"supports_session_load,omitempty"`
	PermissionModes     []string          `json:"permission_modes,omitempty"`
}

// ErrInvalidAgentDescriptor is returned when an AgentDescriptor is malformed.
var ErrInvalidAgentDescriptor = errors.New("rpcv1: invalid agent descriptor")

// Validate checks required descriptor fields and protocol tier coherence.
func (d AgentDescriptor) Validate() error {
	if strings.TrimSpace(d.AdapterID) == "" {
		return fmt.Errorf("%w: adapter_id is required", ErrInvalidAgentDescriptor)
	}
	if strings.TrimSpace(d.Provider) == "" {
		return fmt.Errorf("%w: provider is required", ErrInvalidAgentDescriptor)
	}
	if !d.ProtocolTier.Valid() {
		return fmt.Errorf("%w: invalid protocol_tier %q", ErrInvalidAgentDescriptor, d.ProtocolTier)
	}
	if d.ProtocolTier == ProtocolTierPTY && d.Capabilities.StructuredEvents {
		return fmt.Errorf("%w: pty tier cannot claim structured_events", ErrInvalidAgentDescriptor)
	}
	if d.SupportsSessionLoad && !d.Capabilities.Resume {
		return fmt.Errorf("%w: supports_session_load requires resume capability",
			ErrInvalidAgentDescriptor)
	}
	return nil
}

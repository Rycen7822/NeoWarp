// Package factoryv1 defines the frozen factory.v1 manifest, safety presets,
// caller identities, events, and bidirectional JSON-RPC 2.0 wire payloads.
package factoryv1

import "strings"

// ProtocolVersion is the supported stdio JSONL factory plugin protocol version.
const ProtocolVersion = 1

// UnitsPerUSD scales USD display amounts to fixed-point 1e-7 USD micro-cents.
const UnitsPerUSD int64 = 10_000_000

// Standard JSON-RPC 2.0 and HTTP-aligned domain error codes on factory.v1.
const (
	ErrCodeForbidden      = 403
	ErrCodeNotFound       = 404
	ErrCodeConflict       = 409
	ErrCodeMethodNotFound = -32601
	ErrCodeInvalidParams  = -32602
	ErrCodeInternal       = -32603
)

// SafetyPreset defines the three monotonically ordered factory security tiers.
type SafetyPreset string

const (
	SafetyStrict     SafetyPreset = "strict"
	SafetyBalanced   SafetyPreset = "balanced"
	SafetyPermissive SafetyPreset = "permissive"
)

// Valid reports whether p is a recognized SafetyPreset.
func (p SafetyPreset) Valid() bool {
	switch p {
	case SafetyStrict, SafetyBalanced, SafetyPermissive:
		return true
	default:
		return false
	}
}

// TightenSafetyPreset returns the strictest preset across all inputs (strict > balanced > permissive).
// Unset inputs are ignored (defaulting to balanced if all are empty); unknown inputs fail closed to strict.
func TightenSafetyPreset(presets ...SafetyPreset) SafetyPreset {
	bestRank := 0
	best := SafetyBalanced
	for _, raw := range presets {
		norm := SafetyPreset(strings.ToLower(strings.TrimSpace(string(raw))))
		if norm == "" {
			continue
		}
		rank, resolved := safetyPresetRank(norm)
		if rank > bestRank {
			bestRank = rank
			best = resolved
		}
	}
	return best
}

func safetyPresetRank(p SafetyPreset) (int, SafetyPreset) {
	switch p {
	case SafetyPermissive:
		return 1, SafetyPermissive
	case SafetyBalanced:
		return 2, SafetyBalanced
	case SafetyStrict:
		return 3, SafetyStrict
	default:
		return 3, SafetyStrict
	}
}

// CallerKind identifies the verified origin of an approval or control-plane action.
type CallerKind string

const (
	CallerHumanDesktop CallerKind = "human_desktop"
	CallerHumanChannel CallerKind = "human_channel"
	CallerBot          CallerKind = "bot"
)

// Valid reports whether c is a recognized CallerKind.
func (c CallerKind) Valid() bool {
	switch c {
	case CallerHumanDesktop, CallerHumanChannel, CallerBot:
		return true
	default:
		return false
	}
}

// IsHuman reports whether c represents a verified human caller rather than a bot.
func (c CallerKind) IsHuman() bool {
	return c == CallerHumanDesktop || c == CallerHumanChannel
}

// RiskLevel classifies approval and action sensitivity (L3 strictly requires a human).
type RiskLevel string

const (
	RiskL1 RiskLevel = "L1"
	RiskL2 RiskLevel = "L2"
	RiskL3 RiskLevel = "L3"
)

// Valid reports whether r is a recognized RiskLevel.
func (r RiskLevel) Valid() bool {
	switch r {
	case RiskL1, RiskL2, RiskL3:
		return true
	default:
		return false
	}
}

// RequiresHuman reports whether r forbids bot approval under the L3 human redline.
func (r RiskLevel) RequiresHuman() bool {
	return r == RiskL3
}

// ConnectionState describes the factory plugin's live lifecycle and transport state.
type ConnectionState string

const (
	StateDisconnected ConnectionState = "disconnected"
	StateConnecting   ConnectionState = "connecting"
	StateConnected    ConnectionState = "connected"
	StateDraining     ConnectionState = "draining"
	StateError        ConnectionState = "error"
)

// Valid reports whether s is a recognized ConnectionState.
func (s ConnectionState) Valid() bool {
	switch s {
	case StateDisconnected, StateConnecting, StateConnected, StateDraining, StateError:
		return true
	default:
		return false
	}
}

// ApprovalDecision represents an explicit approve or reject decision on an approval record.
type ApprovalDecision string

const (
	DecisionApprove ApprovalDecision = "approve"
	DecisionReject  ApprovalDecision = "reject"
)

// Valid reports whether d is a recognized ApprovalDecision.
func (d ApprovalDecision) Valid() bool {
	return d == DecisionApprove || d == DecisionReject
}

// QuotaScopeType identifies one tier of the three-tier Token+Turn budget hierarchy.
type QuotaScopeType string

const (
	ScopeFactory QuotaScopeType = "factory"
	ScopeProject QuotaScopeType = "project"
	ScopeAgent   QuotaScopeType = "agent"
)

// Valid reports whether s is a recognized QuotaScopeType.
func (s QuotaScopeType) Valid() bool {
	switch s {
	case ScopeFactory, ScopeProject, ScopeAgent:
		return true
	default:
		return false
	}
}

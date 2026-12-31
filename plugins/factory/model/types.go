package model

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

// Fixed-point display cost units (1 unit = 1e-7 USD = 1e-5 cents) avoiding float64 drift.
const (
	UnitsPerUSD  int64 = 10_000_000
	UnitsPerCent int64 = 100_000
)

// FactoryStatus enumerates top-level factory operational states.
type FactoryStatus string

const (
	FactoryActive   FactoryStatus = "active"
	FactoryPaused   FactoryStatus = "paused"
	FactoryArchived FactoryStatus = "archived"
)

// ProjectStatus enumerates project lifecycle states within a factory.
type ProjectStatus string

const (
	ProjectBacklog  ProjectStatus = "backlog"
	ProjectActive   ProjectStatus = "active"
	ProjectPaused   ProjectStatus = "paused"
	ProjectArchived ProjectStatus = "archived"
)

// AgentStatus enumerates operational states for a factory worker agent.
type AgentStatus string

const (
	AgentIdle            AgentStatus = "idle"
	AgentRunning         AgentStatus = "running"
	AgentPaused          AgentStatus = "paused"
	AgentTerminated      AgentStatus = "terminated"
	AgentPendingApproval AgentStatus = "pending_approval"
)

// AgentLifecycleState tracks provisioning and retirement states for an agent.
type AgentLifecycleState string

const (
	LifecyclePendingApproval AgentLifecycleState = "pending_approval"
	LifecycleProvisioning    AgentLifecycleState = "provisioning"
	LifecycleReady           AgentLifecycleState = "ready"
	LifecycleTerminating     AgentLifecycleState = "terminating"
	LifecycleCleaningUp      AgentLifecycleState = "cleaning_up"
	LifecycleTerminated      AgentLifecycleState = "terminated"
	LifecycleRejected        AgentLifecycleState = "rejected"
)

// IssueStatus enumerates control-plane issue workflow states.
type IssueStatus string

const (
	IssueBacklog    IssueStatus = "backlog"
	IssueTodo       IssueStatus = "todo"
	IssueInProgress IssueStatus = "in_progress"
	IssueInReview   IssueStatus = "in_review"
	IssueBlocked    IssueStatus = "blocked"
	IssueDone       IssueStatus = "done"
	IssueCancelled  IssueStatus = "cancelled"
)

// BlueprintRunStatus enumerates DAG execution lifecycle states.
type BlueprintRunStatus string

const (
	BlueprintRunQueued       BlueprintRunStatus = "queued"
	BlueprintRunRunning      BlueprintRunStatus = "running"
	BlueprintRunPaused       BlueprintRunStatus = "paused"
	BlueprintRunWaitingHuman BlueprintRunStatus = "waiting_human"
	BlueprintRunWaitingGate  BlueprintRunStatus = "waiting_gate"
	BlueprintRunSucceeded    BlueprintRunStatus = "succeeded"
	BlueprintRunFailed       BlueprintRunStatus = "failed"
	BlueprintRunCancelled    BlueprintRunStatus = "cancelled"
)

// StageRunStatus enumerates individual stage execution states.
type StageRunStatus string

const (
	StageRunQueued         StageRunStatus = "queued"
	StageRunScheduledRetry StageRunStatus = "scheduled_retry"
	StageRunRunning        StageRunStatus = "running"
	StageRunWaitingGate    StageRunStatus = "waiting_gate"
	StageRunWaitingHuman   StageRunStatus = "waiting_human"
	StageRunPausing        StageRunStatus = "pausing"
	StageRunSucceeded      StageRunStatus = "succeeded"
	StageRunFailed         StageRunStatus = "failed"
	StageRunTimedOut       StageRunStatus = "timed_out"
	StageRunCancelled      StageRunStatus = "cancelled"
	StageRunInterrupted    StageRunStatus = "interrupted"
)

// ConsumesConcurrencySlot reports whether the stage occupies a live worker slot.
func (s StageRunStatus) ConsumesConcurrencySlot() bool {
	return s == StageRunRunning || s == StageRunPausing
}

// IsLive reports whether the stage has not yet reached a terminal state.
func (s StageRunStatus) IsLive() bool {
	switch s {
	case StageRunQueued, StageRunScheduledRetry, StageRunRunning,
		StageRunPausing, StageRunWaitingGate, StageRunWaitingHuman:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether the stage has finished execution.
func (s StageRunStatus) IsTerminal() bool {
	switch s {
	case StageRunSucceeded, StageRunFailed, StageRunTimedOut,
		StageRunCancelled, StageRunInterrupted:
		return true
	default:
		return false
	}
}

// WakeupStatus enumerates durable agent wakeup queue states.
type WakeupStatus string

const (
	WakeupQueued    WakeupStatus = "queued"
	WakeupDeferred  WakeupStatus = "deferred_issue_execution"
	WakeupClaimed   WakeupStatus = "claimed"
	WakeupCoalesced WakeupStatus = "coalesced"
	WakeupCompleted WakeupStatus = "completed"
	WakeupFailed    WakeupStatus = "failed"
	WakeupCancelled WakeupStatus = "cancelled"
	WakeupSkipped   WakeupStatus = "skipped"
	WakeupTimedOut  WakeupStatus = "timed_out"
)

// StopReason classifies why a stage run stopped.
type StopReason string

const (
	StopReasonCompleted     StopReason = "completed"
	StopReasonTokenCapped   StopReason = "token_capped"
	StopReasonTurnCapped    StopReason = "turn_capped"
	StopReasonLoopCapped    StopReason = "loop_capped"
	StopReasonBudgetCapped  StopReason = "budget_capped"
	StopReasonTimeout       StopReason = "timeout"
	StopReasonUserCancelled StopReason = "user_cancelled"
	StopReasonEmergencyStop StopReason = "emergency_stop"
)

// ApprovalType identifies the category of an approval inbox item.
type ApprovalType string

const (
	ApprovalBudgetOverride     ApprovalType = "budget_override_required"
	ApprovalBlueprintHumanGate ApprovalType = "blueprint_human_gate"
	ApprovalToolConfirmation   ApprovalType = "tool_confirmation"
	ApprovalHighRiskAction     ApprovalType = "high_risk_action"
	ApprovalDeployGate         ApprovalType = "deploy_gate"
)

// ApprovalStatus enumerates approval resolution states.
type ApprovalStatus string

const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalRejected ApprovalStatus = "rejected"
	ApprovalExpired  ApprovalStatus = "expired"
)

// RiskLevel classifies approval risk where L3 always requires a human decision.
type RiskLevel string

const (
	RiskL1 RiskLevel = "L1"
	RiskL2 RiskLevel = "L2"
	RiskL3 RiskLevel = "L3"
)

// Valid reports whether the risk level is one of L1, L2, or L3.
func (r RiskLevel) Valid() bool {
	return r == RiskL1 || r == RiskL2 || r == RiskL3
}

// AllowsBotDecision reports whether a bot caller may ever decide this risk level.
func (r RiskLevel) AllowsBotDecision() bool {
	return r == RiskL1 || r == RiskL2
}

// DecisionChannel identifies where an approval decision originated.
type DecisionChannel string

const (
	DecisionChannelDesktop DecisionChannel = "desktop"
	DecisionChannelFeishu  DecisionChannel = "feishu"
	DecisionChannelBot     DecisionChannel = "bot"
)

// CallerKind identifies the verified actor class invoking a control-plane action.
type CallerKind string

const (
	CallerHumanDesktop CallerKind = "human_desktop"
	CallerHumanChannel CallerKind = "human_channel"
	CallerBot          CallerKind = "bot"
)

// ParseApprovalDecision normalizes approve/reject input strings to ApprovalStatus.
func ParseApprovalDecision(raw string) (ApprovalStatus, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "approve", "approved":
		return ApprovalApproved, true
	case "reject", "rejected":
		return ApprovalRejected, true
	default:
		return "", false
	}
}

// CallerDecisionChannel maps a verified CallerKind to its approval decision channel.
func CallerDecisionChannel(kind CallerKind) (DecisionChannel, bool) {
	switch kind {
	case CallerHumanDesktop:
		return DecisionChannelDesktop, true
	case CallerHumanChannel:
		return DecisionChannelFeishu, true
	case CallerBot:
		return DecisionChannelBot, true
	default:
		return "", false
	}
}

// SafetyPreset defines the three monotonically tighten-only factory safety levels.
type SafetyPreset string

const (
	SafetyStrict     SafetyPreset = "strict"
	SafetyBalanced   SafetyPreset = "balanced"
	SafetyPermissive SafetyPreset = "permissive"
)

// Valid reports whether the preset is strict, balanced, or permissive.
func (p SafetyPreset) Valid() bool {
	return p == SafetyStrict || p == SafetyBalanced || p == SafetyPermissive
}

func safetyRank(p SafetyPreset) int {
	switch p {
	case SafetyPermissive:
		return 1
	case SafetyBalanced:
		return 2
	case SafetyStrict:
		return 3
	default:
		return 3
	}
}

// TightenSafetyPreset returns the strictest preset across all non-empty inputs (unknown fails closed to strict).
func TightenSafetyPreset(presets ...SafetyPreset) SafetyPreset {
	best := SafetyPreset("")
	bestRank := 0
	for _, raw := range presets {
		p := SafetyPreset(strings.ToLower(strings.TrimSpace(string(raw))))
		if p == "" {
			continue
		}
		rank := safetyRank(p)
		if rank > bestRank {
			bestRank = rank
			if p.Valid() {
				best = p
			} else {
				best = SafetyStrict
			}
		}
	}
	if best == "" {
		return SafetyBalanced
	}
	return best
}

// BrakeState enumerates the persisted automatic run-brake state machine.
type BrakeState string

const (
	BrakeClosed   BrakeState = "closed"
	BrakeOpen     BrakeState = "open"
	BrakeHalfOpen BrakeState = "half_open"
)

// BudgetScopeType identifies the hierarchy level of a quota policy.
type BudgetScopeType string

const (
	BudgetScopeFactory BudgetScopeType = "factory"
	BudgetScopeProject BudgetScopeType = "project"
	BudgetScopeAgent   BudgetScopeType = "agent"
)

// BudgetWindowKind identifies the aggregation window for quota enforcement.
type BudgetWindowKind string

const (
	BudgetWindowCalendarMonthUTC BudgetWindowKind = "calendar_month_utc"
	BudgetWindowRolling24H       BudgetWindowKind = "rolling_24h"
	BudgetWindowLifetime         BudgetWindowKind = "lifetime"
)

// CostStatus describes precision of display-only USD telemetry on cost events.
type CostStatus string

const (
	CostStatusExact     CostStatus = "exact"
	CostStatusEstimated CostStatus = "estimated"
	CostStatusUnpriced  CostStatus = "unpriced"
)

// WeightedTokens computes the integer quota metric (in + out + cached/10).
func WeightedTokens(inputTokens, outputTokens, cachedInputTokens int64) int64 {
	if inputTokens < 0 {
		inputTokens = 0
	}
	if outputTokens < 0 {
		outputTokens = 0
	}
	if cachedInputTokens < 0 {
		cachedInputTokens = 0
	}
	return inputTokens + outputTokens + cachedInputTokens/10
}

// NowMS returns the current UTC Unix timestamp in milliseconds.
func NowMS() int64 {
	return time.Now().UTC().UnixMilli()
}

var (
	uuidMu     sync.Mutex
	uuidLastMS int64
	uuidSeq    uint16
)

// NewUUIDv7 generates a crypto-random, strictly monotonic RFC 9562 UUIDv7 string.
func NewUUIDv7() string {
	return NewUUIDv7At(time.Now().UTC())
}

// NewUUIDv7At generates a crypto-random RFC 9562 UUIDv7 string at the given timestamp.
func NewUUIDv7At(ts time.Time) string {
	var raw [16]byte
	var rnd [10]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		panic("model: crypto/rand unavailable: " + err.Error())
	}

	ms := ts.UnixMilli()
	if ms < 0 {
		ms = 0
	}

	uuidMu.Lock()
	if ms > uuidLastMS {
		uuidLastMS = ms
		uuidSeq = binary.BigEndian.Uint16(rnd[0:2]) & 0x0FFF
	} else {
		ms = uuidLastMS
		uuidSeq = (uuidSeq + 1) & 0x0FFF
		if uuidSeq == 0 {
			uuidLastMS++
			ms = uuidLastMS
		}
	}
	seq := uuidSeq
	uuidMu.Unlock()

	raw[0] = byte(ms >> 40)
	raw[1] = byte(ms >> 32)
	raw[2] = byte(ms >> 24)
	raw[3] = byte(ms >> 16)
	raw[4] = byte(ms >> 8)
	raw[5] = byte(ms)

	raw[6] = 0x70 | byte((seq>>8)&0x0F)
	raw[7] = byte(seq)

	copy(raw[8:], rnd[2:10])
	raw[8] = (raw[8] & 0x3F) | 0x80

	var dst [36]byte
	hex.Encode(dst[0:8], raw[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], raw[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], raw[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], raw[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], raw[10:16])
	return string(dst[:])
}

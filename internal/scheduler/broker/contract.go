// Package broker freezes the NeoWarp scheduler concurrency limits, cross-host
// Windows+WSL2 NVIDIA NVML GPU resource mapping, 4-tier hard cost budget, and
// GPU lease lifecycle (acquire, renew, freeze-on-outcome_unknown, release)
// contracts.
package broker

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"
)

// Default concurrency limits enforced by the scheduler resource broker.
const (
	DefaultMaxSoftwareAgents            = 2
	DefaultMaxHeavyTestPipelines        = 1
	DefaultMaxExperimentsPerPhysicalGPU = 1
)

// Unified GPU resource ID prefixes and degraded-mode UI warning metadata.
const (
	NVMLResourcePrefix         = "gpu:nvml:"
	DegradedHostGPUResourceFmt = "gpu:host:%s:shared-slot-0"
	DefaultLocalHostID         = "local"
	UIWarningNVMLUnavailable   = "gpu_nvml_uuid_unavailable"
	UIWarningNVMLMessage       = "NVIDIA NVML GPU UUID unavailable; degraded to single host-level shared GPU slot"
)

// Broker contract sentinel errors.
var (
	ErrInvalidConcurrencyLimits = errors.New("broker: concurrency limits must be positive")
	ErrInvalidCostBudget        = errors.New("broker: cost budget tiers, tool timeout, and max auto-repair rounds must be positive")
	ErrInvalidBudgetUsage       = errors.New("broker: budget usage values must be finite and non-negative")
	ErrInvalidLease             = errors.New("broker: invalid gpu lease request or state")
	ErrStaleFenceToken          = errors.New("broker: stale fence token")
	ErrLeaseFrozen              = errors.New("broker: gpu lease is frozen pending outcome_unknown reconciliation")
	ErrReconciliationRequired   = errors.New("broker: frozen gpu lease cannot be released without reconciliation")
	ErrPIDIdentityRequired      = errors.New("broker: gpu lease requires positive PID and process_start_time")
	ErrInvalidLeaseTransition   = errors.New("broker: invalid gpu lease state transition")
)

// ConcurrencyLimits bounds parallel execution across software agents, heavy
// test pipelines, and physical GPU experiments.
type ConcurrencyLimits struct {
	MaxSoftwareAgents            int `json:"max_software_agents"`
	MaxHeavyTestPipelines        int `json:"max_heavy_test_pipelines"`
	MaxExperimentsPerPhysicalGPU int `json:"max_experiments_per_physical_gpu"`
}

// DefaultConcurrencyLimits returns the frozen default concurrency limits.
func DefaultConcurrencyLimits() ConcurrencyLimits {
	return ConcurrencyLimits{
		MaxSoftwareAgents:            DefaultMaxSoftwareAgents,
		MaxHeavyTestPipelines:        DefaultMaxHeavyTestPipelines,
		MaxExperimentsPerPhysicalGPU: DefaultMaxExperimentsPerPhysicalGPU,
	}
}

// Validate checks that all concurrency limits are strictly positive.
func (c ConcurrencyLimits) Validate() error {
	if c.MaxSoftwareAgents <= 0 || c.MaxHeavyTestPipelines <= 0 || c.MaxExperimentsPerPhysicalGPU <= 0 {
		return ErrInvalidConcurrencyLimits
	}
	return nil
}

// HostDomain identifies where a GPU probe or lease holder executes.
type HostDomain string

const (
	HostDomainWindows HostDomain = "windows"
	HostDomainWSL2    HostDomain = "wsl2"
	HostDomainLinux   HostDomain = "linux"
	HostDomainDarwin  HostDomain = "darwin"
	HostDomainRemote  HostDomain = "remote"
)

// Valid reports whether d is a known host domain.
func (d HostDomain) Valid() bool {
	switch d {
	case HostDomainWindows, HostDomainWSL2, HostDomainLinux, HostDomainDarwin, HostDomainRemote:
		return true
	}
	return false
}

// GPUProbeObservation is one GPU discovery report from Windows or WSL2 NVML.
type GPUProbeObservation struct {
	// HostID identifies the shared physical machine across Windows and WSL2.
	// Empty defaults to DefaultLocalHostID so Windows and WSL2 share one degraded slot.
	HostID      string     `json:"host_id,omitempty"`
	HostDomain  HostDomain `json:"host_domain"`
	Distro      string     `json:"distro,omitempty"`
	DeviceIndex int        `json:"device_index"`
	NVMLUUID    string     `json:"nvml_uuid,omitempty"`
	DeviceName  string     `json:"device_name,omitempty"`
	VRAMBytes   uint64     `json:"vram_bytes,omitempty"`
	ProbeError  string     `json:"probe_error,omitempty"`
}

// GPUResourceMapping binds a physical GPU (discovered on Windows and/or WSL2)
// to one canonical scheduler resource_id.
type GPUResourceMapping struct {
	ResourceID        string       `json:"resource_id"`
	CanonicalNVMLUUID string       `json:"canonical_nvml_uuid,omitempty"`
	HostID            string       `json:"host_id"`
	DegradedMode      bool         `json:"degraded_mode"`
	UIWarningFlag     bool         `json:"ui_warning_flag"`
	UIWarningCode     string       `json:"ui_warning_code,omitempty"`
	UIWarningMessage  string       `json:"ui_warning_message,omitempty"`
	ObservedDomains   []HostDomain `json:"observed_domains,omitempty"`
}

// NormalizeNVMLUUID validates and canonicalizes an NVIDIA NVML GPU or MIG UUID.
// Accepted formats:
//   - GPU-xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx
//   - MIG-xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx
//   - MIG-GPU-xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx/<gi>/<ci>
//
// Rejects empty, all-zero UUIDs, whitespace, and path/injection characters.
func NormalizeNVMLUUID(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n:\\\x00") {
		return "", false
	}
	upper := strings.ToUpper(s)
	switch {
	case strings.HasPrefix(upper, "GPU-"):
		uuidPart := strings.ToLower(s[4:])
		if !isValidUUIDv4Shape(uuidPart) || isAllZeroUUID(uuidPart) {
			return "", false
		}
		return "GPU-" + uuidPart, true
	case strings.HasPrefix(upper, "MIG-GPU-"):
		rest := s[8:]
		parts := strings.Split(rest, "/")
		if len(parts) != 3 {
			return "", false
		}
		uuidPart := strings.ToLower(parts[0])
		if !isValidUUIDv4Shape(uuidPart) || isAllZeroUUID(uuidPart) ||
			!isDigits(parts[1]) || !isDigits(parts[2]) {
			return "", false
		}
		return "MIG-GPU-" + uuidPart + "/" + parts[1] + "/" + parts[2], true
	case strings.HasPrefix(upper, "MIG-"):
		uuidPart := strings.ToLower(s[4:])
		if !isValidUUIDv4Shape(uuidPart) || isAllZeroUUID(uuidPart) {
			return "", false
		}
		return "MIG-" + uuidPart, true
	default:
		return "", false
	}
}

// IsValidNVMLUUID reports whether raw is a valid NVIDIA NVML UUID.
func IsValidNVMLUUID(raw string) bool {
	_, ok := NormalizeNVMLUUID(raw)
	return ok
}

// MapGPUResource maps a Windows or WSL2 GPU probe observation into a unified
// scheduler resource_id. When NVML UUID is unavailable or invalid, it falls back
// to one explicit host-level shared GPU slot and raises UIWarningFlag.
func MapGPUResource(obs GPUProbeObservation) GPUResourceMapping {
	hostID := sanitizeHostID(obs.HostID)
	var domains []HostDomain
	if obs.HostDomain.Valid() {
		domains = []HostDomain{obs.HostDomain}
	}
	if strings.TrimSpace(obs.ProbeError) == "" {
		if canonical, ok := NormalizeNVMLUUID(obs.NVMLUUID); ok {
			return GPUResourceMapping{
				ResourceID:        NVMLResourcePrefix + strings.ToLower(canonical),
				CanonicalNVMLUUID: canonical,
				HostID:            hostID,
				DegradedMode:      false,
				UIWarningFlag:     false,
				ObservedDomains:   domains,
			}
		}
	}
	return GPUResourceMapping{
		ResourceID:       degradedHostSlotID(hostID),
		HostID:           hostID,
		DegradedMode:     true,
		UIWarningFlag:    true,
		UIWarningCode:    UIWarningNVMLUnavailable,
		UIWarningMessage: UIWarningNVMLMessage,
		ObservedDomains:  domains,
	}
}

func degradedHostSlotID(hostID string) string {
	return "gpu:host:" + sanitizeHostID(hostID) + ":shared-slot-0"
}

func sanitizeHostID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return DefaultLocalHostID
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return DefaultLocalHostID
	}
	return b.String()
}

func isValidUUIDv4Shape(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		isDigit := c >= '0' && c <= '9'
		isHex := c >= 'a' && c <= 'f'
		if !isDigit && !isHex {
			return false
		}
	}
	return true
}

func isAllZeroUUID(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '0' && s[i] != '-' {
			return false
		}
	}
	return true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// CostBudget defines the 4-tier hard cost budget plus tool timeout and max
// auto-repair rounds. Hitting any single tier triggers pause/approval.
type CostBudget struct {
	CostUSDBudget       float64       `json:"cost_usd_budget"`
	TokenBudget         int64         `json:"token_budget"`
	TurnBudget          int           `json:"turn_budget"`
	WallClockBudget     time.Duration `json:"wall_clock_budget"`
	ToolTimeout         time.Duration `json:"tool_timeout"`
	MaxAutoRepairRounds int           `json:"max_auto_repair_rounds"`
}

// DefaultCostBudget returns conservative default limits for all 4 hard tiers.
func DefaultCostBudget() CostBudget {
	return CostBudget{
		CostUSDBudget:       10.0,
		TokenBudget:         2_000_000,
		TurnBudget:          100,
		WallClockBudget:     2 * time.Hour,
		ToolTimeout:         5 * time.Minute,
		MaxAutoRepairRounds: 3,
	}
}

// Validate enforces that every budget tier, tool timeout, and repair cap is finite and > 0.
func (b CostBudget) Validate() error {
	if math.IsNaN(b.CostUSDBudget) || math.IsInf(b.CostUSDBudget, 0) || b.CostUSDBudget <= 0 {
		return ErrInvalidCostBudget
	}
	if b.TokenBudget <= 0 || b.TurnBudget <= 0 || b.WallClockBudget <= 0 ||
		b.ToolTimeout <= 0 || b.MaxAutoRepairRounds <= 0 {
		return ErrInvalidCostBudget
	}
	return nil
}

// BudgetTier identifies which hard budget tier was reached.
type BudgetTier string

const (
	TierCostUSD          BudgetTier = "cost_usd_budget"
	TierTokens           BudgetTier = "token_budget"
	TierTurns            BudgetTier = "turn_budget"
	TierWallClock        BudgetTier = "wall_clock_budget"
	TierAutoRepairRounds BudgetTier = "max_auto_repair_rounds"
)

// BudgetAction is the scheduler response after evaluating budget usage.
type BudgetAction string

const (
	BudgetActionContinue         BudgetAction = "continue"
	BudgetActionPauseForApproval BudgetAction = "pause_for_approval"
)

// BudgetUsage captures current consumption against a CostBudget.
type BudgetUsage struct {
	CostUSD              float64       `json:"cost_usd"`
	TokensUsed           int64         `json:"tokens_used"`
	TurnsUsed            int           `json:"turns_used"`
	WallClockElapsed     time.Duration `json:"wall_clock_elapsed"`
	AutoRepairRoundsUsed int           `json:"auto_repair_rounds_used"`
}

// BudgetEvaluation summarizes which budget tiers were breached.
type BudgetEvaluation struct {
	Exceeded      bool         `json:"exceeded"`
	Action        BudgetAction `json:"action"`
	BreachedTiers []BudgetTier `json:"breached_tiers,omitempty"`
}

// EvaluateBudget checks usage against all 4 hard cost tiers plus auto-repair rounds.
// Hitting ANY single tier returns Exceeded=true and Action=BudgetActionPauseForApproval.
func EvaluateBudget(budget CostBudget, usage BudgetUsage) (BudgetEvaluation, error) {
	if err := budget.Validate(); err != nil {
		return BudgetEvaluation{}, err
	}
	if math.IsNaN(usage.CostUSD) || math.IsInf(usage.CostUSD, 0) || usage.CostUSD < 0 ||
		usage.TokensUsed < 0 || usage.TurnsUsed < 0 || usage.WallClockElapsed < 0 ||
		usage.AutoRepairRoundsUsed < 0 {
		return BudgetEvaluation{}, ErrInvalidBudgetUsage
	}
	var breached []BudgetTier
	if usage.CostUSD >= budget.CostUSDBudget {
		breached = append(breached, TierCostUSD)
	}
	if usage.TokensUsed >= budget.TokenBudget {
		breached = append(breached, TierTokens)
	}
	if usage.TurnsUsed >= budget.TurnBudget {
		breached = append(breached, TierTurns)
	}
	if usage.WallClockElapsed >= budget.WallClockBudget {
		breached = append(breached, TierWallClock)
	}
	if usage.AutoRepairRoundsUsed >= budget.MaxAutoRepairRounds {
		breached = append(breached, TierAutoRepairRounds)
	}
	if len(breached) > 0 {
		return BudgetEvaluation{
			Exceeded:      true,
			Action:        BudgetActionPauseForApproval,
			BreachedTiers: breached,
		}, nil
	}
	return BudgetEvaluation{
		Exceeded: false,
		Action:   BudgetActionContinue,
	}, nil
}

// LeaseState is the lifecycle state of a GPU resource lease.
type LeaseState string

const (
	LeaseStateActive   LeaseState = "active"
	LeaseStateFrozen   LeaseState = "frozen"
	LeaseStateReleased LeaseState = "released"
	LeaseStateExpired  LeaseState = "expired"
)

// Valid reports whether s is a known lease state.
func (s LeaseState) Valid() bool {
	switch s {
	case LeaseStateActive, LeaseStateFrozen, LeaseStateReleased, LeaseStateExpired:
		return true
	}
	return false
}

// BlocksNewAcquires reports whether a lease in state s still holds the GPU slot.
// Frozen (outcome_unknown) leases MUST continue holding the slot until reconciled.
func (s LeaseState) BlocksNewAcquires() bool {
	return s == LeaseStateActive || s == LeaseStateFrozen
}

// CanTransitionLease reports whether a GPU lease may move from -> to.
// Frozen leases cannot silently expire or resume active without reconciliation;
// they may only move to LeaseStateReleased once reconciled.
func CanTransitionLease(from, to LeaseState) bool {
	if !from.Valid() || !to.Valid() {
		return false
	}
	switch from {
	case LeaseStateActive:
		return to == LeaseStateActive || to == LeaseStateFrozen ||
			to == LeaseStateReleased || to == LeaseStateExpired
	case LeaseStateFrozen:
		return to == LeaseStateReleased
	default:
		return false
	}
}

// GPULease is one fenced lease over a unified physical GPU resource_id.
// Pairing HolderPID with ProcessStartTime guards against OS PID reuse.
type GPULease struct {
	LeaseID          string     `json:"lease_id"`
	ResourceID       string     `json:"resource_id"`
	RunID            string     `json:"run_id"`
	JobID            string     `json:"job_id"`
	HolderDomain     HostDomain `json:"holder_domain"`
	FenceToken       uint64     `json:"fence_token"`
	HolderPID        int        `json:"holder_pid"`
	ProcessStartTime uint64     `json:"process_start_time"`
	DegradedMode     bool       `json:"degraded_mode"`
	State            LeaseState `json:"state"`
	AcquiredAt       time.Time  `json:"acquired_at"`
	RenewedAt        time.Time  `json:"renewed_at"`
	ExpiresAt        time.Time  `json:"expires_at"`
	FrozenReason     string     `json:"frozen_reason,omitempty"`
	FrozenAt         *time.Time `json:"frozen_at,omitempty"`
}

// Validate checks lease invariants including PID-reuse protection and freeze fields.
func (l GPULease) Validate() error {
	if strings.TrimSpace(l.LeaseID) == "" || strings.TrimSpace(l.ResourceID) == "" ||
		strings.TrimSpace(l.RunID) == "" || strings.TrimSpace(l.JobID) == "" ||
		!l.HolderDomain.Valid() || l.FenceToken == 0 || !l.State.Valid() {
		return ErrInvalidLease
	}
	if l.HolderPID <= 0 || l.ProcessStartTime == 0 {
		return ErrPIDIdentityRequired
	}
	if l.AcquiredAt.IsZero() || !l.ExpiresAt.After(l.AcquiredAt) {
		return ErrInvalidLease
	}
	if l.State == LeaseStateFrozen && (strings.TrimSpace(l.FrozenReason) == "" || l.FrozenAt == nil || l.FrozenAt.IsZero()) {
		return ErrInvalidLease
	}
	return nil
}

// MatchesHolderProcess checks both PID and ProcessStartTime to prevent PID-reuse bugs.
func (l GPULease) MatchesHolderProcess(pid int, processStartTime uint64) bool {
	return l.HolderPID > 0 && l.ProcessStartTime > 0 &&
		l.HolderPID == pid && l.ProcessStartTime == processStartTime
}

// LeaseAcquireRequest requests a GPU lease over a unified resource_id.
type LeaseAcquireRequest struct {
	ResourceID       string        `json:"resource_id"`
	RunID            string        `json:"run_id"`
	JobID            string        `json:"job_id"`
	HolderDomain     HostDomain    `json:"holder_domain"`
	HolderPID        int           `json:"holder_pid"`
	ProcessStartTime uint64        `json:"process_start_time"`
	TTL              time.Duration `json:"ttl"`
	DegradedMode     bool          `json:"degraded_mode"`
}

// Validate checks LeaseAcquireRequest invariants.
func (r LeaseAcquireRequest) Validate() error {
	if strings.TrimSpace(r.ResourceID) == "" || strings.TrimSpace(r.RunID) == "" ||
		strings.TrimSpace(r.JobID) == "" || !r.HolderDomain.Valid() || r.TTL <= 0 {
		return ErrInvalidLease
	}
	if r.HolderPID <= 0 || r.ProcessStartTime == 0 {
		return ErrPIDIdentityRequired
	}
	return nil
}

// LeaseRenewRequest extends an active GPU lease under its exact FenceToken.
type LeaseRenewRequest struct {
	LeaseID    string        `json:"lease_id"`
	FenceToken uint64        `json:"fence_token"`
	TTL        time.Duration `json:"ttl"`
}

// LeaseFreezeRequest freezes a GPU lease when a job enters outcome_unknown.
type LeaseFreezeRequest struct {
	LeaseID    string `json:"lease_id"`
	FenceToken uint64 `json:"fence_token"`
	Reason     string `json:"reason"`
}

// LeaseReleaseRequest releases a GPU lease. Releasing a frozen lease requires
// Reconciled=true to prove the GPU process is no longer occupying VRAM.
type LeaseReleaseRequest struct {
	LeaseID    string `json:"lease_id"`
	FenceToken uint64 `json:"fence_token"`
	Reconciled bool   `json:"reconciled"`
}

// ValidateLeaseRenew checks fence token and active state before renewing a lease.
func ValidateLeaseRenew(lease GPULease, req LeaseRenewRequest) error {
	if strings.TrimSpace(req.LeaseID) == "" || req.LeaseID != lease.LeaseID || req.TTL <= 0 || lease.FenceToken == 0 {
		return ErrInvalidLease
	}
	if req.FenceToken == 0 || req.FenceToken != lease.FenceToken {
		return ErrStaleFenceToken
	}
	if lease.State == LeaseStateFrozen {
		return ErrLeaseFrozen
	}
	if !CanTransitionLease(lease.State, LeaseStateActive) {
		return ErrInvalidLeaseTransition
	}
	return nil
}

// ValidateLeaseFreeze checks fence token and active state before freezing on outcome_unknown.
func ValidateLeaseFreeze(lease GPULease, req LeaseFreezeRequest) error {
	if strings.TrimSpace(req.LeaseID) == "" || req.LeaseID != lease.LeaseID ||
		strings.TrimSpace(req.Reason) == "" || lease.FenceToken == 0 {
		return ErrInvalidLease
	}
	if req.FenceToken == 0 || req.FenceToken != lease.FenceToken {
		return ErrStaleFenceToken
	}
	if !CanTransitionLease(lease.State, LeaseStateFrozen) {
		return ErrInvalidLeaseTransition
	}
	return nil
}

// ValidateLeaseRelease checks fence token and mandatory reconciliation for frozen leases.
func ValidateLeaseRelease(lease GPULease, req LeaseReleaseRequest) error {
	if strings.TrimSpace(req.LeaseID) == "" || req.LeaseID != lease.LeaseID || lease.FenceToken == 0 {
		return ErrInvalidLease
	}
	if req.FenceToken == 0 || req.FenceToken != lease.FenceToken {
		return ErrStaleFenceToken
	}
	if lease.State == LeaseStateFrozen && !req.Reconciled {
		return ErrReconciliationRequired
	}
	if !CanTransitionLease(lease.State, LeaseStateReleased) {
		return ErrInvalidLeaseTransition
	}
	return nil
}

// GPULeaseBroker manages concurrency-bounded, fenced physical GPU leases across
// Windows and WSL2 hosts.
type GPULeaseBroker interface {
	Acquire(ctx context.Context, req LeaseAcquireRequest) (GPULease, error)
	Renew(ctx context.Context, req LeaseRenewRequest) (GPULease, error)
	FreezeOnOutcomeUnknown(ctx context.Context, req LeaseFreezeRequest) (GPULease, error)
	Release(ctx context.Context, req LeaseReleaseRequest) error
	Get(ctx context.Context, leaseID string) (GPULease, bool, error)
	ListByResource(ctx context.Context, resourceID string) ([]GPULease, error)
	ConcurrencyLimits() ConcurrencyLimits
}

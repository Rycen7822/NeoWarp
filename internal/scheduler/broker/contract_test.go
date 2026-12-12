package broker

import (
	"errors"
	"math"
	"slices"
	"testing"
	"time"
)

func TestDefaultConcurrencyLimits(t *testing.T) {
	lim := DefaultConcurrencyLimits()
	if lim.MaxSoftwareAgents != 2 || lim.MaxHeavyTestPipelines != 1 || lim.MaxExperimentsPerPhysicalGPU != 1 {
		t.Fatalf("unexpected default concurrency limits: %+v", lim)
	}
	if err := lim.Validate(); err != nil {
		t.Fatalf("default limits failed validation: %v", err)
	}

	bad := lim
	bad.MaxExperimentsPerPhysicalGPU = 0
	if !errors.Is(bad.Validate(), ErrInvalidConcurrencyLimits) {
		t.Fatalf("zero GPU concurrency limit must fail, got %v", bad.Validate())
	}
}

func TestCrossHostWindowsWSL2NVMLGPUMapping(t *testing.T) {
	uuidWin := "GPU-12345678-90AB-CDEF-1234-567890ABCDEF"
	uuidWSL := "gpu-12345678-90ab-cdef-1234-567890abcdef"

	winMap := MapGPUResource(GPUProbeObservation{
		HostID:      "workstation-01",
		HostDomain:  HostDomainWindows,
		DeviceIndex: 0,
		NVMLUUID:    uuidWin,
	})
	wslMap := MapGPUResource(GPUProbeObservation{
		HostID:      "workstation-01",
		HostDomain:  HostDomainWSL2,
		Distro:      "Ubuntu-24.04",
		DeviceIndex: 0,
		NVMLUUID:    uuidWSL,
	})

	if winMap.DegradedMode || winMap.UIWarningFlag || wslMap.DegradedMode || wslMap.UIWarningFlag {
		t.Fatalf("valid NVML UUID must not enter degraded mode: win=%+v wsl=%+v", winMap, wslMap)
	}
	if winMap.ResourceID != wslMap.ResourceID {
		t.Fatalf("Windows and WSL2 observations of same physical GPU must share resource_id: %q != %q",
			winMap.ResourceID, wslMap.ResourceID)
	}
	if winMap.CanonicalNVMLUUID != "GPU-12345678-90ab-cdef-1234-567890abcdef" {
		t.Fatalf("unexpected canonical NVML UUID: %q", winMap.CanonicalNVMLUUID)
	}

	// MIG UUIDs must also normalize cleanly.
	mig := MapGPUResource(GPUProbeObservation{
		HostDomain: HostDomainLinux,
		NVMLUUID:   "MIG-GPU-12345678-90ab-cdef-1234-567890abcdef/1/0",
	})
	if mig.DegradedMode || mig.UIWarningFlag {
		t.Fatalf("valid MIG UUID must not degrade: %+v", mig)
	}
}

func TestNVMLUnavailableDegradedSingleHostSlotAndUIWarning(t *testing.T) {
	badInputs := []GPUProbeObservation{
		{HostDomain: HostDomainWindows, NVMLUUID: ""},
		{HostDomain: HostDomainWSL2, NVMLUUID: "N/A"},
		{HostDomain: HostDomainWindows, NVMLUUID: "GPU-00000000-0000-0000-0000-000000000000"},
		{HostDomain: HostDomainWSL2, NVMLUUID: "GPU-12345678-90ab-cdef-1234-567890abcdef", ProbeError: "nvml init failed"},
		{HostDomain: HostDomainWindows, NVMLUUID: "../inject:gpu"},
	}

	var sharedID string
	for i, obs := range badInputs {
		m := MapGPUResource(obs)
		if !m.DegradedMode || !m.UIWarningFlag {
			t.Errorf("case %d: expected DegradedMode=true and UIWarningFlag=true, got %+v", i, m)
		}
		if m.UIWarningCode != UIWarningNVMLUnavailable || m.UIWarningMessage == "" {
			t.Errorf("case %d: missing UI warning metadata: %+v", i, m)
		}
		if sharedID == "" {
			sharedID = m.ResourceID
		} else if m.ResourceID != sharedID {
			t.Errorf("case %d: Windows+WSL2 degraded observations must share single host slot %q, got %q",
				i, sharedID, m.ResourceID)
		}
	}
}

func TestFourTierHardCostBudgetAnySingleTierPauses(t *testing.T) {
	budget := DefaultCostBudget()
	if err := budget.Validate(); err != nil {
		t.Fatalf("default cost budget invalid: %v", err)
	}

	okEval, err := EvaluateBudget(budget, BudgetUsage{
		CostUSD:              1.50,
		TokensUsed:           100_000,
		TurnsUsed:            10,
		WallClockElapsed:     10 * time.Minute,
		AutoRepairRoundsUsed: 1,
	})
	if err != nil || okEval.Exceeded || okEval.Action != BudgetActionContinue {
		t.Fatalf("expected continue under budget, got eval=%+v err=%v", okEval, err)
	}

	cases := []struct {
		name  string
		usage BudgetUsage
		tier  BudgetTier
	}{
		{"cost_usd", BudgetUsage{CostUSD: budget.CostUSDBudget}, TierCostUSD},
		{"tokens", BudgetUsage{TokensUsed: budget.TokenBudget}, TierTokens},
		{"turns", BudgetUsage{TurnsUsed: budget.TurnBudget}, TierTurns},
		{"wall_clock", BudgetUsage{WallClockElapsed: budget.WallClockBudget}, TierWallClock},
		{"auto_repair", BudgetUsage{AutoRepairRoundsUsed: budget.MaxAutoRepairRounds}, TierAutoRepairRounds},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eval, err := EvaluateBudget(budget, tc.usage)
			if err != nil {
				t.Fatalf("EvaluateBudget unexpected error: %v", err)
			}
			if !eval.Exceeded || eval.Action != BudgetActionPauseForApproval {
				t.Fatalf("tier %s hit must pause for approval, got %+v", tc.tier, eval)
			}
			if !slices.Contains(eval.BreachedTiers, tc.tier) {
				t.Fatalf("expected breached tier %s, got %v", tc.tier, eval.BreachedTiers)
			}
		})
	}

	// NaN / Inf / negative budget or usage must be rejected.
	nanBudget := budget
	nanBudget.CostUSDBudget = math.NaN()
	if !errors.Is(nanBudget.Validate(), ErrInvalidCostBudget) {
		t.Fatal("NaN CostUSDBudget must fail validation")
	}
	if _, err := EvaluateBudget(budget, BudgetUsage{CostUSD: -1}); !errors.Is(err, ErrInvalidBudgetUsage) {
		t.Fatalf("negative usage must fail, got %v", err)
	}
}

func TestGPULeaseLifecycleFreezeOnOutcomeUnknownAndPIDReuseGuard(t *testing.T) {
	now := time.Now().UTC()
	acq := LeaseAcquireRequest{
		ResourceID:       "gpu:nvml:gpu-12345678-90ab-cdef-1234-567890abcdef",
		RunID:            "run-exp-1",
		JobID:            "job-1",
		HolderDomain:     HostDomainWSL2,
		HolderPID:        4242,
		ProcessStartTime: 987654321,
		TTL:              2 * time.Minute,
	}
	if err := acq.Validate(); err != nil {
		t.Fatalf("valid acquire request failed: %v", err)
	}

	// Missing ProcessStartTime must fail (PID-reuse guard).
	noStart := acq
	noStart.ProcessStartTime = 0
	if !errors.Is(noStart.Validate(), ErrPIDIdentityRequired) {
		t.Fatalf("expected ErrPIDIdentityRequired, got %v", noStart.Validate())
	}

	lease := GPULease{
		LeaseID:          "lease-1",
		ResourceID:       acq.ResourceID,
		RunID:            acq.RunID,
		JobID:            acq.JobID,
		HolderDomain:     acq.HolderDomain,
		FenceToken:       11,
		HolderPID:        4242,
		ProcessStartTime: 987654321,
		State:            LeaseStateActive,
		AcquiredAt:       now,
		RenewedAt:        now,
		ExpiresAt:        now.Add(2 * time.Minute),
	}
	if err := lease.Validate(); err != nil {
		t.Fatalf("valid active lease failed: %v", err)
	}

	// PID-reuse guard: same PID with different start time MUST NOT match.
	if !lease.MatchesHolderProcess(4242, 987654321) {
		t.Fatal("expected exact PID+ProcessStartTime match")
	}
	if lease.MatchesHolderProcess(4242, 111111111) {
		t.Fatal("recycled PID with different ProcessStartTime must not match")
	}

	// Stale fence token must be rejected on renew, freeze, and release.
	staleRenew := LeaseRenewRequest{LeaseID: "lease-1", FenceToken: 10, TTL: time.Minute}
	if err := ValidateLeaseRenew(lease, staleRenew); !errors.Is(err, ErrStaleFenceToken) {
		t.Fatalf("stale renew fence token must fail, got %v", err)
	}
	okRenew := LeaseRenewRequest{LeaseID: "lease-1", FenceToken: 11, TTL: time.Minute}
	if err := ValidateLeaseRenew(lease, okRenew); err != nil {
		t.Fatalf("valid renew failed: %v", err)
	}

	// Freeze on outcome_unknown: keeps GPU slot blocked and rejects renew or unreconciled release.
	freezeReq := LeaseFreezeRequest{LeaseID: "lease-1", FenceToken: 11, Reason: "outcome_unknown"}
	if err := ValidateLeaseFreeze(lease, freezeReq); err != nil {
		t.Fatalf("valid freeze failed: %v", err)
	}
	frozenAt := now.Add(time.Minute)
	frozen := lease
	frozen.State = LeaseStateFrozen
	frozen.FrozenReason = "outcome_unknown"
	frozen.FrozenAt = &frozenAt
	if err := frozen.Validate(); err != nil {
		t.Fatalf("valid frozen lease failed: %v", err)
	}
	if !frozen.State.BlocksNewAcquires() {
		t.Fatal("frozen outcome_unknown lease must continue blocking new acquires")
	}
	if err := ValidateLeaseRenew(frozen, okRenew); !errors.Is(err, ErrLeaseFrozen) {
		t.Fatalf("renewing frozen lease must fail with ErrLeaseFrozen, got %v", err)
	}
	unreconciledRel := LeaseReleaseRequest{LeaseID: "lease-1", FenceToken: 11, Reconciled: false}
	if err := ValidateLeaseRelease(frozen, unreconciledRel); !errors.Is(err, ErrReconciliationRequired) {
		t.Fatalf("unreconciled release of frozen lease must fail with ErrReconciliationRequired, got %v", err)
	}
	reconciledRel := LeaseReleaseRequest{LeaseID: "lease-1", FenceToken: 11, Reconciled: true}
	if err := ValidateLeaseRelease(frozen, reconciledRel); err != nil {
		t.Fatalf("reconciled release of frozen lease must succeed, got %v", err)
	}
	// Zero FenceToken on either lease or request must be rejected for renew, freeze, release.
	zeroLease := lease
	zeroLease.FenceToken = 0
	zeroRenew := LeaseRenewRequest{LeaseID: "lease-1", FenceToken: 0, TTL: time.Minute}
	zeroFreeze := LeaseFreezeRequest{LeaseID: "lease-1", FenceToken: 0, Reason: "outcome_unknown"}
	zeroRelease := LeaseReleaseRequest{LeaseID: "lease-1", FenceToken: 0, Reconciled: true}
	if err := ValidateLeaseRenew(zeroLease, zeroRenew); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("zero lease FenceToken on renew must fail with ErrInvalidLease, got %v", err)
	}
	if err := ValidateLeaseFreeze(zeroLease, zeroFreeze); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("zero lease FenceToken on freeze must fail with ErrInvalidLease, got %v", err)
	}
	if err := ValidateLeaseRelease(zeroLease, zeroRelease); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("zero lease FenceToken on release must fail with ErrInvalidLease, got %v", err)
	}
	if err := ValidateLeaseRenew(lease, zeroRenew); !errors.Is(err, ErrStaleFenceToken) {
		t.Fatalf("zero req FenceToken on renew must fail with ErrStaleFenceToken, got %v", err)
	}
	if err := ValidateLeaseFreeze(lease, zeroFreeze); !errors.Is(err, ErrStaleFenceToken) {
		t.Fatalf("zero req FenceToken on freeze must fail with ErrStaleFenceToken, got %v", err)
	}
	if err := ValidateLeaseRelease(lease, zeroRelease); !errors.Is(err, ErrStaleFenceToken) {
		t.Fatalf("zero req FenceToken on release must fail with ErrStaleFenceToken, got %v", err)
	}

	if CanTransitionLease(LeaseStateFrozen, LeaseStateExpired) || CanTransitionLease(LeaseStateReleased, LeaseStateActive) {
		t.Fatal("forbidden lease transitions must be rejected")
	}
}

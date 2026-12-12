package broker

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start.UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestBrokerConcurrencyLimitsValidationAndSlots(t *testing.T) {
	if _, err := NewBroker(WithLimits(ConcurrencyLimits{
		MaxSoftwareAgents:            0,
		MaxHeavyTestPipelines:        1,
		MaxExperimentsPerPhysicalGPU: 1,
	})); !errors.Is(err, ErrInvalidConcurrencyLimits) {
		t.Fatalf("expected ErrInvalidConcurrencyLimits, got %v", err)
	}

	b, err := NewBroker()
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}
	lim := b.ConcurrencyLimits()
	if lim.MaxSoftwareAgents != 2 || lim.MaxHeavyTestPipelines != 1 ||
		lim.MaxExperimentsPerPhysicalGPU != 1 {
		t.Fatalf("unexpected default limits: %+v", lim)
	}

	ctx := context.Background()
	s1, err := b.AcquireSlot(ctx, SlotSoftwareAgent, "run-1", "job-1")
	if err != nil {
		t.Fatalf("AcquireSlot 1: %v", err)
	}
	s2, err := b.AcquireSlot(ctx, SlotSoftwareAgent, "run-2", "job-2")
	if err != nil {
		t.Fatalf("AcquireSlot 2: %v", err)
	}
	if b.ActiveSlotCount(SlotSoftwareAgent) != 2 {
		t.Fatalf("ActiveSlotCount(software_agent) = %d, want 2", b.ActiveSlotCount(SlotSoftwareAgent))
	}

	// 3rd software agent must wait until one of the 2 releases.
	waitCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := b.AcquireSlot(waitCtx, SlotSoftwareAgent, "run-3", "job-3"); !errors.Is(
		err, context.DeadlineExceeded,
	) {
		t.Fatalf("3rd software agent should block until deadline, got %v", err)
	}

	// Heavy test pipeline limit = 1 is independent of software agents.
	h1, err := b.AcquireSlot(ctx, SlotHeavyTestPipeline, "run-h1", "job-h1")
	if err != nil {
		t.Fatalf("AcquireSlot heavy 1: %v", err)
	}
	hWaitCtx, hCancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer hCancel()
	if _, err := b.AcquireSlot(hWaitCtx, SlotHeavyTestPipeline, "run-h2", "job-h2"); !errors.Is(
		err, context.DeadlineExceeded,
	) {
		t.Fatalf("2nd heavy pipeline should block until deadline, got %v", err)
	}

	// Stale / zero fence token rejected on ReleaseSlot.
	if err := b.ReleaseSlot(s1.SlotID, 0); !errors.Is(err, ErrStaleFenceToken) {
		t.Fatalf("zero fence token on ReleaseSlot must fail, got %v", err)
	}
	if err := b.ReleaseSlot(s1.SlotID, s1.FenceToken+99); !errors.Is(err, ErrStaleFenceToken) {
		t.Fatalf("stale fence token on ReleaseSlot must fail, got %v", err)
	}

	// Queue a 3rd software agent and release s1 so it wakes immediately.
	s3Ch := make(chan SlotLease, 1)
	go func() {
		sl, aErr := b.AcquireSlot(ctx, SlotSoftwareAgent, "run-3", "job-3")
		if aErr == nil {
			s3Ch <- sl
		}
	}()
	time.Sleep(25 * time.Millisecond)
	if err := b.ReleaseSlot(s1.SlotID, s1.FenceToken); err != nil {
		t.Fatalf("ReleaseSlot s1: %v", err)
	}
	select {
	case s3 := <-s3Ch:
		if s3.FenceToken <= s2.FenceToken {
			t.Fatalf("expected monotonic fence token: s2=%d s3=%d", s2.FenceToken, s3.FenceToken)
		}
		_ = b.ReleaseSlot(s3.SlotID, s3.FenceToken)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queued software agent slot")
	}
	_ = b.ReleaseSlot(s2.SlotID, s2.FenceToken)
	_ = b.ReleaseSlot(h1.SlotID, h1.FenceToken)
}

func TestBrokerCrossHostWindowsWSL2SameUUIDMutualExclusion(t *testing.T) {
	b, err := NewBroker()
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}
	ctx := context.Background()

	winObs := GPUProbeObservation{
		HostID:      "workstation-1",
		HostDomain:  HostDomainWindows,
		DeviceIndex: 0,
		NVMLUUID:    "GPU-92B27FBC-268C-C3A6-B2DE-FF15CAF8B2A1",
	}
	wslObs := GPUProbeObservation{
		HostID:      "workstation-1",
		HostDomain:  HostDomainWSL2,
		Distro:      "Ubuntu-24.04",
		DeviceIndex: 0,
		NVMLUUID:    "gpu-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1",
	}

	winLease, winMap, err := b.AcquireForObservation(ctx, winObs, LeaseAcquireRequest{
		RunID:            "run-win",
		JobID:            "job-win",
		HolderPID:        5001,
		ProcessStartTime: 100001,
		TTL:              2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Windows acquire failed: %v", err)
	}
	if winMap.DegradedMode || winLease.FenceToken == 0 {
		t.Fatalf("unexpected Windows lease/map: lease=%+v map=%+v", winLease, winMap)
	}

	// Second request from WSL2 targeting same physical GPU UUID must queue.
	acquiredWSL := make(chan GPULease, 1)
	wslErrCh := make(chan error, 1)
	go func() {
		l, m, aErr := b.AcquireForObservation(ctx, wslObs, LeaseAcquireRequest{
			RunID:            "run-wsl",
			JobID:            "job-wsl",
			HolderPID:        6002,
			ProcessStartTime: 200002,
			TTL:              2 * time.Minute,
		})
		if aErr != nil {
			wslErrCh <- aErr
			return
		}
		if m.ResourceID != winMap.ResourceID {
			wslErrCh <- fmt.Errorf("resource mismatch: %q != %q", m.ResourceID, winMap.ResourceID)
			return
		}
		acquiredWSL <- l
	}()

	select {
	case l := <-acquiredWSL:
		t.Fatalf("WSL2 must not acquire GPU while Windows holds it: %+v", l)
	case err := <-wslErrCh:
		t.Fatalf("unexpected WSL2 error: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	// Release Windows lease; WSL2 waiter must now acquire cleanly.
	if err := b.Release(ctx, LeaseReleaseRequest{
		LeaseID:    winLease.LeaseID,
		FenceToken: winLease.FenceToken,
	}); err != nil {
		t.Fatalf("Windows release failed: %v", err)
	}

	select {
	case wslLease := <-acquiredWSL:
		if wslLease.FenceToken <= winLease.FenceToken {
			t.Fatalf("fence token must increase: win=%d wsl=%d",
				winLease.FenceToken, wslLease.FenceToken)
		}
		if wslLease.ResourceID != winLease.ResourceID {
			t.Fatalf("resource_id mismatch: %q != %q", wslLease.ResourceID, winLease.ResourceID)
		}
		if err := b.Release(ctx, LeaseReleaseRequest{
			LeaseID:    wslLease.LeaseID,
			FenceToken: wslLease.FenceToken,
		}); err != nil {
			t.Fatalf("WSL2 release failed: %v", err)
		}
	case err := <-wslErrCh:
		t.Fatalf("WSL2 acquire error: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WSL2 to acquire GPU after Windows release")
	}
}

func TestBrokerDegradedSingleSlotMutualExclusionAndWarning(t *testing.T) {
	b, err := NewBroker()
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}
	ctx := context.Background()

	winLease, winMap, err := b.AcquireForObservation(ctx, GPUProbeObservation{
		HostDomain: HostDomainWindows,
		NVMLUUID:   "",
	}, LeaseAcquireRequest{
		RunID:            "run-deg-win",
		JobID:            "job-deg-win",
		HolderPID:        111,
		ProcessStartTime: 9001,
		TTL:              time.Minute,
	})
	if err != nil {
		t.Fatalf("degraded Windows acquire failed: %v", err)
	}
	if !winMap.DegradedMode || !winMap.UIWarningFlag ||
		winMap.UIWarningCode != UIWarningNVMLUnavailable || !winLease.DegradedMode {
		t.Fatalf("expected degraded mode and UI warning, got map=%+v lease=%+v", winMap, winLease)
	}

	// WSL2 degraded observation must contend on the exact same shared host slot.
	wslMap := MapGPUResource(GPUProbeObservation{
		HostDomain: HostDomainWSL2,
		Distro:     "Ubuntu-24.04",
		ProbeError: "nvml unavailable",
	})
	if wslMap.ResourceID != winMap.ResourceID {
		t.Fatalf("degraded Windows and WSL2 must share slot: %q != %q",
			winMap.ResourceID, wslMap.ResourceID)
	}
	if _, err := b.TryAcquire(LeaseAcquireRequest{
		ResourceID:       wslMap.ResourceID,
		RunID:            "run-deg-wsl",
		JobID:            "job-deg-wsl",
		HolderDomain:     HostDomainWSL2,
		HolderPID:        222,
		ProcessStartTime: 9002,
		TTL:              time.Minute,
		DegradedMode:     true,
	}); !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("expected ErrResourceBusy on degraded shared slot, got %v", err)
	}

	// Cross-barrier: while degraded slot is active, a normal NVML acquire must also wait.
	if _, err := b.TryAcquire(LeaseAcquireRequest{
		ResourceID:       "gpu:nvml:gpu-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1",
		RunID:            "run-nvml",
		JobID:            "job-nvml",
		HolderDomain:     HostDomainWindows,
		HolderPID:        333,
		ProcessStartTime: 9003,
		TTL:              time.Minute,
	}); !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("NVML acquire must not overlap active degraded host slot, got %v", err)
	}

	// Release degraded slot: two distinct non-degraded physical GPUs can run concurrently.
	if err := b.Release(ctx, LeaseReleaseRequest{
		LeaseID:    winLease.LeaseID,
		FenceToken: winLease.FenceToken,
	}); err != nil {
		t.Fatalf("release degraded slot: %v", err)
	}
	g1, err := b.TryAcquire(LeaseAcquireRequest{
		ResourceID:       "gpu:nvml:gpu-11111111-2222-3333-4444-555555555555",
		RunID:            "run-g1",
		JobID:            "job-g1",
		HolderDomain:     HostDomainWindows,
		HolderPID:        444,
		ProcessStartTime: 9004,
		TTL:              time.Minute,
	})
	if err != nil {
		t.Fatalf("acquire GPU 1: %v", err)
	}
	g2, err := b.TryAcquire(LeaseAcquireRequest{
		ResourceID:       "gpu:nvml:gpu-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		RunID:            "run-g2",
		JobID:            "job-g2",
		HolderDomain:     HostDomainWSL2,
		HolderPID:        555,
		ProcessStartTime: 9005,
		TTL:              time.Minute,
	})
	if err != nil {
		t.Fatalf("distinct physical GPU 2 should acquire in parallel: %v", err)
	}
	// While NVML GPU leases are active, a degraded request must wait (no collision).
	if _, err := b.TryAcquire(LeaseAcquireRequest{
		ResourceID:       wslMap.ResourceID,
		RunID:            "run-deg-after",
		JobID:            "job-deg-after",
		HolderDomain:     HostDomainWSL2,
		HolderPID:        666,
		ProcessStartTime: 9006,
		TTL:              time.Minute,
		DegradedMode:     true,
	}); !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("degraded acquire must not overlap active NVML GPU lease, got %v", err)
	}
	_ = b.Release(ctx, LeaseReleaseRequest{LeaseID: g1.LeaseID, FenceToken: g1.FenceToken})
	_ = b.Release(ctx, LeaseReleaseRequest{LeaseID: g2.LeaseID, FenceToken: g2.FenceToken})

	// Uppercase degraded slot ID must canonicalize consistently for byResource & ListByResource.
	upperDeg, err := b.Acquire(ctx, LeaseAcquireRequest{
		ResourceID:       "GPU:HOST:LOCAL:SHARED-SLOT-0",
		RunID:            "run-deg-upper",
		JobID:            "job-deg-upper",
		HolderDomain:     HostDomainWindows,
		HolderPID:        777,
		ProcessStartTime: 9007,
		TTL:              time.Minute,
	})
	if err != nil {
		t.Fatalf("acquire uppercase degraded slot: %v", err)
	}
	if upperDeg.ResourceID != "gpu:host:local:shared-slot-0" || !upperDeg.DegradedMode {
		t.Fatalf("expected canonical lowercase degraded slot, got %+v", upperDeg)
	}
	listedLower, err := b.ListByResource(ctx, "gpu:host:local:shared-slot-0")
	if err != nil {
		t.Fatalf("ListByResource lower: %v", err)
	}
	listedUpper, err := b.ListByResource(ctx, "GPU:HOST:LOCAL:SHARED-SLOT-0")
	if err != nil {
		t.Fatalf("ListByResource upper: %v", err)
	}
	if len(listedLower) != len(listedUpper) || len(listedLower) < 2 {
		t.Fatalf("expected matching degraded slot listings: lower=%d upper=%d",
			len(listedLower), len(listedUpper))
	}
	_ = b.Release(ctx, LeaseReleaseRequest{
		LeaseID:    upperDeg.LeaseID,
		FenceToken: upperDeg.FenceToken,
	})
}

func TestBrokerCancelledDegradedWaiterUnblocksQueuedGPUWaiter(t *testing.T) {
	for _, freezeA := range []bool{false, true} {
		name := "gpu_a_active"
		if freezeA {
			name = "gpu_a_frozen"
		}
		t.Run(name, func(t *testing.T) {
			b, err := NewBroker()
			if err != nil {
				t.Fatalf("NewBroker: %v", err)
			}
			ctx := context.Background()
			gpuA := "gpu:nvml:gpu-11111111-2222-3333-4444-555555555555"
			gpuB := "gpu:nvml:gpu-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

			leaseA, err := b.Acquire(ctx, LeaseAcquireRequest{
				ResourceID:       gpuA,
				RunID:            "run-a",
				JobID:            "job-a",
				HolderDomain:     HostDomainWindows,
				HolderPID:        101,
				ProcessStartTime: 1001,
				TTL:              5 * time.Minute,
			})
			if err != nil {
				t.Fatalf("acquire GPU-A: %v", err)
			}
			if freezeA {
				if _, err := b.FreezeOnOutcomeUnknown(ctx, LeaseFreezeRequest{
					LeaseID:    leaseA.LeaseID,
					FenceToken: leaseA.FenceToken,
					Reason:     "outcome_unknown",
				}); err != nil {
					t.Fatalf("freeze GPU-A: %v", err)
				}
			}

			// W1 (degraded slot) queues behind GPU-A.
			w1Ctx, w1Cancel := context.WithCancel(ctx)
			w1Done := make(chan error, 1)
			go func() {
				_, wErr := b.Acquire(w1Ctx, LeaseAcquireRequest{
					ResourceID:       "gpu:host:local:shared-slot-0",
					RunID:            "run-w1",
					JobID:            "job-w1",
					HolderDomain:     HostDomainWSL2,
					HolderPID:        102,
					ProcessStartTime: 1002,
					TTL:              time.Minute,
					DegradedMode:     true,
				})
				w1Done <- wErr
			}()
			time.Sleep(25 * time.Millisecond)

			// W2 (GPU-B, which is free!) queues behind W1 due to degraded FIFO barrier.
			w2LeaseCh := make(chan GPULease, 1)
			w2ErrCh := make(chan error, 1)
			go func() {
				l, wErr := b.Acquire(ctx, LeaseAcquireRequest{
					ResourceID:       gpuB,
					RunID:            "run-w2",
					JobID:            "job-w2",
					HolderDomain:     HostDomainWSL2,
					HolderPID:        103,
					ProcessStartTime: 1003,
					TTL:              time.Minute,
				})
				if wErr != nil {
					w2ErrCh <- wErr
					return
				}
				w2LeaseCh <- l
			}()
			time.Sleep(25 * time.Millisecond)

			// Cancel W1: W2 must immediately acquire free GPU-B without deadlocking.
			w1Cancel()
			select {
			case err := <-w1Done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected W1 context.Canceled, got %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for W1 cancellation")
			}

			select {
			case leaseB := <-w2LeaseCh:
				if leaseB.ResourceID != gpuB || leaseB.State != LeaseStateActive {
					t.Fatalf("unexpected GPU-B lease for W2: %+v", leaseB)
				}
				_ = b.Release(ctx, LeaseReleaseRequest{
					LeaseID:    leaseB.LeaseID,
					FenceToken: leaseB.FenceToken,
				})
			case err := <-w2ErrCh:
				t.Fatalf("W2 failed after W1 cancel: %v", err)
			case <-time.After(time.Second):
				t.Fatal("deadlock: W2 hung on free GPU-B after degraded waiter W1 cancelled")
			}

			_ = b.Release(ctx, LeaseReleaseRequest{
				LeaseID:    leaseA.LeaseID,
				FenceToken: leaseA.FenceToken,
				Reconciled: freezeA,
			})
		})
	}
}

func TestBrokerFreezeOnOutcomeUnknownNeverExpiresAndBlocksUntilReconciled(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC))
	b, err := NewBroker(WithClock(clk.Now))
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}
	ctx := context.Background()
	resID := "gpu:nvml:gpu-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1"

	lease1, err := b.Acquire(ctx, LeaseAcquireRequest{
		ResourceID:       resID,
		RunID:            "run-1",
		JobID:            "job-1",
		HolderDomain:     HostDomainWSL2,
		HolderPID:        4242,
		ProcessStartTime: 88888,
		TTL:              2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}

	frozen, err := b.FreezeOnOutcomeUnknown(ctx, LeaseFreezeRequest{
		LeaseID:    lease1.LeaseID,
		FenceToken: lease1.FenceToken,
		Reason:     "outcome_unknown: runner heartbeat lost",
	})
	if err != nil {
		t.Fatalf("FreezeLease: %v", err)
	}
	if frozen.State != LeaseStateFrozen || frozen.FrozenAt == nil || frozen.FrozenReason == "" {
		t.Fatalf("unexpected frozen lease state: %+v", frozen)
	}

	// Advance clock far past original TTL; frozen lease MUST NEVER expire.
	clk.Advance(24 * time.Hour)
	if reaped := b.ReapExpired(); reaped != 0 {
		t.Fatalf("frozen lease must never be reaped, got reaped=%d", reaped)
	}

	// Renewing frozen lease must fail with ErrLeaseFrozen.
	if _, err := b.Renew(ctx, LeaseRenewRequest{
		LeaseID:    lease1.LeaseID,
		FenceToken: lease1.FenceToken,
		TTL:        time.Minute,
	}); !errors.Is(err, ErrLeaseFrozen) {
		t.Fatalf("expected ErrLeaseFrozen on renew, got %v", err)
	}

	// TryAcquire from another task must fail with ErrLeaseFrozen.
	req2 := LeaseAcquireRequest{
		ResourceID:       resID,
		RunID:            "run-2",
		JobID:            "job-2",
		HolderDomain:     HostDomainWindows,
		HolderPID:        9999,
		ProcessStartTime: 77777,
		TTL:              time.Minute,
	}
	if _, err := b.TryAcquire(req2); !errors.Is(err, ErrLeaseFrozen) {
		t.Fatalf("TryAcquire on frozen GPU must return ErrLeaseFrozen, got %v", err)
	}

	// Blocking Acquire with short deadline must fail wrapping both ErrLeaseFrozen and DeadlineExceeded.
	shortCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if _, err := b.Acquire(shortCtx, req2); !errors.Is(err, ErrLeaseFrozen) ||
		!errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected ErrLeaseFrozen + DeadlineExceeded, got %v", err)
	}

	// Unreconciled Release must be rejected with ErrReconciliationRequired.
	if err := b.Release(ctx, LeaseReleaseRequest{
		LeaseID:    lease1.LeaseID,
		FenceToken: lease1.FenceToken,
		Reconciled: false,
	}); !errors.Is(err, ErrReconciliationRequired) {
		t.Fatalf("expected ErrReconciliationRequired, got %v", err)
	}
	if err := b.ReconcileAndRelease(ctx, lease1.LeaseID, lease1.FenceToken, "   "); !errors.Is(
		err, ErrReconciliationRequired,
	) {
		t.Fatalf("empty reconciliation note must fail with ErrReconciliationRequired, got %v", err)
	}

	// Queue task 2 and unlock via ReconcileAndRelease; task 2 must acquire cleanly.
	acquired2 := make(chan GPULease, 1)
	go func() {
		l, aErr := b.Acquire(ctx, req2)
		if aErr == nil {
			acquired2 <- l
		}
	}()
	time.Sleep(30 * time.Millisecond)

	if err := b.ReconcileAndRelease(
		ctx, lease1.LeaseID, lease1.FenceToken, "verified nvidia-smi shows 0 MiB VRAM in use",
	); err != nil {
		t.Fatalf("ReconcileAndRelease: %v", err)
	}

	select {
	case lease2 := <-acquired2:
		if lease2.State != LeaseStateActive || lease2.FenceToken <= lease1.FenceToken {
			t.Fatalf("unexpected lease2 after reconciliation: %+v", lease2)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queued task after frozen lease reconciliation")
	}
}

func TestBrokerStaleAndZeroFenceTokenRejectionAndExpiry(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC))
	b, err := NewBroker(WithClock(clk.Now))
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}
	ctx := context.Background()
	resID := "gpu:nvml:gpu-12345678-90ab-cdef-1234-567890abcdef"

	// Missing PID identity must be rejected.
	if _, err := b.Acquire(ctx, LeaseAcquireRequest{
		ResourceID:       resID,
		RunID:            "run-bad",
		JobID:            "job-bad",
		HolderDomain:     HostDomainWindows,
		HolderPID:        100,
		ProcessStartTime: 0,
		TTL:              time.Minute,
	}); !errors.Is(err, ErrPIDIdentityRequired) {
		t.Fatalf("expected ErrPIDIdentityRequired, got %v", err)
	}

	l1, err := b.Acquire(ctx, LeaseAcquireRequest{
		ResourceID:       resID,
		RunID:            "run-1",
		JobID:            "job-1",
		HolderDomain:     HostDomainWindows,
		HolderPID:        100,
		ProcessStartTime: 1000,
		TTL:              time.Minute,
	})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	// Zero and stale fence tokens rejected across renew, freeze, release.
	for _, badToken := range []uint64{0, l1.FenceToken + 1} {
		if _, err := b.Renew(ctx, LeaseRenewRequest{
			LeaseID: l1.LeaseID, FenceToken: badToken, TTL: time.Minute,
		}); !errors.Is(err, ErrStaleFenceToken) {
			t.Fatalf("Renew(token=%d) = %v, want ErrStaleFenceToken", badToken, err)
		}
		if _, err := b.FreezeOnOutcomeUnknown(ctx, LeaseFreezeRequest{
			LeaseID: l1.LeaseID, FenceToken: badToken, Reason: "outcome_unknown",
		}); !errors.Is(err, ErrStaleFenceToken) {
			t.Fatalf("Freeze(token=%d) = %v, want ErrStaleFenceToken", badToken, err)
		}
		if err := b.Release(ctx, LeaseReleaseRequest{
			LeaseID: l1.LeaseID, FenceToken: badToken,
		}); !errors.Is(err, ErrStaleFenceToken) {
			t.Fatalf("Release(token=%d) = %v, want ErrStaleFenceToken", badToken, err)
		}
	}

	// Valid renew extends TTL.
	clk.Advance(30 * time.Second)
	renewed, err := b.Renew(ctx, LeaseRenewRequest{
		LeaseID: l1.LeaseID, FenceToken: l1.FenceToken, TTL: 2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("valid Renew failed: %v", err)
	}
	if !renewed.ExpiresAt.Equal(clk.Now().Add(2 * time.Minute)) {
		t.Fatalf("unexpected renewed ExpiresAt: %v", renewed.ExpiresAt)
	}

	// Advance past renewed TTL: active lease expires and cannot be renewed.
	clk.Advance(3 * time.Minute)
	if _, err := b.Renew(ctx, LeaseRenewRequest{
		LeaseID: l1.LeaseID, FenceToken: l1.FenceToken, TTL: time.Minute,
	}); !errors.Is(err, ErrInvalidLeaseTransition) {
		t.Fatalf("renewing expired lease must fail with ErrInvalidLeaseTransition, got %v", err)
	}

	got, ok, err := b.Get(ctx, l1.LeaseID)
	if err != nil || !ok || got.State != LeaseStateExpired {
		t.Fatalf("expected LeaseStateExpired from Get, got lease=%+v ok=%v err=%v", got, ok, err)
	}

	// New task can now claim the GPU after active lease expired.
	l2, err := b.Acquire(ctx, LeaseAcquireRequest{
		ResourceID:       resID,
		RunID:            "run-2",
		JobID:            "job-2",
		HolderDomain:     HostDomainWSL2,
		HolderPID:        200,
		ProcessStartTime: 2000,
		TTL:              time.Minute,
	})
	if err != nil {
		t.Fatalf("Acquire after expiry failed: %v", err)
	}
	if l2.FenceToken <= l1.FenceToken {
		t.Fatalf("expected higher fence token after expiry: l1=%d l2=%d", l1.FenceToken, l2.FenceToken)
	}
	listed, err := b.ListByResource(ctx, resID)
	if err != nil || len(listed) != 2 {
		t.Fatalf("expected 2 leases in ListByResource, got len=%d err=%v", len(listed), err)
	}
}

func TestBudgetEnforcerFourTiersTimeoutRepairAndApproval(t *testing.T) {
	baseBudget := CostBudget{
		CostUSDBudget:       5.0,
		TokenBudget:         10_000,
		TurnBudget:          4,
		WallClockBudget:     10 * time.Minute,
		ToolTimeout:         30 * time.Second,
		MaxAutoRepairRounds: 2,
	}

	t.Run("each_single_tier_halts_and_requires_human_approval", func(t *testing.T) {
		cases := []struct {
			name     string
			step     func(clk *fakeClock, e *BudgetEnforcer) (BudgetEvaluation, error)
			wantTier BudgetTier
		}{
			{
				name: "cost_usd_exact_billing",
				step: func(_ *fakeClock, e *BudgetEnforcer) (BudgetEvaluation, error) {
					if _, err := e.RecordUsage(UsageDelta{
						CostUSD: 2.5, ExactBilling: true, Tokens: 100, Turns: 1,
					}); err != nil {
						return BudgetEvaluation{}, err
					}
					return e.RecordUsage(UsageDelta{
						CostUSD: 2.5, ExactBilling: true, Tokens: 100, Turns: 1,
					})
				},
				wantTier: TierCostUSD,
			},
			{
				name: "token_budget_without_exact_billing",
				step: func(_ *fakeClock, e *BudgetEnforcer) (BudgetEvaluation, error) {
					return e.RecordUsage(UsageDelta{
						ExactBilling: false, Tokens: 10_000, Turns: 1,
					})
				},
				wantTier: TierTokens,
			},
			{
				name: "turn_budget",
				step: func(_ *fakeClock, e *BudgetEnforcer) (BudgetEvaluation, error) {
					return e.RecordUsage(UsageDelta{Turns: 4})
				},
				wantTier: TierTurns,
			},
			{
				name: "wall_clock_budget",
				step: func(clk *fakeClock, e *BudgetEnforcer) (BudgetEvaluation, error) {
					clk.Advance(10 * time.Minute)
					return e.Check()
				},
				wantTier: TierWallClock,
			},
			{
				name: "max_auto_repair_rounds",
				step: func(_ *fakeClock, e *BudgetEnforcer) (BudgetEvaluation, error) {
					if _, err := e.RecordUsage(UsageDelta{AutoRepairRounds: 1}); err != nil {
						return BudgetEvaluation{}, err
					}
					return e.RecordUsage(UsageDelta{AutoRepairRounds: 1})
				},
				wantTier: TierAutoRepairRounds,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				clk := newFakeClock(time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC))
				e, err := NewBudgetEnforcer("run-"+tc.name, baseBudget, WithBudgetClock(clk.Now))
				if err != nil {
					t.Fatalf("NewBudgetEnforcer: %v", err)
				}
				eval, err := tc.step(clk, e)
				if !errors.Is(err, ErrBudgetExceeded) {
					t.Fatalf("expected ErrBudgetExceeded, got eval=%+v err=%v", eval, err)
				}
				var bErr *BudgetExceededError
				if !errors.As(err, &bErr) {
					t.Fatalf("expected *BudgetExceededError, got %T", err)
				}
				if !eval.Exceeded || eval.Action != BudgetActionPauseForApproval {
					t.Fatalf("expected pause_for_approval evaluation, got %+v", eval)
				}
				if !slices.Contains(eval.BreachedTiers, tc.wantTier) {
					t.Fatalf("expected breached tier %s, got %v", tc.wantTier, eval.BreachedTiers)
				}

				snap := e.Snapshot()
				if !snap.Halted || !snap.NeedsHumanApproval {
					t.Fatalf("expected halted snapshot requiring human approval: %+v", snap)
				}

				// Further ToolContext and RecordUsage must stay halted until human approval.
				if _, _, err := e.ToolContext(context.Background()); !errors.Is(err, ErrBudgetExceeded) {
					t.Fatalf("ToolContext while halted must fail with ErrBudgetExceeded, got %v", err)
				}
				if _, err := e.RecordUsage(UsageDelta{Turns: 0}); !errors.Is(err, ErrBudgetExceeded) {
					t.Fatalf("RecordUsage while halted must fail with ErrBudgetExceeded, got %v", err)
				}

				// Empty approver or insufficient budget must be rejected.
				raised := CostBudget{
					CostUSDBudget:       20.0,
					TokenBudget:         50_000,
					TurnBudget:          20,
					WallClockBudget:     time.Hour,
					ToolTimeout:         time.Minute,
					MaxAutoRepairRounds: 10,
				}
				if err := e.ApproveAndRaiseBudget("", raised); !errors.Is(err, ErrInvalidApproval) {
					t.Fatalf("empty approver must fail with ErrInvalidApproval, got %v", err)
				}
				if err := e.ApproveAndRaiseBudget("human-op", baseBudget); !errors.Is(
					err, ErrInvalidApproval,
				) {
					t.Fatalf("unraised budget still exceeding usage must fail, got %v", err)
				}

				// Valid human approval resumes execution.
				if err := e.ApproveAndRaiseBudget("human-op", raised); err != nil {
					t.Fatalf("ApproveAndRaiseBudget: %v", err)
				}
				if checkEval, err := e.Check(); err != nil || checkEval.Exceeded {
					t.Fatalf("expected continue after approval, got eval=%+v err=%v", checkEval, err)
				}
			})
		}
	})

	t.Run("per_tool_timeout_enforcement", func(t *testing.T) {
		shortBudget := baseBudget
		shortBudget.ToolTimeout = 40 * time.Millisecond
		e, err := NewBudgetEnforcer("run-tool-timeout", shortBudget)
		if err != nil {
			t.Fatalf("NewBudgetEnforcer: %v", err)
		}
		if err := e.CheckToolDuration(20 * time.Millisecond); err != nil {
			t.Fatalf("duration under limit failed: %v", err)
		}
		if err := e.CheckToolDuration(40 * time.Millisecond); !errors.Is(err, ErrToolTimeoutExceeded) {
			t.Fatalf("duration at limit must fail with ErrToolTimeoutExceeded, got %v", err)
		}
		if err := e.CheckToolDuration(-time.Second); !errors.Is(err, ErrInvalidBudgetUsage) {
			t.Fatalf("negative tool duration must fail with ErrInvalidBudgetUsage, got %v", err)
		}

		err = e.ExecuteTool(context.Background(), func(toolCtx context.Context) error {
			<-toolCtx.Done()
			return toolCtx.Err()
		})
		if !errors.Is(err, ErrToolTimeoutExceeded) {
			t.Fatalf("slow tool must fail with ErrToolTimeoutExceeded, got %v", err)
		}

		// Even if tool swallows context error and returns nil after deadline, fail closed.
		err = e.ExecuteTool(context.Background(), func(toolCtx context.Context) error {
			<-toolCtx.Done()
			return nil
		})
		if !errors.Is(err, ErrToolTimeoutExceeded) {
			t.Fatalf("swallowed tool timeout must still return ErrToolTimeoutExceeded, got %v", err)
		}
	})

	t.Run("fail_closed_nan_inf_negative_and_overflow", func(t *testing.T) {
		badBudgets := []CostBudget{
			{
				CostUSDBudget: math.NaN(), TokenBudget: 1, TurnBudget: 1,
				WallClockBudget: time.Second, ToolTimeout: time.Second, MaxAutoRepairRounds: 1,
			},
			{
				CostUSDBudget: math.Inf(1), TokenBudget: 1, TurnBudget: 1,
				WallClockBudget: time.Second, ToolTimeout: time.Second, MaxAutoRepairRounds: 1,
			},
			{
				CostUSDBudget: math.Inf(-1), TokenBudget: 1, TurnBudget: 1,
				WallClockBudget: time.Second, ToolTimeout: time.Second, MaxAutoRepairRounds: 1,
			},
			{
				CostUSDBudget: -1, TokenBudget: 1, TurnBudget: 1,
				WallClockBudget: time.Second, ToolTimeout: time.Second, MaxAutoRepairRounds: 1,
			},
			{
				CostUSDBudget: 1, TokenBudget: 0, TurnBudget: 1,
				WallClockBudget: time.Second, ToolTimeout: time.Second, MaxAutoRepairRounds: 1,
			},
			{
				CostUSDBudget: 1, TokenBudget: 1, TurnBudget: 1,
				WallClockBudget: time.Second, ToolTimeout: 0, MaxAutoRepairRounds: 1,
			},
		}
		for i, bb := range badBudgets {
			if _, err := NewBudgetEnforcer("run-bad", bb); !errors.Is(err, ErrInvalidCostBudget) {
				t.Errorf("bad budget %d: expected ErrInvalidCostBudget, got %v", i, err)
			}
		}

		clk := newFakeClock(time.Date(2026, 12, 12, 6, 0, 0, 0, time.UTC))
		e, err := NewBudgetEnforcer("run-bad-usage", baseBudget, WithBudgetClock(clk.Now))
		if err != nil {
			t.Fatalf("NewBudgetEnforcer: %v", err)
		}
		badDeltas := []UsageDelta{
			{CostUSD: math.NaN(), ExactBilling: true},
			{CostUSD: math.Inf(1), ExactBilling: true},
			{CostUSD: math.Inf(-1), ExactBilling: false},
			{CostUSD: -0.01, ExactBilling: false},
			{Tokens: -1},
			{Turns: -1},
			{AutoRepairRounds: -1},
		}
		for i, d := range badDeltas {
			if _, err := e.RecordUsage(d); !errors.Is(err, ErrInvalidBudgetUsage) {
				t.Errorf("bad delta %d: expected ErrInvalidBudgetUsage, got %v", i, err)
			}
		}

		// Integer overflow must fail closed.
		if _, err := e.RecordUsage(UsageDelta{Tokens: 1}); err != nil {
			t.Fatalf("RecordUsage 1 token: %v", err)
		}
		if _, err := e.RecordUsage(UsageDelta{Tokens: math.MaxInt64}); !errors.Is(
			err, ErrInvalidBudgetUsage,
		) {
			t.Fatalf("token overflow must fail with ErrInvalidBudgetUsage, got %v", err)
		}

		// Backwards clock must fail closed.
		clk.Advance(-time.Minute)
		if _, err := e.Check(); !errors.Is(err, ErrInvalidBudgetUsage) {
			t.Fatalf("negative wall-clock elapsed must fail with ErrInvalidBudgetUsage, got %v", err)
		}
	})

	t.Run("broker_budget_registry_integration", func(t *testing.T) {
		b, err := NewBroker()
		if err != nil {
			t.Fatalf("NewBroker: %v", err)
		}
		if _, err := b.RegisterBudget("run-reg", baseBudget); err != nil {
			t.Fatalf("RegisterBudget: %v", err)
		}
		if _, err := b.RecordBudgetUsage("run-reg", UsageDelta{Turns: 4}); !errors.Is(
			err, ErrBudgetExceeded,
		) {
			t.Fatalf("expected ErrBudgetExceeded via broker, got %v", err)
		}
		if _, err := b.CheckBudget("run-reg"); !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("CheckBudget must remain halted, got %v", err)
		}
		// RegisterBudget must fail closed and refuse to overwrite a halted budget without human approval.
		generous := CostBudget{
			CostUSDBudget:       100.0,
			TokenBudget:         1_000_000,
			TurnBudget:          500,
			WallClockBudget:     time.Hour,
			ToolTimeout:         time.Minute,
			MaxAutoRepairRounds: 20,
		}
		if _, err := b.RegisterBudget("run-reg", generous); !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("RegisterBudget over halted run must fail with ErrBudgetExceeded, got %v", err)
		}
		if _, err := b.RegisterBudget(" run-reg ", generous); !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("whitespace-padded runID must not bypass halted budget check, got %v", err)
		}
		// Existing halted enforcer must remain intact until explicit ApproveAndRaiseBudget.
		enforcer, ok := b.Budget("run-reg")
		if !ok || !enforcer.Snapshot().Halted {
			t.Fatalf("halted enforcer should remain registered and halted")
		}
		if err := enforcer.ApproveAndRaiseBudget("admin-user", generous); err != nil {
			t.Fatalf("ApproveAndRaiseBudget: %v", err)
		}
		if eval, err := b.CheckBudget("run-reg"); err != nil || eval.Exceeded {
			t.Fatalf("expected continue after human approval, got eval=%+v err=%v", eval, err)
		}
		b.RemoveBudget("run-reg")
		if _, ok := b.Budget("run-reg"); ok {
			t.Fatal("expected budget removed")
		}
	})
}

func TestBrokerConcurrentAcquireReleaseStress(t *testing.T) {
	b, err := NewBroker()
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}

	const (
		workers    = 16
		iterations = 15
		resID      = "gpu:nvml:gpu-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1"
	)

	var active atomic.Int32
	var maxActive atomic.Int32
	var completed atomic.Int64
	var cancelled atomic.Int64

	var fenceMu sync.Mutex
	seenFences := make(map[uint64]struct{})

	var wg sync.WaitGroup
	errCh := make(chan error, workers*iterations)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			domain := HostDomainWindows
			if workerID%2 == 1 {
				domain = HostDomainWSL2
			}
			for iter := 0; iter < iterations; iter++ {
				ctx := context.Background()
				var cancel context.CancelFunc
				// Mix in short deadlines on some iterations to stress waiter cancellation handoff.
				if (workerID+iter)%7 == 0 {
					ctx, cancel = context.WithTimeout(ctx, 2*time.Millisecond)
				}
				lease, aErr := b.Acquire(ctx, LeaseAcquireRequest{
					ResourceID:       resID,
					RunID:            fmt.Sprintf("run-%d", workerID),
					JobID:            fmt.Sprintf("job-%d-%d", workerID, iter),
					HolderDomain:     domain,
					HolderPID:        1000 + workerID,
					ProcessStartTime: uint64(50000 + workerID),
					TTL:              30 * time.Second,
				})
				if cancel != nil {
					cancel()
				}
				if aErr != nil {
					if errors.Is(aErr, context.DeadlineExceeded) {
						cancelled.Add(1)
						continue
					}
					errCh <- fmt.Errorf("worker %d iter %d acquire: %w", workerID, iter, aErr)
					return
				}

				cur := active.Add(1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				if cur > 1 {
					errCh <- fmt.Errorf("mutual exclusion violated: %d concurrent holders", cur)
				}

				fenceMu.Lock()
				if lease.FenceToken == 0 {
					errCh <- errors.New("received zero fence token")
				}
				if _, dup := seenFences[lease.FenceToken]; dup {
					errCh <- fmt.Errorf("duplicate fence token %d", lease.FenceToken)
				}
				seenFences[lease.FenceToken] = struct{}{}
				fenceMu.Unlock()

				if iter%5 == 0 {
					if _, rErr := b.Renew(context.Background(), LeaseRenewRequest{
						LeaseID:    lease.LeaseID,
						FenceToken: lease.FenceToken,
						TTL:        30 * time.Second,
					}); rErr != nil {
						errCh <- fmt.Errorf("worker %d renew: %w", workerID, rErr)
					}
				}

				time.Sleep(time.Millisecond)
				active.Add(-1)

				if rErr := b.Release(context.Background(), LeaseReleaseRequest{
					LeaseID:    lease.LeaseID,
					FenceToken: lease.FenceToken,
				}); rErr != nil {
					errCh <- fmt.Errorf("worker %d release: %w", workerID, rErr)
					return
				}
				completed.Add(1)
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	if maxActive.Load() > 1 {
		t.Fatalf("peak concurrent GPU holders = %d, want <= 1", maxActive.Load())
	}
	if completed.Load() == 0 {
		t.Fatal("expected stress test to complete acquisitions")
	}
	// Verify no leaked active lease remains after all workers exit.
	finalLease, err := b.TryAcquire(LeaseAcquireRequest{
		ResourceID:       resID,
		RunID:            "run-final",
		JobID:            "job-final",
		HolderDomain:     HostDomainWindows,
		HolderPID:        9999,
		ProcessStartTime: 99999,
		TTL:              time.Minute,
	})
	if err != nil {
		t.Fatalf("GPU slot leaked after stress test: %v", err)
	}
	_ = b.Release(context.Background(), LeaseReleaseRequest{
		LeaseID:    finalLease.LeaseID,
		FenceToken: finalLease.FenceToken,
	})
	t.Logf("stress complete: acquired=%d cancelled=%d peak_active=%d",
		completed.Load(), cancelled.Load(), maxActive.Load())
}

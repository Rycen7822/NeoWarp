package triggers

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
)

type fakeClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newFakeClock(wall time.Time) *fakeClock {
	return &fakeClock{wall: wall}
}

func (c *fakeClock) WallNow() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *fakeClock) MonotonicNow() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *fakeClock) AdvanceMono(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mono += d
	c.wall = c.wall.Add(d)
}

func (c *fakeClock) JumpWallOnly(delta time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wall = c.wall.Add(delta)
}

type recordingWakeAdapter struct {
	mu          sync.Mutex
	installed   map[string]integrationsv1.TriggerSpec
	installOps  int
	uninstallOp int
	failInstall error
	failUninst  error
}

func newRecordingWakeAdapter() *recordingWakeAdapter {
	return &recordingWakeAdapter{installed: make(map[string]integrationsv1.TriggerSpec)}
}

func (a *recordingWakeAdapter) Install(_ context.Context, spec integrationsv1.TriggerSpec) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failInstall != nil {
		err := a.failInstall
		a.failInstall = nil
		return err
	}
	a.installed[spec.TriggerID] = spec
	a.installOps++
	return nil
}

func (a *recordingWakeAdapter) Uninstall(_ context.Context, triggerID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failUninst != nil {
		err := a.failUninst
		a.failUninst = nil
		return err
	}
	delete(a.installed, triggerID)
	a.uninstallOp++
	return nil
}

func optInScheduleSpec(id, schedule string, mech integrationsv1.WakeMechanism) integrationsv1.TriggerSpec {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	return integrationsv1.TriggerSpec{
		TriggerID:         id,
		WorkspaceID:       "ws-1",
		Kind:              integrationsv1.TriggerSchedule,
		Enabled:           true,
		Schedule:          schedule,
		PermissionCeiling: "L1",
		WakePolicy: integrationsv1.OSWakePolicy{
			OptInConfirmed:       true,
			ConfirmedBy:          "user@local",
			ConfirmedAt:          now,
			StartupDaemonEnabled: false,
			WakeMechanism:        mech,
			MaxWakeFrequency:     5 * time.Minute,
			RequireLocalAuth:     true,
		},
		CreatedAt: now,
	}
}

func optInWebhookSpec(id string) integrationsv1.TriggerSpec {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	return integrationsv1.TriggerSpec{
		TriggerID:         id,
		WorkspaceID:       "ws-1",
		Kind:              integrationsv1.TriggerWebhook,
		Enabled:           true,
		PermissionCeiling: "L2",
		WakePolicy: integrationsv1.OSWakePolicy{
			OptInConfirmed:       true,
			ConfirmedBy:          "user@local",
			ConfirmedAt:          now,
			StartupDaemonEnabled: false,
			WakeMechanism:        integrationsv1.WakeNone,
			RequireLocalAuth:     true,
		},
		CreatedAt: now,
	}
}

func TestZeroStartupDaemonByDefaultAndOptInEnforcement(t *testing.T) {
	ctx := context.Background()
	adapter := newRecordingWakeAdapter()
	disp := NewDispatcher(WithOSWakeAdapter(adapter))

	if disp.DaemonCount() != 0 || disp.ActiveWorkers() != 0 {
		t.Fatalf("new dispatcher must have 0 daemons and 0 workers, got daemons=%d workers=%d",
			disp.DaemonCount(), disp.ActiveWorkers())
	}

	// Registering a disabled default-policy trigger keeps zero daemons and zero workers.
	disabled := integrationsv1.TriggerSpec{
		TriggerID:         "trig-disabled",
		WorkspaceID:       "ws-1",
		Kind:              integrationsv1.TriggerSchedule,
		Enabled:           false,
		Schedule:          "*/15 * * * *",
		PermissionCeiling: "L1",
		WakePolicy:        integrationsv1.DefaultOSWakePolicy(),
		CreatedAt:         time.Now().UTC(),
	}
	if err := disp.Register(ctx, disabled); err != nil {
		t.Fatalf("register disabled trigger failed: %v", err)
	}
	if err := disp.Start(ctx); err != nil {
		t.Fatalf("start with only disabled triggers failed: %v", err)
	}
	if disp.DaemonCount() != 0 || disp.ActiveWorkers() != 0 {
		t.Fatalf("disabled triggers must run 0 daemons and 0 workers, got daemons=%d workers=%d",
			disp.DaemonCount(), disp.ActiveWorkers())
	}
	if err := disp.Stop(ctx); err != nil {
		t.Fatalf("stop failed: %v", err)
	}

	// Unconfirmed opt-in trigger MUST be rejected.
	unconfirmed := disabled
	unconfirmed.TriggerID = "trig-unconfirmed"
	unconfirmed.Enabled = true
	if err := disp.Register(ctx, unconfirmed); !errors.Is(err, integrationsv1.ErrOSWakeOptInRequired) {
		t.Fatalf("expected ErrOSWakeOptInRequired, got %v", err)
	}

	// L3 permission ceiling MUST be rejected.
	l3 := optInScheduleSpec("trig-l3", "*/10 * * * *", integrationsv1.WakeSystemdTimer)
	l3.PermissionCeiling = "L3"
	if err := disp.Register(ctx, l3); !errors.Is(err, integrationsv1.ErrTriggerCeilingForbidden) {
		t.Fatalf("expected ErrTriggerCeilingForbidden, got %v", err)
	}

	// Missing local auth MUST be rejected.
	noAuth := optInScheduleSpec("trig-no-auth", "*/10 * * * *", integrationsv1.WakeLaunchdAgent)
	noAuth.WakePolicy.RequireLocalAuth = false
	if err := disp.Register(ctx, noAuth); !errors.Is(err, integrationsv1.ErrTriggerAuthRequired) {
		t.Fatalf("expected ErrTriggerAuthRequired, got %v", err)
	}
}

func TestOptInLifecycleAndDeterministicTeardown(t *testing.T) {
	ctx := context.Background()
	clk := newFakeClock(time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC))
	adapter := newRecordingWakeAdapter()
	disp := NewDispatcher(
		WithClock(clk),
		WithOSWakeAdapter(adapter),
		WithTickResolution(10*time.Millisecond),
	)

	spec := optInScheduleSpec("trig-wake-1", "*/10 * * * *", integrationsv1.WakeWindowsTaskScheduler)
	if err := disp.Register(ctx, spec); err != nil {
		t.Fatalf("register opt-in trigger failed: %v", err)
	}
	// Still 0 daemons/workers before explicit Start.
	if disp.DaemonCount() != 0 || disp.ActiveWorkers() != 0 {
		t.Fatalf("expected 0 daemons/workers before Start, got d=%d w=%d",
			disp.DaemonCount(), disp.ActiveWorkers())
	}

	if err := disp.Start(ctx); err != nil {
		t.Fatalf("start failed: %v", err)
	}
	if disp.DaemonCount() != 1 || disp.ActiveWorkers() != 1 {
		t.Fatalf("expected 1 daemon and 1 worker after Start, got d=%d w=%d",
			disp.DaemonCount(), disp.ActiveWorkers())
	}

	list, err := disp.List(ctx)
	if err != nil || len(list) != 1 || list[0].TriggerID != "trig-wake-1" {
		t.Fatalf("unexpected List result: list=%+v err=%v", list, err)
	}

	stopCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := disp.Stop(stopCtx); err != nil {
		t.Fatalf("stop failed: %v", err)
	}
	if disp.DaemonCount() != 0 || disp.ActiveWorkers() != 0 {
		t.Fatalf("expected 0 daemons and 0 workers after Stop, got d=%d w=%d",
			disp.DaemonCount(), disp.ActiveWorkers())
	}
	if len(adapter.installed) != 0 {
		t.Fatalf("expected all OS wake registrations uninstalled, got %d", len(adapter.installed))
	}
	// Stop is idempotent.
	if err := disp.Stop(stopCtx); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}
}

func TestWebhookDeliveryIdempotencyDedup(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{})

	disp := NewDispatcher(WithHandler(func(_ context.Context, _ TriggerEvent) error {
		if calls.Add(1) == 1 {
			close(started)
			<-gate
		}
		return nil
	}))

	spec := optInWebhookSpec("trig-gh-hook")
	if err := disp.Register(ctx, spec); err != nil {
		t.Fatalf("register webhook trigger failed: %v", err)
	}

	// Unauthenticated delivery rejected when RequireLocalAuth is true.
	_, err := disp.DispatchWebhook(ctx, WebhookDelivery{
		DeliveryID:         "deliv-unauth",
		TriggerID:          spec.TriggerID,
		EventType:          "pull_request",
		LocalAuthenticated: false,
	})
	if !errors.Is(err, integrationsv1.ErrTriggerAuthRequired) {
		t.Fatalf("expected ErrTriggerAuthRequired, got %v", err)
	}

	// Concurrent deliveries with the same DeliveryID execute handler at most once.
	var wg sync.WaitGroup
	wg.Add(1)
	var firstRes WebhookResult
	var firstErr error
	go func() {
		defer wg.Done()
		firstRes, firstErr = disp.DispatchWebhook(ctx, WebhookDelivery{
			DeliveryID:         "deliv-100",
			TriggerID:          spec.TriggerID,
			EventType:          "check_run",
			Payload:            []byte(`{"action":"completed"}`),
			LocalAuthenticated: true,
		})
	}()

	<-started
	inFlightDup, err := disp.DispatchWebhook(ctx, WebhookDelivery{
		DeliveryID:         "deliv-100",
		TriggerID:          spec.TriggerID,
		EventType:          "check_run",
		LocalAuthenticated: true,
	})
	if err != nil || !inFlightDup.Accepted || !inFlightDup.Duplicate {
		t.Fatalf("in-flight duplicate must be deduplicated, got res=%+v err=%v", inFlightDup, err)
	}
	close(gate)
	wg.Wait()

	if firstErr != nil || !firstRes.Accepted || firstRes.Duplicate {
		t.Fatalf("first delivery should succeed non-duplicate, got res=%+v err=%v", firstRes, firstErr)
	}

	// Post-completion duplicate delivery is also suppressed.
	postDup, err := disp.DispatchWebhook(ctx, WebhookDelivery{
		DeliveryID:         "deliv-100",
		TriggerID:          spec.TriggerID,
		EventType:          "check_run",
		LocalAuthenticated: true,
	})
	if err != nil || !postDup.Accepted || !postDup.Duplicate {
		t.Fatalf("post-completion duplicate must be deduplicated, got res=%+v err=%v", postDup, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected handler called exactly once, got %d", calls.Load())
	}
}

func TestMonotonicClockJumpResilience(t *testing.T) {
	ctx := context.Background()
	clk := newFakeClock(time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC))
	var firedEvents []TriggerEvent
	var mu sync.Mutex

	disp := NewDispatcher(
		WithClock(clk),
		WithTickResolution(time.Hour), // Drive deterministically via Tick().
		WithHandler(func(_ context.Context, ev TriggerEvent) error {
			mu.Lock()
			firedEvents = append(firedEvents, ev)
			mu.Unlock()
			return nil
		}),
	)

	spec := optInScheduleSpec("trig-mono", "*/10 * * * *", integrationsv1.WakeNone)
	if err := disp.Register(ctx, spec); err != nil {
		t.Fatalf("register schedule trigger failed: %v", err)
	}
	if err := disp.Start(ctx); err != nil {
		t.Fatalf("start failed: %v", err)
	}
	defer func() { _ = disp.Stop(ctx) }()

	// Forward wall-clock jump (+6h) without monotonic advance MUST NOT trigger fire.
	clk.JumpWallOnly(6 * time.Hour)
	if n, err := disp.Tick(ctx); err != nil || n != 0 {
		t.Fatalf("forward wall-clock jump must not fire schedule, got n=%d err=%v", n, err)
	}

	// Backward wall-clock jump (-10h) MUST NOT stall or corrupt schedule firing.
	clk.JumpWallOnly(-10 * time.Hour)
	clk.AdvanceMono(10 * time.Minute)
	if n, err := disp.Tick(ctx); err != nil || n != 1 {
		t.Fatalf("monotonic 10m advance after backward wall jump must fire once, got n=%d err=%v", n, err)
	}

	// Huge forward monotonic jump (+4h after OS sleep/wake) coalesces into at most ONE fire.
	clk.AdvanceMono(4 * time.Hour)
	if n, err := disp.Tick(ctx); err != nil || n != 1 {
		t.Fatalf("large monotonic jump must coalesce into 1 fire, got n=%d err=%v", n, err)
	}
	// Immediate next tick must NOT burst-fire catch-up ticks.
	if n, err := disp.Tick(ctx); err != nil || n != 0 {
		t.Fatalf("no catch-up burst allowed after coalesced wake fire, got n=%d err=%v", n, err)
	}

	mu.Lock()
	total := len(firedEvents)
	mu.Unlock()
	if total != 2 {
		t.Fatalf("expected 2 total fires, got %d", total)
	}
}

func TestDynamicScheduleRegistrationAfterStartAndDedupRetryEviction(t *testing.T) {
	ctx := context.Background()
	clk := newFakeClock(time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC))
	failFirst := true

	disp := NewDispatcher(
		WithClock(clk),
		WithMaxDedupEntries(2),
		WithTickResolution(10*time.Millisecond),
		WithHandler(func(_ context.Context, ev TriggerEvent) error {
			if ev.DeliveryID == "d1" && failFirst {
				failFirst = false
				return errors.New("transient handler failure")
			}
			return nil
		}),
	)

	// Start with zero triggers -> 0 background workers.
	if err := disp.Start(ctx); err != nil {
		t.Fatalf("start empty dispatcher: %v", err)
	}
	if disp.ActiveWorkers() != 0 {
		t.Fatalf("expected 0 workers for empty dispatcher, got %d", disp.ActiveWorkers())
	}

	// Registering an opt-in schedule after Start activates the schedule worker.
	if err := disp.Register(ctx, optInScheduleSpec("dyn-1", "*/5 * * * *", integrationsv1.WakeNone)); err != nil {
		t.Fatalf("register dynamic schedule: %v", err)
	}
	if disp.ActiveWorkers() != 1 {
		t.Fatalf("expected 1 worker after dynamic schedule registration, got %d", disp.ActiveWorkers())
	}

	// Failed delivery d1 -> retried d1 -> new d2 -> d1 must NOT be prematurely evicted by stale gen.
	if err := disp.Register(ctx, optInWebhookSpec("wh-evict")); err != nil {
		t.Fatalf("register webhook: %v", err)
	}
	if _, err := disp.DispatchWebhook(ctx, WebhookDelivery{
		DeliveryID: "d1", TriggerID: "wh-evict", LocalAuthenticated: true,
	}); err == nil {
		t.Fatal("expected first d1 delivery to fail")
	}
	res1, err := disp.DispatchWebhook(ctx, WebhookDelivery{
		DeliveryID: "d1", TriggerID: "wh-evict", LocalAuthenticated: true,
	})
	if err != nil || !res1.Accepted || res1.Duplicate {
		t.Fatalf("retried d1 should succeed non-duplicate, got res=%+v err=%v", res1, err)
	}
	if _, err := disp.DispatchWebhook(ctx, WebhookDelivery{
		DeliveryID: "d2", TriggerID: "wh-evict", LocalAuthenticated: true,
	}); err != nil {
		t.Fatalf("d2 delivery failed: %v", err)
	}
	res1Dup, err := disp.DispatchWebhook(ctx, WebhookDelivery{
		DeliveryID: "d1", TriggerID: "wh-evict", LocalAuthenticated: true,
	})
	if err != nil || !res1Dup.Duplicate {
		t.Fatalf("d1 must still be deduplicated after d2 with cap=2, got res=%+v err=%v", res1Dup, err)
	}

	if err := disp.Stop(ctx); err != nil {
		t.Fatalf("stop failed: %v", err)
	}
	if disp.ActiveWorkers() != 0 || disp.DaemonCount() != 0 {
		t.Fatalf("expected 0 active workers and 0 daemons after Stop, got w=%d d=%d",
			disp.ActiveWorkers(), disp.DaemonCount())
	}
}

func TestScheduleWorkerTeardownOnUnregisterDisableAndAdapterFailureConsistency(t *testing.T) {
	ctx := context.Background()
	adapter := newRecordingWakeAdapter()
	disp := NewDispatcher(
		WithOSWakeAdapter(adapter),
		WithTickResolution(10*time.Millisecond),
	)

	spec := optInScheduleSpec("sched-a", "*/5 * * * *", integrationsv1.WakeSystemdTimer)
	if err := disp.Register(ctx, spec); err != nil {
		t.Fatalf("register sched-a: %v", err)
	}
	if err := disp.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = disp.Stop(ctx) }()

	if disp.ActiveWorkers() != 1 || disp.DaemonCount() != 1 {
		t.Fatalf("expected 1 worker and 1 daemon, got w=%d d=%d",
			disp.ActiveWorkers(), disp.DaemonCount())
	}

	// Disabling the last schedule trigger while started MUST tear down worker & daemon to 0.
	disabledSpec := spec
	disabledSpec.Enabled = false
	if err := disp.Register(ctx, disabledSpec); err != nil {
		t.Fatalf("disable sched-a: %v", err)
	}
	if disp.ActiveWorkers() != 0 || disp.DaemonCount() != 0 {
		t.Fatalf("disabling last schedule must yield 0 workers and 0 daemons, got w=%d d=%d",
			disp.ActiveWorkers(), disp.DaemonCount())
	}

	// Re-enabling restarts worker and re-installs OS wake daemon.
	if err := disp.Register(ctx, spec); err != nil {
		t.Fatalf("re-enable sched-a: %v", err)
	}
	if disp.ActiveWorkers() != 1 || disp.DaemonCount() != 1 {
		t.Fatalf("re-enabling schedule must restore 1 worker and 1 daemon, got w=%d d=%d",
			disp.ActiveWorkers(), disp.DaemonCount())
	}

	// Uninstall error during update MUST propagate and keep previous daemon intact.
	adapter.failUninst = errors.New("uninstall failed")
	updated := spec
	updated.Schedule = "*/15 * * * *"
	if err := disp.Register(ctx, updated); err == nil {
		t.Fatal("expected uninstall error to propagate on Register update")
	}
	if disp.DaemonCount() != 1 {
		t.Fatalf("failed uninstall must preserve DaemonCount=1, got %d", disp.DaemonCount())
	}

	// Install error during update rolls back previous wake registration cleanly.
	adapter.failInstall = errors.New("install failed")
	if err := disp.Register(ctx, updated); err == nil {
		t.Fatal("expected install error to propagate on Register update")
	}
	if disp.DaemonCount() != 1 || len(adapter.installed) != 1 {
		t.Fatalf("failed install rollback must keep DaemonCount=1 and adapter installed=1, got d=%d inst=%d",
			disp.DaemonCount(), len(adapter.installed))
	}

	// Unregistering the last schedule trigger MUST tear down worker & daemon to 0.
	if err := disp.Unregister(ctx, "sched-a"); err != nil {
		t.Fatalf("unregister sched-a: %v", err)
	}
	if disp.ActiveWorkers() != 0 || disp.DaemonCount() != 0 {
		t.Fatalf("unregistering last schedule must yield 0 workers and 0 daemons, got w=%d d=%d",
			disp.ActiveWorkers(), disp.DaemonCount())
	}
}

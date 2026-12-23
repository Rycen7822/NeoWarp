package triggers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	_ "time/tzdata"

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

	unconfirmed := disabled
	unconfirmed.TriggerID = "trig-unconfirmed"
	unconfirmed.Enabled = true
	if err := disp.Register(ctx, unconfirmed); !errors.Is(err, integrationsv1.ErrOSWakeOptInRequired) {
		t.Fatalf("expected ErrOSWakeOptInRequired, got %v", err)
	}

	l3 := optInScheduleSpec("trig-l3", "*/10 * * * *", integrationsv1.WakeSystemdTimer)
	l3.PermissionCeiling = "L3"
	if err := disp.Register(ctx, l3); !errors.Is(err, integrationsv1.ErrTriggerCeilingForbidden) {
		t.Fatalf("expected ErrTriggerCeilingForbidden, got %v", err)
	}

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

	_, err := disp.DispatchWebhook(ctx, WebhookDelivery{
		DeliveryID:         "deliv-unauth",
		TriggerID:          spec.TriggerID,
		EventType:          "pull_request",
		LocalAuthenticated: false,
	})
	if !errors.Is(err, integrationsv1.ErrTriggerAuthRequired) {
		t.Fatalf("expected ErrTriggerAuthRequired, got %v", err)
	}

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
		WithTickResolution(time.Hour),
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

	clk.JumpWallOnly(6 * time.Hour)
	if n, err := disp.Tick(ctx); err != nil || n != 0 {
		t.Fatalf("forward wall-clock jump must not fire schedule, got n=%d err=%v", n, err)
	}

	clk.JumpWallOnly(-10 * time.Hour)
	clk.AdvanceMono(10 * time.Minute)
	if n, err := disp.Tick(ctx); err != nil || n != 1 {
		t.Fatalf("monotonic 10m advance after backward wall jump must fire once, got n=%d err=%v", n, err)
	}

	clk.AdvanceMono(4 * time.Hour)
	if n, err := disp.Tick(ctx); err != nil || n != 1 {
		t.Fatalf("large monotonic jump must coalesce into 1 fire, got n=%d err=%v", n, err)
	}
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

	if err := disp.Start(ctx); err != nil {
		t.Fatalf("start empty dispatcher: %v", err)
	}
	if disp.ActiveWorkers() != 0 {
		t.Fatalf("expected 0 workers for empty dispatcher, got %d", disp.ActiveWorkers())
	}

	if err := disp.Register(ctx, optInScheduleSpec("dyn-1", "*/5 * * * *", integrationsv1.WakeNone)); err != nil {
		t.Fatalf("register dynamic schedule: %v", err)
	}
	if disp.ActiveWorkers() != 1 {
		t.Fatalf("expected 1 worker after dynamic schedule registration, got %d", disp.ActiveWorkers())
	}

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

	disabledSpec := spec
	disabledSpec.Enabled = false
	if err := disp.Register(ctx, disabledSpec); err != nil {
		t.Fatalf("disable sched-a: %v", err)
	}
	if disp.ActiveWorkers() != 0 || disp.DaemonCount() != 0 {
		t.Fatalf("disabling last schedule must yield 0 workers and 0 daemons, got w=%d d=%d",
			disp.ActiveWorkers(), disp.DaemonCount())
	}

	if err := disp.Register(ctx, spec); err != nil {
		t.Fatalf("re-enable sched-a: %v", err)
	}
	if disp.ActiveWorkers() != 1 || disp.DaemonCount() != 1 {
		t.Fatalf("re-enabling schedule must restore 1 worker and 1 daemon, got w=%d d=%d",
			disp.ActiveWorkers(), disp.DaemonCount())
	}

	adapter.failUninst = errors.New("uninstall failed")
	updated := spec
	updated.Schedule = "*/15 * * * *"
	if err := disp.Register(ctx, updated); err == nil {
		t.Fatal("expected uninstall error to propagate on Register update")
	}
	if disp.DaemonCount() != 1 {
		t.Fatalf("failed uninstall must preserve DaemonCount=1, got %d", disp.DaemonCount())
	}

	adapter.failInstall = errors.New("install failed")
	if err := disp.Register(ctx, updated); err == nil {
		t.Fatal("expected install error to propagate on Register update")
	}
	if disp.DaemonCount() != 1 || len(adapter.installed) != 1 {
		t.Fatalf("failed install rollback must keep DaemonCount=1 and adapter installed=1, got d=%d inst=%d",
			disp.DaemonCount(), len(adapter.installed))
	}

	if err := disp.Unregister(ctx, "sched-a"); err != nil {
		t.Fatalf("unregister sched-a: %v", err)
	}
	if disp.ActiveWorkers() != 0 || disp.DaemonCount() != 0 {
		t.Fatalf("unregistering last schedule must yield 0 workers and 0 daemons, got w=%d d=%d",
			disp.ActiveWorkers(), disp.DaemonCount())
	}
}

func TestFullFiveFieldCronParsingAndNext(t *testing.T) {
	ref := time.Date(2026, 3, 2, 7, 50, 30, 0, time.UTC)

	sched, err := ParseSchedule("5-25/10 8,12 * * 1-5")
	if err != nil {
		t.Fatalf("ParseSchedule complex cron: %v", err)
	}
	want := []time.Time{
		time.Date(2026, 3, 2, 8, 5, 0, 0, time.UTC),
		time.Date(2026, 3, 2, 8, 15, 0, 0, time.UTC),
		time.Date(2026, 3, 2, 8, 25, 0, 0, time.UTC),
		time.Date(2026, 3, 2, 12, 5, 0, 0, time.UTC),
	}
	cur := ref
	for i, w := range want {
		got, ok := sched.Next(cur)
		if !ok || !got.Equal(w) {
			t.Fatalf("occurrence %d = (%v, %v), want %v", i, got, ok, w)
		}
		cur = got
	}

	sunSched, err := ParseSchedule("0 9 * * 7")
	if err != nil {
		t.Fatalf("ParseSchedule dow 7: %v", err)
	}
	sunNext, ok := sunSched.Next(time.Date(2026, 3, 7, 10, 0, 0, 0, time.UTC))
	wantSun := time.Date(2026, 3, 8, 9, 0, 0, 0, time.UTC)
	if !ok || !sunNext.Equal(wantSun) {
		t.Fatalf("dow 7 next = (%v, %v), want %v", sunNext, ok, wantSun)
	}

	orSched, err := ParseSchedule("0 0 15 * 1")
	if err != nil {
		t.Fatalf("ParseSchedule dom+dow OR: %v", err)
	}
	orNext, ok := orSched.Next(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	wantMon := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	if !ok || !orNext.Equal(wantMon) {
		t.Fatalf("dom+dow OR next = (%v, %v), want %v", orNext, ok, wantMon)
	}

	leapSched, err := ParseSchedule("0 0 29 2 *")
	if err != nil {
		t.Fatalf("ParseSchedule leap day: %v", err)
	}
	leapNext, ok := leapSched.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	wantLeap := time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)
	if !ok || !leapNext.Equal(wantLeap) {
		t.Fatalf("leap day next = (%v, %v), want %v", leapNext, ok, wantLeap)
	}

	for _, bad := range []string{"", "* * *", "60 * * * *", "0 24 * * *", "0 0 31 2 *", "5-2 * * * *", "*/0 * * * *"} {
		if _, err := ParseSchedule(bad); err == nil {
			t.Fatalf("expected error for invalid schedule %q", bad)
		}
	}

	if d, err := ParseScheduleInterval("@hourly"); err != nil || d != time.Hour {
		t.Fatalf("@hourly interval = (%v, %v), want 1h", d, err)
	}
	if d, err := ParseScheduleInterval("@daily"); err != nil || d != 24*time.Hour {
		t.Fatalf("@daily interval = (%v, %v), want 24h", d, err)
	}
	if d, err := ParseScheduleInterval("@every 20m"); err != nil || d != 20*time.Minute {
		t.Fatalf("@every 20m interval = (%v, %v), want 20m", d, err)
	}
	if d, err := ParseScheduleInterval("0,30 * * * *"); err != nil || d != 30*time.Minute {
		t.Fatalf("0,30 * * * * interval = (%v, %v), want 30m", d, err)
	}
	for _, tc := range []struct {
		expr string
		want time.Duration
	}{
		{expr: "*/25 * * * *", want: 10 * time.Minute},
		{expr: "*/45 * * * *", want: 15 * time.Minute},
		{expr: "*/70 * * * *", want: 60 * time.Minute},
		{expr: "0 */15 * * *", want: 9 * time.Hour},
	} {
		if d, err := ParseScheduleInterval(tc.expr); err != nil || d != tc.want {
			t.Fatalf("ParseScheduleInterval(%q) = (%v, %v), want %v", tc.expr, d, err, tc.want)
		}
	}
}

func TestScheduleSpreadDeterministicAndBounded(t *testing.T) {
	if got := ScheduleSpread("auto-1", 10*time.Minute); got != 0 {
		t.Fatalf("cadence < 15m must have 0 spread, got %v", got)
	}
	if got := ScheduleSpread("auto-1", 14*time.Minute+59*time.Second); got != 0 {
		t.Fatalf("cadence just below 15m must have 0 spread, got %v", got)
	}

	s1 := ScheduleSpread("auto-a", 15*time.Minute)
	s2 := ScheduleSpread("auto-a", time.Hour)
	s3 := ScheduleSpread("auto-b", time.Hour)
	if s1 != s2 {
		t.Fatalf("same id must produce identical spread across >=15m cadences: %v vs %v", s1, s2)
	}
	if s1 < 0 || s1 >= MaxScheduleSpread || s3 < 0 || s3 >= MaxScheduleSpread {
		t.Fatalf("spread out of [0, 3m): s1=%v s3=%v", s1, s3)
	}
	if s1 == s3 {
		t.Fatalf("distinct ids auto-a and auto-b unexpectedly collided at %v", s1)
	}

	hourly, err := ParseSchedule("@hourly")
	if err != nil {
		t.Fatalf("ParseSchedule @hourly: %v", err)
	}
	base := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	dueAt, spread, ok := hourly.NextWithSpread("auto-a", base)
	if !ok || spread != s1 || !dueAt.Equal(time.Date(2026, 3, 2, 11, 0, 0, 0, time.UTC).Add(s1)) {
		t.Fatalf("NextWithSpread = (%v, %v, %v), want 11:00+%v", dueAt, spread, ok, s1)
	}

	now := base.Add(2 * time.Minute)
	if got := ShownNextRunAt(base, now); !got.Equal(now) {
		t.Fatalf("ShownNextRunAt within start window = %v, want %v", got, now)
	}
	past := base.Add(-ScheduledStartWindow - time.Second)
	if got := ShownNextRunAt(past, base); !got.Equal(past) {
		t.Fatalf("ShownNextRunAt past start window = %v, want %v", got, past)
	}
}

func TestBotRoutineLimitsAndOnceHelper(t *testing.T) {
	ref := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	if _, _, err := ValidateBotRoutineCadence("*/10 * * * *", ref); !errors.Is(err, ErrRoutineCadenceTooShort) {
		t.Fatalf("expected ErrRoutineCadenceTooShort for */10, got %v", err)
	}
	if _, _, err := ValidateBotRoutineCadence("0,10 * * * *", ref); !errors.Is(err, ErrRoutineCadenceTooShort) {
		t.Fatalf("expected ErrRoutineCadenceTooShort for 0,10, got %v", err)
	}
	_, gap, err := ValidateBotRoutineCadence("0,20,40,55 0,23 1-29/2,31 * *", ref)
	if !errors.Is(err, ErrRoutineCadenceTooShort) || gap != 5*time.Minute {
		t.Fatalf("expected month-boundary 5m gap rejection, got gap=%v err=%v", gap, err)
	}
	if _, _, err := ValidateBotRoutineCadence("@every 14m", ref); !errors.Is(err, ErrRoutineCadenceTooShort) {
		t.Fatalf("expected ErrRoutineCadenceTooShort for @every 14m, got %v", err)
	}
	if _, gap, err := ValidateBotRoutineCadence("*/15 * * * *", ref); err != nil || gap != 15*time.Minute {
		t.Fatalf("expected */15 valid with 15m gap, got gap=%v err=%v", gap, err)
	}

	if err := ValidateEnabledRoutineCount(MaxEnabledBotRoutinesPerUser); err != nil {
		t.Fatalf("20 enabled routines must be allowed, got %v", err)
	}
	if err := ValidateEnabledRoutineCount(MaxEnabledBotRoutinesPerUser + 1); !errors.Is(err, ErrRoutineLimitExceeded) {
		t.Fatalf("21 enabled routines must fail with ErrRoutineLimitExceeded, got %v", err)
	}

	failures := 0
	for i := 1; i < MaxConsecutiveRoutineFailures; i++ {
		var pause bool
		failures, pause = RecordRoutineOutcome(failures, errors.New("boom"))
		if failures != i || pause {
			t.Fatalf("failure %d: got (%d, %v), want (%d, false)", i, failures, pause, i)
		}
	}
	var autoPause bool
	failures, autoPause = RecordRoutineOutcome(failures, errors.New("boom"))
	if failures != MaxConsecutiveRoutineFailures || !autoPause {
		t.Fatalf("10th consecutive failure must trigger auto-pause, got (%d, %v)", failures, autoPause)
	}
	failures, autoPause = RecordRoutineOutcome(failures, nil)
	if failures != 0 || autoPause {
		t.Fatalf("success must reset failure streak, got (%d, %v)", failures, autoPause)
	}

	created := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	defaultOnce := OnceSpec{CreatedAt: created, IsBot: true}
	if err := defaultOnce.Validate(); err != nil {
		t.Fatalf("valid default once spec failed: %v", err)
	}
	if defaultOnce.Spread() != 0 {
		t.Fatalf("once trigger must never stagger, got %v", defaultOnce.Spread())
	}
	wantExpiry := created.Add(DefaultOnceExpiry)
	if !defaultOnce.DueAt().Equal(wantExpiry) || !defaultOnce.ShouldRunOnExpiry() {
		t.Fatalf("default bot once DueAt=%v ShouldRun=%v, want %v / true",
			defaultOnce.DueAt(), defaultOnce.ShouldRunOnExpiry(), wantExpiry)
	}
	if defaultOnce.IsDue(wantExpiry.Add(-time.Second)) || !defaultOnce.IsDue(wantExpiry) {
		t.Fatal("once IsDue boundary mismatch")
	}

	nonBotNoDeadline := OnceSpec{CreatedAt: created, IsBot: false}
	if nonBotNoDeadline.ShouldRunOnExpiry() {
		t.Fatal("non-bot wait without deadline must expire unrun")
	}

	pastDeadline := OnceSpec{CreatedAt: created, Deadline: created.Add(-time.Minute)}
	if !errors.Is(pastDeadline.Validate(), ErrInvalidOnceSpec) {
		t.Fatalf("deadline <= created_at must fail with ErrInvalidOnceSpec, got %v", pastDeadline.Validate())
	}
	farDeadline := OnceSpec{CreatedAt: created, Deadline: created.Add(MaxOnceDeadline + time.Hour)}
	if !errors.Is(farDeadline.Validate(), ErrInvalidOnceSpec) {
		t.Fatalf("deadline > 360d must fail with ErrInvalidOnceSpec, got %v", farDeadline.Validate())
	}
}

func TestRunPrecheckPassFailTruncationAndTimeout(t *testing.T) {
	ctx := context.Background()

	emptyRes := RunPrecheck(ctx, PrecheckConfig{Command: "   "})
	if emptyRes.Passed || emptyRes.ExitCode != -1 || emptyRes.Error == "" {
		t.Fatalf("empty precheck command must fail, got %+v", emptyRes)
	}

	tb := newTailBuffer(4)
	_, _ = tb.Write([]byte("abcd"))
	if got, trunc := tb.snapshot(); got != "abcd" || trunc {
		t.Fatalf("exact-limit tailBuffer write = (%q, %v), want (\"abcd\", false)", got, trunc)
	}
	_, _ = tb.Write([]byte("e"))
	if got, trunc := tb.snapshot(); got != "bcde" || !trunc {
		t.Fatalf("overflow tailBuffer write = (%q, %v), want (\"bcde\", true)", got, trunc)
	}

	canceledCtx, cancelNow := context.WithCancel(ctx)
	cancelNow()
	cancelRes := RunPrecheck(canceledCtx, PrecheckConfig{Command: "echo should-not-run"})
	if cancelRes.Passed || cancelRes.TimedOut || cancelRes.ExitCode != -1 || cancelRes.Error == "" {
		t.Fatalf("pre-canceled ctx must fail without timeout flag, got %+v", cancelRes)
	}
	expiredCtx, expireCancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer expireCancel()
	expiredRes := RunPrecheck(expiredCtx, PrecheckConfig{Command: "echo should-not-run"})
	if expiredRes.Passed || !expiredRes.TimedOut || expiredRes.ExitCode != -1 {
		t.Fatalf("pre-expired ctx must fail with TimedOut=true, got %+v", expiredRes)
	}

	passCmd := `echo "precheck-ok" & exit /b 0`
	failCmd := `echo precheck-err 1>&2 & exit /b 7`
	longCmd := `for /L %i in (1,1,40) do @echo line-%i-0123456789`
	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	sleepCmd := fmt.Sprintf(`"%s" -n 30 127.0.0.1 >nul`, filepath.Join(sysRoot, "System32", "ping.exe"))
	if runtime.GOOS != "windows" {
		passCmd = `echo "precheck-ok" && exit 0`
		failCmd = `echo precheck-err 1>&2 && exit 7`
		longCmd = `i=1; while [ $i -le 40 ]; do echo "line-$i-0123456789"; i=$((i+1)); done`
		sleepCmd = `sleep 30`
	}

	passRes := RunPrecheck(ctx, PrecheckConfig{Command: passCmd, Timeout: 5 * time.Second})
	if !passRes.Passed || passRes.ExitCode != 0 || passRes.TimedOut || !strings.Contains(passRes.Stdout, "precheck-ok") {
		t.Fatalf("expected passing precheck, got %+v", passRes)
	}

	failRes := RunPrecheck(ctx, PrecheckConfig{Command: failCmd, Timeout: 5 * time.Second})
	if failRes.Passed || failRes.ExitCode != 7 || failRes.TimedOut || !strings.Contains(failRes.Stderr, "precheck-err") {
		t.Fatalf("expected exit-7 failing precheck, got %+v", failRes)
	}

	truncRes := RunPrecheck(ctx, PrecheckConfig{Command: longCmd, Timeout: 5 * time.Second, MaxOutputBytes: 64})
	if !truncRes.Passed || !truncRes.StdoutTruncated || len(truncRes.Stdout) > 64 {
		t.Fatalf("expected bounded truncated stdout (<=64B), got len=%d trunc=%v res=%+v",
			len(truncRes.Stdout), truncRes.StdoutTruncated, truncRes)
	}

	timeoutStart := time.Now()
	toRes := RunPrecheck(ctx, PrecheckConfig{Command: sleepCmd, Timeout: 250 * time.Millisecond})
	elapsed := time.Since(timeoutStart)
	if toRes.Passed || !toRes.TimedOut || toRes.ExitCode != -1 || !strings.Contains(toRes.Error, "timed out") {
		t.Fatalf("expected timed-out precheck, got %+v", toRes)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("timed-out precheck took too long to terminate process tree: %v", elapsed)
	}
}

func TestRRuleParsingNextAndBotRoutineCadence(t *testing.T) {
	ref := time.Date(2026, 3, 2, 8, 10, 0, 0, time.UTC)

	minSched, err := ParseSchedule("RRULE:FREQ=MINUTELY;INTERVAL=25")
	if err != nil {
		t.Fatalf("ParseSchedule RRULE MINUTELY: %v", err)
	}
	next1, ok := minSched.Next(ref)
	if !ok || !next1.Equal(ref.Add(25*time.Minute)) {
		t.Fatalf("MINUTELY next1 = (%v, %v), want %v", next1, ok, ref.Add(25*time.Minute))
	}
	if d, err := ParseScheduleInterval("RRULE:FREQ=MINUTELY;INTERVAL=25"); err != nil || d != 25*time.Minute {
		t.Fatalf("RRULE MINUTELY interval = (%v, %v), want 25m", d, err)
	}

	hourlySched, err := ParseSchedule("FREQ=HOURLY;INTERVAL=2;BYMINUTE=15,45")
	if err != nil {
		t.Fatalf("ParseSchedule RRULE HOURLY: %v", err)
	}
	hWant := []time.Time{
		time.Date(2026, 3, 2, 8, 15, 0, 0, time.UTC),
		time.Date(2026, 3, 2, 8, 45, 0, 0, time.UTC),
		time.Date(2026, 3, 2, 10, 15, 0, 0, time.UTC),
	}
	cur := ref
	for i, w := range hWant {
		got, ok := hourlySched.Next(cur)
		if !ok || !got.Equal(w) {
			t.Fatalf("HOURLY occurrence %d = (%v, %v), want %v", i, got, ok, w)
		}
		cur = got
	}
	if d, ok := hourlySched.MinInterval(ref); !ok || d != 30*time.Minute {
		t.Fatalf("HOURLY MinInterval = (%v, %v), want 30m", d, ok)
	}

	dailySched, err := ParseSchedule("RRULE:FREQ=DAILY;BYDAY=MO,WE;BYHOUR=9;BYMINUTE=0;COUNT=4")
	if err != nil {
		t.Fatalf("ParseSchedule RRULE DAILY: %v", err)
	}
	d1, ok := dailySched.Next(ref)
	wantD1 := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	if !ok || !d1.Equal(wantD1) {
		t.Fatalf("DAILY d1 = (%v, %v), want %v", d1, ok, wantD1)
	}
	d2, ok := dailySched.Next(d1)
	wantD2 := time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)
	if !ok || !d2.Equal(wantD2) {
		t.Fatalf("DAILY d2 = (%v, %v), want %v", d2, ok, wantD2)
	}

	weeklySched, err := ParseSchedule("RRULE:FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,FR;BYHOUR=9;BYMINUTE=0;UNTIL=20260317T000000Z")
	if err != nil {
		t.Fatalf("ParseSchedule RRULE WEEKLY: %v", err)
	}
	wWant := []time.Time{
		time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 16, 9, 0, 0, 0, time.UTC),
	}
	cur = ref
	for i, w := range wWant {
		got, ok := weeklySched.Next(cur)
		if !ok || !got.Equal(w) {
			t.Fatalf("WEEKLY occurrence %d = (%v, %v), want %v", i, got, ok, w)
		}
		cur = got
	}
	if got, ok := weeklySched.Next(cur); ok {
		t.Fatalf("expected no occurrence past UNTIL, got %v", got)
	}

	if _, _, err := ValidateBotRoutineCadence("RRULE:FREQ=MINUTELY;INTERVAL=10", ref); !errors.Is(err, ErrRoutineCadenceTooShort) {
		t.Fatalf("expected ErrRoutineCadenceTooShort for 10m RRULE, got %v", err)
	}
	if _, _, err := ValidateBotRoutineCadence("RRULE:FREQ=HOURLY;BYMINUTE=0,10", ref); !errors.Is(err, ErrRoutineCadenceTooShort) {
		t.Fatalf("expected ErrRoutineCadenceTooShort for 10m BYMINUTE RRULE, got %v", err)
	}
	if _, gap, err := ValidateBotRoutineCadence("RRULE:FREQ=MINUTELY;INTERVAL=15", ref); err != nil || gap != 15*time.Minute {
		t.Fatalf("expected 15m RRULE valid, got gap=%v err=%v", gap, err)
	}

	for _, bad := range []string{
		"RRULE:",
		"RRULE:INTERVAL=15",
		"RRULE:FREQ=MONTHLY;INTERVAL=1",
		"RRULE:FREQ=HOURLY;INTERVAL=0",
		"RRULE:FREQ=HOURLY;FREQ=DAILY",
		"RRULE:FREQ=HOURLY;UNKNOWN=1",
		"RRULE:FREQ=WEEKLY;BYDAY=XX",
		"RRULE:FREQ=DAILY;BYHOUR=25",
		"RRULE:FREQ=DAILY;BYMINUTE=60",
		"RRULE:FREQ=HOURLY;COUNT=0",
		"RRULE:FREQ=HOURLY;UNTIL=bad",
		"RRULE:FREQ=HOURLY;COUNT=2;UNTIL=20260401T000000Z",
	} {
		if _, err := ParseSchedule(bad); !errors.Is(err, integrationsv1.ErrInvalidTriggerSpec) {
			t.Fatalf("ParseSchedule(%q) = %v, want ErrInvalidTriggerSpec", bad, err)
		}
		if _, _, err := ValidateBotRoutineCadence(bad, ref); !errors.Is(err, integrationsv1.ErrInvalidTriggerSpec) {
			t.Fatalf("ValidateBotRoutineCadence(%q) = %v, want ErrInvalidTriggerSpec", bad, err)
		}
	}
}

func TestScheduleNextDSTSpringForwardAndFallBack(t *testing.T) {
	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation America/New_York: %v", err)
	}
	spring1am := time.Date(2026, 3, 8, 6, 30, 0, 0, time.UTC).In(nyLoc)
	springMidnight := time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC).In(nyLoc)
	fallBack2nd1am := time.Date(2026, 11, 1, 6, 15, 0, 0, time.UTC).In(nyLoc)

	cases := []struct {
		name     string
		expr     string
		after    time.Time
		wantTime time.Time
	}{
		{
			name:     "cron_spring_forward_1am_2am_skipped",
			expr:     "0 2 * * *",
			after:    spring1am,
			wantTime: time.Date(2026, 3, 9, 2, 0, 0, 0, nyLoc),
		},
		{
			name:     "cron_spring_forward_midnight_230_skipped",
			expr:     "30 2 * * *",
			after:    springMidnight,
			wantTime: time.Date(2026, 3, 9, 2, 30, 0, 0, nyLoc),
		},
		{
			name:     "cron_spring_forward_1am_to_3am",
			expr:     "0 3 * * *",
			after:    spring1am,
			wantTime: time.Date(2026, 3, 8, 3, 0, 0, 0, nyLoc),
		},
		{
			name:     "rrule_minutely_spring_forward_byhour_2",
			expr:     "RRULE:FREQ=MINUTELY;BYHOUR=2;BYMINUTE=0",
			after:    spring1am,
			wantTime: time.Date(2026, 3, 9, 2, 0, 0, 0, nyLoc),
		},
		{
			name:     "rrule_daily_spring_forward_byhour_2",
			expr:     "RRULE:FREQ=DAILY;BYHOUR=2;BYMINUTE=0",
			after:    spring1am,
			wantTime: time.Date(2026, 3, 9, 2, 0, 0, 0, nyLoc),
		},
		{
			name:     "cron_fall_back_second_1am",
			expr:     "*/15 * * * *",
			after:    fallBack2nd1am,
			wantTime: time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC).In(nyLoc),
		},
		{
			name:     "rrule_minutely_fall_back_second_1am",
			expr:     "RRULE:FREQ=MINUTELY;INTERVAL=15",
			after:    fallBack2nd1am,
			wantTime: time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC).In(nyLoc),
		},
		{
			name:     "rrule_hourly_fall_back_second_1am",
			expr:     "RRULE:FREQ=HOURLY;INTERVAL=1",
			after:    fallBack2nd1am,
			wantTime: time.Date(2026, 11, 1, 7, 15, 0, 0, time.UTC).In(nyLoc),
		},
		{
			name:     "rrule_hourly_byminute_fall_back_second_1am",
			expr:     "RRULE:FREQ=HOURLY;INTERVAL=1;BYMINUTE=30",
			after:    fallBack2nd1am,
			wantTime: time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC).In(nyLoc),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sched, err := ParseSchedule(tc.expr)
			if err != nil {
				t.Fatalf("ParseSchedule(%q): %v", tc.expr, err)
			}
			got, ok := sched.Next(tc.after)
			if !ok {
				t.Fatalf("Next(%v) returned ok=false", tc.after)
			}
			if !got.After(tc.after) {
				t.Fatalf("Next(%v) = %v is not strictly after input", tc.after, got)
			}
			if !got.Equal(tc.wantTime) {
				t.Fatalf("Next(%v) = %v, want %v", tc.after, got, tc.wantTime)
			}
		})
	}
}

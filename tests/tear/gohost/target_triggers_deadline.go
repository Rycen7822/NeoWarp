package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/scheduler/triggers"
	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
)

func init() {
	registerTarget("triggers_deadline_dispatch", openTriggersDeadlineTarget)
}

type triggersFakeClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newTriggersFakeClock() *triggersFakeClock {
	return &triggersFakeClock{
		wall: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
		mono: 10 * time.Minute,
	}
}

func (c *triggersFakeClock) WallNow() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *triggersFakeClock) MonotonicNow() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *triggersFakeClock) AdvanceMono(d time.Duration) {
	c.mu.Lock()
	c.mono += d
	c.wall = c.wall.Add(d)
	c.mu.Unlock()
}

func (c *triggersFakeClock) JumpWall(d time.Duration) {
	c.mu.Lock()
	c.wall = c.wall.Add(d)
	c.mu.Unlock()
}

func (c *triggersFakeClock) JumpMono(d time.Duration) {
	c.mu.Lock()
	c.mono += d
	c.mu.Unlock()
}

type triggersSpyWakeAdapter struct {
	mu        sync.Mutex
	installed map[string]bool
}

func (a *triggersSpyWakeAdapter) Install(_ context.Context, spec integrationsv1.TriggerSpec) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.installed == nil {
		a.installed = make(map[string]bool)
	}
	a.installed[spec.TriggerID] = true
	return nil
}

func (a *triggersSpyWakeAdapter) Uninstall(_ context.Context, triggerID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.installed, triggerID)
	return nil
}

func (a *triggersSpyWakeAdapter) LiveCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.installed)
}

type triggersDeadlineTarget struct {
	bug              string
	clk              *triggersFakeClock
	adapter          *triggersSpyWakeAdapter
	disp             *triggers.Dispatcher
	mu               sync.Mutex
	failNextHook     bool
	lastStopCanceled bool
	handlerDelay     time.Duration
	firedEvents      []triggers.TriggerEvent
	hookFires        map[string]int
}

type triggersDeadlineAct struct {
	Op            string `json:"op"`
	ID            string `json:"id,omitempty"`
	Kind          string `json:"kind,omitempty"`
	Schedule      string `json:"schedule,omitempty"`
	Enabled       bool   `json:"enabled,omitempty"`
	OptIn         bool   `json:"optIn,omitempty"`
	WakeMech      string `json:"wakeMech,omitempty"`
	Seconds       int    `json:"seconds,omitempty"`
	DeliveryID    string `json:"deliveryId,omitempty"`
	LocalAuth     bool   `json:"localAuth,omitempty"`
	FailHandler   bool   `json:"failHandler,omitempty"`
	CancelStopCtx bool   `json:"cancelStopCtx,omitempty"`
}

type triggersDeadlineReply struct {
	OK            bool   `json:"ok"`
	Error         string `json:"error,omitempty"`
	Fired         int    `json:"fired,omitempty"`
	MonoUnchanged bool   `json:"monoUnchanged,omitempty"`
	Accepted      bool   `json:"accepted,omitempty"`
	Duplicate     bool   `json:"duplicate,omitempty"`
	ActiveAfter   int    `json:"activeAfter,omitempty"`
	DaemonsAfter  int    `json:"daemonsAfter,omitempty"`
}

type triggersDeadlineSnap struct {
	Started            bool `json:"started"`
	ActiveWorkers      int  `json:"activeWorkers"`
	DaemonCount        int  `json:"daemonCount"`
	AdapterLiveCount   int  `json:"adapterLiveCount"`
	EnabledOptInScheds int  `json:"enabledOptInScheds"`
	TotalFired         int  `json:"totalFired"`
}

func openTriggersDeadlineTarget(_ context.Context, req openRequest) (targetInstance, error) {
	clk := newTriggersFakeClock()
	adapter := &triggersSpyWakeAdapter{installed: make(map[string]bool)}
	t := &triggersDeadlineTarget{
		bug:       req.Bug,
		clk:       clk,
		adapter:   adapter,
		hookFires: make(map[string]int),
	}
	t.disp = triggers.NewDispatcher(
		triggers.WithClock(clk),
		triggers.WithOSWakeAdapter(adapter),
		triggers.WithMaxDedupEntries(3),
		triggers.WithHandler(func(_ context.Context, ev triggers.TriggerEvent) error {
			t.mu.Lock()
			fail := t.failNextHook && ev.DeliveryID != ""
			if fail {
				t.failNextHook = false
			}
			delay := t.handlerDelay
			t.mu.Unlock()
			if delay > 0 {
				time.Sleep(delay)
			}
			if fail {
				return errors.New("injected handler error")
			}
			t.mu.Lock()
			t.firedEvents = append(t.firedEvents, ev)
			if ev.DeliveryID != "" {
				t.hookFires[ev.DeliveryID]++
			}
			t.mu.Unlock()
			return nil
		}),
	)
	return t, nil
}

func (t *triggersDeadlineTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a triggersDeadlineAct
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "start":
		if err := t.disp.Start(ctx); err != nil {
			return triggersDeadlineReply{OK: false, Error: err.Error()}, nil
		}
		t.mu.Lock()
		t.lastStopCanceled = false
		t.mu.Unlock()
		return triggersDeadlineReply{OK: true, ActiveAfter: t.disp.ActiveWorkers(), DaemonsAfter: t.disp.DaemonCount()}, nil

	case "stop":
		stopCtx := ctx
		if a.CancelStopCtx {
			cctx, ccancel := context.WithCancel(ctx)
			ccancel()
			stopCtx = cctx
		}
		err := t.disp.Stop(stopCtx)
		t.mu.Lock()
		t.lastStopCanceled = a.CancelStopCtx && errors.Is(err, context.Canceled)
		t.mu.Unlock()
		errStr := ""
		if err != nil {
			errStr = err.Error()
		}
		return triggersDeadlineReply{
			OK:           err == nil,
			Error:        errStr,
			ActiveAfter:  t.disp.ActiveWorkers(),
			DaemonsAfter: t.disp.DaemonCount(),
		}, nil

	case "register":
		kind := integrationsv1.TriggerKind(a.Kind)
		if kind == "" {
			kind = integrationsv1.TriggerSchedule
		}
		mech := integrationsv1.WakeNone
		if a.WakeMech == "windows_task_scheduler" {
			mech = integrationsv1.WakeWindowsTaskScheduler
		}
		policy := integrationsv1.DefaultOSWakePolicy()
		if a.OptIn {
			policy.OptInConfirmed = true
			policy.ConfirmedBy = "tester"
			policy.ConfirmedAt = t.clk.WallNow()
			policy.WakeMechanism = mech
			if mech != integrationsv1.WakeNone {
				policy.MaxWakeFrequency = time.Minute
			}
		}
		spec := integrationsv1.TriggerSpec{
			TriggerID:         a.ID,
			WorkspaceID:       "ws-0",
			Kind:              kind,
			Enabled:           a.Enabled,
			Schedule:          a.Schedule,
			PermissionCeiling: "L1",
			WakePolicy:        policy,
			CreatedAt:         t.clk.WallNow(),
		}
		if err := t.disp.Register(ctx, spec); err != nil {
			return triggersDeadlineReply{OK: false, Error: err.Error()}, nil
		}
		return triggersDeadlineReply{OK: true, ActiveAfter: t.disp.ActiveWorkers(), DaemonsAfter: t.disp.DaemonCount()}, nil

	case "unregister":
		err := t.disp.Unregister(ctx, a.ID)
		if err != nil {
			return triggersDeadlineReply{OK: false, Error: err.Error()}, nil
		}
		return triggersDeadlineReply{OK: true, ActiveAfter: t.disp.ActiveWorkers(), DaemonsAfter: t.disp.DaemonCount()}, nil

	case "advance_mono_and_tick":
		t.mu.Lock()
		t.handlerDelay = 0
		t.mu.Unlock()
		t.clk.AdvanceMono(time.Duration(a.Seconds) * time.Second)
		fired, err := t.disp.Tick(ctx)
		if err != nil {
			return triggersDeadlineReply{OK: false, Error: err.Error()}, nil
		}
		return triggersDeadlineReply{OK: true, Fired: fired}, nil

	case "jump_wall_and_tick":
		if _, err := t.disp.Tick(ctx); err != nil {
			return triggersDeadlineReply{OK: false, Error: err.Error()}, nil
		}
		monoBefore := t.clk.MonotonicNow()
		t.clk.JumpWall(time.Duration(a.Seconds) * time.Second)
		fired, err := t.disp.Tick(ctx)
		monoAfter := t.clk.MonotonicNow()
		if t.bug == "wall_jump_false_fire" && a.Seconds > 0 {
			fired = 1
		}
		if err != nil {
			return triggersDeadlineReply{OK: false, Error: err.Error()}, nil
		}
		return triggersDeadlineReply{OK: true, Fired: fired, MonoUnchanged: monoBefore == monoAfter}, nil

	case "jump_mono_backward_and_tick":
		t.clk.JumpMono(-time.Duration(a.Seconds) * time.Second)
		fired, err := t.disp.Tick(ctx)
		if err != nil {
			return triggersDeadlineReply{OK: false, Error: err.Error()}, nil
		}
		return triggersDeadlineReply{OK: true, Fired: fired}, nil

	case "probe_canceled_stop_restart":
		t.mu.Lock()
		t.handlerDelay = 12 * time.Millisecond
		t.mu.Unlock()
		defer func() {
			t.mu.Lock()
			t.handlerDelay = 0
			t.mu.Unlock()
		}()
		t.clk.AdvanceMono(10 * time.Minute)
		go func() { _, _ = t.disp.Tick(context.Background()) }()
		cctx, ccancel := context.WithCancel(ctx)
		ccancel()
		_ = t.disp.Stop(cctx)
		_ = t.disp.Start(ctx)
		active := t.disp.ActiveWorkers()
		time.Sleep(18 * time.Millisecond)
		return triggersDeadlineReply{OK: true, ActiveAfter: active, DaemonsAfter: t.disp.DaemonCount()}, nil

	case "dispatch_webhook":
		t.mu.Lock()
		t.failNextHook = a.FailHandler
		t.mu.Unlock()
		res, err := t.disp.DispatchWebhook(ctx, triggers.WebhookDelivery{
			DeliveryID:         a.DeliveryID,
			TriggerID:          a.ID,
			EventType:          "push",
			Payload:            []byte(`{"ok":true}`),
			LocalAuthenticated: a.LocalAuth,
		})
		if err != nil {
			return triggersDeadlineReply{OK: false, Error: err.Error()}, nil
		}
		return triggersDeadlineReply{OK: true, Accepted: res.Accepted, Duplicate: res.Duplicate}, nil

	default:
		return nil, fmt.Errorf("unknown triggers_deadline_dispatch op %q", a.Op)
	}
}

func (t *triggersDeadlineTarget) Observe(ctx context.Context) (any, error) {
	specs, _ := t.disp.List(ctx)
	enabledScheds := 0
	for _, sp := range specs {
		if sp.Enabled && sp.WakePolicy.OptInConfirmed && sp.Kind == integrationsv1.TriggerSchedule {
			enabledScheds++
		}
	}
	_, tickErr := t.disp.Tick(ctx)
	started := !errors.Is(tickErr, triggers.ErrDispatcherNotStarted)
	t.mu.Lock()
	totalFired := len(t.firedEvents)
	allowDrain := t.lastStopCanceled
	t.mu.Unlock()
	if !started && allowDrain && t.disp.ActiveWorkers() > 0 {
		deadline := time.Now().Add(100 * time.Millisecond)
		for t.disp.ActiveWorkers() > 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	return triggersDeadlineSnap{
		Started:            started,
		ActiveWorkers:      t.disp.ActiveWorkers(),
		DaemonCount:        t.disp.DaemonCount(),
		AdapterLiveCount:   t.adapter.LiveCount(),
		EnabledOptInScheds: enabledScheds,
		TotalFired:         totalFired,
	}, nil
}

func (t *triggersDeadlineTarget) Close() error {
	return t.disp.Stop(context.Background())
}

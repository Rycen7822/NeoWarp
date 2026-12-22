package triggers

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
)

var (
	ErrTriggerNotFound      = errors.New("triggers: trigger not found")
	ErrTriggerDisabled      = errors.New("triggers: trigger is disabled")
	ErrInvalidWebhook       = errors.New("triggers: invalid webhook delivery")
	ErrDispatcherNotStarted = errors.New("triggers: dispatcher is not started")
)

const (
	defaultMaxDedupEntries = 4096
	defaultTickResolution  = 50 * time.Millisecond
)

// TriggerEvent is emitted when an opted-in schedule or webhook trigger fires.
type TriggerEvent struct {
	TriggerID   string                     `json:"trigger_id"`
	WorkspaceID string                     `json:"workspace_id"`
	Kind        integrationsv1.TriggerKind `json:"kind"`
	DeliveryID  string                     `json:"delivery_id,omitempty"`
	EventType   string                     `json:"event_type,omitempty"`
	Payload     []byte                     `json:"payload,omitempty"`
	FiredAt     time.Time                  `json:"fired_at"`
	MonotonicAt time.Duration              `json:"monotonic_at"`
}

type EventHandler func(ctx context.Context, ev TriggerEvent) error

// OSWakeAdapter installs/uninstalls optional OS-level wake timers only when
// explicitly opted-in and started. Default adapter is an in-memory no-op.
type OSWakeAdapter interface {
	Install(ctx context.Context, spec integrationsv1.TriggerSpec) error
	Uninstall(ctx context.Context, triggerID string) error
}

type noopOSWakeAdapter struct{}

func (noopOSWakeAdapter) Install(context.Context, integrationsv1.TriggerSpec) error { return nil }
func (noopOSWakeAdapter) Uninstall(context.Context, string) error                   { return nil }

// WebhookDelivery represents an inbound webhook event to deduplicate and dispatch.
type WebhookDelivery struct {
	DeliveryID         string    `json:"delivery_id"`
	TriggerID          string    `json:"trigger_id"`
	EventType          string    `json:"event_type"`
	Payload            []byte    `json:"payload,omitempty"`
	LocalAuthenticated bool      `json:"local_authenticated"`
	ReceivedAt         time.Time `json:"received_at,omitempty"`
}

type WebhookResult struct {
	Accepted   bool   `json:"accepted"`
	Duplicate  bool   `json:"duplicate"`
	DeliveryID string `json:"delivery_id"`
}

type Option func(*Dispatcher)

// WithClock overrides the clock (useful for deterministic monotonic jump tests).
func WithClock(clock Clock) Option {
	return func(d *Dispatcher) {
		if clock != nil {
			d.clock = clock
		}
	}
}

func WithHandler(handler EventHandler) Option {
	return func(d *Dispatcher) {
		d.handler = handler
	}
}

// WithOSWakeAdapter overrides the host OS wake installer.
func WithOSWakeAdapter(adapter OSWakeAdapter) Option {
	return func(d *Dispatcher) {
		if adapter != nil {
			d.wakeAdapter = adapter
		}
	}
}

// WithMaxDedupEntries sets the bounded webhook delivery deduplication capacity.
func WithMaxDedupEntries(limit int) Option {
	return func(d *Dispatcher) {
		if limit > 0 {
			d.maxDedupEntries = limit
		}
	}
}

// WithTickResolution sets the polling interval of the background schedule worker.
func WithTickResolution(res time.Duration) Option {
	return func(d *Dispatcher) {
		if res > 0 {
			d.tickResolution = res
			d.customTickRes = true
		}
	}
}

type triggerEntry struct {
	spec          integrationsv1.TriggerSpec
	interval      time.Duration
	lastFireMono  time.Duration
	nextDueMono   time.Duration
	hasFired      bool
	wakeInstalled bool
}

type dedupState int

const (
	dedupInFlight dedupState = iota + 1
	dedupCompleted
)

type dedupEntry struct {
	state dedupState
	gen   uint64
}

type dedupOrderItem struct {
	id  string
	gen uint64
}

// Dispatcher manages opt-in OS wake, schedule, and webhook triggers.
// Zero startup daemons and zero background workers run by default until
// explicitly opted-in and started.
type Dispatcher struct {
	mu              sync.Mutex
	clock           Clock
	handler         EventHandler
	wakeAdapter     OSWakeAdapter
	maxDedupEntries int
	tickResolution  time.Duration
	customTickRes   bool

	triggers         map[string]*triggerEntry
	dedupMap         map[string]dedupEntry
	dedupOrder       []dedupOrderItem
	dedupGen         uint64
	installedDaemons int

	started       bool
	loopMu        sync.Mutex
	loopCancel    context.CancelFunc
	loopDone      chan struct{}
	drainingDone  chan struct{}
	wakeupCh      chan struct{}
	activeWorkers atomic.Int32
}

var _ integrationsv1.OSTriggerManager = (*Dispatcher)(nil)

// NewDispatcher constructs an idle Dispatcher with zero startup daemons and
// zero background workers.
func NewDispatcher(opts ...Option) *Dispatcher {
	d := &Dispatcher{
		clock:           NewSystemClock(),
		wakeAdapter:     noopOSWakeAdapter{},
		maxDedupEntries: defaultMaxDedupEntries,
		tickResolution:  defaultTickResolution,
		triggers:        make(map[string]*triggerEntry),
		dedupMap:        make(map[string]dedupEntry),
		wakeupCh:        make(chan struct{}, 1),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}
	return d
}

// Register validates and stores a trigger specification.
// It never spawns a startup daemon or background worker when the trigger is
// disabled or the dispatcher has not been explicitly started.
func (d *Dispatcher) Register(ctx context.Context, spec integrationsv1.TriggerSpec) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := spec.Validate(); err != nil {
		return err
	}
	var interval time.Duration
	if spec.Kind == integrationsv1.TriggerSchedule && spec.Enabled {
		var err error
		interval, err = effectiveWakeInterval(spec)
		if err != nil {
			return err
		}
	} else if spec.WakePolicy.MaxWakeFrequency > 0 {
		interval = spec.WakePolicy.MaxWakeFrequency
	}

	d.mu.Lock()
	var prev *triggerEntry
	var prevExisted bool
	var prevWasInstalled bool
	if existing, exists := d.triggers[spec.TriggerID]; exists {
		prev = existing
		prevExisted = true
		if existing.wakeInstalled {
			if err := d.wakeAdapter.Uninstall(ctx, spec.TriggerID); err != nil {
				d.mu.Unlock()
				return err
			}
			existing.wakeInstalled = false
			if d.installedDaemons > 0 {
				d.installedDaemons--
			}
			prevWasInstalled = true
		}
	}

	monoNow := d.clock.MonotonicNow()
	entry := &triggerEntry{
		spec:        spec,
		interval:    interval,
		nextDueMono: monoNow + interval,
	}

	if d.started && spec.Enabled && spec.WakePolicy.OptInConfirmed &&
		spec.WakePolicy.WakeMechanism != integrationsv1.WakeNone {
		if err := d.wakeAdapter.Install(ctx, spec); err != nil {
			if prevExisted && prevWasInstalled {
				if rerr := d.wakeAdapter.Install(ctx, prev.spec); rerr == nil {
					prev.wakeInstalled = true
					d.installedDaemons++
				}
			}
			d.mu.Unlock()
			return err
		}
		entry.wakeInstalled = true
		d.installedDaemons++
	}

	d.triggers[spec.TriggerID] = entry
	d.mu.Unlock()

	return d.reconcileScheduleLoop(ctx)
}

// Unregister removes a trigger and tears down any installed OS wake registration.
// When the last enabled opt-in schedule trigger is removed, the background
// schedule worker is deterministically stopped to 0 active workers.
func (d *Dispatcher) Unregister(ctx context.Context, triggerID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := strings.TrimSpace(triggerID)
	if id == "" {
		return integrationsv1.ErrInvalidTriggerSpec
	}

	d.mu.Lock()
	entry, ok := d.triggers[id]
	if !ok {
		d.mu.Unlock()
		return ErrTriggerNotFound
	}
	if entry.wakeInstalled {
		if err := d.wakeAdapter.Uninstall(ctx, id); err != nil {
			d.mu.Unlock()
			return err
		}
		entry.wakeInstalled = false
		if d.installedDaemons > 0 {
			d.installedDaemons--
		}
	}
	delete(d.triggers, id)
	d.mu.Unlock()

	return d.reconcileScheduleLoop(ctx)
}

// List returns all registered trigger specifications ordered by TriggerID.
func (d *Dispatcher) List(ctx context.Context) ([]integrationsv1.TriggerSpec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	out := make([]integrationsv1.TriggerSpec, 0, len(d.triggers))
	for _, entry := range d.triggers {
		out = append(out, entry.spec)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].TriggerID < out[j].TriggerID
	})
	return out, nil
}

// DaemonCount reports the number of active opt-in OS wake daemons/timers.
// Guaranteed to be 0 by default and 0 whenever disabled or stopped.
func (d *Dispatcher) DaemonCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.started {
		return 0
	}
	return d.installedDaemons
}

// ActiveWorkers returns the number of currently running background goroutines.
// Guaranteed to be 0 before Start and 0 after Stop.
func (d *Dispatcher) ActiveWorkers() int {
	return int(d.activeWorkers.Load())
}

// Start activates opt-in schedule workers and OS wake adapters.
// If no enabled opted-in schedule triggers are registered, zero background
// schedule workers are spawned.
func (d *Dispatcher) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mu.Lock()
	if d.started {
		d.mu.Unlock()
		return nil
	}

	monoNow := d.clock.MonotonicNow()
	for _, entry := range d.triggers {
		if !entry.spec.Enabled || !entry.spec.WakePolicy.OptInConfirmed {
			continue
		}
		if entry.spec.Kind == integrationsv1.TriggerSchedule &&
			entry.nextDueMono == 0 && entry.interval > 0 {
			entry.nextDueMono = monoNow + entry.interval
		}
		if entry.spec.WakePolicy.WakeMechanism != integrationsv1.WakeNone && !entry.wakeInstalled {
			if err := d.wakeAdapter.Install(ctx, entry.spec); err != nil {
				d.rollbackWakeInstallsLocked(ctx)
				d.mu.Unlock()
				return err
			}
			entry.wakeInstalled = true
			d.installedDaemons++
		}
	}
	d.started = true
	d.mu.Unlock()

	return d.reconcileScheduleLoop(ctx)
}

// Stop deterministically shuts down all background workers and uninstalls
// active OS wake registrations so ActiveWorkers() == 0 and DaemonCount() == 0.
func (d *Dispatcher) Stop(ctx context.Context) error {
	d.mu.Lock()
	if !d.started {
		d.mu.Unlock()
		return d.reconcileScheduleLoop(ctx)
	}
	d.started = false
	d.rollbackWakeInstallsLocked(ctx)
	d.mu.Unlock()

	return d.reconcileScheduleLoop(ctx)
}

// Tick evaluates due schedule triggers once using strictly monotonic elapsed
// time. Wall-clock jumps cannot trigger false fires or stall schedules, and
// large forward monotonic jumps (e.g. OS sleep/wake) coalesce into at most one
// fire per trigger.
func (d *Dispatcher) Tick(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	var due []TriggerEvent
	var handler EventHandler

	d.mu.Lock()
	if !d.started {
		d.mu.Unlock()
		return 0, ErrDispatcherNotStarted
	}
	monoNow := d.clock.MonotonicNow()
	wallNow := d.clock.WallNow()
	handler = d.handler

	for _, entry := range d.triggers {
		if !entry.spec.Enabled || !entry.spec.WakePolicy.OptInConfirmed ||
			entry.spec.Kind != integrationsv1.TriggerSchedule || entry.interval <= 0 {
			continue
		}
		if monoNow < entry.lastFireMono {
			entry.lastFireMono = monoNow
			entry.nextDueMono = monoNow + entry.interval
			continue
		}
		if entry.hasFired && monoNow-entry.lastFireMono < entry.interval {
			continue
		}
		if monoNow < entry.nextDueMono {
			continue
		}

		entry.hasFired = true
		entry.lastFireMono = monoNow
		entry.nextDueMono = monoNow + entry.interval

		due = append(due, TriggerEvent{
			TriggerID:   entry.spec.TriggerID,
			WorkspaceID: entry.spec.WorkspaceID,
			Kind:        entry.spec.Kind,
			FiredAt:     wallNow,
			MonotonicAt: monoNow,
		})
	}
	d.mu.Unlock()

	sort.Slice(due, func(i, j int) bool {
		return due[i].TriggerID < due[j].TriggerID
	})

	fired := 0
	var firstErr error
	for _, ev := range due {
		fired++
		if handler != nil {
			if err := handler(ctx, ev); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return fired, firstErr
}

// DispatchWebhook validates opt-in auth and deduplicates inbound webhook
// deliveries strictly by DeliveryID.
func (d *Dispatcher) DispatchWebhook(
	ctx context.Context,
	delivery WebhookDelivery,
) (WebhookResult, error) {
	if err := ctx.Err(); err != nil {
		return WebhookResult{}, err
	}
	deliveryID := strings.TrimSpace(delivery.DeliveryID)
	triggerID := strings.TrimSpace(delivery.TriggerID)
	if deliveryID == "" || triggerID == "" {
		return WebhookResult{}, ErrInvalidWebhook
	}

	d.mu.Lock()
	entry, ok := d.triggers[triggerID]
	if !ok {
		d.mu.Unlock()
		return WebhookResult{}, ErrTriggerNotFound
	}
	if !entry.spec.Enabled {
		d.mu.Unlock()
		return WebhookResult{}, ErrTriggerDisabled
	}
	if !entry.spec.WakePolicy.OptInConfirmed {
		d.mu.Unlock()
		return WebhookResult{}, integrationsv1.ErrOSWakeOptInRequired
	}
	if entry.spec.WakePolicy.RequireLocalAuth && !delivery.LocalAuthenticated {
		d.mu.Unlock()
		return WebhookResult{}, integrationsv1.ErrTriggerAuthRequired
	}
	if entry.spec.Kind != integrationsv1.TriggerWebhook &&
		entry.spec.Kind != integrationsv1.TriggerGitHubEvent {
		d.mu.Unlock()
		return WebhookResult{}, ErrInvalidWebhook
	}

	if _, seen := d.dedupMap[deliveryID]; seen {
		d.mu.Unlock()
		return WebhookResult{
			Accepted:   true,
			Duplicate:  true,
			DeliveryID: deliveryID,
		}, nil
	}

	gen := d.reserveDedupLocked(deliveryID)
	handler := d.handler
	spec := entry.spec
	monoNow := d.clock.MonotonicNow()
	wallNow := delivery.ReceivedAt
	if wallNow.IsZero() {
		wallNow = d.clock.WallNow()
	}
	d.mu.Unlock()

	payloadCopy := append([]byte(nil), delivery.Payload...)
	ev := TriggerEvent{
		TriggerID:   spec.TriggerID,
		WorkspaceID: spec.WorkspaceID,
		Kind:        spec.Kind,
		DeliveryID:  deliveryID,
		EventType:   delivery.EventType,
		Payload:     payloadCopy,
		FiredAt:     wallNow,
		MonotonicAt: monoNow,
	}

	if handler != nil {
		if err := handler(ctx, ev); err != nil {
			d.mu.Lock()
			if cur, exists := d.dedupMap[deliveryID]; exists && cur.gen == gen {
				delete(d.dedupMap, deliveryID)
			}
			d.mu.Unlock()
			return WebhookResult{}, err
		}
	}

	d.mu.Lock()
	if cur, exists := d.dedupMap[deliveryID]; exists && cur.gen == gen {
		d.dedupMap[deliveryID] = dedupEntry{state: dedupCompleted, gen: gen}
	}
	d.mu.Unlock()

	return WebhookResult{
		Accepted:   true,
		Duplicate:  false,
		DeliveryID: deliveryID,
	}, nil
}

func (d *Dispatcher) hasEnabledOptInScheduleLocked() bool {
	for _, entry := range d.triggers {
		if entry.spec.Enabled && entry.spec.WakePolicy.OptInConfirmed &&
			entry.spec.Kind == integrationsv1.TriggerSchedule {
			return true
		}
	}
	return false
}

func (d *Dispatcher) reconcileScheduleLoop(ctx context.Context) error {
	d.loopMu.Lock()
	defer d.loopMu.Unlock()

	d.mu.Lock()
	wantLoop := d.started && d.hasEnabledOptInScheduleLocked()
	d.mu.Unlock()

	if wantLoop {
		if d.loopCancel == nil {
			if d.drainingDone != nil {
				select {
				case <-d.drainingDone:
					d.drainingDone = nil
				case <-ctx.Done():
					return ctx.Err()
				}
				d.mu.Lock()
				wantLoop = d.started && d.hasEnabledOptInScheduleLocked()
				d.mu.Unlock()
				if !wantLoop {
					return nil
				}
			}
			loopCtx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			d.loopCancel = cancel
			d.loopDone = done
			d.activeWorkers.Add(1)
			go d.runScheduleLoop(loopCtx, done)
			return nil
		}
		d.signalWakeup()
		return nil
	}
	if d.loopCancel != nil {
		cancel := d.loopCancel
		done := d.loopDone
		d.loopCancel = nil
		d.loopDone = nil
		d.drainingDone = done
		cancel()
	}
	if d.drainingDone != nil {
		select {
		case <-d.drainingDone:
			d.drainingDone = nil
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (d *Dispatcher) signalWakeup() {
	select {
	case d.wakeupCh <- struct{}{}:
	default:
	}
}

func (d *Dispatcher) nextScheduleWait() (time.Duration, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.started {
		return 0, false
	}
	monoNow := d.clock.MonotonicNow()
	var minWait time.Duration
	found := false
	for _, entry := range d.triggers {
		if !entry.spec.Enabled || !entry.spec.WakePolicy.OptInConfirmed ||
			entry.spec.Kind != integrationsv1.TriggerSchedule || entry.interval <= 0 {
			continue
		}
		wait := entry.nextDueMono - monoNow
		if wait < 0 {
			wait = 0
		}
		if !found || wait < minWait {
			minWait = wait
			found = true
		}
	}
	return minWait, found
}

func (d *Dispatcher) runScheduleLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	defer d.activeWorkers.Add(-1)

	var timer *time.Timer
	var timerCh <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerCh = nil
		}
	}
	defer stopTimer()

	for {
		stopTimer()
		if wait, ok := d.nextScheduleWait(); ok {
			if d.customTickRes && wait > d.tickResolution {
				wait = d.tickResolution
			}
			if wait == 0 {
				_, _ = d.Tick(ctx)
				continue
			}
			if timer == nil {
				timer = time.NewTimer(wait)
			} else {
				timer.Reset(wait)
			}
			timerCh = timer.C
		}

		select {
		case <-ctx.Done():
			return
		case <-d.wakeupCh:
		case <-timerCh:
			_, _ = d.Tick(ctx)
		}
	}
}

func (d *Dispatcher) rollbackWakeInstallsLocked(ctx context.Context) {
	for id, entry := range d.triggers {
		if entry.wakeInstalled {
			_ = d.wakeAdapter.Uninstall(ctx, id)
			entry.wakeInstalled = false
		}
	}
	d.installedDaemons = 0
}

func (d *Dispatcher) reserveDedupLocked(deliveryID string) uint64 {
	for len(d.dedupMap) >= d.maxDedupEntries && len(d.dedupOrder) > 0 {
		oldest := d.dedupOrder[0]
		d.dedupOrder = d.dedupOrder[1:]
		if cur, ok := d.dedupMap[oldest.id]; ok && cur.gen == oldest.gen {
			delete(d.dedupMap, oldest.id)
		}
	}
	d.dedupGen++
	gen := d.dedupGen
	d.dedupMap[deliveryID] = dedupEntry{state: dedupInFlight, gen: gen}
	d.dedupOrder = append(d.dedupOrder, dedupOrderItem{id: deliveryID, gen: gen})
	return gen
}

package broker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Additional broker runtime sentinel errors.
var (
	ErrLeaseNotFound    = errors.New("broker: lease not found")
	ErrResourceBusy     = errors.New("broker: gpu resource is currently leased")
	ErrInvalidSlotClass = errors.New("broker: invalid concurrency slot class")
)

// SlotClass identifies a non-GPU scheduler concurrency pool bounded by
// ConcurrencyLimits.
type SlotClass string

const (
	SlotSoftwareAgent     SlotClass = "software_agent"
	SlotHeavyTestPipeline SlotClass = "heavy_test_pipeline"
)

// Valid reports whether c is a supported concurrency slot class.
func (c SlotClass) Valid() bool {
	return c == SlotSoftwareAgent || c == SlotHeavyTestPipeline
}

// SlotLease represents one acquired software-agent or heavy-test-pipeline slot.
type SlotLease struct {
	SlotID     string    `json:"slot_id"`
	Class      SlotClass `json:"class"`
	RunID      string    `json:"run_id"`
	JobID      string    `json:"job_id"`
	FenceToken uint64    `json:"fence_token"`
	AcquiredAt time.Time `json:"acquired_at"`
}

// Option configures a Broker instance.
type Option func(*brokerConfig)

type brokerConfig struct {
	limits ConcurrencyLimits
	clock  func() time.Time
}

// WithLimits sets custom concurrency limits for the Broker.
func WithLimits(limits ConcurrencyLimits) Option {
	return func(cfg *brokerConfig) {
		cfg.limits = limits
	}
}

// WithClock overrides the clock used for lease timestamps and TTL expiration.
func WithClock(clock func() time.Time) Option {
	return func(cfg *brokerConfig) {
		if clock != nil {
			cfg.clock = clock
		}
	}
}

type leaseWaiter struct {
	ctx     context.Context
	req     LeaseAcquireRequest
	ready   chan struct{}
	granted bool
	lease   GPULease
}

type slotWaiter struct {
	ctx     context.Context
	class   SlotClass
	runID   string
	jobID   string
	ready   chan struct{}
	granted bool
	lease   SlotLease
}

// Broker is a thread-safe Resource and 4-Tier Budget Broker implementing
// GPULeaseBroker, conservative concurrency pools, and per-run budget tracking.
type Broker struct {
	limits ConcurrencyLimits
	clock  func() time.Time

	mu          sync.Mutex
	nextFence   uint64
	nextLeaseNo uint64
	nextSlotNo  uint64

	leases     map[string]GPULease
	byResource map[string][]string
	waiters    []*leaseWaiter

	slots       map[string]SlotLease
	slotCounts  map[SlotClass]int
	slotWaiters map[SlotClass][]*slotWaiter

	budgets map[string]*BudgetEnforcer
}

var _ GPULeaseBroker = (*Broker)(nil)

// NewBroker constructs a thread-safe Broker with validated concurrency limits.
func NewBroker(opts ...Option) (*Broker, error) {
	cfg := brokerConfig{
		limits: DefaultConcurrencyLimits(),
		clock:  func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if err := cfg.limits.Validate(); err != nil {
		return nil, err
	}
	return &Broker{
		limits:      cfg.limits,
		clock:       cfg.clock,
		leases:      make(map[string]GPULease),
		byResource:  make(map[string][]string),
		slots:       make(map[string]SlotLease),
		slotCounts:  make(map[SlotClass]int),
		slotWaiters: make(map[SlotClass][]*slotWaiter),
		budgets:     make(map[string]*BudgetEnforcer),
	}, nil
}

// ConcurrencyLimits returns the immutable concurrency limits enforced by Broker.
func (b *Broker) ConcurrencyLimits() ConcurrencyLimits {
	return b.limits
}

// Acquire requests an exclusive (or concurrency-bounded) fenced GPU lease for
// req.ResourceID. When the physical GPU is held, callers wait in strict FIFO
// order until the holder releases or expires, or ctx is cancelled. Frozen
// (outcome_unknown) leases never expire and continue blocking until explicitly
// reconciled and released.
func (b *Broker) Acquire(ctx context.Context, req LeaseAcquireRequest) (GPULease, error) {
	if ctx == nil {
		return GPULease{}, ErrInvalidLease
	}
	if err := req.Validate(); err != nil {
		return GPULease{}, err
	}
	if err := ctx.Err(); err != nil {
		return GPULease{}, err
	}
	req.ResourceID = canonicalizeResourceID(req.ResourceID)
	if isDegradedResourceID(req.ResourceID) {
		req.DegradedMode = true
	}

	b.mu.Lock()
	now := b.now()
	b.reapAllActiveLocked(now)

	if !b.hasBlockingWaiterAheadLocked(req, nil) && b.canGrantLeaseLocked(req) {
		lease := b.grantLeaseLocked(req, now)
		b.mu.Unlock()
		return cloneLease(lease), nil
	}

	w := &leaseWaiter{
		ctx:   ctx,
		req:   req,
		ready: make(chan struct{}),
	}
	b.waiters = append(b.waiters, w)
	b.mu.Unlock()

	for {
		select {
		case <-w.ready:
			b.mu.Lock()
			lease := cloneLease(w.lease)
			b.mu.Unlock()
			return lease, nil
		default:
		}

		var timer *time.Timer
		var timerCh <-chan time.Time
		if d, ok := b.nextActiveExpiryDelay(req); ok {
			if d <= 0 {
				b.mu.Lock()
				now := b.now()
				b.reapAllActiveLocked(now)
				b.dispatchWaitersLocked(now)
				b.mu.Unlock()
				d = time.Millisecond
			}
			timer = time.NewTimer(d)
			timerCh = timer.C
		}

		select {
		case <-w.ready:
			stopTimer(timer)
			b.mu.Lock()
			lease := cloneLease(w.lease)
			b.mu.Unlock()
			return lease, nil

		case <-ctx.Done():
			stopTimer(timer)
			return b.cancelWaiter(w, ctx.Err())

		case <-timerCh:
			b.mu.Lock()
			now := b.now()
			b.reapAllActiveLocked(now)
			b.dispatchWaitersLocked(now)
			b.mu.Unlock()
		}
	}
}

// TryAcquire attempts to acquire a GPU lease without blocking. It returns
// ErrLeaseFrozen if the physical GPU is blocked by a frozen outcome_unknown
// lease, or ErrResourceBusy if blocked by an active lease.
func (b *Broker) TryAcquire(req LeaseAcquireRequest) (GPULease, error) {
	if err := req.Validate(); err != nil {
		return GPULease{}, err
	}
	req.ResourceID = canonicalizeResourceID(req.ResourceID)
	if isDegradedResourceID(req.ResourceID) {
		req.DegradedMode = true
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()
	b.reapAllActiveLocked(now)
	if !b.hasBlockingWaiterAheadLocked(req, nil) && b.canGrantLeaseLocked(req) {
		return cloneLease(b.grantLeaseLocked(req, now)), nil
	}
	if b.isBlockedByFrozenLocked(req) {
		return GPULease{}, ErrLeaseFrozen
	}
	return GPULease{}, ErrResourceBusy
}

// AcquireForObservation maps a Windows or WSL2 GPU probe observation via
// MapGPUResource and acquires a lease on its canonical resource_id.
func (b *Broker) AcquireForObservation(
	ctx context.Context,
	obs GPUProbeObservation,
	req LeaseAcquireRequest,
) (GPULease, GPUResourceMapping, error) {
	mapping := MapGPUResource(obs)
	req.ResourceID = mapping.ResourceID
	req.DegradedMode = mapping.DegradedMode
	if req.HolderDomain == "" && obs.HostDomain.Valid() {
		req.HolderDomain = obs.HostDomain
	}
	lease, err := b.Acquire(ctx, req)
	return lease, mapping, err
}

// Renew extends an active lease under its exact non-zero FenceToken.
func (b *Broker) Renew(ctx context.Context, req LeaseRenewRequest) (GPULease, error) {
	if ctx == nil {
		return GPULease{}, ErrInvalidLease
	}
	if err := ctx.Err(); err != nil {
		return GPULease{}, err
	}
	if strings.TrimSpace(req.LeaseID) == "" || req.TTL <= 0 {
		return GPULease{}, ErrInvalidLease
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	lease, ok := b.leases[req.LeaseID]
	if !ok {
		return GPULease{}, ErrLeaseNotFound
	}
	now := b.now()
	if lease.State == LeaseStateActive && !now.Before(lease.ExpiresAt) {
		lease.State = LeaseStateExpired
		b.leases[lease.LeaseID] = lease
		b.dispatchWaitersLocked(now)
	}
	if err := ValidateLeaseRenew(lease, req); err != nil {
		return GPULease{}, err
	}
	lease.RenewedAt = now
	lease.ExpiresAt = now.Add(req.TTL)
	b.leases[lease.LeaseID] = lease
	return cloneLease(lease), nil
}

// FreezeOnOutcomeUnknown freezes an active GPU lease so no other task can claim
// the physical GPU until explicit reconciliation and release.
func (b *Broker) FreezeOnOutcomeUnknown(
	ctx context.Context,
	req LeaseFreezeRequest,
) (GPULease, error) {
	if ctx == nil {
		return GPULease{}, ErrInvalidLease
	}
	if err := ctx.Err(); err != nil {
		return GPULease{}, err
	}
	if strings.TrimSpace(req.LeaseID) == "" || strings.TrimSpace(req.Reason) == "" {
		return GPULease{}, ErrInvalidLease
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	lease, ok := b.leases[req.LeaseID]
	if !ok {
		return GPULease{}, ErrLeaseNotFound
	}
	if err := ValidateLeaseFreeze(lease, req); err != nil {
		return GPULease{}, err
	}
	now := b.now()
	frozenAt := now
	lease.State = LeaseStateFrozen
	lease.FrozenReason = strings.TrimSpace(req.Reason)
	lease.FrozenAt = &frozenAt
	if err := lease.Validate(); err != nil {
		return GPULease{}, err
	}
	b.leases[lease.LeaseID] = lease
	return cloneLease(lease), nil
}

// FreezeLease is an alias for FreezeOnOutcomeUnknown.
func (b *Broker) FreezeLease(ctx context.Context, req LeaseFreezeRequest) (GPULease, error) {
	return b.FreezeOnOutcomeUnknown(ctx, req)
}

// Release releases an active lease or a reconciled frozen lease under exact
// FenceToken CAS, waking the next queued waiter for that physical GPU.
func (b *Broker) Release(ctx context.Context, req LeaseReleaseRequest) error {
	if ctx == nil {
		return ErrInvalidLease
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(req.LeaseID) == "" {
		return ErrInvalidLease
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	lease, ok := b.leases[req.LeaseID]
	if !ok {
		return ErrLeaseNotFound
	}
	if err := ValidateLeaseRelease(lease, req); err != nil {
		return err
	}
	lease.State = LeaseStateReleased
	b.leases[lease.LeaseID] = lease

	now := b.now()
	b.reapAllActiveLocked(now)
	b.dispatchWaitersLocked(now)
	return nil
}

// ReconcileAndRelease unlocks and releases a frozen outcome_unknown GPU lease
// after reconciliation/admin verification, enforcing FenceToken CAS.
func (b *Broker) ReconcileAndRelease(
	ctx context.Context,
	leaseID string,
	fenceToken uint64,
	reconciliationNote string,
) error {
	if strings.TrimSpace(reconciliationNote) == "" {
		return ErrReconciliationRequired
	}
	return b.Release(ctx, LeaseReleaseRequest{
		LeaseID:    leaseID,
		FenceToken: fenceToken,
		Reconciled: true,
	})
}

// Get fetches a lease by ID, reaping it first if active and past ExpiresAt.
func (b *Broker) Get(ctx context.Context, leaseID string) (GPULease, bool, error) {
	if ctx == nil {
		return GPULease{}, false, ErrInvalidLease
	}
	if err := ctx.Err(); err != nil {
		return GPULease{}, false, err
	}
	if strings.TrimSpace(leaseID) == "" {
		return GPULease{}, false, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	lease, ok := b.leases[leaseID]
	if !ok {
		return GPULease{}, false, nil
	}
	now := b.now()
	if lease.State == LeaseStateActive && !now.Before(lease.ExpiresAt) {
		lease.State = LeaseStateExpired
		b.leases[lease.LeaseID] = lease
		b.dispatchWaitersLocked(now)
	}
	return cloneLease(lease), true, nil
}

// ListByResource returns all leases recorded for resourceID sorted by
// FenceToken ascending. Active leases past ExpiresAt are reaped first.
func (b *Broker) ListByResource(ctx context.Context, resourceID string) ([]GPULease, error) {
	if ctx == nil {
		return nil, ErrInvalidLease
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	canonical := canonicalizeResourceID(resourceID)
	if canonical == "" {
		return nil, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()
	b.reapAllActiveLocked(now)
	b.dispatchWaitersLocked(now)

	ids := b.byResource[canonical]
	out := make([]GPULease, 0, len(ids))
	for _, id := range ids {
		if lease, ok := b.leases[id]; ok {
			out = append(out, cloneLease(lease))
		}
	}
	slices.SortFunc(out, func(a, c GPULease) int {
		if a.FenceToken < c.FenceToken {
			return -1
		}
		if a.FenceToken > c.FenceToken {
			return 1
		}
		return 0
	})
	return out, nil
}

// ReapExpired transitions all expired active leases to LeaseStateExpired and
// dispatches queued waiters. Frozen leases are never expired. Returns the
// number of leases transitioned to expired.
func (b *Broker) ReapExpired() int {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()
	reaped := b.reapAllActiveLocked(now)
	if reaped > 0 {
		b.dispatchWaitersLocked(now)
	}
	return reaped
}

// AcquireSlot acquires a concurrency slot for SlotSoftwareAgent or
// SlotHeavyTestPipeline, queuing in FIFO order until a slot is free or ctx ends.
func (b *Broker) AcquireSlot(
	ctx context.Context,
	class SlotClass,
	runID, jobID string,
) (SlotLease, error) {
	if ctx == nil {
		return SlotLease{}, ErrInvalidLease
	}
	if !class.Valid() {
		return SlotLease{}, ErrInvalidSlotClass
	}
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(jobID) == "" {
		return SlotLease{}, ErrInvalidLease
	}
	if err := ctx.Err(); err != nil {
		return SlotLease{}, err
	}

	b.mu.Lock()
	if len(b.slotWaiters[class]) == 0 && b.slotCounts[class] < b.slotLimit(class) {
		lease := b.grantSlotLocked(class, runID, jobID, b.now())
		b.mu.Unlock()
		return lease, nil
	}
	w := &slotWaiter{
		ctx:   ctx,
		class: class,
		runID: runID,
		jobID: jobID,
		ready: make(chan struct{}),
	}
	b.slotWaiters[class] = append(b.slotWaiters[class], w)
	b.mu.Unlock()

	select {
	case <-w.ready:
		b.mu.Lock()
		lease := w.lease
		b.mu.Unlock()
		return lease, nil

	case <-ctx.Done():
		b.mu.Lock()
		if w.granted {
			b.releaseSlotLocked(w.lease.SlotID)
			b.dispatchSlotWaitersLocked(class, b.now())
			b.mu.Unlock()
			return SlotLease{}, ctx.Err()
		}
		b.removeSlotWaiterLocked(class, w)
		b.dispatchSlotWaitersLocked(class, b.now())
		b.mu.Unlock()
		return SlotLease{}, ctx.Err()
	}
}

// ReleaseSlot releases a previously acquired concurrency slot under FenceToken CAS.
func (b *Broker) ReleaseSlot(slotID string, fenceToken uint64) error {
	if strings.TrimSpace(slotID) == "" {
		return ErrInvalidLease
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	slot, ok := b.slots[slotID]
	if !ok {
		return ErrLeaseNotFound
	}
	if fenceToken == 0 || fenceToken != slot.FenceToken {
		return ErrStaleFenceToken
	}
	b.releaseSlotLocked(slotID)
	b.dispatchSlotWaitersLocked(slot.Class, b.now())
	return nil
}

// ActiveSlotCount returns the number of currently held slots for class.
func (b *Broker) ActiveSlotCount(class SlotClass) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.slotCounts[class]
}

// RegisterBudget creates and registers a 4-tier BudgetEnforcer for runID.
// If runID already has a halted BudgetEnforcer pending human approval,
// RegisterBudget fails closed returning the existing BudgetExceededError.
func (b *Broker) RegisterBudget(
	runID string,
	budget CostBudget,
	opts ...BudgetOption,
) (*BudgetEnforcer, error) {
	trimmedRun := strings.TrimSpace(runID)
	allOpts := make([]BudgetOption, 0, len(opts)+1)
	allOpts = append(allOpts, WithBudgetClock(b.clock))
	allOpts = append(allOpts, opts...)
	enforcer, err := NewBudgetEnforcer(trimmedRun, budget, allOpts...)
	if err != nil {
		return nil, err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if existing, ok := b.budgets[trimmedRun]; ok {
		if _, checkErr := existing.Check(); checkErr != nil {
			return nil, checkErr
		}
	}
	b.budgets[trimmedRun] = enforcer
	return enforcer, nil
}

// Budget retrieves the BudgetEnforcer registered for runID.
func (b *Broker) Budget(runID string) (*BudgetEnforcer, bool) {
	trimmedRun := strings.TrimSpace(runID)
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.budgets[trimmedRun]
	return e, ok
}

// RemoveBudget unregisters the BudgetEnforcer for runID.
func (b *Broker) RemoveBudget(runID string) {
	trimmedRun := strings.TrimSpace(runID)
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.budgets, trimmedRun)
}

// CheckBudget evaluates live budget consumption for runID.
func (b *Broker) CheckBudget(runID string) (BudgetEvaluation, error) {
	e, ok := b.Budget(runID)
	if !ok {
		return BudgetEvaluation{}, ErrLeaseNotFound
	}
	return e.Check()
}

// RecordBudgetUsage applies usage delta to runID's registered BudgetEnforcer.
func (b *Broker) RecordBudgetUsage(
	runID string,
	delta UsageDelta,
) (BudgetEvaluation, error) {
	e, ok := b.Budget(runID)
	if !ok {
		return BudgetEvaluation{}, ErrLeaseNotFound
	}
	return e.RecordUsage(delta)
}

func (b *Broker) now() time.Time {
	return b.clock().UTC()
}

func (b *Broker) slotLimit(class SlotClass) int {
	switch class {
	case SlotSoftwareAgent:
		return b.limits.MaxSoftwareAgents
	case SlotHeavyTestPipeline:
		return b.limits.MaxHeavyTestPipelines
	default:
		return 0
	}
}

func (b *Broker) grantSlotLocked(
	class SlotClass,
	runID, jobID string,
	now time.Time,
) SlotLease {
	b.nextFence++
	b.nextSlotNo++
	slot := SlotLease{
		SlotID:     fmt.Sprintf("slot-%d", b.nextSlotNo),
		Class:      class,
		RunID:      strings.TrimSpace(runID),
		JobID:      strings.TrimSpace(jobID),
		FenceToken: b.nextFence,
		AcquiredAt: now,
	}
	b.slots[slot.SlotID] = slot
	b.slotCounts[class]++
	return slot
}

func (b *Broker) releaseSlotLocked(slotID string) {
	slot, ok := b.slots[slotID]
	if !ok {
		return
	}
	delete(b.slots, slotID)
	if b.slotCounts[slot.Class] > 0 {
		b.slotCounts[slot.Class]--
	}
}

func (b *Broker) dispatchSlotWaitersLocked(class SlotClass, now time.Time) {
	queue := b.slotWaiters[class]
	for len(queue) > 0 && b.slotCounts[class] < b.slotLimit(class) {
		w := queue[0]
		queue = queue[1:]
		if w.ctx.Err() != nil {
			continue
		}
		w.lease = b.grantSlotLocked(w.class, w.runID, w.jobID, now)
		w.granted = true
		close(w.ready)
	}
	if len(queue) == 0 {
		delete(b.slotWaiters, class)
	} else {
		b.slotWaiters[class] = queue
	}
}

func (b *Broker) removeSlotWaiterLocked(class SlotClass, target *slotWaiter) {
	queue := b.slotWaiters[class]
	for i, w := range queue {
		if w == target {
			queue = append(queue[:i], queue[i+1:]...)
			break
		}
	}
	if len(queue) == 0 {
		delete(b.slotWaiters, class)
	} else {
		b.slotWaiters[class] = queue
	}
}

func (b *Broker) canGrantLeaseLocked(req LeaseAcquireRequest) bool {
	if req.DegradedMode || isDegradedResourceID(req.ResourceID) {
		return b.totalBlockingLeasesLocked() == 0
	}
	if b.blockingDegradedLeasesLocked() > 0 {
		return false
	}
	return b.blockingLeaseCountLocked(req.ResourceID) < b.limits.MaxExperimentsPerPhysicalGPU
}

func (b *Broker) hasBlockingWaiterAheadLocked(
	req LeaseAcquireRequest,
	self *leaseWaiter,
) bool {
	isDeg := req.DegradedMode || isDegradedResourceID(req.ResourceID)
	for _, w := range b.waiters {
		if w == self {
			break
		}
		if w.ctx.Err() != nil {
			continue
		}
		if isDeg || w.req.DegradedMode || isDegradedResourceID(w.req.ResourceID) ||
			w.req.ResourceID == req.ResourceID {
			return true
		}
	}
	return false
}

func (b *Broker) blockingLeaseCountLocked(resourceID string) int {
	count := 0
	for _, id := range b.byResource[resourceID] {
		if lease, ok := b.leases[id]; ok && lease.State.BlocksNewAcquires() {
			count++
		}
	}
	return count
}

func (b *Broker) totalBlockingLeasesLocked() int {
	count := 0
	for _, lease := range b.leases {
		if lease.State.BlocksNewAcquires() {
			count++
		}
	}
	return count
}

func (b *Broker) blockingDegradedLeasesLocked() int {
	count := 0
	for _, lease := range b.leases {
		if lease.State.BlocksNewAcquires() &&
			(lease.DegradedMode || isDegradedResourceID(lease.ResourceID)) {
			count++
		}
	}
	return count
}

func (b *Broker) isBlockedByFrozenLocked(req LeaseAcquireRequest) bool {
	if req.DegradedMode || isDegradedResourceID(req.ResourceID) {
		for _, lease := range b.leases {
			if lease.State == LeaseStateFrozen {
				return true
			}
		}
		return false
	}
	for _, lease := range b.leases {
		if lease.State != LeaseStateFrozen {
			continue
		}
		if lease.ResourceID == req.ResourceID ||
			lease.DegradedMode || isDegradedResourceID(lease.ResourceID) {
			return true
		}
	}
	return false
}

func (b *Broker) reapAllActiveLocked(now time.Time) int {
	reaped := 0
	for id, lease := range b.leases {
		// Frozen leases MUST NEVER expire automatically.
		if lease.State == LeaseStateActive && !now.Before(lease.ExpiresAt) {
			lease.State = LeaseStateExpired
			b.leases[id] = lease
			reaped++
		}
	}
	return reaped
}

func (b *Broker) grantLeaseLocked(req LeaseAcquireRequest, now time.Time) GPULease {
	b.nextFence++
	b.nextLeaseNo++
	lease := GPULease{
		LeaseID:          fmt.Sprintf("lease-%d", b.nextLeaseNo),
		ResourceID:       req.ResourceID,
		RunID:            strings.TrimSpace(req.RunID),
		JobID:            strings.TrimSpace(req.JobID),
		HolderDomain:     req.HolderDomain,
		FenceToken:       b.nextFence,
		HolderPID:        req.HolderPID,
		ProcessStartTime: req.ProcessStartTime,
		DegradedMode:     req.DegradedMode || isDegradedResourceID(req.ResourceID),
		State:            LeaseStateActive,
		AcquiredAt:       now,
		RenewedAt:        now,
		ExpiresAt:        now.Add(req.TTL),
	}
	b.leases[lease.LeaseID] = lease
	b.byResource[lease.ResourceID] = append(b.byResource[lease.ResourceID], lease.LeaseID)
	return lease
}

func (b *Broker) dispatchWaitersLocked(now time.Time) {
	kept := make([]*leaseWaiter, 0, len(b.waiters))
	blockedResources := make(map[string]struct{})
	blockedDegraded := false

	for _, w := range b.waiters {
		if w.ctx.Err() != nil {
			continue
		}
		isDeg := w.req.DegradedMode || isDegradedResourceID(w.req.ResourceID)
		_, resBlocked := blockedResources[w.req.ResourceID]
		if !blockedDegraded && !resBlocked && (!isDeg || len(blockedResources) == 0) &&
			b.canGrantLeaseLocked(w.req) {
			w.lease = b.grantLeaseLocked(w.req, now)
			w.granted = true
			close(w.ready)
			continue
		}
		kept = append(kept, w)
		if isDeg {
			blockedDegraded = true
		} else {
			blockedResources[w.req.ResourceID] = struct{}{}
		}
	}
	b.waiters = kept
}

func (b *Broker) cancelWaiter(
	w *leaseWaiter,
	ctxErr error,
) (GPULease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if w.granted {
		// Race: lease was granted right as ctx cancelled. Release immediately so
		// the next waiter is not starved.
		if lease, ok := b.leases[w.lease.LeaseID]; ok && lease.State == LeaseStateActive {
			lease.State = LeaseStateReleased
			b.leases[lease.LeaseID] = lease
		}
		now := b.now()
		b.reapAllActiveLocked(now)
		b.dispatchWaitersLocked(now)
		return GPULease{}, ctxErr
	}

	b.removeWaiterLocked(w)
	now := b.now()
	b.reapAllActiveLocked(now)
	b.dispatchWaitersLocked(now)
	if b.isBlockedByFrozenLocked(w.req) {
		return GPULease{}, fmt.Errorf("%w: %w", ErrLeaseFrozen, ctxErr)
	}
	return GPULease{}, ctxErr
}

func (b *Broker) removeWaiterLocked(target *leaseWaiter) {
	for i, w := range b.waiters {
		if w == target {
			b.waiters = append(b.waiters[:i], b.waiters[i+1:]...)
			break
		}
	}
}

func (b *Broker) nextActiveExpiryDelay(req LeaseAcquireRequest) (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()
	isDeg := req.DegradedMode || isDegradedResourceID(req.ResourceID)
	var earliest time.Time
	found := false
	for _, lease := range b.leases {
		if lease.State != LeaseStateActive {
			continue
		}
		if !isDeg && lease.ResourceID != req.ResourceID &&
			!lease.DegradedMode && !isDegradedResourceID(lease.ResourceID) {
			continue
		}
		if !found || lease.ExpiresAt.Before(earliest) {
			earliest = lease.ExpiresAt
			found = true
		}
	}
	if !found {
		return 0, false
	}
	return earliest.Sub(now), true
}

func isDegradedResourceID(resourceID string) bool {
	lower := strings.ToLower(strings.TrimSpace(resourceID))
	return strings.HasPrefix(lower, "gpu:host:") && strings.HasSuffix(lower, ":shared-slot-0")
}

func canonicalizeResourceID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if isDegradedResourceID(s) {
		return strings.ToLower(s)
	}
	if strings.HasPrefix(strings.ToLower(s), NVMLResourcePrefix) {
		rest := s[len(NVMLResourcePrefix):]
		if norm, ok := NormalizeNVMLUUID(rest); ok {
			return NVMLResourcePrefix + strings.ToLower(norm)
		}
	}
	if norm, ok := NormalizeNVMLUUID(s); ok {
		return NVMLResourcePrefix + strings.ToLower(norm)
	}
	return s
}

func cloneLease(l GPULease) GPULease {
	if l.FrozenAt != nil {
		t := *l.FrozenAt
		l.FrozenAt = &t
	}
	return l
}

func stopTimer(t *time.Timer) {
	if t == nil {
		return
	}
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

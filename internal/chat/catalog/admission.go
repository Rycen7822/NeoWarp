package catalog

import (
	"context"
	"sync"
	"time"
)

type accountSlotPool struct {
	sem  chan struct{}
	refs int
}

// Admission enforces 2 per-account slots acquired before 2 global startup slots,
// automatically yielding the global startup slot after YieldAfter so a stalled
// account never blocks probes for other accounts.
type Admission struct {
	accountCap int
	yieldAfter time.Duration
	startup    chan struct{}

	mu       sync.Mutex
	accounts map[string]*accountSlotPool
}

// AdmissionOptions configures an Admission controller.
type AdmissionOptions struct {
	AccountSlots int
	GlobalSlots  int
	YieldAfter   time.Duration
}

// NewAdmission creates an Admission controller with safe defaults.
func NewAdmission(opts AdmissionOptions) *Admission {
	acc := opts.AccountSlots
	if acc <= 0 {
		acc = AccountAdmissionSlots
	}
	glob := opts.GlobalSlots
	if glob <= 0 {
		glob = GlobalStartupSlots
	}
	yieldAfter := opts.YieldAfter
	if yieldAfter <= 0 {
		yieldAfter = DefaultStartupYieldAfter
	}
	return &Admission{
		accountCap: acc,
		yieldAfter: yieldAfter,
		startup:    make(chan struct{}, glob),
		accounts:   make(map[string]*accountSlotPool),
	}
}

// Acquire reserves a per-account slot first and then a global startup slot.
// The global startup slot is automatically released after YieldAfter or ctx
// cancellation; the returned release func releases both slots idempotently.
func (a *Admission) Acquire(ctx context.Context, accountKey string) (func(), error) {
	pool := a.retainAccount(accountKey)
	select {
	case pool.sem <- struct{}{}:
	case <-ctx.Done():
		a.releaseAccountRef(accountKey, pool)
		return nil, ctx.Err()
	}

	select {
	case a.startup <- struct{}{}:
	case <-ctx.Done():
		<-pool.sem
		a.releaseAccountRef(accountKey, pool)
		return nil, ctx.Err()
	}

	var yieldOnce sync.Once
	yieldStartup := func() {
		yieldOnce.Do(func() {
			<-a.startup
		})
	}
	timer := time.AfterFunc(a.yieldAfter, yieldStartup)
	stopWatch := context.AfterFunc(ctx, yieldStartup)

	var releaseOnce sync.Once
	return func() {
		releaseOnce.Do(func() {
			timer.Stop()
			stopWatch()
			yieldStartup()
			<-pool.sem
			a.releaseAccountRef(accountKey, pool)
		})
	}, nil
}

func (a *Admission) retainAccount(key string) *accountSlotPool {
	a.mu.Lock()
	defer a.mu.Unlock()
	pool, ok := a.accounts[key]
	if !ok {
		pool = &accountSlotPool{sem: make(chan struct{}, a.accountCap)}
		a.accounts[key] = pool
	}
	pool.refs++
	return pool
}

func (a *Admission) releaseAccountRef(key string, pool *accountSlotPool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	pool.refs--
	if pool.refs <= 0 {
		if cur, ok := a.accounts[key]; ok && cur == pool {
			delete(a.accounts, key)
		}
	}
}

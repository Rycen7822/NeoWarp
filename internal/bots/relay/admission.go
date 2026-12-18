package relay

import (
	"container/list"
	"context"
	"strings"
	"sync"
)

// AdmissionPool identifies one of the four independent concurrency pools in BotToolRelay.
type AdmissionPool string

const (
	PoolStream        AdmissionPool = "stream"
	PoolCall          AdmissionPool = "call"
	PoolCleanup       AdmissionPool = "cleanup"
	PoolProcessStream AdmissionPool = "process-stream"
)

// PoolLimits defines per-bot and host-wide concurrency limits for one AdmissionPool.
type PoolLimits struct {
	PerBot  int
	PerHost int
}

// DefaultPoolLimits returns the default 4-pool concurrency caps:
// stream 16/256, call 64/512, cleanup 8/64, process-stream 128/1024.
func DefaultPoolLimits() map[AdmissionPool]PoolLimits {
	return map[AdmissionPool]PoolLimits{
		PoolStream:        {PerBot: 16, PerHost: 256},
		PoolCall:          {PerBot: 64, PerHost: 512},
		PoolCleanup:       {PerBot: 8, PerHost: 64},
		PoolProcessStream: {PerBot: 128, PerHost: 1024},
	}
}

// RelayCall tracks one admitted in-flight relay request so revocation or
// credential teardown can cancel its context immediately.
type RelayCall struct {
	BotID         string
	Scope         RelayScope
	CredentialKey string
	Pool          AdmissionPool
	Ctx           context.Context
	Cancel        context.CancelCauseFunc
}

// RelayAdmission enforces independent per-bot and host-wide concurrency caps
// across stream, call, cleanup, and process-stream pools.
type RelayAdmission struct {
	mu      sync.Mutex
	limits  map[AdmissionPool]PoolLimits
	perBot  map[string]int
	perHost map[AdmissionPool]int
	open    map[*RelayCall]struct{}
}

// NewRelayAdmission constructs a RelayAdmission with optional custom limits.
func NewRelayAdmission(custom map[AdmissionPool]PoolLimits) *RelayAdmission {
	limits := DefaultPoolLimits()
	for k, v := range custom {
		limits[k] = v
	}
	return &RelayAdmission{
		limits:  limits,
		perBot:  make(map[string]int),
		perHost: make(map[AdmissionPool]int),
		open:    make(map[*RelayCall]struct{}),
	}
}

func poolForRequest(method string, isProcess bool) AdmissionPool {
	switch method {
	case "GET":
		if isProcess {
			return PoolProcessStream
		}
		return PoolStream
	case "DELETE":
		return PoolCleanup
	default:
		return PoolCall
	}
}

// Admit acquires a slot in the request's pool, returning nil when either the
// per-bot cap (if perBotLimit is true) or host-wide cap is exhausted.
func (a *RelayAdmission) Admit(
	parent context.Context,
	botID string,
	scope RelayScope,
	method string,
	credKey string,
	perBotLimit bool,
	isProcess bool,
) *RelayCall {
	pool := poolForRequest(method, isProcess)
	botKey := string(pool) + "\x00" + botID

	a.mu.Lock()
	defer a.mu.Unlock()
	lim := a.limits[pool]
	if (perBotLimit && a.perBot[botKey] >= lim.PerBot) || a.perHost[pool] >= lim.PerHost {
		return nil
	}
	a.perBot[botKey]++
	a.perHost[pool]++
	ctx, cancel := context.WithCancelCause(parent)
	call := &RelayCall{
		BotID:         botID,
		Scope:         scope,
		CredentialKey: credKey,
		Pool:          pool,
		Ctx:           ctx,
		Cancel:        cancel,
	}
	a.open[call] = struct{}{}
	return call
}

// Release frees the slot held by call and releases its child context resources.
func (a *RelayAdmission) Release(call *RelayCall) {
	if call == nil {
		return
	}
	call.Cancel(nil)
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.open[call]; !ok {
		return
	}
	delete(a.open, call)
	botKey := string(call.Pool) + "\x00" + call.BotID
	if left := a.perBot[botKey] - 1; left > 0 {
		a.perBot[botKey] = left
	} else {
		delete(a.perBot, botKey)
	}
	if left := a.perHost[call.Pool] - 1; left > 0 {
		a.perHost[call.Pool] = left
	} else {
		delete(a.perHost, call.Pool)
	}
}

// AbortWhere immediately cancels every open call matched by pred with cause.
func (a *RelayAdmission) AbortWhere(pred func(*RelayCall) bool, cause error) {
	a.mu.Lock()
	var victims []*RelayCall
	for call := range a.open {
		if pred(call) {
			victims = append(victims, call)
		}
	}
	a.mu.Unlock()
	for _, call := range victims {
		call.Cancel(cause)
	}
}

// ActiveCount returns the number of currently admitted calls in pool.
func (a *RelayAdmission) ActiveCount(pool AdmissionPool) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.perHost[pool]
}

type lruEntry struct {
	key string
	val string
}

type boundedLRU struct {
	mu    sync.Mutex
	cap   int
	order *list.List
	items map[string]*list.Element
}

func newBoundedLRU(capacity int) *boundedLRU {
	if capacity <= 0 {
		capacity = 1000
	}
	return &boundedLRU{
		cap:   capacity,
		order: list.New(),
		items: make(map[string]*list.Element),
	}
}

func (c *boundedLRU) Get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return "", false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lruEntry).val, true
}

func (c *boundedLRU) Peek(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return "", false
	}
	return el.Value.(*lruEntry).val, true
}

func (c *boundedLRU) Set(key, val string) {
	c.SetIf(key, val, nil)
}

func (c *boundedLRU) SetIf(key, val string, cond func() bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cond != nil && !cond() {
		return false
	}
	if el, ok := c.items[key]; ok {
		el.Value.(*lruEntry).val = val
		c.order.MoveToFront(el)
		return true
	}
	el := c.order.PushFront(&lruEntry{key: key, val: val})
	c.items[key] = el
	for c.order.Len() > c.cap {
		tail := c.order.Back()
		if tail == nil {
			break
		}
		c.order.Remove(tail)
		delete(c.items, tail.Value.(*lruEntry).key)
	}
	return true
}

func (c *boundedLRU) Delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.order.Remove(el)
		delete(c.items, key)
	}
}

func (c *boundedLRU) MarkPrefix(prefix, val string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, el := range c.items {
		if strings.HasPrefix(k, prefix) {
			el.Value.(*lruEntry).val = val
		}
	}
}

func (c *boundedLRU) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order.Init()
	clear(c.items)
}

func (c *boundedLRU) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

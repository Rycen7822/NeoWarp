package kit

import (
	"slices"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/ui"
)

type uiContextSlot struct {
	ctx *ui.Context
}

func isLiveContext(c *ui.Context) bool {
	return c != nil && *c != (ui.Context{})
}

// ContextBinder tracks a single mounted MyGo *ui.Context with an independent
// per-mount slot pointer so stale cleanup callbacks cannot clear a newer mount
// reusing the same *ui.Context via CompareAndSwap.
type ContextBinder struct {
	slot atomic.Pointer[uiContextSlot]
}

// Bind installs an independent per-mount slot for c and returns an idempotent
// cleanup callback that clears only this mount via CompareAndSwap.
func (b *ContextBinder) Bind(c *ui.Context) func() {
	if b == nil {
		return func() {}
	}
	slot := &uiContextSlot{ctx: c}
	b.slot.Store(slot)
	return func() {
		b.slot.CompareAndSwap(slot, nil)
	}
}

// Live returns the currently bound *ui.Context if non-nil and non-zero.
func (b *ContextBinder) Live() *ui.Context {
	if b == nil {
		return nil
	}
	slot := b.slot.Load()
	if slot == nil || !isLiveContext(slot.ctx) {
		return nil
	}
	return slot.ctx
}

// Post dispatches fn onto the live mounted *ui.Context when present.
func (b *ContextBinder) Post(fn func()) bool {
	if fn == nil {
		return false
	}
	ctx := b.Live()
	if ctx == nil {
		return false
	}
	ctx.Post(fn)
	return true
}

// Mounted reports whether a non-nil mount context binding is currently attached.
func (b *ContextBinder) Mounted() bool {
	if b == nil {
		return false
	}
	slot := b.slot.Load()
	return slot != nil && slot.ctx != nil
}

// MultiContextBinder tracks multiple concurrently mounted MyGo *ui.Context
// slots (for example sidebar, wizard, and settings views sharing one module).
type MultiContextBinder struct {
	mu      sync.Mutex
	mounted atomic.Bool
	slots   []*uiContextSlot
}

// Bind installs an independent per-mount slot for c and returns an idempotent
// cleanup callback that removes only this mount slot.
func (b *MultiContextBinder) Bind(c *ui.Context) func() {
	if b == nil || c == nil {
		return func() {}
	}
	slot := &uiContextSlot{ctx: c}
	b.mu.Lock()
	b.slots = append(b.slots, slot)
	b.mounted.Store(true)
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			if idx := slices.Index(b.slots, slot); idx >= 0 {
				b.slots = slices.Delete(b.slots, idx, idx+1)
			}
			b.mounted.Store(len(b.slots) > 0)
			b.mu.Unlock()
		})
	}
}

// Live returns the most recently bound non-nil, non-zero *ui.Context.
func (b *MultiContextBinder) Live() *ui.Context {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := len(b.slots) - 1; i >= 0; i-- {
		if slot := b.slots[i]; slot != nil && isLiveContext(slot.ctx) {
			return slot.ctx
		}
	}
	return nil
}

// Post dispatches fn onto the most recently bound live *ui.Context when present.
func (b *MultiContextBinder) Post(fn func()) bool {
	if fn == nil {
		return false
	}
	ctx := b.Live()
	if ctx == nil {
		return false
	}
	ctx.Post(fn)
	return true
}

// Mounted reports whether any mount context binding is currently attached.
func (b *MultiContextBinder) Mounted() bool {
	return b != nil && b.mounted.Load()
}

// Clear drops all tracked mount context bindings immediately.
func (b *MultiContextBinder) Clear() {
	if b == nil {
		return
	}
	b.mu.Lock()
	clear(b.slots)
	b.slots = nil
	b.mounted.Store(false)
	b.mu.Unlock()
}

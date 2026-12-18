package jsonlrpc

import (
	"context"
	"sync"
)

// PendingTable tracks in-flight request/response correlations keyed by ID.
type PendingTable[T any] struct {
	mu      sync.Mutex
	entries map[string]chan T
}

// NewPendingTable creates an empty PendingTable.
func NewPendingTable[T any]() *PendingTable[T] {
	return &PendingTable[T]{entries: make(map[string]chan T)}
}

// Await registers id, invokes send, and waits for Resolve, ctx cancellation, or peer close.
func (t *PendingTable[T]) Await(ctx context.Context, peer *Peer, id string, send func() error) (T, error) {
	var zero T
	ch := make(chan T, 1)

	t.mu.Lock()
	t.entries[id] = ch
	t.mu.Unlock()

	if err := send(); err != nil {
		t.remove(id)
		return zero, err
	}

	select {
	case val, ok := <-ch:
		if !ok {
			return zero, ErrPeerClosed
		}
		return val, nil
	case <-ctx.Done():
		t.remove(id)
		return zero, ctx.Err()
	case <-peer.Done():
		select {
		case val, ok := <-ch:
			if ok {
				return val, nil
			}
		default:
		}
		return zero, ErrPeerClosed
	}
}

// Resolve delivers val to the caller awaiting id, if still pending.
func (t *PendingTable[T]) Resolve(id string, val T) {
	t.mu.Lock()
	ch := t.entries[id]
	delete(t.entries, id)
	t.mu.Unlock()
	if ch != nil {
		ch <- val
	}
}

// CloseAll closes and removes all pending channels so waiting callers unblock.
func (t *PendingTable[T]) CloseAll() {
	t.mu.Lock()
	for k, ch := range t.entries {
		close(ch)
		delete(t.entries, k)
	}
	t.mu.Unlock()
}

func (t *PendingTable[T]) remove(id string) {
	t.mu.Lock()
	delete(t.entries, id)
	t.mu.Unlock()
}

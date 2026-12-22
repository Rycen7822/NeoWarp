package controlspec

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultReceiptCapacity bounds in-memory idempotency receipt retention.
	DefaultReceiptCapacity = 1024
	// DefaultReceiptTTL is the default retention window for completed receipts.
	DefaultReceiptTTL = 15 * time.Minute
)

var (
	// ErrReceiptConflict indicates a reused client_mutation_id had a different argument fingerprint.
	ErrReceiptConflict = errors.New("controlspec: idempotency key reused with conflicting arguments")
	// ErrReceiptInProgress indicates an identical mutation key is currently executing.
	ErrReceiptInProgress = errors.New("controlspec: idempotent mutation already in progress")
	// ErrReceiptNotFound indicates no matching receipt was recorded.
	ErrReceiptNotFound = errors.New("controlspec: receipt not found")
	// ErrReceiptAlreadyCompleted indicates Complete was called on an already-completed receipt.
	ErrReceiptAlreadyCompleted = errors.New("controlspec: receipt already completed")
	// ErrReceiptCapacityExhausted indicates all receipt slots are occupied by in-flight mutations.
	ErrReceiptCapacityExhausted = errors.New("controlspec: in-flight receipt capacity exhausted")
)

// ReceiptState tracks the lifecycle of an idempotency receipt.
type ReceiptState string

const (
	// ReceiptPending indicates a mutation is currently executing.
	ReceiptPending ReceiptState = "pending"
	// ReceiptCompleted indicates a mutation finished and its result is cached.
	ReceiptCompleted ReceiptState = "completed"
)

// ReceiptKey uniquely identifies a caller's idempotent operation attempt.
type ReceiptKey struct {
	CallerKey        string `json:"caller_key"`
	OpName           string `json:"op_name"`
	ClientMutationID string `json:"client_mutation_id"`
}

// ReceiptRecord stores the fingerprint and cached outcome for a ReceiptKey.
type ReceiptRecord struct {
	Key         ReceiptKey      `json:"key"`
	Fingerprint string          `json:"fingerprint"`
	State       ReceiptState    `json:"state"`
	Result      json.RawMessage `json:"result,omitempty"`
	IsError     bool            `json:"is_error,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// ReceiptStore caches idempotent mutation outcomes keyed by
// (callerKey, opName, clientMutationID) with fingerprint conflict detection.
type ReceiptStore interface {
	Acquire(ctx context.Context, key ReceiptKey, fingerprint string) (existing *ReceiptRecord, acquired bool, err error)
	Complete(ctx context.Context, key ReceiptKey, fingerprint string, result json.RawMessage, isError bool) error
	Abort(ctx context.Context, key ReceiptKey) error
	Lookup(ctx context.Context, key ReceiptKey) (ReceiptRecord, bool, error)
}

// ComputeFingerprint returns a deterministic SHA-256 hex fingerprint for an
// operation name and its semantic arguments (excluding volatile retry metadata).
func ComputeFingerprint(opName string, args any) (string, error) {
	cleaned := stripVolatileArgKeys(args)
	payload := struct {
		Op   string `json:"op"`
		Args any    `json:"args,omitempty"`
	}{
		Op:   strings.TrimSpace(opName),
		Args: cleaned,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("controlspec: marshal fingerprint payload: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func stripVolatileArgKeys(args any) any {
	m, ok := args.(map[string]any)
	if !ok || len(m) == 0 {
		return args
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k == "client_mutation_id" || k == "replay_only" || k == "approval_id" {
			continue
		}
		out[k] = v
	}
	return out
}

type memoryReceiptNode struct {
	key    ReceiptKey
	record ReceiptRecord
}

// MemoryReceiptStore is a bounded, TTL-aware in-memory ReceiptStore.
type MemoryReceiptStore struct {
	mu       sync.Mutex
	capacity int
	ttl      time.Duration
	nowFn    func() time.Time
	items    map[ReceiptKey]*list.Element
	order    *list.List
}

// NewMemoryReceiptStore creates a bounded in-memory ReceiptStore.
// Non-positive capacity or ttl falls back to DefaultReceiptCapacity and DefaultReceiptTTL.
func NewMemoryReceiptStore(capacity int, ttl time.Duration) *MemoryReceiptStore {
	if capacity <= 0 {
		capacity = DefaultReceiptCapacity
	}
	if ttl <= 0 {
		ttl = DefaultReceiptTTL
	}
	return &MemoryReceiptStore{
		capacity: capacity,
		ttl:      ttl,
		nowFn:    func() time.Time { return time.Now().UTC() },
		items:    make(map[ReceiptKey]*list.Element),
		order:    list.New(),
	}
}

// SetClock overrides the time source for deterministic testing.
func (s *MemoryReceiptStore) SetClock(nowFn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if nowFn == nil {
		s.nowFn = func() time.Time { return time.Now().UTC() }
		return
	}
	s.nowFn = nowFn
}

// Acquire claims execution rights for key or returns a completed replay record.
// Reusing key with a different fingerprint returns ErrReceiptConflict.
func (s *MemoryReceiptStore) Acquire(
	ctx context.Context,
	key ReceiptKey,
	fingerprint string,
) (*ReceiptRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	norm := normalizeReceiptKey(key)
	if norm.ClientMutationID == "" {
		return nil, true, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.nowFn().UTC()
	s.evictExpiredLocked(now)

	if el, exists := s.items[norm]; exists {
		node := el.Value.(*memoryReceiptNode)
		if node.record.Fingerprint != fingerprint {
			return nil, false, fmt.Errorf(
				"%w: op=%s mutation=%s",
				ErrReceiptConflict, norm.OpName, norm.ClientMutationID,
			)
		}
		if node.record.State == ReceiptPending {
			return nil, false, fmt.Errorf(
				"%w: op=%s mutation=%s",
				ErrReceiptInProgress, norm.OpName, norm.ClientMutationID,
			)
		}
		s.order.MoveToBack(el)
		cp := cloneReceiptRecord(node.record)
		return &cp, false, nil
	}

	if !s.evictCapacityLocked() {
		return nil, false, ErrReceiptCapacityExhausted
	}
	node := &memoryReceiptNode{
		key: norm,
		record: ReceiptRecord{
			Key:         norm,
			Fingerprint: fingerprint,
			State:       ReceiptPending,
			CreatedAt:   now,
			UpdatedAt:   now,
		},
	}
	el := s.order.PushBack(node)
	s.items[norm] = el
	return nil, true, nil
}

// Complete transitions a pending receipt to completed and caches its result.
func (s *MemoryReceiptStore) Complete(
	ctx context.Context,
	key ReceiptKey,
	fingerprint string,
	result json.RawMessage,
	isError bool,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	norm := normalizeReceiptKey(key)
	if norm.ClientMutationID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.nowFn().UTC()
	el, exists := s.items[norm]
	if !exists {
		return ErrReceiptNotFound
	}
	node := el.Value.(*memoryReceiptNode)
	if node.record.Fingerprint != fingerprint {
		return ErrReceiptConflict
	}
	if node.record.State != ReceiptPending {
		return ErrReceiptAlreadyCompleted
	}
	node.record.State = ReceiptCompleted
	node.record.Result = append(json.RawMessage(nil), result...)
	node.record.IsError = isError
	node.record.UpdatedAt = now
	s.order.MoveToBack(el)
	return nil
}

// Abort removes an in-progress receipt so a transient failure can be retried.
func (s *MemoryReceiptStore) Abort(ctx context.Context, key ReceiptKey) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	norm := normalizeReceiptKey(key)
	if norm.ClientMutationID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if el, exists := s.items[norm]; exists {
		node := el.Value.(*memoryReceiptNode)
		if node.record.State == ReceiptPending {
			s.order.Remove(el)
			delete(s.items, norm)
		}
	}
	return nil
}

// Lookup returns a copy of an unexpired receipt record if present.
func (s *MemoryReceiptStore) Lookup(ctx context.Context, key ReceiptKey) (ReceiptRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return ReceiptRecord{}, false, err
	}
	norm := normalizeReceiptKey(key)
	if norm.ClientMutationID == "" {
		return ReceiptRecord{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.evictExpiredLocked(s.nowFn().UTC())
	el, exists := s.items[norm]
	if !exists {
		return ReceiptRecord{}, false, nil
	}
	node := el.Value.(*memoryReceiptNode)
	return cloneReceiptRecord(node.record), true, nil
}

func (s *MemoryReceiptStore) evictExpiredLocked(now time.Time) {
	for el := s.order.Front(); el != nil; {
		next := el.Next()
		node := el.Value.(*memoryReceiptNode)
		if node.record.State == ReceiptCompleted && now.Sub(node.record.UpdatedAt) >= s.ttl {
			s.order.Remove(el)
			delete(s.items, node.key)
		}
		el = next
	}
}

func (s *MemoryReceiptStore) evictCapacityLocked() bool {
	for s.order.Len() >= s.capacity {
		victim := s.findEvictionVictimLocked()
		if victim == nil {
			return false
		}
		node := victim.Value.(*memoryReceiptNode)
		s.order.Remove(victim)
		delete(s.items, node.key)
	}
	return true
}

func (s *MemoryReceiptStore) findEvictionVictimLocked() *list.Element {
	for el := s.order.Front(); el != nil; el = el.Next() {
		if el.Value.(*memoryReceiptNode).record.State == ReceiptCompleted {
			return el
		}
	}
	return nil
}

func normalizeReceiptKey(key ReceiptKey) ReceiptKey {
	caller := strings.TrimSpace(key.CallerKey)
	if caller == "" {
		caller = "local"
	}
	return ReceiptKey{
		CallerKey:        caller,
		OpName:           strings.TrimSpace(key.OpName),
		ClientMutationID: strings.TrimSpace(key.ClientMutationID),
	}
}

func cloneReceiptRecord(rec ReceiptRecord) ReceiptRecord {
	cp := rec
	if rec.Result != nil {
		cp.Result = append(json.RawMessage(nil), rec.Result...)
	}
	return cp
}

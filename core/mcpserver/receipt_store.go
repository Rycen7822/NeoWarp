package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

// FileTokenStore persists SHA-256 MCP token records atomically in a 0600 JSON file.
type FileTokenStore struct {
	path string
	mu   sync.Mutex
}

// NewFileTokenStore returns a FileTokenStore backed by path.
func NewFileTokenStore(path string) *FileTokenStore {
	return &FileTokenStore{path: strings.TrimSpace(path)}
}

type persistedTokenFile struct {
	Version int                    `json:"version"`
	Tokens  []PersistedTokenRecord `json:"tokens"`
}

func (s *FileTokenStore) Load() ([]PersistedTokenRecord, error) {
	if s == nil || s.path == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc persistedTokenFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc.Tokens, nil
}

func (s *FileTokenStore) Save(records []PersistedTokenRecord) error {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := persistedTokenFile{Version: 1, Tokens: records}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeAtomicFile0600(s.path, raw)
}

// FileReceiptStore implements controlspec.ReceiptStore with durable JSON persistence
// for completed idempotent mutation outcomes across process restarts.
type FileReceiptStore struct {
	path     string
	capacity int
	ttl      time.Duration
	nowFn    func() time.Time

	mu    sync.Mutex
	items map[controlspec.ReceiptKey]controlspec.ReceiptRecord
}

var _ controlspec.ReceiptStore = (*FileReceiptStore)(nil)

// NewFileReceiptStore loads completed unexpired receipts from path and persists completions atomically.
func NewFileReceiptStore(path string, capacity int, ttl time.Duration) *FileReceiptStore {
	if capacity <= 0 {
		capacity = controlspec.DefaultReceiptCapacity
	}
	if ttl <= 0 {
		ttl = controlspec.DefaultReceiptTTL
	}
	s := &FileReceiptStore{
		path:     strings.TrimSpace(path),
		capacity: capacity,
		ttl:      ttl,
		nowFn:    func() time.Time { return time.Now().UTC() },
		items:    make(map[controlspec.ReceiptKey]controlspec.ReceiptRecord),
	}
	s.loadFromDisk()
	return s
}

func (s *FileReceiptStore) SetClock(nowFn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if nowFn == nil {
		s.nowFn = func() time.Time { return time.Now().UTC() }
		return
	}
	s.nowFn = nowFn
}

func (s *FileReceiptStore) Acquire(
	ctx context.Context,
	key controlspec.ReceiptKey,
	fingerprint string,
) (*controlspec.ReceiptRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	norm := normalizeKey(key)
	if norm.ClientMutationID == "" {
		return nil, true, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowFn().UTC()
	s.evictExpiredLocked(now)

	if rec, ok := s.items[norm]; ok {
		if rec.Fingerprint != fingerprint {
			return nil, false, fmt.Errorf(
				"%w: op=%s mutation=%s",
				controlspec.ErrReceiptConflict, norm.OpName, norm.ClientMutationID,
			)
		}
		if rec.State == controlspec.ReceiptPending {
			return nil, false, fmt.Errorf(
				"%w: op=%s mutation=%s",
				controlspec.ErrReceiptInProgress, norm.OpName, norm.ClientMutationID,
			)
		}
		cp := cloneReceipt(rec)
		return &cp, false, nil
	}
	if !s.evictCapacityLocked() {
		return nil, false, controlspec.ErrReceiptCapacityExhausted
	}
	s.items[norm] = controlspec.ReceiptRecord{
		Key:         norm,
		Fingerprint: fingerprint,
		State:       controlspec.ReceiptPending,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	return nil, true, nil
}

func (s *FileReceiptStore) Complete(
	ctx context.Context,
	key controlspec.ReceiptKey,
	fingerprint string,
	result json.RawMessage,
	isError bool,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	norm := normalizeKey(key)
	if norm.ClientMutationID == "" {
		return nil
	}
	s.mu.Lock()
	rec, ok := s.items[norm]
	if !ok {
		s.mu.Unlock()
		return controlspec.ErrReceiptNotFound
	}
	if rec.Fingerprint != fingerprint {
		s.mu.Unlock()
		return controlspec.ErrReceiptConflict
	}
	if rec.State != controlspec.ReceiptPending {
		s.mu.Unlock()
		return controlspec.ErrReceiptAlreadyCompleted
	}
	rec.State = controlspec.ReceiptCompleted
	rec.Result = append(json.RawMessage(nil), result...)
	rec.IsError = isError
	rec.UpdatedAt = s.nowFn().UTC()
	s.items[norm] = rec
	snap := s.completedSnapshotLocked()
	s.mu.Unlock()
	return s.persistSnapshot(snap)
}

func (s *FileReceiptStore) Abort(ctx context.Context, key controlspec.ReceiptKey) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	norm := normalizeKey(key)
	if norm.ClientMutationID == "" {
		return nil
	}
	s.mu.Lock()
	if rec, ok := s.items[norm]; ok && rec.State == controlspec.ReceiptPending {
		delete(s.items, norm)
	}
	s.mu.Unlock()
	return nil
}

func (s *FileReceiptStore) Lookup(ctx context.Context, key controlspec.ReceiptKey) (controlspec.ReceiptRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return controlspec.ReceiptRecord{}, false, err
	}
	norm := normalizeKey(key)
	if norm.ClientMutationID == "" {
		return controlspec.ReceiptRecord{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictExpiredLocked(s.nowFn().UTC())
	rec, ok := s.items[norm]
	if !ok {
		return controlspec.ReceiptRecord{}, false, nil
	}
	return cloneReceipt(rec), true, nil
}

type persistedReceiptsFile struct {
	Version  int                         `json:"version"`
	Receipts []controlspec.ReceiptRecord `json:"receipts"`
}

func (s *FileReceiptStore) loadFromDisk() {
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var doc persistedReceiptsFile
	if json.Unmarshal(raw, &doc) != nil {
		return
	}
	now := s.nowFn().UTC()
	for _, rec := range doc.Receipts {
		if rec.State != controlspec.ReceiptCompleted || now.Sub(rec.UpdatedAt) >= s.ttl {
			continue
		}
		norm := normalizeKey(rec.Key)
		if norm.ClientMutationID == "" {
			continue
		}
		rec.Key = norm
		s.items[norm] = cloneReceipt(rec)
	}
}

func (s *FileReceiptStore) completedSnapshotLocked() []controlspec.ReceiptRecord {
	out := make([]controlspec.ReceiptRecord, 0, len(s.items))
	for _, rec := range s.items {
		if rec.State == controlspec.ReceiptCompleted {
			out = append(out, cloneReceipt(rec))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.Before(out[j].UpdatedAt)
	})
	return out
}

func (s *FileReceiptStore) persistSnapshot(recs []controlspec.ReceiptRecord) error {
	if s.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(persistedReceiptsFile{Version: 1, Receipts: recs}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeAtomicFile0600(s.path, raw)
}

func (s *FileReceiptStore) evictExpiredLocked(now time.Time) {
	for k, rec := range s.items {
		if rec.State == controlspec.ReceiptCompleted && now.Sub(rec.UpdatedAt) >= s.ttl {
			delete(s.items, k)
		}
	}
}

func (s *FileReceiptStore) evictCapacityLocked() bool {
	for len(s.items) >= s.capacity {
		var victim controlspec.ReceiptKey
		var oldest time.Time
		found := false
		for k, rec := range s.items {
			if rec.State != controlspec.ReceiptCompleted {
				continue
			}
			if !found || rec.UpdatedAt.Before(oldest) {
				victim = k
				oldest = rec.UpdatedAt
				found = true
			}
		}
		if !found {
			return false
		}
		delete(s.items, victim)
	}
	return true
}

func normalizeKey(key controlspec.ReceiptKey) controlspec.ReceiptKey {
	caller := strings.TrimSpace(key.CallerKey)
	if caller == "" {
		caller = "local"
	}
	return controlspec.ReceiptKey{
		CallerKey:        caller,
		OpName:           strings.TrimSpace(key.OpName),
		ClientMutationID: strings.TrimSpace(key.ClientMutationID),
	}
}

func cloneReceipt(rec controlspec.ReceiptRecord) controlspec.ReceiptRecord {
	cp := rec
	if rec.Result != nil {
		cp.Result = append(json.RawMessage(nil), rec.Result...)
	}
	return cp
}

func writeAtomicFile0600(target string, data []byte) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock := pathguard.LockPath(target)
	defer unlock()
	tmp, err := os.CreateTemp(dir, ".mcp-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := pathguard.RenameAtomic(tmpPath, target); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(target, 0o600)
	}
	ok = true
	return nil
}

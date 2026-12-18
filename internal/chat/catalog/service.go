package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

type entrySource uint8

const (
	sourceUnknown entrySource = iota
	sourceProbed
	sourceLiveMerge
)

type cachedEntry struct {
	entry  Entry
	seq    uint64
	source entrySource
}

type probeFlight struct {
	stamp          string
	done           chan struct{}
	entry          Entry
	err            error
	leaderCanceled bool
	superseded     atomic.Bool
}

// Service manages dynamic model catalog discovery, in-memory + SQLite caching
// (6h TTL, 256 LRU), volatile 15m clock expiry, exponential failure backoff,
// offlineFallback protection, and live session model merging.
type Service struct {
	db             *sql.DB
	admission      *Admission
	nowFn          func() time.Time
	persistenceTTL time.Duration
	maxPersisted   int

	mu            sync.Mutex
	writeMu       sync.Mutex
	writeSeq      uint64
	lastEvictSeq  uint64
	entries       map[string]cachedEntry
	failureStreak map[string]int
	flights       map[string]*probeFlight
}

// ServiceOptions configures a catalog Service.
type ServiceOptions struct {
	DB             *sql.DB
	Admission      *Admission
	Now            func() time.Time
	PersistenceTTL time.Duration
	MaxPersisted   int
}

// NewService creates a catalog Service backed by chat_model_catalog in opts.DB.
func NewService(opts ServiceOptions) (*Service, error) {
	if opts.DB == nil {
		return nil, fmt.Errorf("%w: db is required", ErrInvalidArgument)
	}
	adm := opts.Admission
	if adm == nil {
		adm = NewAdmission(AdmissionOptions{})
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	ttl := opts.PersistenceTTL
	if ttl <= 0 {
		ttl = DefaultPersistenceTTL
	}
	maxPers := opts.MaxPersisted
	if maxPers <= 0 {
		maxPers = MaxPersistedEntries
	}
	return &Service{
		db:             opts.DB,
		admission:      adm,
		nowFn:          nowFn,
		persistenceTTL: ttl,
		maxPersisted:   maxPers,
		entries:        make(map[string]cachedEntry),
		failureStreak:  make(map[string]int),
		flights:        make(map[string]*probeFlight),
	}, nil
}

type storedModelsDoc struct {
	Models            []ModelInfo `json:"models,omitempty"`
	DefaultModel      string      `json:"default_model,omitempty"`
	OfflineFallback   bool        `json:"offline_fallback,omitempty"`
	UnavailableReason string      `json:"unavailable_reason,omitempty"`
	ErrorDetail       string      `json:"error_detail,omitempty"`
}

// GetOrProbe returns a fresh cached entry when InputStamp and TTL/clock checks
// pass; otherwise acquires admission, invokes probe, applies offlineFallback
// and richer-listing guards, and persists to SQLite with 256-entry LRU eviction.
func (s *Service) GetOrProbe(ctx context.Context, scope Scope, probe Probe) (Entry, error) {
	if strings.TrimSpace(scope.ScopeKey) == "" || strings.TrimSpace(scope.AgentKind) == "" {
		return Entry{}, fmt.Errorf("%w: scope_key and agent_kind required", ErrInvalidArgument)
	}
	for {
		now := s.nowFn()
		existing, hasExisting, err := s.loadEntry(ctx, scope.ScopeKey)
		if err != nil {
			return Entry{}, err
		}
		if hasExisting && s.entryFresh(existing, scope.InputStamp, now) {
			return existing, nil
		}
		if probe == nil {
			if hasExisting {
				return existing, nil
			}
			return Entry{}, fmt.Errorf("%w: probe required on cache miss", ErrInvalidArgument)
		}
		if err := ctx.Err(); err != nil {
			return Entry{}, err
		}

		s.mu.Lock()
		if f, ok := s.flights[scope.ScopeKey]; ok {
			if f.stamp == scope.InputStamp {
				s.mu.Unlock()
				select {
				case <-f.done:
					if f.leaderCanceled && ctx.Err() == nil {
						continue
					}
					return f.entry, f.err
				case <-ctx.Done():
					return Entry{}, ctx.Err()
				}
			}
			f.superseded.Store(true)
		}
		f := &probeFlight{
			stamp: scope.InputStamp,
			done:  make(chan struct{}),
		}
		s.flights[scope.ScopeKey] = f
		s.mu.Unlock()

		entry, err := s.executeProbeFlight(ctx, scope, probe, f)
		if f.leaderCanceled && ctx.Err() == nil {
			continue
		}
		return entry, err
	}
}

func (s *Service) executeProbeFlight(
	ctx context.Context,
	scope Scope,
	probe Probe,
	f *probeFlight,
) (Entry, error) {
	completed := false
	defer func() {
		if !completed && f.err == nil {
			f.err = errors.New("catalog: probe aborted")
		}
		if f.err != nil && ctx.Err() != nil {
			f.leaderCanceled = true
		}
		s.mu.Lock()
		if cur, ok := s.flights[scope.ScopeKey]; ok && cur == f {
			delete(s.flights, scope.ScopeKey)
		}
		s.mu.Unlock()
		close(f.done)
	}()

	accountKey := scope.AccountKey
	if accountKey == "" {
		accountKey = scope.ScopeKey
	}
	release, err := s.admission.Acquire(ctx, accountKey)
	if err != nil {
		f.leaderCanceled = ctx.Err() != nil
		f.err = err
		completed = true
		return Entry{}, err
	}
	if rechecked, ok, loadErr := s.loadEntry(ctx, scope.ScopeKey); loadErr == nil && ok &&
		s.entryFresh(rechecked, scope.InputStamp, s.nowFn()) {
		release()
		f.entry = rechecked
		completed = true
		return rechecked, nil
	}

	s.writeMu.Lock()
	startSeq := s.writeSeq
	s.writeMu.Unlock()

	res, probeErr := probe.Probe(ctx, scope)
	release()

	now := s.nowFn()
	unavailReason := strings.TrimSpace(res.UnavailableReason)
	if errors.Is(probeErr, ErrProbeUnavailable) {
		if unavailReason == "" {
			unavailReason = probeErr.Error()
		}
		probeErr = nil
	}

	persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancelPersist()

	if probeErr != nil {
		if errors.Is(probeErr, context.Canceled) || errors.Is(probeErr, context.DeadlineExceeded) {
			f.leaderCanceled = ctx.Err() != nil
			f.err = probeErr
			completed = true
			return Entry{}, probeErr
		}
		s.writeMu.Lock()
		defer s.writeMu.Unlock()

		latest, hasLatest, loadErr := s.loadEntryLocked(persistCtx, scope.ScopeKey)
		concurrentWrite, _ := s.concurrentWriteInfoLocked(scope.ScopeKey, startSeq)
		if loadErr == nil && hasLatest && concurrentWrite &&
			(latest.Status == StatusReady || latest.InputStamp != scope.InputStamp) {
			f.entry = latest
			completed = true
			return latest, nil
		}
		if f.superseded.Load() {
			entry := s.buildFailureEntry(scope, probeErr, now, 1)
			f.entry = entry
			completed = true
			return entry, nil
		}
		entry := s.recordFailure(scope, probeErr, now)
		if err := s.persistEntryLocked(persistCtx, entry, sourceProbed); err != nil {
			f.err = err
			completed = true
			return Entry{}, err
		}
		f.entry = entry
		completed = true
		return entry, nil
	}

	if unavailReason != "" {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()

		latest, hasLatest, loadErr := s.loadEntryLocked(persistCtx, scope.ScopeKey)
		concurrentWrite, writeSrc := s.concurrentWriteInfoLocked(scope.ScopeKey, startSeq)
		if loadErr == nil && hasLatest && concurrentWrite && writeSrc == sourceProbed &&
			(f.superseded.Load() || latest.InputStamp != scope.InputStamp || latest.Status == StatusReady) {
			f.entry = latest
			completed = true
			return latest, nil
		}
		entry := Entry{
			ScopeKey:          scope.ScopeKey,
			AgentKind:         scope.AgentKind,
			InputStamp:        scope.InputStamp,
			Status:            StatusUnavailable,
			UnavailableReason: unavailReason,
			RetryAfter:        now.Add(MinFailureBackoff),
			UpdatedAt:         now,
		}
		if f.superseded.Load() {
			f.entry = entry
			completed = true
			return entry, nil
		}
		s.mu.Lock()
		delete(s.failureStreak, scope.ScopeKey)
		s.mu.Unlock()
		if err := s.persistEntryLocked(persistCtx, entry, sourceProbed); err != nil {
			f.err = err
			completed = true
			return Entry{}, err
		}
		f.entry = entry
		completed = true
		return entry, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	latest, hasLatest, err := s.loadEntryLocked(persistCtx, scope.ScopeKey)
	if err != nil {
		f.err = err
		completed = true
		return Entry{}, err
	}
	concurrentWrite, _ := s.concurrentWriteInfoLocked(scope.ScopeKey, startSeq)
	if f.superseded.Load() || (hasLatest && concurrentWrite &&
		latest.InputStamp != "" && latest.InputStamp != scope.InputStamp) {
		if hasLatest && concurrentWrite {
			f.entry = latest
			completed = true
			return latest, nil
		}
		entry := Entry{
			ScopeKey:        scope.ScopeKey,
			AgentKind:       scope.AgentKind,
			InputStamp:      scope.InputStamp,
			Models:          cloneModels(res.Models),
			DefaultModel:    res.DefaultModel,
			Status:          StatusReady,
			OfflineFallback: res.OfflineFallback,
			UpdatedAt:       now,
		}
		f.entry = entry
		completed = true
		return entry, nil
	}

	s.mu.Lock()
	delete(s.failureStreak, scope.ScopeKey)
	s.mu.Unlock()

	models := cloneModels(res.Models)
	defaultModel := res.DefaultModel
	offline := res.OfflineFallback
	if hasLatest && latest.Status == StatusReady {
		if offline && !latest.OfflineFallback && len(latest.Models) > 0 {
			models = cloneModels(latest.Models)
			if defaultModel == "" {
				defaultModel = latest.DefaultModel
			}
			offline = false
		} else if KeepsRicherListing(scope.AgentKind) && len(latest.Models) > len(models) {
			models = mergeModelSets(latest.Models, models)
			if defaultModel == "" {
				defaultModel = latest.DefaultModel
			}
		}
	}

	entry := Entry{
		ScopeKey:        scope.ScopeKey,
		AgentKind:       scope.AgentKind,
		InputStamp:      scope.InputStamp,
		Models:          models,
		DefaultModel:    defaultModel,
		Status:          StatusReady,
		OfflineFallback: offline,
		UpdatedAt:       now,
	}
	if err := s.persistEntryLocked(persistCtx, entry, sourceProbed); err != nil {
		f.err = err
		completed = true
		return Entry{}, err
	}
	f.entry = entry
	completed = true
	return entry, nil
}

func (s *Service) concurrentWriteInfoLocked(scopeKey string, startSeq uint64) (bool, entrySource) {
	s.mu.Lock()
	ce, ok := s.entries[scopeKey]
	lastEvict := s.lastEvictSeq
	s.mu.Unlock()
	if ok && ce.seq > startSeq {
		return true, ce.source
	}
	if lastEvict > startSeq {
		return true, sourceUnknown
	}
	return false, sourceUnknown
}

// MergeLiveModels merges models observed in an active Chat session without
// overwriting a probe-confirmed unavailable status. Empty live lists are no-ops.
func (s *Service) MergeLiveModels(ctx context.Context, scope Scope, live []ModelInfo) (Entry, error) {
	if strings.TrimSpace(scope.ScopeKey) == "" || strings.TrimSpace(scope.AgentKind) == "" {
		return Entry{}, fmt.Errorf("%w: scope_key and agent_kind required", ErrInvalidArgument)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	existing, hasExisting, err := s.loadEntryLocked(ctx, scope.ScopeKey)
	if err != nil {
		return Entry{}, err
	}
	if len(live) == 0 || (hasExisting && existing.Status == StatusUnavailable) {
		return existing, nil
	}

	now := s.nowFn()
	var merged []ModelInfo
	var defaultModel string
	stamp := scope.InputStamp
	sameStamp := scope.InputStamp == "" || existing.InputStamp == scope.InputStamp
	if hasExisting && existing.Status == StatusReady && sameStamp {
		merged = mergeModelSets(existing.Models, live)
		defaultModel = existing.DefaultModel
		if stamp == "" {
			stamp = existing.InputStamp
		}
	} else {
		merged = cloneModels(live)
	}
	entry := Entry{
		ScopeKey:     scope.ScopeKey,
		AgentKind:    scope.AgentKind,
		InputStamp:   stamp,
		Models:       merged,
		DefaultModel: defaultModel,
		Status:       StatusReady,
		UpdatedAt:    now,
	}
	if err := s.persistEntryLocked(ctx, entry, sourceLiveMerge); err != nil {
		return Entry{}, err
	}
	return entry, nil
}

func (s *Service) entryFresh(entry Entry, wantStamp string, now time.Time) bool {
	if entry.InputStamp != wantStamp {
		return false
	}
	age := now.Sub(entry.UpdatedAt)
	if age < 0 || age >= s.persistenceTTL {
		return false
	}
	if entry.Status == StatusError || entry.Status == StatusUnavailable {
		return !entry.RetryAfter.IsZero() && now.Before(entry.RetryAfter)
	}
	if ExpiresOnClock(entry.AgentKind) && age >= ExpiringListingTTL {
		return false
	}
	return true
}

func (s *Service) recordFailure(scope Scope, probeErr error, now time.Time) Entry {
	s.mu.Lock()
	streak := s.failureStreak[scope.ScopeKey] + 1
	s.failureStreak[scope.ScopeKey] = streak
	s.mu.Unlock()
	return s.buildFailureEntry(scope, probeErr, now, streak)
}

func (s *Service) buildFailureEntry(scope Scope, probeErr error, now time.Time, streak int) Entry {
	backoff := MinFailureBackoff
	for i := 1; i < streak; i++ {
		backoff *= 2
		if backoff >= MaxFailureBackoff {
			backoff = MaxFailureBackoff
			break
		}
	}
	status := StatusError
	unavailReason := ""
	if errors.Is(probeErr, ErrProbeUnavailable) {
		status = StatusUnavailable
		unavailReason = probeErr.Error()
	}
	return Entry{
		ScopeKey:          scope.ScopeKey,
		AgentKind:         scope.AgentKind,
		InputStamp:        scope.InputStamp,
		Status:            status,
		UnavailableReason: unavailReason,
		ErrorDetail:       probeErr.Error(),
		RetryAfter:        now.Add(backoff),
		UpdatedAt:         now,
	}
}

func (s *Service) loadEntry(ctx context.Context, scopeKey string) (Entry, bool, error) {
	s.mu.Lock()
	if cached, ok := s.entries[scopeKey]; ok {
		s.mu.Unlock()
		return cached.entry, true, nil
	}
	s.mu.Unlock()

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.loadEntryLocked(ctx, scopeKey)
}

func (s *Service) loadEntryLocked(ctx context.Context, scopeKey string) (Entry, bool, error) {
	s.mu.Lock()
	if cached, ok := s.entries[scopeKey]; ok {
		s.mu.Unlock()
		return cached.entry, true, nil
	}
	s.mu.Unlock()

	var agentKind, stamp, modelsRaw, statusRaw, updatedRaw string
	var retryRaw sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT agent_kind, input_stamp, models_json, status, retry_after, updated_at
		FROM chat_model_catalog WHERE scope_key = ?`, scopeKey,
	).Scan(&agentKind, &stamp, &modelsRaw, &statusRaw, &retryRaw, &updatedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, err
	}
	var doc storedModelsDoc
	_ = json.Unmarshal([]byte(modelsRaw), &doc)
	entry := Entry{
		ScopeKey:          scopeKey,
		AgentKind:         agentKind,
		InputStamp:        stamp,
		Models:            doc.Models,
		DefaultModel:      doc.DefaultModel,
		Status:            Status(statusRaw),
		OfflineFallback:   doc.OfflineFallback,
		UnavailableReason: doc.UnavailableReason,
		ErrorDetail:       doc.ErrorDetail,
		RetryAfter:        journal.ParseTime(retryRaw.String),
		UpdatedAt:         journal.ParseTime(updatedRaw),
	}
	s.mu.Lock()
	if cached, ok := s.entries[scopeKey]; ok {
		s.mu.Unlock()
		return cached.entry, true, nil
	}
	s.entries[scopeKey] = cachedEntry{entry: entry}
	if len(s.entries) > s.maxPersisted {
		s.evictMemoryLocked(scopeKey, 0)
	}
	s.mu.Unlock()
	return entry, true, nil
}

func (s *Service) persistEntryLocked(ctx context.Context, entry Entry, source entrySource) error {
	doc := storedModelsDoc{
		Models:            entry.Models,
		DefaultModel:      entry.DefaultModel,
		OfflineFallback:   entry.OfflineFallback,
		UnavailableReason: entry.UnavailableReason,
		ErrorDetail:       entry.ErrorDetail,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	var retryVal any
	if !entry.RetryAfter.IsZero() {
		retryVal = journal.FormatTime(entry.RetryAfter)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chat_model_catalog (
			scope_key, agent_kind, input_stamp, models_json, status, retry_after, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope_key) DO UPDATE SET
			agent_kind = excluded.agent_kind,
			input_stamp = excluded.input_stamp,
			models_json = excluded.models_json,
			status = excluded.status,
			retry_after = excluded.retry_after,
			updated_at = excluded.updated_at`,
		entry.ScopeKey, entry.AgentKind, entry.InputStamp, string(raw),
		string(entry.Status), retryVal, journal.FormatTime(entry.UpdatedAt),
	); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM chat_model_catalog
		WHERE scope_key IN (
			SELECT scope_key FROM chat_model_catalog
			ORDER BY updated_at DESC, (scope_key = ?) DESC, scope_key DESC
			LIMIT -1 OFFSET ?
		)`, entry.ScopeKey, s.maxPersisted,
	); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	s.writeSeq++
	seq := s.writeSeq

	s.mu.Lock()
	s.entries[entry.ScopeKey] = cachedEntry{entry: entry, seq: seq, source: source}
	if len(s.entries) > s.maxPersisted {
		s.evictMemoryLocked(entry.ScopeKey, seq)
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) evictMemoryLocked(keepKey string, seq uint64) {
	for len(s.entries) > s.maxPersisted {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for k, ce := range s.entries {
			if k == keepKey && len(s.entries) > 1 {
				continue
			}
			if first || ce.entry.UpdatedAt.Before(oldestAt) ||
				(ce.entry.UpdatedAt.Equal(oldestAt) && k < oldestKey) {
				oldestKey = k
				oldestAt = ce.entry.UpdatedAt
				first = false
			}
		}
		delete(s.entries, oldestKey)
		if seq > 0 {
			s.lastEvictSeq = seq
		}
	}
}

func cloneModels(src []ModelInfo) []ModelInfo {
	if len(src) == 0 {
		return nil
	}
	out := make([]ModelInfo, len(src))
	for i, m := range src {
		out[i] = m
		if len(m.Efforts) > 0 {
			out[i].Efforts = append([]string(nil), m.Efforts...)
		}
		if len(m.Metadata) > 0 {
			out[i].Metadata = make(map[string]string, len(m.Metadata))
			for k, v := range m.Metadata {
				out[i].Metadata[k] = v
			}
		}
	}
	return out
}

func mergeModelSets(base, incoming []ModelInfo) []ModelInfo {
	out := cloneModels(base)
	indexByID := make(map[string]int, len(out))
	for i, m := range out {
		indexByID[m.ID] = i
	}
	for _, m := range incoming {
		if idx, exists := indexByID[m.ID]; exists {
			out[idx] = cloneModels([]ModelInfo{m})[0]
		} else {
			indexByID[m.ID] = len(out)
			out = append(out, cloneModels([]ModelInfo{m})[0])
		}
	}
	return out
}

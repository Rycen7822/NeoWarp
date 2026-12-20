// Package session implements headless multi-tab management, binary split trees,
// global terminal scrollback budget accounting, bounded undo-close history,
// per-pane OSC 133 prompt state tracking, and OS process-tree cleanup (Windows
// Job Objects / Unix PGIDs).
package session

import (
	"cmp"
	"errors"
	"slices"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

var (
	ErrEmptySessionID = errors.New("session: empty session ID")
)

// OverflowPolicy controls how BudgetManager handles a scrollback reservation
// that would exceed GlobalScrollbackBytes.
type OverflowPolicy int

const (
	// OverflowReject returns terminal.ErrBudgetExceeded without modifying
	// existing reservations when global headroom is insufficient.
	OverflowReject OverflowPolicy = iota
	// OverflowClamp grants remaining global headroom (if > 0) and returns
	// terminal.ErrBudgetExceeded only when zero headroom remains.
	OverflowClamp
	// OverflowEvictLRU evicts the oldest evictable reservation(s) via the
	// configured eviction hook until headroom fits, or returns
	// terminal.ErrBudgetExceeded if headroom is still insufficient.
	OverflowEvictLRU
)

type BudgetOption func(*BudgetManager)

func WithOverflowPolicy(policy OverflowPolicy) BudgetOption {
	return func(m *BudgetManager) {
		m.policy = policy
	}
}

// WithEvictionHandler registers a callback invoked when OverflowEvictLRU trims
// an older reservation down to zero bytes to reclaim global scrollback budget.
func WithEvictionHandler(fn func(evictedSessionID string, freedBytes int)) BudgetOption {
	return func(m *BudgetManager) {
		m.onEvict = fn
	}
}

// WithEvictionProtection registers a predicate identifying active/visible
// sessions that OverflowEvictLRU avoids evicting while background sessions exist.
func WithEvictionProtection(fn func(sessionID string) bool) BudgetOption {
	return func(m *BudgetManager) {
		m.isProtected = fn
	}
}

// WithMaxPerTerminalScrollback raises the per-terminal reservation ceiling
// above cfg.PerTerminalScrollbackBytes so user settings (e.g. 8/16 MiB) take
// effect while default requests (<= 0) keep using PerTerminalScrollbackBytes.
func WithMaxPerTerminalScrollback(maxBytes int) BudgetOption {
	return func(m *BudgetManager) {
		if maxBytes > 0 {
			m.maxPerTerm = maxBytes
		}
	}
}

type reservation struct {
	bytes int
	seq   uint64
}

type evictedReservation struct {
	id    string
	bytes int
}

type evictionCandidate struct {
	id        string
	bytes     int
	seq       uint64
	protected bool
}

// BudgetManager implements terminal.BudgetTracker and enforces NeoWarp
// terminal memory and queue limits (4 MiB default per-terminal scrollback,
// 256 MiB global scrollback across foreground sessions and runner replicas,
// ImageLimit < 0 default, 1 MiB input queue, and 64 KiB reserved query queue).
type BudgetManager struct {
	mu           sync.Mutex
	cfg          terminal.BudgetConfig
	maxPerTerm   int
	policy       OverflowPolicy
	onEvict      func(evictedSessionID string, freedBytes int)
	isProtected  func(sessionID string) bool
	useExplicit  bool
	protected    map[string]bool
	reservations map[string]reservation
	used         int64
	nextSeq      uint64
	evictCands   []evictionCandidate
}

var _ terminal.BudgetTracker = (*BudgetManager)(nil)

// NormalizeBudgetConfig applies defaults to any unset fields in cfg.
// Zero ImageLimitBytes is normalized to DefaultImageLimitBytes (-1) so Kitty
// image storage stays disabled unless explicitly enabled with a positive cap.
func NormalizeBudgetConfig(cfg terminal.BudgetConfig) terminal.BudgetConfig {
	def := terminal.DefaultBudgetConfig()
	if cfg.PerTerminalScrollbackBytes <= 0 {
		cfg.PerTerminalScrollbackBytes = def.PerTerminalScrollbackBytes
	}
	if cfg.GlobalScrollbackBytes <= 0 {
		cfg.GlobalScrollbackBytes = def.GlobalScrollbackBytes
	}
	if int64(cfg.PerTerminalScrollbackBytes) > cfg.GlobalScrollbackBytes {
		cfg.PerTerminalScrollbackBytes = int(cfg.GlobalScrollbackBytes)
	}
	if cfg.ImageLimitBytes == 0 {
		cfg.ImageLimitBytes = def.ImageLimitBytes
	}
	if cfg.InputQueueBytes <= 0 {
		cfg.InputQueueBytes = def.InputQueueBytes
	}
	if cfg.QueryQueueBytes <= 0 {
		cfg.QueryQueueBytes = def.QueryQueueBytes
	}
	return cfg
}

func NewDefaultBudgetManager(opts ...BudgetOption) *BudgetManager {
	return NewBudgetManager(terminal.DefaultBudgetConfig(), opts...)
}

func NewBudgetManager(cfg terminal.BudgetConfig, opts ...BudgetOption) *BudgetManager {
	norm := NormalizeBudgetConfig(cfg)
	m := &BudgetManager{
		cfg:          norm,
		maxPerTerm:   norm.PerTerminalScrollbackBytes,
		policy:       OverflowReject,
		protected:    make(map[string]bool),
		reservations: make(map[string]reservation),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	if m.maxPerTerm < m.cfg.PerTerminalScrollbackBytes {
		m.maxPerTerm = m.cfg.PerTerminalScrollbackBytes
	}
	if int64(m.maxPerTerm) > m.cfg.GlobalScrollbackBytes {
		m.maxPerTerm = int(m.cfg.GlobalScrollbackBytes)
	}
	return m
}

func (m *BudgetManager) Config() terminal.BudgetConfig {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	return cfg
}

// EffectiveSpecBudget returns the effective BudgetConfig for a session launch
// spec, merging spec overrides while clamping scrollback and queue bounds to
// the manager's configured maxima.
func (m *BudgetManager) EffectiveSpecBudget(spec terminal.SessionLaunchSpec) terminal.BudgetConfig {
	m.mu.Lock()
	base := m.cfg
	maxPer := m.maxPerTerm
	m.mu.Unlock()
	out := base
	if spec.Budget.PerTerminalScrollbackBytes > 0 {
		out.PerTerminalScrollbackBytes = min(spec.Budget.PerTerminalScrollbackBytes, maxPer)
	}
	if spec.Budget.ImageLimitBytes != 0 {
		out.ImageLimitBytes = spec.Budget.ImageLimitBytes
	}
	if spec.Budget.InputQueueBytes > 0 && spec.Budget.InputQueueBytes < out.InputQueueBytes {
		out.InputQueueBytes = spec.Budget.InputQueueBytes
	}
	if spec.Budget.QueryQueueBytes > 0 && spec.Budget.QueryQueueBytes < out.QueryQueueBytes {
		out.QueryQueueBytes = spec.Budget.QueryQueueBytes
	}
	return out
}

// SetDefaultPerTerminalScrollback updates the default per-terminal scrollback
// budget used when Reserve receives requestedBytes <= 0 (clamped to maxPerTerm).
func (m *BudgetManager) SetDefaultPerTerminalScrollback(bytes int) {
	if bytes <= 0 {
		return
	}
	m.mu.Lock()
	if bytes > m.maxPerTerm {
		bytes = m.maxPerTerm
	}
	if int64(bytes) > m.cfg.GlobalScrollbackBytes {
		bytes = int(m.cfg.GlobalScrollbackBytes)
	}
	m.cfg.PerTerminalScrollbackBytes = bytes
	m.mu.Unlock()
}

// EnableExplicitProtection switches eviction protection to the in-lock
// SetProtected map instead of invoking the unlocked isProtected callback.
func (m *BudgetManager) EnableExplicitProtection() {
	m.mu.Lock()
	m.useExplicit = true
	m.mu.Unlock()
}

// SetProtected sets or clears explicit eviction protection for sessionID under
// the budget lock so LRU eviction avoids unlock TOCTOU windows.
func (m *BudgetManager) SetProtected(sessionID string, protected bool) {
	if sessionID == "" {
		return
	}
	m.mu.Lock()
	m.useExplicit = true
	if protected {
		m.protected[sessionID] = true
	} else {
		delete(m.protected, sessionID)
	}
	m.mu.Unlock()
}

// Touch refreshes sessionID's LRU recency so recently viewed sessions are kept
// ahead of idle background sessions during OverflowEvictLRU.
func (m *BudgetManager) Touch(sessionID string) {
	if sessionID == "" {
		return
	}
	m.mu.Lock()
	if r, ok := m.reservations[sessionID]; ok {
		m.nextSeq++
		r.seq = m.nextSeq
		m.reservations[sessionID] = r
	}
	m.mu.Unlock()
}

// Reserve allocates scrollback budget for sessionID. When requestedBytes <= 0,
// PerTerminalScrollbackBytes is requested. Requests larger than the configured
// per-terminal maximum are clamped. Re-reserving updates atomically.
func (m *BudgetManager) Reserve(sessionID string, requestedBytes int) (int, error) {
	if sessionID == "" {
		return 0, ErrEmptySessionID
	}

	var singleEvicted evictedReservation
	hasSingleEvict := false
	var evicted []evictedReservation

	m.mu.Lock()
	want := requestedBytes
	if want <= 0 {
		want = m.cfg.PerTerminalScrollbackBytes
	}
	if want > m.maxPerTerm {
		want = m.maxPerTerm
	}

	var protected map[string]bool
	checkedProt := false
	for {
		prev, exists := m.reservations[sessionID]
		baseUsed := m.used
		if exists {
			baseUsed -= int64(prev.bytes)
		}
		headroom := m.cfg.GlobalScrollbackBytes - baseUsed

		if int64(want) > headroom {
			switch m.policy {
			case OverflowClamp:
				if headroom <= 0 {
					m.mu.Unlock()
					return 0, terminal.ErrBudgetExceeded
				}
				want = int(headroom)
			case OverflowEvictLRU:
				if !m.useExplicit && m.isProtected != nil && !checkedProt {
					ids := make([]string, 0, len(m.reservations))
					for id, r := range m.reservations {
						if id != sessionID && r.bytes > 0 {
							ids = append(ids, id)
						}
					}
					isProt := m.isProtected
					m.mu.Unlock()
					protected = make(map[string]bool, len(ids))
					for _, id := range ids {
						protected[id] = isProt(id)
					}
					checkedProt = true
					m.mu.Lock()
					continue
				}
				needed := int64(want) - headroom
				single, singleOK, multi := m.selectEvictionVictimsLocked(sessionID, needed, protected)
				if singleOK {
					delete(m.reservations, single.id)
					m.used -= int64(single.bytes)
					if !hasSingleEvict && len(evicted) == 0 {
						singleEvicted = single
						hasSingleEvict = true
					} else {
						if hasSingleEvict {
							evicted = append(evicted, singleEvicted)
							hasSingleEvict = false
						}
						evicted = append(evicted, single)
					}
				} else if multi != nil {
					if hasSingleEvict {
						evicted = append(evicted, singleEvicted)
						hasSingleEvict = false
					}
					for _, v := range multi {
						delete(m.reservations, v.id)
						m.used -= int64(v.bytes)
						evicted = append(evicted, v)
					}
				} else {
					m.mu.Unlock()
					return 0, terminal.ErrBudgetExceeded
				}
				baseUsed = m.used
				if exists {
					baseUsed -= int64(prev.bytes)
				}
			default:
				m.mu.Unlock()
				return 0, terminal.ErrBudgetExceeded
			}
		}

		m.nextSeq++
		m.reservations[sessionID] = reservation{bytes: want, seq: m.nextSeq}
		m.used = baseUsed + int64(want)
		onEvict := m.onEvict
		m.mu.Unlock()

		if onEvict != nil {
			if hasSingleEvict {
				onEvict(singleEvicted.id, singleEvicted.bytes)
			} else {
				for _, v := range evicted {
					onEvict(v.id, v.bytes)
				}
			}
		}
		return want, nil
	}
}

func (m *BudgetManager) isCandidateProtectedLocked(id string, protected map[string]bool) bool {
	if m.useExplicit {
		return m.protected[id]
	}
	if protected != nil {
		p, seen := protected[id]
		return !seen || p
	}
	return false
}

func (m *BudgetManager) selectEvictionVictimsLocked(
	excludeID string,
	needed int64,
	protected map[string]bool,
) (evictedReservation, bool, []evictedReservation) {
	var best evictionCandidate
	hasBest := false
	for id, r := range m.reservations {
		if id == excludeID || r.bytes <= 0 {
			continue
		}
		prot := m.isCandidateProtectedLocked(id, protected)
		if !hasBest ||
			(!prot && best.protected) ||
			(prot == best.protected && r.seq < best.seq) {
			best = evictionCandidate{id: id, bytes: r.bytes, seq: r.seq, protected: prot}
			hasBest = true
		}
	}
	if !hasBest {
		return evictedReservation{}, false, nil
	}
	if int64(best.bytes) >= needed {
		return evictedReservation{id: best.id, bytes: best.bytes}, true, nil
	}

	cands := m.evictCands[:0]
	for id, r := range m.reservations {
		if id == excludeID || r.bytes <= 0 {
			continue
		}
		prot := m.isCandidateProtectedLocked(id, protected)
		cands = append(cands, evictionCandidate{id: id, bytes: r.bytes, seq: r.seq, protected: prot})
	}
	slices.SortFunc(cands, func(a, b evictionCandidate) int {
		if a.protected != b.protected {
			if !a.protected {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.seq, b.seq)
	})
	m.evictCands = cands[:0]

	picked := make([]evictedReservation, 0, 4)
	var freed int64
	for _, c := range cands {
		picked = append(picked, evictedReservation{id: c.id, bytes: c.bytes})
		freed += int64(c.bytes)
		if freed >= needed {
			clear(cands)
			return evictedReservation{}, false, picked
		}
	}
	clear(cands)
	return evictedReservation{}, false, nil
}

func replicaKey(sessionID, replicaID string) string {
	return sessionID + "#replica:" + replicaID
}

// ReserveReplica accounts for an additional scrollback copy held by a runner or
// attached GUI mirror against the same global scrollback budget.
func (m *BudgetManager) ReserveReplica(sessionID, replicaID string, requestedBytes int) (int, error) {
	if sessionID == "" || replicaID == "" {
		return 0, ErrEmptySessionID
	}
	return m.Reserve(replicaKey(sessionID, replicaID), requestedBytes)
}

func (m *BudgetManager) ReleaseReplica(sessionID, replicaID string) {
	if sessionID == "" || replicaID == "" {
		return
	}
	m.Release(replicaKey(sessionID, replicaID))
}

// Release frees any scrollback reservation held by sessionID. Safe to call
// repeatedly or for unknown IDs.
func (m *BudgetManager) Release(sessionID string) {
	if sessionID == "" {
		return
	}
	m.mu.Lock()
	delete(m.protected, sessionID)
	if r, ok := m.reservations[sessionID]; ok {
		delete(m.reservations, sessionID)
		m.used -= int64(r.bytes)
		if m.used < 0 {
			m.used = 0
		}
	}
	m.mu.Unlock()
}

func (m *BudgetManager) Snapshot() terminal.BudgetSnapshot {
	m.mu.Lock()
	snap := terminal.BudgetSnapshot{
		ActiveSessions:        len(m.reservations),
		ReservedScrollback:    m.used,
		GlobalScrollbackLimit: m.cfg.GlobalScrollbackBytes,
	}
	m.mu.Unlock()
	return snap
}

// Remaining returns unallocated global scrollback bytes.
func (m *BudgetManager) Remaining() int64 {
	m.mu.Lock()
	rem := m.cfg.GlobalScrollbackBytes - m.used
	m.mu.Unlock()
	if rem < 0 {
		return 0
	}
	return rem
}

func (m *BudgetManager) ReservedFor(sessionID string) int {
	m.mu.Lock()
	b := m.reservations[sessionID].bytes
	m.mu.Unlock()
	return b
}

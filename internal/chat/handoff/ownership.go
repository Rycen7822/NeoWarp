// Package handoff implements Path A single-writer Chat<->Terminal ownership leases,
// live terminal writer probes, Chat->Terminal ForkOrigin tracking, /fork 3-tier
// fallback with ancestor chaining, /btw side-chat rules, cross-agent .spill
// snapshot handoff, and in-pane harnessSwitch context packs.
package handoff

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

const (
	DefaultLeaseTTL           = 30 * time.Second
	DefaultLeaseRenewInterval = 10 * time.Second
	WriterProbeConcurrency    = 8
	maxForkOrigins            = 128
)

var (
	ErrInvalidArgument   = errors.New("handoff: invalid argument")
	ErrNotFound          = errors.New("handoff: record not found")
	ErrFenceStale        = errors.New("handoff: runtime fence is stale")
	ErrOwnershipConflict = errors.New("handoff: session ownership conflict")
	// ErrOwnershipUnknown indicates owner liveness cannot be proven exited (fail-closed).
	ErrOwnershipUnknown = errors.New("handoff: session ownership unknown")
	// ErrConversationOpenInTerminal indicates a live terminal CLI process still writes the session.
	ErrConversationOpenInTerminal = errors.New("handoff: conversationOpenInTerminal")
	ErrSameIDResumeForbidden      = errors.New("handoff: same-id terminal resume is disabled; fork required")
)

type OwnerVerdict string

const (
	VerdictLive         OwnerVerdict = "live"
	VerdictExited       OwnerVerdict = "exited"
	VerdictUnverifiable OwnerVerdict = "unverifiable"
)

// OwnershipRole distinguishes the session's active head handle from earlier chain handles.
type OwnershipRole string

const (
	OwnershipHead    OwnershipRole = "head"
	OwnershipEarlier OwnershipRole = "earlier"
)

type OwnerObservation struct {
	ClaimStatus        string
	OwnerPID           int
	RuntimeFence       int64
	LeaseExpiresAt     time.Time
	DeathEvidenceValid bool
	NeverAcquired      bool
	Unreconciled       bool
}

// Verdict computes the fail-closed liveness verdict for obs.
// Expiry alone NEVER grants VerdictExited; only an idle/released lease with proven death evidence does.
func (obs OwnerObservation) Verdict() OwnerVerdict {
	if !obs.Unreconciled && obs.ClaimStatus == "active" && obs.OwnerPID > 0 {
		return VerdictLive
	}
	if !obs.Unreconciled && obs.ClaimStatus == "idle" && obs.OwnerPID == 0 && obs.DeathEvidenceValid {
		return VerdictExited
	}
	return VerdictUnverifiable
}

// PossiblyWriting fails closed: returns true unless the lease was never acquired or was
// released with proven owner exit evidence.
func PossiblyWriting(obs OwnerObservation) bool {
	if obs.NeverAcquired {
		return false
	}
	return obs.Verdict() != VerdictExited
}

// SameIDTerminalResumeEnabled reports whether a terminal may resume a structured chat's
// exact provider_session_id. Path A enforces single-writer safety: always false.
func SameIDTerminalResumeEnabled(_ string) bool {
	return false
}

type ProviderSessionOwnership struct {
	SessionID         string
	WorkspaceDir      string
	Provider          string
	ProviderSessionID string
	Role              OwnershipRole
	Observation       OwnerObservation
}

func TerminalResumeBlocked(holding ProviderSessionOwnership) bool {
	return !SameIDTerminalResumeEnabled(holding.Provider) ||
		(holding.Role == OwnershipHead && PossiblyWriting(holding.Observation))
}

type ReserveRequest struct {
	SessionID     string
	ExpectedFence int64
	DeathProven   bool
}

type LeaseReservation struct {
	SessionID  string
	Fence      int64
	SpawnToken string
	ExpiresAt  time.Time
}

type LeaseStore struct {
	db       *sql.DB
	nowFn    func() time.Time
	leaseTTL time.Duration
	mu       sync.Mutex
	proven   map[string]bool
}

func NewLeaseStore(db *sql.DB, nowFn func() time.Time, leaseTTL time.Duration) (*LeaseStore, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: db is required", ErrInvalidArgument)
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	if leaseTTL <= 0 {
		leaseTTL = DefaultLeaseTTL
	}
	return &LeaseStore{
		db:       db,
		nowFn:    nowFn,
		leaseTTL: leaseTTL,
		proven:   make(map[string]bool),
	}, nil
}

func (s *LeaseStore) Observe(ctx context.Context, sessionID string) (OwnerObservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observeLocked(ctx, sessionID)
}

func (s *LeaseStore) observeLocked(ctx context.Context, sessionID string) (OwnerObservation, error) {
	var claimStatus, leaseRaw string
	var fence int64
	var pid int
	err := s.db.QueryRowContext(ctx, `
		SELECT claim_status, owner_pid, runtime_fence, lease_expires_at
		FROM chat_sessions WHERE id = ?`, sessionID,
	).Scan(&claimStatus, &pid, &fence, &leaseRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return OwnerObservation{}, ErrNotFound
	}
	if err != nil {
		return OwnerObservation{}, err
	}
	neverAcquired := fence == 0 && claimStatus == "idle" && pid == 0 && leaseRaw == ""
	return OwnerObservation{
		ClaimStatus:        claimStatus,
		OwnerPID:           pid,
		RuntimeFence:       fence,
		LeaseExpiresAt:     journal.ParseTime(leaseRaw),
		DeathEvidenceValid: s.proven[sessionID],
		NeverAcquired:      neverAcquired,
	}, nil
}

// ReserveOwner executes phase 1 of two-phase lease acquisition: verifies expected fence
// and fail-closed ownership, advances runtime_fence, and sets claim_status='reserved'.
func (s *LeaseStore) ReserveOwner(ctx context.Context, req ReserveRequest) (LeaseReservation, error) {
	if req.SessionID == "" {
		return LeaseReservation{}, ErrInvalidArgument
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	obs, err := s.observeLocked(ctx, req.SessionID)
	if err != nil {
		return LeaseReservation{}, err
	}
	if obs.RuntimeFence != req.ExpectedFence {
		return LeaseReservation{}, fmt.Errorf("%w: got %d want %d", ErrFenceStale, req.ExpectedFence, obs.RuntimeFence)
	}
	if !obs.NeverAcquired && obs.ClaimStatus != "idle" {
		if !req.DeathProven {
			if obs.Verdict() == VerdictLive {
				return LeaseReservation{}, ErrOwnershipConflict
			}
			return LeaseReservation{}, ErrOwnershipUnknown
		}
	} else if !obs.NeverAcquired && !obs.DeathEvidenceValid && !req.DeathProven {
		return LeaseReservation{}, ErrOwnershipUnknown
	}

	nextFence := obs.RuntimeFence + 1
	now := s.nowFn().UTC()
	expiresAt := now.Add(s.leaseTTL)
	token := randomHexToken(12)

	res, err := s.db.ExecContext(ctx, `
		UPDATE chat_sessions
		SET runtime_fence = ?, claim_status = 'reserved', owner_pid = 0, owner_started_at = 0,
		    lease_expires_at = ?, updated_at = ?
		WHERE id = ? AND runtime_fence = ?`,
		nextFence, journal.FormatTime(expiresAt), journal.FormatTime(now),
		req.SessionID, req.ExpectedFence,
	)
	if err != nil {
		return LeaseReservation{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return LeaseReservation{}, ErrFenceStale
	}
	delete(s.proven, req.SessionID)
	return LeaseReservation{
		SessionID:  req.SessionID,
		Fence:      nextFence,
		SpawnToken: token,
		ExpiresAt:  expiresAt,
	}, nil
}

// ProveOwner executes phase 2 of lease acquisition after process spawn, recording PID,
// start timestamp, providerSessionID, and transitioning claim_status to 'active'.
func (s *LeaseStore) ProveOwner(
	ctx context.Context,
	sessionID string,
	fence int64,
	pid int,
	startedAt int64,
	providerSessionID string,
) (time.Time, error) {
	if sessionID == "" || pid <= 0 {
		return time.Time{}, ErrInvalidArgument
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.nowFn().UTC()
	expiresAt := now.Add(s.leaseTTL)
	res, err := s.db.ExecContext(ctx, `
		UPDATE chat_sessions
		SET claim_status = 'active', owner_pid = ?, owner_started_at = ?,
		    provider_session_id = CASE WHEN ? <> '' THEN ? ELSE provider_session_id END,
		    lease_expires_at = ?, updated_at = ?
		WHERE id = ? AND runtime_fence = ? AND claim_status IN ('reserved', 'active')`,
		pid, startedAt, providerSessionID, providerSessionID,
		journal.FormatTime(expiresAt), journal.FormatTime(now),
		sessionID, fence,
	)
	if err != nil {
		return time.Time{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return time.Time{}, ErrFenceStale
	}
	delete(s.proven, sessionID)
	return expiresAt, nil
}

// RenewLease extends lease_expires_at by DefaultLeaseTTL (30s) for the current active fence.
func (s *LeaseStore) RenewLease(ctx context.Context, sessionID string, fence int64) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowFn().UTC()
	expiresAt := now.Add(s.leaseTTL)
	res, err := s.db.ExecContext(ctx, `
		UPDATE chat_sessions
		SET lease_expires_at = ?, updated_at = ?
		WHERE id = ? AND runtime_fence = ? AND claim_status = 'active'`,
		journal.FormatTime(expiresAt), journal.FormatTime(now), sessionID, fence,
	)
	if err != nil {
		return time.Time{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return time.Time{}, ErrFenceStale
	}
	return expiresAt, nil
}

// ReleaseOwner releases a held lease; only deathProven=true transitions PossiblyWriting to false.
func (s *LeaseStore) ReleaseOwner(ctx context.Context, sessionID string, fence int64, deathProven bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowFn().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE chat_sessions
		SET claim_status = 'idle', owner_pid = 0, owner_started_at = 0,
		    lease_expires_at = '', updated_at = ?
		WHERE id = ? AND runtime_fence = ?`,
		journal.FormatTime(now), sessionID, fence,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrFenceStale
	}
	if deathProven {
		s.proven[sessionID] = true
	} else {
		delete(s.proven, sessionID)
	}
	return nil
}

type WriterTopology string

const (
	TopologyPaneOwned    WriterTopology = "pane-owned"
	TopologyTmux         WriterTopology = "tmux"
	TopologySharedServer WriterTopology = "shared-server"
)

type TerminalWriterCandidate struct {
	PaneKey           string
	PTYID             string
	Agent             string
	ProviderSessionID string
	StructuredHost    bool
	Topology          WriterTopology
	ProbeLive         func(ctx context.Context) bool
	StillCurrent      func() bool
}

// AssertNoTerminalWriter concurrently probes matching terminal writers and returns
// ErrConversationOpenInTerminal if any live writer remains. Only closing pane-owned
// panes are exempted; tmux and shared servers are NEVER exempted.
func AssertNoTerminalWriter(
	ctx context.Context,
	candidates []TerminalWriterCandidate,
	agent, providerSessionID string,
	closingPaneKeys []string,
	closingPTYIDs []string,
) error {
	if providerSessionID == "" {
		return nil
	}
	closingPanes := make(map[string]bool, len(closingPaneKeys))
	for _, k := range closingPaneKeys {
		if k != "" {
			closingPanes[k] = true
		}
	}
	closingPTYs := make(map[string]bool, len(closingPTYIDs))
	for _, id := range closingPTYIDs {
		if id != "" {
			closingPTYs[id] = true
		}
	}

	var matched []TerminalWriterCandidate
	for _, c := range candidates {
		if c.StructuredHost {
			continue
		}
		if !strings.EqualFold(c.Agent, agent) || c.ProviderSessionID != providerSessionID {
			continue
		}
		isClosing := closingPanes[c.PaneKey] || (c.PTYID != "" && closingPTYs[c.PTYID])
		if c.Topology == TopologyPaneOwned && isClosing {
			continue
		}
		matched = append(matched, c)
	}
	if len(matched) == 0 {
		return nil
	}

	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, WriterProbeConcurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var conflictErr error

	for _, cand := range matched {
		if probeCtx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(c TerminalWriterCandidate) {
			defer wg.Done()
			defer func() { <-sem }()
			if probeCtx.Err() != nil {
				return
			}
			live := true
			if c.ProbeLive != nil {
				live = c.ProbeLive(probeCtx)
			}
			current := true
			if c.StillCurrent != nil {
				current = c.StillCurrent()
			}
			if live && current {
				mu.Lock()
				if conflictErr == nil {
					conflictErr = fmt.Errorf(
						"%w: pane=%s topology=%s session=%s",
						ErrConversationOpenInTerminal, c.PaneKey, c.Topology, c.ProviderSessionID,
					)
					cancel()
				}
				mu.Unlock()
			}
		}(cand)
	}
	wg.Wait()
	if conflictErr != nil {
		return conflictErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

type ForkOrigin struct {
	SessionID       string
	WorkspaceDir    string
	Provider        string
	ForkedSessionID string
	OriginalDraft   string
	SentInTerminal  bool
}

// ForkOriginStore tracks bounded Chat->Terminal fork origins so switching back before
// sending in the terminal restores the original structured chat and carries back the draft.
type ForkOriginStore struct {
	mu    sync.Mutex
	items map[string]*ForkOrigin
	order []string
}

func NewForkOriginStore() *ForkOriginStore {
	return &ForkOriginStore{items: make(map[string]*ForkOrigin)}
}

func (f *ForkOriginStore) Remember(origin ForkOrigin) {
	if origin.SessionID == "" || origin.ForkedSessionID == "" {
		return
	}
	key := forkOriginKey(origin.WorkspaceDir, origin.ForkedSessionID)
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.items[key]; !exists {
		if len(f.order) >= maxForkOrigins {
			oldest := f.order[0]
			f.order = f.order[1:]
			delete(f.items, oldest)
		}
		f.order = append(f.order, key)
	}
	cp := origin
	f.items[key] = &cp
}

// MarkTerminalForkSent records that the user sent a message in the forked terminal,
// preventing later switch-back from restoring the original unsent chat.
func (f *ForkOriginStore) MarkTerminalForkSent(workspaceDir, forkedSessionID string) {
	key := forkOriginKey(workspaceDir, forkedSessionID)
	f.mu.Lock()
	defer f.mu.Unlock()
	if item, ok := f.items[key]; ok {
		item.SentInTerminal = true
	}
}

// SwitchBackBeforeSend consumes and returns the original ForkOrigin and restored draft
// if the forked terminal has not yet sent a new message.
func (f *ForkOriginStore) SwitchBackBeforeSend(workspaceDir, forkedSessionID, standInDraft string) (ForkOrigin, string, bool) {
	key := forkOriginKey(workspaceDir, forkedSessionID)
	f.mu.Lock()
	defer f.mu.Unlock()
	item, ok := f.items[key]
	if !ok || item.SentInTerminal {
		return ForkOrigin{}, "", false
	}
	delete(f.items, key)
	for i, k := range f.order {
		if k == key {
			f.order = append(f.order[:i], f.order[i+1:]...)
			break
		}
	}
	draft := standInDraft
	if strings.TrimSpace(draft) == "" {
		draft = item.OriginalDraft
	}
	return *item, draft, true
}

// TerminalToChatGate implements the createAfter synchronization gate used when
// adopting a live terminal session into a provisional structured chat tab.
type TerminalToChatGate struct {
	readyCh chan bool
	once    sync.Once
}

func NewTerminalToChatGate() *TerminalToChatGate {
	return &TerminalToChatGate{readyCh: make(chan bool, 1)}
}

// Release signals whether the originating terminal exited cleanly (proceed=true) or aborted.
func (g *TerminalToChatGate) Release(proceed bool) {
	g.once.Do(func() {
		g.readyCh <- proceed
		close(g.readyCh)
	})
}

func (g *TerminalToChatGate) Wait(ctx context.Context) (bool, error) {
	select {
	case proceed, ok := <-g.readyCh:
		return ok && proceed, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func forkOriginKey(workspaceDir, forkedSessionID string) string {
	return strings.ToLower(strings.TrimSpace(workspaceDir)) + "\x00" + strings.TrimSpace(forkedSessionID)
}

func randomHexToken(byteLen int) string {
	b := make([]byte, byteLen)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

package feeds

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
)

const (
	StateStopped    = "stopped"
	StateStarting   = "starting"
	StateRunning    = "running"
	StateIdleGrace  = "idle_grace"
	StateWSLStopped = "wsl_stopped"
	StateError      = "error"

	ScopeCanvas = "canvas"
	ScopeBoard  = "board"

	LeaseOwner    = "owner"
	LeaseConsumer = "consumer"

	DefaultMaxActiveWorkers  = 4
	HardMaxActiveWorkers     = 8
	DefaultMaxSeriesPoints   = 240
	DefaultCanvasGrace       = 15 * time.Second
	DefaultBoardGrace        = 60 * time.Second
	DefaultAutoRestartDelay  = 3 * time.Second
	maxAutoRestartDelay      = 30 * time.Second
	maxAutoRestarts          = 4
	healthyStableWindow      = 30 * time.Second
	maxConsecutivePollErrors = 3
)

var (
	ErrFeedNotFound     = errors.New("feeds: feed not found")
	ErrFeedAccessDenied = errors.New("feeds: cross-session mutation denied")
	ErrSupervisorClosed = errors.New("feeds: supervisor closed")
)

type StatusRecord struct {
	ID             string `json:"id"`
	Slug           string `json:"slug"`
	BotID          string `json:"bot_id,omitempty"`
	OwnerSessionID string `json:"owner_session_id,omitempty"`
	Scope          string `json:"scope"`
	Mode           string `json:"mode"`
	Activation     string `json:"activation"`
	EnvID          string `json:"env_id,omitempty"`
	State          string `json:"state"`
	PID            int    `json:"pid,omitempty"`
	LeaseCount     int    `json:"lease_count"`
	SpecHash       string `json:"spec_hash"`
	LastSeq        uint64 `json:"last_seq"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	LastError      string `json:"last_error,omitempty"`
}

type SupervisorOptions struct {
	DataDir          string
	MaxActiveWorkers int
	CanvasGrace      time.Duration
	BoardGrace       time.Duration
	AutoRestartDelay time.Duration
	IsWSLDistroAlive func(context.Context, string) bool
	Now              func() time.Time
}

type registeredFeed struct {
	Spec     bothome.FeedSpec
	BotID    string
	Scope    string
	CanvasID string
	BoardID  string
	SpecHash string
}

type leaseEntry struct {
	Key        string
	ClientID   string
	OwnerKind  string
	OwnerID    string
	FeedID     string
	SpecHash   string
	Ephemeral  bool
	AcquiredAt time.Time
}

type managedWorker struct {
	specHash         string
	spec             bothome.FeedSpec
	state            string
	rpc              *stdioRPCWorker
	leases           map[string]leaseEntry
	lastActive       time.Time
	startedAt        time.Time
	graceTimer       *time.Timer
	graceGen         uint64
	restartTimer     *time.Timer
	restartGen       uint64
	autoRestartCount int
	framesInRun      uint64
	runGen           uint64
	cancelPoll       context.CancelFunc
	wakeCh           chan struct{}
	lastErr          string
	pollErrCount     int
	lastSeq          uint64
	updatedAt        time.Time
	latest           map[string]any
	latestData       any
	labels           []any
	columns          map[string][]any
}

type stateNotice struct {
	specHash string
	feedIDs  []string
	state    string
	errMsg   string
}

type Supervisor struct {
	mu           sync.Mutex
	opts         SupervisorOptions
	bundles      *BundleStore
	feeds        map[string]registeredFeed
	workers      map[string]*managedWorker
	leases       map[string]leaseEntry
	subs         map[uint64]func(Event)
	nextSubID    uint64
	closed       bool
	isWSLRunning func(context.Context, string) bool
	nowFn        func() time.Time
}

func NewSupervisor(opts SupervisorOptions) *Supervisor {
	if opts.MaxActiveWorkers <= 0 {
		opts.MaxActiveWorkers = DefaultMaxActiveWorkers
	}
	if opts.MaxActiveWorkers > HardMaxActiveWorkers {
		opts.MaxActiveWorkers = HardMaxActiveWorkers
	}
	if opts.CanvasGrace <= 0 {
		opts.CanvasGrace = DefaultCanvasGrace
	}
	if opts.BoardGrace <= 0 {
		opts.BoardGrace = DefaultBoardGrace
	}
	if opts.AutoRestartDelay == 0 {
		opts.AutoRestartDelay = DefaultAutoRestartDelay
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	var bundles *BundleStore
	if strings.TrimSpace(opts.DataDir) != "" {
		bundles = NewBundleStore(opts.DataDir)
	}
	return &Supervisor{
		opts:         opts,
		bundles:      bundles,
		feeds:        make(map[string]registeredFeed),
		workers:      make(map[string]*managedWorker),
		leases:       make(map[string]leaseEntry),
		subs:         make(map[uint64]func(Event)),
		isWSLRunning: opts.IsWSLDistroAlive,
		nowFn:        nowFn,
	}
}

func (s *Supervisor) Bundles() *BundleStore {
	if s == nil {
		return nil
	}
	return s.bundles
}

func ComputeSpecHash(spec bothome.FeedSpec) string {
	raw, _ := json.Marshal(struct {
		OwnerSessionID string            `json:"o,omitempty"`
		Mode           string            `json:"m"`
		EnvID          string            `json:"e"`
		WorkingDir     string            `json:"w"`
		BundleHash     string            `json:"b"`
		RuntimeEnv     string            `json:"r"`
		Command        []string          `json:"c"`
		EnvVars        map[string]string `json:"v,omitempty"`
	}{
		OwnerSessionID: strings.TrimSpace(spec.OwnerSessionID),
		Mode:           spec.Mode,
		EnvID:          spec.EnvID,
		WorkingDir:     spec.WorkingDir,
		BundleHash:     spec.BundleHash,
		RuntimeEnv:     spec.RuntimeEnv,
		Command:        spec.Command,
		EnvVars:        spec.EnvVars,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16]
}

func (s *Supervisor) Subscribe(fn func(Event)) func() {
	if s == nil || fn == nil {
		return func() {}
	}
	s.mu.Lock()
	s.nextSubID++
	id := s.nextSubID
	s.subs[id] = fn
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.subs, id)
		s.mu.Unlock()
	}
}

func (s *Supervisor) Register(botID, scope, surfaceID string, spec bothome.FeedSpec) (bothome.FeedSpec, error) {
	norm, err := bothome.NormalizeFeedSpec(spec)
	if err != nil {
		return bothome.FeedSpec{}, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return bothome.FeedSpec{}, ErrSupervisorClosed
	}
	if prev, ok := s.feeds[norm.ID]; ok {
		if prev.Scope == ScopeCanvas && prev.Spec.OwnerSessionID != "" {
			if scope != ScopeCanvas || norm.OwnerSessionID == "" || prev.Spec.OwnerSessionID != norm.OwnerSessionID {
				s.mu.Unlock()
				return bothome.FeedSpec{}, fmt.Errorf(
					"%w: feed %q belongs to session %q",
					ErrFeedAccessDenied, norm.ID, prev.Spec.OwnerSessionID,
				)
			}
		}
	}
	hash := ComputeSpecHash(norm)
	rec := registeredFeed{
		Spec:     norm,
		BotID:    strings.TrimSpace(botID),
		Scope:    scope,
		SpecHash: hash,
	}
	if scope == ScopeBoard {
		rec.BoardID = strings.TrimSpace(surfaceID)
	} else {
		rec.CanvasID = strings.TrimSpace(surfaceID)
	}
	prev, existed := s.feeds[norm.ID]
	s.feeds[norm.ID] = rec
	var stopped []*stdioRPCWorker
	var notices []stateNotice
	if existed && prev.SpecHash != hash {
		stopped, notices = s.migrateFeedLeasesLocked(norm.ID, prev.SpecHash, hash, norm, scope != ScopeBoard)
		s.pruneWorkerIfOrphanedLocked(prev.SpecHash)
	}
	s.mu.Unlock()
	closeRPCWorkers(stopped)
	s.broadcastNotices(notices)
	return norm, nil
}

func (s *Supervisor) Lookup(feedID string) (bothome.FeedSpec, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.feeds[strings.TrimSpace(feedID)]
	if !ok {
		return bothome.FeedSpec{}, "", false
	}
	return rec.Spec, rec.Scope, true
}

func (s *Supervisor) Unregister(feedID, callerSessionID string) error {
	s.mu.Lock()
	rec, ok := s.feeds[strings.TrimSpace(feedID)]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	if callerSessionID != "" && rec.Spec.OwnerSessionID != "" &&
		rec.Spec.OwnerSessionID != strings.TrimSpace(callerSessionID) {
		s.mu.Unlock()
		return fmt.Errorf("%w: feed %q is owned by %q", ErrFeedAccessDenied, feedID, rec.Spec.OwnerSessionID)
	}
	stopped, notices := s.detachMatchingLeasesLocked(func(l leaseEntry) (bool, bool) {
		return l.FeedID == rec.Spec.ID, true
	})
	delete(s.feeds, rec.Spec.ID)
	s.pruneWorkerIfOrphanedLocked(rec.SpecHash)
	s.mu.Unlock()
	closeRPCWorkers(stopped)
	s.broadcastNotices(notices)
	return nil
}

func (s *Supervisor) AcquireLease(
	ctx context.Context,
	clientID, leaseKind, ownerID, feedID string,
) (StatusRecord, error) {
	leaseKind = strings.TrimSpace(leaseKind)
	if leaseKind == "" {
		leaseKind = LeaseOwner
	}
	key := makeLeaseKey(clientID, leaseKind, ownerID, feedID)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return StatusRecord{}, ErrSupervisorClosed
	}
	rec, ok := s.feeds[strings.TrimSpace(feedID)]
	if !ok {
		s.mu.Unlock()
		return StatusRecord{}, fmt.Errorf("%w: %s", ErrFeedNotFound, feedID)
	}
	var stopped []*stdioRPCWorker
	var notices []stateNotice
	if prevLease, existed := s.leases[key]; existed && prevLease.SpecHash != rec.SpecHash {
		oldRPC, n := s.detachLeaseLocked(key, false)
		if oldRPC != nil {
			stopped = append(stopped, oldRPC)
		}
		if n.specHash != "" {
			notices = append(notices, n)
		}
	}
	entry := leaseEntry{
		Key:        key,
		ClientID:   strings.TrimSpace(clientID),
		OwnerKind:  leaseKind,
		OwnerID:    strings.TrimSpace(ownerID),
		FeedID:     rec.Spec.ID,
		SpecHash:   rec.SpecHash,
		Ephemeral:  rec.Scope != ScopeBoard,
		AcquiredAt: s.nowFn(),
	}
	s.leases[key] = entry

	w := s.getOrCreateWorkerLocked(rec.SpecHash, rec.Spec, StateStarting)
	w.leases[key] = entry
	evictedRPCs := s.ensureWorkerRunningLocked(w, &notices)
	stopped = append(stopped, evictedRPCs...)
	status := s.statusLocked(rec, w)
	s.mu.Unlock()
	closeRPCWorkers(stopped)
	s.broadcastNotices(notices)
	return status, nil
}

func (s *Supervisor) ReleaseLease(clientID, leaseKind, ownerID, feedID string, immediate bool) {
	leaseKind = strings.TrimSpace(leaseKind)
	if leaseKind == "" {
		leaseKind = LeaseOwner
	}
	key := makeLeaseKey(clientID, leaseKind, ownerID, feedID)
	s.mu.Lock()
	rpc, notice := s.detachLeaseLocked(key, immediate)
	s.mu.Unlock()
	if rpc != nil {
		rpc.Close()
	}
	if notice.specHash != "" {
		s.broadcastNotices([]stateNotice{notice})
	}
}

func (s *Supervisor) ReleaseClient(clientID string, immediateEphemeral bool) {
	clean := strings.TrimSpace(clientID)
	if clean == "" {
		return
	}
	s.mu.Lock()
	stopped, notices := s.detachMatchingLeasesLocked(func(l leaseEntry) (bool, bool) {
		return l.ClientID == clean, immediateEphemeral && l.Ephemeral
	})
	s.mu.Unlock()
	closeRPCWorkers(stopped)
	s.broadcastNotices(notices)
}

func (s *Supervisor) ReleaseSession(sessionID string) {
	clean := strings.TrimSpace(sessionID)
	if clean == "" {
		return
	}
	s.mu.Lock()
	var feedIDs []string
	var hashes []string
	for id, rec := range s.feeds {
		if rec.Scope == ScopeCanvas && rec.Spec.OwnerSessionID == clean {
			feedIDs = append(feedIDs, id)
			hashes = append(hashes, rec.SpecHash)
		}
	}
	stopped, notices := s.detachMatchingLeasesLocked(func(l leaseEntry) (bool, bool) {
		return l.OwnerID == clean || slices.Contains(feedIDs, l.FeedID), true
	})
	for _, id := range feedIDs {
		delete(s.feeds, id)
	}
	for _, h := range hashes {
		s.pruneWorkerIfOrphanedLocked(h)
	}
	s.mu.Unlock()
	closeRPCWorkers(stopped)
	s.broadcastNotices(notices)
}

func (s *Supervisor) RemoveBoard(boardID string) {
	clean := strings.TrimSpace(boardID)
	if clean == "" {
		return
	}
	s.mu.Lock()
	var feedIDs []string
	var hashes []string
	for id, rec := range s.feeds {
		if rec.Scope == ScopeBoard && rec.BoardID == clean {
			feedIDs = append(feedIDs, id)
			hashes = append(hashes, rec.SpecHash)
		}
	}
	stopped, notices := s.detachMatchingLeasesLocked(func(l leaseEntry) (bool, bool) {
		return l.OwnerID == clean || slices.Contains(feedIDs, l.FeedID), true
	})
	for _, id := range feedIDs {
		delete(s.feeds, id)
	}
	for _, h := range hashes {
		s.pruneWorkerIfOrphanedLocked(h)
	}
	s.mu.Unlock()
	closeRPCWorkers(stopped)
	s.broadcastNotices(notices)
}

func (s *Supervisor) StopFeed(feedID, callerSessionID string) error {
	clean := strings.TrimSpace(feedID)
	caller := strings.TrimSpace(callerSessionID)
	s.mu.Lock()
	rec, ok := s.feeds[clean]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrFeedNotFound, clean)
	}
	if caller != "" && rec.Spec.OwnerSessionID != "" && rec.Spec.OwnerSessionID != caller {
		matched := false
		stopped, notices := s.detachMatchingLeasesLocked(func(l leaseEntry) (bool, bool) {
			if l.FeedID == clean && l.OwnerID == caller && l.OwnerKind == LeaseConsumer {
				matched = true
				return true, true
			}
			return false, false
		})
		s.mu.Unlock()
		if !matched {
			return fmt.Errorf("%w: feed %q is owned by %q", ErrFeedAccessDenied, clean, rec.Spec.OwnerSessionID)
		}
		closeRPCWorkers(stopped)
		s.broadcastNotices(notices)
		return nil
	}
	stopped, notices := s.detachMatchingLeasesLocked(func(l leaseEntry) (bool, bool) {
		return l.FeedID == clean, true
	})
	if w, exists := s.workers[rec.SpecHash]; exists && len(w.leases) == 0 &&
		(isWorkerLiveLocked(w) || w.graceTimer != nil || w.state != StateStopped) {
		feedIDs := s.feedIDsForSpecHashLocked(rec.SpecHash)
		if rpc := s.stopWorkerLocked(w); rpc != nil {
			stopped = append(stopped, rpc)
		}
		notices = append(notices, stateNotice{specHash: rec.SpecHash, feedIDs: feedIDs, state: StateStopped})
	}
	s.mu.Unlock()
	closeRPCWorkers(stopped)
	s.broadcastNotices(notices)
	return nil
}

func (s *Supervisor) Read(ctx context.Context, feedID string, metricsFilter []string) (Snapshot, error) {
	return s.readFeed(ctx, feedID, metricsFilter, false)
}

func (s *Supervisor) Refresh(ctx context.Context, feedID string, metricsFilter []string) (Snapshot, error) {
	return s.readFeed(ctx, feedID, metricsFilter, true)
}

func (s *Supervisor) readFeed(ctx context.Context, feedID string, metricsFilter []string, refresh bool) (Snapshot, error) {
	clean := strings.TrimSpace(feedID)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return Snapshot{}, ErrSupervisorClosed
	}
	rec, ok := s.feeds[clean]
	if !ok {
		s.mu.Unlock()
		return Snapshot{}, fmt.Errorf("%w: %s", ErrFeedNotFound, clean)
	}
	w, hasW := s.workers[rec.SpecHash]
	mode := rec.Spec.Mode
	spec := rec.Spec
	if refresh && mode == bothome.FeedModeRPC && hasW && w.rpc != nil && !w.rpc.closed.Load() {
		rpc := w.rpc
		runGen := w.runGen
		seq := w.lastSeq
		specHash := rec.SpecHash
		s.mu.Unlock()
		if !rpc.IsReady() {
			readyTimer := time.NewTimer(3 * time.Second)
			select {
			case <-rpc.Ready():
			case <-rpc.Done():
			case <-ctx.Done():
			case <-readyTimer.C:
			}
			readyTimer.Stop()
		}
		frame, perr := rpc.Poll(ctx, seq)
		if perr == nil {
			s.onWorkerFrameForRun(specHash, runGen, frame)
			s.mu.Lock()
			if s.closed {
				s.mu.Unlock()
				return Snapshot{}, ErrSupervisorClosed
			}
			if cur, exists := s.workers[specHash]; exists {
				snap := buildSnapshotLocked(clean, cur, metricsFilter)
				s.mu.Unlock()
				return snap, nil
			}
			s.mu.Unlock()
		} else {
			s.mu.Lock()
			if s.closed {
				s.mu.Unlock()
				return Snapshot{}, ErrSupervisorClosed
			}
			if cur, exists := s.workers[specHash]; exists {
				if cur.rpc == rpc && cur.runGen == runGen && cur.state != StateStopped {
					cur.lastErr = firstNonEmpty(perr.Error(), rpc.LastStderr())
				}
				snap := buildSnapshotLocked(clean, cur, metricsFilter)
				s.mu.Unlock()
				return snap, nil
			}
			s.mu.Unlock()
		}
		return Snapshot{
			FeedID:    clean,
			Status:    StateStopped,
			UpdatedAt: s.nowFn().Format("15:04:05"),
		}, nil
	}
	if !refresh && hasW {
		snap := buildSnapshotLocked(clean, w, metricsFilter)
		s.mu.Unlock()
		return snap, nil
	}
	if mode != bothome.FeedModePull && hasW {
		snap := buildSnapshotLocked(clean, w, metricsFilter)
		s.mu.Unlock()
		return snap, nil
	}
	s.mu.Unlock()

	if mode == bothome.FeedModePull {
		frame, err := runPullOnce(ctx, spec, s.isWSLRunning)
		if err != nil {
			state := feedErrorState(err)
			s.mu.Lock()
			if s.closed {
				s.mu.Unlock()
				return Snapshot{}, ErrSupervisorClosed
			}
			if cur, exists := s.workers[rec.SpecHash]; exists && cur.state != StateStopped {
				cur.state = state
				cur.lastErr = err.Error()
			}
			s.mu.Unlock()
			return Snapshot{
				FeedID:    clean,
				Status:    state,
				UpdatedAt: s.nowFn().Format("15:04:05"),
				Error:     err.Error(),
			}, err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return Snapshot{}, ErrSupervisorClosed
		}
		if _, stillRegistered := s.feeds[clean]; !stillRegistered {
			s.mu.Unlock()
			return Snapshot{}, fmt.Errorf("%w: %s", ErrFeedNotFound, clean)
		}
		w := s.getOrCreateWorkerLocked(rec.SpecHash, spec, StateStopped)
		w.pollErrCount = 0
		w.lastErr = ""
		if w.state == StateError || w.state == StateWSLStopped {
			if isWorkerLiveLocked(w) {
				w.state = StateRunning
			} else {
				w.state = StateStopped
			}
		}
		s.ingestFrameLocked(w, frame)
		snap := buildSnapshotLocked(clean, w, metricsFilter)
		s.mu.Unlock()
		return snap, nil
	}

	return Snapshot{
		FeedID:    clean,
		Status:    StateStopped,
		UpdatedAt: s.nowFn().Format("15:04:05"),
	}, nil
}

func (s *Supervisor) List(botID, sessionID string, includeBotShared bool) []StatusRecord {
	cleanBot := strings.TrimSpace(botID)
	cleanSess := strings.TrimSpace(sessionID)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]StatusRecord, 0, len(s.feeds))
	for _, rec := range s.feeds {
		if cleanBot != "" && rec.BotID != cleanBot {
			continue
		}
		if cleanSess != "" && !includeBotShared && rec.Scope == ScopeCanvas &&
			rec.Spec.OwnerSessionID != "" && rec.Spec.OwnerSessionID != cleanSess {
			continue
		}
		out = append(out, s.statusLocked(rec, s.workers[rec.SpecHash]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Supervisor) Status(feedID string) (StatusRecord, error) {
	clean := strings.TrimSpace(feedID)
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.feeds[clean]
	if !ok {
		return StatusRecord{}, fmt.Errorf("%w: %s", ErrFeedNotFound, clean)
	}
	return s.statusLocked(rec, s.workers[rec.SpecHash]), nil
}

func (s *Supervisor) ActiveWorkerCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, w := range s.workers {
		if w.rpc != nil || w.cancelPoll != nil {
			n++
		}
	}
	return n
}

func (s *Supervisor) Stats() (activeWorkers, activeLeases int) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.workers {
		if w.rpc != nil || w.cancelPoll != nil || w.graceTimer != nil ||
			w.state == StateRunning || w.state == StateIdleGrace {
			activeWorkers++
		}
	}
	return activeWorkers, len(s.leases)
}

func (s *Supervisor) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	var rpcs []*stdioRPCWorker
	var cancels []context.CancelFunc
	for _, w := range s.workers {
		w.runGen++
		w.graceGen++
		clearRestartTimerLocked(w)
		if w.graceTimer != nil {
			w.graceTimer.Stop()
			w.graceTimer = nil
		}
		if w.cancelPoll != nil {
			cancels = append(cancels, w.cancelPoll)
			w.cancelPoll = nil
		}
		if w.rpc != nil {
			rpcs = append(rpcs, w.rpc)
			w.rpc = nil
		}
		w.state = StateStopped
	}
	clear(s.feeds)
	clear(s.leases)
	clear(s.workers)
	clear(s.subs)
	s.mu.Unlock()

	for _, c := range cancels {
		c()
	}
	for _, rpc := range rpcs {
		rpc.Close()
	}
}

func (s *Supervisor) getOrCreateWorkerLocked(specHash string, spec bothome.FeedSpec, initState string) *managedWorker {
	if w, ok := s.workers[specHash]; ok {
		return w
	}
	w := &managedWorker{
		specHash:   specHash,
		spec:       spec,
		state:      initState,
		leases:     make(map[string]leaseEntry),
		wakeCh:     make(chan struct{}, 1),
		lastActive: s.nowFn(),
		columns:    make(map[string][]any),
	}
	s.workers[specHash] = w
	return w
}

func (s *Supervisor) detachMatchingLeasesLocked(match func(leaseEntry) (bool, bool)) ([]*stdioRPCWorker, []stateNotice) {
	type target struct {
		key       string
		immediate bool
	}
	var toDetach []target
	for k, l := range s.leases {
		if ok, imm := match(l); ok {
			toDetach = append(toDetach, target{key: k, immediate: imm})
		}
	}
	var stopped []*stdioRPCWorker
	var notices []stateNotice
	for _, t := range toDetach {
		rpc, n := s.detachLeaseLocked(t.key, t.immediate)
		if rpc != nil {
			stopped = append(stopped, rpc)
		}
		if n.specHash != "" {
			notices = append(notices, n)
		}
	}
	return stopped, notices
}

func (s *Supervisor) broadcastNotices(notices []stateNotice) {
	for _, n := range notices {
		if n.state == "" {
			continue
		}
		if len(n.feedIDs) > 0 {
			s.broadcastStateForFeeds(n.feedIDs, n.state, n.errMsg, nil)
		} else if n.specHash != "" {
			s.broadcastState(n.specHash, n.state, n.errMsg, nil)
		}
	}
}

func isWorkerLiveLocked(w *managedWorker) bool {
	return w != nil && (w.rpc != nil || w.cancelPoll != nil)
}

func (s *Supervisor) pruneWorkerIfOrphanedLocked(specHash string) {
	w, ok := s.workers[specHash]
	if !ok {
		return
	}
	if len(w.leases) > 0 || isWorkerLiveLocked(w) || w.graceTimer != nil || w.restartTimer != nil {
		return
	}
	if len(s.feedIDsForSpecHashLocked(specHash)) == 0 {
		delete(s.workers, specHash)
	}
}

func clearGraceTimerLocked(w *managedWorker) {
	if w.graceTimer != nil {
		w.graceTimer.Stop()
		w.graceTimer = nil
		w.graceGen++
	}
}

func clearRestartTimerLocked(w *managedWorker) {
	if w.restartTimer != nil {
		w.restartTimer.Stop()
		w.restartTimer = nil
	}
	w.restartGen++
}

func signalWorkerWake(w *managedWorker) {
	if w == nil || w.wakeCh == nil {
		return
	}
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

func (s *Supervisor) ensureWorkerRunningLocked(w *managedWorker, notices *[]stateNotice) []*stdioRPCWorker {
	clearGraceTimerLocked(w)
	clearRestartTimerLocked(w)
	w.autoRestartCount = 0
	w.lastActive = s.nowFn()
	if isWorkerLiveLocked(w) {
		if w.state == StateIdleGrace {
			if w.spec.Mode == bothome.FeedModeRPC && w.rpc == nil {
				w.state = StateStarting
			} else {
				w.state = StateRunning
			}
			*notices = append(*notices, stateNotice{
				specHash: w.specHash,
				feedIDs:  s.feedIDsForSpecHashLocked(w.specHash),
				state:    w.state,
			})
		}
		signalWorkerWake(w)
		return nil
	}
	evictedRPCs, evictedNotices := s.evictIfOverBudgetLocked(w.specHash)
	*notices = append(*notices, evictedNotices...)
	w.state = StateStarting
	w.pollErrCount = 0
	w.lastErr = ""
	s.startWorkerLocked(w)
	return evictedRPCs
}

func closeRPCWorkers(workers []*stdioRPCWorker) {
	for _, rpc := range workers {
		rpc.Close()
	}
}

func feedErrorState(err error) string {
	if errors.Is(err, ErrWSLDistroStopped) {
		return StateWSLStopped
	}
	return StateError
}

func (s *Supervisor) startWorkerLocked(w *managedWorker) {
	clearRestartTimerLocked(w)
	w.runGen++
	runGen := w.runGen
	w.startedAt = s.nowFn()
	w.framesInRun = 0
	ctx, cancel := context.WithCancel(context.Background())
	w.cancelPoll = cancel
	spec := w.spec
	specHash := w.specHash
	go s.runWorkerLoop(ctx, specHash, spec, w, runGen)
}

func (s *Supervisor) scheduleAutoRestartLocked(w *managedWorker) {
	if s.closed || s.opts.AutoRestartDelay <= 0 || w == nil ||
		w.spec.Mode != bothome.FeedModeRPC || w.state != StateError ||
		len(w.leases) == 0 || w.framesInRun == 0 {
		return
	}
	if !w.startedAt.IsZero() && s.nowFn().Sub(w.startedAt) >= healthyStableWindow {
		w.autoRestartCount = 0
	}
	if w.autoRestartCount >= maxAutoRestarts {
		return
	}
	shift := min(w.autoRestartCount, 4)
	delay := s.opts.AutoRestartDelay << shift
	if delay > maxAutoRestartDelay {
		delay = maxAutoRestartDelay
	}
	w.autoRestartCount++
	clearRestartTimerLocked(w)
	rGen := w.restartGen
	specHash := w.specHash
	w.restartTimer = time.AfterFunc(delay, func() {
		s.mu.Lock()
		cur, exists := s.workers[specHash]
		if s.closed || !exists || cur != w || cur.restartGen != rGen ||
			len(cur.leases) == 0 || cur.state != StateError || isWorkerLiveLocked(cur) {
			s.mu.Unlock()
			return
		}
		cur.restartTimer = nil
		var notices []stateNotice
		evictedRPCs, evictedNotices := s.evictIfOverBudgetLocked(cur.specHash)
		notices = append(notices, evictedNotices...)
		cur.state = StateStarting
		cur.pollErrCount = 0
		cur.lastErr = ""
		cur.lastActive = s.nowFn()
		s.startWorkerLocked(cur)
		notices = append(notices, stateNotice{
			specHash: cur.specHash,
			feedIDs:  s.feedIDsForSpecHashLocked(cur.specHash),
			state:    StateStarting,
		})
		s.mu.Unlock()
		closeRPCWorkers(evictedRPCs)
		s.broadcastNotices(notices)
	})
}

func (s *Supervisor) workerHasLeasesLocked(specHash string, w *managedWorker, runGen uint64) bool {
	return !s.closed && s.workers[specHash] == w && w.runGen == runGen && len(w.leases) > 0
}

func (s *Supervisor) workerHasLeases(specHash string, w *managedWorker, runGen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workerHasLeasesLocked(specHash, w, runGen)
}

func (s *Supervisor) handleRPCWorkerDone(specHash string, w *managedWorker, rpc *stdioRPCWorker, runGen uint64) {
	s.mu.Lock()
	shouldBroadcast := false
	errMsg := ""
	if cur, ok := s.workers[specHash]; ok && cur == w && w.runGen == runGen && w.rpc == rpc {
		w.runGen++
		clearGraceTimerLocked(w)
		w.rpc = nil
		w.cancelPoll = nil
		if w.state != StateStopped {
			w.state = StateError
			w.lastErr = rpc.ExitReason()
			errMsg = w.lastErr
			shouldBroadcast = true
			s.scheduleAutoRestartLocked(w)
		}
		s.pruneWorkerIfOrphanedLocked(specHash)
	}
	s.mu.Unlock()
	if shouldBroadcast {
		s.broadcastState(specHash, StateError, errMsg, nil)
	}
}

func (s *Supervisor) runWorkerPollLoop(
	ctx context.Context,
	specHash string,
	w *managedWorker,
	runGen uint64,
	interval time.Duration,
	rpc *stdioRPCWorker,
	onWake func(),
	onTick func() bool,
) {
	var rpcDone <-chan struct{}
	if rpc != nil {
		rpcDone = rpc.Done()
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	timerC := timer.C
	parked := false

	for {
		if !parked && !s.workerHasLeases(specHash, w, runGen) {
			timer.Stop()
			timerC = nil
			parked = true
		}
		select {
		case <-ctx.Done():
			if rpc != nil {
				rpc.Close()
			}
			return
		case <-rpcDone:
			s.handleRPCWorkerDone(specHash, w, rpc, runGen)
			return
		case <-w.wakeCh:
			if parked && s.workerHasLeases(specHash, w, runGen) {
				if onWake != nil {
					onWake()
				}
				timer.Reset(interval)
				timerC = timer.C
				parked = false
			}
		case <-timerC:
			if !onTick() {
				return
			}
			timer.Reset(interval)
		}
	}
}

func (s *Supervisor) runWorkerLoop(ctx context.Context, specHash string, spec bothome.FeedSpec, w *managedWorker, runGen uint64) {
	interval := time.Duration(spec.IntervalMS) * time.Millisecond
	if interval <= 0 {
		interval = time.Duration(bothome.DefaultFeedIntervalMS) * time.Millisecond
	}

	if spec.Mode == bothome.FeedModePull {
		s.runPullTick(ctx, specHash, spec, w, runGen)
		s.runWorkerPollLoop(
			ctx, specHash, w, runGen, interval, nil,
			func() { s.runPullTick(ctx, specHash, spec, w, runGen) },
			func() bool {
				if s.workerHasLeases(specHash, w, runGen) {
					s.runPullTick(ctx, specHash, spec, w, runGen)
				}
				return true
			},
		)
		return
	}

	rpc, err := startStdioRPCWorker(ctx, spec, s.isWSLRunning, func(frame workerFrame) {
		s.onWorkerFrameForRun(specHash, runGen, frame)
	})
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		state := feedErrorState(err)
		s.mu.Lock()
		shouldBroadcast := false
		if cur, ok := s.workers[specHash]; ok && cur == w && w.runGen == runGen && w.state != StateStopped {
			w.runGen++
			clearGraceTimerLocked(w)
			w.state = state
			w.lastErr = err.Error()
			w.cancelPoll = nil
			s.pruneWorkerIfOrphanedLocked(specHash)
			shouldBroadcast = true
		}
		s.mu.Unlock()
		if shouldBroadcast {
			s.broadcastState(specHash, state, err.Error(), nil)
		}
		return
	}

	s.mu.Lock()
	if s.closed || s.workers[specHash] != w || w.runGen != runGen || ctx.Err() != nil {
		s.mu.Unlock()
		rpc.Close()
		return
	}
	w.rpc = rpc
	w.lastErr = ""
	s.mu.Unlock()

	readyWait := time.NewTimer(3 * time.Second)
	select {
	case <-rpc.Ready():
	case <-rpc.Done():
	case <-ctx.Done():
	case <-readyWait.C:
	}
	readyWait.Stop()

	if ctx.Err() == nil && !rpc.closed.Load() {
		s.mu.Lock()
		broadcastRunning := false
		if cur, ok := s.workers[specHash]; ok && cur == w && w.runGen == runGen && w.rpc == rpc && w.state == StateStarting {
			if len(w.leases) > 0 || w.graceTimer == nil {
				w.state = StateRunning
				broadcastRunning = true
			}
		}
		s.mu.Unlock()
		if broadcastRunning {
			s.broadcastState(specHash, StateRunning, "", nil)
		}
		if frame, perr := rpc.Poll(ctx, 0); perr == nil {
			s.onWorkerFrameForRun(specHash, runGen, frame)
		} else if s.recordPollError(ctx, specHash, w, rpc, runGen, perr) {
			rpc.Close()
			return
		}
	}

	s.runWorkerPollLoop(ctx, specHash, w, runGen, interval, rpc, nil, func() bool {
		s.mu.Lock()
		hasLeases := s.workerHasLeasesLocked(specHash, w, runGen)
		seq := w.lastSeq
		s.mu.Unlock()
		if !hasLeases {
			return true
		}
		if frame, perr := rpc.Poll(ctx, seq); perr == nil {
			s.onWorkerFrameForRun(specHash, runGen, frame)
		} else if s.recordPollError(ctx, specHash, w, rpc, runGen, perr) {
			rpc.Close()
			return false
		}
		return true
	})
}

func (s *Supervisor) recordPollError(
	ctx context.Context,
	specHash string,
	w *managedWorker,
	rpc *stdioRPCWorker,
	runGen uint64,
	perr error,
) bool {
	if perr == nil || ctx.Err() != nil || rpc.closed.Load() {
		return false
	}
	errMsg := firstNonEmpty(perr.Error(), rpc.LastStderr())
	s.mu.Lock()
	cur, ok := s.workers[specHash]
	if !ok || cur != w || w.runGen != runGen || w.rpc != rpc || w.state == StateStopped {
		s.mu.Unlock()
		return false
	}
	w.pollErrCount++
	w.lastErr = errMsg
	abort := w.pollErrCount >= maxConsecutivePollErrors
	if abort {
		w.runGen++
		clearGraceTimerLocked(w)
		w.state = StateError
		w.rpc = nil
		w.cancelPoll = nil
		s.scheduleAutoRestartLocked(w)
		s.pruneWorkerIfOrphanedLocked(specHash)
	}
	s.mu.Unlock()
	if abort {
		s.broadcastState(specHash, StateError, errMsg, nil)
	}
	return abort
}

func (s *Supervisor) runPullTick(ctx context.Context, specHash string, spec bothome.FeedSpec, w *managedWorker, runGen uint64) {
	frame, err := runPullOnce(ctx, spec, s.isWSLRunning)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		state := feedErrorState(err)
		s.mu.Lock()
		shouldBroadcast := false
		if cur, ok := s.workers[specHash]; ok && cur == w && w.runGen == runGen && w.state != StateStopped {
			w.state = state
			w.lastErr = err.Error()
			shouldBroadcast = true
		}
		s.mu.Unlock()
		if shouldBroadcast {
			s.broadcastState(specHash, state, err.Error(), nil)
		}
		return
	}
	s.onWorkerFrameForRun(specHash, runGen, frame)
}

func (s *Supervisor) onWorkerFrame(specHash string, frame workerFrame) {
	s.onWorkerFrameForRun(specHash, 0, frame)
}

func (s *Supervisor) onWorkerFrameForRun(specHash string, runGen uint64, frame workerFrame) {
	s.mu.Lock()
	w, ok := s.workers[specHash]
	if !ok || s.closed || w.state == StateStopped {
		s.mu.Unlock()
		return
	}
	if runGen != 0 && w.runGen != runGen {
		s.mu.Unlock()
		return
	}
	if !isWorkerLiveLocked(w) {
		s.mu.Unlock()
		return
	}
	if w.spec.Mode != bothome.FeedModePull && (w.state == StateError || w.state == StateWSLStopped) {
		s.mu.Unlock()
		return
	}
	w.pollErrCount = 0
	w.lastErr = ""
	w.framesInRun++
	if len(w.leases) > 0 || w.graceTimer == nil {
		w.state = StateRunning
	}
	curState := w.state
	s.ingestFrameLocked(w, frame)
	feedIDs := s.feedIDsForSpecHashLocked(specHash)
	snaps := make(map[string]Snapshot, len(feedIDs))
	for _, id := range feedIDs {
		snaps[id] = buildSnapshotLocked(id, w, nil)
	}
	subs := make([]func(Event), 0, len(s.subs))
	for _, fn := range s.subs {
		subs = append(subs, fn)
	}
	s.mu.Unlock()

	for _, id := range feedIDs {
		snap := snaps[id]
		ev := Event{Type: "snapshot", FeedID: id, State: curState, Snapshot: &snap}
		for _, fn := range subs {
			fn(ev)
		}
	}
}

func (s *Supervisor) broadcastState(specHash, state, errMsg string, snap *Snapshot) {
	s.mu.Lock()
	feedIDs := s.feedIDsForSpecHashLocked(specHash)
	subs := make([]func(Event), 0, len(s.subs))
	for _, fn := range s.subs {
		subs = append(subs, fn)
	}
	s.mu.Unlock()
	for _, id := range feedIDs {
		ev := Event{Type: "state", FeedID: id, State: state, Snapshot: snap, Error: errMsg}
		for _, fn := range subs {
			fn(ev)
		}
	}
}

func (s *Supervisor) broadcastStateForFeeds(feedIDs []string, state, errMsg string, snap *Snapshot) {
	if len(feedIDs) == 0 {
		return
	}
	s.mu.Lock()
	subs := make([]func(Event), 0, len(s.subs))
	for _, fn := range s.subs {
		subs = append(subs, fn)
	}
	s.mu.Unlock()
	for _, id := range feedIDs {
		ev := Event{Type: "state", FeedID: id, State: state, Snapshot: snap, Error: errMsg}
		for _, fn := range subs {
			fn(ev)
		}
	}
}

func (s *Supervisor) ingestFrameLocked(w *managedWorker, frame workerFrame) {
	now := s.nowFn()
	if frame.Seq > w.lastSeq {
		w.lastSeq = frame.Seq
	} else {
		w.lastSeq++
	}
	w.updatedAt = now
	w.lastActive = now
	w.latestData = frame.Data
	if frame.Metrics != nil {
		w.latest = maps.Clone(frame.Metrics)
	} else if m, ok := frame.Data.(map[string]any); ok {
		w.latest = maps.Clone(m)
	}
	label := now.Format("15:04:05")
	w.labels = append(w.labels, label)
	for k, v := range w.latest {
		if f, ok := asMetricFloat(v); ok {
			w.columns[k] = append(w.columns[k], f)
		}
	}
	if len(w.labels) > DefaultMaxSeriesPoints {
		excess := len(w.labels) - DefaultMaxSeriesPoints
		w.labels = append([]any(nil), w.labels[excess:]...)
		for k, col := range w.columns {
			if len(col) > DefaultMaxSeriesPoints {
				colExcess := len(col) - DefaultMaxSeriesPoints
				w.columns[k] = append([]any(nil), col[colExcess:]...)
			}
		}
	}
}

func (s *Supervisor) migrateFeedLeasesLocked(
	feedID, oldHash, newHash string,
	newSpec bothome.FeedSpec,
	ephemeral bool,
) ([]*stdioRPCWorker, []stateNotice) {
	var keys []string
	for k, l := range s.leases {
		if l.FeedID == feedID && l.SpecHash == oldHash {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	sort.Strings(keys)
	var stopped []*stdioRPCWorker
	var notices []stateNotice
	var migrated []leaseEntry
	for _, k := range keys {
		l := s.leases[k]
		if oldRPC, n := s.detachLeaseLocked(k, true); oldRPC != nil || n.specHash != "" {
			if oldRPC != nil {
				stopped = append(stopped, oldRPC)
			}
			if n.specHash != "" {
				notices = append(notices, n)
			}
		}
		l.SpecHash = newHash
		l.Ephemeral = ephemeral
		migrated = append(migrated, l)
	}
	w := s.getOrCreateWorkerLocked(newHash, newSpec, StateStarting)
	for _, l := range migrated {
		s.leases[l.Key] = l
		w.leases[l.Key] = l
	}
	evictedRPCs := s.ensureWorkerRunningLocked(w, &notices)
	stopped = append(stopped, evictedRPCs...)
	return stopped, notices
}

func (s *Supervisor) detachLeaseLocked(leaseKey string, immediate bool) (*stdioRPCWorker, stateNotice) {
	l, ok := s.leases[leaseKey]
	if !ok {
		return nil, stateNotice{}
	}
	delete(s.leases, leaseKey)
	w, ok := s.workers[l.SpecHash]
	if !ok {
		return nil, stateNotice{}
	}
	delete(w.leases, leaseKey)
	if len(w.leases) > 0 {
		return nil, stateNotice{}
	}
	feedIDs := s.feedIDsForSpecHashLocked(w.specHash)
	if !isWorkerLiveLocked(w) {
		clearRestartTimerLocked(w)
		if w.graceTimer != nil {
			w.graceTimer.Stop()
			w.graceTimer = nil
			w.graceGen++
		}
		if immediate && w.state != StateStopped {
			w.state = StateStopped
			s.pruneWorkerIfOrphanedLocked(w.specHash)
			return nil, stateNotice{specHash: w.specHash, feedIDs: feedIDs, state: StateStopped}
		}
		s.pruneWorkerIfOrphanedLocked(w.specHash)
		return nil, stateNotice{}
	}
	if immediate {
		rpc := s.stopWorkerLocked(w)
		s.pruneWorkerIfOrphanedLocked(w.specHash)
		return rpc, stateNotice{specHash: w.specHash, feedIDs: feedIDs, state: StateStopped}
	}
	grace := s.opts.BoardGrace
	if l.Ephemeral {
		grace = s.opts.CanvasGrace
	}
	if w.graceTimer != nil {
		w.graceTimer.Stop()
	}
	w.graceGen++
	gen := w.graceGen
	w.state = StateIdleGrace
	signalWorkerWake(w)
	specHash := w.specHash
	w.graceTimer = time.AfterFunc(grace, func() {
		s.mu.Lock()
		cur, exists := s.workers[specHash]
		var rpc *stdioRPCWorker
		var stoppedFeedIDs []string
		stopped := false
		if exists && cur == w && cur.graceGen == gen && len(cur.leases) == 0 && cur.state == StateIdleGrace {
			stoppedFeedIDs = s.feedIDsForSpecHashLocked(specHash)
			rpc = s.stopWorkerLocked(cur)
			s.pruneWorkerIfOrphanedLocked(specHash)
			stopped = true
		}
		s.mu.Unlock()
		if rpc != nil {
			rpc.Close()
		}
		if stopped {
			s.broadcastStateForFeeds(stoppedFeedIDs, StateStopped, "", nil)
		}
	})
	return nil, stateNotice{specHash: specHash, feedIDs: feedIDs, state: StateIdleGrace}
}

func (s *Supervisor) stopWorkerLocked(w *managedWorker) *stdioRPCWorker {
	w.runGen++
	w.graceGen++
	clearRestartTimerLocked(w)
	if w.graceTimer != nil {
		w.graceTimer.Stop()
		w.graceTimer = nil
	}
	if w.cancelPoll != nil {
		w.cancelPoll()
		w.cancelPoll = nil
	}
	rpc := w.rpc
	w.rpc = nil
	w.state = StateStopped
	return rpc
}

func workerEvictionTierLocked(w *managedWorker) int {
	if len(w.leases) == 0 {
		return 0
	}
	for _, l := range w.leases {
		if !l.Ephemeral {
			return 2
		}
	}
	return 1
}

func (s *Supervisor) evictIfOverBudgetLocked(keepSpecHash string) ([]*stdioRPCWorker, []stateNotice) {
	var stopped []*stdioRPCWorker
	var notices []stateNotice
	for {
		active := 0
		var victim *managedWorker
		victimTier := 3
		for hash, w := range s.workers {
			if hash == keepSpecHash || !isWorkerLiveLocked(w) {
				continue
			}
			active++
			tier := workerEvictionTierLocked(w)
			better := victim == nil || tier < victimTier ||
				(tier == victimTier && (w.lastActive.Before(victim.lastActive) ||
					(w.lastActive.Equal(victim.lastActive) && w.specHash < victim.specHash)))
			if better {
				victim = w
				victimTier = tier
			}
		}
		if active < s.opts.MaxActiveWorkers || victim == nil {
			break
		}
		feedIDs := s.feedIDsForSpecHashLocked(victim.specHash)
		for k := range victim.leases {
			delete(s.leases, k)
		}
		clear(victim.leases)
		if rpc := s.stopWorkerLocked(victim); rpc != nil {
			stopped = append(stopped, rpc)
		}
		s.pruneWorkerIfOrphanedLocked(victim.specHash)
		notices = append(notices, stateNotice{specHash: victim.specHash, feedIDs: feedIDs, state: StateStopped})
	}
	return stopped, notices
}

func (s *Supervisor) feedIDsForSpecHashLocked(specHash string) []string {
	var out []string
	for id, rec := range s.feeds {
		if rec.SpecHash == specHash {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Supervisor) statusLocked(rec registeredFeed, w *managedWorker) StatusRecord {
	st := StatusRecord{
		ID:             rec.Spec.ID,
		Slug:           rec.Spec.Slug,
		BotID:          rec.BotID,
		OwnerSessionID: rec.Spec.OwnerSessionID,
		Scope:          rec.Scope,
		Mode:           rec.Spec.Mode,
		Activation:     rec.Spec.Activation,
		EnvID:          rec.Spec.EnvID,
		State:          StateStopped,
		SpecHash:       rec.SpecHash,
	}
	if w != nil {
		st.State = w.state
		st.LeaseCount = len(w.leases)
		st.LastSeq = w.lastSeq
		st.LastError = w.lastErr
		if w.rpc != nil {
			st.PID = w.rpc.PID()
		}
		if !w.updatedAt.IsZero() {
			st.UpdatedAt = w.updatedAt.Format("15:04:05")
		}
	}
	return st
}

func buildSnapshotLocked(feedID string, w *managedWorker, metricsFilter []string) Snapshot {
	var filterSet map[string]struct{}
	if len(metricsFilter) > 0 {
		filterSet = make(map[string]struct{}, len(metricsFilter))
		for _, k := range metricsFilter {
			if clean := strings.TrimSpace(k); clean != "" {
				filterSet[clean] = struct{}{}
			}
		}
	}
	metrics := maps.Clone(w.latest)
	if len(filterSet) > 0 && len(metrics) > 0 {
		filtered := make(map[string]any, len(filterSet))
		for k := range filterSet {
			if v, ok := metrics[k]; ok {
				filtered[k] = v
			}
		}
		metrics = filtered
	}
	cols := make(map[string]any, len(w.columns))
	for k, vals := range w.columns {
		if len(filterSet) > 0 {
			if _, ok := filterSet[k]; !ok {
				continue
			}
		}
		cols[k] = slices.Clone(vals)
	}
	updatedAt := ""
	if !w.updatedAt.IsZero() {
		updatedAt = w.updatedAt.Format("15:04:05")
	}
	return Snapshot{
		FeedID:    feedID,
		Seq:       w.lastSeq,
		Status:    w.state,
		Metrics:   metrics,
		Data:      w.latestData,
		Latest:    maps.Clone(metrics),
		Labels:    slices.Clone(w.labels),
		Columns:   cols,
		UpdatedAt: updatedAt,
		Error:     w.lastErr,
	}
}

func makeLeaseKey(clientID, leaseKind, ownerID, feedID string) string {
	return strings.TrimSpace(clientID) + "|" + strings.TrimSpace(leaseKind) + "|" +
		strings.TrimSpace(ownerID) + "|" + strings.TrimSpace(feedID)
}

func asMetricFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

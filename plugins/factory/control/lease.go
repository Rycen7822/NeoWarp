package control

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// Monotonic Boot-Epoch lease timing invariants: renew + selfFence <= ttl < ttl + grace.
const (
	DefaultLeaseTTL           = 90 * time.Second
	DefaultLeaseRenewInterval = 30 * time.Second
	DefaultLeaseSelfFence     = 60 * time.Second
	DefaultLeaseFenceGrace    = 30 * time.Second
	UnknownProcessSpace       = "unknown"
	UnixStartPrecisionMS      = int64(1000)
)

// ControllerInstanceState classifies a peer controller boot lease.
type ControllerInstanceState string

const (
	ControllerStateLive    ControllerInstanceState = "live"
	ControllerStateGrace   ControllerInstanceState = "grace"
	ControllerStateExpired ControllerInstanceState = "expired"
	ControllerStateFenced  ControllerInstanceState = "fenced"
	ControllerStateStopped ControllerInstanceState = "stopped"
)

// LeaseConfig configures Boot-Epoch lease durations and fencing callbacks.
type LeaseConfig struct {
	BootID       string
	ProcessSpace string
	PID          int
	ProcessRole  string
	TTL          time.Duration
	RenewEvery   time.Duration
	SelfFence    time.Duration
	FenceGrace   time.Duration
	Now          func() time.Time
	OnLost       func(reason string)
}

// ControllerLease owns one monotonic AUTOINCREMENT Boot-Epoch lease and its drain state.
type ControllerLease struct {
	st           *store.Store
	bootID       string
	processSpace string
	pid          int
	role         string
	ttl          time.Duration
	renewEvery   time.Duration
	selfFence    time.Duration
	fenceGrace   time.Duration
	now          func() time.Time
	onLost       func(reason string)

	mu            sync.Mutex
	epoch         int64
	expiresAtMS   int64
	draining      bool
	stopped       bool
	fenced        bool
	failingSince  time.Time
	hasFailStreak bool
}

// AcquireBootLease registers this controller once via INSERT so renewals only ever UPDATE.
func AcquireBootLease(ctx context.Context, st *store.Store, cfg LeaseConfig) (*ControllerLease, error) {
	if st == nil {
		return nil, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	ttl, renewEvery, selfFence, fenceGrace, err := resolveLeaseTiming(cfg)
	if err != nil {
		return nil, err
	}
	bootID := strings.TrimSpace(cfg.BootID)
	if bootID == "" {
		bootID = model.NewUUIDv7()
	}
	procSpace := strings.TrimSpace(cfg.ProcessSpace)
	if procSpace == "" {
		procSpace = CurrentProcessSpaceHash()
	}
	pid := cfg.PID
	if pid <= 0 {
		pid = os.Getpid()
	}
	role := strings.TrimSpace(cfg.ProcessRole)
	if role == "" {
		role = "all"
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	nowMS := nowFn().UTC().UnixMilli()
	expiresMS := nowMS + ttl.Milliseconds()

	var (
		epoch  int64
		retExp int64
	)
	err = st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		return tx.QueryRowContext(
			wctx,
			`INSERT INTO controller_instances (
			     boot_id, process_space, pid, started_at_ms, renewed_at_ms,
			     lease_expires_at_ms, process_role
			 ) VALUES (?, ?, ?, ?, ?, ?, ?)
			 RETURNING epoch, lease_expires_at_ms`,
			bootID, procSpace, pid, nowMS, nowMS, expiresMS, role,
		).Scan(&epoch, &retExp)
	})
	if err != nil {
		return nil, fmt.Errorf("acquire boot lease: %w", err)
	}

	return &ControllerLease{
		st:           st,
		bootID:       bootID,
		processSpace: procSpace,
		pid:          pid,
		role:         role,
		ttl:          ttl,
		renewEvery:   renewEvery,
		selfFence:    selfFence,
		fenceGrace:   fenceGrace,
		now:          nowFn,
		onLost:       cfg.OnLost,
		epoch:        epoch,
		expiresAtMS:  retExp,
	}, nil
}

// Epoch returns the strictly monotonic AUTOINCREMENT epoch assigned at boot.
func (l *ControllerLease) Epoch() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.epoch
}

// BootID returns the unique identifier for this controller boot instance.
func (l *ControllerLease) BootID() string {
	return l.bootID
}

// Draining reports whether graceful SxS drain has been initiated on this lease.
func (l *ControllerLease) Draining() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.draining
}

// Renew extends the lease with a pure UPDATE (zero sqlite_sequence burn) and checks fencing.
func (l *ControllerLease) Renew(ctx context.Context, holdsWork bool) (int64, error) {
	l.mu.Lock()
	if l.stopped || l.fenced {
		l.mu.Unlock()
		return 0, ErrLeaseFenced
	}
	epoch := l.epoch
	now := l.now().UTC()
	l.mu.Unlock()

	nowMS := now.UnixMilli()
	nextExpMS := nowMS + l.ttl.Milliseconds()
	holdsInt := boolToInt(holdsWork)

	var (
		retEpoch  int64
		retExpMS  int64
		fencedNow bool
	)
	err := l.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		qErr := tx.QueryRowContext(
			wctx,
			`UPDATE controller_instances
			 SET lease_expires_at_ms = CASE WHEN ? = 1 THEN ? ELSE lease_expires_at_ms END,
			     renewed_at_ms = CASE WHEN ? = 1 THEN ? ELSE renewed_at_ms END
			 WHERE boot_id = ?
			   AND epoch = ?
			   AND fenced_at_ms IS NULL
			   AND stopped_at_ms IS NULL
			 RETURNING epoch, lease_expires_at_ms`,
			holdsInt, nextExpMS, holdsInt, nowMS, l.bootID, epoch,
		).Scan(&retEpoch, &retExpMS)
		if errors.Is(qErr, sql.ErrNoRows) {
			fencedNow = true
			return nil
		}
		return qErr
	})
	if err != nil {
		return 0, l.handleRenewFailure(now, holdsWork, err)
	}
	if fencedNow {
		l.markLost("fenced")
		return 0, ErrLeaseFenced
	}

	l.mu.Lock()
	l.expiresAtMS = retExpMS
	l.hasFailStreak = false
	l.mu.Unlock()
	return retExpMS, nil
}

// BeginDrain marks this controller boot as draining for graceful SxS handoff via pure UPDATE.
func (l *ControllerLease) BeginDrain(ctx context.Context) error {
	l.mu.Lock()
	if l.stopped || l.fenced {
		l.mu.Unlock()
		return ErrLeaseFenced
	}
	epoch := l.epoch
	nowMS := l.now().UTC().UnixMilli()
	l.mu.Unlock()

	var updated int64
	err := l.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		res, err := tx.ExecContext(
			wctx,
			`UPDATE controller_instances
			 SET draining_at_ms = COALESCE(draining_at_ms, ?)
			 WHERE boot_id = ? AND epoch = ? AND fenced_at_ms IS NULL AND stopped_at_ms IS NULL`,
			nowMS, l.bootID, epoch,
		)
		if err != nil {
			return err
		}
		updated, _ = res.RowsAffected()
		return nil
	})
	if err != nil {
		return fmt.Errorf("begin lease drain: %w", err)
	}
	if updated == 0 {
		l.markLost("fenced")
		return ErrLeaseFenced
	}
	l.mu.Lock()
	l.draining = true
	l.mu.Unlock()
	return nil
}

// Stop records graceful controller shutdown so replacement boots immediately see stopped state.
func (l *ControllerLease) Stop(ctx context.Context) error {
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return nil
	}
	epoch := l.epoch
	nowMS := l.now().UTC().UnixMilli()
	l.stopped = true
	l.mu.Unlock()

	err := l.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE controller_instances
			 SET stopped_at_ms = COALESCE(stopped_at_ms, ?),
			     draining_at_ms = COALESCE(draining_at_ms, ?)
			 WHERE boot_id = ? AND epoch = ?`,
			nowMS, nowMS, l.bootID, epoch,
		)
		return err
	})
	if err != nil {
		return fmt.Errorf("stop boot lease: %w", err)
	}
	return nil
}

// ProvePeerLease inspects a peer boot's state and monotonically fences older expired peers past grace.
func (l *ControllerLease) ProvePeerLease(
	ctx context.Context,
	peerBootID string,
	touchedAtMS int64,
	readOnly bool,
) (ControllerInstanceState, error) {
	return ProveControllerInstance(
		ctx, l.st, peerBootID, touchedAtMS, l.Epoch(), l.ttl, l.fenceGrace, l.now().UTC().UnixMilli(), readOnly,
	)
}

// ProveControllerInstance evaluates a boot lease and fences strictly older epochs past TTL + grace.
func ProveControllerInstance(
	ctx context.Context,
	st *store.Store,
	peerBootID string,
	touchedAtMS int64,
	myEpoch int64,
	ttl, grace time.Duration,
	nowMS int64,
	readOnly bool,
) (ControllerInstanceState, error) {
	if st == nil {
		return "", fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	peerBootID = strings.TrimSpace(peerBootID)
	if peerBootID == "" {
		return "", fmt.Errorf("%w: peer boot_id is required", store.ErrInvalidArgument)
	}
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	if grace <= 0 {
		grace = DefaultLeaseFenceGrace
	}
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}

	var (
		peerEpoch   int64
		expiresAtMS int64
		fencedAt    sql.NullInt64
		stoppedAt   sql.NullInt64
	)
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		return tx.QueryRowContext(
			rctx,
			`SELECT epoch, lease_expires_at_ms, fenced_at_ms, stopped_at_ms
			 FROM controller_instances WHERE boot_id = ?`,
			peerBootID,
		).Scan(&peerEpoch, &expiresAtMS, &fencedAt, &stoppedAt)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read peer controller lease: %w", err)
	}

	if stoppedAt.Valid {
		return ControllerStateStopped, nil
	}
	if fencedAt.Valid {
		return ControllerStateFenced, nil
	}
	if expiresAtMS > nowMS {
		return ControllerStateLive, nil
	}

	lastAliveMS := expiresAtMS
	if touchedAtMS > 0 {
		if tExp := touchedAtMS + ttl.Milliseconds(); tExp > lastAliveMS {
			lastAliveMS = tExp
		}
	}
	graceCutoffMS := nowMS - grace.Milliseconds()
	if lastAliveMS >= graceCutoffMS {
		return ControllerStateGrace, nil
	}
	if readOnly || myEpoch <= 0 || peerEpoch >= myEpoch {
		return ControllerStateExpired, nil
	}

	touchedFloorMS := int64(0)
	if touchedAtMS > 0 {
		touchedFloorMS = touchedAtMS + ttl.Milliseconds()
	}

	var fenced bool
	err = st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var fencedBoot string
		qErr := tx.QueryRowContext(
			wctx,
			`UPDATE controller_instances
			 SET fenced_at_ms = ?, fenced_by_epoch = ?
			 WHERE boot_id = ?
			   AND fenced_at_ms IS NULL
			   AND stopped_at_ms IS NULL
			   AND epoch < ?
			   AND MAX(lease_expires_at_ms, ?) < ?
			 RETURNING boot_id`,
			nowMS, myEpoch, peerBootID, myEpoch, touchedFloorMS, graceCutoffMS,
		).Scan(&fencedBoot)
		if qErr == nil {
			fenced = true
			return nil
		}
		if errors.Is(qErr, sql.ErrNoRows) {
			var curFenced sql.NullInt64
			if err2 := tx.QueryRowContext(
				wctx,
				`SELECT fenced_at_ms FROM controller_instances WHERE boot_id = ?`,
				peerBootID,
			).Scan(&curFenced); err2 == nil && curFenced.Valid {
				fenced = true
			}
			return nil
		}
		return qErr
	})
	if err != nil {
		return "", fmt.Errorf("fence stale controller peer: %w", err)
	}
	if fenced {
		return ControllerStateFenced, nil
	}
	return ControllerStateExpired, nil
}

func (l *ControllerLease) handleRenewFailure(now time.Time, holdsWork bool, err error) error {
	l.mu.Lock()
	if !l.hasFailStreak {
		l.failingSince = now
		l.hasFailStreak = true
	}
	elapsed := now.Sub(l.failingSince)
	shouldFence := holdsWork && elapsed >= l.selfFence
	l.mu.Unlock()
	if shouldFence {
		l.markLost("lease_lost")
		return ErrLeaseFenced
	}
	return err
}

func (l *ControllerLease) markLost(reason string) {
	l.mu.Lock()
	already := l.fenced
	l.fenced = true
	cb := l.onLost
	l.mu.Unlock()
	if !already && cb != nil {
		cb(reason)
	}
}

func resolveLeaseTiming(cfg LeaseConfig) (time.Duration, time.Duration, time.Duration, time.Duration, error) {
	ttl := cfg.TTL
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	renewEvery := cfg.RenewEvery
	if renewEvery <= 0 {
		renewEvery = DefaultLeaseRenewInterval
	}
	selfFence := cfg.SelfFence
	if selfFence <= 0 {
		selfFence = DefaultLeaseSelfFence
	}
	fenceGrace := cfg.FenceGrace
	if fenceGrace <= 0 {
		fenceGrace = DefaultLeaseFenceGrace
	}
	if renewEvery+selfFence > ttl {
		return 0, 0, 0, 0, fmt.Errorf(
			"%w: lease timing invariant violated (renew+selfFence=%s > ttl=%s)",
			store.ErrInvalidArgument, renewEvery+selfFence, ttl,
		)
	}
	return ttl, renewEvery, selfFence, fenceGrace, nil
}

// OwnerVerdict classifies fail-closed process ownership proof outcomes.
type OwnerVerdict string

const (
	ProofGone       OwnerVerdict = "gone"
	ProofAlive      OwnerVerdict = "alive"
	ProofUnprovable OwnerVerdict = "unprovable"
)

// OwnerProof records the fail-closed verdict and machine-readable reason for a run owner.
type OwnerProof struct {
	Verdict OwnerVerdict
	Reason  string
}

// RunProcessStamp captures the persisted process identity of a stage run worker.
type RunProcessStamp struct {
	BootID                  string
	HostHash                string
	PID                     int
	ProcessGroupID          int
	ProcessStartedAtMS      int64
	ProcessStartedAt100ns   int64
	ProcessGroupStartedAtMS int64
	TouchedAtMS             int64
	IsolatedPIDNamespace    bool
	WindowsJobHandle        uintptr
}

// ProcessProbe abstracts OS process inspection and peer lease checks for deterministic testing.
type ProcessProbe struct {
	BootID             string
	HostHash           string
	StartPrecisionMS   int64
	PIDExists          func(pid int) (bool, error)
	ReadStartedAtMS    func(pid int) (int64, error)
	ReadStartedAt100ns func(pid int) (int64, error)
	ProcessGroupAlive  func(pgid int) (bool, error)
	WindowsJobActive   func(jobHandle uintptr, pid int) (alive bool, known bool)
	ControllerLease    func(ctx context.Context, bootID string, touchedAtMS int64) (ControllerInstanceState, error)
}

// ProveRunProcessGone proves whether a stamped process is gone; unknown evidence fails closed to ProofUnprovable.
func ProveRunProcessGone(ctx context.Context, stamp RunProcessStamp, probe ProcessProbe) OwnerProof {
	local := proveLocalProcessGone(stamp, probe)
	if local.Verdict != ProofUnprovable || stamp.BootID == "" || probe.ControllerLease == nil {
		return local
	}
	if !isCrossSpaceUnprovable(local.Reason) {
		return local
	}
	if stamp.ProcessGroupID > 0 && !(stamp.IsolatedPIDNamespace && stamp.PID == 1) {
		return local
	}

	state, err := probe.ControllerLease(ctx, stamp.BootID, stamp.TouchedAtMS)
	if err != nil {
		return local
	}
	switch state {
	case ControllerStateStopped:
		return OwnerProof{Verdict: ProofGone, Reason: "controller_stopped"}
	case ControllerStateFenced:
		return OwnerProof{Verdict: ProofGone, Reason: "controller_fenced"}
	case ControllerStateLive:
		return OwnerProof{Verdict: ProofAlive, Reason: "controller_lease_held"}
	case ControllerStateGrace:
		return OwnerProof{Verdict: ProofAlive, Reason: "controller_lease_grace"}
	default:
		return local
	}
}

func proveLocalProcessGone(stamp RunProcessStamp, probe ProcessProbe) OwnerProof {
	if stamp.BootID != "" && probe.BootID != "" && stamp.BootID == probe.BootID {
		return OwnerProof{Verdict: ProofAlive, Reason: "current_process"}
	}
	if stamp.PID <= 0 || stamp.HostHash == "" {
		return OwnerProof{Verdict: ProofUnprovable, Reason: "missing_identity"}
	}
	if stamp.HostHash == UnknownProcessSpace || probe.HostHash == "" || probe.HostHash == UnknownProcessSpace {
		return OwnerProof{Verdict: ProofUnprovable, Reason: "unknown_process_space"}
	}
	if stamp.HostHash != probe.HostHash {
		return OwnerProof{Verdict: ProofUnprovable, Reason: "different_process_space"}
	}
	if probe.PIDExists == nil {
		return OwnerProof{Verdict: ProofUnprovable, Reason: "pid_probe_unavailable"}
	}

	if stamp.WindowsJobHandle != 0 && probe.WindowsJobActive != nil {
		if alive, known := probe.WindowsJobActive(stamp.WindowsJobHandle, stamp.PID); known && alive {
			return OwnerProof{Verdict: ProofAlive, Reason: "job_object_active"}
		}
	}

	exists, err := probe.PIDExists(stamp.PID)
	if err != nil {
		return OwnerProof{Verdict: ProofUnprovable, Reason: "pid_probe_failed"}
	}

	var pidReason string
	if !exists {
		pidReason = "pid_dead"
	} else {
		order := compareObservedStart(stamp, probe, stamp.PID, stamp.ProcessStartedAtMS, stamp.ProcessStartedAt100ns)
		switch order {
		case "same":
			return OwnerProof{Verdict: ProofAlive, Reason: "pid_alive"}
		case "later":
			pidReason = "pid_reused"
		case "earlier":
			return OwnerProof{Verdict: ProofUnprovable, Reason: "pid_start_inconsistent"}
		default:
			return OwnerProof{Verdict: ProofUnprovable, Reason: "pid_start_unreadable"}
		}
	}

	if stamp.ProcessGroupID > 0 && probe.ProcessGroupAlive != nil {
		pgAlive, pgErr := probe.ProcessGroupAlive(stamp.ProcessGroupID)
		if pgErr != nil {
			return OwnerProof{Verdict: ProofUnprovable, Reason: "process_group_unreadable"}
		}
		if pgAlive {
			leaderExists, lErr := probe.PIDExists(stamp.ProcessGroupID)
			if lErr != nil {
				return OwnerProof{Verdict: ProofUnprovable, Reason: "process_group_ambiguous"}
			}
			if !leaderExists {
				return OwnerProof{Verdict: ProofAlive, Reason: "process_group_alive"}
			}
			recordedMS := stamp.ProcessGroupStartedAtMS
			recorded100ns := int64(0)
			if stamp.ProcessGroupID == stamp.PID {
				recordedMS = stamp.ProcessStartedAtMS
				recorded100ns = stamp.ProcessStartedAt100ns
			}
			order := compareObservedStart(stamp, probe, stamp.ProcessGroupID, recordedMS, recorded100ns)
			switch order {
			case "same":
				return OwnerProof{Verdict: ProofAlive, Reason: "process_group_alive"}
			case "later":
			default:
				return OwnerProof{Verdict: ProofUnprovable, Reason: "process_group_ambiguous"}
			}
		}
	}

	return OwnerProof{Verdict: ProofGone, Reason: pidReason}
}

func compareObservedStart(
	_ RunProcessStamp,
	probe ProcessProbe,
	pid int,
	recordedMS int64,
	recorded100ns int64,
) string {
	if recorded100ns > 0 && probe.ReadStartedAt100ns != nil {
		observed, err := probe.ReadStartedAt100ns(pid)
		if err != nil || observed <= 0 {
			return "unknown"
		}
		if observed == recorded100ns {
			return "same"
		}
		if observed > recorded100ns {
			return "later"
		}
		return "earlier"
	}
	if recordedMS <= 0 || probe.ReadStartedAtMS == nil {
		return "unknown"
	}
	observedMS, err := probe.ReadStartedAtMS(pid)
	if err != nil || observedMS <= 0 {
		return "unknown"
	}
	precision := probe.StartPrecisionMS
	if precision <= 0 {
		precision = UnixStartPrecisionMS
	}
	diff := observedMS - recordedMS
	if diff >= precision {
		return "later"
	}
	if diff <= -precision {
		return "earlier"
	}
	return "same"
}

func isCrossSpaceUnprovable(reason string) bool {
	return reason == "different_process_space" || reason == "unknown_process_space"
}

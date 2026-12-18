package checkpoints

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

const maxTimeoutTrackerEntries = 128

// TimeoutTracker suppresses checkpoint capture for TimeoutCooldown after
// TimeoutStreakThreshold consecutive capture timeouts on the same workspace.
type TimeoutTracker struct {
	mu       sync.Mutex
	cooldown time.Duration
	entries  map[string]*timeoutEntry
	order    []string
}

type timeoutEntry struct {
	count  int
	lastAt time.Time
}

// NewTimeoutTracker creates a TimeoutTracker with the given cooldown (default 5m).
func NewTimeoutTracker(cooldown time.Duration) *TimeoutTracker {
	if cooldown <= 0 {
		cooldown = TimeoutCooldown
	}
	return &TimeoutTracker{
		cooldown: cooldown,
		entries:  make(map[string]*timeoutEntry),
	}
}

// ShouldSkip reports whether key is currently in timeout cooldown. Once cooldown elapses,
// it lowers the streak by 1 to allow a single bounded recovery probe.
func (t *TimeoutTracker) ShouldSkip(key string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[key]
	if !ok || e.count < TimeoutStreakThreshold {
		return false
	}
	if now.Sub(e.lastAt) >= t.cooldown {
		e.count = TimeoutStreakThreshold - 1
		e.lastAt = now
		return false
	}
	return true
}

// NoteTimeout increments the consecutive timeout streak for key.
func (t *TimeoutTracker) NoteTimeout(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.entries[key]; ok {
		e.count++
		e.lastAt = now
		t.removeOrder(key)
		t.order = append(t.order, key)
		return
	}
	for len(t.order) >= maxTimeoutTrackerEntries {
		oldest := t.order[0]
		t.order = t.order[1:]
		delete(t.entries, oldest)
	}
	t.entries[key] = &timeoutEntry{count: 1, lastAt: now}
	t.order = append(t.order, key)
}

// Clear resets the timeout streak for key after a non-timeout attempt.
func (t *TimeoutTracker) Clear(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.entries, key)
	t.removeOrder(key)
}

func (t *TimeoutTracker) removeOrder(key string) {
	for i, k := range t.order {
		if k == key {
			t.order = append(t.order[:i], t.order[i+1:]...)
			return
		}
	}
}

// ServiceOptions configures a SQLite-backed checkpoint Service.
type ServiceOptions struct {
	DB            *sql.DB
	Now           func() time.Time
	CaptureBudget time.Duration
	Cooldown      time.Duration
	Runner        GitRunner
	BackupParent  string
	FailRollback  func(relPath string) error
}

// Service manages checkpoint budgets, SQLite metadata in chat_rewind_checkpoints,
// workspace restore serialization, and safe file capture/restoration.
type Service struct {
	db            *sql.DB
	nowFn         func() time.Time
	captureBudget time.Duration
	runner        GitRunner
	backupParent  string
	failRollback  func(relPath string) error
	timeouts      *TimeoutTracker

	dbMu sync.Mutex
	wsMu sync.Mutex
	ws   map[string]*sync.Mutex
}

// NewService creates a checkpoint Service over a migrated v2 SQLite DB.
func NewService(opts ServiceOptions) (*Service, error) {
	if opts.DB == nil {
		return nil, fmt.Errorf("%w: db is required", ErrInvalidArgument)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	budget := opts.CaptureBudget
	if budget <= 0 {
		budget = DefaultCaptureBudget
	}
	return &Service{
		db:            opts.DB,
		nowFn:         nowFn,
		captureBudget: budget,
		runner:        opts.Runner,
		backupParent:  opts.BackupParent,
		failRollback:  opts.FailRollback,
		timeouts:      NewTimeoutTracker(opts.Cooldown),
		ws:            make(map[string]*sync.Mutex),
	}, nil
}

// CaptureRequest describes a pre-turn baseline checkpoint capture.
type CaptureRequest struct {
	SessionID         string
	ItemID            string
	CWD               string
	WSLDistro         string
	IncludeSubmodules bool
}

// CaptureTurnBaseline captures a pre-turn checkpoint under the 5s capture budget,
// enforcing timeout cooldown, 6-status SQLite tracking, and 30 ready / 50 total caps.
func (s *Service) CaptureTurnBaseline(ctx context.Context, req CaptureRequest) (CheckpointRow, error) {
	if req.SessionID == "" || req.ItemID == "" || req.CWD == "" {
		return CheckpointRow{}, ErrInvalidArgument
	}
	lockKey := workspaceKey(req.CWD, req.WSLDistro)
	wsLock := s.workspaceMutex(lockKey)
	wsLock.Lock()
	defer wsLock.Unlock()

	now := s.nowFn().UTC()
	ref := TurnCheckpointRef(req.SessionID, req.ItemID)
	row := CheckpointRow{
		SessionID:     req.SessionID,
		ItemID:        req.ItemID,
		CheckpointRef: ref,
		CWD:           req.CWD,
		WSLDistro:     req.WSLDistro,
		Status:        StatusCapturing,
		CapturedAt:    now,
	}

	if s.timeouts.ShouldSkip(lockKey, now) {
		row.Status = StatusError
		if err := s.SaveRow(ctx, row); err != nil {
			return row, err
		}
		_ = s.PruneExcess(ctx, req.SessionID)
		return row, nil
	}

	if err := s.SaveRow(ctx, row); err != nil {
		if ctx.Err() != nil {
			s.cleanupCapturingRow(ctx, req.SessionID, req.ItemID)
		}
		return row, err
	}

	capCtx, cancel := context.WithTimeout(ctx, s.captureBudget)
	defer cancel()

	res, err := CaptureGitCheckpoint(
		capCtx,
		GitTarget{CWD: req.CWD, WSLDistro: req.WSLDistro, Runner: s.runner},
		ref,
		CaptureOptions{IncludeSubmodules: req.IncludeSubmodules},
	)
	if err != nil {
		if ctx.Err() != nil {
			s.cleanupCapturingRow(ctx, req.SessionID, req.ItemID)
			return row, ctx.Err()
		}
		switch {
		case errors.Is(err, ErrNotGitRepo):
			s.timeouts.Clear(lockKey)
			row.Status = StatusMissing
		case isTimeoutErr(err) || errors.Is(capCtx.Err(), context.DeadlineExceeded):
			s.timeouts.NoteTimeout(lockKey, s.nowFn().UTC())
			row.Status = StatusError
		default:
			s.timeouts.Clear(lockKey)
			row.Status = StatusError
		}
		_ = s.SaveRow(ctx, row)
		_ = s.PruneExcess(ctx, req.SessionID)
		return row, err
	}

	s.timeouts.Clear(lockKey)
	row.Status = StatusReady
	row.GitCommonDir = res.GitCommonDir
	row.CapturedAt = s.nowFn().UTC()
	if err := s.SaveRow(ctx, row); err != nil {
		if ctx.Err() != nil {
			s.cleanupCapturingRow(ctx, req.SessionID, req.ItemID)
		}
		return row, err
	}
	_ = s.PruneExcess(ctx, req.SessionID)
	return row, nil
}

// SaveRow inserts or updates a row in chat_rewind_checkpoints.
func (s *Service) SaveRow(ctx context.Context, row CheckpointRow) error {
	if row.CapturedAt.IsZero() {
		row.CapturedAt = s.nowFn().UTC()
	}
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chat_rewind_checkpoints (
			session_id, item_id, checkpoint_ref, cwd, wsl_distro, git_common_dir, status, captured_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, item_id) DO UPDATE SET
			checkpoint_ref = excluded.checkpoint_ref,
			cwd = excluded.cwd,
			wsl_distro = excluded.wsl_distro,
			git_common_dir = excluded.git_common_dir,
			status = excluded.status,
			captured_at = excluded.captured_at`,
		row.SessionID, row.ItemID, row.CheckpointRef, row.CWD,
		nullableStr(row.WSLDistro), nullableStr(row.GitCommonDir),
		string(row.Status), journal.FormatTime(row.CapturedAt),
	)
	return err
}

// GetRow fetches a single chat_rewind_checkpoints row for (sessionID, itemID).
func (s *Service) GetRow(ctx context.Context, sessionID, itemID string) (CheckpointRow, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT session_id, item_id, checkpoint_ref, cwd, COALESCE(wsl_distro, ''),
		       COALESCE(git_common_dir, ''), status, captured_at
		FROM chat_rewind_checkpoints
		WHERE session_id = ? AND item_id = ?`, sessionID, itemID)
	var out CheckpointRow
	var statusRaw, capRaw string
	err := row.Scan(
		&out.SessionID, &out.ItemID, &out.CheckpointRef, &out.CWD,
		&out.WSLDistro, &out.GitCommonDir, &statusRaw, &capRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return CheckpointRow{}, false, nil
	}
	if err != nil {
		return CheckpointRow{}, false, err
	}
	out.Status = Status(statusRaw)
	out.CapturedAt = journal.ParseTime(capRaw)
	return out, true, nil
}

// ListRows returns all checkpoint rows for sessionID ordered newest-first.
func (s *Service) ListRows(ctx context.Context, sessionID string) ([]CheckpointRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT session_id, item_id, checkpoint_ref, cwd, COALESCE(wsl_distro, ''),
		       COALESCE(git_common_dir, ''), status, captured_at
		FROM chat_rewind_checkpoints
		WHERE session_id = ?
		ORDER BY captured_at DESC, item_id DESC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CheckpointRow
	for rows.Next() {
		var r CheckpointRow
		var statusRaw, capRaw string
		if err := rows.Scan(
			&r.SessionID, &r.ItemID, &r.CheckpointRef, &r.CWD,
			&r.WSLDistro, &r.GitCommonDir, &statusRaw, &capRaw,
		); err != nil {
			return nil, err
		}
		r.Status = Status(statusRaw)
		r.CapturedAt = journal.ParseTime(capRaw)
		out = append(out, r)
	}
	return out, rows.Err()
}

// CheckAvailability performs a read-only preflight check for restoring itemID's checkpoint.
func (s *Service) CheckAvailability(
	ctx context.Context,
	sessionID, itemID string,
	busyCheck WorkspaceBusyCheck,
) Availability {
	row, found, err := s.GetRow(ctx, sessionID, itemID)
	if err != nil {
		return Availability{CanRestoreFiles: false, Reason: "checkpoint-unavailable"}
	}
	if !found {
		return Availability{CanRestoreFiles: false, Reason: "no-checkpoint"}
	}
	if row.Status != StatusReady {
		return Availability{CanRestoreFiles: false, Reason: unavailableReasonForStatus(row.Status)}
	}
	if busyCheck != nil {
		busy, err := busyCheck(ctx, row.CWD, row.WSLDistro, sessionID)
		if err != nil || busy {
			return Availability{CanRestoreFiles: false, Reason: "workspace-busy"}
		}
	}
	checkCtx, cancel := context.WithTimeout(ctx, DefaultCleanupTimeout)
	defer cancel()
	exists, err := HasGitCheckpointRef(
		checkCtx,
		GitTarget{CWD: row.CWD, WSLDistro: row.WSLDistro, Runner: s.runner},
		row.CheckpointRef,
	)
	if err != nil || !exists {
		return Availability{CanRestoreFiles: false, Reason: "checkpoint-unavailable"}
	}
	return Availability{CanRestoreFiles: true}
}

// RestoreForRewind restores disk files for a live rewind under the workspace lock,
// backing up modified paths via RawWorkspaceBackup and rolling back on failure.
func (s *Service) RestoreForRewind(
	ctx context.Context,
	sessionID, itemID, operationID string,
	busyCheck WorkspaceBusyCheck,
) RestoreOutcome {
	row, found, err := s.GetRow(ctx, sessionID, itemID)
	if err != nil || !found || row.Status != StatusReady {
		return RestoreOutcome{OK: false, Reason: "checkpoint-unavailable"}
	}
	wsLock := s.workspaceMutex(workspaceKey(row.CWD, row.WSLDistro))
	wsLock.Lock()
	defer wsLock.Unlock()

	if busyCheck != nil {
		busy, err := busyCheck(ctx, row.CWD, row.WSLDistro, sessionID)
		if err != nil || busy {
			return RestoreOutcome{OK: false, Reason: "workspace-busy"}
		}
	}

	parent := s.backupParent
	if parent == "" {
		if row.WSLDistro != "" {
			parent = wslHostPath(row.WSLDistro, row.GitCommonDir)
			if parent == "" {
				parent = os.TempDir()
			}
		} else if row.GitCommonDir != "" {
			parent = row.GitCommonDir
		} else {
			parent = os.TempDir()
		}
	}
	backup, err := CreateRawBackup(parent, operationID)
	if err != nil && s.backupParent == "" && parent != os.TempDir() {
		backup, err = CreateRawBackup(os.TempDir(), operationID)
	}
	if err != nil {
		return RestoreOutcome{OK: false, Reason: "restore-failed"}
	}
	backup.hookFail = s.failRollback
	defer func() { _ = backup.Cleanup() }()

	restoreCtx, cancel := context.WithTimeout(ctx, DefaultRestoreTimeout)
	defer cancel()
	ok, err := RestoreGitCheckpoint(
		restoreCtx,
		GitTarget{CWD: row.CWD, WSLDistro: row.WSLDistro, Runner: s.runner},
		row.CheckpointRef,
		RestoreOptions{IncludeSubmodules: true, Backup: backup},
	)
	if err == nil && ok {
		return RestoreOutcome{OK: true}
	}
	failed, _ := backup.Rollback()
	reason := "restore-failed"
	if errors.Is(err, ErrConcurrentModification) {
		reason = "workspace-modified"
	} else if !ok && err == nil {
		reason = "checkpoint-unavailable"
	}
	return RestoreOutcome{
		OK:                 false,
		Reason:             reason,
		RollbackIncomplete: failed > 0,
	}
}

// MarkStale transitions a checkpoint row to stale so it cannot be restored accidentally.
func (s *Service) MarkStale(ctx context.Context, sessionID, itemID string) error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		UPDATE chat_rewind_checkpoints SET status = ? WHERE session_id = ? AND item_id = ?`,
		string(StatusStale), sessionID, itemID,
	)
	return err
}

// PruneExcess enforces MaxReadyPerSession (30) and MaxTotalPerSession (50) by marking
// oldest excess rows deleting, deleting their Git refs, and removing the rows.
func (s *Service) PruneExcess(ctx context.Context, sessionID string) error {
	rows, err := s.ListRows(ctx, sessionID)
	if err != nil {
		return err
	}
	var toDelete []CheckpointRow
	readyCount := 0
	for i, r := range rows {
		if r.Status == StatusReady {
			readyCount++
			if readyCount > MaxReadyPerSession {
				toDelete = append(toDelete, r)
				continue
			}
		}
		if i >= MaxTotalPerSession {
			toDelete = append(toDelete, r)
		}
	}
	if len(toDelete) == 0 {
		return nil
	}
	return s.deleteRows(ctx, toDelete)
}

// PruneAfterRewind removes checkpoint rows and Git refs belonging to discarded item IDs.
func (s *Service) PruneAfterRewind(ctx context.Context, sessionID string, removedItemIDs []string) error {
	if len(removedItemIDs) == 0 {
		return nil
	}
	removed := make(map[string]bool, len(removedItemIDs))
	for _, id := range removedItemIDs {
		removed[id] = true
	}
	rows, err := s.ListRows(ctx, sessionID)
	if err != nil {
		return err
	}
	var doomed []CheckpointRow
	for _, r := range rows {
		if removed[r.ItemID] {
			doomed = append(doomed, r)
		}
	}
	return s.deleteRows(ctx, doomed)
}

// DeleteSessionCheckpoints marks all checkpoint rows for sessionID deleting and removes their refs.
func (s *Service) DeleteSessionCheckpoints(ctx context.Context, sessionID string) error {
	rows, err := s.ListRows(ctx, sessionID)
	if err != nil {
		return err
	}
	return s.deleteRows(ctx, rows)
}

// DrainDeleting finishes cleanup for any rows left in status='deleting' after a crash.
func (s *Service) DrainDeleting(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT session_id, item_id, checkpoint_ref, cwd, COALESCE(wsl_distro, ''),
		       COALESCE(git_common_dir, ''), status, captured_at
		FROM chat_rewind_checkpoints
		WHERE status = ?
		ORDER BY captured_at ASC`, string(StatusDeleting))
	if err != nil {
		return err
	}
	defer rows.Close()
	var doomed []CheckpointRow
	for rows.Next() {
		var r CheckpointRow
		var statusRaw, capRaw string
		if err := rows.Scan(
			&r.SessionID, &r.ItemID, &r.CheckpointRef, &r.CWD,
			&r.WSLDistro, &r.GitCommonDir, &statusRaw, &capRaw,
		); err != nil {
			return err
		}
		r.Status = Status(statusRaw)
		r.CapturedAt = journal.ParseTime(capRaw)
		doomed = append(doomed, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return s.deleteRows(ctx, doomed)
}

func (s *Service) deleteRows(ctx context.Context, rows []CheckpointRow) error {
	if len(rows) == 0 {
		return nil
	}
	s.dbMu.Lock()
	for _, r := range rows {
		_, _ = s.db.ExecContext(ctx, `
			UPDATE chat_rewind_checkpoints SET status = ? WHERE session_id = ? AND item_id = ?`,
			string(StatusDeleting), r.SessionID, r.ItemID,
		)
	}
	s.dbMu.Unlock()

	type group struct {
		cwd       string
		wslDistro string
		refs      []string
	}
	groups := make(map[string]*group)
	for _, r := range rows {
		if r.Status == StatusMissing {
			continue
		}
		k := workspaceKey(r.CWD, r.WSLDistro)
		g, ok := groups[k]
		if !ok {
			g = &group{cwd: r.CWD, wslDistro: r.WSLDistro}
			groups[k] = g
		}
		g.refs = append(g.refs, r.CheckpointRef)
	}
	cleanCtx, cancel := context.WithTimeout(ctx, DefaultCleanupTimeout)
	defer cancel()
	failedGroups := make(map[string]bool)
	var firstErr error
	for k, g := range groups {
		if err := DeleteGitCheckpointRefs(
			cleanCtx, GitTarget{CWD: g.cwd, WSLDistro: g.wslDistro, Runner: s.runner}, g.refs,
		); err != nil {
			failedGroups[k] = true
			if firstErr == nil {
				firstErr = err
			}
		}
	}

	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	for _, r := range rows {
		if r.Status != StatusMissing && failedGroups[workspaceKey(r.CWD, r.WSLDistro)] {
			continue
		}
		if _, err := s.db.ExecContext(ctx, `
			DELETE FROM chat_rewind_checkpoints WHERE session_id = ? AND item_id = ?`,
			r.SessionID, r.ItemID,
		); err != nil {
			return err
		}
	}
	return firstErr
}

func (s *Service) cleanupCapturingRow(ctx context.Context, sessionID, itemID string) {
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	_, _ = s.db.ExecContext(cleanCtx, `
		DELETE FROM chat_rewind_checkpoints
		WHERE session_id = ? AND item_id = ? AND status = ?`,
		sessionID, itemID, string(StatusCapturing),
	)
}

func (s *Service) workspaceMutex(key string) *sync.Mutex {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	m, ok := s.ws[key]
	if !ok {
		m = &sync.Mutex{}
		s.ws[key] = m
	}
	return m
}

func workspaceKey(cwd, wslDistro string) string {
	if wslDistro != "" {
		return wslDistro + "\x00" + cwd
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	return "\x00" + strings.ToLower(filepath.Clean(abs))
}

func unavailableReasonForStatus(st Status) string {
	switch st {
	case StatusMissing:
		return "non-git"
	case StatusError:
		return "capture-failed"
	default:
		return "checkpoint-unavailable"
	}
}

func nullableStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

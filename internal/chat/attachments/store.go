// Package attachments implements NeoWarp's chat attachment upload store
// (UUID dirs, .part atomic commits, content-hash deduplication, bounded
// concurrency, crash-safe 7d/1h sweep GC) and realpath-contained paste recovery.
package attachments

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

const (
	// MaxConcurrentUploads bounds simultaneously open upload sessions.
	MaxConcurrentUploads = 8
	// UnclaimedMaxAge is the retention window before unclaimed committed uploads are swept.
	UnclaimedMaxAge = 7 * 24 * time.Hour
	// AbandonedPartMaxAge is the retention window before unfinished .part uploads are swept.
	AbandonedPartMaxAge = time.Hour
	// PartFileName is the temporary staging filename inside each UUID upload directory.
	PartFileName = ".upload.part"
)

var (
	// ErrInvalidArgument indicates a missing or invalid input parameter.
	ErrInvalidArgument = errors.New("attachments: invalid argument")
	// ErrTooManyUploads indicates MaxConcurrentUploads is already active.
	ErrTooManyUploads = errors.New("attachments: too many concurrent uploads")
	// ErrUploadNotFound indicates an unknown or unowned upload session.
	ErrUploadNotFound = errors.New("attachments: upload not found")
	// ErrUploadOffsetMismatch indicates a chunk arrived out of sequence.
	ErrUploadOffsetMismatch = errors.New("attachments: chunk offset mismatch")
	// ErrUploadSizeExceeded indicates a chunk exceeded the declared upload size.
	ErrUploadSizeExceeded = errors.New("attachments: upload exceeded declared size")
	// ErrUploadIncomplete indicates commit was called before all expected bytes arrived.
	ErrUploadIncomplete = errors.New("attachments: upload is incomplete")
	// ErrAttachmentExpired indicates a referenced attachment is missing or currently being swept.
	ErrAttachmentExpired = errors.New("attachments: referenced attachment expired or unavailable")
)

// CommitResult describes a committed or content-deduplicated attachment upload.
type CommitResult struct {
	UploadID     string
	Path         string
	Name         string
	ByteLength   int64
	ContentHash  string
	Deduplicated bool
}

// SweepResult summarizes directories deleted by a crash-safe GC sweep.
type SweepResult struct {
	Removed []string
}

type activeUpload struct {
	id         string
	callerKey  string
	name       string
	dir        string
	partPath   string
	file       *os.File
	expected   int64
	received   int64
	hasher     hash.Hash
	committing bool
}

// Store manages per-upload UUID directories, content-hash deduplication,
// transactional claim tracking, and crash-safe 7d/1h sweeping.
type Store struct {
	rootDir  string
	db       *sql.DB
	nowFn    func() time.Time
	maxConc  int
	renameFn func(oldPath, newPath string) error

	sweepMu       sync.RWMutex
	dbMu          sync.Mutex
	mu            sync.Mutex
	inFlight      map[string]*activeUpload
	byContentHash map[string]CommitResult
}

// StoreOptions configures an attachment Store.
type StoreOptions struct {
	RootDir       string
	DB            *sql.DB
	Now           func() time.Time
	MaxConcurrent int
}

// NewStore initializes a Store rooted at opts.RootDir backed by opts.DB.
func NewStore(opts StoreOptions) (*Store, error) {
	if strings.TrimSpace(opts.RootDir) == "" || opts.DB == nil {
		return nil, fmt.Errorf("%w: root_dir and db are required", ErrInvalidArgument)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	maxConc := opts.MaxConcurrent
	if maxConc <= 0 {
		maxConc = MaxConcurrentUploads
	}
	return &Store{
		rootDir:       filepath.Clean(opts.RootDir),
		db:            opts.DB,
		nowFn:         nowFn,
		maxConc:       maxConc,
		renameFn:      renameWithRetry,
		inFlight:      make(map[string]*activeUpload),
		byContentHash: make(map[string]CommitResult),
	}, nil
}

// RootDir returns the cleaned attachment root directory.
func (s *Store) RootDir() string {
	return s.rootDir
}

// SanitizeFilename strips path traversal and OS-reserved filename characters.
func SanitizeFilename(name string) string {
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	var b strings.Builder
	for _, r := range base {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	clean := strings.Trim(strings.TrimSpace(b.String()), ".")
	if clean == "" || clean == PartFileName {
		return "attachment.bin"
	}
	if len(clean) > 120 {
		cut := 120
		for cut > 0 && !utf8.RuneStart(clean[cut]) {
			cut--
		}
		clean = clean[:cut]
	}
	return clean
}

// StartUpload allocates a UUID directory and .upload.part staging file under the
// concurrent upload cap.
func (s *Store) StartUpload(callerKey, name string, expectedBytes int64) (string, error) {
	if callerKey == "" || expectedBytes < 0 {
		return "", fmt.Errorf("%w: callerKey and non-negative size required", ErrInvalidArgument)
	}
	safeName := SanitizeFilename(name)

	s.mu.Lock()
	if len(s.inFlight) >= s.maxConc {
		s.mu.Unlock()
		return "", ErrTooManyUploads
	}
	id, err := newUUIDv4()
	if err != nil {
		s.mu.Unlock()
		return "", err
	}
	uploadDir := filepath.Join(s.rootDir, id)
	partPath := filepath.Join(uploadDir, PartFileName)
	placeholder := &activeUpload{
		id:        id,
		callerKey: callerKey,
		name:      safeName,
		dir:       uploadDir,
		partPath:  partPath,
		expected:  expectedBytes,
		hasher:    sha256.New(),
	}
	s.inFlight[id] = placeholder
	s.mu.Unlock()

	cleanup := func() {
		s.mu.Lock()
		delete(s.inFlight, id)
		s.mu.Unlock()
		_ = os.RemoveAll(uploadDir)
	}
	if err := os.MkdirAll(uploadDir, 0o700); err != nil {
		cleanup()
		return "", err
	}
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		cleanup()
		return "", err
	}
	s.mu.Lock()
	placeholder.file = f
	s.mu.Unlock()
	return id, nil
}

// AppendChunk writes an in-order byte slice into the upload's .part file.
func (s *Store) AppendChunk(callerKey, uploadID string, offset int64, data []byte) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	up, ok := s.inFlight[uploadID]
	if !ok || up.callerKey != callerKey || up.file == nil || up.committing {
		return 0, ErrUploadNotFound
	}
	if offset != up.received {
		return up.received, ErrUploadOffsetMismatch
	}
	if up.received+int64(len(data)) > up.expected {
		return up.received, ErrUploadSizeExceeded
	}
	if len(data) > 0 {
		if _, err := up.file.Write(data); err != nil {
			return up.received, err
		}
		_, _ = up.hasher.Write(data)
		up.received += int64(len(data))
	}
	return up.received, nil
}

// CommitUpload atomically renames .upload.part to its final sanitized filename
// (with Windows sharing retry) or deduplicates against an existing stored hash.
func (s *Store) CommitUpload(ctx context.Context, callerKey, uploadID string) (CommitResult, error) {
	s.mu.Lock()
	up, ok := s.inFlight[uploadID]
	if !ok || up.callerKey != callerKey || up.file == nil || up.committing {
		s.mu.Unlock()
		return CommitResult{}, ErrUploadNotFound
	}
	if up.received != up.expected {
		s.mu.Unlock()
		return CommitResult{}, ErrUploadIncomplete
	}
	up.committing = true
	file := up.file
	up.file = nil
	contentHash := hex.EncodeToString(up.hasher.Sum(nil))
	s.mu.Unlock()

	if err := file.Sync(); err != nil {
		_ = file.Close()
		s.dropFailedUpload(up)
		return CommitResult{}, err
	}
	if err := file.Close(); err != nil {
		s.dropFailedUpload(up)
		return CommitResult{}, err
	}

	if existing, hit := s.lookupDedup(ctx, contentHash); hit {
		s.dropFailedUpload(up)
		existing.Deduplicated = true
		return existing, nil
	}

	finalPath := filepath.Join(up.dir, up.name)
	if err := s.renameFn(up.partPath, finalPath); err != nil {
		s.dropFailedUpload(up)
		return CommitResult{}, err
	}
	now := s.nowFn()
	_ = os.Chtimes(finalPath, now, now)
	_ = os.Chtimes(up.dir, now, now)
	res := CommitResult{
		UploadID:    up.id,
		Path:        finalPath,
		Name:        up.name,
		ByteLength:  up.received,
		ContentHash: contentHash,
	}
	s.mu.Lock()
	delete(s.inFlight, up.id)
	s.byContentHash[contentHash] = res
	s.mu.Unlock()
	return res, nil
}

// AbortUpload cancels an in-flight upload and removes its temporary directory.
func (s *Store) AbortUpload(callerKey, uploadID string) error {
	s.mu.Lock()
	up, ok := s.inFlight[uploadID]
	if !ok || up.callerKey != callerKey || up.committing {
		s.mu.Unlock()
		return ErrUploadNotFound
	}
	delete(s.inFlight, uploadID)
	file := up.file
	up.file = nil
	s.mu.Unlock()

	if file != nil {
		_ = file.Close()
	}
	return os.RemoveAll(up.dir)
}

// UploadBytes performs a single-shot start, append, and atomic commit.
func (s *Store) UploadBytes(ctx context.Context, callerKey, name string, data []byte) (CommitResult, error) {
	id, err := s.StartUpload(callerKey, name, int64(len(data)))
	if err != nil {
		return CommitResult{}, err
	}
	if _, err := s.AppendChunk(callerKey, id, 0, data); err != nil {
		_ = s.AbortUpload(callerKey, id)
		return CommitResult{}, err
	}
	return s.CommitUpload(ctx, callerKey, id)
}

// Claim atomically records attachment claims for sessionID after verifying each
// upload exists on disk and is not currently being swept.
func (s *Store) Claim(ctx context.Context, sessionID string, uploadIDs []string) error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.ClaimTx(ctx, tx, sessionID, uploadIDs); err != nil {
		return err
	}
	return tx.Commit()
}

// ClaimTx claims uploadIDs inside a caller-owned SQLite transaction so missing
// or swept uploads roll back the enclosing message write.
func (s *Store) ClaimTx(ctx context.Context, tx *sql.Tx, sessionID string, uploadIDs []string) error {
	if sessionID == "" {
		return fmt.Errorf("%w: session_id required", ErrInvalidArgument)
	}
	nowRaw := journal.FormatTime(s.nowFn())
	for _, id := range uploadIDs {
		if !validateUploadID(id) || s.isBeingSweptTx(ctx, tx, id) || !s.uploadStoredOnDisk(id) {
			return fmt.Errorf("%w: %s", ErrAttachmentExpired, id)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO chat_attachment_claims (upload_id, session_id, claimed_at)
			VALUES (?, ?, ?)`, id, sessionID, nowRaw,
		); err != nil {
			return err
		}
	}
	return nil
}

// Sweep executes crash-safe garbage collection: resumes interrupted sweep rows,
// removes unclaimed committed uploads older than 7d, and removes abandoned
// .upload.part directories older than 1h.
func (s *Store) Sweep(ctx context.Context) (SweepResult, error) {
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	var out SweepResult
	if err := s.pruneMissingDiskClaims(ctx); err != nil {
		return out, err
	}
	sweptIDs, err := s.listBeingSwept(ctx)
	if err != nil {
		return out, err
	}
	for _, id := range sweptIDs {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if s.isInFlight(id) {
			continue
		}
		dir, ok := s.resolveUploadDir(id)
		if !ok {
			if err := s.finishSweep(ctx, id); err != nil {
				return out, err
			}
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return out, err
		}
		s.evictDedupByID(id)
		if err := s.finishSweep(ctx, id); err != nil {
			return out, err
		}
		out.Removed = append(out.Removed, id)
	}

	entries, err := os.ReadDir(s.rootDir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	now := s.nowFn()
	nowRaw := journal.FormatTime(now)
	for _, entry := range entries {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if !entry.IsDir() {
			continue
		}
		id := entry.Name()
		if s.isInFlight(id) {
			continue
		}
		dir, ok := s.resolveUploadDir(id)
		if !ok {
			continue
		}
		stored, modTime, err := inspectUploadDir(dir)
		if err != nil {
			continue
		}
		maxAge := AbandonedPartMaxAge
		if stored {
			maxAge = UnclaimedMaxAge
		}
		if now.Sub(modTime) <= maxAge {
			continue
		}
		marked, err := s.markUnclaimedForSweep(ctx, id, nowRaw)
		if err != nil {
			return out, err
		}
		if !marked || s.isInFlight(id) {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return out, err
		}
		s.evictDedupByID(id)
		if err := s.finishSweep(ctx, id); err != nil {
			return out, err
		}
		out.Removed = append(out.Removed, id)
	}
	return out, nil
}

func (s *Store) dropFailedUpload(up *activeUpload) {
	s.mu.Lock()
	delete(s.inFlight, up.id)
	s.mu.Unlock()
	_ = os.RemoveAll(up.dir)
}

func (s *Store) isInFlight(uploadID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.inFlight[uploadID]
	return ok
}

func (s *Store) lookupDedup(ctx context.Context, hash string) (CommitResult, bool) {
	s.sweepMu.RLock()
	defer s.sweepMu.RUnlock()
	s.mu.Lock()
	existing, ok := s.byContentHash[hash]
	s.mu.Unlock()
	if !ok {
		return CommitResult{}, false
	}
	if s.isBeingSwept(ctx, existing.UploadID) {
		return CommitResult{}, false
	}
	info, err := os.Stat(existing.Path)
	if err != nil || !info.Mode().IsRegular() {
		s.mu.Lock()
		if cur, still := s.byContentHash[hash]; still && cur.UploadID == existing.UploadID {
			delete(s.byContentHash, hash)
		}
		s.mu.Unlock()
		return CommitResult{}, false
	}
	now := s.nowFn()
	if err := os.Chtimes(existing.Path, now, now); err != nil {
		return CommitResult{}, false
	}
	_ = os.Chtimes(filepath.Dir(existing.Path), now, now)
	return existing, true
}

func (s *Store) evictDedupByID(uploadID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for h, res := range s.byContentHash {
		if res.UploadID == uploadID {
			delete(s.byContentHash, h)
		}
	}
}

func (s *Store) isBeingSwept(ctx context.Context, uploadID string) bool {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM chat_attachment_sweeps WHERE upload_id = ?`, uploadID).Scan(&one)
	return err == nil
}

func (s *Store) isBeingSweptTx(ctx context.Context, tx *sql.Tx, uploadID string) bool {
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM chat_attachment_sweeps WHERE upload_id = ?`, uploadID).Scan(&one)
	return err == nil
}

func (s *Store) listBeingSwept(ctx context.Context) ([]string, error) {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT upload_id FROM chat_attachment_sweeps`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) markUnclaimedForSweep(ctx context.Context, uploadID, nowRaw string) (bool, error) {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO chat_attachment_sweeps (upload_id, started_at)
		SELECT ?, ? WHERE NOT EXISTS (
			SELECT 1 FROM chat_attachment_claims WHERE upload_id = ?
		)`, uploadID, nowRaw, uploadID,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) finishSweep(ctx context.Context, uploadID string) error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	_, err := s.db.ExecContext(ctx, `DELETE FROM chat_attachment_sweeps WHERE upload_id = ?`, uploadID)
	return err
}

func (s *Store) pruneMissingDiskClaims(ctx context.Context) error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT upload_id, session_id FROM chat_attachment_claims`)
	if err != nil {
		return err
	}
	type claimPair struct {
		uploadID  string
		sessionID string
	}
	var stale []claimPair
	for rows.Next() {
		var p claimPair
		if err := rows.Scan(&p.uploadID, &p.sessionID); err != nil {
			_ = rows.Close()
			return err
		}
		if s.isInFlight(p.uploadID) {
			continue
		}
		dir, ok := s.resolveUploadDir(p.uploadID)
		if !ok {
			stale = append(stale, p)
			continue
		}
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			stale = append(stale, p)
		}
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range stale {
		if _, err := s.db.ExecContext(ctx, `
			DELETE FROM chat_attachment_claims WHERE upload_id = ? AND session_id = ?`,
			p.uploadID, p.sessionID,
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) uploadStoredOnDisk(uploadID string) bool {
	dir, ok := s.resolveUploadDir(uploadID)
	if !ok {
		return false
	}
	stored, _, err := inspectUploadDir(dir)
	return err == nil && stored
}

func (s *Store) resolveUploadDir(uploadID string) (string, bool) {
	if !validateUploadID(uploadID) {
		return "", false
	}
	cleanRoot := filepath.Clean(s.rootDir)
	joined := filepath.Clean(filepath.Join(cleanRoot, uploadID))
	if !pathguard.IsStrictlyWithinRoot(cleanRoot, joined) {
		return "", false
	}
	return joined, true
}

func validateUploadID(uploadID string) bool {
	if uploadID == "" || uploadID == "." || uploadID == ".." {
		return false
	}
	for _, r := range uploadID {
		if r < 32 {
			return false
		}
	}
	if strings.ContainsAny(uploadID, `/\:`) {
		return false
	}
	return filepath.Base(uploadID) == uploadID && filepath.Clean(uploadID) == uploadID
}

func inspectUploadDir(dir string) (stored bool, modTime time.Time, err error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return false, time.Time{}, err
	}
	if pathguard.IsSymlinkOrReparsePoint(info) || !info.IsDir() {
		return false, time.Time{}, ErrInvalidArgument
	}
	modTime = info.ModTime().UTC()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, time.Time{}, err
	}
	for _, e := range entries {
		if e.Name() != PartFileName {
			stored = true
		}
		if fi, fErr := e.Info(); fErr == nil && fi.ModTime().UTC().After(modTime) {
			modTime = fi.ModTime().UTC()
		}
	}
	return stored, modTime, nil
}

func renameWithRetry(oldPath, newPath string) error {
	var lastErr error
	delay := 15 * time.Millisecond
	for attempt := 0; attempt < 5; attempt++ {
		if err := os.Rename(oldPath, newPath); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(delay)
		delay *= 2
	}
	return lastErr
}

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

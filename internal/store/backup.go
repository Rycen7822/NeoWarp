package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
)

var expectedCoreTables = []string{
	"schema_migrations",
	"goals",
	"tasks",
	"task_attempts",
	"leases",
	"operations",
	"outbox",
	"events",
	"sessions",
	"approvals",
	"artifacts",
	"research_specs",
	"research_runs",
	"metrics",
}

// BackupResult summarizes a consistent stop-write database backup.
type BackupResult struct {
	Path                   string    `json:"path"`
	SizeBytes              int64     `json:"size_bytes"`
	SHA256                 string    `json:"sha256"`
	SchemaVersion          int       `json:"schema_version"`
	CheckpointBusy         int       `json:"checkpoint_busy"`
	CheckpointLogFrames    int       `json:"checkpoint_log_frames"`
	CheckpointCheckpointed int       `json:"checkpoint_checkpointed"`
	CreatedAt              time.Time `json:"created_at"`
}

// BackupVerification reports the outcome of verifying a backup SQLite archive.
type BackupVerification struct {
	Path          string `json:"path"`
	SizeBytes     int64  `json:"size_bytes"`
	SHA256        string `json:"sha256"`
	SchemaVersion int    `json:"schema_version"`
	IntegrityOK   bool   `json:"integrity_ok"`
	ForeignKeysOK bool   `json:"foreign_keys_ok"`
}

// RestoreResult summarizes a verified atomic restore onto a target DB path.
type RestoreResult struct {
	BackupPath    string    `json:"backup_path"`
	TargetPath    string    `json:"target_path"`
	SizeBytes     int64     `json:"size_bytes"`
	SHA256        string    `json:"sha256"`
	SchemaVersion int       `json:"schema_version"`
	RestoredAt    time.Time `json:"restored_at"`
}

// Backup creates a stop-write consistent backup at destPath by holding the
// exclusive writer lock, running PRAGMA wal_checkpoint(TRUNCATE), executing
// VACUUM INTO a temporary file, verifying integrity/FKs/schema, and atomically
// moving the verified backup into place.
func (s *Store) Backup(ctx context.Context, destPath string) (BackupResult, error) {
	if err := ctx.Err(); err != nil {
		return BackupResult{}, err
	}
	if strings.TrimSpace(destPath) == "" {
		return BackupResult{}, fmt.Errorf("%w: backup destination path is required", ErrInvalidArgument)
	}
	absDest, err := filepath.Abs(destPath)
	if err != nil {
		return BackupResult{}, fmt.Errorf("resolve backup path %q: %w", destPath, err)
	}
	if samePathClean(absDest, s.path) {
		return BackupResult{}, fmt.Errorf("%w: backup destination cannot equal live database path",
			ErrInvalidArgument)
	}
	if err := os.MkdirAll(filepath.Dir(absDest), 0o755); err != nil {
		return BackupResult{}, fmt.Errorf("create backup directory: %w", err)
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return BackupResult{}, ErrClosed
	}

	var busy, logFrames, checkpointed int
	if err := s.writer.QueryRowContext(
		ctx, "PRAGMA wal_checkpoint(TRUNCATE);",
	).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return BackupResult{}, fmt.Errorf("%w: wal_checkpoint(TRUNCATE): %v", ErrBackupFailed, err)
	}

	tmpPath := absDest + ".backup.tmp"
	_ = os.Remove(tmpPath)
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := s.writer.ExecContext(ctx, "VACUUM INTO ?;", tmpPath); err != nil {
		return BackupResult{}, fmt.Errorf("%w: VACUUM INTO: %v", ErrBackupFailed, err)
	}

	ver, err := VerifyBackup(ctx, tmpPath)
	if err != nil {
		return BackupResult{}, fmt.Errorf("%w: %v", ErrBackupFailed, err)
	}

	if err := os.Rename(tmpPath, absDest); err != nil {
		return BackupResult{}, fmt.Errorf("%w: publish backup: %v", ErrBackupFailed, err)
	}

	return BackupResult{
		Path:                   absDest,
		SizeBytes:              ver.SizeBytes,
		SHA256:                 ver.SHA256,
		SchemaVersion:          ver.SchemaVersion,
		CheckpointBusy:         busy,
		CheckpointLogFrames:    logFrames,
		CheckpointCheckpointed: checkpointed,
		CreatedAt:              s.now(),
	}, nil
}

// VerifyBackup opens backupPath read-only and verifies SQLite integrity_check,
// foreign_key_check, supported schema_migrations version, and all 13 core tables.
func VerifyBackup(ctx context.Context, backupPath string) (BackupVerification, error) {
	if err := ctx.Err(); err != nil {
		return BackupVerification{}, err
	}
	if strings.TrimSpace(backupPath) == "" {
		return BackupVerification{}, fmt.Errorf("%w: empty backup path", ErrRestoreVerificationFailed)
	}
	absPath, err := filepath.Abs(backupPath)
	if err != nil {
		return BackupVerification{}, fmt.Errorf("%w: resolve path: %v", ErrRestoreVerificationFailed, err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return BackupVerification{}, fmt.Errorf("%w: stat backup: %v", ErrRestoreVerificationFailed, err)
	}
	if info.IsDir() || info.Size() == 0 {
		return BackupVerification{}, fmt.Errorf("%w: backup file is empty or a directory",
			ErrRestoreVerificationFailed)
	}

	dsn := buildSQLiteURI(absPath, true, 5000)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return BackupVerification{}, fmt.Errorf("%w: open backup: %v", ErrRestoreVerificationFailed, err)
	}
	db.SetMaxOpenConns(1)

	ver, verifyErr := verifySQLiteDB(ctx, db, absPath)
	closeErr := db.Close()
	if verifyErr != nil {
		return BackupVerification{}, verifyErr
	}
	if closeErr != nil {
		return BackupVerification{}, fmt.Errorf("%w: close backup: %v", ErrRestoreVerificationFailed, closeErr)
	}

	sum, sizeBytes, err := fileSHA256(absPath)
	if err != nil {
		return BackupVerification{}, fmt.Errorf("%w: hash backup: %v", ErrRestoreVerificationFailed, err)
	}
	ver.SizeBytes = sizeBytes
	ver.SHA256 = sum
	return ver, nil
}

func querySingleStrings(ctx context.Context, db *sql.DB, query string) ([]string, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func verifySQLiteDB(ctx context.Context, db *sql.DB, absPath string) (BackupVerification, error) {
	results, err := querySingleStrings(ctx, db, "PRAGMA integrity_check;")
	if err != nil {
		return BackupVerification{}, fmt.Errorf("%w: integrity_check: %v",
			ErrRestoreVerificationFailed, err)
	}
	if len(results) != 1 || !strings.EqualFold(results[0], "ok") {
		return BackupVerification{}, fmt.Errorf("%w: integrity_check failed: %v",
			ErrRestoreVerificationFailed, results)
	}

	fkRows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check;")
	if err != nil {
		return BackupVerification{}, fmt.Errorf("%w: foreign_key_check: %v",
			ErrRestoreVerificationFailed, err)
	}
	hasFKViolation := fkRows.Next()
	fkErr := fkRows.Err()
	_ = fkRows.Close()
	if fkErr != nil {
		return BackupVerification{}, fmt.Errorf("%w: foreign_key_check rows: %v",
			ErrRestoreVerificationFailed, fkErr)
	}
	if hasFKViolation {
		return BackupVerification{}, fmt.Errorf("%w: foreign_key_check reported violations",
			ErrRestoreVerificationFailed)
	}

	tableNames, err := querySingleStrings(
		ctx, db, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`,
	)
	if err != nil {
		return BackupVerification{}, fmt.Errorf("%w: inspect tables: %v",
			ErrRestoreVerificationFailed, err)
	}
	foundTables := make(map[string]bool, len(tableNames))
	for _, name := range tableNames {
		foundTables[name] = true
	}

	for _, want := range expectedCoreTables {
		if !foundTables[want] {
			return BackupVerification{}, fmt.Errorf("%w: missing required table %q",
				ErrRestoreVerificationFailed, want)
		}
	}

	var schemaVer int
	if err := db.QueryRowContext(
		ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`,
	).Scan(&schemaVer); err != nil {
		return BackupVerification{}, fmt.Errorf("%w: query schema_migrations: %v",
			ErrRestoreVerificationFailed, err)
	}
	if schemaVer < 1 {
		return BackupVerification{}, fmt.Errorf("%w: invalid schema version %d",
			ErrRestoreVerificationFailed, schemaVer)
	}
	if schemaVer > migrations.LatestVersion {
		return BackupVerification{}, fmt.Errorf("%w: %w (db=%d binary=%d)",
			ErrRestoreVerificationFailed, ErrUnsupportedSchemaVersion,
			schemaVer, migrations.LatestVersion)
	}

	return BackupVerification{
		Path:          absPath,
		SchemaVersion: schemaVer,
		IntegrityOK:   true,
		ForeignKeysOK: true,
	}, nil
}

// ErrRestoreTargetBusy is returned by Restore when targetPath is currently
// locked by an active SQLite connection or transaction.
var ErrRestoreTargetBusy = errors.New("store: restore target database is busy or locked")

// Restore safely restores a verified backup onto targetPath, failing with
// ErrRestoreTargetBusy if targetPath is locked by an active SQLite connection
// or transaction. Any stale -wal and -shm sidecars are removed, and the
// previous target file is preserved and rolled back automatically if
// post-restore verification fails.
func Restore(ctx context.Context, backupPath, targetPath string) (RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}
	if strings.TrimSpace(backupPath) == "" || strings.TrimSpace(targetPath) == "" {
		return RestoreResult{}, fmt.Errorf("%w: backupPath and targetPath are required",
			ErrInvalidArgument)
	}
	absBackup, err := filepath.Abs(backupPath)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("resolve backup path: %w", err)
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("resolve target path: %w", err)
	}
	if samePathClean(absBackup, absTarget) {
		return RestoreResult{}, fmt.Errorf("%w: backup and target paths must differ",
			ErrInvalidArgument)
	}

	srcVer, err := VerifyBackup(ctx, absBackup)
	if err != nil {
		return RestoreResult{}, err
	}

	if err := ensureTargetDBNotBusy(ctx, absTarget); err != nil {
		return RestoreResult{}, err
	}

	if err := os.MkdirAll(filepath.Dir(absTarget), 0o755); err != nil {
		return RestoreResult{}, fmt.Errorf("create target directory: %w", err)
	}

	stagedPath := absTarget + ".restore.tmp"
	_ = os.Remove(stagedPath)
	defer func() { _ = os.Remove(stagedPath) }()

	if err := copyFileSync(absBackup, stagedPath); err != nil {
		return RestoreResult{}, fmt.Errorf("stage restore file: %w", err)
	}
	stagedSum, _, err := fileSHA256(stagedPath)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("hash staged restore file: %w", err)
	}
	if stagedSum != srcVer.SHA256 {
		return RestoreResult{}, fmt.Errorf("%w: staged checksum mismatch",
			ErrRestoreVerificationFailed)
	}

	prevPath := absTarget + ".pre-restore.bak"
	stashed := make([]string, 0, 3)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(prevPath + suffix)
		src := absTarget + suffix
		if _, statErr := os.Stat(src); statErr != nil {
			continue
		}
		if err := os.Rename(src, prevPath+suffix); err != nil {
			if suffix == "" {
				return RestoreResult{}, fmt.Errorf("stash existing target db: %w", err)
			}
			_ = os.Remove(src)
			continue
		}
		stashed = append(stashed, suffix)
	}

	rollbackPrev := func() {
		for _, suffix := range stashed {
			_ = os.Rename(prevPath+suffix, absTarget+suffix)
		}
	}

	if err := os.Rename(stagedPath, absTarget); err != nil {
		rollbackPrev()
		return RestoreResult{}, fmt.Errorf("install restored db: %w", err)
	}

	postVer, err := VerifyBackup(ctx, absTarget)
	if err != nil || postVer.SHA256 != srcVer.SHA256 {
		_ = os.Remove(absTarget)
		rollbackPrev()
		if err != nil {
			return RestoreResult{}, fmt.Errorf("post-restore verification failed: %w", err)
		}
		return RestoreResult{}, fmt.Errorf("%w: post-restore checksum mismatch",
			ErrRestoreVerificationFailed)
	}

	for _, suffix := range stashed {
		_ = os.Remove(prevPath + suffix)
	}

	return RestoreResult{
		BackupPath:    absBackup,
		TargetPath:    absTarget,
		SizeBytes:     postVer.SizeBytes,
		SHA256:        postVer.SHA256,
		SchemaVersion: postVer.SchemaVersion,
		RestoredAt:    time.Now().UTC(),
	}, nil
}

func copyFileSync(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func samePathClean(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func buildRestoreProbeURI(absPath string) string {
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	q := url.Values{}
	q.Set("mode", "rw")
	q.Add("_pragma", "busy_timeout(0)")
	u := url.URL{
		Scheme:   "file",
		Path:     slashPath,
		RawQuery: q.Encode(),
	}
	return u.String()
}

func isSQLiteBusyErr(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "sqlite_busy") ||
		strings.Contains(lower, "sqlite_locked") ||
		strings.Contains(lower, "database is locked") ||
		strings.Contains(lower, "database table is locked") ||
		strings.Contains(lower, "is busy")
}

func classifyRestoreProbeErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if isSQLiteBusyErr(err) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %v", ErrRestoreTargetBusy, err)
	}
	return nil
}

func ensureTargetDBNotBusy(ctx context.Context, absTarget string) error {
	info, err := os.Stat(absTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat restore target: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("%w: restore target is a directory", ErrInvalidArgument)
	}
	if info.Size() == 0 {
		return nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	db, err := sql.Open("sqlite", buildRestoreProbeURI(absTarget))
	if err != nil {
		return classifyRestoreProbeErr(ctx, err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()

	conn, err := db.Conn(probeCtx)
	if err != nil {
		return classifyRestoreProbeErr(ctx, err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(probeCtx, "PRAGMA busy_timeout = 0;"); err != nil {
		return classifyRestoreProbeErr(ctx, err)
	}
	var lockMode string
	if err := conn.QueryRowContext(probeCtx, "PRAGMA locking_mode = EXCLUSIVE;").Scan(&lockMode); err != nil {
		return classifyRestoreProbeErr(ctx, err)
	}
	if _, err := conn.ExecContext(probeCtx, "BEGIN EXCLUSIVE;"); err != nil {
		return classifyRestoreProbeErr(ctx, err)
	}
	_, _ = conn.ExecContext(probeCtx, "ROLLBACK;")
	return nil
}

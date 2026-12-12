package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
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

	// Step 1: Flush and truncate the WAL while holding the stop-write lock.
	var busy, logFrames, checkpointed int
	if err := s.writer.QueryRowContext(
		ctx, "PRAGMA wal_checkpoint(TRUNCATE);",
	).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return BackupResult{}, fmt.Errorf("%w: wal_checkpoint(TRUNCATE): %v", ErrBackupFailed, err)
	}

	// Step 2: Produce a transactionally consistent, compacted SQLite file via VACUUM INTO.
	tmpPath := absDest + ".backup.tmp"
	_ = os.Remove(tmpPath)
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := s.writer.ExecContext(ctx, "VACUUM INTO ?;", tmpPath); err != nil {
		return BackupResult{}, fmt.Errorf("%w: VACUUM INTO: %v", ErrBackupFailed, err)
	}

	// Step 3: Independently verify backup integrity, FKs, schema version, and tables.
	ver, err := VerifyBackup(ctx, tmpPath)
	if err != nil {
		return BackupResult{}, fmt.Errorf("%w: %v", ErrBackupFailed, err)
	}

	// Step 4: Replace destination atomically.
	if err := replaceFile(tmpPath, absDest); err != nil {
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

func verifySQLiteDB(ctx context.Context, db *sql.DB, absPath string) (BackupVerification, error) {
	// 1. PRAGMA integrity_check must return a single "ok" row.
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check;")
	if err != nil {
		return BackupVerification{}, fmt.Errorf("%w: integrity_check: %v",
			ErrRestoreVerificationFailed, err)
	}
	var results []string
	for rows.Next() {
		var line string
		if scanErr := rows.Scan(&line); scanErr != nil {
			_ = rows.Close()
			return BackupVerification{}, fmt.Errorf("%w: scan integrity_check: %v",
				ErrRestoreVerificationFailed, scanErr)
		}
		results = append(results, line)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return BackupVerification{}, fmt.Errorf("%w: integrity_check rows: %v",
			ErrRestoreVerificationFailed, err)
	}
	_ = rows.Close()
	if len(results) != 1 || !strings.EqualFold(results[0], "ok") {
		return BackupVerification{}, fmt.Errorf("%w: integrity_check failed: %v",
			ErrRestoreVerificationFailed, results)
	}

	// 2. PRAGMA foreign_key_check must return zero violations.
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

	// 3. Verify all 13 core tables plus schema_migrations exist.
	tblRows, err := db.QueryContext(
		ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`,
	)
	if err != nil {
		return BackupVerification{}, fmt.Errorf("%w: inspect tables: %v",
			ErrRestoreVerificationFailed, err)
	}
	foundTables := make(map[string]bool)
	for tblRows.Next() {
		var name string
		if scanErr := tblRows.Scan(&name); scanErr != nil {
			_ = tblRows.Close()
			return BackupVerification{}, fmt.Errorf("%w: scan table name: %v",
				ErrRestoreVerificationFailed, scanErr)
		}
		foundTables[name] = true
	}
	if err := tblRows.Err(); err != nil {
		_ = tblRows.Close()
		return BackupVerification{}, fmt.Errorf("%w: table rows: %v",
			ErrRestoreVerificationFailed, err)
	}
	_ = tblRows.Close()

	for _, want := range expectedCoreTables {
		if !foundTables[want] {
			return BackupVerification{}, fmt.Errorf("%w: missing required table %q",
				ErrRestoreVerificationFailed, want)
		}
	}

	// 4. Verify schema version is known and supported by this binary.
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

// Restore safely restores a verified backup onto targetPath. The live Store
// owning targetPath must be closed before calling Restore. Any stale -wal and
// -shm sidecars are removed, and the previous target file is preserved and
// rolled back automatically if post-restore verification fails.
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

	// Step 1: Verify the backup before touching targetPath.
	srcVer, err := VerifyBackup(ctx, absBackup)
	if err != nil {
		return RestoreResult{}, err
	}

	if err := os.MkdirAll(filepath.Dir(absTarget), 0o755); err != nil {
		return RestoreResult{}, fmt.Errorf("create target directory: %w", err)
	}

	// Step 2: Copy backup to a staged temp file, fsync, and confirm SHA-256.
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

	// Step 3: Preserve any existing target DB and WAL/SHM sidecars for rollback safety.
	prevPath := absTarget + ".pre-restore.bak"
	prevWAL := prevPath + "-wal"
	prevSHM := prevPath + "-shm"
	_ = os.Remove(prevPath)
	_ = os.Remove(prevWAL)
	_ = os.Remove(prevSHM)

	hadPrev := false
	hadPrevWAL := false
	hadPrevSHM := false
	if _, statErr := os.Stat(absTarget); statErr == nil {
		if err := os.Rename(absTarget, prevPath); err != nil {
			return RestoreResult{}, fmt.Errorf("stash existing target db: %w", err)
		}
		hadPrev = true
	}
	if _, statErr := os.Stat(absTarget + "-wal"); statErr == nil {
		if err := os.Rename(absTarget+"-wal", prevWAL); err == nil {
			hadPrevWAL = true
		} else {
			_ = os.Remove(absTarget + "-wal")
		}
	}
	if _, statErr := os.Stat(absTarget + "-shm"); statErr == nil {
		if err := os.Rename(absTarget+"-shm", prevSHM); err == nil {
			hadPrevSHM = true
		} else {
			_ = os.Remove(absTarget + "-shm")
		}
	}

	rollbackPrev := func() {
		if hadPrev {
			_ = os.Rename(prevPath, absTarget)
		}
		if hadPrevWAL {
			_ = os.Rename(prevWAL, absTarget+"-wal")
		}
		if hadPrevSHM {
			_ = os.Rename(prevSHM, absTarget+"-shm")
		}
	}

	// Step 4: Move staged DB into place and re-verify.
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

	if hadPrev {
		_ = os.Remove(prevPath)
	}
	if hadPrevWAL {
		_ = os.Remove(prevWAL)
	}
	if hadPrevSHM {
		_ = os.Remove(prevSHM)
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

func replaceFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// On Windows, os.Rename cannot overwrite an existing destination file.
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(src, dst)
}

func samePathClean(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

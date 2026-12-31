package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
)

// BackupMinFreeMultiplier enforces at least 2.2x live database bytes free before VACUUM INTO.
const BackupMinFreeMultiplier = 2.2

// BackupResult summarizes a verified hot VACUUM INTO snapshot.
type BackupResult struct {
	Path      string        `json:"path"`
	Bytes     int64         `json:"bytes"`
	SHA256    string        `json:"sha256"`
	LiveBytes int64         `json:"live_bytes"`
	Duration  time.Duration `json:"duration"`
}

// SealedCopyResult summarizes a verified closed-WAL copy of a SQLite database and sidecar.
type SealedCopyResult struct {
	DBPath    string `json:"db_path"`
	WALPath   string `json:"wal_path,omitempty"`
	DBSHA256  string `json:"db_sha256"`
	WALSHA256 string `json:"wal_sha256,omitempty"`
	HasWAL    bool   `json:"has_wal"`
}

// CheckDiskSpaceForBackup verifies dir has at least 2.2x liveBytes free space.
func CheckDiskSpaceForBackup(dir string, liveBytes int64) error {
	if liveBytes < 0 {
		return fmt.Errorf("%w: negative liveBytes %d", ErrInvalidArgument, liveBytes)
	}
	freeBytes, err := FreeDiskBytes(dir)
	if err != nil {
		return err
	}
	required := uint64(math.Ceil(float64(liveBytes) * BackupMinFreeMultiplier))
	if freeBytes < required {
		return fmt.Errorf("%w: free=%d required=%d (2.2x of %d)", ErrInsufficientDiskSpace, freeBytes, required, liveBytes)
	}
	return nil
}

// BackupSnapshot creates a hot defragmented single-file snapshot via VACUUM INTO.
func (s *Store) BackupSnapshot(ctx context.Context, destPath string) (BackupResult, error) {
	if err := ctx.Err(); err != nil {
		return BackupResult{}, err
	}
	if strings.TrimSpace(destPath) == "" {
		return BackupResult{}, fmt.Errorf("%w: destination path is required", ErrInvalidArgument)
	}
	absDest, err := filepath.Abs(destPath)
	if err != nil {
		return BackupResult{}, fmt.Errorf("resolve backup destination: %w", err)
	}
	if err := rejectSourceAlias(s.path, absDest); err != nil {
		return BackupResult{}, err
	}
	destDir := filepath.Dir(absDest)
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return BackupResult{}, fmt.Errorf("create backup directory: %w", err)
	}

	s.gateMu.RLock()
	if s.closed {
		s.gateMu.RUnlock()
		return BackupResult{}, ErrClosed
	}
	s.readWG.Add(1)
	s.gateMu.RUnlock()
	defer s.readWG.Done()

	start := time.Now()
	liveBytes, err := s.estimateLiveBytes(ctx)
	if err != nil {
		return BackupResult{}, err
	}
	if err := CheckDiskSpaceForBackup(destDir, liveBytes); err != nil {
		return BackupResult{}, err
	}
	if err := CheckDiskSpaceForBackup(filepath.Dir(s.path), liveBytes); err != nil {
		return BackupResult{}, err
	}

	tmpPath := filepath.Join(destDir, fmt.Sprintf(".control-snapshot-%s.db.tmp", model.NewUUIDv7()))
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	snapDB, err := sql.Open("sqlite", buildVacuumSnapshotURI(s.path, int(DefaultBusyTimeout/time.Millisecond)))
	if err != nil {
		return BackupResult{}, fmt.Errorf("open snapshot connection: %w", err)
	}
	snapDB.SetMaxOpenConns(1)
	snapDB.SetMaxIdleConns(1)
	_, execErr := snapDB.ExecContext(ctx, "VACUUM INTO ?;", tmpPath)
	closeErr := snapDB.Close()
	if execErr != nil {
		return BackupResult{}, fmt.Errorf("vacuum into snapshot: %w", execErr)
	}
	if closeErr != nil {
		return BackupResult{}, fmt.Errorf("close snapshot connection: %w", closeErr)
	}

	if err := verifySnapshotIntegrity(ctx, tmpPath); err != nil {
		return BackupResult{}, err
	}
	fp, err := fingerprintRegularFile(tmpPath, true)
	if err != nil {
		return BackupResult{}, fmt.Errorf("fingerprint snapshot: %w", err)
	}
	if err := os.Rename(tmpPath, absDest); err != nil {
		return BackupResult{}, fmt.Errorf("commit snapshot: %w", err)
	}
	cleanupTmp = false

	return BackupResult{
		Path:      absDest,
		Bytes:     fp.size,
		SHA256:    fp.digest,
		LiveBytes: liveBytes,
		Duration:  time.Since(start),
	}, nil
}

// CopyClosedWAL copies a closed SQLite .db and optional -wal with SHA-256 verification.
func CopyClosedWAL(sourceDB, destDir string) (SealedCopyResult, error) {
	resolved, err := filepath.Abs(sourceDB)
	if err != nil {
		return SealedCopyResult{}, fmt.Errorf("resolve source db: %w", err)
	}
	absDestDir, err := filepath.Abs(destDir)
	if err != nil {
		return SealedCopyResult{}, fmt.Errorf("resolve destination dir: %w", err)
	}
	before, err := fingerprintSQLiteSet(resolved)
	if err != nil {
		return SealedCopyResult{}, err
	}
	if before.journal.exists {
		return SealedCopyResult{}, fmt.Errorf("%w: rollback journal present at %s-journal", ErrInvalidArgument, resolved)
	}
	if err := os.MkdirAll(absDestDir, 0o700); err != nil {
		return SealedCopyResult{}, fmt.Errorf("create destination dir: %w", err)
	}

	base := filepath.Base(resolved)
	dstDB := filepath.Join(absDestDir, base)
	dstWAL := dstDB + "-wal"
	if err := rejectSourceAlias(resolved, dstDB); err != nil {
		return SealedCopyResult{}, err
	}
	if err := rejectSourceAlias(resolved, dstWAL); err != nil {
		return SealedCopyResult{}, err
	}

	cleanup := func(err error) (SealedCopyResult, error) {
		_ = os.Remove(dstDB)
		_ = os.Remove(dstWAL)
		return SealedCopyResult{}, err
	}

	if err := copyExclusiveFile(resolved, dstDB); err != nil {
		return cleanup(err)
	}
	if before.wal.exists {
		if err := copyExclusiveFile(resolved+"-wal", dstWAL); err != nil {
			return cleanup(err)
		}
	}

	copiedDB, err := fingerprintRegularFile(dstDB, true)
	if err != nil {
		return cleanup(err)
	}
	if copiedDB.digest != before.db.digest {
		return cleanup(fmt.Errorf("%w: copied db sha256 mismatch", ErrSourceChanged))
	}

	var walSHA string
	if before.wal.exists {
		copiedWAL, err := fingerprintRegularFile(dstWAL, true)
		if err != nil {
			return cleanup(err)
		}
		if copiedWAL.digest != before.wal.digest {
			return cleanup(fmt.Errorf("%w: copied wal sha256 mismatch", ErrSourceChanged))
		}
		walSHA = copiedWAL.digest
	}

	after, err := fingerprintSQLiteSet(resolved)
	if err != nil {
		return cleanup(err)
	}
	if !sameSQLiteSet(before, after) {
		return cleanup(fmt.Errorf("%w: source db or wal mutated during copy", ErrSourceChanged))
	}

	res := SealedCopyResult{
		DBPath:   dstDB,
		DBSHA256: copiedDB.digest,
		HasWAL:   before.wal.exists,
	}
	if before.wal.exists {
		res.WALPath = dstWAL
		res.WALSHA256 = walSHA
	}
	return res, nil
}

func (s *Store) estimateLiveBytes(ctx context.Context) (int64, error) {
	var pageCount, pageSize int64
	err := s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		if err := tx.QueryRowContext(rctx, "PRAGMA page_count;").Scan(&pageCount); err != nil {
			return err
		}
		return tx.QueryRowContext(rctx, "PRAGMA page_size;").Scan(&pageSize)
	})
	if err != nil {
		return 0, fmt.Errorf("query live pages: %w", err)
	}
	live := pageCount * pageSize
	if info, err := os.Stat(s.path); err == nil && info.Size() > live {
		live = info.Size()
	}
	if walInfo, err := os.Stat(s.path + "-wal"); err == nil && walInfo.Size() > 0 {
		live += walInfo.Size()
	}
	if live < int64(DefaultPageSizeBytes) {
		live = int64(DefaultPageSizeBytes)
	}
	return live, nil
}

func buildVacuumSnapshotURI(absPath string, busyMs int) string {
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyMs))
	q.Add("_pragma", "temp_store(FILE)")
	q.Add("_pragma", "trusted_schema(OFF)")
	q.Add("_pragma", "mmap_size(0)")
	return formatSQLiteFileURI(absPath, q)
}

func verifySnapshotIntegrity(ctx context.Context, snapPath string) error {
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(ON)")
	q.Add("_pragma", "trusted_schema(OFF)")
	q.Add("_pragma", "mmap_size(0)")
	db, err := sql.Open("sqlite", formatSQLiteFileURI(snapPath, q))
	if err != nil {
		return fmt.Errorf("open snapshot for verification: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	var check string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check;").Scan(&check); err != nil {
		return fmt.Errorf("snapshot quick_check: %w", err)
	}
	if !strings.EqualFold(check, "ok") {
		return fmt.Errorf("snapshot quick_check failed: %s", check)
	}
	return nil
}

type fileFingerprint struct {
	exists bool
	size   int64
	mod    time.Time
	digest string
	info   os.FileInfo
}

type sqliteFileSet struct {
	db      fileFingerprint
	wal     fileFingerprint
	journal fileFingerprint
}

func fingerprintSQLiteSet(dbPath string) (sqliteFileSet, error) {
	dbFP, err := fingerprintRegularFile(dbPath, true)
	if err != nil {
		return sqliteFileSet{}, err
	}
	walFP, err := fingerprintRegularFile(dbPath+"-wal", false)
	if err != nil {
		return sqliteFileSet{}, err
	}
	if _, err := fingerprintRegularFile(dbPath+"-shm", false); err != nil {
		return sqliteFileSet{}, err
	}
	journalFP, err := fingerprintRegularFile(dbPath+"-journal", false)
	if err != nil {
		return sqliteFileSet{}, err
	}
	return sqliteFileSet{db: dbFP, wal: walFP, journal: journalFP}, nil
}

func fingerprintRegularFile(path string, required bool) (fileFingerprint, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && !required {
		return fileFingerprint{}, nil
	}
	if err != nil {
		return fileFingerprint{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fileFingerprint{}, fmt.Errorf("%w: %q must not be a symlink", ErrInvalidArgument, path)
	}
	if !info.Mode().IsRegular() {
		return fileFingerprint{}, fmt.Errorf("%w: %q must be a regular file", ErrInvalidArgument, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return fileFingerprint{}, err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fileFingerprint{}, err
	}
	return fileFingerprint{
		exists: true,
		size:   info.Size(),
		mod:    info.ModTime(),
		digest: hex.EncodeToString(h.Sum(nil)),
		info:   info,
	}, nil
}

func sameSQLiteSet(a, b sqliteFileSet) bool {
	return sameFileFP(a.db, b.db) && sameFileFP(a.wal, b.wal) && sameFileFP(a.journal, b.journal)
}

func sameFileFP(a, b fileFingerprint) bool {
	if a.exists != b.exists {
		return false
	}
	if !a.exists {
		return true
	}
	return a.size == b.size && a.mod.Equal(b.mod) && a.digest == b.digest && os.SameFile(a.info, b.info)
}

func copyExclusiveFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	syncErr := out.Sync()
	closeErr := out.Close()
	return errors.Join(copyErr, syncErr, closeErr)
}

func rejectSourceAlias(sourceDB, target string) error {
	for _, protected := range []string{sourceDB, sourceDB + "-wal", sourceDB + "-shm", sourceDB + "-journal"} {
		if pathsEqual(protected, target) {
			return fmt.Errorf("%w: destination %q aliases source sqlite file", ErrInvalidArgument, target)
		}
	}
	return nil
}

func pathsEqual(a, b string) bool {
	ca, errA := filepath.Abs(a)
	cb, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	if strings.EqualFold(filepath.Clean(ca), filepath.Clean(cb)) {
		return true
	}
	ai, errA := os.Stat(ca)
	bi, errB := os.Stat(cb)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

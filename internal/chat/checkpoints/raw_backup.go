package checkpoints

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

type backupEntryKind string

const (
	backupAbsent  backupEntryKind = "absent"
	backupFile    backupEntryKind = "file"
	backupMoved   backupEntryKind = "moved"
	backupSymlink backupEntryKind = "symlink"
)

type backupEntry struct {
	baseDir        string
	relPath        string
	hostPath       string
	kind           backupEntryKind
	backupPath     string
	mode           os.FileMode
	symlinkTarget  string
	preFingerprint string
	preSHA256      string
}

// RawWorkspaceBackup captures byte-for-byte backups of working-tree files prior to
// checkpoint restore, verifies pre-restore stability, and executes LIFO rollback on error.
type RawWorkspaceBackup struct {
	backupDir string
	startedAt time.Time
	entries   map[string]*backupEntry
	order     []string
	verified  map[string]bool
	counter   int
	hookFail  func(relPath string) error
}

// CreateRawBackup creates an isolated backup directory inside parentDir and stamps the
// filesystem clock baseline for concurrent-edit detection.
func CreateRawBackup(parentDir, operationID string) (*RawWorkspaceBackup, error) {
	safeOp := sanitizeBackupOpID(operationID)
	dir, err := os.MkdirTemp(parentDir, "neowarp-rewind-backup-"+safeOp+"-")
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &RawWorkspaceBackup{
		backupDir: dir,
		startedAt: info.ModTime(),
		entries:   make(map[string]*backupEntry),
		verified:  make(map[string]bool),
	}, nil
}

// BackupDir returns the temporary directory storing backed-up bytes.
func (b *RawWorkspaceBackup) BackupDir() string { return b.backupDir }

// CapturePath backs up one repository-relative path before git restore overwrites it.
func (b *RawWorkspaceBackup) CapturePath(baseDir, relPath string) error {
	canonBase, hostPath, cleanRel, err := resolveContainedPath(baseDir, relPath)
	if err != nil {
		return err
	}
	if _, exists := b.entries[hostPath]; exists {
		return nil
	}
	if blocked, err := b.captureBlockingAncestor(canonBase, cleanRel); err != nil {
		return err
	} else if blocked {
		b.record(&backupEntry{
			baseDir: canonBase, relPath: cleanRel, hostPath: hostPath, kind: backupAbsent,
		})
		return nil
	}

	info, err := os.Lstat(hostPath)
	if errors.Is(err, os.ErrNotExist) {
		b.record(&backupEntry{
			baseDir: canonBase, relPath: cleanRel, hostPath: hostPath, kind: backupAbsent,
		})
		return nil
	}
	if err != nil {
		return err
	}
	fp := statFingerprint(info)
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(hostPath)
		if err != nil {
			return err
		}
		b.record(&backupEntry{
			baseDir: canonBase, relPath: cleanRel, hostPath: hostPath,
			kind: backupSymlink, symlinkTarget: target, preFingerprint: fp,
		})
		return nil
	}
	if info.IsDir() {
		moved, err := b.MoveOutPath(canonBase, cleanRel, false)
		if err != nil {
			return err
		}
		if moved != "moved" {
			return fmt.Errorf("checkpoints: could not move directory %q before restore", cleanRel)
		}
		return nil
	}
	if info.Mode().IsRegular() {
		if err := assertParentContained(canonBase, hostPath); err != nil {
			return err
		}
		b.counter++
		dst := filepath.Join(b.backupDir, fmt.Sprintf("blob-%d", b.counter))
		sum, err := copyAndHashFile(hostPath, dst)
		if err != nil {
			return err
		}
		b.record(&backupEntry{
			baseDir: canonBase, relPath: cleanRel, hostPath: hostPath,
			kind: backupFile, backupPath: dst, mode: info.Mode().Perm(),
			preFingerprint: fp, preSHA256: sum,
		})
		return nil
	}
	return fmt.Errorf("%w: unsupported entry %q", ErrUnsafePath, cleanRel)
}

// MoveOutPath atomically moves an untracked file or replaced directory out of the workspace.
func (b *RawWorkspaceBackup) MoveOutPath(baseDir, relPath string, rejectPostStart bool) (string, error) {
	canonBase, hostPath, cleanRel, err := resolveContainedPath(baseDir, relPath)
	if err != nil {
		return "invalid", err
	}
	info, err := os.Lstat(hostPath)
	if errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "invalid", err
	}
	if rejectPostStart && info.Mode().IsRegular() && info.ModTime().After(b.startedAt) {
		return "invalid", fmt.Errorf("%w: untracked file modified after rewind started: %s", ErrConcurrentModification, cleanRel)
	}
	if err := assertParentContained(canonBase, hostPath); err != nil {
		return "invalid", err
	}
	b.counter++
	dst := filepath.Join(b.backupDir, fmt.Sprintf("clean-%d", b.counter))
	if err := os.Rename(hostPath, dst); err != nil {
		return "invalid", err
	}
	if _, exists := b.entries[hostPath]; !exists {
		b.record(&backupEntry{
			baseDir: canonBase, relPath: cleanRel, hostPath: hostPath,
			kind: backupMoved, backupPath: dst,
		})
	}
	return "moved", nil
}

// VerifyPreRestoreUnchanged aborts before git restore mutates disk if any newly backed-up
// file changed its stat fingerprint or byte content concurrently.
func (b *RawWorkspaceBackup) VerifyPreRestoreUnchanged() error {
	for _, hostPath := range b.order {
		if b.verified[hostPath] {
			continue
		}
		b.verified[hostPath] = true
		entry := b.entries[hostPath]
		if entry.kind == backupMoved {
			continue
		}
		info, err := os.Lstat(entry.hostPath)
		if entry.kind == backupAbsent {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("%w: %s appeared before restore", ErrConcurrentModification, entry.relPath)
		}
		if err != nil {
			return fmt.Errorf("%w: %s disappeared before restore", ErrConcurrentModification, entry.relPath)
		}
		if statFingerprint(info) != entry.preFingerprint {
			return fmt.Errorf("%w: %s stat changed before restore", ErrConcurrentModification, entry.relPath)
		}
		if entry.kind == backupFile {
			same, err := filesHaveSameBytes(entry.hostPath, entry.backupPath)
			if err != nil || !same {
				return fmt.Errorf("%w: %s bytes changed before restore", ErrConcurrentModification, entry.relPath)
			}
		}
	}
	return nil
}

// Rollback attempts LIFO per-entry restoration of backed-up files after a failed restore.
func (b *RawWorkspaceBackup) Rollback() (int, []error) {
	var errs []error
	for i := len(b.order) - 1; i >= 0; i-- {
		entry := b.entries[b.order[i]]
		if b.hookFail != nil {
			if err := b.hookFail(entry.relPath); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if err := b.rollbackEntry(entry); err != nil {
			errs = append(errs, err)
		}
	}
	return len(errs), errs
}

// Cleanup deletes the temporary backup directory.
func (b *RawWorkspaceBackup) Cleanup() error {
	if b == nil || b.backupDir == "" {
		return nil
	}
	return os.RemoveAll(b.backupDir)
}

func (b *RawWorkspaceBackup) record(entry *backupEntry) {
	b.entries[entry.hostPath] = entry
	b.order = append(b.order, entry.hostPath)
}

func (b *RawWorkspaceBackup) captureBlockingAncestor(canonBase, cleanRel string) (bool, error) {
	segs := strings.Split(cleanRel, "/")
	cur := ""
	for i := 0; i+1 < len(segs); i++ {
		if cur == "" {
			cur = segs[i]
		} else {
			cur += "/" + segs[i]
		}
		_, hostPath, _, err := resolveContainedPath(canonBase, cur)
		if err != nil {
			return false, err
		}
		info, err := os.Lstat(hostPath)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			if err := b.CapturePath(canonBase, cur); err != nil {
				return false, err
			}
			return true, nil
		}
	}
	return false, nil
}

func (b *RawWorkspaceBackup) rollbackEntry(entry *backupEntry) error {
	if err := assertParentContained(entry.baseDir, entry.hostPath); err != nil {
		return err
	}
	switch entry.kind {
	case backupAbsent:
		return os.RemoveAll(entry.hostPath)
	case backupMoved:
		if err := os.MkdirAll(filepath.Dir(entry.hostPath), 0o755); err != nil {
			return err
		}
		if err := os.RemoveAll(entry.hostPath); err != nil {
			return err
		}
		return os.Rename(entry.backupPath, entry.hostPath)
	case backupSymlink:
		if err := os.MkdirAll(filepath.Dir(entry.hostPath), 0o755); err != nil {
			return err
		}
		if err := os.RemoveAll(entry.hostPath); err != nil {
			return err
		}
		return os.Symlink(entry.symlinkTarget, entry.hostPath)
	case backupFile:
		if err := os.MkdirAll(filepath.Dir(entry.hostPath), 0o755); err != nil {
			return err
		}
		if err := os.RemoveAll(entry.hostPath); err != nil {
			return err
		}
		return copyRegularFile(entry.backupPath, entry.hostPath, entry.mode)
	default:
		return fmt.Errorf("checkpoints: unknown backup kind %q", entry.kind)
	}
}

func resolveContainedPath(baseDir, relPath string) (string, string, string, error) {
	if strings.ContainsAny(relPath, "\x00\r\n") {
		return "", "", "", fmt.Errorf("%w: control bytes in %q", ErrUnsafePath, relPath)
	}
	normRel := strings.ReplaceAll(strings.TrimSpace(relPath), `\`, "/")
	if normRel == "" || strings.HasPrefix(normRel, "/") {
		return "", "", "", fmt.Errorf("%w: invalid rel path %q", ErrUnsafePath, relPath)
	}
	for _, seg := range strings.Split(normRel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", "", fmt.Errorf("%w: unsafe segment in %q", ErrUnsafePath, relPath)
		}
	}
	canonBase, err := pathguard.ResolveRootDir(baseDir, "workspace")
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrUnsafePath, err)
	}
	hostPath := filepath.Clean(filepath.Join(canonBase, filepath.FromSlash(normRel)))
	if !pathguard.IsStrictlyWithinRoot(canonBase, hostPath) {
		return "", "", "", fmt.Errorf("%w: %q escapes %q", ErrUnsafePath, relPath, canonBase)
	}
	return canonBase, hostPath, normRel, nil
}

func assertParentContained(canonBase, hostPath string) error {
	parent := filepath.Dir(hostPath)
	if parent == canonBase {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	resolved = filepath.Clean(resolved)
	if resolved != canonBase && !pathguard.IsStrictlyWithinRoot(canonBase, resolved) {
		return fmt.Errorf("%w: parent symlink escape for %q", ErrUnsafePath, hostPath)
	}
	return nil
}

func statFingerprint(info os.FileInfo) string {
	return fmt.Sprintf("%d:%d:%d", info.Mode(), info.Size(), info.ModTime().UTC().UnixNano())
}

func copyAndHashFile(src, dst string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, h), in)
	closeErr := out.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func filesHaveSameBytes(a, b string) (bool, error) {
	ba, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	bb, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ba, bb), nil
}

func sanitizeBackupOpID(opID string) string {
	var sb strings.Builder
	for i := 0; i < len(opID) && sb.Len() < 32; i++ {
		c := opID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('_')
		}
	}
	if sb.Len() == 0 {
		return "op"
	}
	return sb.String()
}

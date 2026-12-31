// Package safeoutputs implements gh-aw offline patch buffering, independent threat
// and secret-leak detection with PTI verification, and privileged host publishing.
package safeoutputs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/internal/procutil"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
)

const defaultMaxPatchBytes = 16 << 20

// Sentinel errors returned during offline patch capture and PTI verification.
var (
	ErrInvalidBaseSHA = errors.New("safeoutputs: base_sha must be a 40-character hexadecimal git commit SHA")
	ErrSymlinkEscape  = errors.New("safeoutputs: symlink or reparse point rejected")
	ErrPTIMismatch    = errors.New("safeoutputs: patch transport integrity (PTI) digest mismatch")
	ErrPatchTooLarge  = errors.New("safeoutputs: offline patch exceeds maximum allowed byte size")
	ErrFilterDriver   = errors.New("safeoutputs: unsafe git filter driver rejected")
)

var reHexSHA40 = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// CaptureOptions configures offline patch capture from an isolated git worktree.
type CaptureOptions struct {
	WorktreeDir        string
	BaseSHA            string
	TargetBranch       string
	SnapshotDir        string
	MaxPatchBytes      int
	IncludeUncommitted bool
}

// PatchBuffer holds an offline-captured git patch with 40-char SHA locks and PTI digest.
type PatchBuffer struct {
	ID           string   `json:"id"`
	BaseSHA      string   `json:"base_sha"`
	HeadSHA      string   `json:"head_sha"`
	TargetBranch string   `json:"target_branch,omitempty"`
	ChangedFiles []string `json:"changed_files,omitempty"`
	PatchBytes   []byte   `json:"patch_bytes"`
	PatchSHA256  string   `json:"patch_sha256"`
	PTIDigest    string   `json:"pti_digest"`
	SnapshotPath string   `json:"snapshot_path,omitempty"`
	CapturedAtMS int64    `json:"captured_at_ms"`
}

// OfflineGitEnv constructs the stripped, protocol-disabled environment for safe offline git invocations.
func OfflineGitEnv(baseEnv []string) []string {
	stripped := map[string]bool{
		"GIT_ALLOW_PROTOCOL":    true,
		"GIT_NO_LAZY_FETCH":     true,
		"GIT_TERMINAL_PROMPT":   true,
		"GIT_CONFIG_NOSYSTEM":   true,
		"GIT_CONFIG_PARAMETERS": true,
		"GIT_CONFIG_COUNT":      true,
		"GIT_ASKPASS":           true,
		"SSH_ASKPASS":           true,
		"GIT_SSH_COMMAND":       true,
		"GITHUB_TOKEN":          true,
		"GH_TOKEN":              true,
	}
	out := make([]string, 0, len(baseEnv)+4)
	for _, kv := range baseEnv {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if stripped[strings.ToUpper(strings.TrimSpace(k))] {
			continue
		}
		out = append(out, kv)
	}
	out = append(
		out,
		"GIT_ALLOW_PROTOCOL=",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
	)
	return out
}

// ComputePTIDigest computes the canonical SHA-256 Patch Transport Integrity digest binding SHAs and bytes.
func ComputePTIDigest(baseSHA, headSHA string, patchBytes []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte("neowarp-safeoutputs-pti-v1\n"))
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(baseSHA))))
	_, _ = h.Write([]byte{'\n'})
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(headSHA))))
	_, _ = h.Write([]byte{'\n'})
	_, _ = h.Write(patchBytes)
	return hex.EncodeToString(h.Sum(nil))
}

// ValidateNoSymlinkUnderRoot verifies that relPath stays inside rootDir with no symlink or reparse point segments.
func ValidateNoSymlinkUnderRoot(rootDir, relPath string) error {
	if rootDir == "" {
		return fmt.Errorf("%w: empty root directory", ErrSymlinkEscape)
	}
	if reparse, err := isReparseOrSymlink(rootDir); err != nil {
		return fmt.Errorf("%w: stat root: %v", ErrSymlinkEscape, err)
	} else if reparse {
		return fmt.Errorf("%w: worktree root %q is a symlink or reparse point", ErrSymlinkEscape, rootDir)
	}
	norm := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	if norm == "" || strings.HasPrefix(norm, "/") || strings.ContainsRune(norm, 0) {
		return fmt.Errorf("%w: invalid relative path %q", ErrSymlinkEscape, relPath)
	}
	parts := strings.Split(norm, "/")
	cur := rootDir
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return fmt.Errorf("%w: traversal segment in %q", ErrSymlinkEscape, relPath)
		}
		cur = filepath.Join(cur, seg)
		reparse, err := isReparseOrSymlink(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("%w: inspect %q: %v", ErrSymlinkEscape, cur, err)
		}
		if reparse {
			return fmt.Errorf("%w: symlink/reparse point at %q", ErrSymlinkEscape, cur)
		}
	}
	return nil
}

// CaptureOfflinePatch generates an offline binary patch from an isolated worktree locked to a 40-char BaseSHA.
func CaptureOfflinePatch(ctx context.Context, opts CaptureOptions) (*PatchBuffer, error) {
	baseSHA := strings.ToLower(strings.TrimSpace(opts.BaseSHA))
	if !reHexSHA40.MatchString(baseSHA) {
		return nil, fmt.Errorf("%w: got %q", ErrInvalidBaseSHA, opts.BaseSHA)
	}
	workDir := strings.TrimSpace(opts.WorktreeDir)
	if workDir == "" {
		return nil, errors.New("safeoutputs: worktree_dir is required")
	}
	if reparse, err := isReparseOrSymlink(workDir); err != nil {
		return nil, fmt.Errorf("%w: worktree_dir stat failed: %v", ErrSymlinkEscape, err)
	} else if reparse {
		return nil, fmt.Errorf("%w: worktree_dir %q is a symlink or reparse point", ErrSymlinkEscape, workDir)
	}
	maxBytes := opts.MaxPatchBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxPatchBytes
	}

	filterOverrides, err := inspectAndDisableLocalFilters(ctx, workDir)
	if err != nil {
		return nil, err
	}
	if _, err := runOfflineGit(ctx, workDir, filterOverrides, "cat-file", "-e", baseSHA+"^{commit}"); err != nil {
		return nil, fmt.Errorf("safeoutputs: locked base SHA %s unavailable locally: %w", baseSHA, err)
	}
	headRaw, err := runOfflineGit(ctx, workDir, filterOverrides, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("safeoutputs: resolve HEAD: %w", err)
	}
	headSHA := strings.ToLower(strings.TrimSpace(string(headRaw)))
	if !reHexSHA40.MatchString(headSHA) {
		return nil, fmt.Errorf("safeoutputs: invalid HEAD SHA %q", headSHA)
	}

	if err := checkWorktreeSymlinkPlanting(ctx, workDir, filterOverrides); err != nil {
		return nil, err
	}

	diffTarget := []string{baseSHA + ".." + headSHA}
	if opts.IncludeUncommitted {
		diffTarget = []string{baseSHA}
	}
	nameArgs := append([]string{"diff", "--name-only", "-z", "--no-ext-diff", "--no-textconv"}, diffTarget...)
	namesOut, err := runOfflineGit(ctx, workDir, filterOverrides, nameArgs...)
	if err != nil {
		return nil, fmt.Errorf("safeoutputs: list changed files: %w", err)
	}
	var changedFiles []string
	for _, rawName := range bytes.Split(namesOut, []byte{0}) {
		if len(rawName) == 0 {
			continue
		}
		rel := string(rawName)
		if err := ValidateNoSymlinkUnderRoot(workDir, rel); err != nil {
			return nil, err
		}
		changedFiles = append(changedFiles, rel)
	}
	sort.Strings(changedFiles)

	patchArgs := append([]string{"diff", "--binary", "--full-index", "--no-ext-diff", "--no-textconv"}, diffTarget...)
	patchBytes, err := runOfflineGit(ctx, workDir, filterOverrides, patchArgs...)
	if err != nil {
		return nil, fmt.Errorf("safeoutputs: generate offline patch: %w", err)
	}
	if len(patchBytes) > maxBytes {
		return nil, fmt.Errorf("%w: %d > %d", ErrPatchTooLarge, len(patchBytes), maxBytes)
	}

	if err := rejectSymlinkModeInPatch(patchBytes); err != nil {
		return nil, err
	}

	patchSum := sha256.Sum256(patchBytes)
	patchSHA := hex.EncodeToString(patchSum[:])
	pti := ComputePTIDigest(baseSHA, headSHA, patchBytes)

	buf := &PatchBuffer{
		ID:           model.NewUUIDv7(),
		BaseSHA:      baseSHA,
		HeadSHA:      headSHA,
		TargetBranch: strings.TrimSpace(opts.TargetBranch),
		ChangedFiles: changedFiles,
		PatchBytes:   append([]byte(nil), patchBytes...),
		PatchSHA256:  patchSHA,
		PTIDigest:    pti,
		CapturedAtMS: model.NowMS(),
	}

	if strings.TrimSpace(opts.SnapshotDir) != "" {
		snapPath, err := writePrivateSnapshot(opts.SnapshotDir, buf.ID, buf.PatchBytes)
		if err != nil {
			return nil, err
		}
		buf.SnapshotPath = snapPath
		if err := VerifyPTI(buf); err != nil {
			_ = os.Remove(snapPath)
			return nil, err
		}
	}
	return buf, nil
}

// VerifyPTI validates PatchBytes and any private on-disk snapshot against PTIDigest to stop TOCTOU tampering.
func VerifyPTI(buf *PatchBuffer) error {
	if buf == nil {
		return fmt.Errorf("%w: nil patch buffer", ErrPTIMismatch)
	}
	if !reHexSHA40.MatchString(buf.BaseSHA) || !reHexSHA40.MatchString(buf.HeadSHA) {
		return fmt.Errorf("%w: invalid base/head SHA", ErrPTIMismatch)
	}
	if buf.PTIDigest == "" || buf.PatchSHA256 == "" {
		return fmt.Errorf("%w: missing PTI digest metadata", ErrPTIMismatch)
	}
	memSum := sha256.Sum256(buf.PatchBytes)
	memPatchSHA := hex.EncodeToString(memSum[:])
	if subtle.ConstantTimeCompare([]byte(memPatchSHA), []byte(buf.PatchSHA256)) != 1 {
		return fmt.Errorf("%w: patch bytes sha256 mismatch", ErrPTIMismatch)
	}
	memPTI := ComputePTIDigest(buf.BaseSHA, buf.HeadSHA, buf.PatchBytes)
	if subtle.ConstantTimeCompare([]byte(memPTI), []byte(buf.PTIDigest)) != 1 {
		return fmt.Errorf("%w: canonical PTI digest mismatch", ErrPTIMismatch)
	}
	if buf.SnapshotPath != "" {
		f, err := openRegularNoFollow(buf.SnapshotPath)
		if err != nil {
			return fmt.Errorf("%w: open private snapshot: %v", ErrPTIMismatch, err)
		}
		defer f.Close()
		diskBytes, err := io.ReadAll(io.LimitReader(f, defaultMaxPatchBytes+1))
		if err != nil {
			return fmt.Errorf("%w: read private snapshot: %v", ErrPTIMismatch, err)
		}
		if !bytes.Equal(diskBytes, buf.PatchBytes) {
			return fmt.Errorf("%w: snapshot bytes diverged from captured buffer", ErrPTIMismatch)
		}
		diskPTI := ComputePTIDigest(buf.BaseSHA, buf.HeadSHA, diskBytes)
		if subtle.ConstantTimeCompare([]byte(diskPTI), []byte(buf.PTIDigest)) != 1 {
			return fmt.Errorf("%w: snapshot PTI mismatch", ErrPTIMismatch)
		}
	}
	return nil
}

func writePrivateSnapshot(snapshotDir, id string, data []byte) (string, error) {
	if err := os.MkdirAll(snapshotDir, 0o700); err != nil {
		return "", fmt.Errorf("safeoutputs: create snapshot dir: %w", err)
	}
	if reparse, err := isReparseOrSymlink(snapshotDir); err != nil || reparse {
		return "", fmt.Errorf("%w: snapshot dir is unsafe", ErrSymlinkEscape)
	}
	tmp, err := os.CreateTemp(snapshotDir, ".patch-*")
	if err != nil {
		return "", fmt.Errorf("safeoutputs: create temp snapshot: %w", err)
	}
	tmpName := tmp.Name()
	if runtime.GOOS != "windows" {
		_ = tmp.Chmod(0o600)
	}
	_, writeErr := tmp.Write(data)
	if writeErr == nil {
		writeErr = tmp.Sync()
	}
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		_ = os.Remove(tmpName)
		return "", fmt.Errorf("safeoutputs: write snapshot: %w", err)
	}
	finalPath := filepath.Join(snapshotDir, id+".patch")
	if err := os.Rename(tmpName, finalPath); err != nil {
		_ = os.Remove(tmpName)
		return "", fmt.Errorf("safeoutputs: publish snapshot: %w", err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(finalPath, 0o600)
	}
	return finalPath, nil
}

func inspectAndDisableLocalFilters(ctx context.Context, workDir string) ([]string, error) {
	out, err := runOfflineGit(ctx, workDir, nil, "config", "--local", "--name-only", "--get-regexp", `^filter\..*\.(clean|smudge|process)$`)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: inspect local filter config: %v", ErrFilterDriver, err)
	}
	var overrides []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		key := strings.TrimSpace(line)
		if key == "" {
			continue
		}
		overrides = append(overrides, "-c", key+"=")
	}
	return overrides, nil
}

func checkWorktreeSymlinkPlanting(ctx context.Context, workDir string, filterOverrides []string) error {
	statusOut, err := runOfflineGit(ctx, workDir, filterOverrides, "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return fmt.Errorf("safeoutputs: inspect worktree status: %w", err)
	}
	entries := bytes.Split(statusOut, []byte{0})
	for i := 0; i < len(entries); i++ {
		raw := entries[i]
		if len(raw) < 4 {
			continue
		}
		code := string(raw[:2])
		relPath := string(raw[3:])
		if err := ValidateNoSymlinkUnderRoot(workDir, relPath); err != nil {
			return err
		}
		if strings.ContainsAny(code, "RC") && i+1 < len(entries) {
			i++
		}
	}
	return nil
}

func rejectSymlinkModeInPatch(patchBytes []byte) error {
	for _, line := range strings.Split(string(patchBytes), "\n") {
		if strings.HasPrefix(line, "new file mode 120000") || strings.HasPrefix(line, "new mode 120000") {
			return fmt.Errorf("%w: patch introduces git symlink mode 120000", ErrSymlinkEscape)
		}
	}
	return nil
}

func runOfflineGit(ctx context.Context, workDir string, extraConfig []string, gitArgs ...string) ([]byte, error) {
	args := []string{
		"-C", workDir,
		"--no-pager",
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "diff.external=",
		"-c", "diff.mnemonicPrefix=false",
		"-c", "commit.gpgsign=false",
		"-c", "maintenance.auto=false",
		"-c", "protocol.allow=never",
		"-c", "filter.lfs.smudge=",
		"-c", "filter.lfs.clean=",
		"-c", "filter.lfs.process=",
	}
	args = append(args, extraConfig...)
	args = append(args, gitArgs...)

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = OfflineGitEnv(os.Environ())
	procutil.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s failed: %w", gitArgs[0], err)
	}
	return stdout.Bytes(), nil
}

package gc

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

var protectedMetadataNames = map[string]struct{}{
	"run.json":             {},
	"run_metadata.json":    {},
	"metadata.json":        {},
	"metrics.jsonl":        {},
	"summary.json":         {},
	"provenance.json":      {},
	"spec.json":            {},
	"experiment_spec.json": {},
	"conclusion.json":      {},
	"gc_audit.jsonl":       {},
}

// IsProtectedRunMetadataPath reports whether p targets a canonical run metadata
// file that checkpoint GC must never evict.
func IsProtectedRunMetadataPath(p string) bool {
	norm := strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	base := strings.ToLower(filepath.Base(norm))
	_, protected := protectedMetadataNames[base]
	return protected
}

// ResolveArtifactRoot validates and canonicalizes a run's artifact root directory.
func ResolveArtifactRoot(artifactRoot string) (string, error) {
	resolved, err := pathguard.ResolveRootDir(artifactRoot, "artifact_root")
	if err != nil {
		if errors.Is(err, pathguard.ErrTraversal) {
			return "", fmt.Errorf("%w: %v", ErrPathTraversal, err)
		}
		if errors.Is(err, pathguard.ErrInvalidRoot) {
			return "", fmt.Errorf("%w: %v", ErrInvalidSweep, err)
		}
		return "", err
	}
	return resolved, nil
}

// ResolveContainedPath verifies that ckptPath resolves strictly inside
// canonicalRoot without path traversal or escaping symlinks.
// It returns the verified absolute path, whether it currently exists on disk,
// its Lstat FileInfo (when present), and any containment error.
func ResolveContainedPath(canonicalRoot, ckptPath string) (string, bool, os.FileInfo, error) {
	trimmed := strings.TrimSpace(ckptPath)
	if trimmed == "" {
		return "", false, nil, fmt.Errorf("%w: checkpoint path is empty", ErrPathTraversal)
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", false, nil, fmt.Errorf("%w: checkpoint path contains control characters", ErrPathTraversal)
	}
	norm := strings.ReplaceAll(trimmed, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", false, nil, fmt.Errorf("%w: traversal segment in %q", ErrPathTraversal, ckptPath)
		}
	}
	if IsProtectedRunMetadataPath(norm) {
		return "", false, nil, fmt.Errorf("%w: %q", ErrProtectedRunMetadata, ckptPath)
	}

	var candidate string
	if isAbsoluteAnyOS(norm) || filepath.IsAbs(trimmed) {
		candidate = filepath.Clean(trimmed)
	} else {
		candidate = filepath.Clean(filepath.Join(canonicalRoot, filepath.FromSlash(norm)))
	}

	if !isStrictlyWithinRoot(canonicalRoot, candidate) {
		return "", false, nil, fmt.Errorf("%w: %q is outside artifact root %q", ErrPathTraversal, ckptPath, canonicalRoot)
	}
	if IsProtectedRunMetadataPath(candidate) {
		return "", false, nil, fmt.Errorf("%w: %q", ErrProtectedRunMetadata, ckptPath)
	}

	if err := verifyNoEscapingAncestors(canonicalRoot, candidate); err != nil {
		return "", false, nil, err
	}

	info, err := os.Lstat(candidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return candidate, false, nil, nil
		}
		return "", false, nil, fmt.Errorf("lstat %q: %w", ckptPath, err)
	}

	if isSymlinkOrReparsePoint(info) {
		resolved, symErr := filepath.EvalSymlinks(candidate)
		if symErr != nil {
			return "", false, nil, fmt.Errorf("%w: dangling or unreadable symlink %q: %v", ErrSymlinkEscape, ckptPath, symErr)
		}
		resolved = filepath.Clean(resolved)
		if !isStrictlyWithinRoot(canonicalRoot, resolved) {
			return "", false, nil, fmt.Errorf("%w: symlink %q resolves outside artifact root (%q)", ErrSymlinkEscape, ckptPath, resolved)
		}
		if IsProtectedRunMetadataPath(resolved) {
			return "", false, nil, fmt.Errorf("%w: symlink %q targets protected run metadata %q", ErrProtectedRunMetadata, ckptPath, resolved)
		}
		return candidate, true, info, nil
	}

	resolved, evalErr := filepath.EvalSymlinks(candidate)
	if evalErr != nil {
		return "", false, nil, fmt.Errorf("%w: eval path %q: %v", ErrSymlinkEscape, ckptPath, evalErr)
	}
	resolved = filepath.Clean(resolved)
	if !isStrictlyWithinRoot(canonicalRoot, resolved) {
		return "", false, nil, fmt.Errorf("%w: resolved path %q escapes artifact root", ErrSymlinkEscape, ckptPath)
	}
	if IsProtectedRunMetadataPath(resolved) {
		return "", false, nil, fmt.Errorf("%w: resolved path %q targets protected run metadata", ErrProtectedRunMetadata, ckptPath)
	}

	if info.IsDir() {
		if err := VerifyDirNoSymlinkEscape(canonicalRoot, candidate); err != nil {
			return "", false, nil, err
		}
	}
	return candidate, true, info, nil
}

// VerifyDirNoSymlinkEscape checks that no symlink inside dirPath points
// outside canonicalRoot or is dangling, and no protected metadata file lives
// inside a checkpoint directory being evaluated for deletion.
func VerifyDirNoSymlinkEscape(canonicalRoot, dirPath string) error {
	return filepath.WalkDir(dirPath, func(curr string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if curr == dirPath {
			return nil
		}
		if IsProtectedRunMetadataPath(curr) {
			return fmt.Errorf("%w: protected run metadata %q inside checkpoint dir", ErrProtectedRunMetadata, curr)
		}
		info, lerr := os.Lstat(curr)
		if lerr != nil {
			return lerr
		}
		if isSymlinkOrReparsePoint(info) {
			resolved, symErr := filepath.EvalSymlinks(curr)
			if symErr != nil {
				return fmt.Errorf("%w: dangling symlink %q inside checkpoint dir", ErrSymlinkEscape, curr)
			}
			resolved = filepath.Clean(resolved)
			if !isStrictlyWithinRoot(canonicalRoot, resolved) {
				return fmt.Errorf("%w: symlink %q inside checkpoint dir escapes artifact root", ErrSymlinkEscape, curr)
			}
			if IsProtectedRunMetadataPath(resolved) {
				return fmt.Errorf(
					"%w: symlink %q inside checkpoint dir targets protected run metadata %q",
					ErrProtectedRunMetadata, curr, resolved,
				)
			}
		}
		return nil
	})
}

// MeasureContainedSize returns the total on-disk bytes occupied by targetPath.
func MeasureContainedSize(canonicalRoot, targetPath string, info os.FileInfo) (int64, error) {
	if info == nil {
		return 0, nil
	}
	if !info.IsDir() {
		return info.Size(), nil
	}
	var total int64
	err := filepath.WalkDir(targetPath, func(curr string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if curr == targetPath {
			return nil
		}
		fi, lerr := os.Lstat(curr)
		if lerr != nil {
			return lerr
		}
		if isSymlinkOrReparsePoint(fi) {
			resolved, symErr := filepath.EvalSymlinks(curr)
			if symErr != nil || !isStrictlyWithinRoot(canonicalRoot, filepath.Clean(resolved)) {
				return fmt.Errorf("%w: symlink %q escapes artifact root", ErrSymlinkEscape, curr)
			}
			return nil
		}
		if !fi.IsDir() {
			total += fi.Size()
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

func verifyNoEscapingAncestors(canonicalRoot, candidate string) error {
	rel, err := filepath.Rel(canonicalRoot, candidate)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPathTraversal, err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: %q escapes artifact root", ErrPathTraversal, candidate)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	curr := canonicalRoot
	for i := 0; i < len(parts)-1; i++ {
		curr = filepath.Join(curr, parts[i])
		info, lerr := os.Lstat(curr)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("lstat ancestor %q: %w", curr, lerr)
		}
		if isSymlinkOrReparsePoint(info) {
			resolved, symErr := filepath.EvalSymlinks(curr)
			if symErr != nil {
				return fmt.Errorf("%w: dangling symlink ancestor %q: %v", ErrSymlinkEscape, curr, symErr)
			}
			if !isStrictlyWithinRoot(canonicalRoot, filepath.Clean(resolved)) {
				return fmt.Errorf("%w: symlink ancestor %q escapes artifact root", ErrSymlinkEscape, curr)
			}
		}
	}
	return nil
}

func isSymlinkOrReparsePoint(info os.FileInfo) bool {
	return pathguard.IsSymlinkOrReparsePoint(info)
}

func isStrictlyWithinRoot(canonicalRoot, candidate string) bool {
	return pathguard.IsStrictlyWithinRoot(canonicalRoot, candidate)
}

func isAbsoluteAnyOS(slashPath string) bool {
	if strings.HasPrefix(slashPath, "/") {
		return true
	}
	return len(slashPath) >= 3 &&
		((slashPath[0] >= 'A' && slashPath[0] <= 'Z') || (slashPath[0] >= 'a' && slashPath[0] <= 'z')) &&
		slashPath[1] == ':' && slashPath[2] == '/'
}

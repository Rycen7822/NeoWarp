package pathguard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var (
	// ErrInvalidRoot indicates a missing, relative, non-directory, or unreadable root.
	ErrInvalidRoot = errors.New("pathguard: invalid root directory")
	// ErrTraversal indicates a path containing NUL/CR/LF or ".." traversal segments.
	ErrTraversal = errors.New("pathguard: path traversal rejected")
)

// ResolveRootDir validates, resolves symlinks, and verifies that rootPath is an
// existing absolute directory without control characters or traversal segments.
func ResolveRootDir(rootPath, label string) (string, error) {
	trimmed := strings.TrimSpace(rootPath)
	if trimmed == "" {
		return "", fmt.Errorf("%w: %s is required", ErrInvalidRoot, label)
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("%w: %s contains control characters", ErrTraversal, label)
	}
	norm := strings.ReplaceAll(trimmed, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: %s %q contains traversal", ErrTraversal, label, rootPath)
		}
	}
	if !filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("%w: %s %q must be absolute", ErrInvalidRoot, label, rootPath)
	}
	absRoot, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("abs %s: %w", label, err)
	}
	resolved, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("%w: %s %q: %w", ErrInvalidRoot, label, rootPath, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("%w: stat %s %q: %w", ErrInvalidRoot, label, rootPath, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: %s %q must be a directory", ErrInvalidRoot, label, rootPath)
	}
	return filepath.Clean(resolved), nil
}

// IsSymlinkOrReparsePoint reports whether info represents a POSIX symlink or a
// Windows reparse point / junction.
func IsSymlinkOrReparsePoint(info os.FileInfo) bool {
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	return runtime.GOOS == "windows" && info.Mode()&os.ModeIrregular != 0
}

// IsStrictlyWithinRoot reports whether candidate lies strictly inside
// canonicalRoot (rejecting equal root, "..", control characters, Windows
// trailing spaces/dots, or cross-volume Windows paths).
func IsStrictlyWithinRoot(canonicalRoot, candidate string) bool {
	if canonicalRoot == "" || candidate == "" {
		return false
	}
	if strings.ContainsAny(canonicalRoot, "\x00\r\n") || strings.ContainsAny(candidate, "\x00\r\n") {
		return false
	}
	normRoot := canonicalRoot
	normCand := candidate
	if runtime.GOOS == "windows" {
		normRoot = stripWinExtendedPrefix(normRoot)
		normCand = stripWinExtendedPrefix(normCand)
		rootVol := filepath.VolumeName(normRoot)
		candVol := filepath.VolumeName(normCand)
		if !strings.EqualFold(rootVol, candVol) {
			return false
		}
		if hasUnsafeWindowsTrailingSegment(normCand[len(candVol):]) {
			return false
		}
	}
	rel, err := filepath.Rel(normRoot, normCand)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." {
		return false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if filepath.IsAbs(rel) {
		return false
	}
	if runtime.GOOS == "windows" && hasUnsafeWindowsRelSegment(rel) {
		return false
	}
	return true
}

func stripWinExtendedPrefix(p string) string {
	if len(p) < 4 {
		return p
	}
	if (p[0] != '\\' && p[0] != '/') || (p[1] != '\\' && p[1] != '/') || p[2] != '?' || (p[3] != '\\' && p[3] != '/') {
		return p
	}
	rest := p[4:]
	if len(rest) >= 4 && strings.EqualFold(rest[:3], "UNC") && (rest[3] == '\\' || rest[3] == '/') {
		return `\\` + rest[4:]
	}
	return rest
}

func hasUnsafeWindowsTrailingSegment(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '\\' || r == '/' }) {
		if seg == "." || seg == ".." {
			continue
		}
		if strings.TrimRight(seg, ". ") != seg {
			return true
		}
	}
	return false
}

func hasUnsafeWindowsRelSegment(rel string) bool {
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		trimmed := strings.TrimRight(seg, ". ")
		if trimmed == "" || trimmed == "." || trimmed == ".." || trimmed != seg {
			return true
		}
	}
	return false
}

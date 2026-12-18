package pathguard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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
		normRoot = StripWinExtendedPrefix(normRoot)
		normCand = StripWinExtendedPrefix(normCand)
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

// IsWindowsReservedName reports whether name matches a Windows reserved device
// name (CON, PRN, AUX, NUL, COM1..9, LPT1..9), ignoring case, trailing spaces
// before the first dot, and any file extension.
func IsWindowsReservedName(name string) bool {
	base := name
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	switch strings.ToUpper(strings.TrimRight(base, " ")) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

// HasWinExtendedPrefix reports whether p starts with a Windows extended-length
// or device namespace prefix (\\?\, \\.\, //?/, //./, or mixed slash forms).
func HasWinExtendedPrefix(p string) bool {
	return len(p) >= 4 && isWinSlash(p[0]) && isWinSlash(p[1]) && (p[2] == '?' || p[2] == '.') && isWinSlash(p[3])
}

// StripWinExtendedPrefix strips a Windows extended-length or device namespace
// prefix (\\?\, \\.\, //?/, //./, mixed slashes) for UNC paths, WSL UNC hosts
// (wsl.localhost and wsl$, preserving the leading \\), and drive paths. Other
// paths, including non-drive device namespaces, are returned unchanged.
func StripWinExtendedPrefix(p string) string {
	if !HasWinExtendedPrefix(p) {
		return p
	}
	rest := p[4:]
	if len(rest) >= 4 && strings.EqualFold(rest[:3], "UNC") && isWinSlash(rest[3]) {
		return `\\` + rest[4:]
	}
	if isWSLHostPrefix(rest) {
		return `\\` + rest
	}
	if len(rest) >= 2 && isASCIILetter(rest[0]) && rest[1] == ':' && (len(rest) == 2 || isWinSlash(rest[2])) {
		return rest
	}
	return p
}

func isWinSlash(b byte) bool { return b == '\\' || b == '/' }

func isASCIILetter(b byte) bool { return (b|0x20) >= 'a' && (b|0x20) <= 'z' }

func isWSLHostPrefix(s string) bool {
	for _, h := range [...]string{"wsl.localhost", "wsl$"} {
		if len(s) >= len(h) && strings.EqualFold(s[:len(h)], h) && (len(s) == len(h) || isWinSlash(s[len(h)])) {
			return true
		}
	}
	return false
}

type pathLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	pathLocksMu sync.Mutex
	pathLocks   = make(map[string]*pathLockEntry)
)

// LockPath acquires an in-process exclusive lock keyed by the canonicalized
// form of path (Abs + EvalSymlinks fallback + Clean, case-folded on Windows)
// and returns a one-shot unlock function.
func LockPath(path string) func() {
	key := canonicalLockKey(path)
	pathLocksMu.Lock()
	entry, ok := pathLocks[key]
	if !ok {
		entry = &pathLockEntry{}
		pathLocks[key] = entry
	}
	entry.refs++
	pathLocksMu.Unlock()

	entry.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()
			pathLocksMu.Lock()
			entry.refs--
			if entry.refs == 0 {
				delete(pathLocks, key)
			}
			pathLocksMu.Unlock()
		})
	}
}

func canonicalLockKey(path string) string {
	clean := filepath.Clean(path)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	clean = resolveExistingAncestor(clean)
	if runtime.GOOS == "windows" {
		clean = strings.ToLower(StripWinExtendedPrefix(clean))
	}
	return clean
}

func resolveExistingAncestor(p string) string {
	if realPath, err := filepath.EvalSymlinks(p); err == nil {
		return realPath
	}
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append(tail, filepath.Base(cur))
		if realParent, err := filepath.EvalSymlinks(parent); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				realParent = filepath.Join(realParent, tail[i])
			}
			return realParent
		}
		cur = parent
	}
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

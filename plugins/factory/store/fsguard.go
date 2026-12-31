package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrNetworkFilesystem indicates SQLite WAL storage was pointed at a network or FUSE mount.
var ErrNetworkFilesystem = errors.New("store: network or unsupported filesystem rejected")

// CheckLocalFS verifies that path resides on a local filesystem safe for SQLite WAL.
func CheckLocalFS(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return fmt.Errorf("%w: empty path", ErrInvalidArgument)
	}
	if IsNetworkPathSyntax(trimmed) {
		return fmt.Errorf("%w: remote path %q", ErrNetworkFilesystem, trimmed)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return fmt.Errorf("resolve path %q: %w", trimmed, err)
	}
	if IsNetworkPathSyntax(abs) {
		return fmt.Errorf("%w: remote path %q", ErrNetworkFilesystem, abs)
	}
	probe := existingAncestor(abs)
	if resolved, err := filepath.EvalSymlinks(probe); err == nil {
		if IsNetworkPathSyntax(resolved) {
			return fmt.Errorf("%w: symlink targets remote path %q", ErrNetworkFilesystem, resolved)
		}
		probe = resolved
	}
	return checkPlatformFS(probe)
}

// IsNetworkPathSyntax reports whether raw uses UNC, WSL network share, or remote path syntax.
func IsNetworkPathSyntax(raw string) bool {
	p := strings.TrimSpace(raw)
	if p == "" {
		return false
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, `\\?\unc\`) || strings.HasPrefix(lower, `\\.\unc\`) {
		return true
	}
	if strings.HasPrefix(lower, `\\wsl$\`) || strings.HasPrefix(lower, `\\wsl.localhost\`) {
		return true
	}
	if strings.HasPrefix(lower, `//wsl$/`) || strings.HasPrefix(lower, `//wsl.localhost/`) {
		return true
	}
	if strings.HasPrefix(lower, `\\?\`) || strings.HasPrefix(lower, `\\.\`) {
		return false
	}
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`) {
		return true
	}
	return false
}

// FreeDiskBytes returns the available bytes for the volume containing dir.
func FreeDiskBytes(dir string) (uint64, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return 0, fmt.Errorf("resolve dir %q: %w", dir, err)
	}
	return platformFreeDiskBytes(existingAncestor(abs))
}

func existingAncestor(path string) string {
	cur := path
	for {
		if _, err := os.Stat(cur); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur
		}
		cur = parent
	}
}

package termback

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"

	wspath "github.com/Rycen7822/NeoWarp/internal/workspace/path"
)

var (
	// ErrWSLDistroStopped indicates a WSL transcript path was blocked because its distro is stopped.
	ErrWSLDistroStopped = errors.New("termback: wsl distribution is stopped or unavailable")
	// ErrCrossBoundaryFallback indicates a lookup refused to cross the WSL/host filesystem boundary.
	ErrCrossBoundaryFallback = errors.New("termback: cross-boundary wsl/host fallback forbidden")
)

// WSLRunningChecker reports whether a named WSL distribution is currently running without
// waking stopped distributions via \\wsl$ filesystem access.
type WSLRunningChecker interface {
	IsDistroRunning(ctx context.Context, distro string) (bool, error)
}

// WSLRunningCheckerFunc adapts a function to WSLRunningChecker.
type WSLRunningCheckerFunc func(ctx context.Context, distro string) (bool, error)

// IsDistroRunning invokes f(ctx, distro).
func (f WSLRunningCheckerFunc) IsDistroRunning(ctx context.Context, distro string) (bool, error) {
	return f(ctx, distro)
}

// IsWSLPath reports whether p targets a Windows WSL UNC bridge path (\\wsl$ or \\wsl.localhost).
func IsWSLPath(p string) bool {
	return wspath.IsWSLUNC(p)
}

// ExtractWSLDistro parses the WSL distribution name from a UNC path, if present.
func ExtractWSLDistro(p string) (string, bool) {
	u, ok := wspath.ParseWSLUNC(p)
	if !ok || strings.TrimSpace(u.Distro) == "" {
		return "", false
	}
	return u.Distro, true
}

// NeedsWSLHostResolution reports whether p is a WSL UNC path or a guest Linux path on Windows.
func NeedsWSLHostResolution(p string) bool {
	if IsWSLPath(p) {
		return true
	}
	return runtime.GOOS == "windows" && strings.HasPrefix(strings.TrimSpace(p), "/")
}

// GuardWSLPath fails closed before any os.Stat/os.Open when p targets a WSL distribution
// that is not verified running by checker.
func GuardWSLPath(ctx context.Context, p string, checker WSLRunningChecker) error {
	distro, ok := ExtractWSLDistro(p)
	if !ok {
		return nil
	}
	if checker == nil {
		return fmt.Errorf("%w: %s (no running-state checker)", ErrWSLDistroStopped, distro)
	}
	running, err := checker.IsDistroRunning(ctx, distro)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrWSLDistroStopped, distro, err)
	}
	if !running {
		return fmt.Errorf("%w: %s", ErrWSLDistroStopped, distro)
	}
	return nil
}

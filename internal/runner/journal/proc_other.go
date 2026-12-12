//go:build !windows && !linux && !darwin

package journal

import (
	"context"
	"errors"
	"syscall"

	"github.com/Rycen7822/NeoWarp/internal/runner"
)

func inspectOSProcess(ctx context.Context, pid int) (runner.ProcessIdentity, bool, error) {
	if err := ctx.Err(); err != nil {
		return runner.ProcessIdentity{}, false, err
	}
	if pid <= 0 {
		return runner.ProcessIdentity{}, false, nil
	}
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return runner.ProcessIdentity{}, false, nil
	}
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return runner.ProcessIdentity{}, false, err
	}
	// StartTime unknown on unsupported OS; never matches ProcessIdentity.Same.
	return runner.ProcessIdentity{PID: pid, StartTime: 0}, true, nil
}

//go:build windows

package journal

import (
	"context"
	"errors"
	"syscall"

	"github.com/Rycen7822/NeoWarp/internal/runner"
)

const (
	winProcessQueryLimitedInfo = 0x1000
	winStatusStillActive       = 259
	winErrAccessDenied         = syscall.Errno(5)
	winErrInvalidParameter     = syscall.Errno(87)
)

func inspectOSProcess(ctx context.Context, pid int) (runner.ProcessIdentity, bool, error) {
	if err := ctx.Err(); err != nil {
		return runner.ProcessIdentity{}, false, err
	}
	if pid <= 0 {
		return runner.ProcessIdentity{}, false, nil
	}
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		if errors.Is(err, winErrInvalidParameter) {
			return runner.ProcessIdentity{}, false, nil
		}
		if errors.Is(err, winErrAccessDenied) {
			// Process exists under another security context; StartTime is
			// unknown (0) so ProcessIdentity.Same will never match it.
			return runner.ProcessIdentity{PID: pid, StartTime: 0}, true, nil
		}
		return runner.ProcessIdentity{}, false, nil
	}
	defer func() { _ = syscall.CloseHandle(h) }()

	var exitCode uint32
	if err := syscall.GetExitCodeProcess(h, &exitCode); err != nil {
		return runner.ProcessIdentity{}, false, err
	}
	if exitCode != winStatusStillActive {
		return runner.ProcessIdentity{}, false, nil
	}

	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return runner.ProcessIdentity{}, false, err
	}
	startTime := (uint64(creation.HighDateTime) << 32) | uint64(creation.LowDateTime)
	return runner.ProcessIdentity{PID: pid, StartTime: startTime}, true, nil
}

//go:build linux

package journal

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return runner.ProcessIdentity{}, false, nil
		}
		if errors.Is(err, os.ErrPermission) {
			// PID exists but unreadable; zero StartTime prevents claiming it.
			return runner.ProcessIdentity{PID: pid, StartTime: 0}, true, nil
		}
		return runner.ProcessIdentity{}, false, err
	}
	state, startTime, ok := parseProcStat(data)
	if !ok {
		return runner.ProcessIdentity{PID: pid, StartTime: 0}, true, nil
	}
	if state == 'Z' || state == 'X' || state == 'x' {
		return runner.ProcessIdentity{}, false, nil
	}
	return runner.ProcessIdentity{PID: pid, StartTime: startTime}, true, nil
}

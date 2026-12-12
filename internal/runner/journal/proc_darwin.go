//go:build darwin

package journal

import (
	"context"
	"errors"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"golang.org/x/sys/unix"
)

func inspectOSProcess(ctx context.Context, pid int) (runner.ProcessIdentity, bool, error) {
	if err := ctx.Err(); err != nil {
		return runner.ProcessIdentity{}, false, err
	}
	if pid <= 0 {
		return runner.ProcessIdentity{}, false, nil
	}

	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
			// Process exists under another security context; StartTime is
			// unknown (0) so ProcessIdentity.Same will never match it.
			return runner.ProcessIdentity{PID: pid, StartTime: 0}, true, nil
		}
		if errors.Is(err, unix.ESRCH) || errors.Is(err, unix.ENOENT) {
			return runner.ProcessIdentity{}, false, nil
		}
		if errors.Is(err, unix.EIO) {
			// SysctlKinfoProc returns EIO when kern.proc.pid returns 0 bytes
			// (process exited/missing or hidden from another security context).
			if errors.Is(unix.Kill(pid, 0), unix.EPERM) {
				return runner.ProcessIdentity{PID: pid, StartTime: 0}, true, nil
			}
			return runner.ProcessIdentity{}, false, nil
		}
		return runner.ProcessIdentity{}, false, err
	}
	if kp == nil {
		return runner.ProcessIdentity{}, false, nil
	}

	id, alive := parseDarwinKinfoProc(
		pid,
		kp.Proc.P_pid,
		kp.Proc.P_stat,
		kp.Proc.P_starttime.Sec,
		kp.Proc.P_starttime.Usec,
	)
	return id, alive, nil
}

//go:build darwin

package journal

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
)

func inspectOSProcess(ctx context.Context, pid int) (runner.ProcessIdentity, bool, error) {
	if err := ctx.Err(); err != nil {
		return runner.ProcessIdentity{}, false, err
	}
	if pid <= 0 {
		return runner.ProcessIdentity{}, false, nil
	}
	if err := syscall.Kill(pid, 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return runner.ProcessIdentity{}, false, nil
		}
		if !errors.Is(err, syscall.EPERM) {
			return runner.ProcessIdentity{}, false, err
		}
	}

	cmd := exec.CommandContext(ctx, "/bin/ps", "-p", strconv.Itoa(pid), "-o", "stat=,lstart=")
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC"}
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return runner.ProcessIdentity{}, false, ctx.Err()
		}
		return runner.ProcessIdentity{}, false, nil
	}
	line := strings.TrimSpace(string(bytes.TrimSpace(out)))
	if line == "" {
		return runner.ProcessIdentity{}, false, nil
	}
	idx := strings.IndexAny(line, " \t")
	if idx < 0 {
		return runner.ProcessIdentity{PID: pid, StartTime: 0}, true, nil
	}
	stat := line[:idx]
	if strings.HasPrefix(stat, "Z") {
		return runner.ProcessIdentity{}, false, nil
	}
	lstart := strings.TrimSpace(line[idx+1:])
	parsed, parseErr := time.Parse("Mon Jan _2 15:04:05 2006", lstart)
	if parseErr != nil || parsed.UnixNano() <= 0 {
		return runner.ProcessIdentity{PID: pid, StartTime: 0}, true, nil
	}
	return runner.ProcessIdentity{PID: pid, StartTime: uint64(parsed.UnixNano())}, true, nil
}

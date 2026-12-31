//go:build unix

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	unixHostHashOnce sync.Once
	unixHostHashVal  string
)

// CurrentProcessSpaceHash returns the host+boot+PID-namespace hash for safe PID comparison.
func CurrentProcessSpaceHash() string {
	unixHostHashOnce.Do(func() {
		unixHostHashVal = computeUnixProcessSpaceHash()
	})
	return unixHostHashVal
}

// DefaultProcessProbe builds a native Unix OS probe using kill(pid,0), kill(-pgid,0), and start time.
func DefaultProcessProbe(
	bootID string,
	leaseFn func(ctx context.Context, bootID string, touchedAtMS int64) (ControllerInstanceState, error),
) ProcessProbe {
	return ProcessProbe{
		BootID:            bootID,
		HostHash:          CurrentProcessSpaceHash(),
		StartPrecisionMS:  UnixStartPrecisionMS,
		PIDExists:         unixPIDExists,
		ReadStartedAtMS:   unixProcessStartTimeMS,
		ProcessGroupAlive: unixProcessGroupAlive,
		ControllerLease:   leaseFn,
	}
}

// CurrentProcessStartTimeMS returns this process's OS-observed creation timestamp in Unix ms.
func CurrentProcessStartTimeMS() (int64, error) {
	return unixProcessStartTimeMS(os.Getpid())
}

// CurrentProcessStartTime100ns returns 0 on Unix where 100ns FILETIME ticks do not apply.
func CurrentProcessStartTime100ns() (int64, error) {
	return 0, nil
}

func computeUnixProcessSpaceHash() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return UnknownProcessSpace
	}
	parts := []string{strings.TrimSpace(host)}
	switch runtime.GOOS {
	case "linux":
		bootID, err1 := os.ReadFile("/proc/sys/kernel/random/boot_id")
		nsLink, err2 := os.Readlink("/proc/self/ns/pid")
		b := strings.TrimSpace(string(bootID))
		ns := strings.TrimSpace(nsLink)
		if err1 != nil || err2 != nil || b == "" || ns == "" {
			return UnknownProcessSpace
		}
		parts = append(parts, b, ns)
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		out, err := exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", "kern.bootsessionuuid").Output()
		session := strings.ToLower(strings.TrimSpace(string(out)))
		if err != nil || len(session) != 36 {
			return UnknownProcessSpace
		}
		parts = append(parts, session)
	default:
		return UnknownProcessSpace
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:32]
}

func unixPIDExists(pid int) (bool, error) {
	if pid <= 0 {
		return false, nil
	}
	err := syscall.Kill(pid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true, nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	return false, err
}

func unixProcessGroupAlive(pgid int) (bool, error) {
	if pgid <= 0 {
		return false, nil
	}
	err := syscall.Kill(-pgid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true, nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	return false, err
}

func unixProcessStartTimeMS(pid int) (int64, error) {
	if pid <= 0 {
		return 0, fmt.Errorf("invalid pid %d", pid)
	}
	if runtime.GOOS == "linux" {
		if ms, err := linuxProcStartTimeMS(pid); err == nil && ms > 0 {
			return ms, nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "lstart=")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	text := strings.Join(strings.Fields(strings.TrimSpace(string(out))), " ")
	if text == "" {
		return 0, fmt.Errorf("empty ps lstart for pid %d", pid)
	}
	parsed, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", text, time.Local)
	if err != nil {
		return 0, err
	}
	return parsed.UTC().UnixMilli(), nil
}

func linuxProcStartTimeMS(pid int) (int64, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	line := string(raw)
	rparen := strings.LastIndexByte(line, ')')
	if rparen < 0 || rparen+1 >= len(line) {
		return 0, fmt.Errorf("malformed /proc/%d/stat", pid)
	}
	fields := strings.Fields(line[rparen+1:])
	if len(fields) < 20 {
		return 0, fmt.Errorf("short /proc/%d/stat", pid)
	}
	startTicks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil || startTicks < 0 {
		return 0, fmt.Errorf("parse starttime ticks: %w", err)
	}
	btimeSec, err := linuxBootTimeSec()
	if err != nil {
		return 0, err
	}
	const clkTck = int64(100)
	return btimeSec*1000 + (startTicks*1000)/clkTck, nil
}

func linuxBootTimeSec() (int64, error) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "btime ") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				return strconv.ParseInt(fields[1], 10, 64)
			}
		}
	}
	return 0, fmt.Errorf("btime missing in /proc/stat")
}

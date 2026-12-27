//go:build linux || darwin || freebsd || openbsd || netbsd

package procutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const processStartTimeToleranceSec int64 = 5

func PrepareProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// PrepareDetached starts cmd in a new Unix session (Setsid) so it survives parent exit and HUP.
func PrepareDetached(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
}

func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ProcessStartTimeUnix returns the UTC Unix creation timestamp of pid, or 0 if unavailable.
func ProcessStartTimeUnix(pid int) int64 {
	if pid <= 0 || syscall.Kill(pid, 0) != nil {
		return 0
	}
	if runtime.GOOS == "linux" {
		state, startSec, ok := linuxProcStat(pid)
		if !ok || state == 'Z' || state == 'X' {
			return 0
		}
		return startSec
	}
	state, startSec, _, ok := unixPSProcessInfo(pid)
	if !ok || strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X") {
		return 0
	}
	return startSec
}

// IsSameProcess verifies pid is still alive for the current user and matches optional exe and start time.
func IsSameProcess(pid int, exePath string, startedAtUnix int64) bool {
	if pid <= 0 {
		return false
	}
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	wantExe := strings.TrimSpace(exePath)
	if runtime.GOOS == "linux" {
		if state, actualStart, ok := linuxProcStat(pid); ok {
			if state == 'Z' || state == 'X' {
				return false
			}
			if startedAtUnix > 0 && actualStart > 0 && !withinStartTolerance(actualStart, startedAtUnix) {
				return false
			}
		}
		if wantExe != "" {
			actualExe := linuxProcExe(pid)
			if actualExe == "" || !unixExeMatches(actualExe, wantExe) {
				return false
			}
		}
		return true
	}
	if startedAtUnix > 0 || wantExe != "" {
		state, actualStart, actualExe, ok := unixPSProcessInfo(pid)
		if !ok || strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X") {
			return false
		}
		if startedAtUnix > 0 && actualStart > 0 && !withinStartTolerance(actualStart, startedAtUnix) {
			return false
		}
		if wantExe != "" && !unixExeMatches(actualExe, wantExe) {
			return false
		}
	}
	return true
}

func withinStartTolerance(actual, expected int64) bool {
	diff := actual - expected
	return diff >= -processStartTimeToleranceSec && diff <= processStartTimeToleranceSec
}

func linuxProcStat(pid int) (byte, int64, bool) {
	rawBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, false
	}
	raw := string(rawBytes)
	closeParen := strings.LastIndexByte(raw, ')')
	if closeParen < 0 || closeParen+1 >= len(raw) {
		return 0, 0, false
	}
	fields := strings.Fields(raw[closeParen+1:])
	if len(fields) <= 19 || len(fields[0]) == 0 {
		return 0, 0, false
	}
	state := fields[0][0]
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil || ticks < 0 {
		return state, 0, true
	}
	btime := linuxBootTimeUnix()
	if btime <= 0 {
		return state, 0, true
	}
	return state, btime + ticks/100, true
}

func linuxBootTimeUnix() int64 {
	rawBytes, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(rawBytes), "\n") {
		if strings.HasPrefix(line, "btime ") {
			val, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64)
			if err == nil && val > 0 {
				return val
			}
		}
	}
	return 0
}

func linuxProcExe(pid int) string {
	target, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(target, " (deleted)"))
}

func unixPSProcessInfo(pid int) (string, int64, string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-ww", "-p", strconv.Itoa(pid), "-o", "state=,lstart=,comm=")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	if err != nil {
		return "", 0, "", false
	}
	line := strings.TrimSpace(string(out))
	if line == "" {
		return "", 0, "", false
	}
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = strings.TrimSpace(line[:nl])
	}
	tokens := make([]string, 0, 6)
	pos := 0
	for len(tokens) < 6 && pos < len(line) {
		for pos < len(line) && (line[pos] == ' ' || line[pos] == '\t') {
			pos++
		}
		if pos >= len(line) {
			break
		}
		start := pos
		for pos < len(line) && line[pos] != ' ' && line[pos] != '\t' {
			pos++
		}
		tokens = append(tokens, line[start:pos])
	}
	if len(tokens) < 6 {
		return "", 0, "", false
	}
	var startSec int64
	if parsed, err := time.Parse("Mon Jan 2 15:04:05 2006", strings.Join(tokens[1:6], " ")); err == nil {
		startSec = parsed.Unix()
	}
	return tokens[0], startSec, strings.TrimSpace(line[pos:]), true
}

func normalizeUnixProcessPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		trimmed = abs
	}
	cleaned := filepath.Clean(trimmed)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
		cleaned = filepath.Clean(resolved)
	}
	return cleaned
}

func unixExeMatches(actual, want string) bool {
	wantNorm := normalizeUnixProcessPath(want)
	actualTrim := strings.TrimSpace(actual)
	if wantNorm == "" || actualTrim == "" {
		return false
	}
	if strings.HasPrefix(actualTrim, "/") {
		return normalizeUnixProcessPath(actualTrim) == wantNorm
	}
	return filepath.Base(actualTrim) == filepath.Base(wantNorm)
}

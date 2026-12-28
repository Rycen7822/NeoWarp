//go:build !windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxUnixSocketPathLen         = 72
	processStartTimeToleranceSec = int64(5)
)

func resolveDaemonEndpoint(explicitPipe, appRoot, explicitDataDir string) string {
	trimmed := strings.TrimSpace(explicitPipe)
	if trimmed != "" && trimmed != DefaultDaemonPipeName {
		return trimmed
	}
	dataDir := strings.TrimSpace(explicitDataDir)
	if dataDir == "" {
		dataDir = resolveShimDataDir(appRoot)
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return DefaultDaemonPipeName
	}
	return resolveUnixDaemonSocketPath(abs, os.Getuid())
}

func resolveUnixDaemonSocketPath(absDataDir string, uid int) string {
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(absDataDir), `\`, "/"))
	candidate := path.Join(clean, "run", "neowarpd.sock")
	if len(candidate) <= maxUnixSocketPathLen {
		return candidate
	}
	if uid < 0 {
		uid = 0
	}
	sum := sha256.Sum256([]byte(clean))
	return fmt.Sprintf("/tmp/nw-%d-%s/d.sock", uid, hex.EncodeToString(sum[:8]))
}

func openDrainPipe(ctx context.Context, pipeName string) (drainPipeConn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(pipeName, "@") {
		if _, statErr := os.Stat(pipeName); errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %v", os.ErrNotExist, statErr)
		}
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", pipeName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) ||
			errors.Is(err, syscall.ENOENT) ||
			errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("%w: %v", os.ErrNotExist, err)
		}
		return nil, err
	}
	return conn, nil
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

func isSameProcess(pid int, exePath string, startedAtUnix int64) bool {
	if !isProcessAlive(pid) {
		return false
	}
	wantExe := strings.TrimSpace(exePath)
	if runtime.GOOS == "linux" {
		if state, actualStart, ok := shimLinuxProcStat(pid); ok {
			if state == 'Z' || state == 'X' {
				return false
			}
			if startedAtUnix > 0 && actualStart > 0 && !shimWithinStartTolerance(actualStart, startedAtUnix) {
				return false
			}
		}
		if wantExe != "" {
			actualExe := shimLinuxProcExe(pid)
			if actualExe == "" || !shimUnixExeMatches(actualExe, wantExe) {
				return false
			}
		}
		return true
	}
	if startedAtUnix > 0 || wantExe != "" {
		state, actualStart, actualExe, ok := shimUnixPSProcessInfo(pid)
		if !ok || strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X") {
			return false
		}
		if startedAtUnix > 0 && actualStart > 0 && !shimWithinStartTolerance(actualStart, startedAtUnix) {
			return false
		}
		if wantExe != "" && !shimUnixExeMatches(actualExe, wantExe) {
			return false
		}
	}
	return true
}

func shimWithinStartTolerance(actual, expected int64) bool {
	diff := actual - expected
	return diff >= -processStartTimeToleranceSec && diff <= processStartTimeToleranceSec
}

func shimLinuxProcStat(pid int) (byte, int64, bool) {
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
	btime := shimLinuxBootTimeUnix()
	if btime <= 0 {
		return state, 0, true
	}
	return state, btime + ticks/100, true
}

func shimLinuxBootTimeUnix() int64 {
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

func shimLinuxProcExe(pid int) string {
	target, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(target, " (deleted)"))
}

func shimUnixPSProcessInfo(pid int) (string, int64, string, bool) {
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

func shimNormalizeUnixPath(p string) string {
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

func shimUnixExeMatches(actual, want string) bool {
	wantNorm := shimNormalizeUnixPath(want)
	actualTrim := strings.TrimSpace(actual)
	if wantNorm == "" || actualTrim == "" {
		return false
	}
	if strings.HasPrefix(actualTrim, "/") {
		return shimNormalizeUnixPath(actualTrim) == wantNorm
	}
	return filepath.Base(actualTrim) == filepath.Base(wantNorm)
}

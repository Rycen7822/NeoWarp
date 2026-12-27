//go:build windows

package procutil

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	winCreateNewProcessGroup     uint32        = 0x00000200
	winCreateBreakawayFromJob    uint32        = 0x01000000
	winStatusStillActive         uint32        = 259
	winErrorInsufficientBuffer   syscall.Errno = 122
	processStartTimeToleranceSec int64         = 5
)

var procQueryFullProcessImageNameW = kernel32DLL.NewProc("QueryFullProcessImageNameW")

// PrepareProcessGroup hides cmd's console window and starts it in a new process group.
func PrepareProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	HideWindow(cmd)
	cmd.SysProcAttr.CreationFlags |= winCreateNewProcessGroup
}

// PrepareDetached starts cmd in a hidden process group, breaking away from a parent Job when permitted.
func PrepareDetached(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	HideWindow(cmd)
	flags := winCreateNewProcessGroup
	if CanBreakawayFromCurrentJob() {
		flags |= winCreateBreakawayFromJob
	}
	cmd.SysProcAttr.CreationFlags |= flags
}

func IsProcessAlive(pid int) bool {
	h, ok := openAliveProcess(pid)
	if !ok {
		return false
	}
	_ = syscall.CloseHandle(h)
	return true
}

// ProcessStartTimeUnix returns the UTC Unix creation timestamp of pid, or 0 if unavailable.
func ProcessStartTimeUnix(pid int) int64 {
	h, ok := openAliveProcess(pid)
	if !ok {
		return 0
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	return handleStartTimeUnix(h)
}

// IsSameProcess verifies pid is still alive and matches optional executable path and start time.
func IsSameProcess(pid int, exePath string, startedAtUnix int64) bool {
	h, ok := openAliveProcess(pid)
	if !ok {
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()

	if startedAtUnix > 0 {
		actualStart := handleStartTimeUnix(h)
		if actualStart > 0 {
			diff := actualStart - startedAtUnix
			if diff < -processStartTimeToleranceSec || diff > processStartTimeToleranceSec {
				return false
			}
		}
	}
	if wantExe := normalizeProcessPath(exePath); wantExe != "" {
		actualExe := normalizeProcessPath(handleExePath(h))
		if actualExe == "" || actualExe != wantExe {
			return false
		}
	}
	return true
}

func openAliveProcess(pid int) (syscall.Handle, bool) {
	if pid <= 0 {
		return 0, false
	}
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return 0, false
	}
	var exitCode uint32
	if err := syscall.GetExitCodeProcess(h, &exitCode); err != nil || exitCode != winStatusStillActive {
		_ = syscall.CloseHandle(h)
		return 0, false
	}
	return h, true
}

func handleStartTimeUnix(h syscall.Handle) int64 {
	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return 0
	}
	if creation.HighDateTime == 0 && creation.LowDateTime == 0 {
		return 0
	}
	ns := creation.Nanoseconds()
	if ns <= 0 {
		return 0
	}
	return ns / int64(time.Second)
}

func handleExePath(h syscall.Handle) string {
	for size := uint32(1024); size <= 32768; size *= 2 {
		buf := make([]uint16, size)
		n := size
		r1, _, callErr := procQueryFullProcessImageNameW.Call(
			uintptr(h),
			0,
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&n)),
		)
		if r1 != 0 && n > 0 {
			return syscall.UTF16ToString(buf[:n])
		}
		if !errors.Is(callErr, winErrorInsufficientBuffer) {
			return ""
		}
	}
	return ""
}

func normalizeProcessPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, `\\?\UNC\`) {
		trimmed = `\\` + strings.TrimPrefix(trimmed, `\\?\UNC\`)
	} else if strings.HasPrefix(trimmed, `\\?\`) {
		trimmed = strings.TrimPrefix(trimmed, `\\?\`)
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		trimmed = abs
	}
	cleaned := filepath.Clean(trimmed)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
		cleaned = filepath.Clean(resolved)
	}
	return strings.ToLower(cleaned)
}

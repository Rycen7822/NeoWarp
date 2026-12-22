//go:build windows

package procutil

import (
	"os/exec"
	"syscall"
)

const (
	winCreateNewProcessGroup  uint32 = 0x00000200
	winCreateBreakawayFromJob uint32 = 0x01000000
	winStatusStillActive      uint32 = 259
)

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
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()

	var exitCode uint32
	if err := syscall.GetExitCodeProcess(h, &exitCode); err != nil {
		return false
	}
	return exitCode == winStatusStillActive
}

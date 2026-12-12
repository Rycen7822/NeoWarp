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

// PrepareProcessGroup configures cmd on Windows to hide its console window and
// start in a fresh process group.
func PrepareProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	HideWindow(cmd)
	cmd.SysProcAttr.CreationFlags |= winCreateNewProcessGroup
}

// PrepareDetached configures cmd on Windows to start in its own hidden process
// group (breaking away from a parent Job Object when permitted) so a persistent
// child survives parent exit.
func PrepareDetached(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	flags := winCreateNewProcessGroup | createNoWindow
	if CanBreakawayFromCurrentJob() {
		flags |= winCreateBreakawayFromJob
	}
	cmd.SysProcAttr.CreationFlags |= flags
}

// IsProcessAlive reports whether an OS process with pid is currently running.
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

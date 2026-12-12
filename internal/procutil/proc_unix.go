//go:build linux || darwin || freebsd || openbsd || netbsd

package procutil

import (
	"errors"
	"os/exec"
	"syscall"
)

// PrepareProcessGroup configures cmd to start in its own Unix process group.
func PrepareProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// PrepareDetached places cmd in a new Unix session (Setsid) so a persistent
// child survives parent exit and terminal hangup.
func PrepareDetached(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
}

// IsProcessAlive reports whether an OS process with pid is currently running.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

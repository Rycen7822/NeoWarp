//go:build windows

package procutil

import (
	"os/exec"
	"syscall"
)

const winCreateNoWindow uint32 = 0x08000000

// HideWindow configures cmd to run without creating a visible console window on Windows.
func HideWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= winCreateNoWindow
}

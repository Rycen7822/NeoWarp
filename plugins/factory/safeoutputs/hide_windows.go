//go:build windows

package safeoutputs

import (
	"os/exec"
	"syscall"
)

const winCreateNoWindow uint32 = 0x08000000

func hideSubprocessWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= winCreateNoWindow
}

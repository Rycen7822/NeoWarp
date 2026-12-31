//go:build windows

package blueprint

import (
	"os/exec"
	"syscall"
)

const winCreateNoWindow = 0x08000000

func configureSubprocess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: winCreateNoWindow,
	}
}

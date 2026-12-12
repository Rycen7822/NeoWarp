//go:build windows

package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func buildShellCommand(script string) *exec.Cmd {
	comspec := os.Getenv("ComSpec")
	if comspec == "" {
		comspec = "cmd.exe"
	}
	cmd := exec.Command(comspec)
	quoted := comspec
	if strings.Contains(comspec, " ") {
		quoted = `"` + comspec + `"`
	}
	// Pass raw Windows cmd.exe /d /s /c command line cleanly.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: quoted + ` /d /s /c "` + script + `"`,
	}
	return cmd
}

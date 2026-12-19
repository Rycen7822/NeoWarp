//go:build windows

package novt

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
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: quoted + ` /d /s /c "` + script + `"`,
	}
	return cmd
}

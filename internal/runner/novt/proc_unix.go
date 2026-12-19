//go:build !windows

package novt

import "os/exec"

func buildShellCommand(script string) *exec.Cmd {
	return exec.Command("/bin/sh", "-c", script)
}

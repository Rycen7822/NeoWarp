//go:build !windows

package main

import "os/exec"

func buildShellCommand(script string) *exec.Cmd {
	return exec.Command("/bin/sh", "-c", script)
}

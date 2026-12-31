//go:build !windows

package policy

import "os/exec"

func hideSubprocessWindow(_ *exec.Cmd) {}

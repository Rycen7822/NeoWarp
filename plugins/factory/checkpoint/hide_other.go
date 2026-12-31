//go:build !windows

package checkpoint

import "os/exec"

func hideSubprocessWindow(_ *exec.Cmd) {}

//go:build !windows

package safeoutputs

import "os/exec"

func hideSubprocessWindow(_ *exec.Cmd) {}

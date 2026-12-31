//go:build !windows

package blueprint

import "os/exec"

func configureSubprocess(_ *exec.Cmd) {}

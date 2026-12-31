//go:build !windows

package engine

import "os/exec"

func hideEngineSubprocess(_ *exec.Cmd) {}

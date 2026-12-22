//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd

package procutil

import "os/exec"

func PrepareProcessGroup(*exec.Cmd) {}

func PrepareDetached(*exec.Cmd) {}

func IsProcessAlive(int) bool { return false }

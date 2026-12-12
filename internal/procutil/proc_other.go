//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd

package procutil

import "os/exec"

// PrepareProcessGroup is a no-op on unsupported operating systems.
func PrepareProcessGroup(*exec.Cmd) {}

// PrepareDetached is a no-op on unsupported operating systems.
func PrepareDetached(*exec.Cmd) {}

// IsProcessAlive returns false on unsupported operating systems.
func IsProcessAlive(int) bool { return false }

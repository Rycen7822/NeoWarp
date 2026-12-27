//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd

package procutil

import "os/exec"

func PrepareProcessGroup(*exec.Cmd) {}

func PrepareDetached(*exec.Cmd) {}

func IsProcessAlive(int) bool { return false }

// ProcessStartTimeUnix returns 0 on unsupported platforms.
func ProcessStartTimeUnix(int) int64 { return 0 }

// IsSameProcess returns false on unsupported platforms.
func IsSameProcess(int, string, int64) bool { return false }

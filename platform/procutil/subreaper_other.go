//go:build !linux

package procutil

import "os/exec"

func EnableChildSubreaper() error {
	return nil
}

func applyLinuxPdeathsig(_ *exec.Cmd) {}

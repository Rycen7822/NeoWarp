//go:build !windows

package preview

import "os/exec"

func executeExternalOpen(spec ExternalOpenSpec) error {
	cmd := exec.Command(spec.Command, spec.Args...)
	return cmd.Start()
}

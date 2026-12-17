//go:build !windows

package triggers

import (
	"errors"
	"os/exec"
	"strings"
)

func buildPrecheckCommand(command string) (*exec.Cmd, error) {
	if strings.ContainsRune(command, '\x00') {
		return nil, errors.New("precheck command cannot contain NUL characters")
	}
	return exec.Command("/bin/sh", "-c", command), nil
}

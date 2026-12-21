//go:build !windows

package wslbridge

import (
	"os/exec"
	"testing"
)

func assertHiddenWindowAttr(*testing.T, *exec.Cmd) {}

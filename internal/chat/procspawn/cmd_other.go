//go:build !windows

package procspawn

import "os/exec"

func applyVerbatimCmdLine(*exec.Cmd, string) {}

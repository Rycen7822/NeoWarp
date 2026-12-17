//go:build windows

package triggers

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func buildPrecheckCommand(command string) (*exec.Cmd, error) {
	if strings.ContainsAny(command, "\x00\r\n") {
		return nil, errors.New("windows precheck command cannot contain NUL or newline characters")
	}
	cmdPath := "cmd.exe"
	if sysRoot := strings.TrimSpace(os.Getenv("SystemRoot")); sysRoot != "" {
		candidate := filepath.Join(sysRoot, "System32", "cmd.exe")
		if _, err := os.Stat(candidate); err == nil {
			cmdPath = candidate
		}
	}
	cmd := exec.Command(cmdPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: fmt.Sprintf(`"%s" /d /v:off /s /c "%s"`, cmdPath, command),
	}
	return cmd, nil
}

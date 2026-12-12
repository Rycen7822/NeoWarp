//go:build windows

package extensions

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

const (
	winProcessQueryLimitedInfo = 0x1000
	winStatusStillActive       = 259
	winCreateNewProcessGroup   = 0x00000200
)

type processTree struct {
	job *procutil.Job
}

func prepareProcessCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	procutil.HideWindow(cmd)
	cmd.SysProcAttr.CreationFlags |= winCreateNewProcessGroup
}

func newProcessTree() (*processTree, error) {
	j, err := procutil.NewJob()
	if err != nil {
		return nil, fmt.Errorf("extensions: %w", err)
	}
	return &processTree{job: j}, nil
}

func (p *processTree) Attach(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("extensions: invalid pid %d", pid)
	}
	err := p.job.AssignProcess(pid)
	if errors.Is(err, procutil.ErrJobClosed) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("extensions: %w", err)
	}
	return nil
}

func (p *processTree) ActiveProcesses() (int, bool) {
	n, err := p.job.ActiveProcessCount()
	if err != nil {
		return 0, false
	}
	return int(n), true
}

func (p *processTree) Kill() error {
	if err := p.job.Terminate(1); err != nil {
		return fmt.Errorf("extensions: %w", err)
	}
	return nil
}

func (p *processTree) Close() error {
	return p.Kill()
}

// IsProcessAlive reports whether an OS process with pid is currently running.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()

	var exitCode uint32
	if err := syscall.GetExitCodeProcess(h, &exitCode); err != nil {
		return false
	}
	return exitCode == winStatusStillActive
}

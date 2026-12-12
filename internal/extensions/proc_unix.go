//go:build linux || darwin || freebsd || openbsd || netbsd

package extensions

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

type processTree struct {
	job *procutil.Job
}

func prepareProcessCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func newProcessTree() (*processTree, error) {
	j, err := procutil.NewJob()
	if err != nil {
		return nil, err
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
	return err
}

func (p *processTree) ActiveProcesses() (int, bool) {
	n, err := p.job.ActiveProcessCount()
	if err != nil {
		return 0, false
	}
	return int(n), n == 0
}

func (p *processTree) Kill() error {
	return p.job.Close()
}

func (p *processTree) Close() error {
	return p.Kill()
}

// IsProcessAlive reports whether an OS process with pid is currently running.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

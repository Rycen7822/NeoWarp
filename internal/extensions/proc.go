package extensions

import (
	"errors"
	"fmt"
	"os/exec"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

type processTree struct {
	job *procutil.Job
}

func prepareProcessCmd(cmd *exec.Cmd) {
	procutil.PrepareProcessGroup(cmd)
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
	return procutil.IsProcessAlive(pid)
}

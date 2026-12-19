package novt

import (
	"os"
	"os/exec"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

type processGroup struct {
	job  *procutil.Job
	proc *os.Process
	done atomic.Bool
}

func attachProcessGroup(cmd *exec.Cmd) *processGroup {
	pg := &processGroup{proc: cmd.Process}
	if cmd.Process == nil || cmd.Process.Pid <= 0 {
		return pg
	}
	job, err := procutil.NewJob()
	if err != nil {
		return pg
	}
	if err := job.AssignProcess(cmd.Process.Pid); err != nil {
		_ = job.Close()
		return pg
	}
	pg.job = job
	return pg
}

func (pg *processGroup) Kill() {
	if pg == nil || !pg.done.CompareAndSwap(false, true) {
		return
	}
	if pg.job != nil {
		_ = pg.job.Terminate(1)
		return
	}
	if pg.proc != nil {
		_ = pg.proc.Kill()
	}
}

func (pg *processGroup) Close() {
	if pg == nil {
		return
	}
	pg.done.Store(true)
	if pg.job != nil {
		_ = pg.job.Close()
	}
}

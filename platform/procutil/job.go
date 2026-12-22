package procutil

import (
	"errors"
	"os/exec"
)

var (
	// ErrInvalidPID is returned for a non-positive PID or zero process handle.
	ErrInvalidPID = errors.New("procutil: invalid process id")
	ErrJobClosed  = errors.New("procutil: job is closed")
	ErrNilCmd     = errors.New("procutil: nil exec.Cmd")
)

type JobStartOptions struct {
	// Job reuses a caller-owned Job; when non-nil, JobProcess.Close leaves it open.
	Job *Job
	// BreakawayFromParentJob sets CREATE_BREAKAWAY_FROM_JOB on Windows when permitted.
	BreakawayFromParentJob bool
}

type JobProcess struct {
	Cmd               *exec.Cmd
	Job               *Job
	AssignedBeforeRun bool
	ownsJob           bool
}

func (p *JobProcess) PID() int {
	if p == nil || p.Cmd == nil || p.Cmd.Process == nil {
		return 0
	}
	return p.Cmd.Process.Pid
}

func (p *JobProcess) Wait() error {
	if p == nil || p.Cmd == nil {
		return ErrNilCmd
	}
	return p.Cmd.Wait()
}

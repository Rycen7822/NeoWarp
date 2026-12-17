package procutil

import (
	"errors"
	"os/exec"
)

var (
	// ErrInvalidPID is returned when a non-positive PID or zero process handle
	// is supplied to Job.AssignProcess or Job.AssignHandle.
	ErrInvalidPID = errors.New("procutil: invalid process id")
	// ErrJobClosed is returned when assigning to an already-closed Job.
	ErrJobClosed = errors.New("procutil: job is closed")
	// ErrNilCmd is returned when StartInJob receives a nil *exec.Cmd.
	ErrNilCmd = errors.New("procutil: nil exec.Cmd")
)

// JobStartOptions configures cross-platform process-tree launch via StartInJob.
type JobStartOptions struct {
	// Job optionally reuses an existing Job instead of creating a private one.
	// When non-nil, JobProcess.Close leaves the caller-owned Job open.
	Job *Job
	// BreakawayFromParentJob requests CREATE_BREAKAWAY_FROM_JOB on Windows when
	// the caller's current Job Object permits breakaway.
	BreakawayFromParentJob bool
}

// JobProcess pairs a started *exec.Cmd with its owning Job for deterministic
// process-tree termination and cleanup.
type JobProcess struct {
	Cmd               *exec.Cmd
	Job               *Job
	AssignedBeforeRun bool
	ownsJob           bool
}

// PID returns the OS process ID of the started command, or 0 if unavailable.
func (p *JobProcess) PID() int {
	if p == nil || p.Cmd == nil || p.Cmd.Process == nil {
		return 0
	}
	return p.Cmd.Process.Pid
}

// Wait waits for the started command to exit.
func (p *JobProcess) Wait() error {
	if p == nil || p.Cmd == nil {
		return ErrNilCmd
	}
	return p.Cmd.Wait()
}

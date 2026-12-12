//go:build windows

package pty

import (
	"errors"
	"os/exec"
	"syscall"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

const (
	winCreateNewProcessGroup  = 0x00000200
	winCreateNoWindow         = 0x08000000
	winCreateBreakawayFromJob = 0x01000000
)

// SessionJob owns an independent per-session Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE. Because neowarp-pty-runner owns this Job
// Object independently from the GUI, GUI disconnect does not affect the session,
// while cancelling or closing the session deterministically reaps only its own
// process tree.
type SessionJob struct {
	job *procutil.Job
}

// NewSessionJob creates an independent unnamed Windows Job Object configured
// with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE.
func NewSessionJob() (*SessionJob, error) {
	j, err := procutil.NewJob()
	if err != nil {
		return nil, err
	}
	return &SessionJob{job: j}, nil
}

// AssignProcess assigns pid (and all its future descendants) to this Job Object.
func (j *SessionJob) AssignProcess(pid int) error {
	err := j.job.AssignProcess(pid)
	switch {
	case errors.Is(err, procutil.ErrInvalidPID):
		return ErrInvalidPID
	case errors.Is(err, procutil.ErrJobClosed):
		return ErrSessionJobClosed
	default:
		return err
	}
}

// ActiveProcessCount returns the number of live processes in this Job Object.
func (j *SessionJob) ActiveProcessCount() (uint32, error) {
	return j.job.ActiveProcessCount()
}

// Terminate forcefully terminates all processes in the Job Object and closes it.
func (j *SessionJob) Terminate(exitCode uint32) error {
	return j.job.Terminate(exitCode)
}

// Close closes the Job Object handle, triggering KILL_ON_JOB_CLOSE for this
// session's processes only. Safe to call multiple times.
func (j *SessionJob) Close() error {
	return j.job.Close()
}

// Closed reports whether Close or Terminate has already been called.
func (j *SessionJob) Closed() bool {
	return j.job.Closed()
}

// PrepareDetachedCmd configures cmd to start in its own Windows process group
// (and breaks away from a parent Job Object when permitted) so a persistent
// runner survives GUI exit.
func PrepareDetachedCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	flags := uint32(winCreateNewProcessGroup | winCreateNoWindow)
	if procutil.CanBreakawayFromCurrentJob() {
		flags |= winCreateBreakawayFromJob
	}
	cmd.SysProcAttr.CreationFlags |= flags
}

// StartDetachedCmd configures cmd with detached Windows creation flags and starts it.
func StartDetachedCmd(cmd *exec.Cmd) error {
	PrepareDetachedCmd(cmd)
	return cmd.Start()
}

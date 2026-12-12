//go:build !windows

package session

import (
	"errors"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

// ProcessJob tracks foreground terminal process groups (PGIDs) on non-Windows
// platforms so closing a tab reliably reaps its foreground child process tree
// without disturbing independent persistent neowarpd/runner sessions.
type ProcessJob struct {
	job *procutil.Job
}

// NewProcessJob creates a PGID process-tree tracker for a foreground session.
func NewProcessJob() (*ProcessJob, error) {
	j, err := procutil.NewJob()
	if err != nil {
		return nil, err
	}
	return &ProcessJob{job: j}, nil
}

// AssignProcess registers pid (and its isolated process group, when distinct
// from the caller's own process group) for reaping on Close.
func (j *ProcessJob) AssignProcess(pid int) error {
	err := j.job.AssignProcess(pid)
	switch {
	case errors.Is(err, procutil.ErrInvalidPID):
		return ErrInvalidPID
	case errors.Is(err, procutil.ErrJobClosed):
		return ErrJobClosed
	default:
		return err
	}
}

// Terminate forcefully sends SIGKILL to all tracked process groups and marks
// the job closed.
func (j *ProcessJob) Terminate(exitCode uint32) error {
	return j.job.Terminate(exitCode)
}

// Close sends SIGTERM to all tracked foreground process groups, waits briefly,
// and escalates to SIGKILL for any surviving members. Safe to call repeatedly.
func (j *ProcessJob) Close() error {
	return j.job.Close()
}

// Closed reports whether Close or Terminate has already been called.
func (j *ProcessJob) Closed() bool {
	return j.job.Closed()
}

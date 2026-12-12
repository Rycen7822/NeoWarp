package session

import (
	"errors"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

var (
	// ErrInvalidPID is returned when assigning a non-positive process ID.
	ErrInvalidPID = errors.New("session: process ID must be > 0")
	// ErrJobClosed is returned when assigning a process to an already closed ProcessJob.
	ErrJobClosed = errors.New("session: process job is closed")
)

// ProcessJob owns a per-session process-tree boundary (Windows Job Object or
// Unix PGID tracker) so closing a foreground terminal tab deterministically
// reaps its child/grandchild tree without disturbing persistent sessions.
type ProcessJob struct {
	job *procutil.Job
}

// NewProcessJob creates an OS process-tree tracker for a foreground session.
func NewProcessJob() (*ProcessJob, error) {
	j, err := procutil.NewJob()
	if err != nil {
		return nil, err
	}
	return &ProcessJob{job: j}, nil
}

// AssignProcess registers pid (and its descendant tree) for reaping on Close.
func (j *ProcessJob) AssignProcess(pid int) error {
	return mapJobErr(j.job.AssignProcess(pid))
}

// ActiveProcessCount returns the number of live processes/groups in this job.
func (j *ProcessJob) ActiveProcessCount() (uint32, error) {
	return j.job.ActiveProcessCount()
}

// Terminate forcefully terminates all tracked processes and marks j closed.
func (j *ProcessJob) Terminate(exitCode uint32) error {
	return j.job.Terminate(exitCode)
}

// Close reaps all tracked foreground processes. Safe to call multiple times.
func (j *ProcessJob) Close() error {
	return j.job.Close()
}

// Closed reports whether Close or Terminate has already been called.
func (j *ProcessJob) Closed() bool {
	return j.job.Closed()
}

func mapJobErr(err error) error {
	switch {
	case errors.Is(err, procutil.ErrInvalidPID):
		return ErrInvalidPID
	case errors.Is(err, procutil.ErrJobClosed):
		return ErrJobClosed
	default:
		return err
	}
}

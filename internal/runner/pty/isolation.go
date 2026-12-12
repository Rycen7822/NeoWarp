package pty

import (
	"errors"
	"os/exec"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

var (
	// ErrInvalidPID is returned when assigning a non-positive PID to a SessionJob.
	ErrInvalidPID = errors.New("pty: process ID must be > 0")
	// ErrSessionJobClosed is returned when assigning a process to a closed SessionJob.
	ErrSessionJobClosed = errors.New("pty: session job is closed")
	// ErrSessionNotFound is returned when a session ID does not exist.
	ErrSessionNotFound = errors.New("pty: session not found")
	// ErrSessionExists is returned when opening a session with an active duplicate ID.
	ErrSessionExists = errors.New("pty: session already exists")
	// ErrSessionClosed is returned when operating on a closed session.
	ErrSessionClosed = errors.New("pty: session closed")
	// ErrAttachmentClosed is returned when reading from a closed mirror attachment.
	ErrAttachmentClosed = errors.New("pty: attachment closed")
	// ErrInvalidParams is returned when session or RPC parameters violate invariants.
	ErrInvalidParams = errors.New("pty: invalid parameters")
)

// SessionJob owns an independent per-session process-tree boundary (Windows Job
// Object or Unix PGID tracker) so GUI disconnect never disturbs a persistent
// session while cancel/close deterministically reaps only its own tree.
type SessionJob struct {
	job *procutil.Job
}

// NewSessionJob creates an independent OS process-tree tracker for one session.
func NewSessionJob() (*SessionJob, error) {
	j, err := procutil.NewJob()
	if err != nil {
		return nil, err
	}
	return &SessionJob{job: j}, nil
}

// AssignProcess assigns pid (and its descendants/process group) to this job.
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

// ActiveProcessCount returns the number of live processes/groups in this job.
func (j *SessionJob) ActiveProcessCount() (uint32, error) {
	return j.job.ActiveProcessCount()
}

// Terminate forcefully terminates all processes in the job and closes it.
func (j *SessionJob) Terminate(exitCode uint32) error {
	return j.job.Terminate(exitCode)
}

// Close closes the job, reaping all processes belonging to this session only.
func (j *SessionJob) Close() error {
	return j.job.Close()
}

// Closed reports whether Close or Terminate has already been called.
func (j *SessionJob) Closed() bool {
	return j.job.Closed()
}

// PrepareDetachedCmd configures cmd to survive parent GUI exit.
func PrepareDetachedCmd(cmd *exec.Cmd) {
	procutil.PrepareDetached(cmd)
}

// StartDetachedCmd configures cmd as detached and starts it.
func StartDetachedCmd(cmd *exec.Cmd) error {
	PrepareDetachedCmd(cmd)
	return cmd.Start()
}

package pty

import (
	"errors"
	"os/exec"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

var (
	// ErrInvalidPID is returned when assigning a non-positive PID to a SessionJob.
	ErrInvalidPID = procutil.ErrInvalidPID
	// ErrSessionJobClosed is returned when assigning a process to a closed SessionJob.
	ErrSessionJobClosed = procutil.ErrJobClosed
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
type SessionJob = procutil.Job

// NewSessionJob creates an independent OS process-tree tracker for one session.
func NewSessionJob() (*SessionJob, error) {
	return procutil.NewJob()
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

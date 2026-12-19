package pty

import (
	"errors"
	"os/exec"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

var (
	// ErrInvalidPID is returned when assigning a non-positive PID to a SessionJob.
	ErrInvalidPID       = procutil.ErrInvalidPID
	ErrSessionJobClosed = procutil.ErrJobClosed
	ErrSessionNotFound  = errors.New("pty: session not found")
	ErrSessionExists    = errors.New("pty: session already exists")
	ErrSessionClosed    = errors.New("pty: session closed")
	ErrAttachmentClosed = errors.New("pty: attachment closed")
	ErrInvalidParams    = errors.New("pty: invalid parameters")
)

// SessionJob owns an independent per-session process-tree boundary (Windows Job
// Object or Unix PGID tracker) so GUI disconnect never disturbs a persistent
// session while cancel/close deterministically reaps only its own tree.
type SessionJob = procutil.Job

func NewSessionJob() (*SessionJob, error) {
	return procutil.NewJob()
}

// PrepareDetachedCmd configures cmd to survive parent GUI exit.
func PrepareDetachedCmd(cmd *exec.Cmd) {
	procutil.PrepareDetached(cmd)
}

func StartDetachedCmd(cmd *exec.Cmd) error {
	PrepareDetachedCmd(cmd)
	return cmd.Start()
}

//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd

package pty

import (
	"os/exec"
	"sync"
)

// SessionJob is a fallback tracker for unsupported operating systems.
type SessionJob struct {
	mu     sync.Mutex
	closed bool
}

// NewSessionJob creates a no-op SessionJob on unsupported operating systems.
func NewSessionJob() (*SessionJob, error) { return &SessionJob{}, nil }

// AssignProcess validates pid on unsupported operating systems.
func (j *SessionJob) AssignProcess(pid int) error {
	if pid <= 0 {
		return ErrInvalidPID
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return ErrSessionJobClosed
	}
	return nil
}

// Terminate marks the job closed.
func (j *SessionJob) Terminate(_ uint32) error { return j.Close() }

// Close marks the job closed.
func (j *SessionJob) Close() error {
	j.mu.Lock()
	j.closed = true
	j.mu.Unlock()
	return nil
}

// Closed reports whether the job has been closed.
func (j *SessionJob) Closed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closed
}

// PrepareDetachedCmd is a no-op on unsupported operating systems.
func PrepareDetachedCmd(*exec.Cmd) {}

// StartDetachedCmd starts cmd without OS-specific detachment.
func StartDetachedCmd(cmd *exec.Cmd) error { return cmd.Start() }

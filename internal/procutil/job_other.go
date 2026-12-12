//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd

package procutil

import (
	"os"
	"sync"
)

// Job tracks child PIDs on fallback non-Windows/non-Unix targets.
type Job struct {
	mu     sync.Mutex
	pids   []int
	closed bool
}

// NewJob creates a fallback process-tree tracker.
func NewJob() (*Job, error) {
	return &Job{}, nil
}

// AssignProcess records pid for best-effort termination on Close/Terminate.
func (j *Job) AssignProcess(pid int) error {
	if pid <= 0 {
		return ErrInvalidPID
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return ErrJobClosed
	}
	j.pids = append(j.pids, pid)
	return nil
}

// ActiveProcessCount returns 0 on fallback targets where OS probing is absent.
func (j *Job) ActiveProcessCount() (uint32, error) {
	return 0, nil
}

// Terminate kills all tracked processes and marks j closed.
func (j *Job) Terminate(_ uint32) error {
	return j.Close()
}

// Close kills all tracked processes. Safe to repeat.
func (j *Job) Close() error {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return nil
	}
	j.closed = true
	pids := append([]int(nil), j.pids...)
	j.pids = nil
	j.mu.Unlock()

	for _, pid := range pids {
		if proc, err := os.FindProcess(pid); err == nil {
			_ = proc.Kill()
		}
	}
	return nil
}

// Closed reports whether Close or Terminate has already been called.
func (j *Job) Closed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closed
}

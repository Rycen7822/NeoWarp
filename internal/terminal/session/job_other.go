//go:build !windows

package session

import (
	"errors"
	"sync"
	"syscall"
	"time"
)

// ProcessJob tracks foreground terminal process groups (PGIDs) on non-Windows
// platforms so closing a tab reliably reaps its foreground child process tree
// without disturbing independent persistent neowarpd/runner sessions.
type ProcessJob struct {
	mu     sync.Mutex
	pgids  []int
	seen   map[int]struct{}
	closed bool
}

// NewProcessJob creates a PGID process-tree tracker for a foreground session.
func NewProcessJob() (*ProcessJob, error) {
	return &ProcessJob{
		seen: make(map[int]struct{}),
	}, nil
}

// AssignProcess registers pid (and its process group) for reaping on Close.
func (j *ProcessJob) AssignProcess(pid int) error {
	if pid <= 0 {
		return ErrInvalidPID
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return ErrJobClosed
	}
	pgid, err := syscall.Getpgid(pid)
	if err != nil || pgid <= 0 {
		pgid = pid
	}
	if _, ok := j.seen[pgid]; !ok {
		j.seen[pgid] = struct{}{}
		j.pgids = append(j.pgids, pgid)
	}
	return nil
}

// Terminate forcefully sends SIGKILL to all tracked process groups and marks
// the job closed.
func (j *ProcessJob) Terminate(_ uint32) error {
	return j.reap(true)
}

// Close sends SIGTERM to all tracked foreground process groups, waits briefly,
// and escalates to SIGKILL for any surviving members. Safe to call repeatedly.
func (j *ProcessJob) Close() error {
	return j.reap(false)
}

func (j *ProcessJob) reap(immediateKill bool) error {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return nil
	}
	j.closed = true
	pgids := append([]int(nil), j.pgids...)
	j.pgids = nil
	j.seen = nil
	j.mu.Unlock()

	var firstErr error
	var survivors []int
	for _, pgid := range pgids {
		sig := syscall.SIGTERM
		if immediateKill {
			sig = syscall.SIGKILL
		}
		err := syscall.Kill(-pgid, sig)
		if err != nil && !errors.Is(err, syscall.ESRCH) {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err == nil && !immediateKill {
			survivors = append(survivors, pgid)
		}
	}

	if len(survivors) > 0 {
		time.Sleep(50 * time.Millisecond)
		for _, pgid := range survivors {
			if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				if firstErr == nil {
					firstErr = err
				}
			}
		}
	}
	return firstErr
}

// Closed reports whether Close or Terminate has already been called.
func (j *ProcessJob) Closed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closed
}

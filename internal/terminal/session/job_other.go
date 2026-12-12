//go:build !windows

package session

import (
	"errors"
	"os"
	"sync"
	"syscall"
	"time"
)

// ProcessJob tracks foreground terminal process groups (PGIDs) on non-Windows
// platforms so closing a tab reliably reaps its foreground child process tree
// without disturbing independent persistent neowarpd/runner sessions.
type ProcessJob struct {
	mu      sync.Mutex
	targets []processTarget
	seen    map[processTarget]struct{}
	closed  bool
	ops     unixReaperOps
}

func defaultUnixReaperOps() unixReaperOps {
	return unixReaperOps{
		getpid:  os.Getpid,
		getpgrp: syscall.Getpgrp,
		getpgid: syscall.Getpgid,
		kill: func(target int, hard bool) error {
			sig := syscall.SIGTERM
			if hard {
				sig = syscall.SIGKILL
			}
			return syscall.Kill(target, sig)
		},
		isESRCH: func(err error) bool { return errors.Is(err, syscall.ESRCH) },
		isEPERM: func(err error) bool { return errors.Is(err, syscall.EPERM) },
		sleep:   time.Sleep,
	}
}

// NewProcessJob creates a PGID process-tree tracker for a foreground session.
func NewProcessJob() (*ProcessJob, error) {
	return &ProcessJob{
		seen: make(map[processTarget]struct{}),
		ops:  defaultUnixReaperOps(),
	}, nil
}

// AssignProcess registers pid (and its isolated process group, when distinct
// from the caller's own process group) for reaping on Close.
func (j *ProcessJob) AssignProcess(pid int) error {
	if pid <= 0 {
		return ErrInvalidPID
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return ErrJobClosed
	}
	target, ok := resolveProcessTarget(pid, j.ops)
	if !ok {
		return nil
	}
	if _, exists := j.seen[target]; !exists {
		j.seen[target] = struct{}{}
		j.targets = append(j.targets, target)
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
	targets := append([]processTarget(nil), j.targets...)
	j.targets = nil
	j.seen = nil
	ops := j.ops
	j.mu.Unlock()

	return reapProcessTargets(targets, immediateKill, ops)
}

// Closed reports whether Close or Terminate has already been called.
func (j *ProcessJob) Closed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closed
}

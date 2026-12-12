//go:build linux || darwin || freebsd || openbsd || netbsd

package pty

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// SessionJob tracks the independent process group (PGID) of a persistent PTY
// session on Unix so cancellation reaps only that session's process tree while
// GUI exit never disturbs the persistent runner.
type SessionJob struct {
	mu     sync.Mutex
	pgids  []int
	seen   map[int]struct{}
	closed bool
}

// NewSessionJob creates an independent Unix PGID tracker for one session.
func NewSessionJob() (*SessionJob, error) {
	return &SessionJob{seen: make(map[int]struct{})}, nil
}

// AssignProcess registers pid's process group for cancellation/reaping.
func (j *SessionJob) AssignProcess(pid int) error {
	if pid <= 0 {
		return ErrInvalidPID
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return ErrSessionJobClosed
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

// Terminate forcefully sends SIGKILL to all tracked session process groups.
func (j *SessionJob) Terminate(_ uint32) error {
	return j.reap(true)
}

// Close sends SIGTERM, waits briefly, and escalates to SIGKILL for any
// surviving processes in this session's process groups.
func (j *SessionJob) Close() error {
	return j.reap(false)
}

func (j *SessionJob) reap(immediateKill bool) error {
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
func (j *SessionJob) Closed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closed
}

// PrepareDetachedCmd places cmd in a new Unix session (Setsid) so the
// persistent runner survives GUI exit and terminal hangup.
func PrepareDetachedCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
}

// StartDetachedCmd configures cmd with Setsid and starts it.
func StartDetachedCmd(cmd *exec.Cmd) error {
	PrepareDetachedCmd(cmd)
	return cmd.Start()
}

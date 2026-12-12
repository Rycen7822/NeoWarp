//go:build linux || darwin || freebsd || openbsd || netbsd

package pty

import (
	"errors"
	"os/exec"
	"syscall"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

// SessionJob tracks the independent process group (PGID) of a persistent PTY
// session on Unix so cancellation reaps only that session's process tree while
// GUI exit never disturbs the persistent runner.
type SessionJob struct {
	job *procutil.Job
}

// NewSessionJob creates an independent Unix PGID tracker for one session.
func NewSessionJob() (*SessionJob, error) {
	j, err := procutil.NewJob()
	if err != nil {
		return nil, err
	}
	return &SessionJob{job: j}, nil
}

// AssignProcess registers pid's process group for cancellation/reaping.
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

// Terminate forcefully sends SIGKILL to all tracked session process groups.
func (j *SessionJob) Terminate(exitCode uint32) error {
	return j.job.Terminate(exitCode)
}

// Close sends SIGTERM, waits briefly, and escalates to SIGKILL for any
// surviving processes in this session's process groups.
func (j *SessionJob) Close() error {
	return j.job.Close()
}

// Closed reports whether Close or Terminate has already been called.
func (j *SessionJob) Closed() bool {
	return j.job.Closed()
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

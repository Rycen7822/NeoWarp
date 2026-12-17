//go:build linux || darwin || freebsd || openbsd || netbsd

package procutil

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// Job tracks Unix child process trees (with safe self-PGID guards and
// macOS/XNU EPERM fallback) for deterministic SIGTERM -> SIGKILL reaping.
type Job struct {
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

// NewJob creates a Unix process-tree tracker.
func NewJob() (*Job, error) {
	return &Job{
		seen: make(map[processTarget]struct{}),
		ops:  defaultUnixReaperOps(),
	}, nil
}

// AssignProcess registers pid (and its isolated process group when safe).
func (j *Job) AssignProcess(pid int) error {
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

// ActiveProcessCount probes whether any tracked process or group is still alive.
func (j *Job) ActiveProcessCount() (uint32, error) {
	j.mu.Lock()
	if j.closed || len(j.targets) == 0 {
		j.mu.Unlock()
		return 0, nil
	}
	targets := append([]processTarget(nil), j.targets...)
	j.mu.Unlock()

	var alive uint32
	for _, t := range targets {
		probeTarget := t.pid
		if t.pgid > 0 {
			probeTarget = -t.pgid
		}
		if err := syscall.Kill(probeTarget, 0); err == nil || errors.Is(err, syscall.EPERM) {
			alive++
		}
	}
	return alive, nil
}

// Terminate forcefully sends SIGKILL to all tracked targets and marks j closed.
func (j *Job) Terminate(_ uint32) error {
	return j.reap(true)
}

// Close sends SIGTERM, waits briefly, and escalates to SIGKILL. Safe to repeat.
func (j *Job) Close() error {
	return j.reap(false)
}

func (j *Job) reap(immediateKill bool) error {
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
func (j *Job) Closed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closed
}

// StartInJob configures cmd with Setpgid: true, starts it, and registers its
// process group with a Job for deterministic SIGTERM -> grace -> SIGKILL cleanup.
func StartInJob(cmd *exec.Cmd, opts JobStartOptions) (*JobProcess, error) {
	if cmd == nil {
		return nil, ErrNilCmd
	}
	job := opts.Job
	ownsJob := job == nil
	if ownsJob {
		var err error
		job, err = NewJob()
		if err != nil {
			return nil, err
		}
	} else if job.Closed() {
		return nil, ErrJobClosed
	}

	PrepareProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		if ownsJob {
			_ = job.Close()
		}
		return nil, err
	}
	if err := job.AssignProcess(cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if ownsJob {
			_ = job.Close()
		}
		return nil, err
	}
	return &JobProcess{
		Cmd:     cmd,
		Job:     job,
		ownsJob: ownsJob,
	}, nil
}

// Terminate stops the child process group with SIGTERM -> grace -> SIGKILL.
func (p *JobProcess) Terminate() error {
	if p == nil {
		return nil
	}
	if p.ownsJob && p.Job != nil {
		return p.Job.Close()
	}
	if p.Cmd != nil && p.Cmd.Process != nil {
		ops := defaultUnixReaperOps()
		if target, ok := resolveProcessTarget(p.Cmd.Process.Pid, ops); ok {
			return reapProcessTargets([]processTarget{target}, false, ops)
		}
	}
	return nil
}

// Close stops any remaining tracked process group members. Safe to repeat.
func (p *JobProcess) Close() error {
	if p == nil || !p.ownsJob || p.Job == nil {
		return nil
	}
	return p.Job.Close()
}

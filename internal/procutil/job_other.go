//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd

package procutil

import (
	"os"
	"os/exec"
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

// StartInJob starts cmd and binds it to a fallback Job tracker.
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

// Terminate stops tracked child processes.
func (p *JobProcess) Terminate() error {
	if p == nil {
		return nil
	}
	if p.ownsJob && p.Job != nil {
		return p.Job.Close()
	}
	if p.Cmd != nil && p.Cmd.Process != nil {
		return p.Cmd.Process.Kill()
	}
	return nil
}

// Close releases the owned Job tracker. Safe to repeat.
func (p *JobProcess) Close() error {
	if p == nil || !p.ownsJob || p.Job == nil {
		return nil
	}
	return p.Job.Close()
}

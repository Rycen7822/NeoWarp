//go:build !windows

package main

import (
	"os/exec"
	"sync"
	"syscall"
	"time"
)

type managedProcess interface {
	KillTree() error
	Wait() error
	Close() error
}

type unixProcess struct {
	cmd    *exec.Cmd
	mu     sync.Mutex
	pgid   int
	killed bool
}

func startManagedProcess(cmd *exec.Cmd) (managedProcess, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &unixProcess{cmd: cmd, pgid: cmd.Process.Pid}, nil
}

func (p *unixProcess) KillTree() error {
	p.mu.Lock()
	if p.killed {
		p.mu.Unlock()
		return nil
	}
	p.killed = true
	pgid := p.pgid
	p.mu.Unlock()

	if pgid <= 0 {
		if p.cmd != nil && p.cmd.Process != nil {
			return p.cmd.Process.Kill()
		}
		return nil
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	deadline := time.Now().Add(150 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-pgid, 0); err != nil {
			return nil
		}
		time.Sleep(15 * time.Millisecond)
	}
	return syscall.Kill(-pgid, syscall.SIGKILL)
}

func (p *unixProcess) Wait() error {
	return p.cmd.Wait()
}

func (p *unixProcess) Close() error {
	return nil
}

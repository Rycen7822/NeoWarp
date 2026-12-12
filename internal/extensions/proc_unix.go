//go:build linux || darwin || freebsd || openbsd || netbsd

package extensions

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

type processTree struct {
	mu     sync.Mutex
	pgid   int
	closed bool
}

func prepareProcessCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func newProcessTree() (*processTree, error) {
	return &processTree{}, nil
}

func (p *processTree) Attach(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("extensions: invalid pid %d", pid)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	pgid, err := syscall.Getpgid(pid)
	if err != nil || pgid <= 0 {
		pgid = pid
	}
	p.pgid = pgid
	return nil
}

func (p *processTree) ActiveProcesses() (int, bool) {
	p.mu.Lock()
	pgid := p.pgid
	closed := p.closed
	p.mu.Unlock()
	if closed || pgid <= 0 {
		return 0, true
	}
	if err := syscall.Kill(-pgid, 0); err != nil && errors.Is(err, syscall.ESRCH) {
		return 0, true
	}
	return 1, false
}

func (p *processTree) Kill() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	pgid := p.pgid
	p.pgid = 0
	p.mu.Unlock()

	if pgid <= 0 {
		return nil
	}
	err := syscall.Kill(-pgid, syscall.SIGTERM)
	if err != nil && errors.Is(err, syscall.ESRCH) {
		return nil
	}
	time.Sleep(50 * time.Millisecond)
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func (p *processTree) Close() error {
	return p.Kill()
}

// IsProcessAlive reports whether an OS process with pid is currently running.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

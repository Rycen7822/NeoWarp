//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd

package extensions

import (
	"os"
	"os/exec"
	"sync"
)

type processTree struct {
	mu     sync.Mutex
	pid    int
	closed bool
}

func prepareProcessCmd(*exec.Cmd) {}

func newProcessTree() (*processTree, error) {
	return &processTree{}, nil
}

func (p *processTree) Attach(pid int) error {
	p.mu.Lock()
	p.pid = pid
	p.mu.Unlock()
	return nil
}

func (p *processTree) ActiveProcesses() (int, bool) {
	return 0, false
}

func (p *processTree) Kill() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	pid := p.pid
	p.pid = 0
	p.mu.Unlock()

	if pid > 0 {
		if proc, err := os.FindProcess(pid); err == nil {
			return proc.Kill()
		}
	}
	return nil
}

func (p *processTree) Close() error {
	return p.Kill()
}

// IsProcessAlive reports whether an OS process with pid is currently running.
func IsProcessAlive(int) bool {
	return false
}

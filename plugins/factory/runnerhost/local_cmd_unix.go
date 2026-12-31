//go:build linux || darwin || freebsd || openbsd || netbsd

package runnerhost

import (
	"os/exec"
	"sync"
	"syscall"
	"time"
)

type unixChild struct {
	cmd    *exec.Cmd
	mu     sync.Mutex
	pgid   int
	killed bool
}

func buildShellCommand(command string, args []string, shell bool) *exec.Cmd {
	if shell {
		return exec.Command("/bin/sh", "-c", command)
	}
	return exec.Command(command, args...)
}

func startManagedCommand(cmd *exec.Cmd) (managedChild, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &unixChild{cmd: cmd, pgid: cmd.Process.Pid}, nil
}

func (c *unixChild) PID() int {
	if c.cmd == nil || c.cmd.Process == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

func (c *unixChild) KillTree() error {
	c.mu.Lock()
	if c.killed {
		c.mu.Unlock()
		return nil
	}
	c.killed = true
	pgid := c.pgid
	c.mu.Unlock()

	if pgid <= 0 {
		if c.cmd != nil && c.cmd.Process != nil {
			return c.cmd.Process.Kill()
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

func (c *unixChild) Wait() error {
	return c.cmd.Wait()
}

func (c *unixChild) Close() error {
	return nil
}

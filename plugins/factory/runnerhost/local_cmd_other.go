//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd

package runnerhost

import "os/exec"

type otherChild struct {
	cmd *exec.Cmd
}

func buildShellCommand(command string, args []string, shell bool) *exec.Cmd {
	if shell {
		return exec.Command("sh", "-c", command)
	}
	return exec.Command(command, args...)
}

func startManagedCommand(cmd *exec.Cmd) (managedChild, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &otherChild{cmd: cmd}, nil
}

func (c *otherChild) PID() int {
	if c.cmd == nil || c.cmd.Process == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

func (c *otherChild) KillTree() error {
	if c.cmd != nil && c.cmd.Process != nil {
		return c.cmd.Process.Kill()
	}
	return nil
}

func (c *otherChild) Wait() error {
	return c.cmd.Wait()
}

func (c *otherChild) Close() error {
	return nil
}

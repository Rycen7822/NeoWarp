//go:build !linux && !windows

package main

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

func buildShellCommand(script string) *exec.Cmd {
	return exec.Command("/bin/sh", "-c", script)
}

func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

type processGroup struct {
	pid  int
	once sync.Once
}

func attachProcessGroup(cmd *exec.Cmd) *processGroup {
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	return &processGroup{pid: pid}
}

func (pg *processGroup) Kill() {
	if pg == nil || pg.pid <= 0 {
		return
	}
	pg.once.Do(func() {
		_ = syscall.Kill(-pg.pid, syscall.SIGTERM)
		time.Sleep(100 * time.Millisecond)
		_ = syscall.Kill(-pg.pid, syscall.SIGKILL)
	})
}

func (pg *processGroup) Close() {}

func readProcessStartTime(proc *os.Process) uint64 {
	if proc == nil || proc.Pid <= 0 {
		return 0
	}
	return uint64(time.Now().UnixNano())
}

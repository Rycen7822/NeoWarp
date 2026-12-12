//go:build windows

package main

import (
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

func buildShellCommand(script string) *exec.Cmd {
	comspec := os.Getenv("ComSpec")
	if comspec == "" {
		comspec = "cmd.exe"
	}
	cmd := exec.Command(comspec)
	quoted := comspec
	if strings.Contains(comspec, " ") {
		quoted = `"` + comspec + `"`
	}
	// Pass raw Windows cmd.exe /d /s /c command line cleanly.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: quoted + ` /d /s /c "` + script + `"`,
	}
	return cmd
}

func configureProcessGroup(cmd *exec.Cmd) {
	procutil.HideWindow(cmd)
}

type processGroup struct {
	mu     sync.Mutex
	job    *procutil.Job
	proc   *os.Process
	closed bool
	killed bool
}

func attachProcessGroup(cmd *exec.Cmd) *processGroup {
	pg := &processGroup{proc: cmd.Process}
	if cmd.Process == nil || cmd.Process.Pid <= 0 {
		return pg
	}
	job, err := procutil.NewJob()
	if err != nil {
		return pg
	}
	if err := job.AssignProcess(cmd.Process.Pid); err != nil {
		_ = job.Close()
		return pg
	}
	pg.job = job
	return pg
}

func (pg *processGroup) Kill() {
	if pg == nil {
		return
	}
	pg.mu.Lock()
	defer pg.mu.Unlock()
	if pg.killed {
		return
	}
	pg.killed = true
	if !pg.closed && pg.job != nil {
		_ = pg.job.Terminate(1)
		return
	}
	if pg.proc != nil {
		_ = pg.proc.Kill()
	}
}

func (pg *processGroup) Close() {
	if pg == nil {
		return
	}
	pg.mu.Lock()
	if pg.closed {
		pg.mu.Unlock()
		return
	}
	pg.closed = true
	job := pg.job
	pg.job = nil
	pg.mu.Unlock()

	if job != nil {
		_ = job.Close()
	}
}

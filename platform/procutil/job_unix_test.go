//go:build linux || darwin || freebsd || openbsd || netbsd

package procutil

import (
	"bufio"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func waitForUnixPIDGone(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func TestUnixJobLifecycle(t *testing.T) {
	job, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	if err := job.AssignProcess(0); !errors.Is(err, ErrInvalidPID) {
		t.Fatalf("AssignProcess(0) = %v, want ErrInvalidPID", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !job.Closed() {
		t.Fatal("Closed() = false after Close")
	}
	if err := job.AssignProcess(12345); !errors.Is(err, ErrJobClosed) {
		t.Fatalf("AssignProcess after Close = %v, want ErrJobClosed", err)
	}
}

func TestUnixJobReapsChildAndGrandchildTree(t *testing.T) {
	job, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	t.Cleanup(func() { _ = job.Close() })

	cmd := exec.Command("/bin/sh", "-c", "sleep 30 </dev/null >/dev/null 2>&1 & echo $!; wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child tree: %v", err)
	}
	parentPID := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-parentPID, syscall.SIGKILL)
		_ = cmd.Wait()
	})

	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() {
		t.Fatalf("failed to read grandchild PID: %v", scanner.Err())
	}
	grandchildPID, err := strconv.Atoi(strings.TrimSpace(scanner.Text()))
	if err != nil || grandchildPID <= 0 {
		t.Fatalf("invalid grandchild PID %q: %v", scanner.Text(), err)
	}
	t.Cleanup(func() { _ = syscall.Kill(grandchildPID, syscall.SIGKILL) })

	if err := job.AssignProcess(parentPID); err != nil {
		t.Fatalf("AssignProcess(%d): %v", parentPID, err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("job.Close: %v", err)
	}
	_ = cmd.Wait()

	if !waitForUnixPIDGone(grandchildPID, 3*time.Second) {
		t.Fatalf("grandchild PID %d survived Job.Close", grandchildPID)
	}
}

func TestUnixJobZombieGroupCloseSucceeds(t *testing.T) {
	job, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	t.Cleanup(func() { _ = job.Close() })

	cmd := exec.Command("/bin/sh", "-c", "read _ || true; exit 0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start zombie test child: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})

	if err := job.AssignProcess(cmd.Process.Pid); err != nil {
		t.Fatalf("AssignProcess(%d): %v", cmd.Process.Pid, err)
	}
	_ = stdin.Close()
	_, _ = io.Copy(io.Discard, stdout)

	if err := job.Close(); err != nil {
		t.Fatalf("job.Close on zombie process group returned error: %v", err)
	}
	if !job.Closed() {
		t.Fatal("job.Closed() = false after Close")
	}
}

func TestUnixJobSharedPGIDDoesNotSignalSelfGroup(t *testing.T) {
	job, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	t.Cleanup(func() { _ = job.Close() })

	cmd := exec.Command("/bin/sh", "-c", "echo READY; exec sleep 30")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start shared-pgid child: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() || strings.TrimSpace(scanner.Text()) != "READY" {
		t.Fatalf("shared-pgid child did not emit READY: %v", scanner.Err())
	}

	if err := job.AssignProcess(cmd.Process.Pid); err != nil {
		t.Fatalf("AssignProcess(%d): %v", cmd.Process.Pid, err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("job.Close on shared-pgid child: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("shared-pgid child survived Job.Close")
	}
}

func TestUnixActiveProcessCountParsingAndTreeMatching(t *testing.T) {
	entry, ok := parseLinuxProcStat(205, "205 (my (proc) 1) S 200 205 200 34816 205 4194304")
	if !ok || entry.pid != 205 || entry.ppid != 200 || entry.pgid != 205 || entry.sess != "200" || entry.zombie {
		t.Fatalf("parseLinuxProcStat active = (%+v, %v)", entry, ok)
	}
	zomb, ok := parseLinuxProcStat(206, "206 (defunct) Z 200 200 200 0 0")
	if !ok || !zomb.zombie {
		t.Fatalf("parseLinuxProcStat zombie = (%+v, %v)", zomb, ok)
	}

	psOut := "  100   1 100 abc123 Ss\n  200 100 200 def456 Ss\n  201 200 201 def456 S+\n  202 201 201 def456 Z\n"
	parsed := parsePSUnixOutput(psOut, true)
	if len(parsed) != 4 || parsed[1].sess != "def456" || !parsed[3].zombie {
		t.Fatalf("parsePSUnixOutput = %+v", parsed)
	}

	procs := []unixProcEntry{
		{pid: 100, ppid: 1, pgid: 100, sess: "100"},
		{pid: 150, ppid: 100, pgid: 150, sess: "100"},
		{pid: 200, ppid: 100, pgid: 200, sess: "200"},
		{pid: 201, ppid: 200, pgid: 201, sess: "200"},
		{pid: 202, ppid: 201, pgid: 201, sess: "200"},
		{pid: 203, ppid: 200, pgid: 200, sess: "200", zombie: true},
		{pid: 300, ppid: 100, pgid: 300, sess: "100"},
		{pid: 301, ppid: 300, pgid: 300, sess: "100"},
	}

	if got := countActiveUnixTargets([]processTarget{{pid: 150, pgid: 150}}, procs, 100); got != 1 {
		t.Fatalf("idle target in self session count = %d, want 1", got)
	}
	if got := countActiveUnixTargets([]processTarget{{pid: 200, pgid: 200}}, procs, 100); got != 3 {
		t.Fatalf("PTY session target with foreground child+grandchild+zombie count = %d, want 3", got)
	}
	if got := countActiveUnixTargets([]processTarget{{pid: 300, pgid: 300}}, procs, 100); got != 2 {
		t.Fatalf("setpgid target sharing self session count = %d, want 2", got)
	}
}

func TestUnixJobActiveProcessCountLiveChild(t *testing.T) {
	job, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	t.Cleanup(func() { _ = job.Close() })

	cmd := exec.Command("/bin/sh", "-c", "sleep 30 </dev/null >/dev/null 2>&1 & echo READY; wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})

	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() || strings.TrimSpace(scanner.Text()) != "READY" {
		t.Fatalf("child did not emit READY: %v", scanner.Err())
	}
	if err := job.AssignProcess(cmd.Process.Pid); err != nil {
		t.Fatalf("AssignProcess: %v", err)
	}

	cnt, err := job.ActiveProcessCount()
	if err != nil {
		t.Fatalf("ActiveProcessCount: %v", err)
	}
	if cnt < 2 {
		t.Fatalf("ActiveProcessCount = %d, want >= 2 while sh+sleep are alive", cnt)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("job.Close: %v", err)
	}
	_ = cmd.Wait()
	if after, err := job.ActiveProcessCount(); err != nil || after != 0 {
		t.Fatalf("ActiveProcessCount after Close = (%d, %v), want (0, nil)", after, err)
	}
}

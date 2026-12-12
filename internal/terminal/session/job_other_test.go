//go:build !windows

package session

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

func TestUnixProcessJobLifecycle(t *testing.T) {
	job, err := NewProcessJob()
	if err != nil {
		t.Fatalf("NewProcessJob: %v", err)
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

func TestUnixProcessJobReapsChildAndGrandchildTree(t *testing.T) {
	job, err := NewProcessJob()
	if err != nil {
		t.Fatalf("NewProcessJob: %v", err)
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
		t.Fatalf("grandchild PID %d survived ProcessJob.Close", grandchildPID)
	}
}

func TestUnixProcessJobZombieGroupCloseSucceeds(t *testing.T) {
	job, err := NewProcessJob()
	if err != nil {
		t.Fatalf("NewProcessJob: %v", err)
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
	// Let the child exit without Wait() so it becomes an un-reaped zombie in its
	// own PGID, matching the macOS XNU killpg1 EPERM window after PTY SIGHUP.
	_ = stdin.Close()
	_, _ = io.Copy(io.Discard, stdout)

	if err := job.Close(); err != nil {
		t.Fatalf("job.Close on zombie process group returned error: %v", err)
	}
	if !job.Closed() {
		t.Fatal("job.Closed() = false after Close")
	}
}

func TestUnixProcessJobSharedPGIDDoesNotSignalSelfGroup(t *testing.T) {
	job, err := NewProcessJob()
	if err != nil {
		t.Fatalf("NewProcessJob: %v", err)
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
		t.Fatal("shared-pgid child survived ProcessJob.Close")
	}
}

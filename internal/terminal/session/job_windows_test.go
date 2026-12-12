//go:build windows

package session

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	statusStillActive              = 259
	processQueryLimitedInformation = 0x1000
)

func TestJobHelperProcess(t *testing.T) {
	role := os.Getenv("GO_WANT_JOB_HELPER")
	if role == "" {
		return
	}
	switch role {
	case "parent":
		reader := bufio.NewReader(os.Stdin)
		if _, err := reader.ReadString('\n'); err != nil {
			fmt.Fprintf(os.Stderr, "wait GO signal failed: %v\n", err)
			os.Exit(3)
		}
		child := exec.Command(os.Args[0], "-test.run=^TestJobHelperProcess$")
		child.Env = append(os.Environ(), "GO_WANT_JOB_HELPER=grandchild")
		if err := child.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "spawn grandchild failed: %v\n", err)
			os.Exit(2)
		}
		fmt.Printf("PARENT:%d\nCHILD:%d\n", os.Getpid(), child.Process.Pid)
		_ = os.Stdout.Sync()
		time.Sleep(60 * time.Second)
		os.Exit(0)
	case "grandchild", "runner":
		fmt.Printf("READY:%d\n", os.Getpid())
		_ = os.Stdout.Sync()
		time.Sleep(60 * time.Second)
		os.Exit(0)
	}
}

func isProcessAliveWindows(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == statusStillActive
}

func waitForProcessExitWindows(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isProcessAliveWindows(pid) {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return !isProcessAliveWindows(pid)
}

func TestWindowsJobObjectReapsChildTreeAndKeepsRunnerIndependent(t *testing.T) {
	job, err := NewProcessJob()
	if err != nil {
		t.Fatalf("NewProcessJob: %v", err)
	}
	t.Cleanup(func() { _ = job.Close() })

	parentCmd := exec.Command(os.Args[0], "-test.run=^TestJobHelperProcess$")
	parentCmd.Env = append(os.Environ(), "GO_WANT_JOB_HELPER=parent")
	stdin, err := parentCmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := parentCmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := parentCmd.Start(); err != nil {
		t.Fatalf("start parent helper: %v", err)
	}
	parentPID := parentCmd.Process.Pid
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = parentCmd.Process.Kill()
		_, _ = parentCmd.Process.Wait()
	})

	if err := job.AssignProcess(parentPID); err != nil {
		t.Fatalf("AssignProcess(parent=%d): %v", parentPID, err)
	}
	if _, err := stdin.Write([]byte("GO\n")); err != nil {
		t.Fatalf("signal parent helper: %v", err)
	}

	scanner := bufio.NewScanner(stdout)
	var childPID int
	readDone := make(chan error, 1)
	go func() {
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if rest, ok := strings.CutPrefix(line, "CHILD:"); ok {
				pid, convErr := strconv.Atoi(rest)
				if convErr != nil {
					readDone <- convErr
					return
				}
				childPID = pid
				readDone <- nil
				return
			}
		}
		if err := scanner.Err(); err != nil {
			readDone <- err
			return
		}
		readDone <- errors.New("parent exited before reporting grandchild PID")
	}()

	select {
	case err := <-readDone:
		if err != nil {
			t.Fatalf("wait grandchild PID: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for parent helper to spawn grandchild")
	}
	if childPID <= 0 {
		t.Fatalf("invalid grandchild PID %d", childPID)
	}
	t.Cleanup(func() {
		if p, findErr := os.FindProcess(childPID); findErr == nil {
			_ = p.Kill()
		}
	})

	if !isProcessAliveWindows(parentPID) || !isProcessAliveWindows(childPID) {
		t.Fatalf("expected parent (%d) and grandchild (%d) alive before close", parentPID, childPID)
	}
	if count, err := job.ActiveProcessCount(); err != nil || count < 2 {
		t.Fatalf("ActiveProcessCount = (%d, %v), want >= 2", count, err)
	}

	runnerCmd := exec.Command(os.Args[0], "-test.run=^TestJobHelperProcess$")
	runnerCmd.Env = append(os.Environ(), "GO_WANT_JOB_HELPER=runner")
	runnerOut, err := runnerCmd.StdoutPipe()
	if err != nil {
		t.Fatalf("runner StdoutPipe: %v", err)
	}
	if err := runnerCmd.Start(); err != nil {
		t.Fatalf("start runner helper: %v", err)
	}
	runnerPID := runnerCmd.Process.Pid
	t.Cleanup(func() {
		_ = runnerCmd.Process.Kill()
		_, _ = runnerCmd.Process.Wait()
	})
	runnerScan := bufio.NewScanner(runnerOut)
	if !runnerScan.Scan() || !strings.HasPrefix(runnerScan.Text(), "READY:") {
		t.Fatalf("runner helper did not signal readiness")
	}

	if err := job.Close(); err != nil {
		t.Fatalf("job.Close: %v", err)
	}
	if !job.Closed() {
		t.Fatal("job.Closed() = false after Close")
	}
	if err := job.Close(); err != nil {
		t.Fatalf("second job.Close: %v", err)
	}
	if err := job.AssignProcess(runnerPID); !errors.Is(err, ErrJobClosed) {
		t.Fatalf("AssignProcess after Close err = %v, want ErrJobClosed", err)
	}

	if !waitForProcessExitWindows(parentPID, 5*time.Second) {
		t.Fatalf("parent process %d survived Job Object close", parentPID)
	}
	if !waitForProcessExitWindows(childPID, 5*time.Second) {
		t.Fatalf("grandchild process %d survived Job Object close", childPID)
	}
	if !isProcessAliveWindows(runnerPID) {
		t.Fatalf("independent runner process %d was unexpectedly terminated by tab Job Object close", runnerPID)
	}
}

func TestWindowsJobObjectInvalidInputsAndTerminate(t *testing.T) {
	job, err := NewProcessJob()
	if err != nil {
		t.Fatalf("NewProcessJob: %v", err)
	}
	if err := job.AssignProcess(0); !errors.Is(err, ErrInvalidPID) {
		t.Fatalf("AssignProcess(0) = %v, want ErrInvalidPID", err)
	}
	if err := job.AssignHandle(0); !errors.Is(err, ErrInvalidPID) {
		t.Fatalf("AssignHandle(0) = %v, want ErrInvalidPID", err)
	}
	if err := job.Terminate(1); err != nil {
		t.Fatalf("Terminate empty job: %v", err)
	}
	if !job.Closed() {
		t.Fatal("job.Closed() = false after Terminate")
	}
}

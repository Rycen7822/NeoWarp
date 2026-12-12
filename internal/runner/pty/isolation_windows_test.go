//go:build windows

package pty

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

const testStatusStillActive = 259

// TestPTYJobHelperProcess is a self-reexec helper used by
// TestWindowsSessionJobSurvivesGUIDisconnectAndReapsOnCancel.
func TestPTYJobHelperProcess(t *testing.T) {
	role := os.Getenv("NEOWARP_PTY_JOB_HELPER")
	if role == "" {
		return
	}
	fmt.Printf("READY:%d\n", os.Getpid())
	_ = os.Stdout.Sync()
	time.Sleep(60 * time.Second)
	os.Exit(0)
}

func isWinProcAlive(pid int) bool {
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == testStatusStillActive
}

func waitWinProcExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isWinProcAlive(pid) {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return !isWinProcAlive(pid)
}

func startHelperProc(t *testing.T, role string, detached bool) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPTYJobHelperProcess$")
	cmd.Env = append(os.Environ(), "NEOWARP_PTY_JOB_HELPER="+role)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe(%s): %v", role, err)
	}
	if detached {
		if err := StartDetachedCmd(cmd); err != nil {
			t.Fatalf("StartDetachedCmd(%s): %v", role, err)
		}
	} else {
		if err := cmd.Start(); err != nil {
			t.Fatalf("Start(%s): %v", role, err)
		}
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	sc := bufio.NewScanner(out)
	if !sc.Scan() || !strings.HasPrefix(sc.Text(), "READY:") {
		t.Fatalf("helper %s did not signal READY", role)
	}
	return cmd
}

func TestWindowsSessionJobStructLayout(t *testing.T) {
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		if got := unsafe.Sizeof(jobObjectBasicLimitInformation{}); got != 64 {
			t.Fatalf("sizeof(JOBOBJECT_BASIC_LIMIT_INFORMATION) = %d, want 64", got)
		}
		if got := unsafe.Sizeof(jobObjectExtendedLimitInformation{}); got != 144 {
			t.Fatalf("sizeof(JOBOBJECT_EXTENDED_LIMIT_INFORMATION) = %d, want 144", got)
		}
	}
}

func TestWindowsSessionJobSurvivesGUIDisconnectAndReapsOnCancel(t *testing.T) {
	guiJob, err := NewSessionJob()
	if err != nil {
		t.Fatalf("NewSessionJob(gui): %v", err)
	}
	defer func() { _ = guiJob.Close() }()

	runnerJob, err := NewSessionJob()
	if err != nil {
		t.Fatalf("NewSessionJob(runner): %v", err)
	}
	defer func() { _ = runnerJob.Close() }()

	guiProc := startHelperProc(t, "gui", false)
	if err := guiJob.AssignProcess(guiProc.Process.Pid); err != nil {
		t.Fatalf("guiJob.AssignProcess: %v", err)
	}

	persistentProc := startHelperProc(t, "persistent-pty", true)
	if err := runnerJob.AssignProcess(persistentProc.Process.Pid); err != nil {
		t.Fatalf("runnerJob.AssignProcess: %v", err)
	}

	// Closing the simulated GUI Job Object reaps the GUI process while the
	// persistent runner process in its independent Job Object MUST survive!
	if err := guiJob.Close(); err != nil {
		t.Fatalf("guiJob.Close: %v", err)
	}
	if !waitWinProcExit(guiProc.Process.Pid, 5*time.Second) {
		t.Fatalf("GUI process %d did not terminate on guiJob.Close", guiProc.Process.Pid)
	}
	if !isWinProcAlive(persistentProc.Process.Pid) {
		t.Fatalf("persistent PTY process %d died when GUI Job Object closed", persistentProc.Process.Pid)
	}
	if cnt, err := runnerJob.ActiveProcessCount(); err != nil || cnt < 1 {
		t.Fatalf("runnerJob ActiveProcessCount = (%d, %v), want >= 1", cnt, err)
	}

	// Explicit cancellation terminates the persistent session's own Job Object cleanly.
	if err := runnerJob.Terminate(1); err != nil {
		t.Fatalf("runnerJob.Terminate: %v", err)
	}
	if !waitWinProcExit(persistentProc.Process.Pid, 5*time.Second) {
		t.Fatalf("persistent PTY process %d survived runnerJob.Terminate", persistentProc.Process.Pid)
	}
	if err := runnerJob.AssignProcess(os.Getpid()); !errors.Is(err, ErrSessionJobClosed) {
		t.Fatalf("AssignProcess after Terminate = %v, want ErrSessionJobClosed", err)
	}
}

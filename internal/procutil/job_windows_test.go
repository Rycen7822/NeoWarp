//go:build windows

package procutil

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsJobObjectStructLayout(t *testing.T) {
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		if got := unsafe.Sizeof(jobObjectBasicLimitInformation{}); got != 64 {
			t.Fatalf("sizeof(JOBOBJECT_BASIC_LIMIT_INFORMATION) = %d, want 64", got)
		}
		if got := unsafe.Sizeof(jobObjectExtendedLimitInformation{}); got != 144 {
			t.Fatalf("sizeof(JOBOBJECT_EXTENDED_LIMIT_INFORMATION) = %d, want 144", got)
		}
	}
}

func TestStartInJobSuspendedAssignAndGrandchildTermination(t *testing.T) {
	if _, err := StartInJob(nil, JobStartOptions{}); !errors.Is(err, ErrNilCmd) {
		t.Fatalf("StartInJob(nil) = %v, want ErrNilCmd", err)
	}

	closedJob, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	_ = closedJob.Close()
	if _, err := StartInJob(exec.Command("cmd.exe", "/c", "echo hi"), JobStartOptions{Job: closedJob}); !errors.Is(err, ErrJobClosed) {
		t.Fatalf("StartInJob(closedJob) = %v, want ErrJobClosed", err)
	}

	var out bytes.Buffer
	echoCmd := exec.Command("cmd.exe", "/d", "/c", "echo suspended-ok")
	echoCmd.Stdout = &out
	jpEcho, err := StartInJob(echoCmd, JobStartOptions{})
	if err != nil {
		t.Fatalf("StartInJob echo: %v", err)
	}
	defer func() { _ = jpEcho.Close() }()

	if !jpEcho.AssignedBeforeRun {
		t.Fatal("expected AssignedBeforeRun=true on Windows")
	}
	wantFlags := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED)
	if echoCmd.SysProcAttr == nil || !echoCmd.SysProcAttr.HideWindow || echoCmd.SysProcAttr.CreationFlags&wantFlags != wantFlags {
		t.Fatalf("expected HideWindow and CREATE_NO_WINDOW|CREATE_SUSPENDED, got %+v", echoCmd.SysProcAttr)
	}
	if err := jpEcho.Wait(); err != nil {
		t.Fatalf("Wait echo: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != "suspended-ok" {
		t.Fatalf("echo stdout = %q, want suspended-ok", got)
	}

	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	psCmd := `$p = Start-Process -FilePath 'cmd.exe' -ArgumentList '/c','ping -n 60 127.0.0.1 >nul' -WindowStyle Hidden -PassThru; ` +
		`Set-Content -Path '` + pidFile + `' -Value $p.Id; ` +
		`Start-Sleep -Seconds 60`
	treeCmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", psCmd)
	jpTree, err := StartInJob(treeCmd, JobStartOptions{})
	if err != nil {
		t.Fatalf("StartInJob tree: %v", err)
	}
	defer func() { _ = jpTree.Close() }()

	inJob, err := jpTree.Job.ContainsProcess(jpTree.PID())
	if err != nil || !inJob {
		t.Fatalf("expected child pid %d inside job, got inJob=%v err=%v", jpTree.PID(), inJob, err)
	}

	var grandchildPID int
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		raw, rerr := os.ReadFile(pidFile)
		if rerr == nil {
			if parsed, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && parsed > 0 {
				grandchildPID = parsed
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if grandchildPID <= 0 {
		_ = jpTree.Terminate()
		_ = jpTree.Wait()
		t.Fatal("timed out waiting for grandchild PID")
	}

	gcInJob, err := jpTree.Job.ContainsProcess(grandchildPID)
	if err != nil || !gcInJob {
		_ = jpTree.Terminate()
		_ = jpTree.Wait()
		t.Fatalf("expected grandchild pid %d inside job, got inJob=%v err=%v", grandchildPID, gcInJob, err)
	}

	if err := jpTree.Terminate(); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	_ = jpTree.Wait()

	killDeadline := time.Now().Add(3 * time.Second)
	for (IsProcessAlive(jpTree.PID()) || IsProcessAlive(grandchildPID)) && time.Now().Before(killDeadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if IsProcessAlive(jpTree.PID()) || IsProcessAlive(grandchildPID) {
		t.Fatalf("expected child (%d) and grandchild (%d) terminated", jpTree.PID(), grandchildPID)
	}
}

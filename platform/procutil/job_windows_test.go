//go:build windows

package procutil

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const procutilTestHelperEnv = "NEOWARP_PROCUTIL_TEST_HELPER"

func TestStartInJobHelperProcess(t *testing.T) {
	mode := os.Getenv(procutilTestHelperEnv)
	if mode == "" {
		return
	}
	switch mode {
	case "parent":
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(os.Stderr, "os.Executable: %v\n", err)
			os.Exit(2)
		}
		gc := exec.Command(exe, "-test.run=^TestStartInJobHelperProcess$")
		gc.Env = withEnvVar(os.Environ(), procutilTestHelperEnv, "grandchild")
		HideWindow(gc)
		if err := gc.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "start grandchild: %v\n", err)
			os.Exit(3)
		}
		fmt.Println(gc.Process.Pid)
		time.Sleep(60 * time.Second)
		os.Exit(0)
	case "grandchild":
		time.Sleep(60 * time.Second)
		os.Exit(0)
	case "job_parent":
		reader := bufio.NewReader(os.Stdin)
		if _, err := reader.ReadString('\n'); err != nil {
			fmt.Fprintf(os.Stderr, "wait GO signal failed: %v\n", err)
			os.Exit(3)
		}
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(os.Stderr, "os.Executable: %v\n", err)
			os.Exit(2)
		}
		gc := exec.Command(exe, "-test.run=^TestStartInJobHelperProcess$")
		gc.Env = withEnvVar(os.Environ(), procutilTestHelperEnv, "grandchild")
		HideWindow(gc)
		if err := gc.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "spawn grandchild failed: %v\n", err)
			os.Exit(2)
		}
		fmt.Printf("PARENT:%d\nCHILD:%d\n", os.Getpid(), gc.Process.Pid)
		_ = os.Stdout.Sync()
		time.Sleep(60 * time.Second)
		os.Exit(0)
	case "runner":
		fmt.Printf("READY:%d\n", os.Getpid())
		_ = os.Stdout.Sync()
		time.Sleep(60 * time.Second)
		os.Exit(0)
	default:
		os.Exit(4)
	}
}

func withEnvVar(base []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if len(entry) >= len(prefix) && strings.EqualFold(entry[:len(prefix)], prefix) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, prefix+val)
}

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

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	var treeStderr bytes.Buffer
	treeCmd := exec.Command(exe, "-test.run=^TestStartInJobHelperProcess$")
	treeCmd.Env = withEnvVar(os.Environ(), procutilTestHelperEnv, "parent")
	treeCmd.Stdout = pw
	treeCmd.Stderr = &treeStderr
	jpTree, err := StartInJob(treeCmd, JobStartOptions{})
	_ = pw.Close()
	if err != nil {
		_ = pr.Close()
		t.Fatalf("StartInJob tree: %v", err)
	}
	defer func() { _ = jpTree.Close() }()

	inJob, err := jpTree.Job.ContainsProcess(jpTree.PID())
	if err != nil || !inJob {
		_ = pr.Close()
		t.Fatalf("expected child pid %d inside job, got inJob=%v err=%v", jpTree.PID(), inJob, err)
	}

	type pidRead struct {
		line string
		err  error
	}
	pidCh := make(chan pidRead, 1)
	go func() {
		line, rerr := bufio.NewReader(pr).ReadString('\n')
		pidCh <- pidRead{line: line, err: rerr}
	}()

	var grandchildPID int
	select {
	case res := <-pidCh:
		_ = pr.Close()
		if res.err != nil {
			_ = jpTree.Terminate()
			_ = jpTree.Wait()
			t.Fatalf("read grandchild PID: %v (stderr=%q)", res.err, treeStderr.String())
		}
		parsed, perr := strconv.Atoi(strings.TrimSpace(res.line))
		if perr != nil || parsed <= 0 {
			_ = jpTree.Terminate()
			_ = jpTree.Wait()
			t.Fatalf("invalid grandchild PID %q: %v (stderr=%q)", res.line, perr, treeStderr.String())
		}
		grandchildPID = parsed
	case <-time.After(15 * time.Second):
		_ = jpTree.Terminate()
		_ = jpTree.Wait()
		_ = pr.Close()
		<-pidCh
		t.Fatalf("timed out waiting for grandchild PID (stderr=%q)", treeStderr.String())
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

func TestPrepareDetachedHidesWindow(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "echo hi")
	PrepareDetached(cmd)
	if cmd.SysProcAttr == nil {
		t.Fatal("PrepareDetached did not initialize SysProcAttr")
	}
	if !cmd.SysProcAttr.HideWindow {
		t.Fatal("PrepareDetached must set HideWindow=true")
	}
	wantFlags := winCreateNewProcessGroup | createNoWindow
	if cmd.SysProcAttr.CreationFlags&wantFlags != wantFlags {
		t.Fatalf("CreationFlags = 0x%x, want bits 0x%x", cmd.SysProcAttr.CreationFlags, wantFlags)
	}
}

func waitForProcessExitWindows(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !IsProcessAlive(pid) {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return !IsProcessAlive(pid)
}

func TestWindowsJobCloseReapsChildTreeAndKeepsIndependentProcess(t *testing.T) {
	job, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	t.Cleanup(func() { _ = job.Close() })

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	parentCmd := exec.Command(exe, "-test.run=^TestStartInJobHelperProcess$")
	parentCmd.Env = withEnvVar(os.Environ(), procutilTestHelperEnv, "job_parent")
	HideWindow(parentCmd)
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

	if !IsProcessAlive(parentPID) || !IsProcessAlive(childPID) {
		t.Fatalf("expected parent (%d) and grandchild (%d) alive before close", parentPID, childPID)
	}
	if count, err := job.ActiveProcessCount(); err != nil || count < 2 {
		t.Fatalf("ActiveProcessCount = (%d, %v), want >= 2", count, err)
	}

	runnerCmd := exec.Command(exe, "-test.run=^TestStartInJobHelperProcess$")
	runnerCmd.Env = withEnvVar(os.Environ(), procutilTestHelperEnv, "runner")
	HideWindow(runnerCmd)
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
	if !IsProcessAlive(runnerPID) {
		t.Fatalf("independent runner process %d was unexpectedly terminated by Job Object close", runnerPID)
	}
}

func TestWindowsJobInvalidInputsAndTerminate(t *testing.T) {
	job, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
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

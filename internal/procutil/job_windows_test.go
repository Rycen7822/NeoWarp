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

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/runner/mux"
	"github.com/Rycen7822/NeoWarp/internal/runner/wsl"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGitCmd(t, dir, "init", "-b", "main")
	runGitCmd(t, dir, "config", "user.email", "test@neowarp.local")
	runGitCmd(t, dir, "config", "user.name", "NeoWarp Test")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "app.go"), []byte("package app\n\nvar V = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, dir, "add", ".")
	runGitCmd(t, dir, "commit", "-m", "initial")
	return dir
}

func TestServeSubprocessStdioProtocolOnly(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available in PATH")
	}
	repo := initTestRepo(t)
	binName := "neowarp-runner-test"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	buildCmd := exec.Command("go", "build", "-tags", "mygo_nowebview", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build neowarp-runner: %v\n%s", err, out)
	}

	verOut, err := exec.Command(binPath, "-version").CombinedOutput()
	if err != nil {
		t.Fatalf("-version failed: %v\n%s", err, verOut)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(verOut)), "neowarp-runner ") {
		t.Fatalf("unexpected -version output: %q", string(verOut))
	}

	cmd := exec.Command(binPath, "-serve")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	transport := mux.NewStdioTransport(stdout, stdin, stdin)
	cm := mux.New(transport, mux.Options{LogWriter: io.Discard})
	cm.Start()
	cli := wsl.NewClient(cm, nil)

	var hello runnerv1.HelloResult
	err = cm.Call(context.Background(), runnerv1.MethodHello, runnerv1.HelloParams{
		ProtocolVersion: runnerv1.Version1,
		Client:          "runner-test",
	}, &hello)
	if err != nil {
		t.Fatalf("runner.hello: %v", err)
	}
	if hello.PID != cmd.Process.Pid {
		t.Fatalf("hello.PID = %d, want subprocess pid %d", hello.PID, cmd.Process.Pid)
	}
	st, err := cli.Status(context.Background(), repo)
	if err != nil || st.Branch != "main" {
		t.Fatalf("subprocess git.status = (%+v, %v), want branch main", st, err)
	}

	_ = cm.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("subprocess exit err = %v (stderr: %s)", err, stderr.String())
	}
}

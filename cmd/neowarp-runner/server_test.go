package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/mux"
	"github.com/Rycen7822/NeoWarp/internal/runner/wsl"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

// TestHelperProcess serves as a portable child executable for job tests.
func TestHelperProcess(t *testing.T) {
	mode := os.Getenv("NEOWARP_TEST_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "echo":
		in, _ := io.ReadAll(os.Stdin)
		cwd, _ := os.Getwd()
		fmt.Fprintf(os.Stdout, "OUT:%s|ENV=%s|CWD=%s", string(in), os.Getenv("CUSTOM_VAR"), filepath.Base(cwd))
		fmt.Fprint(os.Stderr, "ERR:stderr-line")
		os.Exit(0)
	case "exit7":
		fmt.Fprint(os.Stdout, "failing")
		os.Exit(7)
	case "sleep":
		fmt.Fprint(os.Stdout, "ready\n")
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
}

type testPipeConn struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p *testPipeConn) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *testPipeConn) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *testPipeConn) Close() error {
	_ = p.w.Close()
	return p.r.Close()
}

func startTestPair(t *testing.T, opts serverOptions) (*runnerServer, *mux.Mux, *wsl.Client) {
	t.Helper()
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	clientConn := &testPipeConn{r: r1, w: w2}
	serverConn := &testPipeConn{r: r2, w: w1}

	if opts.LogWriter == nil {
		opts.LogWriter = io.Discard
	}
	srv := newRunnerServer(serverConn, opts)
	srv.Start()
	cm := mux.New(clientConn, mux.Options{LogWriter: io.Discard})
	cm.Start()
	cli := wsl.NewClient(cm, nil)

	t.Cleanup(func() {
		_ = cm.Close()
		_ = srv.Close()
	})
	return srv, cm, cli
}

func doHello(t *testing.T, cm *mux.Mux) runnerv1.HelloResult {
	t.Helper()
	var res runnerv1.HelloResult
	err := cm.Call(context.Background(), runnerv1.MethodHello, runnerv1.HelloParams{
		ProtocolVersion: runnerv1.Version1,
		Client:          "runner-test",
	}, &res)
	if err != nil {
		t.Fatalf("runner.hello: %v", err)
	}
	return res
}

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

func TestRunnerHelloEnforcementAndCapabilities(t *testing.T) {
	_, cm, _ := startTestPair(t, serverOptions{})

	// Request before hello must be rejected.
	err := cm.Call(context.Background(), runnerv1.MethodGitStatus, runnerv1.GitStatusParams{Root: "."}, nil)
	var rpcErr *runnerv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != runnerv1.CodeInvalidRequest {
		t.Fatalf("pre-hello call err = %v, want CodeInvalidRequest", err)
	}

	// Bad protocol version must fail with CodeVersion.
	err = cm.Call(context.Background(), runnerv1.MethodHello, runnerv1.HelloParams{ProtocolVersion: 99}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != runnerv1.CodeVersion {
		t.Fatalf("bad version err = %v, want CodeVersion", err)
	}

	res := doHello(t, cm)
	if res.ProtocolVersion != runnerv1.Version1 || res.PID <= 0 || res.MaxFrameBytes != runnerv1.MaxFrameBytes {
		t.Fatalf("unexpected hello result: %+v", res)
	}
	if slices.Contains(res.Capabilities, "pty") {
		t.Fatalf("zero-VT neowarp-runner must not advertise pty capability: %v", res.Capabilities)
	}
	for _, wantCap := range []string{"watch", "git", "jobs"} {
		if !slices.Contains(res.Capabilities, wantCap) {
			t.Fatalf("missing capability %q in %v", wantCap, res.Capabilities)
		}
	}
}

func TestWatchSharedRefCountCoalescingOverflowAndGitIgnore(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.tmp\nignored/\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, cm, cli := startTestPair(t, serverOptions{
		WatchDebounce:     30 * time.Millisecond,
		MaxCoalescedPaths: 3,
	})
	doHello(t, cm)

	sub1, err := cli.Watch(context.Background(), dir, workspace.WatchRepository)
	if err != nil {
		t.Fatalf("Watch 1: %v", err)
	}
	sub2, err := cli.Watch(context.Background(), dir, workspace.WatchRepository)
	if err != nil {
		t.Fatalf("Watch 2: %v", err)
	}
	if got := srv.watches.activeWatcherCount(); got != 1 {
		t.Fatalf("activeWatcherCount = %d, want 1 shared watcher", got)
	}

	// Write an ignored file and a tracked file.
	if err := os.WriteFile(filepath.Join(dir, "skip.tmp"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	waitChanges := func(sub workspace.Subscription) workspace.FileChanges {
		t.Helper()
		select {
		case <-sub.Events():
			return sub.TakeChanges()
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for watch event")
			return workspace.FileChanges{}
		}
	}

	c1 := waitChanges(sub1)
	c2 := waitChanges(sub2)
	for i, c := range []workspace.FileChanges{c1, c2} {
		if slices.Contains(c.Paths, "skip.tmp") {
			t.Fatalf("sub %d received gitignored file: %+v", i+1, c)
		}
		if !c.Full && !slices.Contains(c.Paths, "hello.txt") {
			t.Fatalf("sub %d missing hello.txt: %+v", i+1, c)
		}
	}

	// Git metadata change triggers GitChanged without leaking .git internals.
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitEv := waitChanges(sub1)
	_ = waitChanges(sub2)
	if !gitEv.GitChanged {
		t.Fatalf("expected GitChanged=true, got %+v", gitEv)
	}
	for _, p := range gitEv.Paths {
		if strings.HasPrefix(p, ".git") {
			t.Fatalf("watch leaked internal .git path: %q", p)
		}
	}

	// Exceeding MaxCoalescedPaths (3) collapses batch into Full=true.
	for i := range 6 {
		name := fmt.Sprintf("burst_%d.txt", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gotFull := false
	deadline := time.After(3 * time.Second)
	for !gotFull {
		select {
		case <-sub1.Events():
			ch := sub1.TakeChanges()
			if ch.Full {
				gotFull = true
			}
		case <-deadline:
			t.Fatal("expected burst changes > MaxCoalescedPaths to coalesce into Full=true")
		}
	}

	// Releasing first subscription keeps shared watcher active; last release stops it.
	if err := sub1.Close(); err != nil {
		t.Fatalf("sub1.Close: %v", err)
	}
	if got := srv.watches.activeWatcherCount(); got != 1 {
		t.Fatalf("activeWatcherCount after 1st close = %d, want 1", got)
	}
	if err := sub2.Close(); err != nil {
		t.Fatalf("sub2.Close: %v", err)
	}
	if got := srv.watches.activeWatcherCount(); got != 0 {
		t.Fatalf("activeWatcherCount after last close = %d, want 0", got)
	}
}

func TestFSReadBoundedBinaryTraversalAndGitDiffStatus(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available in PATH")
	}
	repo := initTestRepo(t)

	// Modify tracked file, add staged file, add untracked file, add binary and oversized files.
	if err := os.WriteFile(filepath.Join(repo, "src", "app.go"), []byte("package app\n\nvar V = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "staged.txt"), []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repo, "add", "staged.txt")
	if err := os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "bin.dat"), []byte("abc\x00def"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "huge.txt"), bytes.Repeat([]byte("A"), 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	_, cm, cli := startTestPair(t, serverOptions{MaxReviewBytes: 1024})
	doHello(t, cm)

	// 1. fs.read with base + current over binary channel.
	rc, err := cli.Read(context.Background(), workspace.ReviewRequest{
		Root: repo,
		Path: "src/app.go",
		Base: "HEAD:src/app.go",
	})
	if err != nil {
		t.Fatalf("Read src/app.go: %v", err)
	}
	if !rc.HasBase || !strings.Contains(rc.Base, "V = 1") || !strings.Contains(rc.Current, "V = 2") {
		t.Fatalf("unexpected ReviewContents: %+v", rc)
	}

	// 2. Oversize and binary rejections.
	if _, err := cli.Read(context.Background(), workspace.ReviewRequest{Root: repo, Path: "huge.txt"}); !errors.Is(err, workspace.ErrReviewTooLarge) {
		t.Fatalf("oversize Read err = %v, want ErrReviewTooLarge", err)
	}
	if _, err := cli.Read(context.Background(), workspace.ReviewRequest{Root: repo, Path: "bin.dat"}); !errors.Is(err, workspace.ErrReviewBinary) {
		t.Fatalf("binary Read err = %v, want ErrReviewBinary", err)
	}

	// 3. Traversal and git flag injection rejections.
	if _, err := cli.Read(context.Background(), workspace.ReviewRequest{Root: repo, Path: "../secret.txt"}); err == nil {
		t.Fatal("expected error for ../ traversal")
	}
	if _, err := cli.Read(context.Background(), workspace.ReviewRequest{Root: repo, Base: "--help:x"}); err == nil {
		t.Fatal("expected error for leading-dash base spec")
	}

	// 4. git.status.
	st, err := cli.Status(context.Background(), repo)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Branch != "main" {
		t.Fatalf("Branch = %q, want main", st.Branch)
	}
	foundModified := false
	foundStaged := false
	foundUntracked := false
	for _, e := range st.Entries {
		switch e.Path {
		case "src/app.go":
			foundModified = e.Worktree == 'M'
		case "staged.txt":
			foundStaged = e.Index == 'A'
		case "untracked.txt":
			foundUntracked = e.Index == '?' && e.Worktree == '?'
		}
	}
	if !foundModified || !foundStaged || !foundUntracked {
		t.Fatalf("unexpected git status entries: %+v", st.Entries)
	}

	// 5. git.diff worktree.
	diffs, err := cli.DiffWorktree(context.Background(), repo)
	if err != nil {
		t.Fatalf("DiffWorktree: %v", err)
	}
	if len(diffs) < 2 {
		t.Fatalf("expected >= 2 file diffs, got %d: %+v", len(diffs), diffs)
	}

	// 6. git.diff merge-base on a branch.
	runGitCmd(t, repo, "checkout", "-b", "feature")
	runGitCmd(t, repo, "add", "src/app.go")
	runGitCmd(t, repo, "commit", "-m", "feature change")
	mbDiffs, err := cli.DiffMergeBase(context.Background(), repo, "main")
	if err != nil {
		t.Fatalf("DiffMergeBase: %v", err)
	}
	if len(mbDiffs) == 0 || !strings.Contains(mbDiffs[0].Patch, "V = 2") {
		t.Fatalf("unexpected merge-base diffs: %+v", mbDiffs)
	}
}

func TestJobStartStdinEnvShellCancelAndIdempotency(t *testing.T) {
	_, cm, cli := startTestPair(t, serverOptions{})
	doHello(t, cm)

	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	workDir := t.TempDir()
	env := append(os.Environ(), "NEOWARP_TEST_HELPER=echo", "CUSTOM_VAR=hello-env")

	// 1. Direct argv job (Shell: false) with stdin, custom env, cwd, and separate stderr.
	h, err := cli.StartJob(context.Background(), "job-1", 1, runner.JobSpec{
		OperationID: "op-1",
		Argv:        []string{selfExe, "-test.run=^TestHelperProcess$"},
		Cwd:         workDir,
		Env:         env,
		Stdin:       []byte("ping-stdin"),
		Shell:       false,
	}, true)
	if err != nil {
		t.Fatalf("StartJob echo: %v", err)
	}
	if h.PID <= 0 || h.ProcessStartTime == 0 {
		t.Fatalf("expected valid PID and StartTime, got pid=%d start=%d", h.PID, h.ProcessStartTime)
	}

	stdoutBytes, err := io.ReadAll(h.Output)
	if err != nil {
		t.Fatalf("read job stdout: %v", err)
	}
	stderrBytes, err := io.ReadAll(h.Stderr)
	if err != nil {
		t.Fatalf("read job stderr: %v", err)
	}
	_ = h.Output.Close()
	_ = h.Stderr.Close()

	ev := <-h.Exited
	if ev.State != string(runner.JobExited) || ev.ExitCode == nil || *ev.ExitCode != 0 {
		t.Fatalf("unexpected job.exited: %+v", ev)
	}
	wantOut := fmt.Sprintf("OUT:ping-stdin|ENV=hello-env|CWD=%s", filepath.Base(workDir))
	if string(stdoutBytes) != wantOut {
		t.Fatalf("stdout = %q, want %q", string(stdoutBytes), wantOut)
	}
	if string(stderrBytes) != "ERR:stderr-line" {
		t.Fatalf("stderr = %q, want %q", string(stderrBytes), "ERR:stderr-line")
	}

	// Idempotent replay with same OperationID + spec returns same PID without respawning.
	var replay runnerv1.JobStartResult
	err = cm.Call(context.Background(), runnerv1.MethodJobStart, runnerv1.JobStartParams{
		JobID:       "job-1",
		OperationID: "op-1",
		FenceToken:  1,
		Argv:        []string{selfExe, "-test.run=^TestHelperProcess$"},
		Cwd:         workDir,
		Env:         env,
		Channel:     200,
	}, &replay)
	if err != nil || replay.PID != h.PID || replay.ProcessStartTime != h.ProcessStartTime {
		t.Fatalf("idempotent replay = (%+v, %v), want pid=%d", replay, err, h.PID)
	}

	// Stale fence token must be rejected with CodeStaleFence.
	err = cli.CancelJob(context.Background(), "job-1", 0)
	var rpcErr *runnerv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != runnerv1.CodeStaleFence {
		t.Fatalf("stale fence cancel err = %v, want CodeStaleFence", err)
	}

	// 2. Non-zero exit code.
	hExit, err := cli.StartJob(context.Background(), "job-exit7", 1, runner.JobSpec{
		OperationID: "op-exit7",
		Argv:        []string{selfExe, "-test.run=^TestHelperProcess$"},
		Env:         append(os.Environ(), "NEOWARP_TEST_HELPER=exit7"),
	}, false)
	if err != nil {
		t.Fatalf("StartJob exit7: %v", err)
	}
	_, _ = io.ReadAll(hExit.Output)
	_ = hExit.Output.Close()
	evExit := <-hExit.Exited
	if evExit.ExitCode == nil || *evExit.ExitCode != 7 {
		t.Fatalf("exit7 event = %+v, want exit_code=7", evExit)
	}

	// 3. Explicit Shell: true job.
	hShell, err := cli.StartJob(context.Background(), "job-shell", 1, runner.JobSpec{
		OperationID: "op-shell",
		Argv:        []string{"echo shell-ok"},
		Shell:       true,
	}, false)
	if err != nil {
		t.Fatalf("StartJob shell: %v", err)
	}
	shellOut, _ := io.ReadAll(hShell.Output)
	_ = hShell.Output.Close()
	evShell := <-hShell.Exited
	if evShell.ExitCode == nil || *evShell.ExitCode != 0 || !strings.Contains(string(shellOut), "shell-ok") {
		t.Fatalf("shell job out=%q ev=%+v", string(shellOut), evShell)
	}

	// 4. Long-running job cancelled via job.cancel (process group cleanup).
	hSleep, err := cli.StartJob(context.Background(), "job-sleep", 2, runner.JobSpec{
		OperationID: "op-sleep",
		Argv:        []string{selfExe, "-test.run=^TestHelperProcess$"},
		Env:         append(os.Environ(), "NEOWARP_TEST_HELPER=sleep"),
	}, false)
	if err != nil {
		t.Fatalf("StartJob sleep: %v", err)
	}
	buf := make([]byte, 16)
	if _, err := hSleep.Output.Read(buf); err != nil {
		t.Fatalf("waiting for sleep job ready output: %v", err)
	}
	if err := cli.CancelJob(context.Background(), "job-sleep", 2); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	select {
	case evSleep := <-hSleep.Exited:
		if evSleep.State != string(runner.JobCancelled) {
			t.Fatalf("cancelled job state = %q, want cancelled", evSleep.State)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cancelled job exit")
	}
	_ = hSleep.Output.Close()

	st, err := cli.JobStatus(context.Background(), "job-sleep", 2)
	if err != nil || st.State != string(runner.JobCancelled) {
		t.Fatalf("JobStatus(job-sleep) = (%+v, %v), want cancelled", st, err)
	}
}

func TestParseProcStatStartTime(t *testing.T) {
	// Field 2 (comm) contains spaces and nested parentheses.
	sample := "4242 (my (weird) proc) S 1 4242 4242 0 -1 4194304 10 0 0 0 1 2 0 0 20 0 1 0 987654321 100 50"
	got, ok := parseProcStatStartTime(sample)
	if !ok || got != 987654321 {
		t.Fatalf("parseProcStatStartTime = (%d, %v), want (987654321, true)", got, ok)
	}
	if _, ok := parseProcStatStartTime("bad stat"); ok {
		t.Fatal("expected false for malformed /proc/pid/stat")
	}
}

func TestWatchDirectoryScopeAndDiffTruncation(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available in PATH")
	}
	repo := initTestRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "src", "app.go"), []byte(strings.Repeat("line\n", 200)), 0o644); err != nil {
		t.Fatal(err)
	}

	_, cm, cli := startTestPair(t, serverOptions{
		WatchDebounce:  30 * time.Millisecond,
		MaxReviewBytes: 96,
	})
	doHello(t, cm)

	// Diff exceeding MaxReviewBytes must truncate cleanly rather than hanging or OOMing.
	diffs, err := cli.DiffWorktree(context.Background(), repo)
	if err != nil {
		t.Fatalf("DiffWorktree truncated: %v", err)
	}
	if len(diffs) == 0 || !diffs[len(diffs)-1].Truncated {
		t.Fatalf("expected Truncated=true on oversize diff, got %+v", diffs)
	}

	// Directory scope reports direct children and ignores nested subdirectory writes.
	dir := t.TempDir()
	nested := filepath.Join(dir, "sub")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	sub, err := cli.Watch(context.Background(), dir, workspace.WatchDirectory)
	if err != nil {
		t.Fatalf("Watch directory: %v", err)
	}
	defer sub.Close()

	if err := os.WriteFile(filepath.Join(nested, "deep.txt"), []byte("deep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "top.txt"), []byte("top"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sub.Events():
		ch := sub.TakeChanges()
		if slices.Contains(ch.Paths, "sub/deep.txt") {
			t.Fatalf("directory scope unexpectedly reported nested file: %+v", ch)
		}
		if !slices.Contains(ch.Paths, "top.txt") {
			t.Fatalf("directory scope missing top.txt: %+v", ch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for directory watch event")
	}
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

	hello := doHello(t, cm)
	if hello.PID != cmd.Process.Pid {
		t.Fatalf("hello.PID = %d, want subprocess pid %d", hello.PID, cmd.Process.Pid)
	}
	st, err := cli.Status(context.Background(), repo)
	if err != nil || st.Branch != "main" {
		t.Fatalf("subprocess git.status = (%+v, %v), want branch main", st, err)
	}

	// Closing stdin requests clean runner exit with code 0.
	_ = cm.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("subprocess exit err = %v (stderr: %s)", err, stderr.String())
	}
}

func TestConcurrentWatchStartNoDeadlock(t *testing.T) {
	dir := t.TempDir()
	srv, cm, cli := startTestPair(t, serverOptions{WatchDebounce: 20 * time.Millisecond})
	doHello(t, cm)

	const workers = 6
	subs := make([]workspace.Subscription, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			subs[idx], errs[idx] = cli.Watch(context.Background(), dir, workspace.WatchRepository)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent Watch #%d: %v", i, err)
		}
	}
	if got := srv.watches.activeWatcherCount(); got != 1 {
		t.Fatalf("activeWatcherCount = %d, want 1", got)
	}
	for _, s := range subs {
		_ = s.Close()
	}
	if got := srv.watches.activeWatcherCount(); got != 0 {
		t.Fatalf("activeWatcherCount after closing all = %d, want 0", got)
	}
}

func TestFailedJobStartRetryDoesNotReturnFakeSuccess(t *testing.T) {
	_, cm, cli := startTestPair(t, serverOptions{})
	doHello(t, cm)

	badSpec := runner.JobSpec{
		OperationID: "op-missing-bin",
		Argv:        []string{filepath.Join(t.TempDir(), "does-not-exist-neowarp-binary")},
	}
	if _, err := cli.StartJob(context.Background(), "job-missing", 1, badSpec, false); err == nil {
		t.Fatal("expected first StartJob with missing binary to fail")
	}

	st, err := cli.JobStatus(context.Background(), "job-missing", 1)
	if err != nil || st.State != string(runner.JobFailed) {
		t.Fatalf("JobStatus(job-missing) = (%+v, %v), want state=failed", st, err)
	}

	// Retrying job.start with the same OperationID + JobID must NOT return fake PID=0 success.
	var replay runnerv1.JobStartResult
	err = cm.Call(context.Background(), runnerv1.MethodJobStart, runnerv1.JobStartParams{
		JobID:       "job-missing",
		OperationID: badSpec.OperationID,
		FenceToken:  1,
		Argv:        badSpec.Argv,
		Channel:     250,
	}, &replay)
	if err == nil {
		t.Fatalf("failed job.start retry returned fake success: %+v", replay)
	}
}

func TestFallbackWatcherImmediateWriteAndDirectoryScope(t *testing.T) {
	// Repeat to catch any race between watcher start returning and immediate writes.
	for iter := range 5 {
		dir := t.TempDir()
		nested := filepath.Join(dir, "sub")
		if err := os.MkdirAll(nested, 0o755); err != nil {
			t.Fatal(err)
		}
		w, err := startFallbackWatcher(dir, workspace.WatchDirectory, nil, 64, 15*time.Millisecond)
		if err != nil {
			t.Fatalf("iter %d startFallbackWatcher: %v", iter, err)
		}

		if err := os.WriteFile(filepath.Join(nested, "deep.txt"), []byte("deep"), 0o644); err != nil {
			_ = w.Close()
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "top.txt"), []byte("top"), 0o644); err != nil {
			_ = w.Close()
			t.Fatal(err)
		}

		select {
		case ev := <-w.Events():
			if ev.overflow || ev.err != nil {
				_ = w.Close()
				t.Fatalf("iter %d unexpected event: %+v", iter, ev)
			}
			if ev.relPath != "top.txt" {
				_ = w.Close()
				t.Fatalf("iter %d got relPath=%q, want top.txt", iter, ev.relPath)
			}
		case <-time.After(1 * time.Second):
			_ = w.Close()
			t.Fatalf("iter %d timed out waiting for immediate top.txt write", iter)
		}

		// Nested-only writes inside sub must not trigger spurious directory events.
		if err := os.WriteFile(filepath.Join(nested, "deep2.txt"), []byte("deep2"), 0o644); err != nil {
			_ = w.Close()
			t.Fatal(err)
		}
		select {
		case ev := <-w.Events():
			_ = w.Close()
			t.Fatalf("iter %d unexpected event for nested write: %+v", iter, ev)
		case <-time.After(60 * time.Millisecond):
		}

		// Direct child directory creation and file removal must be reported.
		if err := os.Mkdir(filepath.Join(dir, "sub2"), 0o755); err != nil {
			_ = w.Close()
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, "top.txt")); err != nil {
			_ = w.Close()
			t.Fatal(err)
		}
		seen := make(map[string]bool)
		deadline := time.After(1 * time.Second)
		for !seen["sub2"] || !seen["top.txt"] {
			select {
			case ev := <-w.Events():
				seen[ev.relPath] = true
			case <-deadline:
				_ = w.Close()
				t.Fatalf("iter %d missing expected dir/remove events, got %v", iter, seen)
			}
		}

		if err := w.Close(); err != nil {
			t.Fatalf("iter %d Close: %v", iter, err)
		}
		if _, ok := <-w.Events(); ok {
			t.Fatalf("iter %d expected closed events channel after Close", iter)
		}
	}
}

func TestFallbackWatcherRepositoryGitRefsIgnoreOverflowAndSymlink(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{
		filepath.Join(dir, ".git", "refs", "heads"),
		filepath.Join(dir, "ignored"),
	} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored/\n*.tmp\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	watchRoot := dir
	linkRoot := filepath.Join(t.TempDir(), "repo-link")
	if err := os.Symlink(dir, linkRoot); err == nil {
		watchRoot = linkRoot
	}

	w, err := startFallbackWatcher(
		watchRoot,
		workspace.WatchRepository,
		loadIgnoreMatcher(dir),
		64,
		15*time.Millisecond,
	)
	if err != nil {
		t.Fatalf("startFallbackWatcher repo: %v", err)
	}
	defer w.Close()

	if err := os.WriteFile(filepath.Join(dir, "ignored", "nope.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "refs", "heads", "main"), []byte("abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "app.go"), []byte("package src\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	seen := make(map[string]bool)
	deadline := time.After(1 * time.Second)
	for !seen[".git/refs/heads/main"] || !seen["src/app.go"] {
		select {
		case ev := <-w.Events():
			if ev.overflow || ev.err != nil {
				t.Fatalf("unexpected repo watcher event: %+v", ev)
			}
			if ev.relPath == "ignored/nope.txt" {
				t.Fatalf("fallbackWatcher failed to prune ignored dir: %+v", ev)
			}
			seen[ev.relPath] = true
		case <-deadline:
			t.Fatalf("timed out waiting for repo events, got %v", seen)
		}
	}

	// Overflow detection when file count exceeds maxDirs*4 (1*4 = 4).
	ovDir := t.TempDir()
	ow, err := startFallbackWatcher(ovDir, workspace.WatchRepository, nil, 1, 15*time.Millisecond)
	if err != nil {
		t.Fatalf("startFallbackWatcher overflow: %v", err)
	}
	defer ow.Close()
	for i := range 6 {
		name := fmt.Sprintf("f_%d.txt", i)
		if err := os.WriteFile(filepath.Join(ovDir, name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gotOverflow := false
	ovDeadline := time.After(1 * time.Second)
	for !gotOverflow {
		select {
		case ev := <-ow.Events():
			if ev.overflow {
				gotOverflow = true
			}
		case <-ovDeadline:
			t.Fatal("timed out waiting for fallbackWatcher overflow event")
		}
	}
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	runnerpty "github.com/Rycen7822/NeoWarp/internal/runner/pty"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
	"github.com/egoist/mygo/plugins/terminal/core"
)

func buildRunnerBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "neowarp-pty-runner")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-tags", "mygo_nowebview", "-o", bin, ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build neowarp-pty-runner failed: %v\n%s", err, out)
	}
	return bin
}

func TestCLIVersionAndHealthFlags(t *testing.T) {
	bin := buildRunnerBinary(t)

	verOut, err := exec.Command(bin, "-version").CombinedOutput()
	if err != nil {
		t.Fatalf("-version failed: %v\n%s", err, verOut)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(verOut)), "neowarp-pty-runner ") {
		t.Fatalf("unexpected -version output: %q", string(verOut))
	}

	vtPath := os.Getenv("MYGO_GHOSTTY_VT")
	if vtPath == "" {
		t.Skip("MYGO_GHOSTTY_VT not set")
	}
	healthOut, err := exec.Command(bin, "-health", "-vt-lib", vtPath).CombinedOutput()
	if err != nil {
		t.Fatalf("-health failed: %v\n%s", err, healthOut)
	}
	var rep healthReport
	if err := json.Unmarshal(healthOut, &rep); err != nil {
		t.Fatalf("decode health JSON %q: %v", string(healthOut), err)
	}
	if !rep.VTLoaded || rep.LiveHandles.Sessions != 0 || rep.LiveHandles.VTs != 0 {
		t.Fatalf("unexpected health report: %+v", rep)
	}
}

func TestServeStdioProtocolEndToEnd(t *testing.T) {
	vtPath := os.Getenv("MYGO_GHOSTTY_VT")
	if vtPath == "" {
		t.Skip("MYGO_GHOSTTY_VT not set")
	}
	if err := core.Load(core.LoadOptions{ExplicitPath: vtPath}); err != nil {
		t.Fatalf("core.Load: %v", err)
	}

	bin := buildRunnerBinary(t)
	journalPath := filepath.Join(t.TempDir(), "runner-jobs.jsonl")

	cmd := exec.Command(bin, "-serve", "-vt-lib", vtPath, "-journal", journalPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start neowarp-pty-runner -serve: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = stdout.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})

	rpc := runnerpty.NewRPCClient(stdioRW{Reader: stdout, Writer: stdin})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. Handshake via runner.hello.
	hello, err := rpc.Hello(ctx, "e2e-test")
	if err != nil {
		t.Fatalf("Hello failed: %v (stderr=%s)", err, stderr.String())
	}
	if hello.ProtocolVersion != runnerv1.Version1 || hello.PID <= 0 {
		t.Fatalf("unexpected HelloResult: %+v", hello)
	}

	// 2. Open a real interactive PTY shell session.
	var argv []string
	var echoCmd string
	if runtime.GOOS == "windows" {
		argv = []string{"cmd.exe"}
		echoCmd = "echo NEOWARP_PTY_SERVE_OK\r\n"
	} else {
		argv = []string{"/bin/sh"}
		echoCmd = "echo NEOWARP_PTY_SERVE_OK\n"
	}

	opened, err := rpc.OpenPTY(ctx, runnerv1.PTYOpenParams{
		SessionID: "e2e-pty-1",
		Argv:      argv,
		Cols:      80,
		Rows:      24,
	})
	if err != nil {
		t.Fatalf("OpenPTY failed: %v (stderr=%s)", err, stderr.String())
	}
	if opened.PID <= 0 || opened.ProcessStartTime == 0 {
		t.Fatalf("expected non-zero PID and StartTime, got %+v", opened)
	}

	// 3. Attach ordered Mirror stream on dynamic channel 16.
	const ch uint16 = runnerv1.ChannelFirstDynamic
	stream, err := rpc.AttachPTY(ctx, "e2e-pty-1", ch)
	if err != nil {
		t.Fatalf("AttachPTY: %v", err)
	}
	if stream.Epoch != 1 {
		t.Fatalf("attach epoch = %d, want 1", stream.Epoch)
	}

	mc, err := runnerpty.NewMirrorClient("e2e-pty-1", core.LoadOptions{ExplicitPath: vtPath}, nil)
	if err != nil {
		t.Fatalf("NewMirrorClient: %v", err)
	}
	defer func() { _ = mc.Close() }()

	// Consume initial Full frame (epoch=1, seq=0).
	f0, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("initial mirror frame: %v", err)
	}
	if f0.Header.Epoch != 1 || f0.Header.Sequence != 0 || !f0.Header.Full {
		t.Fatalf("unexpected initial frame header: %+v", f0.Header)
	}
	if err := mc.Apply(f0.Header, f0.State); err != nil {
		t.Fatalf("Apply f0: %v", err)
	}

	// 4. Resize and send input via both pty.input RPC and raw KindData frame.
	if err := rpc.ResizePTY(ctx, "e2e-pty-1", 100, 30); err != nil {
		t.Fatalf("ResizePTY: %v", err)
	}
	if err := rpc.InputPTY(ctx, "e2e-pty-1", echoCmd); err != nil {
		t.Fatalf("InputPTY: %v", err)
	}
	rawEcho := "echo NEOWARP_RAW_DATA_OK\n"
	if runtime.GOOS == "windows" {
		rawEcho = "echo NEOWARP_RAW_DATA_OK\r\n"
	}
	if err := rpc.SendRawInput(ch, []byte(rawEcho)); err != nil {
		t.Fatalf("SendRawInput: %v", err)
	}

	// Drain Mirror frames until both markers appear and dimensions are 100x30.
	foundBoth := false
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		fctx, fcancel := context.WithTimeout(ctx, 500*time.Millisecond)
		wf, err := stream.Next(fctx)
		fcancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				continue
			}
			t.Fatalf("stream.Next: %v", err)
		}
		if err := mc.Apply(wf.Header, wf.State); err != nil {
			t.Fatalf("MirrorClient.Apply failed: %v", err)
		}
		c, r := mc.Dimensions()
		txt := mc.Text()
		if c == 100 && r == 30 &&
			strings.Contains(txt, "NEOWARP_PTY_SERVE_OK") &&
			strings.Contains(txt, "NEOWARP_RAW_DATA_OK") {
			foundBoth = true
			break
		}
	}
	if !foundBoth {
		c, r := mc.Dimensions()
		t.Fatalf("did not observe resized 100x30 + markers (dims=%dx%d, text=%q)", c, r, mc.Text())
	}

	// 5. Detach cleanly, check job.status, reject stale fence cancel, then cancel cleanly.
	if err := rpc.DetachPTY(ctx, "e2e-pty-1", ch); err != nil {
		t.Fatalf("DetachPTY: %v", err)
	}

	st, err := rpc.JobStatus(ctx, "e2e-pty-1")
	if err != nil {
		t.Fatalf("JobStatus: %v", err)
	}
	if st.State != string(runner.JobRunning) || st.PID != opened.PID || st.ProcessStartTime != opened.ProcessStartTime {
		t.Fatalf("unexpected JobStatus: %+v", st)
	}

	_, err = rpc.JobCancel(ctx, "e2e-pty-1", 0)
	var rpcErr *runnerv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != runnerv1.CodeStaleFence {
		t.Fatalf("stale cancel err = %v, want CodeStaleFence", err)
	}

	cancelled, err := rpc.JobCancel(ctx, "e2e-pty-1", 1)
	if err != nil || cancelled.State != string(runner.JobCancelled) {
		t.Fatalf("valid cancel = (%+v, %v), want cancelled", cancelled, err)
	}

	// Close stdin and verify -serve exits cleanly with zero stderr errors.
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("neowarp-pty-runner -serve exit err = %v (stderr=%s)", err, stderr.String())
	}
	// Drain stdout to EOF cleanly.
	_, _ = io.Copy(io.Discard, stdout)

	// Reopen the runner-local durable journal from disk and verify final record persisted.
	fj, err := journal.Open(journalPath)
	if err != nil {
		t.Fatalf("reopen durable journal: %v", err)
	}
	defer func() { _ = fj.Close() }()
	rec, err := fj.Get(context.Background(), "e2e-pty-1")
	if err != nil {
		t.Fatalf("journal.Get(e2e-pty-1): %v", err)
	}
	if rec.State != runner.JobCancelled || rec.PID != opened.PID || rec.ProcessStartTime != opened.ProcessStartTime {
		t.Fatalf("persisted journal record mismatch: %+v", rec)
	}
}

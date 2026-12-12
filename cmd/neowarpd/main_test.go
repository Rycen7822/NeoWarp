package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func TestCheckFlagSelfCheck(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--check", "--data-dir", dir}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLI --check returned %d (stderr=%s)", code, stderr.String())
	}
	var rep CheckReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode check report %q: %v", stdout.String(), err)
	}
	if !rep.OK || rep.EndpointAddr == "" || rep.SecurityACL == "" || rep.SchemaVersion < 1 {
		t.Fatalf("unexpected check report: %+v", rep)
	}
}

func TestCheckHonorsEnvDataDirWithoutMkdir(t *testing.T) {
	nonExistent := filepath.Join(t.TempDir(), "should-not-be-created")
	t.Setenv("NEOWARP_ADE_DATA_DIR", nonExistent)

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--check"}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLI --check returned %d (stderr=%s)", code, stderr.String())
	}
	var rep CheckReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode check report: %v", err)
	}
	if rep.DataDir != nonExistent {
		t.Fatalf("DataDir = %q, want %q from NEOWARP_ADE_DATA_DIR", rep.DataDir, nonExistent)
	}
	if _, err := os.Stat(nonExistent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--check must not create data-dir on disk, stat err=%v", err)
	}
}

func TestTaskTransitionOutcomeUnknownToCancellingOverRPC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr bytes.Buffer

	d, err := newDaemon(
		Config{Stdio: true, DataDir: dir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(&stderr, nil)),
		cancel,
	)
	if err != nil {
		t.Fatalf("newDaemon: %v", err)
	}
	defer d.Close()

	// Seed a goal + task in outcome_unknown with fence_token=1.
	_, err = d.engine.CreateGoal(ctx, domain.Goal{
		GoalID: "g-unk", WorkspaceID: "ws-1", Title: "Unknown Goal", State: domain.GoalActive,
	})
	if err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	_, err = d.engine.CreateTask(ctx, domain.Task{
		TaskID: "t-unk", GoalID: "g-unk", Kind: "cmd", SpecVersion: 1,
	}, nil)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	cr, err := d.store.ClaimTask(ctx, scheduler.ClaimRequest{
		TaskID: "t-unk", LeaseOwner: "neowarpd", LeaseDeadline: time.Now().Add(time.Minute), Now: time.Now(),
	})
	if err != nil {
		t.Fatalf("ClaimTask: %v", err)
	}
	if _, err := d.engine.ReportTaskOutcomeUnknown(ctx, "t-unk", cr.Task.FenceToken); err != nil {
		t.Fatalf("ReportTaskOutcomeUnknown: %v", err)
	}

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- ipc.ServeStdio(ctx, d.server, inR, outW)
	}()

	cli := ipc.NewClient(ipc.NewStdioConnWithClose(outR, inW, func() error {
		_ = inW.Close()
		return outR.Close()
	}), ipc.ClientConfig{})
	defer cli.Close()

	// Stale fence must be rejected with CodeStaleFence.
	err = cli.Call(ctx, rpcv1.MethodTaskTransition, map[string]any{
		"task_id":     "t-unk",
		"to_state":    "cancelling",
		"fence_token": cr.Task.FenceToken + 99,
	}, nil)
	var rpcErr *rpcv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeStaleFence {
		t.Fatalf("expected CodeStaleFence, got %v", err)
	}

	// Valid fence transitions outcome_unknown -> cancelling cleanly!
	var transitioned domain.Task
	err = cli.Call(ctx, rpcv1.MethodTaskTransition, map[string]any{
		"task_id":     "t-unk",
		"to_state":    "cancelling",
		"fence_token": cr.Task.FenceToken,
	}, &transitioned)
	if err != nil {
		t.Fatalf("task.transition outcome_unknown->cancelling: %v", err)
	}
	if transitioned.State != domain.TaskCancelling {
		t.Fatalf("expected cancelling state, got %s", transitioned.State)
	}

	_ = cli.Close()
	cancel()
	<-serveDone
}

func TestStdioModeEndToEndRPCAndCleanStdout(t *testing.T) {
	dir := t.TempDir()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr bytes.Buffer

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := Config{
		Stdio:       true,
		DataDir:     dir,
		IdleTimeout: 0,
	}
	done := make(chan error, 1)
	go func() {
		done <- runDaemon(ctx, cfg, inR, outW, &stderr)
	}()

	cli := ipc.NewClient(ipc.NewStdioConnWithClose(outR, inW, func() error {
		_ = inW.Close()
		return outR.Close()
	}), ipc.ClientConfig{})
	defer cli.Close()

	hello, err := cli.Hello(ctx, "neowarp-cli-test", "1.0")
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if hello.Server != "neowarpd" {
		t.Fatalf("unexpected hello: %+v", hello)
	}

	var status rpcv1.DaemonStatusResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonStatus, nil, &status); err != nil {
		t.Fatalf("daemon.status: %v", err)
	}
	if status.PID == 0 || status.Draining {
		t.Fatalf("unexpected daemon status: %+v", status)
	}

	// Create goal, task, cancel task, then drain.
	var goal domain.Goal
	if err := cli.Call(ctx, rpcv1.MethodGoalCreate, domain.Goal{
		GoalID: "g-stdio", WorkspaceID: "ws-1", Title: "Stdio Goal", State: domain.GoalActive,
	}, &goal); err != nil {
		t.Fatalf("goal.create: %v", err)
	}

	var task domain.Task
	if err := cli.Call(ctx, rpcv1.MethodTaskCreate, domain.Task{
		TaskID: "t-stdio", GoalID: "g-stdio", Kind: "cmd", SpecVersion: 1,
	}, &task); err != nil {
		t.Fatalf("task.create: %v", err)
	}
	if task.State != domain.TaskQueued {
		t.Fatalf("expected queued task, got %s", task.State)
	}

	var cancelled domain.Task
	if err := cli.Call(ctx, rpcv1.MethodTaskCancel, map[string]string{"task_id": "t-stdio"}, &cancelled); err != nil {
		t.Fatalf("task.cancel: %v", err)
	}
	if cancelled.State != domain.TaskCancelled {
		t.Fatalf("expected cancelled task, got %s", cancelled.State)
	}

	var drain scheduler.DrainReport
	if err := cli.Call(ctx, rpcv1.MethodDaemonDrain, map[string]any{"timeout_ms": 1000}, &drain); err != nil {
		t.Fatalf("daemon.drain: %v", err)
	}
	if !drain.DrainedCleanly || !drain.WriterLockReleased {
		t.Fatalf("unexpected drain report: %+v", drain)
	}

	_ = cli.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runDaemon returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stdio daemon did not exit after drain")
	}
}

func TestLocalEndpointDaemonAndSingleInstanceRejection(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stderr1, stderr2 bytes.Buffer
	cfg := Config{
		DataDir:     dir,
		IdleTimeout: 0,
	}

	done1 := make(chan error, 1)
	go func() {
		done1 <- runDaemon(ctx, cfg, bytes.NewReader(nil), io.Discard, &stderr1)
	}()

	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}

	// Wait for daemon 1 to start listening.
	var cli *ipc.Client
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		dialCtx, dcancel := context.WithTimeout(ctx, 200*time.Millisecond)
		c, derr := ipc.Dial(dialCtx, ep, ipc.ClientConfig{})
		dcancel()
		if derr == nil {
			cli = c
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cli == nil {
		t.Fatalf("could not connect to neowarpd at %+v (stderr=%s)", ep, stderr1.String())
	}
	defer cli.Close()

	// Starting a 2nd concurrent neowarpd on the same data-dir MUST fail cleanly!
	err2 := runDaemon(ctx, cfg, bytes.NewReader(nil), io.Discard, &stderr2)
	if !errors.Is(err2, ipc.ErrInstanceAlreadyRunning) {
		t.Fatalf("expected 2nd concurrent neowarpd to fail with ErrInstanceAlreadyRunning, got %v", err2)
	}

	// Shutdown daemon 1 cleanly via RPC.
	var resp map[string]any
	if err := cli.Call(ctx, rpcv1.MethodDaemonShutdown, nil, &resp); err != nil {
		t.Fatalf("daemon.shutdown: %v", err)
	}
	_ = cli.Close()

	select {
	case err := <-done1:
		if err != nil {
			t.Fatalf("daemon 1 returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon 1 did not exit after daemon.shutdown")
	}
}

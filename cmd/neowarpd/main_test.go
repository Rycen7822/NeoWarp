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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/Rycen7822/NeoWarp/internal/scheduler"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/internal/store/redact"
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

func TestCheckDoesNotCreateDBInExistingDir(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--check", "--data-dir", dir}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLI --check returned %d (stderr=%s)", code, stderr.String())
	}
	dbPath := filepath.Join(dir, scheduler.DefaultDBFilename)
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--check must not create automation.db on disk, stat err=%v", err)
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

func dialDaemonWithRetry(
	t *testing.T, ctx context.Context, ep ipc.Endpoint, stderrBuf *syncBuffer,
) *ipc.Client {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		dialCtx, dcancel := context.WithTimeout(ctx, 200*time.Millisecond)
		c, err := ipc.Dial(dialCtx, ep, ipc.ClientConfig{})
		dcancel()
		if err == nil {
			return c
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("could not connect to neowarpd at %+v (stderr=%s)", ep, stderrBuf.String())
	return nil
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type survivalDispatcher struct {
	mu         sync.Mutex
	engine     *scheduler.Engine
	dispatched chan domain.Task
	proceed    chan struct{}
	completed  chan error
	resultRef  string
}

func (d *survivalDispatcher) setEngine(e *scheduler.Engine) {
	d.mu.Lock()
	d.engine = e
	d.mu.Unlock()
}

func (d *survivalDispatcher) Dispatch(
	_ context.Context, task domain.Task, _ scheduler.OutboxEntry,
) (string, error) {
	d.dispatched <- task
	go func(t domain.Task) {
		<-d.proceed
		d.mu.Lock()
		eng := d.engine
		d.mu.Unlock()
		if _, err := eng.ReportTaskVerifying(context.Background(), t.TaskID, t.FenceToken, d.resultRef); err != nil {
			d.completed <- err
			return
		}
		if _, err := eng.ReportTaskSucceeded(context.Background(), t.TaskID, t.FenceToken, d.resultRef); err != nil {
			d.completed <- err
			return
		}
		d.completed <- nil
	}(task)
	return "job-survive-" + task.TaskID, nil
}

func TestE2EGUIKillTaskSurvival(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	disp := &survivalDispatcher{
		dispatched: make(chan domain.Task, 1),
		proceed:    make(chan struct{}),
		completed:  make(chan error, 1),
		resultRef:  "artifact://gui-kill-survived",
	}
	var stderr syncBuffer
	cfg := Config{
		DataDir:     dir,
		IdleTimeout: 150 * time.Millisecond,
	}

	done := make(chan error, 1)
	go func() {
		done <- runDaemonWithOptions(ctx, cfg, bytes.NewReader(nil), io.Discard, &stderr, daemonOptions{
			Dispatcher:   disp,
			StoreOptions: store.OpenOptions{DisableDiskGuard: true},
			OnReady: func(d *Daemon) {
				disp.setEngine(d.engine)
			},
		})
	}()

	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}

	// Client 1 connects over local IPC (Named Pipe w/ SDDL ACL on Windows, 0700 Unix socket on POSIX).
	cli1 := dialDaemonWithRetry(t, ctx, ep, &stderr)
	if _, err := cli1.Hello(ctx, "gui-client-1", "1.0"); err != nil {
		t.Fatalf("Client 1 Hello: %v", err)
	}
	if err := cli1.Call(ctx, rpcv1.MethodGoalCreate, domain.Goal{
		GoalID: "g-survive", WorkspaceID: "ws-1", Title: "Survive GUI Kill", State: domain.GoalActive,
	}, nil); err != nil {
		t.Fatalf("Client 1 goal.create: %v", err)
	}
	if err := cli1.Call(ctx, rpcv1.MethodTaskCreate, domain.Task{
		TaskID: "t-survive", GoalID: "g-survive", Kind: "cmd", SpecVersion: 1,
	}, nil); err != nil {
		t.Fatalf("Client 1 task.create: %v", err)
	}

	// Wait for task to be claimed & dispatched into running state.
	select {
	case task := <-disp.dispatched:
		if task.TaskID != "t-survive" || task.FenceToken != 1 {
			t.Fatalf("unexpected dispatched task: %+v", task)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("task was not dispatched in time (stderr=%s)", stderr.String())
	}

	// Abruptly disconnect Client 1 (simulating GUI crash/kill).
	_ = cli1.Close()

	// Daemon MUST stay alive past IdleTimeout while task is still running!
	select {
	case err := <-done:
		t.Fatalf("daemon exited prematurely while task was running (err=%v, stderr=%s)", err, stderr.String())
	case <-time.After(250 * time.Millisecond):
	}

	// Allow background worker to finish and commit succeeded state into SQLite.
	close(disp.proceed)
	select {
	case err := <-disp.completed:
		if err != nil {
			t.Fatalf("background task commit failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("background task did not complete in time")
	}

	// Client 2 reconnects seamlessly and reads the completed task state!
	cli2 := dialDaemonWithRetry(t, ctx, ep, &stderr)
	defer cli2.Close()

	var got domain.Task
	if err := cli2.Call(ctx, rpcv1.MethodTaskGet, map[string]string{"task_id": "t-survive"}, &got); err != nil {
		t.Fatalf("Client 2 task.get: %v", err)
	}
	if got.State != domain.TaskSucceeded || got.ResultRef != disp.resultRef {
		t.Fatalf("expected succeeded task with ref %q, got %+v", disp.resultRef, got)
	}

	// Shut down daemon cleanly and verify durable commit directly in automation.db.
	if err := cli2.Call(ctx, rpcv1.MethodDaemonShutdown, nil, nil); err != nil {
		t.Fatalf("daemon.shutdown: %v", err)
	}
	_ = cli2.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon exited with error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not exit after shutdown")
	}

	db, err := store.Open(context.Background(), store.OpenOptions{
		Path:             filepath.Join(dir, scheduler.DefaultDBFilename),
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("reopen automation.db: %v", err)
	}
	defer db.Close()

	persisted, err := db.GetTask(context.Background(), "t-survive")
	if err != nil {
		t.Fatalf("db.GetTask: %v", err)
	}
	if persisted.State != domain.TaskSucceeded || persisted.ResultRef != disp.resultRef {
		t.Fatalf("automation.db persisted task mismatch: %+v", persisted)
	}
}

type crashAfterJournalDispatcher struct {
	journalPath string
	liveProc    runner.ProcessIdentity
	mu          sync.Mutex
	seen        map[string]bool
	bothDone    chan struct{}
	closed      bool
}

func (d *crashAfterJournalDispatcher) Dispatch(
	ctx context.Context, task domain.Task, entry scheduler.OutboxEntry,
) (string, error) {
	fj, err := journal.Open(d.journalPath)
	if err != nil {
		return "", err
	}
	defer fj.Close()

	now := time.Now().UTC()
	switch task.TaskID {
	case "t-rec-alive":
		_ = fj.Append(ctx, runner.JournalRecord{
			JobID:            "job-alive-1",
			OperationID:      entry.OperationID,
			FenceToken:       entry.FenceToken,
			PID:              d.liveProc.PID,
			ProcessStartTime: d.liveProc.StartTime,
			StartedAt:        now,
			State:            runner.JobRunning,
		})
	case "t-rec-exited":
		zero := 0
		_ = fj.Append(ctx, runner.JournalRecord{
			JobID:            "job-exited-2",
			OperationID:      entry.OperationID,
			FenceToken:       entry.FenceToken,
			PID:              99991,
			ProcessStartTime: 123456,
			StartedAt:        now,
			ExitCode:         &zero,
			State:            runner.JobExited,
		})
	}

	d.mu.Lock()
	d.seen[task.TaskID] = true
	if d.seen["t-rec-alive"] && d.seen["t-rec-exited"] && !d.closed {
		d.closed = true
		close(d.bothDone)
	}
	d.mu.Unlock()

	// Return simulated dispatch error so outbox stays pending in SQLite before crash.
	return "", errors.New("simulated daemon crash before MarkOutboxDispatched")
}

type countingDispatcher struct {
	calls atomic.Int64
}

func (d *countingDispatcher) Dispatch(
	_ context.Context, task domain.Task, _ scheduler.OutboxEntry,
) (string, error) {
	d.calls.Add(1)
	return "dup-job-" + task.TaskID, nil
}

func TestE2EDaemonRestartOutboxReconcile(t *testing.T) {
	dir := t.TempDir()
	jPath := filepath.Join(dir, filepath.FromSlash(scheduler.DefaultJournalRelPath))
	if err := os.MkdirAll(filepath.Dir(jPath), 0o700); err != nil {
		t.Fatalf("mkdir journal dir: %v", err)
	}
	liveProc, err := journal.CurrentProcessIdentity()
	if err != nil || liveProc.PID <= 0 || liveProc.StartTime == 0 {
		t.Fatalf("CurrentProcessIdentity: %+v err=%v", liveProc, err)
	}

	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}

	// Phase 1: Start daemon #1, claim tasks, write runner journal entries,
	// fail dispatch so outbox stays pending, then stop daemon #1.
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	var stderr1 syncBuffer
	crashDisp := &crashAfterJournalDispatcher{
		journalPath: jPath,
		liveProc:    liveProc,
		seen:        make(map[string]bool),
		bothDone:    make(chan struct{}),
	}
	done1 := make(chan error, 1)
	go func() {
		done1 <- runDaemonWithOptions(
			ctx1,
			Config{DataDir: dir, IdleTimeout: 0},
			bytes.NewReader(nil),
			io.Discard,
			&stderr1,
			daemonOptions{
				Dispatcher:   crashDisp,
				StoreOptions: store.OpenOptions{DisableDiskGuard: true},
			},
		)
	}()

	cli1 := dialDaemonWithRetry(t, ctx1, ep, &stderr1)
	if err := cli1.Call(ctx1, rpcv1.MethodGoalCreate, domain.Goal{
		GoalID: "g-rec", WorkspaceID: "ws-1", Title: "Reconcile Goal", State: domain.GoalActive,
	}, nil); err != nil {
		t.Fatalf("goal.create: %v", err)
	}
	for _, tid := range []string{"t-rec-alive", "t-rec-exited"} {
		if err := cli1.Call(ctx1, rpcv1.MethodTaskCreate, domain.Task{
			TaskID: tid, GoalID: "g-rec", Kind: "cmd", SpecVersion: 1,
		}, nil); err != nil {
			t.Fatalf("task.create %s: %v", tid, err)
		}
	}

	select {
	case <-crashDisp.bothDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("crash dispatcher did not record both tasks (stderr=%s)", stderr1.String())
	}
	_ = cli1.Close()
	cancel1()
	select {
	case err := <-done1:
		if err != nil {
			t.Fatalf("daemon 1 exit err: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon 1 did not stop")
	}

	// Verify both outbox entries are durably pending in automation.db before restart.
	dbCheck, err := store.Open(context.Background(), store.OpenOptions{
		Path:             filepath.Join(dir, scheduler.DefaultDBFilename),
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("open automation.db for pre-restart check: %v", err)
	}
	pendingBefore, err := dbCheck.ListOutbox(context.Background(), store.OutboxFilter{
		Status: store.OutboxPending,
	})
	_ = dbCheck.Close()
	if err != nil || len(pendingBefore) != 2 {
		t.Fatalf("expected 2 pending outbox rows before restart, got %d err=%v", len(pendingBefore), err)
	}

	// Phase 2: Restart daemon #2 on the SAME automation.db and runner.jsonl!
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	var stderr2 syncBuffer
	countDisp := &countingDispatcher{}
	done2 := make(chan error, 1)
	go func() {
		done2 <- runDaemonWithOptions(
			ctx2,
			Config{DataDir: dir, IdleTimeout: 0},
			bytes.NewReader(nil),
			io.Discard,
			&stderr2,
			daemonOptions{
				Dispatcher:   countDisp,
				StoreOptions: store.OpenOptions{DisableDiskGuard: true},
			},
		)
	}()

	cli2 := dialDaemonWithRetry(t, ctx2, ep, &stderr2)
	defer cli2.Close()

	var aliveTask, exitedTask domain.Task
	if err := cli2.Call(ctx2, rpcv1.MethodTaskGet, map[string]string{"task_id": "t-rec-alive"}, &aliveTask); err != nil {
		t.Fatalf("task.get t-rec-alive: %v", err)
	}
	if err := cli2.Call(ctx2, rpcv1.MethodTaskGet, map[string]string{"task_id": "t-rec-exited"}, &exitedTask); err != nil {
		t.Fatalf("task.get t-rec-exited: %v", err)
	}
	if aliveTask.State != domain.TaskRunning || aliveTask.RunnerJobID != "job-alive-1" {
		t.Fatalf("expected t-rec-alive reconciled running job-alive-1, got %+v", aliveTask)
	}
	if exitedTask.State != domain.TaskVerifying || exitedTask.RunnerJobID != "job-exited-2" {
		t.Fatalf("expected t-rec-exited reconciled verifying job-exited-2, got %+v", exitedTask)
	}
	if countDisp.calls.Load() != 0 {
		t.Fatalf("expected 0 duplicate dispatches after restart reconcile, got %d", countDisp.calls.Load())
	}

	if err := cli2.Call(ctx2, rpcv1.MethodDaemonShutdown, nil, nil); err != nil {
		t.Fatalf("daemon 2 shutdown: %v", err)
	}
	_ = cli2.Close()
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("daemon 2 exit err: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon 2 did not exit")
	}

	// Verify 0 pending outbox rows remain in SQLite.
	dbAfter, err := store.Open(context.Background(), store.OpenOptions{
		Path:             filepath.Join(dir, scheduler.DefaultDBFilename),
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("open automation.db after restart: %v", err)
	}
	defer dbAfter.Close()
	pendingAfter, err := dbAfter.ListOutbox(context.Background(), store.OutboxFilter{
		Status: store.OutboxPending,
	})
	if err != nil || len(pendingAfter) != 0 {
		t.Fatalf("expected 0 pending outbox rows after reconcile, got %d err=%v", len(pendingAfter), err)
	}
}

func TestE2EIdleAutoExitZeroLeftoverHandles(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "idle-daemon")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stderr syncBuffer
	cfg := Config{
		DataDir:     dir,
		IdleTimeout: 150 * time.Millisecond,
	}
	done := make(chan error, 1)
	go func() {
		done <- runDaemonWithOptions(ctx, cfg, bytes.NewReader(nil), io.Discard, &stderr, daemonOptions{
			StoreOptions: store.OpenOptions{DisableDiskGuard: true},
		})
	}()

	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}

	cli := dialDaemonWithRetry(t, ctx, ep, &stderr)
	if err := cli.Call(ctx, rpcv1.MethodGoalCreate, domain.Goal{
		GoalID: "g-idle", WorkspaceID: "ws-1", Title: "Idle Goal", State: domain.GoalActive,
	}, nil); err != nil {
		t.Fatalf("goal.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodTaskCreate, domain.Task{
		TaskID: "t-idle", GoalID: "g-idle", Kind: "cmd", SpecVersion: 1,
	}, nil); err != nil {
		t.Fatalf("task.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodTaskCancel, map[string]string{"task_id": "t-idle"}, nil); err != nil {
		t.Fatalf("task.cancel: %v", err)
	}

	// While client is connected, daemon MUST NOT auto-exit even with 0 active tasks.
	select {
	case err := <-done:
		t.Fatalf("daemon auto-exited while client was still connected: %v", err)
	case <-time.After(240 * time.Millisecond):
	}

	// Disconnect client -> 0 active tasks and 0 clients -> daemon auto-exits cleanly!
	_ = cli.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon returned error on idle auto-exit: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("daemon did not auto-exit after idle timeout (stderr=%s)", stderr.String())
	}

	// Prove ZERO leftover instance lock, IPC pipe/socket, or SQLite DB handles!
	lock, err := ipc.AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("stale instance lock after idle exit: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("release test lock: %v", err)
	}

	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("stale IPC pipe/socket handle after idle exit: %v", err)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("close test listener: %v", err)
	}

	dbPath := filepath.Join(dir, scheduler.DefaultDBFilename)
	if _, err := store.VerifyBackup(context.Background(), dbPath); err != nil {
		t.Fatalf("VerifyBackup on automation.db after idle exit: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("os.RemoveAll(%s) failed after idle exit (leaked file handles?): %v", dir, err)
	}
}

func TestE2ESecretRedactionRawSQLiteAndLogs(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	envSecret := "nv_e2e_env_secret_8877665544"
	bearerSecret := "sk_live_e2e_bearer_secret_424242"
	jsonPassword := "SuperSecretE2EPassword!2026"

	var stderr syncBuffer
	cfg := Config{
		DataDir:     dir,
		IdleTimeout: 0,
	}
	done := make(chan error, 1)
	go func() {
		done <- runDaemonWithOptions(ctx, cfg, bytes.NewReader(nil), io.Discard, &stderr, daemonOptions{
			RedactConfig: redact.Config{
				InjectedEnv: map[string]string{
					"NEOWARP_SECRET_ENV": envSecret,
				},
			},
			StoreOptions: store.OpenOptions{DisableDiskGuard: true},
		})
	}()

	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	cli := dialDaemonWithRetry(t, ctx, ep, &stderr)
	defer cli.Close()

	if err := cli.Call(ctx, rpcv1.MethodGoalCreate, domain.Goal{
		GoalID: "g-sec", WorkspaceID: "ws-1", Title: "Secret Redaction E2E", State: domain.GoalActive,
	}, nil); err != nil {
		t.Fatalf("goal.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodTaskCreate, domain.Task{
		TaskID: "t-sec", GoalID: "g-sec", Kind: "cmd", SpecVersion: 1,
	}, nil); err != nil {
		t.Fatalf("task.create: %v", err)
	}

	rawPayload := `{"env_dump":"NEOWARP_SECRET_ENV=` + envSecret + `",` +
		`"http_header":"Authorization: Bearer ` + bearerSecret + `",` +
		`"db":{"password":"` + jsonPassword + `"}}`

	var notifyResp struct {
		Event    store.Event `json:"event"`
		Inserted bool        `json:"inserted"`
	}
	if err := cli.Call(ctx, rpcv1.MethodEventNotify, map[string]any{
		"source":       "runner-e2e",
		"source_seq":   1,
		"event_type":   "task.log",
		"goal_id":      "g-sec",
		"task_id":      "t-sec",
		"payload_json": rawPayload,
	}, &notifyResp); err != nil {
		t.Fatalf("event.notify: %v", err)
	}
	if !notifyResp.Inserted || !notifyResp.Event.Redacted {
		t.Fatalf("expected inserted & redacted event, got %+v", notifyResp)
	}

	secrets := []string{envSecret, bearerSecret, jsonPassword}
	for _, s := range secrets {
		if strings.Contains(notifyResp.Event.PayloadJSON, s) {
			t.Fatalf("RPC response leaked plaintext secret %q: %s", s, notifyResp.Event.PayloadJSON)
		}
	}

	// Scan live DB + WAL sidecars BEFORE shutdown.
	dbPath := filepath.Join(dir, scheduler.DefaultDBFilename)
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		data, rerr := os.ReadFile(p)
		if errors.Is(rerr, os.ErrNotExist) {
			continue
		}
		if rerr != nil {
			t.Fatalf("ReadFile(%s): %v", p, rerr)
		}
		for _, s := range secrets {
			if bytes.Contains(data, []byte(s)) {
				t.Fatalf("plaintext secret %q found in live file %s!", s, p)
			}
		}
	}

	// Shut down daemon cleanly (checkpoints WAL into automation.db).
	if err := cli.Call(ctx, rpcv1.MethodDaemonShutdown, nil, nil); err != nil {
		t.Fatalf("daemon.shutdown: %v", err)
	}
	_ = cli.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon exit err: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not exit after shutdown")
	}

	// Scan raw automation.db bytes AFTER shutdown.
	rawDB, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", dbPath, err)
	}
	for _, s := range secrets {
		if bytes.Contains(rawDB, []byte(s)) {
			t.Fatalf("plaintext secret %q found in raw automation.db bytes!", s)
		}
	}

	// Query events rows directly via SQLite store.
	db, err := store.Open(context.Background(), store.OpenOptions{
		Path:             dbPath,
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("store.Open(%s): %v", dbPath, err)
	}
	defer db.Close()

	events, err := db.ReadEventsSince(context.Background(), 0, store.EventFilter{TaskID: "t-sec"})
	if err != nil || len(events) != 1 {
		t.Fatalf("ReadEventsSince: len=%d err=%v", len(events), err)
	}
	if !events[0].Redacted || !strings.Contains(events[0].PayloadJSON, "[REDACTED") {
		t.Fatalf("expected redacted placeholder in persisted event row, got %+v", events[0])
	}
	for _, s := range secrets {
		if strings.Contains(events[0].PayloadJSON, s) {
			t.Fatalf("plaintext secret %q found in SQLite events row: %s", s, events[0].PayloadJSON)
		}
	}

	// Verify daemon stderr logs also contain ZERO plaintext secrets!
	logs := stderr.String()
	for _, s := range secrets {
		if strings.Contains(logs, s) {
			t.Fatalf("plaintext secret %q leaked into daemon stderr logs: %s", s, logs)
		}
	}
}

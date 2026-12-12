package journal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
)

func intPtr(v int) *int { return &v }

func TestFileJournalDurableAppendReplayAndUnfinished(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nested", "jobs.jsonl")

	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	started := time.Now().UTC().Truncate(time.Microsecond)

	if err := j.Append(ctx, runner.JournalRecord{
		JobID:       "job-1",
		OperationID: "op-1",
		FenceToken:  1,
		StartedAt:   started,
		State:       runner.JobStarting,
	}); err != nil {
		t.Fatalf("Append job-1 starting: %v", err)
	}
	if err := j.Append(ctx, runner.JournalRecord{
		JobID:            "job-1",
		OperationID:      "op-1",
		FenceToken:       1,
		PID:              1234,
		ProcessStartTime: 987654321,
		StartedAt:        started,
		State:            runner.JobRunning,
	}); err != nil {
		t.Fatalf("Append job-1 running: %v", err)
	}
	if err := j.Append(ctx, runner.JournalRecord{
		JobID:       "job-2",
		OperationID: "op-2",
		FenceToken:  2,
		StartedAt:   started,
		State:       runner.JobStarting,
	}); err != nil {
		t.Fatalf("Append job-2 starting: %v", err)
	}
	if err := j.Append(ctx, runner.JournalRecord{
		JobID:            "job-2",
		OperationID:      "op-2",
		FenceToken:       2,
		PID:              5678,
		ProcessStartTime: 11223344,
		StartedAt:        started,
		ExitCode:         intPtr(0),
		State:            runner.JobExited,
	}); err != nil {
		t.Fatalf("Append job-2 exited: %v", err)
	}
	if st := j.Stats(); st.SyncCount < 4 {
		t.Fatalf("expected fsync per Append (>=4), got %+v", st)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	got1, err := reopened.Get(ctx, "job-1")
	if err != nil {
		t.Fatalf("Get(job-1): %v", err)
	}
	if got1.State != runner.JobRunning || got1.PID != 1234 || got1.ProcessStartTime != 987654321 ||
		got1.FenceToken != 1 || got1.OperationID != "op-1" || !got1.StartedAt.Equal(started) {
		t.Fatalf("replayed job-1 mismatch: %+v", got1)
	}
	got2, err := reopened.Get(ctx, "job-2")
	if err != nil {
		t.Fatalf("Get(job-2): %v", err)
	}
	if got2.State != runner.JobExited || got2.ExitCode == nil || *got2.ExitCode != 0 {
		t.Fatalf("replayed job-2 mismatch: %+v", got2)
	}
	byOp, err := reopened.GetByOperationID(ctx, "op-1")
	if err != nil || byOp.JobID != "job-1" {
		t.Fatalf("GetByOperationID(op-1) = (%+v, %v)", byOp, err)
	}
	if _, err := reopened.Get(ctx, "missing"); !errors.Is(err, runner.ErrJobNotFound) {
		t.Fatalf("Get(missing) err = %v, want ErrJobNotFound", err)
	}

	unfinished, err := reopened.ListUnfinished(ctx)
	if err != nil {
		t.Fatalf("ListUnfinished: %v", err)
	}
	if len(unfinished) != 1 || unfinished[0].JobID != "job-1" {
		t.Fatalf("ListUnfinished = %+v, want [job-1]", unfinished)
	}
}

func TestFileJournalCrashPartialLineRecovery(t *testing.T) {
	ctx := context.Background()

	t.Run("truncates half-written trailing line without newline", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "crash-partial.jsonl")
		j, err := Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if err := j.Append(ctx, runner.JournalRecord{
			JobID: "committed-1", OperationID: "op-1", FenceToken: 1, State: runner.JobStarting,
		}); err != nil {
			t.Fatalf("Append committed-1: %v", err)
		}
		if err := j.Append(ctx, runner.JournalRecord{
			JobID: "committed-2", OperationID: "op-2", FenceToken: 3, PID: 77, ProcessStartTime: 88, State: runner.JobRunning,
		}); err != nil {
			t.Fatalf("Append committed-2: %v", err)
		}
		if err := j.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		// Simulate power loss mid-write of a third JSONL line (no trailing '\n').
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatalf("OpenFile append: %v", err)
		}
		partial := `{"v":1,"job_id":"torn-3","fence_token":1,"sta`
		if _, err := f.WriteString(partial); err != nil {
			t.Fatalf("WriteString partial: %v", err)
		}
		_ = f.Close()

		recovered, err := Open(path)
		if err != nil {
			t.Fatalf("Open after crash: %v", err)
		}
		defer func() { _ = recovered.Close() }()

		st := recovered.Stats()
		if st.TruncatedBytes != int64(len(partial)) {
			t.Fatalf("TruncatedBytes = %d, want %d", st.TruncatedBytes, len(partial))
		}
		if st.LinesReplayed != 2 || st.Jobs != 2 {
			t.Fatalf("unexpected recovery stats: %+v", st)
		}
		if _, err := recovered.Get(ctx, "committed-2"); err != nil {
			t.Fatalf("lost committed-2 after recovery: %v", err)
		}
		if _, err := recovered.Get(ctx, "torn-3"); !errors.Is(err, runner.ErrJobNotFound) {
			t.Fatalf("torn record should not exist: %v", err)
		}

		// Subsequent Append after truncation must write cleanly at the repaired offset.
		if err := recovered.Append(ctx, runner.JournalRecord{
			JobID: "after-recovery", OperationID: "op-3", FenceToken: 1, State: runner.JobRunning, PID: 99, ProcessStartTime: 100,
		}); err != nil {
			t.Fatalf("Append after recovery: %v", err)
		}
		if err := recovered.Close(); err != nil {
			t.Fatalf("Close recovered: %v", err)
		}

		final, err := Open(path)
		if err != nil {
			t.Fatalf("final Open: %v", err)
		}
		defer func() { _ = final.Close() }()
		if final.Stats().TruncatedBytes != 0 || final.Stats().Jobs != 3 {
			t.Fatalf("unexpected final stats: %+v", final.Stats())
		}
	})

	t.Run("truncates corrupt trailing line with newline at EOF", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "crash-corrupt-tail.jsonl")
		j, err := Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if err := j.Append(ctx, runner.JournalRecord{
			JobID: "ok-1", OperationID: "op-1", FenceToken: 1, State: runner.JobRunning, PID: 10, ProcessStartTime: 20,
		}); err != nil {
			t.Fatalf("Append: %v", err)
		}
		_ = j.Close()

		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatalf("OpenFile: %v", err)
		}
		garbage := "{not-valid-json}\n"
		_, _ = f.WriteString(garbage)
		_ = f.Close()

		recovered, err := Open(path)
		if err != nil {
			t.Fatalf("Open after tail corruption: %v", err)
		}
		defer func() { _ = recovered.Close() }()
		if recovered.Stats().TruncatedBytes != int64(len(garbage)) || recovered.Stats().Jobs != 1 {
			t.Fatalf("unexpected stats after tail corruption: %+v", recovered.Stats())
		}
	})

	t.Run("rejects mid-file corruption before committed lines", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "corrupt-middle.jsonl")
		content := "{\"v\":1,\"job_id\":\"j1\",\"fence_token\":1,\"state\":\"starting\"}\n" +
			"{corrupt-middle-line}\n" +
			"{\"v\":1,\"job_id\":\"j2\",\"fence_token\":1,\"state\":\"starting\"}\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		_, err := Open(path)
		if !errors.Is(err, ErrCorruptJournal) {
			t.Fatalf("Open mid-file corruption err = %v, want ErrCorruptJournal", err)
		}
	})
}

func TestJournalMonotonicFenceAndTerminalImmutability(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fence.jsonl")

	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = j.Close() }()

	// Owner with FenceToken=5 starts job.
	if err := j.Append(ctx, runner.JournalRecord{
		JobID: "j-fence", OperationID: "op-f", FenceToken: 5, State: runner.JobStarting,
	}); err != nil {
		t.Fatalf("starting fence=5: %v", err)
	}
	// Same owner (fence=5) transitions to running.
	if err := j.Append(ctx, runner.JournalRecord{
		JobID: "j-fence", OperationID: "op-f", FenceToken: 5, PID: 100, ProcessStartTime: 200, State: runner.JobRunning,
	}); err != nil {
		t.Fatalf("running fence=5: %v", err)
	}
	// Stale writer (fence=4) MUST be rejected.
	if err := j.Append(ctx, runner.JournalRecord{
		JobID: "j-fence", OperationID: "op-f", FenceToken: 4, PID: 100, ProcessStartTime: 200, State: runner.JobCancelled,
	}); !errors.Is(err, runner.ErrStaleFence) {
		t.Fatalf("stale fence=4 err = %v, want ErrStaleFence", err)
	}
	// New lease holder takes over with higher FenceToken=6.
	if err := j.Append(ctx, runner.JournalRecord{
		JobID: "j-fence", OperationID: "op-f", FenceToken: 6, PID: 100, ProcessStartTime: 200, State: runner.JobRunning,
	}); err != nil {
		t.Fatalf("takeover fence=6: %v", err)
	}
	// Previous owner (fence=5) is now stale and MUST be rejected.
	if err := j.Append(ctx, runner.JournalRecord{
		JobID: "j-fence", OperationID: "op-f", FenceToken: 5, ExitCode: intPtr(0), State: runner.JobExited,
	}); !errors.Is(err, runner.ErrStaleFence) {
		t.Fatalf("previous owner fence=5 after takeover err = %v, want ErrStaleFence", err)
	}

	// Verify every terminal state rejects subsequent writes (equal, higher, and lower fences).
	terminals := []struct {
		jobID string
		state runner.JobState
		exit  *int
	}{
		{"term-exited", runner.JobExited, intPtr(0)},
		{"term-failed", runner.JobFailed, nil},
		{"term-cancelled", runner.JobCancelled, nil},
		{"term-lost", runner.JobLost, nil},
	}
	for _, tc := range terminals {
		if err := j.Append(ctx, runner.JournalRecord{
			JobID: tc.jobID, OperationID: "op-" + tc.jobID, FenceToken: 3, ExitCode: tc.exit, State: tc.state,
		}); err != nil {
			t.Fatalf("append terminal %s: %v", tc.jobID, err)
		}
		for _, fence := range []uint64{2, 3, 4} {
			err := j.Append(ctx, runner.JournalRecord{
				JobID: tc.jobID, OperationID: "op-" + tc.jobID, FenceToken: fence, State: runner.JobRunning,
			})
			if !errors.Is(err, runner.ErrJobFinished) {
				t.Errorf("%s write after terminal (fence=%d) = %v, want ErrJobFinished", tc.jobID, fence, err)
			}
		}
	}
}

func TestReconcileRejectsPIDReuseAndConfirmsExactIdentity(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "reconcile.jsonl")

	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = j.Close() }()

	records := []runner.JournalRecord{
		{JobID: "alive-match", OperationID: "op-1", FenceToken: 1, PID: 1001, ProcessStartTime: 555000, State: runner.JobRunning},
		{JobID: "pid-reused", OperationID: "op-2", FenceToken: 1, PID: 2002, ProcessStartTime: 111000, State: runner.JobRunning},
		{JobID: "dead-proc", OperationID: "op-3", FenceToken: 1, PID: 3003, ProcessStartTime: 222000, State: runner.JobRunning},
		{JobID: "starting-no-pid", OperationID: "op-4", FenceToken: 1, State: runner.JobStarting},
		{JobID: "zero-starttime", OperationID: "op-5", FenceToken: 1, PID: 4004, ProcessStartTime: 0, State: runner.JobRunning},
		{JobID: "already-done", OperationID: "op-6", FenceToken: 1, ExitCode: intPtr(0), State: runner.JobExited},
	}
	for _, r := range records {
		if err := j.Append(ctx, r); err != nil {
			t.Fatalf("Append %s: %v", r.JobID, err)
		}
	}

	fakeOS := ProcessInspectorFunc(func(_ context.Context, pid int) (runner.ProcessIdentity, bool, error) {
		switch pid {
		case 1001:
			// Exact same PID + StartTime -> still running!
			return runner.ProcessIdentity{PID: 1001, StartTime: 555000}, true, nil
		case 2002:
			// PID was reused by a DIFFERENT process instance (different StartTime)!
			return runner.ProcessIdentity{PID: 2002, StartTime: 999999}, true, nil
		case 4004:
			// Alive in OS, but journal had unknown StartTime=0 -> must never match!
			return runner.ProcessIdentity{PID: 4004, StartTime: 777777}, true, nil
		default:
			return runner.ProcessIdentity{}, false, nil
		}
	})

	rep, err := j.Reconcile(ctx, fakeOS)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(rep.Running) != 1 || rep.Running[0].JobID != "alive-match" {
		t.Fatalf("Running = %+v, want [alive-match]", rep.Running)
	}
	if len(rep.PIDReused) != 1 || rep.PIDReused[0].JobID != "pid-reused" {
		t.Fatalf("PIDReused = %+v, want [pid-reused]", rep.PIDReused)
	}
	if len(rep.Lost) != 4 {
		t.Fatalf("Lost count = %d (%+v), want 4", len(rep.Lost), rep.Lost)
	}

	// Verify PID-reused job was durably transitioned to JobLost and will NOT be claimed.
	gotReused, err := j.Get(ctx, "pid-reused")
	if err != nil || gotReused.State != runner.JobLost {
		t.Fatalf("pid-reused after reconcile = (%+v, %v), want JobLost", gotReused, err)
	}
	// Reopen from disk to prove JobLost transitions were fsynced.
	_ = j.Close()
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	unfinished, err := reopened.ListUnfinished(ctx)
	if err != nil {
		t.Fatalf("ListUnfinished after reopen: %v", err)
	}
	if len(unfinished) != 1 || unfinished[0].JobID != "alive-match" {
		t.Fatalf("unfinished after reconcile reopen = %+v, want [alive-match]", unfinished)
	}
}

func TestOSProcessInspectorCurrentProcess(t *testing.T) {
	ctx := context.Background()
	id, err := CurrentProcessIdentity()
	if err != nil {
		t.Fatalf("CurrentProcessIdentity: %v", err)
	}
	if id.PID != os.Getpid() || id.StartTime == 0 {
		t.Fatalf("unexpected current process identity: %+v (pid=%d)", id, os.Getpid())
	}

	// Same PID with matching StartTime matches; same PID with different StartTime MUST NOT match.
	mem := NewMemoryJournal()
	if err := mem.Append(ctx, runner.JournalRecord{
		JobID: "self-real", OperationID: "op-self", FenceToken: 1,
		PID: id.PID, ProcessStartTime: id.StartTime, State: runner.JobRunning,
	}); err != nil {
		t.Fatalf("append self-real: %v", err)
	}
	if err := mem.Append(ctx, runner.JournalRecord{
		JobID: "self-reused", OperationID: "op-reused", FenceToken: 1,
		PID: id.PID, ProcessStartTime: id.StartTime + 1, State: runner.JobRunning,
	}); err != nil {
		t.Fatalf("append self-reused: %v", err)
	}

	rep, err := mem.Reconcile(ctx, OSProcessInspector())
	if err != nil {
		t.Fatalf("Reconcile live OS: %v", err)
	}
	if len(rep.Running) != 1 || rep.Running[0].JobID != "self-real" {
		t.Fatalf("live OS Running = %+v, want [self-real]", rep.Running)
	}
	if len(rep.PIDReused) != 1 || rep.PIDReused[0].JobID != "self-reused" {
		t.Fatalf("live OS PIDReused = %+v, want [self-reused]", rep.PIDReused)
	}
}

func TestParseProcStat(t *testing.T) {
	// Field 2 comm with spaces and nested parens; field 3 = 'S', field 22 = 123456.
	sample := []byte("4242 (my (weird) proc) S 1 4242 4242 0 -1 4194304 10 0 0 0 1 2 0 0 20 0 4 0 123456 99999 100\n")
	st, start, ok := parseProcStat(sample)
	if !ok || st != 'S' || start != 123456 {
		t.Fatalf("parseProcStat(valid) = (%q, %d, %v), want ('S', 123456, true)", st, start, ok)
	}

	zombie := []byte("4242 (zproc) Z 1 4242 4242 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 998877 0 0\n")
	st, start, ok = parseProcStat(zombie)
	if !ok || st != 'Z' || start != 998877 {
		t.Fatalf("parseProcStat(zombie) = (%q, %d, %v)", st, start, ok)
	}

	if _, _, ok := parseProcStat([]byte("malformed line")); ok {
		t.Fatal("expected malformed /proc/stat to fail")
	}
}

func TestParseDarwinKinfoProc(t *testing.T) {
	// Live runnable process (SRUN=2) with microsecond-precision P_starttime.
	id1, alive := parseDarwinKinfoProc(3627, 3627, 2, 1_797_044_194, 532_627)
	wantStart1 := uint64(1_797_044_194)*1_000_000_000 + uint64(532_627)*1_000
	if !alive || id1.PID != 3627 || id1.StartTime != wantStart1 {
		t.Fatalf("parseDarwinKinfoProc(live) = (%+v, %v), want ({PID:3627 StartTime:%d}, true)", id1, alive, wantStart1)
	}

	// Same PID reused 1 microsecond later MUST produce a distinct StartTime.
	id2, alive := parseDarwinKinfoProc(3627, 3627, 3, 1_797_044_194, 532_628)
	if !alive || id1.Same(id2) {
		t.Fatalf("reused Darwin PID matched earlier identity: id1=%+v id2=%+v alive=%v", id1, id2, alive)
	}

	// Zombie process (SZOMB=5) must be treated as exited (not alive).
	if zid, zalive := parseDarwinKinfoProc(3627, 3627, darwinProcStatZombie, 1_797_044_194, 532_627); zalive || zid.PID != 0 {
		t.Fatalf("parseDarwinKinfoProc(zombie) = (%+v, %v), want ({}, false)", zid, zalive)
	}

	// Mismatched or invalid PIDs must be reported as not alive.
	if mid, malive := parseDarwinKinfoProc(3627, 9999, 2, 1_797_044_194, 1); malive || mid.PID != 0 {
		t.Fatalf("parseDarwinKinfoProc(mismatch pid) = (%+v, %v), want ({}, false)", mid, malive)
	}
	if badID, badAlive := parseDarwinKinfoProc(0, 0, 2, 1_797_044_194, 1); badAlive || badID.PID != 0 {
		t.Fatalf("parseDarwinKinfoProc(pid=0) = (%+v, %v), want ({}, false)", badID, badAlive)
	}

	// Zero or invalid P_starttime leaves StartTime=0 so ProcessIdentity.Same never matches.
	for _, tc := range []struct {
		name string
		sec  int64
		usec int32
	}{
		{"zero", 0, 0},
		{"neg-sec", -1, 100},
		{"neg-usec", 100, -1},
		{"usec-too-large", 100, 1_000_000},
		{"overflow", 19_000_000_000, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, ok := parseDarwinKinfoProc(42, 42, 2, tc.sec, tc.usec)
			if !ok || id.PID != 42 || id.StartTime != 0 {
				t.Fatalf("parseDarwinKinfoProc(%s) = (%+v, %v), want ({PID:42 StartTime:0}, true)", tc.name, id, ok)
			}
		})
	}
}

package feeds

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
)

func TestHelperFeedWorkerProcess(t *testing.T) {
	mode := os.Getenv("NEOWARP_TEST_FEED_HELPER")
	if mode == "" {
		return
	}
	if mode == "pull" {
		fmt.Println(`{"status":"live","metrics":{"loss":0.25,"step":4}}`)
		os.Exit(0)
	}
	if mode == "pull_session" {
		fmt.Printf("{\"status\":\"live\",\"metrics\":{\"session\":%q}}\n", os.Getenv("NEOWARP_SESSION_ID"))
		os.Exit(0)
	}
	if mode == "crash_after_first_poll" {
		marker := os.Getenv("NEOWARP_TEST_CRASH_MARKER")
		shouldCrash := false
		if marker != "" {
			if _, err := os.Stat(marker); os.IsNotExist(err) {
				_ = os.WriteFile(marker, []byte("1"), 0o644)
				shouldCrash = true
			}
		}
		sc := bufio.NewScanner(os.Stdin)
		w := bufio.NewWriter(os.Stdout)
		_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\"method\":\"feed.ready\",\"params\":{\"protocol\":1}}\n")
		_, _ = fmt.Fprintf(
			w,
			"{\"jsonrpc\":\"2.0\",\"method\":\"feed.push\",\"params\":{\"seq\":1,\"status\":\"live\",\"metrics\":{\"loss\":0.5,\"tag\":%q}}}\n",
			os.Getenv("NEOWARP_TEST_FEED_TAG"),
		)
		_ = w.Flush()
		seq := 1
		for sc.Scan() {
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				continue
			}
			switch req.Method {
			case "feed.poll":
				if shouldCrash {
					os.Exit(7)
				}
				seq++
				_, _ = fmt.Fprintf(
					w,
					"{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"loss\":0.2}}}\n",
					req.ID, seq,
				)
				_ = w.Flush()
			case "feed.shutdown":
				_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"ok\":true}}\n", req.ID)
				_ = w.Flush()
				os.Exit(0)
			}
		}
		os.Exit(0)
	}
	tag := os.Getenv("NEOWARP_TEST_FEED_TAG")
	sc := bufio.NewScanner(os.Stdin)
	w := bufio.NewWriter(os.Stdout)
	_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\"method\":\"feed.ready\",\"params\":{\"protocol\":1}}\n")
	_, _ = fmt.Fprintf(
		w,
		"{\"jsonrpc\":\"2.0\",\"method\":\"feed.push\",\"params\":{\"seq\":1,\"status\":\"live\",\"metrics\":{\"loss\":0.5,\"tag\":%q}}}\n",
		tag,
	)
	_ = w.Flush()

	seq := 1
	for sc.Scan() {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "feed.poll":
			if mode == "poll_fail" {
				_, _ = fmt.Fprintf(
					w,
					"{\"jsonrpc\":\"2.0\",\"id\":%d,\"error\":{\"code\":-32000,\"message\":\"poll failed\"}}\n",
					req.ID,
				)
				_ = w.Flush()
				continue
			}
			seq++
			_, _ = fmt.Fprintf(
				w,
				"{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"loss\":0.2,\"tag\":%q}}}\n",
				req.ID, seq, tag,
			)
			_ = w.Flush()
		case "feed.shutdown":
			_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"ok\":true}}\n", req.ID)
			_ = w.Flush()
			os.Exit(0)
		}
	}
	os.Exit(0)
}

func TestBundleStoreSnapshotDedupRewriteAndGC(t *testing.T) {
	root := t.TempDir()
	srcDir := filepath.Join(root, "sess-a")
	_ = os.MkdirAll(filepath.Join(srcDir, "__pycache__"), 0o755)
	_ = os.WriteFile(filepath.Join(srcDir, "helper.py"), []byte("V=1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "monitor.py"), []byte("import helper\n"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "__pycache__", "skip.pyc"), []byte("x"), 0o644)

	store := NewBundleStore(filepath.Join(root, "data"))
	h1, b1, r1, err := store.SnapshotPath(srcDir)
	if err != nil || r1 || h1 == "" {
		t.Fatalf("first snapshot = (%q, %q, %v, %v)", h1, b1, r1, err)
	}
	h2, b2, r2, err := store.SnapshotPath(srcDir)
	if err != nil || !r2 || h1 != h2 || b1 != b2 {
		t.Fatalf("dedup snapshot = (%q, %q, %v, %v)", h2, b2, r2, err)
	}
	if _, err := os.Stat(filepath.Join(b1, "__pycache__")); !os.IsNotExist(err) {
		t.Fatal("__pycache__ must be excluded from bundle")
	}

	_ = os.RemoveAll(srcDir)
	if _, err := os.Stat(filepath.Join(b1, "helper.py")); err != nil {
		t.Fatalf("bundle helper.py missing after source deletion: %v", err)
	}
	cmd := RewriteCommandForBundle([]string{"python3", filepath.Join(srcDir, "monitor.py")}, srcDir, b1, false)
	if cmd[1] != filepath.Join(b1, "monitor.py") {
		t.Fatalf("RewriteCommandForBundle = %+v", cmd)
	}
	rewritten := RewriteOpenUIFeedID(`m = Query("feed.read", {id: "s:a:mon"}, {}, 2)`, "s:a:mon", "b:board-1:mon")
	if !strings.Contains(rewritten, `id: "b:board-1:mon"`) {
		t.Fatalf("RewriteOpenUIFeedID = %s", rewritten)
	}

	n, err := store.GC(map[string]struct{}{})
	if err != nil || n != 1 {
		t.Fatalf("GC = (%d, %v), want (1, nil)", n, err)
	}
}

func TestSupervisorRPCWorkerConsumerIsolationAndPull(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sup := NewSupervisor(SupervisorOptions{
		DataDir:     t.TempDir(),
		CanvasGrace: 50 * time.Millisecond,
		BoardGrace:  50 * time.Millisecond,
	})
	defer sup.Close()

	evCh := make(chan Event, 16)
	unsub := sup.Subscribe(func(ev Event) {
		select {
		case evCh <- ev:
		default:
		}
	})
	defer unsub()

	specA := bothome.FeedSpec{
		ID:             bothome.ScopedSessionKey("sess-a", "mon"),
		Slug:           "mon",
		OwnerSessionID: "sess-a",
		Mode:           bothome.FeedModeRPC,
		Command:        []string{exe, "-test.run=^TestHelperFeedWorkerProcess$"},
		IntervalMS:     5000,
		EnvVars:        map[string]string{"NEOWARP_TEST_FEED_HELPER": "rpc", "NEOWARP_TEST_FEED_TAG": "A"},
	}
	if _, err := sup.Register("bot-1", ScopeCanvas, "c1", specA); err != nil {
		t.Fatalf("Register A: %v", err)
	}
	ctx := context.Background()
	if _, err := sup.AcquireLease(ctx, "desktop", LeaseOwner, "sess-a", specA.ID); err != nil {
		t.Fatalf("AcquireLease owner A: %v", err)
	}
	if _, err := sup.AcquireLease(ctx, "desktop", LeaseConsumer, "sess-b", specA.ID); err != nil {
		t.Fatalf("AcquireLease consumer B: %v", err)
	}
	if sup.ActiveWorkerCount() != 1 {
		t.Fatalf("expected 1 shared worker, got %d", sup.ActiveWorkerCount())
	}

	deadline := time.After(3 * time.Second)
	gotSnap := false
	for !gotSnap {
		select {
		case ev := <-evCh:
			if ev.Type == "snapshot" && ev.FeedID == specA.ID && ev.Snapshot != nil && ev.Snapshot.Seq >= 1 {
				gotSnap = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for RPC feed snapshot")
		}
	}

	if err := sup.StopFeed(specA.ID, "sess-c"); !errors.Is(err, ErrFeedAccessDenied) {
		t.Fatalf("unrelated session StopFeed expected ErrFeedAccessDenied, got %v", err)
	}
	if err := sup.StopFeed(specA.ID, "sess-b"); err != nil {
		t.Fatalf("consumer sess-b StopFeed should release only its own lease, got %v", err)
	}
	if sup.ActiveWorkerCount() != 1 {
		t.Fatalf("owner worker must stay alive after consumer detach, active=%d", sup.ActiveWorkerCount())
	}

	sup.ReleaseSession("sess-a")
	if sup.ActiveWorkerCount() != 0 {
		t.Fatalf("expected 0 active workers after owner session release, got %d", sup.ActiveWorkerCount())
	}

	pullSpec := bothome.FeedSpec{
		ID:             bothome.ScopedSessionKey("sess-a", "oneshot"),
		Slug:           "oneshot",
		OwnerSessionID: "sess-a",
		Mode:           bothome.FeedModePull,
		Command:        []string{exe, "-test.run=^TestHelperFeedWorkerProcess$"},
		EnvVars:        map[string]string{"NEOWARP_TEST_FEED_HELPER": "pull"},
	}
	if _, err := sup.Register("bot-1", ScopeCanvas, "c2", pullSpec); err != nil {
		t.Fatalf("Register pull: %v", err)
	}
	snap, err := sup.Read(ctx, pullSpec.ID, nil)
	if err != nil || snap.Metrics["loss"] != 0.25 {
		t.Fatalf("pull Read = (%+v, %v)", snap, err)
	}
}

func TestSupervisorConcurrentLeasesAndCoW(t *testing.T) {
	sup := NewSupervisor(SupervisorOptions{
		DataDir:          t.TempDir(),
		MaxActiveWorkers: 4,
		CanvasGrace:      20 * time.Millisecond,
		BoardGrace:       40 * time.Millisecond,
		IsWSLDistroAlive: func(_ context.Context, _ string) bool { return false },
	})
	defer sup.Close()

	spec := bothome.FeedSpec{
		ID:             bothome.ScopedSessionKey("sess-a", "wslmon"),
		Slug:           "wslmon",
		OwnerSessionID: "sess-a",
		Mode:           bothome.FeedModeRPC,
		EnvID:          "wsl:StoppedDistro",
		Command:        []string{"python3", "mon.py"},
	}
	if _, err := sup.Register("bot-1", ScopeCanvas, "c1", spec); err != nil {
		t.Fatalf("Register: %v", err)
	}
	done := make(chan struct{}, 8)
	for i := range 8 {
		go func(idx int) {
			defer func() { done <- struct{}{} }()
			owner := fmt.Sprintf("sess-%d", idx)
			for range 20 {
				_, _ = sup.AcquireLease(context.Background(), "desktop", LeaseConsumer, owner, spec.ID)
				_ = sup.List("bot-1", owner, true)
				sup.ReleaseLease("desktop", LeaseConsumer, owner, spec.ID, true)
			}
		}(i)
	}
	for range 8 {
		<-done
	}
	sup.ReleaseClient("desktop", true)
	if sup.ActiveWorkerCount() != 0 {
		t.Fatalf("expected 0 active workers after release, got %d", sup.ActiveWorkerCount())
	}
}

func TestSupervisorStatsAndMultiClientLeaseRefCount(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sup := NewSupervisor(SupervisorOptions{
		DataDir:     t.TempDir(),
		CanvasGrace: 120 * time.Millisecond,
		BoardGrace:  120 * time.Millisecond,
	})
	defer sup.Close()

	evCh := make(chan Event, 16)
	unsub := sup.Subscribe(func(ev Event) {
		select {
		case evCh <- ev:
		default:
		}
	})
	defer unsub()

	spec := bothome.FeedSpec{
		ID:         bothome.ScopedBoardKey("board-hot", "metrics"),
		Slug:       "metrics",
		Mode:       bothome.FeedModeRPC,
		Command:    []string{exe, "-test.run=^TestHelperFeedWorkerProcess$"},
		IntervalMS: 5000,
		EnvVars:    map[string]string{"NEOWARP_TEST_FEED_HELPER": "rpc", "NEOWARP_TEST_FEED_TAG": "hot"},
	}
	if _, err := sup.Register("bot-1", ScopeBoard, "board-hot", spec); err != nil {
		t.Fatalf("Register: %v", err)
	}
	ctx := context.Background()

	st1, err := sup.AcquireLease(ctx, "desktop-1-aaaa", LeaseOwner, "board-hot", spec.ID)
	if err != nil {
		t.Fatalf("AcquireLease v1: %v", err)
	}
	w, l := sup.Stats()
	if w != 1 || l != 1 {
		t.Fatalf("Stats after v1 acquire = (%d, %d), want (1, 1)", w, l)
	}

	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-evCh:
			if ev.Type == "snapshot" && ev.FeedID == spec.ID && ev.Snapshot != nil && ev.Snapshot.Seq >= 1 {
				goto ready
			}
		case <-deadline:
			t.Fatal("timed out waiting for initial RPC feed snapshot")
		}
	}
ready:
	stRunning, err := sup.Status(spec.ID)
	if err != nil || stRunning.PID == 0 {
		t.Fatalf("Status after ready = (%+v, %v), want non-zero PID", stRunning, err)
	}
	origPID := stRunning.PID
	_ = st1

	if _, err := sup.AcquireLease(ctx, "desktop-2-bbbb", LeaseOwner, "board-hot", spec.ID); err != nil {
		t.Fatalf("AcquireLease v2: %v", err)
	}
	w, l = sup.Stats()
	if w != 1 || l != 2 {
		t.Fatalf("Stats after v2 acquire = (%d, %d), want (1, 2)", w, l)
	}

	sup.ReleaseClient("desktop-1-aaaa", false)
	w, l = sup.Stats()
	if w != 1 || l != 1 {
		t.Fatalf("Stats after v1 release = (%d, %d), want (1, 1)", w, l)
	}
	stAfterV1, err := sup.Status(spec.ID)
	if err != nil || stAfterV1.State != StateRunning || stAfterV1.PID != origPID {
		t.Fatalf("worker must stay running with same PID after v1 release: got %+v (origPID=%d, err=%v)",
			stAfterV1, origPID, err)
	}
	snap, err := sup.Read(ctx, spec.ID, nil)
	if err != nil || snap.Seq == 0 || snap.Metrics["tag"] != "hot" {
		t.Fatalf("v2 Frame-1 cached Read failed: snap=%+v err=%v", snap, err)
	}

	sup.ReleaseClient("desktop-2-bbbb", false)
	w, l = sup.Stats()
	if w != 1 || l != 0 {
		t.Fatalf("Stats during grace window = (%d, %d), want (1, 0)", w, l)
	}
	stGrace, err := sup.Status(spec.ID)
	if err != nil || stGrace.State != StateIdleGrace {
		t.Fatalf("expected idle_grace after last non-immediate release, got %+v err=%v", stGrace, err)
	}

	stopDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(stopDeadline) {
		w, l = sup.Stats()
		if w == 0 && l == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if w != 0 || l != 0 {
		t.Fatalf("Stats after grace expiry = (%d, %d), want (0, 0)", w, l)
	}
}

func TestSupervisorIdleGraceRecoveryRefreshAndGraceStopBroadcast(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sup := NewSupervisor(SupervisorOptions{
		DataDir:     t.TempDir(),
		CanvasGrace: 180 * time.Millisecond,
		BoardGrace:  180 * time.Millisecond,
	})
	defer sup.Close()

	evCh := make(chan Event, 32)
	unsub := sup.Subscribe(func(ev Event) {
		select {
		case evCh <- ev:
		default:
		}
	})
	defer unsub()

	spec := bothome.FeedSpec{
		ID:         bothome.ScopedBoardKey("board-rec", "mon"),
		Slug:       "mon",
		Mode:       bothome.FeedModeRPC,
		Command:    []string{exe, "-test.run=^TestHelperFeedWorkerProcess$"},
		IntervalMS: 5000,
		EnvVars:    map[string]string{"NEOWARP_TEST_FEED_HELPER": "rpc", "NEOWARP_TEST_FEED_TAG": "rec"},
	}
	if _, err := sup.Register("bot-1", ScopeBoard, "board-rec", spec); err != nil {
		t.Fatalf("Register: %v", err)
	}
	ctx := context.Background()
	if _, err := sup.AcquireLease(ctx, "desktop-1", LeaseOwner, "board-rec", spec.ID); err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}

	waitForEvent := func(wantType, wantState string) Event {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case ev := <-evCh:
				if ev.FeedID == spec.ID && (wantType == "" || ev.Type == wantType) &&
					(wantState == "" || ev.State == wantState) {
					return ev
				}
			case <-deadline:
				t.Fatalf("timed out waiting for event type=%q state=%q", wantType, wantState)
			}
		}
	}
	waitForEvent("snapshot", StateRunning)

	sup.ReleaseLease("desktop-1", LeaseOwner, "board-rec", spec.ID, false)
	waitForEvent("state", StateIdleGrace)
	sup.onWorkerFrame(ComputeSpecHash(spec), workerFrame{Seq: 99, Metrics: map[string]any{"loss": 0.1}})
	if st, err := sup.Status(spec.ID); err != nil || st.State != StateIdleGrace {
		t.Fatalf("frame during idle_grace must keep idle_grace, got %+v err=%v", st, err)
	}

	stReacq, err := sup.AcquireLease(ctx, "desktop-1", LeaseOwner, "board-rec", spec.ID)
	if err != nil || stReacq.State != StateRunning {
		t.Fatalf("AcquireLease from idle_grace = (%+v, %v), want running", stReacq, err)
	}
	waitForEvent("state", StateRunning)

	cached, err := sup.Read(ctx, spec.ID, nil)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	refreshed, err := sup.Refresh(ctx, spec.ID, nil)
	if err != nil || refreshed.Seq <= cached.Seq {
		t.Fatalf("Refresh did not advance seq: cached=%d refreshed=%+v err=%v", cached.Seq, refreshed, err)
	}

	sup.ReleaseLease("desktop-1", LeaseOwner, "board-rec", spec.ID, false)
	waitForEvent("state", StateIdleGrace)
	waitForEvent("state", StateStopped)
	if st, err := sup.Status(spec.ID); err != nil || st.State != StateStopped {
		t.Fatalf("Status after grace expiry = (%+v, %v), want stopped", st, err)
	}
}

func TestSupervisorConsecutivePollErrorsSurfaceErrorState(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sup := NewSupervisor(SupervisorOptions{
		DataDir:     t.TempDir(),
		CanvasGrace: 50 * time.Millisecond,
		BoardGrace:  50 * time.Millisecond,
	})
	defer sup.Close()

	evCh := make(chan Event, 32)
	unsub := sup.Subscribe(func(ev Event) {
		select {
		case evCh <- ev:
		default:
		}
	})
	defer unsub()

	spec := bothome.FeedSpec{
		ID:         bothome.ScopedBoardKey("board-err", "broken"),
		Slug:       "broken",
		Mode:       bothome.FeedModeRPC,
		Command:    []string{exe, "-test.run=^TestHelperFeedWorkerProcess$"},
		IntervalMS: 250,
		EnvVars:    map[string]string{"NEOWARP_TEST_FEED_HELPER": "poll_fail"},
	}
	if _, err := sup.Register("bot-1", ScopeBoard, "board-err", spec); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := sup.AcquireLease(context.Background(), "desktop-1", LeaseOwner, "board-err", spec.ID); err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}

	deadline := time.After(4 * time.Second)
	for {
		select {
		case ev := <-evCh:
			if ev.FeedID == spec.ID && ev.State == StateError && strings.Contains(ev.Error, "poll failed") {
				if st, err := sup.Status(spec.ID); err != nil || st.State != StateError {
					t.Fatalf("Status = (%+v, %v), want error", st, err)
				}
				return
			}
		case <-deadline:
			st, _ := sup.Status(spec.ID)
			t.Fatalf("timed out waiting for error state after repeated poll failures (status=%+v)", st)
		}
	}
}

func TestReadBoundedLineReportsOversizedFrameAndContinues(t *testing.T) {
	in := strings.Repeat("a", 64) + "\n{\"ok\":true}\n"
	br := bufio.NewReaderSize(strings.NewReader(in), 16)
	line1, err1 := readBoundedLine(br, 32)
	if !errors.Is(err1, ErrFrameTooLarge) || len(line1) != 0 {
		t.Fatalf("line1 = (%q, %v), want (empty, ErrFrameTooLarge)", string(line1), err1)
	}
	line2, err2 := readBoundedLine(br, 32)
	if err2 != nil || string(line2) != `{"ok":true}` {
		t.Fatalf("line2 = (%q, %v), want ({ok:true}, nil)", string(line2), err2)
	}
}

func TestSupervisorAutoRestartsHealthyRPCWorkerAfterUnexpectedExit(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "crashed_once")
	sup := NewSupervisor(SupervisorOptions{
		DataDir:          t.TempDir(),
		CanvasGrace:      50 * time.Millisecond,
		BoardGrace:       50 * time.Millisecond,
		AutoRestartDelay: 80 * time.Millisecond,
	})
	defer sup.Close()

	evCh := make(chan Event, 64)
	unsub := sup.Subscribe(func(ev Event) {
		select {
		case evCh <- ev:
		default:
		}
	})
	defer unsub()

	spec := bothome.FeedSpec{
		ID:         bothome.ScopedBoardKey("board-recover", "live"),
		Slug:       "live",
		Mode:       bothome.FeedModeRPC,
		Command:    []string{exe, "-test.run=^TestHelperFeedWorkerProcess$"},
		IntervalMS: 120,
		EnvVars: map[string]string{
			"NEOWARP_TEST_FEED_HELPER":  "crash_after_first_poll",
			"NEOWARP_TEST_CRASH_MARKER": marker,
		},
	}
	if _, err := sup.Register("bot-1", ScopeBoard, "board-recover", spec); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := sup.AcquireLease(context.Background(), "desktop-1", LeaseOwner, "board-recover", spec.ID); err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}

	sawErrorWithExitCode := false
	recoveredRunning := false
	deadline := time.After(5 * time.Second)
	for !recoveredRunning {
		select {
		case ev := <-evCh:
			if ev.FeedID != spec.ID {
				continue
			}
			if ev.State == StateError {
				if !strings.Contains(ev.Error, "exit status 7") {
					t.Fatalf("unexpected crash error = %q, want exit status 7", ev.Error)
				}
				sawErrorWithExitCode = true
			}
			if sawErrorWithExitCode && ev.State == StateRunning {
				snap, err := sup.Read(context.Background(), spec.ID, nil)
				if err == nil && snap.Status == StateRunning && snap.Seq >= 2 {
					recoveredRunning = true
				}
			}
		case <-deadline:
			st, _ := sup.Status(spec.ID)
			t.Fatalf("timed out waiting for auto-restart recovery (sawErr=%v status=%+v)", sawErrorWithExitCode, st)
		}
	}
}

func TestSupervisorBoardFeedOwnershipTransferMigratesWorkerEnv(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sup := NewSupervisor(SupervisorOptions{
		DataDir:     t.TempDir(),
		CanvasGrace: 50 * time.Millisecond,
		BoardGrace:  50 * time.Millisecond,
	})
	defer sup.Close()

	specA := bothome.FeedSpec{
		ID:             bothome.ScopedBoardKey("board-own", "mon"),
		Slug:           "mon",
		OwnerSessionID: "sess-a",
		Mode:           bothome.FeedModePull,
		Command:        []string{exe, "-test.run=^TestHelperFeedWorkerProcess$"},
		IntervalMS:     5000,
		EnvVars:        map[string]string{"NEOWARP_TEST_FEED_HELPER": "pull_session"},
	}
	specB := specA
	specB.OwnerSessionID = "sess-b"
	if ComputeSpecHash(specA) == ComputeSpecHash(specB) {
		t.Fatalf("ComputeSpecHash must distinguish OwnerSessionID for worker env isolation")
	}
	if _, err := sup.Register("bot-1", ScopeBoard, "board-own", specA); err != nil {
		t.Fatalf("Register A: %v", err)
	}
	ctx := context.Background()
	snapA, err := sup.Refresh(ctx, specA.ID, nil)
	if err != nil || snapA.Metrics["session"] != "sess-a" {
		t.Fatalf("Refresh under sess-a = (%+v, %v)", snapA, err)
	}
	if _, err := sup.AcquireLease(ctx, "desktop", LeaseOwner, "board-own", specA.ID); err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}
	if _, err := sup.Register("bot-1", ScopeBoard, "board-own", specB); err != nil {
		t.Fatalf("Register B: %v", err)
	}
	gotSpec, _, ok := sup.Lookup(specA.ID)
	if !ok || gotSpec.OwnerSessionID != "sess-b" {
		t.Fatalf("Lookup after ownership transfer = (%+v, %v)", gotSpec, ok)
	}
	snapB, err := sup.Refresh(ctx, specA.ID, nil)
	if err != nil || snapB.Metrics["session"] != "sess-b" {
		t.Fatalf("Refresh after transfer to sess-b = (%+v, %v)", snapB, err)
	}
	if err := sup.StopFeed(specA.ID, "sess-a"); !errors.Is(err, ErrFeedAccessDenied) {
		t.Fatalf("previous owner sess-a StopFeed expected ErrFeedAccessDenied, got %v", err)
	}
	if err := sup.StopFeed(specA.ID, "sess-b"); err != nil {
		t.Fatalf("new owner sess-b StopFeed failed: %v", err)
	}
}

func TestSupervisorPullWorkerPausesDuringIdleGraceAndWakesOnReacquire(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sup := NewSupervisor(SupervisorOptions{
		DataDir:     t.TempDir(),
		CanvasGrace: 2 * time.Second,
		BoardGrace:  2 * time.Second,
	})
	defer sup.Close()

	var snaps atomic.Int32
	unsub := sup.Subscribe(func(ev Event) {
		if ev.Type == "snapshot" {
			snaps.Add(1)
		}
	})
	defer unsub()

	spec := bothome.FeedSpec{
		ID:         bothome.ScopedBoardKey("board-idle-pause", "mon"),
		Slug:       "mon",
		Mode:       bothome.FeedModePull,
		Command:    []string{exe, "-test.run=^TestHelperFeedWorkerProcess$"},
		IntervalMS: 40,
		EnvVars:    map[string]string{"NEOWARP_TEST_FEED_HELPER": "pull_session"},
	}
	if _, err := sup.Register("bot-1", ScopeBoard, "board-idle-pause", spec); err != nil {
		t.Fatalf("Register: %v", err)
	}
	ctx := context.Background()
	if _, err := sup.AcquireLease(ctx, "desktop-1", LeaseOwner, "board-idle-pause", spec.ID); err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && snaps.Load() == 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if snaps.Load() == 0 {
		t.Fatal("timed out waiting for initial pull snapshot")
	}

	sup.ReleaseLease("desktop-1", LeaseOwner, "board-idle-pause", spec.ID, false)
	time.Sleep(80 * time.Millisecond)
	countAtGrace := snaps.Load()
	time.Sleep(180 * time.Millisecond)
	if got := snaps.Load(); got != countAtGrace {
		t.Fatalf("pull worker kept polling during idle_grace: before=%d after=%d", countAtGrace, got)
	}

	if _, err := sup.AcquireLease(ctx, "desktop-1", LeaseOwner, "board-idle-pause", spec.ID); err != nil {
		t.Fatalf("re-acquire lease: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && snaps.Load() <= countAtGrace {
		time.Sleep(15 * time.Millisecond)
	}
	if snaps.Load() <= countAtGrace {
		t.Fatalf("pull worker did not resume after re-acquiring lease (snaps=%d)", snaps.Load())
	}
}

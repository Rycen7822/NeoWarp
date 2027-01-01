package checkpoints

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
)

func openCheckpointTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "ckpt.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA synchronous=OFF;", "PRAGMA foreign_keys=ON;"} {
		if _, err := db.Exec(p); err != nil {
			t.Fatalf("exec %q: %v", p, err)
		}
	}
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}
	return db
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	procutil.HideWindow(cmd)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-b", "main")
	runTestGit(t, dir, "config", "user.name", "Tester")
	runTestGit(t, dir, "config", "user.email", "tester@example.com")
	runTestGit(t, dir, "config", "core.autocrlf", "false")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "add", "tracked.txt")
	runTestGit(t, dir, "commit", "-m", "initial")
	return dir
}

func TestPrivateIndexCapturePreservesRealIndexAndHandlesAutocrlf(t *testing.T) {
	ctx := context.Background()
	repo := initTestRepo(t)

	cleanRef := TurnCheckpointRef("s-1", "item-clean")
	cleanRes, err := CaptureGitCheckpoint(ctx, GitTarget{CWD: repo}, cleanRef, CaptureOptions{})
	if err != nil {
		t.Fatalf("clean capture: %v", err)
	}
	if !cleanRes.CleanHead || cleanRes.CommitOID == "" {
		t.Fatalf("expected clean-HEAD fast path, got %+v", cleanRes)
	}

	if err := os.WriteFile(filepath.Join(repo, "staged.txt"), []byte("staged-only\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "add", "staged.txt")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("v2-dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("hello-untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	realIndexPath := filepath.Join(repo, ".git", "index")
	indexBefore, err := os.ReadFile(realIndexPath)
	if err != nil {
		t.Fatal(err)
	}

	dirtyRef := TurnCheckpointRef("s-1", "item-dirty")
	dirtyRes, err := CaptureGitCheckpoint(ctx, GitTarget{CWD: repo}, dirtyRef, CaptureOptions{})
	if err != nil {
		t.Fatalf("dirty capture: %v", err)
	}
	if dirtyRes.CleanHead {
		t.Fatal("dirty repo must not take clean-HEAD fast path")
	}

	indexAfter, err := os.ReadFile(realIndexPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(indexBefore, indexAfter) {
		t.Fatal("real .git/index was modified by private checkpoint capture")
	}

	showUntracked := runTestGit(t, repo, "show", dirtyRef+":untracked.txt")
	if showUntracked != "hello-untracked" {
		t.Fatalf("checkpoint untracked.txt = %q, want hello-untracked", showUntracked)
	}
	showTracked := runTestGit(t, repo, "show", dirtyRef+":tracked.txt")
	if showTracked != "v2-dirty" {
		t.Fatalf("checkpoint tracked.txt = %q, want v2-dirty", showTracked)
	}

	runTestGit(t, repo, "config", "core.autocrlf", "true")
	autocrlfRef := TurnCheckpointRef("s-1", "item-autocrlf")
	crlfRes, err := CaptureGitCheckpoint(ctx, GitTarget{CWD: repo}, autocrlfRef, CaptureOptions{})
	if err != nil {
		t.Fatalf("autocrlf capture: %v", err)
	}
	if crlfRes.CleanHead {
		t.Fatal("autocrlf active must skip clean-HEAD shortcut")
	}
	indexAfterCRLF, err := os.ReadFile(realIndexPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(indexBefore, indexAfterCRLF) {
		t.Fatal("real .git/index was modified under core.autocrlf=true")
	}
}

func TestRestoreSafetyBackupVerificationAndRollbackIncomplete(t *testing.T) {
	ctx := context.Background()
	repo := initTestRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "keep.txt"), []byte("keep-v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "add", "keep.txt")
	runTestGit(t, repo, "commit", "-m", "add keep")

	ref := TurnCheckpointRef("s-r", "item-1")
	if _, err := CaptureGitCheckpoint(ctx, GitTarget{CWD: repo}, ref, CaptureOptions{}); err != nil {
		t.Fatalf("capture: %v", err)
	}

	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("modified-after\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new-untracked.txt"), []byte("remove-me\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	backup, err := CreateRawBackup(filepath.Join(repo, ".git"), "op-verify")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backup.Cleanup() }()
	if err := backup.CapturePath(repo, "tracked.txt"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("concurrent-edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := backup.VerifyPreRestoreUnchanged(); !errors.Is(err, ErrConcurrentModification) {
		t.Fatalf("VerifyPreRestoreUnchanged err = %v, want ErrConcurrentModification", err)
	}

	backup2, err := CreateRawBackup(filepath.Join(repo, ".git"), "op-restore")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backup2.Cleanup() }()
	ok, err := RestoreGitCheckpoint(ctx, GitTarget{CWD: repo}, ref, RestoreOptions{Backup: backup2})
	if err != nil || !ok {
		t.Fatalf("RestoreGitCheckpoint ok=%v err=%v", ok, err)
	}
	gotTracked, err := os.ReadFile(filepath.Join(repo, "tracked.txt"))
	if err != nil || string(gotTracked) != "v1\n" {
		t.Fatalf("restored tracked.txt = %q err=%v, want v1\\n", string(gotTracked), err)
	}
	if _, err := os.Stat(filepath.Join(repo, "new-untracked.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected new-untracked.txt removed, err=%v", err)
	}
}

type timeoutStubRunner struct {
	calls int
}

func (r *timeoutStubRunner) Run(_ context.Context, req GitExecRequest) (GitExecResult, error) {
	r.calls++
	if len(req.Args) > 0 && req.Args[0] == "rev-parse" {
		return GitExecResult{Stdout: req.Dir + "/.git\n" + req.Dir + "/.git/index\n" + req.Dir + "\n"}, nil
	}
	return GitExecResult{}, context.DeadlineExceeded
}

func TestBudgetCapsCooldownAndDeferredRecoveryNeverTouchesDisk(t *testing.T) {
	ctx := context.Background()
	db := openCheckpointTestDB(t)
	now := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	jst, err := journal.NewStore(journal.StoreOptions{Writer: db, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	repo := initTestRepo(t)
	if err := jst.CreateSession(ctx, journal.Session{
		ID:           "s-rewind",
		WorkspaceDir: repo,
		ProviderKind: "codex",
	}, "ep-0"); err != nil {
		t.Fatal(err)
	}

	runner := &timeoutStubRunner{}
	timeoutSvc, err := NewService(ServiceOptions{
		DB:            db,
		Now:           clock,
		CaptureBudget: 50 * time.Millisecond,
		Cooldown:      5 * time.Minute,
		Runner:        runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := timeoutSvc.CaptureTurnBaseline(ctx, CaptureRequest{SessionID: "s-rewind", ItemID: "t1", CWD: repo}); err == nil {
		t.Fatal("expected first timeout error")
	}
	if _, err := timeoutSvc.CaptureTurnBaseline(ctx, CaptureRequest{SessionID: "s-rewind", ItemID: "t2", CWD: repo}); err == nil {
		t.Fatal("expected second timeout error")
	}
	callsBeforeCooldown := runner.calls
	rowSkipped, err := timeoutSvc.CaptureTurnBaseline(ctx, CaptureRequest{SessionID: "s-rewind", ItemID: "t3", CWD: repo})
	if err != nil || rowSkipped.Status != StatusError || runner.calls != callsBeforeCooldown {
		t.Fatalf("cooldown skip failed: row=%+v err=%v calls=%d/%d", rowSkipped, err, runner.calls, callsBeforeCooldown)
	}
	now = now.Add(6 * time.Minute)
	_, err = timeoutSvc.CaptureTurnBaseline(ctx, CaptureRequest{
		SessionID: "s-rewind", ItemID: "t4", CWD: repo,
	})
	if err == nil || runner.calls == callsBeforeCooldown {
		t.Fatalf("expected recovery probe after 5m cooldown, calls=%d/%d err=%v", runner.calls, callsBeforeCooldown, err)
	}

	svc, err := NewService(ServiceOptions{DB: db, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 35; i++ {
		now = now.Add(time.Second)
		if err := svc.SaveRow(ctx, CheckpointRow{
			SessionID:     "s-rewind",
			ItemID:        fmt.Sprintf("cap-%02d", i),
			CheckpointRef: TurnCheckpointRef("s-rewind", fmt.Sprintf("cap-%02d", i)),
			CWD:           repo,
			Status:        StatusReady,
			CapturedAt:    now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.PruneExcess(ctx, "s-rewind"); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.ListRows(ctx, "s-rewind")
	if err != nil {
		t.Fatal(err)
	}
	readyCount := 0
	for _, r := range rows {
		if r.Status == StatusReady {
			readyCount++
		}
	}
	if readyCount > MaxReadyPerSession || len(rows) > MaxTotalPerSession {
		t.Fatalf("caps violated: ready=%d total=%d", readyCount, len(rows))
	}

	for idx, itemID := range []string{"m1", "m2", "m3"} {
		if err := jst.UpsertItem(ctx, journal.Item{
			SessionID:   "s-rewind",
			Epoch:       "ep-0",
			ItemID:      itemID,
			Ordinal:     int64(idx + 1),
			Sequence:    int64(idx + 1),
			Kind:        journal.ItemKindMessage,
			Role:        "user",
			PayloadJSON: fmt.Sprintf(`{"text":"%s"}`, itemID),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.CaptureTurnBaseline(ctx, CaptureRequest{SessionID: "s-rewind", ItemID: "m2", CWD: repo}); err != nil {
		t.Fatalf("capture baseline m2: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("user-edit-after-crash\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orch, err := NewRewindOrchestrator(db, svc, clock)
	if err != nil {
		t.Fatal(err)
	}
	if err := orch.saveRewindRecord(ctx, RewindRecord{
		OperationID:   "op-crash",
		CallerKey:     "caller-1",
		SessionID:     "s-rewind",
		ItemID:        "m2",
		ExpectedEpoch: "ep-0",
		RestoreFiles:  true,
		Phase:         PhasePrepared,
		UpdatedAt:     journal.FormatTime(now),
	}); err != nil {
		t.Fatal(err)
	}

	recRes, handled, err := orch.RecoverRewind(ctx, "s-rewind", RewindHooks{
		RecoverProvider: func(_ context.Context, _ RewindRecord) (RewindProviderOutcome, error) {
			return RewindProviderOutcome{OK: true}, nil
		},
	})
	if err != nil || !handled {
		t.Fatalf("RecoverRewind err=%v handled=%v", err, handled)
	}
	if recRes.Phase != PhaseCompleted || recRes.FilesRestored {
		t.Fatalf("deferred recovery must complete with FilesRestored=false, got %+v", recRes)
	}
	diskAfterCrash, err := os.ReadFile(filepath.Join(repo, "tracked.txt"))
	if err != nil || string(diskAfterCrash) != "user-edit-after-crash\n" {
		t.Fatalf("deferred recovery modified disk! got %q", string(diskAfterCrash))
	}

	page, err := jst.ReadHistoryPage(ctx, "s-rewind", journal.HistoryPageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Epoch == "ep-0" || len(page.Items) != 1 || page.Items[0].ItemID != "m1" {
		t.Fatalf("epoch cut page = epoch=%q items=%+v, want new epoch with [m1]", page.Epoch, page.Items)
	}

	if err := jst.UpsertItem(ctx, journal.Item{
		SessionID:   "s-rewind",
		Epoch:       page.Epoch,
		ItemID:      "m2-live",
		Ordinal:     2,
		Sequence:    2,
		Kind:        journal.ItemKindMessage,
		Role:        "user",
		PayloadJSON: `{"text":"m2-live"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CaptureTurnBaseline(ctx, CaptureRequest{SessionID: "s-rewind", ItemID: "m2-live", CWD: repo}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("live-rewind-discard\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	liveRes, err := orch.ExecuteRewind(ctx, RewindRequest{
		OperationID:   "op-live",
		CallerKey:     "caller-1",
		SessionID:     "s-rewind",
		ItemID:        "m2-live",
		ExpectedEpoch: page.Epoch,
		RestoreFiles:  true,
	}, RewindHooks{
		RevertProvider: func(_ context.Context, _ RewindRecord) (RewindProviderOutcome, error) {
			return RewindProviderOutcome{OK: true}, nil
		},
	})
	if err != nil || liveRes.Phase != PhaseCompleted || !liveRes.FilesRestored {
		t.Fatalf("live rewind = %+v err=%v", liveRes, err)
	}
	diskAfterLive, err := os.ReadFile(filepath.Join(repo, "tracked.txt"))
	if err != nil || string(diskAfterLive) != "user-edit-after-crash\n" {
		t.Fatalf("live rewind did not restore baseline content, got %q", string(diskAfterLive))
	}
}

func TestRestoreRollbackIncompleteTracked(t *testing.T) {
	ctx := context.Background()
	db := openCheckpointTestDB(t)
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	repo := initTestRepo(t)
	jst, err := journal.NewStore(journal.StoreOptions{Writer: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := jst.CreateSession(ctx, journal.Session{
		ID: "s-rb", WorkspaceDir: repo, ProviderKind: "codex",
	}, "ep-0"); err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(ServiceOptions{
		DB:  db,
		Now: func() time.Time { return now },
		FailRollback: func(rel string) error {
			if rel == "tracked.txt" {
				return errors.New("simulated rollback io error")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CaptureTurnBaseline(ctx, CaptureRequest{SessionID: "s-rb", ItemID: "i1", CWD: repo}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "post.txt"), []byte("future\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(10 * time.Second)
	_ = os.Chtimes(filepath.Join(repo, "post.txt"), future, future)

	outcome := svc.RestoreForRewind(ctx, "s-rb", "i1", "op-rb", nil)
	if outcome.OK || !outcome.RollbackIncomplete {
		t.Fatalf("expected failed restore with RollbackIncomplete=true, got %+v", outcome)
	}
}

func TestSubdirectoryCheckpointRestoreAndContextBoundaryClamp(t *testing.T) {
	ctx := context.Background()
	repo := initTestRepo(t)
	subDir := filepath.Join(repo, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "root-keep.txt"), []byte("root-ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "nested.txt"), []byte("nested-v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "add", "root-keep.txt", "sub/nested.txt")
	runTestGit(t, repo, "commit", "-m", "add subdir")

	ref := TurnCheckpointRef("s-sub", "item-sub")
	if _, err := CaptureGitCheckpoint(ctx, GitTarget{CWD: subDir}, ref, CaptureOptions{}); err != nil {
		t.Fatalf("subdir capture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "nested.txt"), []byte("nested-dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "extra.txt"), []byte("remove-sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "extra.txt"), []byte("keep-root\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	backup, err := CreateRawBackup(filepath.Join(repo, ".git"), "op-sub")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backup.Cleanup() }()
	ok, err := RestoreGitCheckpoint(ctx, GitTarget{CWD: subDir}, ref, RestoreOptions{Backup: backup})
	if err != nil || !ok {
		t.Fatalf("subdir restore ok=%v err=%v", ok, err)
	}
	gotNested, err := os.ReadFile(filepath.Join(subDir, "nested.txt"))
	if err != nil || string(gotNested) != "nested-v1\n" {
		t.Fatalf("sub/nested.txt = %q err=%v", string(gotNested), err)
	}
	if _, err := os.Stat(filepath.Join(subDir, "extra.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected sub/extra.txt removed, err=%v", err)
	}
	gotRootExtra, err := os.ReadFile(filepath.Join(repo, "extra.txt"))
	if err != nil || string(gotRootExtra) != "keep-root\n" {
		t.Fatalf("unrelated root extra.txt was touched: %q err=%v", string(gotRootExtra), err)
	}

	db := openCheckpointTestDB(t)
	now := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	jst, err := journal.NewStore(journal.StoreOptions{Writer: db, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := jst.CreateSession(ctx, journal.Session{
		ID: "s-clamp", WorkspaceDir: repo, ProviderKind: "codex",
	}, "ep-0"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		if err := jst.UpsertItem(ctx, journal.Item{
			SessionID:   "s-clamp",
			Epoch:       "ep-0",
			ItemID:      fmt.Sprintf("k%d", i),
			Ordinal:     int64(i),
			Sequence:    int64(i),
			Kind:        journal.ItemKindMessage,
			Role:        "user",
			PayloadJSON: fmt.Sprintf(`{"text":"k%d"}`, i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE chat_state SET context_boundary = 3 WHERE session_id = 's-clamp'`); err != nil {
		t.Fatal(err)
	}
	orch, err := NewRewindOrchestrator(db, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	res, err := orch.ExecuteRewind(ctx, RewindRequest{
		OperationID:   "op-clamp",
		CallerKey:     "c1",
		SessionID:     "s-clamp",
		ItemID:        "k3",
		ExpectedEpoch: "ep-0",
	}, RewindHooks{})
	if err != nil || res.Phase != PhaseCompleted {
		t.Fatalf("ExecuteRewind clamp = %+v err=%v", res, err)
	}
	st, err := jst.GetState(ctx, "s-clamp")
	if err != nil {
		t.Fatal(err)
	}
	if st.ContextBoundary != 2 || st.LastSequence != 2 {
		t.Fatalf("expected context_boundary clamped to 2, got boundary=%d lastSeq=%d", st.ContextBoundary, st.LastSequence)
	}

	if _, err := orch.commitAtomicEpochCut(ctx, RewindRecord{
		OperationID:   "op-stale-cut",
		CallerKey:     "c1",
		SessionID:     "s-clamp",
		ItemID:        "k2",
		ExpectedEpoch: "ep-0",
	}, 2); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("stale epoch commit err = %v, want ErrStaleEpoch", err)
	}
}

type scriptRunner struct {
	calls []GitExecRequest
	fn    func(req GitExecRequest) (GitExecResult, error)
}

func (r *scriptRunner) Run(_ context.Context, req GitExecRequest) (GitExecResult, error) {
	r.calls = append(r.calls, req)
	return r.fn(req)
}

func TestRewindClearsQueuePauseIdempotentRetryAndConflict(t *testing.T) {
	ctx := context.Background()
	db := openCheckpointTestDB(t)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	jst, err := journal.NewStore(journal.StoreOptions{Writer: db, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := jst.CreateSession(ctx, journal.Session{
		ID: "s-idem", WorkspaceDir: `D:\dev\NeoWarp`, ProviderKind: "codex",
	}, "ep-0"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		if err := jst.UpsertItem(ctx, journal.Item{
			SessionID: "s-idem", Epoch: "ep-0", ItemID: fmt.Sprintf("i-%d", i),
			Ordinal: int64(i), Sequence: int64(i), Kind: journal.ItemKindMessage,
			Role: "user", PayloadJSON: fmt.Sprintf(`{"text":"m%d"}`, i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	pauseSQL := `UPDATE chat_state SET queue_pause_json = '{"pauses":[{"reason":"stopped","sequence":2}]}' WHERE session_id = 's-idem'`
	if _, err := db.Exec(pauseSQL); err != nil {
		t.Fatal(err)
	}

	orch, err := NewRewindOrchestrator(db, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	req := RewindRequest{
		OperationID:   "op-idem-1",
		CallerKey:     "ui",
		SessionID:     "s-idem",
		ItemID:        "i-2",
		ExpectedEpoch: "ep-0",
	}
	first, err := orch.ExecuteRewind(ctx, req, RewindHooks{})
	if err != nil || first.Phase != PhaseCompleted || first.Epoch == "ep-0" {
		t.Fatalf("first ExecuteRewind = (%+v, %v)", first, err)
	}

	var pauseJSON string
	if err := db.QueryRow(`SELECT queue_pause_json FROM chat_state WHERE session_id = 's-idem'`).Scan(&pauseJSON); err != nil {
		t.Fatal(err)
	}
	if pauseJSON != "" {
		t.Fatalf("rewind must clear queue_pause_json, got %q", pauseJSON)
	}

	retry, err := orch.ExecuteRewind(ctx, req, RewindHooks{})
	if err != nil || retry.Phase != PhaseCompleted || retry.Epoch != first.Epoch {
		t.Fatalf("idempotent retry = (%+v, %v), want settled %+v", retry, err, first)
	}

	conflictReq := req
	conflictReq.ItemID = "i-1"
	if _, err := orch.ExecuteRewind(ctx, conflictReq, RewindHooks{}); !errors.Is(err, journal.ErrReceiptConflict) {
		t.Fatalf("conflicting receipt reuse = %v, want ErrReceiptConflict", err)
	}
}

func TestDeleteRowsRetainsDeletingOnGitFailureAndDrainRetries(t *testing.T) {
	ctx := context.Background()
	db := openCheckpointTestDB(t)
	now := time.Date(2026, 12, 18, 12, 30, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	jst, err := journal.NewStore(journal.StoreOptions{Writer: db, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := jst.CreateSession(ctx, journal.Session{
		ID: "s-del", WorkspaceDir: `D:\dev\NeoWarp`, ProviderKind: "codex",
	}, "ep-0"); err != nil {
		t.Fatal(err)
	}

	failDelete := true
	runner := &scriptRunner{
		fn: func(req GitExecRequest) (GitExecResult, error) {
			if failDelete && len(req.Args) > 0 && req.Args[0] == "update-ref" {
				return GitExecResult{ExitCode: 1, Stderr: "lock held"}, errors.New("git update-ref failed")
			}
			return GitExecResult{}, nil
		},
	}
	svc, err := NewService(ServiceOptions{DB: db, Now: clock, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveRow(ctx, CheckpointRow{
		SessionID:     "s-del",
		ItemID:        "it-1",
		CheckpointRef: TurnCheckpointRef("s-del", "it-1"),
		CWD:           `D:\dev\NeoWarp`,
		Status:        StatusReady,
		CapturedAt:    now,
	}); err != nil {
		t.Fatal(err)
	}

	if err := svc.DeleteSessionCheckpoints(ctx, "s-del"); err == nil {
		t.Fatal("expected DeleteSessionCheckpoints error when git ref delete fails")
	}
	row, found, err := svc.GetRow(ctx, "s-del", "it-1")
	if err != nil || !found || row.Status != StatusDeleting {
		t.Fatalf("failed ref delete must keep row in deleting state: row=%+v found=%v err=%v", row, found, err)
	}

	failDelete = false
	if err := svc.DrainDeleting(ctx); err != nil {
		t.Fatalf("DrainDeleting retry failed: %v", err)
	}
	if _, found, err := svc.GetRow(ctx, "s-del", "it-1"); err != nil || found {
		t.Fatalf("expected DrainDeleting to remove row, found=%v err=%v", found, err)
	}
}

func TestRestoreLsFilesFailureAndWSLTargetRouting(t *testing.T) {
	ctx := context.Background()
	ref := TurnCheckpointRef("s-wsl", "item-1")

	lsFailRunner := &scriptRunner{
		fn: func(req GitExecRequest) (GitExecResult, error) {
			if len(req.Args) == 0 {
				return GitExecResult{}, nil
			}
			cmd := req.Args[0]
			if cmd == "rev-parse" {
				for _, a := range req.Args {
					if a == "--git-common-dir" {
						return GitExecResult{Stdout: "/home/me/repo/.git\n/home/me/repo/.git/index\n/home/me/repo\n"}, nil
					}
				}
				return GitExecResult{Stdout: strings.Repeat("a", 40) + "\n"}, nil
			}
			for _, a := range req.Args {
				if a == "ls-files" {
					return GitExecResult{ExitCode: 128, Stderr: "fatal: ls-files broken"}, errors.New("ls-files failed")
				}
				if a == "write-tree" {
					return GitExecResult{Stdout: strings.Repeat("b", 40) + "\n"}, nil
				}
				if a == "commit-tree" {
					return GitExecResult{Stdout: strings.Repeat("c", 40) + "\n"}, nil
				}
			}
			return GitExecResult{}, nil
		},
	}

	ok, err := RestoreGitCheckpoint(ctx, GitTarget{
		CWD:       "/home/me/repo",
		WSLDistro: "Ubuntu-24.04",
		Runner:    lsFailRunner,
	}, ref, RestoreOptions{})
	if err == nil || ok {
		t.Fatalf("RestoreGitCheckpoint must fail when ls-files --others fails, got ok=%v err=%v", ok, err)
	}

	capRunner := &scriptRunner{
		fn: func(req GitExecRequest) (GitExecResult, error) {
			if len(req.Args) > 0 && req.Args[0] == "rev-parse" {
				for _, a := range req.Args {
					if a == "--git-common-dir" {
						return GitExecResult{Stdout: "/home/me/repo/.git\n/home/me/repo/.git/index\n/home/me/repo\n"}, nil
					}
				}
				return GitExecResult{Stdout: strings.Repeat("a", 40) + "\n"}, nil
			}
			for _, a := range req.Args {
				if a == "status" {
					return GitExecResult{ExitCode: 1}, nil
				}
				if a == "write-tree" {
					return GitExecResult{Stdout: strings.Repeat("b", 40) + "\n"}, nil
				}
				if a == "commit-tree" {
					return GitExecResult{Stdout: strings.Repeat("c", 40) + "\n"}, nil
				}
			}
			return GitExecResult{}, nil
		},
	}

	capRes, err := CaptureGitCheckpoint(ctx, GitTarget{
		CWD:       `\\wsl.localhost\Ubuntu-24.04\home\me\repo`,
		WSLDistro: "Ubuntu-24.04",
		Runner:    capRunner,
	}, ref, CaptureOptions{})
	if err != nil || capRes.GitCommonDir != "/home/me/repo/.git" {
		t.Fatalf("WSL CaptureGitCheckpoint = (%+v, %v)", capRes, err)
	}
	sawWSLIndex := false
	for _, call := range capRunner.calls {
		if call.Dir != "/home/me/repo" {
			t.Fatalf("expected guest POSIX dir /home/me/repo, got %q", call.Dir)
		}
		if idx := call.Env["GIT_INDEX_FILE"]; strings.HasPrefix(idx, "/tmp/") {
			sawWSLIndex = true
		}
	}
	if !sawWSLIndex {
		t.Fatal("expected WSL capture to use POSIX /tmp index path without host MkdirTemp")
	}

	prep, err := prepareWSLGitCommand("Ubuntu-24.04", GitExecRequest{
		Dir:  "/home/me/repo",
		Args: []string{"status"},
		Env:  map[string]string{"GIT_INDEX_FILE": "/tmp/idx"},
	}, []string{"SystemRoot=C:\\Windows"})
	if err != nil {
		t.Fatalf("prepareWSLGitCommand: %v", err)
	}
	if !strings.HasSuffix(strings.ToLower(prep.Program), "wsl.exe") {
		t.Fatalf("expected wsl.exe program, got %q", prep.Program)
	}
	joinedArgs := strings.Join(prep.Args, " ")
	if !strings.Contains(joinedArgs, "-d Ubuntu-24.04") || !strings.Contains(joinedArgs, "/home/me/repo") {
		t.Fatalf("unexpected prepared WSL args: %v", prep.Args)
	}
}

func TestRecoverRewindEmptyExpectedEpochAndCancelCaptureCleanup(t *testing.T) {
	ctx := context.Background()
	db := openCheckpointTestDB(t)
	now := time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	jst, err := journal.NewStore(journal.StoreOptions{Writer: db, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := jst.CreateSession(ctx, journal.Session{
		ID: "s-empty-ep", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}, "ep-1"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		if err := jst.UpsertItem(ctx, journal.Item{
			SessionID: "s-empty-ep", Epoch: "ep-1", ItemID: fmt.Sprintf("u%d", i),
			Ordinal: int64(i), Sequence: int64(i), Kind: journal.ItemKindMessage,
			Role: "user", PayloadJSON: fmt.Sprintf(`{"text":"u%d"}`, i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	orch, err := NewRewindOrchestrator(db, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	req := RewindRequest{
		OperationID:   "op-empty-ep",
		CallerKey:     "ui",
		SessionID:     "s-empty-ep",
		ItemID:        "u2",
		ExpectedEpoch: "",
		RestoreFiles:  false,
	}
	res, err := orch.ExecuteRewind(ctx, req, RewindHooks{
		RevertProvider: func(_ context.Context, _ RewindRecord) (RewindProviderOutcome, error) {
			return RewindProviderOutcome{OutcomeUnknown: true}, nil
		},
	})
	if !errors.Is(err, ErrOutcomeUnknown) || res.Phase != PhasePrepared {
		t.Fatalf("ExecuteRewind unknown = (%+v, %v), want (prepared, ErrOutcomeUnknown)", res, err)
	}

	recRes, handled, err := orch.RecoverRewind(ctx, "s-empty-ep", RewindHooks{
		RecoverProvider: func(_ context.Context, _ RewindRecord) (RewindProviderOutcome, error) {
			return RewindProviderOutcome{OK: true}, nil
		},
	})
	if err != nil || !handled || recRes.Phase != PhaseCompleted || recRes.Epoch == "ep-1" {
		t.Fatalf("RecoverRewind empty epoch = (%+v, handled=%v, err=%v)", recRes, handled, err)
	}
	retry, err := orch.ExecuteRewind(ctx, req, RewindHooks{})
	if err != nil || retry.Phase != PhaseCompleted || retry.Epoch != recRes.Epoch {
		t.Fatalf("idempotent retry after empty-epoch recovery = (%+v, %v)", retry, err)
	}

	cancelCtx, cancel := context.WithCancel(ctx)
	cancelRunner := &scriptRunner{
		fn: func(req GitExecRequest) (GitExecResult, error) {
			cancel()
			return GitExecResult{}, context.Canceled
		},
	}
	svc, err := NewService(ServiceOptions{DB: db, Now: clock, Runner: cancelRunner})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CaptureTurnBaseline(cancelCtx, CaptureRequest{
		SessionID: "s-empty-ep",
		ItemID:    "u-cancel",
		CWD:       t.TempDir(),
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("CaptureTurnBaseline cancel err = %v, want context.Canceled", err)
	}
	if row, found, err := svc.GetRow(ctx, "s-empty-ep", "u-cancel"); err != nil || found {
		t.Fatalf("cancelled CaptureTurnBaseline left row: found=%v row=%+v err=%v", found, row, err)
	}
}

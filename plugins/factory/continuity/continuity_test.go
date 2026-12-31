package continuity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
)

func TestHistoryStoreIsolationMixedCJKEnSearchExactOffsetsAndRead(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	hsA, err := OpenHistoryStore(ctx, HistoryOptions{DataDir: dataDir, RunID: "run-alpha"})
	if err != nil {
		t.Fatalf("OpenHistoryStore alpha: %v", err)
	}
	defer hsA.Close()

	wantPath := filepath.Join(dataDir, "factory", "runs", "run-alpha", "history.sqlite")
	if filepath.Clean(hsA.Path()) != filepath.Clean(wantPath) {
		t.Fatalf("path=%q, want %q", hsA.Path(), wantPath)
	}

	prefix := strings.Repeat("日志前缀填充数据ABC ", 260)
	longDoc := prefix + "关键发现：SQLite 熔断机制在数据库连接池并发写时生效。" + strings.Repeat("尾部上下文信息XYZ ", 260)

	_, err = hsA.ArchiveBatch(ctx, []HistoryRecord{
		{SourceID: "src-long", Role: "assistant", Content: longDoc, CreatedAtMS: 1000},
		{SourceID: "src-user", Role: "user", Content: "请检查 checkpoint 恢复以及闸门保护", CreatedAtMS: 2000},
		{SourceID: "src-tool", Role: "tool", Content: "go test ./store passed with 0 SQLITE_BUSY", CreatedAtMS: 3000},
	})
	if err != nil {
		t.Fatalf("ArchiveBatch: %v", err)
	}

	hits, err := hsA.HistorySearch(ctx, HistorySearchRequest{Query: "SQLite 熔断机制"})
	if err != nil {
		t.Fatalf("HistorySearch mixed: %v", err)
	}
	if len(hits) < 1 || hits[0].SourceID != "src-long" || !hits[0].ExcerptMatch {
		t.Fatalf("unexpected mixed query hits: %+v", hits)
	}
	if len(hits) != 2 || hits[1].SourceID != "src-tool" {
		t.Fatalf("expected BM25 OR-ranked second hit src-tool, got %+v", hits)
	}
	longRunes := []rune(longDoc)
	gotSlice := string(longRunes[hits[0].ExcerptStart:hits[0].ExcerptEnd])
	if gotSlice != hits[0].Excerpt {
		t.Fatalf("exact excerpt invariant broken: [%d:%d] != excerpt", hits[0].ExcerptStart, hits[0].ExcerptEnd)
	}
	if utf8.RuneCountInString(hits[0].Excerpt) > MaxExcerptChars {
		t.Fatalf("excerpt exceeded %d chars", MaxExcerptChars)
	}
	if !strings.Contains(hits[0].Excerpt, "SQLite") && !strings.Contains(hits[0].Excerpt, "熔断") {
		t.Fatalf("excerpt missing matched terms: %q", hits[0].Excerpt)
	}

	cnHits, err := hsA.HistorySearch(ctx, HistorySearchRequest{Query: "数据库连接"})
	if err != nil || len(cnHits) != 1 || cnHits[0].SourceID != "src-long" {
		t.Fatalf("Chinese bigram search failed: hits=%+v err=%v", cnHits, err)
	}

	singleHanHits, err := hsA.HistorySearch(ctx, HistorySearchRequest{Query: "闸", Role: "user"})
	if err != nil || len(singleHanHits) != 1 || singleHanHits[0].SourceID != "src-user" {
		t.Fatalf("single Han char search failed: hits=%+v err=%v", singleHanHits, err)
	}

	roleFiltered, err := hsA.HistorySearch(ctx, HistorySearchRequest{Query: "SQLite", Role: "user"})
	if err != nil || len(roleFiltered) != 0 {
		t.Fatalf("expected role=user to exclude assistant/tool hits, got %+v err=%v", roleFiltered, err)
	}

	page1, err := hsA.HistoryRead(ctx, HistoryReadRequest{SourceID: "src-long", Offset: hits[0].ExcerptStart, Limit: 4000})
	if err != nil {
		t.Fatalf("HistoryRead from excerpt_start: %v", err)
	}
	if !strings.HasPrefix(page1.Content, hits[0].Excerpt) {
		t.Fatalf("HistoryRead at excerpt_start does not begin with excerpt")
	}

	full1, err := hsA.HistoryRead(ctx, HistoryReadRequest{SourceID: "src-long", Offset: 0})
	if err != nil || !full1.HasMore || full1.NextOffset != DefaultReadPageChars {
		t.Fatalf("expected paginated read page 1, got %+v err=%v", full1, err)
	}
	full2, err := hsA.HistoryRead(ctx, HistoryReadRequest{SourceID: "src-long", Offset: full1.NextOffset})
	if err != nil || full2.HasMore || full1.Content+full2.Content != longDoc {
		t.Fatalf("paginated pages did not reconstruct full document: p2=%+v err=%v", full2, err)
	}

	hsB, err := OpenHistoryStore(ctx, HistoryOptions{DataDir: dataDir, RunID: "run-beta"})
	if err != nil {
		t.Fatalf("OpenHistoryStore beta: %v", err)
	}
	defer hsB.Close()
	isoHits, err := hsB.HistorySearch(ctx, HistorySearchRequest{Query: "SQLite"})
	if err != nil || len(isoHits) != 0 {
		t.Fatalf("per-run isolation violated: beta saw %+v err=%v", isoHits, err)
	}
}

func TestHistoryStoreTaskNoteCapsAndValidation(t *testing.T) {
	ctx := context.Background()
	hs, err := OpenHistoryStore(ctx, HistoryOptions{DataDir: t.TempDir(), RunID: "run-notes"})
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer hs.Close()

	_, err = hs.ArchiveBatch(ctx, []HistoryRecord{
		{SourceID: "s1", Role: "user", Content: "source one"},
		{SourceID: "s2", Role: "assistant", Content: "source two"},
	})
	if err != nil {
		t.Fatalf("ArchiveBatch: %v", err)
	}

	if _, err := hs.TaskNote(ctx, TaskNoteRequest{Key: "bad-src", Content: "x", SourceIDs: []string{"missing"}}); !errors.Is(err, ErrSourceNotFound) {
		t.Fatalf("expected ErrSourceNotFound, got %v", err)
	}
	if _, err := hs.TaskNote(ctx, TaskNoteRequest{Key: "long", Content: strings.Repeat("a", MaxTaskNoteChars+1)}); !errors.Is(err, ErrNoteTooLong) {
		t.Fatalf("expected ErrNoteTooLong, got %v", err)
	}
	if _, err := hs.TaskNote(ctx, TaskNoteRequest{
		Key: "many", Content: "ok", SourceIDs: []string{"s1", "s2", "s3", "s4", "s5"},
	}); !errors.Is(err, ErrTooManySources) {
		t.Fatalf("expected ErrTooManySources, got %v", err)
	}

	for i := 0; i < MaxTaskNotes; i++ {
		res, err := hs.TaskNote(ctx, TaskNoteRequest{
			Key:       string(rune('a' + i)),
			Content:   "note body",
			SourceIDs: []string{"s1"},
		})
		if err != nil || res.Action != "saved" {
			t.Fatalf("save note %d: res=%+v err=%v", i, res, err)
		}
	}
	if _, err := hs.TaskNote(ctx, TaskNoteRequest{Key: "ninth", Content: "overflow"}); !errors.Is(err, ErrNoteCapacity) {
		t.Fatalf("expected ErrNoteCapacity on 9th note, got %v", err)
	}

	rep, err := hs.TaskNote(ctx, TaskNoteRequest{Key: "a", Content: "replaced body", SourceIDs: []string{"s1", "s2"}})
	if err != nil || rep.Action != "replaced" {
		t.Fatalf("expected replace at capacity to succeed: res=%+v err=%v", rep, err)
	}
	del, err := hs.TaskNote(ctx, TaskNoteRequest{Key: "a", Content: ""})
	if err != nil || del.Action != "deleted" {
		t.Fatalf("expected delete on empty content: res=%+v err=%v", del, err)
	}
	if _, err := hs.TaskNote(ctx, TaskNoteRequest{Key: "ninth", Content: "now fits"}); err != nil {
		t.Fatalf("expected 9th note to fit after deletion: %v", err)
	}
}

func TestHistoryStoreSizeCapEvictionAndWindowsSafeClose(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	hs, err := OpenHistoryStore(ctx, HistoryOptions{
		DataDir:    dataDir,
		RunID:      "run-cap",
		MaxBytes:   256 * 1024,
		MaxBatches: 3,
	})
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}

	for i := 0; i < 4; i++ {
		_, err := hs.ArchiveBatch(ctx, []HistoryRecord{{
			SourceID: string(rune('a' + i)),
			Role:     "assistant",
			Content:  "batch payload " + strings.Repeat("token ", 200),
		}})
		if err != nil {
			t.Fatalf("ArchiveBatch %d: %v", i, err)
		}
	}
	if _, err := hs.HistoryRead(ctx, HistoryReadRequest{SourceID: "a"}); !errors.Is(err, ErrSourceNotFound) {
		t.Fatalf("expected oldest batch a evicted, got %v", err)
	}
	if _, err := hs.HistoryRead(ctx, HistoryReadRequest{SourceID: "d"}); err != nil {
		t.Fatalf("expected newest batch d retained, got %v", err)
	}

	bigRecords := make([]HistoryRecord, 0, 20)
	for i := 0; i < 20; i++ {
		bigRecords = append(bigRecords, HistoryRecord{
			SourceID: "oversize-" + string(rune('a'+i)),
			Role:     "tool",
			Content:  strings.Repeat("x", 15_000),
		})
	}
	if _, err := hs.ArchiveBatch(ctx, bigRecords); !errors.Is(err, ErrHistorySizeLimit) {
		t.Fatalf("expected ErrHistorySizeLimit on oversized batch, got %v", err)
	}
	if _, err := hs.HistoryRead(ctx, HistoryReadRequest{SourceID: "d"}); err != nil {
		t.Fatalf("rollback should preserve existing batch d: %v", err)
	}

	if err := hs.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	runDir := filepath.Dir(hs.Path())
	if err := os.RemoveAll(runDir); err != nil {
		t.Fatalf("Windows-safe Close failed to release locks before RemoveAll: %v", err)
	}
}

func TestVerifyAcceptanceChecksRejectsEchoFakesAndAcceptsRealReceipts(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "out.json"), []byte(`{"status":"ok","count":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "data.csv"), []byte("id,name,score\n1,a,10\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# Overview\n\n## Results\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	fakes := []ToolReceipt{
		{ToolName: "bash", Command: `echo "5 passed"`, ExitCode: 0, Status: "success", Output: "5 passed"},
		{ToolName: "bash", Command: `echo "ok example.com/pkg 0.1s" # go test ./...`, ExitCode: 0, Status: "success", Output: "ok example.com/pkg 0.1s"},
		{ToolName: "bash", Command: `echo "5 passed"; go test ./...`, ExitCode: 0, Status: "success", Output: "5 passed"},
		{ToolName: "bash", Command: `go test ./... > /dev/null`, ExitCode: 0, Status: "success", Output: "ok example.com/pkg 0.1s"},
		{ToolName: "bash", Command: `go test ./... | cat`, ExitCode: 0, Status: "success", Output: "ok example.com/pkg 0.1s"},
		{ToolName: "bash", Command: `go test ./... || echo "5 passed"`, ExitCode: 0, Status: "success", Output: "5 passed"},
		{ToolName: "bash", Command: `go test ./...; echo "5 passed"`, ExitCode: 0, Status: "success", Output: "5 passed"},
		{ToolName: "bash", Command: `go test -run TestSmoke ./...`, ExitCode: 0, Status: "success", Output: "ok example.com/pkg 0.1s"},
		{ToolName: "bash", Command: `SKIP_TESTS=1 go test ./...`, ExitCode: 0, Status: "success", Output: "ok example.com/pkg 0.1s"},
		{ToolName: "bash", Command: `go test ./... &`, ExitCode: 0, Status: "success", Output: "ok example.com/pkg 0.1s"},
		{ToolName: "bash", Command: `go test ./...`, ExitCode: 0, Status: "success", Output: "?   example.com/pkg [no test files]"},
	}
	for i, fake := range fakes {
		v := VerifyAcceptanceChecks(AcceptanceRequest{
			Criteria:     []string{"tests_passed:go test ./..."},
			WorkspaceDir: ws,
			Receipts:     []ToolReceipt{fake},
		})
		if v.AllHold || (len(v.Leaves) > 0 && v.Leaves[0].Holds) {
			t.Fatalf("fake receipt #%d (%q) falsely passed acceptance check: %+v", i, fake.Command, v)
		}
	}

	persistent := true
	vPersist := VerifyAcceptanceChecks(AcceptanceRequest{
		Criteria:     []string{"tests_passed:go test ./..."},
		WorkspaceDir: ws,
		Receipts: []ToolReceipt{{
			ToolName: "bash", Command: "go test ./...", ExitCode: 0, Status: "success",
			Output: "ok\texample.com/pkg\t0.12s", ShellPersistent: &persistent,
		}},
	})
	if vPersist.AllHold {
		t.Fatalf("persistent shell receipt should not prove clean test pass: %+v", vPersist)
	}

	oneShot := false
	vGood := VerifyAcceptanceChecks(AcceptanceRequest{
		Criteria: []string{
			"tests_passed:go test ./...",
			"file:out.json exists",
			"file:out.json non-empty",
			"file:out.json json-valid",
			`file:out.json json-keys:["status","count"]`,
			`file:data.csv csv-columns:["id","name"]`,
			`file:README.md markdown-headings:["Overview","Results"]`,
			"file_written:out.json",
		},
		WorkspaceDir:                ws,
		RequireExplicitOneShotShell: true,
		Receipts: []ToolReceipt{
			{
				ToolName: "bash", Command: "go test ./...", ExitCode: 1, Status: "failed",
				Output: "FAIL\texample.com/pkg\t0.1s", ShellPersistent: &oneShot,
			},
			{
				ToolName: "bash", Command: "cd sub && go test -v -race ./...", ExitCode: 0, Status: "success",
				Output: "--- PASS: TestA (0.01s)\nok\texample.com/pkg\t0.12s", ShellPersistent: &oneShot,
			},
		},
	})
	if !vGood.AllHold {
		t.Fatalf("expected all valid criteria to hold, got %+v", vGood)
	}

	vEscape := VerifyAcceptanceChecks(AcceptanceRequest{
		Criteria:     []string{"file:../outside.txt exists"},
		WorkspaceDir: ws,
	})
	if vEscape.AllHold || vEscape.Leaves[0].Checked {
		t.Fatalf("path traversal should stay unchecked/unverified: %+v", vEscape)
	}
}

func TestSkillEvolutionProposeL3RedlineTwoStageRecoveryAndAgentsCap(t *testing.T) {
	root := t.TempDir()
	agentsPath := filepath.Join(root, "AGENTS.md")
	initial := "# Agent Rules\nInitial guidelines.\n"
	if err := os.WriteFile(agentsPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewSkillEvolutionManager(root, EvolutionOptions{})
	if err != nil {
		t.Fatalf("NewSkillEvolutionManager: %v", err)
	}
	if mgr.Mode() != ModePropose {
		t.Fatalf("expected default mode=propose, got %q", mgr.Mode())
	}

	if _, err := mgr.Propose(ProposeRequest{
		TargetPath:   "AGENTS.md",
		AfterContent: strings.Repeat("x", MaxAgentsMDChars+1),
	}); !errors.Is(err, ErrAgentsMDTooLong) {
		t.Fatalf("expected ErrAgentsMDTooLong, got %v", err)
	}

	updated := "# Agent Rules\nUpdated after run.\n"
	rec, err := mgr.Propose(ProposeRequest{
		TargetPath:   "AGENTS.md",
		AfterContent: updated,
		Rationale:    "capture verified convention",
		SourceRunIDs: []string{"run-1"},
	})
	if err != nil || rec.State != StateProposed || rec.RiskLevel != model.RiskL3 {
		t.Fatalf("Propose: rec=%+v err=%v", rec, err)
	}
	diskNow, _ := os.ReadFile(agentsPath)
	if string(diskNow) != initial {
		t.Fatalf("Propose mutated target file prematurely")
	}

	if _, err := mgr.Approve(rec.ID, model.CallerBot, "bot:supervisor"); !errors.Is(err, ErrBotL3Forbidden) {
		t.Fatalf("expected bot L3 approval forbidden, got %v", err)
	}
	if _, err := mgr.Apply(rec.ID, model.CallerBot, "bot:supervisor"); !errors.Is(err, ErrBotL3Forbidden) {
		t.Fatalf("expected bot L3 apply forbidden, got %v", err)
	}
	if _, err := mgr.Apply(rec.ID, model.CallerHumanDesktop, "user:alice"); !errors.Is(err, ErrHumanApprovalRequired) {
		t.Fatalf("expected ErrHumanApprovalRequired before Approve in propose mode, got %v", err)
	}

	approved, err := mgr.Approve(rec.ID, model.CallerHumanDesktop, "user:alice")
	if err != nil || approved.ApprovedBy != "user:alice" {
		t.Fatalf("Approve: rec=%+v err=%v", approved, err)
	}
	applied, err := mgr.Apply(rec.ID, model.CallerHumanDesktop, "user:alice")
	if err != nil || applied.State != StateApplied {
		t.Fatalf("Apply: rec=%+v err=%v", applied, err)
	}
	diskAfter, _ := os.ReadFile(agentsPath)
	if string(diskAfter) != updated {
		t.Fatalf("AGENTS.md not updated on Apply: %q", string(diskAfter))
	}

	crashErr := errors.New("simulated power loss after PREPARED")
	crashMgr, err := NewSkillEvolutionManager(root, EvolutionOptions{
		PreWriteHook: func(string) error { return crashErr },
	})
	if err != nil {
		t.Fatal(err)
	}
	cand2 := "# Agent Rules\nSecond evolution.\n"
	rec2, err := crashMgr.Propose(ProposeRequest{TargetPath: "AGENTS.md", AfterContent: cand2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crashMgr.Approve(rec2.ID, model.CallerHumanDesktop, "user:alice"); err != nil {
		t.Fatal(err)
	}
	prepRec, err := crashMgr.Apply(rec2.ID, model.CallerHumanDesktop, "user:alice")
	if !errors.Is(err, crashErr) || prepRec.State != StatePrepared {
		t.Fatalf("expected PREPARED state on simulated crash, got rec=%+v err=%v", prepRec, err)
	}
	if _, err := crashMgr.Propose(ProposeRequest{TargetPath: "AGENTS.md", AfterContent: "blocked"}); !errors.Is(err, ErrPendingOperation) {
		t.Fatalf("expected ErrPendingOperation while PREPARED unresolved, got %v", err)
	}

	aborted, err := mgr.Recover(rec2.ID)
	if err != nil || aborted.State != StateAborted {
		t.Fatalf("expected ABORTED when file still matches before snapshot, got rec=%+v err=%v", aborted, err)
	}

	cand3 := "# Agent Rules\nThird evolution.\n"
	rec3, err := crashMgr.Propose(ProposeRequest{TargetPath: "AGENTS.md", AfterContent: cand3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crashMgr.Approve(rec3.ID, model.CallerHumanDesktop, "user:alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := crashMgr.Apply(rec3.ID, model.CallerHumanDesktop, "user:alice"); !errors.Is(err, crashErr) {
		t.Fatalf("expected simulated crash, got %v", err)
	}
	humanEdit := "# Agent Rules\nManual human edit during outage.\n"
	if err := os.WriteFile(agentsPath, []byte(humanEdit), 0o600); err != nil {
		t.Fatal(err)
	}
	repairRec, err := mgr.Recover(rec3.ID)
	if !errors.Is(err, ErrNeedsRepair) || repairRec.State != StateNeedsRepair {
		t.Fatalf("expected NEEDS_REPAIR on diverged file, got rec=%+v err=%v", repairRec, err)
	}
	preserved, _ := os.ReadFile(agentsPath)
	if string(preserved) != humanEdit {
		t.Fatalf("recovery overwrote manual human edit!")
	}
	journal, err := mgr.Journal()
	if err != nil || len(journal.Records) != 3 {
		t.Fatalf("non-destructive evolutions.json should retain all 3 records: len=%d err=%v", len(journal.Records), err)
	}
}

package gc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
)

func ptrF(v float64) *float64 { return &v }

func makeCheckpointFile(
	t *testing.T,
	artifactRoot, runID, ckptID, relPath string,
	step int64,
	size int,
	metric *float64,
	pinned bool,
	createdAt time.Time,
) researchv1.CheckpointRecord {
	t.Helper()
	full := filepath.Join(artifactRoot, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	payload := bytes.Repeat([]byte{byte(step%251 + 1)}, size)
	if err := os.WriteFile(full, payload, 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
	sum := sha256.Sum256(payload)
	return researchv1.CheckpointRecord{
		CheckpointID: ckptID,
		RunID:        runID,
		Step:         step,
		Path:         relPath,
		SHA256:       hex.EncodeToString(sum[:]),
		SizeBytes:    int64(len(payload)),
		MetricValue:  metric,
		Pinned:       pinned,
		CreatedAt:    createdAt,
	}
}

func assertExists(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Lstat(path)
	exists := err == nil
	if exists != want {
		t.Fatalf("path %q exists=%v, want %v (err=%v)", path, exists, want, err)
	}
}

func TestBestAndLastRetentionMinMaxNaNTiePinnedAndAuditTrail(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)

	t.Run("minimize_val_loss_with_NaN_Inf_tie_and_pinned", func(t *testing.T) {
		root := t.TempDir()
		auditPath := filepath.Join(t.TempDir(), "gc_audit.jsonl")
		auditLog, err := OpenFileAuditLog(auditPath)
		if err != nil {
			t.Fatalf("OpenFileAuditLog: %v", err)
		}
		collector := NewCollector(
			WithAuditSink(auditLog),
			WithClock(func() time.Time { return t0.Add(10 * time.Minute) }),
		)

		records := []researchv1.CheckpointRecord{
			makeCheckpointFile(t, root, "run-min", "ckpt-100", "ckpts/100.pt", 100, 1000, ptrF(1.40), false, t0),
			makeCheckpointFile(t, root, "run-min", "ckpt-200", "ckpts/200.pt", 200, 1100, ptrF(0.65), false, t0.Add(time.Minute)),
			// Equal best metric at higher step 300 MUST win tie-break over step 200.
			makeCheckpointFile(t, root, "run-min", "ckpt-300", "ckpts/300.pt", 300, 1200, ptrF(0.65), false, t0.Add(2*time.Minute)),
			// NaN and -Inf candidates MUST be ignored for best selection.
			makeCheckpointFile(t, root, "run-min", "ckpt-400", "ckpts/400.pt", 400, 1300, ptrF(math.NaN()), false, t0.Add(3*time.Minute)),
			makeCheckpointFile(t, root, "run-min", "ckpt-450", "ckpts/450.pt", 450, 1400, ptrF(math.Inf(-1)), false, t0.Add(4*time.Minute)),
			// Explicitly pinned checkpoint MUST survive.
			makeCheckpointFile(t, root, "run-min", "ckpt-500", "ckpts/500.pt", 500, 1500, ptrF(0.95), true, t0.Add(5*time.Minute)),
			// Most recent checkpoint MUST survive as last.
			makeCheckpointFile(t, root, "run-min", "ckpt-600", "ckpts/600.pt", 600, 1600, ptrF(0.88), false, t0.Add(6*time.Minute)),
		}

		policy := researchv1.DefaultCheckpointGCPolicy("val_loss", false)

		// Dry-run first: zero files deleted, audit emitted with DryRun=true.
		dryRes, err := collector.Sweep(ctx, SweepRequest{
			RunID:        "run-min",
			ArtifactRoot: root,
			Policy:       policy,
			Checkpoints:  records,
			DryRun:       true,
			Reason:       "pre-sweep dry run",
		})
		if err != nil {
			t.Fatalf("dry-run Sweep: %v", err)
		}
		if !dryRes.DryRun || dryRes.ReclaimedBytes != 0 || dryRes.PlannedReclaimedBytes != 4800 {
			t.Fatalf("unexpected dry-run byte counts: %+v", dryRes)
		}
		for _, rec := range records {
			assertExists(t, filepath.Join(root, filepath.FromSlash(rec.Path)), true)
		}

		// Apply sweep.
		res, err := collector.Sweep(ctx, SweepRequest{
			RunID:        "run-min",
			ArtifactRoot: root,
			Policy:       policy,
			Checkpoints:  records,
			DryRun:       false,
		})
		if err != nil {
			t.Fatalf("apply Sweep: %v", err)
		}

		wantKept := []string{"ckpt-300", "ckpt-500", "ckpt-600"}
		wantEvicted := []string{"ckpt-100", "ckpt-200", "ckpt-400", "ckpt-450"}
		if !slices.Equal(res.KeptIDs, wantKept) {
			t.Fatalf("KeptIDs = %v, want %v", res.KeptIDs, wantKept)
		}
		if !slices.Equal(res.EvictedIDs, wantEvicted) {
			t.Fatalf("EvictedIDs = %v, want %v", res.EvictedIDs, wantEvicted)
		}
		if res.RetainedBytes != 4300 || res.ReclaimedBytes != 4800 {
			t.Fatalf("bytes retained=%d reclaimed=%d, want 4300/4800", res.RetainedBytes, res.ReclaimedBytes)
		}

		for _, id := range wantKept {
			for _, rec := range records {
				if rec.CheckpointID == id {
					assertExists(t, filepath.Join(root, filepath.FromSlash(rec.Path)), true)
				}
			}
		}
		for _, id := range wantEvicted {
			for _, rec := range records {
				if rec.CheckpointID == id {
					assertExists(t, filepath.Join(root, filepath.FromSlash(rec.Path)), false)
				}
			}
		}

		// Verify per-checkpoint audit records cover every retained and evicted checkpoint.
		if len(res.AuditRecords) != len(records) {
			t.Fatalf("len(AuditRecords) = %d, want %d", len(res.AuditRecords), len(records))
		}
		byID := make(map[string]CheckpointAuditRecord, len(res.AuditRecords))
		for _, a := range res.AuditRecords {
			byID[a.CheckpointID] = a
		}
		if byID["ckpt-300"].Action != ActionRetained || byID["ckpt-300"].Reason != "best" || byID["ckpt-300"].BytesReclaimed != 0 {
			t.Fatalf("unexpected best audit record: %+v", byID["ckpt-300"])
		}
		if byID["ckpt-500"].Action != ActionRetained || byID["ckpt-500"].Reason != "pinned" {
			t.Fatalf("unexpected pinned audit record: %+v", byID["ckpt-500"])
		}
		if byID["ckpt-600"].Action != ActionRetained || byID["ckpt-600"].Reason != "last" {
			t.Fatalf("unexpected last audit record: %+v", byID["ckpt-600"])
		}
		if byID["ckpt-400"].Action != ActionEvicted || byID["ckpt-400"].Reason != "evicted_non_finite_metric" ||
			byID["ckpt-400"].BytesReclaimed != 1300 {
			t.Fatalf("unexpected NaN evicted audit record: %+v", byID["ckpt-400"])
		}

		// Verify hash-chained audit file integrity and tamper detection.
		if err := auditLog.VerifyIntegrity(); err != nil {
			t.Fatalf("VerifyIntegrity failed on valid log: %v", err)
		}
		reopened, err := OpenFileAuditLog(auditPath)
		if err != nil {
			t.Fatalf("reopen OpenFileAuditLog: %v", err)
		}
		entries, err := reopened.ReadEntries()
		if err != nil {
			t.Fatalf("ReadEntries: %v", err)
		}
		// 2 sweeps * (1 sweep summary + 7 checkpoint records) = 16 entries.
		if len(entries) != 16 {
			t.Fatalf("len(audit entries) = %d, want 16", len(entries))
		}

		raw, err := os.ReadFile(auditPath)
		if err != nil {
			t.Fatalf("read audit log: %v", err)
		}
		tampered := strings.Replace(string(raw), `"evicted_excess"`, `"evicted_tamper"`, 1)
		if err := os.WriteFile(auditPath, []byte(tampered), 0o644); err != nil {
			t.Fatalf("write tampered audit log: %v", err)
		}
		if err := reopened.VerifyIntegrity(); !errors.Is(err, ErrAuditIntegrity) {
			t.Fatalf("expected ErrAuditIntegrity after tampering, got %v", err)
		}
		if _, err := OpenFileAuditLog(auditPath); !errors.Is(err, ErrAuditIntegrity) {
			t.Fatalf("expected ErrAuditIntegrity on reopening tampered log, got %v", err)
		}
	})

	t.Run("maximize_val_acc_ignoring_PosInf_and_best_equals_last", func(t *testing.T) {
		root := t.TempDir()
		memLog := NewMemoryAuditLog()
		collector := NewCollector(WithAuditSink(memLog))

		records := []researchv1.CheckpointRecord{
			makeCheckpointFile(t, root, "run-max", "ckpt-10", "ckpts/10.pt", 10, 500, ptrF(0.70), false, t0),
			// +Inf MUST be ignored even when HigherIsBetter=true.
			makeCheckpointFile(t, root, "run-max", "ckpt-20", "ckpts/20.pt", 20, 600, ptrF(math.Inf(1)), false, t0.Add(time.Minute)),
			// Step 30 is BOTH best (0.94) AND last (step 30).
			makeCheckpointFile(t, root, "run-max", "ckpt-30", "ckpts/30.pt", 30, 700, ptrF(0.94), false, t0.Add(2*time.Minute)),
		}

		res, err := collector.Sweep(ctx, SweepRequest{
			RunID:        "run-max",
			ArtifactRoot: root,
			Policy:       researchv1.DefaultCheckpointGCPolicy("val_acc", true),
			Checkpoints:  records,
		})
		if err != nil {
			t.Fatalf("Sweep best==last: %v", err)
		}
		// Keeps strictly 1 copy without double-counting or double-deleting.
		if !slices.Equal(res.KeptIDs, []string{"ckpt-30"}) {
			t.Fatalf("KeptIDs = %v, want [ckpt-30]", res.KeptIDs)
		}
		if !slices.Equal(res.EvictedIDs, []string{"ckpt-10", "ckpt-20"}) {
			t.Fatalf("EvictedIDs = %v, want [ckpt-10 ckpt-20]", res.EvictedIDs)
		}
		if res.RetainedBytes != 700 || res.ReclaimedBytes != 1100 {
			t.Fatalf("bytes retained=%d reclaimed=%d, want 700/1100", res.RetainedBytes, res.ReclaimedBytes)
		}
		assertExists(t, filepath.Join(root, "ckpts", "30.pt"), true)
		assertExists(t, filepath.Join(root, "ckpts", "10.pt"), false)
		assertExists(t, filepath.Join(root, "ckpts", "20.pt"), false)

		foundBestLast := false
		for _, a := range res.AuditRecords {
			if a.CheckpointID == "ckpt-30" {
				if a.Reason != "best+last" || a.Action != ActionRetained || a.BytesRetained != 700 {
					t.Fatalf("unexpected best==last audit record: %+v", a)
				}
				foundBestLast = true
			}
		}
		if !foundBestLast {
			t.Fatal("missing ckpt-30 audit record")
		}
		if err := memLog.VerifyIntegrity(); err != nil {
			t.Fatalf("MemoryAuditLog integrity failed: %v", err)
		}
	})
}

func TestPathTraversalAndSymlinkEscapeRefusedFailClosed(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	root := filepath.Join(base, "run-artifacts")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}

	outsideFile := filepath.Join(outsideDir, "precious.pt")
	if err := os.WriteFile(outsideFile, []byte("do-not-delete"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	t0 := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	legit1 := makeCheckpointFile(t, root, "run-sec", "ckpt-1", "ckpts/1.pt", 10, 400, ptrF(1.0), false, t0)
	legit2 := makeCheckpointFile(t, root, "run-sec", "ckpt-2", "ckpts/2.pt", 20, 400, ptrF(0.5), false, t0.Add(time.Minute))
	legit3 := makeCheckpointFile(t, root, "run-sec", "ckpt-3", "ckpts/3.pt", 30, 400, ptrF(0.8), false, t0.Add(2*time.Minute))

	collector := NewCollector()
	policy := researchv1.DefaultCheckpointGCPolicy("loss", false)

	traversalCases := []struct {
		name string
		path string
	}{
		{name: "relative_parent", path: "../outside/precious.pt"},
		{name: "nested_traversal", path: "ckpts/../../outside/precious.pt"},
		{name: "absolute_outside", path: outsideFile},
		{name: "artifact_root_dot", path: "."},
	}
	for _, tc := range traversalCases {
		t.Run(tc.name, func(t *testing.T) {
			badRec := legit1
			badRec.CheckpointID = "ckpt-bad"
			badRec.Step = 1
			badRec.Path = tc.path

			_, err := collector.Sweep(ctx, SweepRequest{
				RunID:        "run-sec",
				ArtifactRoot: root,
				Policy:       policy,
				Checkpoints:  []researchv1.CheckpointRecord{badRec, legit1, legit2, legit3},
			})
			if !errors.Is(err, ErrPathTraversal) {
				t.Fatalf("expected ErrPathTraversal for %q, got %v", tc.path, err)
			}
			// Fail-closed: outside file AND even evictable legit1 must survive untouched.
			assertExists(t, outsideFile, true)
			assertExists(t, filepath.Join(root, "ckpts", "1.pt"), true)
		})
	}

	// Symlink / directory-junction escape test.
	escapeLink := filepath.Join(root, "ckpts", "escape.pt")
	badSymPath := "ckpts/escape.pt"
	createdSym := false
	if err := os.Symlink(outsideFile, escapeLink); err == nil {
		createdSym = true
	} else if runtime.GOOS == "windows" {
		junctionDir := filepath.Join(root, "ckpts", "escape_dir")
		cmd := exec.Command("cmd", "/c", "mklink", "/J", junctionDir, outsideDir)
		if jErr := cmd.Run(); jErr == nil {
			badSymPath = "ckpts/escape_dir/precious.pt"
			createdSym = true
			defer os.Remove(junctionDir)
		} else {
			t.Logf("skipping OS symlink/junction test on Windows: %v / %v", err, jErr)
		}
	} else {
		t.Fatalf("os.Symlink: %v", err)
	}
	if createdSym {
		badSym := legit1
		badSym.CheckpointID = "ckpt-sym"
		badSym.Step = 1
		badSym.Path = badSymPath
		_, err := collector.Sweep(ctx, SweepRequest{
			RunID:        "run-sec",
			ArtifactRoot: root,
			Policy:       policy,
			Checkpoints:  []researchv1.CheckpointRecord{badSym, legit1, legit2, legit3},
		})
		if !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("expected ErrSymlinkEscape for %q, got %v", badSymPath, err)
		}
		assertExists(t, outsideFile, true)
		assertExists(t, filepath.Join(root, "ckpts", "1.pt"), true)
	}
}

func TestFailedAndNegativeRunMetadataPreservedAndDirectoryCheckpoints(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	t0 := time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC)

	// Persist failed/negative run metadata files inside the run's artifact root.
	metaFiles := map[string]string{
		"run.json":        `{"run_id":"run-neg","status":"negative"}`,
		"metrics.jsonl":   `{"step":10,"val_loss":1.9}` + "\n",
		"summary.json":    `{"outcome":"negative"}`,
		"provenance.json": `{"hypothesis_id":"hyp-1"}`,
	}
	for name, content := range metaFiles {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write metadata %s: %v", name, err)
		}
	}

	// Create a multi-file checkpoint directory to verify recursive deletion & byte accounting.
	ckptDirRel := "ckpts/step-100"
	ckptDirAbs := filepath.Join(root, filepath.FromSlash(ckptDirRel))
	if err := os.MkdirAll(ckptDirAbs, 0o755); err != nil {
		t.Fatalf("mkdir ckptDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ckptDirAbs, "model.safetensors"), bytes.Repeat([]byte("m"), 2048), 0o644); err != nil {
		t.Fatalf("write model: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ckptDirAbs, "optim.bin"), bytes.Repeat([]byte("o"), 1024), 0o644); err != nil {
		t.Fatalf("write optim: %v", err)
	}
	dirSum := sha256.Sum256([]byte("dir-ckpt-100"))
	dirRec := researchv1.CheckpointRecord{
		CheckpointID: "ckpt-100",
		RunID:        "run-neg",
		Step:         100,
		Path:         ckptDirRel,
		SHA256:       hex.EncodeToString(dirSum[:]),
		SizeBytes:    3072,
		MetricValue:  ptrF(1.9),
		CreatedAt:    t0,
	}

	bestRec := makeCheckpointFile(t, root, "run-neg", "ckpt-200", "ckpts/200.pt", 200, 900, ptrF(1.2), false, t0.Add(time.Minute))
	lastRec := makeCheckpointFile(t, root, "run-neg", "ckpt-300", "ckpts/300.pt", 300, 950, ptrF(1.5), false, t0.Add(2*time.Minute))

	collector := NewCollector()
	policy := researchv1.DefaultCheckpointGCPolicy("val_loss", false)

	// Explicitly attempting to treat run.json as a checkpoint MUST be refused.
	badMetaRec := bestRec
	badMetaRec.CheckpointID = "ckpt-meta"
	badMetaRec.Step = 1
	badMetaRec.Path = "run.json"
	if _, err := collector.Sweep(ctx, SweepRequest{
		RunID:        "run-neg",
		ArtifactRoot: root,
		RunStatus:    domain.RunNegative,
		RunOutcome:   domain.RunOutcomeNegative,
		Policy:       policy,
		Checkpoints:  []researchv1.CheckpointRecord{badMetaRec, dirRec, bestRec, lastRec},
	}); !errors.Is(err, ErrProtectedRunMetadata) {
		t.Fatalf("expected ErrProtectedRunMetadata for run.json, got %v", err)
	}

	// Normal GC on a negative run reclaims excess checkpoint dir while keeping all run metadata intact.
	res, err := collector.Sweep(ctx, SweepRequest{
		RunID:        "run-neg",
		ArtifactRoot: root,
		RunStatus:    domain.RunNegative,
		RunOutcome:   domain.RunOutcomeNegative,
		Policy:       policy,
		Checkpoints:  []researchv1.CheckpointRecord{dirRec, bestRec, lastRec},
	})
	if err != nil {
		t.Fatalf("Sweep negative run: %v", err)
	}
	if !res.RunMetadataPreserved {
		t.Fatal("expected RunMetadataPreserved=true")
	}
	if res.ReclaimedBytes != 3072 {
		t.Fatalf("ReclaimedBytes = %d, want 3072", res.ReclaimedBytes)
	}
	assertExists(t, ckptDirAbs, false)
	for name, wantContent := range metaFiles {
		got, rerr := os.ReadFile(filepath.Join(root, name))
		if rerr != nil || string(got) != wantContent {
			t.Fatalf("metadata file %s altered or missing: err=%v got=%q", name, rerr, got)
		}
	}

	// Permanent run metadata purge refusal checks.
	if err := RefusePurgeRunMetadata(domain.ResearchRun{
		RunID:  "run-fail",
		Status: domain.RunFailed,
	}); !errors.Is(err, ErrRunMetadataPreserved) || !errors.Is(err, domain.ErrRunPreservedPermanently) {
		t.Fatalf("expected ErrRunMetadataPreserved + domain.ErrRunPreservedPermanently, got %v", err)
	}
	if err := RefusePurgeProvenanceRun(domain.ProvenanceRun{
		ID:      "run-neg",
		Outcome: domain.RunOutcomeNegative,
	}); !errors.Is(err, ErrRunMetadataPreserved) || !errors.Is(err, domain.ErrRunPreservedPermanently) {
		t.Fatalf("expected ErrRunMetadataPreserved + domain.ErrRunPreservedPermanently, got %v", err)
	}
}

func TestBestKAndLastBudgetTrimmingPreservesAnchors(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	t0 := time.Date(2026, 12, 12, 17, 0, 0, 0, time.UTC)

	records := []researchv1.CheckpointRecord{
		makeCheckpointFile(t, root, "run-k", "ckpt-1", "ckpts/1.pt", 100, 1000, ptrF(0.20), false, t0),                  // best #1
		makeCheckpointFile(t, root, "run-k", "ckpt-2", "ckpts/2.pt", 200, 1000, ptrF(0.30), false, t0.Add(time.Minute)), // best #2
		makeCheckpointFile(t, root, "run-k", "ckpt-3", "ckpts/3.pt", 300, 1000, ptrF(0.90), true, t0.Add(2*time.Minute)),
		makeCheckpointFile(t, root, "run-k", "ckpt-4", "ckpts/4.pt", 400, 1000, ptrF(0.80), false, t0.Add(3*time.Minute)), // last #2
		makeCheckpointFile(t, root, "run-k", "ckpt-5", "ckpts/5.pt", 500, 1000, ptrF(0.70), false, t0.Add(4*time.Minute)), // last #1
	}

	policy := researchv1.CheckpointGCPolicy{
		Mode:           researchv1.RetentionBestKAndLast,
		KeepBest:       2,
		KeepLast:       2,
		MaxTotalBytes:  3000, // fits exactly 3 anchors: best#1 (ckpt-1), pinned (ckpt-3), last#1 (ckpt-5)
		MaxCheckpoints: 4,
		MetricName:     "val_loss",
		HigherIsBetter: false,
		ProtectPinned:  true,
	}

	collector := NewCollector()
	res, err := collector.Sweep(ctx, SweepRequest{
		RunID:        "run-k",
		ArtifactRoot: root,
		Policy:       policy,
		Checkpoints:  records,
	})
	if err != nil {
		t.Fatalf("Sweep best_k_and_last: %v", err)
	}
	wantKept := []string{"ckpt-1", "ckpt-3", "ckpt-5"}
	wantEvicted := []string{"ckpt-2", "ckpt-4"}
	if !slices.Equal(res.KeptIDs, wantKept) {
		t.Fatalf("KeptIDs = %v, want %v", res.KeptIDs, wantKept)
	}
	if !slices.Equal(res.EvictedIDs, wantEvicted) {
		t.Fatalf("EvictedIDs = %v, want %v", res.EvictedIDs, wantEvicted)
	}
	if res.RetainedBytes != 3000 || res.ReclaimedBytes != 2000 {
		t.Fatalf("bytes retained=%d reclaimed=%d, want 3000/2000", res.RetainedBytes, res.ReclaimedBytes)
	}
}

func TestProtectedRunMetadataInsideCheckpointDirRefusedFailClosed(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	t0 := time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)

	// Place protected run metadata files inside an evictable checkpoint directory.
	badDirRel := "ckpts/step-100"
	badDirAbs := filepath.Join(root, filepath.FromSlash(badDirRel))
	if err := os.MkdirAll(filepath.Join(badDirAbs, "nested"), 0o755); err != nil {
		t.Fatalf("mkdir badDir: %v", err)
	}
	weightsPath := filepath.Join(badDirAbs, "model.safetensors")
	runJSONPath := filepath.Join(badDirAbs, "run.json")
	metricsPath := filepath.Join(badDirAbs, "nested", "metrics.jsonl")
	if err := os.WriteFile(weightsPath, bytes.Repeat([]byte("w"), 1024), 0o644); err != nil {
		t.Fatalf("write weights: %v", err)
	}
	if err := os.WriteFile(runJSONPath, []byte(`{"run_id":"run-meta-dir","status":"failed"}`), 0o644); err != nil {
		t.Fatalf("write run.json: %v", err)
	}
	if err := os.WriteFile(metricsPath, []byte(`{"step":100,"loss":2.0}`+"\n"), 0o644); err != nil {
		t.Fatalf("write metrics.jsonl: %v", err)
	}

	dirSum := sha256.Sum256([]byte("dir-with-meta"))
	badDirRec := researchv1.CheckpointRecord{
		CheckpointID: "ckpt-100",
		RunID:        "run-meta-dir",
		Step:         100,
		Path:         badDirRel,
		SHA256:       hex.EncodeToString(dirSum[:]),
		SizeBytes:    1024,
		MetricValue:  ptrF(2.0),
		CreatedAt:    t0,
	}
	evictableRec := makeCheckpointFile(
		t, root, "run-meta-dir", "ckpt-150", "ckpts/150.pt", 150, 500, ptrF(1.8), false, t0.Add(time.Minute),
	)
	bestRec := makeCheckpointFile(
		t, root, "run-meta-dir", "ckpt-200", "ckpts/200.pt", 200, 600, ptrF(0.5), false, t0.Add(2*time.Minute),
	)
	lastRec := makeCheckpointFile(
		t, root, "run-meta-dir", "ckpt-300", "ckpts/300.pt", 300, 700, ptrF(0.9), false, t0.Add(3*time.Minute),
	)

	collector := NewCollector()
	_, err := collector.Sweep(ctx, SweepRequest{
		RunID:        "run-meta-dir",
		ArtifactRoot: root,
		RunStatus:    domain.RunFailed,
		Policy:       researchv1.DefaultCheckpointGCPolicy("val_loss", false),
		Checkpoints:  []researchv1.CheckpointRecord{badDirRec, evictableRec, bestRec, lastRec},
	})
	if !errors.Is(err, ErrProtectedRunMetadata) {
		t.Fatalf("expected ErrProtectedRunMetadata for checkpoint dir containing run metadata, got %v", err)
	}
	// Fail-closed: ZERO files deleted across the entire batch.
	assertExists(t, weightsPath, true)
	assertExists(t, runJSONPath, true)
	assertExists(t, metricsPath, true)
	assertExists(t, filepath.Join(root, "ckpts", "150.pt"), true)
	assertExists(t, filepath.Join(root, "ckpts", "200.pt"), true)
	assertExists(t, filepath.Join(root, "ckpts", "300.pt"), true)
}

func TestDuplicateAndOverlappingCheckpointPathsRefusedFailClosed(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 12, 19, 0, 0, 0, time.UTC)
	policy := researchv1.DefaultCheckpointGCPolicy("val_loss", false)
	collector := NewCollector()

	t.Run("duplicate_canonical_path_dot_and_case_variants", func(t *testing.T) {
		root := t.TempDir()
		evictOther := makeCheckpointFile(t, root, "run-dup", "ckpt-100", "ckpts/100.pt", 100, 500, ptrF(1.9), false, t0)
		keptBest := makeCheckpointFile(t, root, "run-dup", "ckpt-200", "ckpts/model.pt", 200, 600, ptrF(0.4), false, t0.Add(time.Minute))
		keptLast := makeCheckpointFile(t, root, "run-dup", "ckpt-300", "ckpts/300.pt", 300, 700, ptrF(0.8), false, t0.Add(2*time.Minute))

		// Alias pointing to the same canonical path as keptBest via "./" segment.
		dupAlias := keptBest
		dupAlias.CheckpointID = "ckpt-150-dup"
		dupAlias.Step = 150
		dupAlias.MetricValue = ptrF(1.7)
		dupAlias.Path = "ckpts/./model.pt"

		_, err := collector.Sweep(ctx, SweepRequest{
			RunID:        "run-dup",
			ArtifactRoot: root,
			Policy:       policy,
			Checkpoints:  []researchv1.CheckpointRecord{evictOther, dupAlias, keptBest, keptLast},
		})
		if !errors.Is(err, ErrInvalidSweep) {
			t.Fatalf("expected ErrInvalidSweep for duplicate canonical path, got %v", err)
		}
		assertExists(t, filepath.Join(root, "ckpts", "100.pt"), true)
		assertExists(t, filepath.Join(root, "ckpts", "model.pt"), true)
		assertExists(t, filepath.Join(root, "ckpts", "300.pt"), true)

		if runtime.GOOS == "windows" {
			caseAlias := dupAlias
			caseAlias.CheckpointID = "ckpt-151-case"
			caseAlias.Path = "ckpts/MODEL.PT"
			_, err := collector.Sweep(ctx, SweepRequest{
				RunID:        "run-dup",
				ArtifactRoot: root,
				Policy:       policy,
				Checkpoints:  []researchv1.CheckpointRecord{evictOther, caseAlias, keptBest, keptLast},
			})
			if !errors.Is(err, ErrInvalidSweep) {
				t.Fatalf("expected ErrInvalidSweep for Windows case-variant duplicate path, got %v", err)
			}
			assertExists(t, filepath.Join(root, "ckpts", "model.pt"), true)
		}
	})

	t.Run("parent_directory_overlaps_kept_child_checkpoint", func(t *testing.T) {
		root := t.TempDir()
		evictOther := makeCheckpointFile(t, root, "run-ovl", "ckpt-100", "other/100.pt", 100, 500, ptrF(1.9), false, t0)
		keptBest := makeCheckpointFile(t, root, "run-ovl", "ckpt-200", "ckpts/step-200.pt", 200, 600, ptrF(0.3), false, t0.Add(time.Minute))
		keptLast := makeCheckpointFile(t, root, "run-ovl", "ckpt-300", "ckpts/step-300.pt", 300, 700, ptrF(0.7), false, t0.Add(2*time.Minute))

		// Evictable record targeting the parent directory "ckpts" that contains keptBest and keptLast.
		parentSum := sha256.Sum256([]byte("parent-dir"))
		parentRec := researchv1.CheckpointRecord{
			CheckpointID: "ckpt-150-parent",
			RunID:        "run-ovl",
			Step:         150,
			Path:         "ckpts",
			SHA256:       hex.EncodeToString(parentSum[:]),
			SizeBytes:    1300,
			MetricValue:  ptrF(1.6),
			CreatedAt:    t0.Add(30 * time.Second),
		}

		_, err := collector.Sweep(ctx, SweepRequest{
			RunID:        "run-ovl",
			ArtifactRoot: root,
			Policy:       policy,
			Checkpoints:  []researchv1.CheckpointRecord{evictOther, parentRec, keptBest, keptLast},
		})
		if !errors.Is(err, ErrInvalidSweep) {
			t.Fatalf("expected ErrInvalidSweep for parent/child path overlap, got %v", err)
		}
		// Fail-closed: ZERO files deleted.
		assertExists(t, filepath.Join(root, "other", "100.pt"), true)
		assertExists(t, filepath.Join(root, "ckpts", "step-200.pt"), true)
		assertExists(t, filepath.Join(root, "ckpts", "step-300.pt"), true)
	})
}

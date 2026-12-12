package datasets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
)

func writeDatasetFile(t *testing.T, root, rel string, content []byte) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
	return full
}

func tryCreateSymlink(t *testing.T, target, link string) bool {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Logf("skipping OS symlink creation on Windows without symlink privilege: %v", err)
			return false
		}
		t.Fatalf("os.Symlink(%q, %q): %v", target, link, err)
	}
	return true
}

func tryCreateDirJunction(t *testing.T, target, link string) bool {
	t.Helper()
	if runtime.GOOS != "windows" {
		return tryCreateSymlink(t, target, link)
	}
	cmd := exec.Command("cmd", "/c", "mklink", "/J", link, target)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Logf("skipping Windows directory junction test: %v (%s)", err, strings.TrimSpace(string(out)))
		return false
	}
	return true
}

func TestZeroCopyRegistrationPersistenceAndStreamingHash(t *testing.T) {
	ctx := context.Background()
	datasetRoot := filepath.Join(t.TempDir(), "external-imagenet")
	appDataDir := filepath.Join(t.TempDir(), "appdata")
	indexPath := filepath.Join(appDataDir, "datasets-index.json")

	// Write a >256 KiB binary shard so a 4 KiB streaming buffer exercises >64 reads.
	largeShard := bytes.Repeat([]byte("neowarp-zero-copy-shard-0123456789abcdef"), 7000)
	metaJSON := []byte(`{"split":"val","samples":1024}`)
	writeDatasetFile(t, datasetRoot, "train/shard-000.bin", largeShard)
	writeDatasetFile(t, datasetRoot, "val/meta.json", metaJSON)

	fixedNow := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	reg, err := OpenRegistry(
		indexPath,
		WithHashBufferSize(MinHashBufferSize),
		WithClock(func() time.Time { return fixedNow }),
	)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}

	manifest, err := reg.Register(ctx, RegisterRequest{
		DatasetID: "ds-imagenet",
		Name:      "External ImageNet Shard",
		RootPath:  datasetRoot,
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if manifest.AccessMode != researchv1.DatasetAccessModeReadOnly {
		t.Fatalf("AccessMode = %q, want %q", manifest.AccessMode, researchv1.DatasetAccessModeReadOnly)
	}
	if manifest.Materialization != researchv1.DatasetMaterializationZeroCopy {
		t.Fatalf("Materialization = %q, want %q", manifest.Materialization, researchv1.DatasetMaterializationZeroCopy)
	}
	if manifest.FileCount != 2 {
		t.Fatalf("FileCount = %d, want 2", manifest.FileCount)
	}
	wantTotal := int64(len(largeShard) + len(metaJSON))
	if manifest.TotalBytes != wantTotal {
		t.Fatalf("TotalBytes = %d, want %d", manifest.TotalBytes, wantTotal)
	}
	if wantSum := researchv1.ComputeManifestSHA256(manifest.Entries); manifest.ManifestSHA256 != wantSum {
		t.Fatalf("ManifestSHA256 = %s, want %s", manifest.ManifestSHA256, wantSum)
	}

	// Verify exact SHA-256 of the large streamed file.
	expectedShardSum := sha256.Sum256(largeShard)
	if manifest.Entries[0].RelPath != "train/shard-000.bin" ||
		manifest.Entries[0].SHA256 != hex.EncodeToString(expectedShardSum[:]) {
		t.Fatalf("streamed file entry mismatch: %+v", manifest.Entries[0])
	}

	// Strictly zero-copy: appDataDir MUST contain ONLY datasets-index.json and be tiny.
	dirEntries, err := os.ReadDir(appDataDir)
	if err != nil {
		t.Fatalf("ReadDir(appDataDir): %v", err)
	}
	if len(dirEntries) != 1 || dirEntries[0].Name() != "datasets-index.json" {
		t.Fatalf("unexpected files in appDataDir (possible dataset copy or leftover temp): %v", dirEntries)
	}
	indexInfo, err := os.Stat(indexPath)
	if err != nil {
		t.Fatalf("stat index: %v", err)
	}
	if indexInfo.Size() >= int64(len(largeShard)/10) {
		t.Fatalf("index file unexpectedly large (%d bytes vs shard %d bytes)", indexInfo.Size(), len(largeShard))
	}

	// Reload from disk in a fresh Registry instance.
	reloaded, err := OpenRegistry(indexPath)
	if err != nil {
		t.Fatalf("reload OpenRegistry: %v", err)
	}
	got, err := reloaded.Get("ds-imagenet")
	if err != nil {
		t.Fatalf("reloaded.Get: %v", err)
	}
	if got.ManifestSHA256 != manifest.ManifestSHA256 || got.TotalBytes != manifest.TotalBytes {
		t.Fatalf("reloaded manifest mismatch: got %+v want %+v", got, manifest)
	}

	// Convert to domain.DatasetRef for ExperimentSpec provenance.
	ref, err := reloaded.DatasetRef("ds-imagenet")
	if err != nil {
		t.Fatalf("DatasetRef: %v", err)
	}
	if !ref.ReadOnly || ref.ManifestChecksum != manifest.ManifestSHA256 || ref.Path != manifest.RootPath {
		t.Fatalf("unexpected DatasetRef: %+v", ref)
	}

	// Verify read-only open works for contained file and refuses traversal.
	f, err := reloaded.OpenReadOnly("ds-imagenet", "val/meta.json")
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	gotMeta, readErr := io.ReadAll(f)
	_ = f.Close()
	if readErr != nil || !bytes.Equal(gotMeta, metaJSON) {
		t.Fatalf("OpenReadOnly content mismatch: err=%v data=%q", readErr, gotMeta)
	}
	if _, err := reloaded.OpenReadOnly("ds-imagenet", "../outside.txt"); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("expected ErrPathTraversal on OpenReadOnly, got %v", err)
	}

	// Unregister removes ONLY metadata and never touches external dataset files.
	if err := reloaded.Unregister("ds-imagenet"); err != nil {
		t.Fatalf("Unregister: %v", err)
	}
	if _, err := reloaded.Get("ds-imagenet"); !errors.Is(err, ErrDatasetNotFound) {
		t.Fatalf("expected ErrDatasetNotFound after Unregister, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(datasetRoot, "train", "shard-000.bin")); err != nil {
		t.Fatalf("external dataset file was affected by Unregister: %v", err)
	}
}

func TestVerifyManifestDetectsAllDriftClasses(t *testing.T) {
	ctx := context.Background()
	datasetRoot := filepath.Join(t.TempDir(), "ds-drift")
	indexPath := filepath.Join(t.TempDir(), "index.json")

	pKeep := writeDatasetFile(t, datasetRoot, "a.txt", []byte("alpha-0001"))
	pFlip := writeDatasetFile(t, datasetRoot, "b.txt", []byte("bravo-0002"))
	pSize := writeDatasetFile(t, datasetRoot, "c.txt", []byte("charlie-03"))
	pMiss := writeDatasetFile(t, datasetRoot, "d.txt", []byte("delta-0004"))
	pType := writeDatasetFile(t, datasetRoot, "e.txt", []byte("echo-00005"))
	_ = pKeep

	reg, err := OpenRegistry(indexPath, WithHashBufferSize(MinHashBufferSize))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	if _, err := reg.Register(ctx, RegisterRequest{
		DatasetID: "ds-drift",
		Name:      "Drift Test Dataset",
		RootPath:  datasetRoot,
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Clean verification passes.
	cleanReport, err := reg.VerifyManifest(ctx, "ds-drift")
	if err != nil {
		t.Fatalf("clean VerifyManifest: %v", err)
	}
	if !cleanReport.Valid || cleanReport.Err() != nil || len(cleanReport.Drifts) != 0 {
		t.Fatalf("expected clean report, got %+v", cleanReport)
	}

	// Introduce every drift kind:
	// 1. Same-size 1-byte checksum drift.
	if err := os.WriteFile(pFlip, []byte("bravo-0009"), 0o644); err != nil {
		t.Fatalf("mutate pFlip: %v", err)
	}
	// 2. Size drift.
	if err := os.WriteFile(pSize, []byte("charlie-03-extended"), 0o644); err != nil {
		t.Fatalf("mutate pSize: %v", err)
	}
	// 3. Missing file.
	if err := os.Remove(pMiss); err != nil {
		t.Fatalf("remove pMiss: %v", err)
	}
	// 4. Unexpected added file.
	writeDatasetFile(t, datasetRoot, "z_injected.txt", []byte("rogue"))
	// 5. File replaced by directory.
	if err := os.Remove(pType); err != nil {
		t.Fatalf("remove pType: %v", err)
	}
	if err := os.MkdirAll(pType, 0o755); err != nil {
		t.Fatalf("mkdir pType: %v", err)
	}

	report, err := reg.VerifyManifest(ctx, "ds-drift")
	if err != nil {
		t.Fatalf("drift VerifyManifest error: %v", err)
	}
	if report.Valid {
		t.Fatalf("expected Valid=false on drifted dataset")
	}
	if !errors.Is(report.Err(), ErrManifestDrift) {
		t.Fatalf("expected ErrManifestDrift, got %v", report.Err())
	}

	seen := make(map[string]DriftKind, len(report.Drifts))
	for _, d := range report.Drifts {
		seen[d.RelPath] = d.Kind
	}
	want := map[string]DriftKind{
		"b.txt":          DriftChecksumMismatch,
		"c.txt":          DriftSizeMismatch,
		"d.txt":          DriftMissingFile,
		"e.txt":          DriftTypeMismatch,
		"z_injected.txt": DriftUnexpectedFile,
	}
	for rel, wantKind := range want {
		if gotKind := seen[rel]; gotKind != wantKind {
			t.Errorf("drift[%q] = %q, want %q (all drifts: %+v)", rel, gotKind, wantKind, report.Drifts)
		}
	}

	// Missing root directory is reported cleanly as DriftRootMissing.
	if err := os.RemoveAll(datasetRoot); err != nil {
		t.Fatalf("remove datasetRoot: %v", err)
	}
	missingRootReport, err := reg.VerifyManifest(ctx, "ds-drift")
	if err != nil {
		t.Fatalf("missing root VerifyManifest error: %v", err)
	}
	if missingRootReport.Valid || len(missingRootReport.Drifts) != 1 ||
		missingRootReport.Drifts[0].Kind != DriftRootMissing {
		t.Fatalf("expected DriftRootMissing, got %+v", missingRootReport)
	}
}

func TestRejectsWritableMutationsSymlinkEscapeAndCorruptIndex(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	datasetRoot := filepath.Join(base, "dataset")
	outsideDir := filepath.Join(base, "outside")
	indexPath := filepath.Join(base, "store", "datasets.json")

	writeDatasetFile(t, datasetRoot, "data.csv", []byte("x,y\n1,2\n"))
	outsideSecret := writeDatasetFile(t, outsideDir, "secret.txt", []byte("top-secret"))

	reg, err := OpenRegistry(indexPath)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}

	// Reject writable mode and copy materialization.
	if _, err := reg.Register(ctx, RegisterRequest{
		DatasetID:  "ds-rw",
		Name:       "RW",
		RootPath:   datasetRoot,
		AccessMode: "read_write",
	}); !errors.Is(err, ErrReadOnlyDataset) {
		t.Fatalf("expected ErrReadOnlyDataset, got %v", err)
	}
	if _, err := reg.Register(ctx, RegisterRequest{
		DatasetID:       "ds-copy",
		Name:            "Copy",
		RootPath:        datasetRoot,
		Materialization: "workspace_copy",
	}); !errors.Is(err, ErrZeroCopyViolation) {
		t.Fatalf("expected ErrZeroCopyViolation, got %v", err)
	}

	// Reject raw traversal in RootPath (do not pre-clean with filepath.Join).
	rawTraversalRoot := datasetRoot + string(filepath.Separator) + ".." + string(filepath.Separator) + "outside"
	if _, err := reg.Register(ctx, RegisterRequest{
		DatasetID: "ds-trav",
		Name:      "Traversal",
		RootPath:  rawTraversalRoot,
	}); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("expected ErrPathTraversal for raw traversal root, got %v", err)
	}

	// Register valid dataset and confirm RejectMutation refuses writes.
	if _, err := reg.Register(ctx, RegisterRequest{
		DatasetID: "ds-valid",
		Name:      "Valid",
		RootPath:  datasetRoot,
	}); err != nil {
		t.Fatalf("Register valid: %v", err)
	}
	if err := reg.RejectMutation("ds-valid", "write_shard"); !errors.Is(err, ErrReadOnlyDataset) {
		t.Fatalf("expected ErrReadOnlyDataset on RejectMutation, got %v", err)
	}

	// Escaping symlink / directory junction tests (Register rejection + VerifyManifest drift).
	escapeLink := filepath.Join(datasetRoot, "escape.txt")
	escapeTarget := "escape.txt"
	createdEscape := tryCreateSymlink(t, outsideSecret, escapeLink)
	if !createdEscape {
		escapeLink = filepath.Join(datasetRoot, "escape_dir")
		escapeTarget = "escape_dir"
		createdEscape = tryCreateDirJunction(t, outsideDir, escapeLink)
	}
	if createdEscape {
		if _, err := reg.Register(ctx, RegisterRequest{
			DatasetID: "ds-escape",
			Name:      "Escape",
			RootPath:  datasetRoot,
		}); !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("expected ErrSymlinkEscape on Register with escaping link, got %v", err)
		}

		rep, err := reg.VerifyManifest(ctx, "ds-valid")
		if err != nil {
			t.Fatalf("VerifyManifest with escaping link error: %v", err)
		}
		if rep.Valid {
			t.Fatalf("expected Valid=false when escaping link appears")
		}
		foundEscape := false
		for _, d := range rep.Drifts {
			if d.RelPath == escapeTarget && d.Kind == DriftSymlinkEscape {
				foundEscape = true
			}
		}
		if !foundEscape {
			t.Fatalf("expected DriftSymlinkEscape for %q in drifts, got %+v", escapeTarget, rep.Drifts)
		}
		_ = os.Remove(escapeLink)
	}

	// Containment helper direct negative check (always runs even without OS symlink privileges).
	if isPathWithinRoot(datasetRoot, outsideSecret) {
		t.Fatalf("isPathWithinRoot wrongly accepted outside path")
	}
	if isPathWithinRoot(datasetRoot, datasetRoot) {
		t.Fatalf("isPathWithinRoot wrongly accepted root itself")
	}

	// Corruption-safe index checks:
	// 1. Tampered payload without updating index_sha256.
	raw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal index: %v", err)
	}
	tampered := strings.Replace(string(raw), `"Valid"`, `"TamperedName"`, 1)
	tamperedPath := filepath.Join(base, "store", "tampered.json")
	if err := os.WriteFile(tamperedPath, []byte(tampered), 0o644); err != nil {
		t.Fatalf("write tampered index: %v", err)
	}
	if _, err := OpenRegistry(tamperedPath); !errors.Is(err, ErrCorruptIndex) {
		t.Fatalf("expected ErrCorruptIndex for tampered index, got %v", err)
	}

	// 2. Truncated / invalid JSON.
	corruptPath := filepath.Join(base, "store", "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte(`{"version":1,"manifests":[`), 0o644); err != nil {
		t.Fatalf("write corrupt index: %v", err)
	}
	if _, err := OpenRegistry(corruptPath); !errors.Is(err, ErrCorruptIndex) {
		t.Fatalf("expected ErrCorruptIndex for truncated JSON, got %v", err)
	}
}

func TestScanAndVerifyRespectContextCancellation(t *testing.T) {
	datasetRoot := filepath.Join(t.TempDir(), "ds-cancel")
	writeDatasetFile(t, datasetRoot, "shard.bin", bytes.Repeat([]byte("abc"), 4096))

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := ScanManifest(canceledCtx, "ds-c", "Cancel", datasetRoot, ScanOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from ScanManifest, got %v", err)
	}
}

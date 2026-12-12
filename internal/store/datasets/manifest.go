package datasets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
)

const (
	// DefaultHashBufferSize is the default streaming buffer size (64 KiB) used
	// to compute SHA-256 digests without loading dataset files into memory.
	DefaultHashBufferSize = 64 * 1024
	// MinHashBufferSize is the minimum allowed streaming buffer size (4 KiB).
	MinHashBufferSize = 4 * 1024
	// MaxHashBufferSize is the maximum allowed streaming buffer size (4 MiB).
	MaxHashBufferSize = 4 * 1024 * 1024
)

// ScanOptions configures zero-copy dataset scanning and streaming verification.
type ScanOptions struct {
	// BufferSize bounds the per-pass streaming read buffer used for SHA-256.
	// Values <= 0 use DefaultHashBufferSize; out-of-range values are clamped.
	BufferSize int
	// Now overrides the timestamp recorded in manifests and reports.
	Now func() time.Time
}

func (o ScanOptions) bufferSize() int {
	if o.BufferSize <= 0 {
		return DefaultHashBufferSize
	}
	if o.BufferSize < MinHashBufferSize {
		return MinHashBufferSize
	}
	if o.BufferSize > MaxHashBufferSize {
		return MaxHashBufferSize
	}
	return o.BufferSize
}

func (o ScanOptions) nowUTC() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

// DriftKind classifies a single manifest verification discrepancy.
type DriftKind string

const (
	DriftRootMissing      DriftKind = "root_missing"
	DriftMissingFile      DriftKind = "missing_file"
	DriftUnexpectedFile   DriftKind = "unexpected_file"
	DriftSizeMismatch     DriftKind = "size_mismatch"
	DriftChecksumMismatch DriftKind = "checksum_mismatch"
	DriftSymlinkEscape    DriftKind = "symlink_escape"
	DriftTypeMismatch     DriftKind = "type_mismatch"
)

// DriftIssue records one detected discrepancy between a manifest and disk.
type DriftIssue struct {
	Kind           DriftKind `json:"kind"`
	RelPath        string    `json:"rel_path,omitempty"`
	ExpectedSize   int64     `json:"expected_size,omitempty"`
	ActualSize     int64     `json:"actual_size,omitempty"`
	ExpectedSHA256 string    `json:"expected_sha256,omitempty"`
	ActualSHA256   string    `json:"actual_sha256,omitempty"`
	Message        string    `json:"message"`
}

// VerificationReport summarizes the outcome of verifying a DatasetManifest
// against its external read-only filesystem root.
type VerificationReport struct {
	DatasetID              string       `json:"dataset_id"`
	RootPath               string       `json:"root_path"`
	Valid                  bool         `json:"valid"`
	ExpectedManifestSHA256 string       `json:"expected_manifest_sha256"`
	ActualManifestSHA256   string       `json:"actual_manifest_sha256,omitempty"`
	CheckedFiles           int64        `json:"checked_files"`
	CheckedBytes           int64        `json:"checked_bytes"`
	Drifts                 []DriftIssue `json:"drifts,omitempty"`
	VerifiedAt             time.Time    `json:"verified_at"`
}

// Err returns nil when the manifest verified cleanly or a wrapped
// ErrManifestDrift error summarizing detected drift issues.
func (r VerificationReport) Err() error {
	if r.Valid {
		return nil
	}
	return fmt.Errorf("%w: dataset %q has %d drift issue(s)", ErrManifestDrift, r.DatasetID, len(r.Drifts))
}

// ScanManifest walks rootPath strictly read-only without copying any data,
// rejects symlinks escaping the dataset root, and builds a validated
// researchv1.DatasetManifest with deterministic SHA-256 checksums.
func ScanManifest(
	ctx context.Context,
	datasetID, name, rootPath string,
	opts ScanOptions,
) (researchv1.DatasetManifest, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(datasetID) == "" {
		return researchv1.DatasetManifest{}, fmt.Errorf("%w: dataset_id is required", ErrInvalidRequest)
	}
	if strings.TrimSpace(name) == "" {
		return researchv1.DatasetManifest{}, fmt.Errorf("%w: name is required", ErrInvalidRequest)
	}
	canonicalRoot, err := resolveDatasetRoot(rootPath)
	if err != nil {
		return researchv1.DatasetManifest{}, err
	}

	buf := make([]byte, opts.bufferSize())
	var entries []researchv1.DatasetFileChecksum
	var totalBytes int64

	walkErr := filepath.WalkDir(canonicalRoot, func(currPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if currPath == canonicalRoot {
			return nil
		}

		rel, err := relativeManifestPath(canonicalRoot, currPath)
		if err != nil {
			return err
		}

		info, err := os.Lstat(currPath)
		if err != nil {
			return fmt.Errorf("lstat %q: %w", rel, err)
		}

		targetPath := currPath
		targetInfo := info

		if isSymlinkOrReparsePoint(info) {
			resolved, resolvedInfo, symErr := resolveContainedSymlink(canonicalRoot, currPath, rel)
			if symErr != nil {
				return symErr
			}
			if resolvedInfo.IsDir() {
				return fmt.Errorf("%w: directory symlink %q is not allowed", ErrSymlinkEscape, rel)
			}
			targetPath = resolved
			targetInfo = resolvedInfo
		}

		if targetInfo.IsDir() {
			return nil
		}
		if !targetInfo.Mode().IsRegular() {
			return fmt.Errorf("%w: %q has mode %s", ErrUnsupportedFileType, rel, targetInfo.Mode())
		}

		sum, n, hashErr := hashFileStreaming(ctx, targetPath, buf)
		if hashErr != nil {
			return fmt.Errorf("hash %q: %w", rel, hashErr)
		}
		if n != targetInfo.Size() {
			return fmt.Errorf("%w: file %q size changed during scan (%d -> %d)", ErrManifestDrift, rel, targetInfo.Size(), n)
		}

		entries = append(entries, researchv1.DatasetFileChecksum{
			RelPath:   rel,
			SizeBytes: n,
			SHA256:    sum,
		})
		totalBytes += n
		return nil
	})
	if walkErr != nil {
		return researchv1.DatasetManifest{}, walkErr
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].RelPath < entries[j].RelPath
	})

	manifest := researchv1.DatasetManifest{
		Version:         researchv1.Version1,
		SchemaVersion:   researchv1.SchemaVersion,
		DatasetID:       strings.TrimSpace(datasetID),
		Name:            strings.TrimSpace(name),
		RootPath:        canonicalRoot,
		AccessMode:      researchv1.DatasetAccessModeReadOnly,
		Materialization: researchv1.DatasetMaterializationZeroCopy,
		ManifestSHA256:  researchv1.ComputeManifestSHA256(entries),
		FileCount:       int64(len(entries)),
		TotalBytes:      totalBytes,
		Entries:         entries,
		VerifiedAt:      opts.nowUTC(),
	}
	if err := manifest.Validate(); err != nil {
		return researchv1.DatasetManifest{}, err
	}
	return manifest, nil
}

// VerifyManifest inspects the external dataset on disk against manifest using
// bounded streaming SHA-256 hashing. It detects missing roots, missing files,
// unexpected added files, size drift, checksum drift, type changes, and
// escaping symlinks without copying or mutating any dataset files.
func VerifyManifest(
	ctx context.Context,
	manifest researchv1.DatasetManifest,
	opts ScanOptions,
) (VerificationReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := manifest.Validate(); err != nil {
		return VerificationReport{}, err
	}

	report := VerificationReport{
		DatasetID:              manifest.DatasetID,
		RootPath:               manifest.RootPath,
		ExpectedManifestSHA256: manifest.ManifestSHA256,
		VerifiedAt:             opts.nowUTC(),
	}

	canonicalRoot, err := resolveDatasetRoot(manifest.RootPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			report.Drifts = append(report.Drifts, DriftIssue{
				Kind:    DriftRootMissing,
				Message: fmt.Sprintf("dataset root %q does not exist", manifest.RootPath),
			})
			return report, nil
		}
		return VerificationReport{}, err
	}

	expectedByPath := make(map[string]researchv1.DatasetFileChecksum, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		expectedByPath[entry.RelPath] = entry
	}
	seenOnDisk := make(map[string]struct{}, len(manifest.Entries))
	actualEntries := make([]researchv1.DatasetFileChecksum, 0, len(manifest.Entries))
	buf := make([]byte, opts.bufferSize())

	walkErr := filepath.WalkDir(canonicalRoot, func(currPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if currPath == canonicalRoot {
			return nil
		}

		rel, relErr := relativeManifestPath(canonicalRoot, currPath)
		if relErr != nil {
			return relErr
		}

		info, statErr := os.Lstat(currPath)
		if statErr != nil {
			return fmt.Errorf("lstat %q: %w", rel, statErr)
		}

		expected, isKnown := expectedByPath[rel]

		if isSymlinkOrReparsePoint(info) {
			resolved, resolvedInfo, symErr := resolveContainedSymlink(canonicalRoot, currPath, rel)
			if symErr != nil {
				seenOnDisk[rel] = struct{}{}
				report.Drifts = append(report.Drifts, DriftIssue{
					Kind:    DriftSymlinkEscape,
					RelPath: rel,
					Message: symErr.Error(),
				})
				return nil
			}
			if resolvedInfo.IsDir() {
				seenOnDisk[rel] = struct{}{}
				report.Drifts = append(report.Drifts, DriftIssue{
					Kind:    DriftSymlinkEscape,
					RelPath: rel,
					Message: fmt.Sprintf("directory symlink %q is not permitted", rel),
				})
				return nil
			}
			currPath = resolved
			info = resolvedInfo
		}

		if info.IsDir() {
			if isKnown {
				seenOnDisk[rel] = struct{}{}
				report.Drifts = append(report.Drifts, DriftIssue{
					Kind:         DriftTypeMismatch,
					RelPath:      rel,
					ExpectedSize: expected.SizeBytes,
					Message:      fmt.Sprintf("expected regular file %q but found directory", rel),
				})
			}
			return nil
		}

		seenOnDisk[rel] = struct{}{}
		if !info.Mode().IsRegular() {
			report.Drifts = append(report.Drifts, DriftIssue{
				Kind:    DriftTypeMismatch,
				RelPath: rel,
				Message: fmt.Sprintf("unsupported file mode %s for %q", info.Mode(), rel),
			})
			return nil
		}

		if !isKnown {
			report.Drifts = append(report.Drifts, DriftIssue{
				Kind:       DriftUnexpectedFile,
				RelPath:    rel,
				ActualSize: info.Size(),
				Message:    fmt.Sprintf("unexpected file %q not present in manifest", rel),
			})
			return nil
		}

		report.CheckedFiles++
		if info.Size() != expected.SizeBytes {
			report.Drifts = append(report.Drifts, DriftIssue{
				Kind:         DriftSizeMismatch,
				RelPath:      rel,
				ExpectedSize: expected.SizeBytes,
				ActualSize:   info.Size(),
				Message: fmt.Sprintf(
					"size drift on %q: expected %d bytes, found %d bytes",
					rel, expected.SizeBytes, info.Size(),
				),
			})
			return nil
		}

		sum, n, hashErr := hashFileStreaming(ctx, currPath, buf)
		if hashErr != nil {
			return fmt.Errorf("hash %q: %w", rel, hashErr)
		}
		report.CheckedBytes += n

		if n != expected.SizeBytes {
			report.Drifts = append(report.Drifts, DriftIssue{
				Kind:         DriftSizeMismatch,
				RelPath:      rel,
				ExpectedSize: expected.SizeBytes,
				ActualSize:   n,
				Message:      fmt.Sprintf("size changed while reading %q: expected %d, read %d", rel, expected.SizeBytes, n),
			})
			return nil
		}
		if sum != expected.SHA256 {
			report.Drifts = append(report.Drifts, DriftIssue{
				Kind:           DriftChecksumMismatch,
				RelPath:        rel,
				ExpectedSize:   expected.SizeBytes,
				ActualSize:     n,
				ExpectedSHA256: expected.SHA256,
				ActualSHA256:   sum,
				Message:        fmt.Sprintf("checksum drift on %q", rel),
			})
			return nil
		}

		actualEntries = append(actualEntries, researchv1.DatasetFileChecksum{
			RelPath:   rel,
			SizeBytes: n,
			SHA256:    sum,
		})
		return nil
	})
	if walkErr != nil {
		return VerificationReport{}, walkErr
	}

	for _, entry := range manifest.Entries {
		if _, ok := seenOnDisk[entry.RelPath]; !ok {
			report.Drifts = append(report.Drifts, DriftIssue{
				Kind:           DriftMissingFile,
				RelPath:        entry.RelPath,
				ExpectedSize:   entry.SizeBytes,
				ExpectedSHA256: entry.SHA256,
				Message:        fmt.Sprintf("file %q recorded in manifest is missing", entry.RelPath),
			})
		}
	}

	sort.Slice(report.Drifts, func(i, j int) bool {
		if report.Drifts[i].RelPath != report.Drifts[j].RelPath {
			return report.Drifts[i].RelPath < report.Drifts[j].RelPath
		}
		return report.Drifts[i].Kind < report.Drifts[j].Kind
	})

	if len(report.Drifts) == 0 {
		report.ActualManifestSHA256 = researchv1.ComputeManifestSHA256(actualEntries)
		if report.ActualManifestSHA256 != manifest.ManifestSHA256 {
			report.Drifts = append(report.Drifts, DriftIssue{
				Kind:           DriftChecksumMismatch,
				ExpectedSHA256: manifest.ManifestSHA256,
				ActualSHA256:   report.ActualManifestSHA256,
				Message:        "recomputed manifest_sha256 does not match recorded manifest",
			})
		}
	}

	report.Valid = len(report.Drifts) == 0
	return report, nil
}

// OpenReadOnlyFile opens one file inside a dataset root strictly read-only
// after verifying path containment and rejecting traversal or escaping symlinks.
func OpenReadOnlyFile(rootPath, relPath string) (*os.File, error) {
	canonicalRoot, err := resolveDatasetRoot(rootPath)
	if err != nil {
		return nil, err
	}
	if err := validateRelativePath(relPath); err != nil {
		return nil, err
	}
	candidate := filepath.Join(canonicalRoot, filepath.FromSlash(relPath))
	if err := verifyNoEscapingSymlinkAncestors(canonicalRoot, candidate); err != nil {
		return nil, err
	}
	info, err := os.Lstat(candidate)
	if err != nil {
		return nil, err
	}
	targetPath := candidate
	targetInfo := info
	if isSymlinkOrReparsePoint(info) {
		resolved, resolvedInfo, symErr := resolveContainedSymlink(canonicalRoot, candidate, relPath)
		if symErr != nil {
			return nil, symErr
		}
		targetPath = resolved
		targetInfo = resolvedInfo
	}
	if !targetInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %q is not a regular file", ErrUnsupportedFileType, relPath)
	}
	return os.OpenFile(targetPath, os.O_RDONLY, 0)
}

func resolveDatasetRoot(rootPath string) (string, error) {
	trimmed := strings.TrimSpace(rootPath)
	if trimmed == "" {
		return "", fmt.Errorf("%w: root_path is required", ErrInvalidRequest)
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("%w: root_path contains control characters", ErrPathTraversal)
	}
	norm := strings.ReplaceAll(trimmed, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: root_path %q contains traversal", ErrPathTraversal, rootPath)
		}
	}
	if !filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("%w: root_path %q must be absolute", ErrInvalidRequest, rootPath)
	}
	absRoot, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("abs root_path: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: root_path %q must be a directory", ErrInvalidRequest, rootPath)
	}
	return filepath.Clean(resolved), nil
}

func validateRelativePath(relPath string) error {
	if strings.TrimSpace(relPath) == "" {
		return fmt.Errorf("%w: relative path is required", ErrPathTraversal)
	}
	if strings.ContainsAny(relPath, "\x00\r\n\\") {
		return fmt.Errorf("%w: relative path %q contains invalid characters", ErrPathTraversal, relPath)
	}
	if strings.HasPrefix(relPath, "/") || (len(relPath) >= 2 && relPath[1] == ':') {
		return fmt.Errorf("%w: path %q must be relative", ErrPathTraversal, relPath)
	}
	for _, seg := range strings.Split(relPath, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: invalid segment %q in %q", ErrPathTraversal, seg, relPath)
		}
	}
	return nil
}

func relativeManifestPath(canonicalRoot, targetPath string) (string, error) {
	rel, err := filepath.Rel(canonicalRoot, targetPath)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPathTraversal, err)
	}
	slash := filepath.ToSlash(rel)
	if err := validateRelativePath(slash); err != nil {
		return "", err
	}
	return slash, nil
}

func resolveContainedSymlink(canonicalRoot, linkPath, displayRel string) (string, os.FileInfo, error) {
	resolved, err := filepath.EvalSymlinks(linkPath)
	if err != nil {
		return "", nil, fmt.Errorf("%w: dangling or unreadable symlink %q: %v", ErrSymlinkEscape, displayRel, err)
	}
	resolved = filepath.Clean(resolved)
	if !isPathWithinRoot(canonicalRoot, resolved) {
		return "", nil, fmt.Errorf("%w: symlink %q resolves outside root (%q)", ErrSymlinkEscape, displayRel, resolved)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, fmt.Errorf("%w: stat resolved symlink %q: %v", ErrSymlinkEscape, displayRel, err)
	}
	return resolved, info, nil
}

func verifyNoEscapingSymlinkAncestors(canonicalRoot, targetPath string) error {
	rel, err := filepath.Rel(canonicalRoot, targetPath)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPathTraversal, err)
	}
	if rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
		return fmt.Errorf("%w: target %q escapes root", ErrPathTraversal, targetPath)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	curr := canonicalRoot
	for i := 0; i < len(parts)-1; i++ {
		curr = filepath.Join(curr, parts[i])
		info, lerr := os.Lstat(curr)
		if lerr != nil {
			return lerr
		}
		if isSymlinkOrReparsePoint(info) {
			if _, _, symErr := resolveContainedSymlink(canonicalRoot, curr, filepath.ToSlash(filepath.Join(parts[:i+1]...))); symErr != nil {
				return symErr
			}
		}
	}
	return nil
}

func isSymlinkOrReparsePoint(info os.FileInfo) bool {
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	return runtime.GOOS == "windows" && info.Mode()&os.ModeIrregular != 0
}

func isPathWithinRoot(canonicalRoot, candidate string) bool {
	if runtime.GOOS == "windows" {
		rootVol := filepath.VolumeName(canonicalRoot)
		candVol := filepath.VolumeName(candidate)
		if !strings.EqualFold(rootVol, candVol) {
			return false
		}
	}
	rel, err := filepath.Rel(canonicalRoot, candidate)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." {
		return false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

func hashFileStreaming(ctx context.Context, path string, buf []byte) (string, int64, error) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	var total int64
	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", 0, ctxErr
		}
		n, readErr := f.Read(buf)
		if n > 0 {
			if _, werr := h.Write(buf[:n]); werr != nil {
				return "", 0, werr
			}
			total += int64(n)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return "", 0, readErr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

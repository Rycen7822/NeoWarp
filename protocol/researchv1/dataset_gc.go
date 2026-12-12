package researchv1

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Dataset manifest and checkpoint GC errors.
var (
	ErrInvalidDatasetManifest = errors.New("researchv1: invalid dataset manifest")
	ErrInvalidCheckpointGC    = errors.New("researchv1: invalid checkpoint gc contract")
)

// External read-only dataset invariants.
const (
	DatasetAccessModeReadOnly      = "read_only"
	DatasetMaterializationZeroCopy = "zero_copy"
)

// DatasetFileChecksum records one file's relative path, byte length, and
// SHA-256 checksum inside an external read-only dataset manifest. No raw
// dataset bytes are ever copied or embedded.
type DatasetFileChecksum struct {
	RelPath   string `json:"rel_path"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// Validate checks that RelPath is relative without traversal and SHA256 is valid.
func (f DatasetFileChecksum) Validate() error {
	if err := validateRelativeManifestPath(f.RelPath); err != nil {
		return err
	}
	if f.SizeBytes < 0 {
		return fmt.Errorf("%w: file %q size_bytes must be >= 0", ErrInvalidDatasetManifest, f.RelPath)
	}
	if !isValidSHA256Hex(f.SHA256) {
		return fmt.Errorf("%w: file %q sha256 must be 64 lowercase hex chars", ErrInvalidDatasetManifest, f.RelPath)
	}
	return nil
}

// DatasetManifest freezes the external read-only dataset reference contract.
// NeoWarp stores only the external path and SHA-256 manifest checksum (zero copy).
type DatasetManifest struct {
	Version         uint8                 `json:"version"`
	SchemaVersion   string                `json:"schema_version"`
	DatasetID       string                `json:"dataset_id"`
	Name            string                `json:"name"`
	RootPath        string                `json:"root_path"`
	AccessMode      string                `json:"access_mode"`
	Materialization string                `json:"materialization"`
	ManifestSHA256  string                `json:"manifest_sha256"`
	FileCount       int64                 `json:"file_count"`
	TotalBytes      int64                 `json:"total_bytes"`
	Entries         []DatasetFileChecksum `json:"entries,omitempty"`
	VerifiedAt      time.Time             `json:"verified_at"`
}

// ComputeManifestSHA256 returns the deterministic lowercase hex SHA-256 over
// the canonical sorted list of dataset file checksums.
func ComputeManifestSHA256(entries []DatasetFileChecksum) string {
	sorted := make([]DatasetFileChecksum, len(entries))
	copy(sorted, entries)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].RelPath < sorted[j].RelPath
	})
	h := sha256.New()
	for _, e := range sorted {
		_, _ = h.Write([]byte(e.RelPath))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(strconv.FormatInt(e.SizeBytes, 10)))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(e.SHA256))
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Validate enforces read-only, zero-copy, path safety, and manifest checksum
// consistency.
func (m DatasetManifest) Validate() error {
	if m.Version != Version1 {
		return fmt.Errorf("%w: unsupported version %d", ErrInvalidDatasetManifest, m.Version)
	}
	if m.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version %q", ErrInvalidDatasetManifest, m.SchemaVersion)
	}
	if strings.TrimSpace(m.DatasetID) == "" {
		return fmt.Errorf("%w: dataset_id is required", ErrInvalidDatasetManifest)
	}
	if strings.TrimSpace(m.Name) == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidDatasetManifest)
	}
	if err := validateAbsoluteRootPath(m.RootPath); err != nil {
		return err
	}
	if m.AccessMode != DatasetAccessModeReadOnly {
		return fmt.Errorf("%w: access_mode must be %q", ErrInvalidDatasetManifest, DatasetAccessModeReadOnly)
	}
	if m.Materialization != DatasetMaterializationZeroCopy {
		return fmt.Errorf("%w: materialization must be %q", ErrInvalidDatasetManifest, DatasetMaterializationZeroCopy)
	}
	if !isValidSHA256Hex(m.ManifestSHA256) {
		return fmt.Errorf("%w: manifest_sha256 must be 64 lowercase hex chars", ErrInvalidDatasetManifest)
	}
	if m.FileCount < 0 || m.TotalBytes < 0 {
		return fmt.Errorf("%w: file_count and total_bytes must be >= 0", ErrInvalidDatasetManifest)
	}
	if len(m.Entries) > 0 {
		seen := make(map[string]struct{}, len(m.Entries))
		var sumBytes int64
		for _, e := range m.Entries {
			if err := e.Validate(); err != nil {
				return err
			}
			if _, dup := seen[e.RelPath]; dup {
				return fmt.Errorf("%w: duplicate entry %q", ErrInvalidDatasetManifest, e.RelPath)
			}
			seen[e.RelPath] = struct{}{}
			sumBytes += e.SizeBytes
		}
		if m.FileCount != int64(len(m.Entries)) {
			return fmt.Errorf("%w: file_count %d != len(entries) %d", ErrInvalidDatasetManifest, m.FileCount, len(m.Entries))
		}
		if m.TotalBytes != sumBytes {
			return fmt.Errorf("%w: total_bytes %d != sum(entries) %d", ErrInvalidDatasetManifest, m.TotalBytes, sumBytes)
		}
		want := ComputeManifestSHA256(m.Entries)
		if m.ManifestSHA256 != want {
			return fmt.Errorf("%w: manifest_sha256 mismatch: got %s want %s", ErrInvalidDatasetManifest, m.ManifestSHA256, want)
		}
	}
	return nil
}

// CheckpointRetentionMode defines how bounded checkpoint GC selects survivors.
type CheckpointRetentionMode string

const (
	// RetentionBestAndLast retains the single best metric checkpoint plus the
	// most recent checkpoint (the default bounded policy).
	RetentionBestAndLast CheckpointRetentionMode = "best_and_last"
	// RetentionBestKAndLast retains the top-K best metric checkpoints plus the
	// last-M checkpoints within configured storage bounds.
	RetentionBestKAndLast CheckpointRetentionMode = "best_k_and_last"
)

// Valid reports whether m is a supported checkpoint retention mode.
func (m CheckpointRetentionMode) Valid() bool {
	return m == RetentionBestAndLast || m == RetentionBestKAndLast
}

// Default bounded checkpoint GC limits.
const (
	DefaultCheckpointMaxTotalBytes int64 = 10 << 30 // 10 GiB
	DefaultCheckpointMaxCount      int   = 16
)

// CheckpointGCPolicy configures bounded checkpoint garbage collection.
// By default it retains only best + last checkpoints (plus pinned checkpoints)
// and emits an immutable CheckpointGCAuditEvent for every pruning pass.
type CheckpointGCPolicy struct {
	Mode           CheckpointRetentionMode `json:"mode"`
	KeepBest       int                     `json:"keep_best"`
	KeepLast       int                     `json:"keep_last"`
	MaxTotalBytes  int64                   `json:"max_total_bytes"`
	MaxCheckpoints int                     `json:"max_checkpoints"`
	MetricName     string                  `json:"metric_name"`
	HigherIsBetter bool                    `json:"higher_is_better"`
	ProtectPinned  bool                    `json:"protect_pinned"`
}

// DefaultCheckpointGCPolicy returns the default bounded `best + last` policy.
func DefaultCheckpointGCPolicy(metricName string, higherIsBetter bool) CheckpointGCPolicy {
	return CheckpointGCPolicy{
		Mode:           RetentionBestAndLast,
		KeepBest:       1,
		KeepLast:       1,
		MaxTotalBytes:  DefaultCheckpointMaxTotalBytes,
		MaxCheckpoints: DefaultCheckpointMaxCount,
		MetricName:     metricName,
		HigherIsBetter: higherIsBetter,
		ProtectPinned:  true,
	}
}

// Validate checks bounded retention limits and mode consistency.
func (p CheckpointGCPolicy) Validate() error {
	if !p.Mode.Valid() {
		return fmt.Errorf("%w: unsupported mode %q", ErrInvalidCheckpointGC, p.Mode)
	}
	if p.KeepBest < 1 {
		return fmt.Errorf("%w: keep_best must be >= 1", ErrInvalidCheckpointGC)
	}
	if p.KeepLast < 1 {
		return fmt.Errorf("%w: keep_last must be >= 1", ErrInvalidCheckpointGC)
	}
	if p.Mode == RetentionBestAndLast && (p.KeepBest != 1 || p.KeepLast != 1) {
		return fmt.Errorf("%w: %s requires keep_best=1 and keep_last=1", ErrInvalidCheckpointGC, RetentionBestAndLast)
	}
	if p.MaxTotalBytes <= 0 {
		return fmt.Errorf("%w: max_total_bytes must be > 0", ErrInvalidCheckpointGC)
	}
	if p.MaxCheckpoints < p.KeepBest+p.KeepLast {
		return fmt.Errorf("%w: max_checkpoints %d < keep_best+keep_last (%d)", ErrInvalidCheckpointGC, p.MaxCheckpoints, p.KeepBest+p.KeepLast)
	}
	if strings.TrimSpace(p.MetricName) == "" {
		return fmt.Errorf("%w: metric_name is required", ErrInvalidCheckpointGC)
	}
	return nil
}

// CheckpointRecord represents one persisted training/experiment checkpoint
// eligible for bounded GC evaluation.
type CheckpointRecord struct {
	CheckpointID string    `json:"checkpoint_id"`
	RunID        string    `json:"run_id"`
	Step         int64     `json:"step"`
	Path         string    `json:"path"`
	SHA256       string    `json:"sha256"`
	SizeBytes    int64     `json:"size_bytes"`
	MetricValue  *float64  `json:"metric_value,omitempty"`
	Pinned       bool      `json:"pinned,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// Validate checks checkpoint identity, path safety, checksum, and size.
func (r CheckpointRecord) Validate() error {
	if strings.TrimSpace(r.CheckpointID) == "" {
		return fmt.Errorf("%w: checkpoint_id is required", ErrInvalidCheckpointGC)
	}
	if strings.TrimSpace(r.RunID) == "" {
		return fmt.Errorf("%w: checkpoint %q run_id is required", ErrInvalidCheckpointGC, r.CheckpointID)
	}
	if r.Step < 0 {
		return fmt.Errorf("%w: checkpoint %q step must be >= 0", ErrInvalidCheckpointGC, r.CheckpointID)
	}
	if err := validateSafeArtifactPath(r.Path); err != nil {
		return fmt.Errorf("%w: checkpoint %q: %v", ErrInvalidCheckpointGC, r.CheckpointID, err)
	}
	if !isValidSHA256Hex(r.SHA256) {
		return fmt.Errorf("%w: checkpoint %q sha256 must be 64 lowercase hex chars", ErrInvalidCheckpointGC, r.CheckpointID)
	}
	if r.SizeBytes < 0 {
		return fmt.Errorf("%w: checkpoint %q size_bytes must be >= 0", ErrInvalidCheckpointGC, r.CheckpointID)
	}
	if r.MetricValue != nil && !isFinite(*r.MetricValue) {
		return fmt.Errorf("%w: checkpoint %q metric_value must be finite", ErrInvalidCheckpointGC, r.CheckpointID)
	}
	return nil
}

// CheckpointGCPlan is the deterministic output of evaluating a CheckpointGCPolicy.
type CheckpointGCPlan struct {
	KeepIDs        []string `json:"keep_ids"`
	PruneIDs       []string `json:"prune_ids"`
	RetainedBytes  int64    `json:"retained_bytes"`
	ReclaimedBytes int64    `json:"reclaimed_bytes"`
}

// PlanCheckpointGC deterministically partitions checkpoints into kept and pruned
// sets according to policy (protecting best + last, and pinned when enabled).
func PlanCheckpointGC(policy CheckpointGCPolicy, records []CheckpointRecord) (CheckpointGCPlan, error) {
	if err := policy.Validate(); err != nil {
		return CheckpointGCPlan{}, err
	}
	seen := make(map[string]struct{}, len(records))
	for _, rec := range records {
		if err := rec.Validate(); err != nil {
			return CheckpointGCPlan{}, err
		}
		if _, dup := seen[rec.CheckpointID]; dup {
			return CheckpointGCPlan{}, fmt.Errorf("%w: duplicate checkpoint_id %q", ErrInvalidCheckpointGC, rec.CheckpointID)
		}
		seen[rec.CheckpointID] = struct{}{}
	}

	keep := make(map[string]struct{})

	// 1. Protect pinned checkpoints if policy allows.
	if policy.ProtectPinned {
		for _, rec := range records {
			if rec.Pinned {
				keep[rec.CheckpointID] = struct{}{}
			}
		}
	}

	// 2. Protect last-K checkpoints by Step (tie-break CreatedAt, then ID).
	byRecency := append([]CheckpointRecord(nil), records...)
	sort.Slice(byRecency, func(i, j int) bool {
		if byRecency[i].Step != byRecency[j].Step {
			return byRecency[i].Step > byRecency[j].Step
		}
		if !byRecency[i].CreatedAt.Equal(byRecency[j].CreatedAt) {
			return byRecency[i].CreatedAt.After(byRecency[j].CreatedAt)
		}
		return byRecency[i].CheckpointID > byRecency[j].CheckpointID
	})
	for i := 0; i < len(byRecency) && i < policy.KeepLast; i++ {
		keep[byRecency[i].CheckpointID] = struct{}{}
	}

	// 3. Protect best-K checkpoints among those with a finite MetricValue.
	var scored []CheckpointRecord
	for _, rec := range records {
		if rec.MetricValue != nil {
			scored = append(scored, rec)
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		a, b := *scored[i].MetricValue, *scored[j].MetricValue
		if a != b {
			if policy.HigherIsBetter {
				return a > b
			}
			return a < b
		}
		if scored[i].Step != scored[j].Step {
			return scored[i].Step > scored[j].Step
		}
		return scored[i].CheckpointID < scored[j].CheckpointID
	})
	for i := 0; i < len(scored) && i < policy.KeepBest; i++ {
		keep[scored[i].CheckpointID] = struct{}{}
	}

	var plan CheckpointGCPlan
	for _, rec := range records {
		if _, ok := keep[rec.CheckpointID]; ok {
			plan.KeepIDs = append(plan.KeepIDs, rec.CheckpointID)
			plan.RetainedBytes += rec.SizeBytes
		} else {
			plan.PruneIDs = append(plan.PruneIDs, rec.CheckpointID)
			plan.ReclaimedBytes += rec.SizeBytes
		}
	}
	sort.Strings(plan.KeepIDs)
	sort.Strings(plan.PruneIDs)
	return plan, nil
}

// CheckpointGCAuditEvent is persisted whenever bounded checkpoint GC runs.
type CheckpointGCAuditEvent struct {
	Version             uint8                   `json:"version"`
	SchemaVersion       string                  `json:"schema_version"`
	EventID             string                  `json:"event_id"`
	RunID               string                  `json:"run_id"`
	PolicyMode          CheckpointRetentionMode `json:"policy_mode"`
	KeptCheckpointIDs   []string                `json:"kept_checkpoint_ids"`
	PrunedCheckpointIDs []string                `json:"pruned_checkpoint_ids"`
	RetainedBytes       int64                   `json:"retained_bytes"`
	ReclaimedBytes      int64                   `json:"reclaimed_bytes"`
	Reason              string                  `json:"reason"`
	DryRun              bool                    `json:"dry_run,omitempty"`
	OccurredAt          time.Time               `json:"occurred_at"`
}

// Validate checks audit event completeness and ensures kept/pruned sets are disjoint.
func (e CheckpointGCAuditEvent) Validate() error {
	if e.Version != Version1 {
		return fmt.Errorf("%w: unsupported version %d", ErrInvalidCheckpointGC, e.Version)
	}
	if e.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version %q", ErrInvalidCheckpointGC, e.SchemaVersion)
	}
	if strings.TrimSpace(e.EventID) == "" {
		return fmt.Errorf("%w: audit event_id is required", ErrInvalidCheckpointGC)
	}
	if strings.TrimSpace(e.RunID) == "" {
		return fmt.Errorf("%w: audit run_id is required", ErrInvalidCheckpointGC)
	}
	if !e.PolicyMode.Valid() {
		return fmt.Errorf("%w: audit policy_mode %q is invalid", ErrInvalidCheckpointGC, e.PolicyMode)
	}
	if e.RetainedBytes < 0 || e.ReclaimedBytes < 0 {
		return fmt.Errorf("%w: audit byte counts must be >= 0", ErrInvalidCheckpointGC)
	}
	if strings.TrimSpace(e.Reason) == "" {
		return fmt.Errorf("%w: audit reason is required", ErrInvalidCheckpointGC)
	}
	if e.OccurredAt.IsZero() {
		return fmt.Errorf("%w: audit occurred_at is required", ErrInvalidCheckpointGC)
	}
	kept := make(map[string]struct{}, len(e.KeptCheckpointIDs))
	for _, id := range e.KeptCheckpointIDs {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("%w: empty kept checkpoint id", ErrInvalidCheckpointGC)
		}
		kept[id] = struct{}{}
	}
	for _, id := range e.PrunedCheckpointIDs {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("%w: empty pruned checkpoint id", ErrInvalidCheckpointGC)
		}
		if _, overlap := kept[id]; overlap {
			return fmt.Errorf("%w: checkpoint %q appears in both kept and pruned sets", ErrInvalidCheckpointGC, id)
		}
	}
	return nil
}

func validateAbsoluteRootPath(p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("%w: root_path is required", ErrInvalidDatasetManifest)
	}
	if strings.ContainsAny(p, "\x00\r\n") {
		return fmt.Errorf("%w: root_path contains control characters", ErrInvalidDatasetManifest)
	}
	norm := strings.ReplaceAll(p, `\`, "/")
	isAbsUnix := strings.HasPrefix(norm, "/")
	isAbsWin := len(norm) >= 3 &&
		((norm[0] >= 'A' && norm[0] <= 'Z') || (norm[0] >= 'a' && norm[0] <= 'z')) &&
		norm[1] == ':' && norm[2] == '/'
	if !isAbsUnix && !isAbsWin {
		return fmt.Errorf("%w: root_path %q must be absolute", ErrInvalidDatasetManifest, p)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: root_path %q must not contain traversal", ErrInvalidDatasetManifest, p)
		}
	}
	return nil
}

func validateRelativeManifestPath(p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("%w: rel_path is required", ErrInvalidDatasetManifest)
	}
	if strings.ContainsAny(p, "\x00\r\n\\") {
		return fmt.Errorf("%w: rel_path %q must use forward slashes without control chars", ErrInvalidDatasetManifest, p)
	}
	if strings.HasPrefix(p, "/") || (len(p) >= 2 && p[1] == ':') {
		return fmt.Errorf("%w: rel_path %q must be relative", ErrInvalidDatasetManifest, p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: rel_path %q contains invalid segment %q", ErrInvalidDatasetManifest, p, seg)
		}
	}
	return nil
}

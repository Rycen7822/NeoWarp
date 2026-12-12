package domain

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Vibe Research constants and defaults (ADE §8.1).
const (
	ExpRefPrefix          = "refs/neowarp/exp/"
	CheckpointBestAndLast = "best+last"
	CheckpointLastOnly    = "last"
	CheckpointBestOnly    = "best"
	CheckpointNone        = "none"
)

// Sentinel errors for the first-class Vibe Research chain.
var (
	ErrInvalidResearchEntity    = errors.New("domain: invalid research entity")
	ErrDirtyPatchRejected       = errors.New("domain: bare dirty patch rejected; use clean worktree or exp ref")
	ErrInvalidSnapshotRef       = errors.New("domain: invalid experiment snapshot ref")
	ErrInvalidDatasetRef        = errors.New("domain: invalid read-only dataset reference")
	ErrMissingRunReference      = errors.New("domain: conclusion must reference real run(s)")
	ErrMissingArtifactReference = errors.New("domain: conclusion must reference real artifact(s)")
	ErrInvalidConclusion        = errors.New("domain: invalid research conclusion")
)

// ResearchQuestion is the root entity of a Vibe Research chain (ADE §8.1).
type ResearchQuestion struct {
	QuestionID string    `json:"question_id"`
	GoalID     string    `json:"goal_id"`
	Title      string    `json:"title"`
	Statement  string    `json:"statement"`
	CreatedAt  time.Time `json:"created_at"`
}

// Validate checks ResearchQuestion invariants.
func (q ResearchQuestion) Validate() error {
	if strings.TrimSpace(q.QuestionID) == "" {
		return fmt.Errorf("%w: question_id is required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(q.GoalID) == "" {
		return fmt.Errorf("%w: goal_id is required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(q.Title) == "" || strings.TrimSpace(q.Statement) == "" {
		return fmt.Errorf("%w: title and statement are required", ErrInvalidResearchEntity)
	}
	return nil
}

// Hypothesis states a falsifiable claim derived from a ResearchQuestion.
type Hypothesis struct {
	HypothesisID string    `json:"hypothesis_id"`
	QuestionID   string    `json:"question_id"`
	Statement    string    `json:"statement"`
	BaselineRef  string    `json:"baseline_ref,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// Validate checks Hypothesis invariants.
func (h Hypothesis) Validate() error {
	if strings.TrimSpace(h.HypothesisID) == "" {
		return fmt.Errorf("%w: hypothesis_id is required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(h.QuestionID) == "" {
		return fmt.Errorf("%w: question_id is required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(h.Statement) == "" {
		return fmt.Errorf("%w: statement is required", ErrInvalidResearchEntity)
	}
	return nil
}

// SnapshotMode specifies how experiment code is frozen for reproducibility.
// SnapshotDirtyPatch exists explicitly so callers passing a bare dirty patch
// are rejected with ErrDirtyPatchRejected (ADE §8.1).
type SnapshotMode string

const (
	SnapshotCleanWorktree SnapshotMode = "clean_worktree"
	SnapshotExpRef        SnapshotMode = "exp_ref"
	SnapshotDirtyPatch    SnapshotMode = "dirty_patch"
)

// ExpSnapshotRef formats the canonical isolated Git ref for runID.
func ExpSnapshotRef(runID string) (string, error) {
	trimmed := strings.TrimSpace(runID)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n/") || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("%w: invalid run_id %q", ErrInvalidSnapshotRef, runID)
	}
	return ExpRefPrefix + trimmed, nil
}

// CodeSnapshot identifies a reproducible code state: either a clean worktree
// commit or an isolated refs/neowarp/exp/<run_id> snapshot ref.
type CodeSnapshot struct {
	Mode      SnapshotMode `json:"mode"`
	CommitSHA string       `json:"commit_sha,omitempty"`
	Ref       string       `json:"ref,omitempty"`
	Dirty     bool         `json:"dirty,omitempty"`
}

// Validate rejects bare dirty patches and enforces clean worktree or
// refs/neowarp/exp/<run_id> provenance.
func (s CodeSnapshot) Validate() error {
	switch s.Mode {
	case SnapshotDirtyPatch:
		return ErrDirtyPatchRejected
	case SnapshotCleanWorktree:
		if s.Dirty {
			return fmt.Errorf("%w: clean_worktree cannot have uncommitted dirty changes", ErrDirtyPatchRejected)
		}
		if strings.TrimSpace(s.CommitSHA) == "" && strings.TrimSpace(s.Ref) == "" {
			return fmt.Errorf("%w: clean_worktree requires commit_sha or ref", ErrInvalidSnapshotRef)
		}
		return nil
	case SnapshotExpRef:
		if s.Dirty {
			return fmt.Errorf("%w: exp_ref snapshot must be committed cleanly", ErrDirtyPatchRejected)
		}
		if !strings.HasPrefix(s.Ref, ExpRefPrefix) {
			return fmt.Errorf("%w: ref %q must have prefix %q", ErrInvalidSnapshotRef, s.Ref, ExpRefPrefix)
		}
		suffix := strings.TrimPrefix(s.Ref, ExpRefPrefix)
		if suffix == "" || strings.ContainsAny(suffix, " \t\r\n/") || strings.Contains(suffix, "..") {
			return fmt.Errorf("%w: invalid exp ref suffix in %q", ErrInvalidSnapshotRef, s.Ref)
		}
		return nil
	default:
		return fmt.Errorf("%w: unknown snapshot mode %q", ErrInvalidSnapshotRef, s.Mode)
	}
}

// EnvFingerprint captures interpreter, package freeze hash, and GPU stack
// versions without forcing full environment reinstallation (ADE §8.1).
type EnvFingerprint struct {
	InterpreterPath    string `json:"interpreter_path"`
	VenvOrConda        string `json:"venv_or_conda,omitempty"`
	PackagesFreezeHash string `json:"packages_freeze_hash"`
	PackagesLockRef    string `json:"packages_lock_ref,omitempty"`
	CUDAVersion        string `json:"cuda_version,omitempty"`
	CuDNNVersion       string `json:"cudnn_version,omitempty"`
	DriverVersion      string `json:"driver_version,omitempty"`
}

// Validate checks required environment provenance fields.
func (e EnvFingerprint) Validate() error {
	if strings.TrimSpace(e.InterpreterPath) == "" {
		return fmt.Errorf("%w: env.interpreter_path is required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(e.PackagesFreezeHash) == "" {
		return fmt.Errorf("%w: env.packages_freeze_hash is required", ErrInvalidResearchEntity)
	}
	return nil
}

// DatasetRef references an external read-only dataset by path and manifest
// checksum; NeoWarp never copies external datasets (ADE §8.1).
type DatasetRef struct {
	DatasetID        string `json:"dataset_id"`
	Path             string `json:"path"`
	ManifestChecksum string `json:"manifest_checksum"`
	ReadOnly         bool   `json:"read_only"`
}

// Validate ensures the dataset reference is read-only with path and checksum.
func (d DatasetRef) Validate() error {
	if !d.ReadOnly {
		return fmt.Errorf("%w: dataset %q must be read_only=true", ErrInvalidDatasetRef, d.DatasetID)
	}
	if strings.TrimSpace(d.Path) == "" {
		return fmt.Errorf("%w: dataset path is required", ErrInvalidDatasetRef)
	}
	if strings.TrimSpace(d.ManifestChecksum) == "" {
		return fmt.Errorf("%w: dataset manifest_checksum is required", ErrInvalidDatasetRef)
	}
	return nil
}

// CheckpointPolicy defines bounded training checkpoint eviction (default
// "best+last" per ADE §8.1).
type CheckpointPolicy struct {
	Mode           string `json:"mode"`
	MaxCheckpoints int    `json:"max_checkpoints,omitempty"`
	MaxTotalBytes  int64  `json:"max_total_bytes,omitempty"`
}

// DefaultCheckpointPolicy returns the default bounded "best+last" policy.
func DefaultCheckpointPolicy() CheckpointPolicy {
	return CheckpointPolicy{
		Mode:           CheckpointBestAndLast,
		MaxCheckpoints: 2,
	}
}

// Normalize fills in the default "best+last" mode when Mode is empty.
func (p CheckpointPolicy) Normalize() CheckpointPolicy {
	if strings.TrimSpace(p.Mode) == "" {
		p.Mode = CheckpointBestAndLast
		if p.MaxCheckpoints == 0 {
			p.MaxCheckpoints = 2
		}
	}
	return p
}

// Validate verifies supported checkpoint retention modes and non-negative bounds.
func (p CheckpointPolicy) Validate() error {
	norm := p.Normalize()
	switch norm.Mode {
	case CheckpointBestAndLast, CheckpointLastOnly, CheckpointBestOnly, CheckpointNone:
	default:
		return fmt.Errorf("%w: invalid checkpoint policy mode %q", ErrInvalidResearchEntity, norm.Mode)
	}
	if norm.MaxCheckpoints < 0 || norm.MaxTotalBytes < 0 {
		return fmt.Errorf("%w: checkpoint limits must be non-negative", ErrInvalidResearchEntity)
	}
	return nil
}

// ExperimentSpec freezes the required contract for a controlled Vibe Research
// experiment (ADE §8.1).
type ExperimentSpec struct {
	SpecID                string           `json:"spec_id"`
	GoalID                string           `json:"goal_id"`
	QuestionID            string           `json:"question_id"`
	HypothesisID          string           `json:"hypothesis_id"`
	ControlledVariable    string           `json:"controlled_variable"`
	FalsificationCriteria string           `json:"falsification_criteria"`
	StopRule              string           `json:"stop_rule"`
	Snapshot              CodeSnapshot     `json:"snapshot"`
	Env                   EnvFingerprint   `json:"env"`
	Datasets              []DatasetRef     `json:"datasets,omitempty"`
	Checkpoints           CheckpointPolicy `json:"checkpoints"`
	Command               []string         `json:"command"`
	CreatedAt             time.Time        `json:"created_at"`
}

// Validate checks every mandatory ExperimentSpec contract clause.
func (s ExperimentSpec) Validate() error {
	if strings.TrimSpace(s.SpecID) == "" || strings.TrimSpace(s.GoalID) == "" {
		return fmt.Errorf("%w: spec_id and goal_id are required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(s.QuestionID) == "" || strings.TrimSpace(s.HypothesisID) == "" {
		return fmt.Errorf("%w: question_id and hypothesis_id are required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(s.ControlledVariable) == "" {
		return fmt.Errorf("%w: controlled_variable is required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(s.FalsificationCriteria) == "" {
		return fmt.Errorf("%w: falsification_criteria is required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(s.StopRule) == "" {
		return fmt.Errorf("%w: stop_rule is required", ErrInvalidResearchEntity)
	}
	if err := s.Snapshot.Validate(); err != nil {
		return err
	}
	if err := s.Env.Validate(); err != nil {
		return err
	}
	for _, ds := range s.Datasets {
		if err := ds.Validate(); err != nil {
			return err
		}
	}
	if err := s.Checkpoints.Validate(); err != nil {
		return err
	}
	if len(s.Command) == 0 || strings.TrimSpace(s.Command[0]) == "" {
		return fmt.Errorf("%w: command argv is required", ErrInvalidResearchEntity)
	}
	return nil
}

// AnomalyFlag explicitly flags objective experiment integrity problems (ADE §8.1).
type AnomalyFlag string

const (
	AnomalyAbnormalExit      AnomalyFlag = "AbnormalExit"
	AnomalyMissingFile       AnomalyFlag = "MissingFile"
	AnomalyNaNMetric         AnomalyFlag = "NaNMetric"
	AnomalyDataLeakageFailed AnomalyFlag = "DataLeakageFailed"
)

// AllAnomalyFlags returns all 4 canonical anomaly flags.
func AllAnomalyFlags() []AnomalyFlag {
	return []AnomalyFlag{
		AnomalyAbnormalExit,
		AnomalyMissingFile,
		AnomalyNaNMetric,
		AnomalyDataLeakageFailed,
	}
}

// Valid reports whether f is one of the 4 canonical anomaly flags.
func (f AnomalyFlag) Valid() bool {
	switch f {
	case AnomalyAbnormalExit, AnomalyMissingFile, AnomalyNaNMetric, AnomalyDataLeakageFailed:
		return true
	}
	return false
}

// ResearchRunStatus records run outcome; failed, negative, and aborted runs
// are preserved permanently (ADE §8.1).
type ResearchRunStatus string

const (
	RunQueued    ResearchRunStatus = "queued"
	RunRunning   ResearchRunStatus = "running"
	RunSucceeded ResearchRunStatus = "succeeded"
	RunFailed    ResearchRunStatus = "failed"
	RunAborted   ResearchRunStatus = "aborted"
	RunNegative  ResearchRunStatus = "negative"
)

// Valid reports whether s is a recognized ResearchRunStatus.
func (s ResearchRunStatus) Valid() bool {
	switch s {
	case RunQueued, RunRunning, RunSucceeded, RunFailed, RunAborted, RunNegative:
		return true
	}
	return false
}

// ResearchRun records one concrete execution of an ExperimentSpec.
type ResearchRun struct {
	RunID            string            `json:"run_id"`
	SpecID           string            `json:"spec_id"`
	TaskID           string            `json:"task_id,omitempty"`
	Status           ResearchRunStatus `json:"status"`
	IsBaseline       bool              `json:"is_baseline,omitempty"`
	Snapshot         CodeSnapshot      `json:"snapshot"`
	Env              EnvFingerprint    `json:"env"`
	ExitCode         *int              `json:"exit_code,omitempty"`
	AnomalyFlags     []AnomalyFlag     `json:"anomaly_flags,omitempty"`
	ReproduceCommand string            `json:"reproduce_command,omitempty"`
	StartedAt        time.Time         `json:"started_at"`
	FinishedAt       *time.Time        `json:"finished_at,omitempty"`
}

// Validate checks ResearchRun provenance invariants.
func (r ResearchRun) Validate() error {
	if strings.TrimSpace(r.RunID) == "" || strings.TrimSpace(r.SpecID) == "" {
		return fmt.Errorf("%w: run_id and spec_id are required", ErrInvalidResearchEntity)
	}
	if !r.Status.Valid() {
		return fmt.Errorf("%w: invalid run status %q", ErrInvalidResearchEntity, r.Status)
	}
	if err := r.Snapshot.Validate(); err != nil {
		return err
	}
	if err := r.Env.Validate(); err != nil {
		return err
	}
	for _, f := range r.AnomalyFlags {
		if !f.Valid() {
			return fmt.Errorf("%w: unknown anomaly flag %q", ErrInvalidResearchEntity, f)
		}
	}
	return nil
}

// HasAnomaly reports whether flag is recorded on r.
func (r ResearchRun) HasAnomaly(flag AnomalyFlag) bool {
	for _, f := range r.AnomalyFlags {
		if f == flag {
			return true
		}
	}
	return false
}

// AddAnomaly appends flag if valid and not already present.
func (r *ResearchRun) AddAnomaly(flag AnomalyFlag) error {
	if !flag.Valid() {
		return fmt.Errorf("%w: unknown anomaly flag %q", ErrInvalidResearchEntity, flag)
	}
	if !r.HasAnomaly(flag) {
		r.AnomalyFlags = append(r.AnomalyFlags, flag)
	}
	return nil
}

// MetricSource records how a MetricSample was ingested (ADE §8.1).
type MetricSource string

const (
	MetricSourceJSONL       MetricSource = "metrics_jsonl"
	MetricSourceSummary     MetricSource = "summary_json"
	MetricSourceStdoutRegex MetricSource = "stdout_regex"
)

// Valid reports whether s is a supported metric ingestion source.
func (s MetricSource) Valid() bool {
	switch s {
	case MetricSourceJSONL, MetricSourceSummary, MetricSourceStdoutRegex:
		return true
	}
	return false
}

// MetricSample is one structured metric observation recorded by a run.
type MetricSample struct {
	RunID      string       `json:"run_id"`
	ArtifactID string       `json:"artifact_id,omitempty"`
	Name       string       `json:"name"`
	Step       int64        `json:"step"`
	Value      float64      `json:"value"`
	IsNaN      bool         `json:"is_nan,omitempty"`
	Unit       string       `json:"unit,omitempty"`
	Source     MetricSource `json:"source"`
	RecordedAt time.Time    `json:"recorded_at"`
}

// NewMetricSample constructs a MetricSample and marks IsNaN when value is NaN
// or infinite so downstream anomaly checks flag AnomalyNaNMetric.
func NewMetricSample(
	runID, name string, step int64, value float64, source MetricSource, at time.Time,
) MetricSample {
	nonFinite := math.IsNaN(value) || math.IsInf(value, 0)
	if nonFinite {
		value = 0
	}
	return MetricSample{
		RunID:      runID,
		Name:       name,
		Step:       step,
		Value:      value,
		IsNaN:      nonFinite,
		Source:     source,
		RecordedAt: at,
	}
}

// Validate checks MetricSample invariants.
func (m MetricSample) Validate() error {
	if strings.TrimSpace(m.RunID) == "" || strings.TrimSpace(m.Name) == "" {
		return fmt.Errorf("%w: metric run_id and name are required", ErrInvalidResearchEntity)
	}
	if m.Step < 0 {
		return fmt.Errorf("%w: negative metric step %d", ErrInvalidResearchEntity, m.Step)
	}
	if !m.Source.Valid() {
		return fmt.Errorf("%w: invalid metric source %q", ErrInvalidResearchEntity, m.Source)
	}
	if !m.IsNaN && (math.IsNaN(m.Value) || math.IsInf(m.Value, 0)) {
		return fmt.Errorf("%w: non-finite metric must set is_nan=true", ErrInvalidResearchEntity)
	}
	return nil
}

// ArtifactRef identifies an immutable output artifact produced by a run.
type ArtifactRef struct {
	ArtifactID string `json:"artifact_id"`
	RunID      string `json:"run_id"`
	Kind       string `json:"kind"`
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
	SizeBytes  int64  `json:"size_bytes"`
}

// Validate checks ArtifactRef provenance fields.
func (a ArtifactRef) Validate() error {
	if strings.TrimSpace(a.ArtifactID) == "" || strings.TrimSpace(a.RunID) == "" {
		return fmt.Errorf("%w: artifact_id and run_id are required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(a.Kind) == "" || strings.TrimSpace(a.Path) == "" {
		return fmt.Errorf("%w: artifact kind and path are required", ErrInvalidResearchEntity)
	}
	if strings.TrimSpace(a.SHA256) == "" || a.SizeBytes < 0 {
		return fmt.Errorf("%w: artifact sha256 and non-negative size are required", ErrInvalidResearchEntity)
	}
	return nil
}

// Conclusion closes the Vibe Research chain. It MUST reference real runs and
// real artifacts and store ExperimentalObservation and ModelInterpretation in
// strictly separate fields (ADE §8.1).
type Conclusion struct {
	ConclusionID            string        `json:"conclusion_id"`
	QuestionID              string        `json:"question_id"`
	HypothesisID            string        `json:"hypothesis_id"`
	RunIDs                  []string      `json:"run_ids"`
	ArtifactRefs            []ArtifactRef `json:"artifact_refs"`
	ExperimentalObservation string        `json:"experimental_observation"`
	ModelInterpretation     string        `json:"model_interpretation"`
	AnomalyFlags            []AnomalyFlag `json:"anomaly_flags,omitempty"`
	Outcome                 string        `json:"outcome,omitempty"`
	CreatedAt               time.Time     `json:"created_at"`
}

// Validate checks Conclusion fields and verifies that every referenced Run and
// Artifact exists in knownRuns and knownArtifacts.
func (c Conclusion) Validate(
	knownRuns map[string]ResearchRun,
	knownArtifacts map[string]ArtifactRef,
) error {
	if strings.TrimSpace(c.ConclusionID) == "" {
		return fmt.Errorf("%w: conclusion_id is required", ErrInvalidConclusion)
	}
	if strings.TrimSpace(c.QuestionID) == "" || strings.TrimSpace(c.HypothesisID) == "" {
		return fmt.Errorf("%w: question_id and hypothesis_id are required", ErrInvalidConclusion)
	}
	if strings.TrimSpace(c.ExperimentalObservation) == "" {
		return fmt.Errorf("%w: experimental_observation is required", ErrInvalidConclusion)
	}
	if strings.TrimSpace(c.ModelInterpretation) == "" {
		return fmt.Errorf("%w: model_interpretation is required", ErrInvalidConclusion)
	}
	if len(c.RunIDs) == 0 {
		return fmt.Errorf("%w: at least one run_id is required", ErrMissingRunReference)
	}
	citedRuns := make(map[string]bool, len(c.RunIDs))
	for _, runID := range c.RunIDs {
		if _, ok := knownRuns[runID]; !ok {
			return fmt.Errorf("%w: run %q not found", ErrMissingRunReference, runID)
		}
		citedRuns[runID] = true
	}
	if len(c.ArtifactRefs) == 0 {
		return fmt.Errorf("%w: at least one artifact_ref is required", ErrMissingArtifactReference)
	}
	for _, ref := range c.ArtifactRefs {
		if err := ref.Validate(); err != nil {
			return fmt.Errorf("%w: %v", ErrMissingArtifactReference, err)
		}
		known, ok := knownArtifacts[ref.ArtifactID]
		if !ok {
			return fmt.Errorf("%w: artifact %q not found", ErrMissingArtifactReference, ref.ArtifactID)
		}
		if known.RunID != ref.RunID || !citedRuns[ref.RunID] {
			return fmt.Errorf("%w: artifact %q does not belong to cited run %q",
				ErrMissingArtifactReference, ref.ArtifactID, ref.RunID)
		}
		if known.SHA256 != ref.SHA256 {
			return fmt.Errorf("%w: artifact %q sha256 mismatch", ErrMissingArtifactReference, ref.ArtifactID)
		}
	}
	for _, f := range c.AnomalyFlags {
		if !f.Valid() {
			return fmt.Errorf("%w: unknown anomaly flag %q", ErrInvalidConclusion, f)
		}
	}
	return nil
}

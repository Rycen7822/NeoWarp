package domain

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// This file freezes the P4 immutable research provenance and literature/evidence
// graph contracts linking:
//
//	ResearchQuestion -> Hypothesis -> ExperimentSpec -> Run -> Metrics/Artifacts -> Conclusion
//
// Types in this file use Provenance* record names so they compose cleanly with
// the core Vibe Research entity types in research.go inside package domain.
//
// Core invariants enforced by this contract:
//  1. Provenance nodes and links are append-only and immutable once recorded.
//  2. New discoveries MUST open a child/new Hypothesis rather than mutating an
//     existing Hypothesis's acceptance criteria.
//  3. Failed, negative, and interrupted runs are preserved permanently.
//  4. ExperimentalObservation and ModelInterpretation are strictly separated
//     typed fields; interpretations must reference explicit observations.
//  5. Literature and internal evidence links are indexed bidirectionally.

// Provenance contract errors.
var (
	ErrInvalidProvenance              = errors.New("domain: invalid provenance record")
	ErrProvenanceImmutable            = errors.New("domain: provenance record is immutable")
	ErrAcceptanceCriteriaImmutable    = errors.New("domain: hypothesis acceptance criteria are immutable; open a child hypothesis instead")
	ErrRunPreservedPermanently        = errors.New("domain: experiment runs (including failed/negative/interrupted) are preserved permanently")
	ErrProvenanceNotFound             = errors.New("domain: provenance node not found")
	ErrObservationInterpretationMixed = errors.New("domain: observation and model interpretation boundary violated")
)

// CriterionComparator compares an observed metric value against a frozen target.
type CriterionComparator string

const (
	CompareGTE CriterionComparator = ">="
	CompareGT  CriterionComparator = ">"
	CompareLTE CriterionComparator = "<="
	CompareLT  CriterionComparator = "<"
	CompareEQ  CriterionComparator = "=="
)

// Valid reports whether c is a supported comparator.
func (c CriterionComparator) Valid() bool {
	switch c {
	case CompareGTE, CompareGT, CompareLTE, CompareLT, CompareEQ:
		return true
	}
	return false
}

// ProvenanceQuestion is the immutable ResearchQuestion root node of a
// provenance chain.
type ProvenanceQuestion struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Statement string    `json:"statement"`
	Domain    string    `json:"domain,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Validate checks ProvenanceQuestion invariants.
func (q ProvenanceQuestion) Validate() error {
	if strings.TrimSpace(q.ID) == "" {
		return fmt.Errorf("%w: research question id is required", ErrInvalidProvenance)
	}
	if strings.TrimSpace(q.Title) == "" {
		return fmt.Errorf("%w: research question %q title is required", ErrInvalidProvenance, q.ID)
	}
	if strings.TrimSpace(q.Statement) == "" {
		return fmt.Errorf("%w: research question %q statement is required", ErrInvalidProvenance, q.ID)
	}
	if q.CreatedAt.IsZero() {
		return fmt.Errorf("%w: research question %q created_at is required", ErrInvalidProvenance, q.ID)
	}
	return nil
}

// AcceptanceCriterion defines one immutable pre-registered success threshold
// attached to a ProvenanceHypothesis.
type AcceptanceCriterion struct {
	ID          string              `json:"id"`
	MetricKey   string              `json:"metric_key"`
	Comparator  CriterionComparator `json:"comparator"`
	TargetValue float64             `json:"target_value"`
	Unit        string              `json:"unit,omitempty"`
	Description string              `json:"description,omitempty"`
}

// Validate checks AcceptanceCriterion invariants.
func (c AcceptanceCriterion) Validate() error {
	if strings.TrimSpace(c.ID) == "" {
		return fmt.Errorf("%w: acceptance criterion id is required", ErrInvalidProvenance)
	}
	if strings.TrimSpace(c.MetricKey) == "" {
		return fmt.Errorf("%w: acceptance criterion %q metric_key is required", ErrInvalidProvenance, c.ID)
	}
	if !c.Comparator.Valid() {
		return fmt.Errorf("%w: acceptance criterion %q invalid comparator %q", ErrInvalidProvenance, c.ID, c.Comparator)
	}
	if math.IsNaN(c.TargetValue) || math.IsInf(c.TargetValue, 0) {
		return fmt.Errorf("%w: acceptance criterion %q target_value must be finite", ErrInvalidProvenance, c.ID)
	}
	return nil
}

// ProvenanceHypothesis states a falsifiable claim with frozen AcceptanceCriteria.
// When a new discovery arises, callers MUST open a child Hypothesis (setting
// ParentHypothesisID) via BranchProvenanceHypothesis rather than mutating
// original acceptance criteria.
type ProvenanceHypothesis struct {
	ID                 string                `json:"id"`
	QuestionID         string                `json:"question_id"`
	ParentHypothesisID string                `json:"parent_hypothesis_id,omitempty"`
	DerivedFromRunID   string                `json:"derived_from_run_id,omitempty"`
	Statement          string                `json:"statement"`
	AcceptanceCriteria []AcceptanceCriterion `json:"acceptance_criteria"`
	DiscoveryNote      string                `json:"discovery_note,omitempty"`
	CreatedAt          time.Time             `json:"created_at"`
}

// Validate checks ProvenanceHypothesis metadata and acceptance criteria.
func (h ProvenanceHypothesis) Validate() error {
	if strings.TrimSpace(h.ID) == "" {
		return fmt.Errorf("%w: hypothesis id is required", ErrInvalidProvenance)
	}
	if strings.TrimSpace(h.QuestionID) == "" {
		return fmt.Errorf("%w: hypothesis %q question_id is required", ErrInvalidProvenance, h.ID)
	}
	if h.ParentHypothesisID == h.ID {
		return fmt.Errorf("%w: hypothesis %q cannot be its own parent", ErrInvalidProvenance, h.ID)
	}
	if strings.TrimSpace(h.Statement) == "" {
		return fmt.Errorf("%w: hypothesis %q statement is required", ErrInvalidProvenance, h.ID)
	}
	if len(h.AcceptanceCriteria) == 0 {
		return fmt.Errorf("%w: hypothesis %q requires at least one acceptance criterion", ErrInvalidProvenance, h.ID)
	}
	seen := make(map[string]struct{}, len(h.AcceptanceCriteria))
	for _, c := range h.AcceptanceCriteria {
		if err := c.Validate(); err != nil {
			return err
		}
		if _, dup := seen[c.ID]; dup {
			return fmt.Errorf("%w: hypothesis %q duplicate criterion id %q", ErrInvalidProvenance, h.ID, c.ID)
		}
		seen[c.ID] = struct{}{}
	}
	if h.CreatedAt.IsZero() {
		return fmt.Errorf("%w: hypothesis %q created_at is required", ErrInvalidProvenance, h.ID)
	}
	return nil
}

// BranchProvenanceHypothesis creates a new child ProvenanceHypothesis prompted
// by a new discovery, preserving parent and its original AcceptanceCriteria
// completely untouched.
func BranchProvenanceHypothesis(
	parent ProvenanceHypothesis,
	newID string,
	statement string,
	newCriteria []AcceptanceCriterion,
	discoveryRunID string,
	discoveryNote string,
	createdAt time.Time,
) (ProvenanceHypothesis, error) {
	if err := parent.Validate(); err != nil {
		return ProvenanceHypothesis{}, err
	}
	if strings.TrimSpace(discoveryNote) == "" {
		return ProvenanceHypothesis{}, fmt.Errorf("%w: branching hypothesis requires a discovery_note", ErrInvalidProvenance)
	}
	child := ProvenanceHypothesis{
		ID:                 newID,
		QuestionID:         parent.QuestionID,
		ParentHypothesisID: parent.ID,
		DerivedFromRunID:   discoveryRunID,
		Statement:          statement,
		AcceptanceCriteria: append([]AcceptanceCriterion(nil), newCriteria...),
		DiscoveryNote:      discoveryNote,
		CreatedAt:          createdAt,
	}
	if err := child.Validate(); err != nil {
		return ProvenanceHypothesis{}, err
	}
	return child, nil
}

// ProvenanceExperimentSpec freezes the reproducible specification node used to
// test a ProvenanceHypothesis in the provenance graph.
type ProvenanceExperimentSpec struct {
	ID                string            `json:"id"`
	HypothesisID      string            `json:"hypothesis_id"`
	Title             string            `json:"title"`
	Parameters        map[string]string `json:"parameters,omitempty"`
	DatasetManifestID string            `json:"dataset_manifest_id,omitempty"`
	DatasetSHA256     string            `json:"dataset_sha256,omitempty"`
	CodeRevision      string            `json:"code_revision"`
	Seed              *int64            `json:"seed,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`
}

// Validate checks ProvenanceExperimentSpec fields and checksum format when set.
func (s ProvenanceExperimentSpec) Validate() error {
	if strings.TrimSpace(s.ID) == "" {
		return fmt.Errorf("%w: experiment spec id is required", ErrInvalidProvenance)
	}
	if strings.TrimSpace(s.HypothesisID) == "" {
		return fmt.Errorf("%w: experiment spec %q hypothesis_id is required", ErrInvalidProvenance, s.ID)
	}
	if strings.TrimSpace(s.Title) == "" {
		return fmt.Errorf("%w: experiment spec %q title is required", ErrInvalidProvenance, s.ID)
	}
	if strings.TrimSpace(s.CodeRevision) == "" {
		return fmt.Errorf("%w: experiment spec %q code_revision is required", ErrInvalidProvenance, s.ID)
	}
	if s.DatasetSHA256 != "" && !isProvenanceHexSHA256(s.DatasetSHA256) {
		return fmt.Errorf("%w: experiment spec %q dataset_sha256 must be 64 lowercase hex chars", ErrInvalidProvenance, s.ID)
	}
	if s.CreatedAt.IsZero() {
		return fmt.Errorf("%w: experiment spec %q created_at is required", ErrInvalidProvenance, s.ID)
	}
	return nil
}

// RunOutcome classifies the terminal outcome of a ProvenanceRun.
// Failed, negative, and interrupted runs are first-class permanent records.
type RunOutcome string

const (
	RunOutcomeSucceeded   RunOutcome = "succeeded"
	RunOutcomeFailed      RunOutcome = "failed"
	RunOutcomeNegative    RunOutcome = "negative"
	RunOutcomeInterrupted RunOutcome = "interrupted"
)

// Valid reports whether o is a valid terminal run outcome.
func (o RunOutcome) Valid() bool {
	switch o {
	case RunOutcomeSucceeded, RunOutcomeFailed, RunOutcomeNegative, RunOutcomeInterrupted:
		return true
	}
	return false
}

// IsNonSuccess reports whether the run is failed, negative, or interrupted.
func (o RunOutcome) IsNonSuccess() bool {
	return o == RunOutcomeFailed || o == RunOutcomeNegative || o == RunOutcomeInterrupted
}

// MetricRecord is an immutable empirical measurement emitted by a ProvenanceRun.
type MetricRecord struct {
	ID         string    `json:"id"`
	RunID      string    `json:"run_id"`
	Name       string    `json:"name"`
	Value      *float64  `json:"value,omitempty"`
	NonFinite  bool      `json:"non_finite,omitempty"`
	Unit       string    `json:"unit,omitempty"`
	Step       *int64    `json:"step,omitempty"`
	RecordedAt time.Time `json:"recorded_at"`
}

// Validate checks MetricRecord finiteness and identifiers.
func (m MetricRecord) Validate() error {
	if strings.TrimSpace(m.ID) == "" || strings.TrimSpace(m.RunID) == "" || strings.TrimSpace(m.Name) == "" {
		return fmt.Errorf("%w: metric requires id, run_id, and name", ErrInvalidProvenance)
	}
	if m.NonFinite {
		if m.Value != nil {
			return fmt.Errorf("%w: non-finite metric %q must omit numeric value", ErrInvalidProvenance, m.ID)
		}
	} else {
		if m.Value == nil || math.IsNaN(*m.Value) || math.IsInf(*m.Value, 0) {
			return fmt.Errorf("%w: finite metric %q requires finite value", ErrInvalidProvenance, m.ID)
		}
	}
	if m.RecordedAt.IsZero() {
		return fmt.Errorf("%w: metric %q recorded_at is required", ErrInvalidProvenance, m.ID)
	}
	return nil
}

// ArtifactRecord is an immutable checksummed output produced by a ProvenanceRun.
type ArtifactRecord struct {
	ID        string    `json:"id"`
	RunID     string    `json:"run_id"`
	Kind      string    `json:"kind"`
	Path      string    `json:"path"`
	SHA256    string    `json:"sha256"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
}

// Validate checks ArtifactRecord identity, checksum, and size.
func (a ArtifactRecord) Validate() error {
	if strings.TrimSpace(a.ID) == "" || strings.TrimSpace(a.RunID) == "" || strings.TrimSpace(a.Kind) == "" {
		return fmt.Errorf("%w: artifact requires id, run_id, and kind", ErrInvalidProvenance)
	}
	if strings.TrimSpace(a.Path) == "" {
		return fmt.Errorf("%w: artifact %q path is required", ErrInvalidProvenance, a.ID)
	}
	if !isProvenanceHexSHA256(a.SHA256) {
		return fmt.Errorf("%w: artifact %q sha256 must be 64 lowercase hex chars", ErrInvalidProvenance, a.ID)
	}
	if a.SizeBytes < 0 {
		return fmt.Errorf("%w: artifact %q size_bytes must be >= 0", ErrInvalidProvenance, a.ID)
	}
	if a.CreatedAt.IsZero() {
		return fmt.Errorf("%w: artifact %q created_at is required", ErrInvalidProvenance, a.ID)
	}
	return nil
}

// ProvenanceRun records one immutable execution of a ProvenanceExperimentSpec
// along with its Metrics and Artifacts. Failed, negative, and interrupted runs
// are never deleted or overwritten.
type ProvenanceRun struct {
	ID               string           `json:"id"`
	ExperimentSpecID string           `json:"experiment_spec_id"`
	HypothesisID     string           `json:"hypothesis_id"`
	Outcome          RunOutcome       `json:"outcome"`
	FailureReason    string           `json:"failure_reason,omitempty"`
	StartedAt        time.Time        `json:"started_at"`
	FinishedAt       time.Time        `json:"finished_at"`
	Metrics          []MetricRecord   `json:"metrics,omitempty"`
	Artifacts        []ArtifactRecord `json:"artifacts,omitempty"`
}

// Validate checks ProvenanceRun invariants and all child metrics and artifacts.
func (r ProvenanceRun) Validate() error {
	if strings.TrimSpace(r.ID) == "" {
		return fmt.Errorf("%w: run id is required", ErrInvalidProvenance)
	}
	if strings.TrimSpace(r.ExperimentSpecID) == "" || strings.TrimSpace(r.HypothesisID) == "" {
		return fmt.Errorf("%w: run %q requires experiment_spec_id and hypothesis_id", ErrInvalidProvenance, r.ID)
	}
	if !r.Outcome.Valid() {
		return fmt.Errorf("%w: run %q invalid outcome %q", ErrInvalidProvenance, r.ID, r.Outcome)
	}
	if (r.Outcome == RunOutcomeFailed || r.Outcome == RunOutcomeInterrupted) && strings.TrimSpace(r.FailureReason) == "" {
		return fmt.Errorf("%w: run %q with outcome %q requires failure_reason", ErrInvalidProvenance, r.ID, r.Outcome)
	}
	if r.StartedAt.IsZero() || r.FinishedAt.IsZero() || r.FinishedAt.Before(r.StartedAt) {
		return fmt.Errorf("%w: run %q has invalid timestamps", ErrInvalidProvenance, r.ID)
	}
	seenMetrics := make(map[string]struct{}, len(r.Metrics))
	for _, m := range r.Metrics {
		if err := m.Validate(); err != nil {
			return err
		}
		if m.RunID != r.ID {
			return fmt.Errorf("%w: metric %q run_id %q != run %q", ErrInvalidProvenance, m.ID, m.RunID, r.ID)
		}
		if _, dup := seenMetrics[m.ID]; dup {
			return fmt.Errorf("%w: duplicate metric id %q in run %q", ErrInvalidProvenance, m.ID, r.ID)
		}
		seenMetrics[m.ID] = struct{}{}
	}
	seenArtifacts := make(map[string]struct{}, len(r.Artifacts))
	for _, a := range r.Artifacts {
		if err := a.Validate(); err != nil {
			return err
		}
		if a.RunID != r.ID {
			return fmt.Errorf("%w: artifact %q run_id %q != run %q", ErrInvalidProvenance, a.ID, a.RunID, r.ID)
		}
		if _, dup := seenArtifacts[a.ID]; dup {
			return fmt.Errorf("%w: duplicate artifact id %q in run %q", ErrInvalidProvenance, a.ID, r.ID)
		}
		seenArtifacts[a.ID] = struct{}{}
	}
	return nil
}

// ObservationSourceKind identifies the direct empirical source of an observation.
type ObservationSourceKind string

const (
	ObservationSourceMetric   ObservationSourceKind = "metric"
	ObservationSourceArtifact ObservationSourceKind = "artifact"
	ObservationSourceLog      ObservationSourceKind = "log"
)

// Valid reports whether k is a supported empirical observation source kind.
func (k ObservationSourceKind) Valid() bool {
	return k == ObservationSourceMetric || k == ObservationSourceArtifact || k == ObservationSourceLog
}

// ExperimentalObservation records an empirical, directly measured experimental
// fact tied to specific Run/Metric/Artifact records. It is strictly separated
// from ModelInterpretation and carries no speculative reasoning fields.
type ExperimentalObservation struct {
	ID          string                `json:"id"`
	RunID       string                `json:"run_id"`
	SourceKind  ObservationSourceKind `json:"source_kind"`
	MetricIDs   []string              `json:"metric_ids,omitempty"`
	ArtifactIDs []string              `json:"artifact_ids,omitempty"`
	Fact        string                `json:"fact"`
	ObservedAt  time.Time             `json:"observed_at"`
}

// Validate ensures an observation is empirically grounded.
func (o ExperimentalObservation) Validate() error {
	if strings.TrimSpace(o.ID) == "" || strings.TrimSpace(o.RunID) == "" {
		return fmt.Errorf("%w: observation requires id and run_id", ErrInvalidProvenance)
	}
	if !o.SourceKind.Valid() {
		return fmt.Errorf("%w: observation %q invalid source_kind %q", ErrInvalidProvenance, o.ID, o.SourceKind)
	}
	if o.SourceKind == ObservationSourceMetric && len(o.MetricIDs) == 0 {
		return fmt.Errorf("%w: metric observation %q requires metric_ids", ErrInvalidProvenance, o.ID)
	}
	if o.SourceKind == ObservationSourceArtifact && len(o.ArtifactIDs) == 0 {
		return fmt.Errorf("%w: artifact observation %q requires artifact_ids", ErrInvalidProvenance, o.ID)
	}
	if strings.TrimSpace(o.Fact) == "" {
		return fmt.Errorf("%w: observation %q fact is required", ErrInvalidProvenance, o.ID)
	}
	if o.ObservedAt.IsZero() {
		return fmt.Errorf("%w: observation %q observed_at is required", ErrInvalidProvenance, o.ID)
	}
	return nil
}

// InterpretationAuthor identifies whether a ModelInterpretation came from an
// AI agent or a human researcher.
type InterpretationAuthor string

const (
	AuthorAgent InterpretationAuthor = "agent"
	AuthorHuman InterpretationAuthor = "human"
)

// Valid reports whether a is a supported interpretation author.
func (a InterpretationAuthor) Valid() bool {
	return a == AuthorAgent || a == AuthorHuman
}

// ModelInterpretation records interpretive reasoning or synthesis derived from
// one or more ExperimentalObservations. It MUST explicitly cite ObservationIDs
// and is never merged into ExperimentalObservation.
type ModelInterpretation struct {
	ID             string               `json:"id"`
	Author         InterpretationAuthor `json:"author"`
	ModelID        string               `json:"model_id,omitempty"`
	ObservationIDs []string             `json:"observation_ids"`
	Claim          string               `json:"claim"`
	Reasoning      string               `json:"reasoning"`
	Confidence     float64              `json:"confidence"`
	CreatedAt      time.Time            `json:"created_at"`
}

// Validate enforces explicit grounding in observations and valid confidence.
func (m ModelInterpretation) Validate() error {
	if strings.TrimSpace(m.ID) == "" {
		return fmt.Errorf("%w: interpretation id is required", ErrInvalidProvenance)
	}
	if !m.Author.Valid() {
		return fmt.Errorf("%w: interpretation %q invalid author %q", ErrInvalidProvenance, m.ID, m.Author)
	}
	if m.Author == AuthorAgent && strings.TrimSpace(m.ModelID) == "" {
		return fmt.Errorf("%w: agent interpretation %q requires model_id", ErrInvalidProvenance, m.ID)
	}
	if len(m.ObservationIDs) == 0 {
		return fmt.Errorf("%w: interpretation %q must cite at least one observation_id", ErrObservationInterpretationMixed, m.ID)
	}
	if strings.TrimSpace(m.Claim) == "" || strings.TrimSpace(m.Reasoning) == "" {
		return fmt.Errorf("%w: interpretation %q requires claim and reasoning", ErrInvalidProvenance, m.ID)
	}
	if math.IsNaN(m.Confidence) || math.IsInf(m.Confidence, 0) || m.Confidence < 0 || m.Confidence > 1 {
		return fmt.Errorf("%w: interpretation %q confidence must be in [0,1]", ErrInvalidProvenance, m.ID)
	}
	if m.CreatedAt.IsZero() {
		return fmt.Errorf("%w: interpretation %q created_at is required", ErrInvalidProvenance, m.ID)
	}
	return nil
}

// ConclusionVerdict summarizes the decision reached on a ProvenanceHypothesis.
type ConclusionVerdict string

const (
	VerdictSupported    ConclusionVerdict = "supported"
	VerdictRefuted      ConclusionVerdict = "refuted"
	VerdictInconclusive ConclusionVerdict = "inconclusive"
)

// Valid reports whether v is a known verdict.
func (v ConclusionVerdict) Valid() bool {
	return v == VerdictSupported || v == VerdictRefuted || v == VerdictInconclusive
}

// ProvenanceConclusion closes a provenance chain while preserving strict
// structural separation between empirical ExperimentalObservations and
// ModelInterpretations.
type ProvenanceConclusion struct {
	ID              string                    `json:"id"`
	QuestionID      string                    `json:"question_id"`
	HypothesisID    string                    `json:"hypothesis_id"`
	RunIDs          []string                  `json:"run_ids"`
	Verdict         ConclusionVerdict         `json:"verdict"`
	Observations    []ExperimentalObservation `json:"experimental_observations"`
	Interpretations []ModelInterpretation     `json:"model_interpretations,omitempty"`
	CreatedAt       time.Time                 `json:"created_at"`
}

// Validate enforces structural separation between observations and interpretations.
func (c ProvenanceConclusion) Validate() error {
	if strings.TrimSpace(c.ID) == "" || strings.TrimSpace(c.QuestionID) == "" || strings.TrimSpace(c.HypothesisID) == "" {
		return fmt.Errorf("%w: conclusion requires id, question_id, and hypothesis_id", ErrInvalidProvenance)
	}
	if len(c.RunIDs) == 0 {
		return fmt.Errorf("%w: conclusion %q requires at least one run_id", ErrInvalidProvenance, c.ID)
	}
	if !c.Verdict.Valid() {
		return fmt.Errorf("%w: conclusion %q invalid verdict %q", ErrInvalidProvenance, c.ID, c.Verdict)
	}
	if len(c.Observations) == 0 {
		return fmt.Errorf("%w: conclusion %q requires at least one experimental observation", ErrObservationInterpretationMixed, c.ID)
	}
	if c.CreatedAt.IsZero() {
		return fmt.Errorf("%w: conclusion %q created_at is required", ErrInvalidProvenance, c.ID)
	}

	runSet := make(map[string]struct{}, len(c.RunIDs))
	for _, rid := range c.RunIDs {
		if strings.TrimSpace(rid) == "" {
			return fmt.Errorf("%w: conclusion %q contains empty run_id", ErrInvalidProvenance, c.ID)
		}
		runSet[rid] = struct{}{}
	}

	obsSet := make(map[string]struct{}, len(c.Observations))
	for _, obs := range c.Observations {
		if err := obs.Validate(); err != nil {
			return err
		}
		if _, ok := runSet[obs.RunID]; !ok {
			return fmt.Errorf("%w: observation %q references unlisted run %q", ErrInvalidProvenance, obs.ID, obs.RunID)
		}
		if _, dup := obsSet[obs.ID]; dup {
			return fmt.Errorf("%w: duplicate observation id %q", ErrInvalidProvenance, obs.ID)
		}
		obsSet[obs.ID] = struct{}{}
	}

	interpSet := make(map[string]struct{}, len(c.Interpretations))
	for _, interp := range c.Interpretations {
		if err := interp.Validate(); err != nil {
			return err
		}
		if _, clash := obsSet[interp.ID]; clash {
			return fmt.Errorf("%w: interpretation id %q collides with observation id", ErrObservationInterpretationMixed, interp.ID)
		}
		if _, dup := interpSet[interp.ID]; dup {
			return fmt.Errorf("%w: duplicate interpretation id %q", ErrInvalidProvenance, interp.ID)
		}
		for _, oid := range interp.ObservationIDs {
			if _, ok := obsSet[oid]; !ok {
				return fmt.Errorf(
					"%w: interpretation %q references unknown observation %q",
					ErrObservationInterpretationMixed, interp.ID, oid,
				)
			}
		}
		interpSet[interp.ID] = struct{}{}
	}
	return nil
}

// LiteratureRef is an immutable bibliographic/evidence node linked into the
// provenance graph via bidirectional EvidenceLinks.
type LiteratureRef struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Authors      []string  `json:"authors,omitempty"`
	Year         int       `json:"year,omitempty"`
	DOI          string    `json:"doi,omitempty"`
	ArXivID      string    `json:"arxiv_id,omitempty"`
	URL          string    `json:"url,omitempty"`
	LocalPDFPath string    `json:"local_pdf_path,omitempty"`
	PDFSHA256    string    `json:"pdf_sha256,omitempty"`
	AddedAt      time.Time `json:"added_at"`
}

// Validate checks LiteratureRef identity and optional PDF checksum.
func (l LiteratureRef) Validate() error {
	if strings.TrimSpace(l.ID) == "" || strings.TrimSpace(l.Title) == "" {
		return fmt.Errorf("%w: literature ref requires id and title", ErrInvalidProvenance)
	}
	if l.PDFSHA256 != "" && !isProvenanceHexSHA256(l.PDFSHA256) {
		return fmt.Errorf("%w: literature ref %q pdf_sha256 must be 64 lowercase hex chars", ErrInvalidProvenance, l.ID)
	}
	if l.AddedAt.IsZero() {
		return fmt.Errorf("%w: literature ref %q added_at is required", ErrInvalidProvenance, l.ID)
	}
	return nil
}

// ProvenanceNodeKind identifies any typed vertex in the provenance/evidence graph.
type ProvenanceNodeKind string

const (
	NodeQuestion       ProvenanceNodeKind = "research_question"
	NodeHypothesis     ProvenanceNodeKind = "hypothesis"
	NodeExperimentSpec ProvenanceNodeKind = "experiment_spec"
	NodeRun            ProvenanceNodeKind = "run"
	NodeMetric         ProvenanceNodeKind = "metric"
	NodeArtifact       ProvenanceNodeKind = "artifact"
	NodeConclusion     ProvenanceNodeKind = "conclusion"
	NodeLiterature     ProvenanceNodeKind = "literature"
)

// Valid reports whether k is a supported provenance node kind.
func (k ProvenanceNodeKind) Valid() bool {
	switch k {
	case NodeQuestion, NodeHypothesis, NodeExperimentSpec, NodeRun,
		NodeMetric, NodeArtifact, NodeConclusion, NodeLiterature:
		return true
	}
	return false
}

// NodeRef uniquely addresses a vertex in the provenance graph.
type NodeRef struct {
	Kind ProvenanceNodeKind `json:"kind"`
	ID   string             `json:"id"`
}

// EvidenceRelation classifies a directed semantic relationship between two
// provenance or literature nodes, indexed for bidirectional lookup.
type EvidenceRelation string

const (
	RelationSupports    EvidenceRelation = "supports"
	RelationRefutes     EvidenceRelation = "refutes"
	RelationCites       EvidenceRelation = "cites"
	RelationMotivates   EvidenceRelation = "motivates"
	RelationDerivedFrom EvidenceRelation = "derived_from"
	RelationReproduces  EvidenceRelation = "reproduces"
)

// Valid reports whether r is a supported evidence relation.
func (r EvidenceRelation) Valid() bool {
	switch r {
	case RelationSupports, RelationRefutes, RelationCites,
		RelationMotivates, RelationDerivedFrom, RelationReproduces:
		return true
	}
	return false
}

// EvidenceLink connects any two provenance/literature nodes with bidirectional
// navigability (outgoing from From, incoming to To).
type EvidenceLink struct {
	ID        string           `json:"id"`
	From      NodeRef          `json:"from"`
	To        NodeRef          `json:"to"`
	Relation  EvidenceRelation `json:"relation"`
	Excerpt   string           `json:"excerpt,omitempty"`
	CreatedAt time.Time        `json:"created_at"`
}

// Validate checks link endpoints, relation, and prevents self-loops.
func (l EvidenceLink) Validate() error {
	if strings.TrimSpace(l.ID) == "" {
		return fmt.Errorf("%w: evidence link id is required", ErrInvalidProvenance)
	}
	if !l.From.Kind.Valid() || strings.TrimSpace(l.From.ID) == "" {
		return fmt.Errorf("%w: evidence link %q has invalid from node", ErrInvalidProvenance, l.ID)
	}
	if !l.To.Kind.Valid() || strings.TrimSpace(l.To.ID) == "" {
		return fmt.Errorf("%w: evidence link %q has invalid to node", ErrInvalidProvenance, l.ID)
	}
	if l.From == l.To {
		return fmt.Errorf("%w: evidence link %q cannot self-loop", ErrInvalidProvenance, l.ID)
	}
	if !l.Relation.Valid() {
		return fmt.Errorf("%w: evidence link %q invalid relation %q", ErrInvalidProvenance, l.ID, l.Relation)
	}
	if l.CreatedAt.IsZero() {
		return fmt.Errorf("%w: evidence link %q created_at is required", ErrInvalidProvenance, l.ID)
	}
	return nil
}

// ProvenanceTrace is the complete verified lineage of a ProvenanceConclusion
// back to its ResearchQuestion, Hypothesis ancestry, ExperimentSpecs, Runs,
// Metrics, and Artifacts.
type ProvenanceTrace struct {
	Question        ProvenanceQuestion         `json:"question"`
	HypothesisChain []ProvenanceHypothesis     `json:"hypothesis_chain"`
	ExperimentSpecs []ProvenanceExperimentSpec `json:"experiment_specs"`
	Runs            []ProvenanceRun            `json:"runs"`
	Conclusion      ProvenanceConclusion       `json:"conclusion"`
}

// ProvenanceGraph is an append-only, immutable research provenance and
// bidirectional literature/evidence graph.
type ProvenanceGraph struct {
	questions   map[string]ProvenanceQuestion
	hypotheses  map[string]ProvenanceHypothesis
	specs       map[string]ProvenanceExperimentSpec
	runs        map[string]ProvenanceRun
	metrics     map[string]MetricRecord
	artifacts   map[string]ArtifactRecord
	conclusions map[string]ProvenanceConclusion
	literature  map[string]LiteratureRef
	links       map[string]EvidenceLink
	outgoing    map[NodeRef][]string
	incoming    map[NodeRef][]string
}

// NewProvenanceGraph allocates an empty immutable ProvenanceGraph.
func NewProvenanceGraph() *ProvenanceGraph {
	return &ProvenanceGraph{
		questions:   make(map[string]ProvenanceQuestion),
		hypotheses:  make(map[string]ProvenanceHypothesis),
		specs:       make(map[string]ProvenanceExperimentSpec),
		runs:        make(map[string]ProvenanceRun),
		metrics:     make(map[string]MetricRecord),
		artifacts:   make(map[string]ArtifactRecord),
		conclusions: make(map[string]ProvenanceConclusion),
		literature:  make(map[string]LiteratureRef),
		links:       make(map[string]EvidenceLink),
		outgoing:    make(map[NodeRef][]string),
		incoming:    make(map[NodeRef][]string),
	}
}

// AddQuestion appends a new ProvenanceQuestion. Existing IDs are never overwritten.
func (g *ProvenanceGraph) AddQuestion(q ProvenanceQuestion) error {
	if err := q.Validate(); err != nil {
		return err
	}
	if _, exists := g.questions[q.ID]; exists {
		return fmt.Errorf("%w: question %q already exists", ErrProvenanceImmutable, q.ID)
	}
	g.questions[q.ID] = q
	return nil
}

// AddHypothesis appends a new ProvenanceHypothesis. Attempts to overwrite an
// existing Hypothesis fail with ErrAcceptanceCriteriaImmutable; callers must
// open a child Hypothesis via BranchProvenanceHypothesis instead.
func (g *ProvenanceGraph) AddHypothesis(h ProvenanceHypothesis) error {
	if err := h.Validate(); err != nil {
		return err
	}
	if _, exists := g.hypotheses[h.ID]; exists {
		return fmt.Errorf("%w: hypothesis %q already exists", ErrAcceptanceCriteriaImmutable, h.ID)
	}
	if _, ok := g.questions[h.QuestionID]; !ok {
		return fmt.Errorf("%w: question %q", ErrProvenanceNotFound, h.QuestionID)
	}
	if h.ParentHypothesisID != "" {
		parent, ok := g.hypotheses[h.ParentHypothesisID]
		if !ok {
			return fmt.Errorf("%w: parent hypothesis %q", ErrProvenanceNotFound, h.ParentHypothesisID)
		}
		if parent.QuestionID != h.QuestionID {
			return fmt.Errorf("%w: child hypothesis %q question %q != parent question %q",
				ErrInvalidProvenance, h.ID, h.QuestionID, parent.QuestionID)
		}
	}
	if h.DerivedFromRunID != "" {
		if _, ok := g.runs[h.DerivedFromRunID]; !ok {
			return fmt.Errorf("%w: derived_from_run_id %q", ErrProvenanceNotFound, h.DerivedFromRunID)
		}
	}
	g.hypotheses[h.ID] = cloneProvenanceHypothesis(h)
	return nil
}

// UpdateAcceptanceCriteria always fails because original acceptance criteria
// are immutable. New discoveries must open a child/new Hypothesis via
// BranchProvenanceHypothesis.
func (g *ProvenanceGraph) UpdateAcceptanceCriteria(hypothesisID string, _ []AcceptanceCriterion) error {
	if _, ok := g.hypotheses[hypothesisID]; !ok {
		return fmt.Errorf("%w: hypothesis %q", ErrProvenanceNotFound, hypothesisID)
	}
	return fmt.Errorf("%w: hypothesis %q", ErrAcceptanceCriteriaImmutable, hypothesisID)
}

// AddExperimentSpec appends an immutable ProvenanceExperimentSpec linked to a Hypothesis.
func (g *ProvenanceGraph) AddExperimentSpec(s ProvenanceExperimentSpec) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if _, exists := g.specs[s.ID]; exists {
		return fmt.Errorf("%w: experiment spec %q already exists", ErrProvenanceImmutable, s.ID)
	}
	if _, ok := g.hypotheses[s.HypothesisID]; !ok {
		return fmt.Errorf("%w: hypothesis %q", ErrProvenanceNotFound, s.HypothesisID)
	}
	g.specs[s.ID] = cloneProvenanceExperimentSpec(s)
	return nil
}

// AddRun permanently appends a ProvenanceRun (including failed, negative, and
// interrupted runs) along with its Metrics and Artifacts.
func (g *ProvenanceGraph) AddRun(r ProvenanceRun) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if _, exists := g.runs[r.ID]; exists {
		return fmt.Errorf("%w: run %q cannot be overwritten", ErrRunPreservedPermanently, r.ID)
	}
	spec, ok := g.specs[r.ExperimentSpecID]
	if !ok {
		return fmt.Errorf("%w: experiment spec %q", ErrProvenanceNotFound, r.ExperimentSpecID)
	}
	if spec.HypothesisID != r.HypothesisID {
		return fmt.Errorf("%w: run %q hypothesis %q != spec hypothesis %q",
			ErrInvalidProvenance, r.ID, r.HypothesisID, spec.HypothesisID)
	}
	for _, m := range r.Metrics {
		if _, exists := g.metrics[m.ID]; exists {
			return fmt.Errorf("%w: metric %q already exists", ErrProvenanceImmutable, m.ID)
		}
	}
	for _, a := range r.Artifacts {
		if _, exists := g.artifacts[a.ID]; exists {
			return fmt.Errorf("%w: artifact %q already exists", ErrProvenanceImmutable, a.ID)
		}
	}
	cloned := cloneProvenanceRun(r)
	g.runs[r.ID] = cloned
	for _, m := range cloned.Metrics {
		g.metrics[m.ID] = m
	}
	for _, a := range cloned.Artifacts {
		g.artifacts[a.ID] = a
	}
	return nil
}

// DeleteRun always fails because recorded runs — especially failed, negative,
// and interrupted runs — are preserved permanently in the provenance graph.
func (g *ProvenanceGraph) DeleteRun(runID string) error {
	if _, ok := g.runs[runID]; !ok {
		return fmt.Errorf("%w: run %q", ErrProvenanceNotFound, runID)
	}
	return fmt.Errorf("%w: refusing to delete run %q", ErrRunPreservedPermanently, runID)
}

// AddConclusion appends an immutable ProvenanceConclusion and verifies every
// Run, Metric, Artifact, Observation, and ModelInterpretation linkage.
func (g *ProvenanceGraph) AddConclusion(c ProvenanceConclusion) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if _, exists := g.conclusions[c.ID]; exists {
		return fmt.Errorf("%w: conclusion %q already exists", ErrProvenanceImmutable, c.ID)
	}
	hyp, ok := g.hypotheses[c.HypothesisID]
	if !ok {
		return fmt.Errorf("%w: hypothesis %q", ErrProvenanceNotFound, c.HypothesisID)
	}
	if hyp.QuestionID != c.QuestionID {
		return fmt.Errorf("%w: conclusion %q question %q != hypothesis question %q",
			ErrInvalidProvenance, c.ID, c.QuestionID, hyp.QuestionID)
	}
	for _, rid := range c.RunIDs {
		run, ok := g.runs[rid]
		if !ok {
			return fmt.Errorf("%w: run %q", ErrProvenanceNotFound, rid)
		}
		if run.HypothesisID != c.HypothesisID {
			return fmt.Errorf("%w: conclusion %q references run %q belonging to hypothesis %q",
				ErrInvalidProvenance, c.ID, rid, run.HypothesisID)
		}
	}
	for _, obs := range c.Observations {
		for _, mid := range obs.MetricIDs {
			m, ok := g.metrics[mid]
			if !ok || m.RunID != obs.RunID {
				return fmt.Errorf("%w: observation %q references missing/mismatched metric %q",
					ErrProvenanceNotFound, obs.ID, mid)
			}
		}
		for _, aid := range obs.ArtifactIDs {
			a, ok := g.artifacts[aid]
			if !ok || a.RunID != obs.RunID {
				return fmt.Errorf("%w: observation %q references missing/mismatched artifact %q",
					ErrProvenanceNotFound, obs.ID, aid)
			}
		}
	}
	g.conclusions[c.ID] = cloneProvenanceConclusion(c)
	return nil
}

// AddLiterature appends an immutable LiteratureRef node.
func (g *ProvenanceGraph) AddLiterature(lit LiteratureRef) error {
	if err := lit.Validate(); err != nil {
		return err
	}
	if _, exists := g.literature[lit.ID]; exists {
		return fmt.Errorf("%w: literature %q already exists", ErrProvenanceImmutable, lit.ID)
	}
	g.literature[lit.ID] = cloneLiterature(lit)
	return nil
}

// AddEvidenceLink appends an immutable EvidenceLink and indexes it in both
// outgoing (From -> To) and incoming (To <- From) directions.
func (g *ProvenanceGraph) AddEvidenceLink(link EvidenceLink) error {
	if err := link.Validate(); err != nil {
		return err
	}
	if _, exists := g.links[link.ID]; exists {
		return fmt.Errorf("%w: evidence link %q already exists", ErrProvenanceImmutable, link.ID)
	}
	if !g.nodeExists(link.From) {
		return fmt.Errorf("%w: from %s:%s", ErrProvenanceNotFound, link.From.Kind, link.From.ID)
	}
	if !g.nodeExists(link.To) {
		return fmt.Errorf("%w: to %s:%s", ErrProvenanceNotFound, link.To.Kind, link.To.ID)
	}
	g.links[link.ID] = link
	g.outgoing[link.From] = append(g.outgoing[link.From], link.ID)
	g.incoming[link.To] = append(g.incoming[link.To], link.ID)
	return nil
}

// Hypothesis returns a deep copy of the frozen ProvenanceHypothesis or false if absent.
func (g *ProvenanceGraph) Hypothesis(id string) (ProvenanceHypothesis, bool) {
	h, ok := g.hypotheses[id]
	if !ok {
		return ProvenanceHypothesis{}, false
	}
	return cloneProvenanceHypothesis(h), true
}

// ChildHypotheses returns all hypotheses branched from parentID, sorted by ID.
func (g *ProvenanceGraph) ChildHypotheses(parentID string) []ProvenanceHypothesis {
	var children []ProvenanceHypothesis
	for _, h := range g.hypotheses {
		if h.ParentHypothesisID == parentID {
			children = append(children, cloneProvenanceHypothesis(h))
		}
	}
	sort.Slice(children, func(i, j int) bool { return children[i].ID < children[j].ID })
	return children
}

// Run returns a deep copy of a recorded ProvenanceRun or false if absent.
func (g *ProvenanceGraph) Run(id string) (ProvenanceRun, bool) {
	r, ok := g.runs[id]
	if !ok {
		return ProvenanceRun{}, false
	}
	return cloneProvenanceRun(r), true
}

// PreservedNonSuccessRuns returns all failed, negative, and interrupted runs
// sorted by ID.
func (g *ProvenanceGraph) PreservedNonSuccessRuns() []ProvenanceRun {
	var out []ProvenanceRun
	for _, r := range g.runs {
		if r.Outcome.IsNonSuccess() {
			out = append(out, cloneProvenanceRun(r))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// OutgoingEvidence returns all EvidenceLinks originating from ref.
func (g *ProvenanceGraph) OutgoingEvidence(ref NodeRef) []EvidenceLink {
	ids := g.outgoing[ref]
	out := make([]EvidenceLink, 0, len(ids))
	for _, id := range ids {
		out = append(out, g.links[id])
	}
	return out
}

// IncomingEvidence returns all EvidenceLinks pointing to ref.
func (g *ProvenanceGraph) IncomingEvidence(ref NodeRef) []EvidenceLink {
	ids := g.incoming[ref]
	out := make([]EvidenceLink, 0, len(ids))
	for _, id := range ids {
		out = append(out, g.links[id])
	}
	return out
}

// TraceConclusion walks the complete provenance lineage for conclusionID:
// ResearchQuestion -> Hypothesis chain (root..leaf) -> ExperimentSpecs -> Runs -> Conclusion.
func (g *ProvenanceGraph) TraceConclusion(conclusionID string) (ProvenanceTrace, error) {
	c, ok := g.conclusions[conclusionID]
	if !ok {
		return ProvenanceTrace{}, fmt.Errorf("%w: conclusion %q", ErrProvenanceNotFound, conclusionID)
	}
	q := g.questions[c.QuestionID]

	// Walk hypothesis lineage from leaf to root, then reverse.
	var chain []ProvenanceHypothesis
	curID := c.HypothesisID
	for curID != "" {
		h := g.hypotheses[curID]
		chain = append(chain, cloneProvenanceHypothesis(h))
		curID = h.ParentHypothesisID
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}

	specSeen := make(map[string]struct{})
	var specs []ProvenanceExperimentSpec
	runs := make([]ProvenanceRun, 0, len(c.RunIDs))
	for _, rid := range c.RunIDs {
		r := g.runs[rid]
		runs = append(runs, cloneProvenanceRun(r))
		if _, ok := specSeen[r.ExperimentSpecID]; !ok {
			specSeen[r.ExperimentSpecID] = struct{}{}
			specs = append(specs, cloneProvenanceExperimentSpec(g.specs[r.ExperimentSpecID]))
		}
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].ID < specs[j].ID })

	return ProvenanceTrace{
		Question:        q,
		HypothesisChain: chain,
		ExperimentSpecs: specs,
		Runs:            runs,
		Conclusion:      cloneProvenanceConclusion(c),
	}, nil
}

func (g *ProvenanceGraph) nodeExists(ref NodeRef) bool {
	switch ref.Kind {
	case NodeQuestion:
		_, ok := g.questions[ref.ID]
		return ok
	case NodeHypothesis:
		_, ok := g.hypotheses[ref.ID]
		return ok
	case NodeExperimentSpec:
		_, ok := g.specs[ref.ID]
		return ok
	case NodeRun:
		_, ok := g.runs[ref.ID]
		return ok
	case NodeMetric:
		_, ok := g.metrics[ref.ID]
		return ok
	case NodeArtifact:
		_, ok := g.artifacts[ref.ID]
		return ok
	case NodeConclusion:
		_, ok := g.conclusions[ref.ID]
		return ok
	case NodeLiterature:
		_, ok := g.literature[ref.ID]
		return ok
	}
	return false
}

func cloneProvenanceHypothesis(h ProvenanceHypothesis) ProvenanceHypothesis {
	h.AcceptanceCriteria = append([]AcceptanceCriterion(nil), h.AcceptanceCriteria...)
	return h
}

func cloneProvenanceExperimentSpec(s ProvenanceExperimentSpec) ProvenanceExperimentSpec {
	if s.Parameters != nil {
		cp := make(map[string]string, len(s.Parameters))
		for k, v := range s.Parameters {
			cp[k] = v
		}
		s.Parameters = cp
	}
	if s.Seed != nil {
		v := *s.Seed
		s.Seed = &v
	}
	return s
}

func cloneProvenanceRun(r ProvenanceRun) ProvenanceRun {
	if len(r.Metrics) > 0 {
		ms := make([]MetricRecord, len(r.Metrics))
		for i, m := range r.Metrics {
			if m.Value != nil {
				v := *m.Value
				m.Value = &v
			}
			if m.Step != nil {
				v := *m.Step
				m.Step = &v
			}
			ms[i] = m
		}
		r.Metrics = ms
	}
	if len(r.Artifacts) > 0 {
		r.Artifacts = append([]ArtifactRecord(nil), r.Artifacts...)
	}
	return r
}

func cloneProvenanceConclusion(c ProvenanceConclusion) ProvenanceConclusion {
	c.RunIDs = append([]string(nil), c.RunIDs...)
	if len(c.Observations) > 0 {
		obs := make([]ExperimentalObservation, len(c.Observations))
		for i, o := range c.Observations {
			o.MetricIDs = append([]string(nil), o.MetricIDs...)
			o.ArtifactIDs = append([]string(nil), o.ArtifactIDs...)
			obs[i] = o
		}
		c.Observations = obs
	}
	if len(c.Interpretations) > 0 {
		interps := make([]ModelInterpretation, len(c.Interpretations))
		for i, m := range c.Interpretations {
			m.ObservationIDs = append([]string(nil), m.ObservationIDs...)
			interps[i] = m
		}
		c.Interpretations = interps
	}
	return c
}

func cloneLiterature(l LiteratureRef) LiteratureRef {
	l.Authors = append([]string(nil), l.Authors...)
	return l
}

func isProvenanceHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

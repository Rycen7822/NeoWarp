package domain

import (
	"errors"
	"math"
	"testing"
	"time"
)

func TestResearchChainAndExperimentSpecInvariants(t *testing.T) {
	now := time.Date(2026, 12, 12, 2, 30, 0, 0, time.UTC)

	q := ResearchQuestion{
		QuestionID: "q-1",
		GoalID:     "g-research",
		Title:      "Learning rate warmup",
		Statement:  "Does cosine warmup reduce validation perplexity on wikitext?",
		CreatedAt:  now,
	}
	if err := q.Validate(); err != nil {
		t.Fatalf("question.Validate(): %v", err)
	}

	h := Hypothesis{
		HypothesisID: "h-1",
		QuestionID:   q.QuestionID,
		Statement:    "500-step linear warmup lowers val_loss by >= 0.05 vs baseline.",
		BaselineRef:  "refs/neowarp/exp/baseline-0",
		CreatedAt:    now,
	}
	if err := h.Validate(); err != nil {
		t.Fatalf("hypothesis.Validate(): %v", err)
	}

	expRef, err := ExpSnapshotRef("run-42")
	if err != nil || expRef != "refs/neowarp/exp/run-42" {
		t.Fatalf("ExpSnapshotRef = (%q, %v)", expRef, err)
	}

	env := EnvFingerprint{
		InterpreterPath:    "/opt/conda/envs/train/bin/python",
		VenvOrConda:        "conda:train",
		PackagesFreezeHash: "sha256:env123",
		CUDAVersion:        "12.8",
		DriverVersion:      "621.47",
	}
	ds := DatasetRef{
		DatasetID:        "wikitext-103",
		Path:             "/data/ro/wikitext-103",
		ManifestChecksum: "sha256:dataset999",
		ReadOnly:         true,
	}

	spec := ExperimentSpec{
		SpecID:                "spec-1",
		GoalID:                q.GoalID,
		QuestionID:            q.QuestionID,
		HypothesisID:          h.HypothesisID,
		ControlledVariable:    "warmup_steps=500",
		FalsificationCriteria: "val_loss >= baseline_val_loss - 0.05",
		StopRule:              "max 3 seeds or wall_clock > 30m",
		Snapshot:              CodeSnapshot{Mode: SnapshotExpRef, Ref: expRef},
		Env:                   env,
		Datasets:              []DatasetRef{ds},
		Command:               []string{"python", "train.py", "--warmup=500"},
		CreatedAt:             now,
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("valid ExperimentSpec failed: %v", err)
	}
	if got := spec.Checkpoints.Normalize().Mode; got != CheckpointBestAndLast {
		t.Fatalf("default checkpoint policy = %q, want %q", got, CheckpointBestAndLast)
	}

	// Reject bare dirty patches and dirty worktrees.
	dirtySpec := spec
	dirtySpec.Snapshot = CodeSnapshot{Mode: SnapshotDirtyPatch, Ref: "patch.diff"}
	if err := dirtySpec.Validate(); !errors.Is(err, ErrDirtyPatchRejected) {
		t.Fatalf("expected ErrDirtyPatchRejected for dirty_patch, got %v", err)
	}

	dirtyWorktree := spec
	dirtyWorktree.Snapshot = CodeSnapshot{Mode: SnapshotCleanWorktree, CommitSHA: "abc123", Dirty: true}
	if err := dirtyWorktree.Validate(); !errors.Is(err, ErrDirtyPatchRejected) {
		t.Fatalf("expected ErrDirtyPatchRejected for dirty worktree, got %v", err)
	}

	// Reject malformed exp ref prefix.
	badRef := spec
	badRef.Snapshot = CodeSnapshot{Mode: SnapshotExpRef, Ref: "refs/heads/main"}
	if err := badRef.Validate(); !errors.Is(err, ErrInvalidSnapshotRef) {
		t.Fatalf("expected ErrInvalidSnapshotRef for non-exp ref, got %v", err)
	}

	// Reject writable dataset or missing checksum.
	writableDS := spec
	writableDS.Datasets = []DatasetRef{{DatasetID: "ds", Path: "/data", ManifestChecksum: "abc", ReadOnly: false}}
	if err := writableDS.Validate(); !errors.Is(err, ErrInvalidDatasetRef) {
		t.Fatalf("expected ErrInvalidDatasetRef for read_only=false, got %v", err)
	}
}

func TestResearchRunMetricsAnomaliesAndConclusionProvenance(t *testing.T) {
	now := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	exitZero := 0
	run := ResearchRun{
		RunID:      "run-42",
		SpecID:     "spec-1",
		TaskID:     "t-exp-42",
		Status:     RunSucceeded,
		Snapshot:   CodeSnapshot{Mode: SnapshotExpRef, Ref: "refs/neowarp/exp/run-42"},
		Env:        EnvFingerprint{InterpreterPath: "/usr/bin/python3", PackagesFreezeHash: "sha256:env"},
		ExitCode:   &exitZero,
		StartedAt:  now,
		FinishedAt: &now,
	}
	if err := run.Validate(); err != nil {
		t.Fatalf("run.Validate(): %v", err)
	}

	// All 4 canonical anomaly flags validate and deduplicate on AddAnomaly.
	if len(AllAnomalyFlags()) != 4 {
		t.Fatalf("len(AllAnomalyFlags()) = %d, want 4", len(AllAnomalyFlags()))
	}
	for _, flag := range AllAnomalyFlags() {
		if err := run.AddAnomaly(flag); err != nil {
			t.Fatalf("AddAnomaly(%q): %v", flag, err)
		}
		if err := run.AddAnomaly(flag); err != nil {
			t.Fatalf("duplicate AddAnomaly(%q): %v", flag, err)
		}
	}
	if len(run.AnomalyFlags) != 4 {
		t.Fatalf("expected 4 unique anomaly flags, got %d", len(run.AnomalyFlags))
	}

	// NaN metric automatically sets IsNaN=true.
	nanSample := NewMetricSample(run.RunID, "loss", 10, math.NaN(), MetricSourceJSONL, now)
	if !nanSample.IsNaN || nanSample.Validate() != nil {
		t.Fatalf("NewMetricSample(NaN) invalid: %+v err=%v", nanSample, nanSample.Validate())
	}

	art := ArtifactRef{
		ArtifactID: "art-summary-42",
		RunID:      run.RunID,
		Kind:       "summary_json",
		Path:       "runs/run-42/summary.json",
		SHA256:     "deadbeefcafebabe",
		SizeBytes:  512,
	}
	knownRuns := map[string]ResearchRun{run.RunID: run}
	knownArtifacts := map[string]ArtifactRef{art.ArtifactID: art}

	conclusion := Conclusion{
		ConclusionID:            "conc-1",
		QuestionID:              "q-1",
		HypothesisID:            "h-1",
		RunIDs:                  []string{run.RunID},
		ArtifactRefs:            []ArtifactRef{art},
		ExperimentalObservation: "val_loss dropped from 2.10 to 1.98 across 3 seeds.",
		ModelInterpretation:     "Warmup prevented early gradient spikes in attention layers.",
		AnomalyFlags:            []AnomalyFlag{AnomalyNaNMetric},
		Outcome:                 "supported",
		CreatedAt:               now,
	}
	if err := conclusion.Validate(knownRuns, knownArtifacts); err != nil {
		t.Fatalf("valid Conclusion failed: %v", err)
	}

	// Missing real Run reference rejected.
	ghostRun := conclusion
	ghostRun.RunIDs = []string{"run-does-not-exist"}
	if err := ghostRun.Validate(knownRuns, knownArtifacts); !errors.Is(err, ErrMissingRunReference) {
		t.Fatalf("expected ErrMissingRunReference, got %v", err)
	}

	// Missing real Artifact reference rejected.
	ghostArt := conclusion
	ghostArt.ArtifactRefs = []ArtifactRef{{
		ArtifactID: "art-missing",
		RunID:      run.RunID,
		Kind:       "summary_json",
		Path:       "missing.json",
		SHA256:     "000",
		SizeBytes:  1,
	}}
	if err := ghostArt.Validate(knownRuns, knownArtifacts); !errors.Is(err, ErrMissingArtifactReference) {
		t.Fatalf("expected ErrMissingArtifactReference, got %v", err)
	}

	// Separate ExperimentalObservation and ModelInterpretation are both required.
	noObs := conclusion
	noObs.ExperimentalObservation = "   "
	if err := noObs.Validate(knownRuns, knownArtifacts); !errors.Is(err, ErrInvalidConclusion) {
		t.Fatalf("expected ErrInvalidConclusion when ExperimentalObservation empty, got %v", err)
	}
	noInterp := conclusion
	noInterp.ModelInterpretation = ""
	if err := noInterp.Validate(knownRuns, knownArtifacts); !errors.Is(err, ErrInvalidConclusion) {
		t.Fatalf("expected ErrInvalidConclusion when ModelInterpretation empty, got %v", err)
	}
}

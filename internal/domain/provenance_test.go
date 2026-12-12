package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProvenanceFullChainBranchingAndBidirectionalEvidence(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	sha := strings.Repeat("a", 64)
	valLoss := 0.78
	seed := int64(42)

	g := NewProvenanceGraph()

	q := ProvenanceQuestion{
		ID:        "rq-1",
		Title:     "Cosine LR Warmup",
		Statement: "Does linear warmup + cosine decay reduce validation loss?",
		Domain:    "ml",
		CreatedAt: t0,
	}
	if err := g.AddQuestion(q); err != nil {
		t.Fatalf("AddQuestion: %v", err)
	}

	h1 := ProvenanceHypothesis{
		ID:         "hyp-1",
		QuestionID: "rq-1",
		Statement:  "Warmup 500 steps achieves val_loss <= 0.80",
		AcceptanceCriteria: []AcceptanceCriterion{
			{ID: "ac-1", MetricKey: "val_loss", Comparator: CompareLTE, TargetValue: 0.80, Unit: "nats"},
		},
		CreatedAt: t0.Add(time.Minute),
	}
	if err := g.AddHypothesis(h1); err != nil {
		t.Fatalf("AddHypothesis h1: %v", err)
	}

	// Mutating original acceptance criteria is strictly forbidden.
	if err := g.UpdateAcceptanceCriteria("hyp-1", []AcceptanceCriterion{
		{ID: "ac-1", MetricKey: "val_loss", Comparator: CompareLTE, TargetValue: 0.90},
	}); !errors.Is(err, ErrAcceptanceCriteriaImmutable) {
		t.Fatalf("expected ErrAcceptanceCriteriaImmutable, got %v", err)
	}

	// Mutating caller's slice after AddHypothesis must not mutate frozen graph copy.
	h1.AcceptanceCriteria[0].TargetValue = 999
	storedH1, ok := g.Hypothesis("hyp-1")
	if !ok || storedH1.AcceptanceCriteria[0].TargetValue != 0.80 {
		t.Fatalf("frozen hypothesis mutated externally: %+v", storedH1)
	}

	spec1 := ProvenanceExperimentSpec{
		ID:           "spec-1",
		HypothesisID: "hyp-1",
		Title:        "Warmup 500",
		Parameters:   map[string]string{"warmup_steps": "500"},
		CodeRevision: "67b7f2f38",
		Seed:         &seed,
		CreatedAt:    t0.Add(2 * time.Minute),
	}
	if err := g.AddExperimentSpec(spec1); err != nil {
		t.Fatalf("AddExperimentSpec: %v", err)
	}

	// Record a failed run, a negative run, and an interrupted run — all preserved permanently.
	failedRun := ProvenanceRun{
		ID:               "run-fail",
		ExperimentSpecID: "spec-1",
		HypothesisID:     "hyp-1",
		Outcome:          RunOutcomeFailed,
		FailureReason:    "CUDA OOM at step 120",
		StartedAt:        t0.Add(3 * time.Minute),
		FinishedAt:       t0.Add(4 * time.Minute),
	}
	negativeRun := ProvenanceRun{
		ID:               "run-neg",
		ExperimentSpecID: "spec-1",
		HypothesisID:     "hyp-1",
		Outcome:          RunOutcomeNegative,
		StartedAt:        t0.Add(5 * time.Minute),
		FinishedAt:       t0.Add(6 * time.Minute),
	}
	interruptedRun := ProvenanceRun{
		ID:               "run-int",
		ExperimentSpecID: "spec-1",
		HypothesisID:     "hyp-1",
		Outcome:          RunOutcomeInterrupted,
		FailureReason:    "spot preemption",
		StartedAt:        t0.Add(7 * time.Minute),
		FinishedAt:       t0.Add(8 * time.Minute),
	}
	for _, r := range []ProvenanceRun{failedRun, negativeRun, interruptedRun} {
		if err := g.AddRun(r); err != nil {
			t.Fatalf("AddRun %s: %v", r.ID, err)
		}
	}
	if got := g.PreservedNonSuccessRuns(); len(got) != 3 {
		t.Fatalf("PreservedNonSuccessRuns = %d, want 3", len(got))
	}
	if err := g.DeleteRun("run-fail"); !errors.Is(err, ErrRunPreservedPermanently) {
		t.Fatalf("expected ErrRunPreservedPermanently on DeleteRun, got %v", err)
	}
	if err := g.AddRun(failedRun); !errors.Is(err, ErrRunPreservedPermanently) {
		t.Fatalf("expected ErrRunPreservedPermanently on overwrite, got %v", err)
	}

	// New discovery opens a child Hypothesis rather than mutating hyp-1.
	h2, err := BranchProvenanceHypothesis(
		storedH1,
		"hyp-2",
		"Warmup 1000 + gradient clipping prevents OOM and reaches val_loss <= 0.79",
		[]AcceptanceCriterion{
			{ID: "ac-2", MetricKey: "val_loss", Comparator: CompareLTE, TargetValue: 0.79, Unit: "nats"},
		},
		"run-fail",
		"run-fail showed gradient spike before OOM; branching new hypothesis",
		t0.Add(9*time.Minute),
	)
	if err != nil {
		t.Fatalf("BranchProvenanceHypothesis: %v", err)
	}
	if err := g.AddHypothesis(h2); err != nil {
		t.Fatalf("AddHypothesis h2: %v", err)
	}
	if children := g.ChildHypotheses("hyp-1"); len(children) != 1 || children[0].ID != "hyp-2" {
		t.Fatalf("ChildHypotheses(hyp-1) = %+v", children)
	}

	spec2 := ProvenanceExperimentSpec{
		ID:           "spec-2",
		HypothesisID: "hyp-2",
		Title:        "Warmup 1000 + GradClip",
		CodeRevision: "67b7f2f38",
		CreatedAt:    t0.Add(10 * time.Minute),
	}
	if err := g.AddExperimentSpec(spec2); err != nil {
		t.Fatalf("AddExperimentSpec spec-2: %v", err)
	}
	okRun := ProvenanceRun{
		ID:               "run-ok",
		ExperimentSpecID: "spec-2",
		HypothesisID:     "hyp-2",
		Outcome:          RunOutcomeSucceeded,
		StartedAt:        t0.Add(11 * time.Minute),
		FinishedAt:       t0.Add(15 * time.Minute),
		Metrics: []MetricRecord{
			{ID: "m-1", RunID: "run-ok", Name: "val_loss", Value: &valLoss, Unit: "nats", RecordedAt: t0.Add(15 * time.Minute)},
		},
		Artifacts: []ArtifactRecord{
			{
				ID:        "a-1",
				RunID:     "run-ok",
				Kind:      "loss_curve_png",
				Path:      "artifacts/loss.png",
				SHA256:    sha,
				SizeBytes: 4096,
				CreatedAt: t0.Add(15 * time.Minute),
			},
		},
	}
	if err := g.AddRun(okRun); err != nil {
		t.Fatalf("AddRun run-ok: %v", err)
	}

	conclusion := ProvenanceConclusion{
		ID:           "conc-1",
		QuestionID:   "rq-1",
		HypothesisID: "hyp-2",
		RunIDs:       []string{"run-ok"},
		Verdict:      VerdictSupported,
		Observations: []ExperimentalObservation{
			{
				ID:          "obs-1",
				RunID:       "run-ok",
				SourceKind:  ObservationSourceMetric,
				MetricIDs:   []string{"m-1"},
				ArtifactIDs: []string{"a-1"},
				Fact:        "Observed val_loss = 0.78 nats at convergence",
				ObservedAt:  t0.Add(16 * time.Minute),
			},
		},
		Interpretations: []ModelInterpretation{
			{
				ID:             "interp-1",
				Author:         AuthorAgent,
				ModelID:        "gemini-4-neon",
				ObservationIDs: []string{"obs-1"},
				Claim:          "Longer warmup with grad clipping stabilized early training",
				Reasoning:      "val_loss dropped below the 0.79 acceptance threshold without OOM",
				Confidence:     0.85,
				CreatedAt:      t0.Add(17 * time.Minute),
			},
		},
		CreatedAt: t0.Add(17 * time.Minute),
	}
	if err := g.AddConclusion(conclusion); err != nil {
		t.Fatalf("AddConclusion: %v", err)
	}

	// Trace full provenance lineage including parent hypothesis chain.
	trace, err := g.TraceConclusion("conc-1")
	if err != nil {
		t.Fatalf("TraceConclusion: %v", err)
	}
	if trace.Question.ID != "rq-1" || len(trace.HypothesisChain) != 2 ||
		trace.HypothesisChain[0].ID != "hyp-1" || trace.HypothesisChain[1].ID != "hyp-2" ||
		len(trace.ExperimentSpecs) != 1 || len(trace.Runs) != 1 || trace.Conclusion.ID != "conc-1" {
		t.Fatalf("unexpected provenance trace: %+v", trace)
	}

	// Bidirectional literature <-> conclusion evidence links.
	lit := LiteratureRef{
		ID:      "lit-1",
		Title:   "SGDR: Stochastic Gradient Descent with Warm Restarts",
		Authors: []string{"Loshchilov", "Hutter"},
		Year:    2017,
		ArXivID: "1608.03983",
		AddedAt: t0,
	}
	if err := g.AddLiterature(lit); err != nil {
		t.Fatalf("AddLiterature: %v", err)
	}
	link := EvidenceLink{
		ID:        "ev-1",
		From:      NodeRef{Kind: NodeConclusion, ID: "conc-1"},
		To:        NodeRef{Kind: NodeLiterature, ID: "lit-1"},
		Relation:  RelationReproduces,
		Excerpt:   "Cosine decay improves convergence stability",
		CreatedAt: t0.Add(18 * time.Minute),
	}
	if err := g.AddEvidenceLink(link); err != nil {
		t.Fatalf("AddEvidenceLink: %v", err)
	}
	outLinks := g.OutgoingEvidence(NodeRef{Kind: NodeConclusion, ID: "conc-1"})
	inLinks := g.IncomingEvidence(NodeRef{Kind: NodeLiterature, ID: "lit-1"})
	if len(outLinks) != 1 || len(inLinks) != 1 || outLinks[0].ID != "ev-1" || inLinks[0].ID != "ev-1" {
		t.Fatalf("bidirectional evidence lookup mismatch: out=%+v in=%+v", outLinks, inLinks)
	}
}

func TestStrictObservationInterpretationSeparation(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	noObs := ProvenanceConclusion{
		ID:           "c-bad-1",
		QuestionID:   "rq-1",
		HypothesisID: "hyp-1",
		RunIDs:       []string{"run-1"},
		Verdict:      VerdictSupported,
		Interpretations: []ModelInterpretation{
			{
				ID:             "interp-1",
				Author:         AuthorAgent,
				ModelID:        "m",
				ObservationIDs: []string{"obs-missing"},
				Claim:          "claim",
				Reasoning:      "reason",
				Confidence:     0.5,
				CreatedAt:      t0,
			},
		},
		CreatedAt: t0,
	}
	if err := noObs.Validate(); !errors.Is(err, ErrObservationInterpretationMixed) {
		t.Fatalf("expected ErrObservationInterpretationMixed without observations, got %v", err)
	}

	unknownObsRef := ProvenanceConclusion{
		ID:           "c-bad-2",
		QuestionID:   "rq-1",
		HypothesisID: "hyp-1",
		RunIDs:       []string{"run-1"},
		Verdict:      VerdictSupported,
		Observations: []ExperimentalObservation{
			{ID: "obs-1", RunID: "run-1", SourceKind: ObservationSourceLog, Fact: "step=100", ObservedAt: t0},
		},
		Interpretations: []ModelInterpretation{
			{
				ID:             "interp-1",
				Author:         AuthorHuman,
				ObservationIDs: []string{"obs-does-not-exist"},
				Claim:          "claim",
				Reasoning:      "reason",
				Confidence:     0.9,
				CreatedAt:      t0,
			},
		},
		CreatedAt: t0,
	}
	if err := unknownObsRef.Validate(); !errors.Is(err, ErrObservationInterpretationMixed) {
		t.Fatalf("expected ErrObservationInterpretationMixed for dangling observation ref, got %v", err)
	}

	idClash := unknownObsRef
	idClash.Interpretations[0].ID = "obs-1"
	idClash.Interpretations[0].ObservationIDs = []string{"obs-1"}
	if err := idClash.Validate(); !errors.Is(err, ErrObservationInterpretationMixed) {
		t.Fatalf("expected ErrObservationInterpretationMixed for colliding IDs, got %v", err)
	}
}

package research

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	"github.com/egoist/mygo/ui"
)

func testTokens() kit.Tokens {
	return kit.TokensFromTheme(theme.Campbell(), config.FontSpec{}, config.FontSpec{})
}

func boolPtr(v bool) *bool      { return &v }
func f64Ptr(v float64) *float64 { return &v }

func makeTestPNG(t *testing.T, w, h int) ([]byte, string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 5), G: uint8(y * 7), B: 190, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func makeTestSVG() ([]byte, string) {
	raw := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="140" height="90" viewBox="0 0 140 90">` +
		`<circle cx="70" cy="45" r="30" fill="#1CA05A"/></svg>`)
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func assertReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
	if got := tt.StoreWrites(); len(got) > 0 {
		t.Errorf("store writes outside update: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static reactive effects: %v", got)
	}
}

func TestNoHardcodedRGBOrWebViewInResearchSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir research: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	forbiddenCalls := []string{".Hex(", "s.RGB(", "style.RGB(", "s.RGBA(", "style.RGBA(", "theme.RGB("}
	checked := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		data, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(data)
		for _, bad := range forbiddenCalls {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains hardcoded color constructor %q; must use theme.DerivedPalette", name, bad)
			}
		}
		if match := hexLiteral.FindString(src); match != "" {
			t.Errorf("%s contains hardcoded hex color %q; must use theme.DerivedPalette", name, match)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, data, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			p := strings.ToLower(imp.Path.Value)
			if strings.Contains(p, "webview") || strings.Contains(p, "webkit") {
				t.Errorf("%s imports forbidden webview package %s", name, imp.Path.Value)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "WebView" || sel.Sel.Name == "NewWebView" {
					t.Errorf("%s references forbidden WebView symbol .%s", name, sel.Sel.Name)
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("checked zero research source files")
	}
}

func TestVirtualized10kRowsWindowingDeltasAndBadges(t *testing.T) {
	ts := NewTableState(TableConfig{
		Tokens: testTokens(),
		Viewport: ViewportMetrics{
			ViewportHeight: 300,
			RowHeight:      30,
			Overscan:       2,
		},
	})
	err := ts.SetColumns([]researchv1.ComparisonColumn{
		{
			Key:            "accuracy",
			Label:          "Accuracy",
			Kind:           researchv1.ColumnMetric,
			Unit:           "%",
			FormatHint:     researchv1.NumberFormatTabular,
			HigherIsBetter: boolPtr(true),
			Sortable:       true,
		},
		{
			Key:            "loss",
			Label:          "Loss",
			Kind:           researchv1.ColumnMetric,
			FormatHint:     researchv1.NumberFormatTabular,
			HigherIsBetter: boolPtr(false),
			Sortable:       true,
		},
	})
	if err != nil {
		t.Fatalf("SetColumns: %v", err)
	}

	const total = 10500
	baseTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	rows := make([]researchv1.ComparisonRow, total)
	for i := 0; i < total; i++ {
		acc := 80.0 + float64(i%50)*0.2
		loss := 1.50 - float64(i%40)*0.02
		row := researchv1.ComparisonRow{
			RowIndex:         i,
			RunID:            fmt.Sprintf("run-%05d", i),
			ExperimentSpecID: "spec-1",
			HypothesisID:     "hyp-1",
			Label:            fmt.Sprintf("Trial %d", i),
			Status:           researchv1.RunStatusSucceeded,
			IsBaseline:       i == 0,
			Cells: map[string]researchv1.MetricCell{
				"accuracy": researchv1.NewMetricCell(acc, "%", nil, true),
				"loss":     researchv1.NewMetricCell(loss, "", nil, false),
			},
			CreatedAt: baseTime.Add(time.Duration(i) * time.Second),
		}
		switch i {
		case 5000:
			row.Status = researchv1.RunStatusFailed
			row.Flags.Failed = true
		case 5001:
			row.Status = researchv1.RunStatusNegative
			row.Flags.NegativeResult = true
			row.Cells["accuracy"] = researchv1.NewMetricCell(75.0, "%", nil, true)
			row.Cells["loss"] = researchv1.NewMetricCell(1.90, "", nil, false)
		case 5002:
			row.Status = researchv1.RunStatusInterrupted
			row.Flags.Interrupted = true
		case 5003:
			row.Flags.HasNaN = true
			row.Cells["loss"] = researchv1.NewMetricCell(math.NaN(), "", nil, false)
		case 5004:
			row.Flags.DataLeakSuspected = true
		case 5005:
			row.Flags.HasNaN = true
			row.Cells["loss"] = researchv1.NewMetricCell(math.Inf(1), "", nil, false)
		}
		rows[i] = row
	}

	ts.SetRows(rows)
	ts.SetBaseline("run-00000")

	if ts.TotalRows() != total {
		t.Fatalf("TotalRows = %d, want %d", ts.TotalRows(), total)
	}

	// Verify O(visible_rows) materialization at top of 10,500-row table.
	vis := ts.VisibleRows()
	if len(vis) == 0 || len(vis) > 25 {
		t.Fatalf("expected O(visible_rows) <= 25 for 300px/30px viewport, got %d", len(vis))
	}
	if ts.CachedWindowLen() != len(vis) {
		t.Fatalf("CachedWindowLen = %d, want %d", ts.CachedWindowLen(), len(vis))
	}
	if vis[0].Cells["accuracy"].FormatHint != researchv1.NumberFormatTabular {
		t.Fatalf("expected tnum FormatHint, got %q", vis[0].Cells["accuracy"].FormatHint)
	}
	if vis[0].Cells["accuracy"].DeltaTone != DeltaToneBaseline {
		t.Fatalf("baseline row tone = %v, want DeltaToneBaseline", vis[0].Cells["accuracy"].DeltaTone)
	}
	// Row 1 has higher accuracy (80.2 vs 80.0) and lower loss (1.48 vs 1.50) -> both improved!
	if vis[1].Cells["accuracy"].DeltaTone != DeltaToneImproved || vis[1].Cells["loss"].DeltaTone != DeltaToneImproved {
		t.Fatalf("row 1 delta tones = (%v, %v), want Improved/Improved",
			vis[1].Cells["accuracy"].DeltaTone, vis[1].Cells["loss"].DeltaTone)
	}

	// Scroll directly to row 5000 where all explicit anomaly/status badges live.
	ts.ScrollToRow(5000)
	midVis := ts.VisibleRows()
	if len(midVis) > 25 {
		t.Fatalf("scrolled window materialized %d rows, want <= 25 (O(visible_rows))", len(midVis))
	}
	win, err := ts.VisibleWindow()
	if err != nil {
		t.Fatalf("VisibleWindow validation failed: %v", err)
	}
	if win.TotalRows != total || win.Offset < 4990 || win.Offset > 5005 {
		t.Fatalf("unexpected window bounds: total=%d offset=%d len=%d", win.TotalRows, win.Offset, len(win.Rows))
	}

	byID := make(map[string]VisibleRowView, len(midVis))
	for _, rv := range midVis {
		byID[rv.Row.RunID] = rv
	}

	assertHasBadge := func(runID string, want BadgeKind) {
		t.Helper()
		rv, ok := byID[runID]
		if !ok {
			t.Fatalf("expected %s in visible window", runID)
		}
		for _, b := range rv.Badges {
			if b.Kind == want {
				return
			}
		}
		t.Fatalf("row %s missing badge %q (got %+v)", runID, want, rv.Badges)
	}

	assertHasBadge("run-05000", BadgeFailed)
	assertHasBadge("run-05001", BadgeNegative)
	assertHasBadge("run-05002", BadgeInterrupted)
	assertHasBadge("run-05003", BadgeNaNInf)
	assertHasBadge("run-05004", BadgeDataLeak)
	assertHasBadge("run-05005", BadgeNaNInf)

	// Verify regression highlighting on negative run 5001 (accuracy 75 < 80, loss 1.90 > 1.50).
	neg := byID["run-05001"]
	if neg.Cells["accuracy"].DeltaTone != DeltaToneRegressed || neg.Cells["loss"].DeltaTone != DeltaToneRegressed {
		t.Fatalf("expected regression tones for run-05001, got acc=%v loss=%v",
			neg.Cells["accuracy"].DeltaTone, neg.Cells["loss"].DeltaTone)
	}
	// Verify NaN & +Inf cell displays.
	if !byID["run-05003"].Cells["loss"].IsNonFinite || byID["run-05003"].Cells["loss"].ValueText != "NaN" {
		t.Fatalf("expected NaN cell display for run-05003, got %+v", byID["run-05003"].Cells["loss"])
	}
	if !byID["run-05005"].Cells["loss"].IsNonFinite || byID["run-05005"].Cells["loss"].ValueText != "+Inf" {
		t.Fatalf("expected +Inf cell display for run-05005, got %+v", byID["run-05005"].Cells["loss"])
	}
}

func TestArtifactViewerAndReproCommandPanel(t *testing.T) {
	var copied string
	av := NewArtifactViewerState(ArtifactViewerConfig{
		Tokens: testTokens(),
		OnCopy: func(text string) error {
			copied = text
			return nil
		},
	})

	pngBytes, pngSum := makeTestPNG(t, 40, 28)
	pngRef := domain.ArtifactRef{
		ArtifactID: "art-loss-png",
		RunID:      "exp-42",
		Kind:       "png",
		Path:       "artifacts/exp-42/loss.png",
		SHA256:     pngSum,
		SizeBytes:  int64(len(pngBytes)),
	}
	art, err := av.LoadArtifactBytes(pngRef, pngBytes)
	if err != nil {
		t.Fatalf("LoadArtifactBytes PNG: %v", err)
	}
	if art.WidthPx != 40 || art.HeightPx != 28 || art.Bitmap == nil {
		t.Fatalf("unexpected decoded PNG artifact: %+v", art)
	}
	if av.CachedBytes() <= 0 {
		t.Fatal("expected positive CachedBytes after PNG load")
	}

	svgBytes, svgSum := makeTestSVG()
	svgRef := domain.ArtifactRef{
		ArtifactID: "art-roc-svg",
		RunID:      "exp-42",
		Kind:       "svg",
		Path:       "artifacts/exp-42/roc.svg",
		SHA256:     svgSum,
		SizeBytes:  int64(len(svgBytes)),
	}
	if _, err := av.LoadArtifactBytes(svgRef, svgBytes); err != nil {
		t.Fatalf("LoadArtifactBytes SVG: %v", err)
	}

	// Reject HTML/WebView artifact and path traversal.
	badHTML := domain.ArtifactRef{
		ArtifactID: "art-html",
		RunID:      "exp-42",
		Kind:       "text/html",
		Path:       "artifacts/exp-42/report.html",
		SHA256:     svgSum,
		SizeBytes:  10,
	}
	if _, err := av.LoadArtifactBytes(badHTML, []byte("<html></html>")); !errors.Is(err, ErrUnsupportedArtifactFormat) {
		t.Fatalf("expected ErrUnsupportedArtifactFormat for HTML, got %v", err)
	}
	badTrav := domain.ArtifactRef{
		ArtifactID: "art-trav",
		RunID:      "exp-42",
		Kind:       "png",
		Path:       "../secret/evil.png",
		SHA256:     pngSum,
		SizeBytes:  int64(len(pngBytes)),
	}
	if _, err := av.LoadArtifactBytes(badTrav, pngBytes); !errors.Is(err, ErrUnsafeArtifactPath) {
		t.Fatalf("expected ErrUnsafeArtifactPath for traversal, got %v", err)
	}

	// Build reproducible command panel with refs/neowarp/exp/<run_id> + EnvFingerprint.
	expRef, err := domain.ExpSnapshotRef("exp-42")
	if err != nil {
		t.Fatalf("ExpSnapshotRef: %v", err)
	}
	run := domain.ResearchRun{
		RunID:  "exp-42",
		SpecID: "spec-42",
		Status: domain.RunSucceeded,
		Snapshot: domain.CodeSnapshot{
			Mode: domain.SnapshotExpRef,
			Ref:  expRef,
		},
		Env: domain.EnvFingerprint{
			InterpreterPath:    "/opt/conda/envs/ml/bin/python",
			VenvOrConda:        "conda:ml",
			PackagesFreezeHash: "abc123freeze",
			CUDAVersion:        "12.4",
			CuDNNVersion:       "9.1",
			DriverVersion:      "555.42",
		},
		StartedAt: time.Now().UTC(),
	}
	spec := &domain.ExperimentSpec{
		SpecID:                "spec-42",
		GoalID:                "goal-1",
		QuestionID:            "q-1",
		HypothesisID:          "h-1",
		ControlledVariable:    "lr=1e-3",
		FalsificationCriteria: "val_loss < 1.0",
		StopRule:              "max_epochs=10",
		Snapshot:              run.Snapshot,
		Env:                   run.Env,
		Datasets: []domain.DatasetRef{
			{
				DatasetID:        "imagenet-mini",
				Path:             "/data/imagenet-mini",
				ManifestChecksum: strings.Repeat("a", 64),
				ReadOnly:         true,
			},
		},
		Checkpoints: domain.DefaultCheckpointPolicy(),
		Command:     []string{"python", "train.py", "--lr", "1e-3"},
		CreatedAt:   time.Now().UTC(),
	}

	bundle, err := av.SetReproRun(run, spec)
	if err != nil {
		t.Fatalf("SetReproRun: %v", err)
	}
	if bundle.SnapshotRef != "refs/neowarp/exp/exp-42" {
		t.Fatalf("SnapshotRef = %q, want refs/neowarp/exp/exp-42", bundle.SnapshotRef)
	}
	if !strings.Contains(bundle.CopyableScript, "refs/neowarp/exp/exp-42") ||
		!strings.Contains(bundle.CopyableScript, "abc123freeze") ||
		!strings.Contains(bundle.CopyableScript, "python train.py --lr 1e-3") {
		t.Fatalf("CopyableScript missing required repro details:\n%s", bundle.CopyableScript)
	}
	script, err := av.CopyReproCommand()
	if err != nil || copied != script {
		t.Fatalf("CopyReproCommand failed: err=%v copied=%q", err, copied)
	}

	// Dirty patch snapshot must be rejected!
	dirtyRun := run
	dirtyRun.Snapshot = domain.CodeSnapshot{Mode: domain.SnapshotDirtyPatch, Dirty: true}
	if _, err := av.SetReproRun(dirtyRun, nil); !errors.Is(err, domain.ErrDirtyPatchRejected) {
		t.Fatalf("expected ErrDirtyPatchRejected for dirty patch, got %v", err)
	}

	// Release clears all decoded pixel memory.
	if released := av.Release(true); released <= 0 {
		t.Fatal("expected positive bytes released")
	}
	if av.CachedBytes() != 0 {
		t.Fatalf("expected 0 CachedBytes after Release, got %d", av.CachedBytes())
	}
}

func TestProvenanceNavigatorImmutabilityAndChildHypothesisFlow(t *testing.T) {
	now := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	sha := strings.Repeat("b", 64)
	nav := NewProvenanceNavState(testTokens())

	if err := nav.AddQuestion(domain.ProvenanceQuestion{
		ID:        "q-1",
		Title:     "Does cosine decay reduce overfitting?",
		Statement: "Measure validation loss under cosine LR decay vs constant LR.",
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("AddQuestion: %v", err)
	}

	origCriteria := []domain.AcceptanceCriterion{
		{ID: "c-loss", MetricKey: "val_loss", Comparator: domain.CompareLT, TargetValue: 1.0},
	}
	if err := nav.AddHypothesis(domain.ProvenanceHypothesis{
		ID:                 "h-1",
		QuestionID:         "q-1",
		Statement:          "Cosine decay reaches val_loss < 1.0",
		AcceptanceCriteria: origCriteria,
		CreatedAt:          now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("AddHypothesis: %v", err)
	}

	if err := nav.AddExperimentSpec(domain.ProvenanceExperimentSpec{
		ID:           "spec-1",
		HypothesisID: "h-1",
		Title:        "Cosine Decay Run Spec",
		CodeRevision: "refs/neowarp/exp/run-1",
		CreatedAt:    now.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("AddExperimentSpec: %v", err)
	}

	if err := nav.AddRun(domain.ProvenanceRun{
		ID:               "run-1",
		ExperimentSpecID: "spec-1",
		HypothesisID:     "h-1",
		Outcome:          domain.RunOutcomeNegative,
		StartedAt:        now.Add(3 * time.Minute),
		FinishedAt:       now.Add(4 * time.Minute),
		Metrics: []domain.MetricRecord{
			{ID: "m-1", RunID: "run-1", Name: "val_loss", Value: f64Ptr(1.08), RecordedAt: now.Add(4 * time.Minute)},
		},
		Artifacts: []domain.ArtifactRecord{
			{
				ID:        "a-1",
				RunID:     "run-1",
				Kind:      "png",
				Path:      "artifacts/run-1/loss.png",
				SHA256:    sha,
				SizeBytes: 512,
				CreatedAt: now.Add(4 * time.Minute),
			},
		},
	}); err != nil {
		t.Fatalf("AddRun: %v", err)
	}

	if err := nav.AddConclusion(domain.ProvenanceConclusion{
		ID:           "conc-1",
		QuestionID:   "q-1",
		HypothesisID: "h-1",
		RunIDs:       []string{"run-1"},
		Verdict:      domain.VerdictRefuted,
		Observations: []domain.ExperimentalObservation{
			{
				ID:         "obs-1",
				RunID:      "run-1",
				SourceKind: domain.ObservationSourceMetric,
				MetricIDs:  []string{"m-1"},
				Fact:       "Measured val_loss = 1.08 at final epoch (above 1.0 threshold).",
				ObservedAt: now.Add(5 * time.Minute),
			},
		},
		Interpretations: []domain.ModelInterpretation{
			{
				ID:             "interp-1",
				Author:         domain.AuthorAgent,
				ModelID:        "neowarp-research-agent",
				ObservationIDs: []string{"obs-1"},
				Claim:          "Warmup may be needed before cosine decay.",
				Reasoning:      "Initial gradient spikes destabilized early epochs before LR decayed.",
				Confidence:     0.72,
				CreatedAt:      now.Add(6 * time.Minute),
			},
		},
		CreatedAt: now.Add(6 * time.Minute),
	}); err != nil {
		t.Fatalf("AddConclusion: %v", err)
	}

	// Add LiteratureRef and bidirectional EvidenceLink.
	if err := nav.AddLiterature(domain.LiteratureRef{
		ID:      "lit-sgdr",
		Title:   "SGDR: Stochastic Gradient Descent with Warm Restarts",
		Authors: []string{"Loshchilov", "Hutter"},
		Year:    2017,
		ArXivID: "1608.03983",
		AddedAt: now,
	}); err != nil {
		t.Fatalf("AddLiterature: %v", err)
	}
	if err := nav.AddEvidenceLink(domain.EvidenceLink{
		ID:        "ev-1",
		From:      domain.NodeRef{Kind: domain.NodeLiterature, ID: "lit-sgdr"},
		To:        domain.NodeRef{Kind: domain.NodeHypothesis, ID: "h-1"},
		Relation:  domain.RelationMotivates,
		Excerpt:   "Cosine annealing schedule with warmup.",
		CreatedAt: now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("AddEvidenceLink: %v", err)
	}

	// 1. Mutating original acceptance criteria MUST fail with ErrAcceptanceCriteriaImmutable.
	err := nav.AttemptMutateAcceptanceCriteria("h-1", []domain.AcceptanceCriterion{
		{ID: "c-loss", MetricKey: "val_loss", Comparator: domain.CompareLT, TargetValue: 1.2},
	})
	if !errors.Is(err, domain.ErrAcceptanceCriteriaImmutable) {
		t.Fatalf("expected ErrAcceptanceCriteriaImmutable, got %v", err)
	}

	// 2. Deleting a negative run MUST fail permanently.
	if err := nav.AttemptDeleteRun("run-1"); !errors.Is(err, domain.ErrRunPreservedPermanently) {
		t.Fatalf("expected ErrRunPreservedPermanently, got %v", err)
	}

	// 3. New discovery opens child hypothesis h-2 without mutating h-1's acceptance criteria.
	child, err := nav.OpenChildHypothesisFromDiscovery(
		"h-1",
		"h-2",
		"Cosine decay with 500-step linear warmup reaches val_loss < 1.0",
		[]domain.AcceptanceCriterion{
			{ID: "c-loss-2", MetricKey: "val_loss", Comparator: domain.CompareLT, TargetValue: 1.0},
		},
		"run-1",
		"run-1 showed early loss spike without warmup; testing warmup child hypothesis.",
		now.Add(7*time.Minute),
	)
	if err != nil {
		t.Fatalf("OpenChildHypothesisFromDiscovery: %v", err)
	}
	if child.ParentHypothesisID != "h-1" || child.DerivedFromRunID != "run-1" {
		t.Fatalf("unexpected child hypothesis lineage: %+v", child)
	}
	origAfter, ok := nav.Graph().Hypothesis("h-1")
	if !ok || len(origAfter.AcceptanceCriteria) != 1 || origAfter.AcceptanceCriteria[0].TargetValue != 1.0 {
		t.Fatalf("parent hypothesis criteria mutated: %+v", origAfter)
	}

	// 4. Bidirectional navigation checks across Question <-> Hypothesis <-> Conclusion <-> Literature.
	selConc, err := nav.Select(domain.NodeRef{Kind: domain.NodeConclusion, ID: "conc-1"})
	if err != nil {
		t.Fatalf("Select conclusion: %v", err)
	}
	if selConc.Trace == nil || selConc.Trace.Question.ID != "q-1" {
		t.Fatalf("expected full ProvenanceTrace to q-1, got %+v", selConc.Trace)
	}
	if len(selConc.ObservationPanel.Observations) != 1 || len(selConc.InterpretPanel.Interpretations) != 1 {
		t.Fatalf("expected strictly separated 1 observation and 1 interpretation, got obs=%d interp=%d",
			len(selConc.ObservationPanel.Observations), len(selConc.InterpretPanel.Interpretations))
	}

	selHyp, err := nav.Select(domain.NodeRef{Kind: domain.NodeHypothesis, ID: "h-1"})
	if err != nil {
		t.Fatalf("Select hypothesis: %v", err)
	}
	if len(selHyp.IncomingEvidence) != 1 || selHyp.IncomingEvidence[0].Literature == nil {
		t.Fatalf("expected incoming literature link on h-1, got %+v", selHyp.IncomingEvidence)
	}
	selLit, err := nav.Select(domain.NodeRef{Kind: domain.NodeLiterature, ID: "lit-sgdr"})
	if err != nil {
		t.Fatalf("Select literature: %v", err)
	}
	if len(selLit.OutgoingEvidence) != 1 || selLit.OutgoingEvidence[0].Peer.ID != "h-1" {
		t.Fatalf("expected outgoing link from lit-sgdr to h-1, got %+v", selLit.OutgoingEvidence)
	}
}

func TestFiveResearchKPIsCalculationAndZeroDenominators(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	kd := NewKPIDashboardState(testTokens())

	rep, err := kd.SetCounters(researchv1.ResearchKPICounters{
		ReproducedBaselines:    9,
		AttemptedBaselines:     10,
		FullyReproducedRuns:    17,
		AuditedRuns:            20,
		ValidConclusions:       6,
		BudgetUnitsSpent:       12.0,
		BudgetUnitLabel:        "GPU-hr",
		RecoveredFaults:        4,
		TotalFaults:            5,
		HumanInterventionCount: 2,
	}, now)
	if err != nil {
		t.Fatalf("SetCounters: %v", err)
	}
	if math.Abs(rep.BaselineReproductionRate-0.90) > 1e-9 ||
		math.Abs(rep.FullReproducibilityRatio-0.85) > 1e-9 ||
		math.Abs(rep.ValidConclusionsPerBudgetUnit-0.50) > 1e-9 ||
		math.Abs(rep.FaultRecoveryRatio-0.80) > 1e-9 ||
		rep.HumanInterventionCount != 2 {
		t.Fatalf("unexpected KPI report: %+v", rep)
	}
	cards := kd.Cards()
	if len(cards) != 5 {
		t.Fatalf("len(cards) = %d, want 5", len(cards))
	}

	// Zero denominators must produce clean 0.0 values (never NaN/Inf).
	zeroRep, err := kd.SetCounters(researchv1.ResearchKPICounters{
		BudgetUnitLabel: "GPU-hr",
	}, now)
	if err != nil {
		t.Fatalf("zero denom SetCounters: %v", err)
	}
	if zeroRep.BaselineReproductionRate != 0 ||
		zeroRep.FullReproducibilityRatio != 0 ||
		zeroRep.ValidConclusionsPerBudgetUnit != 0 ||
		zeroRep.FaultRecoveryRatio != 0 {
		t.Fatalf("expected clean zero KPIs, got %+v", zeroRep)
	}

	// Invalid counter (Reproduced > Attempted) must be rejected.
	if _, err := kd.SetCounters(researchv1.ResearchKPICounters{
		ReproducedBaselines: 5,
		AttemptedBaselines:  2,
		BudgetUnitLabel:     "GPU-hr",
	}, now); !errors.Is(err, researchv1.ErrInvalidResearchKPI) {
		t.Fatalf("expected ErrInvalidResearchKPI, got %v", err)
	}
}

func TestWorkbenchRenderAndCleanTeardownZeroLeaks(t *testing.T) {
	baseGoroutines := runtime.NumGoroutine()
	wb := NewWorkbenchState(WorkbenchConfig{
		Title:  "Vibe Research Workbench",
		Tokens: testTokens(),
	})

	// Populate KPIs, Table, Chart, and PNG Artifact.
	_, _ = wb.KPIs.SetCounters(researchv1.ResearchKPICounters{
		ReproducedBaselines:    4,
		AttemptedBaselines:     4,
		FullyReproducedRuns:    10,
		AuditedRuns:            10,
		ValidConclusions:       3,
		BudgetUnitsSpent:       6,
		BudgetUnitLabel:        "GPU-hr",
		RecoveredFaults:        2,
		TotalFaults:            2,
		HumanInterventionCount: 0,
	}, time.Now().UTC())

	_ = wb.Table.SetColumns([]researchv1.ComparisonColumn{
		{Key: "score", Label: "Score", Kind: researchv1.ColumnMetric, FormatHint: researchv1.NumberFormatTabular},
	})
	wb.Table.SetRows([]researchv1.ComparisonRow{
		{
			RowIndex:   0,
			RunID:      "exp-base",
			Status:     researchv1.RunStatusSucceeded,
			IsBaseline: true,
			Cells:      map[string]researchv1.MetricCell{"score": researchv1.NewMetricCell(91.5, "%", nil, true)},
			CreatedAt:  time.Now().UTC(),
		},
	})
	_ = wb.Table.VisibleRows()

	pngBytes, pngSum := makeTestPNG(t, 24, 24)
	_, err := wb.Artifacts.LoadArtifactBytes(domain.ArtifactRef{
		ArtifactID: "art-1",
		RunID:      "exp-base",
		Kind:       "png",
		Path:       "artifacts/exp-base/plot.png",
		SHA256:     pngSum,
		SizeBytes:  int64(len(pngBytes)),
	}, pngBytes)
	if err != nil {
		t.Fatalf("LoadArtifactBytes: %v", err)
	}

	_ = wb.Chart.SetSpec(researchv1.ChartSpec{
		Version:       researchv1.Version1,
		SchemaVersion: researchv1.SchemaVersion,
		ID:            "wb-chart",
		Title:         "Score Curve",
		XAxis:         researchv1.AxisSpec{Label: "Step", Scale: researchv1.AxisLinear},
		YAxis:         researchv1.AxisSpec{Label: "Score", Scale: researchv1.AxisLinear},
		Series: []researchv1.ChartSeries{
			{
				ID:    "s1",
				Label: "Base",
				Kind:  researchv1.SeriesLine,
				Points: []researchv1.ChartPoint{
					{X: 1, Y: f64Ptr(88.0)},
					{X: 2, Y: f64Ptr(91.5)},
				},
			},
		},
	}, chart.LayoutOptions{Width: 420, Height: 180})

	tt := ui.NewTester(func() {
		Panel(PanelProps{State: wb})
	}, 1100, 900)
	if !tt.HasText("Vibe Research Workbench") {
		t.Fatal("expected workbench title in rendered tree")
	}
	if !tt.HasText("Research KPIs") {
		t.Fatal("expected Research KPIs section")
	}
	assertReactiveClean(t, tt)
	tt.Close()

	// Deactivate must release viewport + artifact cached bytes cleanly.
	deact := wb.Deactivate()
	if deact.ReleasedViewportRows == 0 || deact.ReleasedArtifactByte == 0 {
		t.Fatalf("Deactivate did not release cached resources: %+v", deact)
	}
	if wb.Active() {
		t.Fatal("expected workbench Active() == false after Deactivate")
	}
	if wb.Table.CachedWindowLen() != 0 || wb.Artifacts.CachedBytes() != 0 {
		t.Fatalf("caches not empty after Deactivate: table=%d artifacts=%d",
			wb.Table.CachedWindowLen(), wb.Artifacts.CachedBytes())
	}

	// Close must be idempotent and leave zero lingering goroutines.
	_ = wb.Close()
	_ = wb.Close()
	if !wb.Closed() {
		t.Fatal("expected workbench Closed() == true")
	}
	runtime.GC()
	if after := runtime.NumGoroutine(); after > baseGoroutines+1 {
		t.Fatalf("possible goroutine leak after Close: before=%d after=%d", baseGoroutines, after)
	}
}

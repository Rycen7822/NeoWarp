package chaos_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/research"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/extensions"
	"github.com/Rycen7822/NeoWarp/internal/runner/gpu"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/broker"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/gc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/triggers"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/internal/store/datasets"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
)

type fakeGPUCmdRunner struct {
	winOut []byte
	winErr error
	wslOut []byte
	wslErr error
	distro string
}

func (f *fakeGPUCmdRunner) Run(
	_ context.Context, name string, args ...string,
) ([]byte, error) {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "wsl") {
		if len(args) >= 2 && args[0] == "--list" {
			return []byte(f.distro + "\n"), nil
		}
		if f.wslErr != nil {
			return nil, f.wslErr
		}
		return f.wslOut, nil
	}
	if f.winErr != nil {
		return nil, f.winErr
	}
	return f.winOut, nil
}

func f64Ptr(v float64) *float64 { return &v }
func boolPtr(v bool) *bool      { return &v }
func intPtr(v int) *int         { return &v }
func i64Ptr(v int64) *int64     { return &v }

// TestChaos7_VibeResearchFullChainAndZeroProcessTeardown verifies the complete
// Vibe Research end-to-end chain (ADE §8, §12.2):
// Question -> Hypothesis -> ExperimentSpec (isolated ref + env fingerprint) ->
// datasets.Registry zero-copy checksum verification -> broker.Broker Windows+WSL2
// unified GPU UUID exclusive lease (plus degraded single-slot fallback check) ->
// Run -> Metrics/Artifacts -> research 10k virtualized table + native chart +
// Provenance (observation/interpretation split + child-hypothesis branching) ->
// gc.Collector bounded best+last retention with audit trail -> deterministic
// teardown verifying 0 active triggers/leases/optional resources & 0 WebView imports.
func TestChaos7_VibeResearchFullChainAndZeroProcessTeardown(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 15, 0, 0, 0, time.UTC)
	clk := newManualClock(now)

	rootDir := t.TempDir()
	dbPath := filepath.Join(rootDir, "automation.db")
	sqlStore, err := store.Open(ctx, store.OpenOptions{
		Path:             dbPath,
		DisableDiskGuard: true,
		Now:              clk.Now,
	})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = sqlStore.Close() }()

	// 1. External read-only dataset zero-copy registration & checksum verification.
	datasetDir := filepath.Join(rootDir, "external-dataset")
	if err := os.MkdirAll(filepath.Join(datasetDir, "splits"), 0o755); err != nil {
		t.Fatalf("mkdir dataset: %v", err)
	}
	trainPath := filepath.Join(datasetDir, "splits", "train.jsonl")
	valPath := filepath.Join(datasetDir, "splits", "val.jsonl")
	if err := os.WriteFile(trainPath, []byte("{\"x\":1,\"y\":2}\n"), 0o644); err != nil {
		t.Fatalf("write train dataset: %v", err)
	}
	if err := os.WriteFile(valPath, []byte("{\"x\":3,\"y\":4}\n"), 0o644); err != nil {
		t.Fatalf("write val dataset: %v", err)
	}

	indexDir := filepath.Join(rootDir, "dataset-index")
	reg, err := datasets.OpenRegistry(
		filepath.Join(indexDir, "datasets.json"),
		datasets.WithClock(clk.Now),
	)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	manifest, err := reg.Register(ctx, datasets.RegisterRequest{
		DatasetID: "ds-bench-v1",
		Name:      "Benchmark V1",
		RootPath:  datasetDir,
	})
	if err != nil {
		t.Fatalf("Register dataset: %v", err)
	}
	if manifest.AccessMode != researchv1.DatasetAccessModeReadOnly ||
		manifest.Materialization != researchv1.DatasetMaterializationZeroCopy {
		t.Fatalf("unexpected dataset mode: access=%s mat=%s",
			manifest.AccessMode, manifest.Materialization)
	}
	vRep, err := reg.VerifyManifest(ctx, "ds-bench-v1")
	if err != nil || !vRep.Valid {
		t.Fatalf("VerifyManifest failed: valid=%v err=%v", vRep.Valid, err)
	}
	if err := reg.RejectMutation("ds-bench-v1", "overwrite"); !errors.Is(
		err, datasets.ErrReadOnlyDataset,
	) {
		t.Fatalf("expected ErrReadOnlyDataset, got %v", err)
	}
	// Verify zero-copy: indexDir contains only datasets.json, no copied dataset files.
	idxEntries, err := os.ReadDir(indexDir)
	if err != nil || len(idxEntries) != 1 || idxEntries[0].Name() != "datasets.json" {
		t.Fatalf("zero-copy violated: unexpected files in indexDir: %+v (err=%v)",
			idxEntries, err)
	}
	dsRef, err := reg.DatasetRef("ds-bench-v1")
	if err != nil {
		t.Fatalf("DatasetRef: %v", err)
	}

	// 2. Question -> Hypothesis -> ExperimentSpec (reject bare dirty_patch, accept exp_ref).
	if err := sqlStore.CreateGoal(ctx, domain.Goal{
		GoalID:      "goal-res-1",
		WorkspaceID: "ws-research",
		Title:       "Optimize cosine learning rate schedule",
		State:       domain.GoalActive,
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}

	expRef, err := domain.ExpSnapshotRef("run-001")
	if err != nil {
		t.Fatalf("ExpSnapshotRef: %v", err)
	}
	envFP := domain.EnvFingerprint{
		InterpreterPath:    "/opt/conda/envs/ml/bin/python3",
		VenvOrConda:        "conda:ml",
		PackagesFreezeHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		CUDAVersion:        "12.4",
		CuDNNVersion:       "9.1",
		DriverVersion:      "555.42",
	}

	dirtySpec := store.ResearchSpecRecord{
		SpecID:                "spec-dirty-bad",
		GoalID:                "goal-res-1",
		QuestionID:            "q-1",
		QuestionText:          "Does cosine warmup reduce validation loss?",
		HypothesisID:          "h-1",
		HypothesisStatement:   "Cosine warmup lowers val_loss <= 0.15.",
		ControlledVariable:    "lr_schedule=cosine_warmup",
		FalsificationCriteria: "val_loss > 0.15 after 500 steps",
		StopRule:              "stop at 500 steps or NaN loss",
		SnapshotMode:          domain.SnapshotDirtyPatch,
		SnapshotRef:           "dirty.patch",
		Env:                   envFP,
		Datasets:              []domain.DatasetRef{dsRef},
	}
	if err := sqlStore.CreateResearchSpec(ctx, dirtySpec); !errors.Is(
		err, domain.ErrDirtyPatchRejected,
	) {
		t.Fatalf("expected ErrDirtyPatchRejected for dirty_patch, got %v", err)
	}

	validSpec := dirtySpec
	validSpec.SpecID = "spec-001"
	validSpec.SnapshotMode = domain.SnapshotExpRef
	validSpec.SnapshotRef = expRef
	validSpec.CheckpointPolicy = domain.CheckpointBestAndLast
	if err := sqlStore.CreateResearchSpec(ctx, validSpec); err != nil {
		t.Fatalf("CreateResearchSpec valid: %v", err)
	}

	// 3. Windows + WSL2 unified physical GPU UUID discovery & exclusive lease + degraded fallback.
	const sharedUUID = "GPU-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	csvOut := []byte(sharedUUID + ", NVIDIA GeForce RTX 4090, 24564\n")
	disc := gpu.NewDiscoverer(gpu.WithCommandRunner(&fakeGPUCmdRunner{
		winOut: csvOut,
		wslOut: csvOut,
		distro: "Ubuntu-24.04",
	}))
	res := disc.Discover(ctx, gpu.DiscoverOptions{
		HostID:                 "workstation-res",
		AutoDiscoverWSLDistros: true,
	})
	if res.DegradedMode || len(res.GPUs) != 1 {
		t.Fatalf("expected 1 unified non-degraded GPU across Windows+WSL2, got %+v", res)
	}
	winResID, okWin := res.ResourceIDFor(broker.HostDomainWindows, "", 0)
	wslResID, okWSL := res.ResourceIDFor(broker.HostDomainWSL2, "Ubuntu-24.04", 0)
	if !okWin || !okWSL || winResID != wslResID {
		t.Fatalf("Windows and WSL2 must map to identical canonical resource_id: win=%q(%v) wsl=%q(%v)",
			winResID, okWin, wslResID, okWSL)
	}

	brk, err := broker.NewBroker(broker.WithClock(clk.Now))
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}
	winLease, err := brk.Acquire(ctx, broker.LeaseAcquireRequest{
		ResourceID:       winResID,
		RunID:            "run-001",
		JobID:            "job-win-001",
		HolderDomain:     broker.HostDomainWindows,
		HolderPID:        9001,
		ProcessStartTime: 700001,
		TTL:              5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Acquire Windows GPU lease: %v", err)
	}
	// WSL2 job targeting the same physical GPU MUST be blocked!
	if _, err := brk.TryAcquire(broker.LeaseAcquireRequest{
		ResourceID:       wslResID,
		RunID:            "run-002",
		JobID:            "job-wsl-002",
		HolderDomain:     broker.HostDomainWSL2,
		HolderPID:        9002,
		ProcessStartTime: 700002,
		TTL:              5 * time.Minute,
	}); !errors.Is(err, broker.ErrResourceBusy) {
		t.Fatalf("expected ErrResourceBusy when WSL2 contests Windows GPU UUID, got %v", err)
	}
	if err := brk.Release(ctx, broker.LeaseReleaseRequest{
		LeaseID:    winLease.LeaseID,
		FenceToken: winLease.FenceToken,
	}); err != nil {
		t.Fatalf("Release Windows GPU lease: %v", err)
	}

	// Degraded single-slot fallback check when NVML UUID is unavailable.
	degradedDisc := gpu.NewDiscoverer(gpu.WithCommandRunner(&fakeGPUCmdRunner{
		winErr: errors.New("nvml library not found"),
		wslErr: errors.New("nvidia-smi unavailable"),
		distro: "Ubuntu-24.04",
	}))
	degRes := degradedDisc.Discover(ctx, gpu.DiscoverOptions{
		HostID:     "workstation-res",
		WSLDistros: []string{"Ubuntu-24.04"},
	})
	if !degRes.DegradedMode || !degRes.UIWarningFlag ||
		degRes.UIWarningCode != broker.UIWarningNVMLUnavailable {
		t.Fatalf("expected degraded single-slot mode with UIWarningFlag, got %+v", degRes)
	}
	degSlotWin, ok1 := degRes.ResourceIDFor(broker.HostDomainWindows, "", 0)
	degSlotWSL, ok2 := degRes.ResourceIDFor(broker.HostDomainWSL2, "Ubuntu-24.04", 0)
	if !ok1 || !ok2 || degSlotWin != degSlotWSL {
		t.Fatalf("degraded mode must unify Windows+WSL2 onto one shared slot: %q vs %q",
			degSlotWin, degSlotWSL)
	}
	degLease, err := brk.Acquire(ctx, broker.LeaseAcquireRequest{
		ResourceID:       degSlotWin,
		RunID:            "run-deg-1",
		JobID:            "job-deg-1",
		HolderDomain:     broker.HostDomainWindows,
		HolderPID:        9010,
		ProcessStartTime: 700010,
		TTL:              5 * time.Minute,
		DegradedMode:     true,
	})
	if err != nil {
		t.Fatalf("Acquire degraded GPU slot: %v", err)
	}
	if _, err := brk.TryAcquire(broker.LeaseAcquireRequest{
		ResourceID:       degSlotWSL,
		RunID:            "run-deg-2",
		JobID:            "job-deg-2",
		HolderDomain:     broker.HostDomainWSL2,
		HolderPID:        9011,
		ProcessStartTime: 700011,
		TTL:              5 * time.Minute,
		DegradedMode:     true,
	}); !errors.Is(err, broker.ErrResourceBusy) {
		t.Fatalf("expected ErrResourceBusy on degraded single slot, got %v", err)
	}
	if err := brk.Release(ctx, broker.LeaseReleaseRequest{
		LeaseID:    degLease.LeaseID,
		FenceToken: degLease.FenceToken,
	}); err != nil {
		t.Fatalf("Release degraded slot: %v", err)
	}

	// 4. Persist Run -> Metrics (finite + NaN) -> Artifacts -> Conclusion in SQLite.
	fin := now.Add(12 * time.Minute)
	if err := sqlStore.CreateResearchRun(ctx, store.ResearchRunRecord{
		RunID:            "run-001",
		SpecID:           "spec-001",
		Status:           domain.RunSucceeded,
		IsBaseline:       true,
		SnapshotRef:      expRef,
		Env:              envFP,
		ExitCode:         intPtr(0),
		ReproduceCommand: "python train.py --lr-schedule cosine --seed 42",
		StartedAt:        now,
		FinishedAt:       &fin,
	}); err != nil {
		t.Fatalf("CreateResearchRun: %v", err)
	}

	reportSHA := sha256Hex([]byte("val_loss=0.12\n"))
	if err := sqlStore.CreateArtifact(ctx, store.Artifact{
		ArtifactID: "art-summary-001",
		GoalID:     "goal-res-1",
		RunID:      "run-001",
		Kind:       "metrics_summary",
		RelPath:    "runs/run-001/summary.json",
		MimeType:   "application/json",
		SizeBytes:  14,
		SHA256:     reportSHA,
	}); err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}

	metricsBatch := []store.MetricRecord{
		{MetricSample: domain.NewMetricSample("run-001", "val_loss", 100, 0.42, domain.MetricSourceJSONL, now)},
		{MetricSample: domain.NewMetricSample("run-001", "val_loss", 300, 0.12, domain.MetricSourceJSONL, now)},
		{MetricSample: domain.NewMetricSample("run-001", "val_loss", 500, 0.20, domain.MetricSourceJSONL, now)},
		{MetricSample: domain.NewMetricSample("run-001", "grad_norm", 200, math.NaN(), domain.MetricSourceJSONL, now)},
	}
	recordedMetrics, err := sqlStore.RecordMetricsBatch(ctx, metricsBatch)
	if err != nil || len(recordedMetrics) != 4 {
		t.Fatalf("RecordMetricsBatch: len=%d err=%v", len(recordedMetrics), err)
	}
	if !recordedMetrics[3].IsNaN {
		t.Fatal("expected NaN metric sample to preserve is_nan=true")
	}

	if err := sqlStore.RecordResearchConclusion(
		ctx,
		"run-001",
		"conc-001",
		"art-summary-001",
		"Step 300 achieved val_loss=0.1200 on ds-bench-v1; step 500 regressed to 0.2000.",
		"Cosine warmup improves early convergence; overfitting begins past step 300.",
	); err != nil {
		t.Fatalf("RecordResearchConclusion: %v", err)
	}

	// 5. Research Workbench: 10k virtualized table + native chart + Provenance + KPIs.
	toks := kit.TokensFromTheme(theme.Campbell(), config.FontSpec{}, config.FontSpec{})
	wb := research.NewWorkbenchState(research.WorkbenchConfig{
		Title:  "Chaos 7 Research Workbench",
		Tokens: toks,
	})
	if err := wb.Table.SetColumns([]researchv1.ComparisonColumn{
		{Key: "val_loss", Label: "Val Loss", Kind: researchv1.ColumnMetric,
			FormatHint: researchv1.NumberFormatTabular, HigherIsBetter: boolPtr(false), Sortable: true},
		{Key: "accuracy", Label: "Accuracy", Kind: researchv1.ColumnMetric,
			FormatHint: researchv1.NumberFormatTabular, HigherIsBetter: boolPtr(true), Sortable: true},
	}); err != nil {
		t.Fatalf("Table.SetColumns: %v", err)
	}

	const totalRows = researchv1.TargetVirtualizedRowCapacity
	rows := make([]researchv1.ComparisonRow, totalRows)
	for i := 0; i < totalRows; i++ {
		status := researchv1.RunStatusSucceeded
		flags := researchv1.RowFlags{}
		lossVal := 0.12 + float64(i%200)*0.001
		accVal := 0.91 - float64(i%100)*0.0005
		cells := map[string]researchv1.MetricCell{
			"val_loss": researchv1.NewMetricCell(lossVal, "", nil, false),
			"accuracy": researchv1.NewMetricCell(accVal, "%", nil, true),
		}
		if i == 1 {
			status = researchv1.RunStatusFailed
			flags.Failed = true
			flags.HasNaN = true
			cells["val_loss"] = researchv1.NewMetricCell(math.NaN(), "", nil, false)
		} else if i == 2 {
			status = researchv1.RunStatusNegative
			flags.NegativeResult = true
		}
		rows[i] = researchv1.ComparisonRow{
			RowIndex:         i,
			RunID:            fmt.Sprintf("run-%05d", i),
			ExperimentSpecID: "spec-001",
			HypothesisID:     "h-1",
			Label:            fmt.Sprintf("Exp %d", i),
			Status:           status,
			IsBaseline:       i == 0,
			Cells:            cells,
			Flags:            flags,
			CreatedAt:        now.Add(time.Duration(i) * time.Second),
		}
	}
	wb.Table.SetRows(rows)
	wb.Table.SetViewport(0, 300, 30)

	if wb.Table.TotalRows() != totalRows {
		t.Fatalf("expected %d rows in virtualized table, got %d", totalRows, wb.Table.TotalRows())
	}
	vis := wb.Table.VisibleRows()
	if len(vis) == 0 || len(vis) > 40 {
		t.Fatalf("virtualized table must materialize only O(visible_rows), got %d", len(vis))
	}
	if wb.Table.CachedWindowLen() != len(vis) {
		t.Fatalf("cached window len mismatch: %d != %d", wb.Table.CachedWindowLen(), len(vis))
	}
	win, err := wb.Table.VisibleWindow()
	if err != nil || win.TotalRows != totalRows {
		t.Fatalf("VisibleWindow failed: total=%d err=%v", win.TotalRows, err)
	}
	// Verify scrolling deep into the 10k catalog stays O(visible) and accurate.
	wb.Table.ScrollToRow(9500)
	deepVis := wb.Table.VisibleRows()
	if len(deepVis) == 0 || len(deepVis) > 40 {
		t.Fatalf("deep scroll must remain O(visible_rows), got %d", len(deepVis))
	}
	startIdx, _ := wb.Table.VisibleRange()
	if startIdx < 9490 {
		t.Fatalf("expected scrolled startIdx near 9500, got %d", startIdx)
	}

	// Native chart rendering + hover hit test + WebView fallback rejection.
	chartSpec := researchv1.ChartSpec{
		Version:       researchv1.Version1,
		SchemaVersion: researchv1.SchemaVersion,
		ID:            "chart-val-loss",
		Title:         "Validation Loss vs Step",
		XAxis:         researchv1.AxisSpec{Label: "Step", Scale: researchv1.AxisLinear},
		YAxis:         researchv1.AxisSpec{Label: "Loss", Scale: researchv1.AxisLinear},
		Series: []researchv1.ChartSeries{
			{
				ID:    "run-001",
				Label: "Cosine Warmup",
				Kind:  researchv1.SeriesLine,
				RunID: "run-001",
				Points: []researchv1.ChartPoint{
					{X: 100, Y: f64Ptr(0.42), Step: i64Ptr(100)},
					{X: 200, NonFinite: true, Step: i64Ptr(200)},
					{X: 300, Y: f64Ptr(0.12), Step: i64Ptr(300)},
					{X: 500, Y: f64Ptr(0.20), Step: i64Ptr(500)},
				},
			},
		},
		BaselineMarkers: []researchv1.BaselineMarker{
			{ID: "target", Label: "Target 0.15", Axis: researchv1.MarkerAxisY, Value: 0.15, IsPrimary: true},
		},
	}
	if err := wb.Chart.SetSpec(chartSpec, chart.LayoutOptions{Width: 560, Height: 260}); err != nil {
		t.Fatalf("Chart.SetSpec: %v", err)
	}
	layout, err := wb.Chart.Layout()
	if err != nil || layout.Mode != researchv1.RenderModeNative || layout.NonFiniteCount != 1 {
		t.Fatalf("unexpected native chart layout: mode=%s nonfinite=%d err=%v",
			layout.Mode, layout.NonFiniteCount, err)
	}
	if len(layout.Lines) != 1 || len(layout.Lines[0].Segments) != 2 {
		t.Fatalf("expected 2 disjoint line segments around NaN gap, got %+v", layout.Lines)
	}
	badWebSpec := chartSpec
	badWebSpec.Series = nil
	badWebSpec.ArtifactFallback = &researchv1.ArtifactFallback{
		ArtifactID: "bad-html",
		Format:     "html",
		Path:       "plots/interactive.html",
		SHA256:     reportSHA,
		WidthPx:    400,
		HeightPx:   300,
		ByteSize:   1024,
	}
	if err := badWebSpec.Validate(); !errors.Is(err, researchv1.ErrForbiddenWebViewContent) {
		t.Fatalf("expected ErrForbiddenWebViewContent for html fallback, got %v", err)
	}

	// Provenance graph: immutable criteria + child-hypothesis branching + obs/interp split.
	if err := wb.Provenance.AddQuestion(domain.ProvenanceQuestion{
		ID:        "q-1",
		Title:     "Cosine Warmup Effect",
		Statement: "Does cosine warmup reduce validation loss on ds-bench-v1?",
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("AddQuestion: %v", err)
	}
	origCriteria := []domain.AcceptanceCriterion{
		{ID: "crit-1", MetricKey: "val_loss", Comparator: domain.CompareLTE, TargetValue: 0.15},
	}
	if err := wb.Provenance.AddHypothesis(domain.ProvenanceHypothesis{
		ID:                 "h-1",
		QuestionID:         "q-1",
		Statement:          "Cosine warmup achieves val_loss <= 0.15 within 500 steps.",
		AcceptanceCriteria: origCriteria,
		CreatedAt:          now,
	}); err != nil {
		t.Fatalf("AddHypothesis: %v", err)
	}
	// Mutating original acceptance criteria MUST fail!
	if err := wb.Provenance.AttemptMutateAcceptanceCriteria("h-1", []domain.AcceptanceCriterion{
		{ID: "crit-1", MetricKey: "val_loss", Comparator: domain.CompareLTE, TargetValue: 0.30},
	}); !errors.Is(err, domain.ErrAcceptanceCriteriaImmutable) {
		t.Fatalf("expected ErrAcceptanceCriteriaImmutable, got %v", err)
	}
	if err := wb.Provenance.AddExperimentSpec(domain.ProvenanceExperimentSpec{
		ID:                "spec-001",
		HypothesisID:      "h-1",
		Title:             "Cosine Warmup 500 steps",
		DatasetManifestID: manifest.DatasetID,
		DatasetSHA256:     manifest.ManifestSHA256,
		CodeRevision:      expRef,
		CreatedAt:         now,
	}); err != nil {
		t.Fatalf("AddExperimentSpec: %v", err)
	}
	if err := wb.Provenance.AddRun(domain.ProvenanceRun{
		ID:               "run-001",
		ExperimentSpecID: "spec-001",
		HypothesisID:     "h-1",
		Outcome:          domain.RunOutcomeSucceeded,
		StartedAt:        now,
		FinishedAt:       fin,
		Metrics: []domain.MetricRecord{
			{ID: "m-300", RunID: "run-001", Name: "val_loss", Value: f64Ptr(0.12), Step: i64Ptr(300), RecordedAt: fin},
		},
		Artifacts: []domain.ArtifactRecord{
			{ID: "art-summary-001", RunID: "run-001", Kind: "summary", Path: "runs/run-001/summary.json",
				SHA256: reportSHA, SizeBytes: 14, CreatedAt: fin},
		},
	}); err != nil {
		t.Fatalf("AddRun: %v", err)
	}
	// Permanent preservation of runs must refuse deletion.
	if err := wb.Provenance.AttemptDeleteRun("run-001"); !errors.Is(
		err, domain.ErrRunPreservedPermanently,
	) {
		t.Fatalf("expected ErrRunPreservedPermanently, got %v", err)
	}
	if err := wb.Provenance.AddConclusion(domain.ProvenanceConclusion{
		ID:           "conc-001",
		QuestionID:   "q-1",
		HypothesisID: "h-1",
		RunIDs:       []string{"run-001"},
		Verdict:      domain.VerdictSupported,
		Observations: []domain.ExperimentalObservation{
			{
				ID:         "obs-1",
				RunID:      "run-001",
				SourceKind: domain.ObservationSourceMetric,
				MetricIDs:  []string{"m-300"},
				Fact:       "val_loss reached 0.12 at step 300 on ds-bench-v1.",
				ObservedAt: fin,
			},
		},
		Interpretations: []domain.ModelInterpretation{
			{
				ID:             "interp-1",
				Author:         domain.AuthorAgent,
				ModelID:        "neowarp-analyst",
				ObservationIDs: []string{"obs-1"},
				Claim:          "Early stopping around step 300 prevents late-epoch overfitting.",
				Reasoning:      "Observation obs-1 shows minimum val_loss before step 500 rebound.",
				Confidence:     0.88,
				CreatedAt:      fin,
			},
		},
		CreatedAt: fin,
	}); err != nil {
		t.Fatalf("AddConclusion: %v", err)
	}

	// Branch child hypothesis from discovery while leaving h-1 criteria untouched.
	childHyp, err := wb.Provenance.OpenChildHypothesisFromDiscovery(
		"h-1",
		"h-1-child",
		"Adding weight decay 0.05 eliminates post-step-300 rebound.",
		[]domain.AcceptanceCriterion{
			{ID: "crit-2", MetricKey: "val_loss", Comparator: domain.CompareLTE, TargetValue: 0.11},
		},
		"run-001",
		"Step 500 rebound observed in run-001 motivated weight decay follow-up.",
		fin.Add(time.Minute),
	)
	if err != nil || childHyp.ParentHypothesisID != "h-1" {
		t.Fatalf("OpenChildHypothesisFromDiscovery failed: child=%+v err=%v", childHyp, err)
	}
	selConc, err := wb.Provenance.Select(domain.NodeRef{Kind: domain.NodeConclusion, ID: "conc-001"})
	if err != nil {
		t.Fatalf("Provenance.Select(conclusion): %v", err)
	}
	if len(selConc.ObservationPanel.Observations) != 1 ||
		len(selConc.InterpretPanel.Interpretations) != 1 ||
		selConc.Trace == nil {
		t.Fatalf("expected separated observation/interpretation panels and trace, got %+v", selConc)
	}

	if _, err := wb.KPIs.SetCounters(researchv1.ResearchKPICounters{
		ReproducedBaselines:    1,
		AttemptedBaselines:     1,
		FullyReproducedRuns:    1,
		AuditedRuns:            1,
		ValidConclusions:       1,
		BudgetUnitsSpent:       1.5,
		BudgetUnitLabel:        "USD",
		RecoveredFaults:        2,
		TotalFaults:            2,
		HumanInterventionCount: 0,
	}, fin); err != nil {
		t.Fatalf("KPIs.SetCounters: %v", err)
	}

	// 6. gc.Collector bounded best + last retention with immutable FileAuditLog.
	artifactRoot := filepath.Join(rootDir, "artifacts", "run-001")
	ckptDir := filepath.Join(artifactRoot, "checkpoints")
	if err := os.MkdirAll(ckptDir, 0o755); err != nil {
		t.Fatalf("mkdir checkpoints: %v", err)
	}
	metaFile := filepath.Join(artifactRoot, "run_meta.json")
	if err := os.WriteFile(metaFile, []byte(`{"run_id":"run-001","status":"succeeded"}`), 0o644); err != nil {
		t.Fatalf("write run_meta: %v", err)
	}

	stepLosses := []struct {
		step int64
		loss float64
	}{
		{100, 0.42},
		{200, 0.25},
		{300, 0.12}, // best (lowest val_loss)
		{400, 0.18},
		{500, 0.20}, // last (highest step)
	}
	ckpts := make([]researchv1.CheckpointRecord, 0, len(stepLosses))
	for _, sl := range stepLosses {
		id := fmt.Sprintf("ckpt-%d", sl.step)
		rel := fmt.Sprintf("checkpoints/%s.bin", id)
		full := filepath.Join(artifactRoot, filepath.FromSlash(rel))
		data := []byte(fmt.Sprintf("weights-step-%d-loss-%.2f", sl.step, sl.loss))
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", id, err)
		}
		ckpts = append(ckpts, researchv1.CheckpointRecord{
			CheckpointID: id,
			RunID:        "run-001",
			Step:         sl.step,
			Path:         rel,
			SHA256:       sha256Hex(data),
			SizeBytes:    int64(len(data)),
			MetricValue:  f64Ptr(sl.loss),
			CreatedAt:    now.Add(time.Duration(sl.step) * time.Second),
		})
	}

	auditLog, err := gc.OpenFileAuditLog(filepath.Join(rootDir, "gc-audit.jsonl"))
	if err != nil {
		t.Fatalf("OpenFileAuditLog: %v", err)
	}
	collector := gc.NewCollector(gc.WithAuditSink(auditLog), gc.WithClock(clk.Now))
	sweepRes, err := collector.Sweep(ctx, gc.SweepRequest{
		RunID:        "run-001",
		ArtifactRoot: artifactRoot,
		RunStatus:    domain.RunSucceeded,
		Policy:       researchv1.DefaultCheckpointGCPolicy("val_loss", false),
		Checkpoints:  ckpts,
		DryRun:       false,
		Reason:       "chaos7 bounded best+last retention",
	})
	if err != nil {
		t.Fatalf("gc.Collector.Sweep: %v", err)
	}
	if strings.Join(sweepRes.KeptIDs, ",") != "ckpt-300,ckpt-500" {
		t.Fatalf("expected kept=[ckpt-300,ckpt-500], got %v", sweepRes.KeptIDs)
	}
	if strings.Join(sweepRes.EvictedIDs, ",") != "ckpt-100,ckpt-200,ckpt-400" {
		t.Fatalf("expected evicted=[ckpt-100,ckpt-200,ckpt-400], got %v", sweepRes.EvictedIDs)
	}
	if _, err := os.Stat(metaFile); err != nil {
		t.Fatalf("run metadata must be preserved by GC: %v", err)
	}
	if err := gc.RefusePurgeRunMetadata(domain.ResearchRun{
		RunID: "run-failed-1", Status: domain.RunFailed,
	}); !errors.Is(err, gc.ErrRunMetadataPreserved) {
		t.Fatalf("expected ErrRunMetadataPreserved, got %v", err)
	}
	if err := auditLog.VerifyIntegrity(); err != nil {
		t.Fatalf("GC audit trail integrity failed: %v", err)
	}

	// 7. Deterministic teardown: 0 active triggers, 0 leases, 0 optional resources, 0 WebView imports.
	wb.Close()
	if !wb.Closed() || wb.Table.CachedWindowLen() != 0 || wb.Chart.CachedFallbackBytes() != 0 {
		t.Fatalf("workbench teardown incomplete: closed=%v rows=%d chartBytes=%d",
			wb.Closed(), wb.Table.CachedWindowLen(), wb.Chart.CachedFallbackBytes())
	}

	disp := triggers.NewDispatcher(triggers.WithClock(clk))
	if disp.DaemonCount() != 0 || disp.ActiveWorkers() != 0 {
		t.Fatalf("default trigger dispatcher must have 0 daemons/workers, got %d/%d",
			disp.DaemonCount(), disp.ActiveWorkers())
	}
	if err := disp.Stop(ctx); err != nil {
		t.Fatalf("disp.Stop: %v", err)
	}

	extHost, err := extensions.NewHost(extensions.HostOptions{WorkspaceID: "ws-research"})
	if err != nil {
		t.Fatalf("extensions.NewHost: %v", err)
	}
	if extHost.SpawnCount() != 0 || extHost.LiveProcessCount() != 0 {
		t.Fatalf("idle extensions host must spawn 0 Node processes, got spawn=%d live=%d",
			extHost.SpawnCount(), extHost.LiveProcessCount())
	}
	if err := extHost.Close(ctx); err != nil || extHost.LiveProcessCount() != 0 {
		t.Fatalf("extensions host close failed: live=%d err=%v", extHost.LiveProcessCount(), err)
	}

	for _, resID := range []string{winResID, degSlotWin} {
		leases, err := brk.ListByResource(ctx, resID)
		if err != nil {
			t.Fatalf("ListByResource %s: %v", resID, err)
		}
		for _, l := range leases {
			if l.State.BlocksNewAcquires() {
				t.Fatalf("leaked blocking GPU lease after teardown: %+v", l)
			}
		}
	}
	activeSQLiteLeases, err := sqlStore.ListLeases(ctx, store.LeaseFilter{State: store.LeaseActive})
	if err != nil || len(activeSQLiteLeases) != 0 {
		t.Fatalf("expected 0 active SQLite leases after teardown, got %d (err=%v)",
			len(activeSQLiteLeases), err)
	}

	// Verify zero WebView/WebKit imports across tests/chaos and internal/desktop/research.
	assertNoWebViewImportsInDir(t, ".")
	assertNoWebViewImportsInDir(t, filepath.Join("..", "..", "internal", "desktop", "research"))
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func assertNoWebViewImportsInDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") {
			continue
		}
		full := filepath.Join(dir, ent.Name())
		file, err := parser.ParseFile(fset, full, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports %s: %v", full, err)
		}
		for _, imp := range file.Imports {
			p := strings.ToLower(imp.Path.Value)
			if strings.Contains(p, "webview") || strings.Contains(p, "webkit") {
				t.Fatalf("forbidden WebView/WebKit import %s in %s", imp.Path.Value, full)
			}
		}
		// Ensure no WebView symbol references in production research package files.
		if !strings.HasSuffix(ent.Name(), "_test.go") {
			fullAST, err := parser.ParseFile(fset, full, nil, 0)
			if err != nil {
				t.Fatalf("parse AST %s: %v", full, err)
			}
			ast.Inspect(fullAST, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if sel.Sel.Name == "WebView" || sel.Sel.Name == "NewWebView" {
						t.Fatalf("forbidden WebView symbol .%s in %s", sel.Sel.Name, full)
					}
				}
				return true
			})
		}
	}
}

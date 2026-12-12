package researchv1

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

const testSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func ptrFloat(v float64) *float64 { return &v }
func ptrBool(v bool) *bool        { return &v }
func ptrInt64(v int64) *int64     { return &v }

func TestChartSpecNativeAndArtifactFallback(t *testing.T) {
	native := ChartSpec{
		Version:       Version1,
		SchemaVersion: SchemaVersion,
		ID:            "chart-loss-01",
		Title:         "Validation Loss vs Step",
		XAxis:         AxisSpec{Label: "Step", Unit: "steps", Scale: AxisLinear, FormatHint: NumberFormatTabular},
		YAxis:         AxisSpec{Label: "Loss", Unit: "nats", Scale: AxisLog, Min: ptrFloat(0.01), Max: ptrFloat(10), FormatHint: NumberFormatTabular},
		Series: []ChartSeries{
			{
				ID:    "run-a",
				Label: "Baseline",
				Kind:  SeriesLine,
				Unit:  "nats",
				RunID: "run-001",
				Points: []ChartPoint{
					{X: 100, Y: ptrFloat(1.42), Step: ptrInt64(100)},
					{X: 200, NonFinite: true, Step: ptrInt64(200), Label: "NaN divergence"},
				},
			},
			{
				ID:     "run-b",
				Label:  "Ablation Bar",
				Kind:   SeriesBar,
				Points: []ChartPoint{{X: 1, Y: ptrFloat(0.91)}},
			},
			{
				ID:     "run-c",
				Label:  "Scatter",
				Kind:   SeriesScatter,
				Points: []ChartPoint{{X: 2.5, Y: ptrFloat(0.88)}},
			},
		},
		BaselineMarkers: []BaselineMarker{
			{ID: "base-1", Label: "Paper SOTA", Axis: MarkerAxisY, Value: 0.95, Unit: "nats", RunID: "run-001", IsPrimary: true},
		},
	}
	if err := native.Validate(); err != nil {
		t.Fatalf("valid native chart failed: %v", err)
	}
	if got := native.EffectiveMode(); got != RenderModeNative {
		t.Fatalf("EffectiveMode = %q, want %q", got, RenderModeNative)
	}

	raw, err := json.Marshal(native)
	if err != nil {
		t.Fatalf("marshal native chart: %v", err)
	}
	var decoded ChartSpec
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal native chart: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("round-tripped native chart invalid: %v", err)
	}

	for _, fmtKind := range []ArtifactImageFormat{ArtifactFormatPNG, ArtifactFormatSVG} {
		fb := ChartSpec{
			Version:       Version1,
			SchemaVersion: SchemaVersion,
			ID:            "chart-heatmap-" + string(fmtKind),
			Title:         "Attention Heatmap",
			ArtifactFallback: &ArtifactFallback{
				ArtifactID: "art-1",
				Format:     fmtKind,
				Path:       "artifacts/heatmap." + string(fmtKind),
				SHA256:     testSHA256,
				WidthPx:    1280,
				HeightPx:   720,
				ByteSize:   48210,
				Reason:     "2D dense matrix heatmap",
			},
		}
		if err := fb.Validate(); err != nil {
			t.Fatalf("valid %s fallback failed: %v", fmtKind, err)
		}
		if got := fb.EffectiveMode(); got != RenderModeArtifactFallback {
			t.Fatalf("EffectiveMode(%s) = %q, want %q", fmtKind, got, RenderModeArtifactFallback)
		}
	}
}

func TestChartSpecRejectsWebViewHTMLAndInvalidData(t *testing.T) {
	badHTML := ChartSpec{
		Version:       Version1,
		SchemaVersion: SchemaVersion,
		ID:            "bad-wv",
		Title:         "Interactive Plotly",
		ArtifactFallback: &ArtifactFallback{
			ArtifactID: "art-html",
			Format:     ArtifactImageFormat("html"),
			Path:       "artifacts/plot.html",
			SHA256:     testSHA256,
			WidthPx:    800,
			HeightPx:   600,
			ByteSize:   1024,
		},
	}
	if err := badHTML.Validate(); !errors.Is(err, ErrForbiddenWebViewContent) {
		t.Fatalf("expected ErrForbiddenWebViewContent for html fallback, got %v", err)
	}

	badPath := ChartSpec{
		Version:       Version1,
		SchemaVersion: SchemaVersion,
		ID:            "bad-traversal",
		Title:         "Traversal",
		ArtifactFallback: &ArtifactFallback{
			ArtifactID: "art-png",
			Format:     ArtifactFormatPNG,
			Path:       "../secret.png",
			SHA256:     testSHA256,
			WidthPx:    800,
			HeightPx:   600,
			ByteSize:   1024,
		},
	}
	if err := badPath.Validate(); !errors.Is(err, ErrInvalidChartSpec) {
		t.Fatalf("expected ErrInvalidChartSpec for traversal path, got %v", err)
	}

	nanPoint := ChartSpec{
		Version:       Version1,
		SchemaVersion: SchemaVersion,
		ID:            "bad-nan",
		Title:         "Raw NaN",
		XAxis:         AxisSpec{Label: "Step", Scale: AxisLinear},
		YAxis:         AxisSpec{Label: "Loss", Scale: AxisLinear},
		Series: []ChartSeries{{
			ID:     "s1",
			Label:  "S1",
			Kind:   SeriesLine,
			Points: []ChartPoint{{X: 1, Y: ptrFloat(math.NaN())}},
		}},
	}
	if err := nanPoint.Validate(); !errors.Is(err, ErrInvalidChartSpec) {
		t.Fatalf("expected ErrInvalidChartSpec for raw NaN, got %v", err)
	}

	badLog := AxisSpec{Label: "Loss", Scale: AxisLog, Min: ptrFloat(0)}
	if err := badLog.Validate(); !errors.Is(err, ErrInvalidChartSpec) {
		t.Fatalf("expected ErrInvalidChartSpec for log min <= 0, got %v", err)
	}
}

func TestComparisonTableVirtualized10KRowsAndFlags(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	baselineAcc := 0.80

	// Validate a virtualized slice at offset 9900 out of 10,000 total rows.
	rows := make([]ComparisonRow, 0, DefaultTableWindowLimit)
	for i := 0; i < DefaultTableWindowLimit; i++ {
		idx := 9900 + i
		status := RunStatusSucceeded
		flags := RowFlags{}
		val := 0.80 + float64(i%10)*0.005
		switch i {
		case 1:
			status = RunStatusFailed
			flags.Failed = true
		case 2:
			status = RunStatusNegative
			flags.NegativeResult = true
			val = 0.72
		case 3:
			val = math.NaN()
			flags.HasNaN = true
		case 4:
			flags.DataLeakSuspected = true
			flags.Notes = []string{"val split overlaps train hash"}
		case 5:
			status = RunStatusInterrupted
			flags.Interrupted = true
		}
		cell := NewMetricCell(val, "%", &baselineAcc, true)
		rows = append(rows, ComparisonRow{
			RowIndex:         idx,
			RunID:            fmt.Sprintf("run-%05d", idx),
			ExperimentSpecID: "spec-1",
			HypothesisID:     "hyp-1",
			Label:            fmt.Sprintf("Run %d", idx),
			Status:           status,
			Cells:            map[string]MetricCell{"val_acc": cell},
			Flags:            flags,
			CreatedAt:        now,
		})
	}

	win := ComparisonTableWindow{
		Version:       Version1,
		SchemaVersion: SchemaVersion,
		TableID:       "tbl-main",
		BaselineRunID: "run-00000",
		TotalRows:     TargetVirtualizedRowCapacity,
		Offset:        9900,
		Limit:         DefaultTableWindowLimit,
		SortBy:        "val_acc",
		SortDesc:      true,
		Columns: []ComparisonColumn{
			{Key: "run_label", Label: "Run", Kind: ColumnText, Pinned: true},
			{Key: "val_acc", Label: "Val Acc", Kind: ColumnMetric, Unit: "%", FormatHint: NumberFormatTabular, HigherIsBetter: ptrBool(true), Sortable: true},
			{Key: "delta_acc", Label: "Delta", Kind: ColumnDelta, Unit: "%", FormatHint: NumberFormatTabular},
		},
		Rows: rows,
	}
	if err := win.Validate(); err != nil {
		t.Fatalf("valid 10k-row virtualized window failed: %v", err)
	}

	// Verify baseline delta sign and tnum hint on negative result row (index 2).
	negCell := win.Rows[2].Cells["val_acc"]
	if negCell.FormatHint != NumberFormatTabular {
		t.Fatalf("cell format hint = %q, want %q", negCell.FormatHint, NumberFormatTabular)
	}
	if negCell.BaselineDelta == nil || math.Abs(*negCell.BaselineDelta-(-0.08)) > 1e-9 {
		t.Fatalf("unexpected baseline delta: %v", negCell.BaselineDelta)
	}
	if negCell.Improved == nil || *negCell.Improved {
		t.Fatalf("expected Improved=false for regressed metric")
	}

	// Reject numeric column missing "tnum".
	badCol := ComparisonColumn{Key: "loss", Label: "Loss", Kind: ColumnMetric}
	if err := badCol.Validate(); !errors.Is(err, ErrInvalidComparisonTable) {
		t.Fatalf("expected ErrInvalidComparisonTable for missing tnum, got %v", err)
	}

	// Reject row with NaN cell when HasNaN flag is false.
	badRow := win.Rows[3]
	badRow.Flags.HasNaN = false
	if err := badRow.Validate(); !errors.Is(err, ErrInvalidComparisonTable) {
		t.Fatalf("expected ErrInvalidComparisonTable for unmarked NaN, got %v", err)
	}

	// Reject window exceeding MaxTableWindowLimit.
	badWin := win
	badWin.Limit = MaxTableWindowLimit + 1
	if err := badWin.Validate(); !errors.Is(err, ErrInvalidComparisonTable) {
		t.Fatalf("expected ErrInvalidComparisonTable for oversized window limit, got %v", err)
	}
}

func TestResearchKPIsComputationAndValidation(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	report, err := ComputeResearchKPIs(ResearchKPICounters{
		ReproducedBaselines:    4,
		AttemptedBaselines:     5,
		FullyReproducedRuns:    9,
		AuditedRuns:            10,
		ValidConclusions:       6,
		BudgetUnitsSpent:       12.0,
		BudgetUnitLabel:        "USD",
		RecoveredFaults:        7,
		TotalFaults:            8,
		HumanInterventionCount: 2,
	}, now)
	if err != nil {
		t.Fatalf("ComputeResearchKPIs failed: %v", err)
	}
	if report.BaselineReproductionRate != 0.8 {
		t.Fatalf("BaselineReproductionRate = %v, want 0.8", report.BaselineReproductionRate)
	}
	if report.FullReproducibilityRatio != 0.9 {
		t.Fatalf("FullReproducibilityRatio = %v, want 0.9", report.FullReproducibilityRatio)
	}
	if report.ValidConclusionsPerBudgetUnit != 0.5 {
		t.Fatalf("ValidConclusionsPerBudgetUnit = %v, want 0.5", report.ValidConclusionsPerBudgetUnit)
	}
	if report.FaultRecoveryRatio != 0.875 {
		t.Fatalf("FaultRecoveryRatio = %v, want 0.875", report.FaultRecoveryRatio)
	}
	if report.HumanInterventionCount != 2 {
		t.Fatalf("HumanInterventionCount = %d, want 2", report.HumanInterventionCount)
	}

	// Zero denominators must produce 0.0 cleanly (no NaN/Inf).
	zeroReport, err := ComputeResearchKPIs(ResearchKPICounters{BudgetUnitLabel: "gpu-hour"}, now)
	if err != nil {
		t.Fatalf("zero denominator KPI failed: %v", err)
	}
	if zeroReport.BaselineReproductionRate != 0 || zeroReport.ValidConclusionsPerBudgetUnit != 0 {
		t.Fatalf("unexpected non-zero KPI on zero denominator: %+v", zeroReport)
	}

	// Numerator > denominator must fail.
	if _, err := ComputeResearchKPIs(ResearchKPICounters{
		ReproducedBaselines: 3,
		AttemptedBaselines:  2,
		BudgetUnitLabel:     "USD",
	}, now); !errors.Is(err, ErrInvalidResearchKPI) {
		t.Fatalf("expected ErrInvalidResearchKPI for ratio > 1, got %v", err)
	}
}

func TestDatasetManifestReadOnlyZeroCopyAndChecksum(t *testing.T) {
	entries := []DatasetFileChecksum{
		{RelPath: "val/shard-000.parquet", SizeBytes: 2048, SHA256: testSHA256},
		{RelPath: "train/shard-000.parquet", SizeBytes: 4096, SHA256: strings.Repeat("a", 64)},
	}
	// Deterministic regardless of slice order.
	sumA := ComputeManifestSHA256(entries)
	sumB := ComputeManifestSHA256([]DatasetFileChecksum{entries[1], entries[0]})
	if sumA != sumB {
		t.Fatalf("manifest checksum not order-independent: %s != %s", sumA, sumB)
	}

	manifest := DatasetManifest{
		Version:         Version1,
		SchemaVersion:   SchemaVersion,
		DatasetID:       "ds-imagenet-mini",
		Name:            "ImageNet Mini",
		RootPath:        "/mnt/datasets/imagenet-mini",
		AccessMode:      DatasetAccessModeReadOnly,
		Materialization: DatasetMaterializationZeroCopy,
		ManifestSHA256:  sumA,
		FileCount:       2,
		TotalBytes:      6144,
		Entries:         entries,
		VerifiedAt:      time.Now().UTC(),
	}
	if err := manifest.Validate(); err != nil {
		t.Fatalf("valid dataset manifest failed: %v", err)
	}

	badWrite := manifest
	badWrite.AccessMode = "read_write"
	if err := badWrite.Validate(); !errors.Is(err, ErrInvalidDatasetManifest) {
		t.Fatalf("expected ErrInvalidDatasetManifest for read_write, got %v", err)
	}

	badCopy := manifest
	badCopy.Materialization = "workspace_copy"
	if err := badCopy.Validate(); !errors.Is(err, ErrInvalidDatasetManifest) {
		t.Fatalf("expected ErrInvalidDatasetManifest for workspace_copy, got %v", err)
	}

	badTraversal := manifest
	badTraversal.RootPath = "/datasets/../etc"
	if err := badTraversal.Validate(); !errors.Is(err, ErrInvalidDatasetManifest) {
		t.Fatalf("expected ErrInvalidDatasetManifest for traversal root, got %v", err)
	}

	badChecksum := manifest
	badChecksum.ManifestSHA256 = strings.Repeat("f", 64)
	if err := badChecksum.Validate(); !errors.Is(err, ErrInvalidDatasetManifest) {
		t.Fatalf("expected ErrInvalidDatasetManifest for mismatched manifest_sha256, got %v", err)
	}
}

func TestCheckpointGCDefaultBestAndLastAndAuditEvent(t *testing.T) {
	policy := DefaultCheckpointGCPolicy("val_loss", false)
	if policy.Mode != RetentionBestAndLast || policy.KeepBest != 1 || policy.KeepLast != 1 || !policy.ProtectPinned {
		t.Fatalf("unexpected default GC policy: %+v", policy)
	}
	if err := policy.Validate(); err != nil {
		t.Fatalf("default policy invalid: %v", err)
	}

	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	records := []CheckpointRecord{
		{
			CheckpointID: "ckpt-100", RunID: "run-1", Step: 100, Path: "ckpts/100.pt",
			SHA256: testSHA256, SizeBytes: 100, MetricValue: ptrFloat(1.5), CreatedAt: t0,
		},
		{
			CheckpointID: "ckpt-200", RunID: "run-1", Step: 200, Path: "ckpts/200.pt",
			SHA256: testSHA256, SizeBytes: 100, MetricValue: ptrFloat(0.7), CreatedAt: t0.Add(time.Minute),
		},
		{
			CheckpointID: "ckpt-300", RunID: "run-1", Step: 300, Path: "ckpts/300.pt",
			SHA256: testSHA256, SizeBytes: 100, MetricValue: ptrFloat(0.9), Pinned: true, CreatedAt: t0.Add(2 * time.Minute),
		},
		{
			CheckpointID: "ckpt-400", RunID: "run-1", Step: 400, Path: "ckpts/400.pt",
			SHA256: testSHA256, SizeBytes: 100, MetricValue: ptrFloat(1.1), CreatedAt: t0.Add(3 * time.Minute),
		},
		{
			CheckpointID: "ckpt-500", RunID: "run-1", Step: 500, Path: "ckpts/500.pt",
			SHA256: testSHA256, SizeBytes: 100, MetricValue: ptrFloat(0.85), CreatedAt: t0.Add(4 * time.Minute),
		},
	}

	plan, err := PlanCheckpointGC(policy, records)
	if err != nil {
		t.Fatalf("PlanCheckpointGC failed: %v", err)
	}
	// Expect kept: ckpt-200 (best val_loss=0.7), ckpt-300 (pinned), ckpt-500 (last step=500).
	// Expect pruned: ckpt-100, ckpt-400.
	wantKeep := []string{"ckpt-200", "ckpt-300", "ckpt-500"}
	wantPrune := []string{"ckpt-100", "ckpt-400"}
	if strings.Join(plan.KeepIDs, ",") != strings.Join(wantKeep, ",") {
		t.Fatalf("KeepIDs = %v, want %v", plan.KeepIDs, wantKeep)
	}
	if strings.Join(plan.PruneIDs, ",") != strings.Join(wantPrune, ",") {
		t.Fatalf("PruneIDs = %v, want %v", plan.PruneIDs, wantPrune)
	}
	if plan.RetainedBytes != 300 || plan.ReclaimedBytes != 200 {
		t.Fatalf("bytes retained=%d reclaimed=%d, want 300/200", plan.RetainedBytes, plan.ReclaimedBytes)
	}

	audit := CheckpointGCAuditEvent{
		Version:             Version1,
		SchemaVersion:       SchemaVersion,
		EventID:             "gc-evt-1",
		RunID:               "run-1",
		PolicyMode:          policy.Mode,
		KeptCheckpointIDs:   plan.KeepIDs,
		PrunedCheckpointIDs: plan.PruneIDs,
		RetainedBytes:       plan.RetainedBytes,
		ReclaimedBytes:      plan.ReclaimedBytes,
		Reason:              "bounded best_and_last sweep",
		OccurredAt:          t0.Add(5 * time.Minute),
	}
	if err := audit.Validate(); err != nil {
		t.Fatalf("valid audit event failed: %v", err)
	}

	badAudit := audit
	badAudit.PrunedCheckpointIDs = []string{"ckpt-200"}
	if err := badAudit.Validate(); !errors.Is(err, ErrInvalidCheckpointGC) {
		t.Fatalf("expected ErrInvalidCheckpointGC for overlapping kept/pruned, got %v", err)
	}
}

func TestSciAdaptersValidationAndBoundaries(t *testing.T) {
	// 1. Native notebook kernel isolation & no HTML/JS widgets.
	kernel := KernelIsolationSpec{
		KernelID:             "kern-py-1",
		Language:             "python",
		EnvironmentRef:       "conda:ml-env",
		IsolatedProcess:      true,
		AllowArbitraryHTMLJS: false,
		MaxMemoryMB:          4096,
		ExecutionTimeout:     5 * time.Minute,
	}
	if err := kernel.Validate(); err != nil {
		t.Fatalf("valid kernel spec failed: %v", err)
	}
	badWidgetKernel := kernel
	badWidgetKernel.AllowArbitraryHTMLJS = true
	if err := badWidgetKernel.Validate(); !errors.Is(err, ErrUnsupportedWidget) {
		t.Fatalf("expected ErrUnsupportedWidget for AllowArbitraryHTMLJS=true, got %v", err)
	}

	cell := NotebookCell{
		CellID: "cell-1",
		Kind:   CellCode,
		Source: "print(1+1)",
		Outputs: []CellOutput{
			{Kind: OutputTextPlain, MIMEType: "text/plain", Text: "2"},
		},
	}
	if err := cell.Validate(); err != nil {
		t.Fatalf("valid cell failed: %v", err)
	}
	badHTMLCell := NotebookCell{
		CellID:  "cell-2",
		Kind:    CellCode,
		Source:  "display(HTML('<script>alert(1)</script>'))",
		Outputs: []CellOutput{{Kind: OutputTextPlain, MIMEType: "text/html", Text: "<b>x</b>"}},
	}
	if err := badHTMLCell.Validate(); !errors.Is(err, ErrUnsupportedWidget) {
		t.Fatalf("expected ErrUnsupportedWidget for text/html output, got %v", err)
	}

	handoff := ExternalJupyterHandoff{
		NotebookPath:              "notebooks/interactive_3d.ipynb",
		KernelSpecName:            "python3",
		Reason:                    "contains ipywidgets HTML/JS view",
		RequireExplicitUserAction: true,
	}
	if err := handoff.Validate(); err != nil {
		t.Fatalf("valid jupyter handoff failed: %v", err)
	}
	badHandoff := handoff
	badHandoff.RequireExplicitUserAction = false
	if err := badHandoff.Validate(); !errors.Is(err, ErrInvalidAdapterSpec) {
		t.Fatalf("expected ErrInvalidAdapterSpec for silent jupyter launch, got %v", err)
	}

	// 2. MLflow / DVC sync adapter.
	mlflowSync := ExperimentSyncSpec{
		Version:              Version1,
		SchemaVersion:        SchemaVersion,
		Provider:             SyncProviderMLflow,
		Direction:            SyncPush,
		EndpointURI:          "https://mlflow.internal.example/api",
		ExperimentName:       "exp-alpha",
		ReadOnlyDatasetGuard: true,
	}
	if err := mlflowSync.Validate(); err != nil {
		t.Fatalf("valid mlflow sync failed: %v", err)
	}
	dvcSync := mlflowSync
	dvcSync.Provider = SyncProviderDVC
	dvcSync.EndpointURI = "s3://research-bucket/dvc-cache"
	if err := dvcSync.Validate(); err != nil {
		t.Fatalf("valid dvc sync failed: %v", err)
	}
	badCreds := mlflowSync
	badCreds.EndpointURI = "https://user:secret@mlflow.internal.example"
	if err := badCreds.Validate(); !errors.Is(err, ErrInvalidAdapterSpec) {
		t.Fatalf("expected ErrInvalidAdapterSpec for embedded credentials, got %v", err)
	}
	badHTTP := mlflowSync
	badHTTP.EndpointURI = "http://remote.example.com:5000"
	if err := badHTTP.Validate(); !errors.Is(err, ErrInvalidAdapterSpec) {
		t.Fatalf("expected ErrInvalidAdapterSpec for non-loopback http, got %v", err)
	}

	// 3. PDF on-demand & system reader handoff.
	pdfOnDemand := PDFReadRequest{
		Version:       Version1,
		SchemaVersion: SchemaVersion,
		Mode:          PDFModeOnDemandNative,
		Path:          "papers/attention.pdf",
		SHA256:        testSHA256,
		PageStart:     1,
		PageEnd:       5,
	}
	if err := pdfOnDemand.Validate(); err != nil {
		t.Fatalf("valid pdf on-demand failed: %v", err)
	}
	pdfHandoff := PDFReadRequest{
		Version:                   Version1,
		SchemaVersion:             SchemaVersion,
		Mode:                      PDFModeSystemReaderLaunch,
		Path:                      "papers/attention.pdf",
		RequireExplicitUserAction: true,
	}
	if err := pdfHandoff.Validate(); err != nil {
		t.Fatalf("valid pdf system handoff failed: %v", err)
	}
	badPDF := pdfHandoff
	badPDF.Path = "papers/not_pdf.html"
	if err := badPDF.Validate(); !errors.Is(err, ErrInvalidAdapterSpec) {
		t.Fatalf("expected ErrInvalidAdapterSpec for non-pdf path, got %v", err)
	}
}

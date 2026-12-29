package channelv1

import (
	"encoding/json"
	"testing"
)

func TestSurfaceSnapshotRoundTripAndContentHash(t *testing.T) {
	snap := SurfaceSnapshot{
		SurfaceID: "surf-1",
		Title:     "Training Run #42",
		Subtitle:  "GPU0 · step 1200",
		Status:    StatusRunning,
		Revision:  3,
		UpdatedAt: "2026-12-30T00:00:00Z",
		Blocks: []SurfaceBlock{
			{
				NodeID: "m1",
				Kind:   BlockMetricRow,
				Metrics: []MetricItem{
					{Label: "Loss", Value: "0.412", Delta: "-0.02", Tone: "ok"},
				},
			},
			{
				NodeID:   "p1",
				Kind:     BlockProgress,
				Progress: &ProgressBlock{Label: "Epoch 2/5", Percent: 40, Current: 1200, Total: 3000, ETA: "12m"},
			},
			{
				NodeID:   "md1",
				Kind:     BlockMarkdown,
				Markdown: &MarkdownBlock{Text: "**Healthy** throughput", Tone: "ok"},
			},
			{
				NodeID: "col1",
				Kind:   BlockCollapsible,
				Collapsible: &CollapsibleBlock{
					Title:    "Tail Logs",
					Expanded: false,
					Children: []SurfaceBlock{{NodeID: "log1", Kind: BlockMarkdown, Markdown: &MarkdownBlock{Text: "step 1200"}}},
				},
			},
			{
				NodeID: "tbl1",
				Kind:   BlockTable,
				Table: &TableBlock{
					Title:     "Eval",
					Columns:   []TableColumn{{Key: "split", Label: "Split"}},
					Rows:      [][]string{{"val"}},
					TotalRows: 1,
				},
			},
			{
				NodeID: "ch1",
				Kind:   BlockChart,
				Chart: &ChartBlock{
					ChartType: "line",
					Title:     "Loss",
					Series: []ChartSeries{
						{Name: "train", Points: []ChartPoint{{X: 1, Y: 0.9}, {X: 2, Y: 0.4, Alert: true}}},
					},
				},
			},
			{
				NodeID: "vis1",
				Kind:   BlockVisualFallback,
				Visual: &VisualFallbackBlock{Kind: "svg", Source: "<svg/>", SourceHash: "abc", TextSummary: "diagram"},
			},
			{
				NodeID: "frm1",
				Kind:   BlockForm,
				Form: &FormBlock{
					FormID:   "f1",
					ActionID: "set.lr",
					Fields:   []FormField{{Name: "lr", Label: "LR", Type: "number", DefaultValue: 0.001}},
				},
			},
			{
				NodeID: "act1",
				Kind:   BlockActions,
				Actions: &ActionsBlock{
					Buttons: []ActionButton{{ActionID: "stop", Label: "Stop", Style: "danger", RequiresConfirm: true}},
				},
			},
		},
	}

	h1, err := ComputeContentHash(snap)
	if err != nil || len(h1) != 64 {
		t.Fatalf("ComputeContentHash = (%q, %v)", h1, err)
	}
	snapLater := snap
	snapLater.Revision = 99
	snapLater.UpdatedAt = "2026-12-30T01:00:00Z"
	snapLater.ContentHash = h1
	h2, err := ComputeContentHash(snapLater)
	if err != nil {
		t.Fatalf("ComputeContentHash later: %v", err)
	}
	if h1 != h2 {
		t.Fatalf("content hash changed on volatile metadata: %s vs %s", h1, h2)
	}

	snapChanged := snap
	snapChanged.Status = StatusError
	h3, err := ComputeContentHash(snapChanged)
	if err != nil || h3 == h1 {
		t.Fatalf("expected different hash when status changes: %s vs %s (err=%v)", h3, h1, err)
	}

	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var decoded SurfaceSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if decoded.SurfaceID != snap.SurfaceID || len(decoded.Blocks) != len(snap.Blocks) {
		t.Fatalf("decoded snapshot mismatch: %+v", decoded)
	}
	for _, b := range decoded.Blocks {
		if !b.Kind.Valid() {
			t.Fatalf("unexpected invalid block kind %q", b.Kind)
		}
	}
}

func TestValidationHelpers(t *testing.T) {
	if !StatusRunning.Valid() || SurfaceStatus("unknown").Valid() {
		t.Fatal("SurfaceStatus.Valid check failed")
	}
	if !ConfigFieldSecret.Valid() || ConfigFieldType("blob").Valid() {
		t.Fatal("ConfigFieldType.Valid check failed")
	}
	if !StateConnected.Valid() || ConnectionState("booting").Valid() {
		t.Fatal("ConnectionState.Valid check failed")
	}
}

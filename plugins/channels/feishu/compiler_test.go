package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestCompileSurfaceCardJSON20InvariantsAndAllBlocks(t *testing.T) {
	snap := SurfaceSnapshot{
		SurfaceID:   "exp_train_01",
		Title:       "Llama-3 LoRA Training",
		Subtitle:    "RTX 4090 · step 1200",
		Status:      "running",
		Revision:    42,
		UpdatedAt:   "2026-12-30T00:10:00Z",
		ContentHash: "abc123",
		Blocks: []SurfaceBlock{
			{
				NodeID: "metrics-top",
				Kind:   "metric_row",
				Metrics: &MetricRowBlock{
					Items: []MetricItem{
						{Label: "Loss", Value: "0.421", Delta: "-0.015", Tone: "ok"},
						{Label: "GPU Util", Value: "98%", Delta: "+2%", Tone: "warn"},
					},
				},
			},
			{
				NodeID:   "prog-1",
				Kind:     "progress",
				Progress: &ProgressBlock{Label: "Epoch 2", Percent: 67.5, Current: "1200", Total: "1800", ETA: "14m"},
			},
			{
				NodeID: "chart-loss",
				Kind:   "chart",
				Chart: &ChartBlock{
					Title:     "Training Loss",
					ChartType: "line",
					XLabel:    "Step",
					YLabel:    "Loss",
					Series: []ChartSeries{
						{
							Name: "train",
							Points: []ChartPoint{
								{X: 0, Y: 2.5},
								{X: 100, Y: 1.2},
								{X: 200, Y: 0.42},
							},
						},
					},
				},
			},
			{
				NodeID: "tbl-eval",
				Kind:   "table",
				Table: &TableBlock{
					Columns: []TableColumn{{Key: "step", Label: "Step"}, {Key: "ppl", Label: "PPL"}},
					Rows:    []map[string]any{{"step": 1000, "ppl": 6.4}, {"step": 1200, "ppl": 5.9}},
				},
			},
			{
				NodeID: "vis-1",
				Kind:   "visual_fallback",
				Visual: &VisualFallbackBlock{
					Kind:        "diagram",
					Title:       "Pipeline DAG",
					Source:      "graph LR; A-->B;",
					SourceHash:  "hash_dag_1",
					TextSummary: "A feeds B",
				},
			},
			{
				NodeID: "form-lr",
				Kind:   "form",
				Form: &FormBlock{
					Title:       "Adjust Hyperparams",
					ActionID:    "hyperparam.apply",
					SubmitLabel: "Apply",
					Fields: []FormField{
						{Name: "lr", Label: "LR", Kind: "input", Default: "1e-4", Required: true},
						{
							Name:    "mode",
							Label:   "Mode",
							Kind:    "select",
							Default: "bf16",
							Options: []FormOption{{Label: "BF16", Value: "bf16"}, {Label: "FP16", Value: "fp16"}},
						},
						{Name: "deadline", Label: "Date", Kind: "date"},
						{Name: "save_ckpt", Label: "Save Checkpoint", Kind: "checkbox", Default: true},
					},
				},
			},
			{
				NodeID: "act-row",
				Kind:   "actions",
				Actions: &ActionsBlock{
					Items: []ActionButton{
						{ActionID: "refresh", Label: "Refresh", Style: "primary"},
						{ActionID: "stop", Label: "Stop Run", Style: "danger", RequiresConfirm: true},
					},
				},
			},
		},
	}

	compiled, err := CompileSurface(context.Background(), snap, CompileOptions{
		ImageResolver: func(_ context.Context, blk VisualFallbackBlock) (string, error) {
			if blk.SourceHash == "hash_dag_1" {
				return "img_v3_dag_key", nil
			}
			return "", nil
		},
	})
	if err != nil {
		t.Fatalf("CompileSurface error: %v", err)
	}

	if compiled.Card["schema"] != "2.0" {
		t.Fatalf("schema = %v, want 2.0", compiled.Card["schema"])
	}
	cfg, ok := compiled.Card["config"].(map[string]any)
	if !ok {
		t.Fatalf("missing config object")
	}
	if cfg["update_multi"] != true || cfg["width_mode"] != "fill" {
		t.Fatalf("unexpected config: %#v", cfg)
	}
	if _, hasStream := cfg["streaming_mode"]; hasStream {
		t.Fatalf("surface card must NEVER set streaming_mode: %#v", cfg)
	}
	if !strings.Contains(compiled.JSON, "img_v3_dag_key") {
		t.Fatalf("expected embedded img_key in card JSON")
	}
	if compiled.Report.JSONBytes > MaxCardJSONBytes {
		t.Fatalf("card bytes %d > %d", compiled.Report.JSONBytes, MaxCardJSONBytes)
	}
	if compiled.Report.ElementCount > MaxCardElements {
		t.Fatalf("elements %d > %d", compiled.Report.ElementCount, MaxCardElements)
	}

	offline, err := CompileSurface(context.Background(), snap, CompileOptions{})
	if err != nil {
		t.Fatalf("offline CompileSurface error: %v", err)
	}
	if strings.Contains(offline.JSON, `"tag":"img"`) {
		t.Fatalf("offline compile should fall back to markdown, not img")
	}
	if !strings.Contains(offline.JSON, "A feeds B") {
		t.Fatalf("offline compile missing text_summary fallback")
	}
}

func TestDownsampleLTTBPreservesEndpointsPeakValleyAndAlerts(t *testing.T) {
	points := make([]ChartPoint, 0, 502)
	for i := 0; i < 500; i++ {
		y := math.Sin(float64(i)/25.0) + 10.0
		pt := ChartPoint{X: i, Y: y}
		if i == 137 {
			pt.Y = 999.5
		}
		if i == 283 {
			pt.Y = -42.25
		}
		if i == 350 {
			pt.Y = 12.34
			pt.Alert = true
		}
		points = append(points, pt)
	}
	points = append(points, ChartPoint{X: 500, Y: math.NaN()}, ChartPoint{X: 501, Y: math.Inf(1)})

	sampled := DownsampleLTTB(points, 120)
	if len(sampled) > 120 {
		t.Fatalf("sampled len = %d, want <= 120", len(sampled))
	}
	if sampled[0].X != 0 || sampled[len(sampled)-1].X != 499 {
		t.Fatalf("endpoints not preserved: first=%v last=%v", sampled[0].X, sampled[len(sampled)-1].X)
	}

	var hasPeak, hasValley, hasAlert bool
	for i, pt := range sampled {
		if math.IsNaN(pt.Y) || math.IsInf(pt.Y, 0) {
			t.Fatalf("non-finite point leaked at index %d", i)
		}
		if i > 0 {
			prevX := sampled[i-1].X.(int)
			curX := pt.X.(int)
			if curX <= prevX {
				t.Fatalf("sampled x not strictly increasing: %d <= %d", curX, prevX)
			}
		}
		if pt.Y == 999.5 {
			hasPeak = true
		}
		if pt.Y == -42.25 {
			hasValley = true
		}
		if pt.Alert && pt.X == 350 {
			hasAlert = true
		}
	}
	if !hasPeak || !hasValley || !hasAlert {
		t.Fatalf("missing critical points: peak=%v valley=%v alert=%v", hasPeak, hasValley, hasAlert)
	}
}

func TestVChartAllTypesAndMobileSanitization(t *testing.T) {
	types := []string{
		"line", "area", "bar", "hbar", "pie", "scatter", "radar",
		"gauge", "linearProgress", "circularProgress", "funnel",
	}
	for _, ct := range types {
		el := BuildVChartElement(ChartBlock{
			Title:     "Chart " + ct,
			ChartType: ct,
			XLabel:    "X",
			YLabel:    "Y",
			Series: []ChartSeries{
				{Name: "s1", Points: []ChartPoint{{X: "A", Y: 10}, {X: "B", Y: 25}}},
			},
		}, "chart_"+ct, 120)
		spec, ok := el["chart_spec"].(map[string]any)
		if !ok || spec["type"] == "" {
			t.Fatalf("chart type %s failed to produce chart_spec", ct)
		}
		if ct == "hbar" {
			if spec["type"] != "bar" || spec["direction"] != "horizontal" {
				t.Fatalf("hbar spec mismatch: %#v", spec)
			}
		}
	}

	dirty := map[string]any{
		"type":       "wordCloud",
		"background": "<svg xmlns='http://www.w3.org/2000/svg'></svg>",
		"wordCloudConfig": map[string]any{
			"layoutMode": "grid",
		},
		"bar": map[string]any{
			"style": map[string]any{
				"texture":      "circle",
				"textureColor": "#fff",
				"fill": map[string]any{
					"gradient": "conical",
					"stops":    []any{},
				},
				"formatter": "function(v) { return v + '%'; }",
				"onClick":   "(x) => { return x; }",
				"color":     "#1677ff",
			},
		},
		"extensionMark": []any{
			map[string]any{"type": "rule", "repeat": true, "style": map[string]any{"stroke": "red"}},
			map[string]any{"type": "symbol", "style": map[string]any{"fill": "blue"}},
		},
	}

	sanitized := SanitizeVChartSpec(dirty)
	raw, err := json.Marshal(sanitized)
	if err != nil {
		t.Fatalf("marshal sanitized spec: %v", err)
	}
	jsonText := string(raw)
	forbiddenSubstrings := []string{
		"texture", "conical", "wordCloud", "layoutMode", "<svg", "function(", "=>", `"repeat":true`,
	}
	for _, bad := range forbiddenSubstrings {
		if strings.Contains(jsonText, bad) {
			t.Fatalf("sanitized spec still contains forbidden %q: %s", bad, jsonText)
		}
	}
	if !strings.Contains(jsonText, "#1677ff") {
		t.Fatalf("valid style attributes should be preserved: %s", jsonText)
	}
}

func TestStructuralNormalizationHoistingAndFlattening(t *testing.T) {
	deepCollapsible := SurfaceBlock{
		NodeID: "lvl1",
		Kind:   "collapsible",
		Collapsible: &CollapsibleBlock{
			Title: "Level 1",
			Children: []SurfaceBlock{
				{
					NodeID: "nested-table",
					Kind:   "table",
					Table: &TableBlock{
						Columns: []TableColumn{{Key: "k", Label: "K"}},
						Rows:    []map[string]any{{"k": "v1"}},
					},
				},
				{
					NodeID: "nested-form",
					Kind:   "form",
					Form: &FormBlock{
						ActionID: "submit.x",
						Fields:   []FormField{{Name: "a", Kind: "input"}},
					},
				},
				{
					NodeID: "lvl2",
					Kind:   "collapsible",
					Collapsible: &CollapsibleBlock{
						Title: "Level 2",
						Children: []SurfaceBlock{
							{
								NodeID: "lvl3",
								Kind:   "collapsible",
								Collapsible: &CollapsibleBlock{
									Title: "Level 3",
									Children: []SurfaceBlock{
										{
											NodeID: "lvl4",
											Kind:   "collapsible",
											Collapsible: &CollapsibleBlock{
												Title: "Level 4",
												Children: []SurfaceBlock{
													{
														NodeID: "lvl5",
														Kind:   "collapsible",
														Collapsible: &CollapsibleBlock{
															Title: "Level 5",
															Children: []SurfaceBlock{
																{
																	NodeID:   "deep-leaf",
																	Kind:     "markdown",
																	Markdown: &MarkdownBlock{Content: "deep leaf text"},
																},
															},
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	compiled, err := CompileSurface(context.Background(), SurfaceSnapshot{
		SurfaceID: "norm_test",
		Title:     "Normalization Test",
		Blocks:    []SurfaceBlock{deepCollapsible},
	}, CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSurface failed: %v", err)
	}
	if HasTableOrFormInsideCollapsible(compiled.Card) {
		t.Fatalf("table or form remained inside collapsible_panel: %s", compiled.JSON)
	}
	if compiled.Report.HoistedCount < 2 {
		t.Fatalf("expected >=2 hoisted blocks, got %d", compiled.Report.HoistedCount)
	}
	if compiled.Report.MaxDepth > MaxNestingDepth {
		t.Fatalf("max nesting depth %d > %d", compiled.Report.MaxDepth, MaxNestingDepth)
	}
	if !strings.Contains(compiled.JSON, "deep leaf text") {
		t.Fatalf("flattened deep leaf content lost")
	}
}

func TestBudgetEnforcement24KBElementsChartsTablesAnd4PassDegradation(t *testing.T) {
	var blocks []SurfaceBlock
	blocks = append(blocks, SurfaceBlock{
		NodeID: "kpi",
		Kind:   "metric_row",
		Metrics: &MetricRowBlock{
			Items: []MetricItem{{Label: "Loss", Value: "0.31"}, {Label: "Step", Value: "9000"}},
		},
	})

	for c := 0; c < 7; c++ {
		pts := make([]ChartPoint, 0, 220)
		for i := 0; i < 220; i++ {
			pts = append(pts, ChartPoint{X: fmt.Sprintf("step_%04d", i), Y: float64(i) * 0.123456})
		}
		blocks = append(blocks, SurfaceBlock{
			NodeID: fmt.Sprintf("chart_%d", c),
			Kind:   "chart",
			Chart: &ChartBlock{
				Title:     fmt.Sprintf("Metric Curve %d", c),
				ChartType: "line",
				Series:    []ChartSeries{{Name: "train_loss_series", Points: pts}},
			},
		})
	}

	for tb := 0; tb < 7; tb++ {
		rows := make([]map[string]any, 0, 20)
		for r := 0; r < 20; r++ {
			rows = append(rows, map[string]any{
				"col_a": fmt.Sprintf("row_%d_%d_value", tb, r),
				"col_b": strings.Repeat("metric_payload_", 6),
			})
		}
		blocks = append(blocks, SurfaceBlock{
			NodeID: fmt.Sprintf("table_%d", tb),
			Kind:   "table",
			Table: &TableBlock{
				Columns: []TableColumn{{Key: "col_a", Label: "Key"}, {Key: "col_b", Label: "Detail"}},
				Rows:    rows,
			},
		})
	}

	var logLines []string
	for i := 0; i < 40; i++ {
		logLines = append(logLines, fmt.Sprintf("[2026-12-30 00:%02d:00] INFO step=%d loss=0.4123 grad_norm=1.22 throughput=4200 tok/s", i%60, i*100))
	}
	for m := 0; m < 12; m++ {
		blocks = append(blocks, SurfaceBlock{
			NodeID: fmt.Sprintf("log_%d", m),
			Kind:   "collapsible",
			Collapsible: &CollapsibleBlock{
				Title: fmt.Sprintf("Worker Log %d", m),
				IsLog: true,
				Children: []SurfaceBlock{
					{
						NodeID:   fmt.Sprintf("log_md_%d", m),
						Kind:     "markdown",
						Markdown: &MarkdownBlock{Content: strings.Join(logLines, "\n"), IsLog: true},
					},
				},
			},
		})
	}

	compiled, err := CompileSurface(context.Background(), SurfaceSnapshot{
		SurfaceID: "budget_stress",
		Title:     "Heavy Experiment Dashboard",
		Status:    "running",
		Blocks:    blocks,
	}, CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSurface stress test failed: %v", err)
	}

	if compiled.Report.JSONBytes > MaxCardJSONBytes {
		t.Fatalf("JSONBytes %d exceeds 24KB budget %d", compiled.Report.JSONBytes, MaxCardJSONBytes)
	}
	if compiled.Report.ElementCount > MaxCardElements {
		t.Fatalf("ElementCount %d exceeds %d", compiled.Report.ElementCount, MaxCardElements)
	}
	if compiled.Report.ChartCount > MaxChartsPerCard {
		t.Fatalf("ChartCount %d exceeds %d", compiled.Report.ChartCount, MaxChartsPerCard)
	}
	if compiled.Report.TableCount > MaxTablesPerCard {
		t.Fatalf("TableCount %d exceeds %d", compiled.Report.TableCount, MaxTablesPerCard)
	}
	if compiled.Report.DegradationPass < 1 {
		t.Fatalf("expected budget degradation pass >= 1, got %d", compiled.Report.DegradationPass)
	}
	if compiled.Report.DegradationPass == 4 && !strings.Contains(compiled.JSON, truncationNoticeText) {
		t.Fatalf("pass 4 degradation must append truncation notice")
	}
}

func TestChannelV1WireJSONRoundTripCompatibility(t *testing.T) {
	wireJSON := `{
		"surface_id": "board_v1",
		"title": "ChannelV1 Compat",
		"status": "running",
		"revision": 7,
		"updated_at": "2026-12-30T00:00:00Z",
		"blocks": [
			{"node_id": "m1", "kind": "metric_row", "metrics": [{"label": "Loss", "value": "0.12", "tone": "ok"}]},
			{"node_id": "p1", "kind": "progress", "progress": {"label": "Train", "percent": 50, "current": 500, "total": 1000, "unit": "steps"}},
			{"node_id": "md1", "kind": "markdown", "markdown": {"text": "Hello from channelv1", "tone": "info"}},
			{"node_id": "t1", "kind": "table", "table": {
				"columns": [{"key": "k", "label": "Key"}, {"key": "v", "label": "Val"}],
				"rows": [["lr", "1e-4"], ["bs", "32"]]
			}},
			{"node_id": "f1", "kind": "form", "form": {
				"form_id": "cfg_form",
				"action_id": "cfg.save",
				"fields": [{"name": "mode", "label": "Mode", "type": "select", "default_value": "bf16", "options": ["bf16", "fp16"]}]
			}},
			{"node_id": "a1", "kind": "actions", "actions": {
				"buttons": [{"action_id": "stop", "label": "Stop", "style": "danger", "requires_confirm": true, "confirm_message": "Stop now?"}]
			}}
		]
	}`

	var snap SurfaceSnapshot
	if err := json.Unmarshal([]byte(wireJSON), &snap); err != nil {
		t.Fatalf("unmarshal channelv1 snapshot: %v", err)
	}
	compiled, err := CompileSurface(context.Background(), snap, CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSurface channelv1: %v", err)
	}
	for _, want := range []string{"0.12", "500 / 1000 steps", "Hello from channelv1", "1e-4", "cfg_form", "Stop now?"} {
		if !strings.Contains(compiled.JSON, want) {
			t.Fatalf("compiled card missing %q: %s", want, compiled.JSON)
		}
	}
}

func TestApprovalCardDefaultDenyAndChannelV1Fields(t *testing.T) {
	wireJSON := `{
		"approval_id": "apr_99",
		"external_thread_id": "oc_thread_1",
		"title": "Terminate Run",
		"summary": "Kill training worker PID 8842",
		"risk_level": "high",
		"action_id": "experiment.stop",
		"expires_at": "2026-12-30T01:00:00Z",
		"params": {"run_id": "run_7"}
	}`
	var params ApprovalPromptParams
	if err := json.Unmarshal([]byte(wireJSON), &params); err != nil {
		t.Fatalf("unmarshal ApprovalPromptParams: %v", err)
	}
	if params.TargetThread() != "oc_thread_1" || params.ActionID != "experiment.stop" || params.ExpiresAt != "2026-12-30T01:00:00Z" {
		t.Fatalf("unexpected decoded approval params: %+v", params)
	}

	cardJSON, err := CompileApprovalCard(params)
	if err != nil {
		t.Fatalf("CompileApprovalCard: %v", err)
	}
	for _, want := range []string{`"action_id":"approval.approve"`, `"action_id":"approval.deny"`, "experiment.stop", "2026-12-30T01:00:00Z", "run_7"} {
		if !strings.Contains(cardJSON, want) {
			t.Fatalf("approval card missing %q: %s", want, cardJSON)
		}
	}
	if strings.Contains(cardJSON, "approval.reject") {
		t.Fatalf("approval card must default reject action to approval.deny, got: %s", cardJSON)
	}

	customJSON, err := CompileApprovalCard(ApprovalPromptParams{
		ApprovalID:      "apr_custom",
		SurfaceID:       "surf_1",
		Summary:         "Custom action",
		Details:         "Extra context",
		ApproveActionID: "custom.approve",
		RejectActionID:  "custom.deny",
	})
	if err != nil {
		t.Fatalf("CompileApprovalCard custom: %v", err)
	}
	for _, want := range []string{`"action_id":"custom.approve"`, `"action_id":"custom.deny"`, "Extra context", "surf_1"} {
		if !strings.Contains(customJSON, want) {
			t.Fatalf("custom approval card missing %q: %s", want, customJSON)
		}
	}
}

func TestColumnSetDepthPlusTwoAndFormSafetyNormalization(t *testing.T) {
	simpleCard := map[string]any{
		"body": map[string]any{
			"elements": []map[string]any{
				{
					"tag": "column_set",
					"columns": []map[string]any{
						{
							"tag":      "column",
							"elements": []map[string]any{{"tag": "markdown", "content": "cell"}},
						},
					},
				},
			},
		},
	}
	if depth := MeasureMaxNestingDepth(simpleCard); depth != 3 {
		t.Fatalf("column_set->column->markdown depth = %d, want 3", depth)
	}

	nestedColsWithForm := []map[string]any{
		{
			"tag": "column_set",
			"columns": []map[string]any{
				{
					"tag": "column",
					"elements": []map[string]any{
						{
							"tag": "column_set",
							"columns": []map[string]any{
								{
									"tag": "column",
									"elements": []map[string]any{
										{"tag": "markdown", "content": "nested_leaf"},
										{
											"tag":  "form",
											"name": "deep_form",
											"elements": []map[string]any{
												{"tag": "input", "name": "k"},
												{"tag": "button", "name": "submit_btn", "form_action_type": "submit"},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	normalized, hoisted, flattened := NormalizeElements(nestedColsWithForm)
	card := map[string]any{"body": map[string]any{"elements": normalized}}
	if depth := MeasureMaxNestingDepth(card); depth > MaxNestingDepth {
		t.Fatalf("normalized max depth = %d, want <= %d", depth, MaxNestingDepth)
	}
	if HasOrphanedFormSubmitButton(card) {
		t.Fatalf("normalized card left orphaned form_action_type submit button: %#v", normalized)
	}
	if hoisted < 1 || flattened < 1 {
		t.Fatalf("expected form hoist and column_set flatten, got hoisted=%d flattened=%d", hoisted, flattened)
	}
	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatalf("marshal normalized card: %v", err)
	}
	text := string(raw)
	for _, want := range []string{"nested_leaf", `"tag":"form"`, `"form_action_type":"submit"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("normalized card missing %q: %s", want, text)
		}
	}
}

func TestProgressZeroBoundFlexModesFormFieldsAndAlertFields(t *testing.T) {
	snap := SurfaceSnapshot{
		SurfaceID: "polish_test",
		Title:     "Polish Checks",
		Blocks: []SurfaceBlock{
			{
				NodeID:   "p_zero_int",
				Kind:     "progress",
				Progress: &ProgressBlock{Label: "Warmup", Percent: 0, Current: 0, Total: 100, Unit: "steps"},
			},
			{
				NodeID:   "p_zero_omitted",
				Kind:     "progress",
				Progress: &ProgressBlock{Label: "Eval", Percent: 0, Total: float64(100)},
			},
			{
				NodeID: "m_one",
				Kind:   "metric_row",
				Metrics: &MetricRowBlock{
					Items: []MetricItem{{Label: "A", Value: "1"}},
				},
			},
			{
				NodeID: "m_three",
				Kind:   "metric_row",
				Metrics: &MetricRowBlock{
					Items: []MetricItem{{Label: "A", Value: "1"}, {Label: "B", Value: "2"}, {Label: "C", Value: "3"}},
				},
			},
			{
				NodeID: "a_four",
				Kind:   "actions",
				Actions: &ActionsBlock{
					Items: []ActionButton{
						{ActionID: "a1", Label: "1"},
						{ActionID: "a2", Label: "2"},
						{ActionID: "a3", Label: "3"},
						{ActionID: "a4", Label: "4"},
					},
				},
			},
			{
				NodeID: "f_controls",
				Kind:   "form",
				Form: &FormBlock{
					ActionID: "cfg.update",
					Fields: []FormField{
						{Name: "enabled", Label: "Enabled", Type: "toggle", DefaultValue: "true"},
						{Name: "debug", Label: "Debug", Type: "bool", DefaultValue: true},
						{
							Name:         "tier",
							Label:        "Tier",
							Type:         "radio",
							DefaultValue: "fast",
							Options:      []FormOption{{Label: "Fast", Value: "fast"}, {Label: "Accurate", Value: "acc"}},
						},
					},
				},
			},
		},
	}

	compiled, err := CompileSurface(context.Background(), snap, CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSurface polish: %v", err)
	}
	if strings.Contains(compiled.JSON, " / 100") && !strings.Contains(compiled.JSON, "0 / 100") {
		t.Fatalf("zero progress rendered with empty numerator: %s", compiled.JSON)
	}
	for _, want := range []string{
		"0 / 100 steps",
		"0 / 100",
		`"flex_mode":"none"`,
		`"flex_mode":"trisect"`,
		`"flex_mode":"flow"`,
		`"tag":"checker"`,
		`"tag":"select_static"`,
	} {
		if !strings.Contains(compiled.JSON, want) {
			t.Fatalf("compiled polish card missing %q: %s", want, compiled.JSON)
		}
	}

	alertJSON, err := CompileAlertCard(SurfaceAlertParams{
		SurfaceID: "surf_a",
		Severity:  "critical",
		Title:     "OOM",
		Message:   "CUDA out of memory",
		Code:      "ERR_CUDA_OOM",
		Timestamp: "2026-12-30T00:30:00Z",
	})
	if err != nil {
		t.Fatalf("CompileAlertCard: %v", err)
	}
	for _, want := range []string{"ERR_CUDA_OOM", "2026-12-30T00:30:00Z"} {
		if !strings.Contains(alertJSON, want) {
			t.Fatalf("alert card missing %q: %s", want, alertJSON)
		}
	}
}

func TestCompileFormDeduplicatesCardWideNamesAndSubmitButtons(t *testing.T) {
	snap := SurfaceSnapshot{
		SurfaceID: "board-dup-names",
		Title:     "Stage-1B Monitor",
		Status:    "running",
		Blocks: []SurfaceBlock{
			{
				NodeID: "c_mode",
				Kind:   "form",
				Form: &FormBlock{
					FormID:   "c_mode",
					ActionID: "set_chart_tab",
					Fields: []FormField{{
						Name:         "c_mode",
						Kind:         "select",
						DefaultValue: "missing_opt",
						Options:      []FormOption{{Value: "tput", Label: "Gen tok/s"}, {Value: "kv", Label: "KV"}},
					}},
				},
			},
			{
				NodeID: "log_mode",
				Kind:   "form",
				Form: &FormBlock{
					FormID:   "c_mode",
					ActionID: "set_log_tab",
					Fields: []FormField{{
						Name:         "c_mode",
						Kind:         "select",
						DefaultValue: "tmux",
						Options:      []FormOption{{Value: "tmux", Label: "tmux"}, {Value: "vllm", Label: "vLLM"}},
					}},
				},
			},
		},
	}

	compiled, err := CompileSurface(context.Background(), snap, CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSurface duplicate form names: %v", err)
	}
	seenNames := map[string]int{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if tag, _ := x["tag"].(string); tag == "form" || tag == "select_static" || tag == "input" || tag == "button" {
				if name, ok := x["name"].(string); ok && name != "" {
					seenNames[name]++
				}
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		case []map[string]any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	walk(compiled.Card)
	for name, cnt := range seenNames {
		if cnt > 1 {
			t.Fatalf("duplicate CardKit name %q (%d times) in %s", name, cnt, compiled.JSON)
		}
	}
	if _, ok := seenNames["c_mode"]; !ok {
		t.Fatalf("expected first field to preserve c_mode name, got %v", seenNames)
	}
	if strings.Contains(compiled.JSON, `"initial_option":"missing_opt"`) {
		t.Fatalf("select_static must omit initial_option not present in options: %s", compiled.JSON)
	}
	if !strings.Contains(compiled.JSON, `"initial_option":"tmux"`) {
		t.Fatalf("select_static must keep valid initial_option: %s", compiled.JSON)
	}
}

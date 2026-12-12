package declarative

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func testDarkTokens() kit.Tokens {
	return kit.TokensFromTheme(
		theme.Campbell(),
		config.FontSpec{Size: config.DefaultUIFontSize},
		config.FontSpec{Family: config.DefaultTerminalFontFamily, Size: 13, LineHeight: 1.25},
	)
}

func testLightTokens() kit.Tokens {
	return kit.TokensFromTheme(
		theme.Light(),
		config.FontSpec{Size: config.DefaultUIFontSize},
		config.FontSpec{Family: config.DefaultTerminalFontFamily, Size: 13, LineHeight: 1.25},
	)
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

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal(%T): %v", v, err)
	}
	return b
}

func strPtr(v string) *string { return &v }

func TestNoHardcodedHexOrRGBOrWebViewInDeclarativeSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir declarative: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	forbidden := []string{
		".Hex(",
		"s.RGB(",
		"style.RGB(",
		"s.RGBA(",
		"style.RGBA(",
		"theme.RGB(",
		"WebView",
		"NewWebView",
	}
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
		for _, bad := range forbidden {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains forbidden token %q", name, bad)
			}
		}
		if m := hexLiteral.FindString(src); m != "" {
			t.Errorf("%s contains hardcoded hex literal %q", name, m)
		}
	}
	if checked == 0 {
		t.Fatal("checked zero declarative source files")
	}
}

func TestDefaultRegistryCoversAll8ViewKindsAndChartHook(t *testing.T) {
	reg := DefaultRegistry()
	kinds := viewsv1.AllViewKinds()
	if len(kinds) != 8 {
		t.Fatalf("expected 8 protocol kinds, got %d", len(kinds))
	}
	for _, k := range kinds {
		if !reg.Has(k) {
			t.Fatalf("DefaultRegistry missing renderer for kind %q", k)
		}
	}
	if len(reg.Kinds()) != 8 {
		t.Fatalf("len(reg.Kinds()) = %d, want 8", len(reg.Kinds()))
	}

	var openedArtifact viewsv1.ArtifactSpec
	var actionFired viewsv1.ViewAction
	toks := testDarkTokens()

	samples := []struct {
		kind    viewsv1.ViewKind
		payload any
	}{
		{
			kind: viewsv1.KindTree,
			payload: viewsv1.TreeSpec{
				Nodes: []viewsv1.TreeNode{{
					ID:         "root",
					Label:      "Experiments",
					Detail:     "3 runs",
					Icon:       "folder",
					Expandable: true,
					Expanded:   true,
					ActionID:   "select_root",
					Children: []viewsv1.TreeNode{{
						ID:       "child-1",
						Label:    "run-001",
						Detail:   "0.142",
						Icon:     "file",
						ActionID: "open_run",
					}},
				}},
			},
		},
		{
			kind: viewsv1.KindTable,
			payload: viewsv1.TableSpec{
				Columns: []viewsv1.TableColumn{
					{ID: "run", Label: "Run"},
					{ID: "loss", Label: "Loss", Numeric: true},
				},
				Rows: []viewsv1.TableRow{
					{ID: "r1", Cells: map[string]string{"run": "exp-1", "loss": "0.1234"}},
					{ID: "r2", Cells: map[string]string{"run": "exp-2", "loss": "0.0987"}},
				},
				Pagination: viewsv1.PageInfo{Offset: 0, Limit: 50, Total: 2},
				SortBy:     "loss",
			},
		},
		{
			kind: viewsv1.KindForm,
			payload: viewsv1.FormSpec{
				FormID: "launch-exp",
				Fields: []viewsv1.FormField{
					{ID: "name", Label: "Name", Kind: viewsv1.FieldText, DefaultValue: strPtr("run-a"), Required: true},
					{ID: "notes", Label: "Notes", Kind: viewsv1.FieldMultiline, Placeholder: "Describe hypothesis"},
					{ID: "lr", Label: "Learning Rate", Kind: viewsv1.FieldNumber, DefaultValue: strPtr("0.001")},
					{ID: "fp16", Label: "Use FP16", Kind: viewsv1.FieldBoolean, DefaultValue: strPtr("true")},
					{ID: "opt", Label: "Optimizer", Kind: viewsv1.FieldSelect, Options: []string{"adamw", "sgd"}, DefaultValue: strPtr("adamw")},
				},
				SubmitLabel:    "Start Run",
				SubmitActionID: "submit_run",
				CancelActionID: "cancel_run",
			},
		},
		{
			kind: viewsv1.KindMarkdown,
			payload: viewsv1.MarkdownSpec{
				Content: "# Experiment Summary\n\nLoss dropped by **12%**.",
			},
		},
		{
			kind: viewsv1.KindDiff,
			payload: viewsv1.DiffSpec{
				Path:        "train.py",
				BaseLabel:   "HEAD",
				HeadLabel:   "worktree",
				Additions:   1,
				Deletions:   1,
				UnifiedDiff: "--- a/train.py\n+++ b/train.py\n@@ -1,2 +1,2 @@\n-lr = 0.01\n+lr = 0.001\n epochs = 10\n",
			},
		},
		{
			kind: viewsv1.KindEditor,
			payload: viewsv1.EditorSpec{
				Path:           "config.yaml",
				Language:       "yaml",
				InitialContent: strPtr("lr: 0.001\nepochs: 10\n"),
				Diagnostics: []viewsv1.EditorDiagnostic{
					{Line: 1, Column: 1, Severity: "warning", Message: "Consider warmup"},
				},
			},
		},
		{
			kind: viewsv1.KindChart,
			payload: viewsv1.ChartSpec{
				Type:  viewsv1.ChartLine,
				Title: "Validation Loss",
				XAxis: viewsv1.AxisSpec{Label: "Step"},
				YAxis: viewsv1.AxisSpec{Label: "Loss", Unit: "nats"},
				Series: []viewsv1.ChartSeries{{
					Name:   "baseline",
					RunID:  "run-1",
					Points: []viewsv1.ChartPoint{{X: 1, Y: 1.2}, {X: 2, Y: 0.85}},
				}},
			},
		},
		{
			kind: viewsv1.KindArtifact,
			payload: viewsv1.ArtifactSpec{
				ArtifactID: "art-1",
				Title:      "Loss Curve SVG",
				Kind:       viewsv1.ArtifactSVG,
				MimeType:   "image/svg+xml",
				Path:       "runs/run-1/loss_curve.svg",
				SHA256:     "0123456789abcdef0123456789abcdef",
				SizeBytes:  18432,
				RunID:      "run-1",
			},
		},
	}

	for _, tc := range samples {
		t.Run(string(tc.kind), func(t *testing.T) {
			ctrl := NewViewController(toks, HostCallbacks{
				OnOpenArtifact: func(viewID string, art viewsv1.ArtifactSpec) {
					openedArtifact = art
				},
				OnAction: func(a viewsv1.ViewAction) {
					actionFired = a
				},
			})
			env := viewsv1.ViewEnvelope{
				APIVersion: viewsv1.APIVersion,
				ViewID:     "view-" + string(tc.kind),
				Kind:       tc.kind,
				Title:      "Sample " + string(tc.kind),
				Revision:   1,
				Payload:    mustJSON(t, tc.payload),
			}
			if err := ctrl.ApplyEnvelope(env); err != nil {
				t.Fatalf("ApplyEnvelope(%s): %v", tc.kind, err)
			}

			tt := ui.NewTester(func() {
				HostView(HostViewProps{
					Controller: ctrl,
					Registry:   reg,
				})
			}, 960, 640)
			tt.Frame()
			assertReactiveClean(t, tt)

			hdrRect, ok := tt.Find("Declarative View Header")
			if !ok {
				t.Fatalf("missing 34px PanelHeader for kind %s", tc.kind)
			}
			if hdrRect.H != 34 {
				t.Fatalf("PanelHeader height for %s = %v, want 34", tc.kind, hdrRect.H)
			}

			if tc.kind == viewsv1.KindArtifact {
				if err := tt.Click("Open artifact safely"); err != nil {
					t.Fatalf("click Artifact safe Open button: %v", err)
				}
				if openedArtifact.ArtifactID != "art-1" {
					t.Fatalf("OnOpenArtifact got %q, want art-1", openedArtifact.ArtifactID)
				}
			}
			if tc.kind == viewsv1.KindTree {
				if err := tt.Click("Tree node run-001"); err != nil {
					t.Fatalf("click Tree child node run-001: %v", err)
				}
				if actionFired.ActionID != "open_run" {
					t.Fatalf("Tree click action = %q, want open_run", actionFired.ActionID)
				}
			}
		})
	}

	// Verify extensible ChartRenderer hook overrides the fallback card cleanly.
	customCalled := false
	reg.RegisterChartRenderer(func(rc RenderContext, spec viewsv1.ChartSpec) ui.Element {
		customCalled = true
		return ui.Row().Label("Custom P4 Chart Renderer").Style(s.Width(s.Fill)).Children(func() {
			ui.Text("Custom:" + spec.Title)
		})
	})
	ctrl := NewViewController(toks, HostCallbacks{})
	if err := ctrl.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "chart-ext",
		Kind:       viewsv1.KindChart,
		Title:      "Metrics",
		Revision:   1,
		Payload: mustJSON(t, viewsv1.ChartSpec{
			Type:   viewsv1.ChartScatter,
			Title:  "Throughput vs Latency",
			XAxis:  viewsv1.AxisSpec{Label: "Latency", Unit: "ms"},
			YAxis:  viewsv1.AxisSpec{Label: "Throughput", Unit: "tok/s"},
			Series: []viewsv1.ChartSeries{{Name: "v2", Points: []viewsv1.ChartPoint{{X: 12, Y: 420}}}},
		}),
	}); err != nil {
		t.Fatalf("ApplyEnvelope chart: %v", err)
	}
	tt := ui.NewTester(func() {
		HostView(HostViewProps{Controller: ctrl, Registry: reg})
	}, 800, 500)
	tt.Frame()
	if !customCalled {
		t.Fatal("custom ChartRenderer hook was not invoked")
	}
	if _, ok := tt.Find("Custom P4 Chart Renderer"); !ok {
		t.Fatal("custom ChartRenderer element not mounted")
	}
	assertReactiveClean(t, tt)
}

func TestOptimisticConcurrencyBaseRevisionConflict(t *testing.T) {
	ctrl := NewViewController(testDarkTokens(), HostCallbacks{})
	initial := viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "tree-1",
		Kind:       viewsv1.KindTree,
		Title:      "Jobs",
		Revision:   1,
		Payload:    mustJSON(t, viewsv1.TreeSpec{Nodes: []viewsv1.TreeNode{{ID: "n1", Label: "Job 1"}}}),
	}
	if err := ctrl.ApplyEnvelope(initial); err != nil {
		t.Fatalf("ApplyEnvelope: %v", err)
	}

	// Valid patch baseRevision=1 -> revision=2 succeeds.
	nextTitle := "Jobs (Updated)"
	validPatch := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "tree-1",
		Kind:         viewsv1.KindTree,
		BaseRevision: 1,
		Revision:     2,
		Title:        &nextTitle,
		Payload:      mustJSON(t, viewsv1.TreeSpec{Nodes: []viewsv1.TreeNode{{ID: "n1", Label: "Job 1"}, {ID: "n2", Label: "Job 2"}}}),
	}
	if err := ctrl.ApplyPatch(validPatch); err != nil {
		t.Fatalf("valid ApplyPatch: %v", err)
	}
	if ctrl.Revision() != 2 || ctrl.Envelope().Title != "Jobs (Updated)" {
		t.Fatalf("unexpected state after rev 2: rev=%d title=%q", ctrl.Revision(), ctrl.Envelope().Title)
	}

	// Stale patch baseRevision=1 (current=2) must fail with ErrRevisionConflict without mutating state.
	staleTitle := "Stale Overwrite"
	stalePatch := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "tree-1",
		Kind:         viewsv1.KindTree,
		BaseRevision: 1,
		Revision:     2,
		Title:        &staleTitle,
		Payload:      mustJSON(t, viewsv1.TreeSpec{Nodes: []viewsv1.TreeNode{{ID: "bad", Label: "Clobbered"}}}),
	}
	err := ctrl.ApplyPatch(stalePatch)
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("expected ErrRevisionConflict, got %v", err)
	}
	if !errors.Is(err, viewsv1.ErrStaleRevision) {
		t.Fatalf("expected error wrapping viewsv1.ErrStaleRevision, got %v", err)
	}
	var conflict *RevisionConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected *RevisionConflictError, got %T", err)
	}
	if conflict.ViewID != "tree-1" || conflict.BaseRevision != 1 || conflict.CurrentRevision != 2 || conflict.PatchRevision != 2 {
		t.Fatalf("unexpected conflict details: %+v", conflict)
	}

	// Confirm state was completely untouched.
	if ctrl.Revision() != 2 || ctrl.Envelope().Title != "Jobs (Updated)" {
		t.Fatalf("stale patch mutated controller state: rev=%d title=%q", ctrl.Revision(), ctrl.Envelope().Title)
	}
	spec, _ := ctrl.Spec().(viewsv1.TreeSpec)
	if len(spec.Nodes) != 2 || spec.Nodes[1].ID != "n2" {
		t.Fatalf("stale patch mutated tree nodes: %+v", spec.Nodes)
	}

	// Invalid progression (baseRevision=2 -> revision=4) must fail with ErrInvalidRevision.
	badProg := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "tree-1",
		Kind:         viewsv1.KindTree,
		BaseRevision: 2,
		Revision:     4,
		Payload:      validPatch.Payload,
	}
	if err := ctrl.ApplyPatch(badProg); !errors.Is(err, viewsv1.ErrInvalidRevision) {
		t.Fatalf("expected ErrInvalidRevision, got %v", err)
	}
}

func TestFormLocalDraftProtectionUnderConcurrentPatches(t *testing.T) {
	var submitted map[string]string
	ctrl := NewViewController(testDarkTokens(), HostCallbacks{
		OnFormSubmit: func(viewID, formID string, values map[string]string) {
			submitted = values
		},
	})

	initForm := viewsv1.FormSpec{
		FormID: "exp-cfg",
		Fields: []viewsv1.FormField{
			{ID: "lr", Label: "LR", Kind: viewsv1.FieldNumber, DefaultValue: strPtr("0.001")},
			{ID: "epochs", Label: "Epochs", Kind: viewsv1.FieldNumber, DefaultValue: strPtr("10")},
			{ID: "fp16", Label: "FP16", Kind: viewsv1.FieldBoolean, DefaultValue: strPtr("false")},
		},
		SubmitActionID: "run_exp",
	}
	if err := ctrl.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "form-1",
		Kind:       viewsv1.KindForm,
		Title:      "Hyperparameters",
		Revision:   1,
		Payload:    mustJSON(t, initForm),
	}); err != nil {
		t.Fatalf("ApplyEnvelope: %v", err)
	}

	// User edits lr locally and sets Go-owned focus and selection.
	ctrl.SetFormFocus("lr")
	ctrl.SetFormSelection("lr", 2, 6)
	ctrl.SetFormFieldDraft("lr", "0.0005")

	// Non-clobbering patch updates validationErrors and clean field "epochs", omitting DefaultValue on dirty "lr".
	metaPatch := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "form-1",
		Kind:         viewsv1.KindForm,
		BaseRevision: 1,
		Revision:     2,
		Payload: mustJSON(t, viewsv1.FormSpec{
			FormID: "exp-cfg",
			Fields: []viewsv1.FormField{
				{ID: "lr", Label: "LR", Kind: viewsv1.FieldNumber},
				{ID: "epochs", Label: "Epochs", Kind: viewsv1.FieldNumber, DefaultValue: strPtr("20")},
				{ID: "fp16", Label: "FP16", Kind: viewsv1.FieldBoolean},
			},
			SubmitActionID:   "run_exp",
			ValidationErrors: map[string]string{"lr": "double check warmup"},
		}),
	}
	if err := ctrl.ApplyPatch(metaPatch); err != nil {
		t.Fatalf("metadata-only form patch failed: %v", err)
	}
	if ctrl.FormFieldValue("lr") != "0.0005" {
		t.Fatalf("dirty field lr was clobbered: got %q", ctrl.FormFieldValue("lr"))
	}
	if ctrl.FormFieldValue("epochs") != "20" {
		t.Fatalf("clean field epochs did not update: got %q", ctrl.FormFieldValue("epochs"))
	}
	if ctrl.FormFocus() != "lr" || ctrl.FormSelection("lr") != (TextSelection{Start: 2, End: 6}) {
		t.Fatalf("focus/selection clobbered: focus=%q sel=%+v", ctrl.FormFocus(), ctrl.FormSelection("lr"))
	}

	// Concurrent barrage of stale & conflicting patches trying to overwrite dirty "lr".
	var wg sync.WaitGroup
	var blockedDraft int
	var blockedStale int
	var countMu sync.Mutex
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			base := uint64(2)
			if idx%2 == 1 {
				base = 1 // stale
			}
			p := viewsv1.ViewPatch{
				APIVersion:   viewsv1.APIVersion,
				ViewID:       "form-1",
				Kind:         viewsv1.KindForm,
				BaseRevision: base,
				Revision:     base + 1,
				Payload: mustJSON(t, viewsv1.FormSpec{
					FormID: "exp-cfg",
					Fields: []viewsv1.FormField{
						{ID: "lr", Label: "LR", Kind: viewsv1.FieldNumber, DefaultValue: strPtr("0.999")},
						{ID: "epochs", Label: "Epochs", Kind: viewsv1.FieldNumber, DefaultValue: strPtr("20")},
					},
					SubmitActionID: "run_exp",
				}),
			}
			err := ctrl.ApplyPatch(p)
			countMu.Lock()
			if errors.Is(err, ErrDraftConflict) && errors.Is(err, viewsv1.ErrDraftProtected) {
				blockedDraft++
			} else if errors.Is(err, ErrRevisionConflict) {
				blockedStale++
			}
			countMu.Unlock()
		}(i)
	}
	wg.Wait()

	if blockedDraft != 6 || blockedStale != 6 {
		t.Fatalf("expected 6 draft conflicts and 6 stale conflicts, got draft=%d stale=%d", blockedDraft, blockedStale)
	}
	if ctrl.FormFieldValue("lr") != "0.0005" {
		t.Fatalf("dirty field lr was clobbered under concurrency: got %q", ctrl.FormFieldValue("lr"))
	}
	pending := ctrl.PendingRemoteUpdate()
	if pending == nil || len(pending.DirtyFields) != 1 || pending.DirtyFields[0] != "lr" {
		t.Fatalf("expected pending conflict for [lr], got %+v", pending)
	}

	// Render conflict banner in MyGo Tester and verify Keep Local preserves local draft.
	tt := ui.NewTester(func() {
		HostView(HostViewProps{Controller: ctrl, Registry: DefaultRegistry()})
	}, 800, 600)
	tt.Frame()
	if _, ok := tt.Find("Local draft conflict banner"); !ok {
		t.Fatal("expected Local draft conflict banner to render")
	}
	if err := tt.Click("Keep local draft"); err != nil {
		t.Fatalf("click Keep local draft button: %v", err)
	}
	if ctrl.PendingRemoteUpdate() != nil {
		t.Fatal("expected KeepLocalDraft to clear pending banner")
	}
	if ctrl.FormFieldValue("lr") != "0.0005" {
		t.Fatalf("KeepLocalDraft altered lr: %q", ctrl.FormFieldValue("lr"))
	}
	assertReactiveClean(t, tt)

	// Re-trigger conflicting remote patch, then explicitly accept remote update.
	conflictPatch := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "form-1",
		Kind:         viewsv1.KindForm,
		BaseRevision: 2,
		Revision:     3,
		Payload: mustJSON(t, viewsv1.FormSpec{
			FormID: "exp-cfg",
			Fields: []viewsv1.FormField{
				{ID: "lr", Label: "LR", Kind: viewsv1.FieldNumber, DefaultValue: strPtr("0.0025")},
				{ID: "epochs", Label: "Epochs", Kind: viewsv1.FieldNumber, DefaultValue: strPtr("30")},
			},
			SubmitActionID: "run_exp",
		}),
	}
	if err := ctrl.ApplyPatch(conflictPatch); !errors.Is(err, ErrDraftConflict) {
		t.Fatalf("expected ErrDraftConflict, got %v", err)
	}
	if err := ctrl.AcceptPendingRemoteUpdate(); err != nil {
		t.Fatalf("AcceptPendingRemoteUpdate: %v", err)
	}
	if ctrl.Revision() != 3 || ctrl.FormFieldValue("lr") != "0.0025" || ctrl.FormFieldValue("epochs") != "30" {
		t.Fatalf("unexpected state after AcceptPendingRemoteUpdate: rev=%d lr=%q epochs=%q",
			ctrl.Revision(), ctrl.FormFieldValue("lr"), ctrl.FormFieldValue("epochs"))
	}

	// SubmitForm commits Go-owned values and clears dirty state.
	ctrl.SetFormFieldDraft("lr", "0.003")
	ctrl.SubmitForm()
	if submitted["lr"] != "0.003" {
		t.Fatalf("SubmitForm sent lr=%q, want 0.003", submitted["lr"])
	}
	if ctrl.DraftState().HasActiveDraft {
		t.Fatal("expected clean draft state after SubmitForm")
	}
}

func TestEditorLocalDraftProtectionAndDiagnostics(t *testing.T) {
	var committedPath, committedText string
	ctrl := NewViewController(testDarkTokens(), HostCallbacks{
		OnEditorCommit: func(viewID, path, content string) {
			committedPath = path
			committedText = content
		},
	})

	if err := ctrl.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "ed-1",
		Kind:       viewsv1.KindEditor,
		Title:      "Script",
		Revision:   1,
		Payload: mustJSON(t, viewsv1.EditorSpec{
			Path:           "eval.py",
			Language:       "python",
			InitialContent: strPtr("x = 1\nprint(x)\n"),
		}),
	}); err != nil {
		t.Fatalf("ApplyEnvelope editor: %v", err)
	}

	// User edits locally, focuses editor, and positions selection.
	ctrl.SetEditorFocus(true)
	ctrl.SetEditorDraft("x = 42\nprint(x)\n")
	ctrl.SetEditorSelection(4, 6)

	// Diagnostics-only patch (InitialContent nil) succeeds without clobbering buffer, focus, or selection.
	diagPatch := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "ed-1",
		Kind:         viewsv1.KindEditor,
		BaseRevision: 1,
		Revision:     2,
		Payload: mustJSON(t, viewsv1.EditorSpec{
			Path:     "eval.py",
			Language: "python",
			Diagnostics: []viewsv1.EditorDiagnostic{
				{Line: 1, Column: 1, Severity: "warning", Message: "magic number"},
			},
		}),
	}
	if err := ctrl.ApplyPatch(diagPatch); err != nil {
		t.Fatalf("diagnostics-only editor patch failed: %v", err)
	}
	if ctrl.EditorContent() != "x = 42\nprint(x)\n" {
		t.Fatalf("editor draft clobbered: %q", ctrl.EditorContent())
	}
	if !ctrl.EditorFocused() {
		t.Fatal("editor focus lost on diagnostics patch")
	}
	sel := ctrl.EditorSelection()
	if sel.Anchor != 4 || sel.Head != 6 {
		t.Fatalf("editor selection clobbered: got %+v, want {4 6}", sel)
	}
	if len(ctrl.EditorState().Diagnostics()) != 1 {
		t.Fatalf("expected 1 diagnostic on editor.State, got %d", len(ctrl.EditorState().Diagnostics()))
	}

	// Patch attempting to overwrite InitialContent while local draft is active is blocked.
	overwrite := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "ed-1",
		Kind:         viewsv1.KindEditor,
		BaseRevision: 2,
		Revision:     3,
		Payload: mustJSON(t, viewsv1.EditorSpec{
			Path:           "eval.py",
			Language:       "python",
			InitialContent: strPtr("x = 999\n"),
		}),
	}
	if err := ctrl.ApplyPatch(overwrite); !errors.Is(err, ErrDraftConflict) || !errors.Is(err, viewsv1.ErrDraftProtected) {
		t.Fatalf("expected ErrDraftConflict/ErrDraftProtected, got %v", err)
	}
	if ctrl.EditorContent() != "x = 42\nprint(x)\n" {
		t.Fatalf("blocked overwrite clobbered editor content: %q", ctrl.EditorContent())
	}
	if ctrl.PendingRemoteUpdate() == nil {
		t.Fatal("expected staged PendingRemoteUpdate for blocked editor overwrite")
	}

	// CommitEditorDraft commits and clears dirty flag, allowing future patches.
	ctrl.CommitEditorDraft()
	if committedPath != "eval.py" || committedText != "x = 42\nprint(x)\n" {
		t.Fatalf("unexpected commit callback: path=%q text=%q", committedPath, committedText)
	}
	if ctrl.DraftState().HasActiveDraft {
		t.Fatal("expected editor draft clean after commit")
	}
	if err := ctrl.ApplyPatch(overwrite); err != nil {
		t.Fatalf("expected patch after commit to succeed, got %v", err)
	}
	if ctrl.EditorContent() != "x = 999\n" {
		t.Fatalf("expected updated content after clean patch, got %q", ctrl.EditorContent())
	}
}

func TestMarkdownIndependentStreamOrderingAndOversizeDowngrade(t *testing.T) {
	ctrl := NewViewController(testDarkTokens(), HostCallbacks{})
	const maxBlock = 128
	if err := ctrl.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "md-stream-1",
		Kind:       viewsv1.KindMarkdown,
		Title:      "Agent Reply",
		Revision:   5,
		Payload: mustJSON(t, viewsv1.MarkdownSpec{
			StreamID:          "stream-agent-1",
			MaxParagraphBytes: maxBlock,
		}),
	}); err != nil {
		t.Fatalf("ApplyEnvelope markdown: %v", err)
	}

	// Out-of-order initial chunk (seq 1 before seq 0) is rejected without mutating state.
	if err := ctrl.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "stream-agent-1",
		ChunkSeq: 1,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "too early",
	}); !errors.Is(err, ErrOutOfOrderChunk) || !errors.Is(err, viewsv1.ErrStreamOutOfOrder) {
		t.Fatalf("expected ErrOutOfOrderChunk, got %v", err)
	}

	// Seq 0: normal Markdown heading + intro.
	if err := ctrl.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "stream-agent-1",
		ChunkSeq: 0,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "# Result\n\nNormal intro paragraph.\n\n",
	}); err != nil {
		t.Fatalf("AppendStreamChunk seq 0: %v", err)
	}

	// Duplicate seq 0 must be rejected cleanly with ErrDuplicateChunk without duplicating content.
	if err := ctrl.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "stream-agent-1",
		ChunkSeq: 0,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "DUPLICATE",
	}); !errors.Is(err, ErrDuplicateChunk) || !errors.Is(err, viewsv1.ErrStreamOutOfOrder) {
		t.Fatalf("expected ErrDuplicateChunk, got %v", err)
	}

	// Seq 1: oversize single paragraph (>128 bytes with multi-byte UTF-8 runes) triggers downgrade.
	hugePara := strings.Repeat("αβγδεζηθ", 24) + "\n\n" // 384+ bytes
	if err := ctrl.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "stream-agent-1",
		ChunkSeq: 1,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     hugePara,
	}); err != nil {
		t.Fatalf("AppendStreamChunk seq 1: %v", err)
	}

	// Seq 2: oversize fenced code block (>128 bytes) triggers downgrade.
	hugeCode := "```go\n" + strings.Repeat("fmt.Println(\"streaming line\")\n", 10) + "```\n\n"
	if err := ctrl.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "stream-agent-1",
		ChunkSeq: 2,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     hugeCode,
	}); err != nil {
		t.Fatalf("AppendStreamChunk seq 2: %v", err)
	}

	// Seq 3: normal closing paragraph + EOF.
	if err := ctrl.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "stream-agent-1",
		ChunkSeq: 3,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "All checks passed.\n",
		EOF:      true,
	}); err != nil {
		t.Fatalf("AppendStreamChunk seq 3: %v", err)
	}

	// Post-EOF chunk must be rejected.
	if err := ctrl.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "stream-agent-1",
		ChunkSeq: 4,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "after eof",
	}); !errors.Is(err, viewsv1.ErrStreamClosed) {
		t.Fatalf("expected ErrStreamClosed, got %v", err)
	}

	// Streaming must NEVER alter view Revision (independent channel, no baseRevision).
	if ctrl.Revision() != 5 {
		t.Fatalf("stream mutated view revision: got %d, want 5", ctrl.Revision())
	}

	buf := ctrl.StreamBuffer()
	metrics := buf.Metrics()
	if !metrics.Closed || metrics.NextSeq != 4 || metrics.DuplicateCount != 1 || metrics.OutOfOrderCount != 1 {
		t.Fatalf("unexpected stream metrics: %+v", metrics)
	}
	if !buf.Downgraded() || metrics.DowngradedCount != 2 {
		t.Fatalf("expected 2 downgraded oversize blocks, got downgraded=%v count=%d", buf.Downgraded(), metrics.DowngradedCount)
	}

	mdSafe := buf.MarkdownText()
	if !strings.Contains(mdSafe, "# Result") || !strings.Contains(mdSafe, "All checks passed.") {
		t.Fatalf("MarkdownSignal missing normal paragraphs: %q", mdSafe)
	}
	if strings.Contains(mdSafe, "αβγδ") || strings.Contains(mdSafe, "streaming line") {
		t.Fatalf("oversize blocks leaked into MarkdownSignal: %q", mdSafe)
	}

	downgradedChunks := 0
	var reassembled strings.Builder
	for _, seg := range buf.Segments() {
		reassembled.WriteString(seg.Text)
		if seg.Kind == SegmentPlainDowngraded {
			downgradedChunks++
			if len(seg.Text) > maxBlock {
				t.Fatalf("downgraded plain chunk exceeds bound: %d > %d", len(seg.Text), maxBlock)
			}
			if !utf8.ValidString(seg.Text) {
				t.Fatalf("downgraded chunk split a UTF-8 rune: %q", seg.Text)
			}
		}
	}
	if reassembled.String() != buf.RawText() {
		t.Fatalf(
			"oversize downgrade dropped or reordered bytes: len(segs)=%d len(raw)=%d",
			reassembled.Len(), len(buf.RawText()),
		)
	}
	if downgradedChunks == 0 {
		t.Fatal("expected at least one SegmentPlainDowngraded chunk")
	}

	// Render live streamed Markdown + downgraded chunks through MyGo Tester.
	tt := ui.NewTester(func() {
		HostView(HostViewProps{Controller: ctrl, Registry: DefaultRegistry()})
	}, 900, 640)
	tt.Frame()
	if _, ok := tt.Find("Downgraded plain text chunk 1"); !ok {
		t.Fatal("expected downgraded plain text fallback card to render")
	}
	assertReactiveClean(t, tt)
}

func TestUnknownFieldToleranceAndTablePaginationClamping(t *testing.T) {
	var requestedPage viewsv1.PageRequest
	ctrl := NewViewController(testDarkTokens(), HostCallbacks{
		OnPageRequest: func(viewID string, req viewsv1.PageRequest) {
			requestedPage = req
		},
	})

	// Envelope JSON with unknown top-level and nested fields must decode cleanly.
	rawEnv := `{
		"apiVersion": "1",
		"viewId": "tbl-1",
		"kind": "Table",
		"title": "Runs",
		"revision": 1,
		"futureEnvelopeProp": {"nested": true},
		"payload": {
			"columns": [
				{"id": "name", "label": "Run", "futureColAttr": 42},
				{"id": "acc", "label": "Acc", "numeric": true}
			],
			"rows": [
				{"id": "r1", "cells": {"name": "a", "acc": "0.91"}, "extraRowMeta": "ignored"},
				{"id": "r2", "cells": {"name": "b", "acc": "0.94"}},
				{"id": "r3", "cells": {"name": "c", "acc": "0.95"}}
			],
			"pagination": {"offset": 0, "limit": 2, "total": 5000, "cursorToken": "future"},
			"unknownTableFeature": ["x", "y"]
		}
	}`
	if err := ctrl.ApplyEnvelopeJSON([]byte(rawEnv)); err != nil {
		t.Fatalf("ApplyEnvelopeJSON unknown fields failed: %v", err)
	}

	// Patch JSON with unknown fields must also decode cleanly.
	rawPatch := `{
		"apiVersion": "1",
		"viewId": "tbl-1",
		"kind": "Table",
		"baseRevision": 1,
		"revision": 2,
		"futurePatchField": "ok",
		"payload": {
			"columns": [
				{"id": "name", "label": "Run"},
				{"id": "acc", "label": "Acc", "numeric": true}
			],
			"rows": [
				{"id": "r1", "cells": {"name": "a", "acc": "0.91"}},
				{"id": "r2", "cells": {"name": "b", "acc": "0.94"}},
				{"id": "r3", "cells": {"name": "c", "acc": "0.95"}}
			],
			"pagination": {"offset": 0, "limit": 2, "total": 5000}
		}
	}`
	if err := ctrl.ApplyPatchJSON([]byte(rawPatch)); err != nil {
		t.Fatalf("ApplyPatchJSON unknown fields failed: %v", err)
	}

	// StreamChunk JSON with unknown fields must decode cleanly.
	chunk, err := DecodeStreamChunkJSON([]byte(`{"streamId":"s1","chunkSeq":0,"kind":"markdown","data":"hi","extraFlag":1}`))
	if err != nil || chunk.Data != "hi" {
		t.Fatalf("DecodeStreamChunkJSON unknown field failed: chunk=%+v err=%v", chunk, err)
	}

	// Pagination clamping edge cases.
	hugeLimit := ClampPagination(viewsv1.PageInfo{Offset: -50, Limit: 99999, Total: 5000}, 1500)
	if !hugeLimit.Clamped || hugeLimit.Offset != 0 ||
		hugeLimit.Limit != viewsv1.MaxTablePageLimit ||
		hugeLimit.VisibleCount != viewsv1.MaxTablePageLimit {
		t.Fatalf("unexpected clamped hugeLimit: %+v", hugeLimit)
	}
	pastEnd := ClampPagination(viewsv1.PageInfo{Offset: 9000, Limit: 100, Total: 250}, 100)
	if !pastEnd.Clamped || pastEnd.Offset != 200 || pastEnd.VisibleCount != 50 || pastEnd.PageIndex != 3 || pastEnd.PageCount != 3 {
		t.Fatalf("unexpected clamped pastEnd: %+v", pastEnd)
	}
	zeroLimit := ClampPagination(viewsv1.PageInfo{Offset: 0, Limit: 0, Total: 10}, 10)
	if !zeroLimit.Clamped || zeroLimit.Limit != viewsv1.DefaultTablePageLimit || FormatPageRange(zeroLimit) != "1\u201310 / 10" {
		t.Fatalf("unexpected clamped zeroLimit: %+v range=%q", zeroLimit, FormatPageRange(zeroLimit))
	}

	// Render Table in MyGo Tester: verify 3 rows are clamped to limit=2 and Next button emits PageRequest{Offset:2, Limit:2}.
	tt := ui.NewTester(func() {
		HostView(HostViewProps{Controller: ctrl, Registry: DefaultRegistry()})
	}, 900, 600)
	tt.Frame()
	if _, ok := tt.Find("Table Row r2"); !ok {
		t.Fatal("expected Table Row r2 inside page window")
	}
	if _, ok := tt.Find("Table Row r3"); ok {
		t.Fatal("Table Row r3 exceeded clamped limit=2 and should not be rendered")
	}
	if err := tt.Click("Next table page"); err != nil {
		t.Fatalf("click Next table page button: %v", err)
	}
	if requestedPage.Offset != 2 || requestedPage.Limit != 2 {
		t.Fatalf("NextPageRequest = %+v, want {Offset:2 Limit:2}", requestedPage)
	}
	assertReactiveClean(t, tt)
}

func TestDiffCodexPaletteDarkAndLight(t *testing.T) {
	dark := testDarkTokens()
	wantDark := theme.DarkDiffPalette()
	gotDark := ResolveDiffPalette(dark)
	if gotDark != wantDark {
		t.Fatalf("dark ResolveDiffPalette = %+v, want %+v", gotDark, wantDark)
	}
	darkEd := BuildDiffEditorTheme(dark)
	if darkEd.Added != kit.Color(wantDark.AddedInline) || darkEd.Deleted != kit.Color(wantDark.RemovedInline) {
		t.Fatalf("dark diff editor theme mismatch: added=%+v deleted=%+v", darkEd.Added, darkEd.Deleted)
	}

	light := testLightTokens()
	wantLight := theme.LightDiffPalette()
	gotLight := ResolveDiffPalette(light)
	if gotLight != wantLight {
		t.Fatalf("light ResolveDiffPalette = %+v, want %+v", gotLight, wantLight)
	}
	lightEd := BuildDiffEditorTheme(light)
	if lightEd.Added != kit.Color(wantLight.AddedInline) || lightEd.Deleted != kit.Color(wantLight.RemovedInline) {
		t.Fatalf("light diff editor theme mismatch: added=%+v deleted=%+v", lightEd.Added, lightEd.Deleted)
	}
}

func TestCrashAndTimeoutFrozenSnapshotWithRetryAndForceStop(t *testing.T) {
	var retriedIDs []string
	var stoppedIDs []string
	ctrl := NewViewController(testDarkTokens(), HostCallbacks{
		OnRetry: func(viewID string) {
			retriedIDs = append(retriedIDs, viewID)
		},
		OnForceStop: func(viewID string) {
			stoppedIDs = append(stoppedIDs, viewID)
		},
	})

	snap := viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "plugin-table-1",
		Kind:       viewsv1.KindTable,
		Title:      "Live Metrics",
		Revision:   2,
		Payload: mustJSON(t, viewsv1.TableSpec{
			Columns: []viewsv1.TableColumn{{ID: "k", Label: "Metric"}, {ID: "v", Label: "Value", Numeric: true}},
			Rows:    []viewsv1.TableRow{{ID: "m1", Cells: map[string]string{"k": "loss", "v": "0.42"}}},
			Pagination: viewsv1.PageInfo{
				Offset: 0, Limit: 50, Total: 1,
			},
		}),
	}
	if err := ctrl.ApplyEnvelope(snap); err != nil {
		t.Fatalf("ApplyEnvelope: %v", err)
	}

	// Simulate plugin timeout: freezes last valid snapshot and rejects patches.
	ctrl.MarkTimedOut("plugin RPC timed out after 5s")
	if ctrl.Status() != viewsv1.StatusTimedOut || !ctrl.Frozen() {
		t.Fatalf("expected StatusTimedOut & Frozen, got status=%s frozen=%v", ctrl.Status(), ctrl.Frozen())
	}
	if ctrl.Revision() != 2 {
		t.Fatalf("last valid snapshot revision lost: got %d, want 2", ctrl.Revision())
	}
	if err := ctrl.ApplyPatch(viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "plugin-table-1",
		Kind:         viewsv1.KindTable,
		BaseRevision: 2,
		Revision:     3,
		Payload:      snap.Payload,
	}); !errors.Is(err, ErrViewFrozen) {
		t.Fatalf("expected ErrViewFrozen on patch while timed out, got %v", err)
	}

	// Render HostView and verify degraded banner, preserved last valid row, and Retry/ForceStop buttons.
	tt := ui.NewTester(func() {
		HostView(HostViewProps{Controller: ctrl, Registry: DefaultRegistry()})
	}, 900, 600)
	tt.Frame()
	if _, ok := tt.Find("Degraded view banner"); !ok {
		t.Fatal("expected Degraded view banner while timed out")
	}
	if _, ok := tt.Find("Table Row m1"); !ok {
		t.Fatal("last known valid static snapshot row m1 missing while frozen")
	}

	if err := tt.Click("Retry view"); err != nil {
		t.Fatalf("click Retry view button: %v", err)
	}
	if err := tt.Click("Force stop plugin"); err != nil {
		t.Fatalf("click Force stop plugin button: %v", err)
	}
	if len(retriedIDs) != 1 || retriedIDs[0] != "plugin-table-1" || ctrl.RetryCount() != 1 {
		t.Fatalf("unexpected retry callback state: ids=%v count=%d", retriedIDs, ctrl.RetryCount())
	}
	if len(stoppedIDs) != 1 || stoppedIDs[0] != "plugin-table-1" || ctrl.ForceStopCount() != 1 {
		t.Fatalf("unexpected force-stop callback state: ids=%v count=%d", stoppedIDs, ctrl.ForceStopCount())
	}

	// Simulate plugin crash: still preserves frozen snapshot and re-enables Retry + ForceStop.
	ctrl.MarkCrashed("plugin process exited unexpectedly (SIGKILL)")
	tt.Frame()
	if ctrl.Status() != viewsv1.StatusCrashed || !ctrl.Frozen() {
		t.Fatalf("expected StatusCrashed & Frozen, got %s", ctrl.Status())
	}
	if fb := ctrl.FallbackControls(); !fb.CanRetry || !fb.CanForceStop {
		t.Fatalf("expected CanRetry & CanForceStop on crash, got %+v", fb)
	}
	if _, ok := tt.Find("Table Row m1"); !ok {
		t.Fatal("last known valid static snapshot row m1 lost on crash")
	}

	// Recover with a fresh snapshot: clears degraded banner and resumes normal patching.
	recovered := snap
	recovered.Revision = 3
	if err := ctrl.Recover(recovered); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	tt.Frame()
	if ctrl.Status() != viewsv1.StatusReady || ctrl.Frozen() {
		t.Fatalf("expected StatusReady after Recover, got status=%s frozen=%v", ctrl.Status(), ctrl.Frozen())
	}
	if _, ok := tt.Find("Degraded view banner"); ok {
		t.Fatal("degraded banner should be gone after Recover")
	}
	if err := ctrl.ApplyPatch(viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "plugin-table-1",
		Kind:         viewsv1.KindTable,
		BaseRevision: 3,
		Revision:     4,
		Payload:      snap.Payload,
	}); err != nil {
		t.Fatalf("patch after recovery failed: %v", err)
	}
	if ctrl.Revision() != 4 {
		t.Fatalf("revision after recovery patch = %d, want 4", ctrl.Revision())
	}
	assertReactiveClean(t, tt)
}

func TestStreamOrderAndBudgetErrors(t *testing.T) {
	buf, err := NewMarkdownStreamBuffer("s-budget", viewsv1.StreamKindMarkdown, 16, 8)
	if err != nil {
		t.Fatalf("NewMarkdownStreamBuffer: %v", err)
	}
	if err := buf.AppendChunk(viewsv1.StreamChunk{
		StreamID: "s-budget",
		ChunkSeq: 0,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "1234567890",
	}); err != nil {
		t.Fatalf("seq 0: %v", err)
	}
	if err := buf.AppendChunk(viewsv1.StreamChunk{
		StreamID: "s-budget",
		ChunkSeq: 1,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "1234567890",
	}); !errors.Is(err, viewsv1.ErrStreamBudgetExceeded) {
		t.Fatalf("expected ErrStreamBudgetExceeded, got %v", err)
	}
	if got := buf.Metrics().BytesUsed; got != 10 {
		t.Fatalf("budget-exceeded chunk mutated bytesUsed: %d", got)
	}

	// Verify static DowngradeOversizeMarkdown handles empty and oversize content cleanly.
	if segs := DowngradeOversizeMarkdown("", 64); len(segs) != 0 {
		t.Fatalf("expected 0 segments for empty string, got %d", len(segs))
	}
	longBlob := fmt.Sprintf("Intro.\n\n%s\n\nOutro.", strings.Repeat("Z", 100))
	segs := DowngradeOversizeMarkdown(longBlob, 32)
	hasMD, hasPlain := false, false
	var staticJoined strings.Builder
	for _, seg := range segs {
		staticJoined.WriteString(seg.Text)
		if seg.Kind == SegmentMarkdown {
			hasMD = true
		}
		if seg.Kind == SegmentPlainDowngraded {
			hasPlain = true
			if len(seg.Text) > 32 {
				t.Fatalf("static downgraded chunk too large: %d > 32", len(seg.Text))
			}
		}
	}
	if !hasMD || !hasPlain {
		t.Fatalf("expected mixed markdown + plain downgraded segments, got %+v", segs)
	}
	if staticJoined.String() != longBlob {
		t.Fatalf("DowngradeOversizeMarkdown lost bytes: got %q, want %q", staticJoined.String(), longBlob)
	}
}

func joinSegments(segs []MarkdownSegment) string {
	var sb strings.Builder
	for _, seg := range segs {
		sb.WriteString(seg.Text)
	}
	return sb.String()
}

func TestStreamOversizeLosslessAndOrderingRegression(t *testing.T) {
	// Regression #1: small activeBlock (< maxBlock) followed by huge pendingLine (>= maxBlock)
	// without a newline must preserve EVERY byte in exact arrival order.
	const limit = 32
	buf, err := NewMarkdownStreamBuffer("s-order", viewsv1.StreamKindMarkdown, 4096, limit)
	if err != nil {
		t.Fatalf("NewMarkdownStreamBuffer: %v", err)
	}

	chunks := []viewsv1.StreamChunk{
		{StreamID: "s-order", ChunkSeq: 0, Kind: viewsv1.StreamKindMarkdown, Data: "FIRST_LINE\n"},
		// Huge single line without newline (>3x limit) triggers draining pendingLine while activeBlock < limit.
		{StreamID: "s-order", ChunkSeq: 1, Kind: viewsv1.StreamKindMarkdown, Data: "SECOND_" + strings.Repeat("B", 75)},
		// Continuation ending with newline + trailing backticks that must not falsely open/close a fence.
		{StreamID: "s-order", ChunkSeq: 2, Kind: viewsv1.StreamKindMarkdown, Data: "_END\n\n"},
		// Multi-line oversize fenced code block with non-multiple-of-limit remainder.
		{StreamID: "s-order", ChunkSeq: 3, Kind: viewsv1.StreamKindMarkdown, Data: "```txt\nline-1-abcdef\nline-2-ghijkl\nline-3-mnopqr\n```\n\n"},
		// Normal trailing paragraph + EOF.
		{StreamID: "s-order", ChunkSeq: 4, Kind: viewsv1.StreamKindMarkdown, Data: "TAIL_OK\n", EOF: true},
	}

	for _, ch := range chunks {
		if err := buf.AppendChunk(ch); err != nil {
			t.Fatalf("AppendChunk seq %d: %v", ch.ChunkSeq, err)
		}
		segs := buf.Segments()
		for _, seg := range segs {
			if seg.Kind == SegmentPlainDowngraded && len(seg.Text) > limit {
				t.Fatalf("seq %d: downgraded chunk length %d > %d", ch.ChunkSeq, len(seg.Text), limit)
			}
			if !utf8.ValidString(seg.Text) {
				t.Fatalf("seq %d: invalid UTF-8 in segment %q", ch.ChunkSeq, seg.Text)
			}
		}
		if got, want := joinSegments(segs), buf.RawText(); got != want {
			t.Fatalf("seq %d: byte loss or reordering!\ngot : %q\nwant: %q", ch.ChunkSeq, got, want)
		}
	}

	// Verify static DowngradeOversizeMarkdown is also strictly lossless on the full text.
	full := buf.RawText()
	staticSegs := DowngradeOversizeMarkdown(full, limit)
	if got := joinSegments(staticSegs); got != full {
		t.Fatalf("static DowngradeOversizeMarkdown mismatch:\ngot : %q\nwant: %q", got, full)
	}
}

func TestFormPatchSignalLockOrderingNoDeadlock(t *testing.T) {
	// Regression #2: reactive subscriber reading ctrl (acquiring ctrl.mu.RLock)
	// synchronously during a Form patch's signal update must NEVER deadlock.
	ctrl := NewViewController(testDarkTokens(), HostCallbacks{})
	if err := ctrl.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "form-lock",
		Kind:       viewsv1.KindForm,
		Title:      "Lock Safety",
		Revision:   1,
		Payload: mustJSON(t, viewsv1.FormSpec{
			FormID: "f-lock",
			Fields: []viewsv1.FormField{
				{ID: "epochs", Label: "Epochs", Kind: viewsv1.FieldNumber, DefaultValue: strPtr("10")},
				{ID: "fp16", Label: "FP16", Kind: viewsv1.FieldBoolean, DefaultValue: strPtr("false")},
			},
			SubmitActionID: "go",
		}),
	}); err != nil {
		t.Fatalf("ApplyEnvelope: %v", err)
	}

	observedRevs := make([]uint64, 0, 2)
	tt := ui.NewTester(func() {
		epochsSig := ctrl.formTextSignal("epochs")
		fp16Sig := ctrl.formBoolSignal("fp16")
		ui.Effect(func() {
			_ = epochsSig.Get()
			_ = fp16Sig.Get()
			// Acquires ctrl.mu.RLock(); would deadlock if sig.Set ran while ctrl.mu was held.
			observedRevs = append(observedRevs, ctrl.Revision())
		})
		HostView(HostViewProps{Controller: ctrl, Registry: DefaultRegistry()})
	}, 800, 600)
	tt.Frame()

	patch := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "form-lock",
		Kind:         viewsv1.KindForm,
		BaseRevision: 1,
		Revision:     2,
		Payload: mustJSON(t, viewsv1.FormSpec{
			FormID: "f-lock",
			Fields: []viewsv1.FormField{
				{ID: "epochs", Label: "Epochs", Kind: viewsv1.FieldNumber, DefaultValue: strPtr("25")},
				{ID: "fp16", Label: "FP16", Kind: viewsv1.FieldBoolean, DefaultValue: strPtr("true")},
			},
			SubmitActionID: "go",
		}),
	}
	if err := ctrl.ApplyPatch(patch); err != nil {
		t.Fatalf("ApplyPatch: %v", err)
	}
	tt.Frame()
	if ctrl.FormFieldValue("epochs") != "25" || ctrl.FormFieldValue("fp16") != "true" {
		t.Fatalf("unexpected form values after patch: epochs=%q fp16=%q",
			ctrl.FormFieldValue("epochs"), ctrl.FormFieldValue("fp16"))
	}
	if len(observedRevs) < 2 || observedRevs[len(observedRevs)-1] != 2 {
		t.Fatalf("expected reactive observer to see revision 2 without deadlock, got %v", observedRevs)
	}
	assertReactiveClean(t, tt)
}

func TestLazyMarkdownStreamAttachRendersInMountedHostView(t *testing.T) {
	// Regression #3: when a Markdown envelope omits StreamID and the first
	// AppendStreamChunk lazily creates c.stream, an already-mounted HostView
	// must re-render to bind markdown.Stream instead of staying stuck on empty.
	ctrl := NewViewController(testDarkTokens(), HostCallbacks{})
	if err := ctrl.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "md-lazy",
		Kind:       viewsv1.KindMarkdown,
		Title:      "Lazy Stream",
		Revision:   1,
		Payload:    mustJSON(t, viewsv1.MarkdownSpec{}),
	}); err != nil {
		t.Fatalf("ApplyEnvelope: %v", err)
	}

	tt := ui.NewTester(func() {
		HostView(HostViewProps{Controller: ctrl, Registry: DefaultRegistry()})
	}, 900, 600)
	tt.Frame()
	if !tt.HasText("Empty markdown document") {
		t.Fatalf("expected initial empty placeholder, texts=%v", tt.Texts())
	}

	if err := ctrl.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "lazy-1",
		ChunkSeq: 0,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "Hello lazy stream!",
	}); err != nil {
		t.Fatalf("AppendStreamChunk seq 0: %v", err)
	}
	tickAfterAttach := ctrl.renderTick.Peek()
	tt.Frame()
	if tt.HasText("Empty markdown document") {
		t.Fatalf("HostView stayed stuck on empty placeholder after lazy stream attach; texts=%v", tt.Texts())
	}
	// markdown.Stream reveals words incrementally across frames, so frame 1 shows at least the first word ("Hello").
	if !tt.HasText("Hello") {
		t.Fatalf("HostView did not render lazily attached stream text; texts=%v", tt.Texts())
	}
	if got := ctrl.StreamBuffer().MarkdownText(); got != "Hello lazy stream!" {
		t.Fatalf("StreamBuffer.MarkdownText() = %q, want %q", got, "Hello lazy stream!")
	}

	// Subsequent chunks must flow strictly through StreamBuffer without bumping renderTick or Revision.
	if err := ctrl.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "lazy-1",
		ChunkSeq: 1,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     " More tokens.",
		EOF:      true,
	}); err != nil {
		t.Fatalf("AppendStreamChunk seq 1: %v", err)
	}
	if ctrl.renderTick.Peek() != tickAfterAttach {
		t.Fatalf("subsequent chunk bumped renderTick: got %d, want %d", ctrl.renderTick.Peek(), tickAfterAttach)
	}
	if ctrl.Revision() != 1 {
		t.Fatalf("stream mutated view Revision: got %d, want 1", ctrl.Revision())
	}
	tt.Frame()
	assertReactiveClean(t, tt)
}

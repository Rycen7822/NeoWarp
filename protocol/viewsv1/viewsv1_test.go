package viewsv1

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

func TestAllViewKindsAndDraftOwnership(t *testing.T) {
	kinds := AllViewKinds()
	if len(kinds) != 8 {
		t.Fatalf("len(AllViewKinds()) = %d, want 8", len(kinds))
	}
	for _, k := range kinds {
		if !k.Valid() {
			t.Fatalf("kind %q reported invalid", k)
		}
		wantDraft := k == KindForm || k == KindEditor
		if k.OwnsLocalDraft() != wantDraft {
			t.Fatalf("kind %q OwnsLocalDraft() = %v, want %v", k, k.OwnsLocalDraft(), wantDraft)
		}
	}
	if ViewKind("WebView").Valid() {
		t.Fatal("WebView must never be a valid declarative view kind")
	}
}

func TestOptimisticLockAndDraftProtection(t *testing.T) {
	initial := ViewEnvelope{
		APIVersion: APIVersion,
		ViewID:     "form-exp-1",
		Kind:       KindForm,
		Title:      "Experiment",
		Revision:   1,
		Payload:    json.RawMessage(`{"formId":"f1","fields":[{"id":"lr","label":"LR","kind":"number"}],"submitActionId":"run"}`),
	}
	if err := initial.Validate(); err != nil {
		t.Fatalf("initial.Validate(): %v", err)
	}

	// Stale baseRevision is rejected with ErrStaleRevision.
	stalePatch := ViewPatch{
		APIVersion:   APIVersion,
		ViewID:       "form-exp-1",
		Kind:         KindForm,
		BaseRevision: 0,
		Revision:     1,
		Payload:      initial.Payload,
	}
	if _, err := ApplyPatch(initial, stalePatch, DraftState{}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("expected ErrStaleRevision, got %v", err)
	}

	// Patch attempting to overwrite a dirty Form field is rejected with ErrDraftProtected.
	overwriteForm := ViewPatch{
		APIVersion:   APIVersion,
		ViewID:       "form-exp-1",
		Kind:         KindForm,
		BaseRevision: 1,
		Revision:     2,
		Payload: json.RawMessage(
			`{"formId":"f1","fields":[{"id":"lr","label":"LR","kind":"number","defaultValue":"0.01"}],"submitActionId":"run"}`,
		),
	}
	dirtyDraft := DraftState{HasActiveDraft: true, DirtyFields: map[string]bool{"lr": true}}
	if _, err := ApplyPatch(initial, overwriteForm, dirtyDraft); !errors.Is(err, ErrDraftProtected) {
		t.Fatalf("expected ErrDraftProtected for dirty form field, got %v", err)
	}

	// Non-value metadata update (validationErrors only, defaultValue omitted) succeeds even with dirty draft.
	metaOnlyForm := ViewPatch{
		APIVersion:   APIVersion,
		ViewID:       "form-exp-1",
		Kind:         KindForm,
		BaseRevision: 1,
		Revision:     2,
		Payload: json.RawMessage(
			`{"formId":"f1","fields":[{"id":"lr","label":"LR","kind":"number"}],"submitActionId":"run","validationErrors":{"lr":"must be > 0"}}`,
		),
	}
	next, err := ApplyPatch(initial, metaOnlyForm, dirtyDraft)
	if err != nil {
		t.Fatalf("metadata-only form patch should pass: %v", err)
	}
	if next.Revision != 2 {
		t.Fatalf("next.Revision = %d, want 2", next.Revision)
	}

	// Editor draft protection: diagnostics-only patch succeeds, content overwrite fails.
	editorView := ViewEnvelope{
		APIVersion: APIVersion,
		ViewID:     "ed-notes",
		Kind:       KindEditor,
		Revision:   3,
		Payload:    json.RawMessage(`{"path":"notes.md","language":"markdown","initialContent":"# Draft"}`),
	}
	diagPatch := ViewPatch{
		APIVersion:   APIVersion,
		ViewID:       "ed-notes",
		Kind:         KindEditor,
		BaseRevision: 3,
		Revision:     4,
		Payload:      json.RawMessage(`{"path":"notes.md","diagnostics":[{"line":1,"severity":"warning","message":"check"}]}`),
	}
	if _, err := ApplyPatch(editorView, diagPatch, DraftState{HasActiveDraft: true}); err != nil {
		t.Fatalf("diagnostics-only editor patch should pass: %v", err)
	}
	overwriteEditor := ViewPatch{
		APIVersion:   APIVersion,
		ViewID:       "ed-notes",
		Kind:         KindEditor,
		BaseRevision: 3,
		Revision:     4,
		Payload:      json.RawMessage(`{"path":"notes.md","initialContent":"clobbered"}`),
	}
	if _, err := ApplyPatch(editorView, overwriteEditor, DraftState{HasActiveDraft: true}); !errors.Is(err, ErrDraftProtected) {
		t.Fatalf("expected ErrDraftProtected for active editor draft, got %v", err)
	}
}

func TestStreamCursorMonotonicAndBudget(t *testing.T) {
	cur, err := NewStreamCursor("stream-md-1", StreamKindMarkdown, 32)
	if err != nil {
		t.Fatalf("NewStreamCursor: %v", err)
	}

	if err := cur.Accept(StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 1,
		Kind:     StreamKindMarkdown,
		Data:     "out-of-order",
	}); !errors.Is(err, ErrStreamOutOfOrder) {
		t.Fatalf("expected ErrStreamOutOfOrder for initial seq 1, got %v", err)
	}
	if cur.NextSeq() != 0 || cur.BytesUsed() != 0 {
		t.Fatalf("rejected chunk mutated cursor: next=%d bytes=%d", cur.NextSeq(), cur.BytesUsed())
	}

	if err := cur.Accept(StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 0,
		Kind:     StreamKindMarkdown,
		Data:     "hello ",
	}); err != nil {
		t.Fatalf("Accept seq 0: %v", err)
	}

	// Duplicate seq 0 rejected.
	if err := cur.Accept(StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 0,
		Kind:     StreamKindMarkdown,
		Data:     "dup",
	}); !errors.Is(err, ErrStreamOutOfOrder) {
		t.Fatalf("expected ErrStreamOutOfOrder for duplicate seq 0, got %v", err)
	}

	// Over-budget chunk rejected without advancing cursor.
	if err := cur.Accept(StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 1,
		Kind:     StreamKindMarkdown,
		Data:     strings.Repeat("x", 30),
	}); !errors.Is(err, ErrStreamBudgetExceeded) {
		t.Fatalf("expected ErrStreamBudgetExceeded, got %v", err)
	}
	if cur.NextSeq() != 1 || cur.BytesUsed() != 6 {
		t.Fatalf("over-budget chunk mutated cursor: next=%d bytes=%d", cur.NextSeq(), cur.BytesUsed())
	}

	// Valid final EOF chunk closes stream.
	if err := cur.Accept(StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 1,
		Kind:     StreamKindMarkdown,
		Data:     "world",
		EOF:      true,
	}); err != nil {
		t.Fatalf("Accept seq 1 EOF: %v", err)
	}
	if !cur.Closed() || cur.NextSeq() != 2 || cur.BytesUsed() != 11 {
		t.Fatalf("unexpected final state: closed=%v next=%d bytes=%d", cur.Closed(), cur.NextSeq(), cur.BytesUsed())
	}

	// Post-EOF chunk rejected.
	if err := cur.Accept(StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 2,
		Kind:     StreamKindMarkdown,
		Data:     "late",
	}); !errors.Is(err, ErrStreamClosed) {
		t.Fatalf("expected ErrStreamClosed after EOF, got %v", err)
	}
}

func TestUnknownFieldTolerancePaginationAndChartBounds(t *testing.T) {
	// Forward compatibility: unknown JSON fields are silently ignored.
	rawEnvelope := `{
		"apiVersion": "1",
		"viewId": "tbl-runs",
		"kind": "Table",
		"revision": 4,
		"futureHeaderFlag": true,
		"payload": {
			"columns": [{"id": "loss", "label": "Loss", "numeric": true, "extraColMeta": 123}],
			"rows": [{"id": "r1", "cells": {"loss": "0.123"}}],
			"pagination": {"offset": 0, "limit": 50, "total": 200, "cursorHint": "opaque"},
			"unknownTableFeature": "ignored"
		}
	}`
	var env ViewEnvelope
	if err := json.Unmarshal([]byte(rawEnvelope), &env); err != nil {
		t.Fatalf("envelope unknown field tolerance failed: %v", err)
	}
	if err := env.Validate(); err != nil {
		t.Fatalf("env.Validate(): %v", err)
	}
	var tbl TableSpec
	if err := json.Unmarshal(env.Payload, &tbl); err != nil {
		t.Fatalf("table unknown field tolerance failed: %v", err)
	}
	if err := tbl.Pagination.Validate(); err != nil {
		t.Fatalf("valid pagination failed: %v", err)
	}
	if err := (PageInfo{Offset: 250, Limit: 50, Total: 200}).Validate(); !errors.Is(err, ErrInvalidPagination) {
		t.Fatalf("expected ErrInvalidPagination when offset > total, got %v", err)
	}
	if err := (PageInfo{Offset: 0, Limit: MaxTablePageLimit + 1, Total: 10}).Validate(); !errors.Is(err, ErrInvalidPagination) {
		t.Fatalf("expected ErrInvalidPagination when limit > max, got %v", err)
	}

	// ChartSpec restricts to line/bar/scatter and finite points.
	for _, ct := range AllChartTypes() {
		spec := ChartSpec{
			Type:  ct,
			XAxis: AxisSpec{Label: "step"},
			YAxis: AxisSpec{Label: "loss"},
			Series: []ChartSeries{{
				Name:   "baseline",
				Points: []ChartPoint{{X: 1, Y: 0.5}},
			}},
		}
		if err := spec.Validate(); err != nil {
			t.Fatalf("ChartSpec(%q).Validate(): %v", ct, err)
		}
	}
	if err := (ChartSpec{Type: ChartType("heatmap")}).Validate(); !errors.Is(err, ErrInvalidChartType) {
		t.Fatalf("expected ErrInvalidChartType for heatmap, got %v", err)
	}
	nanChart := ChartSpec{
		Type:   ChartLine,
		Series: []ChartSeries{{Name: "run", Points: []ChartPoint{{X: 0, Y: math.NaN()}}}},
	}
	if err := nanChart.Validate(); !errors.Is(err, ErrInvalidEnvelope) {
		t.Fatalf("expected error for NaN chart point, got %v", err)
	}
}

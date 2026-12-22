package protocol_test

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
)

func TestAllViewKindsAndDraftOwnership(t *testing.T) {
	kinds := viewsv1.AllViewKinds()
	if len(kinds) != 8 {
		t.Fatalf("len(AllViewKinds()) = %d, want 8", len(kinds))
	}
	for _, k := range kinds {
		if !k.Valid() {
			t.Fatalf("kind %q reported invalid", k)
		}
		wantDraft := k == viewsv1.KindForm || k == viewsv1.KindEditor
		if k.OwnsLocalDraft() != wantDraft {
			t.Fatalf("kind %q OwnsLocalDraft() = %v, want %v", k, k.OwnsLocalDraft(), wantDraft)
		}
	}
	if viewsv1.ViewKind("WebView").Valid() {
		t.Fatal("WebView must never be a valid declarative view kind")
	}
}

func TestOptimisticLockAndDraftProtection(t *testing.T) {
	initial := viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "form-exp-1",
		Kind:       viewsv1.KindForm,
		Title:      "Experiment",
		Revision:   1,
		Payload:    json.RawMessage(`{"formId":"f1","fields":[{"id":"lr","label":"LR","kind":"number"}],"submitActionId":"run"}`),
	}
	if err := initial.Validate(); err != nil {
		t.Fatalf("initial.Validate(): %v", err)
	}

	stalePatch := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "form-exp-1",
		Kind:         viewsv1.KindForm,
		BaseRevision: 0,
		Revision:     1,
		Payload:      initial.Payload,
	}
	if _, err := viewsv1.ApplyPatch(initial, stalePatch, viewsv1.DraftState{}); !errors.Is(err, viewsv1.ErrStaleRevision) {
		t.Fatalf("expected ErrStaleRevision, got %v", err)
	}

	overwriteForm := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "form-exp-1",
		Kind:         viewsv1.KindForm,
		BaseRevision: 1,
		Revision:     2,
		Payload: json.RawMessage(
			`{"formId":"f1","fields":[{"id":"lr","label":"LR","kind":"number","defaultValue":"0.01"}],"submitActionId":"run"}`,
		),
	}
	dirtyDraft := viewsv1.DraftState{HasActiveDraft: true, DirtyFields: map[string]bool{"lr": true}}
	if _, err := viewsv1.ApplyPatch(initial, overwriteForm, dirtyDraft); !errors.Is(err, viewsv1.ErrDraftProtected) {
		t.Fatalf("expected ErrDraftProtected for dirty form field, got %v", err)
	}

	metaOnlyForm := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "form-exp-1",
		Kind:         viewsv1.KindForm,
		BaseRevision: 1,
		Revision:     2,
		Payload: json.RawMessage(
			`{"formId":"f1","fields":[{"id":"lr","label":"LR","kind":"number"}],"submitActionId":"run","validationErrors":{"lr":"must be > 0"}}`,
		),
	}
	next, err := viewsv1.ApplyPatch(initial, metaOnlyForm, dirtyDraft)
	if err != nil {
		t.Fatalf("metadata-only form patch should pass: %v", err)
	}
	if next.Revision != 2 {
		t.Fatalf("next.Revision = %d, want 2", next.Revision)
	}

	editorView := viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "ed-notes",
		Kind:       viewsv1.KindEditor,
		Revision:   3,
		Payload:    json.RawMessage(`{"path":"notes.md","language":"markdown","initialContent":"# Draft"}`),
	}
	diagPatch := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "ed-notes",
		Kind:         viewsv1.KindEditor,
		BaseRevision: 3,
		Revision:     4,
		Payload:      json.RawMessage(`{"path":"notes.md","diagnostics":[{"line":1,"severity":"warning","message":"check"}]}`),
	}
	if _, err := viewsv1.ApplyPatch(editorView, diagPatch, viewsv1.DraftState{HasActiveDraft: true}); err != nil {
		t.Fatalf("diagnostics-only editor patch should pass: %v", err)
	}
	overwriteEditor := viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "ed-notes",
		Kind:         viewsv1.KindEditor,
		BaseRevision: 3,
		Revision:     4,
		Payload:      json.RawMessage(`{"path":"notes.md","initialContent":"clobbered"}`),
	}
	if _, err := viewsv1.ApplyPatch(
		editorView, overwriteEditor, viewsv1.DraftState{HasActiveDraft: true},
	); !errors.Is(err, viewsv1.ErrDraftProtected) {
		t.Fatalf("expected ErrDraftProtected for active editor draft, got %v", err)
	}
}

func TestStreamCursorMonotonicAndBudget(t *testing.T) {
	cur, err := viewsv1.NewStreamCursor("stream-md-1", viewsv1.StreamKindMarkdown, 32)
	if err != nil {
		t.Fatalf("NewStreamCursor: %v", err)
	}

	if err := cur.Accept(viewsv1.StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 1,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "out-of-order",
	}); !errors.Is(err, viewsv1.ErrStreamOutOfOrder) {
		t.Fatalf("expected ErrStreamOutOfOrder for initial seq 1, got %v", err)
	}
	if cur.NextSeq() != 0 || cur.BytesUsed() != 0 {
		t.Fatalf("rejected chunk mutated cursor: next=%d bytes=%d", cur.NextSeq(), cur.BytesUsed())
	}

	if err := cur.Accept(viewsv1.StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 0,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "hello ",
	}); err != nil {
		t.Fatalf("Accept seq 0: %v", err)
	}

	if err := cur.Accept(viewsv1.StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 0,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "dup",
	}); !errors.Is(err, viewsv1.ErrStreamOutOfOrder) {
		t.Fatalf("expected ErrStreamOutOfOrder for duplicate seq 0, got %v", err)
	}

	if err := cur.Accept(viewsv1.StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 1,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     strings.Repeat("x", 30),
	}); !errors.Is(err, viewsv1.ErrStreamBudgetExceeded) {
		t.Fatalf("expected ErrStreamBudgetExceeded, got %v", err)
	}
	if cur.NextSeq() != 1 || cur.BytesUsed() != 6 {
		t.Fatalf("over-budget chunk mutated cursor: next=%d bytes=%d", cur.NextSeq(), cur.BytesUsed())
	}

	if err := cur.Accept(viewsv1.StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 1,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "world",
		EOF:      true,
	}); err != nil {
		t.Fatalf("Accept seq 1 EOF: %v", err)
	}
	if !cur.Closed() || cur.NextSeq() != 2 || cur.BytesUsed() != 11 {
		t.Fatalf("unexpected final state: closed=%v next=%d bytes=%d", cur.Closed(), cur.NextSeq(), cur.BytesUsed())
	}

	if err := cur.Accept(viewsv1.StreamChunk{
		StreamID: "stream-md-1",
		ChunkSeq: 2,
		Kind:     viewsv1.StreamKindMarkdown,
		Data:     "late",
	}); !errors.Is(err, viewsv1.ErrStreamClosed) {
		t.Fatalf("expected ErrStreamClosed after EOF, got %v", err)
	}
}

func TestUnknownFieldTolerancePaginationAndChartBounds(t *testing.T) {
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
	var env viewsv1.ViewEnvelope
	if err := json.Unmarshal([]byte(rawEnvelope), &env); err != nil {
		t.Fatalf("envelope unknown field tolerance failed: %v", err)
	}
	if err := env.Validate(); err != nil {
		t.Fatalf("env.Validate(): %v", err)
	}
	var tbl viewsv1.TableSpec
	if err := json.Unmarshal(env.Payload, &tbl); err != nil {
		t.Fatalf("table unknown field tolerance failed: %v", err)
	}
	if err := tbl.Pagination.Validate(); err != nil {
		t.Fatalf("valid pagination failed: %v", err)
	}
	if err := (viewsv1.PageInfo{Offset: 250, Limit: 50, Total: 200}).Validate(); !errors.Is(err, viewsv1.ErrInvalidPagination) {
		t.Fatalf("expected ErrInvalidPagination when offset > total, got %v", err)
	}
	overLimit := viewsv1.PageInfo{Offset: 0, Limit: viewsv1.MaxTablePageLimit + 1, Total: 10}
	if err := overLimit.Validate(); !errors.Is(err, viewsv1.ErrInvalidPagination) {
		t.Fatalf("expected ErrInvalidPagination when limit > max, got %v", err)
	}

	allTypes := viewsv1.AllChartTypes()
	if len(allTypes) != 13 {
		t.Fatalf("len(AllChartTypes()) = %d, want 13", len(allTypes))
	}
	for _, ct := range allTypes {
		if !ct.Valid() {
			t.Fatalf("ChartType(%q).Valid() = false, want true", ct)
		}
		spec := viewsv1.ChartSpec{
			Type:  ct,
			XAxis: viewsv1.AxisSpec{Label: "step"},
			YAxis: viewsv1.AxisSpec{Label: "loss"},
			Series: []viewsv1.ChartSeries{{
				Name:   "baseline",
				Points: []viewsv1.ChartPoint{{X: 1, Y: 0.5}},
			}},
		}
		if err := spec.Validate(); err != nil {
			t.Fatalf("ChartSpec(%q).Validate(): %v", ct, err)
		}
	}
	if err := (viewsv1.ChartSpec{Type: viewsv1.ChartType("3d_surface")}).Validate(); !errors.Is(err, viewsv1.ErrInvalidChartType) {
		t.Fatalf("expected ErrInvalidChartType for 3d_surface, got %v", err)
	}
	nanChart := viewsv1.ChartSpec{
		Type:   viewsv1.ChartLine,
		Series: []viewsv1.ChartSeries{{Name: "run", Points: []viewsv1.ChartPoint{{X: 0, Y: math.NaN()}}}},
	}
	if err := nanChart.Validate(); !errors.Is(err, viewsv1.ErrInvalidEnvelope) {
		t.Fatalf("expected error for NaN chart point, got %v", err)
	}
}

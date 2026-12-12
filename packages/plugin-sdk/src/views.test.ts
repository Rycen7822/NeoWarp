import assert from "node:assert/strict";
import test from "node:test";
import {
  ALL_CHART_TYPES,
  ALL_VIEW_KINDS,
  applyViewPatch,
  buildChartView,
  buildEditorView,
  buildFormView,
  buildTableView,
  createViewPatch,
  DraftProtectedError,
  ownsLocalDraft,
  StaleRevisionError,
  StreamBudgetError,
  StreamSequenceError,
  StreamSequencer,
  StreamValidator,
  validateChartSpec,
  type ChartSpec,
} from "./index.ts";

test("declarative view builders enforce optimistic revisions and draft ownership", () => {
  assert.equal(ALL_VIEW_KINDS.length, 8);
  assert.equal(ownsLocalDraft("Form"), true);
  assert.equal(ownsLocalDraft("Editor"), true);
  assert.equal(ownsLocalDraft("Table"), false);

  const form = buildFormView(
    "form-1",
    {
      formId: "f1",
      fields: [{ id: "lr", label: "Learning Rate", kind: "number" }],
      submitActionId: "submit.run",
    },
    "Experiment Form",
  );
  assert.equal(form.revision, 1);

  const patch = createViewPatch(form, {
    formId: "f1",
    fields: [{ id: "lr", label: "Learning Rate", kind: "number", defaultValue: "0.001" }],
    submitActionId: "submit.run",
  });
  assert.equal(patch.baseRevision, 1);
  assert.equal(patch.revision, 2);

  // Dirty form field cannot be overwritten by a patch.
  assert.throws(
    () => applyViewPatch(form, patch, { hasActiveDraft: true, dirtyFields: new Set(["lr"]) }),
    DraftProtectedError,
  );

  // Clean draft applies cleanly and bumps revision.
  const updated = applyViewPatch(form, patch);
  assert.equal(updated.revision, 2);

  // Re-applying patch against revision 2 triggers StaleRevisionError.
  assert.throws(() => applyViewPatch(updated, patch), StaleRevisionError);

  // Editor active draft blocks initialContent overwrite, permits diagnostic-only patch.
  const editor = buildEditorView("ed-1", {
    path: "notes.md",
    language: "markdown",
    initialContent: "# Note",
  });
  const diagPatch = createViewPatch(editor, {
    path: "notes.md",
    diagnostics: [{ line: 1, severity: "info", message: "ok" }],
  });
  const edNext = applyViewPatch(editor, diagPatch, { hasActiveDraft: true });
  assert.equal(edNext.revision, 2);

  const overwritePatch = createViewPatch(edNext, {
    path: "notes.md",
    initialContent: "clobbered",
  });
  assert.throws(
    () => applyViewPatch(edNext, overwritePatch, { hasActiveDraft: true }),
    DraftProtectedError,
  );
});

test("table pagination and native chart boundaries validate strictly", () => {
  const table = buildTableView("tbl-1", {
    columns: [{ id: "acc", label: "Accuracy", numeric: true }],
    rows: [{ id: "run-1", cells: { acc: "0.942" } }],
    pagination: { offset: 0, limit: 50, total: 100 },
  });
  assert.equal(table.payload.pagination.total, 100);

  assert.throws(() =>
    buildTableView("tbl-bad", {
      columns: [],
      rows: [],
      pagination: { offset: 200, limit: 50, total: 100 },
    }),
  );

  assert.deepEqual(ALL_CHART_TYPES, ["line", "bar", "scatter"]);
  const chart = buildChartView("ch-1", {
    type: "line",
    xAxis: { label: "epoch" },
    yAxis: { label: "loss" },
    series: [{ name: "baseline", points: [{ x: 1, y: 0.42 }] }],
  });
  assert.equal(chart.payload.type, "line");

  assert.throws(() =>
    validateChartSpec({
      type: "heatmap" as ChartSpec["type"],
      xAxis: { label: "x" },
      yAxis: { label: "y" },
      series: [],
    }),
  );
});

test("StreamSequencer and StreamValidator enforce monotonic chunkSeq and byte budget", () => {
  const seq = new StreamSequencer("s-md-1", "markdown", 16);
  const val = new StreamValidator("s-md-1", "markdown", 16);

  const c0 = seq.next("hello ");
  const c1 = seq.next("world", true);
  assert.equal(c0.chunkSeq, 0);
  assert.equal(c1.chunkSeq, 1);
  assert.equal("baseRevision" in c0, false);

  // Out-of-order rejected without advancing validator.
  assert.throws(() => val.accept(c1), StreamSequenceError);
  assert.equal(val.nextSeq, 0);

  val.accept(c0);
  val.accept(c1);
  assert.equal(val.isClosed, true);
  assert.equal(val.totalBytes, 11);

  // Post-EOF emit rejected.
  assert.throws(() => seq.next("after-eof"));

  // Byte budget overflow rejected.
  const tight = new StreamSequencer("s-log-1", "log", 8);
  assert.throws(() => tight.next("0123456789"), StreamBudgetError);
});

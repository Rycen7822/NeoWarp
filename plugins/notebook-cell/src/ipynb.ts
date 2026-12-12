import {
  ALL_CELL_KINDS,
  MAX_NOTEBOOK_BYTES,
  MAX_NOTEBOOK_CELLS,
  NotebookValidationError,
  type CellKind,
  type CellOutput,
  type ExternalJupyterHandoff,
  type NotebookCell,
  type NotebookDocument,
  type RawIpynbCell,
  type RawIpynbDocument,
  type RawIpynbOutput,
} from "./types.ts";
import {
  sanitizeRawOutputs,
  validateCellOutput,
  validateSafeNotebookPath,
} from "./security.ts";

const CELL_KIND_SET: ReadonlySet<string> = new Set(ALL_CELL_KINDS);

export interface ParsedNotebookResult {
  readonly document: NotebookDocument;
  readonly handoffs: readonly ExternalJupyterHandoff[];
  readonly blockedMimeTypes: readonly string[];
}

function joinSource(source: unknown): string {
  if (typeof source === "string") {
    return source;
  }
  if (Array.isArray(source)) {
    return source.map((line) => (typeof line === "string" ? line : String(line))).join("");
  }
  return "";
}

function splitSourceLines(source: string): string[] {
  if (source.length === 0) {
    return [];
  }
  const lines = source.split("\n");
  return lines.map((line, idx) => (idx < lines.length - 1 ? `${line}\n` : line));
}

function extractKernelSpecName(metadata: Readonly<Record<string, unknown>>): string | undefined {
  const kernelspec = metadata["kernelspec"];
  if (typeof kernelspec === "object" && kernelspec !== null) {
    const name = (kernelspec as Record<string, unknown>)["name"];
    if (typeof name === "string" && name.trim().length > 0) {
      return name.trim();
    }
  }
  return undefined;
}

export function parseIpynb(
  rawJson: string,
  notebookPath: string,
): ParsedNotebookResult {
  validateSafeNotebookPath(notebookPath);
  const byteSize = Buffer.byteLength(rawJson, "utf8");
  if (byteSize > MAX_NOTEBOOK_BYTES) {
    throw new NotebookValidationError(
      "NOTEBOOK_TOO_LARGE",
      `notebook size ${byteSize} exceeds limit ${MAX_NOTEBOOK_BYTES}`,
    );
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(rawJson);
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    throw new NotebookValidationError("INVALID_JSON", `invalid .ipynb JSON: ${msg}`);
  }
  if (typeof parsed !== "object" || parsed === null) {
    throw new NotebookValidationError("INVALID_IPYNB", "notebook root must be an object");
  }
  const doc = parsed as Partial<RawIpynbDocument>;
  if (typeof doc.nbformat !== "number" || !Number.isInteger(doc.nbformat) || doc.nbformat < 4) {
    throw new NotebookValidationError(
      "UNSUPPORTED_NBFORMAT",
      `nbformat must be >= 4, got ${String(doc.nbformat)}`,
    );
  }
  if (!Array.isArray(doc.cells)) {
    throw new NotebookValidationError("INVALID_IPYNB", "notebook cells must be an array");
  }
  if (doc.cells.length > MAX_NOTEBOOK_CELLS) {
    throw new NotebookValidationError(
      "TOO_MANY_CELLS",
      `notebook cell count ${doc.cells.length} exceeds ${MAX_NOTEBOOK_CELLS}`,
    );
  }

  const metadata: Record<string, unknown> =
    typeof doc.metadata === "object" && doc.metadata !== null
      ? { ...(doc.metadata as Record<string, unknown>) }
      : {};
  const kernelSpecName = extractKernelSpecName(metadata);

  const cells: NotebookCell[] = [];
  const allHandoffs: ExternalJupyterHandoff[] = [];
  const allBlocked: string[] = [];
  const seenIds = new Set<string>();

  for (let i = 0; i < doc.cells.length; i += 1) {
    const rawCell = doc.cells[i];
    if (typeof rawCell !== "object" || rawCell === null) {
      throw new NotebookValidationError("INVALID_CELL", `cell[${i}] must be an object`);
    }
    const kind = rawCell.cell_type;
    if (typeof kind !== "string" || !CELL_KIND_SET.has(kind)) {
      throw new NotebookValidationError(
        "INVALID_CELL",
        `cell[${i}] unsupported cell_type: ${String(kind)}`,
      );
    }
    let cellId =
      typeof rawCell.id === "string" && rawCell.id.trim().length > 0
        ? rawCell.id.trim()
        : `cell-${i + 1}`;
    while (seenIds.has(cellId)) {
      cellId = `${cellId}-${i + 1}`;
    }
    seenIds.add(cellId);

    const cellMeta =
      typeof rawCell.metadata === "object" && rawCell.metadata !== null
        ? { ...(rawCell.metadata as Record<string, unknown>) }
        : {};

    const rawOutputs = Array.isArray(rawCell.outputs) ? rawCell.outputs : [];
    const sanitizeOpts: {
      notebookPath: string;
      cellId: string;
      kernelSpecName?: string;
    } = {
      notebookPath,
      cellId,
    };
    if (kernelSpecName !== undefined) {
      sanitizeOpts.kernelSpecName = kernelSpecName;
    }
    const sanitized = sanitizeRawOutputs(rawOutputs, sanitizeOpts);
    allHandoffs.push(...sanitized.handoffs);
    allBlocked.push(...sanitized.blockedMimeTypes);

    const cell: {
      cell_id: string;
      kind: CellKind;
      source: string;
      execution_count?: number;
      metadata?: Readonly<Record<string, unknown>>;
      outputs?: readonly CellOutput[];
    } = {
      cell_id: cellId,
      kind: kind as CellKind,
      source: joinSource(rawCell.source),
      metadata: cellMeta,
    };
    if (
      typeof rawCell.execution_count === "number" &&
      Number.isInteger(rawCell.execution_count) &&
      rawCell.execution_count >= 0
    ) {
      cell.execution_count = rawCell.execution_count;
    }
    if (sanitized.outputs.length > 0) {
      cell.outputs = sanitized.outputs;
    }
    cells.push(cell);
  }

  return {
    document: {
      path: notebookPath,
      nbformat: doc.nbformat,
      nbformat_minor:
        typeof doc.nbformat_minor === "number" && Number.isInteger(doc.nbformat_minor)
          ? doc.nbformat_minor
          : 5,
      metadata,
      cells,
    },
    handoffs: allHandoffs,
    blockedMimeTypes: [...new Set(allBlocked)].sort(),
  };
}

function serializeOutput(out: CellOutput): RawIpynbOutput {
  validateCellOutput(out);
  if (out.kind === "stream") {
    return {
      output_type: "stream",
      name: out.stream_name ?? "stdout",
      text: splitSourceLines(out.text ?? ""),
    };
  }
  if (out.kind === "error") {
    return {
      output_type: "error",
      ename: out.error_trace?.ename ?? "Error",
      evalue: out.error_trace?.evalue ?? (out.text ?? ""),
      traceback: out.error_trace?.traceback ?? [],
    };
  }
  if (out.kind === "structured_json") {
    return {
      output_type: "display_data",
      data: { "application/json": out.json_data ?? null },
      metadata: {},
    };
  }
  if (out.kind === "artifact_image" && out.mime_type === "image/png") {
    return {
      output_type: "display_data",
      data: { "image/png": out.data_base64 ?? "" },
      metadata: {},
    };
  }
  if (out.kind === "artifact_image" && out.mime_type === "image/svg+xml") {
    return {
      output_type: "display_data",
      data: { "image/svg+xml": splitSourceLines(out.text ?? "") },
      metadata: {},
    };
  }
  const mime = out.mime_type ?? "text/plain";
  return {
    output_type: "display_data",
    data: { [mime]: splitSourceLines(out.text ?? "") },
    metadata: {},
  };
}

export function serializeIpynb(doc: NotebookDocument): string {
  validateSafeNotebookPath(doc.path);
  const rawCells: RawIpynbCell[] = doc.cells.map((cell) => {
    const base: {
      id: string;
      cell_type: CellKind;
      metadata: Readonly<Record<string, unknown>>;
      source: string[];
      execution_count?: number | null;
      outputs?: RawIpynbOutput[];
    } = {
      id: cell.cell_id,
      cell_type: cell.kind,
      metadata: cell.metadata ?? {},
      source: splitSourceLines(cell.source),
    };
    if (cell.kind === "code") {
      base.execution_count = cell.execution_count ?? null;
      base.outputs = (cell.outputs ?? []).map(serializeOutput);
    }
    return base;
  });

  const payload: RawIpynbDocument = {
    nbformat: doc.nbformat,
    nbformat_minor: doc.nbformat_minor,
    metadata: doc.metadata,
    cells: rawCells,
  };
  return `${JSON.stringify(payload, null, 2)}\n`;
}

export function updateCellSource(
  doc: NotebookDocument,
  cellId: string,
  source: string,
): NotebookDocument {
  let found = false;
  const cells = doc.cells.map((cell) => {
    if (cell.cell_id !== cellId) {
      return cell;
    }
    found = true;
    return { ...cell, source };
  });
  if (!found) {
    throw new NotebookValidationError("CELL_NOT_FOUND", `cell not found: ${cellId}`);
  }
  return { ...doc, cells };
}

export function insertCell(
  doc: NotebookDocument,
  cell: NotebookCell,
  index?: number,
): NotebookDocument {
  if (cell.cell_id.trim().length === 0) {
    throw new NotebookValidationError("INVALID_CELL", "cell_id is required");
  }
  if (!CELL_KIND_SET.has(cell.kind)) {
    throw new NotebookValidationError("INVALID_CELL", `invalid cell kind: ${cell.kind}`);
  }
  if (doc.cells.some((c) => c.cell_id === cell.cell_id)) {
    throw new NotebookValidationError("DUPLICATE_CELL", `duplicate cell_id: ${cell.cell_id}`);
  }
  if (doc.cells.length + 1 > MAX_NOTEBOOK_CELLS) {
    throw new NotebookValidationError("TOO_MANY_CELLS", "notebook cell limit exceeded");
  }
  for (const out of cell.outputs ?? []) {
    validateCellOutput(out);
  }
  const next = [...doc.cells];
  const targetIdx =
    index === undefined ? next.length : Math.max(0, Math.min(index, next.length));
  next.splice(targetIdx, 0, cell);
  return { ...doc, cells: next };
}

export function deleteCell(doc: NotebookDocument, cellId: string): NotebookDocument {
  const next = doc.cells.filter((cell) => cell.cell_id !== cellId);
  if (next.length === doc.cells.length) {
    throw new NotebookValidationError("CELL_NOT_FOUND", `cell not found: ${cellId}`);
  }
  return { ...doc, cells: next };
}

export function applyCellExecutionResult(
  doc: NotebookDocument,
  cellId: string,
  executionCount: number,
  outputs: readonly CellOutput[],
): NotebookDocument {
  for (const out of outputs) {
    validateCellOutput(out);
  }
  let found = false;
  const cells = doc.cells.map((cell) => {
    if (cell.cell_id !== cellId) {
      return cell;
    }
    found = true;
    return { ...cell, execution_count: executionCount, outputs };
  });
  if (!found) {
    throw new NotebookValidationError("CELL_NOT_FOUND", `cell not found: ${cellId}`);
  }
  return { ...doc, cells };
}

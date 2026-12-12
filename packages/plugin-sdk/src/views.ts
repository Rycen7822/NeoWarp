import { PLUGIN_API_VERSION, type PluginApiVersion } from "./rpc.ts";

export const LOCAL_INPUT_OWNER = "go_host" as const;
export const DEFAULT_STREAM_MAX_BYTES = 8 * 1024 * 1024;
export const MAX_STREAM_CHUNK_BYTES = 256 * 1024;
export const DEFAULT_TABLE_PAGE_LIMIT = 100;
export const MAX_TABLE_PAGE_LIMIT = 1000;

export const ALL_VIEW_KINDS = [
  "Tree",
  "Table",
  "Form",
  "Markdown",
  "Diff",
  "Editor",
  "Chart",
  "Artifact",
] as const;

export type DeclarativeViewKind = (typeof ALL_VIEW_KINDS)[number];

const VIEW_KIND_SET: ReadonlySet<string> = new Set(ALL_VIEW_KINDS);

export function isDeclarativeViewKind(value: unknown): value is DeclarativeViewKind {
  return typeof value === "string" && VIEW_KIND_SET.has(value);
}

/**
 * Form and Editor focus, cursor, selection, and uncommitted drafts are owned
 * strictly by the Go host (ADE §5.3 rule 1).
 */
export function ownsLocalDraft(kind: DeclarativeViewKind): boolean {
  return kind === "Form" || kind === "Editor";
}

export type ViewStatus = "ready" | "degraded" | "timed_out" | "crashed";

export interface FallbackControls {
  readonly status: ViewStatus;
  readonly canRetry: boolean;
  readonly canForceStop: boolean;
  readonly reason?: string;
}

export interface TreeNode {
  readonly id: string;
  readonly label: string;
  readonly detail?: string;
  readonly icon?: string;
  readonly expandable?: boolean;
  readonly expanded?: boolean;
  readonly actionId?: string;
  readonly children?: readonly TreeNode[];
}

export interface TreeSpec {
  readonly nodes: readonly TreeNode[];
}

export interface PageInfo {
  readonly offset: number;
  readonly limit: number;
  readonly total: number;
}

export interface PageRequest {
  readonly offset: number;
  readonly limit: number;
}

export interface TableColumn {
  readonly id: string;
  readonly label: string;
  readonly numeric?: boolean;
  readonly widthPx?: number;
}

export interface TableRow {
  readonly id: string;
  readonly cells: Readonly<Record<string, string>>;
  readonly actionId?: string;
}

export interface TableSpec {
  readonly columns: readonly TableColumn[];
  readonly rows: readonly TableRow[];
  readonly pagination: PageInfo;
  readonly sortBy?: string;
  readonly sortDesc?: boolean;
}

export type FormFieldKind = "text" | "multiline" | "number" | "boolean" | "select";

export interface FormField {
  readonly id: string;
  readonly label: string;
  readonly kind: FormFieldKind;
  readonly defaultValue?: string;
  readonly placeholder?: string;
  readonly required?: boolean;
  readonly readOnly?: boolean;
  readonly options?: readonly string[];
}

export interface FormSpec {
  readonly formId: string;
  readonly fields: readonly FormField[];
  readonly submitLabel?: string;
  readonly submitActionId: string;
  readonly cancelActionId?: string;
  readonly validationErrors?: Readonly<Record<string, string>>;
}

export interface MarkdownSpec {
  readonly content: string;
  readonly streamId?: string;
  readonly maxParagraphBytes?: number;
}

export interface DiffSpec {
  readonly path: string;
  readonly baseLabel?: string;
  readonly headLabel?: string;
  readonly unifiedDiff: string;
  readonly additions: number;
  readonly deletions: number;
  readonly truncated?: boolean;
}

export interface EditorDiagnostic {
  readonly line: number;
  readonly column?: number;
  readonly severity: string;
  readonly message: string;
}

export interface EditorSpec {
  readonly path: string;
  readonly language?: string;
  readonly initialContent?: string;
  readonly readOnly?: boolean;
  readonly diagnostics?: readonly EditorDiagnostic[];
}

export const ALL_CHART_TYPES = ["line", "bar", "scatter"] as const;
export type ChartType = (typeof ALL_CHART_TYPES)[number];

export interface AxisSpec {
  readonly label: string;
  readonly unit?: string;
}

export interface ChartPoint {
  readonly x: number;
  readonly y: number;
  readonly label?: string;
}

export interface ChartSeries {
  readonly name: string;
  readonly runId?: string;
  readonly points: readonly ChartPoint[];
}

export interface ChartSpec {
  readonly type: ChartType;
  readonly title?: string;
  readonly xAxis: AxisSpec;
  readonly yAxis: AxisSpec;
  readonly series: readonly ChartSeries[];
}

export type ArtifactKind = "image" | "svg" | "text" | "json" | "log" | "binary";

export interface ArtifactSpec {
  readonly artifactId: string;
  readonly title?: string;
  readonly kind: ArtifactKind;
  readonly mimeType: string;
  readonly path: string;
  readonly sha256?: string;
  readonly sizeBytes: number;
  readonly runId?: string;
}

export interface ViewPayloadMap {
  readonly Tree: TreeSpec;
  readonly Table: TableSpec;
  readonly Form: FormSpec;
  readonly Markdown: MarkdownSpec;
  readonly Diff: DiffSpec;
  readonly Editor: EditorSpec;
  readonly Chart: ChartSpec;
  readonly Artifact: ArtifactSpec;
}

export interface ViewEnvelope<K extends DeclarativeViewKind = DeclarativeViewKind> {
  readonly apiVersion: PluginApiVersion;
  readonly viewId: string;
  readonly kind: K;
  readonly title?: string;
  readonly revision: number;
  readonly readOnly?: boolean;
  readonly payload: ViewPayloadMap[K];
}

export interface ViewPatch<K extends DeclarativeViewKind = DeclarativeViewKind> {
  readonly apiVersion: PluginApiVersion;
  readonly viewId: string;
  readonly kind: K;
  readonly baseRevision: number;
  readonly revision: number;
  readonly title?: string;
  readonly payload: ViewPayloadMap[K];
}

export interface ViewDraftState {
  readonly hasActiveDraft?: boolean;
  readonly dirtyFields?: ReadonlySet<string>;
}

export class StaleRevisionError extends Error {
  readonly baseRevision: number;
  readonly currentRevision: number;

  constructor(baseRevision: number, currentRevision: number) {
    super(`stale baseRevision ${baseRevision}; current revision is ${currentRevision}`);
    this.name = "StaleRevisionError";
    this.baseRevision = baseRevision;
    this.currentRevision = currentRevision;
  }
}

export class DraftProtectedError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "DraftProtectedError";
  }
}

export class StreamSequenceError extends Error {
  readonly expectedSeq: number;
  readonly actualSeq: number;

  constructor(actualSeq: number, expectedSeq: number) {
    super(`stream chunk out of order: got ${actualSeq}, expected ${expectedSeq}`);
    this.name = "StreamSequenceError";
    this.actualSeq = actualSeq;
    this.expectedSeq = expectedSeq;
  }
}

export class StreamBudgetError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "StreamBudgetError";
  }
}

export function validatePageInfo(page: PageInfo): void {
  if (!Number.isInteger(page.offset) || page.offset < 0) {
    throw new RangeError(`invalid table offset: ${page.offset}`);
  }
  if (!Number.isInteger(page.limit) || page.limit <= 0 || page.limit > MAX_TABLE_PAGE_LIMIT) {
    throw new RangeError(`invalid table limit: ${page.limit}`);
  }
  if (!Number.isInteger(page.total) || page.total < 0) {
    throw new RangeError(`invalid table total: ${page.total}`);
  }
  if (page.total > 0 && page.offset > page.total) {
    throw new RangeError(`table offset ${page.offset} exceeds total ${page.total}`);
  }
}

export function validateChartSpec(spec: ChartSpec): void {
  if (!ALL_CHART_TYPES.includes(spec.type)) {
    throw new RangeError(`unsupported chart type: ${String(spec.type)}`);
  }
  for (const series of spec.series) {
    if (series.name.trim().length === 0) {
      throw new RangeError("chart series name is required");
    }
    for (const pt of series.points) {
      if (!Number.isFinite(pt.x) || !Number.isFinite(pt.y)) {
        throw new RangeError(`chart point must be finite in series "${series.name}"`);
      }
    }
  }
}

export function createViewEnvelope<K extends DeclarativeViewKind>(opts: {
  readonly viewId: string;
  readonly kind: K;
  readonly payload: ViewPayloadMap[K];
  readonly revision?: number;
  readonly title?: string;
  readonly readOnly?: boolean;
}): ViewEnvelope<K> {
  if (opts.viewId.trim().length === 0) {
    throw new RangeError("viewId is required");
  }
  const revision = opts.revision ?? 1;
  if (!Number.isInteger(revision) || revision < 1) {
    throw new RangeError(`snapshot revision must be >= 1, got ${revision}`);
  }
  if (opts.kind === "Table") {
    validatePageInfo((opts.payload as TableSpec).pagination);
  } else if (opts.kind === "Chart") {
    validateChartSpec(opts.payload as ChartSpec);
  }
  const env: {
    apiVersion: PluginApiVersion;
    viewId: string;
    kind: K;
    revision: number;
    payload: ViewPayloadMap[K];
    title?: string;
    readOnly?: boolean;
  } = {
    apiVersion: PLUGIN_API_VERSION,
    viewId: opts.viewId,
    kind: opts.kind,
    revision,
    payload: opts.payload,
  };
  if (opts.title !== undefined) {
    env.title = opts.title;
  }
  if (opts.readOnly !== undefined) {
    env.readOnly = opts.readOnly;
  }
  return env;
}

export function createViewPatch<K extends DeclarativeViewKind>(
  current: Pick<ViewEnvelope<K>, "viewId" | "kind" | "revision">,
  payload: ViewPayloadMap[K],
  title?: string,
): ViewPatch<K> {
  if (current.kind === "Table") {
    validatePageInfo((payload as TableSpec).pagination);
  } else if (current.kind === "Chart") {
    validateChartSpec(payload as ChartSpec);
  }
  const patch: {
    apiVersion: PluginApiVersion;
    viewId: string;
    kind: K;
    baseRevision: number;
    revision: number;
    payload: ViewPayloadMap[K];
    title?: string;
  } = {
    apiVersion: PLUGIN_API_VERSION,
    viewId: current.viewId,
    kind: current.kind,
    baseRevision: current.revision,
    revision: current.revision + 1,
    payload,
  };
  if (title !== undefined) {
    patch.title = title;
  }
  return patch;
}

export function applyViewPatch<K extends DeclarativeViewKind>(
  current: ViewEnvelope<K>,
  patch: ViewPatch<K>,
  draft: ViewDraftState = {},
): ViewEnvelope<K> {
  if (patch.viewId !== current.viewId || patch.kind !== current.kind) {
    throw new RangeError(`patch target (${patch.viewId}/${patch.kind}) mismatches view`);
  }
  if (patch.baseRevision !== current.revision) {
    throw new StaleRevisionError(patch.baseRevision, current.revision);
  }
  if (patch.revision !== patch.baseRevision + 1) {
    throw new RangeError(`invalid revision progression: ${patch.baseRevision} -> ${patch.revision}`);
  }
  if (patch.kind === "Editor" && draft.hasActiveDraft) {
    const ed = patch.payload as EditorSpec;
    if (ed.initialContent !== undefined) {
      throw new DraftProtectedError("editor patch cannot overwrite active Go-owned draft");
    }
  }
  if (patch.kind === "Form" && (draft.hasActiveDraft || (draft.dirtyFields?.size ?? 0) > 0)) {
    const form = patch.payload as FormSpec;
    for (const field of form.fields) {
      const dirty =
        draft.dirtyFields !== undefined && draft.dirtyFields.size > 0
          ? draft.dirtyFields.has(field.id)
          : Boolean(draft.hasActiveDraft);
      if (dirty && field.defaultValue !== undefined) {
        throw new DraftProtectedError(`form patch cannot overwrite dirty field "${field.id}"`);
      }
    }
  }
  const next: {
    apiVersion: PluginApiVersion;
    viewId: string;
    kind: K;
    revision: number;
    payload: ViewPayloadMap[K];
    title?: string;
    readOnly?: boolean;
  } = {
    apiVersion: current.apiVersion,
    viewId: current.viewId,
    kind: current.kind,
    revision: patch.revision,
    payload: patch.payload,
  };
  const nextTitle = patch.title ?? current.title;
  if (nextTitle !== undefined) {
    next.title = nextTitle;
  }
  if (current.readOnly !== undefined) {
    next.readOnly = current.readOnly;
  }
  return next;
}

export const buildTreeView = (viewId: string, payload: TreeSpec, title?: string) =>
  createViewEnvelope(
    title === undefined ? { viewId, kind: "Tree", payload } : { viewId, kind: "Tree", payload, title },
  );

export const buildTableView = (viewId: string, payload: TableSpec, title?: string) =>
  createViewEnvelope(
    title === undefined ? { viewId, kind: "Table", payload } : { viewId, kind: "Table", payload, title },
  );

export const buildFormView = (viewId: string, payload: FormSpec, title?: string) =>
  createViewEnvelope(
    title === undefined ? { viewId, kind: "Form", payload } : { viewId, kind: "Form", payload, title },
  );

export const buildMarkdownView = (viewId: string, payload: MarkdownSpec, title?: string) =>
  createViewEnvelope(
    title === undefined
      ? { viewId, kind: "Markdown", payload }
      : { viewId, kind: "Markdown", payload, title },
  );

export const buildDiffView = (viewId: string, payload: DiffSpec, title?: string) =>
  createViewEnvelope(
    title === undefined ? { viewId, kind: "Diff", payload } : { viewId, kind: "Diff", payload, title },
  );

export const buildEditorView = (viewId: string, payload: EditorSpec, title?: string) =>
  createViewEnvelope(
    title === undefined
      ? { viewId, kind: "Editor", payload }
      : { viewId, kind: "Editor", payload, title },
  );

export const buildChartView = (viewId: string, payload: ChartSpec, title?: string) =>
  createViewEnvelope(
    title === undefined ? { viewId, kind: "Chart", payload } : { viewId, kind: "Chart", payload, title },
  );

export const buildArtifactView = (viewId: string, payload: ArtifactSpec, title?: string) =>
  createViewEnvelope(
    title === undefined
      ? { viewId, kind: "Artifact", payload }
      : { viewId, kind: "Artifact", payload, title },
  );

export type StreamKind = "markdown" | "log";

export interface StreamChunk {
  readonly apiVersion?: PluginApiVersion;
  readonly streamId: string;
  readonly chunkSeq: number;
  readonly kind: StreamKind;
  readonly data: string;
  readonly eof?: boolean;
}

/**
 * Append-only stream chunk sequencer. Never uses BaseRevision; guarantees
 * monotonic chunkSeq starting at 0 and enforces a cumulative UTF-8 byte budget.
 */
export class StreamSequencer {
  readonly streamId: string;
  readonly kind: StreamKind;
  readonly maxBytes: number;
  private seq = 0;
  private bytesUsed = 0;
  private closed = false;

  constructor(streamId: string, kind: StreamKind, maxBytes = DEFAULT_STREAM_MAX_BYTES) {
    if (streamId.trim().length === 0) {
      throw new RangeError("streamId is required");
    }
    if (!Number.isInteger(maxBytes) || maxBytes <= 0) {
      throw new RangeError("maxBytes must be > 0");
    }
    this.streamId = streamId;
    this.kind = kind;
    this.maxBytes = maxBytes;
  }

  get nextSeq(): number {
    return this.seq;
  }

  get totalBytes(): number {
    return this.bytesUsed;
  }

  get isClosed(): boolean {
    return this.closed;
  }

  next(data: string, eof = false): StreamChunk {
    if (this.closed) {
      throw new Error(`stream "${this.streamId}" already closed at EOF`);
    }
    const byteLen = Buffer.byteLength(data, "utf8");
    if (byteLen > MAX_STREAM_CHUNK_BYTES) {
      throw new StreamBudgetError(`chunk byte length ${byteLen} exceeds ${MAX_STREAM_CHUNK_BYTES}`);
    }
    if (this.bytesUsed + byteLen > this.maxBytes) {
      throw new StreamBudgetError(
        `stream "${this.streamId}" byte budget exceeded (${this.bytesUsed + byteLen} > ${this.maxBytes})`,
      );
    }
    const chunk: {
      apiVersion: PluginApiVersion;
      streamId: string;
      chunkSeq: number;
      kind: StreamKind;
      data: string;
      eof?: boolean;
    } = {
      apiVersion: PLUGIN_API_VERSION,
      streamId: this.streamId,
      chunkSeq: this.seq,
      kind: this.kind,
      data,
    };
    if (eof) {
      chunk.eof = true;
      this.closed = true;
    }
    this.bytesUsed += byteLen;
    this.seq += 1;
    return chunk;
  }
}

export class StreamValidator {
  readonly streamId: string;
  readonly kind: StreamKind;
  readonly maxBytes: number;
  private expectedSeq = 0;
  private bytesUsed = 0;
  private closed = false;

  constructor(streamId: string, kind: StreamKind, maxBytes = DEFAULT_STREAM_MAX_BYTES) {
    this.streamId = streamId;
    this.kind = kind;
    this.maxBytes = maxBytes;
  }

  get nextSeq(): number {
    return this.expectedSeq;
  }

  get totalBytes(): number {
    return this.bytesUsed;
  }

  get isClosed(): boolean {
    return this.closed;
  }

  accept(chunk: StreamChunk): void {
    if (chunk.streamId !== this.streamId || chunk.kind !== this.kind) {
      throw new RangeError(`chunk target (${chunk.streamId}/${chunk.kind}) mismatches stream`);
    }
    if (this.closed) {
      throw new Error(`stream "${this.streamId}" already reached EOF`);
    }
    if (chunk.chunkSeq !== this.expectedSeq) {
      throw new StreamSequenceError(chunk.chunkSeq, this.expectedSeq);
    }
    const byteLen = Buffer.byteLength(chunk.data, "utf8");
    if (byteLen > MAX_STREAM_CHUNK_BYTES || this.bytesUsed + byteLen > this.maxBytes) {
      throw new StreamBudgetError(`stream "${this.streamId}" budget exceeded`);
    }
    this.bytesUsed += byteLen;
    this.expectedSeq += 1;
    if (chunk.eof) {
      this.closed = true;
    }
  }
}

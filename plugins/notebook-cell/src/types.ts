export const NOTEBOOK_PLUGIN_ID = "neowarp.notebook-cell" as const;
export const RESEARCH_SCHEMA_VERSION = "research/v1" as const;
export const MAX_NOTEBOOK_BYTES = 16 * 1024 * 1024;
export const MAX_NOTEBOOK_CELLS = 2000;
export const MAX_OUTPUT_BYTES = 4 * 1024 * 1024;
export const DEFAULT_EXECUTION_TIMEOUT_MS = 30_000;

export const ALL_KERNEL_STATES = [
  "starting",
  "idle",
  "busy",
  "restarting",
  "interrupted",
  "stopped",
  "crashed",
] as const;

export type KernelState = (typeof ALL_KERNEL_STATES)[number];

export interface KernelIsolationSpec {
  readonly kernel_id: string;
  readonly language: string;
  readonly environment_ref?: string;
  readonly isolated_process: boolean;
  readonly allow_arbitrary_html_js: boolean;
  readonly max_memory_mb: number;
  readonly execution_timeout_ms: number;
}

export const ALL_CELL_KINDS = ["code", "markdown", "raw"] as const;
export type CellKind = (typeof ALL_CELL_KINDS)[number];

export const ALL_CELL_OUTPUT_KINDS = [
  "text_plain",
  "stream",
  "error",
  "chart_spec",
  "artifact_image",
  "structured_json",
] as const;

export type CellOutputKind = (typeof ALL_CELL_OUTPUT_KINDS)[number];

export const ALLOWED_OUTPUT_MIME_TYPES = [
  "text/plain",
  "text/markdown",
  "image/png",
  "image/svg+xml",
  "application/json",
] as const;

export type AllowedOutputMimeType = (typeof ALLOWED_OUTPUT_MIME_TYPES)[number];

export interface StructuredErrorTrace {
  readonly ename: string;
  readonly evalue: string;
  readonly traceback: readonly string[];
}

export interface CellOutput {
  readonly kind: CellOutputKind;
  readonly mime_type?: string;
  readonly stream_name?: "stdout" | "stderr";
  readonly text?: string;
  readonly data_base64?: string;
  readonly json_data?: unknown;
  readonly error_trace?: StructuredErrorTrace;
}

export interface NotebookCell {
  readonly cell_id: string;
  readonly kind: CellKind;
  readonly source: string;
  readonly execution_count?: number;
  readonly metadata?: Readonly<Record<string, unknown>>;
  readonly outputs?: readonly CellOutput[];
}

export interface NotebookDocument {
  readonly path: string;
  readonly nbformat: number;
  readonly nbformat_minor: number;
  readonly metadata: Readonly<Record<string, unknown>>;
  readonly cells: readonly NotebookCell[];
}

export interface ExternalJupyterHandoff {
  readonly action: "external_jupyter_handoff";
  readonly notebook_path: string;
  readonly kernel_spec_name?: string;
  readonly reason: string;
  readonly require_explicit_user_action: true;
  readonly cell_id?: string;
  readonly blocked_mime_types?: readonly string[];
}

export interface KernelStatusSnapshot {
  readonly kernel_id: string;
  readonly state: KernelState;
  readonly pid?: number;
  readonly memory_mb?: number;
  readonly execution_count: number;
  readonly last_updated: string;
}

export interface RawIpynbOutput {
  readonly output_type: string;
  readonly name?: string;
  readonly text?: string | readonly string[];
  readonly data?: Readonly<Record<string, unknown>>;
  readonly metadata?: Readonly<Record<string, unknown>>;
  readonly execution_count?: number | null;
  readonly ename?: string;
  readonly evalue?: string;
  readonly traceback?: readonly string[];
}

export interface RawIpynbCell {
  readonly id?: string;
  readonly cell_type: string;
  readonly source: string | readonly string[];
  readonly metadata?: Readonly<Record<string, unknown>>;
  readonly execution_count?: number | null;
  readonly outputs?: readonly RawIpynbOutput[];
}

export interface RawIpynbDocument {
  readonly nbformat: number;
  readonly nbformat_minor: number;
  readonly metadata?: Readonly<Record<string, unknown>>;
  readonly cells: readonly RawIpynbCell[];
}

export interface OutputSanitizationResult {
  readonly outputs: readonly CellOutput[];
  readonly handoffs: readonly ExternalJupyterHandoff[];
  readonly blockedMimeTypes: readonly string[];
}

export class NotebookValidationError extends Error {
  readonly code: string;

  constructor(code: string, message: string) {
    super(message);
    this.name = "NotebookValidationError";
    this.code = code;
  }
}

export class UnsupportedWidgetError extends NotebookValidationError {
  readonly blockedMimeTypes: readonly string[];
  readonly handoff?: ExternalJupyterHandoff;

  constructor(
    message: string,
    blockedMimeTypes: readonly string[],
    handoff?: ExternalJupyterHandoff,
  ) {
    super("UNSUPPORTED_WIDGET", message);
    this.name = "UnsupportedWidgetError";
    this.blockedMimeTypes = blockedMimeTypes;
    if (handoff !== undefined) {
      this.handoff = handoff;
    }
  }
}

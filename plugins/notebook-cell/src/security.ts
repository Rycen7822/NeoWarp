import {
  ALL_CELL_OUTPUT_KINDS,
  ALLOWED_OUTPUT_MIME_TYPES,
  MAX_OUTPUT_BYTES,
  NotebookValidationError,
  UnsupportedWidgetError,
  type AllowedOutputMimeType,
  type CellOutput,
  type ExternalJupyterHandoff,
  type KernelIsolationSpec,
  type OutputSanitizationResult,
  type RawIpynbOutput,
} from "./types.ts";

const ALLOWED_MIME_SET: ReadonlySet<string> = new Set(ALLOWED_OUTPUT_MIME_TYPES);
const ALLOWED_OUTPUT_KIND_SET: ReadonlySet<string> = new Set(ALL_CELL_OUTPUT_KINDS);

const FORBIDDEN_EXACT_MIMES: ReadonlySet<string> = new Set([
  "text/html",
  "application/xhtml+xml",
  "application/javascript",
  "text/javascript",
  "application/ecmascript",
  "text/ecmascript",
  "application/vnd.jupyter.widget-view+json",
  "application/vnd.jupyter.widget-state+json",
]);

const FORBIDDEN_SUBSTRINGS = [
  "html",
  "javascript",
  "ecmascript",
  "webview",
  "iframe",
  "widget",
  "plotly",
  "bokeh",
  "holoviews",
  "vegalite",
  "vega",
] as const;

const UNSAFE_SVG_PATTERNS: readonly RegExp[] = [
  /<!\s*doctype\b/i,
  /<!\s*entity\b/i,
  /<\s*script\b/i,
  /<\s*foreignobject\b/i,
  /<\s*iframe\b/i,
  /<\s*object\b/i,
  /<\s*embed\b/i,
  /<\s*audio\b/i,
  /<\s*video\b/i,
  /<\s*handler\b/i,
  /<\s*listener\b/i,
  /<\s*set\b/i,
  /<\s*animate[a-z]*\b/i,
  /<\s*(?:use|image|feimage)\b[^>]*(?:xlink:)?href\s*=\s*["']\s*(?:https?:|\/\/|ftp:|file:)/i,
  /(?:xlink:)?href\s*=\s*["']\s*\/\//i,
  /\bon[a-z]+\s*=/i,
  /javascript\s*:/i,
  /vbscript\s*:/i,
  /data\s*:\s*(text\/html|image\/svg\+xml|application\/)/i,
  /(?:xlink:)?href\s*=\s*["'][^"']*&#/i,
];

const SHELL_META_REGEX = /[;|&`<>]/;

function hasUriScheme(p: string): boolean {
  const colon = p.indexOf(":");
  if (colon <= 1) {
    return false;
  }
  const scheme = p.slice(0, colon);
  return /^[A-Za-z][A-Za-z0-9+.-]*$/.test(scheme);
}

export function normalizeMimeType(mime: string): string {
  const semi = mime.indexOf(";");
  const base = semi >= 0 ? mime.slice(0, semi) : mime;
  return base.trim().toLowerCase();
}

export function isAllowedMimeType(mime: string): mime is AllowedOutputMimeType {
  return ALLOWED_MIME_SET.has(normalizeMimeType(mime));
}

export function isForbiddenWebOrWidgetMime(mime: string): boolean {
  const norm = normalizeMimeType(mime);
  if (norm.length === 0) {
    return false;
  }
  if (FORBIDDEN_EXACT_MIMES.has(norm)) {
    return true;
  }
  if (norm.startsWith("application/vnd.jupyter.")) {
    return true;
  }
  return FORBIDDEN_SUBSTRINGS.some((token) => norm.includes(token));
}

export function isSafeSvgContent(svg: string): boolean {
  if (Buffer.byteLength(svg, "utf8") > MAX_OUTPUT_BYTES) {
    return false;
  }
  return !UNSAFE_SVG_PATTERNS.some((pattern) => pattern.test(svg));
}

export function validateSafeNotebookPath(notebookPath: string): void {
  const trimmed = notebookPath.trim();
  if (trimmed.length === 0) {
    throw new NotebookValidationError("INVALID_PATH", "notebook_path is required");
  }
  if (trimmed.startsWith("-")) {
    throw new NotebookValidationError(
      "UNSAFE_PATH",
      "notebook_path must not start with '-'",
    );
  }
  if (hasUriScheme(trimmed)) {
    throw new NotebookValidationError(
      "UNSAFE_PATH",
      `URI scheme rejected in notebook_path: ${notebookPath}`,
    );
  }
  if (trimmed.startsWith("\\\\") || trimmed.startsWith("//")) {
    const lowerUnc = trimmed.replaceAll("\\", "/").toLowerCase();
    if (!lowerUnc.startsWith("//wsl$/") && !lowerUnc.startsWith("//wsl.localhost/")) {
      throw new NotebookValidationError(
        "UNSAFE_PATH",
        `non-WSL UNC notebook_path rejected: ${notebookPath}`,
      );
    }
  }
  for (let i = 0; i < trimmed.length; i += 1) {
    const code = trimmed.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      throw new NotebookValidationError(
        "UNSAFE_PATH",
        "notebook_path contains control characters",
      );
    }
  }
  if (
    SHELL_META_REGEX.test(trimmed) ||
    trimmed.includes("$(") ||
    trimmed.includes("${")
  ) {
    throw new NotebookValidationError(
      "UNSAFE_PATH",
      "notebook_path contains forbidden shell metacharacters",
    );
  }
  const lower = trimmed.toLowerCase();
  if (
    lower.includes("%0a") ||
    lower.includes("%0d") ||
    lower.includes("%00")
  ) {
    throw new NotebookValidationError(
      "UNSAFE_PATH",
      "notebook_path contains encoded control bytes",
    );
  }
  const normalized = trimmed.replaceAll("\\", "/");
  for (const seg of normalized.split("/")) {
    if (seg === "..") {
      throw new NotebookValidationError(
        "UNSAFE_PATH",
        `notebook_path must not contain traversal: ${notebookPath}`,
      );
    }
  }
  if (!lower.endsWith(".ipynb")) {
    throw new NotebookValidationError(
      "INVALID_PATH",
      `notebook_path must end with .ipynb: ${notebookPath}`,
    );
  }
}

export function validateKernelIsolationSpec(spec: KernelIsolationSpec): void {
  if (typeof spec !== "object" || spec === null) {
    throw new NotebookValidationError("INVALID_KERNEL_SPEC", "kernel spec must be an object");
  }
  if (typeof spec.kernel_id !== "string" || spec.kernel_id.trim().length === 0) {
    throw new NotebookValidationError("INVALID_KERNEL_SPEC", "kernel_id is required");
  }
  if (typeof spec.language !== "string" || spec.language.trim().length === 0) {
    throw new NotebookValidationError("INVALID_KERNEL_SPEC", "language is required");
  }
  if (!spec.isolated_process) {
    throw new NotebookValidationError(
      "INVALID_KERNEL_SPEC",
      "notebook kernel must run in an isolated process",
    );
  }
  if (spec.allow_arbitrary_html_js) {
    throw new UnsupportedWidgetError(
      "allow_arbitrary_html_js must be false; arbitrary HTML/JS widgets are forbidden",
      ["text/html", "application/javascript"],
    );
  }
  if (!Number.isFinite(spec.max_memory_mb) || spec.max_memory_mb <= 0) {
    throw new NotebookValidationError("INVALID_KERNEL_SPEC", "max_memory_mb must be > 0");
  }
  if (
    !Number.isFinite(spec.execution_timeout_ms) ||
    spec.execution_timeout_ms <= 0
  ) {
    throw new NotebookValidationError(
      "INVALID_KERNEL_SPEC",
      "execution_timeout_ms must be > 0",
    );
  }
}

export function buildExternalJupyterHandoff(opts: {
  readonly notebookPath: string;
  readonly kernelSpecName?: string;
  readonly reason: string;
  readonly cellId?: string;
  readonly blockedMimeTypes?: readonly string[];
}): ExternalJupyterHandoff {
  validateSafeNotebookPath(opts.notebookPath);
  const reason = opts.reason.trim();
  if (reason.length === 0) {
    throw new NotebookValidationError(
      "INVALID_HANDOFF",
      "jupyter handoff reason is required",
    );
  }
  const handoff: {
    action: "external_jupyter_handoff";
    notebook_path: string;
    kernel_spec_name?: string;
    reason: string;
    require_explicit_user_action: true;
    cell_id?: string;
    blocked_mime_types?: readonly string[];
  } = {
    action: "external_jupyter_handoff",
    notebook_path: opts.notebookPath,
    reason,
    require_explicit_user_action: true,
  };
  if (opts.kernelSpecName !== undefined && opts.kernelSpecName.trim().length > 0) {
    handoff.kernel_spec_name = opts.kernelSpecName.trim();
  }
  if (opts.cellId !== undefined && opts.cellId.trim().length > 0) {
    handoff.cell_id = opts.cellId.trim();
  }
  if (opts.blockedMimeTypes !== undefined && opts.blockedMimeTypes.length > 0) {
    handoff.blocked_mime_types = [...new Set(opts.blockedMimeTypes)].sort();
  }
  return handoff;
}

export function validateExternalJupyterHandoff(
  handoff: Omit<Partial<ExternalJupyterHandoff>, "require_explicit_user_action"> & {
    readonly require_explicit_user_action?: boolean;
  },
): ExternalJupyterHandoff {
  if (handoff.require_explicit_user_action !== true) {
    throw new NotebookValidationError(
      "INVALID_HANDOFF",
      "jupyter handoff must require explicit user action",
    );
  }
  const opts: {
    notebookPath: string;
    kernelSpecName?: string;
    reason: string;
    cellId?: string;
    blockedMimeTypes?: readonly string[];
  } = {
    notebookPath: handoff.notebook_path ?? "",
    reason: handoff.reason ?? "",
  };
  if (handoff.kernel_spec_name !== undefined) {
    opts.kernelSpecName = handoff.kernel_spec_name;
  }
  if (handoff.cell_id !== undefined) {
    opts.cellId = handoff.cell_id;
  }
  if (handoff.blocked_mime_types !== undefined) {
    opts.blockedMimeTypes = handoff.blocked_mime_types;
  }
  return buildExternalJupyterHandoff(opts);
}

export function validateCellOutput(output: CellOutput): void {
  if (isForbiddenWebOrWidgetMime(String(output.kind))) {
    throw new UnsupportedWidgetError(
      `forbidden HTML/JS/widget output kind: ${String(output.kind)}`,
      [String(output.kind)],
    );
  }
  if (!ALLOWED_OUTPUT_KIND_SET.has(output.kind)) {
    throw new NotebookValidationError(
      "INVALID_OUTPUT",
      `unsupported cell output kind: ${String(output.kind)}`,
    );
  }
  if (output.mime_type !== undefined) {
    const norm = normalizeMimeType(output.mime_type);
    if (isForbiddenWebOrWidgetMime(norm)) {
      throw new UnsupportedWidgetError(
        `forbidden HTML/JS/widget MIME type: ${output.mime_type}`,
        [norm],
      );
    }
    if (!isAllowedMimeType(norm)) {
      throw new NotebookValidationError(
        "UNSUPPORTED_MIME",
        `MIME type not in allowlist: ${output.mime_type}`,
      );
    }
    if (norm === "image/svg+xml" && output.text !== undefined) {
      if (!isSafeSvgContent(output.text)) {
        throw new UnsupportedWidgetError(
          "active HTML/JS content detected inside image/svg+xml output",
          ["image/svg+xml+active-script"],
        );
      }
    }
  }
  if (output.text !== undefined) {
    if (Buffer.byteLength(output.text, "utf8") > MAX_OUTPUT_BYTES) {
      throw new NotebookValidationError(
        "OUTPUT_TOO_LARGE",
        `cell text output exceeds ${MAX_OUTPUT_BYTES} bytes`,
      );
    }
  }
  if (output.data_base64 !== undefined) {
    if (Buffer.byteLength(output.data_base64, "utf8") > MAX_OUTPUT_BYTES) {
      throw new NotebookValidationError(
        "OUTPUT_TOO_LARGE",
        `cell binary output exceeds ${MAX_OUTPUT_BYTES} bytes`,
      );
    }
  }
}

export function joinMultiline(value: unknown): string {
  if (typeof value === "string") {
    return value;
  }
  if (Array.isArray(value)) {
    return value.map((item) => (typeof item === "string" ? item : String(item))).join("");
  }
  return "";
}

/**
 * Sanitizes raw Jupyter output objects against the strict Zero-WebView MIME
 * allowlist. Arbitrary HTML/JS/ipywidgets outputs are never rendered; instead
 * a structured ExternalJupyterHandoff action is emitted.
 */
export function sanitizeRawOutputs(
  rawOutputs: readonly RawIpynbOutput[],
  context: {
    readonly notebookPath: string;
    readonly cellId: string;
    readonly kernelSpecName?: string;
    readonly strictReject?: boolean;
  },
): OutputSanitizationResult {
  const safeOutputs: CellOutput[] = [];
  const blocked: string[] = [];

  for (const raw of rawOutputs) {
    switch (raw.output_type) {
      case "stream": {
        const text = joinMultiline(raw.text);
        if (Buffer.byteLength(text, "utf8") > MAX_OUTPUT_BYTES) {
          throw new NotebookValidationError(
            "OUTPUT_TOO_LARGE",
            `stream output in cell "${context.cellId}" exceeds ${MAX_OUTPUT_BYTES} bytes`,
          );
        }
        const streamName = raw.name === "stderr" ? "stderr" : "stdout";
        safeOutputs.push({
          kind: "stream",
          mime_type: "text/plain",
          stream_name: streamName,
          text,
        });
        break;
      }
      case "error": {
        const ename = typeof raw.ename === "string" ? raw.ename : "Error";
        const evalue = typeof raw.evalue === "string" ? raw.evalue : "";
        const traceback = Array.isArray(raw.traceback)
          ? raw.traceback.map((line) => String(line))
          : [];
        safeOutputs.push({
          kind: "error",
          mime_type: "text/plain",
          text: `${ename}: ${evalue}`,
          error_trace: { ename, evalue, traceback },
        });
        break;
      }
      case "execute_result":
      case "display_data": {
        const data = raw.data;
        if (data === undefined || typeof data !== "object" || data === null) {
          break;
        }
        const entries = Object.entries(data);
        for (const [rawMime, payload] of entries) {
          const norm = normalizeMimeType(rawMime);
          if (isForbiddenWebOrWidgetMime(norm)) {
            blocked.push(norm);
            continue;
          }
          if (!isAllowedMimeType(norm)) {
            blocked.push(norm);
            continue;
          }
          if (norm === "text/plain" || norm === "text/markdown") {
            const text = joinMultiline(payload);
            const out: CellOutput = {
              kind: "text_plain",
              mime_type: norm,
              text,
            };
            validateCellOutput(out);
            safeOutputs.push(out);
          } else if (norm === "image/png") {
            const b64 = joinMultiline(payload).trim();
            const out: CellOutput = {
              kind: "artifact_image",
              mime_type: "image/png",
              data_base64: b64,
            };
            validateCellOutput(out);
            safeOutputs.push(out);
          } else if (norm === "image/svg+xml") {
            const svg = joinMultiline(payload);
            if (!isSafeSvgContent(svg)) {
              blocked.push("image/svg+xml+active-script");
              continue;
            }
            const out: CellOutput = {
              kind: "artifact_image",
              mime_type: "image/svg+xml",
              text: svg,
            };
            validateCellOutput(out);
            safeOutputs.push(out);
          } else if (norm === "application/json") {
            const serialized = JSON.stringify(payload);
            if (Buffer.byteLength(serialized, "utf8") > MAX_OUTPUT_BYTES) {
              throw new NotebookValidationError(
                "OUTPUT_TOO_LARGE",
                `application/json output exceeds ${MAX_OUTPUT_BYTES} bytes`,
              );
            }
            safeOutputs.push({
              kind: "structured_json",
              mime_type: "application/json",
              json_data: payload,
            });
          }
        }
        break;
      }
      default: {
        blocked.push(`unknown_output_type:${raw.output_type}`);
        break;
      }
    }
  }

  const uniqueBlocked = [...new Set(blocked)].sort();
  const handoffs: ExternalJupyterHandoff[] = [];
  if (uniqueBlocked.length > 0) {
    const handoffOpts: {
      notebookPath: string;
      kernelSpecName?: string;
      reason: string;
      cellId: string;
      blockedMimeTypes: readonly string[];
    } = {
      notebookPath: context.notebookPath,
      cellId: context.cellId,
      blockedMimeTypes: uniqueBlocked,
      reason:
        `Cell "${context.cellId}" produced blocked HTML/JS/widget output ` +
        `(${uniqueBlocked.join(", ")}); open in external Jupyter to view interactively.`,
    };
    if (context.kernelSpecName !== undefined) {
      handoffOpts.kernelSpecName = context.kernelSpecName;
    }
    const handoff = buildExternalJupyterHandoff(handoffOpts);
    handoffs.push(handoff);
    if (context.strictReject) {
      throw new UnsupportedWidgetError(handoff.reason, uniqueBlocked, handoff);
    }
  }

  return {
    outputs: safeOutputs,
    handoffs,
    blockedMimeTypes: uniqueBlocked,
  };
}

import { existsSync, readFileSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import type {
  AnomalyFlag,
  DataLeakCheckResult,
  MetricSample,
  MetricSource,
} from "./types.ts";

export interface StdoutMetricPattern {
  readonly regex: RegExp;
  readonly metricName?: string;
}

export interface CollectMetricsOptions {
  readonly runId: string;
  readonly outputDir?: string;
  readonly metricsJsonlPath?: string;
  readonly summaryJsonPath?: string;
  readonly metricsJsonlContent?: string;
  readonly summaryJsonContent?: string;
  readonly stdout?: string;
  readonly stdoutPatterns?: readonly StdoutMetricPattern[];
  readonly exitCode: number;
  readonly expectedFiles?: readonly string[];
  readonly existingFiles?: ReadonlySet<string>;
  readonly dataLeakCheck?: DataLeakCheckResult;
  readonly now?: string;
}

export interface MetricsCollectionResult {
  readonly samples: readonly MetricSample[];
  readonly anomalyFlags: readonly AnomalyFlag[];
  readonly missingFiles: readonly string[];
  readonly usedSources: readonly MetricSource[];
}

function parseNumericOrNonFinite(raw: unknown): {
  readonly value: number;
  readonly isNaN: boolean;
  readonly valid: boolean;
} {
  if (typeof raw === "number") {
    if (!Number.isFinite(raw)) {
      return { value: 0, isNaN: true, valid: true };
    }
    return { value: raw, isNaN: false, valid: true };
  }
  if (typeof raw === "string") {
    const t = raw.trim().toLowerCase();
    if (t === "nan" || t === "inf" || t === "+inf" || t === "-inf" || t === "infinity" || t === "-infinity") {
      return { value: 0, isNaN: true, valid: true };
    }
    const n = Number(t);
    if (t.length > 0 && !Number.isNaN(n)) {
      return Number.isFinite(n)
        ? { value: n, isNaN: false, valid: true }
        : { value: 0, isNaN: true, valid: true };
    }
  }
  if (raw === null) {
    return { value: 0, isNaN: true, valid: true };
  }
  return { value: 0, isNaN: false, valid: false };
}

/**
 * Replaces bare JSON tokens NaN / Infinity / -Infinity with quoted strings so
 * Python json.dumps output (which emits non-standard NaN/Infinity by default)
 * can be parsed and explicitly flagged as NaNMetric.
 */
function sanitizePythonNonFiniteJson(raw: string): string {
  return raw.replace(
    /:\s*(-?Infinity|NaN)(?=\s*[,}\]])/g,
    ': "$1"',
  );
}

function makeSample(
  runId: string,
  name: string,
  step: number,
  parsed: { readonly value: number; readonly isNaN: boolean },
  source: MetricSource,
  recordedAt: string,
  unit?: string,
): MetricSample {
  return {
    runId,
    name,
    step: Math.max(0, Math.floor(step)),
    value: parsed.isNaN ? 0 : parsed.value,
    ...(parsed.isNaN ? { isNaN: true } : {}),
    ...(unit !== undefined ? { unit } : {}),
    source,
    recordedAt,
  };
}

/**
 * Parses runner-injected metrics.jsonl. Supports both:
 *   {"name": "loss", "step": 10, "value": 0.42}
 * and multi-metric rows:
 *   {"step": 10, "loss": 0.42, "acc": 0.91}
 */
export function parseMetricsJsonl(
  runId: string,
  content: string,
  recordedAt: string,
): readonly MetricSample[] {
  const samples: MetricSample[] = [];
  let lineIndex = 0;
  for (const rawLine of content.split(/\r?\n/)) {
    const trimmed = rawLine.trim();
    if (trimmed.length === 0) {
      continue;
    }
    let obj: unknown;
    try {
      obj = JSON.parse(sanitizePythonNonFiniteJson(trimmed));
    } catch {
      continue;
    }
    if (typeof obj !== "object" || obj === null || Array.isArray(obj)) {
      continue;
    }
    const rec = obj as Record<string, unknown>;
    const step = typeof rec["step"] === "number" && Number.isFinite(rec["step"])
      ? rec["step"]
      : lineIndex;
    const unit = typeof rec["unit"] === "string" ? rec["unit"] : undefined;

    if (typeof rec["name"] === "string" && "value" in rec) {
      const parsed = parseNumericOrNonFinite(rec["value"]);
      if (parsed.valid) {
        samples.push(makeSample(runId, rec["name"], step, parsed, "metrics_jsonl", recordedAt, unit));
      }
    } else {
      for (const [k, v] of Object.entries(rec)) {
        if (k === "step" || k === "timestamp" || k === "unit" || k === "run_id") {
          continue;
        }
        const parsed = parseNumericOrNonFinite(v);
        if (parsed.valid) {
          samples.push(makeSample(runId, k, step, parsed, "metrics_jsonl", recordedAt, unit));
        }
      }
    }
    lineIndex += 1;
  }
  return samples;
}

/**
 * Parses runner-injected summary.json. Supports flat numeric maps or nested
 * `{ "metrics": { ... }, "step": N }`.
 */
export function parseSummaryJson(
  runId: string,
  content: string,
  recordedAt: string,
): readonly MetricSample[] {
  let obj: unknown;
  try {
    obj = JSON.parse(sanitizePythonNonFiniteJson(content));
  } catch {
    return [];
  }
  if (typeof obj !== "object" || obj === null || Array.isArray(obj)) {
    return [];
  }
  const rec = obj as Record<string, unknown>;
  const step = typeof rec["step"] === "number" && Number.isFinite(rec["step"]) ? rec["step"] : 0;
  const target =
    typeof rec["metrics"] === "object" && rec["metrics"] !== null && !Array.isArray(rec["metrics"])
      ? (rec["metrics"] as Record<string, unknown>)
      : rec;

  const samples: MetricSample[] = [];
  for (const [k, v] of Object.entries(target)) {
    if (k === "step" || k === "status" || k === "run_id" || k === "timestamp") {
      continue;
    }
    const parsed = parseNumericOrNonFinite(v);
    if (parsed.valid) {
      samples.push(makeSample(runId, k, step, parsed, "summary_json", recordedAt));
    }
  }
  return samples;
}

const DEFAULT_KV_METRIC_REGEX =
  /\b([a-zA-Z][a-zA-Z0-9_./-]*)\s*[:=]\s*([-+]?(?:\d+(?:\.\d+)?(?:[eE][-+]?\d+)?|NaN|Infinity|Inf))\b/gi;

/**
 * Legacy script fallback: extracts metrics from stdout using explicit patterns
 * or standard `key=value` / `key: value` pairs.
 */
export function parseStdoutMetricsFallback(
  runId: string,
  stdout: string,
  recordedAt: string,
  customPatterns?: readonly StdoutMetricPattern[],
): readonly MetricSample[] {
  const samples: MetricSample[] = [];
  let lineStep = 0;

  for (const line of stdout.split(/\r?\n/)) {
    const stepMatch = line.match(/\b(?:step|epoch)\s*[:=]\s*(\d+)\b/i);
    if (stepMatch?.[1] !== undefined) {
      lineStep = Number.parseInt(stepMatch[1], 10);
    }

    if (customPatterns !== undefined && customPatterns.length > 0) {
      for (const pat of customPatterns) {
        const flags = pat.regex.flags.includes("g") ? pat.regex.flags : `${pat.regex.flags}g`;
        const re = new RegExp(pat.regex.source, flags);
        for (const m of line.matchAll(re)) {
          const name = pat.metricName ?? m[1];
          const rawVal = pat.metricName !== undefined ? m[1] : m[2];
          if (name === undefined || rawVal === undefined) {
            continue;
          }
          const parsed = parseNumericOrNonFinite(rawVal);
          if (parsed.valid) {
            samples.push(makeSample(runId, name, lineStep, parsed, "stdout_regex", recordedAt));
          }
        }
      }
      continue;
    }

    const re = new RegExp(DEFAULT_KV_METRIC_REGEX.source, DEFAULT_KV_METRIC_REGEX.flags);
    for (const m of line.matchAll(re)) {
      const name = m[1];
      const rawVal = m[2];
      if (name === undefined || rawVal === undefined) {
        continue;
      }
      const lower = name.toLowerCase();
      if (lower === "step" || lower === "epoch") {
        continue;
      }
      const parsed = parseNumericOrNonFinite(rawVal);
      if (parsed.valid) {
        samples.push(makeSample(runId, name, lineStep, parsed, "stdout_regex", recordedAt));
      }
    }
  }
  return samples;
}

function readOptionalFile(path: string | undefined): string | undefined {
  if (path === undefined || path.trim().length === 0) {
    return undefined;
  }
  if (!existsSync(path)) {
    return undefined;
  }
  return readFileSync(path, "utf8");
}

function checkExpectedFiles(
  expectedFiles: readonly string[] | undefined,
  outputDir: string | undefined,
  existingFiles: ReadonlySet<string> | undefined,
): readonly string[] {
  if (expectedFiles === undefined || expectedFiles.length === 0) {
    return [];
  }
  const missing: string[] = [];
  for (const rel of expectedFiles) {
    if (existingFiles !== undefined) {
      if (!existingFiles.has(rel)) {
        missing.push(rel);
      }
      continue;
    }
    const candidate = outputDir !== undefined && !isAbsolute(rel) ? join(outputDir, rel) : rel;
    if (!existsSync(candidate)) {
      missing.push(rel);
    }
  }
  return missing;
}

/**
 * Collects metrics in strict priority order:
 *   1. Runner-injected metrics.jsonl
 *   2. Runner-injected summary.json
 *   3. Stdout regex fallback (only when structured files yielded no samples)
 *
 * Explicitly flags all 4 canonical anomalies:
 *   - AbnormalExit (exitCode !== 0)
 *   - MissingFile (any expected file missing)
 *   - NaNMetric (any NaN or +/-Infinity metric)
 *   - DataLeakageFailed (dataLeakCheck.passed === false)
 */
export function collectRunMetrics(options: CollectMetricsOptions): MetricsCollectionResult {
  const now = options.now ?? new Date().toISOString();
  const samples: MetricSample[] = [];
  const usedSources: MetricSource[] = [];

  const jsonlPath =
    options.metricsJsonlPath ??
    (options.outputDir !== undefined ? join(options.outputDir, "metrics.jsonl") : undefined);
  const summaryPath =
    options.summaryJsonPath ??
    (options.outputDir !== undefined ? join(options.outputDir, "summary.json") : undefined);

  const jsonlContent = options.metricsJsonlContent ?? readOptionalFile(jsonlPath);
  if (jsonlContent !== undefined) {
    const parsed = parseMetricsJsonl(options.runId, jsonlContent, now);
    if (parsed.length > 0) {
      samples.push(...parsed);
      usedSources.push("metrics_jsonl");
    }
  }

  const summaryContent = options.summaryJsonContent ?? readOptionalFile(summaryPath);
  if (summaryContent !== undefined) {
    const parsed = parseSummaryJson(options.runId, summaryContent, now);
    if (parsed.length > 0) {
      samples.push(...parsed);
      usedSources.push("summary_json");
    }
  }

  // Legacy stdout regex fallback only when structured files yielded no metrics.
  if (samples.length === 0 && options.stdout !== undefined && options.stdout.trim().length > 0) {
    const parsed = parseStdoutMetricsFallback(
      options.runId,
      options.stdout,
      now,
      options.stdoutPatterns,
    );
    if (parsed.length > 0) {
      samples.push(...parsed);
      usedSources.push("stdout_regex");
    }
  }

  const anomalies: AnomalyFlag[] = [];
  if (options.exitCode !== 0) {
    anomalies.push("AbnormalExit");
  }

  const missingFiles = checkExpectedFiles(
    options.expectedFiles,
    options.outputDir,
    options.existingFiles,
  );
  if (missingFiles.length > 0) {
    anomalies.push("MissingFile");
  }

  if (samples.some((s) => s.isNaN === true || !Number.isFinite(s.value))) {
    anomalies.push("NaNMetric");
  }

  if (options.dataLeakCheck !== undefined && !options.dataLeakCheck.passed) {
    anomalies.push("DataLeakageFailed");
  }

  return {
    samples,
    anomalyFlags: anomalies,
    missingFiles,
    usedSources,
  };
}

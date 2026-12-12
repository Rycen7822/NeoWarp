import {
  DEFAULT_TABLE_PAGE_LIMIT,
  buildChartView,
  buildMarkdownView,
  buildTableView,
  type ChartSeries,
  type ChartSpec,
  type PluginHostClient,
  type TableRow,
  type TableSpec,
} from "./sdk.ts";
import { collectEnvFingerprint, validateEnvFingerprint } from "./env.ts";
import { collectRunMetrics, type StdoutMetricPattern } from "./metrics.ts";
import { renderResearchNoteMarkdown, validateConclusion } from "./notes.ts";
import { validateCodeSnapshot } from "./snapshot.ts";
import type {
  ArtifactRef,
  Conclusion,
  DataLeakCheckResult,
  ExperimentSpec,
  Hypothesis,
  MetricSample,
  ResearchQuestion,
  ResearchRun,
  ResearchRunStatus,
  ShellCommandExecutor,
} from "./types.ts";

export class InvalidResearchEntityError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "InvalidResearchEntityError";
  }
}

export function validateQuestion(q: ResearchQuestion): void {
  if (
    q.questionId.trim().length === 0 ||
    q.goalId.trim().length === 0 ||
    q.title.trim().length === 0 ||
    q.statement.trim().length === 0
  ) {
    throw new InvalidResearchEntityError("questionId, goalId, title, and statement are required");
  }
}

export function validateHypothesis(h: Hypothesis, expectedQuestionId?: string): void {
  if (
    h.hypothesisId.trim().length === 0 ||
    h.questionId.trim().length === 0 ||
    h.statement.trim().length === 0
  ) {
    throw new InvalidResearchEntityError("hypothesisId, questionId, and statement are required");
  }
  if (expectedQuestionId !== undefined && h.questionId !== expectedQuestionId) {
    throw new InvalidResearchEntityError(
      `hypothesis questionId "${h.questionId}" does not match "${expectedQuestionId}"`,
    );
  }
}

export function validateExperimentSpec(spec: ExperimentSpec): void {
  if (
    spec.specId.trim().length === 0 ||
    spec.goalId.trim().length === 0 ||
    spec.questionId.trim().length === 0 ||
    spec.hypothesisId.trim().length === 0
  ) {
    throw new InvalidResearchEntityError("specId, goalId, questionId, and hypothesisId are required");
  }
  if (
    spec.controlledVariable.trim().length === 0 ||
    spec.falsificationCriteria.trim().length === 0 ||
    spec.stopRule.trim().length === 0
  ) {
    throw new InvalidResearchEntityError(
      "controlledVariable, falsificationCriteria, and stopRule are required",
    );
  }
  validateCodeSnapshot(spec.snapshot);
  const envErrors = validateEnvFingerprint(spec.env);
  if (envErrors.length > 0) {
    throw new InvalidResearchEntityError(envErrors.join("; "));
  }
  if (spec.datasets !== undefined) {
    for (const ds of spec.datasets) {
      if (!ds.readOnly || ds.path.trim().length === 0 || ds.manifestChecksum.trim().length === 0) {
        throw new InvalidResearchEntityError(
          `dataset "${ds.datasetId}" must be readOnly=true with path and manifestChecksum`,
        );
      }
    }
  }
  if (spec.command.length === 0 || (spec.command[0] ?? "").trim().length === 0) {
    throw new InvalidResearchEntityError("experiment command argv is required");
  }
}

export interface ExecuteExperimentOptions {
  readonly runId: string;
  readonly spec: ExperimentSpec;
  readonly workspaceRoot: string;
  readonly outputDir?: string;
  readonly exec: ShellCommandExecutor;
  readonly artifacts: readonly ArtifactRef[];
  readonly metricsJsonlContent?: string;
  readonly summaryJsonContent?: string;
  readonly stdoutPatterns?: readonly StdoutMetricPattern[];
  readonly existingFiles?: ReadonlySet<string>;
  readonly dataLeakCheck?: DataLeakCheckResult;
  readonly isBaseline?: boolean;
  readonly now?: string;
}

export interface ExecuteExperimentOutput {
  readonly run: ResearchRun;
  readonly metrics: readonly MetricSample[];
  readonly artifacts: readonly ArtifactRef[];
  readonly missingFiles: readonly string[];
}

/**
 * Executes a validated ExperimentSpec and collects metrics + anomaly flags.
 * Failed and anomalous runs are preserved permanently with full provenance.
 */
export async function executeExperimentRun(
  options: ExecuteExperimentOptions,
): Promise<ExecuteExperimentOutput> {
  validateExperimentSpec(options.spec);
  if (options.runId.trim().length === 0) {
    throw new InvalidResearchEntityError("runId is required");
  }

  const startedAt = options.now ?? new Date().toISOString();
  const cmdRes = await options.exec(options.spec.command, options.workspaceRoot);
  const finishedAt = options.now ?? new Date().toISOString();

  const collected = collectRunMetrics({
    runId: options.runId,
    exitCode: cmdRes.exitCode,
    stdout: cmdRes.stdout,
    ...(options.outputDir !== undefined ? { outputDir: options.outputDir } : {}),
    ...(options.metricsJsonlContent !== undefined
      ? { metricsJsonlContent: options.metricsJsonlContent }
      : {}),
    ...(options.summaryJsonContent !== undefined
      ? { summaryJsonContent: options.summaryJsonContent }
      : {}),
    ...(options.stdoutPatterns !== undefined ? { stdoutPatterns: options.stdoutPatterns } : {}),
    ...(options.spec.expectedFiles !== undefined
      ? { expectedFiles: options.spec.expectedFiles }
      : {}),
    ...(options.existingFiles !== undefined ? { existingFiles: options.existingFiles } : {}),
    ...(options.dataLeakCheck !== undefined ? { dataLeakCheck: options.dataLeakCheck } : {}),
    now: finishedAt,
  });

  const status: ResearchRunStatus =
    cmdRes.exitCode !== 0 || collected.anomalyFlags.length > 0 ? "failed" : "succeeded";

  const run: ResearchRun = {
    runId: options.runId,
    specId: options.spec.specId,
    status,
    ...(options.isBaseline !== undefined ? { isBaseline: options.isBaseline } : {}),
    snapshot: options.spec.snapshot,
    env: options.spec.env,
    exitCode: cmdRes.exitCode,
    anomalyFlags: collected.anomalyFlags,
    reproduceCommand: options.spec.command.join(" "),
    startedAt,
    finishedAt,
  };

  return {
    run,
    metrics: collected.samples,
    artifacts: options.artifacts,
    missingFiles: collected.missingFiles,
  };
}

export function buildRunsTableSpec(runs: readonly ResearchRun[]): TableSpec {
  const rows: TableRow[] = runs.map((r) => ({
    id: r.runId,
    cells: {
      runId: r.runId,
      specId: r.specId,
      status: r.status,
      exitCode: r.exitCode !== undefined ? String(r.exitCode) : "n/a",
      snapshot: r.snapshot.ref ?? r.snapshot.commitSha ?? r.snapshot.mode,
      anomalies: r.anomalyFlags.length > 0 ? r.anomalyFlags.join(",") : "none",
    },
  }));
  return {
    columns: [
      { id: "runId", label: "Run ID" },
      { id: "specId", label: "Spec ID" },
      { id: "status", label: "Status" },
      { id: "exitCode", label: "Exit", numeric: true },
      { id: "snapshot", label: "Snapshot" },
      { id: "anomalies", label: "Anomalies" },
    ],
    rows,
    pagination: {
      offset: 0,
      limit: Math.max(DEFAULT_TABLE_PAGE_LIMIT, rows.length),
      total: rows.length,
    },
  };
}

export function buildMetricsChartSpec(
  metricName: string,
  samples: readonly MetricSample[],
): ChartSpec | undefined {
  const finite = samples.filter(
    (s) => s.name === metricName && s.isNaN !== true && Number.isFinite(s.value),
  );
  if (finite.length === 0) {
    return undefined;
  }
  const byRun = new Map<string, MetricSample[]>();
  for (const s of finite) {
    const list = byRun.get(s.runId) ?? [];
    list.push(s);
    byRun.set(s.runId, list);
  }
  const series: ChartSeries[] = [];
  for (const [runId, list] of byRun.entries()) {
    const sorted = [...list].sort((a, b) => a.step - b.step);
    series.push({
      name: `${metricName} (${runId})`,
      runId,
      points: sorted.map((pt) => ({ x: pt.step, y: pt.value })),
    });
  }
  return {
    type: "line",
    title: `Metric Curve: ${metricName}`,
    xAxis: { label: "step" },
    yAxis: { label: metricName },
    series,
  };
}

/**
 * Stateful Vibe Research chain store covering:
 *   ResearchQuestion -> Hypothesis -> ExperimentSpec -> Run -> Metrics/Artifacts -> Conclusion
 */
export class ResearchChainStore {
  readonly questions = new Map<string, ResearchQuestion>();
  readonly hypotheses = new Map<string, Hypothesis>();
  readonly specs = new Map<string, ExperimentSpec>();
  readonly runs = new Map<string, ResearchRun>();
  readonly artifacts = new Map<string, ArtifactRef>();
  readonly metrics: MetricSample[] = [];
  readonly conclusions = new Map<string, Conclusion>();

  addQuestion(q: ResearchQuestion): ResearchQuestion {
    validateQuestion(q);
    this.questions.set(q.questionId, q);
    return q;
  }

  addHypothesis(h: Hypothesis): Hypothesis {
    const q = this.questions.get(h.questionId);
    if (q === undefined) {
      throw new InvalidResearchEntityError(`question "${h.questionId}" not found`);
    }
    validateHypothesis(h, q.questionId);
    this.hypotheses.set(h.hypothesisId, h);
    return h;
  }

  addSpec(spec: ExperimentSpec): ExperimentSpec {
    if (!this.questions.has(spec.questionId)) {
      throw new InvalidResearchEntityError(`question "${spec.questionId}" not found`);
    }
    if (!this.hypotheses.has(spec.hypothesisId)) {
      throw new InvalidResearchEntityError(`hypothesis "${spec.hypothesisId}" not found`);
    }
    validateExperimentSpec(spec);
    this.specs.set(spec.specId, spec);
    return spec;
  }

  recordRun(run: ResearchRun, samples: readonly MetricSample[], artifacts: readonly ArtifactRef[]): void {
    validateCodeSnapshot(run.snapshot);
    this.runs.set(run.runId, run);
    this.metrics.push(...samples);
    for (const a of artifacts) {
      this.artifacts.set(a.artifactId, a);
    }
  }

  recordConclusion(conclusion: Conclusion): {
    readonly conclusion: Conclusion;
    readonly markdown: string;
  } {
    validateConclusion(conclusion, this.runs, this.artifacts);
    const question = this.questions.get(conclusion.questionId);
    const hypothesis = this.hypotheses.get(conclusion.hypothesisId);
    if (question === undefined || hypothesis === undefined) {
      throw new InvalidResearchEntityError("conclusion question or hypothesis not found");
    }
    const citedRuns = conclusion.runIds.map((id) => this.runs.get(id)!);
    const firstSpec = this.specs.get(citedRuns[0]!.specId);
    if (firstSpec === undefined) {
      throw new InvalidResearchEntityError(`spec "${citedRuns[0]!.specId}" not found`);
    }
    const citedRunSet = new Set(conclusion.runIds);
    const citedMetrics = this.metrics.filter((m) => citedRunSet.has(m.runId));

    const markdown = renderResearchNoteMarkdown({
      question,
      hypothesis,
      spec: firstSpec,
      runs: citedRuns,
      metrics: citedMetrics,
      artifacts: conclusion.artifactRefs,
      conclusion,
    });
    this.conclusions.set(conclusion.conclusionId, conclusion);
    return { conclusion, markdown };
  }

  async publishViews(
    client: PluginHostClient,
    conclusionId: string,
    primaryMetric?: string,
    preRenderedMarkdown?: string,
  ): Promise<void> {
    const conclusion = this.conclusions.get(conclusionId);
    if (conclusion === undefined) {
      throw new InvalidResearchEntityError(`conclusion "${conclusionId}" not found`);
    }
    const markdown = preRenderedMarkdown ?? this.recordConclusion(conclusion).markdown;
    await client.openView(
      buildMarkdownView(
        `research:${conclusionId}:note`,
        { content: markdown },
        `Research Note (${conclusionId})`,
      ),
    );
    await client.openView(
      buildTableView(
        `research:${conclusionId}:runs`,
        buildRunsTableSpec([...this.runs.values()]),
        "Experiment Runs",
      ),
    );
    const metricToChart = primaryMetric ?? this.metrics.find((m) => m.isNaN !== true)?.name;
    if (metricToChart !== undefined) {
      const chart = buildMetricsChartSpec(metricToChart, this.metrics);
      if (chart !== undefined) {
        await client.openView(
          buildChartView(`research:${conclusionId}:chart`, chart, `Metric: ${metricToChart}`),
        );
      }
    }
  }
}

export { collectEnvFingerprint };

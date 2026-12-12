import type {
  ArtifactRef,
  Conclusion,
  ExperimentSpec,
  Hypothesis,
  MetricSample,
  ResearchQuestion,
  ResearchRun,
} from "./types.ts";

export class ConclusionValidationError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "ConclusionValidationError";
  }
}

const FORBIDDEN_HTML_TAG_REGEX =
  /<\s*\/?\s*(?:html|head|body|script|style|iframe|div|span|table|thead|tbody|tr|td|th|img|svg|canvas|webview|object|embed)\b/i;

/**
 * Strips or rejects raw HTML tags so research notes stay strictly plain-text
 * Markdown (zero WebView / zero embedded HTML, ADE §8.1).
 */
export function containsForbiddenHtml(markdown: string): boolean {
  return FORBIDDEN_HTML_TAG_REGEX.test(markdown);
}

/**
 * Validates Conclusion provenance and strict separation of
 * experimentalObservation vs modelInterpretation (mirrors internal/domain/research.go).
 */
export function validateConclusion(
  conclusion: Conclusion,
  knownRuns: ReadonlyMap<string, ResearchRun>,
  knownArtifacts: ReadonlyMap<string, ArtifactRef>,
): void {
  if (conclusion.conclusionId.trim().length === 0) {
    throw new ConclusionValidationError("conclusionId is required");
  }
  if (conclusion.questionId.trim().length === 0 || conclusion.hypothesisId.trim().length === 0) {
    throw new ConclusionValidationError("questionId and hypothesisId are required");
  }
  if (conclusion.experimentalObservation.trim().length === 0) {
    throw new ConclusionValidationError("experimentalObservation is required");
  }
  if (conclusion.modelInterpretation.trim().length === 0) {
    throw new ConclusionValidationError("modelInterpretation is required");
  }
  if (containsForbiddenHtml(conclusion.experimentalObservation) || containsForbiddenHtml(conclusion.modelInterpretation)) {
    throw new ConclusionValidationError("research note fields must be plain-text Markdown without HTML tags");
  }
  if (conclusion.runIds.length === 0) {
    throw new ConclusionValidationError("conclusion must reference at least one real run");
  }
  const citedRuns = new Set<string>();
  for (const runId of conclusion.runIds) {
    if (!knownRuns.has(runId)) {
      throw new ConclusionValidationError(`referenced run "${runId}" not found`);
    }
    citedRuns.add(runId);
  }
  if (conclusion.artifactRefs.length === 0) {
    throw new ConclusionValidationError("conclusion must reference at least one real artifact");
  }
  for (const ref of conclusion.artifactRefs) {
    const known = knownArtifacts.get(ref.artifactId);
    if (known === undefined) {
      throw new ConclusionValidationError(`referenced artifact "${ref.artifactId}" not found`);
    }
    if (known.runId !== ref.runId || !citedRuns.has(ref.runId)) {
      throw new ConclusionValidationError(
        `artifact "${ref.artifactId}" does not belong to cited run "${ref.runId}"`,
      );
    }
    if (known.sha256 !== ref.sha256) {
      throw new ConclusionValidationError(`artifact "${ref.artifactId}" sha256 mismatch`);
    }
  }
}

export interface ResearchNoteBundle {
  readonly question: ResearchQuestion;
  readonly hypothesis: Hypothesis;
  readonly spec: ExperimentSpec;
  readonly runs: readonly ResearchRun[];
  readonly metrics: readonly MetricSample[];
  readonly artifacts: readonly ArtifactRef[];
  readonly conclusion: Conclusion;
}

function escapeInline(text: string): string {
  return text.replace(/\r\n/g, "\n").trim();
}

/**
 * Renders a pure plain-text Markdown research note (zero HTML / zero WebView)
 * with strictly separated Experimental Observation and Model Interpretation
 * sections.
 */
export function renderResearchNoteMarkdown(bundle: ResearchNoteBundle): string {
  const { question, hypothesis, spec, runs, metrics, artifacts, conclusion } = bundle;
  const lines: string[] = [];

  lines.push(`# Research Note: ${escapeInline(question.title)}`);
  lines.push("");
  lines.push(`- Question ID: \`${question.questionId}\``);
  lines.push(`- Goal ID: \`${question.goalId}\``);
  lines.push(`- Hypothesis ID: \`${hypothesis.hypothesisId}\``);
  lines.push(`- Spec ID: \`${spec.specId}\``);
  lines.push(`- Conclusion ID: \`${conclusion.conclusionId}\``);
  lines.push("");

  lines.push("## Research Question");
  lines.push("");
  lines.push(escapeInline(question.statement));
  lines.push("");

  lines.push("## Hypothesis");
  lines.push("");
  lines.push(escapeInline(hypothesis.statement));
  if (hypothesis.baselineRef !== undefined && hypothesis.baselineRef.length > 0) {
    lines.push(`- Baseline Ref: \`${hypothesis.baselineRef}\``);
  }
  lines.push("");

  lines.push("## Experiment Contract & Provenance");
  lines.push("");
  lines.push(`- Controlled Variable: ${escapeInline(spec.controlledVariable)}`);
  lines.push(`- Falsification Criteria: ${escapeInline(spec.falsificationCriteria)}`);
  lines.push(`- Stop Rule: ${escapeInline(spec.stopRule)}`);
  lines.push(
    `- Code Snapshot: mode=\`${spec.snapshot.mode}\` commit=\`${spec.snapshot.commitSha ?? ""}\`` +
      (spec.snapshot.ref !== undefined ? ` ref=\`${spec.snapshot.ref}\`` : ""),
  );
  lines.push(
    `- Environment: interpreter=\`${spec.env.interpreterPath}\` freeze_sha256=\`${spec.env.packagesFreezeHash}\`` +
      (spec.env.cudaVersion !== undefined ? ` cuda=\`${spec.env.cudaVersion}\`` : "") +
      (spec.env.cudnnVersion !== undefined ? ` cudnn=\`${spec.env.cudnnVersion}\`` : "") +
      (spec.env.driverVersion !== undefined ? ` driver=\`${spec.env.driverVersion}\`` : ""),
  );
  lines.push(`- Command: \`${spec.command.join(" ")}\``);
  lines.push("");

  lines.push("## Runs & Anomalies");
  lines.push("");
  lines.push("| Run ID | Status | Exit Code | Anomalies |");
  lines.push("| --- | --- | --- | --- |");
  for (const run of runs) {
    const flags = run.anomalyFlags.length > 0 ? run.anomalyFlags.join(", ") : "none";
    const exit = run.exitCode !== undefined ? String(run.exitCode) : "n/a";
    lines.push(`| \`${run.runId}\` | ${run.status} | ${exit} | ${flags} |`);
  }
  lines.push("");

  lines.push("## Metrics Summary");
  lines.push("");
  if (metrics.length === 0) {
    lines.push("_No metrics recorded._");
  } else {
    lines.push("| Run ID | Metric | Step | Value | Source |");
    lines.push("| --- | --- | --- | --- | --- |");
    for (const m of metrics) {
      const val = m.isNaN === true ? "NaN/Inf" : String(m.value);
      lines.push(`| \`${m.runId}\` | ${m.name} | ${m.step} | ${val} | ${m.source} |`);
    }
  }
  lines.push("");

  lines.push("## Artifacts");
  lines.push("");
  for (const a of artifacts) {
    lines.push(
      `- \`${a.artifactId}\` (run=\`${a.runId}\`, kind=${a.kind}, path=\`${a.path}\`, sha256=\`${a.sha256}\`, bytes=${a.sizeBytes})`,
    );
  }
  lines.push("");

  lines.push("## Experimental Observation");
  lines.push("");
  lines.push(escapeInline(conclusion.experimentalObservation));
  lines.push("");

  lines.push("## Model Interpretation");
  lines.push("");
  lines.push(escapeInline(conclusion.modelInterpretation));
  lines.push("");

  const markdown = lines.join("\n");
  if (containsForbiddenHtml(markdown)) {
    throw new ConclusionValidationError("rendered research note violated plain-text Markdown policy");
  }
  return markdown;
}

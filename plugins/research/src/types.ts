export const RESEARCH_PLUGIN_ID = "neowarp.research";
export const EXP_REF_PREFIX = "refs/neowarp/exp/";

export type SnapshotMode = "clean_worktree" | "exp_ref" | "dirty_patch";

export interface ResearchQuestion {
  readonly questionId: string;
  readonly goalId: string;
  readonly title: string;
  readonly statement: string;
  readonly createdAt: string;
}

export interface Hypothesis {
  readonly hypothesisId: string;
  readonly questionId: string;
  readonly statement: string;
  readonly baselineRef?: string;
  readonly createdAt: string;
}

export interface CodeSnapshot {
  readonly mode: SnapshotMode;
  readonly commitSha?: string;
  readonly ref?: string;
  readonly dirty?: boolean;
}

export interface EnvFingerprint {
  readonly interpreterPath: string;
  readonly venvOrConda?: string;
  readonly packagesFreezeHash: string;
  readonly packagesLockRef?: string;
  readonly cudaVersion?: string;
  readonly cudnnVersion?: string;
  readonly driverVersion?: string;
}

export interface DatasetRef {
  readonly datasetId: string;
  readonly path: string;
  readonly manifestChecksum: string;
  readonly readOnly: boolean;
}

export type CheckpointPolicyMode = "best+last" | "last" | "best" | "none";

export interface CheckpointPolicy {
  readonly mode: CheckpointPolicyMode;
  readonly maxCheckpoints?: number;
  readonly maxTotalBytes?: number;
}

export interface ExperimentSpec {
  readonly specId: string;
  readonly goalId: string;
  readonly questionId: string;
  readonly hypothesisId: string;
  readonly controlledVariable: string;
  readonly falsificationCriteria: string;
  readonly stopRule: string;
  readonly snapshot: CodeSnapshot;
  readonly env: EnvFingerprint;
  readonly datasets?: readonly DatasetRef[];
  readonly checkpoints: CheckpointPolicy;
  readonly command: readonly string[];
  readonly expectedFiles?: readonly string[];
  readonly createdAt: string;
}

export const ALL_ANOMALY_FLAGS = [
  "AbnormalExit",
  "MissingFile",
  "NaNMetric",
  "DataLeakageFailed",
] as const;

export type AnomalyFlag = (typeof ALL_ANOMALY_FLAGS)[number];

export type ResearchRunStatus =
  | "queued"
  | "running"
  | "succeeded"
  | "failed"
  | "aborted"
  | "negative";

export interface ResearchRun {
  readonly runId: string;
  readonly specId: string;
  readonly taskId?: string;
  readonly status: ResearchRunStatus;
  readonly isBaseline?: boolean;
  readonly snapshot: CodeSnapshot;
  readonly env: EnvFingerprint;
  readonly exitCode?: number;
  readonly anomalyFlags: readonly AnomalyFlag[];
  readonly reproduceCommand?: string;
  readonly startedAt: string;
  readonly finishedAt?: string;
}

export type MetricSource = "metrics_jsonl" | "summary_json" | "stdout_regex";

export interface MetricSample {
  readonly runId: string;
  readonly artifactId?: string;
  readonly name: string;
  readonly step: number;
  readonly value: number;
  readonly isNaN?: boolean;
  readonly unit?: string;
  readonly source: MetricSource;
  readonly recordedAt: string;
}

export interface ArtifactRef {
  readonly artifactId: string;
  readonly runId: string;
  readonly kind: string;
  readonly path: string;
  readonly sha256: string;
  readonly sizeBytes: number;
}

export interface DataLeakCheckResult {
  readonly passed: boolean;
  readonly detail?: string;
  readonly overlappingKeys?: readonly string[];
}

/**
 * Conclusion strictly separates objective experimentalObservation from
 * subjective modelInterpretation (ADE §8.1).
 */
export interface Conclusion {
  readonly conclusionId: string;
  readonly questionId: string;
  readonly hypothesisId: string;
  readonly runIds: readonly string[];
  readonly artifactRefs: readonly ArtifactRef[];
  readonly experimentalObservation: string;
  readonly modelInterpretation: string;
  readonly anomalyFlags?: readonly AnomalyFlag[];
  readonly outcome?: string;
  readonly createdAt: string;
}

export interface CommandResult {
  readonly exitCode: number;
  readonly stdout: string;
  readonly stderr: string;
}

export type ShellCommandExecutor = (
  argv: readonly string[],
  cwd?: string,
  env?: Readonly<Record<string, string>>,
) => Promise<CommandResult>;

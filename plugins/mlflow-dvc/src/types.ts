export const MLFLOW_DVC_PLUGIN_ID = "neowarp.mlflow-dvc" as const;
export const RESEARCH_VERSION_1 = 1 as const;
export const RESEARCH_SCHEMA_VERSION = "research/v1" as const;
export const DATASET_ACCESS_MODE_READ_ONLY = "read_only" as const;
export const DATASET_MATERIALIZATION_ZERO_COPY = "zero_copy" as const;

export type SyncProvider = "mlflow" | "dvc";
export type SyncDirection = "push" | "pull" | "bidirectional";

export interface AuthHeaderRef {
  readonly header_name: string;
  readonly secret_ref: string;
  readonly scheme?: "Bearer" | "Basic" | "ApiKey";
}

export interface ExperimentSyncSpec {
  readonly version: 1;
  readonly schema_version: "research/v1";
  readonly provider: SyncProvider;
  readonly direction: SyncDirection;
  readonly endpoint_uri: string;
  readonly experiment_name?: string;
  readonly run_ids?: readonly string[];
  readonly read_only_dataset_guard: boolean;
  readonly dry_run?: boolean;
  readonly auth_header_ref?: AuthHeaderRef;
}

export interface SyncConflict {
  readonly entity_id: string;
  readonly field: string;
  readonly reason: string;
}

export interface ExperimentSyncResult {
  readonly provider: SyncProvider;
  readonly synced_count: number;
  readonly skipped_count: number;
  readonly conflicts: readonly SyncConflict[];
  readonly completed_at: string;
  readonly dry_run?: boolean;
}

export type SnapshotMode = "clean_worktree" | "exp_ref" | "dirty_patch";

export interface CodeSnapshot {
  readonly mode: SnapshotMode;
  readonly commit_sha?: string;
  readonly ref?: string;
  readonly dirty?: boolean;
}

export interface EnvFingerprint {
  readonly interpreter_path: string;
  readonly venv_or_conda?: string;
  readonly packages_freeze_hash: string;
  readonly packages_lock_ref?: string;
  readonly cuda_version?: string;
  readonly cudnn_version?: string;
  readonly driver_version?: string;
}

export interface DatasetRef {
  readonly dataset_id: string;
  readonly path: string;
  readonly manifest_checksum: string;
  readonly read_only: boolean;
}

export interface CheckpointPolicy {
  readonly mode: string;
  readonly max_checkpoints?: number;
  readonly max_total_bytes?: number;
}

export interface NeoWarpExperimentSpec {
  readonly spec_id: string;
  readonly goal_id: string;
  readonly question_id: string;
  readonly hypothesis_id: string;
  readonly controlled_variable: string;
  readonly falsification_criteria: string;
  readonly stop_rule: string;
  readonly snapshot: CodeSnapshot;
  readonly env: EnvFingerprint;
  readonly datasets?: readonly DatasetRef[];
  readonly checkpoints: CheckpointPolicy;
  readonly command: readonly string[];
  readonly created_at: string;
}

export type ResearchRunStatus =
  | "queued"
  | "running"
  | "succeeded"
  | "failed"
  | "aborted"
  | "negative";

export type AnomalyFlag =
  | "AbnormalExit"
  | "MissingFile"
  | "NaNMetric"
  | "DataLeakageFailed";

export interface NeoWarpResearchRun {
  readonly run_id: string;
  readonly spec_id: string;
  readonly task_id?: string;
  readonly status: ResearchRunStatus;
  readonly is_baseline?: boolean;
  readonly snapshot: CodeSnapshot;
  readonly env: EnvFingerprint;
  readonly exit_code?: number;
  readonly anomaly_flags?: readonly AnomalyFlag[];
  readonly reproduce_command?: string;
  readonly started_at: string;
  readonly finished_at?: string;
}

export type MetricSource = "metrics_jsonl" | "summary_json" | "stdout_regex";

export interface NeoWarpMetricSample {
  readonly run_id: string;
  readonly artifact_id?: string;
  readonly name: string;
  readonly step: number;
  readonly value: number;
  readonly is_nan?: boolean;
  readonly unit?: string;
  readonly source: MetricSource;
  readonly recorded_at: string;
}

export interface NeoWarpArtifactRef {
  readonly artifact_id: string;
  readonly run_id: string;
  readonly kind: string;
  readonly path: string;
  readonly sha256: string;
  readonly size_bytes: number;
}

export interface DatasetFileChecksum {
  readonly rel_path: string;
  readonly size_bytes: number;
  readonly sha256: string;
}

export interface NeoWarpDatasetManifest {
  readonly version: 1;
  readonly schema_version: "research/v1";
  readonly dataset_id: string;
  readonly name: string;
  readonly root_path: string;
  readonly access_mode: typeof DATASET_ACCESS_MODE_READ_ONLY;
  readonly materialization: typeof DATASET_MATERIALIZATION_ZERO_COPY;
  readonly manifest_sha256: string;
  readonly file_count: number;
  readonly total_bytes: number;
  readonly entries?: readonly DatasetFileChecksum[];
  readonly verified_at: string;
}

export type MLflowRunStatus =
  | "SCHEDULED"
  | "RUNNING"
  | "FINISHED"
  | "FAILED"
  | "KILLED";

export interface MLflowParam {
  readonly key: string;
  readonly value: string;
}

export interface MLflowMetric {
  readonly key: string;
  readonly value: number;
  readonly timestamp: number;
  readonly step: number;
}

export interface MLflowTag {
  readonly key: string;
  readonly value: string;
}

export interface MLflowArtifactRecord {
  readonly path: string;
  readonly is_dir: false;
  readonly file_size: number;
  readonly sha256: string;
  readonly kind: string;
  readonly artifact_id: string;
}

export interface MLflowRunPayload {
  readonly run_id: string;
  readonly experiment_name: string;
  readonly status: MLflowRunStatus;
  readonly start_time: number;
  readonly end_time?: number;
  readonly idempotency_key: string;
  readonly params: readonly MLflowParam[];
  readonly metrics: readonly MLflowMetric[];
  readonly tags: readonly MLflowTag[];
  readonly artifacts: readonly MLflowArtifactRecord[];
}

export interface DvcOutEntry {
  readonly path: string;
  readonly hash: "sha256" | "md5";
  readonly checksum: string;
  readonly size: number;
  readonly nfiles?: number;
  readonly desc?: string;
}

export interface DvcFileManifest {
  readonly outs: readonly DvcOutEntry[];
  readonly meta: Readonly<Record<string, string>>;
}

export interface DvcLockStage {
  readonly cmd: string;
  readonly deps: readonly DvcOutEntry[];
  readonly outs: readonly DvcOutEntry[];
}

export interface DvcLockManifest {
  readonly schema: "2.0";
  readonly stages: Readonly<Record<string, DvcLockStage>>;
}

export class SyncValidationError extends Error {
  readonly code: string;

  constructor(code: string, message: string) {
    super(message);
    this.name = "SyncValidationError";
    this.code = code;
  }
}

import { createHash } from "node:crypto";
import {
  SyncValidationError,
  type AnomalyFlag,
  type AuthHeaderRef,
  type ExperimentSyncResult,
  type ExperimentSyncSpec,
  type MLflowArtifactRecord,
  type MLflowMetric,
  type MLflowParam,
  type MLflowRunPayload,
  type MLflowRunStatus,
  type MLflowTag,
  type NeoWarpArtifactRef,
  type NeoWarpExperimentSpec,
  type NeoWarpMetricSample,
  type NeoWarpResearchRun,
  type ResearchRunStatus,
  type SnapshotMode,
  type SyncConflict,
} from "./types.ts";
import {
  isValidSha256Hex,
  validateAuthHeaderRef,
  validateExperimentSyncSpec,
  validateSafePath,
} from "./security.ts";

export interface NeoWarpRunBundle {
  readonly spec: NeoWarpExperimentSpec;
  readonly run: NeoWarpResearchRun;
  readonly metrics: readonly NeoWarpMetricSample[];
  readonly artifacts: readonly NeoWarpArtifactRef[];
}

export interface MLflowRemoteStore {
  listRuns(
    experimentName: string,
    authRef?: AuthHeaderRef,
  ): Promise<readonly MLflowRunPayload[]>;
  upsertRun(
    payload: MLflowRunPayload,
    authRef?: AuthHeaderRef,
  ): Promise<void>;
}

export interface MLflowSyncOutput {
  readonly result: ExperimentSyncResult;
  readonly pulledBundles: readonly NeoWarpRunBundle[];
  readonly pushedPayloads: readonly MLflowRunPayload[];
}

function toMLflowStatus(status: ResearchRunStatus): MLflowRunStatus {
  switch (status) {
    case "queued":
      return "SCHEDULED";
    case "running":
      return "RUNNING";
    case "succeeded":
    case "negative":
      return "FINISHED";
    case "failed":
      return "FAILED";
    case "aborted":
      return "KILLED";
  }
}

function fromMLflowStatus(
  status: MLflowRunStatus,
  neowarpStatusTag?: string,
): ResearchRunStatus {
  if (
    neowarpStatusTag === "queued" ||
    neowarpStatusTag === "running" ||
    neowarpStatusTag === "succeeded" ||
    neowarpStatusTag === "failed" ||
    neowarpStatusTag === "aborted" ||
    neowarpStatusTag === "negative"
  ) {
    return neowarpStatusTag;
  }
  switch (status) {
    case "SCHEDULED":
      return "queued";
    case "RUNNING":
      return "running";
    case "FINISHED":
      return "succeeded";
    case "FAILED":
      return "failed";
    case "KILLED":
      return "aborted";
  }
}

function toEpochMs(iso: string): number {
  const parsed = Date.parse(iso);
  return Number.isFinite(parsed) ? parsed : 0;
}

function sortByKey<T extends { readonly key: string }>(items: readonly T[]): T[] {
  return [...items].sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
}

/**
 * Idempotently maps a NeoWarp ExperimentSpec + ResearchRun + Metrics +
 * Artifacts (metadata only, zero data copying) into an MLflowRunPayload.
 */
export function mapNeoWarpToMLflow(
  bundle: NeoWarpRunBundle,
  experimentName?: string,
): MLflowRunPayload {
  const { spec, run, metrics, artifacts } = bundle;
  if (run.run_id.trim().length === 0 || spec.spec_id.trim().length === 0) {
    throw new SyncValidationError("INVALID_RUN", "run_id and spec_id are required");
  }
  if (run.spec_id !== spec.spec_id) {
    throw new SyncValidationError(
      "INVALID_RUN",
      `run.spec_id (${run.spec_id}) != spec.spec_id (${spec.spec_id})`,
    );
  }
  if (run.snapshot.mode === "dirty_patch" || run.snapshot.dirty) {
    throw new SyncValidationError(
      "DIRTY_SNAPSHOT",
      "dirty_patch snapshots cannot be synced to MLflow",
    );
  }

  const expName =
    experimentName !== undefined && experimentName.trim().length > 0
      ? experimentName.trim()
      : spec.goal_id;

  const params: MLflowParam[] = sortByKey([
    { key: "controlled_variable", value: spec.controlled_variable },
    { key: "falsification_criteria", value: spec.falsification_criteria },
    { key: "stop_rule", value: spec.stop_rule },
    { key: "checkpoint_mode", value: spec.checkpoints.mode },
    { key: "command", value: spec.command.join(" ") },
    { key: "env.interpreter_path", value: run.env.interpreter_path },
    { key: "env.packages_freeze_hash", value: run.env.packages_freeze_hash },
    { key: "snapshot.mode", value: run.snapshot.mode },
    ...(run.snapshot.commit_sha !== undefined
      ? [{ key: "snapshot.commit_sha", value: run.snapshot.commit_sha }]
      : []),
    ...(run.snapshot.ref !== undefined
      ? [{ key: "snapshot.ref", value: run.snapshot.ref }]
      : []),
    ...(run.env.venv_or_conda !== undefined
      ? [{ key: "env.venv_or_conda", value: run.env.venv_or_conda }]
      : []),
    ...(run.env.cuda_version !== undefined
      ? [{ key: "env.cuda_version", value: run.env.cuda_version }]
      : []),
  ]);

  const nanMetrics: string[] = [];
  const mappedMetrics: MLflowMetric[] = [];
  for (const m of metrics) {
    if (m.run_id !== run.run_id) {
      continue;
    }
    if (m.is_nan || !Number.isFinite(m.value)) {
      nanMetrics.push(`${m.name}@${m.step}`);
      continue;
    }
    mappedMetrics.push({
      key: m.name,
      value: m.value,
      timestamp: toEpochMs(m.recorded_at),
      step: m.step,
    });
  }
  mappedMetrics.sort((a, b) => {
    if (a.key !== b.key) {
      return a.key < b.key ? -1 : 1;
    }
    return a.step - b.step;
  });

  // Zero-copy artifact mapping: records metadata & SHA-256 only.
  const mappedArtifacts: MLflowArtifactRecord[] = artifacts
    .filter((a) => a.run_id === run.run_id)
    .map((a) => {
      validateSafePath(a.path, "artifact.path");
      if (!isValidSha256Hex(a.sha256)) {
        throw new SyncValidationError(
          "INVALID_ARTIFACT",
          `artifact "${a.artifact_id}" sha256 must be 64 lowercase hex chars`,
        );
      }
      return {
        artifact_id: a.artifact_id,
        path: a.path,
        is_dir: false as const,
        file_size: a.size_bytes,
        sha256: a.sha256,
        kind: a.kind,
      };
    })
    .sort((a, b) => (a.artifact_id < b.artifact_id ? -1 : a.artifact_id > b.artifact_id ? 1 : 0));

  const tags: MLflowTag[] = sortByKey([
    { key: "neowarp.spec_id", value: spec.spec_id },
    { key: "neowarp.goal_id", value: spec.goal_id },
    { key: "neowarp.question_id", value: spec.question_id },
    { key: "neowarp.hypothesis_id", value: spec.hypothesis_id },
    { key: "neowarp.run_id", value: run.run_id },
    { key: "neowarp.status", value: run.status },
    { key: "neowarp.is_baseline", value: String(Boolean(run.is_baseline)) },
    {
      key: "neowarp.anomaly_flags",
      value: [...(run.anomaly_flags ?? [])].sort().join(","),
    },
    ...(nanMetrics.length > 0
      ? [{ key: "neowarp.nan_metrics", value: [...nanMetrics].sort().join(",") }]
      : []),
    ...(run.exit_code !== undefined
      ? [{ key: "neowarp.exit_code", value: String(run.exit_code) }]
      : []),
    ...(run.reproduce_command !== undefined
      ? [{ key: "neowarp.reproduce_command", value: run.reproduce_command }]
      : []),
    { key: "neowarp.spec_created_at", value: spec.created_at },
  ]);

  const base = {
    run_id: run.run_id,
    experiment_name: expName,
    status: toMLflowStatus(run.status),
    start_time: toEpochMs(run.started_at),
    ...(run.finished_at !== undefined ? { end_time: toEpochMs(run.finished_at) } : {}),
    params,
    metrics: mappedMetrics,
    tags,
    artifacts: mappedArtifacts,
  };

  const idempotencyKey = createHash("sha256")
    .update(JSON.stringify(base), "utf8")
    .digest("hex");

  return {
    ...base,
    idempotency_key: idempotencyKey,
  };
}

/**
 * Reconstructs a NeoWarpRunBundle from an MLflowRunPayload deterministically.
 */
export function mapMLflowToNeoWarp(payload: MLflowRunPayload): NeoWarpRunBundle {
  const paramMap = new Map(payload.params.map((p) => [p.key, p.value]));
  const tagMap = new Map(payload.tags.map((t) => [t.key, t.value]));

  const specId = tagMap.get("neowarp.spec_id") ?? `mlflow-spec-${payload.run_id}`;
  const snapshotMode = (paramMap.get("snapshot.mode") ?? "clean_worktree") as SnapshotMode;
  if (snapshotMode === "dirty_patch") {
    throw new SyncValidationError(
      "DIRTY_SNAPSHOT",
      "remote MLflow payload contains forbidden dirty_patch snapshot",
    );
  }
  const commitSha = paramMap.get("snapshot.commit_sha");
  const snapRef = paramMap.get("snapshot.ref");

  const snapshot = {
    mode: snapshotMode,
    ...(commitSha !== undefined ? { commit_sha: commitSha } : {}),
    ...(snapRef !== undefined ? { ref: snapRef } : {}),
  };

  const venv = paramMap.get("env.venv_or_conda");
  const cuda = paramMap.get("env.cuda_version");
  const env = {
    interpreter_path: paramMap.get("env.interpreter_path") ?? "unknown",
    packages_freeze_hash: paramMap.get("env.packages_freeze_hash") ?? "unknown",
    ...(venv !== undefined ? { venv_or_conda: venv } : {}),
    ...(cuda !== undefined ? { cuda_version: cuda } : {}),
  };

  const commandStr = paramMap.get("command") ?? "";
  const spec: NeoWarpExperimentSpec = {
    spec_id: specId,
    goal_id: tagMap.get("neowarp.goal_id") ?? payload.experiment_name,
    question_id: tagMap.get("neowarp.question_id") ?? "imported",
    hypothesis_id: tagMap.get("neowarp.hypothesis_id") ?? "imported",
    controlled_variable: paramMap.get("controlled_variable") ?? "imported",
    falsification_criteria: paramMap.get("falsification_criteria") ?? "imported",
    stop_rule: paramMap.get("stop_rule") ?? "imported",
    snapshot,
    env,
    checkpoints: { mode: paramMap.get("checkpoint_mode") ?? "best+last" },
    command: commandStr.length > 0 ? commandStr.split(" ") : ["imported"],
    created_at:
      tagMap.get("neowarp.spec_created_at") ??
      new Date(payload.start_time).toISOString(),
  };

  const anomalyRaw = tagMap.get("neowarp.anomaly_flags") ?? "";
  const anomalyFlags = anomalyRaw
    .split(",")
    .map((s) => s.trim())
    .filter((s): s is AnomalyFlag => s.length > 0);

  const exitRaw = tagMap.get("neowarp.exit_code");
  const exitCode = exitRaw !== undefined ? Number.parseInt(exitRaw, 10) : undefined;
  const reproCmd = tagMap.get("neowarp.reproduce_command");

  const run: NeoWarpResearchRun = {
    run_id: payload.run_id,
    spec_id: specId,
    status: fromMLflowStatus(payload.status, tagMap.get("neowarp.status")),
    is_baseline: tagMap.get("neowarp.is_baseline") === "true",
    snapshot,
    env,
    ...(exitCode !== undefined && Number.isInteger(exitCode)
      ? { exit_code: exitCode }
      : {}),
    ...(anomalyFlags.length > 0 ? { anomaly_flags: anomalyFlags } : {}),
    ...(reproCmd !== undefined ? { reproduce_command: reproCmd } : {}),
    started_at: new Date(payload.start_time).toISOString(),
    ...(payload.end_time !== undefined
      ? { finished_at: new Date(payload.end_time).toISOString() }
      : {}),
  };

  const metrics: NeoWarpMetricSample[] = payload.metrics.map((m) => ({
    run_id: payload.run_id,
    name: m.key,
    step: m.step,
    value: m.value,
    source: "summary_json" as const,
    recorded_at: new Date(m.timestamp).toISOString(),
  }));

  const nanRaw = tagMap.get("neowarp.nan_metrics") ?? "";
  if (nanRaw.length > 0) {
    for (const token of nanRaw.split(",")) {
      const [name, stepStr] = token.split("@");
      if (name !== undefined && name.length > 0) {
        const step = Number.parseInt(stepStr ?? "0", 10);
        metrics.push({
          run_id: payload.run_id,
          name,
          step: Number.isInteger(step) ? step : 0,
          value: 0,
          is_nan: true,
          source: "summary_json",
          recorded_at: new Date(payload.start_time).toISOString(),
        });
      }
    }
  }

  const artifacts: NeoWarpArtifactRef[] = payload.artifacts.map((a) => {
    validateSafePath(a.path, "mlflow.artifact.path");
    if (!isValidSha256Hex(a.sha256)) {
      throw new SyncValidationError(
        "INVALID_ARTIFACT",
        `remote artifact "${a.artifact_id}" sha256 must be 64 lowercase hex chars`,
      );
    }
    if (!Number.isInteger(a.file_size) || a.file_size < 0) {
      throw new SyncValidationError(
        "INVALID_ARTIFACT",
        `remote artifact "${a.artifact_id}" has invalid file_size`,
      );
    }
    return {
      artifact_id: a.artifact_id,
      run_id: payload.run_id,
      kind: a.kind,
      path: a.path,
      sha256: a.sha256,
      size_bytes: a.file_size,
    };
  });

  return { spec, run, metrics, artifacts };
}

function detectMLflowConflicts(
  local: MLflowRunPayload,
  remote: MLflowRunPayload,
): SyncConflict[] {
  const conflicts: SyncConflict[] = [];
  if (local.idempotency_key === remote.idempotency_key) {
    return conflicts;
  }
  if (local.status !== remote.status) {
    conflicts.push({
      entity_id: local.run_id,
      field: "status",
      reason: `local=${local.status} differs from remote=${remote.status}`,
    });
  }
  const localCommit = local.params.find((p) => p.key === "snapshot.commit_sha")?.value;
  const remoteCommit = remote.params.find((p) => p.key === "snapshot.commit_sha")?.value;
  if (localCommit !== remoteCommit) {
    conflicts.push({
      entity_id: local.run_id,
      field: "snapshot.commit_sha",
      reason: `local=${localCommit ?? ""} differs from remote=${remoteCommit ?? ""}`,
    });
  }
  if (conflicts.length === 0) {
    conflicts.push({
      entity_id: local.run_id,
      field: "payload",
      reason: `idempotency_key diverged (local=${local.idempotency_key.slice(0, 12)}, remote=${remote.idempotency_key.slice(0, 12)})`,
    });
  }
  return conflicts;
}

/**
 * Performs idempotent MLflow synchronization without copying raw dataset or
 * artifact files. Repeated runs with unchanged inputs yield synced_count=0.
 */
export async function syncMLflow(
  spec: ExperimentSyncSpec,
  localBundles: readonly NeoWarpRunBundle[],
  remoteStore: MLflowRemoteStore,
): Promise<MLflowSyncOutput> {
  validateExperimentSyncSpec(spec);
  if (spec.provider !== "mlflow") {
    throw new SyncValidationError("INVALID_SPEC", "syncMLflow requires provider=mlflow");
  }
  if (spec.auth_header_ref !== undefined) {
    validateAuthHeaderRef(spec.auth_header_ref);
  }

  const filterIds =
    spec.run_ids !== undefined && spec.run_ids.length > 0
      ? new Set(spec.run_ids)
      : null;

  const experimentName = spec.experiment_name ?? "default";
  const remoteRuns = await remoteStore.listRuns(experimentName, spec.auth_header_ref);
  const remoteById = new Map<string, MLflowRunPayload>();
  for (const r of remoteRuns) {
    if (filterIds === null || filterIds.has(r.run_id)) {
      remoteById.set(r.run_id, r);
    }
  }

  const localPayloads = new Map<string, MLflowRunPayload>();
  for (const bundle of localBundles) {
    if (filterIds !== null && !filterIds.has(bundle.run.run_id)) {
      continue;
    }
    const payload = mapNeoWarpToMLflow(bundle, experimentName);
    localPayloads.set(payload.run_id, payload);
  }

  let syncedCount = 0;
  let skippedCount = 0;
  const conflicts: SyncConflict[] = [];
  const pushedPayloads: MLflowRunPayload[] = [];
  const pulledBundles: NeoWarpRunBundle[] = [];

  if (spec.direction === "push" || spec.direction === "bidirectional") {
    for (const [runId, localPayload] of localPayloads) {
      const existing = remoteById.get(runId);
      if (existing !== undefined) {
        if (existing.idempotency_key === localPayload.idempotency_key) {
          skippedCount += 1;
          continue;
        }
        conflicts.push(...detectMLflowConflicts(localPayload, existing));
        continue;
      }
      if (!spec.dry_run) {
        await remoteStore.upsertRun(localPayload, spec.auth_header_ref);
      }
      pushedPayloads.push(localPayload);
      syncedCount += 1;
    }
  }

  if (spec.direction === "pull" || spec.direction === "bidirectional") {
    for (const [runId, remotePayload] of remoteById) {
      const existingLocal = localPayloads.get(runId);
      if (existingLocal !== undefined) {
        if (spec.direction === "pull") {
          if (existingLocal.idempotency_key === remotePayload.idempotency_key) {
            skippedCount += 1;
          } else {
            conflicts.push(...detectMLflowConflicts(existingLocal, remotePayload));
          }
        }
        continue;
      }
      pulledBundles.push(mapMLflowToNeoWarp(remotePayload));
      syncedCount += 1;
    }
  }

  const result: {
    provider: "mlflow";
    synced_count: number;
    skipped_count: number;
    conflicts: readonly SyncConflict[];
    completed_at: string;
    dry_run?: boolean;
  } = {
    provider: "mlflow",
    synced_count: syncedCount,
    skipped_count: skippedCount,
    conflicts,
    completed_at: new Date().toISOString(),
  };
  if (spec.dry_run) {
    result.dry_run = true;
  }

  return {
    result,
    pulledBundles,
    pushedPayloads,
  };
}

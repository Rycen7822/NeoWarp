import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { PassThrough } from "node:stream";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  validatePluginManifest,
} from "../../../packages/plugin-sdk/src/index.ts";
import {
  buildDvcLockManifest,
  mapDatasetManifestToDvc,
  mapDvcToDatasetManifest,
  parseDvcFile,
  parseDvcLock,
  serializeDvcFile,
  serializeDvcLock,
  syncDvcManifests,
} from "./dvc.ts";
import {
  mapMLflowToNeoWarp,
  mapNeoWarpToMLflow,
  syncMLflow,
  type MLflowRemoteStore,
  type NeoWarpRunBundle,
} from "./mlflow.ts";
import { MLflowDvcPlugin } from "./plugin.ts";
import {
  computeManifestSha256,
  validateAuthHeaderRef,
  validateExperimentSyncSpec,
} from "./security.ts";
import {
  DATASET_ACCESS_MODE_READ_ONLY,
  DATASET_MATERIALIZATION_ZERO_COPY,
  SyncValidationError,
  type ExperimentSyncSpec,
  type MLflowRunPayload,
  type NeoWarpDatasetManifest,
} from "./types.ts";

const HERE = dirname(fileURLToPath(import.meta.url));
const TEST_SHA =
  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";
const ALT_SHA = "a".repeat(64);

function sampleBundle(runId = "run-001", commitSha = "abc1234"): NeoWarpRunBundle {
  return {
    spec: {
      spec_id: "spec-lr-ablation",
      goal_id: "goal-loss-opt",
      question_id: "q-01",
      hypothesis_id: "hyp-01",
      controlled_variable: "learning_rate=3e-4",
      falsification_criteria: "val_loss <= 0.85",
      stop_rule: "2000 steps or NaN",
      snapshot: { mode: "clean_worktree", commit_sha: commitSha },
      env: {
        interpreter_path: "/opt/conda/envs/ml/bin/python",
        venv_or_conda: "conda:ml",
        packages_freeze_hash: TEST_SHA,
        cuda_version: "12.4",
      },
      checkpoints: { mode: "best+last", max_checkpoints: 2 },
      command: ["python", "train.py", "--lr", "3e-4"],
      created_at: "2026-12-12T10:00:00.000Z",
    },
    run: {
      run_id: runId,
      spec_id: "spec-lr-ablation",
      status: "negative",
      is_baseline: false,
      snapshot: { mode: "clean_worktree", commit_sha: commitSha },
      env: {
        interpreter_path: "/opt/conda/envs/ml/bin/python",
        venv_or_conda: "conda:ml",
        packages_freeze_hash: TEST_SHA,
        cuda_version: "12.4",
      },
      exit_code: 0,
      anomaly_flags: ["NaNMetric"],
      reproduce_command: "python train.py --lr 3e-4",
      started_at: "2026-12-12T10:01:00.000Z",
      finished_at: "2026-12-12T10:15:00.000Z",
    },
    metrics: [
      {
        run_id: runId,
        name: "val_loss",
        step: 100,
        value: 0.92,
        source: "metrics_jsonl",
        recorded_at: "2026-12-12T10:05:00.000Z",
      },
      {
        run_id: runId,
        name: "grad_norm",
        step: 200,
        value: 0,
        is_nan: true,
        source: "metrics_jsonl",
        recorded_at: "2026-12-12T10:06:00.000Z",
      },
    ],
    artifacts: [
      {
        artifact_id: "art-loss-png",
        run_id: runId,
        kind: "plot_png",
        path: "artifacts/loss.png",
        sha256: TEST_SHA,
        size_bytes: 24576,
      },
    ],
  };
}

function sampleDatasetManifest(): NeoWarpDatasetManifest {
  const entries = [
    { rel_path: "val/shard-000.parquet", size_bytes: 2048, sha256: TEST_SHA },
    { rel_path: "train/shard-000.parquet", size_bytes: 4096, sha256: ALT_SHA },
  ];
  const manifestSha = computeManifestSha256(entries);
  return {
    version: 1,
    schema_version: "research/v1",
    dataset_id: "ds-imagenet-mini",
    name: "ImageNet Mini",
    root_path: "/mnt/datasets/imagenet-mini",
    access_mode: DATASET_ACCESS_MODE_READ_ONLY,
    materialization: DATASET_MATERIALIZATION_ZERO_COPY,
    manifest_sha256: manifestSha,
    file_count: 2,
    total_bytes: 6144,
    entries,
    verified_at: "2026-12-12T10:00:00.000Z",
  };
}

test("manifest validates against plugin-sdk", () => {
  const raw = readFileSync(join(HERE, "..", "neowarp-plugin.json"), "utf8");
  const manifest = JSON.parse(raw);
  assert.deepEqual(validatePluginManifest(manifest), []);
});

test("security validation rejects embedded creds, remote http, raw tokens, and unsafe dataset guard", () => {
  const validSpec: ExperimentSyncSpec = {
    version: 1,
    schema_version: "research/v1",
    provider: "mlflow",
    direction: "push",
    endpoint_uri: "https://mlflow.internal.example/api",
    experiment_name: "exp-alpha",
    read_only_dataset_guard: true,
    auth_header_ref: {
      header_name: "Authorization",
      secret_ref: "env:MLFLOW_TRACKING_TOKEN",
      scheme: "Bearer",
    },
  };
  assert.doesNotThrow(() => validateExperimentSyncSpec(validSpec));

  // Loopback HTTP allowed.
  assert.doesNotThrow(() =>
    validateExperimentSyncSpec({
      ...validSpec,
      endpoint_uri: "http://127.0.0.1:5000",
    }),
  );

  // Remote plaintext HTTP rejected.
  assert.throws(
    () =>
      validateExperimentSyncSpec({
        ...validSpec,
        endpoint_uri: "http://mlflow.example.com:5000",
      }),
    SyncValidationError,
  );

  // Embedded credentials in URI rejected.
  assert.throws(
    () =>
      validateExperimentSyncSpec({
        ...validSpec,
        endpoint_uri: "https://user:supersecret@mlflow.internal.example",
      }),
    SyncValidationError,
  );

  // read_only_dataset_guard=false rejected.
  assert.throws(
    () =>
      validateExperimentSyncSpec({
        ...validSpec,
        read_only_dataset_guard: false,
      }),
    SyncValidationError,
  );

  // Raw token in secret_ref rejected; CRLF header injection rejected.
  assert.throws(
    () =>
      validateAuthHeaderRef({
        header_name: "Authorization",
        secret_ref: "ghp_rawSuperSecretTokenValue12345",
        scheme: "Bearer",
      }),
    SyncValidationError,
  );
  assert.throws(
    () =>
      validateAuthHeaderRef({
        header_name: "X-Auth\r\nEvil",
        secret_ref: "env:TOKEN",
      }),
    SyncValidationError,
  );
  // Query-string credentials, hop-by-hop header override, and secret_ref traversal rejected.
  assert.throws(
    () =>
      validateExperimentSyncSpec({
        ...validSpec,
        endpoint_uri: "https://mlflow.internal.example/api?token=leaked",
      }),
    SyncValidationError,
  );
  assert.throws(
    () =>
      validateAuthHeaderRef({
        header_name: "Host",
        secret_ref: "env:TOKEN",
      }),
    SyncValidationError,
  );
  assert.throws(
    () =>
      validateAuthHeaderRef({
        header_name: "Authorization",
        secret_ref: "secret:../other/key",
      }),
    SyncValidationError,
  );
});

test("MLflow bidirectional mapping is idempotent, preserves negative runs, and detects conflicts", async () => {
  const bundle = sampleBundle("run-neg-1", "deadbeef");
  const payload1 = mapNeoWarpToMLflow(bundle, "exp-loss");
  const payload2 = mapNeoWarpToMLflow(bundle, "exp-loss");
  assert.equal(payload1.idempotency_key, payload2.idempotency_key);
  assert.equal(payload1.status, "FINISHED");

  // Round-trip preserves negative result status, NaN metric marker, and artifact SHA-256.
  const roundTripped = mapMLflowToNeoWarp(payload1);
  assert.equal(roundTripped.run.status, "negative");
  assert.equal(roundTripped.run.run_id, "run-neg-1");
  assert.equal(roundTripped.artifacts[0]?.sha256, TEST_SHA);
  assert.ok(roundTripped.metrics.some((m) => m.name === "grad_norm" && m.is_nan));

  const remoteMap = new Map<string, MLflowRunPayload>();
  const store: MLflowRemoteStore = {
    async listRuns(): Promise<readonly MLflowRunPayload[]> {
      return [...remoteMap.values()];
    },
    async upsertRun(p): Promise<void> {
      remoteMap.set(p.run_id, p);
    },
  };

  const spec: ExperimentSyncSpec = {
    version: 1,
    schema_version: "research/v1",
    provider: "mlflow",
    direction: "bidirectional",
    endpoint_uri: "https://mlflow.internal.example/api",
    experiment_name: "exp-loss",
    read_only_dataset_guard: true,
    auth_header_ref: {
      header_name: "Authorization",
      secret_ref: "secret:mlflow/api-token",
      scheme: "Bearer",
    },
  };

  // First sync pushes 1 run.
  const first = await syncMLflow(spec, [bundle], store);
  assert.equal(first.result.synced_count, 1);
  assert.equal(first.result.skipped_count, 0);
  assert.equal(first.result.conflicts.length, 0);

  // Second identical sync is idempotent: 0 synced, 1 skipped, 0 conflicts.
  const second = await syncMLflow(spec, [bundle], store);
  assert.equal(second.result.synced_count, 0);
  assert.equal(second.result.skipped_count, 1);
  assert.equal(second.result.conflicts.length, 0);

  // Divergent local commit triggers conflict instead of silent overwrite.
  const modified = sampleBundle("run-neg-1", "cafebabe");
  const conflictRes = await syncMLflow(spec, [modified], store);
  assert.equal(conflictRes.result.synced_count, 0);
  assert.equal(conflictRes.result.conflicts.length, 1);
  assert.equal(conflictRes.result.conflicts[0]?.field, "snapshot.commit_sha");
});

test("DVC .dvc and dvc.lock round-trip, order-independent manifest checksum, and idempotent sync", () => {
  const manifest = sampleDatasetManifest();
  // Checksum order-independence matches Go's ComputeManifestSHA256.
  const reversedEntries = [...manifest.entries!].reverse();
  assert.equal(computeManifestSha256(reversedEntries), manifest.manifest_sha256);

  // .dvc round-trip.
  const dvcObj = mapDatasetManifestToDvc(manifest);
  const dvcYaml = serializeDvcFile(dvcObj);
  const parsedDvc = parseDvcFile(dvcYaml);
  const restored = mapDvcToDatasetManifest(parsedDvc);
  assert.equal(restored.dataset_id, manifest.dataset_id);
  assert.equal(restored.manifest_sha256, manifest.manifest_sha256);
  assert.equal(restored.access_mode, "read_only");
  assert.equal(restored.materialization, "zero_copy");

  // dvc.lock round-trip.
  const bundle = sampleBundle("run-dvc-1");
  const lock = buildDvcLockManifest([
    {
      stageName: "train_stage",
      spec: bundle.spec,
      run: bundle.run,
      datasets: [manifest],
      artifacts: bundle.artifacts,
    },
  ]);
  const lockYaml = serializeDvcLock(lock);
  const parsedLock = parseDvcLock(lockYaml);
  assert.equal(parsedLock.schema, "2.0");
  assert.equal(parsedLock.stages["train_stage"]?.deps[0]?.checksum, manifest.manifest_sha256);
  assert.equal(parsedLock.stages["train_stage"]?.outs[0]?.checksum, TEST_SHA);

  // Idempotent DVC sync & conflict detection.
  const dvcSpec: ExperimentSyncSpec = {
    version: 1,
    schema_version: "research/v1",
    provider: "dvc",
    direction: "bidirectional",
    endpoint_uri: "s3://research-bucket/dvc-cache",
    read_only_dataset_guard: true,
  };
  const pushRes = syncDvcManifests(dvcSpec, [manifest], {});
  assert.equal(pushRes.result.synced_count, 1);
  assert.ok(pushRes.exportedDvcFiles["ds-imagenet-mini.dvc"]);

  const idempotentRes = syncDvcManifests(dvcSpec, [manifest], pushRes.exportedDvcFiles);
  assert.equal(idempotentRes.result.synced_count, 0);
  assert.equal(idempotentRes.result.skipped_count, 1);
  assert.equal(idempotentRes.result.conflicts.length, 0);

  // Checksum mismatch reports conflict without copying or mutating dataset.
  const tamperedYaml = dvcYaml.replace(manifest.manifest_sha256, "f".repeat(64));
  const conflictRes = syncDvcManifests(dvcSpec, [manifest], {
    "ds-imagenet-mini.dvc": tamperedYaml,
  });
  assert.equal(conflictRes.result.conflicts.length, 1);
  assert.equal(conflictRes.result.conflicts[0]?.field, "manifest_sha256");

  // Prototype-pollution keys and YAML-injecting stage names are rejected.
  assert.throws(
    () =>
      parseDvcFile(
        `outs:\n- sha256: ${TEST_SHA}\n  size: 1\n  path: /mnt/data\nmeta:\n  __proto__: polluted\n`,
      ),
    (err: unknown) => err instanceof SyncValidationError && err.code === "UNSAFE_YAML_KEY",
  );
  assert.throws(
    () =>
      parseDvcLock(
        `schema: '2.0'\nstages:\n  constructor:\n    cmd: echo hi\n`,
      ),
    (err: unknown) => err instanceof SyncValidationError && err.code === "UNSAFE_YAML_KEY",
  );
  assert.throws(
    () =>
      buildDvcLockManifest([
        {
          stageName: "bad\n  injected: true",
          spec: bundle.spec,
          run: bundle.run,
          datasets: [manifest],
          artifacts: bundle.artifacts,
        },
      ]),
    SyncValidationError,
  );
  assert.throws(
    () =>
      serializeDvcLock({
        schema: "2.0",
        stages: { "bad:stage": { cmd: "echo ok", deps: [], outs: [] } },
      }),
    SyncValidationError,
  );
});

test("plugin lifecycle guarantees zero background polling when deactivated and rejects calls", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const logChunks: string[] = [];
  const logs = new PassThrough();
  logs.on("data", (chunk: Buffer | string) => {
    logChunks.push(chunk.toString());
  });

  const plugin = new MLflowDvcPlugin({
    clientOptions: {
      input: hostToPlugin,
      output: pluginToHost,
      logStream: logs,
    },
  });
  plugin.start();

  const host = new PluginHostClient({
    input: pluginToHost,
    output: hostToPlugin,
    logStream: new PassThrough(),
  });
  host.start();

  try {
    assert.equal(plugin.backgroundPollingActive, false);
    await host.request(RPC_METHODS.PLUGIN_ACTIVATE);

    const syncRes = (await host.request(RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
      command: "research.sync.mlflow",
      payload: {
        spec: {
          version: 1,
          schema_version: "research/v1",
          provider: "mlflow",
          direction: "push",
          endpoint_uri: "https://mlflow.internal.example/api",
          experiment_name: "exp-1",
          read_only_dataset_guard: true,
          auth_header_ref: {
            header_name: "Authorization",
            secret_ref: "env:MLFLOW_TOKEN",
            scheme: "Bearer",
          },
        },
        bundles: [sampleBundle("run-rpc-1")],
      },
    })) as { result: { synced_count: number } };
    assert.equal(syncRes.result.synced_count, 1);

    // Logs contain secret_ref identifier only, never raw secret material.
    const logText = logChunks.join("");
    assert.ok(logText.includes("env:MLFLOW_TOKEN"));

    const deact = (await host.request(RPC_METHODS.PLUGIN_DEACTIVATE)) as {
      active: boolean;
      backgroundPollingActive: boolean;
      inFlightSyncs: number;
    };
    assert.equal(deact.active, false);
    assert.equal(deact.backgroundPollingActive, false);
    assert.equal(deact.inFlightSyncs, 0);

    // Rejects sync calls while deactivated.
    await assert.rejects(() =>
      host.request(RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
        command: "research.sync.dvc",
        payload: {},
      }),
    );

    // Re-activate and verify malformed RPC payloads return INVALID_PARAMS (not TypeError).
    await host.request(RPC_METHODS.PLUGIN_ACTIVATE);
    await assert.rejects(
      () =>
        host.request(RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
          command: "research.sync.mlflow",
          payload: { spec: null },
        }),
      (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
    );
    await assert.rejects(
      () =>
        host.request(RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
          command: "map.dvc.export",
          payload: { manifest: "not-an-object" },
        }),
      (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
    );
    await assert.rejects(
      () =>
        host.request(RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
          command: "map.mlflow.export",
          payload: { bundle: { spec: null, run: null } },
        }),
      (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
    );
  } finally {
    host.close();
    plugin.client.close();
  }
});

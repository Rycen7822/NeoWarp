import {
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  type PluginHostClientOptions,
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
import { redactAuthHeaderRef } from "./security.ts";
import {
  MLFLOW_DVC_PLUGIN_ID,
  SyncValidationError,
  type ExperimentSyncSpec,
  type MLflowRunPayload,
  type NeoWarpDatasetManifest,
} from "./types.ts";

export interface MLflowDvcPluginOptions {
  readonly client?: PluginHostClient;
  readonly clientOptions?: PluginHostClientOptions;
  readonly mlflowStore?: MLflowRemoteStore;
}

function requireObject(value: unknown, field: string): Readonly<Record<string, unknown>> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, `${field} must be a non-null object`);
  }
  return value as Readonly<Record<string, unknown>>;
}

function requireArray<T>(value: unknown, field: string): readonly T[] {
  if (!Array.isArray(value)) {
    throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, `${field} must be an array`);
  }
  return value as readonly T[];
}

export interface SyncCommandParams {
  readonly command: string;
  readonly payload?: Readonly<Record<string, unknown>>;
}

class InMemoryMLflowStore implements MLflowRemoteStore {
  private readonly runs = new Map<string, Map<string, MLflowRunPayload>>();

  async listRuns(experimentName: string): Promise<readonly MLflowRunPayload[]> {
    const exp = this.runs.get(experimentName);
    return exp === undefined ? [] : [...exp.values()];
  }

  async upsertRun(payload: MLflowRunPayload): Promise<void> {
    let exp = this.runs.get(payload.experiment_name);
    if (exp === undefined) {
      exp = new Map<string, MLflowRunPayload>();
      this.runs.set(payload.experiment_name, exp);
    }
    exp.set(payload.run_id, payload);
  }
}

/**
 * Opt-in MLflow & DVC synchronization plugin controller.
 * - Strictly on-demand: zero background polling or timers ever created.
 * - Zero dataset/artifact file copying (metadata & SHA-256 checksums only).
 * - Secret-safe AuthHeaderRef only (never logs or stores raw secrets).
 */
export class MLflowDvcPlugin {
  readonly client: PluginHostClient;
  private readonly mlflowStore: MLflowRemoteStore;
  private active = false;
  private inFlightSyncs = 0;

  constructor(options: MLflowDvcPluginOptions = {}) {
    this.client = options.client ?? new PluginHostClient(options.clientOptions);
    this.mlflowStore = options.mlflowStore ?? new InMemoryMLflowStore();
    this.registerHandlers();
  }

  get isActive(): boolean {
    return this.active;
  }

  get backgroundPollingActive(): boolean {
    return false;
  }

  start(): void {
    this.client.start();
  }

  deactivate(): {
    readonly active: false;
    readonly backgroundPollingActive: false;
    readonly inFlightSyncs: number;
  } {
    this.active = false;
    return {
      active: false,
      backgroundPollingActive: false,
      inFlightSyncs: this.inFlightSyncs,
    };
  }

  private registerHandlers(): void {
    this.client.onRequest(RPC_METHODS.PLUGIN_INITIALIZE, () => ({
      id: MLFLOW_DVC_PLUGIN_ID,
      active: this.active,
      backgroundPollingActive: false,
    }));

    this.client.onRequest(RPC_METHODS.PLUGIN_ACTIVATE, () => {
      this.active = true;
      return {
        id: MLFLOW_DVC_PLUGIN_ID,
        state: "active",
        backgroundPollingActive: false,
      };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_DEACTIVATE, () => ({
      id: MLFLOW_DVC_PLUGIN_ID,
      state: "stopped",
      ...this.deactivate(),
    }));

    this.client.onRequest(RPC_METHODS.PLUGIN_HEALTH, () => ({
      id: MLFLOW_DVC_PLUGIN_ID,
      active: this.active,
      backgroundPollingActive: false,
      inFlightSyncs: this.inFlightSyncs,
    }));

    this.client.onRequest(RPC_METHODS.PLUGIN_INVOKE_COMMAND, async (params) => {
      if (!this.active) {
        throw new JsonRpcError(
          RPC_ERROR_CODES.PLUGIN_UNAVAILABLE,
          "mlflow-dvc plugin is deactivated",
        );
      }
      return this.handleCommand(params as SyncCommandParams);
    });
  }

  async handleCommand(params: SyncCommandParams): Promise<unknown> {
    if (typeof params !== "object" || params === null || typeof params.command !== "string") {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "command is required");
    }
    const payload =
      params.payload === undefined
        ? {}
        : requireObject(params.payload, "payload");
    this.inFlightSyncs += 1;
    try {
      switch (params.command) {
        case "research.sync.mlflow": {
          const spec = requireObject(
            payload["spec"],
            "spec",
          ) as unknown as ExperimentSyncSpec;
          const bundles =
            payload["bundles"] === undefined
              ? []
              : requireArray<NeoWarpRunBundle>(payload["bundles"], "bundles");
          this.client.log("info", "mlflow sync invoked", {
            provider: spec.provider,
            direction: spec.direction,
            auth: redactAuthHeaderRef(spec.auth_header_ref),
          });
          return await syncMLflow(spec, bundles, this.mlflowStore);
        }
        case "research.sync.dvc": {
          const spec = requireObject(
            payload["spec"],
            "spec",
          ) as unknown as ExperimentSyncSpec;
          const manifests =
            payload["manifests"] === undefined
              ? []
              : requireArray<NeoWarpDatasetManifest>(payload["manifests"], "manifests");
          const remoteDvcFiles =
            payload["remoteDvcFiles"] === undefined
              ? {}
              : (requireObject(
                  payload["remoteDvcFiles"],
                  "remoteDvcFiles",
                ) as Record<string, string>);
          return syncDvcManifests(spec, manifests, remoteDvcFiles);
        }
        case "map.mlflow.export": {
          const bundle = requireObject(
            payload["bundle"],
            "bundle",
          ) as unknown as NeoWarpRunBundle;
          requireObject(bundle.spec, "bundle.spec");
          requireObject(bundle.run, "bundle.run");
          return mapNeoWarpToMLflow(
            bundle,
            typeof payload["experimentName"] === "string"
              ? payload["experimentName"]
              : undefined,
          );
        }
        case "map.mlflow.import":
          return mapMLflowToNeoWarp(
            requireObject(
              payload["mlflowPayload"],
              "mlflowPayload",
            ) as unknown as MLflowRunPayload,
          );
        case "map.dvc.export": {
          const dvc = mapDatasetManifestToDvc(
            requireObject(
              payload["manifest"],
              "manifest",
            ) as unknown as NeoWarpDatasetManifest,
          );
          return { dvc, yaml: serializeDvcFile(dvc) };
        }
        case "map.dvc.import": {
          if (typeof payload["yaml"] !== "string") {
            throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "yaml string is required");
          }
          const parsed = parseDvcFile(payload["yaml"]);
          return mapDvcToDatasetManifest(parsed);
        }
        case "map.dvc.lock.export": {
          const stages = requireArray<Parameters<typeof buildDvcLockManifest>[0][number]>(
            payload["stages"] ?? [],
            "stages",
          );
          const lock = buildDvcLockManifest(stages);
          return { lock, yaml: serializeDvcLock(lock) };
        }
        case "map.dvc.lock.import":
          if (typeof payload["yaml"] !== "string") {
            throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "yaml string is required");
          }
          return parseDvcLock(payload["yaml"]);
        default:
          throw new JsonRpcError(
            RPC_ERROR_CODES.METHOD_NOT_FOUND,
            `unknown mlflow-dvc command: ${params.command}`,
          );
      }
    } catch (err) {
      if (err instanceof JsonRpcError) {
        throw err;
      }
      if (err instanceof SyncValidationError) {
        throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, err.message, {
          code: err.code,
        });
      }
      throw err;
    } finally {
      this.inFlightSyncs -= 1;
    }
  }
}

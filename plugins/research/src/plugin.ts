import {
  JsonRpcError,
  PLUGIN_API_VERSION,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  type PluginState,
} from "./sdk.ts";
import { ConclusionValidationError } from "./notes.ts";
import { DirtyPatchRejectedError, InvalidSnapshotRefError } from "./snapshot.ts";
import {
  InvalidResearchEntityError,
  ResearchChainStore,
  executeExperimentRun,
} from "./workflow.ts";
import type {
  ArtifactRef,
  CommandResult,
  Conclusion,
  DataLeakCheckResult,
  ExperimentSpec,
  Hypothesis,
  MetricSample,
  ResearchQuestion,
  ShellCommandExecutor,
} from "./types.ts";
import { RESEARCH_PLUGIN_ID } from "./types.ts";

export interface ResearchPluginOptions {
  readonly client: PluginHostClient;
  readonly exec?: ShellCommandExecutor;
}

interface HostExecResponse {
  readonly exitCode?: number;
  readonly exit_code?: number;
  readonly stdout?: string;
  readonly stderr?: string;
}

function defaultHostExecutor(client: PluginHostClient): ShellCommandExecutor {
  return async (
    argv: readonly string[],
    cwd?: string,
    env?: Readonly<Record<string, string>>,
  ): Promise<CommandResult> => {
    const resp = await client.request<HostExecResponse>(RPC_METHODS.HOST_RUNNER_EXECUTE, {
      argv,
      ...(cwd !== undefined ? { cwd } : {}),
      ...(env !== undefined ? { env } : {}),
    });
    return {
      exitCode: resp.exitCode ?? resp.exit_code ?? 1,
      stdout: resp.stdout ?? "",
      stderr: resp.stderr ?? "",
    };
  };
}

function mapDomainError(err: unknown): JsonRpcError {
  if (err instanceof JsonRpcError) {
    return err;
  }
  if (
    err instanceof DirtyPatchRejectedError ||
    err instanceof InvalidSnapshotRefError ||
    err instanceof InvalidResearchEntityError ||
    err instanceof ConclusionValidationError
  ) {
    return new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, err.message);
  }
  return new JsonRpcError(
    RPC_ERROR_CODES.INTERNAL_ERROR,
    err instanceof Error ? err.message : String(err),
  );
}

/**
 * Minimal Vibe Research Plugin communicating over versioned JSON-RPC IPC.
 */
export class ResearchPlugin {
  readonly store = new ResearchChainStore();
  private readonly client: PluginHostClient;
  private readonly exec: ShellCommandExecutor;
  private state: PluginState = "installed";

  constructor(options: ResearchPluginOptions) {
    this.client = options.client;
    this.exec = options.exec ?? defaultHostExecutor(options.client);
    this.registerHandlers();
  }

  get pluginState(): PluginState {
    return this.state;
  }

  private registerHandlers(): void {
    this.client.onRequest(RPC_METHODS.PLUGIN_INITIALIZE, (params) => {
      const p = (params ?? {}) as { apiVersion?: string };
      if (p.apiVersion !== undefined && p.apiVersion !== PLUGIN_API_VERSION) {
        throw new JsonRpcError(
          RPC_ERROR_CODES.VERSION_MISMATCH,
          `unsupported apiVersion ${p.apiVersion}`,
        );
      }
      this.state = "starting";
      return { apiVersion: PLUGIN_API_VERSION, pluginId: RESEARCH_PLUGIN_ID };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_ACTIVATE, () => {
      this.state = "active";
      return { state: this.state };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_DEACTIVATE, () => {
      this.state = "stopped";
      return { state: this.state };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_HEALTH, () => ({
      state: this.state,
      activeRefs: this.store.runs.size,
    }));

    this.client.onRequest(RPC_METHODS.RESEARCH_SPEC_CREATE, (params) => {
      try {
        const p = params as {
          question?: ResearchQuestion;
          hypothesis?: Hypothesis;
          spec: ExperimentSpec;
        };
        if (p.question !== undefined) {
          this.store.addQuestion(p.question);
        }
        if (p.hypothesis !== undefined) {
          this.store.addHypothesis(p.hypothesis);
        }
        const saved = this.store.addSpec(p.spec);
        return { spec: saved };
      } catch (err) {
        throw mapDomainError(err);
      }
    });

    this.client.onRequest(RPC_METHODS.RESEARCH_RUN_START, async (params) => {
      try {
        const p = params as {
          runId: string;
          specId: string;
          workspaceRoot: string;
          outputDir?: string;
          artifacts?: readonly ArtifactRef[];
          metricsJsonlContent?: string;
          summaryJsonContent?: string;
          existingFiles?: readonly string[];
          dataLeakCheck?: DataLeakCheckResult;
          isBaseline?: boolean;
        };
        const spec = this.store.specs.get(p.specId);
        if (spec === undefined) {
          throw new JsonRpcError(RPC_ERROR_CODES.NOT_FOUND, `spec "${p.specId}" not found`);
        }
        const out = await executeExperimentRun({
          runId: p.runId,
          spec,
          workspaceRoot: p.workspaceRoot,
          exec: this.exec,
          artifacts: p.artifacts ?? [],
          ...(p.outputDir !== undefined ? { outputDir: p.outputDir } : {}),
          ...(p.metricsJsonlContent !== undefined
            ? { metricsJsonlContent: p.metricsJsonlContent }
            : {}),
          ...(p.summaryJsonContent !== undefined ? { summaryJsonContent: p.summaryJsonContent } : {}),
          ...(p.existingFiles !== undefined ? { existingFiles: new Set(p.existingFiles) } : {}),
          ...(p.dataLeakCheck !== undefined ? { dataLeakCheck: p.dataLeakCheck } : {}),
          ...(p.isBaseline !== undefined ? { isBaseline: p.isBaseline } : {}),
        });
        this.store.recordRun(out.run, out.metrics, out.artifacts);
        return out;
      } catch (err) {
        throw mapDomainError(err);
      }
    });

    this.client.onRequest(RPC_METHODS.RESEARCH_RUN_GET, (params) => {
      const p = (params ?? {}) as { runId?: string };
      if (p.runId === undefined || p.runId.trim().length === 0) {
        throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "runId is required");
      }
      const run = this.store.runs.get(p.runId);
      if (run === undefined) {
        throw new JsonRpcError(RPC_ERROR_CODES.NOT_FOUND, `run "${p.runId}" not found`);
      }
      return {
        run,
        metrics: this.store.metrics.filter((m) => m.runId === p.runId),
      };
    });

    this.client.onRequest(RPC_METHODS.RESEARCH_METRIC_RECORD, (params) => {
      const sample = params as MetricSample;
      if (sample === undefined || !this.store.runs.has(sample.runId)) {
        throw new JsonRpcError(RPC_ERROR_CODES.NOT_FOUND, "run not found for metric sample");
      }
      this.store.metrics.push(sample);
      return { recorded: true };
    });

    this.client.onRequest(RPC_METHODS.RESEARCH_CONCLUSION_RECORD, async (params) => {
      try {
        const p = params as {
          conclusion: Conclusion;
          publishViews?: boolean;
          primaryMetric?: string;
        };
        const recorded = this.store.recordConclusion(p.conclusion);
        if (p.publishViews !== false) {
          await this.store.publishViews(this.client, recorded.conclusion.conclusionId, p.primaryMetric);
        }
        return recorded;
      } catch (err) {
        throw mapDomainError(err);
      }
    });
  }
}

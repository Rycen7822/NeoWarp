import {
  buildTableView,
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  type PluginHostClientOptions,
  type PluginState,
  type TableRow,
  type ViewEnvelope,
} from "./sdk.ts";
import {
  ClusterJobJournal,
  isTerminalRunnerState,
  type AmbiguousDisconnectDecision,
  type JournalRecord,
  type ReconcileReport,
} from "./journal.ts";
import {
  buildSacctArgs,
  buildScancelArgs,
  buildSqueueArgs,
  generateSbatchScript,
  isSafeToken,
  parseSacctOutput,
  parseSbatchOutput,
  parseSqueueOutput,
  type SlurmCancelRequest,
  type SlurmCancelResult,
  type SlurmCommandExecutor,
  type SlurmCommandRequest,
  type SlurmCommandResponse,
  type SlurmJobSpec,
  type SlurmJobState,
  type SlurmJobStatus,
  type SlurmSubmitResult,
} from "./slurm.ts";

export interface ClusterSlurmPluginOptions extends PluginHostClientOptions {
  readonly executor?: SlurmCommandExecutor;
  readonly now?: () => string;
}

class HostRpcSlurmExecutor implements SlurmCommandExecutor {
  private readonly client: PluginHostClient;

  constructor(client: PluginHostClient) {
    this.client = client;
  }

  async exec(req: SlurmCommandRequest): Promise<SlurmCommandResponse> {
    const raw = await this.client.request<SlurmCommandResponse>(
      RPC_METHODS.HOST_RUNNER_EXECUTE,
      req,
    );
    return {
      exitCode: typeof raw?.exitCode === "number" ? raw.exitCode : 0,
      stdout: typeof raw?.stdout === "string" ? raw.stdout : "",
      stderr: typeof raw?.stderr === "string" ? raw.stderr : "",
    };
  }
}

function runnerToSlurmState(state: JournalRecord["state"]): SlurmJobState {
  switch (state) {
    case "starting":
      return "pending";
    case "running":
      return "running";
    case "exited":
      return "completed";
    case "failed":
      return "failed";
    case "cancelled":
      return "cancelled";
    default:
      return "unknown";
  }
}

export interface CommandInvokeParams {
  readonly command: string;
  readonly args?: unknown;
}

export interface ReconcileCommandParams {
  readonly remoteRecords?: readonly JournalRecord[];
  readonly clusterStatuses?: Readonly<Record<string, SlurmJobStatus>>;
  readonly pollLiveCluster?: boolean;
  readonly disconnectCause?: string;
  readonly markLostOnUnreachable?: boolean;
}

/**
 * Opt-in Slurm / remote cluster adapter plugin using @neowarp/plugin-sdk.
 * Maintains zero background timers, pollers, or child processes when deactivated.
 */
export class ClusterSlurmPlugin {
  readonly client: PluginHostClient;
  readonly journal: ClusterJobJournal;
  private readonly executor: SlurmCommandExecutor;
  private readonly now: () => string;
  private state: PluginState = "installed";
  private activeBackgroundTasks = 0;

  constructor(options: ClusterSlurmPluginOptions = {}) {
    this.client = new PluginHostClient(options);
    this.journal = new ClusterJobJournal();
    this.executor = options.executor ?? new HostRpcSlurmExecutor(this.client);
    this.now = options.now ?? (() => new Date().toISOString());
    this.registerHandlers();
  }

  get pluginState(): PluginState {
    return this.state;
  }

  get backgroundProcessCount(): number {
    return this.activeBackgroundTasks;
  }

  start(): void {
    this.client.start();
  }

  deactivate(): void {
    this.activeBackgroundTasks = 0;
    this.state = "stopped";
  }

  close(): void {
    this.deactivate();
    this.client.close("cluster-slurm plugin stopped");
  }

  private registerHandlers(): void {
    this.client.onRequest(RPC_METHODS.PLUGIN_INITIALIZE, () => {
      this.state = "starting";
      return { id: "neowarp.cluster-slurm", version: "0.1.0", state: this.state };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_ACTIVATE, () => {
      this.state = "active";
      return { state: this.state, activeBackgroundTasks: this.activeBackgroundTasks };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_DEACTIVATE, () => {
      this.deactivate();
      return { state: this.state, activeBackgroundTasks: this.activeBackgroundTasks };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_HEALTH, () => ({
      state: this.state,
      activeBackgroundTasks: this.activeBackgroundTasks,
      trackedJobs: this.journal.list().length,
      unfinishedJobs: this.journal.listUnfinished().length,
    }));

    this.client.onRequest(RPC_METHODS.PLUGIN_INVOKE_COMMAND, (params) => {
      const cmd = params as CommandInvokeParams | undefined;
      if (cmd === undefined || typeof cmd.command !== "string") {
        throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "command is required");
      }
      return this.dispatchCommand(cmd.command, cmd.args);
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_RUN_TASK, (params) => {
      const task = params as { action?: string; payload?: unknown } | undefined;
      if (task === undefined || typeof task.action !== "string") {
        throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "task action is required");
      }
      return this.dispatchCommand(task.action, task.payload);
    });
  }

  private ensureActive(): void {
    if (this.state !== "active") {
      throw new JsonRpcError(
        RPC_ERROR_CODES.PLUGIN_UNAVAILABLE,
        `cluster-slurm plugin is not active (state=${this.state})`,
      );
    }
  }

  private async dispatchCommand(command: string, args: unknown): Promise<unknown> {
    this.ensureActive();
    switch (command) {
      case "cluster.slurm.submit":
        return this.submitJob(args as SlurmJobSpec);
      case "cluster.slurm.status": {
        const req = args as { remoteJobId?: string; jobId?: string } | undefined;
        if (req === undefined || typeof req.remoteJobId !== "string") {
          throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "remoteJobId is required");
        }
        return this.pollJobStatus(req.remoteJobId, req.jobId);
      }
      case "cluster.slurm.cancel":
        return this.cancelJob(args as SlurmCancelRequest);
      case "cluster.slurm.reconcile":
        return this.reconcile((args as ReconcileCommandParams | undefined) ?? {});
      case "cluster.slurm.view":
        return this.renderJobsView();
      default:
        throw new JsonRpcError(
          RPC_ERROR_CODES.METHOD_NOT_FOUND,
          `unknown cluster-slurm command: ${command}`,
        );
    }
  }

  async submitJob(spec: SlurmJobSpec): Promise<SlurmSubmitResult> {
    if (
      typeof spec !== "object" ||
      spec === null ||
      typeof spec.jobId !== "string" ||
      typeof spec.operationId !== "string" ||
      !Array.isArray(spec.argv) ||
      typeof spec.resources !== "object" ||
      spec.resources === null
    ) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "valid SlurmJobSpec object is required");
    }
    let script: string;
    try {
      script = generateSbatchScript(spec);
    } catch (err) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        err instanceof Error ? err.message : String(err),
      );
    }

    const existing = this.journal.getByOperationId(spec.operationId);
    if (existing !== undefined) {
      if (existing.remoteJobId === undefined || existing.remoteJobId.length === 0) {
        throw new JsonRpcError(
          RPC_ERROR_CODES.OPERATION_CONFLICT,
          `operation "${existing.operationId}" (job "${existing.jobId}") has no confirmed remoteJobId ` +
            `(state=${existing.state}); reconcile before retrying`,
        );
      }
      return {
        jobId: existing.jobId,
        operationId: existing.operationId,
        remoteJobId: existing.remoteJobId,
        state: runnerToSlurmState(existing.state),
        submittedAt: existing.startedAt ?? this.now(),
        deduplicated: true,
      };
    }

    const startedAt = this.now();
    try {
      this.journal.upsert({
        jobId: spec.jobId,
        operationId: spec.operationId,
        fenceToken: spec.fenceToken,
        startedAt,
        state: "starting",
      });
    } catch (err) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.STALE_FENCE,
        err instanceof Error ? err.message : String(err),
      );
    }

    const res = await this.executor.exec({
      argv: ["sbatch", "--parsable"],
      stdin: script,
    });
    if (res.exitCode !== 0) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INTERNAL_ERROR,
        `sbatch failed (exit ${res.exitCode}): ${res.stderr.trim()}`,
      );
    }

    const remoteJobId = parseSbatchOutput(res.stdout);
    this.journal.upsert({
      jobId: spec.jobId,
      operationId: spec.operationId,
      fenceToken: spec.fenceToken,
      remoteJobId,
      startedAt,
      state: "starting",
    });

    return {
      jobId: spec.jobId,
      operationId: spec.operationId,
      remoteJobId,
      state: "pending",
      submittedAt: startedAt,
      deduplicated: false,
      script,
    };
  }

  async pollJobStatus(remoteJobId: string, jobId?: string): Promise<SlurmJobStatus> {
    if (!isSafeToken(remoteJobId)) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, `invalid remoteJobId: ${remoteJobId}`);
    }
    const observedAt = this.now();
    const sqRes = await this.executor.exec({ argv: buildSqueueArgs(remoteJobId) });
    if (sqRes.exitCode === 0 && sqRes.stdout.trim().length > 0) {
      const parsed = parseSqueueOutput(sqRes.stdout, observedAt, jobId);
      const match = parsed.find((item) => item.remoteJobId === remoteJobId);
      if (match !== undefined) {
        return match;
      }
    }

    const saRes = await this.executor.exec({ argv: buildSacctArgs(remoteJobId) });
    if (saRes.exitCode === 0 && saRes.stdout.trim().length > 0) {
      const parsed = parseSacctOutput(saRes.stdout, observedAt, jobId);
      const match = parsed.find((item) => item.remoteJobId === remoteJobId);
      if (match !== undefined) {
        return match;
      }
    }

    const unknown: {
      jobId?: string;
      remoteJobId: string;
      state: SlurmJobState;
      reason: string;
      observedAt: string;
    } = {
      remoteJobId,
      state: "unknown",
      reason: "job absent from squeue and sacct",
      observedAt,
    };
    if (jobId !== undefined) {
      unknown.jobId = jobId;
    }
    return unknown;
  }

  async cancelJob(req: SlurmCancelRequest): Promise<SlurmCancelResult> {
    if (
      typeof req !== "object" ||
      req === null ||
      typeof req.jobId !== "string" ||
      typeof req.remoteJobId !== "string" ||
      !isSafeToken(req.jobId) ||
      !isSafeToken(req.remoteJobId)
    ) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "valid jobId and remoteJobId required");
    }
    if (typeof req.fenceToken !== "number" || !Number.isInteger(req.fenceToken) || req.fenceToken <= 0) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "fenceToken must be > 0");
    }
    const existing = this.journal.get(req.jobId);
    if (existing !== undefined) {
      if (isTerminalRunnerState(existing.state)) {
        return {
          jobId: req.jobId,
          remoteJobId: req.remoteJobId,
          cancelled: existing.state === "cancelled",
          state: runnerToSlurmState(existing.state),
        };
      }
      if (req.fenceToken < existing.fenceToken) {
        throw new JsonRpcError(
          RPC_ERROR_CODES.STALE_FENCE,
          `stale cancel fence ${req.fenceToken} < ${existing.fenceToken}`,
        );
      }
    }

    const res = await this.executor.exec({ argv: buildScancelArgs(req.remoteJobId) });
    if (res.exitCode !== 0) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INTERNAL_ERROR,
        `scancel failed (exit ${res.exitCode}): ${res.stderr.trim()}`,
      );
    }

    if (existing !== undefined) {
      this.journal.upsert({
        ...existing,
        fenceToken: req.fenceToken,
        state: "cancelled",
      });
    }
    return {
      jobId: req.jobId,
      remoteJobId: req.remoteJobId,
      cancelled: true,
      state: "cancelled",
    };
  }

  async reconcile(
    params: ReconcileCommandParams,
  ): Promise<ReconcileReport | AmbiguousDisconnectDecision> {
    if (params.disconnectCause !== undefined) {
      return this.journal.handleAmbiguousDisconnect(
        params.disconnectCause,
        Boolean(params.markLostOnUnreachable),
      );
    }

    const statuses: Record<string, SlurmJobStatus> = {
      ...(params.clusterStatuses ?? {}),
    };
    if (params.pollLiveCluster) {
      for (const rec of this.journal.listUnfinished()) {
        if (rec.remoteJobId !== undefined && rec.remoteJobId.length > 0 && statuses[rec.jobId] === undefined) {
          statuses[rec.jobId] = await this.pollJobStatus(rec.remoteJobId, rec.jobId);
        }
      }
    }

    return this.journal.reconcile(params.remoteRecords ?? [], statuses, this.now());
  }

  renderJobsView(): ViewEnvelope<"Table"> {
    const records = this.journal.list();
    const rows: TableRow[] = records.map((rec) => ({
      id: rec.jobId,
      cells: {
        jobId: rec.jobId,
        operationId: rec.operationId,
        remoteJobId: rec.remoteJobId ?? "-",
        fence: String(rec.fenceToken),
        state: rec.state,
      },
    }));
    return buildTableView(
      "cluster.slurm.jobs",
      {
        columns: [
          { id: "jobId", label: "Job ID" },
          { id: "operationId", label: "Operation ID" },
          { id: "remoteJobId", label: "Slurm ID" },
          { id: "fence", label: "Fence", numeric: true },
          { id: "state", label: "State" },
        ],
        rows,
        pagination: { offset: 0, limit: 100, total: rows.length },
      },
      "Slurm Cluster Jobs",
    );
  }
}

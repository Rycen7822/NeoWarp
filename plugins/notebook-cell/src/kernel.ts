import { spawn, type ChildProcess } from "node:child_process";
import {
  DEFAULT_EXECUTION_TIMEOUT_MS,
  NotebookValidationError,
  type CellOutput,
  type ExternalJupyterHandoff,
  type KernelIsolationSpec,
  type KernelState,
  type KernelStatusSnapshot,
  type NotebookCell,
  type RawIpynbOutput,
} from "./types.ts";
import {
  sanitizeRawOutputs,
  validateKernelIsolationSpec,
  validateSafeNotebookPath,
} from "./security.ts";

export interface KernelExecutionRequest {
  readonly cellId: string;
  readonly source: string;
  readonly timeoutMs: number;
  readonly signal: AbortSignal;
}

export interface KernelExecutionResponse {
  readonly rawOutputs: readonly RawIpynbOutput[];
  readonly interrupted?: boolean;
}

export interface IsolatedKernelHandle {
  readonly pid?: number;
  execute(req: KernelExecutionRequest): Promise<KernelExecutionResponse>;
  interrupt(): Promise<void>;
  shutdown(): Promise<void>;
}

export type KernelLauncher = (
  spec: KernelIsolationSpec,
) => Promise<IsolatedKernelHandle>;

export interface ExecuteCellOptions {
  readonly notebookPath: string;
  readonly kernelSpecName?: string;
  readonly timeoutMs?: number;
  readonly strictRejectWidgets?: boolean;
}

export interface ExecuteCellResult {
  readonly cell: NotebookCell;
  readonly status: KernelStatusSnapshot;
  readonly handoffs: readonly ExternalJupyterHandoff[];
  readonly blockedMimeTypes: readonly string[];
  readonly timedOut?: boolean;
  readonly interrupted?: boolean;
}

interface ManagedKernel {
  readonly spec: KernelIsolationSpec;
  handle: IsolatedKernelHandle;
  state: KernelState;
  executionCount: number;
  lastUpdated: string;
  activeAbort: AbortController | null;
}

const NODE_SUBPROCESS_WORKER_SCRIPT = [
  'import readline from "node:readline";',
  'const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });',
  "rl.on('line', (line) => {",
  "  if (!line.trim()) return;",
  "  try {",
  "    const req = JSON.parse(line);",
  "    if (req.cmd === 'shutdown') { rl.close(); process.exit(0); }",
  "    if (req.cmd === 'exec') {",
  "      const outputs = [{ output_type: 'stream', name: 'stdout', text: String(req.source ?? '') }];",
  "      process.stdout.write(JSON.stringify({ id: req.id, rawOutputs: outputs }) + '\\n');",
  "    }",
  "  } catch (err) {",
  "    process.stdout.write(JSON.stringify({ id: null, error: String(err) }) + '\\n');",
  "  }",
  "});",
].join("\n");

/**
 * Default isolated subprocess kernel launcher using `shell: false` and a
 * minimal environment. Real language runtimes (e.g. jupyter/python) can be
 * bridged via the same IsolatedKernelHandle interface.
 */
export const spawnIsolatedNodeKernel: KernelLauncher = async (
  spec: KernelIsolationSpec,
): Promise<IsolatedKernelHandle> => {
  validateKernelIsolationSpec(spec);

  const child: ChildProcess = spawn(
    process.execPath,
    ["--input-type=module", "-e", NODE_SUBPROCESS_WORKER_SCRIPT],
    {
      shell: false,
      stdio: ["pipe", "pipe", "pipe"],
      env: {
        NODE_OPTIONS: `--max-old-space-size=${Math.max(64, Math.floor(spec.max_memory_mb))}`,
      },
    },
  );

  let nextReqId = 1;
  let closed = false;
  let buffer = "";
  const pending = new Map<
    number,
    {
      resolve: (res: KernelExecutionResponse) => void;
      reject: (err: Error) => void;
    }
  >();

  child.stdout?.on("data", (chunk: Buffer | string) => {
    buffer += typeof chunk === "string" ? chunk : chunk.toString("utf8");
    let idx = buffer.indexOf("\n");
    while (idx >= 0) {
      const line = buffer.slice(0, idx).trim();
      buffer = buffer.slice(idx + 1);
      idx = buffer.indexOf("\n");
      if (line.length === 0) {
        continue;
      }
      try {
        const msg = JSON.parse(line) as {
          id?: number;
          rawOutputs?: RawIpynbOutput[];
          error?: string;
        };
        if (typeof msg.id === "number") {
          const waiter = pending.get(msg.id);
          if (waiter !== undefined) {
            pending.delete(msg.id);
            if (msg.error !== undefined) {
              waiter.reject(new Error(msg.error));
            } else {
              waiter.resolve({ rawOutputs: msg.rawOutputs ?? [] });
            }
          }
        }
      } catch {
        // Ignore malformed non-protocol line from child.
      }
    }
  });

  const failPending = (reason: string): void => {
    for (const waiter of pending.values()) {
      waiter.reject(new Error(reason));
    }
    pending.clear();
  };

  child.once("exit", () => {
    closed = true;
    failPending("isolated kernel process exited");
  });

  const handle: IsolatedKernelHandle = {
    ...(child.pid !== undefined ? { pid: child.pid } : {}),
    async execute(req: KernelExecutionRequest): Promise<KernelExecutionResponse> {
      if (closed || child.stdin === null || child.stdin.destroyed) {
        throw new NotebookValidationError("KERNEL_STOPPED", "kernel process is not running");
      }
      if (req.signal.aborted) {
        return { rawOutputs: [], interrupted: true };
      }
      const id = nextReqId;
      nextReqId += 1;
      return new Promise<KernelExecutionResponse>((resolve, reject) => {
        const onAbort = (): void => {
          pending.delete(id);
          resolve({ rawOutputs: [], interrupted: true });
        };
        req.signal.addEventListener("abort", onAbort, { once: true });
        pending.set(id, {
          resolve: (res) => {
            req.signal.removeEventListener("abort", onAbort);
            resolve(res);
          },
          reject: (err) => {
            req.signal.removeEventListener("abort", onAbort);
            reject(err);
          },
        });
        child.stdin?.write(
          `${JSON.stringify({ id, cmd: "exec", cellId: req.cellId, source: req.source })}\n`,
        );
      });
    },
    async interrupt(): Promise<void> {
      failPending("kernel interrupted");
    },
    async shutdown(): Promise<void> {
      if (closed) {
        return;
      }
      closed = true;
      failPending("kernel shut down");
      await new Promise<void>((resolve) => {
        const forceTimer = setTimeout(() => {
          if (!child.killed) {
            child.kill("SIGKILL");
          }
          resolve();
        }, 1000);
        child.once("exit", () => {
          clearTimeout(forceTimer);
          resolve();
        });
        try {
          if (child.stdin !== null && !child.stdin.destroyed) {
            child.stdin.write(`${JSON.stringify({ cmd: "shutdown" })}\n`);
            child.stdin.end();
          } else {
            child.kill();
          }
        } catch {
          child.kill();
        }
      });
    },
  };
  return handle;
};

/**
 * Isolated kernel lifecycle controller:
 * - Zero kernels started until startKernel() is explicitly invoked.
 * - Enforces execution timeouts, interrupts, and restarts.
 * - Sanitizes all outputs through the strict MIME allowlist boundary.
 * - Guarantees activeKernelCount() === 0 after shutdownAll() / deactivate.
 */
export class KernelLifecycleController {
  private readonly launcher: KernelLauncher;
  private readonly kernels = new Map<string, ManagedKernel>();
  private readonly pendingStarts = new Set<string>();
  private readonly cancelledStarts = new Set<string>();
  private shutdownGen = 0;

  constructor(launcher: KernelLauncher = spawnIsolatedNodeKernel) {
    this.launcher = launcher;
  }

  activeKernelCount(): number {
    return this.kernels.size;
  }

  listKernels(): readonly KernelStatusSnapshot[] {
    return [...this.kernels.values()].map((k) => this.snapshot(k));
  }

  async startKernel(spec: KernelIsolationSpec): Promise<KernelStatusSnapshot> {
    validateKernelIsolationSpec(spec);
    if (this.kernels.has(spec.kernel_id) || this.pendingStarts.has(spec.kernel_id)) {
      throw new NotebookValidationError(
        "KERNEL_EXISTS",
        `kernel already active: ${spec.kernel_id}`,
      );
    }
    const startGen = this.shutdownGen;
    this.cancelledStarts.delete(spec.kernel_id);
    this.pendingStarts.add(spec.kernel_id);
    try {
      const handle = await this.launcher(spec);
      if (
        this.shutdownGen !== startGen ||
        this.cancelledStarts.has(spec.kernel_id) ||
        this.kernels.has(spec.kernel_id)
      ) {
        this.cancelledStarts.delete(spec.kernel_id);
        await handle.shutdown();
        throw new NotebookValidationError(
          "KERNEL_SHUTDOWN",
          `kernel startup aborted by shutdown: ${spec.kernel_id}`,
        );
      }
      const managed: ManagedKernel = {
        spec,
        handle,
        state: "idle",
        executionCount: 0,
        lastUpdated: new Date().toISOString(),
        activeAbort: null,
      };
      this.kernels.set(spec.kernel_id, managed);
      return this.snapshot(managed);
    } finally {
      this.pendingStarts.delete(spec.kernel_id);
      this.cancelledStarts.delete(spec.kernel_id);
    }
  }

  kernelStatus(kernelId: string): KernelStatusSnapshot {
    const managed = this.kernels.get(kernelId);
    if (managed === undefined) {
      return {
        kernel_id: kernelId,
        state: "stopped",
        execution_count: 0,
        last_updated: new Date().toISOString(),
      };
    }
    return this.snapshot(managed);
  }

  async executeCell(
    kernelId: string,
    cell: NotebookCell,
    options: ExecuteCellOptions,
  ): Promise<ExecuteCellResult> {
    validateSafeNotebookPath(options.notebookPath);
    if (cell.cell_id.trim().length === 0) {
      throw new NotebookValidationError("INVALID_CELL", "cell_id is required");
    }
    const managed = this.kernels.get(kernelId);
    if (managed === undefined) {
      throw new NotebookValidationError("KERNEL_NOT_FOUND", `kernel not active: ${kernelId}`);
    }
    if (cell.kind !== "code") {
      return {
        cell,
        status: this.snapshot(managed),
        handoffs: [],
        blockedMimeTypes: [],
      };
    }
    if (managed.state === "busy") {
      throw new NotebookValidationError(
        "KERNEL_BUSY",
        `kernel "${kernelId}" is already executing a cell`,
      );
    }

    const timeoutMs =
      options.timeoutMs ?? managed.spec.execution_timeout_ms ?? DEFAULT_EXECUTION_TIMEOUT_MS;
    if (!Number.isFinite(timeoutMs) || timeoutMs <= 0) {
      throw new NotebookValidationError("INVALID_TIMEOUT", "timeoutMs must be > 0");
    }

    const abortController = new AbortController();
    managed.activeAbort = abortController;
    managed.state = "busy";
    managed.lastUpdated = new Date().toISOString();

    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      abortController.abort(new Error("cell execution timed out"));
      void managed.handle.interrupt().catch(() => undefined);
    }, timeoutMs);

    try {
      const response = await managed.handle.execute({
        cellId: cell.cell_id,
        source: cell.source,
        timeoutMs,
        signal: abortController.signal,
      });

      managed.executionCount += 1;
      const interrupted = Boolean(response.interrupted) || abortController.signal.aborted;
      const rawOutputs: RawIpynbOutput[] = [...response.rawOutputs];
      if (timedOut) {
        rawOutputs.push({
          output_type: "error",
          ename: "TimeoutError",
          evalue: `cell "${cell.cell_id}" exceeded timeout of ${timeoutMs}ms`,
          traceback: [],
        });
      } else if (interrupted && rawOutputs.length === 0) {
        rawOutputs.push({
          output_type: "error",
          ename: "KeyboardInterrupt",
          evalue: `cell "${cell.cell_id}" was interrupted`,
          traceback: [],
        });
      }

      const sanitizeOpts: {
        notebookPath: string;
        cellId: string;
        kernelSpecName?: string;
        strictReject?: boolean;
      } = {
        notebookPath: options.notebookPath,
        cellId: cell.cell_id,
      };
      if (options.kernelSpecName !== undefined) {
        sanitizeOpts.kernelSpecName = options.kernelSpecName;
      }
      if (options.strictRejectWidgets !== undefined) {
        sanitizeOpts.strictReject = options.strictRejectWidgets;
      }
      const sanitized = sanitizeRawOutputs(rawOutputs, sanitizeOpts);

      managed.state = interrupted ? "interrupted" : "idle";
      managed.lastUpdated = new Date().toISOString();

      const updatedCell: NotebookCell = {
        ...cell,
        execution_count: managed.executionCount,
        outputs: sanitized.outputs as readonly CellOutput[],
      };

      const result: {
        cell: NotebookCell;
        status: KernelStatusSnapshot;
        handoffs: readonly ExternalJupyterHandoff[];
        blockedMimeTypes: readonly string[];
        timedOut?: boolean;
        interrupted?: boolean;
      } = {
        cell: updatedCell,
        status: this.snapshot(managed),
        handoffs: sanitized.handoffs,
        blockedMimeTypes: sanitized.blockedMimeTypes,
      };
      if (timedOut) {
        result.timedOut = true;
      }
      if (interrupted) {
        result.interrupted = true;
      }
      return result;
    } catch (err) {
      if (this.kernels.has(kernelId)) {
        managed.state = abortController.signal.aborted ? "interrupted" : "crashed";
        managed.lastUpdated = new Date().toISOString();
      }
      throw err;
    } finally {
      clearTimeout(timer);
      if (managed.activeAbort === abortController) {
        managed.activeAbort = null;
      }
    }
  }

  async interruptKernel(kernelId: string): Promise<KernelStatusSnapshot> {
    const managed = this.kernels.get(kernelId);
    if (managed === undefined) {
      throw new NotebookValidationError("KERNEL_NOT_FOUND", `kernel not active: ${kernelId}`);
    }
    if (managed.activeAbort !== null) {
      managed.activeAbort.abort(new Error("kernel interrupted by user"));
    }
    await managed.handle.interrupt();
    managed.state = "interrupted";
    managed.lastUpdated = new Date().toISOString();
    return this.snapshot(managed);
  }

  async restartKernel(kernelId: string): Promise<KernelStatusSnapshot> {
    const managed = this.kernels.get(kernelId);
    if (managed === undefined) {
      throw new NotebookValidationError("KERNEL_NOT_FOUND", `kernel not active: ${kernelId}`);
    }
    const startGen = this.shutdownGen;
    managed.state = "restarting";
    if (managed.activeAbort !== null) {
      managed.activeAbort.abort(new Error("kernel restarting"));
      managed.activeAbort = null;
    }
    await managed.handle.shutdown();
    if (this.shutdownGen !== startGen || this.kernels.get(kernelId) !== managed) {
      throw new NotebookValidationError(
        "KERNEL_SHUTDOWN",
        `kernel restart aborted by shutdown: ${kernelId}`,
      );
    }
    const freshHandle = await this.launcher(managed.spec);
    if (this.shutdownGen !== startGen || this.kernels.get(kernelId) !== managed) {
      await freshHandle.shutdown();
      throw new NotebookValidationError(
        "KERNEL_SHUTDOWN",
        `kernel restart aborted by shutdown: ${kernelId}`,
      );
    }
    managed.handle = freshHandle;
    managed.executionCount = 0;
    managed.state = "idle";
    managed.lastUpdated = new Date().toISOString();
    return this.snapshot(managed);
  }

  async shutdownKernel(kernelId: string): Promise<void> {
    if (this.pendingStarts.has(kernelId)) {
      this.cancelledStarts.add(kernelId);
    }
    const managed = this.kernels.get(kernelId);
    if (managed === undefined) {
      return;
    }
    this.kernels.delete(kernelId);
    if (managed.activeAbort !== null) {
      managed.activeAbort.abort(new Error("kernel shutting down"));
      managed.activeAbort = null;
    }
    managed.state = "stopped";
    await managed.handle.shutdown();
  }

  async shutdownAll(): Promise<number> {
    this.shutdownGen += 1;
    for (const id of this.pendingStarts) {
      this.cancelledStarts.add(id);
    }
    const ids = [...this.kernels.keys()];
    let stopped = 0;
    for (const id of ids) {
      await this.shutdownKernel(id);
      stopped += 1;
    }
    this.kernels.clear();
    return stopped;
  }

  private snapshot(managed: ManagedKernel): KernelStatusSnapshot {
    const snap: {
      kernel_id: string;
      state: KernelState;
      pid?: number;
      execution_count: number;
      last_updated: string;
    } = {
      kernel_id: managed.spec.kernel_id,
      state: managed.state,
      execution_count: managed.executionCount,
      last_updated: managed.lastUpdated,
    };
    if (managed.handle.pid !== undefined) {
      snap.pid = managed.handle.pid;
    }
    return snap;
  }
}

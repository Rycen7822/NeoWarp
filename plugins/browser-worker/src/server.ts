import {
  buildArtifactView,
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  type PluginState,
} from "../../../packages/plugin-sdk/src/index.ts";
import { BrowserVerificationWorker } from "./worker.ts";
import type {
  SystemBrowserHandoffIntent,
  VerificationJobRequest,
  VerificationJobResult,
} from "./types.ts";

export interface BrowserWorkerPluginOptions {
  readonly client: PluginHostClient;
  readonly worker?: BrowserVerificationWorker;
}

interface CommandInvokeParams {
  readonly command?: string;
  readonly args?: unknown;
}

interface CancelParams {
  readonly id?: number | string;
  readonly jobId?: string;
}

/**
 * JSON-RPC plugin server for `neowarp.browser-worker` (`isolation: "dedicated"`).
 * Keeps active browser process count at 0 whenever idle and tears down all
 * verification jobs immediately on deactivate or cancellation.
 */
export class BrowserWorkerPlugin {
  private readonly client: PluginHostClient;
  private readonly worker: BrowserVerificationWorker;
  private state: PluginState = "installed";

  constructor(options: BrowserWorkerPluginOptions) {
    this.client = options.client;
    this.worker = options.worker ?? new BrowserVerificationWorker();
    this.registerHandlers();
  }

  get runtimeWorker(): BrowserVerificationWorker {
    return this.worker;
  }

  get lifecycleState(): PluginState {
    return this.state;
  }

  start(): void {
    this.client.start();
  }

  async stop(): Promise<void> {
    this.state = "draining";
    await this.worker.cancelAll("plugin stopped");
    this.state = "stopped";
    this.client.close("browser-worker stopped");
  }

  private registerHandlers(): void {
    this.client.onRequest(RPC_METHODS.PLUGIN_INITIALIZE, () => {
      this.state = "starting";
      this.client.log("info", "browser-worker initialized", { isolation: "dedicated" });
      return { ok: true, isolation: "dedicated", activeProcesses: this.worker.activeProcessCount };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_ACTIVATE, () => {
      this.state = "active";
      return { state: this.state, activeProcesses: this.worker.activeProcessCount };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_DEACTIVATE, async () => {
      this.state = "draining";
      await this.worker.cancelAll("plugin deactivated");
      this.state = "stopped";
      return { state: this.state, activeProcesses: this.worker.activeProcessCount };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_HEALTH, () => ({
      state: this.state,
      activeRefs: this.worker.activeJobCount,
      activeProcesses: this.worker.activeProcessCount,
    }));

    this.client.onRequest(RPC_METHODS.PLUGIN_INVOKE_COMMAND, (params) =>
      this.handleCommand(params),
    );

    this.client.onRequest(RPC_METHODS.PLUGIN_RUN_TASK, (params) => this.handleVerifyTask(params));

    this.client.onNotification(RPC_METHODS.CANCEL_REQUEST, async (params) => {
      const p = (params ?? {}) as CancelParams;
      if (typeof p.jobId === "string" && p.jobId.length > 0) {
        await this.worker.cancelJob(p.jobId, "cancelled via $/cancelRequest");
      } else {
        await this.worker.cancelAll("cancelled via $/cancelRequest");
      }
    });
  }

  private async handleCommand(
    params: unknown,
  ): Promise<VerificationJobResult | SystemBrowserHandoffIntent | { cancelled: boolean }> {
    const req = (params ?? {}) as CommandInvokeParams;
    switch (req.command) {
      case "browser.open": {
        const args = (req.args ?? {}) as { url?: unknown };
        if (typeof args.url !== "string") {
          throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "browser.open requires url");
        }
        return this.worker.openOrdinaryUrl(args.url);
      }
      case "browser.verify":
        return this.handleVerifyTask(req.args);
      case "browser.verify.cancel": {
        const args = (req.args ?? {}) as { jobId?: unknown };
        if (typeof args.jobId !== "string" || args.jobId.trim().length === 0) {
          throw new JsonRpcError(
            RPC_ERROR_CODES.INVALID_PARAMS,
            "browser.verify.cancel requires jobId",
          );
        }
        const cancelled = await this.worker.cancelJob(args.jobId);
        return { cancelled };
      }
      default:
        throw new JsonRpcError(
          RPC_ERROR_CODES.METHOD_NOT_FOUND,
          `unknown browser-worker command: ${String(req.command)}`,
        );
    }
  }

  private async handleVerifyTask(params: unknown): Promise<VerificationJobResult> {
    if (this.state === "draining" || this.state === "stopped") {
      throw new JsonRpcError(
        RPC_ERROR_CODES.PLUGIN_DRAINING,
        "browser-worker is draining or stopped",
      );
    }
    if (typeof params !== "object" || params === null) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "verification params must be object");
    }
    const req = params as VerificationJobRequest;
    const result = await this.worker.verify(req);
    if (result.screenshot !== undefined) {
      const view = buildArtifactView(
        `browser-verify:${result.jobId}:screenshot`,
        {
          artifactId: result.screenshot.artifactId,
          title: `Screenshot: ${result.url}`,
          kind: "image",
          mimeType: result.screenshot.mimeType,
          path: result.screenshot.path,
          sha256: result.screenshot.sha256,
          sizeBytes: result.screenshot.sizeBytes,
          runId: result.jobId,
        },
        `Verification Screenshot (${result.jobId})`,
      );
      this.client.log("info", "captured verification screenshot artifact", {
        jobId: result.jobId,
        viewId: view.viewId,
        artifactId: result.screenshot.artifactId,
      });
    }
    return result;
  }
}

import {
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  type PluginHostClientOptions,
} from "../../../packages/plugin-sdk/src/index.ts";
import {
  deleteCell,
  insertCell,
  parseIpynb,
  serializeIpynb,
  updateCellSource,
} from "./ipynb.ts";
import {
  KernelLifecycleController,
  type ExecuteCellOptions,
  type KernelLauncher,
} from "./kernel.ts";
import { validateExternalJupyterHandoff } from "./security.ts";
import {
  NOTEBOOK_PLUGIN_ID,
  NotebookValidationError,
  UnsupportedWidgetError,
  type ExternalJupyterHandoff,
  type KernelIsolationSpec,
  type NotebookCell,
  type NotebookDocument,
} from "./types.ts";

export interface NotebookPluginOptions {
  readonly client?: PluginHostClient;
  readonly clientOptions?: PluginHostClientOptions;
  readonly kernelLauncher?: KernelLauncher;
}

function requireObject(value: unknown, field: string): Readonly<Record<string, unknown>> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, `${field} must be a non-null object`);
  }
  return value as Readonly<Record<string, unknown>>;
}

function requireNotebookDocument(value: unknown): NotebookDocument {
  const obj = requireObject(value, "document");
  if (typeof obj["path"] !== "string" || !Array.isArray(obj["cells"])) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.INVALID_PARAMS,
      "document must have string path and array cells",
    );
  }
  return obj as unknown as NotebookDocument;
}

function requireNotebookCell(value: unknown): NotebookCell {
  const obj = requireObject(value, "cell");
  if (
    typeof obj["cell_id"] !== "string" ||
    typeof obj["kind"] !== "string" ||
    typeof obj["source"] !== "string"
  ) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.INVALID_PARAMS,
      "cell must have string cell_id, kind, and source",
    );
  }
  return obj as unknown as NotebookCell;
}

export interface NotebookCommandParams {
  readonly command: string;
  readonly payload?: Readonly<Record<string, unknown>>;
}

/**
 * Dedicated-isolation Native Cell Notebook plugin controller.
 * - Starts zero kernels until explicitly activated and requested.
 * - Rejects/blocks arbitrary HTML/JS/ipywidgets and emits ExternalJupyterHandoff.
 * - Deterministically shuts down all kernels to 0 on deactivate().
 */
export class NotebookCellPlugin {
  readonly client: PluginHostClient;
  readonly kernels: KernelLifecycleController;
  private active = false;

  constructor(options: NotebookPluginOptions = {}) {
    this.client = options.client ?? new PluginHostClient(options.clientOptions);
    this.kernels = new KernelLifecycleController(options.kernelLauncher);
    this.registerHandlers();
  }

  get isActive(): boolean {
    return this.active;
  }

  start(): void {
    this.client.start();
  }

  async deactivate(): Promise<{ readonly stoppedKernels: number; readonly activeKernels: number }> {
    this.active = false;
    const stoppedKernels = await this.kernels.shutdownAll();
    return {
      stoppedKernels,
      activeKernels: this.kernels.activeKernelCount(),
    };
  }

  private registerHandlers(): void {
    this.client.onRequest(RPC_METHODS.PLUGIN_INITIALIZE, () => ({
      id: NOTEBOOK_PLUGIN_ID,
      isolation: "dedicated",
      activeKernels: this.kernels.activeKernelCount(),
    }));

    this.client.onRequest(RPC_METHODS.PLUGIN_ACTIVATE, () => {
      this.active = true;
      return {
        id: NOTEBOOK_PLUGIN_ID,
        state: "active",
        activeKernels: this.kernels.activeKernelCount(),
      };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_DEACTIVATE, async () => {
      const res = await this.deactivate();
      return {
        id: NOTEBOOK_PLUGIN_ID,
        state: "stopped",
        ...res,
      };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_HEALTH, () => ({
      id: NOTEBOOK_PLUGIN_ID,
      active: this.active,
      activeKernels: this.kernels.activeKernelCount(),
      kernels: this.kernels.listKernels(),
    }));

    this.client.onRequest(RPC_METHODS.PLUGIN_INVOKE_COMMAND, async (params) => {
      if (!this.active) {
        throw new JsonRpcError(
          RPC_ERROR_CODES.PLUGIN_UNAVAILABLE,
          "notebook-cell plugin is not active",
        );
      }
      return this.handleCommand(params as NotebookCommandParams);
    });
  }

  async handleCommand(params: NotebookCommandParams): Promise<unknown> {
    if (typeof params !== "object" || params === null || typeof params.command !== "string") {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "command is required");
    }
    const payload =
      params.payload === undefined
        ? {}
        : requireObject(params.payload, "payload");
    try {
      switch (params.command) {
        case "notebook.parse":
          if (
            typeof payload["rawJson"] !== "string" ||
            typeof payload["notebookPath"] !== "string"
          ) {
            throw new JsonRpcError(
              RPC_ERROR_CODES.INVALID_PARAMS,
              "rawJson and notebookPath strings are required",
            );
          }
          return parseIpynb(payload["rawJson"], payload["notebookPath"]);
        case "notebook.serialize":
          return {
            rawJson: serializeIpynb(requireNotebookDocument(payload["document"])),
          };
        case "notebook.editCell":
          if (
            typeof payload["cellId"] !== "string" ||
            typeof payload["source"] !== "string"
          ) {
            throw new JsonRpcError(
              RPC_ERROR_CODES.INVALID_PARAMS,
              "cellId and source strings are required",
            );
          }
          return updateCellSource(
            requireNotebookDocument(payload["document"]),
            payload["cellId"],
            payload["source"],
          );
        case "notebook.insertCell": {
          const idx = payload["index"];
          if (idx !== undefined && typeof idx !== "number") {
            throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "index must be a number");
          }
          return insertCell(
            requireNotebookDocument(payload["document"]),
            requireNotebookCell(payload["cell"]),
            idx,
          );
        }
        case "notebook.deleteCell":
          if (typeof payload["cellId"] !== "string") {
            throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "cellId string is required");
          }
          return deleteCell(
            requireNotebookDocument(payload["document"]),
            payload["cellId"],
          );
        case "notebook.startKernel":
          return await this.kernels.startKernel(
            requireObject(payload["spec"], "spec") as unknown as KernelIsolationSpec,
          );
        case "notebook.executeCell": {
          if (
            typeof payload["kernelId"] !== "string" ||
            typeof payload["notebookPath"] !== "string"
          ) {
            throw new JsonRpcError(
              RPC_ERROR_CODES.INVALID_PARAMS,
              "kernelId and notebookPath strings are required",
            );
          }
          const execOpts: {
            notebookPath: string;
            kernelSpecName?: string;
            timeoutMs?: number;
            strictRejectWidgets?: boolean;
          } = {
            notebookPath: payload["notebookPath"],
          };
          if (typeof payload["kernelSpecName"] === "string") {
            execOpts.kernelSpecName = payload["kernelSpecName"];
          }
          if (typeof payload["timeoutMs"] === "number") {
            execOpts.timeoutMs = payload["timeoutMs"];
          }
          if (typeof payload["strictRejectWidgets"] === "boolean") {
            execOpts.strictRejectWidgets = payload["strictRejectWidgets"];
          }
          return await this.kernels.executeCell(
            payload["kernelId"],
            requireNotebookCell(payload["cell"]),
            execOpts as ExecuteCellOptions,
          );
        }
        case "notebook.interruptKernel":
          if (typeof payload["kernelId"] !== "string") {
            throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "kernelId string is required");
          }
          return await this.kernels.interruptKernel(payload["kernelId"]);
        case "notebook.restartKernel":
          if (typeof payload["kernelId"] !== "string") {
            throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "kernelId string is required");
          }
          return await this.kernels.restartKernel(payload["kernelId"]);
        case "notebook.shutdownKernel":
          if (typeof payload["kernelId"] !== "string") {
            throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "kernelId string is required");
          }
          await this.kernels.shutdownKernel(payload["kernelId"]);
          return { activeKernels: this.kernels.activeKernelCount() };
        case "notebook.kernelStatus":
          if (typeof payload["kernelId"] !== "string") {
            throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "kernelId string is required");
          }
          return this.kernels.kernelStatus(payload["kernelId"]);
        case "notebook.handoffJupyter":
          return validateExternalJupyterHandoff(
            requireObject(
              payload["handoff"],
              "handoff",
            ) as unknown as Partial<ExternalJupyterHandoff>,
          );
        default:
          throw new JsonRpcError(
            RPC_ERROR_CODES.METHOD_NOT_FOUND,
            `unknown notebook command: ${params.command}`,
          );
      }
    } catch (err) {
      if (err instanceof JsonRpcError) {
        throw err;
      }
      if (err instanceof UnsupportedWidgetError) {
        throw new JsonRpcError(
          RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
          err.message,
          {
            code: err.code,
            blockedMimeTypes: err.blockedMimeTypes,
            ...(err.handoff !== undefined ? { handoff: err.handoff } : {}),
          },
        );
      }
      if (err instanceof NotebookValidationError) {
        throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, err.message, {
          code: err.code,
        });
      }
      throw err;
    }
  }
}

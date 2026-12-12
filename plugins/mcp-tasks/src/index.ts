import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
} from "../../../packages/plugin-sdk/src/index.ts";
import { MCPTaskBridge } from "./bridge.ts";
import { MCPTaskError, type MCPNegotiationRequest } from "./types.ts";

export * from "./types.ts";
export * from "./bridge.ts";

export interface MCPTasksPluginOptions {
  readonly bridge?: MCPTaskBridge;
}

export interface MCPTasksPluginHandle {
  readonly bridge: MCPTaskBridge;
  isActive(): boolean;
}

interface CommandInvokeParams {
  readonly command: string;
  readonly args?: unknown;
}

function mapErrorToRpc(err: unknown): JsonRpcError {
  if (err instanceof JsonRpcError) {
    return err;
  }
  if (err instanceof MCPTaskError) {
    switch (err.code) {
      case "ERR_STALE_FENCE_TOKEN":
        return new JsonRpcError(RPC_ERROR_CODES.STALE_FENCE, err.message, { code: err.code });
      case "ERR_INVALID_MCP_TRANSITION":
        return new JsonRpcError(RPC_ERROR_CODES.INVALID_STATE_TRANSITION, err.message, {
          code: err.code,
        });
      case "ERR_TASK_NOT_FOUND":
        return new JsonRpcError(RPC_ERROR_CODES.NOT_FOUND, err.message, { code: err.code });
      case "ERR_BRIDGE_DEACTIVATED":
        return new JsonRpcError(RPC_ERROR_CODES.PLUGIN_UNAVAILABLE, err.message, {
          code: err.code,
        });
      case "ERR_MCP_STATE_OWNER_MISMATCH":
      case "ERR_INVALID_MCP_NEGOTIATION":
      case "ERR_INVALID_MCP_TASK":
        return new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, err.message, { code: err.code });
      default:
        return new JsonRpcError(RPC_ERROR_CODES.INTERNAL_ERROR, err.message, { code: err.code });
    }
  }
  return new JsonRpcError(
    RPC_ERROR_CODES.INTERNAL_ERROR,
    err instanceof Error ? err.message : String(err),
  );
}

export function attachMCPTasksPlugin(
  client: PluginHostClient,
  options: MCPTasksPluginOptions = {},
): MCPTasksPluginHandle {
  const bridge = options.bridge ?? new MCPTaskBridge();
  let active = false;

  client.onRequest(RPC_METHODS.PLUGIN_INITIALIZE, () => ({
    id: "neowarp.mcp-tasks",
    version: "0.1.0",
    apiVersion: "1",
    isolation: "dedicated",
  }));

  client.onRequest(RPC_METHODS.PLUGIN_ACTIVATE, () => {
    bridge.activate();
    active = true;
    return {
      state: "active",
      isolation: "dedicated",
      activeSessions: bridge.activeSessionCount(),
      activeProcesses: bridge.activeProcessCount(),
    };
  });

  client.onRequest(RPC_METHODS.PLUGIN_DEACTIVATE, async () => {
    active = false;
    const summary = await bridge.deactivate();
    return {
      state: "stopped",
      activeRefs: 0,
      activeSessions: summary.activeSessions,
      activeProcesses: summary.activeProcesses,
    };
  });

  client.onRequest(RPC_METHODS.PLUGIN_HEALTH, () => ({
    state: active ? "active" : "stopped",
    isolation: "dedicated",
    activeSessions: bridge.activeSessionCount(),
    activeProcesses: bridge.activeProcessCount(),
    activeRefs: active ? bridge.activeSessionCount() + bridge.activeProcessCount() : 0,
  }));

  client.onRequest(RPC_METHODS.PLUGIN_INVOKE_COMMAND, async (rawParams) => {
    if (!active) {
      throw new JsonRpcError(RPC_ERROR_CODES.PLUGIN_UNAVAILABLE, "mcp-tasks plugin is not active");
    }
    if (typeof rawParams !== "object" || rawParams === null || Array.isArray(rawParams)) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "params must be an object");
    }
    const params = rawParams as CommandInvokeParams;
    if (typeof params.command !== "string" || params.command.trim().length === 0) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "command is required");
    }
    if (typeof params.args !== "object" || params.args === null || Array.isArray(params.args)) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "args must be an object");
    }
    try {
      switch (params.command) {
        case "mcp.task.negotiate":
          return await bridge.negotiate(params.args as MCPNegotiationRequest);
        case "mcp.task.poll": {
          const args = params.args as { task_id: string; fence_token: number };
          return await bridge.poll(args.task_id, args.fence_token);
        }
        case "mcp.task.cancel": {
          const args = params.args as { task_id: string; fence_token: number; reason: string };
          return await bridge.cancel(args.task_id, args.fence_token, args.reason);
        }
        case "mcp.task.reconcile": {
          const args = params.args as { task_id: string };
          return await bridge.reconcile(args.task_id);
        }
        default:
          throw new JsonRpcError(
            RPC_ERROR_CODES.METHOD_NOT_FOUND,
            `unknown mcp-tasks command: ${params.command}`,
          );
      }
    } catch (err) {
      throw mapErrorToRpc(err);
    }
  });

  return {
    bridge,
    isActive: () => active,
  };
}

function isSameModulePath(metaUrl: string, argvPath: string | undefined): boolean {
  if (argvPath === undefined || argvPath.length === 0) {
    return false;
  }
  const current = path.resolve(fileURLToPath(metaUrl));
  const target = path.resolve(argvPath);
  if (process.platform === "win32") {
    return current.toLowerCase() === target.toLowerCase();
  }
  return current === target;
}

if (isSameModulePath(import.meta.url, process.argv[1])) {
  const client = new PluginHostClient();
  attachMCPTasksPlugin(client);
  client.start();
}

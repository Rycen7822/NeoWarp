import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
} from "../../../packages/plugin-sdk/src/index.ts";
import { GitHubApiClient } from "./client.ts";
import {
  GitHubIntegrationService,
  type CreatePRRequest,
  type ReplyReviewCommentRequest,
  type ReworkAttemptInput,
  type UpdatePRRequest,
  type VerifyCIRequest,
} from "./service.ts";
import { GitHubIntegrationError, type AutoReworkPolicy } from "./types.ts";

export * from "./types.ts";
export * from "./ledger.ts";
export * from "./client.ts";
export * from "./service.ts";

export interface GitHubPluginOptions {
  readonly baseUrl?: string;
  readonly token?: string;
  readonly reworkPolicy?: AutoReworkPolicy;
  readonly service?: GitHubIntegrationService;
}

export interface GitHubPluginHandle {
  readonly service: GitHubIntegrationService;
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
  if (err instanceof GitHubIntegrationError) {
    switch (err.code) {
      case "ERR_OPERATION_IN_FLIGHT":
      case "ERR_OPERATION_ALREADY_APPLIED":
      case "ERR_DUPLICATE_ALREADY_EXISTS":
      case "ERR_OUTCOME_UNKNOWN_REQUIRES_RECONCILIATION":
        return new JsonRpcError(RPC_ERROR_CODES.OPERATION_CONFLICT, err.message, {
          code: err.code,
        });
      case "ERR_COMMIT_SHA_MISMATCH":
        return new JsonRpcError(RPC_ERROR_CODES.STALE_REVISION, err.message, {
          code: err.code,
        });
      case "ERR_INVALID_COMMIT_SHA":
      case "ERR_INVALID_GITHUB_BINDING":
      case "ERR_INVALID_OPERATION":
      case "ERR_DUPLICATE_CHECK_REQUIRED":
      case "ERR_INVALID_AUTO_REWORK_POLICY":
      case "ERR_INVALID_REWORK_REQUEST":
        return new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, err.message, {
          code: err.code,
        });
      default:
        return new JsonRpcError(RPC_ERROR_CODES.INTERNAL_ERROR, err.message, {
          code: err.code,
          ...(err.statusCode !== undefined ? { statusCode: err.statusCode } : {}),
        });
    }
  }
  return new JsonRpcError(
    RPC_ERROR_CODES.INTERNAL_ERROR,
    err instanceof Error ? err.message : String(err),
  );
}

export function attachGitHubPlugin(
  client: PluginHostClient,
  options: GitHubPluginOptions = {},
): GitHubPluginHandle {
  const apiOptions: { baseUrl: string; token?: string } = {
    baseUrl: options.baseUrl ?? process.env["NEOWARP_GITHUB_API_URL"] ?? "https://api.github.com",
  };
  const token = options.token ?? process.env["GITHUB_TOKEN"];
  if (token !== undefined) {
    apiOptions.token = token;
  }
  const serviceOptions: {
    api: GitHubApiClient;
    reworkPolicy?: AutoReworkPolicy;
  } = {
    api: new GitHubApiClient(apiOptions),
  };
  if (options.reworkPolicy !== undefined) {
    serviceOptions.reworkPolicy = options.reworkPolicy;
  }
  const service = options.service ?? new GitHubIntegrationService(serviceOptions);

  let active = false;

  client.onRequest(RPC_METHODS.PLUGIN_INITIALIZE, () => ({
    id: "neowarp.integrations-github",
    version: "0.1.0",
    apiVersion: "1",
  }));

  client.onRequest(RPC_METHODS.PLUGIN_ACTIVATE, () => {
    active = true;
    return { state: "active" };
  });

  client.onRequest(RPC_METHODS.PLUGIN_DEACTIVATE, () => {
    active = false;
    return { state: "stopped", activeRefs: 0 };
  });

  client.onRequest(RPC_METHODS.PLUGIN_HEALTH, () => ({
    state: active ? "active" : "stopped",
    activeRefs: active ? 1 : 0,
  }));

  client.onRequest(RPC_METHODS.PLUGIN_INVOKE_COMMAND, async (rawParams) => {
    if (!active) {
      throw new JsonRpcError(RPC_ERROR_CODES.PLUGIN_UNAVAILABLE, "github plugin is not active");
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
        case "github.pr.create":
          return await service.createPR(params.args as CreatePRRequest);
        case "github.pr.update":
          return await service.updatePR(params.args as UpdatePRRequest);
        case "github.comment.reply":
          return await service.replyToReviewComment(params.args as ReplyReviewCommentRequest);
        case "github.ci.verify":
          return await service.verifyCIChecks(params.args as VerifyCIRequest);
        case "github.rework.evaluate":
          return service.rework.evaluateAndAdvance(params.args as ReworkAttemptInput);
        default:
          throw new JsonRpcError(
            RPC_ERROR_CODES.METHOD_NOT_FOUND,
            `unknown github command: ${params.command}`,
          );
      }
    } catch (err) {
      throw mapErrorToRpc(err);
    }
  });

  return {
    service,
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
  attachGitHubPlugin(client);
  client.start();
}

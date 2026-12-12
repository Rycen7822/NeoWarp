import {
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  type PluginState,
} from "../../../packages/plugin-sdk/src/index.ts";
import { AgentAdapterRegistry, type AgentAdapterRegistryOptions } from "./adapters.ts";
import {
  ALL_AGENT_PROVIDERS,
  isAgentProviderId,
  type AgentEvent,
  type AgentProviderId,
  type CancelSessionRequest,
  type ProtocolProbe,
  type ResumeSessionRequest,
  type StartSessionRequest,
} from "./types.ts";

export interface AgentAdaptersPluginOptions {
  readonly client: PluginHostClient;
  readonly registry?: AgentAdapterRegistry;
  readonly registryOptions?: Omit<AgentAdapterRegistryOptions, "onEvent">;
}

interface CapabilitiesParams {
  readonly provider?: unknown;
  readonly probe?: ProtocolProbe;
}

interface CommandInvokeParams {
  readonly command?: string;
  readonly args?: unknown;
}

/**
 * JSON-RPC plugin server for `neowarp.agent-adapters` serving structured
 * adapters for Codex, Claude, Pi, and Hermes over `PluginHostClient`.
 */
export class AgentAdaptersPlugin {
  private readonly client: PluginHostClient;
  private readonly registry: AgentAdapterRegistry;
  private state: PluginState = "installed";

  constructor(options: AgentAdaptersPluginOptions) {
    this.client = options.client;
    const onEvent = (event: AgentEvent): void => {
      try {
        this.client.notify(RPC_METHODS.AGENT_EVENT, event);
      } catch (err) {
        this.client.log("warn", "dropped agent event on closed host client", {
          sessionId: event.sessionId,
          kind: event.kind,
          error: err instanceof Error ? err.message : String(err),
        });
      }
    };
    this.registry =
      options.registry ??
      new AgentAdapterRegistry({
        ...options.registryOptions,
        onEvent,
      });
    this.registerHandlers();
  }

  get adapters(): AgentAdapterRegistry {
    return this.registry;
  }

  get lifecycleState(): PluginState {
    return this.state;
  }

  start(): void {
    this.client.start();
  }

  stop(): void {
    this.state = "draining";
    this.registry.cancelAll("agent-adapters plugin stopped");
    this.state = "stopped";
    this.client.close("agent-adapters stopped");
  }

  private registerHandlers(): void {
    this.client.onRequest(RPC_METHODS.PLUGIN_INITIALIZE, () => {
      this.state = "starting";
      this.client.log("info", "agent-adapters initialized", {
        providers: [...ALL_AGENT_PROVIDERS],
      });
      return { ok: true, providers: [...ALL_AGENT_PROVIDERS] };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_ACTIVATE, () => {
      this.state = "active";
      return { state: this.state, providers: [...ALL_AGENT_PROVIDERS] };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_DEACTIVATE, () => {
      this.state = "draining";
      this.registry.cancelAll("plugin deactivated");
      this.state = "stopped";
      return { state: this.state, activeRefs: this.registry.activeSessionCount };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_HEALTH, () => ({
      state: this.state,
      activeRefs: this.registry.activeSessionCount,
    }));

    this.client.onRequest(RPC_METHODS.AGENT_CAPABILITIES, (params) =>
      this.handleCapabilities(params),
    );
    this.client.onRequest(RPC_METHODS.AGENT_SESSION_NEW, (params) => this.handleNewSession(params));
    this.client.onRequest(RPC_METHODS.AGENT_SESSION_RESUME, (params) =>
      this.handleResumeSession(params),
    );
    this.client.onRequest(RPC_METHODS.AGENT_SESSION_CANCEL, (params) =>
      this.handleCancelSession(params),
    );
    this.client.onRequest(RPC_METHODS.PLUGIN_INVOKE_COMMAND, (params) =>
      this.handleCommand(params),
    );
  }

  private handleCapabilities(params: unknown): unknown {
    const p = (params ?? {}) as CapabilitiesParams;
    if (p.provider !== undefined) {
      if (!isAgentProviderId(p.provider)) {
        throw new JsonRpcError(
          RPC_ERROR_CODES.INVALID_PARAMS,
          `unknown agent provider: ${String(p.provider)}`,
        );
      }
      return this.registry.get(p.provider).capabilities(p.probe);
    }
    return { adapters: this.registry.listCapabilities() };
  }

  private assertAcceptingWork(): void {
    if (this.state === "draining" || this.state === "stopped") {
      throw new JsonRpcError(
        RPC_ERROR_CODES.PLUGIN_DRAINING,
        "agent-adapters is draining or stopped",
      );
    }
  }

  private handleNewSession(params: unknown): unknown {
    this.assertAcceptingWork();
    if (typeof params !== "object" || params === null) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "session params must be an object");
    }
    const req = params as StartSessionRequest;
    if (!isAgentProviderId(req.provider)) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        `unknown agent provider: ${String(req.provider)}`,
      );
    }
    return this.registry.get(req.provider).startSession(req);
  }

  private handleResumeSession(params: unknown): unknown {
    this.assertAcceptingWork();
    if (typeof params !== "object" || params === null) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "resume params must be an object");
    }
    const req = params as ResumeSessionRequest;
    if (!isAgentProviderId(req.provider)) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        `unknown agent provider: ${String(req.provider)}`,
      );
    }
    return this.registry.get(req.provider).resumeSession(req);
  }

  private handleCancelSession(params: unknown): unknown {
    if (typeof params !== "object" || params === null) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "cancel params must be an object");
    }
    const req = params as CancelSessionRequest;
    if (typeof req.sessionId !== "string" || req.sessionId.trim().length === 0) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "sessionId is required");
    }
    if (req.provider !== undefined) {
      if (!isAgentProviderId(req.provider)) {
        throw new JsonRpcError(
          RPC_ERROR_CODES.INVALID_PARAMS,
          `unknown agent provider: ${String(req.provider)}`,
        );
      }
      return this.registry.get(req.provider).cancelSession(req.sessionId, req.reason);
    }
    const prefix = req.sessionId.split("-")[0];
    const order: AgentProviderId[] = isAgentProviderId(prefix)
      ? [prefix, ...ALL_AGENT_PROVIDERS.filter((p) => p !== prefix)]
      : [...ALL_AGENT_PROVIDERS];
    for (const provider of order) {
      try {
        return this.registry.get(provider).cancelSession(req.sessionId, req.reason);
      } catch (err) {
        if (err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.NOT_FOUND) {
          continue;
        }
        throw err;
      }
    }
    throw new JsonRpcError(RPC_ERROR_CODES.NOT_FOUND, `session "${req.sessionId}" not found`);
  }

  private handleCommand(params: unknown): unknown {
    const req = (params ?? {}) as CommandInvokeParams;
    switch (req.command) {
      case RPC_METHODS.AGENT_CAPABILITIES:
        return this.handleCapabilities(req.args);
      case RPC_METHODS.AGENT_SESSION_NEW:
        return this.handleNewSession(req.args);
      case RPC_METHODS.AGENT_SESSION_RESUME:
        return this.handleResumeSession(req.args);
      case RPC_METHODS.AGENT_SESSION_CANCEL:
        return this.handleCancelSession(req.args);
      default:
        throw new JsonRpcError(
          RPC_ERROR_CODES.METHOD_NOT_FOUND,
          `unknown agent-adapters command: ${String(req.command)}`,
        );
    }
  }
}

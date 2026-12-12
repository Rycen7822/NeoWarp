import {
  JsonRpcError,
  PLUGIN_API_VERSION,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  type AgentDescriptor,
  type PluginState,
} from "./sdk.ts";
import {
  PRIMARY_ADAPTER_ID,
  assertCapabilityEnabled,
  assertResumeAllowed,
  negotiateAgentProtocol,
  type NegotiationResult,
  type ProtocolProbe,
} from "./negotiate.ts";
import {
  runVerificationLoop,
  type AgentTurnExecutor,
  type CommandExecResult,
  type CommandRunner,
  type VerificationCommand,
  type VerificationLoopResult,
} from "./loop.ts";
import { AgentViewPublisher } from "./views.ts";

export interface AgentSession {
  readonly sessionId: string;
  readonly goal: string;
  readonly workspaceRoot: string;
  readonly descriptor: AgentDescriptor;
  state: "running" | "succeeded" | "failed" | "cancelled";
  controller: AbortController;
  readonly publisher: AgentViewPublisher;
  result?: VerificationLoopResult;
}

export interface PrimaryAgentPluginOptions {
  readonly client: PluginHostClient;
  readonly provider?: string;
  readonly probes?: readonly ProtocolProbe[];
  readonly executeTurn?: AgentTurnExecutor;
  readonly runCommand?: CommandRunner;
}

interface SessionNewParams {
  readonly sessionId?: string;
  readonly goal: string;
  readonly workspaceRoot: string;
  readonly commands?: readonly VerificationCommand[];
  readonly maxIterations?: number;
  readonly probes?: readonly ProtocolProbe[];
  readonly provider?: string;
}

interface SessionResumeParams {
  readonly sessionId: string;
  readonly goal?: string;
  readonly commands?: readonly VerificationCommand[];
  readonly maxIterations?: number;
}

interface SessionCancelParams {
  readonly sessionId: string;
}

interface HostExecResponse {
  readonly exitCode?: number;
  readonly exit_code?: number;
  readonly stdout?: string;
  readonly stderr?: string;
  readonly durationMs?: number;
  readonly duration_ms?: number;
  readonly timedOut?: boolean;
  readonly timed_out?: boolean;
}

function defaultHostCommandRunner(client: PluginHostClient): CommandRunner {
  return async (cmd: VerificationCommand, signal: AbortSignal): Promise<CommandExecResult> => {
    if (signal.aborted) {
      return { exitCode: 130, stdout: "", stderr: "cancelled", durationMs: 0 };
    }
    const start = Date.now();
    const resp = await client.request<HostExecResponse>(RPC_METHODS.HOST_RUNNER_EXECUTE, {
      argv: cmd.argv,
      ...(cmd.cwd !== undefined ? { cwd: cmd.cwd } : {}),
      ...(cmd.timeoutMs !== undefined ? { timeoutMs: cmd.timeoutMs } : {}),
    });
    const exitCode = resp.exitCode ?? resp.exit_code ?? 1;
    const durationMs = resp.durationMs ?? resp.duration_ms ?? Date.now() - start;
    const timedOut = resp.timedOut ?? resp.timed_out ?? false;
    return {
      exitCode,
      stdout: resp.stdout ?? "",
      stderr: resp.stderr ?? "",
      durationMs,
      ...(timedOut ? { timedOut: true } : {}),
    };
  };
}

function defaultTurnExecutor(): AgentTurnExecutor {
  return async (input) => {
    const retryNote =
      input.previousFailure !== undefined
        ? `Addressing failure: ${input.previousFailure.summary}`
        : `Initial pass for: ${input.goal}`;
    return {
      summary: retryNote,
      changedFiles: [],
      markdownDelta: `- Agent step ${input.iteration}: ${retryNote}`,
    };
  };
}

/**
 * Primary Structured Agent Plugin wiring protocol negotiation, capability
 * enforcement, single-agent verification loop, and declarative views.
 */
export class PrimaryAgentPlugin {
  private readonly client: PluginHostClient;
  private readonly executeTurn: AgentTurnExecutor;
  private readonly runCommand: CommandRunner;
  private readonly sessions = new Map<string, AgentSession>();
  private state: PluginState = "installed";
  private negotiation: NegotiationResult;
  private nextSessionNum = 1;

  constructor(options: PrimaryAgentPluginOptions) {
    this.client = options.client;
    this.executeTurn = options.executeTurn ?? defaultTurnExecutor();
    this.runCommand = options.runCommand ?? defaultHostCommandRunner(options.client);
    const provider = options.provider ?? "primary-structured";
    const probes: readonly ProtocolProbe[] = options.probes ?? [
      {
        tier: "official_rpc",
        available: true,
        protocolVersion: "1.0",
        capabilities: {
          new_session: true,
          resume: false,
          cancel: true,
          structured_events: true,
          tool_changes: true,
          approval: true,
          usage: true,
          checkpoint: false,
        },
      },
    ];
    this.negotiation = negotiateAgentProtocol({
      adapterId: PRIMARY_ADAPTER_ID,
      provider,
      probes,
    });
    this.registerHandlers();
  }

  get descriptor(): AgentDescriptor {
    return this.negotiation.descriptor;
  }

  get pluginState(): PluginState {
    return this.state;
  }

  renegotiate(provider: string, probes: readonly ProtocolProbe[]): NegotiationResult {
    this.negotiation = negotiateAgentProtocol({
      adapterId: PRIMARY_ADAPTER_ID,
      provider,
      probes,
    });
    return this.negotiation;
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
      return {
        apiVersion: PLUGIN_API_VERSION,
        pluginId: PRIMARY_ADAPTER_ID,
        descriptor: this.negotiation.descriptor,
      };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_ACTIVATE, () => {
      this.state = "active";
      return { state: this.state, descriptor: this.negotiation.descriptor };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_DEACTIVATE, () => {
      this.state = "draining";
      for (const s of this.sessions.values()) {
        if (s.state === "running") {
          s.controller.abort("plugin deactivating");
          s.state = "cancelled";
        }
      }
      this.state = "stopped";
      return { state: this.state };
    });

    this.client.onRequest(RPC_METHODS.PLUGIN_HEALTH, () => ({
      state: this.state,
      activeRefs: this.activeSessionCount(),
    }));

    this.client.onRequest(RPC_METHODS.AGENT_CAPABILITIES, (params) => {
      const p = (params ?? {}) as { provider?: string; probes?: readonly ProtocolProbe[] };
      if (p.probes !== undefined) {
        this.renegotiate(p.provider ?? this.negotiation.descriptor.provider, p.probes);
      }
      return {
        descriptor: this.negotiation.descriptor,
        disabled_capabilities: this.negotiation.disabledCapabilities,
      };
    });

    this.client.onRequest(RPC_METHODS.AGENT_SESSION_NEW, (params) =>
      this.handleSessionNew(params as SessionNewParams),
    );

    this.client.onRequest(RPC_METHODS.AGENT_SESSION_RESUME, (params) =>
      this.handleSessionResume(params as SessionResumeParams),
    );

    this.client.onRequest(RPC_METHODS.AGENT_SESSION_CANCEL, (params) =>
      this.handleSessionCancel(params as SessionCancelParams),
    );

    this.client.onRequest(RPC_METHODS.PLUGIN_RUN_TASK, (params) =>
      this.handleSessionNew(params as SessionNewParams),
    );
  }

  private activeSessionCount(): number {
    let count = 0;
    for (const s of this.sessions.values()) {
      if (s.state === "running") {
        count += 1;
      }
    }
    return count;
  }

  private emitAgentEvent(sessionId: string, kind: string, payload: Readonly<Record<string, unknown>>): void {
    if (!this.negotiation.descriptor.capabilities.structured_events) {
      return;
    }
    this.client.notify(RPC_METHODS.AGENT_EVENT, {
      adapter_id: this.negotiation.descriptor.adapter_id,
      session_id: sessionId,
      kind,
      payload,
    });
  }

  private assertNotDraining(): void {
    if (this.state === "draining" || this.state === "stopped") {
      throw new JsonRpcError(
        RPC_ERROR_CODES.PLUGIN_DRAINING,
        `plugin is ${this.state} and cannot accept new or resumed sessions`,
      );
    }
  }

  private async handleSessionNew(params: SessionNewParams | undefined): Promise<{
    readonly sessionId: string;
    readonly descriptor: AgentDescriptor;
    readonly result: VerificationLoopResult;
  }> {
    this.assertNotDraining();
    if (params === undefined || typeof params.goal !== "string" || params.goal.trim().length === 0) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "goal is required");
    }
    if (typeof params.workspaceRoot !== "string" || params.workspaceRoot.trim().length === 0) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "workspaceRoot is required");
    }
    if (params.probes !== undefined) {
      this.renegotiate(params.provider ?? this.negotiation.descriptor.provider, params.probes);
    }

    const descriptor = this.negotiation.descriptor;
    assertCapabilityEnabled(descriptor, "new_session");

    const sessionId = params.sessionId ?? `sess-${this.nextSessionNum++}`;
    if (this.sessions.has(sessionId)) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.OPERATION_CONFLICT,
        `session "${sessionId}" already exists`,
      );
    }

    const commands: readonly VerificationCommand[] =
      params.commands !== undefined && params.commands.length > 0
        ? params.commands
        : [{ name: "default-check", argv: ["true"] }];

    const controller = new AbortController();
    const publisher = new AgentViewPublisher(this.client, sessionId);
    const session: AgentSession = {
      sessionId,
      goal: params.goal,
      workspaceRoot: params.workspaceRoot,
      descriptor,
      state: "running",
      controller,
      publisher,
    };
    this.sessions.set(sessionId, session);

    try {
      await publisher.openInitialViews(descriptor, params.goal, session.state);
      this.emitAgentEvent(sessionId, "session.started", {
        goal: params.goal,
        protocol_tier: descriptor.protocol_tier,
      });

      const recorded: VerificationLoopResult["iterations"][number][] = [];
      const loopResult = await runVerificationLoop({
        sessionId,
        goal: params.goal,
        workspaceRoot: params.workspaceRoot,
        commands,
        ...(params.maxIterations !== undefined ? { maxIterations: params.maxIterations } : {}),
        executeTurn: this.executeTurn,
        runCommand: this.runCommand,
        signal: controller.signal,
        callbacks: {
          onMarkdownChunk: (chunk) => publisher.appendMarkdown(chunk),
          onIterationComplete: async (record) => {
            recorded.push(record);
            await publisher.updateStatusTable(
              descriptor,
              recorded,
              record.allPassed ? "succeeded" : "running",
            );
            this.emitAgentEvent(sessionId, "iteration.completed", {
              iteration: record.iteration,
              all_passed: record.allPassed,
              changed_files: record.changedFiles,
            });
          },
        },
      });

      session.state = loopResult.status;
      session.result = loopResult;
      await publisher.updateStatusTable(descriptor, loopResult.iterations, loopResult.status);
      this.emitAgentEvent(sessionId, "session.finished", {
        status: loopResult.status,
        iterations: loopResult.iterations.length,
      });

      return { sessionId, descriptor, result: loopResult };
    } catch (err) {
      session.state = controller.signal.aborted ? "cancelled" : "failed";
      throw err;
    } finally {
      if (session.state === "running") {
        session.state = controller.signal.aborted ? "cancelled" : "failed";
      }
      publisher.finishStream();
    }
  }

  private async handleSessionResume(params: SessionResumeParams | undefined): Promise<{
    readonly sessionId: string;
    readonly resumed: true;
    readonly result: VerificationLoopResult;
  }> {
    this.assertNotDraining();
    assertResumeAllowed(this.negotiation.descriptor);
    if (params === undefined || typeof params.sessionId !== "string" || params.sessionId.trim().length === 0) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "sessionId is required");
    }
    const existing = this.sessions.get(params.sessionId);
    if (existing === undefined) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.NOT_FOUND,
        `session "${params.sessionId}" not found`,
      );
    }
    if (existing.state === "running") {
      throw new JsonRpcError(
        RPC_ERROR_CODES.OPERATION_CONFLICT,
        `session "${params.sessionId}" is already running`,
      );
    }

    const commands: readonly VerificationCommand[] =
      params.commands !== undefined && params.commands.length > 0
        ? params.commands
        : [{ name: "default-check", argv: ["true"] }];

    const controller = new AbortController();
    existing.controller = controller;
    existing.state = "running";
    const goal = params.goal ?? existing.goal;

    try {
      const loopResult = await runVerificationLoop({
        sessionId: existing.sessionId,
        goal,
        workspaceRoot: existing.workspaceRoot,
        commands,
        ...(params.maxIterations !== undefined ? { maxIterations: params.maxIterations } : {}),
        executeTurn: this.executeTurn,
        runCommand: this.runCommand,
        signal: controller.signal,
      });

      existing.state = loopResult.status;
      existing.result = loopResult;
      await existing.publisher.updateStatusTable(
        this.negotiation.descriptor,
        loopResult.iterations,
        loopResult.status,
      );
      return { sessionId: existing.sessionId, resumed: true, result: loopResult };
    } catch (err) {
      existing.state = controller.signal.aborted ? "cancelled" : "failed";
      throw err;
    } finally {
      if (existing.state === "running") {
        existing.state = controller.signal.aborted ? "cancelled" : "failed";
      }
    }
  }

  private handleSessionCancel(params: SessionCancelParams | undefined): {
    readonly sessionId: string;
    readonly cancelled: boolean;
  } {
    assertCapabilityEnabled(this.negotiation.descriptor, "cancel");
    if (params === undefined || typeof params.sessionId !== "string" || params.sessionId.trim().length === 0) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "sessionId is required");
    }
    const existing = this.sessions.get(params.sessionId);
    if (existing === undefined) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.NOT_FOUND,
        `session "${params.sessionId}" not found`,
      );
    }
    if (existing.state === "running") {
      existing.controller.abort("cancelled by host");
      existing.state = "cancelled";
      return { sessionId: existing.sessionId, cancelled: true };
    }
    return { sessionId: existing.sessionId, cancelled: false };
  }
}

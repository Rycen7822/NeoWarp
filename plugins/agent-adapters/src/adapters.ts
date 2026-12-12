import { randomUUID } from "node:crypto";
import { JsonRpcError, RPC_ERROR_CODES } from "../../../packages/plugin-sdk/src/index.ts";
import { SessionEventStream } from "./events.ts";
import {
  assertPreservedSessionContext,
  assertResumableIdentity,
  buildExactResumeArgv,
  buildPreservedEnv,
  buildSessionIdentityContext,
  resolveSessionIdentity,
} from "./identity.ts";
import {
  assertCapabilityEnabled,
  negotiateAdapterProtocol,
  type ProviderProtocolProfile,
} from "./negotiation.ts";
import {
  ALL_AGENT_PROVIDERS,
  type AgentEvent,
  type AgentEventListener,
  type AgentProviderId,
  type AgentSessionHandle,
  type NegotiatedAdapterInfo,
  type ProtocolProbe,
  type ResumeSessionRequest,
  type SessionIdentityContext,
  type StartSessionRequest,
  type ToolChangeRecord,
} from "./types.ts";

interface ManagedSession {
  handle: AgentSessionHandle;
  readonly stream: SessionEventStream;
}

export const CODEX_PROFILE: ProviderProtocolProfile = {
  adapterId: "neowarp.agent.codex",
  provider: "codex",
  defaultOfficialRpcVersion: "codex-app-server/1",
  officialRpcCapabilities: {
    new_session: true,
    resume: true,
    cancel: true,
    structured_events: true,
    tool_changes: true,
    approval: true,
    usage: true,
    checkpoint: false,
  },
  ptyCapabilities: {
    new_session: true,
    resume: true,
    cancel: true,
    structured_events: false,
    tool_changes: false,
    approval: false,
    usage: false,
    checkpoint: false,
  },
};

export const CLAUDE_PROFILE: ProviderProtocolProfile = {
  adapterId: "neowarp.agent.claude",
  provider: "claude",
  defaultOfficialRpcVersion: "claude-sdk/1",
  officialRpcCapabilities: {
    new_session: true,
    resume: true,
    cancel: true,
    structured_events: true,
    tool_changes: true,
    approval: true,
    usage: true,
    checkpoint: true,
  },
  ptyCapabilities: {
    new_session: true,
    resume: true,
    cancel: true,
    structured_events: false,
    tool_changes: false,
    approval: false,
    usage: false,
    checkpoint: false,
  },
};

export const PI_PROFILE: ProviderProtocolProfile = {
  adapterId: "neowarp.agent.pi",
  provider: "pi",
  defaultOfficialRpcVersion: "pi-rpc/1",
  officialRpcCapabilities: {
    new_session: true,
    resume: true,
    cancel: true,
    structured_events: true,
    tool_changes: true,
    approval: false,
    usage: true,
    checkpoint: false,
  },
  ptyCapabilities: {
    new_session: true,
    resume: true,
    cancel: true,
    structured_events: false,
    tool_changes: false,
    approval: false,
    usage: false,
    checkpoint: false,
  },
};

export const HERMES_PROFILE: ProviderProtocolProfile = {
  adapterId: "neowarp.agent.hermes",
  provider: "hermes",
  defaultOfficialRpcVersion: "hermes-rpc/1",
  officialRpcCapabilities: {
    new_session: true,
    resume: true,
    cancel: true,
    structured_events: true,
    tool_changes: false,
    approval: true,
    usage: true,
    checkpoint: false,
  },
  ptyCapabilities: {
    new_session: true,
    resume: true,
    cancel: true,
    structured_events: false,
    tool_changes: false,
    approval: false,
    usage: false,
    checkpoint: false,
  },
};

export interface StructuredAgentAdapterOptions {
  readonly defaultProbe?: ProtocolProbe;
  readonly onEvent?: AgentEventListener;
  readonly idGenerator?: () => string;
  readonly now?: () => number;
}

/**
 * Base structured Agent adapter implementing ADE §9.1 protocol negotiation,
 * exact 8-capability declaration, strict session identity preservation, and
 * separated tool-change event emission.
 */
export class StructuredAgentAdapter {
  readonly profile: ProviderProtocolProfile;
  private readonly defaultProbe: ProtocolProbe;
  private readonly onEvent: AgentEventListener | undefined;
  private readonly idGenerator: () => string;
  private readonly now: () => number;
  private readonly sessions = new Map<string, ManagedSession>();

  constructor(profile: ProviderProtocolProfile, options: StructuredAgentAdapterOptions = {}) {
    this.profile = profile;
    this.defaultProbe = options.defaultProbe ?? {
      officialRpc: {
        available: true,
        protocolVersion: profile.defaultOfficialRpcVersion,
        supportsSessionLoad: profile.officialRpcCapabilities.resume,
      },
      ptyAvailable: true,
    };
    this.onEvent = options.onEvent;
    this.idGenerator = options.idGenerator ?? (() => `${profile.provider}-${randomUUID()}`);
    this.now = options.now ?? (() => Date.now());
  }

  get provider(): AgentProviderId {
    return this.profile.provider;
  }

  get activeSessionCount(): number {
    let count = 0;
    for (const entry of this.sessions.values()) {
      if (entry.handle.status === "running") {
        count += 1;
      }
    }
    return count;
  }

  capabilities(probe?: ProtocolProbe): NegotiatedAdapterInfo {
    return negotiateAdapterProtocol(this.profile, probe ?? this.defaultProbe);
  }

  startSession(req: StartSessionRequest): AgentSessionHandle {
    if (req.provider !== this.profile.provider) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        `adapter ${this.profile.adapterId} cannot handle provider "${req.provider}"`,
      );
    }
    const negotiated = this.capabilities(req.probe);
    assertCapabilityEnabled(negotiated.descriptor, "new_session");

    const sessionId = this.idGenerator();
    const ctxOpts: {
      provider: AgentProviderId;
      workspaceDir: string;
      sessionId: string;
      wslDistro?: string;
      homeDir?: string;
      cliConfigRoot?: string;
      env?: Readonly<Record<string, string>>;
      resumeOverride?: string;
      windowsLocal?: boolean;
    } = {
      provider: req.provider,
      workspaceDir: req.workspaceDir,
      sessionId,
    };
    if (req.wslDistro !== undefined) ctxOpts.wslDistro = req.wslDistro;
    if (req.homeDir !== undefined) ctxOpts.homeDir = req.homeDir;
    if (req.cliConfigRoot !== undefined) ctxOpts.cliConfigRoot = req.cliConfigRoot;
    if (req.env !== undefined) ctxOpts.env = req.env;
    if (req.resumeOverride !== undefined) ctxOpts.resumeOverride = req.resumeOverride;
    if (req.windowsLocal !== undefined) ctxOpts.windowsLocal = req.windowsLocal;

    const baseIdentity = buildSessionIdentityContext(ctxOpts);
    const identity: SessionIdentityContext = {
      ...baseIdentity,
      env: buildPreservedEnv(baseIdentity),
    };

    const launchMode =
      negotiated.descriptor.protocol_tier === "official_rpc"
        ? "official_rpc"
        : negotiated.descriptor.protocol_tier === "pty"
          ? "pty_cli"
          : "acp_new";

    const launchCommand = this.buildNewSessionArgv(negotiated.descriptor.protocol_tier, req);
    const handle: {
      adapterId: string;
      provider: AgentProviderId;
      protocolTier: typeof negotiated.descriptor.protocol_tier;
      protocolVersion?: string;
      capabilities: typeof negotiated.descriptor.capabilities;
      identity: SessionIdentityContext;
      launchCommand: readonly string[];
      launchMode: typeof launchMode;
      status: "running";
      startedAtMs: number;
    } = {
      adapterId: this.profile.adapterId,
      provider: this.profile.provider,
      protocolTier: negotiated.descriptor.protocol_tier,
      capabilities: negotiated.descriptor.capabilities,
      identity,
      launchCommand,
      launchMode,
      status: "running",
      startedAtMs: this.now(),
    };
    if (negotiated.descriptor.protocol_version !== undefined) {
      handle.protocolVersion = negotiated.descriptor.protocol_version;
    }

    const stream = new SessionEventStream({
      adapterId: this.profile.adapterId,
      provider: this.profile.provider,
      sessionId,
      protocolTier: negotiated.descriptor.protocol_tier,
      now: this.now,
    });
    this.sessions.set(sessionId, { handle, stream });

    this.dispatchEvent(
      stream.emit("session_started", {
        workspaceDir: identity.workspaceDir,
        wslDistro: identity.wslDistro ?? null,
        cliConfigRoot: identity.cliConfigRoot,
        launchMode,
      }),
    );

    return handle;
  }

  resumeSession(req: ResumeSessionRequest): AgentSessionHandle {
    if (req.provider !== this.profile.provider) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        `adapter ${this.profile.adapterId} cannot handle provider "${req.provider}"`,
      );
    }
    const negotiated = this.capabilities(req.probe);

    const ctxOpts: {
      provider: AgentProviderId;
      workspaceDir: string;
      wslDistro?: string;
      homeDir?: string;
      cliConfigRoot?: string;
      env?: Readonly<Record<string, string>>;
      sessionId?: string;
      sessionFile?: string;
      resumeOverride?: string;
      windowsLocal?: boolean;
    } = {
      provider: req.provider,
      workspaceDir: req.workspaceDir,
    };
    if (req.wslDistro !== undefined) ctxOpts.wslDistro = req.wslDistro;
    if (req.homeDir !== undefined) ctxOpts.homeDir = req.homeDir;
    if (req.cliConfigRoot !== undefined) ctxOpts.cliConfigRoot = req.cliConfigRoot;
    if (req.env !== undefined) ctxOpts.env = req.env;
    if (req.sessionId !== undefined) ctxOpts.sessionId = req.sessionId;
    if (req.sessionFile !== undefined) ctxOpts.sessionFile = req.sessionFile;
    if (req.resumeOverride !== undefined) ctxOpts.resumeOverride = req.resumeOverride;
    if (req.windowsLocal !== undefined) ctxOpts.windowsLocal = req.windowsLocal;

    const requestedIdentity = buildSessionIdentityContext(ctxOpts);
    assertResumableIdentity(requestedIdentity);

    // Enforce capability gate: ACP without declared `session/load` disables resume
    // unless caller supplied an explicit CLI resumeOverride.
    const hasOverride = requestedIdentity.resumeOverride !== undefined;
    if (!hasOverride) {
      assertCapabilityEnabled(negotiated.descriptor, "resume");
      if (
        (negotiated.descriptor.protocol_tier === "acp_v1" ||
          negotiated.descriptor.protocol_tier === "acp_preview") &&
        negotiated.descriptor.supports_session_load !== true
      ) {
        throw new JsonRpcError(
          RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
          `${this.profile.adapterId} (${negotiated.descriptor.protocol_tier}) did not declare session/load`,
        );
      }
    }

    let resolvedId = requestedIdentity.sessionId;
    let resolvedFile = requestedIdentity.sessionFile;
    if (req.candidates !== undefined && !hasOverride) {
      const matched = resolveSessionIdentity(requestedIdentity, req.candidates);
      resolvedId = matched.sessionId;
      resolvedFile = matched.sessionFile ?? resolvedFile;
    }

    const effectiveKey = resolvedId ?? resolvedFile ?? this.idGenerator();
    const existing = this.sessions.get(effectiveKey);
    if (existing !== undefined) {
      assertPreservedSessionContext(existing.handle.identity, requestedIdentity);
    }

    const finalIdentityBase: {
      provider: AgentProviderId;
      wslDistro?: string;
      workspaceDir: string;
      cliConfigRoot: string;
      env: Readonly<Record<string, string>>;
      sessionId?: string;
      sessionFile?: string;
      resumeOverride?: string;
      windowsLocal?: boolean;
    } = {
      provider: requestedIdentity.provider,
      workspaceDir: requestedIdentity.workspaceDir,
      cliConfigRoot: requestedIdentity.cliConfigRoot,
      env: buildPreservedEnv(requestedIdentity),
    };
    if (requestedIdentity.wslDistro !== undefined) {
      finalIdentityBase.wslDistro = requestedIdentity.wslDistro;
    }
    if (resolvedId !== undefined) {
      finalIdentityBase.sessionId = resolvedId;
    }
    if (resolvedFile !== undefined) {
      finalIdentityBase.sessionFile = resolvedFile;
    }
    if (requestedIdentity.resumeOverride !== undefined) {
      finalIdentityBase.resumeOverride = requestedIdentity.resumeOverride;
    }
    if (requestedIdentity.windowsLocal !== undefined) {
      finalIdentityBase.windowsLocal = requestedIdentity.windowsLocal;
    }

    const launchMode = hasOverride
      ? "resume_override"
      : negotiated.descriptor.protocol_tier === "official_rpc"
        ? "official_rpc"
        : negotiated.descriptor.protocol_tier === "pty"
          ? "pty_cli"
          : "acp_session_load";

    const launchCommand = buildExactResumeArgv(finalIdentityBase);
    const handle: {
      adapterId: string;
      provider: AgentProviderId;
      protocolTier: typeof negotiated.descriptor.protocol_tier;
      protocolVersion?: string;
      capabilities: typeof negotiated.descriptor.capabilities;
      identity: SessionIdentityContext;
      launchCommand: readonly string[];
      launchMode: typeof launchMode;
      status: "running";
      startedAtMs: number;
    } = {
      adapterId: this.profile.adapterId,
      provider: this.profile.provider,
      protocolTier: negotiated.descriptor.protocol_tier,
      capabilities: negotiated.descriptor.capabilities,
      identity: finalIdentityBase,
      launchCommand,
      launchMode,
      status: "running",
      startedAtMs: this.now(),
    };
    if (negotiated.descriptor.protocol_version !== undefined) {
      handle.protocolVersion = negotiated.descriptor.protocol_version;
    }

    const stream =
      existing?.stream ??
      new SessionEventStream({
        adapterId: this.profile.adapterId,
        provider: this.profile.provider,
        sessionId: effectiveKey,
        protocolTier: negotiated.descriptor.protocol_tier,
        now: this.now,
      });
    this.sessions.set(effectiveKey, { handle, stream });

    this.dispatchEvent(
      stream.emit("session_resumed", {
        workspaceDir: finalIdentityBase.workspaceDir,
        wslDistro: finalIdentityBase.wslDistro ?? null,
        cliConfigRoot: finalIdentityBase.cliConfigRoot,
        sessionId: finalIdentityBase.sessionId ?? null,
        sessionFile: finalIdentityBase.sessionFile ?? null,
        resumeOverride: finalIdentityBase.resumeOverride ?? null,
        launchMode,
      }),
    );

    return handle;
  }

  cancelSession(sessionId: string, reason = "cancelled by user"): AgentSessionHandle {
    const entry = this.sessions.get(sessionId);
    if (entry === undefined) {
      throw new JsonRpcError(RPC_ERROR_CODES.NOT_FOUND, `session "${sessionId}" not found`);
    }
    if (!entry.handle.capabilities.cancel) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
        `session "${sessionId}" does not support cancel`,
      );
    }
    const updated: AgentSessionHandle = {
      ...entry.handle,
      status: "cancelled",
    };
    entry.handle = updated;
    this.dispatchEvent(entry.stream.emit("session_cancelled", { reason }));
    return updated;
  }

  /**
   * Emits a provider tool-change observation strictly separated from Git
   * worktree truth (`source: "agent_tool_observation"`, `gitWorktreeTruth: false`).
   * Rejects emission when `capabilities.tool_changes` is false (e.g. PTY).
   */
  recordToolChange(sessionId: string, change: ToolChangeRecord): AgentEvent {
    const entry = this.sessions.get(sessionId);
    if (entry === undefined) {
      throw new JsonRpcError(RPC_ERROR_CODES.NOT_FOUND, `session "${sessionId}" not found`);
    }
    if (!entry.handle.capabilities.tool_changes) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
        `${this.profile.adapterId} (${entry.handle.protocolTier}) disables tool_changes; never screen-scrape`,
      );
    }
    const event = entry.stream.emitToolChange(change);
    this.dispatchEvent(event);
    return event;
  }

  getToolObservations(sessionId: string): readonly ToolChangeRecord[] {
    const entry = this.sessions.get(sessionId);
    if (entry === undefined) {
      throw new JsonRpcError(RPC_ERROR_CODES.NOT_FOUND, `session "${sessionId}" not found`);
    }
    return entry.stream.observations;
  }

  cancelAll(reason = "adapter shutting down"): void {
    for (const [id, entry] of this.sessions.entries()) {
      if (entry.handle.status === "running") {
        this.cancelSession(id, reason);
      }
    }
  }

  protected buildNewSessionArgv(
    tier: AgentSessionHandle["protocolTier"],
    _req: StartSessionRequest,
  ): readonly string[] {
    switch (this.profile.provider) {
      case "codex":
        return tier === "official_rpc"
          ? ["codex", "app-server"]
          : tier === "pty"
            ? ["codex"]
            : ["codex", "--acp"];
      case "claude":
        return tier === "official_rpc"
          ? ["claude", "--output-format", "stream-json", "--input-format", "stream-json"]
          : tier === "pty"
            ? ["claude"]
            : ["claude", "--acp"];
      case "pi":
        return tier === "official_rpc"
          ? ["pi", "--mode", "rpc"]
          : tier === "pty"
            ? ["pi"]
            : ["pi", "--acp"];
      case "hermes":
        return tier === "official_rpc"
          ? ["hermes", "--rpc"]
          : tier === "pty"
            ? ["hermes"]
            : ["hermes", "--acp"];
    }
  }

  private dispatchEvent(event: AgentEvent): void {
    this.onEvent?.(event);
  }
}

export class CodexAdapter extends StructuredAgentAdapter {
  constructor(options: StructuredAgentAdapterOptions = {}) {
    super(CODEX_PROFILE, options);
  }
}

export class ClaudeAdapter extends StructuredAgentAdapter {
  constructor(options: StructuredAgentAdapterOptions = {}) {
    super(CLAUDE_PROFILE, options);
  }
}

export class PiAdapter extends StructuredAgentAdapter {
  constructor(options: StructuredAgentAdapterOptions = {}) {
    super(PI_PROFILE, options);
  }
}

export class HermesAdapter extends StructuredAgentAdapter {
  constructor(options: StructuredAgentAdapterOptions = {}) {
    super(HERMES_PROFILE, {
      defaultProbe: {
        acpV1: {
          available: true,
          protocolVersion: "acp/1.0",
          sessionLoad: true,
          toolChanges: false,
          approval: true,
          usage: true,
          checkpoint: false,
        },
        ptyAvailable: true,
      },
      ...options,
    });
  }
}

export interface AgentAdapterRegistryOptions {
  readonly onEvent?: AgentEventListener;
  readonly probes?: Partial<Record<AgentProviderId, ProtocolProbe>>;
  readonly now?: () => number;
}

export class AgentAdapterRegistry {
  private readonly adapters: Readonly<Record<AgentProviderId, StructuredAgentAdapter>>;

  constructor(options: AgentAdapterRegistryOptions = {}) {
    const mk = (provider: AgentProviderId): StructuredAgentAdapterOptions => {
      const opts: {
        defaultProbe?: ProtocolProbe;
        onEvent?: AgentEventListener;
        now?: () => number;
      } = {};
      const probe = options.probes?.[provider];
      if (probe !== undefined) opts.defaultProbe = probe;
      if (options.onEvent !== undefined) opts.onEvent = options.onEvent;
      if (options.now !== undefined) opts.now = options.now;
      return opts;
    };

    this.adapters = {
      codex: new CodexAdapter(mk("codex")),
      claude: new ClaudeAdapter(mk("claude")),
      pi: new PiAdapter(mk("pi")),
      hermes: new HermesAdapter(mk("hermes")),
    };
  }

  get(provider: AgentProviderId): StructuredAgentAdapter {
    return this.adapters[provider];
  }

  listCapabilities(
    probes?: Partial<Record<AgentProviderId, ProtocolProbe>>,
  ): readonly NegotiatedAdapterInfo[] {
    return ALL_AGENT_PROVIDERS.map((p) => this.adapters[p].capabilities(probes?.[p]));
  }

  get activeSessionCount(): number {
    return ALL_AGENT_PROVIDERS.reduce((sum, p) => sum + this.adapters[p].activeSessionCount, 0);
  }

  cancelAll(reason = "registry shutting down"): void {
    for (const p of ALL_AGENT_PROVIDERS) {
      this.adapters[p].cancelAll(reason);
    }
  }
}

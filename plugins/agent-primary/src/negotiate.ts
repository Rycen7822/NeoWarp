import {
  ALL_AGENT_CAPABILITY_NAMES,
  ALL_AGENT_PROTOCOL_TIERS,
  JsonRpcError,
  RPC_ERROR_CODES,
  getDisabledAgentCapabilities,
  type AgentCapabilities,
  type AgentCapabilityName,
  type AgentDescriptor,
  type AgentProtocolTier,
} from "./sdk.ts";

export const PRIMARY_ADAPTER_ID = "neowarp.agent-primary";
export const ACP_SESSION_LOAD_METHOD = "session/load";

/**
 * Capability probe reported by an upstream agent backend for a single
 * protocol tier. ACP v1 and ACP preview MUST be probed as separate entries
 * so session/load and capability differences are never conflated (ADE §9.1).
 */
export interface ProtocolProbe {
  readonly tier: AgentProtocolTier;
  readonly available: boolean;
  readonly protocolVersion?: string;
  readonly capabilities?: Partial<AgentCapabilities>;
  /** Explicit RPC/ACP methods declared by the peer (e.g. "session/load"). */
  readonly declaredMethods?: readonly string[];
  /** Explicit ACP initialize loadSession flag, if returned by peer. */
  readonly acpLoadSessionDeclared?: boolean;
}

export interface NegotiationOptions {
  readonly adapterId?: string;
  readonly provider: string;
  readonly probes: readonly ProtocolProbe[];
}

export interface NegotiationResult {
  readonly descriptor: AgentDescriptor;
  readonly disabledCapabilities: readonly AgentCapabilityName[];
  readonly selectedTier: AgentProtocolTier;
  readonly consideredTiers: readonly AgentProtocolTier[];
}

const TIER_PRIORITY: Readonly<Record<AgentProtocolTier, number>> = {
  official_rpc: 1,
  acp_v1: 2,
  acp_preview: 3,
  pty: 4,
};

/**
 * Returns the canonical preference rank (1 = highest, 4 = lowest).
 */
export function protocolTierPriority(tier: AgentProtocolTier): number {
  return TIER_PRIORITY[tier];
}

/**
 * Returns an all-false 8-capability matrix as a safe baseline.
 */
export function emptyAgentCapabilities(): AgentCapabilities {
  return {
    new_session: false,
    resume: false,
    cancel: false,
    structured_events: false,
    tool_changes: false,
    approval: false,
    usage: false,
    checkpoint: false,
  };
}

function isAcpTier(tier: AgentProtocolTier): boolean {
  return tier === "acp_v1" || tier === "acp_preview";
}

function probeDeclaresSessionLoad(probe: ProtocolProbe): boolean {
  if (probe.acpLoadSessionDeclared === true) {
    return true;
  }
  if (probe.declaredMethods !== undefined) {
    return probe.declaredMethods.includes(ACP_SESSION_LOAD_METHOD);
  }
  return false;
}

/**
 * Normalizes declared capabilities for the negotiated tier without ever
 * faking unsupported capabilities (e.g. PTY can never claim structured_events
 * or tool_changes via screen scraping; ACP session/load requires explicit
 * declaration).
 */
export function resolveCapabilitiesForProbe(probe: ProtocolProbe): {
  readonly capabilities: AgentCapabilities;
  readonly supportsSessionLoad: boolean;
} {
  const raw = probe.capabilities ?? {};

  if (probe.tier === "pty") {
    // PTY fallback never claims structured capabilities via screen scraping.
    const capabilities: AgentCapabilities = {
      new_session: raw.new_session ?? true,
      resume: false,
      cancel: raw.cancel ?? true,
      structured_events: false,
      tool_changes: false,
      approval: false,
      usage: false,
      checkpoint: false,
    };
    return { capabilities, supportsSessionLoad: false };
  }

  if (isAcpTier(probe.tier)) {
    const sessionLoadDeclared = probeDeclaresSessionLoad(probe);
    const capabilities: AgentCapabilities = {
      new_session: raw.new_session ?? true,
      resume: sessionLoadDeclared,
      cancel: raw.cancel ?? true,
      structured_events: raw.structured_events ?? true,
      tool_changes: raw.tool_changes ?? false,
      approval: raw.approval ?? false,
      usage: raw.usage ?? false,
      checkpoint: raw.checkpoint ?? false,
    };
    return { capabilities, supportsSessionLoad: sessionLoadDeclared };
  }

  // official_rpc tier: honor explicitly declared capabilities only.
  const resume = raw.resume === true;
  const sessionLoad = resume && probeDeclaresSessionLoad(probe);
  const capabilities: AgentCapabilities = {
    new_session: raw.new_session ?? true,
    resume,
    cancel: raw.cancel ?? true,
    structured_events: raw.structured_events ?? true,
    tool_changes: raw.tool_changes === true,
    approval: raw.approval === true,
    usage: raw.usage === true,
    checkpoint: raw.checkpoint === true,
  };
  return { capabilities, supportsSessionLoad: sessionLoad };
}

/**
 * Validates AgentDescriptor invariants matching protocol/rpcv1/agent.go.
 */
export function validateAgentDescriptor(descriptor: AgentDescriptor): readonly string[] {
  const errors: string[] = [];
  if (descriptor.adapter_id.trim().length === 0) {
    errors.push("adapter_id is required");
  }
  if (descriptor.provider.trim().length === 0) {
    errors.push("provider is required");
  }
  if (!ALL_AGENT_PROTOCOL_TIERS.includes(descriptor.protocol_tier)) {
    errors.push(`invalid protocol_tier: ${String(descriptor.protocol_tier)}`);
  }
  for (const cap of ALL_AGENT_CAPABILITY_NAMES) {
    if (typeof descriptor.capabilities[cap] !== "boolean") {
      errors.push(`capability ${cap} must be boolean`);
    }
  }
  if (descriptor.protocol_tier === "pty" && descriptor.capabilities.structured_events) {
    errors.push("pty tier cannot claim structured_events");
  }
  if (descriptor.protocol_tier === "pty" && descriptor.capabilities.tool_changes) {
    errors.push("pty tier cannot claim tool_changes");
  }
  if (descriptor.supports_session_load === true && !descriptor.capabilities.resume) {
    errors.push("supports_session_load requires resume capability");
  }
  return errors;
}

/**
 * Negotiates the highest-priority available protocol tier:
 *   1. official_rpc
 *   2. acp_v1
 *   3. acp_preview
 *   4. pty
 * ACP v1 and ACP preview are evaluated as strictly separate tiers.
 */
export function negotiateAgentProtocol(options: NegotiationOptions): NegotiationResult {
  const adapterId = options.adapterId ?? PRIMARY_ADAPTER_ID;
  const provider = options.provider.trim();
  if (provider.length === 0) {
    throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "provider is required for negotiation");
  }

  const consideredTiers: AgentProtocolTier[] = [];
  let chosen: ProtocolProbe | undefined;

  for (const tier of ALL_AGENT_PROTOCOL_TIERS) {
    const match = options.probes.find((p) => p.tier === tier);
    if (match !== undefined) {
      consideredTiers.push(tier);
      if (match.available && chosen === undefined) {
        chosen = match;
      }
    }
  }

  if (chosen === undefined) {
    // Explicit PTY fallback when no higher structured tier is available.
    chosen = { tier: "pty", available: true };
    if (!consideredTiers.includes("pty")) {
      consideredTiers.push("pty");
    }
  }

  const { capabilities, supportsSessionLoad } = resolveCapabilitiesForProbe(chosen);
  const descriptor: AgentDescriptor = {
    adapter_id: adapterId,
    provider,
    protocol_tier: chosen.tier,
    capabilities,
    ...(chosen.protocolVersion !== undefined ? { protocol_version: chosen.protocolVersion } : {}),
    ...(supportsSessionLoad ? { supports_session_load: true } : {}),
  };

  const errors = validateAgentDescriptor(descriptor);
  if (errors.length > 0) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.INTERNAL_ERROR,
      `invalid negotiated descriptor: ${errors.join("; ")}`,
    );
  }

  return {
    descriptor,
    disabledCapabilities: getDisabledAgentCapabilities(capabilities),
    selectedTier: chosen.tier,
    consideredTiers,
  };
}

/**
 * Enforces capability gating before executing an adapter operation.
 */
export function assertCapabilityEnabled(
  descriptor: AgentDescriptor,
  capability: AgentCapabilityName,
): void {
  if (!descriptor.capabilities[capability]) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
      `adapter "${descriptor.adapter_id}" (${descriptor.protocol_tier}) does not support "${capability}"`,
      {
        adapter_id: descriptor.adapter_id,
        protocol_tier: descriptor.protocol_tier,
        capability,
      },
    );
  }
}

/**
 * Enforces strict ACP session/load gating on resume operations.
 */
export function assertResumeAllowed(descriptor: AgentDescriptor): void {
  assertCapabilityEnabled(descriptor, "resume");
  if (isAcpTier(descriptor.protocol_tier) && descriptor.supports_session_load !== true) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
      `ACP tier "${descriptor.protocol_tier}" requires declared "${ACP_SESSION_LOAD_METHOD}" to resume`,
      {
        adapter_id: descriptor.adapter_id,
        protocol_tier: descriptor.protocol_tier,
        required_method: ACP_SESSION_LOAD_METHOD,
      },
    );
  }
}

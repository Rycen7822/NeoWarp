import {
  ALL_AGENT_PROTOCOL_TIERS,
  getDisabledAgentCapabilities,
  JsonRpcError,
  RPC_ERROR_CODES,
  type AgentCapabilities,
  type AgentCapabilityName,
  type AgentDescriptor,
  type AgentProtocolTier,
} from "../../../packages/plugin-sdk/src/index.ts";
import type {
  AcpProtocolOffer,
  AgentProviderId,
  NegotiatedAdapterInfo,
  ProtocolProbe,
} from "./types.ts";

export interface ProviderProtocolProfile {
  readonly adapterId: string;
  readonly provider: AgentProviderId;
  readonly defaultOfficialRpcVersion: string;
  readonly officialRpcCapabilities: AgentCapabilities;
  readonly ptyCapabilities: AgentCapabilities;
}

/**
 * Protocol priority rank matching `protocol/rpcv1/agent.go` Priority():
 * 1 = official_rpc, 2 = acp_v1, 3 = acp_preview, 4 = pty.
 */
export function protocolPriorityRank(tier: AgentProtocolTier): number {
  const idx = ALL_AGENT_PROTOCOL_TIERS.indexOf(tier);
  return idx === -1 ? 0 : idx + 1;
}

/**
 * Validates AgentDescriptor coherence matching `protocol/rpcv1/agent.go`
 * `AgentDescriptor.Validate()` plus strict no-screen-scraping on PTY.
 */
export function validateAgentDescriptor(desc: AgentDescriptor): void {
  if (desc.adapter_id.trim().length === 0) {
    throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "adapter_id is required");
  }
  if (desc.provider.trim().length === 0) {
    throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "provider is required");
  }
  if (!ALL_AGENT_PROTOCOL_TIERS.includes(desc.protocol_tier)) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.INVALID_PARAMS,
      `invalid protocol_tier: ${String(desc.protocol_tier)}`,
    );
  }
  if (desc.protocol_tier === "pty") {
    if (
      desc.capabilities.structured_events ||
      desc.capabilities.tool_changes ||
      desc.capabilities.approval ||
      desc.capabilities.usage ||
      desc.capabilities.checkpoint
    ) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        "pty tier cannot claim structured capabilities or screen-scraped features",
      );
    }
  }
  if (desc.supports_session_load === true && !desc.capabilities.resume) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.INVALID_PARAMS,
      "supports_session_load requires capabilities.resume to be true",
    );
  }
}

export function assertCapabilityEnabled(
  desc: AgentDescriptor,
  capability: AgentCapabilityName,
): void {
  if (!desc.capabilities[capability]) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
      `adapter "${desc.adapter_id}" (${desc.protocol_tier}) explicitly disables capability "${capability}"`,
      {
        adapter_id: desc.adapter_id,
        provider: desc.provider,
        protocol_tier: desc.protocol_tier,
        capability,
        disabled_capabilities: getDisabledAgentCapabilities(desc.capabilities),
      },
    );
  }
}

function buildAcpDescriptor(
  profile: ProviderProtocolProfile,
  tier: "acp_v1" | "acp_preview",
  offer: AcpProtocolOffer,
): AgentDescriptor {
  // ACP `session/load` is strictly gated on explicit declaration (`sessionLoad === true`).
  const sessionLoadDeclared = offer.sessionLoad === true;
  const capabilities: AgentCapabilities = {
    new_session: true,
    resume: sessionLoadDeclared,
    cancel: true,
    structured_events: true,
    tool_changes: offer.toolChanges === true,
    approval: offer.approval === true,
    usage: offer.usage === true,
    checkpoint: offer.checkpoint === true,
  };
  const desc: {
    adapter_id: string;
    provider: string;
    protocol_tier: AgentProtocolTier;
    protocol_version: string;
    capabilities: AgentCapabilities;
    supports_session_load?: boolean;
  } = {
    adapter_id: profile.adapterId,
    provider: profile.provider,
    protocol_tier: tier,
    protocol_version: offer.protocolVersion,
    capabilities,
  };
  if (sessionLoadDeclared) {
    desc.supports_session_load = true;
  }
  validateAgentDescriptor(desc);
  return desc;
}

/**
 * Negotiates protocol tier in strict ADE §9.1 priority order:
 * 1. official_rpc (official RPC / SDK)
 * 2. acp_v1 (stable ACP v1, negotiated separately from preview)
 * 3. acp_preview (ACP preview, negotiated separately from v1; session/load gated on declaration)
 * 4. pty (lowest fallback; structured/tool/approval/usage/checkpoint explicitly disabled)
 */
export function negotiateAdapterProtocol(
  profile: ProviderProtocolProfile,
  probe: ProtocolProbe,
): NegotiatedAdapterInfo {
  let descriptor: AgentDescriptor;

  if (probe.officialRpc?.available === true) {
    const base = profile.officialRpcCapabilities;
    const overrides = probe.officialRpc.capabilities;
    const capabilities: AgentCapabilities = {
      new_session: overrides?.new_session ?? base.new_session,
      resume: overrides?.resume ?? base.resume,
      cancel: overrides?.cancel ?? base.cancel,
      structured_events: overrides?.structured_events ?? base.structured_events,
      tool_changes: overrides?.tool_changes ?? base.tool_changes,
      approval: overrides?.approval ?? base.approval,
      usage: overrides?.usage ?? base.usage,
      checkpoint: overrides?.checkpoint ?? base.checkpoint,
    };
    const desc: {
      adapter_id: string;
      provider: string;
      protocol_tier: AgentProtocolTier;
      protocol_version: string;
      capabilities: AgentCapabilities;
      supports_session_load?: boolean;
    } = {
      adapter_id: profile.adapterId,
      provider: profile.provider,
      protocol_tier: "official_rpc",
      protocol_version: probe.officialRpc.protocolVersion || profile.defaultOfficialRpcVersion,
      capabilities,
    };
    if (probe.officialRpc.supportsSessionLoad === true && capabilities.resume) {
      desc.supports_session_load = true;
    }
    validateAgentDescriptor(desc);
    descriptor = desc;
  } else if (probe.acpV1?.available === true) {
    descriptor = buildAcpDescriptor(profile, "acp_v1", probe.acpV1);
  } else if (probe.acpPreview?.available === true) {
    descriptor = buildAcpDescriptor(profile, "acp_preview", probe.acpPreview);
  } else if (probe.ptyAvailable !== false) {
    descriptor = {
      adapter_id: profile.adapterId,
      provider: profile.provider,
      protocol_tier: "pty",
      protocol_version: "pty/1",
      capabilities: {
        ...profile.ptyCapabilities,
        structured_events: false,
        tool_changes: false,
        approval: false,
        usage: false,
        checkpoint: false,
      },
    };
    validateAgentDescriptor(descriptor);
  } else {
    throw new JsonRpcError(
      RPC_ERROR_CODES.PLUGIN_UNAVAILABLE,
      `no protocol tier available for provider "${profile.provider}"`,
    );
  }

  return {
    descriptor,
    disabledCapabilities: getDisabledAgentCapabilities(descriptor.capabilities),
    protocolPriorityRank: protocolPriorityRank(descriptor.protocol_tier),
    screenScrapingEnabled: false,
  };
}

import type {
  AgentCapabilities,
  AgentCapabilityName,
  AgentDescriptor,
  AgentProtocolTier,
} from "../../../packages/plugin-sdk/src/index.ts";

export const ALL_AGENT_PROVIDERS = ["codex", "claude", "pi", "hermes"] as const;
export type AgentProviderId = (typeof ALL_AGENT_PROVIDERS)[number];

export function isAgentProviderId(value: unknown): value is AgentProviderId {
  return (
    typeof value === "string" &&
    (ALL_AGENT_PROVIDERS as readonly string[]).includes(value)
  );
}

export interface OfficialRpcOffer {
  readonly available: boolean;
  readonly protocolVersion: string;
  readonly capabilities?: Partial<AgentCapabilities>;
  readonly supportsSessionLoad?: boolean;
}

export interface AcpProtocolOffer {
  readonly available: boolean;
  readonly protocolVersion: string;
  /**
   * ACP `session/load` capability. Must be explicitly declared true by the
   * agent's initialize response; never assumed when absent.
   */
  readonly sessionLoad?: boolean;
  readonly toolChanges?: boolean;
  readonly approval?: boolean;
  readonly usage?: boolean;
  readonly checkpoint?: boolean;
}

export interface ProtocolProbe {
  readonly officialRpc?: OfficialRpcOffer;
  readonly acpV1?: AcpProtocolOffer;
  readonly acpPreview?: AcpProtocolOffer;
  readonly ptyAvailable?: boolean;
}

export interface NegotiatedAdapterInfo {
  readonly descriptor: AgentDescriptor;
  readonly disabledCapabilities: readonly AgentCapabilityName[];
  readonly protocolPriorityRank: number;
  readonly screenScrapingEnabled: false;
}

/**
 * Exact session identity envelope preserved across new_session and resume
 * (ADE §9.1). Missing or ambiguous identity is always a hard error.
 */
export interface SessionIdentityContext {
  readonly provider: AgentProviderId;
  /** Undefined/empty for local host; exact WSL distribution name for WSL sessions. */
  readonly wslDistro?: string;
  readonly workspaceDir: string;
  readonly cliConfigRoot: string;
  readonly env: Readonly<Record<string, string>>;
  readonly sessionId?: string;
  readonly sessionFile?: string;
  readonly resumeOverride?: string;
  readonly windowsLocal?: boolean;
}

export interface SessionCandidate {
  readonly provider: AgentProviderId;
  readonly wslDistro?: string;
  readonly workspaceDir: string;
  readonly cliConfigRoot: string;
  readonly sessionId: string;
  readonly sessionFile?: string;
  readonly updatedAtMs?: number;
}

export interface StartSessionRequest {
  readonly provider: AgentProviderId;
  readonly wslDistro?: string;
  readonly workspaceDir: string;
  readonly homeDir?: string;
  readonly cliConfigRoot?: string;
  readonly env?: Readonly<Record<string, string>>;
  readonly initialPrompt?: string;
  readonly resumeOverride?: string;
  readonly windowsLocal?: boolean;
  readonly probe?: ProtocolProbe;
}

export interface ResumeSessionRequest {
  readonly provider: AgentProviderId;
  readonly wslDistro?: string;
  readonly workspaceDir: string;
  readonly homeDir?: string;
  readonly cliConfigRoot?: string;
  readonly env?: Readonly<Record<string, string>>;
  readonly sessionId?: string;
  readonly sessionFile?: string;
  readonly resumeOverride?: string;
  readonly candidates?: readonly SessionCandidate[];
  readonly windowsLocal?: boolean;
  readonly probe?: ProtocolProbe;
}

export interface CancelSessionRequest {
  readonly provider?: AgentProviderId;
  readonly sessionId: string;
  readonly reason?: string;
}

export type SessionLifecycleStatus = "running" | "cancelled" | "completed";

export interface AgentSessionHandle {
  readonly adapterId: string;
  readonly provider: AgentProviderId;
  readonly protocolTier: AgentProtocolTier;
  readonly protocolVersion?: string;
  readonly capabilities: AgentCapabilities;
  readonly identity: SessionIdentityContext;
  readonly launchCommand: readonly string[];
  readonly launchMode: "official_rpc" | "acp_new" | "acp_session_load" | "pty_cli" | "resume_override";
  readonly status: SessionLifecycleStatus;
  readonly startedAtMs: number;
}

export interface ToolChangeRecord {
  readonly path: string;
  readonly diff: string;
  readonly additions: number;
  readonly deletions: number;
  readonly truncated: boolean;
  readonly toolName: string;
  readonly toolCallId?: string;
}

export type AgentEventKind =
  | "session_started"
  | "session_resumed"
  | "message_delta"
  | "message_complete"
  | "tool_change"
  | "approval_request"
  | "usage"
  | "checkpoint"
  | "session_cancelled"
  | "session_completed"
  | "error";

export interface AgentToolChangePayload {
  readonly source: "agent_tool_observation";
  readonly gitWorktreeTruth: false;
  readonly change: ToolChangeRecord;
}

export interface AgentUsagePayload {
  readonly inputTokens: number;
  readonly outputTokens: number;
  readonly cachedInputTokens?: number;
  readonly costUsd?: number;
}

export interface AgentEvent {
  readonly adapterId: string;
  readonly provider: AgentProviderId;
  readonly sessionId: string;
  readonly seq: number;
  readonly timestampMs: number;
  readonly protocolTier: AgentProtocolTier;
  readonly kind: AgentEventKind;
  readonly payload: Readonly<Record<string, unknown>>;
}

export type AgentEventListener = (event: AgentEvent) => void;

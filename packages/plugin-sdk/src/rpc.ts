export const PLUGIN_API_VERSION = "1" as const;
export const JSONRPC_VERSION = "2.0" as const;
export const MAX_CONTROL_MESSAGE_BYTES = 4 * 1024 * 1024;
export const DEFAULT_IDLE_TIMEOUT_MS = 30_000;
export const DEFAULT_CONCURRENT_REQUESTS = 4;
export const DEFAULT_QUEUE_BYTES = 4 * 1024 * 1024;
export const MAX_CONCURRENT_REQUESTS = 64;
export const MAX_QUEUE_BYTES = 32 * 1024 * 1024;
export const MAX_CAPABILITIES = 32;
export const MAX_ACTIVATION_EVENTS = 64;

export type PluginApiVersion = typeof PLUGIN_API_VERSION;

export const ALL_PLUGIN_CAPABILITIES = [
  "workspace.read",
  "workspace.write",
  "runner.execute",
  "artifacts.write",
  "git.read",
  "git.write",
  "network",
  "browser.verify",
  "bots.read",
  "bots.deliver",
] as const;

export type PluginCapability = (typeof ALL_PLUGIN_CAPABILITIES)[number];

const CAPABILITY_SET: ReadonlySet<string> = new Set(ALL_PLUGIN_CAPABILITIES);

export function isPluginCapability(value: unknown): value is PluginCapability {
  return typeof value === "string" && CAPABILITY_SET.has(value);
}

export const ALL_PLUGIN_STATES = [
  "installed",
  "starting",
  "active",
  "draining",
  "stopped",
  "failed",
] as const;

export type PluginState = (typeof ALL_PLUGIN_STATES)[number];

export function canTransitionPluginState(from: PluginState, to: PluginState): boolean {
  switch (from) {
    case "installed":
      return to === "starting";
    case "starting":
      return to === "active" || to === "failed" || to === "stopped";
    case "active":
      return to === "draining" || to === "failed";
    case "draining":
      return to === "stopped" || to === "failed";
    case "stopped":
      return to === "starting";
    case "failed":
      return to === "starting" || to === "stopped";
  }
}

export type PluginIsolationMode = "shared" | "dedicated";

export interface PluginLifecycleConfig {
  readonly group: string;
  readonly idleTimeoutMs: number;
  readonly isolation?: PluginIsolationMode;
}

export interface PluginLimitsConfig {
  readonly concurrentRequests: number;
  readonly queueBytes: number;
}

export interface PluginManifest {
  readonly id: string;
  readonly version: string;
  readonly apiVersion: PluginApiVersion;
  readonly runtime: "node";
  readonly entry: string;
  readonly activation: readonly string[];
  readonly capabilities: readonly PluginCapability[];
  readonly lifecycle: PluginLifecycleConfig;
  readonly limits: PluginLimitsConfig;
}

function isValidRelativeEntry(entry: string): boolean {
  const trimmed = entry.trim();
  if (trimmed.length === 0 || trimmed.includes("\\") || trimmed.startsWith("/")) {
    return false;
  }
  const segments = trimmed.split("/");
  let depth = 0;
  for (const seg of segments) {
    if (seg === "" || seg === ".") {
      continue;
    }
    if (seg === "..") {
      depth -= 1;
      if (depth < 0) {
        return false;
      }
    } else {
      depth += 1;
    }
  }
  return depth > 0;
}

export function validatePluginManifest(value: unknown): readonly string[] {
  const errors: string[] = [];
  if (typeof value !== "object" || value === null) {
    return ["manifest must be an object"];
  }
  const m = value as Record<string, unknown>;
  if (typeof m["id"] !== "string" || m["id"].trim().length === 0) {
    errors.push("id is required");
  }
  if (typeof m["version"] !== "string" || m["version"].trim().length === 0) {
    errors.push("version is required");
  }
  if (m["apiVersion"] !== PLUGIN_API_VERSION) {
    errors.push(`apiVersion must be "${PLUGIN_API_VERSION}"`);
  }
  if (m["runtime"] !== "node") {
    errors.push('runtime must be "node"');
  }
  if (typeof m["entry"] !== "string" || !isValidRelativeEntry(m["entry"])) {
    errors.push("entry must be a safe relative forward-slash path");
  }
  if (!Array.isArray(m["activation"])) {
    errors.push("activation must be a string array");
  } else {
    if (m["activation"].length > MAX_ACTIVATION_EVENTS) {
      errors.push(`activation exceeds ${MAX_ACTIVATION_EVENTS}`);
    }
    for (const item of m["activation"]) {
      if (typeof item !== "string" || item.trim().length === 0) {
        errors.push("activation entries must be non-empty strings");
        break;
      }
    }
  }
  if (!Array.isArray(m["capabilities"])) {
    errors.push("capabilities must be an array");
  } else {
    if (m["capabilities"].length > MAX_CAPABILITIES) {
      errors.push(`capabilities exceeds ${MAX_CAPABILITIES}`);
    }
    const seen = new Set<string>();
    for (const cap of m["capabilities"]) {
      if (!isPluginCapability(cap)) {
        errors.push(`unknown capability: ${String(cap)}`);
      } else if (seen.has(cap)) {
        errors.push(`duplicate capability: ${cap}`);
      } else {
        seen.add(cap);
      }
    }
  }
  const lifecycle = m["lifecycle"] as Record<string, unknown> | undefined;
  if (typeof lifecycle !== "object" || lifecycle === null) {
    errors.push("lifecycle is required");
  } else {
    if (typeof lifecycle["group"] !== "string" || lifecycle["group"].trim().length === 0) {
      errors.push("lifecycle.group is required");
    }
    if (
      typeof lifecycle["idleTimeoutMs"] !== "number" ||
      !Number.isInteger(lifecycle["idleTimeoutMs"]) ||
      lifecycle["idleTimeoutMs"] <= 0
    ) {
      errors.push("lifecycle.idleTimeoutMs must be > 0");
    }
    const iso = lifecycle["isolation"];
    if (iso !== undefined && iso !== "shared" && iso !== "dedicated") {
      errors.push(`invalid lifecycle.isolation: ${String(iso)}`);
    }
  }
  const limits = m["limits"] as Record<string, unknown> | undefined;
  if (typeof limits !== "object" || limits === null) {
    errors.push("limits is required");
  } else {
    const cr = limits["concurrentRequests"];
    if (
      typeof cr !== "number" ||
      !Number.isInteger(cr) ||
      cr <= 0 ||
      cr > MAX_CONCURRENT_REQUESTS
    ) {
      errors.push(`limits.concurrentRequests must be in [1, ${MAX_CONCURRENT_REQUESTS}]`);
    }
    const qb = limits["queueBytes"];
    if (typeof qb !== "number" || !Number.isInteger(qb) || qb <= 0 || qb > MAX_QUEUE_BYTES) {
      errors.push(`limits.queueBytes must be in [1, ${MAX_QUEUE_BYTES}]`);
    }
  }
  return errors;
}

export function isValidPluginManifest(value: unknown): value is PluginManifest {
  return validatePluginManifest(value).length === 0;
}

export const ALL_AGENT_PROTOCOL_TIERS = [
  "official_rpc",
  "acp_v1",
  "acp_preview",
  "pty",
] as const;

export type AgentProtocolTier = (typeof ALL_AGENT_PROTOCOL_TIERS)[number];

export interface AgentCapabilities {
  readonly new_session: boolean;
  readonly resume: boolean;
  readonly cancel: boolean;
  readonly structured_events: boolean;
  readonly tool_changes: boolean;
  readonly approval: boolean;
  readonly usage: boolean;
  readonly checkpoint: boolean;
}

export type AgentCapabilityName = keyof AgentCapabilities;

export const ALL_AGENT_CAPABILITY_NAMES: readonly AgentCapabilityName[] = [
  "new_session",
  "resume",
  "cancel",
  "structured_events",
  "tool_changes",
  "approval",
  "usage",
  "checkpoint",
];

export function getDisabledAgentCapabilities(
  caps: AgentCapabilities,
): readonly AgentCapabilityName[] {
  return ALL_AGENT_CAPABILITY_NAMES.filter((name) => !caps[name]);
}

export interface AgentDescriptor {
  readonly adapter_id: string;
  readonly provider: string;
  readonly protocol_tier: AgentProtocolTier;
  readonly protocol_version?: string;
  readonly capabilities: AgentCapabilities;
  readonly supports_session_load?: boolean;
}

const PTY_FORBIDDEN_CAPABILITIES: readonly AgentCapabilityName[] = [
  "structured_events",
  "tool_changes",
  "approval",
  "usage",
  "checkpoint",
];

/**
 * Returns the canonical negotiation priority rank matching protocol/rpcv1/agent.go:
 * 1 = official_rpc, 2 = acp_v1, 3 = acp_preview, 4 = pty (0 if unknown).
 */
export function getAgentProtocolPriority(tier: AgentProtocolTier): number {
  const idx = ALL_AGENT_PROTOCOL_TIERS.indexOf(tier);
  return idx === -1 ? 0 : idx + 1;
}

/**
 * Validates AgentDescriptor invariants matching protocol/rpcv1/agent.go,
 * including strict prohibition of screen-scraped structured features on PTY.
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
  if (descriptor.protocol_tier === "pty") {
    for (const cap of PTY_FORBIDDEN_CAPABILITIES) {
      if (descriptor.capabilities[cap]) {
        errors.push(`pty tier cannot claim ${cap}`);
      }
    }
  }
  if (descriptor.supports_session_load === true && !descriptor.capabilities.resume) {
    errors.push("supports_session_load requires resume capability");
  }
  return errors;
}

/**
 * Throws UNSUPPORTED_CAPABILITY JsonRpcError when capability is explicitly
 * disabled on descriptor.
 */
export function assertAgentCapabilityEnabled(
  descriptor: AgentDescriptor,
  capability: AgentCapabilityName,
): void {
  if (!descriptor.capabilities[capability]) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
      `adapter "${descriptor.adapter_id}" (${descriptor.protocol_tier}) explicitly disables capability "${capability}"`,
      {
        adapter_id: descriptor.adapter_id,
        provider: descriptor.provider,
        protocol_tier: descriptor.protocol_tier,
        capability,
        disabled_capabilities: getDisabledAgentCapabilities(descriptor.capabilities),
      },
    );
  }
}

export const RPC_ERROR_CODES = {
  PARSE_ERROR: -32700,
  INVALID_REQUEST: -32600,
  METHOD_NOT_FOUND: -32601,
  INVALID_PARAMS: -32602,
  INTERNAL_ERROR: -32603,
  MESSAGE_TOO_LARGE: -32001,
  CAPABILITY_DENIED: -32002,
  PLUGIN_UNAVAILABLE: -32003,
  PLUGIN_DRAINING: -32004,
  VERSION_MISMATCH: -32005,
  STALE_REVISION: -32006,
  STALE_FENCE: -32007,
  OPERATION_CONFLICT: -32008,
  INVALID_STATE_TRANSITION: -32009,
  NOT_FOUND: -32010,
  CANCELLED: -32011,
  TIMEOUT: -32012,
  RESOURCE_EXHAUSTED: -32013,
  UNSUPPORTED_CAPABILITY: -32014,
} as const;

export const RPC_METHODS = {
  HELLO: "rpc.hello",
  PING: "rpc.ping",
  CANCEL_REQUEST: "$/cancelRequest",
  DAEMON_STATUS: "daemon.status",
  DAEMON_DRAIN: "daemon.drain",
  DAEMON_SHUTDOWN: "daemon.shutdown",
  GOAL_CREATE: "goal.create",
  GOAL_GET: "goal.get",
  GOAL_LIST: "goal.list",
  GOAL_CANCEL: "goal.cancel",
  TASK_CREATE: "task.create",
  TASK_GET: "task.get",
  TASK_LIST: "task.list",
  TASK_CANCEL: "task.cancel",
  TASK_TRANSITION: "task.transition",
  APPROVAL_LIST: "approval.list",
  APPROVAL_RESOLVE: "approval.resolve",
  EVENT_SUBSCRIBE: "event.subscribe",
  EVENT_UNSUBSCRIBE: "event.unsubscribe",
  EVENT_NOTIFY: "event.notify",
  RESEARCH_SPEC_CREATE: "research.spec.create",
  RESEARCH_RUN_START: "research.run.start",
  RESEARCH_RUN_GET: "research.run.get",
  RESEARCH_METRIC_RECORD: "research.metric.record",
  RESEARCH_CONCLUSION_RECORD: "research.conclusion.record",
  PLUGIN_INITIALIZE: "plugin.initialize",
  PLUGIN_ACTIVATE: "plugin.activate",
  PLUGIN_DEACTIVATE: "plugin.deactivate",
  PLUGIN_HEALTH: "plugin.health",
  PLUGIN_INVOKE_COMMAND: "plugin.command.invoke",
  PLUGIN_RUN_TASK: "plugin.task.run",
  VIEW_OPEN: "view.open",
  VIEW_PATCH: "view.patch",
  VIEW_CLOSE: "view.close",
  VIEW_SNAPSHOT: "view.snapshot",
  VIEW_ACTION: "view.action",
  VIEW_STREAM_CHUNK: "view.stream.chunk",
  AGENT_CAPABILITIES: "agent.capabilities",
  AGENT_SESSION_NEW: "agent.session.new",
  AGENT_SESSION_RESUME: "agent.session.resume",
  AGENT_SESSION_CANCEL: "agent.session.cancel",
  AGENT_EVENT: "agent.event",
  HOST_WORKSPACE_READ: "host.workspace.read",
  HOST_WORKSPACE_WRITE: "host.workspace.write",
  HOST_RUNNER_EXECUTE: "host.runner.execute",
  HOST_ARTIFACT_WRITE: "host.artifact.write",
  HOST_GIT_READ: "host.git.read",
  HOST_GIT_WRITE: "host.git.write",
  HOST_NETWORK_REQUEST: "host.network.request",
  HOST_BROWSER_VERIFY: "host.browser.verify",
  HOST_BOTS_LIST: "host.bots.list",
  HOST_BOTS_DELIVER_MESSAGE: "host.bots.deliverMessage",
  HOST_BOTS_ITEM_UPDATE: "host.bots.itemUpdate",
  HOST_BOTS_SUBSCRIBE: "host.bots.subscribe",
  HOST_BOTS_EVENT: "host.bots.event",
  CHAT_SESSION_CREATE: "chat.session.create",
  CHAT_SESSION_LIST: "chat.session.list",
  CHAT_SESSION_GET: "chat.session.get",
  CHAT_SESSION_CLOSE: "chat.session.close",
  CHAT_SESSION_SEND: "chat.session.send",
  CHAT_SESSION_STEER: "chat.session.steer",
  CHAT_SESSION_STOP: "chat.session.stop",
  CHAT_SESSION_REWIND: "chat.session.rewind",
  CHAT_SESSION_FORK: "chat.session.fork",
  CHAT_SESSION_HANDOFF: "chat.session.handoff",
  CHAT_HISTORY_PAGE: "chat.history.page",
  CHAT_QUEUE_LIST: "chat.queue.list",
  CHAT_QUEUE_EDIT: "chat.queue.edit",
  CHAT_QUEUE_REORDER: "chat.queue.reorder",
  CHAT_QUEUE_REMOVE: "chat.queue.remove",
  CHAT_QUEUE_SEND_ALL: "chat.queue.sendAll",
  CHAT_QUEUE_RESUME: "chat.queue.resume",
  CHAT_MODELS_LIST: "chat.models.list",
  CHAT_ATTACHMENT_UPLOAD: "chat.attachment.upload",
  CHAT_SUBSCRIBE: "chat.subscribe",
  CHAT_UNSUBSCRIBE: "chat.unsubscribe",
  CHAT_EVENT: "chat.event",
  BOT_CREATE: "bot.create",
  BOT_LIST: "bot.list",
  BOT_GET: "bot.get",
  BOT_UPDATE: "bot.update",
  BOT_DELETE: "bot.delete",
  BOT_RUNTIME_SUSPEND: "bot.runtime.suspend",
  BOT_RUNTIME_KEEP_ALIVE: "bot.runtime.keep_alive",
  BOT_ITEM_ADD: "bot.item.add",
  BOT_ITEM_LIST: "bot.item.list",
  BOT_ITEM_SHOW: "bot.item.show",
  BOT_ITEM_SET: "bot.item.set",
  BOT_ITEM_SNOOZE: "bot.item.snooze",
  BOT_ITEM_COMMENT: "bot.item.comment",
  BOT_ITEM_DONE: "bot.item.done",
  BOT_ITEM_CANCEL: "bot.item.cancel",
  BOT_ITEM_LINK: "bot.item.link",
  BOT_ORCH_RUN_CREATE: "bot.orchestration.runCreate",
  BOT_ORCH_WORKER_START: "bot.orchestration.workerStart",
  BOT_ORCH_WORKER_SHOW: "bot.orchestration.workerShow",
  BOT_ORCH_WORKER_READ: "bot.orchestration.workerRead",
  BOT_ORCH_WORKER_LIST: "bot.orchestration.workerList",
  BOT_ORCH_WORKER_STOP: "bot.orchestration.workerStop",
  BOT_ORCH_WORKER_ABANDON: "bot.orchestration.workerAbandon",
  BOT_ORCH_WORKER_RELEASE: "bot.orchestration.workerRelease",
  BOT_ORCH_WORKER_KEEP_OPEN: "bot.orchestration.workerKeepOpen",
  BOT_ORCH_WORKER_DONE: "bot.orchestration.workerDone",
  BOT_ORCH_SEND: "bot.orchestration.send",
  BOT_ORCH_CHECK: "bot.orchestration.check",
  BOT_ORCH_KEEPALIVE: "bot.orchestration.check.keepalive",
  BOT_ORCH_REPLY: "bot.orchestration.reply",
  BOT_ORCH_INBOX: "bot.orchestration.inbox",
  BOT_ORCH_GATE_CREATE: "bot.orchestration.gateCreate",
  BOT_ORCH_GATE_RESOLVE: "bot.orchestration.gateResolve",
  BOT_ORCH_GATE_LIST: "bot.orchestration.gateList",
  BOT_ORCH_APPROVE: "bot.orchestration.approve",
  BOT_ORCH_DENY: "bot.orchestration.deny",
  BOT_UI_ACTION: "bot.ui.action",
  BOT_GROUP_CREATE: "bot.group.create",
  BOT_GROUP_LIST: "bot.group.list",
  BOT_GROUP_SEND: "bot.group.send",
  BOT_GROUP_STOP: "bot.group.stop",
  BOT_SKILL_PROPOSAL_LIST: "bot.skill.proposal.list",
  BOT_SKILL_PROPOSAL_APPROVE: "bot.skill.proposal.approve",
  BOT_SKILL_PROPOSAL_REJECT: "bot.skill.proposal.reject",
  BOT_IMPORT_DETECT: "bot.import.detect",
  BOT_IMPORT_PLAN: "bot.import.plan",
  BOT_IMPORT_EXECUTE: "bot.import.execute",
  BOT_EXPORT_PACKAGE: "bot.export.package",
  BOT_IMPORT_ARCHIVE: "bot.import.archive",
  BOT_LOOK_AROUND_RUN: "bot.look_around.run",
  BOT_TIDY_UP_RUN: "bot.tidy_up.run",
  BOT_CHIEF_OF_STAFF_DIGEST: "bot.chief_of_staff.digest",
  BOT_SCHEDULE_LIST: "bot.schedule.list",
  BOT_SCHEDULE_SET: "bot.schedule.set",
} as const;

const METHOD_CAPABILITIES: Readonly<Record<string, PluginCapability>> = {
  [RPC_METHODS.HOST_WORKSPACE_READ]: "workspace.read",
  [RPC_METHODS.HOST_WORKSPACE_WRITE]: "workspace.write",
  [RPC_METHODS.HOST_RUNNER_EXECUTE]: "runner.execute",
  [RPC_METHODS.HOST_ARTIFACT_WRITE]: "artifacts.write",
  [RPC_METHODS.HOST_GIT_READ]: "git.read",
  [RPC_METHODS.HOST_GIT_WRITE]: "git.write",
  [RPC_METHODS.HOST_NETWORK_REQUEST]: "network",
  [RPC_METHODS.HOST_BROWSER_VERIFY]: "browser.verify",
  [RPC_METHODS.HOST_BOTS_LIST]: "bots.read",
  [RPC_METHODS.HOST_BOTS_SUBSCRIBE]: "bots.read",
  [RPC_METHODS.HOST_BOTS_DELIVER_MESSAGE]: "bots.deliver",
  [RPC_METHODS.HOST_BOTS_ITEM_UPDATE]: "bots.deliver",
};

export type LocalBotTopic = "items" | "messages" | "workers" | "groups" | "proposals";

export interface BotSummary {
  readonly id: string;
  readonly slug: string;
  readonly name: string;
  readonly agent: string;
  readonly permissionMode: string;
  readonly paused: boolean;
}

export interface BotsListRequest {
  readonly includePaused?: boolean;
}

export interface BotsListResult {
  readonly bots: readonly BotSummary[];
}

export interface BotDeliverMessageRequest {
  readonly botId: string;
  readonly text: string;
  readonly sessionId?: string;
  readonly operationId?: string;
  readonly metadata?: Readonly<Record<string, string>>;
}

export interface BotDeliverMessageResult {
  readonly botId: string;
  readonly sessionId: string;
  readonly messageId: string;
  readonly accepted: boolean;
}

export interface BotItemUpdateRequest {
  readonly itemUid: string;
  readonly expectedVersion?: number;
  readonly status?: string;
  readonly title?: string;
  readonly comment?: string;
  readonly note?: string;
  readonly reason?: string;
}

export interface BotItemUpdateResult {
  readonly itemUid: string;
  readonly version: number;
  readonly status: string;
  readonly updated: boolean;
}

export interface BotsSubscribeRequest {
  readonly botIds?: readonly string[];
  readonly topics?: readonly LocalBotTopic[];
}

export interface BotsSubscribeResult {
  readonly subscriptionId: string;
  readonly topics: readonly LocalBotTopic[];
  readonly active: boolean;
}

export function requiredCapabilityForMethod(method: string): PluginCapability | undefined {
  return METHOD_CAPABILITIES[method];
}

export type JsonRpcId = number | string;

export interface JsonRpcRequest {
  readonly jsonrpc: typeof JSONRPC_VERSION;
  readonly id?: JsonRpcId;
  readonly method: string;
  readonly params?: unknown;
}

export interface JsonRpcErrorObject {
  readonly code: number;
  readonly message: string;
  readonly data?: unknown;
}

export interface JsonRpcResponse {
  readonly jsonrpc: typeof JSONRPC_VERSION;
  readonly id: JsonRpcId | null;
  readonly result?: unknown;
  readonly error?: JsonRpcErrorObject;
}

export class JsonRpcError extends Error {
  readonly code: number;
  readonly data?: unknown;

  constructor(code: number, message: string, data?: unknown) {
    super(message);
    this.name = "JsonRpcError";
    this.code = code;
    if (data !== undefined) {
      this.data = data;
    }
  }
}

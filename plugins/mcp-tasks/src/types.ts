export const MCP_TASK_OWNER = "neowarpd" as const;

export type MCPExecutionMode = "sync" | "async";

export type MCPTaskState =
  | "pending"
  | "negotiated"
  | "running"
  | "waiting_approval"
  | "completed"
  | "failed"
  | "cancelled"
  | "outcome_unknown";

export type MCPTaskErrorCode =
  | "ERR_INVALID_MCP_TASK"
  | "ERR_MCP_STATE_OWNER_MISMATCH"
  | "ERR_INVALID_MCP_TRANSITION"
  | "ERR_INVALID_MCP_NEGOTIATION"
  | "ERR_STALE_FENCE_TOKEN"
  | "ERR_TASK_NOT_FOUND"
  | "ERR_BRIDGE_DEACTIVATED"
  | "ERR_MCP_TRANSPORT";

export class MCPTaskError extends Error {
  readonly code: MCPTaskErrorCode;

  constructor(code: MCPTaskErrorCode, message: string) {
    super(message);
    this.name = "MCPTaskError";
    this.code = code;
  }
}

export interface MCPAsyncCapability {
  readonly supports_async_tasks: boolean;
  readonly supports_progress: boolean;
  readonly supports_cancellation: boolean;
  readonly min_poll_interval_ms?: number;
  readonly max_poll_interval_ms?: number;
  readonly suggested_ttl_ms?: number;
}

export interface MCPNegotiationRequest {
  readonly task_id: string;
  readonly state_owner: string;
  readonly server_id: string;
  readonly tool_name: string;
  readonly operation_id: string;
  readonly fence_token: number;
  readonly client_capabilities: MCPAsyncCapability;
  readonly timeout_ms: number;
  readonly arguments?: Readonly<Record<string, unknown>>;
}

export interface MCPNegotiationResponse {
  readonly accepted: boolean;
  readonly mode: MCPExecutionMode;
  readonly remote_handle?: string;
  readonly poll_interval_ms?: number;
  readonly expires_at?: string;
  readonly rejection_reason?: string;
  readonly sync_result_digest?: string;
}

export interface MCPTaskRecord {
  readonly task_id: string;
  readonly state_owner: typeof MCP_TASK_OWNER;
  readonly server_id: string;
  readonly tool_name: string;
  readonly operation_id: string;
  readonly fence_token: number;
  readonly mode: MCPExecutionMode;
  readonly remote_handle?: string;
  readonly state: MCPTaskState;
  readonly progress_percent?: number;
  readonly status_message?: string;
  readonly result_digest?: string;
  readonly error_message?: string;
  readonly created_at: string;
  readonly updated_at: string;
  readonly expires_at?: string;
}

const VALID_MODES: ReadonlySet<string> = new Set(["sync", "async"]);

const VALID_STATES: ReadonlySet<string> = new Set([
  "pending",
  "negotiated",
  "running",
  "waiting_approval",
  "completed",
  "failed",
  "cancelled",
  "outcome_unknown",
]);

export function isValidMCPMode(value: string): value is MCPExecutionMode {
  return VALID_MODES.has(value);
}

export function isValidMCPTaskState(value: string): value is MCPTaskState {
  return VALID_STATES.has(value);
}

export function isTerminalMCPTaskState(state: MCPTaskState): boolean {
  return state === "completed" || state === "failed" || state === "cancelled";
}

/**
 * Mirrors protocol/integrationsv1.CanTransitionMCPTask strictly.
 * Only neowarpd drives authoritative transitions.
 */
export function canTransitionMCPTask(from: MCPTaskState, to: MCPTaskState): boolean {
  if (!isValidMCPTaskState(from) || !isValidMCPTaskState(to) || isTerminalMCPTaskState(from)) {
    return false;
  }
  switch (from) {
    case "pending":
      return (
        to === "negotiated" ||
        to === "waiting_approval" ||
        to === "failed" ||
        to === "cancelled"
      );
    case "waiting_approval":
      return to === "negotiated" || to === "cancelled" || to === "failed";
    case "negotiated":
      return (
        to === "running" ||
        to === "completed" ||
        to === "failed" ||
        to === "cancelled" ||
        to === "outcome_unknown"
      );
    case "running":
      return (
        to === "running" ||
        to === "completed" ||
        to === "failed" ||
        to === "cancelled" ||
        to === "outcome_unknown"
      );
    case "outcome_unknown":
      return to === "completed" || to === "failed" || to === "cancelled";
    default:
      return false;
  }
}

export function validateMCPNegotiationRequest(req: MCPNegotiationRequest): void {
  if (typeof req !== "object" || req === null) {
    throw new MCPTaskError("ERR_INVALID_MCP_NEGOTIATION", "negotiation request must be an object");
  }
  if (req.state_owner !== MCP_TASK_OWNER) {
    throw new MCPTaskError(
      "ERR_MCP_STATE_OWNER_MISMATCH",
      `mcp task state must be owned by ${MCP_TASK_OWNER} (got ${String(req.state_owner)})`,
    );
  }
  if (
    typeof req.task_id !== "string" ||
    req.task_id.trim().length === 0 ||
    typeof req.server_id !== "string" ||
    req.server_id.trim().length === 0 ||
    typeof req.tool_name !== "string" ||
    req.tool_name.trim().length === 0 ||
    typeof req.operation_id !== "string" ||
    req.operation_id.trim().length === 0 ||
    typeof req.client_capabilities !== "object" ||
    req.client_capabilities === null ||
    typeof req.client_capabilities.supports_async_tasks !== "boolean" ||
    !Number.isInteger(req.fence_token) ||
    req.fence_token <= 0 ||
    !Number.isFinite(req.timeout_ms) ||
    req.timeout_ms <= 0
  ) {
    throw new MCPTaskError("ERR_INVALID_MCP_NEGOTIATION", "invalid mcp async negotiation request");
  }
  const caps = req.client_capabilities;
  for (const val of [caps.min_poll_interval_ms, caps.max_poll_interval_ms, caps.suggested_ttl_ms]) {
    if (val !== undefined && (!Number.isFinite(val) || val <= 0)) {
      throw new MCPTaskError(
        "ERR_INVALID_MCP_NEGOTIATION",
        "client capability durations must be finite numbers > 0",
      );
    }
  }
}

export function validateMCPNegotiationResponse(resp: MCPNegotiationResponse): void {
  if (!resp.accepted) {
    if (resp.rejection_reason === undefined || resp.rejection_reason.trim().length === 0) {
      throw new MCPTaskError(
        "ERR_INVALID_MCP_NEGOTIATION",
        "rejected negotiation must include rejection_reason",
      );
    }
    return;
  }
  if (!isValidMCPMode(resp.mode)) {
    throw new MCPTaskError("ERR_INVALID_MCP_NEGOTIATION", `invalid mcp execution mode: ${resp.mode}`);
  }
  if (
    resp.mode === "async" &&
    (resp.remote_handle === undefined ||
      resp.remote_handle.trim().length === 0 ||
      resp.poll_interval_ms === undefined ||
      !Number.isFinite(resp.poll_interval_ms) ||
      resp.poll_interval_ms <= 0)
  ) {
    throw new MCPTaskError(
      "ERR_INVALID_MCP_NEGOTIATION",
      "async negotiation requires non-empty remote_handle and poll_interval_ms > 0",
    );
  }
}

export function validateMCPTaskRecord(rec: MCPTaskRecord): void {
  if (rec.state_owner !== MCP_TASK_OWNER) {
    throw new MCPTaskError(
      "ERR_MCP_STATE_OWNER_MISMATCH",
      `mcp task record must be owned by ${MCP_TASK_OWNER}`,
    );
  }
  if (
    rec.task_id.trim().length === 0 ||
    rec.server_id.trim().length === 0 ||
    rec.tool_name.trim().length === 0 ||
    rec.operation_id.trim().length === 0 ||
    !Number.isInteger(rec.fence_token) ||
    rec.fence_token <= 0 ||
    !isValidMCPMode(rec.mode) ||
    !isValidMCPTaskState(rec.state)
  ) {
    throw new MCPTaskError("ERR_INVALID_MCP_TASK", "invalid mcp task record");
  }
  if (
    rec.progress_percent !== undefined &&
    (!Number.isInteger(rec.progress_percent) ||
      rec.progress_percent < 0 ||
      rec.progress_percent > 100)
  ) {
    throw new MCPTaskError(
      "ERR_INVALID_MCP_TASK",
      "progress_percent must be an integer in [0, 100]",
    );
  }
  if (
    rec.mode === "async" &&
    (rec.state === "negotiated" || rec.state === "running") &&
    (rec.remote_handle === undefined || rec.remote_handle.trim().length === 0)
  ) {
    throw new MCPTaskError(
      "ERR_INVALID_MCP_TASK",
      "active async task record requires non-empty remote_handle",
    );
  }
}

import {
  canTransitionMCPTask,
  isTerminalMCPTaskState,
  MCP_TASK_OWNER,
  MCPTaskError,
  validateMCPNegotiationRequest,
  validateMCPNegotiationResponse,
  validateMCPTaskRecord,
  type MCPAsyncCapability,
  type MCPExecutionMode,
  type MCPNegotiationRequest,
  type MCPNegotiationResponse,
  type MCPTaskRecord,
  type MCPTaskState,
} from "./types.ts";

export interface MCPRemoteStatusReport {
  readonly state: "running" | "completed" | "failed" | "cancelled";
  readonly state_owner?: string;
  readonly progress_percent?: number;
  readonly status_message?: string;
  readonly result_digest?: string;
  readonly error_message?: string;
}

export interface MCPRemoteServerCapabilities extends MCPAsyncCapability {
  readonly server_id: string;
}

export interface MCPRemoteTransport {
  readonly serverId: string;
  capabilities(signal?: AbortSignal): Promise<MCPRemoteServerCapabilities>;
  startTask(
    req: MCPNegotiationRequest,
    mode: MCPExecutionMode,
    signal?: AbortSignal,
  ): Promise<MCPNegotiationResponse>;
  pollTask(remoteHandle: string, signal?: AbortSignal): Promise<MCPRemoteStatusReport>;
  cancelTask(remoteHandle: string, reason: string, signal?: AbortSignal): Promise<void>;
  close(): Promise<void> | void;
}

export interface TrackedProcessHandle {
  readonly id: string;
  terminate(): Promise<void> | void;
}

export interface HttpMCPTransportOptions {
  readonly serverId: string;
  readonly baseUrl: string;
  readonly timeoutMs?: number;
}

export class HttpMCPTransport implements MCPRemoteTransport {
  readonly serverId: string;
  private readonly baseUrl: string;
  private readonly timeoutMs: number;
  private closed = false;

  constructor(options: HttpMCPTransportOptions) {
    this.serverId = options.serverId;
    this.baseUrl = options.baseUrl.replace(/\/+$/, "");
    this.timeoutMs = options.timeoutMs ?? 15_000;
  }

  async capabilities(signal?: AbortSignal): Promise<MCPRemoteServerCapabilities> {
    return this.call<MCPRemoteServerCapabilities>("GET", "/mcp/capabilities", undefined, signal);
  }

  async startTask(
    req: MCPNegotiationRequest,
    mode: MCPExecutionMode,
    signal?: AbortSignal,
  ): Promise<MCPNegotiationResponse> {
    return this.call<MCPNegotiationResponse>(
      "POST",
      "/mcp/tasks/start",
      {
        task_id: req.task_id,
        state_owner: MCP_TASK_OWNER,
        tool_name: req.tool_name,
        operation_id: req.operation_id,
        fence_token: req.fence_token,
        mode,
        arguments: req.arguments ?? {},
      },
      signal,
    );
  }

  async pollTask(remoteHandle: string, signal?: AbortSignal): Promise<MCPRemoteStatusReport> {
    return this.call<MCPRemoteStatusReport>(
      "GET",
      `/mcp/tasks/${encodeURIComponent(remoteHandle)}/status`,
      undefined,
      signal,
    );
  }

  async cancelTask(remoteHandle: string, reason: string, signal?: AbortSignal): Promise<void> {
    await this.call<unknown>(
      "POST",
      `/mcp/tasks/${encodeURIComponent(remoteHandle)}/cancel`,
      { reason },
      signal,
    );
  }

  close(): void {
    this.closed = true;
  }

  isClosed(): boolean {
    return this.closed;
  }

  private async call<T>(
    method: string,
    path: string,
    body?: unknown,
    externalSignal?: AbortSignal,
  ): Promise<T> {
    if (this.closed) {
      throw new MCPTaskError("ERR_MCP_TRANSPORT", `transport for ${this.serverId} is closed`);
    }
    const timeoutSignal = AbortSignal.timeout(this.timeoutMs);
    const signal =
      externalSignal !== undefined ? AbortSignal.any([timeoutSignal, externalSignal]) : timeoutSignal;
    const headers: Record<string, string> = { accept: "application/json" };
    if (body !== undefined) {
      headers["content-type"] = "application/json";
    }
    let resp: Response;
    try {
      const init: RequestInit = { method, headers, signal };
      if (body !== undefined) {
        init.body = JSON.stringify(body);
      }
      resp = await fetch(`${this.baseUrl}${path}`, init);
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      throw new MCPTaskError("ERR_MCP_TRANSPORT", `MCP HTTP ${method} ${path} failed: ${message}`);
    }
    const text = await resp.text();
    if (!resp.ok) {
      throw new MCPTaskError(
        "ERR_MCP_TRANSPORT",
        `MCP HTTP ${method} ${path} returned ${resp.status}: ${text}`,
      );
    }
    return (text.trim().length === 0 ? undefined : JSON.parse(text)) as T;
  }
}

export interface NegotiateTaskResult {
  readonly response: MCPNegotiationResponse;
  readonly record: MCPTaskRecord;
}

const DEFAULT_POLL_INTERVAL_MS = 1_000;
const MAX_SAFE_DATE_MS = 8_640_000_000_000_000;

function computeExpiresAtISO(nowMs: number, ttlMs: number): string {
  if (!Number.isFinite(ttlMs) || ttlMs <= 0) {
    throw new MCPTaskError("ERR_INVALID_MCP_NEGOTIATION", "suggested_ttl_ms must be finite and > 0");
  }
  const targetMs = nowMs + ttlMs;
  if (!Number.isFinite(targetMs) || Math.abs(targetMs) > MAX_SAFE_DATE_MS) {
    throw new MCPTaskError(
      "ERR_INVALID_MCP_NEGOTIATION",
      "computed expires_at exceeds representable timestamp range",
    );
  }
  return new Date(targetMs).toISOString();
}

function clampPollInterval(
  serverPollMs: number | undefined,
  clientCaps: MCPAsyncCapability,
  serverCaps: MCPAsyncCapability,
): number {
  let interval = serverPollMs ?? serverCaps.min_poll_interval_ms ?? DEFAULT_POLL_INTERVAL_MS;
  const minBound = Math.max(
    clientCaps.min_poll_interval_ms ?? 100,
    serverCaps.min_poll_interval_ms ?? 100,
  );
  const maxBound = Math.min(
    clientCaps.max_poll_interval_ms ?? 60_000,
    serverCaps.max_poll_interval_ms ?? 60_000,
  );
  if (interval < minBound) {
    interval = minBound;
  }
  if (maxBound >= minBound && interval > maxBound) {
    interval = maxBound;
  }
  return interval;
}

/**
 * MCP async task capability negotiation & bridge.
 * neowarpd remains the sole authoritative state machine; remote MCP servers
 * execute tools and report progress only.
 */
export class MCPTaskBridge {
  private readonly transports = new Map<string, MCPRemoteTransport>();
  private readonly activeSessions = new Set<string>();
  private readonly activeProcs = new Map<string, TrackedProcessHandle>();
  private readonly tasks = new Map<string, MCPTaskRecord>();
  private readonly inFlightControllers = new Set<AbortController>();
  private readonly nowFn: () => Date;
  private active = true;

  constructor(nowFn: () => Date = () => new Date()) {
    this.nowFn = nowFn;
  }

  registerTransport(transport: MCPRemoteTransport): void {
    this.assertActive();
    const prev = this.transports.get(transport.serverId);
    if (prev !== undefined && prev !== transport) {
      void Promise.resolve(prev.close());
    }
    this.transports.set(transport.serverId, transport);
    this.activeSessions.add(transport.serverId);
  }

  trackProcess(proc: TrackedProcessHandle): void {
    this.assertActive();
    this.activeProcs.set(proc.id, proc);
  }

  untrackProcess(id: string): void {
    this.activeProcs.delete(id);
  }

  activate(): void {
    this.active = true;
  }

  isActive(): boolean {
    return this.active;
  }

  activeSessionCount(): number {
    return this.activeSessions.size;
  }

  activeProcessCount(): number {
    return this.activeProcs.size;
  }

  getTask(taskId: string): MCPTaskRecord | undefined {
    return this.tasks.get(taskId);
  }

  listTasks(): readonly MCPTaskRecord[] {
    return [...this.tasks.values()];
  }

  /**
   * Negotiates sync/async execution capability with an MCP server while keeping
   * neowarpd as the sole authoritative state owner.
   */
  async negotiate(req: MCPNegotiationRequest): Promise<NegotiateTaskResult> {
    this.assertActive();
    validateMCPNegotiationRequest(req);
    if (this.tasks.has(req.task_id)) {
      throw new MCPTaskError(
        "ERR_INVALID_MCP_TRANSITION",
        `MCP task ${req.task_id} already exists and cannot be overwritten`,
      );
    }

    const transport = this.requireTransport(req.server_id);
    const now = this.nowFn();
    const nowISO = now.toISOString();

    const initialRecord: MCPTaskRecord = {
      task_id: req.task_id,
      state_owner: MCP_TASK_OWNER,
      server_id: req.server_id,
      tool_name: req.tool_name,
      operation_id: req.operation_id,
      fence_token: req.fence_token,
      mode: req.client_capabilities.supports_async_tasks ? "async" : "sync",
      state: "pending",
      created_at: nowISO,
      updated_at: nowISO,
    };
    validateMCPTaskRecord(initialRecord);
    this.tasks.set(req.task_id, initialRecord);

    let normalizedResp: MCPNegotiationResponse;
    let chosenMode: MCPExecutionMode = req.client_capabilities.supports_async_tasks
      ? "async"
      : "sync";
    try {
      const serverCaps = await this.withAbort((sig) => transport.capabilities(sig));
      this.assertActive();
      chosenMode =
        req.client_capabilities.supports_async_tasks && serverCaps.supports_async_tasks
          ? "async"
          : "sync";
      const rawResp = await this.withAbort((sig) => transport.startTask(req, chosenMode, sig));
      this.assertActive();

      if (rawResp.accepted && chosenMode === "sync" && rawResp.mode === "async") {
        throw new MCPTaskError(
          "ERR_INVALID_MCP_NEGOTIATION",
          "remote server attempted sync->async escalation without negotiated async support",
        );
      }

      const pollInterval =
        rawResp.accepted && rawResp.mode === "async"
          ? clampPollInterval(rawResp.poll_interval_ms, req.client_capabilities, serverCaps)
          : rawResp.poll_interval_ms;

      const ttlMs =
        serverCaps.suggested_ttl_ms ?? req.client_capabilities.suggested_ttl_ms ?? req.timeout_ms;
      const expiresAt =
        rawResp.expires_at ??
        (rawResp.accepted && rawResp.mode === "async"
          ? computeExpiresAtISO(this.nowFn().getTime(), ttlMs)
          : undefined);

      normalizedResp = {
        ...rawResp,
        ...(pollInterval !== undefined ? { poll_interval_ms: pollInterval } : {}),
        ...(expiresAt !== undefined ? { expires_at: expiresAt } : {}),
      };
      validateMCPNegotiationResponse(normalizedResp);
    } catch (err) {
      if (!this.active) {
        throw new MCPTaskError("ERR_BRIDGE_DEACTIVATED", "mcp-tasks bridge is deactivated");
      }
      const msg = err instanceof Error ? err.message : String(err);
      const live = this.tasks.get(req.task_id);
      if (live !== undefined && canTransitionMCPTask(live.state, "failed")) {
        this.transitionTask(live, "failed", { mode: chosenMode, error_message: msg });
      }
      throw err;
    }

    const live = this.requireTask(req.task_id);
    if (isTerminalMCPTaskState(live.state)) {
      return { response: normalizedResp, record: live };
    }

    if (!normalizedResp.accepted) {
      const failed = this.transitionTask(live, "failed", {
        mode: chosenMode,
        ...(normalizedResp.rejection_reason !== undefined
          ? { error_message: normalizedResp.rejection_reason }
          : {}),
      });
      return { response: normalizedResp, record: failed };
    }

    const negotiated = this.transitionTask(live, "negotiated", {
      mode: normalizedResp.mode,
      ...(normalizedResp.remote_handle !== undefined
        ? { remote_handle: normalizedResp.remote_handle }
        : {}),
      ...(normalizedResp.expires_at !== undefined
        ? { expires_at: normalizedResp.expires_at }
        : {}),
    });

    if (normalizedResp.mode === "sync") {
      const completed = this.transitionTask(negotiated, "completed", {
        progress_percent: 100,
        ...(normalizedResp.sync_result_digest !== undefined
          ? { result_digest: normalizedResp.sync_result_digest }
          : {}),
      });
      return { response: normalizedResp, record: completed };
    }

    return { response: normalizedResp, record: negotiated };
  }

  /**
   * Polls remote progress while neowarpd validates fence tokens and enforces the
   * authoritative task state machine. Re-reads live state after async I/O so
   * stale polls can never resurrect a terminal task.
   */
  async poll(taskId: string, fenceToken: number): Promise<MCPTaskRecord> {
    this.assertActive();
    if (typeof taskId !== "string" || taskId.trim().length === 0) {
      throw new MCPTaskError("ERR_INVALID_MCP_TASK", "task_id must be a non-empty string");
    }
    const current = this.requireTask(taskId);
    this.assertFenceToken(current, fenceToken);

    if (isTerminalMCPTaskState(current.state)) {
      return current;
    }
    if (current.state === "outcome_unknown") {
      throw new MCPTaskError(
        "ERR_INVALID_MCP_TRANSITION",
        `task ${taskId} is outcome_unknown; call reconcile instead of poll`,
      );
    }
    if (current.remote_handle === undefined || current.remote_handle.trim().length === 0) {
      throw new MCPTaskError("ERR_INVALID_MCP_TASK", `task ${taskId} missing remote_handle`);
    }

    const transport = this.requireTransport(current.server_id);
    const remoteHandle = current.remote_handle;
    let report: MCPRemoteStatusReport;
    try {
      report = await this.withAbort((sig) => transport.pollTask(remoteHandle, sig));
    } catch (err) {
      this.assertActive();
      const liveAfterErr = this.requireTask(taskId);
      this.assertFenceToken(liveAfterErr, fenceToken);
      if (isTerminalMCPTaskState(liveAfterErr.state)) {
        return liveAfterErr;
      }
      const msg = err instanceof Error ? err.message : String(err);
      return this.transitionTask(liveAfterErr, "outcome_unknown", { error_message: msg });
    }

    this.assertActive();
    const live = this.requireTask(taskId);
    this.assertFenceToken(live, fenceToken);
    if (isTerminalMCPTaskState(live.state)) {
      return live;
    }
    return this.applyRemoteReport(live, report);
  }

  async cancel(taskId: string, fenceToken: number, reason: string): Promise<MCPTaskRecord> {
    this.assertActive();
    if (typeof taskId !== "string" || taskId.trim().length === 0 || typeof reason !== "string") {
      throw new MCPTaskError("ERR_INVALID_MCP_TASK", "task_id and reason must be strings");
    }
    const current = this.requireTask(taskId);
    this.assertFenceToken(current, fenceToken);

    if (isTerminalMCPTaskState(current.state)) {
      throw new MCPTaskError(
        "ERR_INVALID_MCP_TRANSITION",
        `cannot cancel terminal task ${taskId} in state ${current.state}`,
      );
    }
    if (current.remote_handle !== undefined && current.remote_handle.length > 0) {
      const transport = this.requireTransport(current.server_id);
      const remoteHandle = current.remote_handle;
      await this.withAbort((sig) => transport.cancelTask(remoteHandle, reason, sig));
      this.assertActive();
    }
    const live = this.requireTask(taskId);
    this.assertFenceToken(live, fenceToken);
    return this.transitionTask(live, "cancelled", { status_message: reason });
  }

  /**
   * Reconciles a task (especially from `outcome_unknown`) against remote status.
   * Per contract, `outcome_unknown` may ONLY transition to terminal states
   * (`completed`, `failed`, `cancelled`), never back to `running`.
   */
  async reconcile(taskId: string): Promise<MCPTaskRecord> {
    this.assertActive();
    if (typeof taskId !== "string" || taskId.trim().length === 0) {
      throw new MCPTaskError("ERR_INVALID_MCP_TASK", "task_id must be a non-empty string");
    }
    const current = this.requireTask(taskId);
    if (isTerminalMCPTaskState(current.state)) {
      return current;
    }
    if (current.remote_handle === undefined || current.remote_handle.trim().length === 0) {
      return this.transitionTask(current, "failed", {
        error_message: "missing remote_handle during reconciliation",
      });
    }
    const transport = this.requireTransport(current.server_id);
    const remoteHandle = current.remote_handle;
    const report = await this.withAbort((sig) => transport.pollTask(remoteHandle, sig));
    this.assertActive();
    const live = this.requireTask(taskId);
    if (isTerminalMCPTaskState(live.state)) {
      return live;
    }
    if (live.state === "outcome_unknown" && report.state === "running") {
      throw new MCPTaskError(
        "ERR_INVALID_MCP_TRANSITION",
        "outcome_unknown cannot transition back to running; remote must reach terminal state",
      );
    }
    return this.applyRemoteReport(live, report);
  }

  /**
   * Deterministic teardown on deactivate: aborts in-flight calls, closes all
   * remote sessions, and terminates all tracked processes to 0 active handles.
   */
  async deactivate(): Promise<{ readonly activeSessions: number; readonly activeProcesses: number }> {
    this.active = false;

    for (const ctrl of this.inFlightControllers) {
      ctrl.abort(new Error("mcp-tasks bridge deactivated"));
    }
    this.inFlightControllers.clear();

    const closePromises: Array<Promise<void>> = [];
    for (const transport of this.transports.values()) {
      closePromises.push(Promise.resolve(transport.close()));
    }
    for (const proc of this.activeProcs.values()) {
      closePromises.push(Promise.resolve(proc.terminate()));
    }
    await Promise.allSettled(closePromises);

    this.transports.clear();
    this.activeSessions.clear();
    this.activeProcs.clear();

    return {
      activeSessions: this.activeSessions.size,
      activeProcesses: this.activeProcs.size,
    };
  }

  private applyRemoteReport(
    current: MCPTaskRecord,
    report: MCPRemoteStatusReport,
  ): MCPTaskRecord {
    // Reject any attempt by a remote MCP server to claim state ownership.
    if (report.state_owner !== undefined && report.state_owner !== MCP_TASK_OWNER) {
      throw new MCPTaskError(
        "ERR_MCP_STATE_OWNER_MISMATCH",
        `remote server claimed state_owner=${report.state_owner}; only ${MCP_TASK_OWNER} owns state`,
      );
    }
    return this.transitionTask(current, report.state, {
      ...(report.progress_percent !== undefined
        ? { progress_percent: report.progress_percent }
        : {}),
      ...(report.status_message !== undefined ? { status_message: report.status_message } : {}),
      ...(report.result_digest !== undefined ? { result_digest: report.result_digest } : {}),
      ...(report.error_message !== undefined ? { error_message: report.error_message } : {}),
    });
  }

  private transitionTask(
    current: MCPTaskRecord,
    nextState: MCPTaskState,
    patch: Partial<
      Pick<
        MCPTaskRecord,
        | "mode"
        | "remote_handle"
        | "progress_percent"
        | "status_message"
        | "result_digest"
        | "error_message"
        | "expires_at"
      >
    >,
  ): MCPTaskRecord {
    if (!canTransitionMCPTask(current.state, nextState)) {
      throw new MCPTaskError(
        "ERR_INVALID_MCP_TRANSITION",
        `illegal MCP task transition ${current.state} -> ${nextState}`,
      );
    }
    const updated: MCPTaskRecord = {
      ...current,
      ...patch,
      state_owner: MCP_TASK_OWNER,
      state: nextState,
      updated_at: this.nowFn().toISOString(),
    };
    validateMCPTaskRecord(updated);
    this.tasks.set(updated.task_id, updated);
    return updated;
  }

  private assertActive(): void {
    if (!this.active) {
      throw new MCPTaskError("ERR_BRIDGE_DEACTIVATED", "mcp-tasks bridge is deactivated");
    }
  }

  private requireTransport(serverId: string): MCPRemoteTransport {
    const transport = this.transports.get(serverId);
    if (transport === undefined) {
      throw new MCPTaskError("ERR_MCP_TRANSPORT", `no registered MCP transport for ${serverId}`);
    }
    return transport;
  }

  private requireTask(taskId: string): MCPTaskRecord {
    const task = this.tasks.get(taskId);
    if (task === undefined) {
      throw new MCPTaskError("ERR_TASK_NOT_FOUND", `unknown MCP task ${taskId}`);
    }
    return task;
  }

  private assertFenceToken(rec: MCPTaskRecord, fenceToken: number): void {
    if (!Number.isInteger(fenceToken) || fenceToken <= 0 || rec.fence_token !== fenceToken) {
      throw new MCPTaskError(
        "ERR_STALE_FENCE_TOKEN",
        `stale fence_token ${fenceToken} for task ${rec.task_id} (expected ${rec.fence_token})`,
      );
    }
  }

  private async withAbort<T>(fn: (signal: AbortSignal) => Promise<T>): Promise<T> {
    const ctrl = new AbortController();
    this.inFlightControllers.add(ctrl);
    try {
      return await fn(ctrl.signal);
    } finally {
      this.inFlightControllers.delete(ctrl);
    }
  }
}

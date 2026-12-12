import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import http from "node:http";
import type { AddressInfo } from "node:net";
import { PassThrough } from "node:stream";
import test from "node:test";
import {
  JSONRPC_VERSION,
  PluginHostClient,
  RPC_METHODS,
  validatePluginManifest,
  type PluginManifest,
} from "../../../packages/plugin-sdk/src/index.ts";
import {
  attachMCPTasksPlugin,
  HttpMCPTransport,
  MCP_TASK_OWNER,
  MCPTaskBridge,
  MCPTaskError,
  type MCPRemoteStatusReport,
} from "./index.ts";

interface FakeMCPServer {
  readonly baseUrl: string;
  supportsAsync: boolean;
  failNextPollWith500: boolean;
  nextReport: MCPRemoteStatusReport;
  cancelledHandles: string[];
  close(): Promise<void>;
}

async function startFakeMCPServer(): Promise<FakeMCPServer> {
  let handleSeq = 1;
  const state: FakeMCPServer = {
    baseUrl: "",
    supportsAsync: true,
    failNextPollWith500: false,
    nextReport: { state: "running", progress_percent: 40, status_message: "analyzing" },
    cancelledHandles: [],
    close: async () => undefined,
  };

  const server = http.createServer((req, res) => {
    const url = new URL(req.url ?? "/", "http://127.0.0.1");
    const method = req.method ?? "GET";
    const chunks: Buffer[] = [];
    req.on("data", (c: Buffer) => chunks.push(c));
    req.on("end", () => {
      const rawBody = Buffer.concat(chunks).toString("utf8");
      const json = rawBody.length > 0 ? (JSON.parse(rawBody) as Record<string, unknown>) : {};
      const send = (status: number, payload: unknown): void => {
        res.statusCode = status;
        res.setHeader("content-type", "application/json");
        res.end(JSON.stringify(payload));
      };

      if (method === "GET" && url.pathname === "/mcp/capabilities") {
        send(200, {
          server_id: "srv-analysis",
          supports_async_tasks: state.supportsAsync,
          supports_progress: true,
          supports_cancellation: true,
          min_poll_interval_ms: 250,
          max_poll_interval_ms: 5_000,
          suggested_ttl_ms: 60_000,
        });
        return;
      }

      if (method === "POST" && url.pathname === "/mcp/tasks/start") {
        const mode = String(json["mode"] ?? "sync");
        if (mode === "async") {
          const handle = `h-${handleSeq}`;
          handleSeq += 1;
          send(200, {
            accepted: true,
            mode: "async",
            remote_handle: handle,
            poll_interval_ms: 500,
          });
          return;
        }
        send(200, {
          accepted: true,
          mode: "sync",
          sync_result_digest: "sha256:sync-ok",
        });
        return;
      }

      const statusMatch = url.pathname.match(/^\/mcp\/tasks\/([^/]+)\/status$/);
      if (method === "GET" && statusMatch !== null) {
        if (state.failNextPollWith500) {
          state.failNextPollWith500 = false;
          send(503, { message: "transient mcp error" });
          return;
        }
        send(200, state.nextReport);
        return;
      }

      const cancelMatch = url.pathname.match(/^\/mcp\/tasks\/([^/]+)\/cancel$/);
      if (method === "POST" && cancelMatch !== null) {
        state.cancelledHandles.push(decodeURIComponent(cancelMatch[1] ?? ""));
        send(200, { cancelled: true });
        return;
      }

      send(404, { message: `unhandled ${method} ${url.pathname}` });
    });
  });

  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", () => resolve()));
  const addr = server.address() as AddressInfo;
  return {
    baseUrl: `http://127.0.0.1:${addr.port}`,
    get supportsAsync() {
      return state.supportsAsync;
    },
    set supportsAsync(v: boolean) {
      state.supportsAsync = v;
    },
    get failNextPollWith500() {
      return state.failNextPollWith500;
    },
    set failNextPollWith500(v: boolean) {
      state.failNextPollWith500 = v;
    },
    get nextReport() {
      return state.nextReport;
    },
    set nextReport(v: MCPRemoteStatusReport) {
      state.nextReport = v;
    },
    cancelledHandles: state.cancelledHandles,
    close: () =>
      new Promise<void>((resolve, reject) =>
        server.close((err) => (err ? reject(err) : resolve())),
      ),
  };
}

test("neowarp-plugin.json manifest validates and enforces dedicated isolation", () => {
  const manifestUrl = new URL("../neowarp-plugin.json", import.meta.url);
  const raw = JSON.parse(readFileSync(manifestUrl, "utf8")) as PluginManifest;
  assert.deepEqual(validatePluginManifest(raw), []);
  assert.equal(raw.lifecycle.isolation, "dedicated");
});

test("MCP async negotiation keeps neowarpd sole authoritative state owner", async (t) => {
  const stub = await startFakeMCPServer();
  t.after(async () => stub.close());

  const bridge = new MCPTaskBridge();
  bridge.registerTransport(new HttpMCPTransport({ serverId: "srv-analysis", baseUrl: stub.baseUrl }));

  // Non-neowarpd state_owner MUST be rejected.
  await assert.rejects(
    bridge.negotiate({
      task_id: "task-rogue",
      state_owner: "remote-mcp-server",
      server_id: "srv-analysis",
      tool_name: "run_analysis",
      operation_id: "op-rogue",
      fence_token: 1,
      client_capabilities: {
        supports_async_tasks: true,
        supports_progress: true,
        supports_cancellation: true,
      },
      timeout_ms: 30_000,
    }),
    (err: unknown) => err instanceof MCPTaskError && err.code === "ERR_MCP_STATE_OWNER_MISMATCH",
  );

  // Valid async negotiation -> negotiated -> running -> completed.
  const negotiated = await bridge.negotiate({
    task_id: "task-1",
    state_owner: MCP_TASK_OWNER,
    server_id: "srv-analysis",
    tool_name: "run_analysis",
    operation_id: "op-1",
    fence_token: 7,
    client_capabilities: {
      supports_async_tasks: true,
      supports_progress: true,
      supports_cancellation: true,
      min_poll_interval_ms: 200,
      max_poll_interval_ms: 2_000,
    },
    timeout_ms: 60_000,
  });
  assert.equal(negotiated.response.accepted, true);
  assert.equal(negotiated.response.mode, "async");
  assert.equal(negotiated.record.state, "negotiated");
  assert.equal(negotiated.record.state_owner, MCP_TASK_OWNER);

  // Stale fence token MUST be rejected.
  await assert.rejects(
    bridge.poll("task-1", 6),
    (err: unknown) => err instanceof MCPTaskError && err.code === "ERR_STALE_FENCE_TOKEN",
  );

  // Remote server attempting to claim state ownership is rejected.
  stub.nextReport = { state: "running", state_owner: "srv-analysis", progress_percent: 50 };
  await assert.rejects(
    bridge.poll("task-1", 7),
    (err: unknown) => err instanceof MCPTaskError && err.code === "ERR_MCP_STATE_OWNER_MISMATCH",
  );

  // Valid progress poll transitions negotiated -> running.
  stub.nextReport = { state: "running", progress_percent: 60, status_message: "running tests" };
  const running = await bridge.poll("task-1", 7);
  assert.equal(running.state, "running");
  assert.equal(running.progress_percent, 60);
  assert.equal(running.state_owner, MCP_TASK_OWNER);

  // Transient transport failure moves task to outcome_unknown, then reconcile finishes cleanly.
  stub.failNextPollWith500 = true;
  const unknown = await bridge.poll("task-1", 7);
  assert.equal(unknown.state, "outcome_unknown");

  // Reconcile rejects moving outcome_unknown -> running.
  stub.nextReport = { state: "running", progress_percent: 80 };
  await assert.rejects(
    bridge.reconcile("task-1"),
    (err: unknown) => err instanceof MCPTaskError && err.code === "ERR_INVALID_MCP_TRANSITION",
  );

  // Reconcile accepts terminal completion.
  stub.nextReport = { state: "completed", progress_percent: 100, result_digest: "sha256:done" };
  const completed = await bridge.reconcile("task-1");
  assert.equal(completed.state, "completed");
  assert.equal(completed.result_digest, "sha256:done");
  assert.equal(completed.state_owner, MCP_TASK_OWNER);

  // Sync fallback when remote server does not advertise async tasks.
  stub.supportsAsync = false;
  const syncRes = await bridge.negotiate({
    task_id: "task-sync",
    state_owner: MCP_TASK_OWNER,
    server_id: "srv-analysis",
    tool_name: "quick_check",
    operation_id: "op-sync",
    fence_token: 2,
    client_capabilities: {
      supports_async_tasks: true,
      supports_progress: true,
      supports_cancellation: true,
    },
    timeout_ms: 10_000,
  });
  assert.equal(syncRes.response.mode, "sync");
  assert.equal(syncRes.record.state, "completed");
  assert.equal(syncRes.record.result_digest, "sha256:sync-ok");

  // Duplicate task_id negotiation cannot overwrite an existing neowarpd-owned task.
  await assert.rejects(
    bridge.negotiate({
      task_id: "task-1",
      state_owner: MCP_TASK_OWNER,
      server_id: "srv-analysis",
      tool_name: "run_analysis",
      operation_id: "op-dup",
      fence_token: 8,
      client_capabilities: {
        supports_async_tasks: true,
        supports_progress: true,
        supports_cancellation: true,
      },
      timeout_ms: 10_000,
    }),
    (err: unknown) => err instanceof MCPTaskError && err.code === "ERR_INVALID_MCP_TRANSITION",
  );
});

test("plugin deactivate tears down cleanly to 0 active sessions and 0 active procs", async (t) => {
  const stub = await startFakeMCPServer();
  t.after(async () => stub.close());

  const bridge = new MCPTaskBridge();
  const transport = new HttpMCPTransport({ serverId: "srv-analysis", baseUrl: stub.baseUrl });
  bridge.registerTransport(transport);

  let terminatedProcCount = 0;
  bridge.trackProcess({
    id: "mcp-worker-1",
    terminate: () => {
      terminatedProcCount += 1;
    },
  });
  assert.equal(bridge.activeSessionCount(), 1);
  assert.equal(bridge.activeProcessCount(), 1);

  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();
  const responses: Array<Record<string, unknown>> = [];
  pluginToHost.on("data", (buf: Buffer) => {
    for (const line of buf.toString("utf8").split("\n")) {
      if (line.trim().length > 0) {
        responses.push(JSON.parse(line) as Record<string, unknown>);
      }
    }
  });

  const client = new PluginHostClient({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
  });
  attachMCPTasksPlugin(client, { bridge });
  client.start();

  const sendReq = async (id: number, method: string, params?: unknown): Promise<Record<string, unknown>> => {
    const before = responses.length;
    hostToPlugin.write(`${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id, method, params })}\n`);
    for (let i = 0; i < 50 && responses.length === before; i += 1) {
      await new Promise((r) => setTimeout(r, 10));
    }
    return responses[responses.length - 1] ?? {};
  };

  await sendReq(1, RPC_METHODS.PLUGIN_ACTIVATE);
  const badResp = await sendReq(2, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "mcp.task.negotiate",
    args: { state_owner: MCP_TASK_OWNER },
  });
  const badErr = badResp["error"] as { code: number } | undefined;
  assert.equal(badErr?.code, -32602);

  // Null params and null/omitted args must return INVALID_PARAMS (-32602), never INTERNAL_ERROR.
  const nullParamsResp = await sendReq(3, RPC_METHODS.PLUGIN_INVOKE_COMMAND, null);
  assert.equal((nullParamsResp["error"] as { code: number } | undefined)?.code, -32602);
  const nullArgsResp = await sendReq(4, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "mcp.task.poll",
    args: null,
  });
  assert.equal((nullArgsResp["error"] as { code: number } | undefined)?.code, -32602);

  const deactResp = await sendReq(5, RPC_METHODS.PLUGIN_DEACTIVATE);
  const result = deactResp["result"] as {
    state: string;
    activeSessions: number;
    activeProcesses: number;
  };
  assert.equal(result.state, "stopped");
  assert.equal(result.activeSessions, 0);
  assert.equal(result.activeProcesses, 0);
  assert.equal(bridge.activeSessionCount(), 0);
  assert.equal(bridge.activeProcessCount(), 0);
  assert.equal(transport.isClosed(), true);
  assert.equal(terminatedProcCount, 1);

  const healthResp = await sendReq(6, RPC_METHODS.PLUGIN_HEALTH);
  const health = healthResp["result"] as {
    state: string;
    isolation: string;
    activeSessions: number;
    activeProcesses: number;
  };
  assert.equal(health.state, "stopped");
  assert.equal(health.isolation, "dedicated");
  assert.equal(health.activeSessions, 0);
  assert.equal(health.activeProcesses, 0);

  client.close();
});

test("MCPTaskBridge prevents poll/cancel resurrection, post-deactivate mutation, invalid negotiation, and NaN progress", async () => {
  const bridge = new MCPTaskBridge();
  let releasePoll!: () => void;
  const pollStarted = new Promise<void>((r) => {
    bridge.registerTransport({
      serverId: "srv-race",
      capabilities: async () => ({
        server_id: "srv-race",
        supports_async_tasks: true,
        supports_progress: true,
        supports_cancellation: true,
        suggested_ttl_ms: 60_000,
      }),
      startTask: async () => ({
        accepted: true,
        mode: "async",
        remote_handle: "h-race",
        poll_interval_ms: 500,
      }),
      pollTask: async () => {
        r();
        await new Promise<void>((res) => {
          releasePoll = res;
        });
        return { state: "running", progress_percent: 50 };
      },
      cancelTask: async () => undefined,
      close: () => undefined,
    });
  });

  await bridge.negotiate({
    task_id: "t-race",
    state_owner: MCP_TASK_OWNER,
    server_id: "srv-race",
    tool_name: "tool",
    operation_id: "op-race",
    fence_token: 1,
    client_capabilities: {
      supports_async_tasks: true,
      supports_progress: true,
      supports_cancellation: true,
    },
    timeout_ms: 10_000,
  });

  // Start poll, then concurrently cancel while poll is awaiting transport I/O.
  const pollPromise = bridge.poll("t-race", 1);
  await pollStarted;
  const cancelled = await bridge.cancel("t-race", 1, "user aborted");
  assert.equal(cancelled.state, "cancelled");
  releasePoll();
  const afterLatePoll = await pollPromise;
  assert.equal(afterLatePoll.state, "cancelled");
  assert.equal(bridge.getTask("t-race")?.state, "cancelled");

  // Invalid negotiation response (empty remote_handle), huge TTL, and sync->async escalation must fail task cleanly.
  let badMode: "empty-handle" | "huge-ttl" | "sync-escalate" | "nan-progress" = "empty-handle";
  bridge.registerTransport({
    serverId: "srv-bad",
    capabilities: async () => ({
      server_id: "srv-bad",
      supports_async_tasks: badMode !== "sync-escalate",
      supports_progress: true,
      supports_cancellation: true,
      suggested_ttl_ms: badMode === "huge-ttl" ? 1e20 : 60_000,
    }),
    startTask: async () => {
      if (badMode === "empty-handle") {
        return { accepted: true, mode: "async", remote_handle: "", poll_interval_ms: 500 };
      }
      if (badMode === "sync-escalate") {
        return { accepted: true, mode: "async", remote_handle: "h-esc", poll_interval_ms: 500 };
      }
      return { accepted: true, mode: "async", remote_handle: "h-ok", poll_interval_ms: 500 };
    },
    pollTask: async () => ({ state: "running", progress_percent: Number.NaN }),
    cancelTask: async () => undefined,
    close: () => undefined,
  });

  await assert.rejects(
    bridge.negotiate({
      task_id: "t-empty-handle",
      state_owner: MCP_TASK_OWNER,
      server_id: "srv-bad",
      tool_name: "tool",
      operation_id: "op-1",
      fence_token: 1,
      client_capabilities: { supports_async_tasks: true, supports_progress: true, supports_cancellation: true },
      timeout_ms: 5_000,
    }),
    (err: unknown) => err instanceof MCPTaskError && err.code === "ERR_INVALID_MCP_NEGOTIATION",
  );
  assert.equal(bridge.getTask("t-empty-handle")?.state, "failed");

  badMode = "huge-ttl";
  await assert.rejects(
    bridge.negotiate({
      task_id: "t-huge-ttl",
      state_owner: MCP_TASK_OWNER,
      server_id: "srv-bad",
      tool_name: "tool",
      operation_id: "op-2",
      fence_token: 1,
      client_capabilities: { supports_async_tasks: true, supports_progress: true, supports_cancellation: true },
      timeout_ms: 5_000,
    }),
    (err: unknown) => err instanceof MCPTaskError && err.code === "ERR_INVALID_MCP_NEGOTIATION",
  );
  assert.equal(bridge.getTask("t-huge-ttl")?.state, "failed");

  badMode = "sync-escalate";
  await assert.rejects(
    bridge.negotiate({
      task_id: "t-sync-esc",
      state_owner: MCP_TASK_OWNER,
      server_id: "srv-bad",
      tool_name: "tool",
      operation_id: "op-3",
      fence_token: 1,
      client_capabilities: { supports_async_tasks: false, supports_progress: true, supports_cancellation: true },
      timeout_ms: 5_000,
    }),
    (err: unknown) => err instanceof MCPTaskError && err.code === "ERR_INVALID_MCP_NEGOTIATION",
  );
  assert.equal(bridge.getTask("t-sync-esc")?.state, "failed");

  badMode = "nan-progress";
  await bridge.negotiate({
    task_id: "t-nan-prog",
    state_owner: MCP_TASK_OWNER,
    server_id: "srv-bad",
    tool_name: "tool",
    operation_id: "op-4",
    fence_token: 1,
    client_capabilities: { supports_async_tasks: true, supports_progress: true, supports_cancellation: true },
    timeout_ms: 5_000,
  });
  await assert.rejects(
    bridge.poll("t-nan-prog", 1),
    (err: unknown) => err instanceof MCPTaskError && err.code === "ERR_INVALID_MCP_TASK",
  );

  // Deactivate while poll is in-flight must throw ERR_BRIDGE_DEACTIVATED without mutating to outcome_unknown.
  let rejectPoll!: (err: Error) => void;
  bridge.registerTransport({
    serverId: "srv-deact",
    capabilities: async () => ({
      server_id: "srv-deact",
      supports_async_tasks: true,
      supports_progress: true,
      supports_cancellation: true,
    }),
    startTask: async () => ({
      accepted: true,
      mode: "async",
      remote_handle: "h-deact",
      poll_interval_ms: 500,
    }),
    pollTask: async () =>
      new Promise((_, reject) => {
        rejectPoll = reject;
      }),
    cancelTask: async () => undefined,
    close: () => undefined,
  });
  await bridge.negotiate({
    task_id: "t-deact",
    state_owner: MCP_TASK_OWNER,
    server_id: "srv-deact",
    tool_name: "tool",
    operation_id: "op-5",
    fence_token: 1,
    client_capabilities: { supports_async_tasks: true, supports_progress: true, supports_cancellation: true },
    timeout_ms: 5_000,
  });
  const pendingDeactPoll = bridge.poll("t-deact", 1);
  await bridge.deactivate();
  rejectPoll(new Error("aborted"));
  await assert.rejects(
    pendingDeactPoll,
    (err: unknown) => err instanceof MCPTaskError && err.code === "ERR_BRIDGE_DEACTIVATED",
  );
  assert.equal(bridge.getTask("t-deact")?.state, "negotiated");
});

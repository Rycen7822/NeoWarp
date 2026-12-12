import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { PassThrough } from "node:stream";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  ALL_AGENT_CAPABILITY_NAMES,
  JSONRPC_VERSION,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  StreamValidator,
  applyViewPatch,
  validatePluginManifest,
  type StreamChunk,
  type ViewEnvelope,
  type ViewPatch,
} from "./sdk.ts";
import {
  ACP_SESSION_LOAD_METHOD,
  PrimaryAgentPlugin,
  assertResumeAllowed,
  buildFailureEvidence,
  negotiateAgentProtocol,
  protocolTierPriority,
  runVerificationLoop,
  validateAgentDescriptor,
  type AgentTurnInput,
  type VerificationCommand,
} from "./index.ts";

const __dirname = dirname(fileURLToPath(import.meta.url));

test("agent-primary manifest conforms to PluginManifest v1 schema", () => {
  const raw = readFileSync(join(__dirname, "..", "neowarp-plugin.json"), "utf8");
  const manifest = JSON.parse(raw) as unknown;
  assert.deepEqual(validatePluginManifest(manifest), []);
});

test("protocol negotiation enforces official_rpc > acp_v1 > acp_preview > pty", () => {
  assert.ok(protocolTierPriority("official_rpc") < protocolTierPriority("acp_v1"));
  assert.ok(protocolTierPriority("acp_v1") < protocolTierPriority("acp_preview"));
  assert.ok(protocolTierPriority("acp_preview") < protocolTierPriority("pty"));

  const official = negotiateAgentProtocol({
    provider: "acme-agent",
    probes: [
      { tier: "pty", available: true },
      { tier: "acp_preview", available: true },
      { tier: "acp_v1", available: true, declaredMethods: [ACP_SESSION_LOAD_METHOD] },
      {
        tier: "official_rpc",
        available: true,
        protocolVersion: "2.1",
        capabilities: {
          new_session: true,
          resume: true,
          cancel: true,
          structured_events: true,
          tool_changes: true,
          approval: true,
          usage: true,
          checkpoint: false,
        },
      },
    ],
  });
  assert.equal(official.selectedTier, "official_rpc");
  assert.equal(official.descriptor.protocol_tier, "official_rpc");
  assert.equal(official.descriptor.capabilities.checkpoint, false);
  assert.deepEqual(official.disabledCapabilities, ["checkpoint"]);
  assert.deepEqual(validateAgentDescriptor(official.descriptor), []);

  // When official_rpc is unavailable, acp_v1 beats acp_preview.
  const acpV1 = negotiateAgentProtocol({
    provider: "acme-agent",
    probes: [
      { tier: "official_rpc", available: false },
      { tier: "acp_preview", available: true, acpLoadSessionDeclared: true },
      { tier: "acp_v1", available: true, protocolVersion: "1.0" },
    ],
  });
  assert.equal(acpV1.selectedTier, "acp_v1");
  // session/load was NOT declared on acp_v1, so resume MUST be disabled.
  assert.equal(acpV1.descriptor.supports_session_load, undefined);
  assert.equal(acpV1.descriptor.capabilities.resume, false);
  assert.throws(
    () => assertResumeAllowed(acpV1.descriptor),
    (err: unknown) =>
      typeof err === "object" &&
      err !== null &&
      "code" in err &&
      (err as { code: number }).code === RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
  );

  // When only acp_preview is available and declares session/load, resume is enabled.
  const acpPreview = negotiateAgentProtocol({
    provider: "acme-agent",
    probes: [
      { tier: "official_rpc", available: false },
      { tier: "acp_v1", available: false },
      {
        tier: "acp_preview",
        available: true,
        protocolVersion: "0.9-preview",
        declaredMethods: ["session/new", ACP_SESSION_LOAD_METHOD],
      },
    ],
  });
  assert.equal(acpPreview.selectedTier, "acp_preview");
  assert.equal(acpPreview.descriptor.supports_session_load, true);
  assert.equal(acpPreview.descriptor.capabilities.resume, true);
  assert.doesNotThrow(() => assertResumeAllowed(acpPreview.descriptor));
});

test("PTY fallback explicitly disables all structured capabilities (never screen-scrapes)", () => {
  const res = negotiateAgentProtocol({
    provider: "legacy-cli",
    probes: [
      { tier: "official_rpc", available: false },
      { tier: "acp_v1", available: false },
      { tier: "acp_preview", available: false },
      {
        tier: "pty",
        available: true,
        // Even if caller mistakenly passes true, PTY resolver must strip structured claims.
        capabilities: {
          new_session: true,
          cancel: true,
          structured_events: true,
          tool_changes: true,
          approval: true,
          usage: true,
          checkpoint: true,
          resume: true,
        },
      },
    ],
  });
  assert.equal(res.selectedTier, "pty");
  assert.equal(res.descriptor.capabilities.new_session, true);
  assert.equal(res.descriptor.capabilities.cancel, true);
  assert.equal(res.descriptor.capabilities.structured_events, false);
  assert.equal(res.descriptor.capabilities.tool_changes, false);
  assert.equal(res.descriptor.capabilities.approval, false);
  assert.equal(res.descriptor.capabilities.usage, false);
  assert.equal(res.descriptor.capabilities.checkpoint, false);
  assert.equal(res.descriptor.capabilities.resume, false);
  assert.equal(res.descriptor.supports_session_load, undefined);
  assert.equal(ALL_AGENT_CAPABILITY_NAMES.length, 8);
  assert.deepEqual(validateAgentDescriptor(res.descriptor), []);
});

test("verification loop retries on non-zero exit with bounded failure evidence and passes on exit 0", async () => {
  const seenInputs: AgentTurnInput[] = [];
  const hugeStderr = `${"noise line\n".repeat(400)}FINAL_ASSERTION_ERROR: expected 42 got 41\n`;

  const commands: readonly VerificationCommand[] = [
    { name: "build", argv: ["go", "build", "./..."] },
    { name: "test", argv: ["go", "test", "./..."] },
  ];

  let attempt = 0;
  const result = await runVerificationLoop({
    sessionId: "sess-loop-1",
    goal: "Fix arithmetic bug",
    workspaceRoot: "/repo",
    commands,
    maxIterations: 4,
    maxEvidenceBytes: 1024,
    maxExcerptBytes: 512,
    executeTurn: async (input) => {
      seenInputs.push(input);
      attempt += 1;
      return {
        summary: attempt === 1 ? "Applied initial patch" : "Fixed off-by-one based on test error",
        changedFiles: ["math.go"],
      };
    },
    runCommand: async (cmd) => {
      if (attempt === 1 && cmd.name === "test") {
        return { exitCode: 1, stdout: "FAIL pkg", stderr: hugeStderr, durationMs: 25 };
      }
      return { exitCode: 0, stdout: "ok", stderr: "", durationMs: 12 };
    },
  });

  assert.equal(result.status, "succeeded");
  assert.equal(result.iterations.length, 2);
  assert.equal(result.iterations[0]?.allPassed, false);
  assert.equal(result.iterations[1]?.allPassed, true);

  // Iteration 2 must receive bounded failure evidence preserving tail error.
  const prev = seenInputs[1]?.previousFailure;
  assert.ok(prev !== undefined);
  assert.equal(prev.iteration, 1);
  assert.equal(prev.truncated, true);
  assert.ok(prev.totalBytes <= 1024);
  assert.equal(prev.failedChecks.length, 1);
  assert.equal(prev.failedChecks[0]?.exitCode, 1);
  assert.match(prev.failedChecks[0]?.stderrExcerpt ?? "", /FINAL_ASSERTION_ERROR/);
});

test("buildFailureEvidence handles timeout and enforces byte cap", () => {
  const ev = buildFailureEvidence(
    2,
    [
      {
        name: "e2e",
        argv: ["pnpm", "test"],
        exitCode: 124,
        passed: false,
        timedOut: true,
        durationMs: 5000,
        stderrExcerpt: "x".repeat(4000),
        stdoutExcerpt: "y".repeat(4000),
        truncated: false,
      },
    ],
    512,
  );
  assert.equal(ev.truncated, true);
  assert.ok(ev.totalBytes <= 512);
  assert.match(ev.summary, /timeout/);
});

test("PrimaryAgentPlugin publishes declarative Markdown stream and Table views over JSON-RPC", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();

  const client = new PluginHostClient({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
  });

  let turnCount = 0;
  const plugin = new PrimaryAgentPlugin({
    client,
    provider: "structured-coder",
    probes: [
      {
        tier: "acp_v1",
        available: true,
        protocolVersion: "1.0",
        declaredMethods: ["session/new", ACP_SESSION_LOAD_METHOD],
        capabilities: {
          new_session: true,
          cancel: true,
          structured_events: true,
          tool_changes: true,
          approval: false,
          usage: true,
          checkpoint: false,
        },
      },
    ],
    executeTurn: async (input) => {
      turnCount += 1;
      return {
        summary: `turn ${input.iteration}`,
        changedFiles: ["src/app.ts"],
      };
    },
    runCommand: async () => ({
      exitCode: turnCount === 1 ? 1 : 0,
      stdout: turnCount === 1 ? "" : "PASS",
      stderr: turnCount === 1 ? "compile error on line 7" : "",
      durationMs: 15,
    }),
  });
  client.start();

  const responses = new Map<number, { result?: unknown; error?: { code: number; message: string } }>();
  const openedViews: ViewEnvelope[] = [];
  const patchedViews: ViewPatch[] = [];
  const streamChunks: StreamChunk[] = [];
  const agentEvents: unknown[] = [];

  let buf = "";
  pluginToHost.on("data", (chunk: Buffer) => {
    buf += chunk.toString("utf8");
    const lines = buf.split("\n");
    buf = lines.pop() ?? "";
    for (const line of lines) {
      if (line.trim().length === 0) {
        continue;
      }
      const msg = JSON.parse(line) as {
        id?: number;
        method?: string;
        params?: unknown;
        result?: unknown;
        error?: { code: number; message: string };
      };
      if (msg.method !== undefined) {
        if (msg.method === RPC_METHODS.VIEW_OPEN) {
          openedViews.push(msg.params as ViewEnvelope);
          if (msg.id !== undefined) {
            hostToPlugin.write(`${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: msg.id, result: { ok: true } })}\n`);
          }
        } else if (msg.method === RPC_METHODS.VIEW_PATCH) {
          patchedViews.push(msg.params as ViewPatch);
          if (msg.id !== undefined) {
            hostToPlugin.write(`${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: msg.id, result: { ok: true } })}\n`);
          }
        } else if (msg.method === RPC_METHODS.VIEW_STREAM_CHUNK) {
          streamChunks.push(msg.params as StreamChunk);
        } else if (msg.method === RPC_METHODS.AGENT_EVENT) {
          agentEvents.push(msg.params);
        }
      } else if (msg.id !== undefined) {
        responses.set(msg.id, {
          ...(msg.result !== undefined ? { result: msg.result } : {}),
          ...(msg.error !== undefined ? { error: msg.error } : {}),
        });
      }
    }
  });

  const sendRpc = async (id: number, method: string, params?: unknown) => {
    const req =
      params === undefined
        ? { jsonrpc: JSONRPC_VERSION, id, method }
        : { jsonrpc: JSONRPC_VERSION, id, method, params };
    hostToPlugin.write(`${JSON.stringify(req)}\n`);
    for (let i = 0; i < 100; i += 1) {
      if (responses.has(id)) {
        return responses.get(id)!;
      }
      await new Promise((r) => setTimeout(r, 5));
    }
    throw new Error(`timeout waiting for rpc id=${id} method=${method}`);
  };

  const initResp = await sendRpc(1, RPC_METHODS.PLUGIN_INITIALIZE, { apiVersion: "1" });
  assert.equal(initResp.error, undefined);
  assert.equal(plugin.pluginState, "starting");

  const actResp = await sendRpc(2, RPC_METHODS.PLUGIN_ACTIVATE);
  assert.equal(actResp.error, undefined);
  assert.equal(plugin.pluginState, "active");

  const capsResp = await sendRpc(3, RPC_METHODS.AGENT_CAPABILITIES);
  const capsResult = capsResp.result as {
    descriptor: { protocol_tier: string; supports_session_load: boolean };
    disabled_capabilities: string[];
  };
  assert.equal(capsResult.descriptor.protocol_tier, "acp_v1");
  assert.equal(capsResult.descriptor.supports_session_load, true);
  assert.deepEqual(capsResult.disabled_capabilities, ["approval", "checkpoint"]);

  const sessResp = await sendRpc(4, RPC_METHODS.AGENT_SESSION_NEW, {
    sessionId: "s-1",
    goal: "Fix TypeScript error",
    workspaceRoot: "/ws",
    commands: [{ name: "typecheck", argv: ["pnpm", "typecheck"] }],
  });
  assert.equal(sessResp.error, undefined);
  const sessResult = sessResp.result as { sessionId: string; result: { status: string; iterations: unknown[] } };
  assert.equal(sessResult.sessionId, "s-1");
  assert.equal(sessResult.result.status, "succeeded");
  assert.equal(sessResult.result.iterations.length, 2);

  // Validate opened Markdown + Table declarative views.
  const mdView = openedViews.find((v) => v.kind === "Markdown");
  const tableView = openedViews.find((v) => v.kind === "Table") as ViewEnvelope<"Table"> | undefined;
  assert.ok(mdView !== undefined);
  assert.ok(tableView !== undefined);
  assert.equal(tableView.revision, 1);

  // Validate optimistic revision progression on all Table patches.
  assert.ok(patchedViews.length >= 2);
  let currentTable = tableView;
  for (const patch of patchedViews) {
    currentTable = applyViewPatch(currentTable, patch as ViewPatch<"Table">);
  }
  assert.equal(currentTable.revision, 1 + patchedViews.length);

  // Validate append-only Markdown stream chunks with StreamValidator.
  assert.ok(streamChunks.length > 0);
  const streamId = streamChunks[0]!.streamId;
  const validator = new StreamValidator(streamId, "markdown");
  for (const ch of streamChunks) {
    validator.accept(ch);
  }
  assert.equal(validator.isClosed, true);
  assert.ok(agentEvents.length >= 3);

  // Resume succeeds because acp_v1 declared session/load.
  const resumeResp = await sendRpc(5, RPC_METHODS.AGENT_SESSION_RESUME, {
    sessionId: "s-1",
    commands: [{ name: "typecheck", argv: ["pnpm", "typecheck"] }],
  });
  assert.equal(resumeResp.error, undefined);

  // Re-negotiate to PTY -> resume must be rejected with UNSUPPORTED_CAPABILITY.
  plugin.renegotiate("pty-only", [{ tier: "pty", available: true }]);
  const deniedResume = await sendRpc(6, RPC_METHODS.AGENT_SESSION_RESUME, { sessionId: "s-1" });
  assert.equal(deniedResume.error?.code, RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY);

  client.close();
});

test("PrimaryAgentPlugin tracks resumed activeRefs/cancel, guards draining/stopped, and cleans up on throw", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();

  const client = new PluginHostClient({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
  });

  let mode: "pass" | "hang_on_resume" | "throw_turn" = "pass";
  let resumeEntered!: () => void;
  const resumeEnteredPromise = new Promise<void>((r) => {
    resumeEntered = r;
  });

  new PrimaryAgentPlugin({
    client,
    provider: "lifecycle-coder",
    probes: [
      {
        tier: "acp_v1",
        available: true,
        protocolVersion: "1.0",
        declaredMethods: ["session/new", ACP_SESSION_LOAD_METHOD],
        capabilities: {
          new_session: true,
          cancel: true,
          structured_events: true,
        },
      },
    ],
    executeTurn: async (input, signal) => {
      if (mode === "throw_turn") {
        throw new Error("synthetic turn explosion");
      }
      if (mode === "hang_on_resume") {
        resumeEntered();
        await new Promise<void>((resolve) => {
          if (signal.aborted) {
            resolve();
            return;
          }
          signal.addEventListener("abort", () => resolve(), { once: true });
        });
      }
      return { summary: `step ${input.iteration}`, changedFiles: [] };
    },
    runCommand: async () => ({ exitCode: 0, stdout: "ok", stderr: "", durationMs: 2 }),
  });
  client.start();

  const responses = new Map<number, { result?: unknown; error?: { code: number; message: string } }>();
  const streamChunks: StreamChunk[] = [];
  let buf = "";
  pluginToHost.on("data", (chunk: Buffer) => {
    buf += chunk.toString("utf8");
    const lines = buf.split("\n");
    buf = lines.pop() ?? "";
    for (const line of lines) {
      if (line.trim().length === 0) {
        continue;
      }
      const msg = JSON.parse(line) as {
        id?: number;
        method?: string;
        params?: unknown;
        result?: unknown;
        error?: { code: number; message: string };
      };
      if (msg.method === RPC_METHODS.VIEW_OPEN || msg.method === RPC_METHODS.VIEW_PATCH) {
        if (msg.id !== undefined) {
          hostToPlugin.write(`${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: msg.id, result: { ok: true } })}\n`);
        }
      } else if (msg.method === RPC_METHODS.VIEW_STREAM_CHUNK) {
        streamChunks.push(msg.params as StreamChunk);
      } else if (msg.id !== undefined) {
        responses.set(msg.id, {
          ...(msg.result !== undefined ? { result: msg.result } : {}),
          ...(msg.error !== undefined ? { error: msg.error } : {}),
        });
      }
    }
  });

  const sendRpcAsync = (id: number, method: string, params?: unknown) => {
    const req =
      params === undefined
        ? { jsonrpc: JSONRPC_VERSION, id, method }
        : { jsonrpc: JSONRPC_VERSION, id, method, params };
    hostToPlugin.write(`${JSON.stringify(req)}\n`);
    return (async () => {
      for (let i = 0; i < 200; i += 1) {
        if (responses.has(id)) {
          return responses.get(id)!;
        }
        await new Promise((r) => setTimeout(r, 5));
      }
      throw new Error(`timeout waiting for rpc id=${id} method=${method}`);
    })();
  };

  await sendRpcAsync(1, RPC_METHODS.PLUGIN_INITIALIZE, { apiVersion: "1" });
  await sendRpcAsync(2, RPC_METHODS.PLUGIN_ACTIVATE);

  // 1. Create a session normally.
  const first = await sendRpcAsync(3, RPC_METHODS.AGENT_SESSION_NEW, {
    sessionId: "s-life",
    goal: "initial",
    workspaceRoot: "/ws",
  });
  assert.equal(first.error, undefined);

  // 2. Resume in hanging mode: health must report activeRefs=1 and cancel must abort it.
  mode = "hang_on_resume";
  const resumePromise = sendRpcAsync(4, RPC_METHODS.AGENT_SESSION_RESUME, {
    sessionId: "s-life",
    goal: "resumed",
  });
  await resumeEnteredPromise;

  const healthDuring = await sendRpcAsync(5, RPC_METHODS.PLUGIN_HEALTH);
  assert.deepEqual(healthDuring.result, { state: "active", activeRefs: 1 });

  const cancelResp = await sendRpcAsync(6, RPC_METHODS.AGENT_SESSION_CANCEL, {
    sessionId: "s-life",
  });
  assert.deepEqual(cancelResp.result, { sessionId: "s-life", cancelled: true });

  const resumeDone = await resumePromise;
  assert.equal(resumeDone.error, undefined);
  const resumedResult = resumeDone.result as { result: { status: string } };
  assert.equal(resumedResult.result.status, "cancelled");

  // 3. Throwing executeTurn during session.new must reset state (activeRefs=0) and emit EOF.
  mode = "throw_turn";
  const beforeChunks = streamChunks.length;
  const throwResp = await sendRpcAsync(7, RPC_METHODS.AGENT_SESSION_NEW, {
    sessionId: "s-throw",
    goal: "will throw",
    workspaceRoot: "/ws",
  });
  assert.equal(throwResp.error?.code, RPC_ERROR_CODES.INTERNAL_ERROR);
  const healthAfterThrow = await sendRpcAsync(8, RPC_METHODS.PLUGIN_HEALTH);
  assert.deepEqual(healthAfterThrow.result, { state: "active", activeRefs: 0 });
  const throwChunks = streamChunks.slice(beforeChunks);
  assert.ok(throwChunks.some((c) => c.eof === true));

  // 4. After deactivate, new and resume sessions MUST be rejected with PLUGIN_DRAINING.
  await sendRpcAsync(9, RPC_METHODS.PLUGIN_DEACTIVATE);
  const drainedNew = await sendRpcAsync(10, RPC_METHODS.AGENT_SESSION_NEW, {
    sessionId: "s-after-stop",
    goal: "blocked",
    workspaceRoot: "/ws",
  });
  assert.equal(drainedNew.error?.code, RPC_ERROR_CODES.PLUGIN_DRAINING);
  const drainedResume = await sendRpcAsync(11, RPC_METHODS.AGENT_SESSION_RESUME, {
    sessionId: "s-life",
  });
  assert.equal(drainedResume.error?.code, RPC_ERROR_CODES.PLUGIN_DRAINING);

  client.close();
});

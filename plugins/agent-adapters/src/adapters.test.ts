import assert from "node:assert/strict";
import { PassThrough } from "node:stream";
import test from "node:test";
import {
  JSONRPC_VERSION,
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
} from "../../../packages/plugin-sdk/src/index.ts";
import { AgentAdapterRegistry, CodexAdapter, HermesAdapter } from "./adapters.ts";
import {
  buildReplacementToolChange,
  MAX_TOOL_DIFF_BYTES,
  parseCodexApplyPatch,
} from "./events.ts";
import { SessionIdentityError } from "./identity.ts";
import { AgentAdaptersPlugin } from "./server.ts";
import type { AgentEvent } from "./types.ts";

test("tool-change events are emitted separately from Git worktree truth and bounded to 64 KiB", () => {
  const events: AgentEvent[] = [];
  const codex = new CodexAdapter({ onEvent: (ev) => events.push(ev), idGenerator: () => "cx-1" });

  const session = codex.startSession({
    provider: "codex",
    workspaceDir: "/repo/app",
    homeDir: "/home/dev",
    windowsLocal: false,
  });

  const patch = [
    "*** Begin Patch",
    "*** Update File: src/main.ts",
    "@@ -1,2 +1,2 @@",
    "-const mode = 'old';",
    "+const mode = 'new';",
    "*** End Patch",
  ].join("\n");
  const parsed = parseCodexApplyPatch(patch, "call-42");
  assert.equal(parsed.length, 1);

  const toolEvent = codex.recordToolChange(session.identity.sessionId!, parsed[0]!);
  assert.equal(toolEvent.kind, "tool_change");
  assert.equal(toolEvent.payload["source"], "agent_tool_observation");
  assert.equal(toolEvent.payload["gitWorktreeTruth"], false);

  const observations = codex.getToolObservations("cx-1");
  assert.equal(observations.length, 1);
  assert.equal(observations[0]?.path, "src/main.ts");
  assert.equal(observations[0]?.additions, 1);
  assert.equal(observations[0]?.deletions, 1);

  // Oversized tool diff truncates cleanly at newline boundary within 64 KiB.
  const hugeLine = `${"a".repeat(120)}\n`;
  const hugeChange = buildReplacementToolChange({
    path: "src/generated.ts",
    oldText: "old",
    newText: hugeLine.repeat(700),
    toolName: "Edit",
  });
  assert.ok(hugeChange !== undefined);
  assert.equal(hugeChange.truncated, true);
  assert.ok(Buffer.byteLength(hugeChange.diff, "utf8") <= MAX_TOOL_DIFF_BYTES);
  assert.equal(hugeChange.diff.endsWith("\n"), true);
});

test("PTY and adapters with tool_changes=false reject tool-change emission (no screen scraping)", () => {
  const codex = new CodexAdapter({
    defaultProbe: { ptyAvailable: true },
    idGenerator: () => "cx-pty",
  });
  const session = codex.startSession({
    provider: "codex",
    workspaceDir: "/repo/app",
    homeDir: "/home/dev",
    windowsLocal: false,
  });
  assert.equal(session.protocolTier, "pty");
  assert.equal(session.capabilities.tool_changes, false);

  const change = buildReplacementToolChange({
    path: "a.ts",
    oldText: "1",
    newText: "2",
    toolName: "edit",
  })!;
  assert.throws(
    () => codex.recordToolChange("cx-pty", change),
    (err: unknown) =>
      err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
  );
});

test("ACP without declared session/load blocks ACP resume while preserving explicit resumeOverride", () => {
  const hermes = new HermesAdapter({
    defaultProbe: {
      acpPreview: { available: true, protocolVersion: "acp/0.9-preview", sessionLoad: false },
    },
  });

  // ACP preview without sessionLoad cannot resume via session/load.
  assert.throws(
    () =>
      hermes.resumeSession({
        provider: "hermes",
        workspaceDir: "/home/dev/repo",
        homeDir: "/home/dev",
        sessionId: "h-exact-1",
      }),
    (err: unknown) =>
      err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
  );

  // Explicit resumeOverride still works cleanly and preserves exact CLI override.
  const resumed = hermes.resumeSession({
    provider: "hermes",
    wslDistro: "Ubuntu",
    workspaceDir: "/home/dev/repo",
    homeDir: "/home/dev",
    sessionId: "h-exact-1",
    resumeOverride: "hermes --resume h-exact-1 --model fast",
  });
  assert.equal(resumed.launchMode, "resume_override");
  assert.deepEqual(resumed.launchCommand, ["hermes --resume h-exact-1 --model fast"]);
  assert.equal(resumed.identity.wslDistro, "Ubuntu");

  // Missing identity without override is always a hard error.
  assert.throws(
    () =>
      hermes.resumeSession({
        provider: "hermes",
        workspaceDir: "/home/dev/repo",
        homeDir: "/home/dev",
      }),
    (err: unknown) => err instanceof SessionIdentityError && err.reason === "missing_identity",
  );
});

test("AgentAdaptersPlugin handles JSON-RPC lifecycle, capabilities, new/resume/cancel, and events", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();
  const frames: Array<Record<string, unknown>> = [];

  pluginToHost.on("data", (buf: Buffer) => {
    for (const line of buf.toString("utf8").split("\n")) {
      if (line.trim().length > 0) {
        frames.push(JSON.parse(line) as Record<string, unknown>);
      }
    }
  });

  const client = new PluginHostClient({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
  });
  const plugin = new AgentAdaptersPlugin({ client });
  plugin.start();

  const send = (id: number, method: string, params?: unknown): void => {
    hostToPlugin.write(`${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id, method, params })}\n`);
  };

  send(1, RPC_METHODS.PLUGIN_INITIALIZE);
  send(2, RPC_METHODS.PLUGIN_ACTIVATE);
  send(3, RPC_METHODS.AGENT_CAPABILITIES);
  send(4, RPC_METHODS.AGENT_SESSION_NEW, {
    provider: "claude",
    workspaceDir: "/work/project",
    homeDir: "/home/dev",
    env: { MY_FLAG: "on" },
    windowsLocal: false,
  });
  send(5, RPC_METHODS.AGENT_SESSION_RESUME, {
    provider: "pi",
    workspaceDir: "/work/project",
    homeDir: "/home/dev",
    windowsLocal: false,
  });

  await new Promise((r) => setTimeout(r, 60));

  const byId = new Map(frames.filter((f) => f["id"] !== undefined).map((f) => [f["id"], f]));
  const capsResult = byId.get(3)?.["result"] as { adapters: Array<{ descriptor: { provider: string } }> };
  assert.deepEqual(
    capsResult.adapters.map((a) => a.descriptor.provider),
    ["codex", "claude", "pi", "hermes"],
  );

  const created = byId.get(4)?.["result"] as {
    provider: string;
    identity: { sessionId: string; cliConfigRoot: string; env: Record<string, string> };
  };
  assert.equal(created.provider, "claude");
  assert.equal(created.identity.cliConfigRoot, "/home/dev/.claude");
  assert.equal(created.identity.env["MY_FLAG"], "on");
  assert.equal(created.identity.env["CLAUDE_CONFIG_DIR"], "/home/dev/.claude");

  // Resume with missing identity must fail with NOT_FOUND error (never latest fallback).
  const resumeErr = byId.get(5)?.["error"] as { code: number; message: string };
  assert.equal(resumeErr.code, RPC_ERROR_CODES.NOT_FOUND);

  // Cancel the created session and deactivate plugin.
  send(6, RPC_METHODS.AGENT_SESSION_CANCEL, {
    provider: "claude",
    sessionId: created.identity.sessionId,
  });
  send(7, RPC_METHODS.PLUGIN_DEACTIVATE);

  await new Promise((r) => setTimeout(r, 60));

  const byId2 = new Map(frames.filter((f) => f["id"] !== undefined).map((f) => [f["id"], f]));
  const cancelled = byId2.get(6)?.["result"] as { status: string };
  assert.equal(cancelled.status, "cancelled");

  const deactivated = byId2.get(7)?.["result"] as { state: string; activeRefs: number };
  assert.equal(deactivated.state, "stopped");
  assert.equal(deactivated.activeRefs, 0);

  const notifications = frames.filter((f) => f["id"] === undefined && f["method"] === RPC_METHODS.AGENT_EVENT);
  assert.ok(notifications.length >= 2);
  const kinds = notifications.map((n) => (n["params"] as { kind: string }).kind);
  assert.ok(kinds.includes("session_started"));
  assert.ok(kinds.includes("session_cancelled"));

  plugin.stop();
});

test("AgentAdapterRegistry routes all 4 providers and cancels active sessions cleanly", () => {
  const registry = new AgentAdapterRegistry();
  const c1 = registry.get("codex").startSession({
    provider: "codex",
    workspaceDir: "/repo",
    homeDir: "/home/dev",
    windowsLocal: false,
  });
  const c2 = registry.get("pi").startSession({
    provider: "pi",
    workspaceDir: "/repo",
    homeDir: "/home/dev",
    windowsLocal: false,
  });
  assert.equal(registry.activeSessionCount, 2);
  assert.equal(c1.provider, "codex");
  assert.equal(c2.provider, "pi");

  registry.cancelAll("done");
  assert.equal(registry.activeSessionCount, 0);
});

test("AgentAdaptersPlugin rejects new/resume when stopped and falls through prefix guesses on cancel", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();
  const frames: Array<Record<string, unknown>> = [];

  pluginToHost.on("data", (buf: Buffer) => {
    for (const line of buf.toString("utf8").split("\n")) {
      if (line.trim().length > 0) {
        frames.push(JSON.parse(line) as Record<string, unknown>);
      }
    }
  });

  const client = new PluginHostClient({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
  });
  const plugin = new AgentAdaptersPlugin({ client });
  plugin.start();

  const send = (id: number, method: string, params?: unknown): void => {
    hostToPlugin.write(`${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id, method, params })}\n`);
  };

  send(1, RPC_METHODS.PLUGIN_ACTIVATE);
  // Resume a Claude session whose ID starts with "codex-" so prefix guess hits codex first.
  send(2, RPC_METHODS.AGENT_SESSION_RESUME, {
    provider: "claude",
    workspaceDir: "/work/project",
    homeDir: "/home/dev",
    sessionId: "codex-prefixed-claude-session",
    windowsLocal: false,
  });
  await new Promise((r) => setTimeout(r, 40));

  // Cancel without provider -> must fall through from codex NOT_FOUND to claude and succeed.
  send(3, RPC_METHODS.AGENT_SESSION_CANCEL, {
    sessionId: "codex-prefixed-claude-session",
  });
  send(4, RPC_METHODS.PLUGIN_DEACTIVATE);
  await new Promise((r) => setTimeout(r, 40));

  // After deactivate (stopped), new and resume MUST reject with PLUGIN_DRAINING.
  send(5, RPC_METHODS.AGENT_SESSION_NEW, {
    provider: "codex",
    workspaceDir: "/work/project",
    homeDir: "/home/dev",
    windowsLocal: false,
  });
  send(6, RPC_METHODS.AGENT_SESSION_RESUME, {
    provider: "codex",
    workspaceDir: "/work/project",
    homeDir: "/home/dev",
    sessionId: "cx-1",
    windowsLocal: false,
  });
  await new Promise((r) => setTimeout(r, 40));

  const byId = new Map(frames.filter((f) => f["id"] !== undefined).map((f) => [f["id"], f]));
  const cancelRes = byId.get(3)?.["result"] as { provider: string; status: string };
  assert.equal(cancelRes.provider, "claude");
  assert.equal(cancelRes.status, "cancelled");

  const newErr = byId.get(5)?.["error"] as { code: number };
  assert.equal(newErr.code, RPC_ERROR_CODES.PLUGIN_DRAINING);
  const resumeErr = byId.get(6)?.["error"] as { code: number };
  assert.equal(resumeErr.code, RPC_ERROR_CODES.PLUGIN_DRAINING);

  plugin.stop();
});

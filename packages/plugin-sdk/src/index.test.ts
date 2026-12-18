import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  ALL_AGENT_PROTOCOL_TIERS,
  ALL_PLUGIN_CAPABILITIES,
  ALL_PLUGIN_STATES,
  canTransitionPluginState,
  getDisabledAgentCapabilities,
  isValidPluginManifest,
  PLUGIN_API_VERSION,
  requiredCapabilityForMethod,
  RPC_METHODS,
  validatePluginManifest,
  type AgentCapabilities,
} from "./index.ts";

test("isValidPluginManifest validates v1 plugin manifest contract", () => {
  const valid = {
    id: "neowarp.research",
    version: "1.0.0",
    apiVersion: PLUGIN_API_VERSION,
    runtime: "node",
    entry: "dist/main.js",
    activation: ["command:research.plan", "view:experiments", "task:experiment"],
    capabilities: ["workspace.read", "runner.execute", "artifacts.write"],
    lifecycle: { group: "research", idleTimeoutMs: 30000 },
    limits: { concurrentRequests: 4, queueBytes: 4194304 },
  };
  assert.equal(isValidPluginManifest(valid), true);
  assert.deepEqual(validatePluginManifest(valid), []);
  assert.equal(isValidPluginManifest({ ...valid, apiVersion: "2" }), false);
  assert.equal(isValidPluginManifest({ ...valid, runtime: "deno" }), false);
  assert.equal(isValidPluginManifest({ ...valid, entry: "../escape.js" }), false);
  assert.equal(isValidPluginManifest({ ...valid, capabilities: ["shell.root"] }), false);
  assert.equal(
    isValidPluginManifest({ ...valid, capabilities: ["workspace.read", "workspace.read"] }),
    false,
  );
  assert.equal(
    isValidPluginManifest({ ...valid, limits: { concurrentRequests: 0, queueBytes: 1024 } }),
    false,
  );
  assert.equal(
    isValidPluginManifest({ ...valid, lifecycle: { group: "research", idleTimeoutMs: 1.1 } }),
    false,
  );
  assert.equal(
    isValidPluginManifest({ ...valid, lifecycle: { group: "research", idleTimeoutMs: 0 } }),
    false,
  );
  assert.equal(
    isValidPluginManifest({ ...valid, lifecycle: { group: "research", idleTimeoutMs: Number.NaN } }),
    false,
  );
});

test("capabilities, plugin lifecycle transitions, and agent capability matrix match rpcv1", () => {
  assert.equal(ALL_PLUGIN_CAPABILITIES.length, 10);
  assert.equal(ALL_PLUGIN_STATES.length, 6);
  assert.deepEqual(ALL_AGENT_PROTOCOL_TIERS, ["official_rpc", "acp_v1", "acp_preview", "pty"]);

  assert.equal(canTransitionPluginState("installed", "starting"), true);
  assert.equal(canTransitionPluginState("installed", "active"), false);
  assert.equal(canTransitionPluginState("active", "draining"), true);
  assert.equal(canTransitionPluginState("draining", "stopped"), true);
  assert.equal(canTransitionPluginState("stopped", "starting"), true);

  assert.equal(requiredCapabilityForMethod(RPC_METHODS.HOST_RUNNER_EXECUTE), "runner.execute");
  assert.equal(requiredCapabilityForMethod(RPC_METHODS.HOST_BROWSER_VERIFY), "browser.verify");
  assert.equal(requiredCapabilityForMethod(RPC_METHODS.HOST_BOTS_LIST), "bots.read");
  assert.equal(requiredCapabilityForMethod(RPC_METHODS.HOST_BOTS_SUBSCRIBE), "bots.read");
  assert.equal(requiredCapabilityForMethod(RPC_METHODS.HOST_BOTS_DELIVER_MESSAGE), "bots.deliver");
  assert.equal(requiredCapabilityForMethod(RPC_METHODS.HOST_BOTS_ITEM_UPDATE), "bots.deliver");
  assert.equal(requiredCapabilityForMethod(RPC_METHODS.PING), undefined);

  const caps: AgentCapabilities = {
    new_session: true,
    resume: true,
    cancel: true,
    structured_events: false,
    tool_changes: false,
    approval: false,
    usage: false,
    checkpoint: false,
  };
  assert.deepEqual(getDisabledAgentCapabilities(caps), [
    "structured_events",
    "tool_changes",
    "approval",
    "usage",
    "checkpoint",
  ]);
});

test("RPC_METHODS stays in exact parity with protocol/rpcv1/methods.go", () => {
  const goSrc = readFileSync(new URL("../../../protocol/rpcv1/methods.go", import.meta.url), "utf8");
  const goMethods = [...goSrc.matchAll(/^\s*Method[A-Za-z0-9_]+\s*=\s*"([^"]+)"/gm)]
    .map((m) => m[1]!)
    .sort();
  const tsMethods = Object.values(RPC_METHODS).sort();

  assert.equal(new Set(tsMethods).size, tsMethods.length);
  assert.equal(new Set(goMethods).size, goMethods.length);
  assert.deepEqual(tsMethods, goMethods);
});

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  ALL_AGENT_CAPABILITY_NAMES,
  isValidPluginManifest,
  JsonRpcError,
  RPC_ERROR_CODES,
  validatePluginManifest,
} from "../../../packages/plugin-sdk/src/index.ts";
import {
  AgentAdapterRegistry,
  CLAUDE_PROFILE,
  CODEX_PROFILE,
  HERMES_PROFILE,
  PI_PROFILE,
} from "./adapters.ts";
import {
  assertCapabilityEnabled,
  negotiateAdapterProtocol,
  protocolPriorityRank,
  validateAgentDescriptor,
} from "./negotiation.ts";

const HERE = dirname(fileURLToPath(import.meta.url));

test("agent-adapters manifest passes rpcv1 schema validation", () => {
  const raw = readFileSync(join(HERE, "..", "neowarp-plugin.json"), "utf8");
  const manifest = JSON.parse(raw) as { id: string; activation: string[] };
  assert.deepEqual(validatePluginManifest(manifest), []);
  assert.equal(isValidPluginManifest(manifest), true);
  assert.equal(manifest.id, "neowarp.agent-adapters");
  for (const p of ["agent:codex", "agent:claude", "agent:pi", "agent:hermes"]) {
    assert.ok(manifest.activation.includes(p), `manifest must activate on ${p}`);
  }
});

test("all four providers expose the exact 8-capability matrix with disabled capabilities explicit", () => {
  const registry = new AgentAdapterRegistry();
  const list = registry.listCapabilities();
  assert.deepEqual(
    list.map((i) => i.descriptor.provider),
    ["codex", "claude", "pi", "hermes"],
  );

  for (const info of list) {
    assert.equal(info.screenScrapingEnabled, false);
    const keys = Object.keys(info.descriptor.capabilities).sort();
    assert.deepEqual(keys, [...ALL_AGENT_CAPABILITY_NAMES].sort());
    for (const cap of info.disabledCapabilities) {
      assert.equal(info.descriptor.capabilities[cap], false);
    }
  }

  const piInfo = list.find((i) => i.descriptor.provider === "pi")!;
  assert.equal(piInfo.descriptor.capabilities.approval, false);
  assert.equal(piInfo.descriptor.capabilities.checkpoint, false);
  assert.deepEqual(piInfo.disabledCapabilities, ["approval", "checkpoint"]);

  const codexInfo = list.find((i) => i.descriptor.provider === "codex")!;
  assert.equal(codexInfo.descriptor.capabilities.checkpoint, false);
  assert.deepEqual(codexInfo.disabledCapabilities, ["checkpoint"]);

  const claudeInfo = list.find((i) => i.descriptor.provider === "claude")!;
  assert.deepEqual(claudeInfo.disabledCapabilities, []);

  const hermesInfo = list.find((i) => i.descriptor.provider === "hermes")!;
  assert.equal(hermesInfo.descriptor.protocol_tier, "acp_v1");
  assert.equal(hermesInfo.descriptor.supports_session_load, true);
  assert.ok(hermesInfo.disabledCapabilities.includes("tool_changes"));
  assert.ok(hermesInfo.disabledCapabilities.includes("checkpoint"));
});

test("protocol priority negotiates official_rpc > acp_v1 > acp_preview > pty", () => {
  assert.equal(protocolPriorityRank("official_rpc"), 1);
  assert.equal(protocolPriorityRank("acp_v1"), 2);
  assert.equal(protocolPriorityRank("acp_preview"), 3);
  assert.equal(protocolPriorityRank("pty"), 4);

  // All 4 available -> official_rpc wins.
  const tier1 = negotiateAdapterProtocol(CODEX_PROFILE, {
    officialRpc: { available: true, protocolVersion: "codex-app-server/1" },
    acpV1: { available: true, protocolVersion: "acp/1.0", sessionLoad: true },
    acpPreview: { available: true, protocolVersion: "acp/0.9-preview", sessionLoad: true },
    ptyAvailable: true,
  });
  assert.equal(tier1.descriptor.protocol_tier, "official_rpc");
  assert.equal(tier1.protocolPriorityRank, 1);

  // Official absent, both ACP v1 and preview available -> acp_v1 wins.
  const tier2 = negotiateAdapterProtocol(CODEX_PROFILE, {
    acpV1: { available: true, protocolVersion: "acp/1.0", sessionLoad: true, toolChanges: true },
    acpPreview: { available: true, protocolVersion: "acp/0.9-preview", sessionLoad: true },
    ptyAvailable: true,
  });
  assert.equal(tier2.descriptor.protocol_tier, "acp_v1");
  assert.equal(tier2.descriptor.supports_session_load, true);
  assert.equal(tier2.protocolPriorityRank, 2);

  // Only ACP preview available -> negotiated separately as acp_preview (never promoted to acp_v1).
  const tier3 = negotiateAdapterProtocol(CLAUDE_PROFILE, {
    acpPreview: { available: true, protocolVersion: "acp/0.9-preview", sessionLoad: false },
    ptyAvailable: true,
  });
  assert.equal(tier3.descriptor.protocol_tier, "acp_preview");
  assert.equal(tier3.protocolPriorityRank, 3);
  assert.equal(tier3.descriptor.supports_session_load, undefined);
  assert.equal(tier3.descriptor.capabilities.resume, false);

  // Only PTY available -> pty fallback with zero structured/screen-scraped capabilities.
  const tier4 = negotiateAdapterProtocol(PI_PROFILE, {
    ptyAvailable: true,
  });
  assert.equal(tier4.descriptor.protocol_tier, "pty");
  assert.equal(tier4.protocolPriorityRank, 4);
  assert.equal(tier4.descriptor.capabilities.structured_events, false);
  assert.equal(tier4.descriptor.capabilities.tool_changes, false);
  assert.equal(tier4.descriptor.capabilities.approval, false);
  assert.equal(tier4.descriptor.capabilities.usage, false);
  assert.equal(tier4.descriptor.capabilities.checkpoint, false);
});

test("ACP session/load is strictly gated on explicit declaration and PTY blocks screen scraping", () => {
  const withoutLoad = negotiateAdapterProtocol(HERMES_PROFILE, {
    acpV1: { available: true, protocolVersion: "acp/1.0" },
  });
  assert.equal(withoutLoad.descriptor.supports_session_load, undefined);
  assert.equal(withoutLoad.descriptor.capabilities.resume, false);
  assert.throws(
    () => assertCapabilityEnabled(withoutLoad.descriptor, "resume"),
    (err: unknown) =>
      err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.UNSUPPORTED_CAPABILITY,
  );

  const withLoad = negotiateAdapterProtocol(HERMES_PROFILE, {
    acpV1: { available: true, protocolVersion: "acp/1.0", sessionLoad: true },
  });
  assert.equal(withLoad.descriptor.supports_session_load, true);
  assert.equal(withLoad.descriptor.capabilities.resume, true);

  assert.throws(
    () =>
      validateAgentDescriptor({
        adapter_id: "neowarp.agent.codex",
        provider: "codex",
        protocol_tier: "pty",
        capabilities: {
          new_session: true,
          resume: true,
          cancel: true,
          structured_events: true,
          tool_changes: false,
          approval: false,
          usage: false,
          checkpoint: false,
        },
      }),
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
  );

  assert.throws(
    () =>
      validateAgentDescriptor({
        adapter_id: "neowarp.agent.hermes",
        provider: "hermes",
        protocol_tier: "acp_v1",
        supports_session_load: true,
        capabilities: {
          new_session: true,
          resume: false,
          cancel: true,
          structured_events: true,
          tool_changes: false,
          approval: false,
          usage: false,
          checkpoint: false,
        },
      }),
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
  );
});

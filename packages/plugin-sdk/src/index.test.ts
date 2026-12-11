import assert from "node:assert/strict";
import test from "node:test";
import { isValidPluginManifest, PLUGIN_API_VERSION } from "./index.ts";

test("isValidPluginManifest validates v1 plugin manifest contract", () => {
  const valid = {
    id: "neowarp.research",
    version: "1.0.0",
    apiVersion: PLUGIN_API_VERSION,
    runtime: "node",
    entry: "dist/main.js",
    activation: ["command:research.plan", "view:experiments"],
    capabilities: ["workspace.read", "runner.execute"],
    lifecycle: { group: "research", idleTimeoutMs: 30000 },
    limits: { concurrentRequests: 4, queueBytes: 4194304 },
  };
  assert.equal(isValidPluginManifest(valid), true);
  assert.equal(isValidPluginManifest({ ...valid, apiVersion: "2" }), false);
  assert.equal(isValidPluginManifest({ ...valid, runtime: "deno" }), false);
  assert.equal(isValidPluginManifest({ ...valid, limits: { concurrentRequests: 0, queueBytes: 1024 } }), false);
});

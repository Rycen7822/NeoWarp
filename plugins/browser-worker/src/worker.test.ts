import assert from "node:assert/strict";
import { existsSync, mkdtempSync, rmSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { PassThrough } from "node:stream";
import test from "node:test";
import {
  JSONRPC_VERSION,
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
} from "../../../packages/plugin-sdk/src/index.ts";
import { BrowserUrlPolicyError } from "./policy.ts";
import { BrowserWorkerPlugin } from "./server.ts";
import type {
  BrowserProcessHandle,
  BrowserProcessLauncher,
  RawWorkerOutcome,
  VerificationJobRequest,
} from "./types.ts";
import { BrowserVerificationWorker, NodeSubprocessLauncher, sha256Hex } from "./worker.ts";

class MockLauncher implements BrowserProcessLauncher {
  spawnCount = 0;
  terminateCount = 0;
  private readonly factory: (req: VerificationJobRequest, url: string) => BrowserProcessHandle;

  constructor(factory: (req: VerificationJobRequest, url: string) => BrowserProcessHandle) {
    this.factory = factory;
  }

  spawn(req: VerificationJobRequest, url: string): BrowserProcessHandle {
    this.spawnCount += 1;
    const inner = this.factory(req, url);
    return {
      pid: inner.pid,
      result: inner.result,
      terminate: async (reason: string) => {
        this.terminateCount += 1;
        await inner.terminate(reason);
      },
    };
  }
}

test("idle process count is 0 and ordinary URL handoff spawns zero processes", () => {
  const launcher = new MockLauncher(() => {
    throw new Error("launcher must not be called");
  });
  const worker = new BrowserVerificationWorker({ launcher });

  assert.equal(worker.activeProcessCount, 0);
  const handoff = worker.openOrdinaryUrl("https://neowarp.dev/docs");
  assert.equal(handoff.action, "system_browser_handoff");
  assert.equal(handoff.embeddedWebViewAllowed, false);
  assert.equal(launcher.spawnCount, 0);
  assert.equal(worker.activeProcessCount, 0);
});

test("blocked URL schemes and non-allowlisted hosts fail before spawning any process", async () => {
  const launcher = new MockLauncher(() => {
    throw new Error("must not spawn on policy violation");
  });
  const worker = new BrowserVerificationWorker({ launcher });

  await assert.rejects(
    worker.verify({ jobId: "j-file", url: "file:///etc/hosts" }),
    (err: unknown) => err instanceof BrowserUrlPolicyError && err.reason === "disallowed_scheme",
  );
  await assert.rejects(
    worker.verify({ jobId: "j-js", url: "javascript:alert(1)" }),
    (err: unknown) => err instanceof BrowserUrlPolicyError && err.reason === "disallowed_scheme",
  );
  await assert.rejects(
    worker.verify({ jobId: "j-host", url: "https://untrusted.example.com/" }),
    (err: unknown) => err instanceof BrowserUrlPolicyError && err.reason === "host_not_allowlisted",
  );

  assert.equal(launcher.spawnCount, 0);
  assert.equal(worker.activeProcessCount, 0);
});

test("real subprocess verification spawns on demand, captures evidence, and returns to 0 processes", async () => {
  const tempDir = mkdtempSync(join(tmpdir(), "neowarp-browser-worker-"));
  const screenshotPath = join(tempDir, "shot.png");

  const server = createServer((_req, res) => {
    res.writeHead(200, { "content-type": "text/html; charset=utf-8" });
    res.end("<html><body><main id=\"app\"><h1>NeoWarp OK</h1></main></body></html>");
  });

  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", () => resolve()));
  const address = server.address();
  assert.ok(address !== null && typeof address === "object");
  const url = `http://127.0.0.1:${address.port}/`;

  try {
    const worker = new BrowserVerificationWorker({ launcher: new NodeSubprocessLauncher() });
    assert.equal(worker.activeProcessCount, 0);

    const res = await worker.verify({
      jobId: "real-job-1",
      url,
      timeoutMs: 10_000,
      captureScreenshot: true,
      screenshotPath,
      assertions: [
        { id: "a1", selector: 'id="app"', kind: "exists" },
        { id: "a2", selector: "h1", kind: "text_contains", expected: "NeoWarp OK" },
      ],
    });

    assert.equal(res.ok, true);
    assert.equal(res.embeddedWebViewAllowed, false);
    assert.equal(res.assertions.length, 2);
    assert.equal(res.assertions.every((a) => a.passed), true);
    assert.equal(res.networkEntries.length, 1);
    assert.equal(res.networkEntries[0]?.status, 200);
    assert.ok(res.screenshot !== undefined);
    assert.equal(res.screenshot.mimeType, "image/png");
    assert.equal(existsSync(screenshotPath), true);
    assert.equal(res.screenshot.sha256.length, 64);

    // Deterministic cleanup: active process count MUST return to 0 immediately.
    const snap = worker.snapshot();
    assert.equal(snap.activeProcessCount, 0);
    assert.equal(snap.activeJobCount, 0);
    assert.equal(snap.peakProcessCount, 1);
    assert.equal(snap.totalSpawned, 1);
    assert.equal(snap.totalTerminated, 1);
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
    rmSync(tempDir, { recursive: true, force: true });
  }
});

test("deterministic cleanup returns active process count to 0 on failure, cancel, and timeout", async () => {
  // 1. Failure path: worker process rejects with error.
  const failingLauncher = new MockLauncher(() => ({
    pid: 1001,
    result: Promise.reject(new JsonRpcError(RPC_ERROR_CODES.INTERNAL_ERROR, "browser crashed")),
    terminate: async () => undefined,
  }));
  const failingWorker = new BrowserVerificationWorker({ launcher: failingLauncher });
  await assert.rejects(
    failingWorker.verify({ jobId: "fail-1", url: "http://127.0.0.1:3000/" }),
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INTERNAL_ERROR,
  );
  assert.equal(failingWorker.activeProcessCount, 0);
  assert.equal(failingWorker.snapshot().totalTerminated, 1);

  // 2. Cancel path against a REAL sleeping subprocess.
  const sleepScript = "setInterval(() => {}, 10000);";
  const cancelWorker = new BrowserVerificationWorker({
    launcher: new NodeSubprocessLauncher({ script: sleepScript, teardownGraceMs: 100 }),
  });
  const ac = new AbortController();
  const cancelPromise = cancelWorker.verify(
    { jobId: "cancel-real", url: "http://127.0.0.1:3000/", timeoutMs: 15_000 },
    ac.signal,
  );
  await new Promise((r) => setTimeout(r, 40));
  assert.equal(cancelWorker.activeProcessCount, 1);
  ac.abort();
  await assert.rejects(
    cancelPromise,
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.CANCELLED,
  );
  assert.equal(cancelWorker.activeProcessCount, 0);
  assert.equal(cancelWorker.snapshot().totalSpawned, 1);
  assert.equal(cancelWorker.snapshot().totalTerminated, 1);

  // 3. Timeout path against a REAL hanging subprocess.
  const timeoutWorker = new BrowserVerificationWorker({
    launcher: new NodeSubprocessLauncher({ script: sleepScript, teardownGraceMs: 100 }),
  });
  await assert.rejects(
    timeoutWorker.verify({
      jobId: "timeout-real",
      url: "http://127.0.0.1:3000/",
      timeoutMs: 120,
    }),
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.TIMEOUT,
  );
  assert.equal(timeoutWorker.activeProcessCount, 0);
  assert.equal(timeoutWorker.snapshot().totalSpawned, 1);
  assert.equal(timeoutWorker.snapshot().totalTerminated, 1);
});

test("console and network capture enforce configured entry bounds with truncation flags", async () => {
  const outcome: RawWorkerOutcome = {
    consoleEntries: [
      { level: "log", text: "one", timestampMs: 1 },
      { level: "warn", text: "two", timestampMs: 2 },
      { level: "error", text: "three", timestampMs: 3 },
    ],
    networkEntries: [
      { url: "http://localhost:3000/", method: "GET", status: 200, ok: true, durationMs: 5 },
      { url: "http://localhost:3000/app.js", method: "GET", status: 200, ok: true, durationMs: 4 },
    ],
    assertions: [{ id: "dom-1", selector: "#root", kind: "exists", passed: true }],
    screenshot: {
      artifactId: "shot-bounded",
      path: "/tmp/bounded.png",
      mimeType: "image/png",
      sizeBytes: 68,
      sha256: sha256Hex("png-bytes"),
      width: 1280,
      height: 720,
      capturedAtMs: 10,
    },
  };
  const worker = new BrowserVerificationWorker({
    launcher: new MockLauncher(() => ({
      pid: 202,
      result: Promise.resolve(outcome),
      terminate: async () => undefined,
    })),
  });

  const res = await worker.verify({
    jobId: "bounded-1",
    url: "http://localhost:3000/",
    maxConsoleEntries: 2,
    maxNetworkEntries: 1,
  });

  assert.equal(res.consoleEntries.length, 2);
  assert.equal(res.consoleTruncated, true);
  assert.equal(res.networkEntries.length, 1);
  assert.equal(res.networkTruncated, true);
  assert.equal(res.screenshot?.artifactId, "shot-bounded");
  assert.equal(worker.activeProcessCount, 0);
});

test("BrowserWorkerPlugin handles JSON-RPC lifecycle, ordinary URL handoff, and verification", async () => {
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

  const launcher = new MockLauncher(() => ({
    pid: 777,
    result: Promise.resolve({
      consoleEntries: [{ level: "info", text: "ready", timestampMs: 1 }],
      networkEntries: [
        { url: "http://127.0.0.1:8080/", method: "GET", status: 200, ok: true, durationMs: 12 },
      ],
      assertions: [{ id: "check-1", selector: "main", kind: "exists", passed: true }],
    }),
    terminate: async () => undefined,
  }));

  const client = new PluginHostClient({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
  });
  const worker = new BrowserVerificationWorker({ launcher });
  const plugin = new BrowserWorkerPlugin({ client, worker });
  plugin.start();

  const send = (id: number, method: string, params?: unknown): void => {
    hostToPlugin.write(`${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id, method, params })}\n`);
  };

  send(1, RPC_METHODS.PLUGIN_INITIALIZE, { apiVersion: "1", pluginId: "neowarp.browser-worker" });
  send(2, RPC_METHODS.PLUGIN_ACTIVATE);
  send(3, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "browser.open",
    args: { url: "https://example.org/" },
  });
  send(4, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "browser.verify",
    args: {
      jobId: "rpc-verify-1",
      url: "http://127.0.0.1:8080/",
      assertions: [{ id: "check-1", selector: "main", kind: "exists" }],
    },
  });

  await new Promise((r) => setTimeout(r, 50));

  send(5, RPC_METHODS.PLUGIN_HEALTH);
  send(6, RPC_METHODS.PLUGIN_DEACTIVATE);

  await new Promise((r) => setTimeout(r, 50));

  const byId = new Map(responses.map((r) => [r["id"], r]));
  const openRes = byId.get(3)?.["result"] as { action: string; embeddedWebViewAllowed: boolean };
  assert.equal(openRes.action, "system_browser_handoff");
  assert.equal(openRes.embeddedWebViewAllowed, false);

  const verifyRes = byId.get(4)?.["result"] as { ok: boolean; jobId: string };
  assert.equal(verifyRes.ok, true);
  assert.equal(verifyRes.jobId, "rpc-verify-1");

  const healthRes = byId.get(5)?.["result"] as { state: string; activeProcesses: number };
  assert.equal(healthRes.state, "active");
  assert.equal(healthRes.activeProcesses, 0);

  const deactivateRes = byId.get(6)?.["result"] as { state: string; activeProcesses: number };
  assert.equal(deactivateRes.state, "stopped");
  assert.equal(deactivateRes.activeProcesses, 0);

  assert.equal(launcher.spawnCount, 1);
  assert.equal(worker.activeProcessCount, 0);
  await plugin.stop();
});

test("redirect hops enforce BrowserUrlPolicy and block disallowed origin/scheme redirects", async () => {
  let secretHits = 0;
  const serverB = createServer((_req, res) => {
    secretHits += 1;
    res.writeHead(200, { "content-type": "text/html" });
    res.end("<html><body>SECRET</body></html>");
  });
  await new Promise<void>((resolve) => serverB.listen(0, "127.0.0.1", () => resolve()));
  const addrB = serverB.address();
  assert.ok(addrB !== null && typeof addrB === "object");
  const originB = `http://127.0.0.1:${addrB.port}`;

  const serverA = createServer((req, res) => {
    if (req.url === "/bounce-b") {
      res.writeHead(302, { location: `${originB}/secret` });
      res.end();
      return;
    }
    if (req.url === "/bounce-file") {
      res.writeHead(302, { location: "file:///etc/passwd" });
      res.end();
      return;
    }
    if (req.url === "/bounce-ok") {
      res.writeHead(302, { location: "/final" });
      res.end();
      return;
    }
    res.writeHead(200, { "content-type": "text/html" });
    res.end("<html><body><p id=\"ok\">Landed</p></body></html>");
  });
  await new Promise<void>((resolve) => serverA.listen(0, "127.0.0.1", () => resolve()));
  const addrA = serverA.address();
  assert.ok(addrA !== null && typeof addrA === "object");
  const originA = `http://127.0.0.1:${addrA.port}`;

  try {
    const worker = new BrowserVerificationWorker({
      policy: { allowedOrigins: [originA] },
      launcher: new NodeSubprocessLauncher(),
    });

    await assert.rejects(
      worker.verify({ jobId: "redir-b", url: `${originA}/bounce-b`, timeoutMs: 10_000 }),
      (err: unknown) =>
        err instanceof BrowserUrlPolicyError &&
        err.reason === "host_not_allowlisted" &&
        err.code === RPC_ERROR_CODES.CAPABILITY_DENIED,
    );
    assert.equal(secretHits, 0);
    assert.equal(worker.activeProcessCount, 0);

    await assert.rejects(
      worker.verify({ jobId: "redir-file", url: `${originA}/bounce-file`, timeoutMs: 10_000 }),
      (err: unknown) =>
        err instanceof BrowserUrlPolicyError &&
        err.reason === "disallowed_scheme" &&
        err.code === RPC_ERROR_CODES.CAPABILITY_DENIED,
    );
    assert.equal(worker.activeProcessCount, 0);

    const okRes = await worker.verify({
      jobId: "redir-ok",
      url: `${originA}/bounce-ok`,
      timeoutMs: 10_000,
      assertions: [{ id: "landed", selector: "#ok", kind: "text_equals", expected: "Landed" }],
    });
    assert.equal(okRes.ok, true);
    assert.equal(okRes.networkEntries.length, 2);
    assert.equal(worker.activeProcessCount, 0);
  } finally {
    await new Promise<void>((resolve) => serverA.close(() => resolve()));
    await new Promise<void>((resolve) => serverB.close(() => resolve()));
  }
});

test("primary document failure yields ok=false even without assertions, and evaluates count_gte & attribute_equals", async () => {
  const server = createServer((req, res) => {
    if (req.url === "/err500") {
      res.writeHead(500, { "content-type": "text/plain" });
      res.end("boom");
      return;
    }
    res.writeHead(200, { "content-type": "text/html" });
    res.end(
      '<html><body><button id="go" data-role="primary">Go</button>' +
        '<ul><li class="item">1</li><li class="item">2</li></ul></body></html>',
    );
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", () => resolve()));
  const addr = server.address();
  assert.ok(addr !== null && typeof addr === "object");
  const base = `http://127.0.0.1:${addr.port}`;

  try {
    const worker = new BrowserVerificationWorker({ launcher: new NodeSubprocessLauncher() });

    // HTTP 500 with no assertions MUST fail (ok: false).
    const failRes = await worker.verify({ jobId: "doc-500", url: `${base}/err500`, timeoutMs: 10_000 });
    assert.equal(failRes.ok, false);
    assert.match(failRes.summary, /500/);
    assert.equal(worker.activeProcessCount, 0);

    // Real count_gte and attribute_equals evaluation (no html.includes fallthrough).
    const domRes = await worker.verify({
      jobId: "dom-strict",
      url: `${base}/`,
      timeoutMs: 10_000,
      assertions: [
        { id: "cnt-fail", selector: "#go", kind: "count_gte", minCount: 5 },
        { id: "cnt-pass", selector: "li.item", kind: "count_gte", minCount: 2 },
        { id: "attr-fail", selector: "#go", kind: "attribute_equals", attribute: "disabled", expected: "true" },
        { id: "attr-pass", selector: "#go", kind: "attribute_equals", attribute: "data-role", expected: "primary" },
      ],
    });
    assert.equal(domRes.ok, false);
    const byId = new Map(domRes.assertions.map((a) => [a.id, a]));
    assert.equal(byId.get("cnt-fail")?.passed, false);
    assert.equal(byId.get("cnt-fail")?.actual, "1");
    assert.equal(byId.get("cnt-pass")?.passed, true);
    assert.equal(byId.get("cnt-pass")?.actual, "2");
    assert.equal(byId.get("attr-fail")?.passed, false);
    assert.equal(byId.get("attr-pass")?.passed, true);
    assert.equal(byId.get("attr-pass")?.actual, "primary");
    assert.equal(worker.activeProcessCount, 0);
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
});

test("verify rejects non-string jobId/url and unsafe screenshotPath with INVALID_PARAMS before spawn", async () => {
  const launcher = new MockLauncher(() => {
    throw new Error("must not spawn on invalid params");
  });
  const worker = new BrowserVerificationWorker({ launcher });

  await assert.rejects(
    worker.verify({ jobId: 123 as unknown as string, url: "http://127.0.0.1:3000/" }),
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
  );
  await assert.rejects(
    worker.verify({ jobId: "j1", url: null as unknown as string }),
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
  );
  await assert.rejects(
    worker.verify({
      jobId: "j2",
      url: "http://127.0.0.1:3000/",
      captureScreenshot: true,
      screenshotPath: "/tmp/../etc/shot.png",
    }),
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
  );
  await assert.rejects(
    worker.verify({
      jobId: "j3",
      url: "http://127.0.0.1:3000/",
      captureScreenshot: true,
      screenshotPath: "/tmp/shot\n.png",
    }),
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
  );
  assert.equal(launcher.spawnCount, 0);
  assert.equal(worker.activeProcessCount, 0);
});

import assert from "node:assert/strict";
import { PassThrough } from "node:stream";
import test from "node:test";
import {
  JSONRPC_VERSION,
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  StreamSequencer,
} from "./index.ts";

test("PluginHostClient sends JSON-RPC on stdout and isolates logs to stderr", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();

  const stdoutLines: string[] = [];
  const stderrLines: string[] = [];
  pluginToHost.on("data", (buf: Buffer) => {
    for (const line of buf.toString("utf8").split("\n")) {
      if (line.length > 0) {
        stdoutLines.push(line);
      }
    }
  });
  stderr.on("data", (buf: Buffer) => {
    for (const line of buf.toString("utf8").split("\n")) {
      if (line.length > 0) {
        stderrLines.push(line);
      }
    }
  });

  const client = new PluginHostClient({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
    maxMessageBytes: 1024,
  });
  client.onRequest(RPC_METHODS.PLUGIN_HEALTH, () => ({ state: "active", activeRefs: 1 }));
  client.start();

  client.log("info", "plugin booting", { group: "research" });
  assert.equal(stdoutLines.length, 0);
  assert.equal(stderrLines.length, 1);
  assert.match(stderrLines[0] ?? "", /"plugin booting"/);

  hostToPlugin.write(
    `${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: 42, method: RPC_METHODS.PLUGIN_HEALTH })}\n`,
  );
  await new Promise((r) => setImmediate(r));
  assert.equal(stdoutLines.length, 1);
  const healthResp = JSON.parse(stdoutLines[0] ?? "{}") as {
    id: number;
    result: { state: string; activeRefs: number };
  };
  assert.equal(healthResp.id, 42);
  assert.deepEqual(healthResp.result, { state: "active", activeRefs: 1 });

  const pending = client.request<{ ok: boolean }>(RPC_METHODS.HOST_WORKSPACE_READ, { path: "README.md" });
  const reqFrame = JSON.parse(stdoutLines[1] ?? "{}") as { id: number; method: string };
  assert.equal(reqFrame.method, RPC_METHODS.HOST_WORKSPACE_READ);
  hostToPlugin.write(
    `${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: reqFrame.id, result: { ok: true } })}\n`,
  );
  assert.deepEqual(await pending, { ok: true });

  const seq = new StreamSequencer("stream-1", "log");
  client.sendStreamChunk(seq.next("step=1\n", true));
  const chunkFrame = JSON.parse(stdoutLines[2] ?? "{}") as {
    id?: number;
    method: string;
    params: { chunkSeq: number; eof: boolean };
  };
  assert.equal(chunkFrame.id, undefined);
  assert.equal(chunkFrame.method, RPC_METHODS.VIEW_STREAM_CHUNK);
  assert.equal(chunkFrame.params.chunkSeq, 0);
  assert.equal(chunkFrame.params.eof, true);

  await assert.rejects(
    client.request(RPC_METHODS.VIEW_OPEN, { blob: "x".repeat(2048) }),
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.MESSAGE_TOO_LARGE,
  );

  const listPending = client.listBots({ includePaused: true });
  const listReq = JSON.parse(stdoutLines[3] ?? "{}") as { id: number; method: string };
  assert.equal(listReq.method, RPC_METHODS.HOST_BOTS_LIST);
  hostToPlugin.write(
    `${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: listReq.id, result: { bots: [] } })}\n`,
  );
  assert.deepEqual(await listPending, { bots: [] });

  const deliverPending = client.deliverBotMessage({ botId: "bot-1", text: "hi" });
  const deliverReq = JSON.parse(stdoutLines[4] ?? "{}") as { id: number; method: string };
  assert.equal(deliverReq.method, RPC_METHODS.HOST_BOTS_DELIVER_MESSAGE);
  hostToPlugin.write(
    `${JSON.stringify({
      jsonrpc: JSONRPC_VERSION,
      id: deliverReq.id,
      result: { botId: "bot-1", sessionId: "s1", messageId: "m1", accepted: true },
    })}\n`,
  );
  assert.equal((await deliverPending).accepted, true);

  const itemPending = client.updateBotItem({ itemUid: "item-1", status: "done" });
  const itemReq = JSON.parse(stdoutLines[5] ?? "{}") as { id: number; method: string };
  assert.equal(itemReq.method, RPC_METHODS.HOST_BOTS_ITEM_UPDATE);
  hostToPlugin.write(
    `${JSON.stringify({
      jsonrpc: JSONRPC_VERSION,
      id: itemReq.id,
      result: { itemUid: "item-1", version: 2, status: "done", updated: true },
    })}\n`,
  );
  assert.equal((await itemPending).updated, true);

  const subPending = client.subscribeBots({ topics: ["items"] });
  const subReq = JSON.parse(stdoutLines[6] ?? "{}") as { id: number; method: string };
  assert.equal(subReq.method, RPC_METHODS.HOST_BOTS_SUBSCRIBE);
  hostToPlugin.write(
    `${JSON.stringify({
      jsonrpc: JSONRPC_VERSION,
      id: subReq.id,
      result: { subscriptionId: "sub-1", topics: ["items"], active: true },
    })}\n`,
  );
  assert.equal((await subPending).active, true);

  client.close();
});

test("PluginHostClient falls back to compact MESSAGE_TOO_LARGE without unhandledRejection", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();
  const stdoutLines: string[] = [];
  pluginToHost.on("data", (buf: Buffer) => {
    for (const line of buf.toString("utf8").split("\n")) {
      if (line.length > 0) {
        stdoutLines.push(line);
      }
    }
  });

  const rejections: unknown[] = [];
  const onUnhandled = (reason: unknown) => {
    rejections.push(reason);
  };
  process.on("unhandledRejection", onUnhandled);
  try {
    const client = new PluginHostClient({
      input: hostToPlugin,
      output: pluginToHost,
      logStream: stderr,
      maxMessageBytes: 256,
    });
    client.onRequest("plugin.bigErr", () => {
      throw new Error("E".repeat(512));
    });
    client.onRequest("plugin.bigData", () => {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "bad", { blob: "D".repeat(512) });
    });
    client.onRequest("plugin.bigRes", () => ({ blob: "R".repeat(512) }));
    client.start();

    hostToPlugin.write(
      `${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: 1, method: "plugin.bigErr" })}\n`,
    );
    hostToPlugin.write(
      `${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: 2, method: "plugin.bigData" })}\n`,
    );
    hostToPlugin.write(
      `${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: 3, method: "plugin.bigRes" })}\n`,
    );
    await new Promise((r) => setTimeout(r, 20));

    assert.equal(rejections.length, 0);
    assert.equal(stdoutLines.length, 3);
    for (let i = 0; i < 3; i += 1) {
      const raw = stdoutLines[i]!;
      assert.ok(Buffer.byteLength(raw, "utf8") <= 256);
      const parsed = JSON.parse(raw) as {
        id: number;
        error?: { code: number; message: string; data?: unknown };
      };
      assert.equal(parsed.id, i + 1);
      assert.equal(parsed.error?.code, RPC_ERROR_CODES.MESSAGE_TOO_LARGE);
      assert.equal(parsed.error?.data, undefined);
    }
    client.close();
  } finally {
    process.off("unhandledRejection", onUnhandled);
  }
});

test("PluginHostClient blocks post-close writes and accepts exact-max CRLF frames", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();
  const stdoutLines: string[] = [];
  let closedFlag = false;
  let writesAfterClose = 0;

  const origWrite = pluginToHost.write.bind(pluginToHost);
  (pluginToHost as unknown as { write: (...args: unknown[]) => boolean }).write = (...args: unknown[]) => {
    if (closedFlag) {
      writesAfterClose += 1;
    }
    return (origWrite as (...a: unknown[]) => boolean)(...args);
  };
  pluginToHost.on("data", (buf: Buffer) => {
    for (const line of buf.toString("utf8").split("\n")) {
      if (line.length > 0) {
        stdoutLines.push(line);
      }
    }
  });

  const maxBytes = 256;
  const client = new PluginHostClient({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
    maxMessageBytes: maxBytes,
  });
  let resolveSlow: ((v: unknown) => void) | undefined;
  client.onRequest("plugin.echo", (p) => ({ ok: p !== undefined }));
  client.onRequest(
    "plugin.slow",
    () =>
      new Promise((resolve) => {
        resolveSlow = resolve;
      }),
  );
  client.start();

  const prefix = `{"jsonrpc":"2.0","id":10,"method":"plugin.echo","params":"`;
  const suffix = `"}`;
  const exactPayload = `${prefix}${"a".repeat(maxBytes - Buffer.byteLength(prefix + suffix, "utf8"))}${suffix}`;
  hostToPlugin.write(`${exactPayload}\r\n`);
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(stdoutLines.length, 1);
  const crlfSingle = JSON.parse(stdoutLines[0]!) as { id: number; result?: { ok: boolean } };
  assert.equal(crlfSingle.id, 10);
  assert.deepEqual(crlfSingle.result, { ok: true });

  const splitPrefix = `{"jsonrpc":"2.0","id":11,"method":"plugin.echo","params":"`;
  const splitExact = `${splitPrefix}${"b".repeat(maxBytes - Buffer.byteLength(splitPrefix + suffix, "utf8"))}${suffix}\r\n`;
  for (const byte of Buffer.from(splitExact, "utf8")) {
    hostToPlugin.write(Buffer.from([byte]));
  }
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(stdoutLines.length, 2);
  const crlfSplit = JSON.parse(stdoutLines[1]!) as { id: number; result?: { ok: boolean } };
  assert.equal(crlfSplit.id, 11);
  assert.deepEqual(crlfSplit.result, { ok: true });

  const overPayload = `${prefix}${"c".repeat(maxBytes - Buffer.byteLength(prefix + suffix, "utf8") + 1)}${suffix}\r\n`;
  hostToPlugin.write(overPayload);
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(stdoutLines.length, 3);
  const overResp = JSON.parse(stdoutLines[2]!) as { error?: { code: number } };
  assert.equal(overResp.error?.code, RPC_ERROR_CODES.MESSAGE_TOO_LARGE);

  hostToPlugin.write(`${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: 12, method: "plugin.slow" })}\n`);
  await new Promise((r) => setTimeout(r, 10));
  closedFlag = true;
  client.close("done");
  resolveSlow?.({ late: true });
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(writesAfterClose, 0);
  assert.throws(
    () => client.notify("plugin.afterClose"),
    (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.CANCELLED,
  );
  assert.equal(writesAfterClose, 0);
});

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

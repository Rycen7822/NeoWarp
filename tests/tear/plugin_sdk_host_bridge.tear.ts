import { PassThrough } from "node:stream";
import { assert, choice, expect, host, knownBug, test, type Choice, type Host } from "@anomaly/tear/mbt";
import { PluginHostClient } from "../../packages/plugin-sdk/src/client.ts";
import { JsonRpcError, RPC_ERROR_CODES, RPC_METHODS } from "../../packages/plugin-sdk/src/rpc.ts";

type SDKAct =
  | { op: "crlf_exact_max" }
  | { op: "close_during_async_handler" }
  | { op: "bots_list"; chunkSize: 1 | 7 | 64 }
  | { op: "bots_deliver"; chunkSize: 1 | 13 }
  | { op: "bots_item_update" }
  | { op: "bots_subscribe" }
  | { op: "host_bot_event_notify"; coalesced: boolean }
  | { op: "inbound_malformed_json" }
  | { op: "client_close" };

interface SDKReply {
  ok: boolean;
  errorCode?: number;
  errorMsg?: string;
  wroteAfterClose?: boolean;
  gotResponse?: boolean;
  count?: number;
}

interface SDKSnap {
  closed: boolean;
  eventsReceived: number;
  unhandledRejections: number;
  writesAfterClose: number;
  outboundFrames: number;
}

interface SDKSession {
  maxMessageBytes: number;
  bug: string;
  input: PassThrough;
  output: PassThrough;
  client: PluginHostClient;
  clientClosed: boolean;
  writesAfterClose: number;
  outboundFrames: number;
  eventsReceived: number;
  unhandledRejections: number;
  outLines: string[];
  asyncResolve: ((v: unknown) => void) | null;
  onUnhandled: (reason: unknown) => void;
}

const flushMicrotasks = () => new Promise((r) => setTimeout(r, 4));

function feedChunked(input: PassThrough, raw: string, chunkSize: number): void {
  const buf = Buffer.from(raw, "utf8");
  for (let i = 0; i < buf.length; i += chunkSize) {
    input.write(buf.subarray(i, Math.min(i + chunkSize, buf.length)));
  }
}

function takeLastOutbound(sess: SDKSession): Record<string, unknown> | undefined {
  if (sess.outLines.length === 0) return undefined;
  return JSON.parse(sess.outLines[sess.outLines.length - 1]!) as Record<string, unknown>;
}

function createPluginSDKHost(maxMessageBytes: number): Host<SDKSession, SDKAct, SDKReply, SDKSnap> {
  return host<SDKSession, SDKAct, SDKReply, SDKSnap>({
    async open(ctx) {
      const input = new PassThrough();
      const output = new PassThrough();
      const logStream = new PassThrough();
      const outLines: string[] = [];
      let outBuf = "";

      const sess: SDKSession = {
        maxMessageBytes,
        bug: ctx.bug ?? "",
        input,
        output,
        client: null as unknown as PluginHostClient,
        clientClosed: false,
        writesAfterClose: 0,
        outboundFrames: 0,
        eventsReceived: 0,
        unhandledRejections: 0,
        outLines,
        asyncResolve: null,
        onUnhandled: () => {},
      };

      const origWrite = output.write.bind(output);
      (output as unknown as { write: (...args: unknown[]) => boolean }).write = (...args: unknown[]) => {
        if (sess.clientClosed) {
          sess.writesAfterClose++;
        }
        return (origWrite as (...a: unknown[]) => boolean)(...args);
      };

      output.on("data", (chunk: Buffer | string) => {
        outBuf += typeof chunk === "string" ? chunk : chunk.toString("utf8");
        let idx: number;
        while ((idx = outBuf.indexOf("\n")) !== -1) {
          const line = outBuf.slice(0, idx).trim();
          outBuf = outBuf.slice(idx + 1);
          if (line.length > 0) {
            sess.outboundFrames++;
            sess.outLines.push(line);
          }
        }
      });

      sess.onUnhandled = (_reason: unknown) => {
        sess.unhandledRejections++;
      };
      process.on("unhandledRejection", sess.onUnhandled);

      const client = new PluginHostClient({
        input,
        output,
        logStream,
        maxMessageBytes,
      });
      sess.client = client;

      client.onRequest("plugin.echo", (params) => ({ echo: params }));
      client.onRequest("plugin.slow", () => new Promise((resolve) => {
        sess.asyncResolve = resolve;
      }));
      client.onNotification("host.bots.event", () => {
        sess.eventsReceived++;
      });
      client.start();
      return sess;
    },

    async act(sess, a): Promise<SDKReply> {
      if (a.op === "crlf_exact_max") {
        const prefix = `{"jsonrpc":"2.0","id":77,"method":"plugin.echo","params":"`;
        const suffix = `"}`;
        const padLen = sess.maxMessageBytes - Buffer.byteLength(prefix + suffix, "utf8");
        const frame = `${prefix}${"a".repeat(padLen)}${suffix}`;
        sess.outLines.length = 0;
        sess.input.write(`${frame}\r\n`);
        await flushMicrotasks();
        const last = takeLastOutbound(sess);
        if (!last) {
          return { ok: false, gotResponse: false, errorMsg: "no response frame" };
        }
        const errObj = last["error"] as { code?: number; message?: string } | undefined;
        if (errObj) {
          return { ok: false, gotResponse: true, errorCode: errObj.code, errorMsg: errObj.message };
        }
        return { ok: true, gotResponse: true };
      }

      if (a.op === "close_during_async_handler") {
        const beforeWrites = sess.writesAfterClose;
        sess.input.write(`{"jsonrpc":"2.0","id":99,"method":"plugin.slow","params":{}}\n`);
        await flushMicrotasks();
        sess.clientClosed = true;
        sess.client.close("closing mid-handler");
        if (sess.asyncResolve) {
          sess.asyncResolve({ late: true });
        }
        await flushMicrotasks();
        return {
          ok: sess.writesAfterClose === beforeWrites,
          wroteAfterClose: sess.writesAfterClose > beforeWrites,
        };
      }

      if (a.op === "client_close") {
        sess.clientClosed = true;
        sess.client.close("model close");
        return { ok: true };
      }

      if (a.op === "inbound_malformed_json") {
        sess.outLines.length = 0;
        sess.input.write("{broken json\n");
        await flushMicrotasks();
        const last = takeLastOutbound(sess);
        const code = (last?.["error"] as { code?: number } | undefined)?.code;
        return { ok: code === RPC_ERROR_CODES.PARSE_ERROR, errorCode: code };
      }

      if (a.op === "host_bot_event_notify") {
        const before = sess.eventsReceived;
        const ev1 = JSON.stringify({ jsonrpc: "2.0", method: "host.bots.event", params: { topic: "items", botId: "b1" } });
        const ev2 = JSON.stringify({ jsonrpc: "2.0", method: "host.bots.event", params: { topic: "messages", botId: "b1" } });
        if (a.coalesced) {
          sess.input.write(`${ev1}\n${ev2}\n`);
        } else {
          feedChunked(sess.input, `${ev1}\n`, 5);
        }
        await flushMicrotasks();
        return { ok: true, count: sess.eventsReceived - before };
      }

      if (a.op === "bots_list" || a.op === "bots_deliver" || a.op === "bots_item_update" || a.op === "bots_subscribe") {
        sess.outLines.length = 0;
        let promise: Promise<unknown>;
        let expectedMethod: string;
        let resultPayload: unknown;
        if (a.op === "bots_list") {
          expectedMethod = RPC_METHODS.HOST_BOTS_LIST;
          promise = sess.client.listBots({ includePaused: true }, 200);
          resultPayload = { bots: [{ id: "b1", slug: "ops", name: "Ops", agent: "codex", permissionMode: "ask", paused: false }] };
        } else if (a.op === "bots_deliver") {
          expectedMethod = RPC_METHODS.HOST_BOTS_DELIVER_MESSAGE;
          promise = sess.client.deliverBotMessage({ botId: "b1", text: "hi" }, 200);
          resultPayload = { botId: "b1", sessionId: "s1", messageId: "m1", accepted: true };
        } else if (a.op === "bots_item_update") {
          expectedMethod = RPC_METHODS.HOST_BOTS_ITEM_UPDATE;
          promise = sess.client.updateBotItem({ itemUid: "u1", comment: "ok" }, 200);
          resultPayload = { itemUid: "u1", version: 2, status: "active", updated: true };
        } else {
          expectedMethod = RPC_METHODS.HOST_BOTS_SUBSCRIBE;
          promise = sess.client.subscribeBots({ botIds: ["b1"], topics: ["items"] }, 200);
          resultPayload = { subscriptionId: "sub-1", topics: ["items"], active: true };
        }

        if (sess.clientClosed) {
          try {
            await promise;
            return { ok: true };
          } catch (err) {
            const code = err instanceof JsonRpcError ? err.code : 0;
            return { ok: false, errorCode: code, errorMsg: err instanceof Error ? err.message : String(err) };
          }
        }

        await flushMicrotasks();
        const sentReq = takeLastOutbound(sess);
        if (!sentReq || sentReq["method"] !== expectedMethod) {
          return { ok: false, errorMsg: `unexpected method ${String(sentReq?.["method"])}` };
        }
        const resp = JSON.stringify({
          jsonrpc: "2.0",
          id: sentReq["id"],
          result: resultPayload,
        });
        const chunkSize = "chunkSize" in a ? a.chunkSize : 11;
        if (sess.bug !== "drop_reply") {
          feedChunked(sess.input, `${resp}\n`, chunkSize);
        }
        try {
          await promise;
          return { ok: true };
        } catch (err) {
          const code = err instanceof JsonRpcError ? err.code : 0;
          return { ok: false, errorCode: code, errorMsg: err instanceof Error ? err.message : String(err) };
        }
      }

      return { ok: false, errorMsg: "unknown op" };
    },

    async observe(sess): Promise<SDKSnap> {
      return {
        closed: sess.clientClosed,
        eventsReceived: sess.eventsReceived,
        unhandledRejections: sess.unhandledRejections,
        writesAfterClose: sess.writesAfterClose,
        outboundFrames: sess.outboundFrames,
      };
    },

    async close(sess) {
      process.off("unhandledRejection", sess.onUnhandled);
      sess.clientClosed = true;
      sess.client.close("teardown");
    },
  });
}

const sdkHostSmall = createPluginSDKHost(256);
const sdkHostNormal = createPluginSDKHost(4096);

export const sdkBotsFramingLifecycleTest = test<SDKAct, {}, { sdk: typeof sdkHostNormal }>({
  id: "sdk-client-bots-framing-lifecycle",
  description:
    "Verify PluginHostClient host.bots.* RPC calls across fragmented and coalesced chunks, malformed JSON recovery, and clean close",
  maxSteps: 12,
  bug: "drop_reply",
  hosts: { sdk: sdkHostNormal },
  state: () => ({}),
  choices(w): Choice<SDKAct>[] {
    const s = w.snapshots.sdk;
    const out: Choice<SDKAct>[] = [
      choice<SDKAct>({ op: "bots_list", chunkSize: 1 }, 2),
      choice<SDKAct>({ op: "bots_list", chunkSize: 7 }, 2),
      choice<SDKAct>({ op: "bots_deliver", chunkSize: 1 }, 2),
      choice<SDKAct>({ op: "bots_deliver", chunkSize: 13 }, 1),
      choice<SDKAct>({ op: "bots_item_update" }, 2),
      choice<SDKAct>({ op: "bots_subscribe" }, 2),
    ];
    if (!s.closed) {
      out.push(
        choice<SDKAct>({ op: "host_bot_event_notify", coalesced: true }, 2),
        choice<SDKAct>({ op: "host_bot_event_notify", coalesced: false }, 2),
        choice<SDKAct>({ op: "inbound_malformed_json" }, 1),
        choice<SDKAct>({ op: "client_close" }, 1),
      );
    }
    return out;
  },
  act(w, a) {
    w.hosts.sdk.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as SDKReply;
    const a = sent.action;
    if (a.op === "bots_list" || a.op === "bots_deliver" || a.op === "bots_item_update" || a.op === "bots_subscribe") {
      if (w.snapshots.sdk.closed) {
        assert(
          !r.ok && r.errorCode === RPC_ERROR_CODES.CANCELLED,
          "closed-client-rejects-with-cancelled",
          `expected CANCELLED after close, got ${JSON.stringify(r)}`,
        );
      } else {
        assert(r.ok, "open-client-bots-rpc-succeeds", `${a.op} failed: ${JSON.stringify(r)}`);
      }
    }
    if (a.op === "inbound_malformed_json") {
      assert(r.ok, "malformed-json-returns-parse-error", `expected PARSE_ERROR, got ${JSON.stringify(r)}`);
    }
    if (a.op === "host_bot_event_notify") {
      expect(r.count, "exact-notifications-dispatched").toEqual(a.coalesced ? 2 : 1);
    }
  },
  cover: {
    "events-seen": 40,
    "closed-seen": 20,
  },
  check(w) {
    const s = w.snapshots.sdk;
    expect(s.unhandledRejections, "zero-unhandled").toEqual(0);
    if (s.eventsReceived > 0) w.collect("events-seen");
    if (s.closed) w.collect("closed-seen");
  },
});

export const sdkBoundaryGuardsTest = test<SDKAct, {}, { sdk: typeof sdkHostSmall }>({
  id: "sdk-client-boundary-guards",
  description: "Regression guards for exact maxMessageBytes CRLF rejection (BUG-SDK-2) and write-after-close (BUG-SDK-1b)",
  maxSteps: 4,
  hosts: { sdk: sdkHostSmall },
  state: () => ({}),
  choices(w): Choice<SDKAct>[] {
    if (w.snapshots.sdk.closed) {
      return [choice<SDKAct>({ op: "bots_list", chunkSize: 7 }, 1)];
    }
    return [
      choice<SDKAct>({ op: "bots_list", chunkSize: 7 }, 3),
      choice<SDKAct>({ op: "crlf_exact_max" }, 1),
      choice<SDKAct>({ op: "close_during_async_handler" }, 1),
    ];
  },
  act(w, a) {
    w.hosts.sdk.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as SDKReply;
    const a = sent.action;
    if (a.op === "bots_list" && !w.snapshots.sdk.closed) {
      assert(r.ok, "sdk-guard-bots-list-ok", `bots_list failed: ${JSON.stringify(r)}`);
    }
    if (a.op === "crlf_exact_max") {
      if (!r.ok) {
        knownBug("BUG-SDK-2-crlf-exact-max-rejected", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.ok, "exact-max-crlf-frame-accepted", `CRLF frame of exact maxMessageBytes rejected: ${JSON.stringify(r)}`);
    }
    if (a.op === "close_during_async_handler") {
      if (r.wroteAfterClose) {
        knownBug("BUG-SDK-1b-write-after-close", { issue: "tear-audit-2026-12-18" });
      }
      assert(!r.wroteAfterClose, "no-output-write-after-close", "PluginHostClient wrote response frame after close()");
    }
  },
  check(w) {
    expect(w.snapshots.sdk.unhandledRejections, "sdk-guard-zero-unhandled").toEqual(0);
  },
});

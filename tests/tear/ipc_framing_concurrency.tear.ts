import { assert, choice, expect, knownBug, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "./go_bridge";

type FrameAct =
  | { op: "echo_fragmented"; chunkSize: 1 | 7 | 64; payload: 0 | 32; useCRLF: boolean }
  | { op: "coalesced_two"; useCRLF: boolean }
  | { op: "exact_boundary_req"; chunkSize: 1 | 32; payload: -1 | 0 | 1; useCRLF: boolean }
  | { op: "malformed_json"; useCRLF: boolean }
  | { op: "oversized_response"; payload: 400 }
  | { op: "oversized_70k_then_echo"; useCRLF: boolean }
  | { op: "oversized_notify"; payload: 400 }
  | { op: "eof_mid_frame" }
  | { op: "reconnect" };

interface FrameReply {
  ok: boolean;
  timedOut?: boolean;
  rpcError?: number;
  gotFrames?: number;
  echoLen?: number;
  streamAlive: boolean;
  error?: string;
}

interface FrameSnap {
  streamAlive: boolean;
  attached: number;
  okReplies: number;
  hungCount: number;
  errCodes: number[];
}

const framingHost = createGoHost<FrameAct, FrameReply, FrameSnap>("ipc_framing");

export const ipcFramingCodecTest = test<FrameAct, {}, { ipc: typeof framingHost }>({
  id: "ipc-framing-codec-boundaries",
  description:
    "Verify rpcv1/ipc NDJSON framing under partial reads, coalesced packets, exact maxBytes LF/CRLF, +1 oversize, 70KiB drain, and mid-frame EOF",
  maxSteps: 14,
  bug: "oversize_off_by_one",
  hosts: { ipc: framingHost },
  state: () => ({}),
  choices(w): Choice<FrameAct>[] {
    if (!w.snapshots.ipc.streamAlive) {
      return [choice<FrameAct>({ op: "reconnect" }, 1)];
    }
    return [
      choice<FrameAct>({ op: "echo_fragmented", chunkSize: 1, payload: 32, useCRLF: false }, 2),
      choice<FrameAct>({ op: "echo_fragmented", chunkSize: 7, payload: 32, useCRLF: true }, 2),
      choice<FrameAct>({ op: "coalesced_two", useCRLF: false }, 2),
      choice<FrameAct>({ op: "coalesced_two", useCRLF: true }, 1),
      choice<FrameAct>({ op: "exact_boundary_req", chunkSize: 1, payload: 0, useCRLF: false }, 2),
      choice<FrameAct>({ op: "exact_boundary_req", chunkSize: 32, payload: 0, useCRLF: true }, 2),
      choice<FrameAct>({ op: "exact_boundary_req", chunkSize: 32, payload: 1, useCRLF: false }, 2),
      choice<FrameAct>({ op: "oversized_70k_then_echo", useCRLF: false }, 2),
      choice<FrameAct>({ op: "oversized_70k_then_echo", useCRLF: true }, 2),
      choice<FrameAct>({ op: "malformed_json", useCRLF: false }, 2),
      choice<FrameAct>({ op: "eof_mid_frame" }, 1),
    ];
  },
  act(w, a) {
    w.hosts.ipc.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as FrameReply;
    const a = sent.action;
    if (a.op === "echo_fragmented") {
      assert(r.ok && !r.timedOut, "fragmented-echo-ok", `fragmented echo failed: ${JSON.stringify(r)}`);
      expect(r.echoLen, "fragmented-echo-len").toEqual(a.payload);
    }
    if (a.op === "coalesced_two") {
      assert(r.ok && r.gotFrames === 2, "coalesced-frames-ok", `coalesced frames failed: ${JSON.stringify(r)}`);
    }
    if (a.op === "exact_boundary_req") {
      if (a.payload <= 0) {
        assert(r.ok && !r.timedOut, "exact-max-bytes-accepted", `frame at exact maxBytes rejected: ${JSON.stringify(r)}`);
      } else {
        assert(!r.ok && r.rpcError === -32001, "over-max-bytes-rejected", `oversized +1 not rejected with -32001: ${JSON.stringify(r)}`);
      }
    }
    if (a.op === "oversized_70k_then_echo") {
      assert(r.ok && r.echoLen === 2, "drain-70k-no-desync", `70KiB drain failed or desynced: ${JSON.stringify(r)}`);
    }
    if (a.op === "malformed_json") {
      assert(!r.ok && r.rpcError === -32700, "malformed-parse-error", `malformed json did not yield -32700: ${JSON.stringify(r)}`);
    }
  },
  cover: {
    "eof-recovered": 5,
    "replies-seen": 20,
  },
  check(w) {
    const s = w.snapshots.ipc;
    if (s.streamAlive) {
      expect(s.attached, "attached-when-alive").toEqual(1);
    } else {
      w.collect("eof-recovered");
      expect(s.attached, "detached-after-eof").toEqual(0);
    }
    if (s.okReplies >= 3) w.collect("replies-seen");
  },
});

export const ipcOversizeGuardsTest = test<FrameAct, {}, { ipc: typeof framingHost }>({
  id: "ipc-framing-oversize-guards",
  description: "Regression guards for oversized handler response hangs (BUG-IPC-1) and oversized broadcast disconnects (BUG-IPC-2)",
  maxSteps: 4,
  hosts: { ipc: framingHost },
  state: () => ({}),
  choices(w): Choice<FrameAct>[] {
    if (!w.snapshots.ipc.streamAlive || w.snapshots.ipc.attached === 0) {
      return [choice<FrameAct>({ op: "reconnect" }, 1)];
    }
    return [
      choice<FrameAct>({ op: "echo_fragmented", chunkSize: 7, payload: 32, useCRLF: false }, 3),
      choice<FrameAct>({ op: "oversized_response", payload: 400 }, 1),
      choice<FrameAct>({ op: "oversized_notify", payload: 400 }, 1),
    ];
  },
  act(w, a) {
    w.hosts.ipc.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as FrameReply;
    const a = sent.action;
    if (a.op === "echo_fragmented") {
      assert(r.ok && !r.timedOut, "oversize-guard-echo-ok", `echo failed: ${JSON.stringify(r)}`);
    }
    if (a.op === "oversized_response") {
      if (r.timedOut || r.rpcError !== -32001) {
        knownBug("BUG-IPC-1-oversized-response-hangs-client", { issue: "tear-audit-2026-12-18" });
      }
      assert(
        !r.timedOut && r.rpcError === -32001,
        "oversized-response-returns-error-not-hang",
        `server silently dropped oversized handler response and hung client: ${JSON.stringify(r)}`,
      );
    }
    if (a.op === "oversized_notify") {
      if (r.ok && !r.streamAlive) {
        knownBug("BUG-IPC-2-oversized-broadcast-disconnects-client", { issue: "tear-audit-2026-12-18" });
      }
      assert(
        !r.ok || r.streamAlive,
        "oversized-broadcast-must-not-kill-client",
        `BroadcastNotification returned nil for oversized frame and disconnected healthy client: ${JSON.stringify(r)}`,
      );
    }
  },
  check() {},
});

type ConcAct =
  | { op: "connect"; client: "c0" | "c1" | "c2" }
  | { op: "disconnect"; client: "c0" | "c1" | "c2" }
  | { op: "subscribe"; client: "c0" | "c1" | "c2"; topic: "t0" | "t1" }
  | { op: "unsubscribe"; client: "c0" | "c1" | "c2"; topic: "t0" | "t1" }
  | { op: "call"; client: "c0" | "c1" | "c2"; cancel: boolean }
  | { op: "notify"; topic: "t0" | "t1" };

interface ConcReply {
  ok: boolean;
  error?: string;
}

interface ConcSnap {
  attachedClients: number;
  connectedIds: string[];
  topicSubs: Record<string, number>;
  crossTopicLeak: number;
}

interface ConcState {
  expectedSubs: Record<string, string[]>;
  uncertain: Record<string, boolean>;
  lastStep: number;
  roundClients: string[];
}

const concHost = createGoHost<ConcAct, ConcReply, ConcSnap>("ipc_concurrency");

export const ipcConcurrencyTest = test<ConcAct, ConcState, { ipc: typeof concHost }>({
  id: "ipc-concurrent-clients-topics",
  description: "Exercise ipc.Server under concurrent client connect, call, cancel, topic subscribe/unsubscribe, notify, and disconnect",
  maxSteps: 14,
  concurrency: 3,
  bug: "skip_unsub",
  hosts: { ipc: concHost },
  state: () => ({ expectedSubs: { t0: [], t1: [] }, uncertain: {}, lastStep: -1, roundClients: [] }),
  choices(w): Choice<ConcAct>[] {
    const s = w.snapshots.ipc;
    const allClients: ("c0" | "c1" | "c2")[] = ["c0", "c1", "c2"];
    const out: Choice<ConcAct>[] = [
      choice<ConcAct>({ op: "notify", topic: "t0" }, 2),
      choice<ConcAct>({ op: "notify", topic: "t1" }, 2),
    ];
    for (const c of allClients) {
      if (!s.connectedIds.includes(c)) {
        out.push(choice<ConcAct>({ op: "connect", client: c }, 2));
      } else {
        out.push(
          choice<ConcAct>({ op: "subscribe", client: c, topic: "t0" }, 2),
          choice<ConcAct>({ op: "subscribe", client: c, topic: "t1" }, 2),
          choice<ConcAct>({ op: "unsubscribe", client: c, topic: "t0" }, 1),
          choice<ConcAct>({ op: "unsubscribe", client: c, topic: "t1" }, 1),
          choice<ConcAct>({ op: "call", client: c, cancel: false }, 2),
          choice<ConcAct>({ op: "call", client: c, cancel: true }, 1),
          choice<ConcAct>({ op: "disconnect", client: c }, 2),
        );
      }
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundClients = [];
    }
    if (a.op === "connect" || a.op === "disconnect" || a.op === "subscribe" || a.op === "unsubscribe") {
      if (w.state.roundClients.includes(a.client)) {
        w.state.uncertain[a.client] = true;
      }
      w.state.roundClients.push(a.client);
    }
    w.hosts.ipc.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as ConcReply;
    const a = sent.action;
    if (a.op !== "connect" && a.op !== "disconnect" && a.op !== "subscribe" && a.op !== "unsubscribe") {
      return;
    }
    const raced = w.state.roundClients.filter((x) => x === a.client).length > 1;
    if (raced) {
      w.state.uncertain[a.client] = true;
      return;
    }
    if (!r.ok) return;
    if (a.op === "connect") {
      for (const topic of ["t0", "t1"]) {
        w.state.expectedSubs[topic] = w.state.expectedSubs[topic].filter((x) => x !== a.client);
      }
      delete w.state.uncertain[a.client];
    } else if (a.op === "subscribe") {
      const list = w.state.expectedSubs[a.topic];
      if (!list.includes(a.client)) list.push(a.client);
    } else if (a.op === "unsubscribe") {
      w.state.expectedSubs[a.topic] = w.state.expectedSubs[a.topic].filter((x) => x !== a.client);
    } else if (a.op === "disconnect") {
      for (const topic of ["t0", "t1"]) {
        w.state.expectedSubs[topic] = w.state.expectedSubs[topic].filter((x) => x !== a.client);
      }
      delete w.state.uncertain[a.client];
    }
  },
  cover: {
    "zero-clients-clean": 5,
    "multi-sub-active": 5,
  },
  check(w) {
    const s = w.snapshots.ipc;
    expect(s.attachedClients, "attached-matches-connected").toEqual(s.connectedIds.length);
    if (s.connectedIds.length === 0) {
      w.collect("zero-clients-clean");
      expect(s.topicSubs["t0"], "no-leaked-t0-subs").toEqual(0);
      expect(s.topicSubs["t1"], "no-leaked-t1-subs").toEqual(0);
    }
    if ((s.topicSubs["t0"] ?? 0) >= 2 || (s.topicSubs["t1"] ?? 0) >= 2) {
      w.collect("multi-sub-active");
    }
    const anyUncertain = Object.keys(w.state.uncertain).length > 0;
    for (const topic of ["t0", "t1"]) {
      assert(
        (s.topicSubs[topic] ?? 0) <= s.connectedIds.length,
        "subs-bounded-by-connected",
        `topic ${topic} has ${s.topicSubs[topic]} subs > ${s.connectedIds.length} connected clients`,
      );
      if (!anyUncertain) {
        const liveExpected = w.state.expectedSubs[topic].filter((c) => s.connectedIds.includes(c));
        expect(s.topicSubs[topic] ?? 0, `exact-${topic}-sub-count`).toEqual(liveExpected.length);
      }
    }
  },
});

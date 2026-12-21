import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type RevAct =
  | { op: "connect"; cid: 0 | 1 | 2 | 3; slow: boolean }
  | { op: "disconnect"; cid: 0 | 1 | 2 | 3 }
  | { op: "register_desktop"; cid: 0 | 1 | 2 | 3; hostId: "h0" | "h1" | "h2" }
  | { op: "unregister_desktop"; cid: 0 | 1 | 2 | 3 }
  | { op: "release_stale_desktop" }
  | { op: "call_desktop"; mode: "echo" | "bounce" | "error" | "cancel"; size?: 0 | 128 | 131072 | 140000 }
  | { op: "client_call"; cid: 0 | 1 | 2; mode: "echo" | "cancel"; size?: 0 | 4096 | 131072 | 140000 }
  | { op: "subscribe"; cid: 0 | 1 | 2 | 3; topic: "t0" | "t1" | "*" }
  | { op: "unsubscribe"; cid: 0 | 1 | 2 | 3; topic: "t0" | "t1" | "*" }
  | { op: "publish_event"; topic: "t0" | "t1"; burst: 1 | 6; oversize?: boolean }
  | { op: "unblock_slow"; cid: 3 };

interface RevReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  errKind?: string;
  echoLen?: number;
  hashMatch?: boolean;
  remoteCancelled?: boolean;
  seqs?: number[];
  removed?: boolean;
  slowEvicted?: boolean;
  desktopBefore?: string;
  desktopAfter?: string;
}

interface RevSlotSnap {
  cid: number;
  alive: boolean;
  slowBlocked: boolean;
  eventCount: number;
  nonMonotonic: boolean;
  duplicateSeq: boolean;
  wildMidstreamGap: boolean;
  topics: string[];
  lastSeq: number;
}

interface RevSnap {
  attached: number;
  hasDesktop: boolean;
  desktopHostId: string;
  eventSeq: number;
  disconnectCount: number;
  staleReleaseCount: number;
  slots: RevSlotSnap[];
}

interface RevState {
  maxEventSeq: number;
  validPublishedCount: number;
  sawReverseBounce: boolean;
  sawLargeFrame: boolean;
  sawSlowEviction: boolean;
  sawCancelBoth: number;
}

const revHost = createGoHost<RevAct, RevReply, RevSnap>("ipc_reverse_events");

export const ipcReverseEventsTest = test<RevAct, RevState, { ipc: typeof revHost }>({
  id: "ipc-reverse-rpc-events-buffers",
  description:
    "Full-duplex CallConn/CallDesktop, DesktopRegistration disconnect/reconnect replacement, " +
    "$/cancelRequest symmetry, PublishEvent monotonicity + slow-consumer eviction, " +
    "and 128KiB reader / pooled write buffers under concurrent mixed-size frames",
  bug: "ipc_dup_event_seq",
  maxSteps: 16,
  concurrency: 3,
  hosts: { ipc: revHost },
  state: () => ({
    maxEventSeq: 0,
    validPublishedCount: 0,
    sawReverseBounce: false,
    sawLargeFrame: false,
    sawSlowEviction: false,
    sawCancelBoth: 0,
  }),
  choices(w): Choice<RevAct>[] {
    const s = w.snapshots.ipc;
    const out: Choice<RevAct>[] = [
      choice<RevAct>({ op: "connect", cid: 0, slow: false }, 3),
      choice<RevAct>({ op: "connect", cid: 1, slow: false }, 3),
      choice<RevAct>({ op: "connect", cid: 2, slow: false }, 2),
      choice<RevAct>({ op: "connect", cid: 3, slow: true }, 2),
      choice<RevAct>({ op: "publish_event", topic: "t0", burst: 1 }, 3),
      choice<RevAct>({ op: "publish_event", topic: "t1", burst: 1 }, 2),
      choice<RevAct>({ op: "publish_event", topic: "t0", burst: 6 }, 3),
      choice<RevAct>({ op: "publish_event", topic: "t0", burst: 1, oversize: true }, 1),
      choice<RevAct>({ op: "call_desktop", mode: "echo", size: 128 }, 3),
      choice<RevAct>({ op: "call_desktop", mode: "echo", size: 131072 }, 2),
      choice<RevAct>({ op: "call_desktop", mode: "echo", size: 140000 }, 2),
      choice<RevAct>({ op: "call_desktop", mode: "bounce", size: 128 }, 3),
      choice<RevAct>({ op: "call_desktop", mode: "error" }, 2),
      choice<RevAct>({ op: "call_desktop", mode: "cancel" }, 2),
    ];
    for (const cid of [0, 1, 2] as const) {
      if (s.slots[cid]?.alive) {
        out.push(
          choice<RevAct>({ op: "register_desktop", cid, hostId: cid === 0 ? "h0" : cid === 1 ? "h1" : "h2" }, 3),
          choice<RevAct>({ op: "unregister_desktop", cid }, 1),
          choice<RevAct>({ op: "subscribe", cid, topic: "t0" }, 2),
          choice<RevAct>({ op: "subscribe", cid, topic: "*" }, 2),
          choice<RevAct>({ op: "unsubscribe", cid, topic: "t0" }, 1),
          choice<RevAct>({ op: "client_call", cid, mode: "echo", size: 4096 }, 2),
          choice<RevAct>({ op: "client_call", cid, mode: "echo", size: 140000 }, 2),
          choice<RevAct>({ op: "client_call", cid, mode: "cancel" }, 2),
          choice<RevAct>({ op: "disconnect", cid }, 2),
        );
      }
    }
    if (s.slots[3]?.alive) {
      out.push(
        choice<RevAct>({ op: "subscribe", cid: 3, topic: "t0" }, 3),
        choice<RevAct>({ op: "subscribe", cid: 3, topic: "*" }, 2),
        choice<RevAct>({ op: "unblock_slow", cid: 3 }, 1),
        choice<RevAct>({ op: "disconnect", cid: 3 }, 1),
      );
    }
    if (s.staleReleaseCount > 1) {
      out.push(choice<RevAct>({ op: "release_stale_desktop" }, 2));
    }
    return out;
  },
  act(w, a) {
    w.hosts.ipc.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as RevReply;
    const a = sent.action;
    assert(!r.panicked, "ipc-no-panic", `${a.op} panicked: ${r.panic ?? ""}`);

    if (a.op === "call_desktop" && (a.mode === "echo" || a.mode === "bounce") && r.ok) {
      assert(r.hashMatch === true, "reverse-rpc-payload-integrity", `${a.mode} len=${r.echoLen} hash mismatch`);
      if (a.mode === "bounce") w.state.sawReverseBounce = true;
      if ((a.size ?? 0) >= 131072) w.state.sawLargeFrame = true;
    }
    if (a.op === "call_desktop" && a.mode === "error" && !r.ok) {
      assert(
        r.errKind === "rpc_-32602" || r.errKind === "no_desktop" || r.errKind === "client_closed",
        "reverse-rpc-error-propagated",
        `unexpected desktop.error errKind=${r.errKind} err=${r.error}`,
      );
    }
    if (a.op === "call_desktop" && a.mode === "cancel" && r.ok) {
      assert(r.remoteCancelled === true, "server-to-client-cancel-symmetry", "desktop.hang ctx not cancelled");
      w.state.sawCancelBoth |= 1;
    }
    if (a.op === "client_call" && a.mode === "echo" && r.ok) {
      assert(r.hashMatch === true, "client-call-payload-integrity", `client echo len=${r.echoLen} hash mismatch`);
      if ((a.size ?? 0) >= 131072) w.state.sawLargeFrame = true;
    }
    if (a.op === "client_call" && a.mode === "cancel" && r.ok) {
      assert(r.remoteCancelled === true, "client-to-server-cancel-symmetry", "server.hang ctx not cancelled");
      w.state.sawCancelBoth |= 2;
    }
    if (a.op === "publish_event" && a.oversize) {
      assert(!r.ok && r.errKind === "too_large", "oversize-event-rejected", `got ok=${r.ok} kind=${r.errKind}`);
    }
    if (a.op === "publish_event" && !a.oversize) {
      assert(r.ok, "publish-event-ok", `publish failed: ${r.error}`);
      const seqs = r.seqs ?? [];
      w.state.validPublishedCount += seqs.length;
      for (let i = 1; i < seqs.length; i++) {
        assert(seqs[i] > seqs[i - 1], "publish-burst-strictly-monotonic", `seqs=${JSON.stringify(seqs)}`);
      }
      if (seqs.length > 0 && seqs[seqs.length - 1] > w.state.maxEventSeq) {
        w.state.maxEventSeq = seqs[seqs.length - 1];
      }
      if (r.slowEvicted) w.state.sawSlowEviction = true;
    }
    if (a.op === "release_stale_desktop" && r.desktopBefore) {
      expect(r.desktopAfter, "stale-release-never-clobbers-current").toEqual(r.desktopBefore);
    }
  },
  cover: {
    "reverse-bounce-ok": 5,
    "large-128k-frame-ok": 10,
    "slow-consumer-evicted": 2,
    "cancel-symmetry-seen": 5,
    "desktop-registered": 15,
  },
  check(w) {
    const s = w.snapshots.ipc;
    assert(s.eventSeq >= w.state.maxEventSeq, "server-event-seq-monotonic", `seq regressed ${w.state.maxEventSeq} -> ${s.eventSeq}`);
    expect(s.eventSeq, "oversize-event-does-not-advance-seq").toEqual(w.state.validPublishedCount);

    for (const sl of s.slots) {
      assert(!sl.duplicateSeq, "subscriber-no-duplicate-event-seq", `slot c${sl.cid} got duplicate event seq`);
      assert(!sl.nonMonotonic, "subscriber-strictly-monotonic-seq", `slot c${sl.cid} got out-of-order seq`);
      assert(!sl.wildMidstreamGap, "wildcard-subscriber-no-midstream-gap", `slot c${sl.cid} observed mid-stream seq gap`);
    }
    if (s.hasDesktop) {
      w.collect("desktop-registered");
      assert(s.attached >= 1, "desktop-requires-attached-conn", `hasDesktop=true but attached=${s.attached}`);
    }
    if (w.state.sawReverseBounce) w.collect("reverse-bounce-ok");
    if (w.state.sawLargeFrame) w.collect("large-128k-frame-ok");
    if (w.state.sawSlowEviction) w.collect("slow-consumer-evicted");
    if (w.state.sawCancelBoth !== 0) w.collect("cancel-symmetry-seen");
  },
});

type WakeAct =
  | { op: "start_waiter"; slot: 0 | 1 | 2 | 3; dirIdx: 0 | 1; nilCb: boolean; preCanceled: boolean }
  | { op: "cancel_waiter"; slot: 0 | 1 | 2 | 3 }
  | { op: "signal"; dirIdx: 0 | 1; burst: 1 | 5 | 15; pathVariant: "normal" | "upper" | "dots" }
  | { op: "signal_blank" }
  | { op: "stop_all_and_check_leaks" };

interface WakeReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  errKind?: string;
  lifecycleStable?: boolean;
  wakesBefore?: number;
  wakesAfter?: number;
  activeOnDir?: number;
  activeNonNilDir?: number;
  activeOnDirAfter?: number;
  activeNonNilDirAfter?: number;
  otherDirWakesDiff?: number;
  exitedPromptly?: boolean;
  goroDelta?: number;
}

interface WakeSnap {
  isWindows: boolean;
  activeWaiters: number;
  activePerDir: [number, number];
  signalsPerDir: [number, number];
  wakesPerDir: [number, number];
  waiterErrors: number;
  slotActiveMask: [boolean, boolean, boolean, boolean];
  goroDelta: number;
}

interface WakeState {
  sawBurstWake: boolean;
  sawCleanTeardown: boolean;
}

const wakeHost = createGoHost<WakeAct, WakeReply, WakeSnap>("ipc_ui_wake");

export const ipcUIWakeTest = test<WakeAct, WakeState, { wake: typeof wakeHost }>({
  id: "ipc-ui-wake-zero-polling",
  description:
    "Verify OS zero-polling SignalUIWake/WaitUIWake coalescing, ctx cancellation, " +
    "multi-waiter isolation, path normalization, handle cleanup, and zero goroutine leak",
  bug: "wake_drop_signal",
  maxSteps: 16,
  concurrency: 3,
  hosts: { wake: wakeHost },
  state: () => ({ sawBurstWake: false, sawCleanTeardown: false }),
  choices(w): Choice<WakeAct>[] {
    const s = w.snapshots.wake;
    const out: Choice<WakeAct>[] = [
      choice<WakeAct>({ op: "start_waiter", slot: 0, dirIdx: 0, nilCb: false, preCanceled: false }, 3),
      choice<WakeAct>({ op: "start_waiter", slot: 2, dirIdx: 1, nilCb: false, preCanceled: false }, 3),
      choice<WakeAct>({ op: "start_waiter", slot: 0, dirIdx: 0, nilCb: false, preCanceled: true }, 1),
      choice<WakeAct>({ op: "signal", dirIdx: 0, burst: 1, pathVariant: "normal" }, 3),
      choice<WakeAct>({ op: "signal", dirIdx: 0, burst: 5, pathVariant: "upper" }, 3),
      choice<WakeAct>({ op: "signal", dirIdx: 0, burst: 15, pathVariant: "dots" }, 2),
      choice<WakeAct>({ op: "signal", dirIdx: 1, burst: 1, pathVariant: "normal" }, 2),
      choice<WakeAct>({ op: "signal", dirIdx: 1, burst: 5, pathVariant: "upper" }, 2),
      choice<WakeAct>({ op: "signal_blank" }, 1),
      choice<WakeAct>({ op: "stop_all_and_check_leaks" }, 2),
    ];
    if (s.isWindows) {
      out.push(
        choice<WakeAct>({ op: "start_waiter", slot: 1, dirIdx: 0, nilCb: false, preCanceled: false }, 3),
        choice<WakeAct>({ op: "start_waiter", slot: 3, dirIdx: 1, nilCb: true, preCanceled: false }, 1),
      );
    }
    for (const slot of [0, 1, 2, 3] as const) {
      if (s.slotActiveMask[slot]) {
        out.push(choice<WakeAct>({ op: "cancel_waiter", slot }, 2));
      }
    }
    return out;
  },
  act(w, a) {
    w.hosts.wake.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as WakeReply;
    const a = sent.action;
    assert(!r.panicked, "wake-no-panic", `${a.op} panicked: ${r.panic ?? ""}`);

    if (a.op === "signal_blank") {
      assert(!r.ok && r.errKind === "invalid_endpoint", "blank-datadir-rejected", `got ok=${r.ok} kind=${r.errKind}`);
      return;
    }
    assert(r.ok, "wake-op-ok", `${a.op} failed: ${r.error ?? "unknown"}`);

    if (a.op === "start_waiter" || a.op === "cancel_waiter") {
      assert(r.exitedPromptly === true, "waiter-exits-promptly", `${a.op} hung on cancel/restart`);
    }
    if (a.op === "signal") {
      const diff = (r.wakesAfter ?? 0) - (r.wakesBefore ?? 0);
      if (
        r.lifecycleStable &&
        (r.activeNonNilDir ?? 0) > 0 &&
        (r.activeNonNilDirAfter ?? 0) > 0 &&
        r.activeOnDir === r.activeNonNilDir &&
        r.activeOnDirAfter === r.activeNonNilDirAfter
      ) {
        assert(diff >= 1, "signal-wakes-active-waiter", `dir=${a.dirIdx} burst=${a.burst} variant=${a.pathVariant} got diff=${diff}`);
      }
      if (a.burst > 1 && diff >= 1 && diff <= a.burst) {
        w.state.sawBurstWake = true;
      }
    }
    if (a.op === "stop_all_and_check_leaks") {
      assert(r.exitedPromptly === true, "teardown-all-waiters-exited", "some waiter failed to exit");
      w.state.sawCleanTeardown = true;
    }
  },
  cover: {
    "burst-wake-seen": 10,
    "clean-teardown-seen": 15,
  },
  check(w) {
    const s = w.snapshots.wake;
    expect(s.waiterErrors, "zero-waiter-errors").toEqual(0);
    assert(
      s.wakesPerDir[0] <= s.signalsPerDir[0],
      "no-spurious-wake-dir0",
      `wakes=${s.wakesPerDir[0]} > signals=${s.signalsPerDir[0]}`,
    );
    assert(
      s.wakesPerDir[1] <= s.signalsPerDir[1],
      "no-spurious-wake-dir1",
      `wakes=${s.wakesPerDir[1]} > signals=${s.signalsPerDir[1]}`,
    );
    if (s.activeWaiters === 0) {
      assert(s.goroDelta <= 4, "zero-goroutine-leak", `goroutine delta=${s.goroDelta} with 0 active waiters`);
    }
    if (s.activePerDir[0] >= 2 || s.activePerDir[1] >= 2) {
      w.collect("multi-waiter-seen");
    }
    if (w.state.sawBurstWake) w.collect("burst-wake-seen");
    if (w.state.sawCleanTeardown) w.collect("clean-teardown-seen");
  },
});

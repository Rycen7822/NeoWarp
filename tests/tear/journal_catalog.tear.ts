import { assert, choice, knownBug, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "./go_bridge";

type TAAct =
  | {
      op: "snapshot";
      epoch: string;
      itemId: string;
      kind: "assistant" | "reasoning" | "tool";
      delta: string;
      turnId: string;
      turnRunning: boolean;
    }
  | {
      op: "reset";
      epoch: string;
      itemId: string;
      kind: "assistant" | "reasoning" | "tool";
      delta: string;
      turnId: string;
      turnRunning: boolean;
    }
  | {
      op: "grow";
      epoch: string;
      itemId: string;
      kind: "assistant" | "reasoning" | "tool";
      delta: string;
      turnId: string;
      finish: boolean;
      shortened: boolean;
    }
  | { op: "end_turn"; turnId: string }
  | { op: "remove_and_grow"; itemId: string; kind: "assistant" | "tool"; delta: string; turnId: string };

interface TAReply {
  ok: boolean;
  error?: string;
  roundTripOk: boolean;
}

interface TASnap {
  epoch: string;
  roundTripFails: number;
  lastError?: string;
}

const taHost = createGoHost<TAAct, TAReply, TASnap>("journal_textappend");
const TA_IDS = ["i1", "i2", "i3", "i4", "i5", "i6", "i7", "i8", "i9", "i10", "i11", "i12", "i13", "i14", "i15", "i16", "i17"];

export const journalTextAppendTest = test<TAAct, { idx: number }, { ta: typeof taHost }>({
  id: "journal-text-append",
  description:
    "Verify TextAppendEncoder/TextAppendDecoder lossless round-trips, LRU eviction, " +
    "and turn-end synchronization",
  maxSteps: 14,
  bug: "corrupt-from",
  hosts: { ta: taHost },
  state: () => ({ idx: 0 }),
  choices(w): Choice<TAAct>[] {
    const id = TA_IDS[w.state.idx % TA_IDS.length];
    const hot = TA_IDS[0];
    return [
      choice<TAAct>(
        { op: "snapshot", epoch: "e1", itemId: hot, kind: "assistant", delta: "你好", turnId: "t1", turnRunning: true },
        2,
      ),
      choice<TAAct>(
        { op: "snapshot", epoch: "e1", itemId: hot, kind: "assistant", delta: "idle", turnId: "t1", turnRunning: false },
        1,
      ),
      choice<TAAct>(
        { op: "reset", epoch: "e2", itemId: hot, kind: "tool", delta: "out🚀", turnId: "t2", turnRunning: true },
        1,
      ),
      choice<TAAct>(
        {
          op: "grow",
          epoch: w.snapshots.ta.epoch,
          itemId: hot,
          kind: "assistant",
          delta: "追加✨",
          turnId: "t1",
          finish: false,
          shortened: false,
        },
        4,
      ),
      choice<TAAct>(
        {
          op: "grow",
          epoch: w.snapshots.ta.epoch,
          itemId: id,
          kind: "tool",
          delta: "chunk",
          turnId: "t1",
          finish: false,
          shortened: false,
        },
        3,
      ),
      choice<TAAct>(
        {
          op: "grow",
          epoch: w.snapshots.ta.epoch,
          itemId: hot,
          kind: "reasoning",
          delta: "done",
          turnId: "t1",
          finish: true,
          shortened: false,
        },
        1,
      ),
      choice<TAAct>(
        {
          op: "grow",
          epoch: w.snapshots.ta.epoch,
          itemId: hot,
          kind: "assistant",
          delta: "short",
          turnId: "t1",
          finish: false,
          shortened: true,
        },
        1,
      ),
      choice<TAAct>({ op: "end_turn", turnId: "t1" }, 1),
      choice<TAAct>({ op: "remove_and_grow", itemId: hot, kind: "assistant", delta: "reborn", turnId: "t1" }, 1),
    ];
  },
  act(w, a) {
    w.state.idx += 1;
    w.hosts.ta.send(a);
  },
  reply() {},
  check(w) {
    const s = w.snapshots.ta;
    assert(s.roundTripFails === 0, "lossless-encode-decode", s.lastError ?? "round-trip failed");
  },
});

type CoalAct =
  | { op: "append"; key: "k1" | "k2" | "k3" | "p0"; delta: string }
  | { op: "flush"; key: "k1" | "k2" | "k3" | "p0" }
  | { op: "flush_all" }
  | { op: "fire_timer" }
  | { op: "forget"; key: "k1" | "k2" | "k3" | "p0" }
  | { op: "close" }
  | { op: "set_emit_fail"; flag: boolean }
  | { op: "set_evict_fail"; flag: boolean }
  | { op: "set_emit_yield"; flag: boolean }
  | { op: "race_flush_close"; key: "k1" | "k2" }
  | { op: "race_double_evict_same_key"; key: "k3"; delta: string };

interface CoalReply {
  ok: boolean;
}

interface CoalEmitRecord {
  key: string;
  len: number;
  utf8Valid: boolean;
}

interface CoalStreamSnap {
  key: string;
  len: number;
  observedBytes: number;
  emittedBytes: number;
  utf8Valid: boolean;
}

interface CoalSnap {
  closed: boolean;
  hasTimer: boolean;
  emitFail: boolean;
  evictFail: boolean;
  emitYield: boolean;
  streams: CoalStreamSnap[];
  totalRetained: number;
  lastEmits: CoalEmitRecord[];
  emittedAfterClose: number;
  obsRegressions: number;
  maxRetainedCap: number;
  maxTotalCap: number;
  maxStreamsCap: number;
}

interface CoalState {
  lastStep: number;
  roundOps: string[];
  roundKeys: string[];
  unprotectedBefore: string[];
  closedBefore: boolean;
}

const coalHost = createGoHost<CoalAct, CoalReply, CoalSnap>("journal_coalescer");
const COAL_DELTAS = [
  "hello-world!",
  "你好世界测试文本",
  "🚀🔥🎉✨🌟",
  "aaaaaaaaaaaaaaaaaaaaaaaaaaaa",
];

export const journalCoalescerTest = test<CoalAct, CoalState, { coal: typeof coalHost }>({
  id: "journal-delta-coalescer",
  description:
    "Verify DeltaCoalescer UTF-8 truncation, byte/stream caps, backpressure, and flush/close/evict races",
  maxSteps: 12,
  concurrency: 3,
  bug: "skip-flush",
  hosts: { coal: coalHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
    roundKeys: [],
    unprotectedBefore: [],
    closedBefore: false,
  }),
  choices(w): Choice<CoalAct>[] {
    const s = w.snapshots.coal;
    const out: Choice<CoalAct>[] = [
      choice<CoalAct>({ op: "append", key: "k1", delta: COAL_DELTAS[0] }, 3),
      choice<CoalAct>({ op: "append", key: "k2", delta: COAL_DELTAS[1] }, 3),
      choice<CoalAct>({ op: "append", key: "k3", delta: COAL_DELTAS[2] }, 3),
      choice<CoalAct>({ op: "append", key: "k3", delta: COAL_DELTAS[3] }, 2),
      choice<CoalAct>({ op: "append", key: "p0", delta: COAL_DELTAS[1] }, 2),
      choice<CoalAct>({ op: "flush", key: "k1" }, 2),
      choice<CoalAct>({ op: "flush", key: "k2" }, 1),
      choice<CoalAct>({ op: "flush_all" }, 2),
      choice<CoalAct>({ op: "forget", key: "k1" }, 1),
      choice<CoalAct>({ op: "forget", key: "k2" }, 1),
      choice<CoalAct>({ op: "set_emit_fail", flag: !s.emitFail }, 1),
      choice<CoalAct>({ op: "set_evict_fail", flag: !s.evictFail }, 1),
      choice<CoalAct>({ op: "set_emit_yield", flag: !s.emitYield }, 2),
      choice<CoalAct>({ op: "close" }, 1),
    ];
    if (s.hasTimer) {
      out.push(choice<CoalAct>({ op: "fire_timer" }, 2));
    }
    const unprotected = s.streams.filter((st) => st.key !== "p0");
    if (!s.closed && unprotected.some((st) => st.key === "k1" && st.emittedBytes < st.observedBytes) && !s.emitFail) {
      out.push(choice<CoalAct>({ op: "race_flush_close", key: "k1" }, 2));
    }
    if (!s.closed && unprotected.length === s.maxStreamsCap && !unprotected.some((st) => st.key === "k3") && !s.evictFail) {
      out.push(choice<CoalAct>({ op: "race_double_evict_same_key", key: "k3", delta: COAL_DELTAS[0] }, 2));
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      w.state.roundKeys = [];
      w.state.closedBefore = w.snapshots.coal.closed;
      w.state.unprotectedBefore = w.snapshots.coal.streams
        .filter((st) => st.key !== "p0")
        .map((st) => st.key);
    }
    w.state.roundOps.push(a.op);
    if ("key" in a && a.key) {
      w.state.roundKeys.push(a.key);
    }
    w.hosts.coal.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as CoalReply;
    if (sent.action.op === "append" && w.state.closedBefore) {
      assert(!r.ok, "closed-rejects-append", "Append succeeded after Close()");
    }
    if (
      sent.action.op === "flush_all" &&
      r.ok &&
      !w.state.roundOps.includes("append") &&
      !w.state.roundOps.includes("race_double_evict_same_key") &&
      !w.state.roundOps.includes("race_flush_close") &&
      !w.state.roundOps.includes("close") &&
      !w.state.roundOps.includes("forget")
    ) {
      for (const st of w.snapshots.coal.streams) {
        assert(
          st.emittedBytes >= st.observedBytes,
          "flush-all-emits-all-dirty",
          `stream ${st.key} still dirty after FlushAll()=true`,
        );
      }
    }
  },
  check(w) {
    const s = w.snapshots.coal;
    assert(s.obsRegressions === 0, "observed-bytes-monotonic", `obsRegressions=${s.obsRegressions}`);
    if (s.emittedAfterClose > 0) {
      knownBug("AUDIT-DC-1-no-emit-after-close", { issue: "tear-audit-2026-12-18" });
    }
    assert(s.emittedAfterClose === 0, "no-emit-after-close", `emittedAfterClose=${s.emittedAfterClose}`);
    assert(
      s.totalRetained <= s.maxTotalCap,
      "total-bytes-within-cap",
      `totalRetained=${s.totalRetained} > ${s.maxTotalCap}`,
    );
    const unprotected = s.streams.filter((st) => st.key !== "p0");
    assert(
      unprotected.length <= s.maxStreamsCap,
      "evictable-streams-within-cap",
      `unprotected=${unprotected.length} > ${s.maxStreamsCap}`,
    );
    for (const em of s.lastEmits) {
      assert(em.utf8Valid, "emit-valid-utf8", `invalid UTF-8 for ${em.key}`);
      assert(em.len <= s.maxRetainedCap, "emit-within-stream-cap", `len=${em.len} > ${s.maxRetainedCap}`);
    }
    for (const st of s.streams) {
      assert(st.utf8Valid, "retained-valid-utf8", `invalid UTF-8 for ${st.key}`);
      assert(st.len <= s.maxRetainedCap, "retained-within-stream-cap", `len=${st.len} > ${s.maxRetainedCap}`);
    }
    const sameNewKeyConcurrent =
      (w.state.roundOps.includes("race_double_evict_same_key") &&
        !w.state.roundOps.includes("close") &&
        !w.state.roundOps.includes("forget")) ||
      (w.state.roundOps.length >= 2 &&
        w.state.roundOps.every((op) => op === "append") &&
        new Set(w.state.roundKeys).size === 1 &&
        w.state.roundKeys[0] !== "p0" &&
        w.state.unprotectedBefore.length === s.maxStreamsCap &&
        !w.state.unprotectedBefore.includes(w.state.roundKeys[0]) &&
        !s.closed &&
        !s.evictFail);
    if (sameNewKeyConcurrent && !s.closed && !s.evictFail) {
      if (unprotected.length !== s.maxStreamsCap) {
        knownBug("AUDIT-DC-2-no-double-evict-same-key", { issue: "tear-audit-2026-12-18" });
      }
      assert(
        unprotected.length === s.maxStreamsCap,
        "no-double-evict-on-concurrent-same-key-append",
        `over-evicted unprotected streams to ${unprotected.length}`,
      );
    }
  },
});

type ScopeKey = "s1" | "s2" | "s3" | "s4";
type AgentKind = "codex" | "antigravity" | "claude";

type CatAct =
  | {
      op: "get_or_probe";
      scopeKey: ScopeKey;
      agentKind: AgentKind;
      stamp: "stA" | "stB";
      outcome:
        | "ok_rich"
        | "ok_short"
        | "ok_new"
        | "offline_fallback"
        | "err_transient"
        | "err_unavail"
        | "unavail_nil_err";
    }
  | { op: "merge_live"; scopeKey: ScopeKey; agentKind: AgentKind; stamp: "" | "stA" | "stB"; emptyLive: boolean }
  | { op: "advance_clock"; advanceSec: number }
  | { op: "reopen_service" }
  | { op: "race_leader_cancel_before_persist"; scopeKey: ScopeKey; agentKind: AgentKind; stamp: "stA" | "stB" }
  | { op: "race_merge_live_vs_unavail"; scopeKey: ScopeKey; agentKind: AgentKind; stamp: "stA" | "stB" }
  | { op: "race_superseded_returns_stale"; scopeKey: ScopeKey; agentKind: AgentKind }
  | { op: "check_input_stamp" };

interface CatReply {
  ok: boolean;
  error?: string;
  status?: string;
  inputStamp?: string;
  modelIds?: string[];
  offlineFallback?: boolean;
  unavailableReason?: string;
  probed?: boolean;
  followerErr?: string;
}

interface CatRowSnap {
  scopeKey: string;
  inputStamp: string;
  status: string;
  modelIds: string[];
  offlineFallback: boolean;
}

interface CatSnap {
  sqliteCount: number;
  maxPersisted: number;
  rows: CatRowSnap[];
}

interface CatState {
  lastStep: number;
  roundOps: string[];
  rowsBefore: Record<string, CatRowSnap>;
}

const catHost = createGoHost<CatAct, CatReply, CatSnap>("catalog_service");

export const catalogServiceTest = test<CatAct, CatState, { cat: typeof catHost }>({
  id: "catalog-service-audit",
  description:
    "Verify model catalog LRU persistence, volatile expiry, offlineFallback, MergeLiveModels, and flight races",
  maxSteps: 12,
  concurrency: 2,
  bug: "force-empty-stamp",
  hosts: { cat: catHost },
  state: () => ({ lastStep: -1, roundOps: [], rowsBefore: {} }),
  choices(w): Choice<CatAct>[] {
    const s = w.snapshots.cat;
    const out: Choice<CatAct>[] = [
      choice<CatAct>({ op: "get_or_probe", scopeKey: "s1", agentKind: "codex", stamp: "stA", outcome: "ok_rich" }, 3),
      choice<CatAct>(
        { op: "get_or_probe", scopeKey: "s1", agentKind: "codex", stamp: "stA", outcome: "offline_fallback" },
        2,
      ),
      choice<CatAct>(
        { op: "get_or_probe", scopeKey: "s1", agentKind: "codex", stamp: "stA", outcome: "err_transient" },
        2,
      ),
      choice<CatAct>({ op: "get_or_probe", scopeKey: "s1", agentKind: "codex", stamp: "stB", outcome: "ok_new" }, 2),
      choice<CatAct>(
        { op: "get_or_probe", scopeKey: "s2", agentKind: "antigravity", stamp: "stA", outcome: "ok_rich" },
        2,
      ),
      choice<CatAct>(
        { op: "get_or_probe", scopeKey: "s2", agentKind: "antigravity", stamp: "stA", outcome: "ok_short" },
        2,
      ),
      choice<CatAct>(
        { op: "get_or_probe", scopeKey: "s3", agentKind: "claude", stamp: "stA", outcome: "err_unavail" },
        2,
      ),
      choice<CatAct>(
        { op: "get_or_probe", scopeKey: "s4", agentKind: "claude", stamp: "stA", outcome: "unavail_nil_err" },
        2,
      ),
      choice<CatAct>({ op: "merge_live", scopeKey: "s1", agentKind: "codex", stamp: "stB", emptyLive: false }, 2),
      choice<CatAct>({ op: "merge_live", scopeKey: "s3", agentKind: "claude", stamp: "stA", emptyLive: false }, 2),
      choice<CatAct>({ op: "merge_live", scopeKey: "s4", agentKind: "claude", stamp: "stA", emptyLive: false }, 2),
      choice<CatAct>({ op: "advance_clock", advanceSec: 35 }, 1),
      choice<CatAct>({ op: "advance_clock", advanceSec: 960 }, 2),
      choice<CatAct>({ op: "advance_clock", advanceSec: 25200 }, 1),
      choice<CatAct>({ op: "reopen_service" }, 1),
      choice<CatAct>({ op: "race_leader_cancel_before_persist", scopeKey: "s1", agentKind: "codex", stamp: "stA" }, 1),
      choice<CatAct>({ op: "race_merge_live_vs_unavail", scopeKey: "s1", agentKind: "codex", stamp: "stA" }, 1),
      choice<CatAct>({ op: "check_input_stamp" }, 1),
    ];
    if (s.rows.some((r) => r.scopeKey === "s1" && r.status === "error")) {
      out.push(choice<CatAct>({ op: "race_superseded_returns_stale", scopeKey: "s1", agentKind: "codex" }, 10));
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      w.state.rowsBefore = {};
      for (const r of w.snapshots.cat.rows) {
        w.state.rowsBefore[r.scopeKey] = r;
      }
    }
    w.state.roundOps.push(a.op);
    w.hosts.cat.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as CatReply;
    const single = w.state.roundOps.length === 1;

    if (sent.action.op === "check_input_stamp") {
      assert(r.ok, "input-stamp-deterministic-and-sensitive", r.error ?? "input stamp failed");
    }
    if (sent.action.op === "get_or_probe" && sent.action.outcome === "err_unavail" && r.probed && single) {
      if (r.unavailableReason !== "signedOut") {
        knownBug("AUDIT-CAT-2-err-probe-unavailable-preserves-reason", { issue: "tear-audit-2026-12-18" });
      }
      assert(
        r.unavailableReason === "signedOut",
        "err-probe-unavailable-preserves-reason",
        `got unavailableReason=${JSON.stringify(r.unavailableReason)}`,
      );
    }
    if (sent.action.op === "race_leader_cancel_before_persist" && single) {
      if (!r.ok || r.followerErr) {
        knownBug("AUDIT-CAT-1-leader-cancel-must-not-fail-follower", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.ok && !r.followerErr, "leader-cancel-before-persist-must-not-fail-follower", r.followerErr ?? "");
    }
    if (sent.action.op === "race_merge_live_vs_unavail" && single) {
      if (r.status !== "unavailable") {
        knownBug("AUDIT-CAT-3-merge-live-must-not-drop-unavailable", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.status === "unavailable", "concurrent-merge-live-must-not-drop-probe-unavailable", `got ${r.status}`);
    }
    if (sent.action.op === "race_superseded_returns_stale" && single) {
      if (r.status === "error") {
        knownBug("AUDIT-CAT-5-superseded-probe-must-not-return-stale-error", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.status !== "error", "superseded-successful-probe-must-not-return-stale-error", "stale error");
    }
    if (sent.action.op === "get_or_probe" && single && r.ok) {
      assert(
        r.inputStamp === sent.action.stamp,
        "returned-entry-matches-requested-stamp",
        `expected inputStamp=${sent.action.stamp}, got ${r.inputStamp}`,
      );
    }
    if (sent.action.op === "merge_live" && !sent.action.emptyLive && single) {
      const before = w.state.rowsBefore[sent.action.scopeKey];
      if (before && before.status === "unavailable") {
        assert(
          r.status === "unavailable",
          "merge-live-must-not-overwrite-unavailable",
          `MergeLiveModels overwrote unavailable status to ${r.status}`,
        );
      }
      if (
        before &&
        before.status === "ready" &&
        sent.action.stamp !== "" &&
        before.inputStamp !== "" &&
        before.inputStamp !== sent.action.stamp &&
        before.modelIds.includes("m1")
      ) {
        if (r.inputStamp === sent.action.stamp && (r.modelIds ?? []).includes("m1")) {
          knownBug("AUDIT-CAT-4-merge-live-stale-models-under-new-stamp", { issue: "tear-audit-2026-12-18" });
        }
        assert(
          !(r.inputStamp === sent.action.stamp && (r.modelIds ?? []).includes("m1")),
          "merge-live-must-not-stamp-old-models-under-new-stamp",
          "MergeLiveModels carried stale models into new stamp",
        );
      }
    }
    if (sent.action.op === "get_or_probe" && sent.action.outcome === "offline_fallback" && single && r.ok) {
      const before = w.state.rowsBefore[sent.action.scopeKey];
      if (before && before.status === "ready" && !before.offlineFallback && before.modelIds.length >= 2) {
        assert(
          !r.offlineFallback && (r.modelIds?.length ?? 0) >= before.modelIds.length,
          "offline-fallback-preserves-verified-models",
          "offlineFallback overwrote verified models",
        );
      }
    }
  },
  check(w) {
    const s = w.snapshots.cat;
    assert(
      s.sqliteCount <= s.maxPersisted,
      "sqlite-lru-within-cap",
      `SQLite catalog rows=${s.sqliteCount} > ${s.maxPersisted}`,
    );
  },
});

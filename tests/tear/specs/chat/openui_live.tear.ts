import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Outcome =
  | "running"
  | "starting"
  | "live"
  | "idle"
  | "stopped"
  | "idle_grace"
  | "paused"
  | "error"
  | "wsl_stopped"
  | "stale"
  | "finished"
  | "exited"
  | "rpc_error";

type LiveAct =
  | { op: "init_doc"; docKind: string; mount: boolean }
  | { op: "mount" }
  | { op: "unmount" }
  | { op: "sync_doc"; docKind: string }
  | { op: "refresh_all_now"; viaButton?: boolean }
  | { op: "refresh_active_polling" }
  | { op: "refresh_query_async"; queryId: string }
  | { op: "dispatch_run"; queryId: string; viaButton?: boolean }
  | { op: "set_paused"; paused: boolean }
  | { op: "set_host_paused"; paused: boolean }
  | {
      op: "set_policy";
      minRefresh?: number;
      idleSlowdown?: number;
      autoPause?: boolean;
      maxPolling?: number;
    }
  | { op: "set_state"; varName: string; value: string }
  | { op: "advance_timers"; seconds: number }
  | { op: "cancel_in_flight" }
  | { op: "set_ignore_cancel"; ignore: boolean }
  | {
      op: "resolve_call";
      which: "oldest" | "newest";
      outcome: Outcome;
      val: number;
      target?: string;
      updatedAt?: string;
    }
  | {
      op: "hot_swap_snapshot";
      order: "import_before_sync" | "sync_before_import" | "import_into_mounted";
      mountAfter: boolean;
      withWidgetClick?: boolean;
    };

interface CallRecord {
  id: number;
  tool: string;
  feedId: string;
  filter?: string;
  target?: string;
  forced: boolean;
  ignoreCancel: boolean;
  cancelled: boolean;
  resolved: boolean;
  outcome?: string;
  origin?: string;
}

interface LiveSummaryDTO {
  status: string;
  intervalSec: number;
  lastUpdated: string;
  errorCount: number;
  activeCount: number;
  paused: boolean;
}

interface LiveSnap {
  mounted: boolean;
  docKind: string;
  userPaused: boolean;
  hostPaused: boolean;
  policy: {
    MinRefreshSeconds: number;
    IdleSlowdownSeconds: number;
    AutoPauseInactive: boolean;
    MaxPollingQueries: number;
  };
  summary: LiveSummaryDTO;
  effectiveSecs: Record<string, number>;
  effectiveOk: Record<string, boolean>;
  queryLoading: string[];
  queryErrorCodes: Record<string, string>;
  pendingIds: number[];
  pendingFeedIds: Record<number, string>;
  pendingCancelled: Record<number, boolean>;
  totalCalls: number;
  timerCount: number;
  nextTimerSec: number;
  statusStripText: string;
  pauseButtonText: string;
  rootText: string;
  reactiveErrors: number;
  filterState: string;
  queryRev: number;
}

interface LiveReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  startedCalls?: CallRecord[];
  resolvedCall?: CallRecord;
  queryRevBefore?: number;
  queryRevAfter?: number;
  callsBefore?: number;
  callsAfter?: number;
  callsDuringSync?: number;
  callsDuringImport?: number;
  prevDocKind?: string;
  snapshotPreserved?: boolean;
  snapshotDiff?: string;
  deadlocked?: boolean;
  snap: LiveSnap;
}

function checkStripConsistency(snap: LiveSnap, prefix: string) {
  if (!snap.mounted || snap.docKind === "no_query") return;
  const effPaused = snap.userPaused || (snap.policy.AutoPauseInactive && snap.hostPaused);
  const strip = snap.statusStripText;
  assert(strip.length > 0, `${prefix}-strip-present`, "mounted polling doc has empty status strip");
  if (effPaused) {
    assert(strip.startsWith("Paused"), `${prefix}-strip-paused`, `expected Paused strip, got ${strip}`);
    assert(!strip.includes("s ·") && !/\d+s$/.test(strip), `${prefix}-strip-paused-no-interval`, `paused strip leaked interval: ${strip}`);
    if (!snap.userPaused) {
      assert(snap.pauseButtonText === "", `${prefix}-host-paused-no-contradictory-pause-btn`, `hostPaused strip showed ${snap.pauseButtonText}`);
    }
  } else {
    switch (snap.summary.status) {
      case "error":
        assert(strip.startsWith("Refresh error"), `${prefix}-strip-error`, `expected Refresh error strip, got ${strip}`);
        break;
      case "finished":
        assert(strip.startsWith("Finished"), `${prefix}-strip-finished`, `expected Finished strip, got ${strip}`);
        assert(!/\d+s/.test(strip), `${prefix}-strip-finished-no-interval`, `finished strip leaked interval: ${strip}`);
        break;
      case "stopped":
        assert(strip.startsWith("Idle"), `${prefix}-strip-stopped`, `expected Idle strip for stopped, got ${strip}`);
        assert(!/\d+s/.test(strip), `${prefix}-strip-stopped-no-interval`, `stopped strip leaked interval: ${strip}`);
        break;
      case "live":
      case "idle":
        assert(strip.startsWith("Live"), `${prefix}-strip-live`, `expected Live strip, got ${strip}`);
        break;
    }
  }
}

const forcedHost = createGoHost<LiveAct, LiveReply, LiveSnap>("openui_live");

export const openuiLiveForcedRefreshTest = test<
  LiveAct,
  { step: number },
  { rt: typeof forcedHost }
>({
  id: "openui-live-forced-refresh",
  description: "Verify WithForcedRefresh propagation on RefreshAllNowAsync (including dep chains), @Run mounted/unmounted, and stale timer guard",
  maxSteps: 14,
  concurrency: 3,
  hosts: { rt: forcedHost },
  cover: { "forced-child-seen": 5, "unmounted-run-seen": 5 },
  state: () => ({ step: 0 }),
  choices(w): Choice<LiveAct>[] {
    const snap = w.snapshots.rt;
    if (w.state.step === 0) {
      return [
        choice<LiveAct>({ op: "init_doc", docKind: "dep_chain", mount: true }, 3),
        choice<LiveAct>({ op: "init_doc", docKind: "single", mount: false }, 2),
      ];
    }
    const qid = snap?.docKind === "dep_chain" ? "m1" : "m";
    const out: Choice<LiveAct>[] = [
      choice<LiveAct>({ op: "refresh_all_now", viaButton: false }, 3),
      choice<LiveAct>({ op: "dispatch_run", queryId: qid, viaButton: false }, 3),
      choice<LiveAct>({ op: "refresh_active_polling" }, 2),
      choice<LiveAct>({ op: "advance_timers", seconds: 3 }, 2),
    ];
    if (snap && snap.pendingIds.length > 0) {
      out.push(
        choice<LiveAct>(
          {
            op: "resolve_call",
            which: "oldest",
            outcome: "running",
            val: w.state.step + 1,
            target: `t${w.state.step + 1}`,
            updatedAt: `10:00:${String((w.state.step % 50) + 10)}`,
          },
          6,
        ),
      );
    }
    return out;
  },
  act(w, a) {
    w.state.step += 1;
    w.hosts.rt.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as LiveReply;
    const a = sent.action;
    assert(!r.panicked, "forced-no-panic", `${a.op} panicked: ${r.panic ?? ""}`);
    assert(r.snap.reactiveErrors === 0, "forced-no-reactive-err", `reactiveErrors=${r.snap.reactiveErrors}`);
    if (a.op === "refresh_all_now" || a.op === "dispatch_run") {
      for (const c of r.startedCalls ?? []) {
        if (c.origin === a.op) {
          assert(c.forced, "forced-action-must-set-forced", `${a.op} call #${c.id} (${c.feedId}) had forced=false`);
        }
      }
    }
    if (a.op === "refresh_active_polling" || a.op === "advance_timers") {
      for (const c of r.startedCalls ?? []) {
        if (c.origin === a.op || c.origin === "timer_tick") {
          assert(!c.forced, "bg-poll-must-not-force", `${a.op} call #${c.id} (${c.feedId}) had forced=true`);
        }
      }
    }
    if (a.op === "resolve_call" && r.resolvedCall) {
      const rc = r.resolvedCall;
      if (rc.feedId === "feed-parent" && rc.forced) {
        for (const c of r.startedCalls ?? []) {
          if (c.feedId === "feed-child") {
            assert(c.forced, "dep-child-inherits-forced", `child call #${c.id} lost IsForcedRefresh`);
          }
        }
      }
      if (rc.forced && rc.feedId === "feed-1") {
        const dupBg = (r.startedCalls ?? []).some((c) => c.origin === "resolve_followup" && !c.forced);
        assert(!dupBg, "stale-timer-no-dup-bg-poll", `forced call #${rc.id} followed by duplicate bg poll`);
      }
    }
  },
  check(w) {
    const snap = w.snapshots.rt;
    if (!snap) return;
    checkStripConsistency(snap, "forced");
    if (snap.docKind === "dep_chain" && snap.queryRev >= 2) {
      w.collect("forced-child-seen");
    }
    if (!snap.mounted && snap.totalCalls >= 2) {
      w.collect("unmounted-run-seen");
    }
  },
});

const statusBackoffHost = createGoHost<LiveAct, LiveReply, LiveSnap>("openui_live");

export const openuiLiveStatusBackoffTest = test<
  LiveAct,
  { step: number },
  { rt: typeof statusBackoffHost }
>({
  id: "openui-live-status-backoff-races",
  description: "Verify stale/error/wsl_stopped status classification, error payload backoff, stale-arg and source-update rejection",
  maxSteps: 16,
  concurrency: 3,
  hosts: { rt: statusBackoffHost },
  cover: { "error-backoff-seen": 5, "stale-classified": 5, "source-swap-seen": 5 },
  state: () => ({ step: 0 }),
  choices(w): Choice<LiveAct>[] {
    const snap = w.snapshots.rt;
    if (w.state.step === 0) {
      return [choice<LiveAct>({ op: "init_doc", docKind: "single", mount: true }, 1)];
    }
    const out: Choice<LiveAct>[] = [
      choice<LiveAct>({ op: "set_state", varName: "$filter", value: "B" }, 2),
      choice<LiveAct>({ op: "set_state", varName: "$filter", value: "A" }, 2),
      choice<LiveAct>({ op: "sync_doc", docKind: "single_alt" }, 2),
      choice<LiveAct>({ op: "sync_doc", docKind: "single" }, 2),
      choice<LiveAct>({ op: "sync_doc", docKind: "no_query" }, 1),
      choice<LiveAct>({ op: "refresh_query_async", queryId: "m" }, 2),
      choice<LiveAct>({ op: "refresh_all_now", viaButton: false }, 2),
      choice<LiveAct>({ op: "set_ignore_cancel", ignore: true }, 1),
      choice<LiveAct>({ op: "set_ignore_cancel", ignore: false }, 1),
      choice<LiveAct>({ op: "cancel_in_flight" }, 1),
    ];
    if (snap && snap.pendingIds.length > 0) {
      const outcomes: Outcome[] = ["error", "wsl_stopped", "stale", "stopped", "idle_grace", "running", "finished", "rpc_error"];
      const oc = outcomes[w.state.step % outcomes.length]!;
      out.push(
        choice<LiveAct>({ op: "resolve_call", which: "oldest", outcome: oc, val: w.state.step + 1, updatedAt: "10:02:01" }, 5),
        choice<LiveAct>({ op: "resolve_call", which: "oldest", outcome: "error", val: w.state.step + 2, updatedAt: "10:02:02" }, 3),
        choice<LiveAct>({ op: "resolve_call", which: "oldest", outcome: "stale", val: w.state.step + 3, updatedAt: "10:02:03" }, 3),
      );
    }
    return out;
  },
  act(w, a) {
    w.state.step += 1;
    w.hosts.rt.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as LiveReply;
    const a = sent.action;
    assert(!r.panicked, "status-no-panic", `${a.op} panicked: ${r.panic ?? ""}`);
    assert(r.snap.reactiveErrors === 0, "status-no-reactive-err", `reactiveErrors=${r.snap.reactiveErrors}`);

    if (a.op === "resolve_call" && r.resolvedCall) {
      const c = r.resolvedCall;
      const revChanged = (r.queryRevAfter ?? 0) > (r.queryRevBefore ?? 0);
      if (c.cancelled) {
        assert(!revChanged, "cancelled-response-rejected", `cancelled call #${c.id} mutated QueryRev`);
      } else {
        if (c.filter && r.snap.filterState && c.filter !== r.snap.filterState) {
          assert(!revChanged, "stale-filter-rejected", `stale filter=${c.filter} committed under $filter=${r.snap.filterState}`);
        }
        const expectedFeed = r.snap.docKind === "single" ? "feed-1" : r.snap.docKind === "single_alt" ? "feed-2" : "";
        if (expectedFeed && c.feedId && c.feedId !== expectedFeed) {
          assert(!revChanged, "stale-feed-rejected", `stale ${c.feedId} committed under ${r.snap.docKind}`);
        }
        if (revChanged && (a.outcome === "error" || a.outcome === "wsl_stopped" || a.outcome === "rpc_error")) {
          const base = Math.max(3, r.snap.policy.MinRefreshSeconds);
          const eff = r.snap.effectiveSecs["m"] ?? 0;
          assert(eff > base, "error-payload-must-backoff", `outcome=${a.outcome} eff=${eff} <= base=${base}`);
        }
        if (revChanged && a.outcome === "stale") {
          assert(r.snap.summary.status !== "live", "stale-not-live", `status='stale' classified as live`);
        }
        if (revChanged && (a.outcome === "stopped" || a.outcome === "idle_grace") && r.snap.policy.IdleSlowdownSeconds > 0) {
          assert((r.snap.effectiveSecs["m"] ?? 0) >= 15, "stopped-must-slowdown", `stopped eff=${r.snap.effectiveSecs["m"]}`);
        }
      }
    }
    if (a.op === "sync_doc" && a.docKind === "single_alt" && r.prevDocKind !== a.docKind && r.snap.pendingIds.length > 0) {
      assert(r.snap.summary.status !== "finished", "source-update-no-stale-finished", "single_alt leaked finished status");
    }
  },
  check(w) {
    const snap = w.snapshots.rt;
    if (!snap) return;
    checkStripConsistency(snap, "status");
    if (snap.summary.status === "error" && (snap.effectiveSecs["m"] ?? 0) > 3) {
      w.collect("error-backoff-seen");
    }
    if (snap.rootText.includes("S:stale") && snap.summary.status === "stopped") {
      w.collect("stale-classified");
    }
    if (snap.docKind === "single_alt") {
      w.collect("source-swap-seen");
    }
  },
});

const pauseSnapHost = createGoHost<LiveAct, LiveReply, LiveSnap>("openui_live");

export const openuiLivePauseHotswapTest = test<
  LiveAct,
  { step: number },
  { rt: typeof pauseSnapHost }
>({
  id: "openui-live-pause-hotswap-multi",
  description: "Verify pause enforcement, paused RuntimeSnapshot hot-swap, widget state preservation, HostPaused, and multi-query mixed statuses",
  maxSteps: 16,
  concurrency: 3,
  hosts: { rt: pauseSnapHost },
  cover: { "paused-hotswap-seen": 5, "host-paused-seen": 5, "multi-mixed-seen": 5 },
  state: () => ({ step: 0 }),
  choices(w): Choice<LiveAct>[] {
    const snap = w.snapshots.rt;
    if (w.state.step === 0) {
      return [
        choice<LiveAct>({ op: "init_doc", docKind: "with_widget", mount: true }, 2),
        choice<LiveAct>({ op: "init_doc", docKind: "multi", mount: true }, 2),
      ];
    }
    const out: Choice<LiveAct>[] = [
      choice<LiveAct>({ op: "set_paused", paused: true }, 3),
      choice<LiveAct>({ op: "set_paused", paused: false }, 2),
      choice<LiveAct>({ op: "set_host_paused", paused: true }, 2),
      choice<LiveAct>({ op: "set_host_paused", paused: false }, 2),
      choice<LiveAct>({ op: "set_state", varName: "$filter", value: "B" }, 2),
      choice<LiveAct>({ op: "refresh_active_polling" }, 3),
      choice<LiveAct>({ op: "set_policy", minRefresh: 1, idleSlowdown: 30, autoPause: true, maxPolling: 8 }, 1),
      choice<LiveAct>({ op: "set_policy", minRefresh: 2, idleSlowdown: 0, autoPause: false, maxPolling: 1 }, 1),
      choice<LiveAct>({ op: "hot_swap_snapshot", order: "import_before_sync", mountAfter: true, withWidgetClick: true }, 2),
      choice<LiveAct>({ op: "hot_swap_snapshot", order: "sync_before_import", mountAfter: true, withWidgetClick: true }, 2),
      choice<LiveAct>({ op: "hot_swap_snapshot", order: "import_into_mounted", mountAfter: true, withWidgetClick: true }, 2),
      choice<LiveAct>({ op: "unmount" }, 1),
      choice<LiveAct>({ op: "mount" }, 2),
    ];
    if (snap && snap.pendingIds.length > 0) {
      const outcomes: Outcome[] = ["running", "stopped", "idle", "error", "wsl_stopped", "finished", "rpc_error"];
      const oc = outcomes[w.state.step % outcomes.length]!;
      out.push(
        choice<LiveAct>({ op: "resolve_call", which: "oldest", outcome: oc, val: w.state.step + 1, updatedAt: "10:05:01" }, 4),
        choice<LiveAct>({ op: "resolve_call", which: "newest", outcome: "running", val: w.state.step + 2, updatedAt: "10:05:02" }, 3),
      );
    }
    return out;
  },
  act(w, a) {
    w.state.step += 1;
    w.hosts.rt.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as LiveReply;
    const a = sent.action;
    assert(!r.panicked, "pause-no-panic", `${a.op} panicked: ${r.panic ?? ""}`);
    assert(!r.deadlocked, "pause-no-deadlock", r.error ?? "deadlock");
    assert(r.snap.reactiveErrors === 0, "pause-no-reactive-err", `reactiveErrors=${r.snap.reactiveErrors}`);

    if (a.op === "refresh_active_polling" && r.snap.userPaused) {
      const ownCalls = (r.startedCalls ?? []).filter((c) => c.origin === "refresh_active_polling");
      assert(ownCalls.length === 0, "paused-blocks-active-polling", `RefreshActivePollingAsync fired ${ownCalls.length} calls while paused`);
    }
    if (a.op === "hot_swap_snapshot") {
      assert(r.snapshotPreserved === true, "snapshot-preserved", r.snapshotDiff ?? "");
      if (r.snap.userPaused && a.order === "import_before_sync") {
        assert((r.callsDuringSync ?? 0) === 0, "paused-sync-no-poll", `paused SyncDocument fired ${r.callsDuringSync} polls`);
      }
      if (r.snap.userPaused && a.order === "sync_before_import") {
        assert((r.callsDuringImport ?? 0) === 0, "paused-import-no-poll", `paused ImportRuntimeSnapshot fired ${r.callsDuringImport} polls`);
      }
    }
  },
  check(w) {
    const snap = w.snapshots.rt;
    if (!snap) return;
    assert(snap.reactiveErrors === 0, "pause-check-no-reactive-err", `reactiveErrors=${snap.reactiveErrors}`);
    assert(snap.summary.activeCount <= snap.policy.MaxPollingQueries, "active-count-within-cap", "activeCount exceeded cap");
    expect(snap.summary.paused, "summary-paused-sync").toEqual(snap.userPaused);
    if (snap.userPaused) {
      expect(snap.summary.status, "paused-summary-status").toEqual("paused");
      expect(snap.summary.activeCount, "paused-summary-active-zero").toEqual(0);
    }
    if (snap.mounted && (snap.userPaused || (snap.policy.AutoPauseInactive && snap.hostPaused))) {
      expect(snap.timerCount, "paused-zero-timers").toEqual(0);
    }
    checkStripConsistency(snap, "pause");
    if (snap.userPaused && snap.docKind === "with_widget") {
      w.collect("paused-hotswap-seen");
    }
    if (snap.hostPaused && snap.policy.AutoPauseInactive && snap.mounted) {
      w.collect("host-paused-seen");
    }
    if (snap.docKind === "multi" && snap.queryRev >= 2) {
      w.collect("multi-mixed-seen");
    }
  },
});

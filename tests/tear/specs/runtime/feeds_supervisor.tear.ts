import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | {
      op: "register";
      feedId: string;
      slug: string;
      scope: "canvas" | "board";
      surfaceId: string;
      ownerSessionId?: string;
      mode: "rpc" | "pull";
      workerMode: string;
      tag: string;
      envId?: string;
      intervalMs?: number;
    }
  | { op: "unregister"; feedId: string; callerSessionId: string }
  | {
      op: "acquire_lease";
      clientId: string;
      leaseKind: "owner" | "consumer";
      ownerId: string;
      feedId: string;
    }
  | {
      op: "release_lease";
      clientId: string;
      leaseKind: "owner" | "consumer";
      ownerId: string;
      feedId: string;
      immediate: boolean;
    }
  | { op: "release_client"; clientId: string; immediateEphemeral: boolean }
  | { op: "release_session"; ownerSessionId: string }
  | { op: "remove_board"; boardId: string }
  | { op: "stop_feed"; feedId: string; callerSessionId: string }
  | { op: "read"; feedId: string; metricsFilter?: string[] }
  | { op: "refresh"; feedId: string; metricsFilter?: string[] }
  | { op: "bundle_roundtrip"; tag: string; bundleContent: string; keepBundle: boolean }
  | { op: "wait_ms"; waitMs: number }
  | { op: "close_supervisor" };

interface Reply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  rewrittenInDir?: boolean;
}

interface FeedSnap {
  id: string;
  scope: string;
  ownerSessionId?: string;
  mode: string;
  state: string;
  hasPid: boolean;
  leaseCount: number;
  specHash: string;
  lastSeq: number;
  lastError?: string;
}

interface WorkerSnap {
  specHash: string;
  state: string;
  hasPid: boolean;
  leaseCount: number;
  feedIds: string[];
}

interface Snap {
  closed: boolean;
  maxActiveWorkers: number;
  activeWorkerCount: number;
  statsActiveWorkers: number;
  statsActiveLeases: number;
  feeds: FeedSnap[];
  workers: WorkerSnap[];
  stoppedEventsByFeed: Record<string, number>;
  errorEventsByFeed: Record<string, number>;
  callbackLockDeadlock: boolean;
}

interface State {
  closed: boolean;
  canvasOwnedByA: boolean;
  sawCow: boolean;
  sawPull: boolean;
  sawBudgetFull: boolean;
  sawHijackDenied: boolean;
  m5Leased: boolean;
  m5Waited: boolean;
  lastStep: number;
  roundOps: string[];
}

const supHost = createGoHost<Act, Reply, Snap>("feeds_supervisor");

const FEEDS = [
  { id: "s:sess-a:m1", slug: "m1", scope: "canvas" as const, surface: "c1", owner: "sess-a" },
  { id: "s:sess-a:m2", slug: "m2", scope: "canvas" as const, surface: "c1", owner: "sess-a" },
  { id: "s:sess-b:m3", slug: "m3", scope: "canvas" as const, surface: "c2", owner: "sess-b" },
  { id: "b:board-1:m4", slug: "m4", scope: "board" as const, surface: "board-1", owner: "" },
  { id: "b:board-1:m5", slug: "m5", scope: "board" as const, surface: "board-1", owner: "" },
];

export default test<Act, State, { sup: typeof supHost }>({
  id: "feeds-supervisor-lifecycle",
  description: "Verify feeds.Supervisor leases, CoW migration, budget eviction, pull/RPC lifecycle, and close safety",
  maxSteps: 14,
  concurrency: 3,
  hosts: { sup: supHost },
  state: () => ({
    closed: false,
    canvasOwnedByA: false,
    sawCow: false,
    sawPull: false,
    sawBudgetFull: false,
    sawHijackDenied: false,
    m5Leased: false,
    m5Waited: false,
    lastStep: -1,
    roundOps: [],
  }),

  choices(w): Choice<Act>[] {
    if (w.state.closed) {
      return [
        choice<Act>({ op: "read", feedId: FEEDS[0].id }, 2),
        choice<Act>(
          { op: "acquire_lease", clientId: "cli-1", leaseKind: "owner", ownerId: "sess-a", feedId: FEEDS[0].id },
          2,
        ),
      ];
    }

    const out: Choice<Act>[] = [
      choice<Act>(
        {
          op: "register",
          feedId: FEEDS[0].id,
          slug: "m1",
          scope: "canvas",
          surfaceId: "c1",
          ownerSessionId: "sess-a",
          mode: "rpc",
          workerMode: "rpc_ok",
          tag: "pool",
          intervalMs: 400,
        },
        3,
      ),
      choice<Act>(
        {
          op: "register",
          feedId: FEEDS[0].id,
          slug: "m1",
          scope: "canvas",
          surfaceId: "c1",
          ownerSessionId: "sess-a",
          mode: "pull",
          workerMode: "pull_ok",
          tag: "pullA",
          intervalMs: 300,
        },
        3,
      ),
      choice<Act>(
        {
          op: "register",
          feedId: FEEDS[1].id,
          slug: "m2",
          scope: "canvas",
          surfaceId: "c1",
          ownerSessionId: "sess-a",
          mode: "rpc",
          workerMode: "rpc_ok",
          tag: "pool",
          intervalMs: 400,
        },
        2,
      ),
      choice<Act>(
        {
          op: "register",
          feedId: FEEDS[1].id,
          slug: "m2",
          scope: "canvas",
          surfaceId: "c1",
          ownerSessionId: "sess-a",
          mode: "rpc",
          workerMode: "rpc_oversized",
          tag: "split2",
          intervalMs: 400,
        },
        2,
      ),
      choice<Act>(
        {
          op: "register",
          feedId: FEEDS[2].id,
          slug: "m3",
          scope: "canvas",
          surfaceId: "c2",
          ownerSessionId: "sess-b",
          mode: "rpc",
          workerMode: "rpc_ok",
          tag: "wsl1",
          envId: "wsl:StoppedDistro",
          intervalMs: 400,
        },
        2,
      ),
      choice<Act>(
        {
          op: "register",
          feedId: FEEDS[3].id,
          slug: "m4",
          scope: "board",
          surfaceId: "board-1",
          ownerSessionId: "",
          mode: "rpc",
          workerMode: "rpc_ok",
          tag: "b4",
          intervalMs: 500,
        },
        2,
      ),
    ];

    const ids = w.snapshots.sup.feeds.map((f) => f.id);
    if (!ids.includes(FEEDS[4].id)) {
      out.push(
        choice<Act>(
          {
            op: "register",
            feedId: FEEDS[4].id,
            slug: "m5",
            scope: "board",
            surfaceId: "board-1",
            ownerSessionId: "",
            mode: "pull",
            workerMode: "pull_flaky",
            tag: "flaky5",
            intervalMs: 250,
          },
          6,
        ),
      );
    }
    if (ids.includes(FEEDS[0].id)) {
      out.push(
        choice<Act>(
          {
            op: "register",
            feedId: FEEDS[0].id,
            slug: "m1",
            scope: "board",
            surfaceId: "board-evil",
            ownerSessionId: "",
            mode: "rpc",
            workerMode: "rpc_ok",
            tag: "hijack",
            intervalMs: 500,
          },
          2,
        ),
      );
    }

    for (const id of ids) {
      const meta = FEEDS.find((x) => x.id === id) ?? FEEDS[0];
      const ownerId = meta.scope === "board" ? meta.surface : meta.owner;
      const acqWeight = id === FEEDS[4].id && !w.state.m5Leased ? 14 : 4;
      out.push(
        choice<Act>({ op: "acquire_lease", clientId: "cli-1", leaseKind: "owner", ownerId, feedId: id }, acqWeight),
        choice<Act>({ op: "acquire_lease", clientId: "cli-2", leaseKind: "consumer", ownerId: "sess-c", feedId: id }, 2),
        choice<Act>(
          { op: "release_lease", clientId: "cli-1", leaseKind: "owner", ownerId, feedId: id, immediate: false },
          3,
        ),
        choice<Act>(
          { op: "release_lease", clientId: "cli-1", leaseKind: "owner", ownerId, feedId: id, immediate: true },
          2,
        ),
        choice<Act>({ op: "stop_feed", feedId: id, callerSessionId: ownerId }, 2),
        choice<Act>({ op: "unregister", feedId: id, callerSessionId: meta.owner }, 1),
      );
      if (id !== FEEDS[4].id) {
        out.push(
          choice<Act>({ op: "read", feedId: id, metricsFilter: [" loss "] }, 2),
          choice<Act>({ op: "refresh", feedId: id }, 2),
        );
      }
    }

    out.push(
      choice<Act>({ op: "release_client", clientId: "cli-1", immediateEphemeral: false }, 2),
      choice<Act>({ op: "release_session", ownerSessionId: "sess-a" }, 1),
      choice<Act>({ op: "remove_board", boardId: "board-1" }, 1),
      choice<Act>({ op: "bundle_roundtrip", tag: "b1", bundleContent: "x=1\n", keepBundle: true }, 1),
      choice<Act>({ op: "wait_ms", waitMs: 65 }, 2),
      choice<Act>({ op: "close_supervisor" }, 1),
    );
    if (w.state.m5Leased && !w.state.m5Waited) {
      out.push(choice<Act>({ op: "wait_ms", waitMs: 560 }, 50));
    }

    return out;
  },

  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
    }
    w.state.roundOps.push(a.op);
    if (a.op === "register" && a.feedId === FEEDS[0].id && a.ownerSessionId === "sess-a") {
      if (w.state.canvasOwnedByA) w.state.sawCow = true;
      w.state.canvasOwnedByA = true;
    }
    if (a.op === "register" && a.mode === "pull") {
      w.state.sawPull = true;
    }
    if (a.op === "unregister" && a.feedId === FEEDS[0].id) {
      w.state.canvasOwnedByA = false;
    }
    if (a.op === "release_session" && a.ownerSessionId === "sess-a") {
      w.state.canvasOwnedByA = false;
    }
    if (a.op === "acquire_lease" && a.feedId === FEEDS[4].id) {
      w.state.m5Leased = true;
    }
    if (
      (a.op === "release_lease" && a.feedId === FEEDS[4].id) ||
      (a.op === "stop_feed" && a.feedId === FEEDS[4].id) ||
      (a.op === "unregister" && a.feedId === FEEDS[4].id) ||
      (a.op === "remove_board" && a.boardId === "board-1")
    ) {
      w.state.m5Leased = false;
    }
    if (a.op === "wait_ms" && a.waitMs >= 300) {
      w.state.m5Waited = true;
    }
    if (a.op === "close_supervisor") {
      w.state.closed = true;
      w.state.canvasOwnedByA = false;
      w.state.m5Leased = false;
    }
    w.hosts.sup.send(a);
  },

  reply(w, sent, raw) {
    const r = raw as Reply;
    assert(!r.panicked, "no-panic", `supervisor panicked: ${r.panic ?? "unknown"}`);
    if (sent.action.op === "bundle_roundtrip") {
      assert(r.ok && r.rewrittenInDir === true, "bundle-roundtrip-ok", "bundle roundtrip failed");
    }
    if (
      sent.action.op === "register" &&
      sent.action.feedId === FEEDS[0].id &&
      sent.action.ownerSessionId === "" &&
      w.state.canvasOwnedByA &&
      !w.state.roundOps.includes("unregister") &&
      !w.state.roundOps.includes("release_session") &&
      !w.state.roundOps.includes("close_supervisor")
    ) {
      assert(!r.ok, "empty-owner-cannot-hijack-canvas-feed", "empty ownerSessionId overwrote owned canvas feed");
      w.state.sawHijackDenied = true;
    }
  },

  cover: {
    "budget-hit": 10,
    "pull-seen": 15,
    "cow-update": 10,
    "pull-error-recovered": 5,
  },

  check(w) {
    const s = w.snapshots.sup;

    assert(!s.callbackLockDeadlock, "no-callback-lock-deadlock", "Subscribe callback deadlocked on Supervisor lock");

    if (s.activeWorkerCount === s.maxActiveWorkers) {
      w.collect("budget-hit");
    }
    if (w.state.sawPull) {
      w.collect("pull-seen");
    }
    if (w.state.sawCow) {
      w.collect("cow-update");
    }
    const pullFeed = s.feeds.find((f) => f.id === FEEDS[4].id && f.mode === "pull");
    if (pullFeed && pullFeed.state === "running" && pullFeed.lastSeq >= 1 && (s.errorEventsByFeed[FEEDS[4].id] ?? 0) >= 1) {
      assert(
        !pullFeed.lastError,
        "pull-recovered-clears-error",
        `recovered pull feed still has lastError=${JSON.stringify(pullFeed.lastError)}`,
      );
      w.collect("pull-error-recovered");
    }

    if (s.closed) {
      assert(
        s.activeWorkerCount === 0 && s.statsActiveWorkers === 0 && s.statsActiveLeases === 0 && s.feeds.length === 0,
        "closed-supervisor-empty",
        `closed supervisor not empty: active=${s.activeWorkerCount} ` +
          `statsW=${s.statsActiveWorkers} leases=${s.statsActiveLeases} feeds=${s.feeds.length}`,
      );
      return;
    }

    assert(
      s.activeWorkerCount <= s.maxActiveWorkers,
      "budget-never-exceeded",
      `activeWorkerCount=${s.activeWorkerCount} > maxActiveWorkers=${s.maxActiveWorkers}`,
    );

    const registeredLeases = s.workers.reduce((sum, wk) => sum + wk.leaseCount, 0);
    assert(
      s.statsActiveLeases === registeredLeases,
      "no-orphaned-leases",
      `statsActiveLeases=${s.statsActiveLeases} != registered worker leases=${registeredLeases}`,
    );

    assert(
      s.statsActiveWorkers === s.activeWorkerCount,
      "stats-workers-matches-active-count",
      `statsActiveWorkers=${s.statsActiveWorkers} != activeWorkerCount=${s.activeWorkerCount}`,
    );

    for (const wk of s.workers) {
      assert(
        !(wk.state === "stopped" && wk.leaseCount > 0),
        "stopped-worker-has-no-leases",
        `stopped worker ${wk.specHash} holds leaseCount=${wk.leaseCount}`,
      );
      assert(
        !(wk.state === "idle_grace" && wk.leaseCount > 0),
        "idle-grace-has-zero-leases",
        `idle_grace worker ${wk.specHash} holds leaseCount=${wk.leaseCount}`,
      );
    }

    const runningOrGrace = s.workers.filter((wk) => wk.state === "running" || wk.state === "idle_grace").length;
    assert(
      s.activeWorkerCount >= runningOrGrace,
      "running-or-grace-is-live",
      `activeWorkerCount=${s.activeWorkerCount} < running/idle_grace=${runningOrGrace}`,
    );
  },
});

import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

interface Act {
  op:
    | "client_connect"
    | "client_disconnect"
    | "feed_subscribe"
    | "canvas_create"
    | "canvas_delete"
    | "feed_attach"
    | "feed_consume"
    | "feed_detach"
    | "feed_status"
    | "lease_acquire"
    | "lease_release"
    | "board_pin"
    | "board_unpin"
    | "control_board_unpin"
    | "daemon_drain"
    | "wait_ms";
  client?: string;
  clientId?: string;
  ownerId?: string;
  immediate?: boolean;
  canvasId?: string;
  boardId?: string;
  feedId?: string;
  fromFeed?: string;
  slug?: string;
  session?: string;
  spoofSession?: string;
  mode?: "pull" | "rpc";
  script?: "s1" | "s2";
  start?: boolean;
  openui?: string;
  title?: string;
  force?: boolean;
  ms?: number;
  noClientId?: boolean;
}

interface Reply {
  ok: boolean;
  code?: number;
  error?: string;
  feedId?: string;
  boardId?: string;
  canvasId?: string;
  state?: string;
  leaseCount?: number;
  drained?: boolean;
  feedCount?: number;
  extra?: Record<string, unknown>;
}

interface FeedRec {
  id: string;
  slug: string;
  scope: string;
  state: string;
  lease_count: number;
}

interface BoardRec {
  id: string;
  owner_session_id?: string;
  feeds?: { id: string; bundle_hash?: string }[];
}

interface CanvasRec {
  id: string;
  feeds?: { id: string }[];
}

interface EventRec {
  seq: number;
  feedId: string;
  state: string;
  payloadInvalid?: boolean;
  rawPayload?: string;
}

interface Snap {
  daemonAlive: boolean;
  draining: boolean;
  activeFeedWorkers: number;
  activeFeedLeases: number;
  sessA: string;
  sessB: string;
  feeds: FeedRec[];
  boards: BoardRec[];
  canvases: CanvasRec[];
  bundleHashesOnDisk: string[];
  connectedClients: string[];
  eventsByClient: Record<string, EventRec[]>;
}

interface State {
  feedA: string;
  feedB: string;
  drainSucceeded: boolean;
}

const feedHost = createGoHost<Act, Reply, Snap>("neowarpd_feed_rpc");

export default test<Act, State, { rpc: typeof feedHost }>({
  id: "neowarpd-feed-rpc",
  description: "Verify neowarpd Managed Feeds RPC, board pin/unpin bundle GC, per-conn leases, event wire format, and drain invariants",
  maxSteps: 14,
  concurrency: 3,
  hosts: { rpc: feedHost },
  state: () => ({ feedA: "", feedB: "", drainSucceeded: false }),
  cover: {
    "board-pinned": 20,
    "feed-events-valid": 10,
    "draining-clean": 5,
  },
  choices(w): Choice<Act>[] {
    const s = w.snapshots.rpc;
    if (!s.daemonAlive || s.draining) {
      return [choice({ op: "wait_ms", ms: 20 })];
    }
    if (!s.canvases.some((c) => c.id === "cva")) {
      return [
        choice({
          op: "canvas_create",
          canvasId: "cva",
          session: "A",
          openui: `m = Query("feed.read", {id: "mon"}, {}, 2)\nroot = Text("A")`,
        }),
      ];
    }
    if (!s.canvases.some((c) => c.id === "cvb")) {
      return [
        choice({
          op: "canvas_create",
          canvasId: "cvb",
          session: "B",
          openui: `root = Text("B")`,
        }),
      ];
    }
    if (!w.state.feedA) {
      return [
        choice({
          op: "feed_attach",
          canvasId: "cva",
          slug: "mon",
          session: "A",
          mode: "rpc",
          script: "s1",
          start: false,
        }),
      ];
    }
    if (!w.state.feedB) {
      return [
        choice({
          op: "feed_attach",
          canvasId: "cvb",
          slug: "mon",
          session: "B",
          mode: "pull",
          script: "s2",
          start: false,
        }),
      ];
    }

    const fa = w.state.feedA;
    const out: Choice<Act>[] = [
      choice({ op: "feed_subscribe", client: "c1" }, 3),
      choice({ op: "board_pin", boardId: "b1", canvasId: "cva", session: "A", title: "Board 1" }, 4),
      choice({ op: "board_pin", boardId: "b2", canvasId: "cva", session: "A", title: "Board 2" }, 3),
      choice({ op: "board_pin", boardId: "b3", canvasId: "cvb", session: "B", title: "Board 3" }, 3),
      choice({ op: "board_pin", boardId: "b-bad", canvasId: "cva", session: "A", openui: `x = Text("no root")` }, 2),
      choice({ op: "feed_consume", canvasId: "cvb", fromFeed: fa, session: "B" }, 2),
      choice({ op: "lease_release", client: "c2", feedId: "", noClientId: true, immediate: true }, 1),
      choice({ op: "daemon_drain", client: "admin", force: true }, 1),
    ];

    for (const cli of ["c1", "c2"]) {
      if (s.connectedClients.includes(cli)) {
        out.push(choice({ op: "client_disconnect", client: cli, ms: 30 }, 2));
        out.push(choice({ op: "lease_acquire", client: cli, feedId: fa, noClientId: true, ownerId: "o-" + cli }, 3));
        out.push(choice({ op: "lease_release", client: cli, feedId: fa, noClientId: true, ownerId: "o-" + cli, immediate: true }, 2));
      } else {
        out.push(choice({ op: "client_connect", client: cli }, 2));
      }
    }

    for (const b of s.boards) {
      const ownerSess = b.owner_session_id === s.sessA ? "A" : "B";
      out.push(choice({ op: "board_unpin", boardId: b.id, session: ownerSess }, 3));
      if (b.owner_session_id === s.sessA) {
        out.push(choice({ op: "control_board_unpin", boardId: b.id, session: "B", spoofSession: "A" }, 2));
      }
      if (b.feeds && b.feeds.length > 0) {
        out.push(choice({ op: "feed_detach", canvasId: "cvb", feedId: b.feeds[0].id, session: "B" }, 2));
        out.push(choice({ op: "lease_acquire", client: "c1", feedId: b.feeds[0].id, clientId: "c1", ownerId: b.id }, 2));
      }
    }
    return out;
  },
  act(w, a) {
    w.hosts.rpc.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    const a = sent.action;
    if (a.op === "feed_attach" && r.ok && r.feedId) {
      if (a.canvasId === "cva") w.state.feedA = r.feedId;
      if (a.canvasId === "cvb") w.state.feedB = r.feedId;
    }
    if (a.op === "control_board_unpin") {
      assert(!r.ok, "control-execute-blocks-session-spoof", `Session B unpinned A's board ${a.boardId} via spoofed session_id`);
    }
    if (a.op === "lease_release" && a.feedId === "") {
      assert(!r.ok && r.code === -32602, "lease-release-rejects-empty-feed-id", `Expected -32602 for empty feed_id, got ${JSON.stringify(r)}`);
    }
    if (a.op === "board_pin" && r.ok && r.extra?.feedIds) {
      const ids = r.extra.feedIds as string[];
      assert(new Set(ids).size === ids.length, "board-pin-unique-feed-ids", `Duplicate board feed IDs: [${ids.join(", ")}]`);
    }
    if (a.op === "daemon_drain" && r.ok && r.drained) {
      w.state.drainSucceeded = true;
    }
  },
  check(w) {
    const s = w.snapshots.rpc;
    if (!s.daemonAlive) {
      if (w.state.drainSucceeded) w.collect("draining-clean");
      return;
    }
    if (s.draining || w.state.drainSucceeded) {
      w.collect("draining-clean");
      assert(
        s.activeFeedWorkers === 0 && s.activeFeedLeases === 0,
        "no-feed-resurrection-after-drain",
        `Draining daemon has activeFeedWorkers=${s.activeFeedWorkers}, activeFeedLeases=${s.activeFeedLeases}`,
      );
      return;
    }

    for (const [cli, evs] of Object.entries(s.eventsByClient)) {
      if (evs.length > 0) w.collect("feed-events-valid");
      for (let i = 0; i < evs.length; i++) {
        assert(!evs[i].payloadInvalid, "feed-event-valid-json-object", `Client ${cli} got malformed payload: ${evs[i].rawPayload}`);
        if (i > 0) {
          assert(evs[i].seq > evs[i - 1].seq, "feed-event-seq-monotonic", `Non-monotonic event seq on ${cli}`);
        }
      }
    }

    if (s.boards.length > 0) w.collect("board-pinned");

    const refs = new Set<string>();
    const persistedBoardFeeds = new Set<string>();
    for (const b of s.boards) {
      for (const f of b.feeds ?? []) {
        persistedBoardFeeds.add(f.id);
        if (f.bundle_hash) refs.add(f.bundle_hash);
      }
    }
    const onDisk = new Set(s.bundleHashesOnDisk);
    for (const h of refs) {
      assert(onDisk.has(h), "pinned-board-bundle-on-disk", `Missing bundle ${h} on disk (onDisk=[${s.bundleHashesOnDisk.join(",")}])`);
    }
    for (const h of onDisk) {
      assert(refs.has(h), "no-orphan-bundles-on-disk", `Orphan bundle ${h} on disk with no referencing board`);
    }
    const supIds = new Set(s.feeds.map((f) => f.id));
    for (const bf of persistedBoardFeeds) {
      assert(supIds.has(bf), "board-feed-registered-in-supervisor", `Pinned board feed ${bf} missing from feedSupervisor`);
    }
    for (const f of s.feeds) {
      if (f.scope === "board") {
        assert(persistedBoardFeeds.has(f.id), "no-zombie-board-feeds", `Board feed ${f.id} still in supervisor after removal`);
      }
    }
  },
});

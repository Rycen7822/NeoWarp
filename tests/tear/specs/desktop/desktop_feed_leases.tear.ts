import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type DockFeedVisAct =
  | { op: "set_open"; open: boolean }
  | { op: "set_pane"; pane: "board" | "diff" }
  | { op: "remount" }
  | { op: "set_window_paused"; paused: boolean }
  | { op: "set_view_mode"; mode: "stacked" | "focused" }
  | { op: "select_active_board"; boardId: "b1" | "b2" | "b3" }
  | { op: "toggle_collapse"; boardId: "b1" | "b2" | "b3"; collapsed: boolean }
  | { op: "pin_board"; boardId: "b1" | "b2" | "b3"; withFeed: boolean }
  | { op: "unpin_board"; boardId: "b1" | "b2" | "b3" }
  | { op: "attach_feed"; boardId: "b1" | "b2" | "b3" }
  | { op: "reacquire_visible_leases" }
  | { op: "snapshot_roundtrip" };

interface DockFeedVisReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  eventCount: number;
  snapshotRestoredOk?: boolean;
}

interface DockFeedVisBoard {
  id: string;
  collapsed: boolean;
  hasFeed: boolean;
}

interface DockFeedVisSnap {
  open: boolean;
  pane: string;
  windowPaused: boolean;
  viewMode: string;
  activeBoardId: string;
  boards: DockFeedVisBoard[];
  expectedVisible: Record<string, boolean>;
  callbackVisible: Record<string, boolean>;
  ownedWrites: number;
  untracked: number;
  staticEffects: number;
  storeWrites: number;
}

const dockFeedVisHost = createGoHost<
  DockFeedVisAct,
  DockFeedVisReply,
  DockFeedVisSnap
>("dock_feed_visibility");

export const dockFeedVisibilityTest = test<
  DockFeedVisAct,
  Record<string, never>,
  { dock: typeof dockFeedVisHost }
>({
  id: "dock-feed-visibility-refcount",
  description:
    "Verify DockState visibleTokens refcounting across ui.Dynamic remounts, pane switches, " +
    "unpin, feed attach, collapse, focused mode, and ReacquireVisibleFeedLeases",
  maxSteps: 14,
  concurrency: 3,
  cover: {
    "pane:board": 50,
    "pane:diff": 20,
    "mode:focused": 20,
  },
  hosts: { dock: dockFeedVisHost },
  state: () => ({}),
  choices(w): Choice<DockFeedVisAct>[] {
    const s = w.snapshots.dock;
    const out: Choice<DockFeedVisAct>[] = [
      choice<DockFeedVisAct>({ op: "set_open", open: !s.open }, 2),
      choice<DockFeedVisAct>(
        { op: "set_pane", pane: s.pane === "board" ? "diff" : "board" },
        4,
      ),
      choice<DockFeedVisAct>({ op: "remount" }, 4),
      choice<DockFeedVisAct>({ op: "set_window_paused", paused: !s.windowPaused }, 2),
      choice<DockFeedVisAct>(
        {
          op: "set_view_mode",
          mode: s.viewMode === "focused" ? "stacked" : "focused",
        },
        3,
      ),
      choice<DockFeedVisAct>({ op: "select_active_board", boardId: "b1" }, 2),
      choice<DockFeedVisAct>({ op: "select_active_board", boardId: "b2" }, 2),
      choice<DockFeedVisAct>({ op: "reacquire_visible_leases" }, 4),
      choice<DockFeedVisAct>({ op: "snapshot_roundtrip" }, 1),
    ];
    const byId = new Map(s.boards.map((b) => [b.id, b]));
    for (const id of ["b1", "b2", "b3"] as const) {
      const b = byId.get(id);
      if (b) {
        out.push(
          choice<DockFeedVisAct>(
            { op: "toggle_collapse", boardId: id, collapsed: !b.collapsed },
            3,
          ),
        );
        out.push(choice<DockFeedVisAct>({ op: "unpin_board", boardId: id }, 3));
        if (!b.hasFeed) {
          out.push(choice<DockFeedVisAct>({ op: "attach_feed", boardId: id }, 4));
        }
      } else {
        out.push(
          choice<DockFeedVisAct>(
            { op: "pin_board", boardId: id, withFeed: id !== "b3" },
            3,
          ),
        );
      }
    }
    return out;
  },
  act(w, a) {
    w.hosts.dock.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as DockFeedVisReply;
    assert(!r.panicked, "dock-feed-vis-no-panic", `panic: ${r.panic ?? ""}`);
    assert(r.ok, "dock-feed-vis-op-ok", `${sent.action.op} failed`);
    if (sent.action.op === "remount") {
      assert(
        r.eventCount === 0,
        "dock-remount-zero-spurious-transitions",
        `pure ui.Dynamic remount emitted ${r.eventCount} visibility transitions`,
      );
    }
  },
  check(w) {
    const s = w.snapshots.dock;
    w.collect(`pane:${s.pane}`);
    if (s.viewMode === "focused") w.collect("mode:focused");
    assert(
      s.ownedWrites === 0 &&
        s.untracked === 0 &&
        s.staticEffects === 0 &&
        s.storeWrites === 0,
      "dock-feed-vis-reactive-clean",
      `reactive violation: owned=${s.ownedWrites} untracked=${s.untracked} static=${s.staticEffects} store=${s.storeWrites}`,
    );
    const allIds = new Set([
      ...Object.keys(s.expectedVisible),
      ...Object.keys(s.callbackVisible),
    ]);
    for (const bid of allIds) {
      assert(
        !!s.expectedVisible[bid] === !!s.callbackVisible[bid],
        "dock-feed-vis-balance",
        `board ${bid}: expected=${!!s.expectedVisible[bid]} callback=${!!s.callbackVisible[bid]} ` +
          `(open=${s.open} pane=${s.pane} paused=${s.windowPaused} mode=${s.viewMode})`,
      );
    }
  },
});

type DesktopFeedLeaseAct =
  | { op: "open_right_board" }
  | { op: "close_right_sidebar" }
  | { op: "select_right_pane"; pane: "board" | "diff" | "subagent" }
  | { op: "click_collapse"; boardId: "b1" | "b2" }
  | { op: "click_feed_toggle"; boardId: "b1" | "b2" }
  | { op: "click_unpin"; boardId: "b1" | "b2" }
  | { op: "daemon_sync_drop_board"; boardId: "b1" | "b2" }
  | { op: "repin_board"; boardId: "b1" | "b2" }
  | { op: "forced_feed_read"; feedId: "b:b1:mon" | "b:b2:mon" }
  | { op: "bg_feed_read"; feedId: "b:b1:mon" | "b:b2:mon" }
  | {
      op: "daemon_set_status";
      feedId: "b:b1:mon" | "b:b2:mon";
      status: "stopped" | "idle_grace" | "error" | "running";
      resetSeqOnWake?: boolean;
    }
  | {
      op: "daemon_push_event";
      feedId: "b:b1:mon" | "b:b2:mon";
      state: "running" | "stopped" | "idle_grace" | "error" | "wsl_stopped";
    }
  | { op: "daemon_disconnect_reconnect" }
  | {
      op: "set_rpc_delay";
      acquireDelayMs?: number;
      releaseDelayMs?: number;
      stopDelayMs?: number;
      noBumpSeq?: boolean;
    }
  | { op: "deactivate_all" }
  | { op: "reopen_after_deactivate" }
  | { op: "hotswap_close" };

interface DesktopFeedLeaseReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  skipped?: boolean;
  toggledAction?: string;
  readStatus?: string;
  readStalled?: boolean;
  readErrored?: boolean;
  releasesAfterHotSwap?: number;
}

interface DesktopFeedLeaseSnap {
  rightOpen: boolean;
  rightPane: string;
  deactivated: boolean;
  hotSwapped: boolean;
  allClientIdsValid: boolean;
  releasesAfterHotSwap: number;
  boardIds: string[];
  boardCollapsed: Record<string, boolean>;
  boardFeedBadge: Record<string, string>;
  daemonLeases: Record<string, string[]>;
  daemonStates: Record<string, string>;
  stopCount: number;
  readCount: number;
  forcedReadCount: number;
  ownedWrites: number;
  untracked: number;
  staticEffects: number;
  storeWrites: number;
}

interface DesktopLeaseState {
  hotSwapped: boolean;
  deactCount: number;
  delayArmed: boolean;
}

const desktopFeedLeaseHost = createGoHost<
  DesktopFeedLeaseAct,
  DesktopFeedLeaseReply,
  DesktopFeedLeaseSnap
>("desktop_feed_leases");

function isDesktopBoardVisible(s: DesktopFeedLeaseSnap, bid: string): boolean {
  if (s.deactivated || s.hotSwapped || !s.rightOpen || s.rightPane !== "board") {
    return false;
  }
  if (!s.boardIds.includes(bid)) return false;
  return !s.boardCollapsed[bid];
}

export const desktopFeedLeaseReconcilerTest = test<
  DesktopFeedLeaseAct,
  DesktopLeaseState,
  { sh: typeof desktopFeedLeaseHost }
>({
  id: "desktop-feed-lease-reconciler",
  description:
    "Verify Shell/ADEHost feed lease reconciler under concurrent hide, pane switch, " +
    "collapse, manual stop/start, forced read, reconnect, deactivate, and hot-swap",
  maxSteps: 12,
  concurrency: 3,
  cover: {
    "pane:board": 30,
    "pane:diff": 10,
    "reads:forced": 30,
    "lifecycle:deactivated": 15,
    "lifecycle:hotswapped": 5,
  },
  hosts: { sh: desktopFeedLeaseHost },
  state: () => ({ hotSwapped: false, deactCount: 0, delayArmed: false }),
  choices(w): Choice<DesktopFeedLeaseAct>[] {
    if (w.state.hotSwapped) {
      return [choice<DesktopFeedLeaseAct>({ op: "set_rpc_delay" }, 1)];
    }
    const s = w.snapshots.sh;
    const out: Choice<DesktopFeedLeaseAct>[] = [
      choice<DesktopFeedLeaseAct>({ op: "open_right_board" }, 5),
      choice<DesktopFeedLeaseAct>({ op: "close_right_sidebar" }, 3),
      choice<DesktopFeedLeaseAct>({ op: "select_right_pane", pane: "board" }, 2),
      choice<DesktopFeedLeaseAct>({ op: "select_right_pane", pane: "diff" }, 4),
      choice<DesktopFeedLeaseAct>({ op: "click_collapse", boardId: "b1" }, 3),
      choice<DesktopFeedLeaseAct>({ op: "click_feed_toggle", boardId: "b1" }, 4),
      choice<DesktopFeedLeaseAct>({ op: "click_unpin", boardId: "b1" }, 2),
      choice<DesktopFeedLeaseAct>({ op: "daemon_sync_drop_board", boardId: "b1" }, 2),
      choice<DesktopFeedLeaseAct>({ op: "repin_board", boardId: "b1" }, 3),
      choice<DesktopFeedLeaseAct>({ op: "forced_feed_read", feedId: "b:b1:mon" }, 5),
      choice<DesktopFeedLeaseAct>({ op: "bg_feed_read", feedId: "b:b1:mon" }, 3),
      choice<DesktopFeedLeaseAct>(
        {
          op: "daemon_set_status",
          feedId: "b:b1:mon",
          status: "stopped",
          resetSeqOnWake: true,
        },
        3,
      ),
      choice<DesktopFeedLeaseAct>(
        { op: "daemon_set_status", feedId: "b:b1:mon", status: "error" },
        2,
      ),
      choice<DesktopFeedLeaseAct>(
        { op: "daemon_push_event", feedId: "b:b1:mon", state: "running" },
        2,
      ),
      choice<DesktopFeedLeaseAct>(
        { op: "daemon_push_event", feedId: "b:b1:mon", state: "stopped" },
        2,
      ),
      choice<DesktopFeedLeaseAct>({ op: "daemon_disconnect_reconnect" }, 4),
    ];
    if (!w.state.delayArmed) {
      out.push(
        choice<DesktopFeedLeaseAct>(
          {
            op: "set_rpc_delay",
            acquireDelayMs: 30,
            releaseDelayMs: 10,
            stopDelayMs: 10,
          },
          3,
        ),
      );
    }
    if (!s.deactivated && w.state.deactCount < 1) {
      out.push(choice<DesktopFeedLeaseAct>({ op: "deactivate_all" }, 2));
    }
    if (s.deactivated) {
      out.push(choice<DesktopFeedLeaseAct>({ op: "reopen_after_deactivate" }, 4));
    }
    if (!s.deactivated && s.rightOpen && s.rightPane === "board") {
      out.push(choice<DesktopFeedLeaseAct>({ op: "hotswap_close" }, 2));
    }
    return out;
  },
  act(w, a) {
    if (a.op === "set_rpc_delay") w.state.delayArmed = true;
    if (a.op === "deactivate_all") w.state.deactCount += 1;
    if (a.op === "hotswap_close") w.state.hotSwapped = true;
    w.hosts.sh.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as DesktopFeedLeaseReply;
    assert(!r.panicked, "desktop-feed-lease-no-panic", `panic: ${r.panic ?? ""}`);
    assert(r.ok, "desktop-feed-lease-op-ok", `${sent.action.op} failed`);
    if (sent.action.op === "forced_feed_read") {
      assert(
        !r.readStalled,
        "desktop-forced-read-no-stall",
        `forced_feed_read stalled >=1800ms (status=${r.readStatus ?? ""})`,
      );
    }
    if (sent.action.op === "hotswap_close") {
      assert(
        (r.releasesAfterHotSwap ?? 0) === 0,
        "desktop-hotswap-preserves-leases",
        `CloseForHotSwap emitted ${r.releasesAfterHotSwap} FeedLeaseRelease RPCs`,
      );
    }
  },
  check(w) {
    const s = w.snapshots.sh;
    if (s.rightOpen) w.collect(`pane:${s.rightPane}`);
    if (s.forcedReadCount > 0) w.collect("reads:forced");
    if (s.deactivated) w.collect("lifecycle:deactivated");
    if (s.hotSwapped) w.collect("lifecycle:hotswapped");

    assert(
      s.allClientIdsValid,
      "desktop-feed-client-id-valid",
      "feed RPCs sent invalid or inconsistent client_id",
    );
    assert(
      s.releasesAfterHotSwap === 0,
      "desktop-hotswap-no-late-release",
      `observed ${s.releasesAfterHotSwap} FeedLeaseRelease RPCs after CloseForHotSwap`,
    );
    assert(
      s.ownedWrites === 0 &&
        s.untracked === 0 &&
        s.staticEffects === 0 &&
        s.storeWrites === 0,
      "desktop-feed-reactive-clean",
      `reactive violation: owned=${s.ownedWrites} untracked=${s.untracked}`,
    );

    if (!s.hotSwapped) {
      for (const bid of ["b1", "b2"] as const) {
        const fid = `b:${bid}:mon`;
        const vis = isDesktopBoardVisible(s, bid);
        const owners = s.daemonLeases[fid] ?? [];
        if (!vis) {
          assert(
            !owners.includes(bid),
            "desktop-hidden-board-no-daemon-lease",
            `board ${bid} NOT visible (open=${s.rightOpen} pane=${s.rightPane} deact=${s.deactivated} ` +
              `boards=${JSON.stringify(s.boardIds)} collapsed=${JSON.stringify(s.boardCollapsed)}) ` +
              `yet daemon holds lease ${JSON.stringify(owners)}`,
          );
        }
      }
    }
  },
});

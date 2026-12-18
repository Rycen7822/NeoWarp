import { assert, choice, knownBug, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "./go_bridge";

type Act =
  | { op: "open_tab"; scrollMiB?: number; title?: string; slow?: boolean; failFactory?: boolean }
  | { op: "open_bg_tab"; scrollMiB?: number; title?: string }
  | { op: "restore_tabs"; count: number }
  | { op: "select_tab"; tabId: string; slow?: boolean; failFactory?: boolean }
  | { op: "close_tab"; tabId: string }
  | { op: "undo_close_tab" }
  | { op: "split_pane"; paneId: string; dir: "horizontal" | "vertical"; scrollMiB?: number; slow?: boolean }
  | { op: "focus_pane"; paneId: string }
  | { op: "focus_dir"; dir: "next" | "prev" | "left" | "right" | "up" | "down" }
  | { op: "resize_split"; nodeId: string; ratio: number }
  | { op: "close_pane"; paneId: string }
  | { op: "set_default_scrollback"; scrollMiB: number }
  | { op: "handle_osc7"; paneId: string; cwd: string }
  | { op: "handle_title"; paneId: string; title: string }
  | { op: "handle_osc133"; paneId: string; osc133Kind: string; exitCode?: number }
  | { op: "detach_active" };

interface Reply {
  ok: boolean;
  error?: string;
  tabId?: string;
  paneId?: string;
}

interface PaneSnap {
  paneId: string;
  sessionId: string;
  dormant: boolean;
  handleVisible: boolean;
  handleFocused: boolean;
  handleClosed: boolean;
  scrollbackLimit: number;
  reservedBytes: number;
}

interface SplitNodeSnap {
  id: string;
  ratio: number;
}

interface TabSnap {
  id: string;
  title: string;
  explicitTitle?: string;
  activePaneId: string;
  visible: boolean;
  dormant: boolean;
  leafIds: string[];
  splitNodes: SplitNodeSnap[];
  panes: PaneSnap[];
  layoutAreaSum: number;
  layoutOverlap: boolean;
  layoutNonPos: boolean;
}

interface HandleAuditSnap {
  sessionId: string;
  closed: boolean;
  reservedBytes: number;
  inTabs: boolean;
}

interface EvictRecord {
  sessionId: string;
  wasVisible: boolean;
  bgWithBytes: number;
}

interface Snap {
  activeTabId: string;
  tabs: TabSnap[];
  budgetActive: number;
  budgetReserved: number;
  budgetGlobalLimit: number;
  undoLen: number;
  undoCap: number;
  allHandles: HandleAuditSnap[];
  evictions: EvictRecord[];
  duplicateSessionId: boolean;
}

interface State {
  hadActive: boolean;
  detached: boolean;
  lastStep: number;
  roundOps: string[];
  anyFailFactoryInRound: boolean;
  tabsBefore: number;
}

const tbHost = createGoHost<Act, Reply, Snap>("tab_manager_budget");

export default test<Act, State, { tb: typeof tbHost }>({
  id: "tab-manager-budget-concurrency",
  description:
    "Verify concurrent TabManager lifecycle, SplitTree geometry, and LRU scrollback budget accounting",
  maxSteps: 14,
  concurrency: 3,
  bug: "skip-evict-sync",
  hosts: { tb: tbHost },
  state: () => ({
    hadActive: false,
    detached: false,
    lastStep: -1,
    roundOps: [],
    anyFailFactoryInRound: false,
    tabsBefore: 0,
  }),
  choices(w): Choice<Act>[] {
    const s = w.snapshots.tb;
    const out: Choice<Act>[] = [
      choice<Act>({ op: "open_tab", scrollMiB: 4 }, 2),
      choice<Act>({ op: "open_tab", scrollMiB: 8, slow: true }, 2),
      choice<Act>({ op: "open_tab", title: "PinnedTitle" }, 1),
      choice<Act>({ op: "open_bg_tab", scrollMiB: 4 }, 3),
      choice<Act>({ op: "restore_tabs", count: 2 }, 2),
      choice<Act>({ op: "set_default_scrollback", scrollMiB: 8 }, 1),
      choice<Act>({ op: "set_default_scrollback", scrollMiB: 4 }, 1),
    ];
    if (s.undoLen > 0) {
      out.push(choice<Act>({ op: "undo_close_tab" }, 2));
    }
    for (const tab of s.tabs.slice(0, 4)) {
      out.push(
        choice<Act>({ op: "select_tab", tabId: tab.id, slow: tab.dormant }, 3),
        choice<Act>({ op: "close_tab", tabId: tab.id }, 3),
      );
      if (tab.dormant) {
        out.push(
          choice<Act>({ op: "select_tab", tabId: tab.id, slow: false }, 3),
          choice<Act>({ op: "select_tab", tabId: tab.id, slow: true, failFactory: true }, 3),
        );
      }
      for (const pane of tab.panes.slice(0, 2)) {
        out.push(
          choice<Act>({ op: "split_pane", paneId: pane.paneId, dir: "horizontal", scrollMiB: 4 }, 3),
          choice<Act>({ op: "split_pane", paneId: pane.paneId, dir: "vertical", scrollMiB: 4, slow: true }, 2),
          choice<Act>({ op: "focus_pane", paneId: pane.paneId }, 2),
          choice<Act>({ op: "close_pane", paneId: pane.paneId }, 2),
          choice<Act>({ op: "handle_title", paneId: pane.paneId, title: "osc-title-" + w.step }, 2),
          choice<Act>({ op: "handle_osc7", paneId: pane.paneId, cwd: "/workspace/osc/" + w.step }, 1),
        );
      }
      for (const sp of tab.splitNodes.slice(0, 2)) {
        out.push(
          choice<Act>({ op: "resize_split", nodeId: sp.id, ratio: 0.05 }, 1),
          choice<Act>({ op: "resize_split", nodeId: sp.id, ratio: 0.95 }, 1),
          choice<Act>({ op: "resize_split", nodeId: sp.id, ratio: 0.35 }, 1),
        );
      }
    }
    if (s.activeTabId !== "") {
      out.push(
        choice<Act>({ op: "focus_dir", dir: "next" }, 1),
        choice<Act>({ op: "focus_dir", dir: "right" }, 1),
      );
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      w.state.anyFailFactoryInRound = false;
      w.state.tabsBefore = w.snapshots.tb.tabs.length;
      if (w.state.tabsBefore === 0 || w.snapshots.tb.activeTabId === "") {
        w.state.hadActive = false;
      }
    }
    w.state.roundOps.push(a.op);
    if (a.op === "detach_active") {
      w.state.detached = true;
    } else if (
      a.op === "open_tab" ||
      a.op === "select_tab" ||
      a.op === "focus_pane" ||
      a.op === "undo_close_tab"
    ) {
      w.state.detached = false;
    }
    if ((a.op === "open_tab" || a.op === "select_tab") && a.failFactory) {
      w.state.anyFailFactoryInRound = true;
    }
    w.hosts.tb.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    if (
      r.ok &&
      (sent.action.op === "open_tab" ||
        sent.action.op === "select_tab" ||
        sent.action.op === "undo_close_tab")
    ) {
      w.state.hadActive = true;
    }
  },
  check(w) {
    const s = w.snapshots.tb;
    assert(!s.duplicateSessionId, "no-duplicate-session-id", "duplicate session ID across live panes");

    const addedBgOnly =
      w.state.roundOps.includes("open_bg_tab") || w.state.roundOps.includes("restore_tabs");
    if (s.tabs.length === 0) {
      assert(s.activeTabId === "", "empty-tabs-empty-active", `activeTabId=${s.activeTabId} with 0 tabs`);
    } else if (w.state.hadActive && !w.state.detached && !(addedBgOnly && w.state.tabsBefore <= 1)) {
      if (s.activeTabId === "") {
        knownBug("AUDIT-TM-5-close-tab-dangling-empty-active", { issue: "tear-audit-2026-12-18" });
      }
      assert(
        s.tabs.some((t) => t.id === s.activeTabId),
        "active-tab-exists",
        `activeTabId=${s.activeTabId} not found in tabs`,
      );
    }

    const visibleTabs = s.tabs.filter((t) => t.visible);
    assert(
      visibleTabs.length <= 1,
      "at-most-one-visible-tab",
      `visible tabs=${visibleTabs.map((t) => t.id).join(",")}`,
    );
    if (s.activeTabId !== "" && !w.state.detached) {
      assert(
        visibleTabs.length === 1 && visibleTabs[0].id === s.activeTabId,
        "active-tab-is-visible",
        `activeTabId=${s.activeTabId} but visibleTabs=${visibleTabs.map((t) => t.id).join(",")}`,
      );
    }

    const evictedSessions = new Set(s.evictions.map((e) => e.sessionId));
    let totalLiveReserved = 0;
    let totalLiveSessionsWithReserve = 0;
    let focusedHandles = 0;

    for (const tab of s.tabs) {
      assert(tab.leafIds.length >= 1, "tab-has-leaves", `tab ${tab.id} has 0 leaves`);
      assert(
        tab.leafIds.includes(tab.activePaneId),
        "tab-active-pane-is-leaf",
        `tab ${tab.id} activePaneId=${tab.activePaneId} not in leaves [${tab.leafIds.join(",")}]`,
      );
      assert(!tab.layoutNonPos, "layout-positive-dims", `tab ${tab.id} has non-positive layout rect`);
      assert(!tab.layoutOverlap, "layout-no-overlap", `tab ${tab.id} has overlapping split rects`);
      assert(
        Math.abs(tab.layoutAreaSum - 1.0) < 1e-3,
        "layout-unit-area",
        `tab ${tab.id} layout area=${tab.layoutAreaSum}`,
      );
      for (const sp of tab.splitNodes) {
        assert(sp.ratio >= 0.1 - 1e-5 && sp.ratio <= 0.9 + 1e-5, "split-ratio-clamped", `ratio=${sp.ratio}`);
      }
      if (tab.explicitTitle && tab.title !== tab.explicitTitle) {
        knownBug("AUDIT-TM-3-explicit-title-clobbered-by-osc", { issue: "tear-audit-2026-12-18" });
      }

      for (const pane of tab.panes) {
        if (tab.visible && pane.dormant) {
          knownBug("AUDIT-TM-4-split-dormant-race-visible-tab", { issue: "tear-audit-2026-12-18" });
        }
        if (!pane.dormant) {
          assert(!pane.handleClosed, "live-pane-not-closed", `live pane ${pane.paneId} handle is closed`);
          if (pane.handleVisible !== tab.visible) {
            knownBug("AUDIT-TM-1-tab-manager-visibility-race", { issue: "tear-audit-2026-12-18" });
          }
          if (pane.handleFocused) {
            focusedHandles++;
            if (!(tab.visible && tab.activePaneId === pane.paneId)) {
              knownBug("AUDIT-TM-1-tab-manager-focus-race", { issue: "tear-audit-2026-12-18" });
            }
          }
          if (pane.scrollbackLimit !== pane.reservedBytes) {
            if (w.state.anyFailFactoryInRound) {
              knownBug("AUDIT-TM-7-select-tab-double-materialize-budget-release", {
                issue: "tear-audit-2026-12-18",
              });
            }
            assert(
              false,
              "scrollback-limit-matches-budget",
              `pane ${pane.paneId} scrollbackLimit=${pane.scrollbackLimit} != reserved=${pane.reservedBytes}`,
            );
          }
          if (!evictedSessions.has(pane.sessionId)) {
            assert(
              pane.reservedBytes > 0,
              "unevicted-live-pane-keeps-budget",
              `live pane ${pane.paneId} has reserved=0 despite never being evicted`,
            );
          }
          if (tab.visible && tab.activePaneId === pane.paneId && pane.reservedBytes === 0) {
            if (evictedSessions.has(pane.sessionId)) {
              knownBug("AUDIT-TM-6-open-or-split-evicted-before-mount", {
                issue: "tear-audit-2026-12-18",
              });
            } else {
              assert(
                false,
                "active-pane-lost-budget-without-eviction",
                `visible active pane ${pane.paneId} has reserved=0 without eviction`,
              );
            }
          }
        }
        totalLiveReserved += pane.reservedBytes;
        if (pane.reservedBytes > 0) {
          totalLiveSessionsWithReserve++;
        }
      }
    }

    if ((visibleTabs.length === 1 && focusedHandles !== 1) || (visibleTabs.length === 0 && focusedHandles !== 0)) {
      knownBug("AUDIT-TM-1-tab-manager-focus-race", { issue: "tear-audit-2026-12-18" });
    }

    for (const h of s.allHandles) {
      if (!h.inTabs) {
        assert(h.closed, "removed-handle-closed", `orphaned session ${h.sessionId} handle not closed`);
        if (h.reservedBytes !== 0) {
          knownBug("AUDIT-TM-2-touch-handles-zombie-budget-leak", { issue: "tear-audit-2026-12-18" });
        }
      }
    }

    assert(
      s.budgetReserved <= s.budgetGlobalLimit,
      "budget-within-global-cap",
      `reserved=${s.budgetReserved} > globalLimit=${s.budgetGlobalLimit}`,
    );
    assert(
      s.budgetReserved === totalLiveReserved,
      "budget-matches-live-sum",
      `budget.reserved=${s.budgetReserved} != live pane sum=${totalLiveReserved}`,
    );
    assert(
      s.budgetActive === totalLiveSessionsWithReserve,
      "budget-active-count-exact",
      `budget.active=${s.budgetActive} != live reserved panes=${totalLiveSessionsWithReserve}`,
    );

    for (const ev of s.evictions) {
      if (ev.wasVisible && ev.bgWithBytes > 0) {
        knownBug("AUDIT-TM-6-eviction-protection-toctou-race", { issue: "tear-audit-2026-12-18" });
      }
    }

    assert(s.undoLen <= s.undoCap, "undo-stack-bounded", `undoLen=${s.undoLen} > cap=${s.undoCap}`);
  },
});

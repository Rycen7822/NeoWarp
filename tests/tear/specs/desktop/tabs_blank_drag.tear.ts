import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type TabsAct =
  | { op: "open_blank" }
  | { op: "replace_blank_terminal"; scope: "standalone" | "group" }
  | { op: "replace_blank_chat"; scope: "standalone" | "group" }
  | { op: "open_term_standalone" }
  | { op: "open_term_group"; projectId: "proj-a" | "proj-b" }
  | { op: "open_chat" }
  | { op: "open_settings" }
  | { op: "close_settings" }
  | { op: "select_tab"; tabId: string }
  | { op: "close_tab"; tabId: string }
  | { op: "close_active_pane" }
  | { op: "undo_close_tab" }
  | { op: "deactivate_all" }
  | { op: "move_tab"; tabId: string; targetIndex: number; targetGroupId: string }
  | { op: "drop_target_and_move"; tabId: string; pointerFrac: number };

interface TabsReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  stack?: string;
  error?: string;
  createdId?: string;
  closed: boolean;
  dropValid: boolean;
  dropDeterministic: boolean;
  dropTargetIndex: number;
  dropTargetGroupId?: string;
  dropOrigIndex: number;
  dropOrigGroupId?: string;
  dropRestLen: number;
  settingsActiveBefore: boolean;
  settingsActiveAfter: boolean;
}

interface RenderedTab {
  name: string;
  description?: string;
  selected: boolean;
  closable: boolean;
  x: number;
  w: number;
}

interface TabsSnap {
  totalTabs: number;
  termTabIds: string[];
  chatTabIds: string[];
  blankTabIds: string[];
  settingsOpen: boolean;
  settingsActive: boolean;
  activeTabKind: string;
  activeTabId: string;
  activeTermDetached: boolean;
  renderedTabs: RenderedTab[];
  renderedOrderIds: string[];
  renderedGroups: string[];
  groupsContiguous: boolean;
  duplicateTabIds: boolean;
  activeTabInOpenSet: boolean;
  undoStackLen: number;
  basicModeClean: boolean;
  untrackedCount: number;
  ownedWritesCount: number;
  storeWritesCount: number;
  staticEffectsCount: number;
}

interface TabsState {
  prevTotalTabs: number;
  prevOpenSet: string[];
  prevActiveTabId: string;
  wasClosingSoleBlank: boolean;
  wasClosingLastNonBlank: boolean;
  wasMoveOp: boolean;
  lastOp: string;
  lastUndoFailed: boolean;
}

const tabsHost = createGoHost<TabsAct, TabsReply, TabsSnap>("tabs_blank_drag");

export const tabsBlankCloseDragTest = test<TabsAct, TabsState, { tb: typeof tabsHost }>({
  id: "tabs-blank-close-last-and-group-drag",
  description:
    "Verify blank start tabs, close-last-tab sole-blank invariant, CloseActivePane, UndoCloseTab, " +
    "DeactivateAllOptional, and ComputeTabDropTarget + MoveTab group contiguity & conservation",
  maxSteps: 16,
  bug: "allow_close_sole_blank",
  hosts: { tb: tabsHost },
  state: () => ({
    prevTotalTabs: 0,
    prevOpenSet: [],
    prevActiveTabId: "",
    wasClosingSoleBlank: false,
    wasClosingLastNonBlank: false,
    wasMoveOp: false,
    lastOp: "",
    lastUndoFailed: false,
  }),
  choices(w): Choice<TabsAct>[] {
    const s = w.snapshots.tb;
    const out: Choice<TabsAct>[] = [choice<TabsAct>({ op: "undo_close_tab" }, 2)];

    if (s.totalTabs < 7) {
      out.push(
        choice<TabsAct>({ op: "open_blank" }, 3),
        choice<TabsAct>({ op: "open_term_standalone" }, 2),
        choice<TabsAct>({ op: "open_term_group", projectId: "proj-a" }, 3),
        choice<TabsAct>({ op: "open_term_group", projectId: "proj-b" }, 2),
        choice<TabsAct>({ op: "open_chat" }, 2),
      );
      if (!s.settingsOpen) {
        out.push(choice<TabsAct>({ op: "open_settings" }, 2));
      }
    }

    if (s.settingsOpen) {
      out.push(choice<TabsAct>({ op: "close_settings" }, 2));
    }

    if (s.blankTabIds.length > 0) {
      out.push(
        choice<TabsAct>({ op: "replace_blank_terminal", scope: "standalone" }, 2),
        choice<TabsAct>({ op: "replace_blank_terminal", scope: "group" }, 3),
        choice<TabsAct>({ op: "replace_blank_chat", scope: "standalone" }, 2),
        choice<TabsAct>({ op: "replace_blank_chat", scope: "group" }, 2),
      );
    }

    const allOpen: string[] = [
      ...s.termTabIds,
      ...s.chatTabIds,
      ...s.blankTabIds,
      ...(s.settingsOpen ? ["__settings__"] : []),
    ];

    for (const id of allOpen) {
      const wClose = s.totalTabs === 1 ? 5 : 2;
      out.push(choice<TabsAct>({ op: "close_tab", tabId: id }, wClose));
    }
    if (allOpen.length > 1) {
      out.push(choice<TabsAct>({ op: "select_tab", tabId: allOpen[0] }, 2));
      out.push(choice<TabsAct>({ op: "select_tab", tabId: allOpen[allOpen.length - 1] }, 2));
    }

    if (s.termTabIds.length > 0) {
      out.push(choice<TabsAct>({ op: "close_active_pane" }, 2));
    }
    if (s.chatTabIds.length > 0) {
      out.push(choice<TabsAct>({ op: "deactivate_all" }, 2));
    }

    const draggable = s.renderedOrderIds.filter((id) => id !== "__settings__" && !id.startsWith("unknown:"));
    if (draggable.length >= 2) {
      const targetTab = draggable[0];
      const lastTab = draggable[draggable.length - 1];
      out.push(
        choice<TabsAct>({ op: "drop_target_and_move", tabId: targetTab, pointerFrac: -0.3 }, 2),
        choice<TabsAct>({ op: "drop_target_and_move", tabId: targetTab, pointerFrac: 1.5 }, 3),
        choice<TabsAct>({ op: "drop_target_and_move", tabId: lastTab, pointerFrac: 0.4 }, 3),
        choice<TabsAct>({ op: "drop_target_and_move", tabId: targetTab, pointerFrac: draggable.length + 0.5 }, 2),
        choice<TabsAct>({ op: "move_tab", tabId: targetTab, targetIndex: draggable.length - 1, targetGroupId: "proj-a" }, 2),
        choice<TabsAct>({ op: "move_tab", tabId: lastTab, targetIndex: 0, targetGroupId: "" }, 2),
      );
    }

    return out;
  },
  act(w, a) {
    const s = w.snapshots.tb;
    w.state.prevTotalTabs = s.totalTabs;
    w.state.prevOpenSet = [
      ...s.termTabIds,
      ...s.chatTabIds,
      ...s.blankTabIds,
      ...(s.settingsOpen ? ["__settings__"] : []),
    ].sort();
    w.state.prevActiveTabId = s.activeTabId;
    w.state.wasClosingSoleBlank =
      a.op === "close_tab" &&
      s.totalTabs === 1 &&
      s.blankTabIds.length === 1 &&
      a.tabId === s.blankTabIds[0];
    w.state.wasClosingLastNonBlank =
      ((a.op === "close_tab" && s.totalTabs === 1 && s.blankTabIds.length === 0) ||
        (a.op === "close_settings" && s.totalTabs === 1 && s.settingsOpen));
    w.state.wasMoveOp = a.op === "move_tab" || a.op === "drop_target_and_move";
    w.state.lastOp = a.op;
    w.state.lastUndoFailed = false;
    w.hosts.tb.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as TabsReply;
    assert(!r.panicked, "no-tabs-panic", `panic in ${sent.action.op}: ${r.panic ?? ""}\n${r.stack ?? ""}`);

    if (sent.action.op === "undo_close_tab" && r.error) {
      w.state.lastUndoFailed = true;
    }

    if (w.state.wasClosingSoleBlank) {
      assert(!r.closed, "sole-blank-tab-cannot-close", "CloseBlankTab closed the sole blank tab");
    }

    if (sent.action.op === "drop_target_and_move") {
      assert(r.dropDeterministic, "compute-drop-target-deterministic", "ComputeTabDropTarget was non-deterministic");
      if (r.dropValid) {
        assert(
          r.dropTargetIndex >= 0 && r.dropTargetIndex <= r.dropRestLen,
          "compute-drop-target-index-in-bounds",
          `TargetIndex ${r.dropTargetIndex} out of bounds [0, ${r.dropRestLen}]`,
        );
        assert(
          r.dropTargetIndex !== r.dropOrigIndex || r.dropTargetGroupId !== r.dropOrigGroupId,
          "compute-drop-target-valid-implies-change",
          `Valid drop returned no-op (idx=${r.dropTargetIndex}, group=${r.dropTargetGroupId})`,
        );
      }
    }
  },
  check(w) {
    const s = w.snapshots.tb;

    if (s.totalTabs === 1 && s.blankTabIds.length === 1) w.collect("sole-blank-tab", "blank");
    if (w.state.wasClosingSoleBlank) w.collect("tried-close-sole-blank", "blank");
    if (w.state.wasClosingLastNonBlank) w.collect("closed-last-non-blank", "blank");
    if (w.state.wasMoveOp) w.collect("drag-or-move-tab", "drag");
    if (s.renderedGroups.some((g) => g !== "")) w.collect("grouped-tabs-present", "drag");
    if (s.settingsOpen) w.collect("settings-tab-open", "settings");
    if (s.chatTabIds.length > 0) w.collect("chat-tab-open", "chat");

    assert(
      s.untrackedCount === 0 &&
        s.ownedWritesCount === 0 &&
        s.storeWritesCount === 0 &&
        s.staticEffectsCount === 0,
      "tabs-reactive-clean",
      `reactive violation: untracked=${s.untrackedCount} owned=${s.ownedWritesCount} store=${s.storeWritesCount} static=${s.staticEffectsCount}`,
    );

    assert(
      s.totalTabs >= 1,
      "never-zero-tabs",
      `Total open tabs dropped to 0 (op=${w.state.lastOp})`,
    );
    assert(!s.duplicateTabIds, "no-duplicate-tab-ids", "Duplicate tab IDs detected");
    assert(
      s.activeTabInOpenSet,
      "active-tab-valid-not-orphan",
      `Active tab empty or orphan: kind=${s.activeTabKind} id=${s.activeTabId}`,
    );

    if (w.state.lastUndoFailed) {
      assert(
        s.activeTabId === w.state.prevActiveTabId,
        "failed-undo-preserves-active-tab",
        `Failed UndoCloseTab changed active tab ${w.state.prevActiveTabId}->${s.activeTabId}`,
      );
    }
    if (s.activeTabKind === "terminal") {
      assert(!s.activeTermDetached, "active-terminal-view-attached", `Active terminal tab ${s.activeTabId} detached`);
    }
    assert(
      s.renderedTabs.length === s.totalTabs,
      "rendered-tab-count-matches-total",
      `Rendered RoleTab count (${s.renderedTabs.length}) != totalTabs (${s.totalTabs})`,
    );

    if (s.totalTabs === 1 && s.blankTabIds.length === 1) {
      assert(
        s.renderedTabs.length === 1 && !s.renderedTabs[0].closable,
        "sole-blank-rendered-unclosable",
        "Sole blank tab rendered with close button",
      );
    }

    if (w.state.wasClosingLastNonBlank) {
      assert(
        s.totalTabs === 1 && s.blankTabIds.length === 1 && s.activeTabKind === "blank",
        "close-last-non-blank-creates-sole-blank",
        `Expected sole active blank tab after closing last non-blank tab, got total=${s.totalTabs} active=${s.activeTabKind}`,
      );
    }

    if (w.state.wasMoveOp) {
      const curOpen = [
        ...s.termTabIds,
        ...s.chatTabIds,
        ...s.blankTabIds,
        ...(s.settingsOpen ? ["__settings__"] : []),
      ].sort();
      assert(
        s.totalTabs === w.state.prevTotalTabs &&
          JSON.stringify(curOpen) === JSON.stringify(w.state.prevOpenSet),
        "move-conserves-tabs-exact-set",
        `MoveTab altered tab set: before=${JSON.stringify(w.state.prevOpenSet)} after=${JSON.stringify(curOpen)}`,
      );
    }

    assert(
      s.groupsContiguous,
      "groups-remain-contiguous",
      `Tab group split non-contiguously: order=${JSON.stringify(s.renderedOrderIds)} groups=${JSON.stringify(s.renderedGroups)}`,
    );
  },
});

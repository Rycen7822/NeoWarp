import { assert, choice, knownBug, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "./go_bridge";

type ChatAct =
  | { op: "append_row"; role: "user" | "assistant"; text: string; withTools?: boolean; emptyId?: boolean }
  | { op: "post_delta"; text: string }
  | { op: "rewind_last"; include: boolean }
  | { op: "prepend_history" }
  | { op: "find_run_sync"; query: string }
  | { op: "find_step"; delta: number }
  | { op: "rail_resize"; width: number }
  | { op: "set_model_perm"; perm: string; model: string }
  | { op: "subagent_toggle" }
  | { op: "submit_draft" };

interface ChatReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  rowCount: number;
  jumpedMissingId?: boolean;
  rowOverwritten?: boolean;
}

interface ChatSnap {
  rowCount: number;
  rowByIdConsistent: boolean;
  findTotal: number;
  findActiveIdx: number;
  findActiveInBounds: boolean;
  findHasDeletedMatch: boolean;
  listMounts: number;
  reactiveErrors: number;
  reactiveDetail?: string;
}

interface ChatState {
  steps: number;
  initialListMounts: number;
}

const chatHost = createGoHost<ChatAct, ChatReply, ChatSnap>("chat_ui_state");

export const chatUiRewindFindTest = test<ChatAct, ChatState, { chat: typeof chatHost }>({
  id: "chat-rewind-find-post-lifecycle",
  description:
    "Verify ChatView streaming Post deltas, Rewind vs Ctrl+F Find, empty-ID AppendRow collision, " +
    "SubagentSheet mount preservation, and MyGo reactive hygiene",
  bug: "planted_rewind_find_bug",
  maxSteps: 14,
  concurrency: 2,
  hosts: { chat: chatHost },
  state: () => ({ steps: 0, initialListMounts: 0 }),
  choices(w): Choice<ChatAct>[] {
    const snap = w.snapshots.chat;
    const out: Choice<ChatAct>[] = [
      choice<ChatAct>({ op: "append_row", role: "user", text: "user needle message" }, 4),
      choice<ChatAct>({ op: "append_row", role: "assistant", text: "assistant needle reply", withTools: true }, 4),
      choice<ChatAct>({ op: "append_row", role: "assistant", text: "auto id msg", emptyId: true }, 2),
      choice<ChatAct>({ op: "post_delta", text: " +needle" }, 3),
      choice<ChatAct>({ op: "prepend_history" }, 2),
      choice<ChatAct>({ op: "find_run_sync", query: "needle" }, 3),
      choice<ChatAct>({ op: "find_step", delta: 1 }, 2),
      choice<ChatAct>({ op: "find_step", delta: -1 }, 2),
      choice<ChatAct>({ op: "rail_resize", width: 480 }, 1),
      choice<ChatAct>({ op: "rail_resize", width: 920 }, 1),
      choice<ChatAct>({ op: "set_model_perm", perm: "accept-edits", model: "pi-fast" }, 1),
      choice<ChatAct>({ op: "subagent_toggle" }, 2),
      choice<ChatAct>({ op: "submit_draft" }, 1),
    ];
    if (snap.rowCount >= 2) {
      out.push(choice<ChatAct>({ op: "rewind_last", include: false }, 4));
      out.push(choice<ChatAct>({ op: "rewind_last", include: true }, 2));
    }
    return out;
  },
  act(w, a) {
    if (w.state.steps === 0) {
      w.state.initialListMounts = w.snapshots.chat.listMounts;
    }
    w.state.steps += 1;
    w.hosts.chat.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as ChatReply;
    assert(!r.panicked, "no-panic", `${sent.action.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "action-ok", `${sent.action.op} failed: ${r.error ?? ""}`);
    if (sent.action.op === "append_row" && sent.action.emptyId && r.rowOverwritten) {
      knownBug("BUG-CHAT-11-auto-id-no-collision", { issue: "tear-audit-2026-12-18" });
    }
    if (sent.action.op === "find_step" && r.jumpedMissingId) {
      knownBug("BUG-CHAT-10-find-no-jump-rewound-row", { issue: "tear-audit-2026-12-18" });
    }
  },
  check(w) {
    const snap = w.snapshots.chat;
    assert(snap.rowByIdConsistent, "row-map-consistent", "SessionState.Rows desynced from rowByID");
    assert(
      snap.findActiveInBounds,
      "find-index-in-bounds",
      `Find ActiveIndex=${snap.findActiveIdx} out of bounds for total=${snap.findTotal}`,
    );
    if (snap.findHasDeletedMatch) {
      knownBug("BUG-CHAT-10-find-invalidated-on-rewind", { issue: "tear-audit-2026-12-18" });
    }
    if (w.state.initialListMounts > 0) {
      assert(
        snap.listMounts === w.state.initialListMounts,
        "main-list-never-remounts",
        `Main transcript ui.List remounted: initial=${w.state.initialListMounts} now=${snap.listMounts}`,
      );
    }
    assert(
      snap.reactiveErrors === 0,
      "chat-reactive-clean",
      `ChatView reactive errors: ${snap.reactiveDetail ?? snap.reactiveErrors}`,
    );
  },
});

type PathBAct =
  | { op: "open_tab" }
  | { op: "close_active_tab" }
  | { op: "select_other_tab" }
  | { op: "undo_close_tab" }
  | { op: "split_active_pane"; dir: "horizontal" | "vertical" }
  | { op: "close_active_pane" }
  | { op: "close_covered_pane" }
  | { op: "focus_other_pane" }
  | { op: "resize_split"; ratio: number }
  | { op: "toggle_cover" }
  | { op: "click_show_terminal" }
  | { op: "set_cover_nonexistent" }
  | { op: "ws_clear_cover_direct" }
  | { op: "probe_cover_toggle_focus" }
  | { op: "open_chat_tab" }
  | { op: "close_active_chat_tab" }
  | { op: "open_split_chat" }
  | { op: "close_split_chat" }
  | { op: "set_inspector_pane_chat" }
  | { op: "set_inspector_editor" }
  | { op: "switch_mode"; mode: "terminal" | "split" | "editor" }
  | { op: "toggle_git_review" }
  | { op: "drop_file_in_chat" }
  | { op: "deactivate_all_optional" };

interface PathBReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  createdTerminalsBefore?: number;
  createdTerminalsAfter?: number;
  activePaneCovered?: boolean;
  ratioBefore?: number;
  ratioAfter?: number;
  dropAttachmentsBefore?: number;
  dropAttachmentsAfter?: number;
  focusRestoredOnToggle?: boolean;
  focusRestoredOnButton?: boolean;
  typedAfterToggle?: string;
  typedAfterButton?: string;
}

interface PathBSnap {
  tabCount: number;
  livePaneIds: string[];
  coveredLivePanes: string[];
  leakedDeadCovers: string[];
  coverSessionsInAde: string[];
  coverWorkspaceAdeSynced: boolean;
  mode: string;
  inspector: string;
  activeChatTabId: string;
  chatTabCount: number;
  splitChatSessionPresent: boolean;
  splitChatLeaked: boolean;
  adeChatSessions: number;
  adeBasicModeClean: boolean;
  otherOptionalActive: boolean;
  activeTermAttached: boolean;
  shouldTermBeAttached: boolean;
  reactiveErrors: number;
  reactiveDetail?: string;
}

interface PathBState {
  usedDirectWsClear: boolean;
}

const pathBHost = createGoHost<PathBAct, PathBReply, PathBSnap>("pathb_cover_panechat");

export const pathBCoverPaneChatTest = test<PathBAct, PathBState, { shell: typeof pathBHost }>({
  id: "pathb-cover-and-panechat-lifecycle",
  description:
    "Verify Path B pane-cover lifecycle, live PTY reuse, split ratio preservation, " +
    "PaneChat session hygiene, and Shell file-drop attachment handling",
  bug: "planted_cover_leak",
  maxSteps: 12,
  hosts: { shell: pathBHost },
  state: () => ({ usedDirectWsClear: false }),
  choices(w): Choice<PathBAct>[] {
    const snap = w.snapshots.shell;
    const out: Choice<PathBAct>[] = [
      choice<PathBAct>({ op: "toggle_cover" }, 4),
      choice<PathBAct>({ op: "split_active_pane", dir: "horizontal" }, 3),
      choice<PathBAct>({ op: "split_active_pane", dir: "vertical" }, 2),
      choice<PathBAct>({ op: "focus_other_pane" }, 2),
      choice<PathBAct>({ op: "resize_split", ratio: 0.35 }, 2),
      choice<PathBAct>({ op: "open_tab" }, 2),
      choice<PathBAct>({ op: "undo_close_tab" }, 1),
      choice<PathBAct>({ op: "open_split_chat" }, 3),
      choice<PathBAct>({ op: "close_split_chat" }, 2),
      choice<PathBAct>({ op: "set_inspector_pane_chat" }, 2),
      choice<PathBAct>({ op: "set_inspector_editor" }, 1),
      choice<PathBAct>({ op: "switch_mode", mode: "terminal" }, 2),
      choice<PathBAct>({ op: "switch_mode", mode: "editor" }, 1),
      choice<PathBAct>({ op: "toggle_git_review" }, 3),
      choice<PathBAct>({ op: "open_chat_tab" }, 2),
      choice<PathBAct>({ op: "set_cover_nonexistent" }, 1),
      choice<PathBAct>({ op: "probe_cover_toggle_focus" }, 1),
      choice<PathBAct>({ op: "drop_file_in_chat" }, 1),
      choice<PathBAct>({ op: "deactivate_all_optional" }, 2),
    ];
    if (snap.tabCount > 1) {
      out.push(choice<PathBAct>({ op: "select_other_tab" }, 2));
      out.push(choice<PathBAct>({ op: "close_active_tab" }, 2));
    }
    if (snap.livePaneIds.length > 1) {
      out.push(choice<PathBAct>({ op: "close_active_pane" }, 2));
    }
    if (snap.coveredLivePanes.length > 0) {
      out.push(choice<PathBAct>({ op: "click_show_terminal" }, 3));
      out.push(choice<PathBAct>({ op: "ws_clear_cover_direct" }, 2));
      if (snap.livePaneIds.length > 1) {
        out.push(choice<PathBAct>({ op: "close_covered_pane" }, 3));
      }
    }
    if (snap.activeChatTabId !== "") {
      out.push(choice<PathBAct>({ op: "close_active_chat_tab" }, 3));
    }
    return out;
  },
  act(w, a) {
    if (a.op === "ws_clear_cover_direct") {
      w.state.usedDirectWsClear = true;
    }
    w.hosts.shell.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as PathBReply;
    assert(!r.panicked, "no-panic", `${sent.action.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "action-ok", `${sent.action.op} failed: ${r.error ?? ""}`);
    switch (sent.action.op) {
      case "toggle_cover":
        assert(
          r.createdTerminalsAfter === r.createdTerminalsBefore,
          "cover-reuses-live-pty",
          `Toggling cover recreated terminal: ${r.createdTerminalsBefore} -> ${r.createdTerminalsAfter}`,
        );
        if ((r.ratioBefore ?? 0) > 0) {
          assert(
            Math.abs((r.ratioAfter ?? 0) - (r.ratioBefore ?? 0)) < 0.001,
            "cover-preserves-split-ratio",
            `Split ratio changed across cover toggle: ${r.ratioBefore} -> ${r.ratioAfter}`,
          );
        }
        break;
      case "set_cover_nonexistent":
        if (r.activePaneCovered) {
          knownBug("BUG-PATHB-6-cover-rejects-nonexistent-pane", { issue: "tear-audit-2026-12-18" });
        }
        break;
      case "probe_cover_toggle_focus":
        assert(
          r.focusRestoredOnToggle === r.focusRestoredOnButton && r.focusRestoredOnToggle === true,
          "cover-toggle-off-restores-focus",
          `ToggleTerminalChatCover off lost focus (typed=${JSON.stringify(r.typedAfterToggle)}), ` +
            `Show terminal typed=${JSON.stringify(r.typedAfterButton)}`,
        );
        break;
      case "drop_file_in_chat":
        if ((r.dropAttachmentsAfter ?? 0) - (r.dropAttachmentsBefore ?? 0) !== 1) {
          knownBug("BUG-PATHB-1-drop-file-single-attachment", { issue: "tear-audit-2026-12-18" });
        }
        break;
    }
  },
  check(w) {
    const snap = w.snapshots.shell;
    const realDeadLeaks = (snap.leakedDeadCovers ?? []).filter((id) => id !== "nonexistent-pane-999");
    if ((snap.leakedDeadCovers ?? []).includes("nonexistent-pane-999")) {
      knownBug("BUG-PATHB-6-nonexistent-cover-leaked", { issue: "tear-audit-2026-12-18" });
    }
    assert(
      realDeadLeaks.length === 0,
      "no-leaked-cover-on-dead-pane",
      `Dead panes still have covers: ${JSON.stringify(realDeadLeaks)}`,
    );
    if (!snap.coverWorkspaceAdeSynced) {
      if (w.state.usedDirectWsClear) {
        knownBug("BUG-PATHB-3-ws-clear-cover-notifies-host", { issue: "tear-audit-2026-12-18" });
      } else {
        assert(
          false,
          "cover-workspace-shell-ade-sync",
          `Workspace covers ${JSON.stringify(snap.coveredLivePanes)} desynced from ADE ` +
            `${JSON.stringify(snap.coverSessionsInAde)}`,
        );
      }
    }
    if (snap.splitChatLeaked) {
      if (snap.mode !== "split" && snap.inspector === "chat") {
        knownBug("BUG-PATHB-2-panechat-setinspector-outside-split", { issue: "tear-audit-2026-12-18" });
      } else if (snap.mode === "split" && snap.inspector !== "chat") {
        knownBug("BUG-PATHB-4-panechat-openinspectorpane-leak", { issue: "tear-audit-2026-12-18" });
      } else {
        assert(
          false,
          "no-leaked-panechat-session",
          `PaneChat leaked while mode=${snap.mode} inspector=${snap.inspector}`,
        );
      }
    }
    if (snap.shouldTermBeAttached) {
      assert(
        snap.activeTermAttached,
        "uncovered-terminal-attached",
        `Expected active terminal attached (mode=${snap.mode}, chatTab=${snap.activeChatTabId})`,
      );
    }
    if (
      snap.chatTabCount === 0 &&
      snap.coveredLivePanes.length === 0 &&
      !snap.splitChatSessionPresent &&
      !snap.otherOptionalActive
    ) {
      assert(
        snap.adeBasicModeClean && snap.adeChatSessions === 0,
        "basic-mode-clean-when-idle",
        `Expected BasicModeClean=true when idle, got clean=${snap.adeBasicModeClean} ` +
          `chatSessions=${snap.adeChatSessions}`,
      );
    }
    if (snap.reactiveErrors > 0) {
      if ((snap.reactiveDetail ?? "").includes("workbench.go:240")) {
        knownBug("BUG-PATHB-5-postui-after-close-refreshgit-race", { issue: "tear-audit-2026-12-18" });
      } else {
        assert(
          false,
          "shell-reactive-clean",
          `Shell reactive errors: ${snap.reactiveDetail ?? snap.reactiveErrors}`,
        );
      }
    }
  },
});

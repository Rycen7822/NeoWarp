import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type BridgeAct =
  | { op: "open_blank_local" }
  | { op: "daemon_connect" }
  | { op: "daemon_disconnect" }
  | { op: "seed_and_emit_approval" }
  | { op: "open_approvals_pane" }
  | { op: "sync_approvals_partial_fail" }
  | { op: "toast_pill_burst" }
  | { op: "d7_policy_reset_race" }
  | { op: "set_theme"; themeId: "campbell" | "dark" | "light" }
  | { op: "set_locale"; locale: "en" | "zh-CN" }
  | { op: "open_settings" }
  | { op: "close_settings" }
  | { op: "deactivate_all" }
  | { op: "rpc_file_open"; focus: boolean }
  | { op: "rpc_file_diff"; focus: boolean }
  | { op: "rpc_tab_create"; tabKind: "terminal" | "chat" | "file"; focus: boolean; label?: string }
  | { op: "rpc_tab_focus"; tabId: string }
  | { op: "rpc_tab_close"; tabId: string }
  | { op: "rpc_terminal_op"; termOp: "list" | "split" | "read" | "close"; paneId?: string; focus?: boolean }
  | { op: "rpc_view_dispatch"; viewOp: "open" | "patch" | "snapshot" | "close"; focus?: boolean }
  | { op: "rpc_status_update"; title: "toast" | "status" | "progress"; key?: string; label?: string; value?: number }
  | { op: "rpc_timeout_ghost_check" };

interface BridgeReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  stack?: string;
  error?: string;
  rpcErrorCode?: number;
  focused: boolean;
  activeBefore?: string;
  activeAfter?: string;
  modeBefore?: string;
  modeAfter?: string;
  tabId?: string;
  paneId?: string;
  changed: boolean;
  deduped: boolean;
  ghostDetected: boolean;
  approvalListDiff: number;
  rulesBefore: number;
  rulesAfter: number;
  toastCollided: boolean;
  d7Converged: boolean;
  d7Detail?: string;
}

interface BridgeSnap {
  basicModeClean: boolean;
  daemonConnected: boolean;
  bridgeRegistered: boolean;
  approvalSubscribed: boolean;
  approvalsActive: boolean;
  approvalsClientWired: boolean;
  approvalsPendingCount: number;
  approvalsRulesCount: number;
  daemonPromptsCount: number;
  daemonRulesCount: number;
  mode: string;
  inspector: string;
  settingsOpen: boolean;
  settingsActive: boolean;
  activeTabKind: string;
  activeTabId: string;
  totalTabs: number;
  termTabIds: string[];
  chatTabIds: string[];
  blankTabIds: string[];
  paneIds: string[];
  toastCount: number;
  toastTimerActive: boolean;
  statusPillLen: number;
  declActive: boolean;
  declRevision: number;
  untrackedCount: number;
  ownedWritesCount: number;
  storeWritesCount: number;
  staticEffectsCount: number;
}

interface BridgeState {
  everActivatedADE: boolean;
  everOpenedApprovals: boolean;
  everConnectedDaemon: boolean;
  lastStep: number;
  roundOps: string[];
  roundHasFocusChange: boolean;
  roundHasDisconnect: boolean;
  approvalsActiveAtStepStart: boolean;
  d7RacesDone: number;
}

const bridgeHost = createGoHost<BridgeAct, BridgeReply, BridgeSnap>("desktop_bridge");

function isFocusChangingOp(a: BridgeAct): boolean {
  switch (a.op) {
    case "open_blank_local":
    case "open_approvals_pane":
    case "sync_approvals_partial_fail":
    case "d7_policy_reset_race":
    case "open_settings":
    case "close_settings":
    case "deactivate_all":
    case "rpc_tab_focus":
    case "rpc_tab_close":
      return true;
    case "rpc_file_open":
    case "rpc_file_diff":
    case "rpc_tab_create":
      return a.focus;
    case "rpc_terminal_op":
      return a.termOp === "close" || Boolean(a.focus);
    case "rpc_view_dispatch":
      return a.viewOp === "open" && Boolean(a.focus);
    default:
      return false;
  }
}

export const desktopBridgeLifecycleTest = test<BridgeAct, BridgeState, { br: typeof bridgeHost }>({
  id: "desktop-bridge-headless-lifecycle",
  description:
    "Verify DesktopBridge + Shell headless lifecycle, BasicModeClean, concurrent reverse RPCs " +
    "with remounts, lazy PaneApprovals resilience, ToastHost/StatusPillStore UI-thread safety, and D7 policy sync",
  maxSteps: 16,
  concurrency: 2,
  bug: "allow_ghost_toast",
  hosts: { br: bridgeHost },
  state: () => ({
    everActivatedADE: false,
    everOpenedApprovals: false,
    everConnectedDaemon: false,
    lastStep: -1,
    roundOps: [],
    roundHasFocusChange: false,
    roundHasDisconnect: false,
    approvalsActiveAtStepStart: false,
    d7RacesDone: 0,
  }),
  choices(w): Choice<BridgeAct>[] {
    const s = w.snapshots.br;
    const out: Choice<BridgeAct>[] = [
      choice<BridgeAct>({ op: "set_theme", themeId: "dark" }, 2),
      choice<BridgeAct>({ op: "set_theme", themeId: "light" }, 2),
      choice<BridgeAct>({ op: "set_locale", locale: "zh-CN" }, 2),
      choice<BridgeAct>({ op: "set_locale", locale: "en" }, 1),
      choice<BridgeAct>({ op: "toast_pill_burst" }, 2),
    ];

    if (!s.daemonConnected) {
      out.push(
        choice<BridgeAct>({ op: "open_blank_local" }, 2),
        choice<BridgeAct>({ op: "daemon_connect" }, 7),
      );
      if (!s.settingsActive) {
        out.push(choice<BridgeAct>({ op: "open_settings" }, 1));
      } else {
        out.push(choice<BridgeAct>({ op: "close_settings" }, 2));
      }
      return out;
    }

    out.push(
      choice<BridgeAct>({ op: "daemon_disconnect" }, 2),
      choice<BridgeAct>({ op: "seed_and_emit_approval" }, 3),
      choice<BridgeAct>({ op: "open_approvals_pane" }, 2),
      choice<BridgeAct>({ op: "deactivate_all" }, 1),
      choice<BridgeAct>({ op: "rpc_file_open", focus: false }, 3),
      choice<BridgeAct>({ op: "rpc_file_open", focus: true }, 1),
      choice<BridgeAct>({ op: "rpc_file_diff", focus: false }, 2),
      choice<BridgeAct>({ op: "rpc_tab_create", tabKind: "terminal", focus: false }, 2),
      choice<BridgeAct>({ op: "rpc_tab_create", tabKind: "chat", focus: false }, 2),
      choice<BridgeAct>({ op: "rpc_tab_create", tabKind: "file", focus: false, label: "with_path" }, 1),
      choice<BridgeAct>({ op: "rpc_terminal_op", termOp: "list" }, 2),
      choice<BridgeAct>({ op: "rpc_view_dispatch", viewOp: "open", focus: false }, 2),
      choice<BridgeAct>({ op: "rpc_view_dispatch", viewOp: "open", focus: true }, 1),
      choice<BridgeAct>({ op: "rpc_status_update", title: "toast", label: "bg-notice" }, 2),
      choice<BridgeAct>({ op: "rpc_status_update", title: "status", key: "k1", label: "Running" }, 2),
      choice<BridgeAct>({ op: "rpc_status_update", title: "progress", key: "k1", label: "Build", value: 0.5 }, 2),
      choice<BridgeAct>({ op: "rpc_timeout_ghost_check" }, 2),
    );

    if (s.daemonRulesCount > 0) {
      out.push(choice<BridgeAct>({ op: "sync_approvals_partial_fail" }, 2));
    }
    if (w.state.d7RacesDone < 1) {
      out.push(choice<BridgeAct>({ op: "d7_policy_reset_race" }, 2));
    }

    if (s.declActive) {
      out.push(
        choice<BridgeAct>({ op: "rpc_view_dispatch", viewOp: "patch" }, 2),
        choice<BridgeAct>({ op: "rpc_view_dispatch", viewOp: "close" }, 1),
      );
    }

    const allTabs = [...s.termTabIds, ...s.chatTabIds, ...s.blankTabIds];
    if (allTabs.length > 0) {
      out.push(
        choice<BridgeAct>({ op: "rpc_tab_focus", tabId: allTabs[allTabs.length - 1] }, 2),
        choice<BridgeAct>({ op: "rpc_tab_close", tabId: allTabs[0] }, 2),
      );
    }

    if (s.paneIds.length > 0) {
      const p0 = s.paneIds[0];
      out.push(choice<BridgeAct>({ op: "rpc_terminal_op", termOp: "close", paneId: p0 }, 2));
      if (s.paneIds.length < 4) {
        out.push(choice<BridgeAct>({ op: "rpc_terminal_op", termOp: "split", paneId: p0, focus: false }, 2));
      }
    }

    if (!s.settingsActive) {
      out.push(choice<BridgeAct>({ op: "open_settings" }, 1));
    } else {
      out.push(choice<BridgeAct>({ op: "close_settings" }, 2));
    }

    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      w.state.roundHasFocusChange = false;
      w.state.roundHasDisconnect = false;
      w.state.approvalsActiveAtStepStart = w.snapshots.br.approvalsActive;
    }
    w.state.roundOps.push(a.op);
    if (isFocusChangingOp(a)) w.state.roundHasFocusChange = true;
    if (a.op === "daemon_disconnect" || a.op === "deactivate_all") w.state.roundHasDisconnect = true;
    if (a.op === "daemon_connect") {
      w.state.everConnectedDaemon = true;
      w.state.everActivatedADE = true;
    }
    if (a.op === "open_approvals_pane" || a.op === "sync_approvals_partial_fail") {
      w.state.everOpenedApprovals = true;
    }
    if (a.op === "d7_policy_reset_race") {
      w.state.d7RacesDone += 1;
    }
    if (a.op === "rpc_tab_create" && a.tabKind === "chat") {
      w.state.everActivatedADE = true;
    }
    w.hosts.br.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as BridgeReply;
    assert(!r.panicked, "no-bridge-panic", `panic in ${sent.action.op}: ${r.panic ?? ""}\n${r.stack ?? ""}`);

    const act = sent.action;
    if (act.op === "rpc_timeout_ghost_check") {
      if (!w.state.roundHasDisconnect) {
        assert(!r.ghostDetected, "no-ghost-side-effect-on-timeout", "Ghost toast appeared after postUIBounded timeout");
      }
      return;
    }
    if (act.op === "toast_pill_burst") {
      assert(!r.toastCollided, "toast-auto-id-never-collides", "Auto toast ID collided with explicit toast-2");
      return;
    }
    if (act.op === "sync_approvals_partial_fail" && r.rulesBefore > 0 && !w.state.roundHasDisconnect) {
      assert(
        r.rulesAfter === r.rulesBefore,
        "partial-sync-failure-preserves-rules",
        `SyncFromDaemon wiped rules (${r.rulesBefore}->${r.rulesAfter}) on rules.list error`,
      );
      return;
    }
    if (act.op === "d7_policy_reset_race" && !w.state.roundHasDisconnect) {
      assert(r.d7Converged, "d7-self-control-policy-converges", `D7 daemon sync diverged: ${r.d7Detail ?? ""}`);
      return;
    }
    if (act.op === "seed_and_emit_approval") {
      if (
        !w.state.approvalsActiveAtStepStart &&
        !w.state.roundOps.includes("open_approvals_pane") &&
        !w.state.roundOps.includes("sync_approvals_partial_fail")
      ) {
        assert(
          r.approvalListDiff === 0,
          "approval-notify-does-not-sync-when-unmaterialized",
          `approval.list called ${r.approvalListDiff} times while PaneApprovals was not materialized`,
        );
      }
      return;
    }
    if (
      r.ok &&
      !w.state.roundHasFocusChange &&
      (act.op === "rpc_file_open" ||
        act.op === "rpc_file_diff" ||
        act.op === "rpc_tab_create" ||
        (act.op === "rpc_terminal_op" && act.termOp === "split") ||
        (act.op === "rpc_view_dispatch" && act.viewOp === "open") ||
        act.op === "rpc_status_update")
    ) {
      const wantsFocus = "focus" in act ? Boolean(act.focus) : false;
      if (!wantsFocus) {
        assert(!r.focused, "non-focus-rpc-reports-focused-false", `${act.op}(focus=false) reported focused=true`);
        assert(
          r.activeBefore === r.activeAfter && r.modeBefore === r.modeAfter,
          "non-focus-rpc-preserves-active-focus",
          `${act.op}(focus=false) stole focus: active ${r.activeBefore}->${r.activeAfter}, mode ${r.modeBefore}->${r.modeAfter}`,
        );
      }
    }
  },
  check(w) {
    const s = w.snapshots.br;

    if (!w.state.everActivatedADE) w.collect("cold-basic-mode", "lifecycle");
    if (s.bridgeRegistered) w.collect("bridge-registered", "lifecycle");
    if (!s.daemonConnected && w.state.everConnectedDaemon) w.collect("daemon-disconnected", "lifecycle");
    if (s.approvalsActive) w.collect("approvals-materialized", "approvals");
    if (s.daemonPromptsCount > 0 && !s.approvalsActive) w.collect("approval-event-while-lazy", "approvals");
    if (s.declActive) w.collect("declarative-active", "views");
    if (s.toastCount > 0) w.collect("toast-visible", "status");
    if (s.statusPillLen > 0) w.collect("status-pill-active", "status");
    if (w.state.d7RacesDone > 0) w.collect("d7-reset-race-checked", "d7");
    if (w.state.roundOps.length > 1) w.collect("concurrent-round", "concurrency");

    assert(
      s.untrackedCount === 0 &&
        s.ownedWritesCount === 0 &&
        s.storeWritesCount === 0 &&
        s.staticEffectsCount === 0,
      "bridge-reactive-clean",
      `reactive violation: untracked=${s.untrackedCount} owned=${s.ownedWritesCount} store=${s.storeWritesCount} static=${s.staticEffectsCount}`,
    );

    if (!w.state.everActivatedADE) {
      assert(s.basicModeClean, "cold-start-basic-mode-clean", "Expected BasicModeClean=true on cold start");
      assert(!s.toastTimerActive, "cold-start-zero-toast-timers", "Expected zero ToastHost timers on cold start");
    }

    if (!w.state.everOpenedApprovals) {
      assert(!s.approvalsActive, "approval-notify-no-eager-materialize", "PaneApprovals materialized eagerly");
    }

    if (s.approvalsActive && s.daemonConnected && s.bridgeRegistered) {
      assert(
        s.approvalsClientWired,
        "approvals-pane-wired-to-connected-daemon",
        "PaneApprovals opened while daemon connected, but approvals.State.DaemonClient() is nil",
      );
    }

    assert(
      s.totalTabs >= 1,
      "bridge-never-zero-tabs",
      `Total open tabs dropped to 0 (ops=${w.state.roundOps.join(",")})`,
    );
    assert(s.toastCount <= 3, "toast-queue-capped-at-3", `Toast count ${s.toastCount} exceeded 3`);
  },
});

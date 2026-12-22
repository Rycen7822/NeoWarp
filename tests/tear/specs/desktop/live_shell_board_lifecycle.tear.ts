import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Surface = "bot-a" | "bot-b" | "regular-chat" | "terminal" | "blank";

type LiveShellAct =
  | { op: "switch_surface"; surface: Surface }
  | { op: "append_live_log_and_poll" }
  | { op: "canvas_sync_and_cross_bot" }
  | { op: "openui_patch_fence_matrix" }
  | { op: "board_sync_pin_collapse_edit" }
  | { op: "toggle_live_settings"; minRefreshSec: 1 | 5; loopbackHttp: boolean }
  | { op: "deactivate_and_reenable" };

interface LiveShellReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  stack?: string;
  error?: string;
  activeSurface?: string;
  botAPaused: boolean;
  botBPaused: boolean;
  regularChatToolNil: boolean;
  logStep?: number;
  logLoss?: number;
  logMetricValid: boolean;
  statePreserved: boolean;
  crossBotBlocked: boolean;
  patchLiveFiredOnce: boolean;
  spuriousPatchDelta: number;
  collapsedPolls: number;
  closedPolls: number;
  editPreservedSource: boolean;
  livePolledWhenOpen: boolean;
  policyMinRefresh?: number;
  httpAllowed: boolean;
  httpErrorBlocked: boolean;
  pausedInSettings: boolean;
  deactivatedClean: boolean;
  registryStayedClosed: boolean;
  reenabledOk: boolean;
}

interface LiveShellSnap {
  ownedWrites: number;
  untracked: number;
  staticEffects: number;
  storeWrites: number;
  regularChatToolNil: boolean;
  regularChatPatchFires: number;
  crossBotLeaks: number;
  spuriousPatchFires: number;
  deactivateLeaks: number;
  boardsCount: number;
  rightBoardOpen: boolean;
  botsEnabled: boolean;
  activeSurface: string;
  minRefreshSec: number;
  loopbackHttpEnabled: boolean;
  httpPolls: number;
}

interface LiveShellState {
  logSteps: number;
  deactivations: number;
  lastSurface: Surface;
}

const liveShellHost = createGoHost<LiveShellAct, LiveShellReply, LiveShellSnap>(
  "live_shell_lifecycle",
);

export const liveShellBoardLifecycleTest = test<
  LiveShellAct,
  LiveShellState,
  { sh: typeof liveShellHost }
>({
  id: "live-shell-board-lifecycle",
  description:
    "Verify Desktop Live GenUI, Right Board Dock, Persistent Canvas cross-bot isolation, " +
    "openui-patch fence lifecycle, Settings live policy, and DeactivateAllOptional hygiene",
  maxSteps: 14,
  bug: "planted_live_shell_invariant",
  hosts: { sh: liveShellHost },
  state: () => ({
    logSteps: 0,
    deactivations: 0,
    lastSurface: "bot-a",
  }),
  choices(w): Choice<LiveShellAct>[] {
    const s = w.snapshots.sh;
    const nextRefresh: 1 | 5 = s.minRefreshSec === 1 ? 5 : 1;
    const nextLoopback = !s.loopbackHttpEnabled;

    const out: Choice<LiveShellAct>[] = [
      choice<LiveShellAct>({ op: "switch_surface", surface: "bot-a" }, 2),
      choice<LiveShellAct>({ op: "switch_surface", surface: "bot-b" }, 2),
      choice<LiveShellAct>({ op: "switch_surface", surface: "regular-chat" }, 2),
      choice<LiveShellAct>({ op: "switch_surface", surface: "terminal" }, 2),
      choice<LiveShellAct>({ op: "switch_surface", surface: "blank" }, 2),
      choice<LiveShellAct>({ op: "append_live_log_and_poll" }, 4),
      choice<LiveShellAct>({ op: "canvas_sync_and_cross_bot" }, 4),
      choice<LiveShellAct>({ op: "openui_patch_fence_matrix" }, 4),
      choice<LiveShellAct>({ op: "board_sync_pin_collapse_edit" }, 4),
      choice<LiveShellAct>(
        { op: "toggle_live_settings", minRefreshSec: nextRefresh, loopbackHttp: nextLoopback },
        4,
      ),
      choice<LiveShellAct>(
        { op: "toggle_live_settings", minRefreshSec: 1, loopbackHttp: true },
        2,
      ),
    ];

    if (w.state.deactivations < 2) {
      out.push(choice<LiveShellAct>({ op: "deactivate_and_reenable" }, 3));
    }
    return out;
  },
  act(w, a) {
    if (a.op === "switch_surface") {
      w.state.lastSurface = a.surface;
    }
    if (a.op === "append_live_log_and_poll") {
      w.state.logSteps += 1;
    }
    if (a.op === "deactivate_and_reenable") {
      w.state.deactivations += 1;
    }
    w.hosts.sh.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as LiveShellReply;
    assert(
      !r.panicked,
      "no-live-shell-panic",
      `panic in ${sent.action.op}: ${r.panic ?? ""}\n${r.stack ?? ""}`,
    );
    assert(
      r.ok,
      "live-shell-op-ok",
      `${sent.action.op} failed: ${r.error ?? "unknown"}`,
    );

    const a = sent.action;
    if (a.op === "switch_surface") {
      assert(
        r.activeSurface === a.surface,
        "switch-surface-active-match",
        `expected active surface ${a.surface}, got ${r.activeSurface ?? ""}`,
      );
      const expectBotAPaused = a.surface !== "bot-a";
      const expectBotBPaused = a.surface !== "bot-b";
      assert(
        r.botAPaused === expectBotAPaused && r.botBPaused === expectBotBPaused,
        "switch-surface-pause-semantics",
        `surface=${a.surface}: botAPaused=${r.botAPaused} (want ${expectBotAPaused}), ` +
          `botBPaused=${r.botBPaused} (want ${expectBotBPaused})`,
      );
      assert(
        r.regularChatToolNil,
        "switch-surface-regular-chat-isolated",
        "Regular Chat unexpectedly received OpenUI wiring",
      );
      return;
    }

    if (a.op === "append_live_log_and_poll") {
      assert(
        r.logMetricValid && r.logStep === w.state.logSteps,
        "live-log-parse-metric-valid",
        `expected valid PyTorch/tqdm/ANSI/CJK parse for step ${w.state.logSteps}, ` +
          `got step=${r.logStep ?? 0} loss=${r.logLoss ?? 0} valid=${r.logMetricValid}`,
      );
      assert(
        r.regularChatToolNil,
        "live-log-regular-chat-tool-nil",
        "Regular Chat must always have OpenUIToolHandler == nil",
      );
      return;
    }

    if (a.op === "canvas_sync_and_cross_bot") {
      assert(
        r.statePreserved,
        "canvas-state-preserved-across-sync",
        "Bot A $state runtime was lost across desktop.canvas.sync rev update",
      );
      assert(
        r.crossBotBlocked,
        "canvas-cross-bot-isolation",
        "Bot B or Regular Chat hijacked or wiped Bot A Canvas",
      );
      return;
    }

    if (a.op === "openui_patch_fence_matrix") {
      assert(
        r.patchLiveFiredOnce && r.spuriousPatchDelta === 0,
        "openui-patch-fence-only-live-closed-once",
        `expected only live closed patch fence to fire once, ` +
          `firedOnce=${r.patchLiveFiredOnce} spuriousDelta=${r.spuriousPatchDelta}`,
      );
      return;
    }

    if (a.op === "board_sync_pin_collapse_edit") {
      assert(
        r.livePolledWhenOpen,
        "board-live-polls-when-open",
        "Expanded open Right Board Dock failed to execute live loopback poll",
      );
      assert(
        r.collapsedPolls === 0 && r.closedPolls === 0,
        "board-collapsed-and-closed-zero-polls",
        `expected 0 live polls while collapsed/closed, ` +
          `got collapsedPolls=${r.collapsedPolls} closedPolls=${r.closedPolls}`,
      );
      assert(
        r.editPreservedSource,
        "board-edit-in-canvas-preserves-source",
        "editBoardInCanvas clobbered patched Board source or failed Canvas binding",
      );
      return;
    }

    if (a.op === "toggle_live_settings") {
      assert(
        r.pausedInSettings,
        "bot-paused-while-settings-open",
        "Bot session did not pause while Settings view was open",
      );
      assert(
        r.policyMinRefresh === a.minRefreshSec,
        "live-policy-min-refresh-propagated",
        `expected MinRefreshSeconds=${a.minRefreshSec}, got ${r.policyMinRefresh ?? 0}`,
      );
      if (a.loopbackHttp) {
        assert(
          r.httpAllowed,
          "loopback-http-allowed-when-enabled",
          "http.get_local failed when LiveUILoopbackHTTPEnabled=true",
        );
      } else {
        assert(
          r.httpErrorBlocked,
          "loopback-http-blocked-when-disabled",
          "http.get_local was not blocked when LiveUILoopbackHTTPEnabled=false",
        );
      }
      return;
    }

    if (a.op === "deactivate_and_reenable") {
      assert(
        r.deactivatedClean,
        "deactivate-clears-board-and-drops-stale",
        "DeactivateAllOptional leaked rightBoardOpen, boardsSig, or stale snapshot",
      );
      assert(
        r.registryStayedClosed,
        "deactivate-closed-registry-never-resurrects",
        "Closed livestream.Registry resurrected after DeactivateAllOptional",
      );
      assert(
        r.reenabledOk,
        "deactivate-clean-reenable",
        "Clean re-enable after DeactivateAllOptional failed or leaked stale board",
      );
    }
  },
  check(w) {
    const s = w.snapshots.sh;

    w.collect(`surface:${s.activeSurface}`, "surfaces");
    if (s.rightBoardOpen) w.collect("board-dock-open", "board");
    if (s.minRefreshSec === 5) w.collect("policy-min-refresh-5s", "settings");
    if (!s.loopbackHttpEnabled) w.collect("policy-loopback-disabled", "settings");
    if (w.state.logSteps > 0) w.collect("live-log-polled", "stream");
    if (w.state.deactivations > 0) w.collect("deactivated-and-reenabled", "lifecycle");

    assert(
      s.ownedWrites === 0 &&
        s.untracked === 0 &&
        s.staticEffects === 0 &&
        s.storeWrites === 0,
      "live-shell-reactive-clean",
      `reactive violation: owned=${s.ownedWrites} untracked=${s.untracked} ` +
        `static=${s.staticEffects} store=${s.storeWrites}`,
    );
    assert(
      s.regularChatToolNil && s.regularChatPatchFires === 0,
      "regular-chat-always-isolated",
      `regular chat isolation violated: toolNil=${s.regularChatToolNil} ` +
        `patchFires=${s.regularChatPatchFires}`,
    );
    assert(
      s.crossBotLeaks === 0,
      "no-cross-bot-leak",
      `detected ${s.crossBotLeaks} cross-bot Canvas isolation leak(s)`,
    );
    assert(
      s.spuriousPatchFires === 0,
      "no-spurious-patch-fires",
      `detected ${s.spuriousPatchFires} spurious historical/unclosed/duplicate openui-patch fire(s)`,
    );
    assert(
      s.deactivateLeaks === 0,
      "no-deactivate-leaks",
      `detected ${s.deactivateLeaks} deactivation or stale-refresh leak(s)`,
    );
    assert(
      s.botsEnabled,
      "bots-enabled-at-rest",
      "expected botsEnabled=true after step completion",
    );
  },
});

import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type RemountAct =
  | { op: "open_settings" }
  | { op: "close_settings" }
  | {
      op: "select_section";
      section:
        | "Appearance"
        | "Code"
        | "Features"
        | "Keyboard shortcuts"
        | "ADE & Plugins"
        | "Privacy"
        | "About";
    }
  | { op: "scroll_settings" }
  | { op: "set_theme"; themeId: "campbell" | "dark" | "light" }
  | { op: "set_locale"; locale: "en" | "zh-CN" }
  | { op: "set_bots_enabled"; enabled: boolean }
  | { op: "open_tab" }
  | { op: "close_active_tab" }
  | { op: "undo_close_tab" }
  | { op: "split_pane" }
  | { op: "close_pane" }
  | { op: "open_chat_tab"; title: string }
  | { op: "close_chat_tab" }
  | { op: "open_split_chat" }
  | { op: "close_split_chat" }
  | { op: "toggle_term_cover" };

interface RemountReply {
  ok: boolean;
  error?: string;
  diskMatchesLive: boolean;
  diskMismatchNote?: string;
}

interface RemountSnap {
  settingsActive: boolean;
  botsEnabled: boolean;
  termTabCount: number;
  activePaneCount: number;
  chatTabCount: number;
  hasSplitChat: boolean;
  hasTermCover: boolean;
  basicModeClean: boolean;
  untrackedCount: number;
  ownedWritesCount: number;
  staticEffectsCount: number;
  chatCtxMounted: boolean;
}

interface RemountState {
  expectedChatTabs: number;
  expectedSplitChat: boolean;
  expectedBotsEnabled: boolean;
}

const remountHost = createGoHost<RemountAct, RemountReply, RemountSnap>("shell_remount");

export const shellSettingsRemountTest = test<
  RemountAct,
  RemountState,
  { sh: typeof remountHost }
>({
  id: "shell-settings-remount-and-lifecycle",
  description:
    "Verify Shell Settings/theme/locale/bots reactive remounts, disk config parity, " +
    "tab/pane/chat/split/cover lifecycle, and BasicModeClean",
  maxSteps: 14,
  bug: "leak_chat_tab",
  hosts: { sh: remountHost },
  state: () => ({
    expectedChatTabs: 0,
    expectedSplitChat: false,
    expectedBotsEnabled: false,
  }),
  choices(w): Choice<RemountAct>[] {
    const s = w.snapshots.sh;
    const out: Choice<RemountAct>[] = [
      choice<RemountAct>({ op: "set_theme", themeId: "dark" }, 2),
      choice<RemountAct>({ op: "set_theme", themeId: "light" }, 2),
      choice<RemountAct>({ op: "set_theme", themeId: "campbell" }, 2),
      choice<RemountAct>({ op: "set_locale", locale: "zh-CN" }, 2),
      choice<RemountAct>({ op: "set_locale", locale: "en" }, 2),
      choice<RemountAct>({ op: "set_bots_enabled", enabled: !s.botsEnabled }, 2),
    ];
    if (s.settingsActive) {
      out.push(
        choice<RemountAct>({ op: "select_section", section: "Appearance" }, 2),
        choice<RemountAct>({ op: "select_section", section: "Code" }, 1),
        choice<RemountAct>({ op: "select_section", section: "Features" }, 2),
        choice<RemountAct>({ op: "select_section", section: "Keyboard shortcuts" }, 1),
        choice<RemountAct>({ op: "select_section", section: "ADE & Plugins" }, 2),
        choice<RemountAct>({ op: "select_section", section: "Privacy" }, 1),
        choice<RemountAct>({ op: "select_section", section: "About" }, 1),
        choice<RemountAct>({ op: "scroll_settings" }, 2),
        choice<RemountAct>({ op: "close_settings" }, 3),
      );
    } else {
      out.push(
        choice<RemountAct>({ op: "open_settings" }, 3),
        choice<RemountAct>({ op: "open_tab" }, 2),
        choice<RemountAct>({ op: "undo_close_tab" }, 1),
        choice<RemountAct>({ op: "open_chat_tab", title: "Audit Chat" }, 2),
        choice<RemountAct>({ op: "toggle_term_cover" }, 2),
      );
      if (s.termTabCount > 1) {
        out.push(choice<RemountAct>({ op: "close_active_tab" }, 2));
      }
      if (s.activePaneCount < 3) {
        out.push(choice<RemountAct>({ op: "split_pane" }, 2));
      }
      if (s.activePaneCount > 1) {
        out.push(choice<RemountAct>({ op: "close_pane" }, 2));
      }
      if (s.chatTabCount > 0) {
        out.push(choice<RemountAct>({ op: "close_chat_tab" }, 3));
      }
      if (!s.hasSplitChat) {
        out.push(choice<RemountAct>({ op: "open_split_chat" }, 2));
      } else {
        out.push(choice<RemountAct>({ op: "close_split_chat" }, 3));
      }
    }
    return out;
  },
  act(w, a) {
    if (a.op === "open_chat_tab") w.state.expectedChatTabs += 1;
    if (a.op === "close_chat_tab" && w.state.expectedChatTabs > 0) {
      w.state.expectedChatTabs -= 1;
    }
    if (a.op === "open_split_chat") w.state.expectedSplitChat = true;
    if (a.op === "close_split_chat") w.state.expectedSplitChat = false;
    if (a.op === "set_bots_enabled") w.state.expectedBotsEnabled = a.enabled;
    w.hosts.sh.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as RemountReply;
    assert(r.ok, "shell-op-ok", `${sent.action.op} failed: ${r.error ?? "unknown"}`);
    assert(
      r.diskMatchesLive,
      "settings-disk-matches-live",
      `Disk settings mismatch after ${sent.action.op}: ${r.diskMismatchNote ?? ""}`,
    );
  },
  check(w) {
    const s = w.snapshots.sh;
    assert(
      s.untrackedCount === 0 && s.ownedWritesCount === 0 && s.staticEffectsCount === 0,
      "shell-reactive-clean",
      `reactive violation: untracked=${s.untrackedCount} owned=${s.ownedWritesCount} static=${s.staticEffectsCount}`,
    );
    assert(s.termTabCount >= 1, "at-least-one-terminal-tab", `termTabCount=${s.termTabCount}`);
    assert(
      s.chatTabCount === w.state.expectedChatTabs,
      "chat-tab-count-matches-model",
      `expected chatTabCount=${w.state.expectedChatTabs}, got ${s.chatTabCount}`,
    );
    assert(
      s.hasSplitChat === w.state.expectedSplitChat,
      "split-chat-matches-model",
      `expected hasSplitChat=${w.state.expectedSplitChat}, got ${s.hasSplitChat}`,
    );
    assert(
      s.botsEnabled === w.state.expectedBotsEnabled,
      "bots-enabled-matches-model",
      `expected botsEnabled=${w.state.expectedBotsEnabled}, got ${s.botsEnabled}`,
    );
    const noActiveADE =
      s.chatTabCount === 0 && !s.hasSplitChat && !s.hasTermCover && !s.botsEnabled;
    if (noActiveADE) {
      assert(
        s.basicModeClean,
        "basic-mode-clean-when-all-ade-closed",
        "Expected BasicModeClean=true when all chat tabs, split chat, covers, and bots are closed",
      );
    }
    if (!s.settingsActive && s.hasSplitChat) {
      assert(
        s.chatCtxMounted,
        "split-chat-ctx-mounted",
        "SplitChatSession lost mounted *ui.Context after remount",
      );
    }
  },
});

type ScrollFocusAct =
  | { op: "open_settings_and_scroll" }
  | { op: "click_custom_size_toggle" }
  | { op: "set_theme"; themeId: "campbell" | "dark" | "light" }
  | { op: "set_locale"; locale: "en" | "zh-CN" }
  | { op: "set_bots_enabled"; enabled: boolean }
  | { op: "close_settings_and_check_warp_focus" };

interface ScrollFocusReply {
  ok: boolean;
  error?: string;
  customToggleY: number;
  warpFocusedTyped: boolean;
  untrackedCount: number;
  ownedWritesCount: number;
  staticEffectsCount: number;
}

interface ScrollFocusSnap {
  settingsActive: boolean;
  customToggleY: number;
  untrackedCount: number;
  ownedWritesCount: number;
  staticEffectsCount: number;
}

interface ScrollFocusState {
  scrolled: boolean;
  baselineToggleY: number;
}

const scrollHost = createGoHost<ScrollFocusAct, ScrollFocusReply, ScrollFocusSnap>(
  "shell_scroll_focus",
);

export const shellScrollFocusTest = test<
  ScrollFocusAct,
  ScrollFocusState,
  { sh: typeof scrollHost }
>({
  id: "shell-settings-scroll-and-focus-remount",
  description:
    "Verify Settings scroll offset survives theme/locale/toggle/bots remounts " +
    "and Warp input focus survives chromeRev remounts",
  maxSteps: 6,
  bug: "skip_focus",
  hosts: { sh: scrollHost },
  state: () => ({ scrolled: false, baselineToggleY: -1 }),
  choices(w): Choice<ScrollFocusAct>[] {
    if (!w.state.scrolled) {
      return [
        choice<ScrollFocusAct>({ op: "open_settings_and_scroll" }, 3),
        choice<ScrollFocusAct>({ op: "close_settings_and_check_warp_focus" }, 2),
      ];
    }
    return [
      choice<ScrollFocusAct>({ op: "click_custom_size_toggle" }, 2),
      choice<ScrollFocusAct>({ op: "set_theme", themeId: "dark" }, 2),
      choice<ScrollFocusAct>({ op: "set_theme", themeId: "light" }, 2),
      choice<ScrollFocusAct>({ op: "set_locale", locale: "zh-CN" }, 2),
      choice<ScrollFocusAct>({ op: "set_bots_enabled", enabled: true }, 2),
      choice<ScrollFocusAct>({ op: "close_settings_and_check_warp_focus" }, 2),
    ];
  },
  act(w, a) {
    w.hosts.sh.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as ScrollFocusReply;
    assert(r.ok, "scroll-focus-op-ok", `${sent.action.op} failed: ${r.error ?? "unknown"}`);
    assert(
      r.untrackedCount === 0 && r.ownedWritesCount === 0 && r.staticEffectsCount === 0,
      "scroll-focus-reactive-clean",
      `reactive violation: untracked=${r.untrackedCount} owned=${r.ownedWritesCount} static=${r.staticEffectsCount}`,
    );
    if (sent.action.op === "open_settings_and_scroll") {
      w.state.scrolled = true;
      w.state.baselineToggleY = r.customToggleY;
      return;
    }
    if (sent.action.op === "close_settings_and_check_warp_focus") {
      w.state.scrolled = false;
      assert(
        r.warpFocusedTyped,
        "warp-input-focus-survives-remount",
        "FocusActivePane() failed to focus Warp input after chromeRev remount",
      );
      return;
    }
    if (w.state.scrolled && w.state.baselineToggleY >= 0 && r.customToggleY >= 0) {
      const drift = Math.abs(r.customToggleY - w.state.baselineToggleY);
      assert(
        drift <= 80,
        "settings-scroll-preserved-across-remount",
        `Settings scroll jumped after ${sent.action.op}: beforeY=${w.state.baselineToggleY} ` +
          `afterY=${r.customToggleY} (drift=${drift}px)`,
      );
    }
  },
});

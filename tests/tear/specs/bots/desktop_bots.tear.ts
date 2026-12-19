import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "enable_bots" }
  | { op: "open_wizard" }
  | { op: "submit_template_bot" }
  | { op: "submit_direct_bot"; name: string; agent: "codex" | "pi" | "agy"; purpose: string }
  | { op: "open_chat_and_send"; chatText: string }
  | { op: "close_active_chat" }
  | { op: "disable_bots" };

interface Reply {
  ok: boolean;
  error?: string;
  botCount: number;
  wizardOpen: boolean;
  kickoffOpen: boolean;
  chatRows?: number;
}

interface Snap {
  botsEnabled: boolean;
  leftPane: string;
  wizardOpen: boolean;
  kickoffActive: boolean;
  kickoffError: string;
  botNames: string[];
  basicModeClean: boolean;
  chatTabCount: number;
  activeChatRows: number;
}

interface State {
  createdCount: number;
}

const desktop = createGoHost<Act, Reply, Snap>("desktop_bots");

export default test<Act, State, { desktop: typeof desktop }>({
  id: "desktop-bots-and-chat-e2e",
  description: "Verify Desktop New Bot Wizard (template & CJK names), Native Chat Send, and BasicModeClean teardown",
  maxSteps: 8,
  hosts: { desktop },
  state: () => ({ createdCount: 0 }),
  choices(w): Choice<Act>[] {
    const snap = w.snapshots.desktop;
    const out: Choice<Act>[] = [];
    if (!snap.botsEnabled) {
      out.push(choice<Act>({ op: "enable_bots" }, 3));
    } else if (!snap.wizardOpen) {
      out.push(
        choice<Act>({ op: "open_wizard" }, 3),
        choice<Act>({ op: "submit_direct_bot", name: "代码审查助手", agent: "codex", purpose: "审查变更" }, 2),
        choice<Act>({ op: "disable_bots" }, 1),
      );
    } else {
      out.push(
        choice<Act>({ op: "submit_template_bot" }, 4),
        choice<Act>({ op: "disable_bots" }, 1),
      );
    }
    if (snap.chatTabCount === 0) {
      out.push(choice<Act>({ op: "open_chat_and_send", chatText: "hello from tear" }, 2));
    } else {
      out.push(choice<Act>({ op: "close_active_chat" }, 2));
    }
    return out;
  },
  act(w, a) {
    w.hosts.desktop.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    assert(r.ok, "action-ok", `${sent.action.op} failed: ${r.error ?? "unknown"}`);
    if (sent.action.op === "submit_template_bot" || sent.action.op === "submit_direct_bot") {
      w.state.createdCount += 1;
      assert(
        r.botCount >= w.state.createdCount && !r.wizardOpen && !r.kickoffOpen,
        "wizard-submit-creates-bot",
        `expected >=${w.state.createdCount} persisted bots and wizard closed, ` +
          `got botCount=${r.botCount} kickoffOpen=${r.kickoffOpen} wizardOpen=${r.wizardOpen}`,
      );
    }
    if (sent.action.op === "open_chat_and_send") {
      assert(
        (r.chatRows ?? 0) >= 1,
        "chat-send-produces-row",
        `clicked Send message in ChatView with non-empty draft, expected >=1 row, got chatRows=${r.chatRows ?? 0}`,
      );
    }
  },
  check(w) {
    const snap = w.snapshots.desktop;
    assert(snap.kickoffError === "", "no-kickoff-error", `unexpected kickoff error: ${snap.kickoffError}`);
    if (!snap.botsEnabled && snap.chatTabCount === 0) {
      assert(snap.basicModeClean, "basic-mode-clean", "expected BasicModeClean when Bots off and no chats open");
    }
  },
});

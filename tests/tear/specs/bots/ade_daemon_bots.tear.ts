import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "enable_bots" }
  | { op: "disable_bots" }
  | { op: "open_chat" }
  | { op: "close_chat" }
  | { op: "rpc_bot_create"; slug: string };

interface Reply {
  ok: boolean;
  error?: string;
}

interface Snap {
  botsEnabled: boolean;
  chatSessions: number;
  daemonConnected: boolean;
  daemonSuspended: boolean;
  botSlugs: string[];
  basicModeClean: boolean;
}

interface State {
  botsEnabledBefore: boolean;
  nextSlug: number;
}

const adeHost = createGoHost<Act, Reply, Snap>("ade_daemon_bots");

export default test<Act, State, { ade: typeof adeHost }>({
  id: "ade-daemon-bots-lifecycle",
  description: "Check ADEHost BasicModeClean teardown and live-daemon DisableBots -> EnableBots un-suspension",
  maxSteps: 10,
  hosts: { ade: adeHost },
  state: () => ({ botsEnabledBefore: false, nextSlug: 1 }),
  choices(w): Choice<Act>[] {
    const s = w.snapshots.ade;
    const out: Choice<Act>[] = [
      choice<Act>({ op: s.botsEnabled ? "disable_bots" : "enable_bots" }, 3),
      choice<Act>({ op: s.chatSessions === 0 ? "open_chat" : "close_chat" }, 3),
    ];
    if (s.botsEnabled) {
      out.push(choice<Act>({ op: "rpc_bot_create", slug: `bot-${w.state.nextSlug}` }, 3));
    }
    return out;
  },
  act(w, a) {
    w.state.botsEnabledBefore = w.snapshots.ade.botsEnabled;
    if (a.op === "rpc_bot_create") {
      w.state.nextSlug += 1;
    }
    w.hosts.ade.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    if (sent.action.op === "rpc_bot_create" && w.state.botsEnabledBefore) {
      assert(
        r.ok,
        "reenabled-bots-can-create-on-live-daemon",
        `bot.create(${sent.action.slug}) failed while BotsEnabled=true: ${r.error ?? "unknown"}`,
      );
    }
  },
  check(w) {
    const s = w.snapshots.ade;
    if (!s.botsEnabled && s.chatSessions === 0) {
      assert(
        s.basicModeClean,
        "ade-basic-mode-clean",
        `ADEHost leaked live neowarpd daemon after DisableBots + CloseChatSession (daemonConnected=${s.daemonConnected})`,
      );
    }
  },
});

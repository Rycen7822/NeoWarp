import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "bot_create"; slug: "alpha" | "beta" }
  | { op: "bot_delete"; slug: "alpha" | "beta" }
  | { op: "bot_suspend"; suspended: boolean }
  | { op: "chat_send"; forceQueue: boolean }
  | { op: "chat_stop" }
  | { op: "chat_close" }
  | { op: "chat_queue_remove"; messageId: string }
  | { op: "chat_queue_reorder"; messageId: string };

interface Reply {
  ok: boolean;
  error?: string;
  messageId?: string;
  outcome?: string;
}

interface Snap {
  botSlugs: string[];
  suspended: boolean;
  chatClosed: boolean;
  queueIds: string[];
  historyCount: number;
  lastSequence: number;
}

interface State {
  lastStep: number;
  roundOps: string[];
  suspendedBefore: boolean;
  chatClosedBefore: boolean;
}

const daemonHost = createGoHost<Act, Reply, Snap>("neowarpd_rpc");

export default test<Act, State, { daemon: typeof daemonHost }>({
  id: "neowarpd-ipc-rpc",
  description: "Drive real neowarpd IPC RPCs to check bot suspension guards and closed-chat mutation guards",
  maxSteps: 10,
  concurrency: 2,
  hosts: { daemon: daemonHost },
  state: () => ({ lastStep: -1, roundOps: [], suspendedBefore: false, chatClosedBefore: false }),
  choices(w): Choice<Act>[] {
    const s = w.snapshots.daemon;
    const out: Choice<Act>[] = [
      choice<Act>({ op: "bot_create", slug: "alpha" }, 2),
      choice<Act>({ op: "bot_suspend", suspended: !s.suspended }, 2),
      choice<Act>({ op: "chat_send", forceQueue: true }, 3),
      choice<Act>({ op: "chat_send", forceQueue: false }, 2),
      choice<Act>({ op: "chat_stop" }, 1),
      choice<Act>({ op: "chat_close" }, 2),
    ];
    if (s.botSlugs.includes("alpha")) {
      out.push(choice<Act>({ op: "bot_delete", slug: "alpha" }, 1));
    }
    if (s.queueIds.length > 0) {
      const id = s.queueIds[0];
      out.push(
        choice<Act>({ op: "chat_queue_reorder", messageId: id }, 2),
        choice<Act>({ op: "chat_queue_remove", messageId: id }, 2),
      );
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      w.state.suspendedBefore = w.snapshots.daemon.suspended;
      w.state.chatClosedBefore = w.snapshots.daemon.chatClosed;
    }
    w.state.roundOps.push(a.op);
    w.hosts.daemon.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    if (sent.action.op === "bot_create" && w.state.suspendedBefore && !w.state.roundOps.includes("bot_suspend")) {
      assert(!r.ok, "suspended-blocks-bot-create", "bot.create succeeded while bots runtime was suspended");
    }
    if (
      w.state.chatClosedBefore &&
      (sent.action.op === "chat_send" ||
        sent.action.op === "chat_stop" ||
        sent.action.op === "chat_queue_remove" ||
        sent.action.op === "chat_queue_reorder")
    ) {
      assert(!r.ok, "closed-chat-blocks-mutation", `${sent.action.op} succeeded on already-closed chat session`);
    }
  },
  cover: {
    "chat-closed-seen": 5,
    "bot-suspended-seen": 5,
  },
  check(w) {
    const s = w.snapshots.daemon;
    if (s.chatClosed) w.collect("chat-closed-seen");
    if (s.suspended) w.collect("bot-suspended-seen");
    assert(new Set(s.botSlugs).size === s.botSlugs.length, "unique-rpc-bot-slugs", "duplicate bot slugs");
  },
});

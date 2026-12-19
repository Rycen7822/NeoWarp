import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "admit_send"; mode: "queue" | "steer"; forceQueue?: boolean; agent?: string; perm?: string }
  | { op: "set_active_turn"; active: boolean }
  | { op: "settle_pending"; state: "accepted" | "rejected" }
  | { op: "acquire_lease"; owner: string }
  | { op: "release_lease"; owner: string }
  | { op: "edit_card"; owner: string; agent?: string; perm?: string }
  | { op: "send_all"; staleRev: boolean }
  | { op: "set_pause"; reason: "stopped" | "failed"; usageLimit?: boolean }
  | { op: "resume_queue" }
  | { op: "recover_crash" }
  | { op: "advance_clock" };

interface Reply {
  ok: boolean;
  error?: string;
  outcome?: string;
  messageId?: string;
  effectiveMode?: string;
  dispatched?: string[];
  returnedIds?: string[];
  unknownIds?: string[];
}

interface Snap {
  activeTurn: string;
  permMode: string;
  paused: boolean;
  hasActiveLease: boolean;
  waitingIds: string[];
  editingIds: string[];
  pendingSubIds: string[];
  unknownSubIds: string[];
  queueRevision: string;
}

interface State {
  lastStep: number;
  roundOps: string[];
  waitingBefore: number;
  permBefore: string;
}

const permRank: Record<string, number> = {
  ask: 0,
  "accept-edits": 1,
  auto: 2,
  "full-access": 3,
  own: 4,
};

const deliveryHost = createGoHost<Act, Reply, Snap>("chat_delivery");

export default test<Act, State, { delivery: typeof deliveryHost }>({
  id: "chat-delivery-queue",
  description: "Check FIFO queueing, permission clamping, edit lease barrier, SendAll CAS, and crash recovery",
  maxSteps: 14,
  concurrency: 2,
  hosts: { delivery: deliveryHost },
  state: () => ({ lastStep: -1, roundOps: [], waitingBefore: 0, permBefore: "ask" }),
  choices(w): Choice<Act>[] {
    const s = w.snapshots.delivery;
    const out: Choice<Act>[] = [
      choice<Act>({ op: "admit_send", mode: "queue" }, 3),
      choice<Act>({ op: "admit_send", mode: "queue", forceQueue: true }, 2),
      choice<Act>({ op: "admit_send", mode: "queue", agent: "pi", perm: "full-access" }, 1),
      choice<Act>({ op: "admit_send", mode: "steer" }, 1),
      choice<Act>({ op: "set_active_turn", active: s.activeTurn === "" }, 2),
      choice<Act>({ op: "set_pause", reason: "stopped" }, 1),
      choice<Act>({ op: "recover_crash" }, 1),
    ];
    if (s.pendingSubIds.length > 0) {
      out.push(choice<Act>({ op: "settle_pending", state: "accepted" }, 2));
    }
    if (s.paused) {
      out.push(choice<Act>({ op: "resume_queue" }, 2));
    }
    if (s.waitingIds.length > 0) {
      out.push(
        choice<Act>({ op: "acquire_lease", owner: "o1" }, 2),
        choice<Act>({ op: "edit_card", owner: "o1", perm: "full-access" }, 1),
        choice<Act>({ op: "send_all", staleRev: false }, 2),
        choice<Act>({ op: "send_all", staleRev: true }, 1),
      );
    }
    if (s.hasActiveLease) {
      out.push(
        choice<Act>({ op: "release_lease", owner: "o1" }, 2),
        choice<Act>({ op: "advance_clock" }, 1),
      );
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      w.state.waitingBefore = w.snapshots.delivery.waitingIds.length;
      w.state.permBefore = w.snapshots.delivery.permMode || "ask";
    }
    w.state.roundOps.push(a.op);
    w.hosts.delivery.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    if (sent.action.op === "admit_send" && sent.action.mode === "queue" && r.ok) {
      if (w.state.waitingBefore > 0 && !sent.action.forceQueue && !w.state.roundOps.includes("send_all")) {
        assert(
          r.outcome === "queued",
          "no-queue-jump-past-waiting-cards",
          `admit_send returned outcome=${r.outcome} while ${w.state.waitingBefore} waiting cards already queued`,
        );
      }
      if (r.effectiveMode && w.state.permBefore in permRank && r.effectiveMode in permRank) {
        assert(
          permRank[r.effectiveMode] <= permRank[w.state.permBefore],
          "no-permission-widening-on-send",
          `permission widened from ${w.state.permBefore} to ${r.effectiveMode}`,
        );
      }
    }
    if (sent.action.op === "send_all" && sent.action.staleRev) {
      assert(!r.ok, "stale-revision-rejected", "send_all with stale revision must fail");
    }
    if (sent.action.op === "recover_crash" && r.ok && !w.state.roundOps.includes("admit_send") && !w.state.roundOps.includes("send_all")) {
      assert(
        w.snapshots.delivery.pendingSubIds.length === 0,
        "crash-recovery-clears-pending",
        `pending submissions still present after crash recovery: ${w.snapshots.delivery.pendingSubIds.join(",")}`,
      );
    }
  },
  check(w) {
    const s = w.snapshots.delivery;
    const allCardIds = [...s.waitingIds, ...s.editingIds];
    assert(
      new Set(allCardIds).size === allCardIds.length,
      "unique-active-queue-cards",
      `duplicate queue card IDs: ${allCardIds.join(",")}`,
    );
  },
});

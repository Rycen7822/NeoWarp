import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "reserve_owner"; expectedFence: number; deathProven: boolean }
  | { op: "prove_owner"; fence: number }
  | { op: "renew_lease"; fence: number }
  | { op: "release_owner"; fence: number; deathProven: boolean }
  | { op: "advance_clock" }
  | { op: "append_item" }
  | { op: "execute_rewind"; providerOutcome: "ok" | "refused" | "unknown"; restoreFiles: boolean }
  | { op: "recover_rewind"; providerOutcome: "ok" | "refused" | "unknown" }
  | { op: "switch_harness"; targetAgent: "codex" | "pi" | "agy"; perm: "ask" | "auto" | "full-access" }
  | { op: "commit_harness" };

interface Reply {
  ok: boolean;
  error?: string;
  fence?: number;
  phase?: string;
  filesRestored?: boolean | null;
  effectiveMode?: string;
  newEpoch?: string;
}

interface Snap {
  claimStatus: string;
  runtimeFence: number;
  ownerPid: number;
  possiblyWriting: boolean;
  verdict: string;
  epoch: string;
  providerKind: string;
  permMode: string;
  latestRewindPhase: string;
  itemCount: number;
}

interface State {
  lastStep: number;
  roundOps: string[];
  lastRewindPhaseBefore: string;
  possiblyWritingBefore: boolean;
  permBefore: string;
}

const permRank: Record<string, number> = {
  ask: 0,
  "accept-edits": 1,
  auto: 2,
  "full-access": 3,
  own: 4,
};

const handoffHost = createGoHost<Act, Reply, Snap>("chat_handoff");

export default test<Act, State, { handoff: typeof handoffHost }>({
  id: "chat-handoff-and-rewind",
  description: "Check fail-closed single-writer leases, 5-stage crash-safe rewind, and harness switch permission clamping",
  maxSteps: 14,
  concurrency: 2,
  hosts: { handoff: handoffHost },
  state: () => ({ lastStep: -1, roundOps: [], lastRewindPhaseBefore: "", possiblyWritingBefore: false, permBefore: "ask" }),
  choices(w): Choice<Act>[] {
    const s = w.snapshots.handoff;
    return [
      choice<Act>({ op: "reserve_owner", expectedFence: s.runtimeFence, deathProven: false }, 3),
      choice<Act>({ op: "reserve_owner", expectedFence: s.runtimeFence, deathProven: true }, 1),
      choice<Act>({ op: "prove_owner", fence: s.runtimeFence }, 2),
      choice<Act>({ op: "renew_lease", fence: s.runtimeFence }, 1),
      choice<Act>({ op: "release_owner", fence: s.runtimeFence, deathProven: false }, 1),
      choice<Act>({ op: "release_owner", fence: s.runtimeFence, deathProven: true }, 2),
      choice<Act>({ op: "advance_clock" }, 1),
      choice<Act>({ op: "append_item" }, 2),
      choice<Act>({ op: "execute_rewind", providerOutcome: "ok", restoreFiles: false }, 2),
      choice<Act>({ op: "execute_rewind", providerOutcome: "unknown", restoreFiles: false }, 2),
      choice<Act>({ op: "execute_rewind", providerOutcome: "refused", restoreFiles: false }, 1),
      choice<Act>({ op: "recover_rewind", providerOutcome: "ok" }, 2),
      choice<Act>({ op: "switch_harness", targetAgent: "agy", perm: "full-access" }, 1),
      choice<Act>({ op: "switch_harness", targetAgent: "codex", perm: "ask" }, 1),
      choice<Act>({ op: "commit_harness" }, 1),
    ];
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      const s = w.snapshots.handoff;
      w.state.lastRewindPhaseBefore = s.latestRewindPhase;
      w.state.possiblyWritingBefore = s.possiblyWriting;
      w.state.permBefore = s.permMode || "ask";
    }
    w.state.roundOps.push(a.op);
    w.hosts.handoff.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    if (
      sent.action.op === "reserve_owner" &&
      !sent.action.deathProven &&
      w.state.possiblyWritingBefore &&
      !w.state.roundOps.includes("release_owner")
    ) {
      assert(!r.ok, "fail-closed-reserve-without-death-proof", "reserve_owner succeeded without death proof while possiblyWriting=true");
    }
    if (
      sent.action.op === "execute_rewind" &&
      w.state.lastRewindPhaseBefore === "prepared" &&
      !w.state.roundOps.includes("recover_rewind")
    ) {
      assert(!r.ok, "pending-rewind-blocks-second-rewind", `second execute_rewind succeeded while previous rewind was prepared`);
    }
    if (sent.action.op === "recover_rewind" && r.ok) {
      assert(r.filesRestored !== true, "deferred-recovery-never-restores-files", "recover_rewind restored disk files");
    }
    if (sent.action.op === "switch_harness" && r.ok && r.effectiveMode) {
      assert(
        (permRank[r.effectiveMode] ?? 0) <= (permRank[w.state.permBefore] ?? 0),
        "harness-switch-no-permission-widening",
        `harness switch widened permission from ${w.state.permBefore} to ${r.effectiveMode}`,
      );
    }
  },
  check(w) {
    const s = w.snapshots.handoff;
    if (s.claimStatus === "active" && s.ownerPid > 0) {
      assert(s.possiblyWriting, "active-owner-possibly-writing", "active owner with PID must report possiblyWriting=true");
    }
  },
});

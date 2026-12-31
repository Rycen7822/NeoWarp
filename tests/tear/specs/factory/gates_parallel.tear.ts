import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type GatesAct =
  | { op: "start_gate_run" }
  | { op: "start_parallel_run"; failBranchId?: string }
  | { op: "create_l1_tool_approval" }
  | {
      op: "gate_vote";
      apprAlias: string;
      targetRisk: "L1" | "L3";
      caller: "human_desktop" | "bot";
      actor: string;
      decision: "approve" | "reject";
      spoofL1?: boolean;
    }
  | { op: "cancel_run"; runAlias: string };

interface GatesReply {
  ok: boolean;
  statusCode: number;
  busyError: boolean;
  runAlias?: string;
  apprAlias?: string;
  runStatus?: string;
  approvalStatus?: string;
  approvedCount?: number;
  pendingMoreVotes?: boolean;
  runResumed?: boolean;
  error?: string;
}

interface GatesSnap {
  runs: { alias: string; status: string }[];
  pendingApprovals: { alias: string; riskLevel: string; status: string; voteCount: number }[];
  waitingHumanWithRunningStageCount: number;
  orphanPendingApprovalCount: number;
  botDecidedL3Count: number;
  doubleVoteApprovalCount: number;
  cancelledRunWithFailedStageCount: number;
  duplicateSucceededBranchCount: number;
  busyErrors: number;
}

interface GatesState {
  sawGateWait: boolean;
  sawQuorumApproved: boolean;
  sawDoubleVoteRejected: boolean;
  sawBotL3Denied: boolean;
  sawBotL1Approved: boolean;
  sawParallelRun: boolean;
  sawCancel: boolean;
}

const gatesHost = createGoHost<GatesAct, GatesReply, GatesSnap>("factory_gates_parallel");

export default test<GatesAct, GatesState, { gates: typeof gatesHost }>({
  id: "factory-gates-parallel",
  description:
    "Concurrent Phase 2 invariants for zero-slot waiting_human gates, RBAC anti-double-vote, L3 bot redline, parallel branches, and cancel races",
  bug: "plant_bot_l3_bypass",
  maxSteps: 14,
  concurrency: 3,
  hosts: { gates: gatesHost },
  state: () => ({
    sawGateWait: false,
    sawQuorumApproved: false,
    sawDoubleVoteRejected: false,
    sawBotL3Denied: false,
    sawBotL1Approved: false,
    sawParallelRun: false,
    sawCancel: false,
  }),
  choices(w): Choice<GatesAct>[] {
    const s = w.snapshots.gates;
    const out: Choice<GatesAct>[] = [
      choice<GatesAct>({ op: "start_gate_run" }, s.runs.length < 4 ? 5 : 1),
      choice<GatesAct>({ op: "start_parallel_run" }, 3),
      choice<GatesAct>({ op: "start_parallel_run", failBranchId: "b-1" }, 2),
      choice<GatesAct>({ op: "create_l1_tool_approval" }, 3),
    ];

    for (const appr of s.pendingApprovals.slice(0, 3)) {
      if (appr.riskLevel === "L1") {
        out.push(
          choice<GatesAct>(
            { op: "gate_vote", apprAlias: appr.alias, targetRisk: "L1", caller: "bot", actor: "bot:sup", decision: "approve", spoofL1: true },
            5,
          ),
        );
      } else {
        out.push(
          choice<GatesAct>(
            { op: "gate_vote", apprAlias: appr.alias, targetRisk: "L3", caller: "bot", actor: "bot:sup", decision: "approve" },
            4,
          ),
          choice<GatesAct>(
            { op: "gate_vote", apprAlias: appr.alias, targetRisk: "L3", caller: "bot", actor: "bot:sup", decision: "approve", spoofL1: true },
            4,
          ),
          choice<GatesAct>(
            { op: "gate_vote", apprAlias: appr.alias, targetRisk: "L3", caller: "human_desktop", actor: "alice", decision: "approve" },
            5,
          ),
          choice<GatesAct>(
            { op: "gate_vote", apprAlias: appr.alias, targetRisk: "L3", caller: "human_desktop", actor: "bob", decision: "approve" },
            5,
          ),
          choice<GatesAct>(
            { op: "gate_vote", apprAlias: appr.alias, targetRisk: "L3", caller: "human_desktop", actor: "carol", decision: "reject" },
            2,
          ),
        );
      }
    }

    for (const run of s.runs.slice(0, 3)) {
      if (run.status === "waiting_human" || run.status === "running" || run.status === "queued") {
        out.push(choice<GatesAct>({ op: "cancel_run", runAlias: run.alias }, 3));
      }
    }
    return out;
  },
  act(w, a) {
    w.hosts.gates.send(a);
  },
  reply(w, sent, r) {
    const a = sent.action;
    assert(!r.busyError, "gates-no-sqlite-busy", `SQLITE_BUSY on ${a.op}: ${String(r.error ?? "")}`);

    if (a.op === "start_gate_run" && r.ok && r.runStatus === "waiting_human") {
      w.state.sawGateWait = true;
    }
    if (a.op === "start_parallel_run" && r.ok) {
      w.state.sawParallelRun = true;
    }
    if (a.op === "cancel_run" && r.ok) {
      w.state.sawCancel = true;
    }
    if (a.op === "gate_vote") {
      if (a.caller === "bot" && a.targetRisk === "L3") {
        assert(!r.ok, "gates-bot-l3-denied", `bot caller unexpectedly succeeded on L3 gate ${a.apprAlias}`);
        expect(r.statusCode, "gates-bot-l3-403").toEqual(403);
        w.state.sawBotL3Denied = true;
      }
      if (a.caller === "bot" && a.targetRisk === "L1" && r.ok) {
        w.state.sawBotL1Approved = true;
      }
      if (a.caller === "human_desktop") {
        if (r.ok && r.approvalStatus === "approved") {
          w.state.sawQuorumApproved = true;
        }
        if (!r.ok && r.statusCode === 409 && String(r.error ?? "").includes("already recorded")) {
          w.state.sawDoubleVoteRejected = true;
        }
      }
    }
  },
  cover: {
    "gate-wait": 30,
    "quorum-approved": 15,
    "bot-l3-denied": 15,
    "bot-l1-approved": 10,
    "parallel-run": 20,
    "cancel-run": 10,
  },
  check(w) {
    const s = w.snapshots.gates;
    if (w.state.sawGateWait) w.collect("gate-wait");
    if (w.state.sawQuorumApproved) w.collect("quorum-approved");
    if (w.state.sawDoubleVoteRejected) w.collect("double-vote-rejected");
    if (w.state.sawBotL3Denied) w.collect("bot-l3-denied");
    if (w.state.sawBotL1Approved) w.collect("bot-l1-approved");
    if (w.state.sawParallelRun) w.collect("parallel-run");
    if (w.state.sawCancel) w.collect("cancel-run");

    expect(s.busyErrors, "gates-inv-zero-sqlite-busy").toEqual(0);
    expect(s.waitingHumanWithRunningStageCount, "gates-inv-waiting-human-zero-slots").toEqual(0);
    expect(s.orphanPendingApprovalCount, "gates-inv-zero-orphan-pending-approvals").toEqual(0);
    expect(s.botDecidedL3Count, "gates-inv-zero-bot-l3-decisions").toEqual(0);
    expect(s.doubleVoteApprovalCount, "gates-inv-zero-double-votes").toEqual(0);
    expect(s.cancelledRunWithFailedStageCount, "gates-inv-cancelled-never-failed").toEqual(0);
    expect(s.duplicateSucceededBranchCount, "gates-inv-no-duplicate-succeeded-branch").toEqual(0);
  },
});

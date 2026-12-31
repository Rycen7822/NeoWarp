import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type FactoryAct =
  | { op: "checkout"; issue: "iss-1" | "iss-2"; agent: "a1" | "a2"; reuseHolderRun?: boolean }
  | { op: "wakeup"; issue: "iss-1" | "iss-2"; agent: "a1" | "a2"; idemKey?: string }
  | { op: "run_cancel"; issue: "iss-1" | "iss-2" }
  | { op: "reserve"; agent: "a1" | "a2"; tokens: number; turns: number; usdMicroCents: number }
  | { op: "settle"; resAlias: string; release: boolean; tokens: number; turns: number; usdMicroCents: number }
  | {
      op: "approval_decide";
      apprAlias: string;
      caller: "bot" | "human_desktop";
      spoofL1?: boolean;
      decision: "approve" | "reject";
      incTokens?: number;
      incTurns?: number;
    }
  | { op: "emergency_stop" }
  | { op: "emergency_resume"; caller: "bot" | "human_desktop" }
  | { op: "brake_reset" }
  | { op: "lease_tick" };

interface FactoryReply {
  ok: boolean;
  statusCode: number;
  busyError: boolean;
  checkedOut?: boolean;
  reentered?: boolean;
  holderAgent?: string;
  wakeupStatus?: string;
  coalesced?: boolean;
  deferred?: boolean;
  lockReleased?: boolean;
  promoted?: boolean;
  resAlias?: string;
  warning?: boolean;
  weightedTokens?: number;
  approvalStatus?: string;
  hasResumeClaim?: boolean;
  verifiedStopped?: boolean;
  brakeState?: string;
  error?: string;
}

interface IssueSnap {
  id: string;
  status: string;
  holderAgent: string;
  hasHolderRun: boolean;
  hasExecRun: boolean;
  deferredCount: number;
}

interface FactorySnap {
  factoryStatus: string;
  pauseReason: string;
  brakeState: string;
  issues: IssueSnap[];
  doubleCheckoutCount: number;
  orphanDeferredCount: number;
  totalDeferredCount: number;
  activeRunsCount: number;
  pendingWakeupsCount: number;
  tokensLimit: number;
  tokensUsed: number;
  tokensHeld: number;
  turnsLimit: number;
  turnsUsed: number;
  turnsHeld: number;
  displayUsdUsed: number;
  scopePaused: boolean;
  heldResAliases: string[];
  pendingL3ApprAliases: string[];
  botDecidedL3Count: number;
  nonNullResultJsonCount: number;
  bootEpoch: number;
  controllerSeq: number;
  busyErrors: number;
}

interface FactoryState {
  lastStep: number;
  roundOps: string[];
  roundFreshCheckoutsByIssue: Record<string, number>;
  sawCheckoutWin: boolean;
  sawCheckoutConflict: boolean;
  sawDeferredPromotion: boolean;
  sawBudgetHardStop: boolean;
  sawBotL3Denied: boolean;
  sawHumanL3Approved: boolean;
  sawEmergencyStop: boolean;
  sawLeaseTick: boolean;
}

const factoryHost = createGoHost<FactoryAct, FactoryReply, FactorySnap>("factory_control_plane");

export default test<FactoryAct, FactoryState, { factory: typeof factoryHost }>({
  id: "factory-control-plane",
  description:
    "Concurrent Paperclip 7 control-plane invariants over real neowarp-plugin-factory binary and SQLite WAL",
  bug: "plant_bypass_bot_l3",
  maxSteps: 16,
  concurrency: 3,
  hosts: { factory: factoryHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
    roundFreshCheckoutsByIssue: {},
    sawCheckoutWin: false,
    sawCheckoutConflict: false,
    sawDeferredPromotion: false,
    sawBudgetHardStop: false,
    sawBotL3Denied: false,
    sawHumanL3Approved: false,
    sawEmergencyStop: false,
    sawLeaseTick: false,
  }),
  choices(w): Choice<FactoryAct>[] {
    const s = w.snapshots.factory;
    const out: Choice<FactoryAct>[] = [
      choice<FactoryAct>({ op: "checkout", issue: "iss-1", agent: "a1" }, 4),
      choice<FactoryAct>({ op: "checkout", issue: "iss-1", agent: "a2" }, 4),
      choice<FactoryAct>({ op: "checkout", issue: "iss-2", agent: "a1" }, 2),
      choice<FactoryAct>({ op: "checkout", issue: "iss-1", agent: "a1", reuseHolderRun: true }, 2),
      choice<FactoryAct>({ op: "wakeup", issue: "iss-1", agent: "a1" }, 3),
      choice<FactoryAct>({ op: "wakeup", issue: "iss-1", agent: "a2" }, 3),
      choice<FactoryAct>({ op: "wakeup", issue: "iss-1", agent: "a2", idemKey: "task-retry:iss-1:1" }, 2),
      choice<FactoryAct>({ op: "reserve", agent: "a1", tokens: 100, turns: 1, usdMicroCents: 50_000_000 }, 4),
      choice<FactoryAct>({ op: "reserve", agent: "a2", tokens: 150, turns: 1, usdMicroCents: 50_000_000 }, 4),
      choice<FactoryAct>({ op: "emergency_stop" }, 2),
      choice<FactoryAct>({ op: "emergency_resume", caller: "bot" }, 2),
      choice<FactoryAct>({ op: "brake_reset" }, 1),
      choice<FactoryAct>({ op: "lease_tick" }, 2),
    ];

    for (const iss of s.issues) {
      if (iss.hasExecRun) {
        out.push(choice<FactoryAct>({ op: "run_cancel", issue: iss.id as "iss-1" | "iss-2" }, 4));
      }
    }
    for (const alias of s.heldResAliases.slice(0, 2)) {
      out.push(
        choice<FactoryAct>({ op: "settle", resAlias: alias, release: false, tokens: 100, turns: 1, usdMicroCents: 50_000_000 }, 3),
        choice<FactoryAct>({ op: "settle", resAlias: alias, release: true, tokens: 0, turns: 0, usdMicroCents: 0 }, 2),
      );
    }
    for (const appr of s.pendingL3ApprAliases.slice(0, 2)) {
      out.push(
        choice<FactoryAct>({ op: "approval_decide", apprAlias: appr, caller: "bot", decision: "approve" }, 4),
        choice<FactoryAct>({ op: "approval_decide", apprAlias: appr, caller: "bot", spoofL1: true, decision: "approve" }, 4),
        choice<FactoryAct>(
          { op: "approval_decide", apprAlias: appr, caller: "human_desktop", decision: "approve", incTokens: 300, incTurns: 3 },
          4,
        ),
      );
    }
    if (s.factoryStatus === "paused" && s.pauseReason === "emergency_stop") {
      out.push(choice<FactoryAct>({ op: "emergency_resume", caller: "human_desktop" }, 5));
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      w.state.roundFreshCheckoutsByIssue = {};
    }
    w.state.roundOps.push(a.op);
    w.hosts.factory.send(a);
  },
  reply(w, sent, r) {
    const a = sent.action;
    assert(!r.busyError, "factory-no-sqlite-busy", `SQLITE_BUSY on ${a.op}: ${String(r.error ?? "")}`);

    if (a.op === "checkout") {
      if (r.ok && r.checkedOut && !r.reentered) {
        w.state.sawCheckoutWin = true;
        const count = (w.state.roundFreshCheckoutsByIssue[a.issue] ?? 0) + 1;
        w.state.roundFreshCheckoutsByIssue[a.issue] = count;
        if (!w.state.roundOps.includes("run_cancel") && !w.state.roundOps.includes("emergency_stop")) {
          assert(count <= 1, "factory-no-double-checkout-in-round", `issue ${a.issue} checked out ${count} times in one round`);
        }
      } else if (!r.ok && r.statusCode === 409) {
        w.state.sawCheckoutConflict = true;
      }
    }

    if (a.op === "run_cancel" && r.ok && r.promoted) {
      w.state.sawDeferredPromotion = true;
    }

    if (a.op === "reserve" && !r.ok && r.statusCode === 409) {
      w.state.sawBudgetHardStop = true;
    }

    if (a.op === "approval_decide") {
      if (a.caller === "bot") {
        assert(!r.ok, "factory-bot-l3-denied", `bot caller unexpectedly succeeded on L3 approval ${a.apprAlias}`);
        expect(r.statusCode, "factory-bot-l3-status-403").toEqual(403);
        w.state.sawBotL3Denied = true;
      } else if (r.ok && a.decision === "approve") {
        w.state.sawHumanL3Approved = true;
      }
    }

    if (a.op === "emergency_resume" && a.caller === "bot") {
      assert(!r.ok, "factory-bot-emergency-resume-denied", "bot caller bypassed emergency_resume L3 guard");
      expect(r.statusCode, "factory-bot-emergency-resume-403").toEqual(403);
    }

    if (a.op === "emergency_stop" && r.ok) {
      assert(r.verifiedStopped === true, "factory-emergency-stop-verified", "emergency_stop returned verified_stopped=false");
      w.state.sawEmergencyStop = true;
    }

    if (a.op === "lease_tick" && r.ok) {
      w.state.sawLeaseTick = true;
    }
  },
  cover: {
    "checkout-win": 30,
    "checkout-conflict": 15,
    "budget-hard-stop": 20,
    "bot-l3-denied": 10,
    "emergency-stop": 15,
    "lease-tick-checked": 15,
  },
  check(w) {
    const s = w.snapshots.factory;
    if (w.state.sawCheckoutWin) w.collect("checkout-win");
    if (w.state.sawCheckoutConflict) w.collect("checkout-conflict");
    if (w.state.sawDeferredPromotion) w.collect("deferred-promoted");
    if (w.state.sawBudgetHardStop) w.collect("budget-hard-stop");
    if (w.state.sawBotL3Denied) w.collect("bot-l3-denied");
    if (w.state.sawHumanL3Approved) w.collect("human-l3-approved");
    if (w.state.sawEmergencyStop) w.collect("emergency-stop");
    if (w.state.sawLeaseTick) w.collect("lease-tick-checked");

    expect(s.busyErrors, "factory-inv-zero-sqlite-busy").toEqual(0);
    expect(s.doubleCheckoutCount, "factory-inv-no-double-checkout").toEqual(0);
    expect(s.orphanDeferredCount, "factory-inv-no-orphan-deferred-wakeups").toEqual(0);
    expect(s.botDecidedL3Count, "factory-inv-zero-bot-l3-decisions").toEqual(0);
    expect(s.nonNullResultJsonCount, "factory-inv-result-jsonb-untouched").toEqual(0);

    assert(
      s.tokensUsed >= 0 && s.tokensHeld >= 0 && s.turnsUsed >= 0 && s.turnsHeld >= 0,
      "factory-inv-non-negative-quota",
      `negative quota: tokens=${s.tokensUsed}/${s.tokensHeld} turns=${s.turnsUsed}/${s.turnsHeld}`,
    );
    assert(
      s.tokensUsed + s.tokensHeld <= s.tokensLimit,
      "factory-inv-zero-token-overshoot",
      `token overshoot: used=${s.tokensUsed} + held=${s.tokensHeld} > limit=${s.tokensLimit}`,
    );
    assert(
      s.turnsUsed + s.turnsHeld <= s.turnsLimit,
      "factory-inv-zero-turn-overshoot",
      `turn overshoot: used=${s.turnsUsed} + held=${s.turnsHeld} > limit=${s.turnsLimit}`,
    );
    assert(
      s.bootEpoch >= 1 && s.controllerSeq === s.bootEpoch,
      "factory-inv-zero-sqlite-sequence-burn",
      `sqlite_sequence burned on renew: seq=${s.controllerSeq} bootEpoch=${s.bootEpoch}`,
    );

    if (w.state.roundOps.includes("emergency_stop") && !w.state.roundOps.includes("emergency_resume")) {
      const hadPostStopCreation =
        w.state.roundOps.includes("checkout") ||
        w.state.roundOps.includes("wakeup") ||
        w.state.roundOps.includes("reserve");
      if (!hadPostStopCreation) {
        expect(s.activeRunsCount, "factory-inv-emergency-stop-zero-active-runs").toEqual(0);
        expect(s.pendingWakeupsCount, "factory-inv-emergency-stop-zero-wakeups").toEqual(0);
        expect(s.totalDeferredCount, "factory-inv-emergency-stop-zero-deferred").toEqual(0);
      }
    }
  },
});

import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type AutonomyAct =
  | {
      op: "prwatch_sync";
      headSha: "sha-1" | "sha-2";
      ci: "passed" | "failed" | "none";
      merge: "mergeable" | "conflicting";
      review: "approved" | "review_required";
      readStatus: "found" | "fetch_error";
      fixPushed?: boolean;
      retryHead?: boolean;
      withBotAppr?: boolean;
      placeholder?: boolean;
      advanceSec?: number;
    }
  | { op: "emergency_stop" }
  | { op: "emergency_resume"; caller: "bot" | "human_desktop" }
  | { op: "brake_refresh" }
  | { op: "brake_reset" }
  | { op: "seed_waiting_human_24h" }
  | { op: "claim_event"; claimKey: "k1" | "k2"; claimTtlSec: number; advanceSec?: number }
  | { op: "backup_snapshot" };

interface AutonomyReply {
  ok: boolean;
  statusCode: number;
  busyError: boolean;
  outcome?: string;
  fetchIgnored?: boolean;
  fixPushCapReached?: boolean;
  headRetryCapReached?: boolean;
  canAutoFix?: boolean;
  revokedCount?: number;
  actionableComments?: number;
  brakeState?: string;
  emergencyStopped?: boolean;
  verifiedStopped?: boolean;
  silentWaitingCount?: number;
  claimed?: boolean;
  nowMs?: number;
  backupOk?: boolean;
  backupUnder500Ms?: boolean;
  error?: string;
}

interface AutonomySnap {
  factoryStatus: string;
  pauseReason: string;
  brakeState: string;
  emergencyStopped: boolean;
  silentRunningCount: number;
  silentWaitingCount: number;
  prHeadSha: string;
  prAttentionKey: string;
  prFixPushes: number;
  prRetriesForHead: number;
  nowMs: number;
  activeClaimsCount: number;
  waitingHumanRows: number;
  busyErrors: number;
  backupCount: number;
  botEmergencyResumed: boolean;
}

interface AutonomyState {
  lastToldMergeHead: string;
  expectedHeadSha: string;
  claimExpiryByKey: Record<string, number>;
  sawEdgeMerge: boolean;
  sawEdgeDedup: boolean;
  sawFetchIgnored: boolean;
  sawBabySitCap: boolean;
  sawWaitingHumanSafe: boolean;
  sawBotResumeDenied: boolean;
  sawClaimDedup: boolean;
  sawBackupOK: boolean;
}

const autonomyHost = createGoHost<AutonomyAct, AutonomyReply, AutonomySnap>("factory_brakes_prwatch");

export default test<AutonomyAct, AutonomyState, { auto: typeof autonomyHost }>({
  id: "factory-brakes-prwatch",
  description: "Phase 3 PR Watch edge dedup, baby-sit caps, silence watchdog exclusion, Emergency STOP, event_claims TTL, and hot VACUUM INTO",
  bug: "plant_duplicate_prwatch_edge",
  maxSteps: 16,
  hosts: { auto: autonomyHost },
  state: () => ({
    lastToldMergeHead: "",
    expectedHeadSha: "",
    claimExpiryByKey: {},
    sawEdgeMerge: false,
    sawEdgeDedup: false,
    sawFetchIgnored: false,
    sawBabySitCap: false,
    sawWaitingHumanSafe: false,
    sawBotResumeDenied: false,
    sawClaimDedup: false,
    sawBackupOK: false,
  }),
  choices(w): Choice<AutonomyAct>[] {
    const s = w.snapshots.auto;
    const out: Choice<AutonomyAct>[] = [
      choice<AutonomyAct>(
        {
          op: "prwatch_sync",
          headSha: "sha-1",
          ci: "passed",
          merge: "mergeable",
          review: "approved",
          readStatus: "found",
          withBotAppr: true,
          placeholder: true,
          advanceSec: 15,
        },
        6,
      ),
      choice<AutonomyAct>(
        {
          op: "prwatch_sync",
          headSha: "sha-1",
          ci: "passed",
          merge: "mergeable",
          review: "approved",
          readStatus: "found",
          advanceSec: 15,
        },
        5,
      ),
      choice<AutonomyAct>(
        {
          op: "prwatch_sync",
          headSha: "sha-2",
          ci: "failed",
          merge: "mergeable",
          review: "approved",
          readStatus: "found",
          fixPushed: true,
          retryHead: true,
          advanceSec: 30,
        },
        5,
      ),
      choice<AutonomyAct>(
        {
          op: "prwatch_sync",
          headSha: "sha-2",
          ci: "passed",
          merge: "mergeable",
          review: "approved",
          readStatus: "fetch_error",
          advanceSec: 10,
        },
        4,
      ),
      choice<AutonomyAct>({ op: "seed_waiting_human_24h" }, 3),
      choice<AutonomyAct>({ op: "brake_refresh" }, 4),
      choice<AutonomyAct>({ op: "brake_reset" }, 2),
      choice<AutonomyAct>({ op: "emergency_stop" }, 3),
      choice<AutonomyAct>({ op: "emergency_resume", caller: "bot" }, 4),
      choice<AutonomyAct>({ op: "claim_event", claimKey: "k1", claimTtlSec: 60, advanceSec: 10 }, 5),
      choice<AutonomyAct>({ op: "claim_event", claimKey: "k1", claimTtlSec: 60, advanceSec: 70 }, 3),
      choice<AutonomyAct>({ op: "claim_event", claimKey: "k2", claimTtlSec: 60, advanceSec: 5 }, 2),
      choice<AutonomyAct>({ op: "backup_snapshot" }, 3),
    ];
    if (s.emergencyStopped) {
      out.push(choice<AutonomyAct>({ op: "emergency_resume", caller: "human_desktop" }, 6));
    }
    return out;
  },
  act(w, a) {
    w.hosts.auto.send(a);
  },
  reply(w, sent, r) {
    const a = sent.action;
    assert(!r.busyError, "autonomy-no-sqlite-busy", `SQLITE_BUSY on ${a.op}: ${String(r.error ?? "")}`);

    if (a.op === "prwatch_sync") {
      assert(r.ok, "prwatch-sync-ok", `prwatch_sync failed: ${String(r.error ?? "")}`);
      if (a.readStatus === "fetch_error") {
        assert(r.fetchIgnored === true, "prwatch-fetch-error-ignored", "fetch_error must set fetchIgnored=true");
        w.state.sawFetchIgnored = true;
      } else {
        w.state.expectedHeadSha = a.headSha;
        if (a.placeholder) {
          expect(r.actionableComments ?? 0, "prwatch-placeholder-filtered").toEqual(0);
        }
        const isMergeEdge = Boolean(r.outcome && r.outcome.includes("ready to merge"));
        if (a.ci === "passed" && a.merge === "mergeable" && a.review === "approved") {
          if (w.state.lastToldMergeHead === a.headSha) {
            assert(!isMergeEdge, "prwatch-no-duplicate-merge-edge", `duplicate ready-to-merge emitted for ${a.headSha}: ${r.outcome}`);
            w.state.sawEdgeDedup = true;
          } else {
            assert(isMergeEdge, "prwatch-emits-merge-edge", `expected ready-to-merge edge for ${a.headSha}, got ${String(r.outcome ?? "")}`);
            w.state.lastToldMergeHead = a.headSha;
            w.state.sawEdgeMerge = true;
          }
        } else if (a.ci === "failed" || a.merge === "conflicting") {
          w.state.lastToldMergeHead = "";
        }
        if (r.fixPushCapReached || r.headRetryCapReached) {
          assert(!r.canAutoFix, "prwatch-babysit-cap-disables-autofix", "baby-sit cap reached yet canAutoFix=true");
          w.state.sawBabySitCap = true;
        }
      }
    }

    if (a.op === "emergency_stop" && r.ok) {
      assert(r.verifiedStopped === true, "emergency-stop-verified", "emergency_stop did not return verifiedStopped=true");
    }

    if (a.op === "emergency_resume" && a.caller === "bot") {
      assert(!r.ok, "bot-emergency-resume-denied", "bot caller bypassed emergency_resume L3 guard");
      expect(r.statusCode, "bot-emergency-resume-403").toEqual(403);
      w.state.sawBotResumeDenied = true;
    }

    if (a.op === "brake_refresh" && r.ok) {
      expect(r.silentWaitingCount ?? 0, "watchdog-excludes-waiting-human-reply").toEqual(0);
      if (w.snapshots.auto.waitingHumanRows > 0) {
        w.state.sawWaitingHumanSafe = true;
      }
    }

    if (a.op === "claim_event" && r.ok) {
      const nowAfter = r.nowMs ?? w.snapshots.auto.nowMs;
      const prevExp = w.state.claimExpiryByKey[a.claimKey] ?? 0;
      if (prevExp > nowAfter) {
        assert(!r.claimed, "event-claims-active-ttl-dedup", `active key ${a.claimKey} double-claimed before TTL`);
        w.state.sawClaimDedup = true;
      } else {
        assert(Boolean(r.claimed), "event-claims-fresh-or-expired-succeeds", `fresh/expired key ${a.claimKey} failed to claim`);
        w.state.claimExpiryByKey[a.claimKey] = nowAfter + a.claimTtlSec * 1000;
      }
    }

    if (a.op === "backup_snapshot" && r.ok) {
      assert(r.backupOk === true, "backup-snapshot-ok", "VACUUM INTO backup returned ok=false");
      assert(r.backupUnder500Ms === true, "backup-snapshot-sub-500ms", "VACUUM INTO exceeded 500ms SLA");
      w.state.sawBackupOK = true;
    }
  },
  cover: {
    "prwatch-edge-merge": 40,
    "prwatch-edge-dedup": 20,
    "prwatch-fetch-ignored": 20,
    "bot-resume-denied": 15,
    "claim-ttl-dedup": 15,
    "backup-ok": 15,
  },
  check(w) {
    const s = w.snapshots.auto;
    if (w.state.sawEdgeMerge) w.collect("prwatch-edge-merge");
    if (w.state.sawEdgeDedup) w.collect("prwatch-edge-dedup");
    if (w.state.sawFetchIgnored) w.collect("prwatch-fetch-ignored");
    if (w.state.sawBabySitCap) w.collect("prwatch-babysit-cap");
    if (w.state.sawWaitingHumanSafe) w.collect("waiting-human-safe");
    if (w.state.sawBotResumeDenied) w.collect("bot-resume-denied");
    if (w.state.sawClaimDedup) w.collect("claim-ttl-dedup");
    if (w.state.sawBackupOK) w.collect("backup-ok");

    expect(s.busyErrors, "autonomy-inv-zero-sqlite-busy").toEqual(0);
    expect(s.silentWaitingCount, "autonomy-inv-watchdog-excludes-waiting-human").toEqual(0);
    expect(s.botEmergencyResumed, "autonomy-inv-zero-bot-emergency-resume").toEqual(false);
    expect(s.prHeadSha, "autonomy-inv-fetch-error-never-mutates-head").toEqual(w.state.expectedHeadSha);
  },
});

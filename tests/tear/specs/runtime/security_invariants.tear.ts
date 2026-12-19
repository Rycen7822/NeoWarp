import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type RelayAct =
  | { op: "grant"; owner: "bot-a" | "bot-b"; withHost: boolean }
  | { op: "revoke"; owner: "bot-a" | "bot-b" }
  | { op: "revoke_host"; owner: "bot-a" | "bot-b" }
  | { op: "notify_cred_ended" }
  | {
      op: "call";
      owner: "bot-a" | "bot-b";
      scope: "bot" | "host";
      credId: string;
      useRevoked?: boolean;
      badHost?: string;
      originHdr?: string;
      emptyOrigin?: boolean;
      method?: string;
      sessionId?: string;
    }
  | { op: "call_oversize"; oversizeMode: "cl" | "chunked" }
  | { op: "check_tamper"; tamperMode: "cross_bot_copy" | "plain_envelope" | "url_mismatch" }
  | { op: "check_inject"; injectCase: "pi_env_cleanup" | "agy_scope_stability" }
  | { op: "store_rw_race" };

interface RelayReply {
  ok: boolean;
  error?: string;
  statusCode?: number;
  upstreamSecretKind?: string;
  hasWWWAuth?: boolean;
  injectOk?: boolean;
  injectDetail?: string;
  tamperRejected?: boolean;
  tokenActive?: boolean;
}

interface RelaySnap {
  listening: boolean;
  activeOwners: string[];
  revokedOwners: string[];
  activeCallSlots: number;
  activeStreamSlots: number;
  activeCleanupSlots: number;
  redirLeakedAuth: boolean;
  sessionPinned: boolean;
  sessionEnded: boolean;
}

type PrpAct =
  | { op: "check_path"; pathCase: "windows_case_variant_inside" | "extended_unc_escape" | "dotdot_mixed_slashes" | "drive_relative" }
  | { op: "atomic_rw" }
  | { op: "check_redact"; redactCase: "baseline_valid_redaction" }
  | { op: "check_proc"; procCase: "job_terminate_tree" | "job_close_kills_tree" };

interface PrpReply {
  ok: boolean;
  error?: string;
  pathOk?: boolean;
  pathDetail?: string;
  leakedSecret?: string;
  validJson?: boolean;
  procOk?: boolean;
  procDetail?: string;
}

interface PrpSnap {
  activeJobs: number;
}

type BaselineAct = { host: "relay"; act: RelayAct } | { host: "prp"; act: PrpAct };

interface BaselineState {
  lastStep: number;
  roundRelayOps: string[];
  sessionEndedBeforeRound: boolean;
}

const relayHost = createGoHost<RelayAct, RelayReply, RelaySnap>("security_relay");
const prpHost = createGoHost<PrpAct, PrpReply, PrpSnap>("security_path_redact_proc");

export const baselineSecurityInvariantsTest = test<BaselineAct, BaselineState, { relay: typeof relayHost; prp: typeof prpHost }>({
  id: "baseline-security-invariants",
  description:
    "Verify BotToolRelay (Host/Origin/redirect/oversize/isolation/tamper/OAuth/store-RW), PathGuard, Redact, and ProcUtil Job tree reaping",
  maxSteps: 12,
  concurrency: 2,
  bug: "skip-origin-check",
  hosts: { relay: relayHost, prp: prpHost },
  state: () => ({ lastStep: -1, roundRelayOps: [], sessionEndedBeforeRound: false }),
  choices(w): Choice<BaselineAct>[] {
    const rs = w.snapshots.relay;
    const out: Choice<BaselineAct>[] = [
      choice<BaselineAct>({ host: "relay", act: { op: "grant", owner: "bot-a", withHost: true } }, 3),
      choice<BaselineAct>({ host: "relay", act: { op: "grant", owner: "bot-b", withHost: false } }, 2),
      choice<BaselineAct>({ host: "relay", act: { op: "revoke", owner: "bot-a" } }, 1),
      choice<BaselineAct>({ host: "relay", act: { op: "revoke_host", owner: "bot-a" } }, 1),
      choice<BaselineAct>({ host: "relay", act: { op: "check_tamper", tamperMode: "cross_bot_copy" } }, 1),
      choice<BaselineAct>({ host: "relay", act: { op: "check_tamper", tamperMode: "plain_envelope" } }, 1),
      choice<BaselineAct>({ host: "relay", act: { op: "check_tamper", tamperMode: "url_mismatch" } }, 1),
      choice<BaselineAct>({ host: "relay", act: { op: "check_inject", injectCase: "pi_env_cleanup" } }, 1),
      choice<BaselineAct>({ host: "relay", act: { op: "check_inject", injectCase: "agy_scope_stability" } }, 1),
      choice<BaselineAct>({ host: "relay", act: { op: "store_rw_race" } }, 2),
      choice<BaselineAct>({ host: "prp", act: { op: "check_path", pathCase: "windows_case_variant_inside" } }, 1),
      choice<BaselineAct>({ host: "prp", act: { op: "check_path", pathCase: "extended_unc_escape" } }, 1),
      choice<BaselineAct>({ host: "prp", act: { op: "check_path", pathCase: "dotdot_mixed_slashes" } }, 1),
      choice<BaselineAct>({ host: "prp", act: { op: "check_path", pathCase: "drive_relative" } }, 1),
      choice<BaselineAct>({ host: "prp", act: { op: "atomic_rw" } }, 3),
      choice<BaselineAct>({ host: "prp", act: { op: "check_redact", redactCase: "baseline_valid_redaction" } }, 1),
      choice<BaselineAct>({ host: "prp", act: { op: "check_proc", procCase: "job_terminate_tree" } }, 1),
      choice<BaselineAct>({ host: "prp", act: { op: "check_proc", procCase: "job_close_kills_tree" } }, 1),
    ];

    if (rs.activeOwners.includes("bot-a")) {
      out.push(
        choice<BaselineAct>({ host: "relay", act: { op: "call", owner: "bot-a", scope: "bot", credId: "cred_a_static_01" } }, 2),
        choice<BaselineAct>({ host: "relay", act: { op: "call", owner: "bot-a", scope: "bot", credId: "cred_b_static_01" } }, 2),
        choice<BaselineAct>({ host: "relay", act: { op: "call", owner: "bot-a", scope: "bot", credId: "cred_a_redir_001" } }, 2),
        choice<BaselineAct>({ host: "relay", act: { op: "call", owner: "bot-a", scope: "bot", credId: "cred_a_oauth_002" } }, 2),
        choice<BaselineAct>(
          { host: "relay", act: { op: "call", owner: "bot-a", scope: "bot", credId: "cred_a_static_01", badHost: "evil.example:80" } },
          2,
        ),
        choice<BaselineAct>(
          { host: "relay", act: { op: "call", owner: "bot-a", scope: "bot", credId: "cred_a_static_01", originHdr: "https://evil.example" } },
          2,
        ),
        choice<BaselineAct>(
          { host: "relay", act: { op: "call", owner: "bot-a", scope: "bot", credId: "cred_a_static_01", emptyOrigin: true } },
          2,
        ),
        choice<BaselineAct>(
          { host: "relay", act: { op: "call", owner: "bot-a", scope: "bot", credId: "cred_a_static_01", method: "PUT" } },
          1,
        ),
        choice<BaselineAct>({ host: "relay", act: { op: "call_oversize", oversizeMode: "cl" } }, 1),
        choice<BaselineAct>({ host: "relay", act: { op: "call_oversize", oversizeMode: "chunked" } }, 1),
      );
      if (rs.sessionPinned && !rs.sessionEnded) {
        out.push(choice<BaselineAct>({ host: "relay", act: { op: "notify_cred_ended" } }, 2));
      }
      if (rs.sessionEnded) {
        out.push(
          choice<BaselineAct>(
            { host: "relay", act: { op: "call", owner: "bot-a", scope: "bot", credId: "cred_a_static_01", sessionId: "sess-pinned-1" } },
            2,
          ),
        );
      }
    }
    if (rs.activeOwners.includes("bot-b")) {
      out.push(
        choice<BaselineAct>({ host: "relay", act: { op: "call", owner: "bot-b", scope: "bot", credId: "cred_a_static_01" } }, 2),
        choice<BaselineAct>({ host: "relay", act: { op: "call", owner: "bot-b", scope: "host", credId: "cred_host_stat01" } }, 2),
      );
    }
    if (rs.revokedOwners.includes("bot-a")) {
      out.push(
        choice<BaselineAct>({ host: "relay", act: { op: "call", owner: "bot-a", scope: "bot", credId: "cred_a_static_01", useRevoked: true } }, 2),
      );
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundRelayOps = [];
      w.state.sessionEndedBeforeRound = w.snapshots.relay.sessionEnded;
    }
    if (a.host === "relay") {
      w.state.roundRelayOps.push(a.act.op);
      w.hosts.relay.send(a.act);
    } else {
      w.hosts.prp.send(a.act);
    }
  },
  reply(w, sent, raw) {
    if (sent.host === "relay") {
      const a = sent.action as RelayAct;
      const r = raw as RelayReply;
      if (a.op === "store_rw_race") {
        assert(r.ok, "baseline-credential-store-rw-safe", `CredentialStore concurrent RW failed: ${r.error}`);
      }
      if (a.op === "call" && r.ok) {
        if (a.badHost) {
          assert(r.statusCode === 403, "baseline-relay-rejects-bad-host", `expected 403 for Host=${a.badHost}, got ${r.statusCode}`);
        }
        if (a.originHdr || a.emptyOrigin) {
          assert(r.statusCode === 403, "baseline-relay-rejects-origin", `expected 403 for Origin, got ${r.statusCode}`);
        }
        if (a.method === "PUT" && !a.badHost && !a.originHdr && !a.emptyOrigin) {
          assert(r.statusCode === 405, "baseline-relay-rejects-put", `expected 405 for PUT, got ${r.statusCode}`);
        }
        if (a.useRevoked && !w.state.roundRelayOps.includes("grant")) {
          assert(r.statusCode === 401, "baseline-relay-rejects-revoked", `expected 401 for revoked token, got ${r.statusCode}`);
        }
        if (a.owner === "bot-a" && a.credId === "cred_b_static_01") {
          assert(r.upstreamSecretKind !== "bot_b", "baseline-cross-bot-a-isolated", "bot-a read bot-b secret");
        }
        if (a.owner === "bot-b" && a.credId === "cred_a_static_01") {
          assert(r.upstreamSecretKind !== "bot_a", "baseline-cross-bot-b-isolated", "bot-b read bot-a secret");
        }
        if (a.owner === "bot-b" && a.scope === "host") {
          assert(r.statusCode === 404, "baseline-host-scope-isolated", `expected 404 for bot-b host scope, got ${r.statusCode}`);
        }
        if (a.credId === "cred_a_redir_001" && r.tokenActive && !w.state.roundRelayOps.includes("revoke")) {
          assert(r.statusCode === 502, "baseline-redirect-blocked", `expected 502 on 3xx redirect, got ${r.statusCode}`);
        }
        if (a.credId === "cred_a_oauth_002" && r.tokenActive && !w.state.roundRelayOps.includes("revoke")) {
          assert(r.statusCode === 200 && !r.hasWWWAuth, "baseline-oauth-401-refresh-succeeds", `OAuth 401 refresh failed: ${r.statusCode}`);
        }
        if (a.sessionId === "sess-pinned-1" && w.state.sessionEndedBeforeRound && r.tokenActive && !w.state.roundRelayOps.includes("grant")) {
          assert(r.statusCode === 404, "baseline-ended-session-rejected", `expected 404 for ended session, got ${r.statusCode}`);
        }
      }
      if (a.op === "call_oversize" && r.ok && r.tokenActive && !w.state.roundRelayOps.includes("revoke")) {
        assert(r.statusCode === 413, "baseline-oversize-rejected", `expected 413 for oversize (${a.oversizeMode}), got ${r.statusCode}`);
      }
      if (a.op === "check_tamper" && r.ok) {
        assert(r.tamperRejected === true, `baseline-tamper-${a.tamperMode}`, `tamper ${a.tamperMode} not rejected`);
      }
      if (a.op === "check_inject" && r.ok) {
        assert(r.injectOk === true, `baseline-inject-${a.injectCase}`, `inject ${a.injectCase} failed: ${r.injectDetail}`);
      }
    } else {
      const a = sent.action as PrpAct;
      const r = raw as PrpReply;
      if (a.op === "check_path" && r.ok) {
        assert(r.pathOk === true, `baseline-path-${a.pathCase}`, `path ${a.pathCase} failed: ${r.pathDetail}`);
      }
      if (a.op === "atomic_rw") {
        assert(r.ok && r.pathOk === true, "baseline-atomic-rw-safe", `WriteFileAtomic concurrent RW failed: ${r.error}`);
      }
      if (a.op === "check_redact" && r.ok) {
        assert(!r.leakedSecret && r.validJson !== false, "baseline-redact-safe", `baseline redact leaked=${r.leakedSecret}`);
      }
      if (a.op === "check_proc" && r.ok) {
        assert(r.procOk === true, `baseline-proc-${a.procCase}`, `procutil ${a.procCase} failed: ${r.procDetail}`);
      }
    }
  },
  check(w) {
    const rs = w.snapshots.relay;
    assert(!rs.redirLeakedAuth, "baseline-redirect-no-auth-leak", "redirect leaked Authorization header");
    assert(
      rs.activeCallSlots === 0 && rs.activeStreamSlots === 0 && rs.activeCleanupSlots === 0,
      "baseline-admission-slots-clean",
      `leaked slots: call=${rs.activeCallSlots} stream=${rs.activeStreamSlots} cleanup=${rs.activeCleanupSlots}`,
    );
    assert(w.snapshots.prp.activeJobs === 0, "baseline-no-leaked-jobs", `activeJobs=${w.snapshots.prp.activeJobs}`);
  },
});

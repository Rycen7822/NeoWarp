import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "worker_start"; reqId: string; spec: string; keepOpen: boolean }
  | { op: "worker_done"; dispatchId: string; outcome: "succeeded" | "failed" }
  | { op: "worker_stop"; dispatchId: string }
  | { op: "worker_abandon"; dispatchId: string }
  | { op: "worker_keep_open"; dispatchId: string }
  | { op: "worker_release"; dispatchId: string }
  | { op: "advance_and_autorelease" }
  | { op: "relay_grant"; owner: "bot-a" | "bot-b"; useStaleGen: boolean }
  | { op: "relay_revoke"; owner: "bot-a" | "bot-b" }
  | { op: "relay_call"; owner: "bot-a" | "bot-b"; withOrigin: boolean; useRevoked: boolean };

interface Reply {
  ok: boolean;
  error?: string;
  dispatchId?: string;
  state?: string;
  releasedIds?: string[];
  statusCode?: number;
  hasToken?: boolean;
}

interface WorkerSnap {
  dispatchId: string;
  state: string;
  keepOpen: boolean;
  released: boolean;
}

interface Snap {
  workers: WorkerSnap[];
  relayListening: boolean;
  activeOwners: string[];
  revokedOwners: string[];
  botRevGen: Record<string, number>;
}

interface State {
  lastStep: number;
  roundOps: string[];
  settledStates: Record<string, string>;
  keepOpenBefore: Record<string, boolean>;
}

const TERMINAL = new Set(["succeeded", "failed", "stopped", "abandoned"]);

const wrHost = createGoHost<Act, Reply, Snap>("bots_workers_relay");

export default test<Act, State, { wr: typeof wrHost }>({
  id: "bots-workers-and-relay",
  description: "Check worker terminal-state monotonicity, keep_open auto-release protection, and BotToolRelay CSRF/revocation guards",
  maxSteps: 14,
  concurrency: 2,
  hosts: { wr: wrHost },
  state: () => ({ lastStep: -1, roundOps: [], settledStates: {}, keepOpenBefore: {} }),
  choices(w): Choice<Act>[] {
    const s = w.snapshots.wr;
    const out: Choice<Act>[] = [
      choice<Act>({ op: "worker_start", reqId: "req-1", spec: "fix bug", keepOpen: false }, 2),
      choice<Act>({ op: "worker_start", reqId: "req-2", spec: "keep open task", keepOpen: true }, 2),
      choice<Act>({ op: "worker_start", reqId: "req-1", spec: "different spec", keepOpen: false }, 1),
      choice<Act>({ op: "advance_and_autorelease" }, 2),
      choice<Act>({ op: "relay_grant", owner: "bot-a", useStaleGen: false }, 2),
      choice<Act>({ op: "relay_grant", owner: "bot-a", useStaleGen: true }, 1),
      choice<Act>({ op: "relay_revoke", owner: "bot-a" }, 2),
    ];
    for (const wk of s.workers.slice(0, 2)) {
      out.push(
        choice<Act>({ op: "worker_done", dispatchId: wk.dispatchId, outcome: "succeeded" }, 2),
        choice<Act>({ op: "worker_stop", dispatchId: wk.dispatchId }, 2),
        choice<Act>({ op: "worker_abandon", dispatchId: wk.dispatchId }, 2),
        choice<Act>({ op: "worker_keep_open", dispatchId: wk.dispatchId }, 1),
        choice<Act>({ op: "worker_release", dispatchId: wk.dispatchId }, 2),
      );
    }
    if (s.activeOwners.includes("bot-a")) {
      out.push(
        choice<Act>({ op: "relay_call", owner: "bot-a", withOrigin: true, useRevoked: false }, 2),
        choice<Act>({ op: "relay_call", owner: "bot-a", withOrigin: false, useRevoked: false }, 1),
      );
    }
    if (s.revokedOwners.includes("bot-a")) {
      out.push(choice<Act>({ op: "relay_call", owner: "bot-a", withOrigin: false, useRevoked: true }, 2));
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      const ko: Record<string, boolean> = {};
      for (const wk of w.snapshots.wr.workers) {
        ko[wk.dispatchId] = wk.keepOpen;
        if (TERMINAL.has(wk.state) && !w.state.settledStates[wk.dispatchId]) {
          w.state.settledStates[wk.dispatchId] = wk.state;
        }
      }
      w.state.keepOpenBefore = ko;
    }
    w.state.roundOps.push(a.op);
    w.hosts.wr.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    if (sent.action.op === "relay_grant" && sent.action.useStaleGen && !w.state.roundOps.includes("relay_revoke")) {
      assert(!r.ok, "stale-revocation-gen-rejected", "relay_grant accepted stale ExpectedBotRevocationGen");
    }
    if (sent.action.op === "relay_call" && r.ok) {
      if (sent.action.withOrigin) {
        assert(r.statusCode === 403, "relay-rejects-origin-csrf", `expected 403 for Origin header, got ${r.statusCode}`);
      }
      if (sent.action.useRevoked && !sent.action.withOrigin) {
        assert(r.statusCode === 401, "relay-rejects-revoked-token", `expected 401 for revoked token, got ${r.statusCode}`);
      }
    }
    if (sent.action.op === "advance_and_autorelease" && r.ok && !w.state.roundOps.includes("worker_release")) {
      for (const id of r.releasedIds ?? []) {
        assert(!w.state.keepOpenBefore[id], "keep-open-blocks-auto-release", `worker ${id} auto-released despite keepOpen=true`);
      }
    }
  },
  check(w) {
    for (const wk of w.snapshots.wr.workers) {
      const prev = w.state.settledStates[wk.dispatchId];
      if (prev) {
        assert(
          wk.state === prev,
          "terminal-worker-state-immutable",
          `worker ${wk.dispatchId} changed terminal state from ${prev} to ${wk.state}`,
        );
      }
    }
  },
});

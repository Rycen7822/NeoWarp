import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type FeedProtoAct =
  | { op: "start_rpc" }
  | { op: "rpc_push"; mode: "normal" | "garbage" | "oversized"; useCRLF?: boolean }
  | { op: "rpc_refresh"; mode: "ok" | "fragmented" | "interleaved" }
  | { op: "rpc_reentrant_stop" }
  | { op: "rpc_stdout_eof_stop" }
  | { op: "rpc_stdin_full_stop" }
  | { op: "rpc_stderr_70k" }
  | { op: "rpc_crash_stderr" }
  | { op: "stop_rpc" }
  | {
      op: "pull_read";
      scenario:
        | "standard"
        | "flat_json"
        | "pretty_json"
        | "garbage_then_json"
        | "oversized"
        | "empty_stdout"
        | "nonzero_stderr"
        | "slow_sleep"
        | "nil_ctx";
      cancelMS?: number;
    }
  | { op: "bundle_check"; mode: "dedup_and_gc" | "nul_collision" | "symlink_reject" | "corrupt_heal" | "nil_and_path" | "rewrite" };

interface FeedProtoReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  deadlocked?: boolean;
  stderrBlocked?: boolean;
  isCanceled?: boolean;
  isTimeout?: boolean;
  isTooLarge?: boolean;
  metrics?: Record<string, unknown>;
  error?: string;
}

interface FeedProtoSnap {
  rpcStarted: boolean;
  rpcStopped: boolean;
  rpcState: string;
  deadlocked: boolean;
  tmpDirs: number;
}

interface FeedProtoState {
  lastStep: number;
  roundOps: string[];
  rpcHits: number;
  pullHits: number;
  bundleHits: number;
  deadlockChecks: number;
}

const protoHost = createGoHost<FeedProtoAct, FeedProtoReply, FeedProtoSnap>("feeds_protocol");

export default test<FeedProtoAct, FeedProtoState, { fp: typeof protoHost }>({
  id: "feeds-protocol-and-bundle",
  description:
    "Verify core/feeds stdio JSON-RPC framing, reentrant push stop safety, stderr ring draining, " +
    "pull runner decoding/cancel, and BundleStore integrity",
  maxSteps: 10,
  concurrency: 3,
  bug: "feeds-protocol-plant-bug",
  hosts: { fp: protoHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
    rpcHits: 0,
    pullHits: 0,
    bundleHits: 0,
    deadlockChecks: 0,
  }),
  choices(w): Choice<FeedProtoAct>[] {
    const s = w.snapshots.fp;
    const out: Choice<FeedProtoAct>[] = [
      choice<FeedProtoAct>({ op: "pull_read", scenario: "standard" }, 1),
      choice<FeedProtoAct>({ op: "pull_read", scenario: "flat_json" }, 1),
      choice<FeedProtoAct>({ op: "pull_read", scenario: "pretty_json" }, 1),
      choice<FeedProtoAct>({ op: "pull_read", scenario: "garbage_then_json" }, 1),
      choice<FeedProtoAct>({ op: "pull_read", scenario: "oversized" }, 1),
      choice<FeedProtoAct>({ op: "pull_read", scenario: "empty_stdout" }, 1),
      choice<FeedProtoAct>({ op: "pull_read", scenario: "nonzero_stderr" }, 1),
      choice<FeedProtoAct>({ op: "pull_read", scenario: "slow_sleep", cancelMS: 30 }, 1),
      choice<FeedProtoAct>({ op: "pull_read", scenario: "nil_ctx" }, 1),
      choice<FeedProtoAct>({ op: "bundle_check", mode: "dedup_and_gc" }, 3),
      choice<FeedProtoAct>({ op: "bundle_check", mode: "nul_collision" }, 3),
      choice<FeedProtoAct>({ op: "bundle_check", mode: "symlink_reject" }, 3),
      choice<FeedProtoAct>({ op: "bundle_check", mode: "corrupt_heal" }, 3),
      choice<FeedProtoAct>({ op: "bundle_check", mode: "nil_and_path" }, 3),
      choice<FeedProtoAct>({ op: "bundle_check", mode: "rewrite" }, 3),
    ];
    if (!s.rpcStarted || s.rpcStopped || s.rpcState === "stopped" || s.rpcState === "error") {
      out.push(choice<FeedProtoAct>({ op: "start_rpc" }, 10));
    } else {
      out.push(
        choice<FeedProtoAct>({ op: "rpc_push", mode: "normal", useCRLF: true }, 4),
        choice<FeedProtoAct>({ op: "rpc_push", mode: "garbage" }, 2),
        choice<FeedProtoAct>({ op: "rpc_push", mode: "oversized" }, 2),
        choice<FeedProtoAct>({ op: "rpc_refresh", mode: "ok" }, 3),
        choice<FeedProtoAct>({ op: "rpc_refresh", mode: "fragmented" }, 2),
        choice<FeedProtoAct>({ op: "rpc_refresh", mode: "interleaved" }, 2),
        choice<FeedProtoAct>({ op: "rpc_reentrant_stop" }, 2),
        choice<FeedProtoAct>({ op: "rpc_stdout_eof_stop" }, 2),
        choice<FeedProtoAct>({ op: "rpc_stdin_full_stop" }, 1),
        choice<FeedProtoAct>({ op: "rpc_stderr_70k" }, 1),
        choice<FeedProtoAct>({ op: "rpc_crash_stderr" }, 1),
        choice<FeedProtoAct>({ op: "stop_rpc" }, 2),
      );
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
    }
    w.state.roundOps.push(a.op);
    w.hosts.fp.send(a);
  },
  reply(w, sent, raw) {
    const a = sent.action;
    const r = raw as FeedProtoReply;
    assert(!r.panicked, "feeds-proto-no-panic", `panic in ${a.op}: ${r.panic}`);
    assert(!r.deadlocked, "feeds-proto-no-deadlock", `deadlock in ${a.op}`);

    const rpcDisrupted = w.state.roundOps.some((op) =>
      op === "stop_rpc" ||
      op === "rpc_reentrant_stop" ||
      op === "rpc_stdout_eof_stop" ||
      op === "rpc_stdin_full_stop" ||
      op === "rpc_stderr_70k" ||
      op === "rpc_crash_stderr" ||
      op === "start_rpc",
    );
    const soloRound = w.state.roundOps.length === 1;

    if (a.op === "rpc_push" && !rpcDisrupted) {
      assert(r.ok, `feeds-proto-push-${a.mode}`, `push ${a.mode} failed: ${JSON.stringify(r)}`);
      w.state.rpcHits++;
    } else if (a.op === "rpc_refresh" && !rpcDisrupted) {
      assert(r.ok, `feeds-proto-refresh-${a.mode}`, `refresh ${a.mode} failed: ${JSON.stringify(r)}`);
      w.state.rpcHits++;
    } else if (a.op === "rpc_reentrant_stop" || a.op === "rpc_stdout_eof_stop" || a.op === "rpc_stdin_full_stop") {
      w.state.deadlockChecks++;
      if (soloRound) {
        assert(r.ok, `feeds-proto-${a.op}-ok`, `${a.op} failed: ${JSON.stringify(r)}`);
      }
    } else if (a.op === "rpc_stderr_70k") {
      w.state.deadlockChecks++;
      if (soloRound) {
        assert(!r.stderrBlocked && r.ok, "feeds-proto-stderr-70k-ok", `stderr 70k failed: ${JSON.stringify(r)}`);
      }
    } else if (a.op === "rpc_crash_stderr") {
      if (soloRound) {
        assert(r.ok, "feeds-proto-crash-stderr-preserved", `crash stderr lost: ${JSON.stringify(r)}`);
      }
    } else if (a.op === "pull_read") {
      if (a.scenario === "standard" || a.scenario === "pretty_json") {
        assert(r.ok && r.metrics?.loss === 0.25, `feeds-pull-${a.scenario}`, `pull failed: ${JSON.stringify(r)}`);
        w.state.pullHits++;
      } else if (a.scenario === "flat_json") {
        assert(r.ok && r.metrics?.cpu === 42.5, "feeds-pull-flat-json", `flat json failed: ${JSON.stringify(r)}`);
        w.state.pullHits++;
      } else if (a.scenario === "garbage_then_json") {
        assert(r.ok && r.metrics?.loss === 0.5, "feeds-pull-garbage-prefix", `garbage prefix failed: ${JSON.stringify(r)}`);
        w.state.pullHits++;
      } else if (a.scenario === "oversized") {
        assert(!r.ok && Boolean(r.isTooLarge), "feeds-pull-oversized-rejected", `oversized not rejected: ${JSON.stringify(r)}`);
        w.state.pullHits++;
      } else if (a.scenario === "empty_stdout") {
        assert(!r.ok, "feeds-pull-empty-rejected", `empty stdout succeeded: ${JSON.stringify(r)}`);
      } else if (a.scenario === "nonzero_stderr") {
        assert(!r.ok && (r.error ?? "").includes("pull script fatal error"), "feeds-pull-nonzero-stderr", `bad err: ${JSON.stringify(r)}`);
      } else if (a.scenario === "slow_sleep") {
        assert(!r.ok && Boolean(r.isCanceled) && !r.isTimeout, "feeds-pull-cancel-not-timeout", `bad cancel: ${JSON.stringify(r)}`);
      } else if (a.scenario === "nil_ctx") {
        assert(r.ok, "feeds-pull-nil-ctx-safe", `nil ctx failed: ${JSON.stringify(r)}`);
      }
    } else if (a.op === "bundle_check") {
      if (soloRound || a.mode !== "dedup_and_gc") {
        assert(r.ok, `feeds-bundle-${a.mode}`, `bundle ${a.mode} failed: ${JSON.stringify(r)}`);
      }
      w.state.bundleHits++;
    }
  },
  cover: {
    "rpc-active": 20,
    "pull-ok": 20,
    "bundle-ok": 20,
    "deadlock-checks": 10,
  },
  check(w) {
    const s = w.snapshots.fp;
    assert(!s.deadlocked, "feeds-proto-snap-no-deadlock", "snapshot reported deadlock");
    expect(s.tmpDirs, "feeds-bundle-no-tmp-leaks").toEqual(0);
    if (s.rpcState === "running" || w.state.rpcHits > 0) w.collect("rpc-active");
    if (w.state.pullHits > 0) w.collect("pull-ok");
    if (w.state.bundleHits > 0) w.collect("bundle-ok");
    if (w.state.deadlockChecks > 0) w.collect("deadlock-checks");
  },
});

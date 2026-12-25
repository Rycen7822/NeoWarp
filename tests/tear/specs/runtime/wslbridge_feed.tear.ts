import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type WSLFeedAct =
  | {
      op: "feed_ctrl";
      mode:
        | "ok"
        | "biz_err"
        | "handler_err"
        | "exact_max"
        | "over_max_req"
        | "over_max_resp"
        | "slow_timeout"
        | "precanceled_ctx";
      feedId?: string;
    }
  | {
      op: "push_feed";
      mode: "single" | "zero_data" | "burst_ordered" | "exact_max" | "over_max";
      feedId?: string;
    }
  | { op: "mux_other"; mode: "ping" | "rpc_small" }
  | { op: "bridge_close_reopen" }
  | {
      op: "frame_fuzz";
      mode:
        | "roundtrip_feed_types"
        | "bad_version"
        | "bad_type"
        | "oversize_declared"
        | "trunc_header"
        | "trunc_payload_mid"
        | "trunc_payload_zero"
        | "resp_type_mismatch"
        | "partial_write_desync";
    }
  | {
      op: "fault_backpressure";
      mode:
        | "slow_push_blocks_ctrl"
        | "slow_push_blocks_close"
        | "reentrant_push_calls_ctrl"
        | "stalled_write_ignores_ctx";
    }
  | {
      op: "fault_disconnect";
      mode:
        | "half_close_inflight_ctrl"
        | "ctx_cancel_inflight_stalled_w"
        | "close_os_pipe"
        | "close_tcp_conn"
        | "no_feed_ctrl_handler"
        | "malformed_push_json"
        | "onclose_races_inflight_ctrl";
    };

interface WSLFeedReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  detail?: string;
  deadlocked?: boolean;
  outOfOrder?: boolean;
  concurrentPushRace?: boolean;
  sideEffectExecuted?: boolean;
  cleanEofOnTrunc?: boolean;
  typeMismatchAccept?: boolean;
  serveErr?: string;
  desynced?: boolean;
  missingPushes?: number;
}

interface WSLFeedSnap {
  alive: boolean;
  ctrlOk: number;
  pushSent: number;
  pushReceived: number;
  pushOutOfOrder: number;
  pushConcurrentActive: number;
  rpcMismatch: number;
  ctrlMismatch: number;
  onCloseCount: number;
  deadlocks: number;
}

interface WSLFeedState {
  lastStep: number;
  roundOps: string[];
  ctrlCount: number;
  pushCount: number;
  reopenCount: number;
  faultCount: number;
}

const wslFeedHost = createGoHost<WSLFeedAct, WSLFeedReply, WSLFeedSnap>("wslbridge_feed");

export default test<WSLFeedAct, WSLFeedState, { wsl: typeof wslFeedHost }>({
  id: "wslbridge-feed-framing-mux",
  description:
    "Concurrent verification of wslbridge FrameFeedCtrlReq/FrameFeedCtrlResp/FrameFeedPush framing, " +
    "ordered push delivery, backpressure decoupling, half-close/cancel teardown, and OS pipe closing",
  maxSteps: 14,
  concurrency: 3,
  hosts: { wsl: wslFeedHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
    ctrlCount: 0,
    pushCount: 0,
    reopenCount: 0,
    faultCount: 0,
  }),
  choices(): Choice<WSLFeedAct>[] {
    return [
      choice<WSLFeedAct>({ op: "feed_ctrl", mode: "ok", feedId: "s:a:mon" }, 5),
      choice<WSLFeedAct>({ op: "feed_ctrl", mode: "ok", feedId: "s:b:log" }, 3),
      choice<WSLFeedAct>({ op: "feed_ctrl", mode: "biz_err", feedId: "s:missing" }, 2),
      choice<WSLFeedAct>({ op: "feed_ctrl", mode: "handler_err", feedId: "s:a:mon" }, 2),
      choice<WSLFeedAct>({ op: "feed_ctrl", mode: "exact_max", feedId: "s:exact" }, 2),
      choice<WSLFeedAct>({ op: "feed_ctrl", mode: "over_max_req", feedId: "s:over" }, 2),
      choice<WSLFeedAct>({ op: "feed_ctrl", mode: "over_max_resp", feedId: "s:over" }, 2),
      choice<WSLFeedAct>({ op: "feed_ctrl", mode: "slow_timeout", feedId: "s:slow" }, 2),
      choice<WSLFeedAct>({ op: "feed_ctrl", mode: "precanceled_ctx", feedId: "s:cancel" }, 2),
      choice<WSLFeedAct>({ op: "push_feed", mode: "single", feedId: "s:a:mon" }, 5),
      choice<WSLFeedAct>({ op: "push_feed", mode: "zero_data", feedId: "s:a:zero" }, 2),
      choice<WSLFeedAct>({ op: "push_feed", mode: "burst_ordered", feedId: "s:burst" }, 3),
      choice<WSLFeedAct>({ op: "push_feed", mode: "exact_max", feedId: "s:exact" }, 2),
      choice<WSLFeedAct>({ op: "push_feed", mode: "over_max", feedId: "s:over" }, 2),
      choice<WSLFeedAct>({ op: "mux_other", mode: "ping" }, 3),
      choice<WSLFeedAct>({ op: "mux_other", mode: "rpc_small" }, 3),
      choice<WSLFeedAct>({ op: "bridge_close_reopen" }, 3),
      choice<WSLFeedAct>({ op: "frame_fuzz", mode: "roundtrip_feed_types" }, 2),
      choice<WSLFeedAct>({ op: "frame_fuzz", mode: "bad_version" }, 2),
      choice<WSLFeedAct>({ op: "frame_fuzz", mode: "bad_type" }, 2),
      choice<WSLFeedAct>({ op: "frame_fuzz", mode: "oversize_declared" }, 2),
      choice<WSLFeedAct>({ op: "frame_fuzz", mode: "trunc_header" }, 2),
      choice<WSLFeedAct>({ op: "frame_fuzz", mode: "trunc_payload_mid" }, 2),
      choice<WSLFeedAct>({ op: "frame_fuzz", mode: "trunc_payload_zero" }, 2),
      choice<WSLFeedAct>({ op: "frame_fuzz", mode: "resp_type_mismatch" }, 2),
      choice<WSLFeedAct>({ op: "frame_fuzz", mode: "partial_write_desync" }, 2),
      choice<WSLFeedAct>({ op: "fault_backpressure", mode: "slow_push_blocks_ctrl" }, 2),
      choice<WSLFeedAct>({ op: "fault_backpressure", mode: "slow_push_blocks_close" }, 2),
      choice<WSLFeedAct>({ op: "fault_backpressure", mode: "reentrant_push_calls_ctrl" }, 2),
      choice<WSLFeedAct>({ op: "fault_backpressure", mode: "stalled_write_ignores_ctx" }, 2),
      choice<WSLFeedAct>({ op: "fault_disconnect", mode: "half_close_inflight_ctrl" }, 2),
      choice<WSLFeedAct>({ op: "fault_disconnect", mode: "ctx_cancel_inflight_stalled_w" }, 2),
      choice<WSLFeedAct>({ op: "fault_disconnect", mode: "close_os_pipe" }, 2),
      choice<WSLFeedAct>({ op: "fault_disconnect", mode: "close_tcp_conn" }, 2),
      choice<WSLFeedAct>({ op: "fault_disconnect", mode: "no_feed_ctrl_handler" }, 2),
      choice<WSLFeedAct>({ op: "fault_disconnect", mode: "malformed_push_json" }, 2),
      choice<WSLFeedAct>({ op: "fault_disconnect", mode: "onclose_races_inflight_ctrl" }, 2),
    ];
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
    }
    w.state.roundOps.push(a.op);
    w.hosts.wsl.send(a);
  },
  reply(w, sent, raw) {
    const a = sent.action;
    const r = raw as WSLFeedReply;
    assert(!r.panicked, "wslbridge-feed-no-panic", `panic in ${a.op}: ${r.panic}`);

    const closingInRound = w.state.roundOps.includes("bridge_close_reopen");

    if (a.op === "feed_ctrl" && !closingInRound) {
      if (a.mode === "precanceled_ctx") {
        assert(
          !r.sideEffectExecuted && r.ok,
          "feed-ctrl-precanceled-no-side-effect",
          `CallFeedCtrl executed despite pre-canceled ctx: ${r.error}`,
        );
      } else {
        assert(r.ok && !r.deadlocked, `feed-ctrl-${a.mode}-ok`, `feed_ctrl ${a.mode} failed: ${r.error} ${r.detail ?? ""}`);
        if (a.mode === "ok" || a.mode === "exact_max") w.state.ctrlCount++;
      }
    }

    if (a.op === "push_feed" && !closingInRound) {
      if (a.mode === "burst_ordered") {
        assert((r.missingPushes ?? 0) === 0, "feed-push-burst-no-loss", `lost pushes: ${r.error}`);
        assert(!r.outOfOrder, "feed-push-ordered-delivery", `sequential PushFeed burst reordered: ${r.detail}`);
        assert(!r.concurrentPushRace, "feed-push-serial-consumer", `PushHandler invoked concurrently: ${r.detail}`);
        w.state.pushCount++;
      } else {
        assert(r.ok, `feed-push-${a.mode}-ok`, `push_feed ${a.mode} failed: ${r.error}`);
        w.state.pushCount++;
      }
    }

    if (a.op === "mux_other" && !closingInRound) {
      assert(r.ok, `mux-other-${a.mode}-ok`, `mux_other ${a.mode} failed: ${r.error}`);
    }

    if (a.op === "bridge_close_reopen") {
      assert(r.ok && !r.deadlocked, "bridge-close-reopen-clean", `close/reopen failed: ${r.error} ${r.detail ?? ""}`);
      w.state.reopenCount++;
    }

    if (a.op === "frame_fuzz") {
      w.state.faultCount++;
      if (a.mode === "trunc_payload_zero") {
        assert(!r.cleanEofOnTrunc && r.ok, "frame-trunc-payload-zero-not-clean-eof", `trunc payload=0 clean EOF: ${r.detail}`);
      } else if (a.mode === "resp_type_mismatch") {
        assert(!r.typeMismatchAccept && r.ok, "mux-call-rejects-wrong-resp-type", `accepted wrong resp type: ${r.detail}`);
      } else if (a.mode === "partial_write_desync") {
        assert(!r.desynced && r.ok, "mux-partial-write-no-stream-desync", `partial write desynced stream: ${r.detail}`);
      } else {
        assert(r.ok, `frame-fuzz-${a.mode}-ok`, `frame_fuzz ${a.mode} failed: ${r.error}`);
      }
    }

    if (a.op === "fault_backpressure") {
      w.state.faultCount++;
      assert(!r.deadlocked && r.ok, `backpressure-${a.mode}-ok`, `fault_backpressure ${a.mode} failed: ${r.detail}`);
    }

    if (a.op === "fault_disconnect") {
      w.state.faultCount++;
      assert(!r.deadlocked && r.ok && !r.serveErr, `disconnect-${a.mode}-ok`, `fault_disconnect ${a.mode} failed: ${r.serveErr ?? r.detail}`);
    }
  },
  cover: {
    "ctrl-ok": 20,
    "push-ok": 20,
    "reopen-ok": 10,
    "faults-checked": 30,
  },
  check(w) {
    const s = w.snapshots.wsl;
    assert(s.rpcMismatch === 0, "mux-zero-rpc-mismatch", `rpc mismatches: ${s.rpcMismatch}`);
    assert(s.ctrlMismatch === 0, "feed-ctrl-zero-mismatch", `ctrl mismatches: ${s.ctrlMismatch}`);
    assert(s.pushOutOfOrder === 0, "feed-push-zero-reordering", `out-of-order pushes: ${s.pushOutOfOrder}`);
    assert(s.pushConcurrentActive <= 1, "feed-push-max-concurrency-one", `concurrent push handlers: ${s.pushConcurrentActive}`);
    assert(s.deadlocks === 0, "wslbridge-feed-zero-deadlocks", `deadlocks: ${s.deadlocks}`);
    if (w.state.ctrlCount > 0) w.collect("ctrl-ok");
    if (w.state.pushCount > 0) w.collect("push-ok");
    if (w.state.reopenCount > 0) w.collect("reopen-ok");
    if (w.state.faultCount > 0) w.collect("faults-checked");
  },
});

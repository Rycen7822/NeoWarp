import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type WSLAct =
  | { op: "rpc_call"; mode: "small" | "medium" | "exact_max" | "over_max" | "handler_err" | "cancel_ctx" }
  | { op: "host_ping" }
  | { op: "mcp_http"; mode: "auth_ok" | "auth_query" | "bad_origin" | "bad_host" | "oversize" }
  | { op: "mux_oversize_resp"; mode: "oversize_payload" | "oversize_err_msg" | "invalid_resp_type" }
  | { op: "mux_saturate_close" }
  | { op: "mux_reply_then_eof" }
  | { op: "mux_close_netpipe" }
  | { op: "bridge_close_reopen" }
  | {
      op: "check_wslenv";
      mode:
        | "normal_single_slash"
        | "existing_double_slash"
        | "duplicate_wslenv_in_base"
        | "stale_unset_in_shell_wslenv"
        | "apply_empty_clears_stale";
    }
  | {
      op: "check_bridge_cmd";
      mode:
        | "gate_stopped"
        | "gate_running"
        | "nogate_stopped"
        | "safe_dir"
        | "wsl_dollar_dir"
        | "wsl_localhost_dir"
        | "ext_unc_q_dir"
        | "ext_unc_dot_dir"
        | "ext_unc_dot_dollar_dir"
        | "mnt_bin"
        | "dotdot_mnt_bin"
        | "double_slash_mnt_bin";
    };

interface WSLReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  statusCode?: number;
  detail?: string;
  deadlocked?: boolean;
  handlersLeaked?: number;
  serveErr?: string;
  doubleSlashFound?: boolean;
  missingUserKey?: boolean;
  staleEntryFound?: boolean;
  duplicateWslenv?: boolean;
  mutatedBase?: boolean;
  allowed?: boolean;
  cmdAccepted?: boolean;
  exactBoundaryOk?: boolean;
}

interface WSLSnap {
  alive: boolean;
  blockedReachedBackend: number;
  originLeaked: number;
  authMismatch: number;
  queryDropped: number;
  rpcMismatch: number;
  serveDeadlocks: number;
  handlerLeaks: number;
}

interface WSLState {
  lastStep: number;
  roundOps: string[];
  rpcSuccesses: number;
  mcpSuccesses: number;
  closeReopens: number;
  wslenvChecked: number;
  cmdChecked: number;
}

const wslHost = createGoHost<WSLAct, WSLReply, WSLSnap>("wslbridge_mux_mcp");

export default test<WSLAct, WSLState, { wsl: typeof wslHost }>({
  id: "wslbridge-mux-wslenv-mcp",
  description:
    "Concurrent verification of wslbridge Mux framing/error clamping/64-slot close drainage, " +
    "HostBridge/GuestBridge RPC & loopback /ade/mcp auth/Origin/query forwarding, BuildWSLENV/ApplyWSLENV, and 9P/DrvFS/gateSpawns",
  maxSteps: 16,
  concurrency: 3,
  bug: "wslbridge-plant-bug",
  hosts: { wsl: wslHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
    rpcSuccesses: 0,
    mcpSuccesses: 0,
    closeReopens: 0,
    wslenvChecked: 0,
    cmdChecked: 0,
  }),
  choices(): Choice<WSLAct>[] {
    return [
      choice<WSLAct>({ op: "rpc_call", mode: "small" }, 5),
      choice<WSLAct>({ op: "rpc_call", mode: "medium" }, 3),
      choice<WSLAct>({ op: "rpc_call", mode: "exact_max" }, 2),
      choice<WSLAct>({ op: "rpc_call", mode: "over_max" }, 3),
      choice<WSLAct>({ op: "rpc_call", mode: "handler_err" }, 3),
      choice<WSLAct>({ op: "rpc_call", mode: "cancel_ctx" }, 2),
      choice<WSLAct>({ op: "host_ping" }, 3),
      choice<WSLAct>({ op: "mcp_http", mode: "auth_ok" }, 5),
      choice<WSLAct>({ op: "mcp_http", mode: "auth_query" }, 2),
      choice<WSLAct>({ op: "mcp_http", mode: "bad_origin" }, 4),
      choice<WSLAct>({ op: "mcp_http", mode: "bad_host" }, 3),
      choice<WSLAct>({ op: "mcp_http", mode: "oversize" }, 2),
      choice<WSLAct>({ op: "mux_oversize_resp", mode: "oversize_payload" }, 2),
      choice<WSLAct>({ op: "mux_oversize_resp", mode: "oversize_err_msg" }, 2),
      choice<WSLAct>({ op: "mux_oversize_resp", mode: "invalid_resp_type" }, 2),
      choice<WSLAct>({ op: "mux_saturate_close" }, 2),
      choice<WSLAct>({ op: "mux_reply_then_eof" }, 2),
      choice<WSLAct>({ op: "mux_close_netpipe" }, 2),
      choice<WSLAct>({ op: "bridge_close_reopen" }, 4),
      choice<WSLAct>({ op: "check_wslenv", mode: "normal_single_slash" }, 4),
      choice<WSLAct>({ op: "check_wslenv", mode: "existing_double_slash" }, 2),
      choice<WSLAct>({ op: "check_wslenv", mode: "duplicate_wslenv_in_base" }, 2),
      choice<WSLAct>({ op: "check_wslenv", mode: "stale_unset_in_shell_wslenv" }, 2),
      choice<WSLAct>({ op: "check_wslenv", mode: "apply_empty_clears_stale" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "gate_stopped" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "gate_running" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "nogate_stopped" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "safe_dir" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "wsl_dollar_dir" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "wsl_localhost_dir" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "ext_unc_q_dir" }, 1),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "ext_unc_dot_dir" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "ext_unc_dot_dollar_dir" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "mnt_bin" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "dotdot_mnt_bin" }, 2),
      choice<WSLAct>({ op: "check_bridge_cmd", mode: "double_slash_mnt_bin" }, 2),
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
    const r = raw as WSLReply;
    assert(!r.panicked, "wslbridge-no-panic", `panic in ${a.op}: ${r.panic}`);

    const closingInRound = w.state.roundOps.includes("bridge_close_reopen");

    if (a.op === "rpc_call" && !closingInRound) {
      if (a.mode === "small" || a.mode === "medium" || a.mode === "handler_err") {
        assert(r.ok, `wslbridge-rpc-${a.mode}-ok`, `rpc ${a.mode} failed: ${r.error}`);
        w.state.rpcSuccesses++;
      } else if (a.mode === "exact_max") {
        assert(
          r.ok && r.exactBoundaryOk === true,
          "wslbridge-rpc-exact-max-frame-accepted",
          `exact maxFrameSize JSON-RPC rejected: ${r.error}`,
        );
        w.state.rpcSuccesses++;
      } else if (a.mode === "over_max") {
        assert(r.ok, "wslbridge-rpc-over-max-rejected", `over_max not rejected cleanly: ${r.detail}`);
      }
    }

    if (a.op === "host_ping" && !closingInRound) {
      assert(r.ok, "wslbridge-host-ping-ok", `host.Ping failed: ${r.error}`);
    }

    if (a.op === "mcp_http" && !closingInRound) {
      if (a.mode === "auth_ok") {
        assert(r.ok && r.statusCode === 200, "wslbridge-mcp-auth-forwarded", `mcp auth_ok failed: ${JSON.stringify(r)}`);
        w.state.mcpSuccesses++;
      } else if (a.mode === "auth_query") {
        assert(r.ok && r.statusCode === 200, "wslbridge-mcp-query-preserved", `mcp query dropped: ${r.detail}`);
      } else if (a.mode === "bad_origin") {
        assert(r.statusCode === 403, "wslbridge-mcp-origin-rejected", `expected 403 on Origin header, got ${r.statusCode}`);
      } else if (a.mode === "bad_host") {
        assert(r.statusCode === 403, "wslbridge-mcp-host-rejected", `expected 403 on non-loopback Host, got ${r.statusCode}`);
      } else if (a.mode === "oversize") {
        assert(r.statusCode === 413, "wslbridge-mcp-oversize-rejected", `expected 413 on oversize body, got ${r.statusCode}`);
      }
    }

    if (a.op === "mux_oversize_resp") {
      assert(!r.deadlocked && r.ok, `wslbridge-mux-${a.mode}-no-hang`, `mux ${a.mode} hung or failed: ${r.error}`);
    }

    if (a.op === "mux_saturate_close") {
      assert(
        !r.deadlocked && (r.handlersLeaked ?? 0) === 0,
        "wslbridge-mux-saturate-close-no-deadlock",
        `Mux.Close under 64+1 saturation deadlocked=${r.deadlocked} leaked=${r.handlersLeaked}`,
      );
    }

    if (a.op === "mux_reply_then_eof") {
      assert(r.ok, "wslbridge-mux-reply-before-eof-preserved", `Mux.Call lost delivered reply on peer EOF: ${r.detail}`);
    }

    if (a.op === "mux_close_netpipe") {
      assert(r.ok && !r.serveErr, "wslbridge-mux-close-netpipe-clean", `Mux.Serve returned error on clean Close(): ${r.serveErr}`);
    }

    if (a.op === "bridge_close_reopen") {
      assert(!r.deadlocked && r.ok, "wslbridge-close-reopen-clean", `close/reopen failed: ${r.detail} ${r.error}`);
      w.state.closeReopens++;
    }

    if (a.op === "check_wslenv") {
      w.state.wslenvChecked++;
      assert(!r.mutatedBase, "wslbridge-wslenv-no-base-mutation", "ApplyWSLENV mutated caller slice");
      assert(!r.doubleSlashFound, `wslbridge-wslenv-single-slash-${a.mode}`, `double slash in WSLENV (${a.mode}): ${r.detail}`);
      if (a.mode === "normal_single_slash") {
        assert(r.ok && !r.missingUserKey && !r.staleEntryFound, "wslbridge-wslenv-normal-ok", `normal WSLENV failed: ${r.detail}`);
      } else if (a.mode === "duplicate_wslenv_in_base") {
        assert(!r.missingUserKey && !r.duplicateWslenv, "wslbridge-wslenv-merge-dup-base", `ApplyWSLENV lost dup WSLENV: ${r.detail}`);
      } else if (a.mode === "stale_unset_in_shell_wslenv") {
        assert(!r.staleEntryFound, "wslbridge-shell-wslenv-removes-stale-unset", `shell.BuildWSLENV kept stale var: ${r.detail}`);
      } else if (a.mode === "apply_empty_clears_stale") {
        assert(!r.staleEntryFound, "wslbridge-apply-wslenv-clears-empty-stale", `ApplyWSLENV kept empty stale entry: ${r.detail}`);
      }
    }

    if (a.op === "check_bridge_cmd") {
      w.state.cmdChecked++;
      if (a.mode === "gate_stopped") {
        assert(r.ok && r.allowed === false, "wslbridge-gate-blocks-stopped-distro", "gateSpawns=true allowed stopped distro");
      } else if (a.mode === "gate_running") {
        assert(r.ok && r.allowed === true, "wslbridge-gate-allows-running-distro", "gateSpawns=true blocked running distro");
      } else if (a.mode === "nogate_stopped") {
        assert(r.ok && r.allowed === true, "wslbridge-nogate-allows-stopped", "gateSpawns=false blocked stopped distro");
      } else if (a.mode === "safe_dir") {
        assert(r.ok && r.cmdAccepted === true, "wslbridge-safe-dir-accepted", "safe local dir rejected");
      } else if (
        a.mode === "wsl_dollar_dir" ||
        a.mode === "wsl_localhost_dir" ||
        a.mode === "ext_unc_q_dir" ||
        a.mode === "ext_unc_dot_dir" ||
        a.mode === "ext_unc_dot_dollar_dir"
      ) {
        assert(r.cmdAccepted === false, `wslbridge-reject-9p-${a.mode}`, `unsafe 9P dir accepted (${a.mode})`);
      } else if (a.mode === "mnt_bin" || a.mode === "dotdot_mnt_bin" || a.mode === "double_slash_mnt_bin") {
        assert(r.cmdAccepted === false, `wslbridge-reject-drvfs-${a.mode}`, `unsafe DrvFS guest binary accepted (${a.mode})`);
      }
    }
  },
  cover: {
    "rpc-ok": 20,
    "mcp-ok": 20,
    "close-reopen": 10,
    "wslenv-checked": 20,
    "cmd-checked": 20,
  },
  check(w) {
    const s = w.snapshots.wsl;
    assert(s.blockedReachedBackend === 0, "wslbridge-no-blocked-backend-hit", `blocked requests hit backend: ${s.blockedReachedBackend}`);
    assert(s.originLeaked === 0, "wslbridge-no-origin-leak", `Origin header leaked to backend: ${s.originLeaked}`);
    assert(s.authMismatch === 0, "wslbridge-auth-intact", `Authorization mismatch count: ${s.authMismatch}`);
    assert(s.rpcMismatch === 0, "wslbridge-rpc-echo-intact", `RPC response mismatch count: ${s.rpcMismatch}`);
    assert(s.serveDeadlocks === 0, "wslbridge-zero-deadlocks", `Serve deadlocks observed: ${s.serveDeadlocks}`);
    assert(s.handlerLeaks === 0, "wslbridge-zero-handler-leaks", `Handler goroutine leaks: ${s.handlerLeaks}`);

    if (w.state.rpcSuccesses > 0) w.collect("rpc-ok");
    if (w.state.mcpSuccesses > 0) w.collect("mcp-ok");
    if (w.state.closeReopens > 0) w.collect("close-reopen");
    if (w.state.wslenvChecked > 0) w.collect("wslenv-checked");
    if (w.state.cmdChecked > 0) w.collect("cmd-checked");
  },
});

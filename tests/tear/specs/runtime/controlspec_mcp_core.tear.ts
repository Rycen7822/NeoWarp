import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type CoreAct =
  | { op: "verify_parity" }
  | {
      op: "render_discovery";
      preset: "bot" | "plugin" | "orchestrator" | "chat-agent" | "terminal-cli" | "external";
      pluginEnabled: boolean;
      externalEnabled: boolean;
      botsEnabled: boolean;
      desktopAttached: boolean;
      wslEnabled: boolean;
    }
  | {
      op: "receipt_op";
      sub: "acquire_hold" | "acquire_and_complete" | "complete" | "abort" | "advance_clock";
      caller: "c1" | "c2";
      mutId: "mut-1" | "mut-2" | "mut-3";
      variant: "v1" | "v2";
    }
  | { op: "policy_set"; pluginEnabled: boolean; externalEnabled: boolean }
  | { op: "mint_caller"; caller: "bot" | "chat" | "ext" }
  | { op: "revoke_session"; sub: "session" | "all_non_bot" }
  | { op: "set_gates"; allowCrossAuth: boolean; approveConfirm: boolean }
  | {
      op: "mcp_http_security";
      probeKind:
        | "origin_evil"
        | "origin_empty"
        | "bad_host"
        | "bad_host_suffix"
        | "get_method"
        | "missing_auth"
        | "malformed_auth"
        | "empty_bearer"
        | "wrong_token"
        | "revoked_token"
        | "fuzz_bad_json"
        | "fuzz_batch"
        | "fuzz_bad_ver"
        | "fuzz_bad_params"
        | "fuzz_cli_only"
        | "fuzz_unknown_method";
      directHttp?: boolean;
    }
  | { op: "mcp_tools_list"; caller: "bot" | "chat" | "ext" }
  | {
      op: "mcp_tools_call";
      caller: "bot" | "chat" | "ext";
      tool:
        | "neowarp_terminal_list"
        | "neowarp_terminal_create"
        | "neowarp_terminal_send"
        | "neowarp_view_open"
        | "neowarp_bot_orchestration_run_create"
        | "neowarp_bot_orchestration_send"
        | "neowarp_chat_send"
        | "neowarp_approval_resolve";
      targetProject?: "proj-a" | "proj-b";
      spoofCrossProject?: boolean;
      selfPromptMode?: "" | "session" | "worker" | "to_handle_worker" | "worker_is_session";
      mutId?: "" | "mcp-m1" | "mcp-m2";
      replayOnly?: boolean;
      variant?: "v1" | "v2";
      focus?: boolean;
      withApprovalId?: boolean;
    }
  | {
      op: "ui_action";
      initiator: "memory_tidy" | "look_around" | "event" | "handoff" | "person";
      uiKind: "file.open" | "file.diff";
      uiPath?: string;
      focus?: boolean;
      autoApproveUi?: boolean;
      riskL3?: boolean;
    }
  | { op: "chat_send"; sessionSlot: "live-chat-1" | "live-chat-2"; openDelayMs: number; openFail: boolean }
  | { op: "chat_close"; sessionSlot: "live-chat-1" | "live-chat-2" }
  | { op: "chat_probe_token"; sessionSlot: "live-chat-1" | "live-chat-2" };

interface CoreSnap {
  pluginEnabled: boolean;
  externalEnabled: boolean;
  activeTokens: number;
  hasChatToken: boolean;
  hasExtToken: boolean;
  allowCrossAuth: boolean;
  confirmApproved: boolean;
  strippedViolated: boolean;
  rcDoubleExec: boolean;
  rcOverwritten: boolean;
  closedChatSids: string[];
}

interface CoreState {
  lastStep: number;
  roundOps: string[];
  pluginBefore: boolean;
  externalBefore: boolean;
  allowCrossBefore: boolean;
  confirmApprovedBefore: boolean;
  sawConfirmCardOnMcpMut1: boolean;
  sawParity: boolean;
  sawSecurityProbes: boolean;
  sawReceiptRace: boolean;
  sawPolicyFlipOff: boolean;
}

const coreHost = createGoHost<CoreAct, Record<string, unknown>, CoreSnap>("controlspec_mcp_core");

export default test<CoreAct, CoreState, { core: typeof coreHost }>({
  id: "controlspec-mcp-core",
  description:
    "Concurrent invariants for controlspec parity/receipts, /ade/mcp loopback HTTP security & fuzzing, " +
    "D7 policy/revocation, D2/D4/D5 guards, and chat token lifecycle",
  bug: "plant_d5_view_leak",
  maxSteps: 16,
  concurrency: 3,
  hosts: { core: coreHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
    pluginBefore: false,
    externalBefore: false,
    allowCrossBefore: false,
    confirmApprovedBefore: false,
    sawConfirmCardOnMcpMut1: false,
    sawParity: false,
    sawSecurityProbes: false,
    sawReceiptRace: false,
    sawPolicyFlipOff: false,
  }),
  choices(w): Choice<CoreAct>[] {
    const s = w.snapshots.core;
    const out: Choice<CoreAct>[] = [
      choice<CoreAct>({ op: "verify_parity" }, 2),
      choice<CoreAct>(
        {
          op: "render_discovery",
          preset: "chat-agent",
          pluginEnabled: false,
          externalEnabled: true,
          botsEnabled: true,
          desktopAttached: true,
          wslEnabled: true,
        },
        2,
      ),
      choice<CoreAct>(
        {
          op: "render_discovery",
          preset: "chat-agent",
          pluginEnabled: true,
          externalEnabled: true,
          botsEnabled: true,
          desktopAttached: true,
          wslEnabled: true,
        },
        2,
      ),
      choice<CoreAct>(
        {
          op: "render_discovery",
          preset: "external",
          pluginEnabled: false,
          externalEnabled: true,
          botsEnabled: true,
          desktopAttached: true,
          wslEnabled: false,
        },
        2,
      ),
      choice<CoreAct>(
        {
          op: "render_discovery",
          preset: "orchestrator",
          pluginEnabled: true,
          externalEnabled: false,
          botsEnabled: true,
          desktopAttached: true,
          wslEnabled: false,
        },
        1,
      ),
      choice<CoreAct>({ op: "receipt_op", sub: "acquire_hold", caller: "c1", mutId: "mut-1", variant: "v1" }, 3),
      choice<CoreAct>({ op: "receipt_op", sub: "acquire_hold", caller: "c1", mutId: "mut-2", variant: "v1" }, 3),
      choice<CoreAct>({ op: "receipt_op", sub: "acquire_hold", caller: "c1", mutId: "mut-3", variant: "v1" }, 3),
      choice<CoreAct>({ op: "receipt_op", sub: "acquire_and_complete", caller: "c1", mutId: "mut-1", variant: "v1" }, 3),
      choice<CoreAct>({ op: "receipt_op", sub: "acquire_and_complete", caller: "c1", mutId: "mut-1", variant: "v2" }, 2),
      choice<CoreAct>({ op: "receipt_op", sub: "complete", caller: "c1", mutId: "mut-1", variant: "v1" }, 2),
      choice<CoreAct>({ op: "receipt_op", sub: "abort", caller: "c1", mutId: "mut-1", variant: "v1" }, 1),
      choice<CoreAct>({ op: "receipt_op", sub: "advance_clock", caller: "c1", mutId: "mut-1", variant: "v1" }, 2),
      choice<CoreAct>({ op: "policy_set", pluginEnabled: true, externalEnabled: true }, 4),
      choice<CoreAct>({ op: "policy_set", pluginEnabled: true, externalEnabled: false }, 2),
      choice<CoreAct>({ op: "policy_set", pluginEnabled: false, externalEnabled: true }, 3),
      choice<CoreAct>({ op: "policy_set", pluginEnabled: false, externalEnabled: false }, 3),
      choice<CoreAct>({ op: "mint_caller", caller: "chat" }, 3),
      choice<CoreAct>({ op: "mint_caller", caller: "ext" }, 3),
      choice<CoreAct>({ op: "revoke_session", sub: "session" }, 2),
      choice<CoreAct>({ op: "revoke_session", sub: "all_non_bot" }, 2),
      choice<CoreAct>({ op: "set_gates", allowCrossAuth: !s.allowCrossAuth, approveConfirm: !s.confirmApproved }, 3),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "origin_evil" }, 2),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "origin_empty", directHttp: true }, 2),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "bad_host" }, 2),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "bad_host_suffix", directHttp: true }, 1),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "get_method" }, 1),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "missing_auth" }, 2),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "malformed_auth" }, 1),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "empty_bearer" }, 1),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "wrong_token" }, 2),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "revoked_token" }, 2),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "fuzz_bad_json" }, 2),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "fuzz_batch" }, 1),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "fuzz_bad_ver" }, 1),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "fuzz_bad_params" }, 1),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "fuzz_cli_only" }, 1),
      choice<CoreAct>({ op: "mcp_http_security", probeKind: "fuzz_unknown_method" }, 1),
      choice<CoreAct>({ op: "mcp_tools_list", caller: "bot" }, 2),
      choice<CoreAct>({ op: "mcp_tools_call", caller: "bot", tool: "neowarp_view_open" }, 2),
      choice<CoreAct>({ op: "mcp_tools_call", caller: "bot", tool: "neowarp_terminal_list", targetProject: "proj-b", spoofCrossProject: true }, 3),
      choice<CoreAct>({ op: "mcp_tools_call", caller: "bot", tool: "neowarp_chat_send", selfPromptMode: "session", spoofCrossProject: true }, 2),
      choice<CoreAct>({ op: "mcp_tools_call", caller: "bot", tool: "neowarp_bot_orchestration_send", selfPromptMode: "worker" }, 2),
      choice<CoreAct>({ op: "mcp_tools_call", caller: "bot", tool: "neowarp_bot_orchestration_send", selfPromptMode: "to_handle_worker" }, 2),
      choice<CoreAct>({ op: "mcp_tools_call", caller: "bot", tool: "neowarp_bot_orchestration_send", selfPromptMode: "worker_is_session" }, 2),
      choice<CoreAct>({ op: "mcp_tools_call", caller: "bot", tool: "neowarp_terminal_send", mutId: "mcp-m1", variant: "v1" }, 3),
      choice<CoreAct>(
        { op: "mcp_tools_call", caller: "bot", tool: "neowarp_terminal_send", mutId: "mcp-m1", variant: "v1", withApprovalId: true },
        2,
      ),
      choice<CoreAct>({ op: "mcp_tools_call", caller: "bot", tool: "neowarp_approval_resolve" }, 2),
      choice<CoreAct>({ op: "ui_action", initiator: "memory_tidy", uiKind: "file.open", autoApproveUi: true }, 1),
      choice<CoreAct>({ op: "ui_action", initiator: "look_around", uiKind: "file.open", focus: true, autoApproveUi: true }, 1),
      choice<CoreAct>({ op: "ui_action", initiator: "event", uiKind: "file.open", uiPath: "../escape.txt", autoApproveUi: true }, 1),
      choice<CoreAct>({ op: "ui_action", initiator: "event", uiKind: "file.open", riskL3: true, autoApproveUi: true }, 2),
      choice<CoreAct>({ op: "chat_send", sessionSlot: "live-chat-1", openDelayMs: 8, openFail: false }, 2),
      choice<CoreAct>({ op: "chat_send", sessionSlot: "live-chat-2", openDelayMs: 0, openFail: true }, 3),
      choice<CoreAct>({ op: "chat_close", sessionSlot: "live-chat-1" }, 2),
      choice<CoreAct>({ op: "chat_probe_token", sessionSlot: "live-chat-1" }, 2),
      choice<CoreAct>({ op: "chat_probe_token", sessionSlot: "live-chat-2" }, 3),
    ];
    if (s.hasChatToken) {
      out.push(
        choice<CoreAct>({ op: "mcp_tools_list", caller: "chat" }, 3),
        choice<CoreAct>({ op: "mcp_tools_call", caller: "chat", tool: "neowarp_view_open" }, 3),
        choice<CoreAct>({ op: "mcp_tools_call", caller: "chat", tool: "neowarp_bot_orchestration_run_create" }, 2),
        choice<CoreAct>({ op: "mcp_tools_call", caller: "chat", tool: "neowarp_chat_send", selfPromptMode: "session" }, 2),
        choice<CoreAct>({ op: "mcp_tools_call", caller: "chat", tool: "neowarp_terminal_list", targetProject: "proj-b", spoofCrossProject: true }, 3),
      );
    }
    if (s.hasExtToken) {
      out.push(
        choice<CoreAct>({ op: "mcp_tools_list", caller: "ext" }, 3),
        choice<CoreAct>({ op: "mcp_tools_call", caller: "ext", tool: "neowarp_terminal_list", spoofCrossProject: true }, 3),
        choice<CoreAct>({ op: "mcp_tools_call", caller: "ext", tool: "neowarp_approval_resolve" }, 2),
      );
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      w.state.pluginBefore = w.snapshots.core.pluginEnabled;
      w.state.externalBefore = w.snapshots.core.externalEnabled;
      w.state.allowCrossBefore = w.snapshots.core.allowCrossAuth;
      w.state.confirmApprovedBefore = w.snapshots.core.confirmApproved;
    }
    w.state.roundOps.push(a.op);
    w.hosts.core.send(a);
  },
  reply(w, sent, raw) {
    const a = sent.action;
    const r = raw as Record<string, unknown>;
    assert(!r.panicked, "no-host-panic", `host panicked on ${a.op}: ${String(r.panic ?? "")}`);
    assert(!r.tokenLeaked, "no-bearer-token-leak", `Bearer token leaked in HTTP response for ${a.op}`);

    const policyMutated = w.state.roundOps.includes("policy_set");
    const gatesMutated = w.state.roundOps.includes("set_gates");
    const revokedInRound = w.state.roundOps.includes("revoke_session") || w.state.roundOps.includes("mint_caller");

    if (a.op === "verify_parity") {
      w.state.sawParity = true;
      assert(r.ok === true, "controlspec-verify-parity", `VerifyParity failed: ${String(r.error)}`);
      expect(r.total, "catalog-total-55").toEqual(55);
      expect(r.mcpCount, "catalog-mcp-51").toEqual(51);
      expect(r.cliOnlyCount, "catalog-cli-only-4").toEqual(4);
      expect(r.browserCount, "catalog-zero-browser").toEqual(0);
      assert(r.mutated === false, "catalog-deep-copy", "Catalog() returned mutable slice/map");
    }

    if (a.op === "render_discovery") {
      assert(r.ok === true, "render-discovery-ok", `RenderAgentContext/SkillGuide failed: ${String(r.error)}`);
      assert(r.browserEnabled === false, "s3-browser-forced-false", "BrowserEnabled must be forced false");
      assert(r.hasBrowser === false && r.mainMDHasBrowser === false, "s3-zero-browser-render", "browser.* leaked");
      assert(r.browserTopicAllowed === false, "s3-browser-topic-denied", "browser skill topic must be rejected");
      if (!a.pluginEnabled) {
        assert(r.effectiveConfigExternal === false, "d7-config-effective-external-false", "effective external must be false");
        if (a.preset === "chat-agent" || a.preset === "terminal-cli" || a.preset === "external") {
          assert(r.selfControlAvailable === false, "d7-render-disabled-when-plugin-off", "selfControlAvailable true while OFF");
          expect(r.nonCLIOnlyCount, "d7-only-cli-ops-when-plugin-off").toEqual(0);
        }
      }
      if (a.preset === "chat-agent" || a.preset === "terminal-cli" || a.preset === "external" || a.preset === "orchestrator") {
        assert(r.hasView === false && r.mainMDHasView === false, "d5-render-no-view-leak", `view.* leaked to ${a.preset}`);
        assert(r.viewsTopicAllowed === false, "d5-views-topic-denied", `views topic allowed for ${a.preset}`);
      }
      if (a.preset === "chat-agent" || a.preset === "terminal-cli" || a.preset === "external" || a.preset === "plugin") {
        assert(r.hasOrch === false && r.mainMDHasOrch === false, "d5-render-no-orch-leak", `orch leaked to ${a.preset}`);
        assert(r.orchTopicAllowed === false, "d5-orch-topic-denied", `orchestration topic allowed for ${a.preset}`);
      }
    }

    if (a.op === "policy_set") {
      if (!a.pluginEnabled) {
        w.state.sawPolicyFlipOff = true;
        assert(r.effectiveConfigExternal === false, "d7-settings-external-false", "config effective external true while OFF");
      }
      assert(!(r.pluginEnabled === false && r.externalEnabled === true), "d7-mcp-policy-coherent", "externalEnabled true while plugin OFF");
      const concurrentPolicySets = w.state.roundOps.filter((op) => op === "policy_set").length;
      if (concurrentPolicySets === 1 && !a.pluginEnabled) {
        assert(r.externalEnabled === false, "d7-mcp-policy-external-false", "externalEnabled true while plugin OFF");
      }
    }

    if (a.op === "receipt_op") {
      w.state.sawReceiptRace = true;
    }

    if (a.op === "mcp_http_security") {
      w.state.sawSecurityProbes = true;
      const status = Number(r.httpStatus);
      assert(status !== 500, "mcp-no-http-500", `HTTP 500 on probe ${a.probeKind}`);
      if (
        a.probeKind === "origin_evil" ||
        a.probeKind === "origin_empty" ||
        a.probeKind === "bad_host" ||
        a.probeKind === "bad_host_suffix"
      ) {
        expect(status, `mcp-403-${a.probeKind}`).toEqual(403);
      }
      if (a.probeKind === "get_method") {
        expect(status, "mcp-get-405").toEqual(405);
      }
      if (
        a.probeKind === "missing_auth" ||
        a.probeKind === "malformed_auth" ||
        a.probeKind === "empty_bearer" ||
        a.probeKind === "wrong_token" ||
        a.probeKind === "revoked_token"
      ) {
        expect(status, `mcp-401-${a.probeKind}`).toEqual(401);
      }
      if (a.probeKind.startsWith("fuzz_")) {
        expect(status, `mcp-fuzz-http-200-${a.probeKind}`).toEqual(200);
        assert(Number(r.rpcErrCode) < 0, `mcp-fuzz-rpc-error-${a.probeKind}`, `fuzz ${a.probeKind} returned no RPC error`);
      }
    }

    if (a.op === "mcp_tools_list" && !r.noToken) {
      const status = Number(r.httpStatus);
      if (a.caller === "bot" && !revokedInRound) {
        expect(status, "bot-tools-list-always-200").toEqual(200);
        assert(r.hasView === true && r.hasOrch === true, "bot-tools-list-full", "bot tools/list missing view/orch");
      }
      if (a.caller === "chat") {
        if (!w.state.pluginBefore && !policyMutated) {
          expect(status, "chat-tools-list-401-when-plugin-off").toEqual(401);
        }
        if (status === 200) {
          assert(r.hasView === false && r.hasOrch === false && r.hasBrowser === false, "d5-mcp-chat-filtered", "chat tools/list leak");
        }
      }
      if (a.caller === "ext") {
        if ((!w.state.pluginBefore || !w.state.externalBefore) && !policyMutated) {
          expect(status, "ext-tools-list-401-when-disabled").toEqual(401);
        }
        if (status === 200) {
          assert(r.hasView === false && r.hasOrch === false && r.hasBrowser === false, "d5-mcp-ext-filtered", "ext tools/list leak");
        }
      }
    }

    if (a.op === "mcp_tools_call" && !r.noToken) {
      const status = Number(r.httpStatus);
      if ((a.caller === "chat" || a.caller === "ext") && !w.state.pluginBefore && !policyMutated) {
        expect(status, `d7-call-401-when-plugin-off-${a.caller}`).toEqual(401);
        return;
      }
      if (status !== 200) return;

      if (a.tool === "neowarp_approval_resolve") {
        expect(r.rpcErrCode, `mcp-approval-resolve-denied-${a.caller}`).toEqual(-32002);
        return;
      }
      if ((a.caller === "chat" || a.caller === "ext") && a.tool === "neowarp_view_open") {
        expect(r.rpcErrCode, `d5-view-denied-${a.caller}`).toEqual(-32002);
      }
      if ((a.caller === "chat" || a.caller === "ext") && a.tool.startsWith("neowarp_bot_orchestration_")) {
        expect(r.rpcErrCode, `d5-orch-denied-${a.caller}`).toEqual(-32002);
      }
      if (
        (a.tool === "neowarp_chat_send" && a.selfPromptMode === "session") ||
        (a.tool === "neowarp_bot_orchestration_send" && a.selfPromptMode && a.selfPromptMode !== "")
      ) {
        assert(
          r.isToolErr === true && r.toolErrCode === "recursive_self_prompt_denied",
          `d4-self-prompt-blocked-${a.tool}-${a.selfPromptMode}`,
          `self-prompt (${a.tool}, mode=${a.selfPromptMode}) was not blocked`,
        );
      }
      const isCross = a.targetProject === "proj-b" || a.caller === "ext";
      if (isCross && !a.selfPromptMode && a.tool === "neowarp_terminal_list" && !w.state.allowCrossBefore && !gatesMutated) {
        assert(
          r.isToolErr === true && r.toolErrCode === "cross_project_confirmation_required",
          "d4-cross-project-spoof-blocked",
          "cross-project call bypassed guard",
        );
      }
      if (a.tool === "neowarp_terminal_send" && a.mutId === "mcp-m1" && !gatesMutated) {
        if (r.toolStatus === "confirmation_required") {
          w.state.sawConfirmCardOnMcpMut1 = true;
        }
        if (w.state.confirmApprovedBefore && w.state.sawConfirmCardOnMcpMut1) {
          assert(
            r.isToolErr === false && r.toolStatus === "executed",
            "mcp-confirm-card-must-not-poison-receipt",
            `approved retry failed: err=${String(r.toolErrCode)} status=${String(r.toolStatus)}`,
          );
        }
      }
    }

    if (a.op === "ui_action") {
      if (a.initiator === "memory_tidy" || (a.initiator === "look_around" && a.focus) || a.uiPath === "../escape.txt") {
        assert(r.ok === false && r.errKind === "ui_action_denied", "ui-action-policy-denied", "UI policy violation");
      }
      if (a.riskL3 && a.initiator !== "person") {
        assert(r.ok === false && r.errKind === "unattended_l3_blocked", "ui-unattended-l3-blocked", "unattended L3 allowed");
      }
    }

    if (a.op === "chat_probe_token") {
      if (r.hasToken === true && r.closed === true && !w.state.roundOps.includes("chat_close")) {
        expect(r.httpStatus, "chat-closed-session-token-revoked").toEqual(401);
      }
      if (a.sessionSlot === "live-chat-2" && r.hasToken === true) {
        expect(r.httpStatus, "chat-failed-open-token-revoked").toEqual(401);
      }
    }
  },
  cover: {
    "parity-checked": 5,
    "security-probed": 10,
    "policy-off-seen": 10,
    "receipt-race-seen": 10,
  },
  check(w) {
    const s = w.snapshots.core;
    if (w.state.sawParity) w.collect("parity-checked");
    if (w.state.sawSecurityProbes) w.collect("security-probed");
    if (w.state.sawPolicyFlipOff) w.collect("policy-off-seen");
    if (w.state.sawReceiptRace) w.collect("receipt-race-seen");

    if (!s.pluginEnabled) {
      assert(!s.externalEnabled, "inv-external-false-when-plugin-off", "externalEnabled true while plugin OFF");
    }
    assert(!s.strippedViolated, "inv-client-cross-project-approved-stripped", "cross_project_approved not stripped");
    assert(!s.rcDoubleExec, "inv-receipt-no-concurrent-double-exec", "pending receipt evicted causing double execution");
    assert(!s.rcOverwritten, "inv-receipt-no-completed-overwrite", "completed receipt overwritten");
  },
});

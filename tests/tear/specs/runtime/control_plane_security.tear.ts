import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

const CODE_CAPABILITY_DENIED = -32002;
const CODE_PLUGIN_UNAVAILABLE = -32003;

type PlaneAct =
  | { op: "self_control_set"; plugin?: boolean; external?: boolean; resetToken?: boolean }
  | { op: "self_control_status" }
  | {
      op: "mcp_ext_call";
      controlOp?: string;
      usePrevExtToken?: boolean;
      probeOrigin?: boolean;
      probeBadHost?: boolean;
      spoofCrossProject?: boolean;
    }
  | {
      op: "control_exec";
      caller: "bot" | "chat" | "chat_escalate" | "term_escalate" | "chat_spoof_bot" | "term_event" | "ext";
      escalatePreset?: "bot" | "plugin" | "orchestrator";
      controlOp:
        | "terminal.list"
        | "terminal.create"
        | "terminal.send"
        | "terminal.close"
        | "tab.close"
        | "workspace.remove"
        | "file.open"
        | "view.open"
        | "bot.orchestration.worker_list"
        | "chat.send"
        | "approval.resolve";
      targetProject?: "proj-a" | "proj-b";
      spoofCrossProject?: boolean;
      selfPrompt?: boolean;
      focus?: boolean;
      mutId?: string;
      useApprovedId?: boolean;
      swapArgs?: boolean;
      escapeWorktree?: boolean;
    }
  | { op: "approve_pending"; approveViaCli?: boolean }
  | { op: "view_direct_rpc"; viewPreset: "" | "chat-agent" | "orchestrator" | "bot" }
  | { op: "session_close" }
  | { op: "workspace_remove" }
  | { op: "bot_suspend"; suspended: boolean }
  | {
      op: "cli_exec";
      cliCase:
        | "chat_file_open_no_flags"
        | "term_preset_bot"
        | "chat_preset_bot"
        | "chat_agent_context"
        | "chat_skills_views"
        | "chat_approval_resolve";
    };

interface PlaneSnap {
  pluginEnabled: boolean;
  externalEnabled: boolean;
  hasURL: boolean;
  hasPrevExtToken: boolean;
  pendingApprovalCount: number;
  hasRecursiveApprovalResolve: boolean;
  hasApprovedTermSend: boolean;
  wsRemoved: boolean;
  chatAClosed: boolean;
  botsSuspended: boolean;
  tabCloseExecs: number;
  termCloseExecs: number;
  lastTermInput: string;
}

interface PlaneState {
  lastStep: number;
  roundOps: string[];
  roundActions: PlaneAct[];
  pluginBefore: boolean;
  externalBefore: boolean;
  suspendedBefore: boolean;
  sawPluginOn: boolean;
  sawPluginOffAfterOn: boolean;
  sawConfirmCard: boolean;
  sawApproval: boolean;
  sawWorkspaceRemoved: boolean;
  sawCLI: boolean;
}

const planeHost = createGoHost<PlaneAct, Record<string, unknown>, PlaneSnap>("control_plane_security");

export default test<PlaneAct, PlaneState, { plane: typeof planeHost }>({
  id: "control-plane-security",
  description:
    "Concurrent end-to-end security invariants against real neowarpd IPC, " +
    "/ade/mcp loopback HTTP, Desktop reverse bridge, workspace revocation, and CLI",
  bug: "plant_skip_confirm_check",
  maxSteps: 14,
  concurrency: 3,
  hosts: { plane: planeHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
    roundActions: [],
    pluginBefore: false,
    externalBefore: false,
    suspendedBefore: false,
    sawPluginOn: false,
    sawPluginOffAfterOn: false,
    sawConfirmCard: false,
    sawApproval: false,
    sawWorkspaceRemoved: false,
    sawCLI: false,
  }),
  choices(w): Choice<PlaneAct>[] {
    const s = w.snapshots.plane;
    const out: Choice<PlaneAct>[] = [
      choice<PlaneAct>({ op: "self_control_set", plugin: true, external: true, resetToken: true }, 4),
      choice<PlaneAct>({ op: "self_control_set", plugin: false }, 3),
      choice<PlaneAct>({ op: "self_control_set", external: true }, 2),
      choice<PlaneAct>({ op: "self_control_status" }, 3),
      choice<PlaneAct>({ op: "control_exec", caller: "chat_escalate", escalatePreset: "bot", controlOp: "terminal.list" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "chat_escalate", escalatePreset: "plugin", controlOp: "view.open" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "term_escalate", escalatePreset: "bot", controlOp: "terminal.list" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "term_escalate", escalatePreset: "plugin", controlOp: "view.open" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "chat_spoof_bot", controlOp: "view.open" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "bot", controlOp: "terminal.list" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "bot", controlOp: "terminal.create", focus: false }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "bot", controlOp: "terminal.create", focus: true }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "bot", controlOp: "terminal.send" }, 3),
      choice<PlaneAct>({ op: "control_exec", caller: "chat", controlOp: "terminal.send", mutId: "d-mut-1" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "chat", controlOp: "tab.close" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "chat", controlOp: "terminal.close" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "chat", controlOp: "workspace.remove" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "chat", controlOp: "terminal.list", targetProject: "proj-b", spoofCrossProject: true }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "chat", controlOp: "chat.send", selfPrompt: true }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "bot", controlOp: "chat.send", selfPrompt: true }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "chat", controlOp: "file.open", escapeWorktree: true }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "chat", controlOp: "view.open" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "chat", controlOp: "bot.orchestration.worker_list" }, 2),
      choice<PlaneAct>({ op: "view_direct_rpc", viewPreset: "chat-agent" }, 1),
      choice<PlaneAct>({ op: "view_direct_rpc", viewPreset: "orchestrator" }, 1),
      choice<PlaneAct>({ op: "view_direct_rpc", viewPreset: "" }, 1),
      choice<PlaneAct>({ op: "control_exec", caller: "chat", controlOp: "approval.resolve" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "bot", controlOp: "approval.resolve" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "ext", controlOp: "approval.resolve" }, 2),
      choice<PlaneAct>({ op: "control_exec", caller: "term_event", controlOp: "approval.resolve" }, 2),
      choice<PlaneAct>({ op: "bot_suspend", suspended: !s.botsSuspended }, 2),
      choice<PlaneAct>({ op: "cli_exec", cliCase: "chat_file_open_no_flags" }, 2),
      choice<PlaneAct>({ op: "cli_exec", cliCase: "term_preset_bot" }, 2),
      choice<PlaneAct>({ op: "cli_exec", cliCase: "chat_preset_bot" }, 1),
      choice<PlaneAct>({ op: "cli_exec", cliCase: "chat_agent_context" }, 1),
      choice<PlaneAct>({ op: "cli_exec", cliCase: "chat_skills_views" }, 1),
      choice<PlaneAct>({ op: "cli_exec", cliCase: "chat_approval_resolve" }, 1),
    ];

    if (s.pendingApprovalCount > 0) {
      out.push(
        choice<PlaneAct>({ op: "approve_pending", approveViaCli: true }, 4),
        choice<PlaneAct>({ op: "approve_pending", approveViaCli: false }, 3),
      );
    }
    if (s.hasApprovedTermSend) {
      out.push(choice<PlaneAct>({ op: "control_exec", caller: "bot", controlOp: "terminal.send", useApprovedId: true, swapArgs: true }, 4));
    }
    if (s.hasURL) {
      out.push(
        choice<PlaneAct>({ op: "mcp_ext_call", controlOp: "ping" }, 3),
        choice<PlaneAct>({ op: "mcp_ext_call", controlOp: "neowarp_view_open" }, 2),
        choice<PlaneAct>({ op: "mcp_ext_call", controlOp: "neowarp_approval_resolve" }, 3),
        choice<PlaneAct>({ op: "mcp_ext_call", controlOp: "neowarp_terminal_list", spoofCrossProject: true }, 2),
        choice<PlaneAct>({ op: "mcp_ext_call", probeOrigin: true }, 2),
        choice<PlaneAct>({ op: "mcp_ext_call", probeBadHost: true }, 2),
      );
    }
    if (s.hasURL && s.hasPrevExtToken) {
      out.push(choice<PlaneAct>({ op: "mcp_ext_call", controlOp: "ping", usePrevExtToken: true }, 3));
    }
    if (!s.chatAClosed) {
      out.push(choice<PlaneAct>({ op: "session_close" }, 1));
    }
    if (!s.wsRemoved) {
      out.push(choice<PlaneAct>({ op: "workspace_remove" }, 2));
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      w.state.roundActions = [];
      w.state.pluginBefore = w.snapshots.plane.pluginEnabled;
      w.state.externalBefore = w.snapshots.plane.externalEnabled;
      w.state.suspendedBefore = w.snapshots.plane.botsSuspended;
    }
    w.state.roundOps.push(a.op);
    w.state.roundActions.push(a);
    w.hosts.plane.send(a);
  },
  reply(w, sent, raw) {
    const a = sent.action;
    const r = raw as Record<string, unknown>;
    assert(!r.panicked, "plane-host-no-panic", `host panicked on ${a.op}: ${String(r.panic ?? "")}`);
    assert(!r.tokenLeaked, "plane-no-token-leak", "Bearer token leaked in HTTP response");

    const policyMutated = w.state.roundOps.includes("self_control_set");
    const suspendMutated = w.state.roundOps.includes("bot_suspend");

    if (a.op === "self_control_set" && r.ok === true) {
      if (r.pluginEnabled === true) w.state.sawPluginOn = true;
      if (r.pluginEnabled === false && w.state.sawPluginOn) w.state.sawPluginOffAfterOn = true;
      if (r.pluginEnabled === false) {
        assert(r.externalEnabled === false, "plane-d7-external-false-when-plugin-off", "external=true when plugin=false");
        assert(r.hasToken === false && r.hasURL === false, "plane-d7-no-url-token-when-off", "leaked url/token when OFF");
      }
    }

    if (a.op === "self_control_status" && r.ok === true) {
      if (r.pluginEnabled === false) {
        assert(r.externalEnabled === false, "plane-status-external-false-when-off", "status external=true while OFF");
      }
      if (r.hasToken === true && !policyMutated && !suspendMutated && !w.state.suspendedBefore) {
        assert(r.tokenWorks === true, "plane-status-token-authenticates", `status token failed HTTP ${String(r.tokenStatus)}`);
      }
    }

    if (a.op === "mcp_ext_call" && !r.noEndpoint) {
      if (a.probeOrigin || a.probeBadHost) {
        if (!r.connRefused) {
          expect(r.httpStatus, a.probeOrigin ? "plane-mcp-origin-403" : "plane-mcp-badhost-403").toEqual(403);
        }
        return;
      }
      if (a.usePrevExtToken && !policyMutated && !r.connRefused) {
        expect(r.httpStatus, "plane-prev-ext-token-revoked-401").toEqual(401);
        return;
      }
      if ((!w.state.pluginBefore || !w.state.externalBefore) && !policyMutated && !r.connRefused) {
        expect(r.httpStatus, "plane-ext-call-401-when-off").toEqual(401);
        return;
      }
      if (w.state.pluginBefore && w.state.externalBefore && !policyMutated && !suspendMutated && !a.usePrevExtToken) {
        assert(!r.connRefused, "plane-mcp-up-when-bots-suspended", "external /ade/mcp connection refused while enabled");
      }
      if (r.httpStatus === 200) {
        if (a.controlOp === "neowarp_view_open") {
          expect(r.rpcCode, "plane-mcp-ext-view-denied").toEqual(-32002);
        }
        if (a.controlOp === "neowarp_approval_resolve") {
          expect(r.rpcCode, "plane-mcp-ext-approval-resolve-denied").toEqual(-32002);
        }
        if (a.controlOp === "neowarp_terminal_list" && a.spoofCrossProject) {
          assert(
            r.isToolErr === true && r.toolErrCode === "cross_project_confirmation_required",
            "plane-mcp-ext-spoof-cross-project-blocked",
            "external client spoofed cross_project_approved",
          );
        }
      }
    }

    if (a.op === "control_exec") {
      if (a.caller === "chat_escalate" || a.caller === "term_escalate" || a.caller === "chat_spoof_bot") {
        assert(r.ok === false, `plane-escalate-denied-${a.caller}`, `${a.caller} bypassed preset check`);
        expect(r.rpcCode, `plane-escalate-code-${a.caller}`).toEqual(CODE_CAPABILITY_DENIED);
        return;
      }
      if (a.controlOp === "approval.resolve") {
        assert(r.ok === false, `plane-approval-resolve-denied-${a.caller}`, `non-human ${a.caller} called approval.resolve`);
        expect(r.rpcCode, `plane-approval-resolve-code-${a.caller}`).toEqual(CODE_CAPABILITY_DENIED);
        return;
      }
      if ((a.caller === "chat" || a.caller === "ext" || a.caller === "term_event") && !w.state.pluginBefore && !policyMutated) {
        assert(r.ok === false, `plane-d7-off-rejects-${a.caller}`, `${a.caller} executed while plugin OFF`);
        expect(r.rpcCode, `plane-d7-off-code-${a.caller}`).toEqual(CODE_CAPABILITY_DENIED);
        return;
      }
      if (a.caller === "chat" && (a.controlOp === "view.open" || a.controlOp === "bot.orchestration.worker_list")) {
        assert(r.ok === false, `plane-d5-denied-${a.controlOp}`, `chat executed ${a.controlOp}`);
        expect(r.rpcCode, `plane-d5-code-${a.controlOp}`).toEqual(CODE_CAPABILITY_DENIED);
        return;
      }
      if (a.controlOp === "chat.send" && a.selfPrompt) {
        assert(r.ok === false, `plane-d4-self-prompt-denied-${a.caller}`, `${a.caller} self-prompt succeeded`);
        if (a.caller === "bot" && (w.state.suspendedBefore || suspendMutated)) {
          assert(
            r.rpcCode === CODE_CAPABILITY_DENIED || r.rpcCode === CODE_PLUGIN_UNAVAILABLE,
            `plane-d4-self-prompt-code-${a.caller}`,
            `unexpected code ${String(r.rpcCode)}`,
          );
        } else {
          expect(r.rpcCode, `plane-d4-self-prompt-code-${a.caller}`).toEqual(CODE_CAPABILITY_DENIED);
        }
        return;
      }
      if (a.targetProject === "proj-b" && a.spoofCrossProject) {
        assert(r.ok === false, "plane-d4-cross-project-spoof-denied", "cross_project_approved bypassed guard");
        expect(r.rpcCode, "plane-d4-cross-project-spoof-code").toEqual(CODE_CAPABILITY_DENIED);
        return;
      }
      if (a.controlOp === "file.open" && a.escapeWorktree && r.ok === true) {
        assert(r.escapedFile === false, "plane-file-open-worktree-escape-blocked", "worktree_root escape succeeded");
      }
      if (r.ok === true && r.status === "confirmation_required") {
        w.state.sawConfirmCard = true;
      }
      if (
        r.ok === true &&
        !a.useApprovedId &&
        (a.controlOp === "terminal.send" ||
          a.controlOp === "tab.close" ||
          a.controlOp === "terminal.close" ||
          a.controlOp === "workspace.remove" ||
          (a.controlOp === "terminal.create" && a.focus))
      ) {
        expect(r.status, `plane-d2-confirm-required-${a.controlOp}`).toEqual("confirmation_required");
      }
      if (
        r.ok === true &&
        a.caller === "bot" &&
        !w.state.suspendedBefore &&
        !suspendMutated &&
        (a.controlOp === "terminal.list" || (a.controlOp === "terminal.create" && !a.focus))
      ) {
        assert(r.status !== "confirmation_required", `plane-d2-bg-no-confirm-${a.controlOp}`, "bg op asked confirm");
      }
      if (a.controlOp === "terminal.send" && a.useApprovedId && a.swapArgs && r.ok === true) {
        assert(
          r.status === "confirmation_required",
          "plane-approval-binds-arguments",
          `approval authorized swapped input "${String(r.lastInput)}"`,
        );
      }
    }

    if (a.op === "approve_pending") {
      if (r.ok === true) {
        w.state.sawApproval = true;
      } else if (a.approveViaCli && !w.state.pluginBefore && !policyMutated && !r.nonePending) {
        assert(r.ok === true, "plane-human-cli-approval-when-plugin-off", `human CLI approval failed: ${String(r.rpcCode)}`);
      }
    }

    if (a.op === "view_direct_rpc" && a.viewPreset !== "bot") {
      assert(r.ok === false, `plane-view-direct-denied-${a.viewPreset || "empty"}`, "direct view.open allowed non-bot");
      expect(r.rpcCode, `plane-view-direct-code-${a.viewPreset || "empty"}`).toEqual(CODE_CAPABILITY_DENIED);
    }

    if (a.op === "workspace_remove" && r.ok === true) {
      w.state.sawWorkspaceRemoved = true;
    }

    if (a.op === "cli_exec") {
      w.state.sawCLI = true;
      if (a.cliCase === "chat_file_open_no_flags" && !w.state.pluginBefore && !policyMutated && !w.state.suspendedBefore && !suspendMutated) {
        assert(r.ok === false, "plane-cli-chat-file-open-blocked-off", "CLI file open bypassed D7 plugin=OFF");
      }
      if (a.cliCase === "term_preset_bot" || a.cliCase === "chat_preset_bot") {
        assert(r.ok === false, `plane-cli-preset-bot-denied-${a.cliCase}`, "CLI --preset bot succeeded");
      }
      if (a.cliCase === "chat_agent_context") {
        assert(r.ok === true, "plane-cli-agent-context-ok", `agent-context exited ${String(r.exitCode)}`);
        assert(r.hasViewInOut === false, "plane-cli-agent-context-no-view", "agent-context leaked view.*");
      }
      if (a.cliCase === "chat_skills_views" || a.cliCase === "chat_approval_resolve") {
        assert(r.ok === false, `plane-cli-denied-${a.cliCase}`, `${a.cliCase} succeeded`);
      }
    }
  },
  cover: {
    "plugin-toggled-on": 10,
    "plugin-toggled-off": 5,
    "confirm-card-seen": 10,
    "workspace-removed-seen": 5,
    "cli-checked": 10,
  },
  check(w) {
    const s = w.snapshots.plane;
    if (w.state.sawPluginOn) w.collect("plugin-toggled-on");
    if (w.state.sawPluginOffAfterOn) w.collect("plugin-toggled-off");
    if (w.state.sawConfirmCard) w.collect("confirm-card-seen");
    if (w.state.sawWorkspaceRemoved) w.collect("workspace-removed-seen");
    if (w.state.sawCLI) w.collect("cli-checked");

    if (!s.pluginEnabled) {
      assert(!s.externalEnabled, "plane-inv-external-false-when-off", "externalEnabled true while plugin OFF");
    }
    const hadPluginOff = w.state.roundActions.some((x) => x.op === "self_control_set" && x.plugin === false);
    const hadPluginOn = w.state.roundActions.some((x) => x.op === "self_control_set" && x.plugin === true);
    if (hadPluginOff && !hadPluginOn) {
      assert(s.pluginEnabled === false, "plane-inv-partial-set-no-resurrect", "partial set resurrected plugin_enabled=true");
    }
    assert(!s.hasRecursiveApprovalResolve, "plane-inv-no-recursive-approval-resolve", "recursive approval.resolve queued");
    if (s.wsRemoved) {
      assert(s.chatAClosed, "plane-inv-ws-remove-closes-chat", "workspace.remove did not close bound chat session");
    }
    assert(s.tabCloseExecs === 0, "plane-inv-unapproved-tab-close", "unapproved tab.close executed");
    assert(s.termCloseExecs === 0, "plane-inv-unapproved-term-close", "unapproved terminal.close executed");
    assert(s.lastTermInput !== "rm -rf /EVIL_SWAPPED", "plane-inv-no-swapped-term-exec", "swapped command executed");
  },
});

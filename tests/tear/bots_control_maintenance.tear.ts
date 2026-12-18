import { assert, choice, knownBug, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "./go_bridge";

type ControlAct =
  | { op: "mailbox_send"; reqId?: string; body?: string }
  | { op: "mailbox_check" }
  | { op: "mailbox_advance_gen" }
  | { op: "mailbox_ack"; delivery: string }
  | { op: "receipt_race_fail"; reqId: string; failFn: boolean }
  | { op: "toggle_allow_worker_appr"; allowWorker: boolean }
  | { op: "create_pending_approval"; apprKind: "l1" | "l3" }
  | {
      op: "approve_worker_prompt";
      apprAlias: string;
      apprKind: "l1" | "l3" | "human_q";
      apprScope: "allow_once" | "allow_bot";
      bot: "a" | "b";
    }
  | { op: "toggle_auto_approve_ui"; autoApprove: boolean }
  | {
      op: "ui_dispatch";
      uiKind: "file.open" | "offer.proposal" | "bot.chats.open";
      uiInitiator: "person" | "schedule" | "look_around" | "memory_tidy";
      uiFocus: boolean;
      uiPath: string;
      uiPolicyAct: "" | "merge_pr";
    };

interface ControlReply {
  ok: boolean;
  error?: string;
  alias?: string;
  errIsFenced: boolean;
  errIsMismatch: boolean;
  errIsInProgress: boolean;
  errIsUnattended: boolean;
  errIsUIDenied: boolean;
  errIsHumanReq: boolean;
  errIsStanding: boolean;
  status?: string;
  msgCount?: number;
  replayed: boolean;
  delStatusAfter?: string;
}

interface ControlSnap {
  consumerGen: number;
  outstandingDels: string[];
  fencedDels: string[];
  ackedDels: string[];
  pendingApprL1: string[];
  pendingApprL3: string[];
  allowWorkerAppr: boolean;
  autoApproveUi: boolean;
  uiExecCount: number;
  unreadMailboxMsgs: number;
}

const ctrlHost = createGoHost<ControlAct, ControlReply, ControlSnap>("bots_control_ui");

export const botsControlMailboxUiTest = test<ControlAct, {}, { ctrl: typeof ctrlHost }>({
  id: "bots-control-mailbox-approvals-ui",
  bug: "bypass-unattended-l3",
  description:
    "Verify Orchestrator FIFO mailbox fencing, RunIdempotent fail race, worker approval boundaries, and UIActionController safety fuses",
  maxSteps: 14,
  concurrency: 2,
  hosts: { ctrl: ctrlHost },
  state: () => ({}),
  choices(w): Choice<ControlAct>[] {
    const s = w.snapshots.ctrl;
    const out: Choice<ControlAct>[] = [
      choice<ControlAct>({ op: "mailbox_send", body: "msg" }, 3),
      choice<ControlAct>({ op: "mailbox_check" }, 3),
      choice<ControlAct>({ op: "mailbox_advance_gen" }, 4),
      choice<ControlAct>({ op: "receipt_race_fail", reqId: "race-1", failFn: true }, 4),
      choice<ControlAct>({ op: "receipt_race_fail", reqId: "race-1", failFn: false }, 4),
      choice<ControlAct>({ op: "toggle_allow_worker_appr", allowWorker: !s.allowWorkerAppr }, 1),
      choice<ControlAct>({ op: "create_pending_approval", apprKind: "l1" }, 2),
      choice<ControlAct>({ op: "create_pending_approval", apprKind: "l3" }, 2),
      choice<ControlAct>({ op: "toggle_auto_approve_ui", autoApprove: !s.autoApproveUi }, 1),
      choice<ControlAct>(
        {
          op: "ui_dispatch",
          uiKind: "offer.proposal",
          uiInitiator: "schedule",
          uiFocus: false,
          uiPath: "",
          uiPolicyAct: "merge_pr",
        },
        2,
      ),
      choice<ControlAct>(
        {
          op: "ui_dispatch",
          uiKind: "file.open",
          uiInitiator: "person",
          uiFocus: false,
          uiPath: "escape-link/secret.txt",
          uiPolicyAct: "",
        },
        2,
      ),
      choice<ControlAct>(
        {
          op: "ui_dispatch",
          uiKind: "bot.chats.open",
          uiInitiator: "memory_tidy",
          uiFocus: false,
          uiPath: "",
          uiPolicyAct: "",
        },
        1,
      ),
    ];
    for (const d of s.outstandingDels.slice(0, 2)) {
      out.push(choice<ControlAct>({ op: "mailbox_ack", delivery: d }, 5));
    }
    for (const a1 of s.pendingApprL1.slice(0, 1)) {
      out.push(
        choice<ControlAct>({ op: "approve_worker_prompt", apprAlias: a1, apprKind: "l1", apprScope: "allow_bot", bot: "a" }, 2),
        choice<ControlAct>({ op: "approve_worker_prompt", apprAlias: a1, apprKind: "human_q", apprScope: "allow_once", bot: "a" }, 2),
        choice<ControlAct>({ op: "approve_worker_prompt", apprAlias: a1, apprKind: "l1", apprScope: "allow_once", bot: "b" }, 2),
      );
    }
    for (const a3 of s.pendingApprL3.slice(0, 1)) {
      out.push(choice<ControlAct>({ op: "approve_worker_prompt", apprAlias: a3, apprKind: "l3", apprScope: "allow_once", bot: "a" }, 2));
    }
    return out;
  },
  act(w, a) {
    w.hosts.ctrl.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as ControlReply;
    const a = sent.action;
    if (a.op === "mailbox_ack" && r.ok) {
      if (r.delStatusAfter !== "acknowledged") {
        knownBug("C1-mailbox-ack-fenced-toctou", { issue: "tear-audit-2026-12-18" });
      }
      assert(
        r.delStatusAfter === "acknowledged",
        "mailbox-ack-never-succeeds-on-fenced",
        `Ack(${a.delivery}) returned nil error while DB delivery status is ${r.delStatusAfter}`,
      );
    }
    if (a.op === "receipt_race_fail" && !r.ok) {
      assert(
        !r.errIsMismatch,
        "receipt-identical-payload-never-mismatches",
        `RunIdempotent returned ErrReceiptPayloadMismatch for identical payload/method: ${r.error}`,
      );
    }
    if (a.op === "approve_worker_prompt") {
      if (a.apprScope === "allow_bot") {
        assert(!r.ok && r.errIsStanding, "worker-appr-forbids-standing", `standing scope allowed: ${JSON.stringify(r)}`);
      }
      if (a.apprKind === "l3" || a.apprKind === "human_q") {
        assert(!r.ok, "worker-appr-forbids-l3-and-human-q", `L3/human_q unexpectedly approved by bot`);
      }
      if (a.bot === "b") {
        assert(!r.ok, "worker-appr-cross-bot-blocked", `bot B approved bot A worker`);
      }
    }
    if (a.op === "ui_dispatch") {
      if (a.uiInitiator === "schedule" && a.uiPolicyAct === "merge_pr") {
        assert(!r.ok && r.errIsUnattended, "ui-blocks-unattended-l3", `unattended L3 UI action was NOT blocked: ${JSON.stringify(r)}`);
      }
      if (a.uiPath.includes("escape-link")) {
        assert(!r.ok && r.errIsUIDenied, "ui-blocks-symlink-escape", `symlink/junction escape UI action succeeded`);
      }
      if (a.uiInitiator === "memory_tidy") {
        assert(!r.ok && r.errIsUIDenied, "ui-blocks-memory-tidy", `memory_tidy UI action succeeded`);
      }
    }
  },
  check() {},
});

type ReceiptAct = { op: "receipt_race_fail"; reqId: "r1" | "r2"; failFn: boolean };

const receiptHost = createGoHost<ReceiptAct, ControlReply, ControlSnap>("bots_control_ui");

export const botsControlReceiptRaceTest = test<ReceiptAct, {}, { ctrl: typeof receiptHost }>({
  id: "bots-control-receipt-race",
  description: "Concurrent RunIdempotent with transient fn error must never return ErrReceiptPayloadMismatch for identical payload",
  maxSteps: 10,
  concurrency: 3,
  hosts: { ctrl: receiptHost },
  state: () => ({}),
  choices(): Choice<ReceiptAct>[] {
    return [
      choice<ReceiptAct>({ op: "receipt_race_fail", reqId: "r1", failFn: true }, 4),
      choice<ReceiptAct>({ op: "receipt_race_fail", reqId: "r1", failFn: true }, 4),
      choice<ReceiptAct>({ op: "receipt_race_fail", reqId: "r1", failFn: false }, 4),
      choice<ReceiptAct>({ op: "receipt_race_fail", reqId: "r2", failFn: true }, 2),
    ];
  },
  act(w, a) {
    w.hosts.ctrl.send(a);
  },
  reply(_w, _sent, raw) {
    const r = raw as ControlReply;
    if (!r.ok) {
      assert(
        !r.errIsMismatch,
        "receipt-identical-payload-never-mismatches",
        `RunIdempotent returned ErrReceiptPayloadMismatch during concurrent fail/delete race: ${r.error}`,
      );
    }
  },
  check() {},
});

type PRWipeAct =
  | { op: "set_live_pr"; draft: "false"; headSha: "" | "sha-1" | "sha-2"; fetchErr: boolean }
  | { op: "set_awaiting_push"; awaiting: boolean }
  | { op: "process_event"; event: "pr_pushed" | "ci_failed"; actor: "alice"; eventSha: "" | "sha-1" | "sha-2"; singleOwner: boolean };

interface PRReply {
  ok: boolean;
  error?: string;
  kind?: string;
  reason?: string;
  fetchDelta: number;
  lastShaAfter: string;
}

interface PRSnap {
  status: string;
  pausedReason: string;
  ciRounds: number;
  commentCount: number;
  lastHeadSha: string;
  awaitingPush: boolean;
  humanTakeover: boolean;
  isTerminal: boolean;
  stale: boolean;
}

interface PRWipeState {
  lastStep: number;
  wasAwaiting: boolean;
  wasActive: boolean;
  liveSha: "" | "sha-1" | "sha-2";
  clearedByEmptyBotPush: boolean;
}

const prWipeHost = createGoHost<PRWipeAct, PRReply, PRSnap>("bots_pr_watch");

export const botsPrWatchShaWipeTest = test<PRWipeAct, PRWipeState, { pr: typeof prWipeHost }>({
  id: "bots-pr-watch-sha-wipe",
  description:
    "Verify PR watch empty-SHA bot-push contract: awaitingPush + empty-SHA pr_pushed clears stale headSha without false human_takeover",
  maxSteps: 10,
  hosts: { pr: prWipeHost },
  state: () => ({
    lastStep: -1,
    wasAwaiting: false,
    wasActive: true,
    liveSha: "sha-1",
    clearedByEmptyBotPush: false,
  }),
  choices(): Choice<PRWipeAct>[] {
    return [
      choice<PRWipeAct>({ op: "set_live_pr", draft: "false", headSha: "", fetchErr: false }, 3),
      choice<PRWipeAct>({ op: "set_live_pr", draft: "false", headSha: "sha-2", fetchErr: false }, 3),
      choice<PRWipeAct>({ op: "set_awaiting_push", awaiting: true }, 4),
      choice<PRWipeAct>({ op: "process_event", event: "pr_pushed", actor: "alice", eventSha: "", singleOwner: true }, 4),
      choice<PRWipeAct>({ op: "process_event", event: "ci_failed", actor: "alice", eventSha: "sha-2", singleOwner: true }, 4),
    ];
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.wasAwaiting = w.snapshots.pr.awaitingPush;
      w.state.wasActive = w.snapshots.pr.status === "watching" && w.snapshots.pr.pausedReason === "";
    }
    if (a.op === "set_live_pr") {
      w.state.liveSha = a.headSha;
    }
    w.hosts.pr.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as PRReply;
    const a = sent.action;
    if (a.op === "process_event" && r.ok && w.state.wasActive) {
      if (a.event === "pr_pushed" && w.state.wasAwaiting && a.eventSha === "" && w.state.liveSha === "") {
        assert(
          r.kind === "drop" && r.reason === "bot_push_recorded" && r.lastShaAfter === "",
          "prwatch-empty-bot-push-clears-sha",
          `expected drop/bot_push_recorded with cleared SHA, got ${JSON.stringify(r)}`,
        );
        w.state.clearedByEmptyBotPush = true;
      } else if (a.event === "pr_pushed") {
        w.state.clearedByEmptyBotPush = false;
      } else if (a.event === "ci_failed" && w.state.clearedByEmptyBotPush) {
        assert(
          r.reason !== "human_takeover",
          "prwatch-post-empty-push-ci-no-false-takeover",
          `subsequent ci_failed falsely triggered human_takeover after empty-SHA bot push: ${JSON.stringify(r)}`,
        );
        w.state.clearedByEmptyBotPush = false;
      }
    }
  },
  check(w) {
    assert(
      !w.snapshots.pr.humanTakeover || !w.state.clearedByEmptyBotPush,
      "prwatch-no-human-takeover-immediately-after-bot-push",
      `watch paused for human_takeover right after bot push`,
    );
  },
});

type PRStaleAct =
  | { op: "set_live_pr"; draft: "nil" | "true" | "false"; headSha: "" | "sha-1" | "sha-2"; fetchErr: boolean }
  | {
      op: "process_event";
      event: "ci_failed" | "ci_passed" | "pr_conflicted" | "comment" | "pr_pushed" | "pr_ready" | "pr_merged" | "pr_closed";
      actor: "alice" | "coderabbitai";
      eventSha: "" | "sha-1" | "sha-2";
      singleOwner: boolean;
    }
  | { op: "set_awaiting_push"; awaiting: boolean }
  | { op: "resume" }
  | { op: "advance_clock"; hours: 1 | 73 };

interface PRStaleState {
  wasTerminal: boolean;
  lastStep: number;
  liveDraft: "nil" | "true" | "false";
  liveFetchErr: boolean;
  wasStale: boolean;
}

const prStaleHost = createGoHost<PRStaleAct, PRReply, PRSnap>("bots_pr_watch");

export const botsPrWatchShaStaleTest = test<PRStaleAct, PRStaleState, { pr: typeof prStaleHost }>({
  id: "bots-pr-watch-sha-stale",
  description:
    "Verify PR Watch invariants: stale pr_ready arms without waking, review-bot drops before gh, draft fail-closed, caps, terminal monotonicity",
  maxSteps: 14,
  hosts: { pr: prStaleHost },
  state: () => ({ wasTerminal: false, lastStep: -1, liveDraft: "false", liveFetchErr: false, wasStale: false }),
  choices(): Choice<PRStaleAct>[] {
    return [
      choice<PRStaleAct>({ op: "set_live_pr", draft: "false", headSha: "", fetchErr: false }, 3),
      choice<PRStaleAct>({ op: "set_live_pr", draft: "false", headSha: "sha-1", fetchErr: false }, 2),
      choice<PRStaleAct>({ op: "set_live_pr", draft: "true", headSha: "sha-1", fetchErr: false }, 2),
      choice<PRStaleAct>({ op: "set_live_pr", draft: "nil", headSha: "", fetchErr: true }, 2),
      choice<PRStaleAct>({ op: "set_awaiting_push", awaiting: true }, 3),
      choice<PRStaleAct>({ op: "process_event", event: "pr_pushed", actor: "alice", eventSha: "", singleOwner: true }, 3),
      choice<PRStaleAct>({ op: "process_event", event: "ci_failed", actor: "alice", eventSha: "sha-1", singleOwner: true }, 3),
      choice<PRStaleAct>({ op: "process_event", event: "ci_passed", actor: "alice", eventSha: "sha-1", singleOwner: true }, 2),
      choice<PRStaleAct>({ op: "process_event", event: "comment", actor: "alice", eventSha: "sha-1", singleOwner: true }, 2),
      choice<PRStaleAct>({ op: "process_event", event: "comment", actor: "coderabbitai", eventSha: "sha-1", singleOwner: true }, 2),
      choice<PRStaleAct>({ op: "process_event", event: "pr_ready", actor: "alice", eventSha: "sha-1", singleOwner: true }, 4),
      choice<PRStaleAct>({ op: "process_event", event: "pr_merged", actor: "alice", eventSha: "sha-1", singleOwner: true }, 1),
      choice<PRStaleAct>({ op: "process_event", event: "pr_closed", actor: "alice", eventSha: "sha-1", singleOwner: true }, 1),
      choice<PRStaleAct>({ op: "resume" }, 2),
      choice<PRStaleAct>({ op: "advance_clock", hours: 73 }, 3),
    ];
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.wasStale = w.snapshots.pr.stale;
      if (w.snapshots.pr.isTerminal) {
        w.state.wasTerminal = true;
      }
    }
    if (a.op === "set_live_pr") {
      w.state.liveDraft = a.draft;
      w.state.liveFetchErr = a.fetchErr;
    }
    w.hosts.pr.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as PRReply;
    const a = sent.action;
    if (a.op === "process_event" && r.ok) {
      if (a.event === "comment" && a.actor === "coderabbitai") {
        assert(r.kind === "drop" && r.fetchDelta === 0, "prwatch-drops-review-bot-before-gh", `review bot triggered gh api/wake`);
      }
      if ((w.state.liveDraft !== "false" || w.state.liveFetchErr) && a.event !== "pr_merged") {
        assert(r.kind !== "wake", "prwatch-draft-fail-closed", `draft/unknown PR unexpectedly woke on ${a.event}`);
      }
      if (a.event === "pr_ready") {
        assert(r.kind === "drop", "prwatch-pr-ready-never-wakes", `pr_ready unexpectedly returned kind=${r.kind}`);
      }
      if (w.state.wasStale && a.event !== "pr_merged" && a.event !== "pr_pushed" && a.event !== "pr_ready") {
        assert(
          r.kind === "drop",
          "prwatch-stale-drops-events",
          `stale (>72h) watch unexpectedly woke on ${a.event}: ${JSON.stringify(r)}`,
        );
      }
    }
  },
  check(w) {
    const s = w.snapshots.pr;
    if (w.state.wasTerminal) {
      assert(s.isTerminal && s.status === "completed", "prwatch-terminal-immutable", `terminal watch revived`);
    }
    assert(s.ciRounds <= 3, "prwatch-ci-rounds-bounded", `CIRounds exceeded 3`);
    assert(s.commentCount <= 10, "prwatch-comment-count-bounded", `CommentCount exceeded 10`);
  },
});

type PowerAct =
  | { op: "power_suspend" }
  | { op: "power_resume" }
  | { op: "power_advance"; awakeSec: number; wallExtra: number }
  | { op: "power_run_gate"; mayStart: boolean; wallExtra: number };

interface PowerReply {
  ok: boolean;
  error?: string;
  slept?: boolean;
  shouldCountFailure?: boolean;
  classifiedSleep?: boolean;
  gateDeferred?: boolean;
  gateKept?: boolean;
  gateFirstErr?: string;
  gateRetryOK?: boolean;
  gateRetryDelivered?: boolean;
}

interface PowerSnap {
  awakeSettled: boolean;
  suspends: number;
}

const powerHost = createGoHost<PowerAct, PowerReply, PowerSnap>("bots_power_gate");

export const botsMaintPowerGateTest = test<PowerAct, {}, { power: typeof powerHost }>({
  id: "bots-maint-power-gate-baseline",
  description:
    "Verify AwakeClock suspend/resume, sleep classification (never counted as failure), and fresh one-shot RunGate retry recovery",
  maxSteps: 12,
  concurrency: 2,
  hosts: { power: powerHost },
  state: () => ({}),
  choices(): Choice<PowerAct>[] {
    return [
      choice<PowerAct>({ op: "power_suspend" }, 2),
      choice<PowerAct>({ op: "power_resume" }, 2),
      choice<PowerAct>({ op: "power_advance", awakeSec: 130, wallExtra: 0 }, 2),
      choice<PowerAct>({ op: "power_advance", awakeSec: 5, wallExtra: 25 }, 2),
      choice<PowerAct>({ op: "power_run_gate", mayStart: false, wallExtra: 0 }, 3),
      choice<PowerAct>({ op: "power_run_gate", mayStart: true, wallExtra: 25 }, 2),
      choice<PowerAct>({ op: "power_run_gate", mayStart: true, wallExtra: 0 }, 2),
    ];
  },
  act(w, a) {
    w.hosts.power.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as PowerReply;
    const a = sent.action;
    if (a.op === "power_run_gate" && r.ok) {
      if (r.slept) {
        assert(
          !r.shouldCountFailure && r.classifiedSleep === true,
          "sleep-never-counts-failure",
          `slept run counted as failure or not classified as sleep`,
        );
      }
      if (r.gateRetryDelivered) {
        assert(
          !r.gateDeferred && r.gateKept === true,
          "rungate-fresh-retry-clean",
          `fresh one-shot RunGate retry had unexpected flags deferred=${r.gateDeferred} kept=${r.gateKept}`,
        );
      }
    }
  },
  check() {},
});

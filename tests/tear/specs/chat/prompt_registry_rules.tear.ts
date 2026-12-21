import { assert, choice, expect, g, generated, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "prepare_when"; whenCase: string }
  | {
      op: "register";
      promptId: string;
      sessionId: string;
      turnId: string;
      kind: "approval" | "question" | "form";
      tool: string;
      pattern: string;
      cmd: string;
      l3: boolean;
    }
  | {
      op: "resolve";
      promptId: string;
      sessionId: string;
      decision: "approve" | "reject" | "cancel";
      scope: "once" | "session" | "project";
      feedback: string;
      answerMode: string;
    }
  | { op: "cancel_one"; promptId: string; sessionId: string }
  | { op: "cancel_session"; sessionId: string }
  | { op: "list_cold" }
  | { op: "match_rule_reopen"; sessionId: string; tool: string; pattern: string; cmd: string; l3: boolean }
  | { op: "revoke_rule"; sessionId: string; tool: string; pattern: string; cmd: string }
  | { op: "advance_clock"; minutes: number };

interface WaiterOut {
  done?: boolean;
  allow?: boolean;
  allowForSession?: boolean;
  cancel?: boolean;
  reason?: string;
  err?: string;
}

interface Reply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  whenCase?: string;
  rejected?: boolean;
  isInvalid?: boolean;
  evalMatches?: boolean;
  accepted?: boolean;
  promptId?: string;
  sessionId?: string;
  turnId?: string;
  existedTerminalBefore?: boolean;
  resolved?: boolean;
  errKind?: string;
  decision?: string;
  scope?: string;
  feedback?: string;
  hasRuleId?: boolean;
  answerMode?: string;
  wasQuestion?: boolean;
  cascadedIds?: string[];
  autoApprovedIds?: string[];
  targetWaiter?: WaiterOut;
  cascadedWaiters?: Record<string, WaiterOut>;
  autoApprovedWaiters?: Record<string, WaiterOut>;
  cancelled?: boolean;
  cancelledIds?: string[];
  waiter?: WaiterOut;
  coldLen?: number;
  coldIsNil?: boolean;
  missingLen?: number;
  missingIsNil?: boolean;
  adapterOpens?: number;
  liveMatched?: boolean;
  reopenedMatched?: boolean;
  reopenedCount?: number;
  revoked?: boolean;
  stillMatches?: boolean;
  evictedCount?: number;
  retainedCount?: number;
  expiredStillFound?: string[];
  freshMissing?: string[];
}

interface PendingSummary {
  promptId: string;
  sessionId: string;
  turnId: string;
  kind: string;
  tool: string;
  pattern: string;
  l3: boolean;
}

interface Snap {
  pending: PendingSummary[];
  pendingCount: number;
  orderingOk: boolean;
  dbRules: string[];
  phantomRules: string[];
  adapterOpens: number;
}

interface State {
  stepCount: number;
  nextFreshId: number;
  lastPending: PendingSummary[];
  sawCascade: boolean;
  sawFeedbackReject: boolean;
  sawSessionAutoApprove: boolean;
  sawProjectAutoApprove: boolean;
  sawReopenMatch: boolean;
  sawRevoke: boolean;
  sawEviction: boolean;
  sawColdList: boolean;
  sawQuestionResolved: boolean;
}

const promptsHost = createGoHost<Act, Reply, Snap>("prompt_registry_rules");

const SESSIONS = ["s1", "s2"] as const;
const TURNS = ["t1", "t2"] as const;
const TOOLS = [
  { tool: "Bash", pattern: "git *", cmd: "git status" },
  { tool: "Bash", pattern: "", cmd: "rm -rf tmp" },
  { tool: "Edit", pattern: "*", cmd: "edit main.go" },
  { tool: "Read", pattern: "", cmd: "read README.md" },
] as const;

export default test<Act, State, { prompts: typeof promptsHost }>({
  id: "prompt-registry-rules",
  description:
    "Concurrent model test of PromptRegistry, WhenCondition DAGs, Defect Tunnel cascades, " +
    "3-scope (once/session/project) SQLite rules, cold ListPrompts, and 10m fake-clock retention",
  bug: "planted_skip_cascade",
  maxSteps: 16,
  concurrency: 3,
  hosts: { prompts: promptsHost },
  state: () => ({
    stepCount: 0,
    nextFreshId: 0,
    lastPending: [],
    sawCascade: false,
    sawFeedbackReject: false,
    sawSessionAutoApprove: false,
    sawProjectAutoApprove: false,
    sawReopenMatch: false,
    sawRevoke: false,
    sawEviction: false,
    sawColdList: false,
    sawQuestionResolved: false,
  }),
  choices(w): Choice<Act>[] {
    const snap = w.snapshots.prompts;
    const pending = snap?.pending ?? [];
    const freshA = `p${w.state.nextFreshId}`;
    const freshB = `p${w.state.nextFreshId + 1}`;
    const list: Choice<Act>[] = [
      generated(
        "register",
        g.oneOf(
          ...TOOLS.map((t) =>
            g.object({
              op: g.constant("register" as const),
              promptId: g.oneOf(g.constant(freshA), g.constant(freshB)),
              sessionId: g.oneOf(...SESSIONS.map((x) => g.constant(x))),
              turnId: g.oneOf(...TURNS.map((x) => g.constant(x))),
              kind: g.oneOf(
                g.constant("approval" as const),
                g.constant("approval" as const),
                g.constant("approval" as const),
                g.constant("question" as const),
                g.constant("form" as const),
              ),
              tool: g.constant(t.tool),
              pattern: g.constant(t.pattern),
              cmd: g.constant(t.cmd),
              l3: g.oneOf(g.constant(false), g.constant(false), g.constant(false), g.constant(true)),
            }),
          ),
        ),
        12,
      ),
      generated(
        "prepare_when",
        g.object({
          op: g.constant("prepare_when" as const),
          whenCase: g.oneOf(
            g.constant("valid_dag"),
            g.constant("self_ref"),
            g.constant("forward_ref"),
            g.constant("cycle"),
            g.constant("bad_op"),
            g.constant("unknown_opt"),
            g.constant("whitespace_id"),
          ),
        }),
        3,
      ),
      choice<Act>({ op: "list_cold" }, 2),
      generated(
        "match_rule_reopen",
        g.oneOf(
          ...TOOLS.map((t) =>
            g.object({
              op: g.constant("match_rule_reopen" as const),
              sessionId: g.oneOf(...SESSIONS.map((x) => g.constant(x))),
              tool: g.constant(t.tool),
              pattern: g.constant(t.pattern),
              cmd: g.constant(t.cmd),
              l3: g.oneOf(g.constant(false), g.constant(false), g.constant(true)),
            }),
          ),
        ),
        3,
      ),
      generated(
        "revoke_rule",
        g.oneOf(
          ...TOOLS.map((t) =>
            g.object({
              op: g.constant("revoke_rule" as const),
              sessionId: g.oneOf(...SESSIONS.map((x) => g.constant(x))),
              tool: g.constant(t.tool),
              pattern: g.constant(t.pattern),
              cmd: g.constant(t.cmd),
            }),
          ),
        ),
        3,
      ),
      choice<Act>({ op: "advance_clock", minutes: 5 }, 1),
      choice<Act>({ op: "advance_clock", minutes: 10 }, 2),
      choice<Act>({ op: "cancel_session", sessionId: "s1" }, 1),
      choice<Act>({ op: "cancel_session", sessionId: "s2" }, 1),
    ];

    if (pending.length > 0) {
      for (const p of pending.slice(0, 3)) {
        list.push(
          choice<Act>(
            {
              op: "resolve",
              promptId: p.promptId,
              sessionId: p.sessionId,
              decision: "approve",
              scope: "project",
              feedback: "",
              answerMode: p.kind === "approval" ? "valid_fast" : "valid_deep",
            },
            5,
          ),
          choice<Act>(
            {
              op: "resolve",
              promptId: p.promptId,
              sessionId: p.sessionId,
              decision: "approve",
              scope: "session",
              feedback: "",
              answerMode: "valid_fast",
            },
            4,
          ),
          choice<Act>(
            {
              op: "resolve",
              promptId: p.promptId,
              sessionId: p.sessionId,
              decision: "reject",
              scope: "once",
              feedback: "   ",
              answerMode: "",
            },
            5,
          ),
          choice<Act>(
            {
              op: "resolve",
              promptId: p.promptId,
              sessionId: p.sessionId,
              decision: "reject",
              scope: "once",
              feedback: "use rg instead",
              answerMode: "",
            },
            4,
          ),
          choice<Act>({ op: "cancel_one", promptId: p.promptId, sessionId: p.sessionId }, 4),
        );

        if (p.kind !== "approval") {
          for (const mode of [
            "valid_label_deep",
            "missing_req",
            "inactive_answered",
            "bad_option",
            "multi_on_single",
            "nonstring_form_opt",
            "empty_slice_form",
          ]) {
            list.push(
              choice<Act>(
                {
                  op: "resolve",
                  promptId: p.promptId,
                  sessionId: p.sessionId,
                  decision: "approve",
                  scope: "once",
                  feedback: "",
                  answerMode: mode,
                },
                2,
              ),
            );
          }
        }
      }
    }

    return list;
  },
  act(w, a) {
    w.state.stepCount += 1;
    if (a.op === "register") {
      const n = Number(a.promptId.slice(1));
      if (!Number.isNaN(n) && n + 1 > w.state.nextFreshId) {
        w.state.nextFreshId = n + 1;
      }
    }
    w.state.lastPending = (w.snapshots.prompts?.pending ?? []).map((p) => ({ ...p }));
    w.hosts.prompts.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    const act = sent.action;
    assert(!r.panicked, "no-panic", `${act.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "action-ok", `${act.op} failed: ${r.error ?? ""}`);

    switch (act.op) {
      case "prepare_when": {
        if (act.whenCase === "valid_dag") {
          assert(!r.rejected, "valid-when-dag-accepted", `valid_dag rejected: ${r.error ?? ""}`);
        } else if (act.whenCase === "whitespace_id") {
          assert(
            r.rejected === true || r.evalMatches === true,
            "when-whitespace-id-consistent",
            "ValidateQuestions accepted whitespace ID but EvaluateWhen returned false for trimmed key",
          );
        } else {
          assert(
            r.rejected === true && r.isInvalid === true,
            "invalid-when-rejected",
            `invalid WhenCondition ${act.whenCase} must fail with ErrInvalidPrompt`,
          );
        }
        break;
      }

      case "register": {
        if (r.accepted) {
          assert(
            !r.existedTerminalBefore,
            "no-duplicate-terminal-prompt-id",
            `Register accepted retained terminal prompt_id ${act.promptId}`,
          );
        }
        break;
      }

      case "resolve": {
        if (r.wasQuestion && act.decision === "approve") {
          if (
            act.answerMode === "missing_req" ||
            act.answerMode === "inactive_answered" ||
            act.answerMode === "bad_option"
          ) {
            assert(!r.resolved, "invalid-question-answer-rejected", `${act.answerMode} should be rejected`);
          }
          if (act.answerMode === "multi_on_single") {
            assert(!r.resolved, "single-select-rejects-multiple-values", "single-select accepted multiple values");
          }
          if (act.answerMode === "nonstring_form_opt") {
            assert(!r.resolved, "closed-option-rejects-nonstring", "closed-option accepted non-string value");
          }
          if (act.answerMode === "empty_slice_form") {
            assert(!r.resolved, "required-form-rejects-empty-slice-element", "required field accepted empty slice");
          }
          if (act.answerMode === "valid_label_deep" && !r.resolved && r.errKind === "invalid_arg") {
            assert(false, "label-answer-activates-when-child", `option Label failed WhenCondition: ${r.error ?? ""}`);
          }
        }

        if (!r.resolved) return;

        if (r.wasQuestion) {
          w.state.sawQuestionResolved = true;
        }
        const tw = r.targetWaiter;
        assert(tw?.done === true, "waiter-unblocked-on-resolve", `Waiter for ${act.promptId} did not unblock`);

        if (r.decision === "reject" && (r.feedback ?? "").trim() === "") {
          assert(
            tw?.allow === false && tw?.cancel === true,
            "empty-reject-aborts-turn",
            `Empty reject must return Allow=false Cancel=true, got ${JSON.stringify(tw)}`,
          );
          if ((r.cascadedIds?.length ?? 0) > 0) {
            w.state.sawCascade = true;
            for (const cid of r.cascadedIds ?? []) {
              const cw = r.cascadedWaiters?.[cid];
              assert(
                cw?.done === true && cw?.allow === false && cw?.cancel === true,
                "cascaded-sibling-cancelled",
                `Cascaded sibling ${cid} got ${JSON.stringify(cw)}`,
              );
              const targetPre = w.state.lastPending.find((x) => x.promptId === act.promptId);
              const sibPre = w.state.lastPending.find((x) => x.promptId === cid);
              if (targetPre && sibPre) {
                assert(
                  sibPre.sessionId === targetPre.sessionId && sibPre.turnId === targetPre.turnId,
                  "cascade-scoped-to-same-turn",
                  `Cascaded ${cid} (${sibPre.sessionId}/${sibPre.turnId}) != target`,
                );
              }
            }
          }
        }

        if (act.decision === "reject" && act.feedback.trim() === "") {
          assert(
            r.feedback === "" && tw?.cancel === true,
            "empty-reject-not-bypassed",
            `Empty reject did not abort turn: feedback=${JSON.stringify(r.feedback)} cancel=${tw?.cancel}`,
          );
        }

        if (act.decision === "reject" && act.feedback.trim() !== "") {
          w.state.sawFeedbackReject = true;
          assert(
            tw?.allow === false && tw?.cancel === false && tw?.reason === act.feedback.trim(),
            "feedback-reject-returns-reason-no-abort",
            `Feedback reject must return Allow=false Cancel=false Reason=${act.feedback.trim()}`,
          );
          assert(
            (r.cascadedIds?.length ?? 0) === 0,
            "feedback-reject-never-cascades",
            `Feedback reject must NOT cascade siblings: ${JSON.stringify(r.cascadedIds)}`,
          );
        }

        if (r.decision === "approve") {
          assert(
            tw?.allow === true && tw?.cancel === false,
            "approve-allows-waiter",
            `Approve must deliver Allow=true Cancel=false, got ${JSON.stringify(tw)}`,
          );
          if ((r.autoApprovedIds?.length ?? 0) > 0) {
            if (r.scope === "session") w.state.sawSessionAutoApprove = true;
            if (r.scope === "project") w.state.sawProjectAutoApprove = true;
            for (const aid of r.autoApprovedIds ?? []) {
              const aw = r.autoApprovedWaiters?.[aid];
              assert(
                aw?.done === true && aw?.allow === true && aw?.allowForSession === true,
                "auto-approved-sibling-unblocked",
                `Auto-approved sibling ${aid} got ${JSON.stringify(aw)}`,
              );
              const sibPre = w.state.lastPending.find((x) => x.promptId === aid);
              if (sibPre) {
                assert(!sibPre.l3, "l3-never-auto-approved", `L3 prompt ${aid} was auto-approved`);
              }
            }
          }
        }
        break;
      }

      case "list_cold": {
        w.state.sawColdList = true;
        expect(r.coldLen, "cold-session-empty").toEqual(0);
        expect(r.coldIsNil, "cold-session-non-nil-slice").toEqual(false);
        expect(r.missingLen, "missing-session-empty").toEqual(0);
        expect(r.missingIsNil, "missing-session-non-nil-slice").toEqual(false);
        expect(r.adapterOpens, "cold-list-zero-adapter-opens").toEqual(0);
        break;
      }

      case "match_rule_reopen": {
        if (act.l3) {
          assert(!r.liveMatched && !r.reopenedMatched, "l3-never-matches-rule", "L3 prompt matched saved rule");
        }
        if (r.reopenedMatched) {
          w.state.sawReopenMatch = true;
          assert(r.liveMatched === true, "reopened-rule-also-matches-live", "Reopened rule missed on live registry");
        }
        break;
      }

      case "revoke_rule": {
        if (r.revoked) {
          w.state.sawRevoke = true;
          assert(r.stillMatches === false, "revoked-rule-stops-matching", `Revoked ${r.scope} rule still matched`);
        }
        break;
      }

      case "advance_clock": {
        if ((r.evictedCount ?? 0) > 0) w.state.sawEviction = true;
        expect(r.expiredStillFound ?? [], "expired-terminals-evicted").toEqual([]);
        expect(r.freshMissing ?? [], "fresh-terminals-retained").toEqual([]);
        break;
      }
    }
  },
  check(w) {
    const snap = w.snapshots.prompts;
    assert(snap.orderingOk, "pending-list-sorted", "ListPending returned out-of-order CreatedAt/PromptID");
    expect(snap.adapterOpens, "zero-unintended-cold-boot").toEqual(0);
    expect(snap.phantomRules, "no-phantom-project-rule-on-failed-resolve").toEqual([]);

    if (snap.pendingCount >= 2) w.collect("multi-pending");
    if (w.state.sawCascade) w.collect("defect-tunnel-cascade");
    if (w.state.sawFeedbackReject) w.collect("feedback-reject");
    if (w.state.sawSessionAutoApprove) w.collect("session-auto-approve");
    if (w.state.sawProjectAutoApprove) w.collect("project-auto-approve");
    if (w.state.sawReopenMatch) w.collect("sqlite-rule-reopen-match");
    if (w.state.sawRevoke) w.collect("rule-revoked");
    if (w.state.sawEviction) w.collect("10m-retention-evicted");
    if (w.state.sawColdList) w.collect("cold-session-short-circuit");
    if (w.state.sawQuestionResolved) w.collect("question-when-resolved");
  },
});

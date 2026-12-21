import { assert, choice, expect, g, generated, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "boot_session"; sessionId: string }
  | { op: "turn_start"; sessionId: string; turnId: string }
  | {
      op: "tool_event";
      sessionId: string;
      toolId: string;
      eventKind: "start" | "update_delta" | "update_raw" | "update_mixed" | "end";
      delta: string;
      isError: boolean;
    }
  | { op: "usage_notice"; sessionId: string }
  | { op: "turn_complete"; sessionId: string }
  | { op: "inbound_req"; sessionId: string; cancelCtx: boolean }
  | { op: "resolve_live"; sessionId: string; decision: "approve" | "reject"; feedback: string }
  | { op: "stop_session"; sessionId: string }
  | { op: "close_session"; sessionId: string }
  | {
      op: "rewind_file_contract";
      sessionId: string;
      mode: "files_false_overrides_restore_true" | "default_false" | "files_true";
    }
  | { op: "check_acp" };

interface Reply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  skipped?: string;
  booted?: boolean;
  usageSaved?: boolean;
  completed?: boolean;
  cancelled?: boolean;
  done?: boolean;
  decCancel?: boolean;
  resolved?: boolean;
  stopped?: boolean;
  remainingPending?: number;
  closed?: boolean;
  onClosedFired?: boolean;
  hungInbounds?: number;
  rewound?: boolean;
  mode?: string;
  phase?: string;
  filesRestored?: boolean;
  fileContent?: string;
  staleEpochPrompts?: number;
  registryErr?: string;
  missingSpecs?: string[];
  disabledTool?: string[];
}

interface Snap {
  decodeErrs: string[];
  outputRegressions: string[];
  promptOrderErrs: string[];
  usageWireCount: number;
  noticeWireCount: number;
  closedCallbacks: string[];
  closedWithPending: string[];
}

interface State {
  booted: Record<string, boolean>;
  closed: Record<string, boolean>;
  turnActive: Record<string, boolean>;
  lastStep: number;
  roundClosed: Record<string, boolean>;
  roundInbound: Record<string, boolean>;
  rewindCalls: number;
  sawToolMixed: boolean;
  sawUsageNotice: boolean;
  sawInboundCancel: boolean;
  sawCloseCleanup: boolean;
  sawRewindConvOnly: boolean;
  sawRewindRestore: boolean;
  sawACPCheck: boolean;
}

const liveHost = createGoHost<Act, Reply, Snap>("live_stream_rewind_acp");

const SESSIONS = ["s1", "s2"] as const;
const TURNS = ["turn-1", "turn-2"] as const;
const TOOLS = ["tool-1", "tool-2"] as const;

export default test<Act, State, { live: typeof liveHost }>({
  id: "live-stream-rewind-acp",
  description:
    "Concurrent model test of DeltaCoalescer mixed Delta+RawOutput wire decoding, cross-turn tool reset, " +
    "EventUsage/EventNotice, OnInboundRequest/StopSession/CloseSession cleanup, RewindRequest.Files, and ACP registry",
  bug: "planted_rewind_mutates_file",
  maxSteps: 16,
  concurrency: 3,
  hosts: { live: liveHost },
  state: () => ({
    booted: {},
    closed: {},
    turnActive: {},
    lastStep: -1,
    roundClosed: {},
    roundInbound: {},
    rewindCalls: 0,
    sawToolMixed: false,
    sawUsageNotice: false,
    sawInboundCancel: false,
    sawCloseCleanup: false,
    sawRewindConvOnly: false,
    sawRewindRestore: false,
    sawACPCheck: false,
  }),
  choices(w): Choice<Act>[] {
    const list: Choice<Act>[] = [choice<Act>({ op: "check_acp" }, 2)];

    if (w.state.rewindCalls < 1) {
      list.push(
        generated(
          "rewind_file_contract",
          g.object({
            op: g.constant("rewind_file_contract" as const),
            sessionId: g.oneOf(...SESSIONS.map((x) => g.constant(x))),
            mode: g.oneOf(
              g.constant("files_false_overrides_restore_true" as const),
              g.constant("default_false" as const),
              g.constant("files_true" as const),
            ),
          }),
          1,
        ),
      );
    }

    for (const sid of SESSIONS) {
      if (w.state.closed[sid]) continue;
      if (!w.state.booted[sid]) {
        list.push(choice<Act>({ op: "boot_session", sessionId: sid }, 10));
      } else {
        list.push(
          choice<Act>({ op: "turn_start", sessionId: sid, turnId: TURNS[0] }, 3),
          choice<Act>({ op: "turn_start", sessionId: sid, turnId: TURNS[1] }, 3),
          generated(
            "tool_event_" + sid,
            g.object({
              op: g.constant("tool_event" as const),
              sessionId: g.constant(sid),
              toolId: g.oneOf(...TOOLS.map((x) => g.constant(x))),
              eventKind: g.oneOf(
                g.constant("start" as const),
                g.constant("update_delta" as const),
                g.constant("update_raw" as const),
                g.constant("update_mixed" as const),
                g.constant("end" as const),
              ),
              delta: g.oneOf(g.constant("a1"), g.constant("b2"), g.constant("")),
              isError: g.oneOf(g.constant(false), g.constant(false), g.constant(true)),
            }),
            8,
          ),
          choice<Act>({ op: "usage_notice", sessionId: sid }, 3),
          ...(w.state.turnActive[sid] ? [choice<Act>({ op: "turn_complete", sessionId: sid }, 3)] : []),
          choice<Act>({ op: "inbound_req", sessionId: sid, cancelCtx: false }, 4),
          choice<Act>({ op: "inbound_req", sessionId: sid, cancelCtx: true }, 3),
          choice<Act>({ op: "resolve_live", sessionId: sid, decision: "approve", feedback: "" }, 3),
          choice<Act>({ op: "resolve_live", sessionId: sid, decision: "reject", feedback: "" }, 2),
          choice<Act>({ op: "stop_session", sessionId: sid }, 2),
          choice<Act>({ op: "close_session", sessionId: sid }, 2),
        );
      }
    }
    return list;
  },
  act(w, a) {
    if (w.state.lastStep !== w.step) {
      w.state.lastStep = w.step;
      w.state.roundClosed = {};
      w.state.roundInbound = {};
    }
    if (a.op === "close_session") {
      w.state.roundClosed[a.sessionId] = true;
    }
    if (a.op === "inbound_req") {
      w.state.roundInbound[a.sessionId] = true;
    }
    if (a.op === "rewind_file_contract") {
      w.state.rewindCalls += 1;
    }
    w.hosts.live.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    const act = sent.action;
    assert(!r.panicked, "no-panic", `${act.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "action-ok", `${act.op} failed: ${r.error ?? ""}`);

    switch (act.op) {
      case "boot_session":
        if (r.booted) {
          w.state.booted[act.sessionId] = true;
          w.state.turnActive[act.sessionId] = true;
        }
        break;
      case "turn_start":
        if (!r.skipped) {
          w.state.turnActive[act.sessionId] = true;
        }
        break;
      case "turn_complete":
        if (r.completed) {
          w.state.turnActive[act.sessionId] = false;
        }
        break;
      case "tool_event":
        if (!r.skipped && act.eventKind === "update_mixed") {
          w.state.sawToolMixed = true;
        }
        break;
      case "usage_notice":
        if (!r.skipped && !w.state.closed[act.sessionId] && !w.state.roundClosed[act.sessionId]) {
          w.state.sawUsageNotice = true;
          assert(r.usageSaved === true, "usage-persisted-in-state", "EventUsage not persisted in chat_state");
        }
        break;
      case "inbound_req":
        if (act.cancelCtx && !r.skipped) {
          w.state.sawInboundCancel = true;
          assert(
            r.done === true && r.decCancel === true,
            "inbound-ctx-cancel-unblocks",
            "Cancelled OnInboundRequest hung or did not cancel",
          );
        }
        break;
      case "stop_session":
        if (r.stopped && !w.state.roundInbound[act.sessionId]) {
          expect(r.remainingPending ?? 0, "stop-session-cancels-all-pending").toEqual(0);
        }
        break;
      case "close_session":
        if (r.closed) {
          w.state.closed[act.sessionId] = true;
          w.state.sawCloseCleanup = true;
          assert(r.onClosedFired === true, "on-session-closed-callback-fired", `OnSessionClosed missed for ${act.sessionId}`);
          expect(r.hungInbounds ?? 0, "close-session-unblocks-inbounds").toEqual(0);
          expect(r.remainingPending ?? 0, "close-session-zero-pending").toEqual(0);
        }
        break;
      case "rewind_file_contract":
        if (!r.rewound) break;
        if (r.mode === "files_false_overrides_restore_true" || r.mode === "default_false") {
          w.state.sawRewindConvOnly = true;
          expect(r.filesRestored, "conv-only-rewind-files-restored-false").toEqual(false);
          expect(r.fileContent, "conv-only-rewind-never-mutates-disk").toEqual("v2-dirty\n");
        } else if (r.mode === "files_true") {
          w.state.sawRewindRestore = true;
          expect(r.filesRestored, "files-true-rewind-restored").toEqual(true);
          expect(r.fileContent, "files-true-rewind-restores-baseline").toEqual("v1\n");
        }
        expect(r.staleEpochPrompts ?? 0, "rewind-cancels-stale-epoch-prompts").toEqual(0);
        break;
      case "check_acp":
        w.state.sawACPCheck = true;
        expect(r.registryErr ?? "", "acp-registry-valid").toEqual("");
        expect(r.missingSpecs ?? [], "acp-specs-present").toEqual([]);
        expect(r.disabledTool ?? [], "acp-question-tool-enabled").toEqual([]);
        break;
    }
  },
  check(w) {
    const snap = w.snapshots.live;
    expect(snap.decodeErrs, "wire-textappend-decode-clean").toEqual([]);
    expect(snap.outputRegressions, "tool-output-monotonic-no-stale-leak").toEqual([]);
    expect(snap.promptOrderErrs, "live-prompt-pending-before-settled").toEqual([]);
    expect(snap.closedWithPending, "closed-session-never-retains-pending-prompts").toEqual([]);

    if (w.state.sawToolMixed) w.collect("tool-mixed-delta-raw");
    if (w.state.sawUsageNotice && snap.usageWireCount > 0 && snap.noticeWireCount > 0) w.collect("usage-and-notice-wired");
    if (w.state.sawInboundCancel) w.collect("inbound-ctx-cancelled");
    if (w.state.sawCloseCleanup) w.collect("session-closed-cleanup");
    if (w.state.sawRewindConvOnly) w.collect("rewind-conversation-only");
    if (w.state.sawRewindRestore) w.collect("rewind-files-restored");
    if (w.state.sawACPCheck) w.collect("acp-question-tool-checked");
  },
});

import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type WarpAct =
  | { op: "submit_cmd"; text?: string; sizeBytes?: number }
  | { op: "submit_burst_history"; burst: number; sizeBytes: number }
  | { op: "ed_set_draft"; text: string }
  | { op: "ed_key"; key: "up" | "down" | "enter" | "ctrl_u" | "ctrl_c" | "ctrl_l" | "text"; text?: string }
  | { op: "set_input_mode"; mode: "warp" | "shell" }
  | { op: "open_tab" }
  | { op: "close_tab"; tabId?: string }
  | { op: "select_tab"; tabId: string }
  | { op: "osc_storm"; burst: number }
  | { op: "remount_view" }
  | { op: "q_pause"; paused: boolean }
  | { op: "q_send_bulk"; sizeBytes?: number }
  | { op: "q_send_small" }
  | { op: "q_paste_context"; sizeBytes?: number; cancelMs?: number }
  | { op: "q_cancel_input" }
  | { op: "q_send_priority" }
  | { op: "q_drain" }
  | { op: "ws_submit_during_paste" };

interface WarpReply {
  ok: boolean;
  error?: string;
  handled?: boolean;
}

interface WarpSnap {
  tabIds: string[];
  inputMode: string;
  editorText: string;
  editorCanUndo: boolean;
  historyLen: number;
  historyBytes: number;
  historyMaxEntryBytes: number;
  historyHasConsecDup: boolean;
  reactiveWarnings: number;
  qQueueBytes: number;
  qQueueItems: number;
  qPrioBytes: number;
  qHasPending: boolean;
  qOpenPasteCount: number;
  qClosePasteCount: number;
  qPasteNestingErr: boolean;
  qBulkInterleaved: boolean;
}

interface WarpState {
  lastStep: number;
  roundOps: string[];
  qPaused: boolean;
  lastKeyOp: string;
  lastKeyHandled: boolean;
  editorBefore: string;
  inHistoryNav: boolean;
  clearedWithCtrlU: boolean;
}

const wsWarpHost = createGoHost<WarpAct, WarpReply, WarpSnap>("workspace_warp_osc");
const MAX_HISTORY_ENTRIES = 500;
const MAX_HISTORY_BYTES = 4 * 1024 * 1024;
const MAX_HISTORY_ENTRY_BYTES = 64 * 1024;

export const workspaceWarpOscTest = test<WarpAct, WarpState, { ws: typeof wsWarpHost }>({
  id: "workspace-warp-osc-inputqueue",
  description:
    "Verify Workspace Warp history/undo/Ctrl+U, multi-tab OSC storms, and terminal inputQueue concurrency",
  maxSteps: 12,
  concurrency: 2,
  bug: "corrupt-paste-trailer",
  hosts: { ws: wsWarpHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
    qPaused: false,
    lastKeyOp: "",
    lastKeyHandled: false,
    editorBefore: "",
    inHistoryNav: false,
    clearedWithCtrlU: false,
  }),
  choices(w): Choice<WarpAct>[] {
    const s = w.snapshots.ws;
    const out: Choice<WarpAct>[] = [
      choice<WarpAct>({ op: "submit_cmd", text: "echo cmd-" + w.step }, 4),
      choice<WarpAct>({ op: "submit_cmd", sizeBytes: 70000 }, 1),
      choice<WarpAct>({ op: "submit_burst_history", burst: 30, sizeBytes: 48 * 1024 }, 1),
      choice<WarpAct>({ op: "ed_set_draft", text: "my-draft-" + w.step }, 2),
      choice<WarpAct>({ op: "ed_key", key: "up" }, 4),
      choice<WarpAct>({ op: "ed_key", key: "down" }, 4),
      choice<WarpAct>({ op: "ed_key", key: "ctrl_u" }, 4),
      choice<WarpAct>({ op: "ed_key", key: "enter" }, 1),
      choice<WarpAct>({ op: "set_input_mode", mode: s.inputMode === "warp" ? "shell" : "warp" }, 1),
      choice<WarpAct>({ op: "open_tab" }, 1),
      choice<WarpAct>({ op: "osc_storm", burst: 15 }, 2),
      choice<WarpAct>({ op: "remount_view" }, 1),
      choice<WarpAct>({ op: "q_send_bulk", sizeBytes: 14000 }, 2),
      choice<WarpAct>({ op: "q_send_small" }, 2),
      choice<WarpAct>({ op: "q_paste_context", sizeBytes: 14000, cancelMs: w.state.qPaused ? 4 : 0 }, 2),
      choice<WarpAct>({ op: "q_paste_context", sizeBytes: 14000, cancelMs: 2 }, 2),
      choice<WarpAct>({ op: "q_cancel_input" }, 2),
      choice<WarpAct>({ op: "q_send_priority" }, 2),
      choice<WarpAct>({ op: "q_drain" }, 3),
      choice<WarpAct>({ op: "ws_submit_during_paste" }, 1),
    ];
    out.push(choice<WarpAct>({ op: "q_pause", paused: !w.state.qPaused }, w.state.qPaused ? 3 : 2));
    if (s.historyLen > 0) {
      out.push(choice<WarpAct>({ op: "ed_key", key: "up" }, 4));
    }
    if (w.state.inHistoryNav) {
      out.push(choice<WarpAct>({ op: "ed_key", key: "ctrl_u" }, 6));
    }
    if (w.state.clearedWithCtrlU) {
      out.push(choice<WarpAct>({ op: "ed_key", key: "down" }, 8));
    }
    if (s.tabIds.length > 1) {
      out.push(
        choice<WarpAct>({ op: "select_tab", tabId: s.tabIds[0] }, 1),
        choice<WarpAct>({ op: "close_tab", tabId: s.tabIds[s.tabIds.length - 1] }, 1),
      );
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      w.state.lastKeyOp = "";
      w.state.lastKeyHandled = false;
      w.state.editorBefore = w.snapshots.ws.editorText;
    }
    w.state.roundOps.push(a.op);
    if (a.op === "q_pause") {
      w.state.qPaused = a.paused;
    } else if (a.op === "q_drain") {
      w.state.qPaused = false;
    }
    if (a.op === "ed_key") {
      w.state.lastKeyOp = a.key;
    }
    w.hosts.ws.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as WarpReply;
    if (sent.action.op === "ws_submit_during_paste") {
      assert(r.ok, "warp-submit-not-dropped-during-paste", `ws_submit_during_paste failed: ${r.error}`);
    }
    const edOpsInRound = w.state.roundOps.filter(
      (o) => o === "ed_key" || o === "ed_set_draft" || o === "submit_cmd",
    ).length;
    if (edOpsInRound === 1) {
      if (sent.action.op === "ed_key") {
        w.state.lastKeyHandled = Boolean(r.handled);
      }
      if (sent.action.op === "ed_key" && sent.action.key === "up" && r.handled) {
        w.state.inHistoryNav = true;
        w.state.clearedWithCtrlU = false;
      } else if (sent.action.op === "ed_key" && sent.action.key === "ctrl_u" && w.state.inHistoryNav) {
        w.state.clearedWithCtrlU = true;
      } else if (sent.action.op === "ed_key" && sent.action.key === "down" && w.state.clearedWithCtrlU) {
        assert(!r.handled, "ctrl-u-resets-history-cursor", "Down after Ctrl+U revived history cursor");
        w.state.inHistoryNav = false;
        w.state.clearedWithCtrlU = false;
      } else if (
        sent.action.op === "submit_cmd" ||
        (sent.action.op === "ed_key" && (sent.action.key === "enter" || sent.action.key === "ctrl_c"))
      ) {
        w.state.inHistoryNav = false;
        w.state.clearedWithCtrlU = false;
      }
    }
  },
  check(w) {
    const s = w.snapshots.ws;
    assert(s.historyLen <= MAX_HISTORY_ENTRIES, "history-count-bounded", `historyLen=${s.historyLen}`);
    assert(s.historyBytes <= MAX_HISTORY_BYTES, "history-bytes-bounded", `historyBytes=${s.historyBytes}`);
    assert(
      s.historyMaxEntryBytes <= MAX_HISTORY_ENTRY_BYTES,
      "history-entry-size-bounded",
      `historyMaxEntryBytes=${s.historyMaxEntryBytes}`,
    );
    assert(!s.historyHasConsecDup, "history-no-consecutive-dup", "history contains consecutive duplicate");
    if (
      w.state.roundOps.length === 1 &&
      w.state.lastKeyHandled &&
      (w.state.lastKeyOp === "enter" ||
        w.state.lastKeyOp === "ctrl_u" ||
        ((w.state.lastKeyOp === "up" || w.state.lastKeyOp === "down") && s.editorText !== w.state.editorBefore))
    ) {
      assert(!s.editorCanUndo, "reset-clears-undo-stack", `editorCanUndo=true after ${w.state.lastKeyOp}`);
    }
    assert(s.reactiveWarnings === 0, "ui-reactive-clean", `reactive warnings=${s.reactiveWarnings}`);
    assert(!s.qBulkInterleaved, "input-queue-bulk-no-interleave", "bulk input interleaved with concurrent normal input");
    assert(
      !s.qPasteNestingErr,
      "bracketed-paste-no-nesting-err",
      `bracketed paste nesting error (opens=${s.qOpenPasteCount}, closes=${s.qClosePasteCount})`,
    );
    if (w.state.roundOps.length === 1 && w.state.roundOps[0] === "q_drain") {
      assert(
        s.qOpenPasteCount === s.qClosePasteCount,
        "bracketed-paste-balanced-after-drain",
        `unbalanced bracketed paste: opens=${s.qOpenPasteCount} closes=${s.qClosePasteCount}`,
      );
      assert(
        s.qQueueBytes === 0 && s.qQueueItems === 0 && s.qPrioBytes === 0 && !s.qHasPending,
        "input-queue-clean-after-drain",
        `queue not empty after drain: bytes=${s.qQueueBytes} items=${s.qQueueItems}`,
      );
    }
  },
});

type SessAct =
  | { op: "discover_add_session"; provider: "codex" | "pi"; id: string }
  | { op: "discover_bind"; provider: "codex" | "pi"; id: string }
  | { op: "discover_check_unbound"; provider: "codex" | "pi" }
  | { op: "transcript_append_valid"; text: string }
  | { op: "transcript_append_partial_start" }
  | { op: "transcript_append_partial_finish" }
  | { op: "transcript_append_corrupt" }
  | { op: "transcript_append_oversized" }
  | { op: "transcript_truncate_rewrite" }
  | { op: "transcript_reader_read" }
  | { op: "transcript_reader_final" }
  | { op: "chat_read_appends" }
  | { op: "chat_tail_verify" };

interface SessReply {
  ok: boolean;
  error?: string;
  unboundOutcome?: string;
  unboundId?: string;
  tailValid?: boolean;
  tailDetail?: string;
  appendValid?: boolean;
  appendDetail?: string;
}

interface SessSnap {
  transcriptHasPartial: boolean;
  readerOffset: number;
  readerPassedPartial: boolean;
  chatBoundaryMatchesDisk: boolean;
  unboundCounts: Record<string, number>;
}

interface SessState {
  lastStep: number;
  roundOps: string[];
}

const sessHost = createGoHost<SessAct, SessReply, SessSnap>("workspace_sessions");

export const workspaceSessionsTest = test<SessAct, SessState, { sess: typeof sessHost }>({
  id: "workspace-sessions-discovery-stream",
  description:
    "Verify DiscoverSingleUnbound ambiguity and TranscriptReader/chat_stream consistency",
  maxSteps: 12,
  concurrency: 2,
  bug: "skip-tail-reverse",
  hosts: { sess: sessHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
  }),
  choices(w): Choice<SessAct>[] {
    const s = w.snapshots.sess;
    const out: Choice<SessAct>[] = [
      choice<SessAct>({ op: "discover_add_session", provider: "pi", id: "pi-sess-" + (w.step % 3) }, 2),
      choice<SessAct>({ op: "discover_add_session", provider: "codex", id: "cx-sess-" + (w.step % 3) }, 2),
      choice<SessAct>({ op: "discover_bind", provider: "pi", id: "pi-sess-0" }, 1),
      choice<SessAct>({ op: "discover_check_unbound", provider: "pi" }, 2),
      choice<SessAct>({ op: "discover_check_unbound", provider: "codex" }, 2),
      choice<SessAct>({ op: "transcript_append_valid", text: "msg-" + w.step }, 3),
      choice<SessAct>({ op: "transcript_append_corrupt" }, 1),
      choice<SessAct>({ op: "transcript_append_oversized" }, 1),
      choice<SessAct>({ op: "transcript_truncate_rewrite" }, 1),
      choice<SessAct>({ op: "transcript_reader_read" }, 2),
      choice<SessAct>({ op: "transcript_reader_final" }, 1),
      choice<SessAct>({ op: "chat_read_appends" }, 2),
      choice<SessAct>({ op: "chat_tail_verify" }, 3),
    ];
    if (!s.transcriptHasPartial) {
      out.push(choice<SessAct>({ op: "transcript_append_partial_start" }, 2));
    } else {
      out.push(choice<SessAct>({ op: "transcript_append_partial_finish" }, 3));
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
    }
    w.state.roundOps.push(a.op);
    w.hosts.sess.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as SessReply;
    const isSingle = w.state.roundOps.length === 1;

    if (sent.action.op === "discover_check_unbound" && isSingle) {
      const prov = sent.action.provider;
      const expected = w.snapshots.sess.unboundCounts[prov] ?? 0;
      if (expected === 0) {
        assert(r.unboundOutcome === "missing", "discover-zero-is-missing", `got ${r.unboundOutcome}`);
      } else if (expected === 1) {
        assert(r.unboundOutcome === "single", "discover-one-is-single", `got ${r.unboundOutcome}`);
      } else {
        assert(
          r.unboundOutcome === "ambiguous",
          "discover-multi-is-ambiguous-never-latest",
          `expected ambiguous for ${prov} (${expected} unbound), got ${r.unboundOutcome}`,
        );
      }
    }
    if (sent.action.op === "chat_tail_verify" && isSingle) {
      assert(
        r.ok && Boolean(r.tailValid),
        "chat-tail-pagination-exact",
        `ReadTranscriptTail mismatch: ${r.tailDetail ?? r.error}`,
      );
    }
    if (sent.action.op === "chat_read_appends" && isSingle) {
      assert(
        r.ok && Boolean(r.appendValid),
        "chat-incremental-appends-exact",
        `IncrementalChatReader mismatch: ${r.appendDetail ?? r.error}`,
      );
    }
  },
  check(w) {
    const s = w.snapshots.sess;
    assert(
      !s.readerPassedPartial,
      "transcript-reader-never-consumes-partial-line",
      `TranscriptReader offset=${s.readerOffset} passed partial line boundary`,
    );
    assert(
      s.chatBoundaryMatchesDisk,
      "chat-stream-boundary-matches-disk",
      "IncrementalChatReader.Boundary() diverged from disk BoundaryFingerprint",
    );
  },
});

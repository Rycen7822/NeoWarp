import { assert, choice, knownBug, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "./go_bridge";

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
    if (sent.action.op === "ws_submit_during_paste" && !r.ok) {
      knownBug("AUDIT-WARP-1-warp-submit-dropped-during-paste", { issue: "tear-audit-2026-12-18" });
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
      } else if (
        sent.action.op === "ed_key" &&
        sent.action.key === "down" &&
        w.state.clearedWithCtrlU &&
        r.handled
      ) {
        knownBug("AUDIT-WARP-2-ctrl-u-does-not-reset-history-cursor", { issue: "tear-audit-2026-12-18" });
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
    if (s.qBulkInterleaved) {
      knownBug("AUDIT-IQ-1-input-queue-bulk-interleave", { issue: "tear-audit-2026-12-18" });
    }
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

type TIAct =
  | { op: "write_file"; name: string; content: string }
  | { op: "seed_five_files" }
  | { op: "write_binary"; name: string }
  | { op: "write_oversized"; name: string }
  | { op: "delete_file"; name: string }
  | { op: "write_gitignore"; dir: string; rules: string }
  | { op: "load_or_build" }
  | { op: "rebuild" }
  | { op: "search"; query: string; caseSensitive: boolean; verifyFresh: boolean; maxMatches?: number }
  | { op: "corrupt_cache" }
  | { op: "delete_cache" }
  | { op: "reopen_and_load" }
  | { op: "dual_index_rebuild" }
  | { op: "check_ignore_dir_child" };

interface TIReply {
  ok: boolean;
  error?: string;
  loadedFromCache?: boolean;
  rebuilt?: boolean;
  recoveredCorrupt?: boolean;
  indexedFiles?: number;
  matchCount?: number;
  truthCount?: number;
  matchesEqualTruth?: boolean;
  mismatchDetail?: string;
  exceedsLimit?: boolean;
  ignoreDirMatchedDir?: boolean;
  ignoreDirMatchedChild?: boolean;
}

interface TISnap {
  diskTextFiles: number;
  diskTextBytes: number;
  maxIndexedFiles: number;
  maxTotalBytes: number;
  staleTempFiles: number;
  files: string[];
}

interface TIState {
  lastStep: number;
  roundOps: string[];
  mutatedSinceLoad: boolean;
  loadedOnce: boolean;
  cacheCorrupted: boolean;
}

const tiHost = createGoHost<TIAct, TIReply, TISnap>("workspace_textindex");
const TI_FILES = ["a.txt", "b.txt", "c.txt", "sub/d.txt", "sub/e.txt", "ignored/f.txt", "keep.ign", "drop.ign"];
const TI_CONTENTS = [
  "alpha_token line1\nBeta_Token line2\n",
  "gamma_token only here\nalpha_token twice alpha_token\n",
  "Beta_Token uppercase\nSHORT\n",
  "delta_token 中文内容 alpha_token\n",
];

export const workspaceTextIndexTest = test<TIAct, TIState, { ti: typeof tiHost }>({
  id: "workspace-textindex-consistency",
  description:
    "Verify textindex freshness, corrupt cache recovery, .gitignore rules, and dual-index rebuilds",
  maxSteps: 12,
  concurrency: 2,
  bug: "skip-corrupt-recovery",
  hosts: { ti: tiHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
    mutatedSinceLoad: true,
    loadedOnce: false,
    cacheCorrupted: false,
  }),
  choices(w): Choice<TIAct>[] {
    const out: Choice<TIAct>[] = [
      choice<TIAct>(
        { op: "write_file", name: TI_FILES[w.step % TI_FILES.length], content: TI_CONTENTS[w.step % TI_CONTENTS.length] },
        3,
      ),
      choice<TIAct>(
        {
          op: "write_file",
          name: TI_FILES[(w.step + 2) % TI_FILES.length],
          content: TI_CONTENTS[(w.step + 1) % TI_CONTENTS.length],
        },
        2,
      ),
      choice<TIAct>({ op: "seed_five_files" }, 2),
      choice<TIAct>({ op: "write_binary", name: "bin.dat" }, 1),
      choice<TIAct>({ op: "write_oversized", name: "huge.txt" }, 1),
      choice<TIAct>({ op: "write_gitignore", dir: "", rules: "ignored/\n*.ign\n!keep.ign\n" }, 2),
      choice<TIAct>({ op: "write_gitignore", dir: "sub", rules: "e.txt\n" }, 1),
      choice<TIAct>({ op: "load_or_build" }, 4),
      choice<TIAct>({ op: "rebuild" }, 2),
      choice<TIAct>({ op: "search", query: "alpha_token", caseSensitive: false, verifyFresh: true }, 3),
      choice<TIAct>({ op: "search", query: "Beta_Token", caseSensitive: true, verifyFresh: true }, 2),
      choice<TIAct>({ op: "search", query: "al", caseSensitive: false, verifyFresh: true, maxMatches: 2 }, 2),
      choice<TIAct>({ op: "corrupt_cache" }, 2),
      choice<TIAct>({ op: "delete_cache" }, 1),
      choice<TIAct>({ op: "reopen_and_load" }, 2),
      choice<TIAct>({ op: "dual_index_rebuild" }, 2),
      choice<TIAct>({ op: "check_ignore_dir_child" }, 1),
    ];
    for (const f of w.snapshots.ti.files.slice(0, 3)) {
      out.push(choice<TIAct>({ op: "delete_file", name: f }, 1));
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
    }
    w.state.roundOps.push(a.op);
    if (
      a.op === "write_file" ||
      a.op === "seed_five_files" ||
      a.op === "write_binary" ||
      a.op === "write_oversized" ||
      a.op === "delete_file" ||
      a.op === "write_gitignore" ||
      a.op === "corrupt_cache" ||
      a.op === "delete_cache"
    ) {
      w.state.mutatedSinceLoad = true;
    }
    if (a.op === "delete_cache" || a.op === "dual_index_rebuild") {
      w.state.cacheCorrupted = false;
    }
    w.hosts.ti.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as TIReply;
    const isSingle = w.state.roundOps.length === 1;
    const isRenameDenied = !r.ok && (r.error ?? "").includes("Access is denied");

    if (sent.action.op === "corrupt_cache") {
      if (isSingle && r.ok) {
        w.state.cacheCorrupted = true;
      } else {
        w.state.cacheCorrupted = false;
      }
    }
    if (sent.action.op === "delete_cache") {
      w.state.cacheCorrupted = false;
    }
    if (sent.action.op === "dual_index_rebuild") {
      if (isRenameDenied) {
        knownBug("AUDIT-TI-2-windows-concurrent-rename-denied", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.ok, "dual-index-rebuild-succeeds", `concurrent dual index rebuild failed: ${r.error}`);
      w.state.cacheCorrupted = false;
    }
    if (sent.action.op === "check_ignore_dir_child") {
      assert(r.ok, "check-ignore-ok", `check_ignore_dir_child error: ${r.error}`);
      if (Boolean(r.ignoreDirMatchedDir) && !r.ignoreDirMatchedChild) {
        knownBug("AUDIT-TI-1-ignore-dir-rule-misses-child", { issue: "tear-audit-2026-12-18" });
      }
      assert(
        Boolean(r.ignoreDirMatchedDir) && Boolean(r.ignoreDirMatchedChild),
        "ignore-dir-rule-matches-child-file",
        `rule 'ignored/' matched dir=${r.ignoreDirMatchedDir} child=${r.ignoreDirMatchedChild}`,
      );
    }
    if (sent.action.op === "reopen_and_load") {
      if (isRenameDenied) {
        knownBug("AUDIT-TI-2-windows-concurrent-rename-denied", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.ok, "reopen-load-succeeds", `reopen_and_load failed: ${r.error}`);
      if (isSingle && w.state.cacheCorrupted) {
        assert(
          Boolean(r.recoveredCorrupt),
          "corrupt-cache-recovers",
          `expected recoveredCorrupt=true after corrupt_cache, got ${JSON.stringify(r)}`,
        );
      }
      if (r.rebuilt || r.recoveredCorrupt) w.state.cacheCorrupted = false;
      if (isSingle) {
        w.state.mutatedSinceLoad = false;
        w.state.loadedOnce = true;
      }
    }
    if (sent.action.op === "load_or_build") {
      if (isRenameDenied) {
        knownBug("AUDIT-TI-2-windows-concurrent-rename-denied", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.ok, "load-or-build-succeeds", `load_or_build failed: ${r.error}`);
      if (r.rebuilt || r.recoveredCorrupt) w.state.cacheCorrupted = false;
      if (isSingle) {
        if (w.state.loadedOnce && !w.state.mutatedSinceLoad) {
          const overLimit =
            w.snapshots.ti.diskTextFiles > w.snapshots.ti.maxIndexedFiles ||
            w.snapshots.ti.diskTextBytes > w.snapshots.ti.maxTotalBytes;
          if (r.rebuilt && overLimit) {
            knownBug("AUDIT-TI-3-over-limit-always-rebuilds", { issue: "tear-audit-2026-12-18" });
          }
          assert(
            Boolean(r.loadedFromCache) && !r.rebuilt,
            "unchanged-workspace-uses-cache",
            `load_or_build rebuilt unchanged workspace: loaded=${r.loadedFromCache} rebuilt=${r.rebuilt}`,
          );
        }
        w.state.loadedOnce = true;
        w.state.mutatedSinceLoad = false;
      }
    }
    if (sent.action.op === "rebuild") {
      if (isRenameDenied) {
        knownBug("AUDIT-TI-2-windows-concurrent-rename-denied", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.ok, "rebuild-succeeds", `rebuild failed: ${r.error}`);
      w.state.cacheCorrupted = false;
      if (isSingle) {
        w.state.loadedOnce = true;
        w.state.mutatedSinceLoad = false;
      }
    }
    if (sent.action.op === "search") {
      if (isRenameDenied) {
        knownBug("AUDIT-TI-2-windows-concurrent-rename-denied", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.ok, "search-succeeds", `search failed: ${r.error}`);
      assert(!r.exceedsLimit, "search-respects-max-matches", "search exceeded maxMatches/maxPerFile");
      w.state.cacheCorrupted = false;
      if (isSingle && sent.action.verifyFresh) {
        w.state.loadedOnce = true;
        w.state.mutatedSinceLoad = false;
        assert(
          Boolean(r.matchesEqualTruth),
          "search-matches-disk-truth",
          `search(${sent.action.query}) mismatch: ${r.mismatchDetail} (got=${r.matchCount}, truth=${r.truthCount})`,
        );
      }
    }
  },
  check(w) {
    assert(
      w.snapshots.ti.staleTempFiles === 0,
      "no-stale-temp-cache-files",
      `found ${w.snapshots.ti.staleTempFiles} stale .tmp cache files`,
    );
  },
});

type SessAct =
  | { op: "toggle_proj_pin"; projectId: string }
  | { op: "toggle_sess_pin"; projectId: string; sessionId: string }
  | { op: "set_show_history"; show: boolean }
  | { op: "import_020"; variant: number; force: boolean }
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
  skipped?: boolean;
  sourceShaUnchanged?: boolean;
  unboundOutcome?: string;
  unboundId?: string;
  tailValid?: boolean;
  tailDetail?: string;
  appendValid?: boolean;
  appendDetail?: string;
}

interface SessSnap {
  storeLoadOk: boolean;
  storeLoadErr?: string;
  p1Pinned: boolean;
  p2Pinned: boolean;
  s1Pinned: boolean;
  showHistory: boolean;
  sourceShaUnchanged: boolean;
  transcriptHasPartial: boolean;
  readerOffset: number;
  readerPassedPartial: boolean;
  chatBoundaryMatchesDisk: boolean;
  unboundCounts: Record<string, number>;
}

interface SessState {
  lastStep: number;
  roundOps: string[];
  p1Toggles: number;
  p2Toggles: number;
  s1Toggles: number;
  importedOnce: boolean;
}

const sessHost = createGoHost<SessAct, SessReply, SessSnap>("workspace_sessions");

export const workspaceSessionsTest = test<SessAct, SessState, { sess: typeof sessHost }>({
  id: "workspace-sessions-store-discovery-stream",
  description:
    "Verify sessions Store concurrency, Import020 idempotency, DiscoverSingleUnbound ambiguity, " +
    "and TranscriptReader/chat_stream consistency",
  maxSteps: 12,
  concurrency: 2,
  bug: "skip-tail-reverse",
  hosts: { sess: sessHost },
  state: () => ({
    lastStep: -1,
    roundOps: [],
    p1Toggles: 0,
    p2Toggles: 0,
    s1Toggles: 0,
    importedOnce: false,
  }),
  choices(w): Choice<SessAct>[] {
    const s = w.snapshots.sess;
    const out: Choice<SessAct>[] = [
      choice<SessAct>({ op: "toggle_proj_pin", projectId: "p1" }, 3),
      choice<SessAct>({ op: "toggle_proj_pin", projectId: "p2" }, 3),
      choice<SessAct>({ op: "toggle_sess_pin", projectId: "p1", sessionId: "s1" }, 2),
      choice<SessAct>({ op: "set_show_history", show: !s.showHistory }, 2),
      choice<SessAct>({ op: "import_020", variant: 0, force: false }, 1),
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
    const isRenameDenied = !r.ok && (r.error ?? "").includes("Access is denied");

    if (sent.action.op === "toggle_proj_pin") {
      if (isRenameDenied) {
        knownBug("AUDIT-PG-1-writefileatomic-windows-rename-denied", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.ok, "store-toggle-proj-no-error", `ToggleProjectPin failed: ${r.error}`);
      if (sent.action.projectId === "p1") w.state.p1Toggles++;
      if (sent.action.projectId === "p2") w.state.p2Toggles++;
    }
    if (sent.action.op === "toggle_sess_pin") {
      if (isRenameDenied) {
        knownBug("AUDIT-PG-1-writefileatomic-windows-rename-denied", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.ok, "store-toggle-sess-no-error", `ToggleSessionPin failed: ${r.error}`);
      if (sent.action.sessionId === "s1") w.state.s1Toggles++;
    }
    if (sent.action.op === "set_show_history") {
      if (isRenameDenied) {
        knownBug("AUDIT-PG-1-writefileatomic-windows-rename-denied", { issue: "tear-audit-2026-12-18" });
      }
      assert(r.ok, "store-set-show-history-no-error", `SetShowHistory failed: ${r.error}`);
    }
    if (sent.action.op === "import_020") {
      assert(r.ok, "import-020-no-error", `Import020 failed: ${r.error}`);
      assert(Boolean(r.sourceShaUnchanged), "import-020-source-immutable", "Import020 modified source");
      if (isSingle && w.state.importedOnce && !sent.action.force) {
        assert(Boolean(r.skipped), "import-020-idempotent-skip", "repeated Import020 should skip");
      }
      w.state.importedOnce = true;
    }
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
    assert(s.storeLoadOk, "store-catalog-valid-json", `Store.Load failed: ${s.storeLoadErr}`);
    assert(s.sourceShaUnchanged, "source-020-never-mutated", "source 0.2.0 file hash changed");
    if (
      s.p1Pinned !== (w.state.p1Toggles % 2 === 1) ||
      s.p2Pinned !== (w.state.p2Toggles % 2 === 1) ||
      s.s1Pinned !== (w.state.s1Toggles % 2 === 1)
    ) {
      knownBug("AUDIT-SESS-1-sessions-store-concurrent-lost-update", { issue: "tear-audit-2026-12-18" });
    }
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

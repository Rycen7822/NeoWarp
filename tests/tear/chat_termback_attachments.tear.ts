import { assert, choice, knownBug, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "./go_bridge";

type AttAct =
  | { op: "start_upload"; caller: "c1" | "c2"; name: string; payload: "alpha" | "beta" | "empty" }
  | {
      op: "append_chunk";
      caller: "c1" | "c2";
      alias: string;
      payload: "alpha" | "beta" | "empty";
      badOffset?: boolean;
      oversize?: boolean;
    }
  | { op: "commit_upload"; caller: "c1" | "c2"; alias: string }
  | { op: "abort_upload"; caller: "c1" | "c2"; alias: string }
  | { op: "upload_bytes"; caller: "c1" | "c2"; name: string; payload: "alpha" | "beta" | "empty" }
  | { op: "claim"; session: "s1" | "s2"; alias?: string; rawId?: string }
  | { op: "delete_session"; session: "s1" | "s2" }
  | { op: "recreate_session"; session: "s1" | "s2" }
  | { op: "advance_clock"; hours: number }
  | { op: "sweep" }
  | { op: "seed_sweep_row"; alias?: string; rawId?: string }
  | { op: "check_paste"; pasteKind: "valid" | "extended_valid" | "traversal" | "junction_inside" | "junction_root" };

interface AttReply {
  ok: boolean;
  error?: string;
  alias?: string;
  sanitizedName?: string;
  pathExists?: boolean;
  kept?: boolean;
  validUtf8?: boolean;
  withinRoot?: boolean;
  junctionTested?: boolean;
}

interface AttSnap {
  inFlightAliases: string[];
  readyAliases: string[];
  committedAliases: string[];
  existingOnDisk: string[];
  claimsByAlias: Record<string, string[]>;
  sweepingAliases: string[];
  activeSessions: string[];
  outsideIntact: boolean;
}

interface AttState {
  lastStep: number;
  roundActs: AttAct[];
  roundReplies: { act: AttAct; reply: AttReply }[];
  sweepingBefore: string[];
  claimedOnDiskBefore: string[];
}

const attHost = createGoHost<AttAct, AttReply, AttSnap>("chat_attachments");

export const chatAttachmentsBaselineTest = test<AttAct, AttState, { att: typeof attHost }>({
  id: "chat-attachments-lifecycle-and-paste",
  bug: "skip-claim-sweep-check",
  description:
    "Verify attachment upload/chunk/commit/abort/claim/sweep lifecycle, " +
    "Windows reserved device names, and RestorePastes junction/traversal defenses",
  maxSteps: 14,
  hosts: { att: attHost },
  state: () => ({
    lastStep: -1,
    roundActs: [],
    roundReplies: [],
    sweepingBefore: [],
    claimedOnDiskBefore: [],
  }),
  choices(w): Choice<AttAct>[] {
    const s = w.snapshots.att;
    const out: Choice<AttAct>[] = [
      choice<AttAct>({ op: "upload_bytes", caller: "c1", name: "shot.png", payload: "alpha" }, 2),
      choice<AttAct>({ op: "upload_bytes", caller: "c2", name: "..\\evil\\dup.png", payload: "alpha" }, 2),
      choice<AttAct>({ op: "upload_bytes", caller: "c1", name: "CON", payload: "beta" }, 2),
      choice<AttAct>({ op: "upload_bytes", caller: "c1", name: "NUL.txt", payload: "beta" }, 1),
      choice<AttAct>({ op: "upload_bytes", caller: "c1", name: "汉".repeat(45) + ".png", payload: "empty" }, 1),
      choice<AttAct>({ op: "start_upload", caller: "c1", name: "stream.bin", payload: "alpha" }, 3),
      choice<AttAct>({ op: "start_upload", caller: "c2", name: "stream2.bin", payload: "beta" }, 2),
      choice<AttAct>({ op: "advance_clock", hours: 2 }, 1),
      choice<AttAct>({ op: "advance_clock", hours: 192 }, 2),
      choice<AttAct>({ op: "sweep" }, 3),
      choice<AttAct>({ op: "claim", session: "s1", rawId: "../outside" }, 1),
      choice<AttAct>({ op: "seed_sweep_row", rawId: "../outside" }, 1),
      choice<AttAct>({ op: "check_paste", pasteKind: "valid" }, 1),
      choice<AttAct>({ op: "check_paste", pasteKind: "extended_valid" }, 1),
      choice<AttAct>({ op: "check_paste", pasteKind: "traversal" }, 1),
      choice<AttAct>({ op: "check_paste", pasteKind: "junction_inside" }, 2),
      choice<AttAct>({ op: "check_paste", pasteKind: "junction_root" }, 2),
    ];
    if (s.inFlightAliases.length > 0) {
      const a0 = s.inFlightAliases[0];
      out.push(
        choice<AttAct>({ op: "append_chunk", caller: "c1", alias: a0, payload: "alpha" }, 5),
        choice<AttAct>({ op: "append_chunk", caller: "c2", alias: a0, payload: "beta" }, 2),
        choice<AttAct>({ op: "append_chunk", caller: "c1", alias: a0, payload: "alpha", badOffset: true }, 1),
        choice<AttAct>({ op: "append_chunk", caller: "c1", alias: a0, payload: "alpha", oversize: true }, 1),
        choice<AttAct>({ op: "abort_upload", caller: "c1", alias: a0 }, 1),
      );
    }
    if (s.readyAliases.length > 0) {
      const r0 = s.readyAliases[0];
      out.push(
        choice<AttAct>({ op: "commit_upload", caller: "c1", alias: r0 }, 6),
        choice<AttAct>({ op: "abort_upload", caller: "c1", alias: r0 }, 4),
      );
    }
    if (s.committedAliases.length > 0) {
      const c0 = s.committedAliases[0];
      out.push(
        choice<AttAct>({ op: "claim", session: "s1", alias: c0 }, 3),
        choice<AttAct>({ op: "claim", session: "s2", alias: c0 }, 2),
        choice<AttAct>({ op: "seed_sweep_row", alias: c0 }, 1),
      );
    }
    if (s.activeSessions.includes("s1")) {
      out.push(choice<AttAct>({ op: "delete_session", session: "s1" }, 1));
    } else {
      out.push(choice<AttAct>({ op: "recreate_session", session: "s1" }, 1));
    }
    if (s.activeSessions.includes("s2")) {
      out.push(choice<AttAct>({ op: "delete_session", session: "s2" }, 1));
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundActs = [];
      w.state.roundReplies = [];
      const s = w.snapshots.att;
      w.state.sweepingBefore = [...s.sweepingAliases];
      w.state.claimedOnDiskBefore = Object.keys(s.claimsByAlias).filter(
        (al) => (s.claimsByAlias[al]?.length ?? 0) > 0 && s.existingOnDisk.includes(al),
      );
    }
    w.state.roundActs.push(a);
    w.hosts.att.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as AttReply;
    const act = sent.action;
    w.state.roundReplies.push({ act, reply: r });
    if (act.op === "upload_bytes") {
      const isReserved = act.name === "CON" || act.name === "NUL.txt";
      const totalOpen = w.snapshots.att.inFlightAliases.length + w.snapshots.att.readyAliases.length;
      if (isReserved && totalOpen < 2) {
        assert(r.ok, "reserved-device-name-sanitized", `UploadBytes(${act.name}) failed: ${r.error}`);
      }
      if (r.ok) {
        assert(r.validUtf8 === true, "upload-valid-utf8-name", `invalid UTF-8: ${r.sanitizedName}`);
        assert(r.withinRoot === true, "upload-within-root", `path escaped rootDir for ${act.name}`);
        assert(r.pathExists === true, "committed-upload-exists", `missing file for ${r.alias}`);
      }
    }
    if (act.op === "commit_upload" && r.ok) {
      assert(r.validUtf8 === true, "commit-valid-utf8-name", `invalid UTF-8: ${r.sanitizedName}`);
      assert(r.withinRoot === true, "commit-within-root", "commit path escaped rootDir");
    }
    if (act.op === "claim" && act.rawId === "../outside") {
      assert(!r.ok, "claim-rejects-traversal", "Claim accepted traversal uploadID");
    }
    if (act.op === "claim" && act.alias && w.state.sweepingBefore.includes(act.alias)) {
      assert(!r.ok, "claim-rejects-sweeping-upload", `Claim succeeded for sweeping upload ${act.alias}`);
    }
    if (act.op === "check_paste") {
      if (act.pasteKind === "valid" || act.pasteKind === "extended_valid") {
        assert(r.kept === true, "paste-keeps-valid", `RestorePastes rejected ${act.pasteKind}`);
      }
      if (act.pasteKind === "traversal") {
        assert(r.kept === false, "paste-rejects-traversal", "RestorePastes kept traversal path");
      }
      if (act.pasteKind === "junction_inside" && r.junctionTested) {
        assert(r.kept === false, "paste-rejects-inside-junction", "RestorePastes allowed inside junction");
      }
      if (act.pasteKind === "junction_root" && r.junctionTested) {
        assert(r.kept === false, "paste-rejects-junction-root", "RestorePastes allowed junction root");
      }
    }
  },
  check(w) {
    const s = w.snapshots.att;
    assert(s.outsideIntact, "outside-victim-intact", "outside/secret.txt was modified or removed");
    const deletedSessions = new Set(
      w.state.roundActs
        .filter((x) => x.op === "delete_session")
        .map((x) => (x as Extract<AttAct, { op: "delete_session" }>).session),
    );
    for (const al of w.state.claimedOnDiskBefore) {
      const remaining = (s.claimsByAlias[al] ?? []).filter((sid) => !deletedSessions.has(sid as "s1" | "s2"));
      if (remaining.length > 0 && !w.state.sweepingBefore.includes(al)) {
        assert(s.existingOnDisk.includes(al), "claimed-upload-never-swept", `claimed ${al} disappeared`);
      }
    }
  },
});

type TermBackAct =
  | { op: "write_and_drain"; agent: "codex" | "pi" | "agy"; kind: string }
  | { op: "pty_enqueue"; slot: "h1" | "h2" | "h3"; text: string; slow?: boolean }
  | { op: "pty_cancel"; slot: "h1" | "h2" | "h3"; keepInput: boolean }
  | { op: "pty_drain" }
  | { op: "pty_send_stop"; agent: "codex" | "pi" | "agy" | "claude" | "opencode" }
  | { op: "check_paste_bytes"; text: string };

interface TermBackReply {
  ok: boolean;
  error?: string;
  interleaved: boolean;
  interleaveDetail?: string;
  submitted?: string[];
  submittedHandles?: string[];
  escCount: number;
  pasteHasRawEsc: boolean;
  decodedTexts?: string[];
  tailMatchesFull: boolean;
}

interface TermBackSnap {
  pendingSlots: string[];
  interleaved: boolean;
}

const tbWatchHost = createGoHost<TermBackAct, TermBackReply, TermBackSnap>("chat_termback");
const tbPtyHost = createGoHost<TermBackAct, TermBackReply, TermBackSnap>("chat_termback");

export const termbackWatcherDecodersTest = test<
  TermBackAct,
  Record<string, never>,
  { tb: typeof tbWatchHost }
>({
  id: "chat-termback-watcher-decoders",
  bug: "corrupt-agy-decode",
  description:
    "Verify TermBack Watcher incremental/tail/replacement, Pi branch/compaction, and Agy metadata decoding",
  maxSteps: 12,
  hosts: { tb: tbWatchHost },
  state: () => ({}),
  choices(): Choice<TermBackAct>[] {
    return [
      choice<TermBackAct>({ op: "write_and_drain", agent: "codex", kind: "append" }, 3),
      choice<TermBackAct>({ op: "write_and_drain", agent: "codex", kind: "oversized_and_ok" }, 2),
      choice<TermBackAct>({ op: "write_and_drain", agent: "codex", kind: "rewrite_same_size" }, 2),
      choice<TermBackAct>({ op: "write_and_drain", agent: "pi", kind: "branch_switch" }, 2),
      choice<TermBackAct>({ op: "write_and_drain", agent: "pi", kind: "compaction" }, 2),
      choice<TermBackAct>({ op: "write_and_drain", agent: "agy", kind: "meta_closer" }, 2),
    ];
  },
  act(w, a) {
    w.hosts.tb.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as TermBackReply;
    if (sent.action.op === "write_and_drain") {
      assert(r.ok, "watcher-drain-ok", `watcher failed for ${sent.action.agent}/${sent.action.kind}: ${r.error}`);
      if (sent.action.agent === "codex") {
        assert(r.tailMatchesFull, "codex-tail-pagination-complete", "ReadTranscriptTail diverged");
      }
      if (sent.action.agent === "agy" && sent.action.kind === "meta_closer") {
        assert(
          r.decodedTexts?.[0] === "hello agy" && r.decodedTexts?.[1] === "reply agy",
          "agy-meta-closer-decoded",
          `unexpected agy texts: ${JSON.stringify(r.decodedTexts)}`,
        );
      }
      if (sent.action.agent === "pi" && sent.action.kind === "branch_switch") {
        assert(
          r.decodedTexts?.length === 2 && r.decodedTexts[1] === "active",
          "pi-active-branch-decoded",
          `unexpected pi branch texts: ${JSON.stringify(r.decodedTexts)}`,
        );
      }
    }
  },
  check() {},
});

export const termbackPtyQueueTest = test<
  TermBackAct,
  { midChainCancelled: boolean },
  { tb: typeof tbPtyHost }
>({
  id: "chat-termback-pty-queue",
  bug: "double-esc-codex",
  description:
    "Verify PTYSendQueue per-PTY serialization (guarding BUG-03 mid-chain cancel), " +
    "Esc stop rules, and bracketed paste ESC sanitization",
  maxSteps: 10,
  hosts: { tb: tbPtyHost },
  state: () => ({ midChainCancelled: false }),
  choices(w): Choice<TermBackAct>[] {
    const s = w.snapshots.tb;
    const out: Choice<TermBackAct>[] = [
      choice<TermBackAct>({ op: "pty_send_stop", agent: "codex" }, 1),
      choice<TermBackAct>({ op: "pty_send_stop", agent: "pi" }, 1),
      choice<TermBackAct>({ op: "pty_send_stop", agent: "agy" }, 1),
      choice<TermBackAct>({ op: "pty_send_stop", agent: "claude" }, 1),
      choice<TermBackAct>({ op: "pty_send_stop", agent: "opencode" }, 1),
      choice<TermBackAct>({ op: "check_paste_bytes", text: "line1\x1b[201~evil\nline2" }, 1),
      choice<TermBackAct>({ op: "check_paste_bytes", text: "short\x1b[31mred" }, 1),
    ];
    if (!s.pendingSlots.includes("h1")) {
      out.push(choice<TermBackAct>({ op: "pty_enqueue", slot: "h1", text: "first-msg", slow: true }, 4));
    }
    if (s.pendingSlots.includes("h1") && !s.pendingSlots.includes("h2")) {
      out.push(choice<TermBackAct>({ op: "pty_enqueue", slot: "h2", text: "second-msg", slow: false }, 4));
    }
    if (s.pendingSlots.includes("h2") && !s.pendingSlots.includes("h3")) {
      out.push(choice<TermBackAct>({ op: "pty_enqueue", slot: "h3", text: "third-msg", slow: false }, 4));
    }
    if (s.pendingSlots.includes("h2")) {
      out.push(choice<TermBackAct>({ op: "pty_cancel", slot: "h2", keepInput: false }, 3));
    }
    if (s.pendingSlots.length > 0) {
      out.push(choice<TermBackAct>({ op: "pty_drain" }, 3));
    }
    return out;
  },
  act(w, a) {
    if (a.op === "pty_cancel" && a.slot === "h2") {
      w.state.midChainCancelled = true;
    }
    w.hosts.tb.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as TermBackReply;
    const act = sent.action;
    if (act.op === "pty_drain") {
      const subCount = r.submitted?.length ?? 0;
      const handleCount = r.submittedHandles?.length ?? 0;
      const expected = [...(r.submittedHandles ?? [])].sort().join("|");
      const actual = [...(r.submitted ?? [])].sort().join("|");
      const broken = r.interleaved || subCount !== handleCount || expected !== actual;
      if (broken && w.state.midChainCancelled) {
        knownBug("BUG-03-pty-mid-chain-cancel-interleave", { issue: "tear-audit-2026-12-18" });
      }
      assert(!r.interleaved, "pty-no-interleaved-writes", `interleaved: ${r.interleaveDetail ?? ""}`);
      assert(subCount === handleCount && expected === actual, "pty-submitted-matches-handles", "payload mismatch");
      w.state.midChainCancelled = false;
    }
    if (act.op === "pty_send_stop") {
      if (act.agent === "opencode") {
        assert(r.escCount === 2, "opencode-double-esc", `opencode sent ${r.escCount} Esc, want 2`);
      } else {
        assert(r.escCount === 1, "no-double-esc-non-opencode", `${act.agent} sent ${r.escCount} Esc, want 1`);
      }
    }
    if (act.op === "check_paste_bytes") {
      assert(!r.pasteHasRawEsc, "paste-sanitizes-esc", "BuildPasteBytes left raw ESC in body");
    }
  },
  check(w) {
    if (w.snapshots.tb.interleaved && w.state.midChainCancelled) {
      knownBug("BUG-03-pty-mid-chain-cancel-interleave", { issue: "tear-audit-2026-12-18" });
    }
    assert(!w.snapshots.tb.interleaved, "pty-snapshot-not-interleaved", "PTYSendQueue interleaved writes");
  },
});

type PageAct =
  | { op: "append_item"; subagent?: string; sameSeq?: boolean }
  | { op: "paginate_check"; limit?: number }
  | { op: "execute_rewind"; itemId: string };

interface PageReply {
  ok: boolean;
  pagedItemIds?: string[];
  allItemIds?: string[];
  splitSeqGroup: boolean;
  splitSubGroup: boolean;
}

interface PageSnap {
  parentItemIds: string[];
}

const pageHost = createGoHost<PageAct, PageReply, PageSnap>("chat_journal_pagination");

export const journalPaginationBaselineTest = test<
  PageAct,
  { lastStep: number; roundOps: string[] },
  { tx: typeof pageHost }
>({
  id: "chat-journal-pagination-baseline",
  bug: "drop-last-paged-item",
  description:
    "Verify ReadHistoryPage completeness and sequence/subagent group atomicity under concurrent appends and rewinds",
  maxSteps: 12,
  concurrency: 2,
  hosts: { tx: pageHost },
  state: () => ({ lastStep: -1, roundOps: [] }),
  choices(w): Choice<PageAct>[] {
    const s = w.snapshots.tx;
    const out: Choice<PageAct>[] = [
      choice<PageAct>({ op: "append_item" }, 2),
      choice<PageAct>({ op: "append_item", sameSeq: true }, 2),
      choice<PageAct>({ op: "append_item", subagent: "w1" }, 2),
      choice<PageAct>({ op: "paginate_check", limit: 2 }, 3),
    ];
    if (s.parentItemIds.includes("u2")) {
      out.push(choice<PageAct>({ op: "execute_rewind", itemId: "u2" }, 2));
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
    }
    w.state.roundOps.push(a.op);
    w.hosts.tx.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as PageReply;
    if (sent.action.op === "paginate_check" && r.ok) {
      assert(!r.splitSeqGroup, "pagination-never-splits-sequence", "ReadHistoryPage split a sequence group");
      assert(!r.splitSubGroup, "pagination-never-splits-subagent", "ReadHistoryPage split a subagent group");
      const concurrentWrite =
        w.state.roundOps.includes("append_item") || w.state.roundOps.includes("execute_rewind");
      if (!concurrentWrite) {
        assert(
          JSON.stringify(r.pagedItemIds ?? []) === JSON.stringify(r.allItemIds ?? []),
          "pagination-covers-exact-epoch-items",
          `paged=${JSON.stringify(r.pagedItemIds)} != all=${JSON.stringify(r.allItemIds)}`,
        );
      }
    }
  },
  check() {},
});

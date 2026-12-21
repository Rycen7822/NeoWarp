import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type ChatAct =
  | { op: "append_disclosure_row"; kind: "reasoning_row" | "thinking_blk" | "reasoning_blk" | "diff_blk"; rowId?: string }
  | { op: "stream_token_delta"; text: string }
  | { op: "manual_toggle_disclosure" }
  | { op: "finish_stream_row" }
  | { op: "clear_or_rewind"; include: boolean }
  | { op: "post_delta"; text: string }
  | { op: "set_prompt_approval" }
  | { op: "set_prompt_question" }
  | { op: "prompt_step_nav"; stepDelta: number }
  | { op: "prompt_pick_or_freetext"; optIdx?: number; customText?: string }
  | { op: "prompt_d3_feedback"; feedback: string }
  | { op: "prompt_shell_rollback"; failRpc: boolean }
  | { op: "prompt_shell_stale_rollback_race" }
  | { op: "markdown_meta_churn" }
  | { op: "image_lru_op"; lruOp: "put" | "get" | "set_cap" | "clear"; url?: string; imgSide?: number; newLimitMb?: number }
  | { op: "find_op"; kind: "open_and_search" | "find_then_rerender_thinking" | "step" | "close"; query?: string; stepDelta?: number }
  | { op: "rail_op"; kind: "append_user" | "edit_last_user" | "resize" | "select_ticks_check"; width?: number; text?: string }
  | { op: "turn_diff_rollup_op"; inPlaceDiff: boolean; fileCount: number }
  | { op: "check_tokens_matrix" }
  | {
      op: "check_openui_gate";
      gateVariant: "regular_chat" | "bot_chat" | "bot_home_note" | "bot_home_note_nested_fence" | "bot_home_note_state_preserve";
    };

interface ChatReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  detail?: string;
  disclosureOpen?: boolean;
  manualResetViolated?: boolean;
  autoCollapseViolated?: boolean;
  staleDisclosureMapLen?: number;
  staleDisclosureReused?: boolean;
  promptStepHeader?: string;
  promptRollbackRestored?: boolean;
  promptRollbackStateExact?: boolean;
  promptStaleResurrected?: boolean;
  promptFreeTextPolluted?: boolean;
  promptD3ContractOk?: boolean;
  promptD3Detail?: string;
  metaAllCollected?: boolean;
  metaSurvivors?: number;
  lruTotalBytes?: number;
  lruMaxBytes?: number;
  lruLen?: number;
  lruBytesExceeded?: boolean;
  lruAccountingDrift?: boolean;
  findThinkingOpened?: boolean;
  diffRollupCountParity?: boolean;
  diffRollupVisible?: boolean;
  tokensMonotonicOk?: boolean;
  radiiPrecisionOk?: boolean;
  contrastOk?: boolean;
  tokenViolations?: string[];
  openuiGateOk?: boolean;
  openuiGateDetail?: string;
}

interface ChatSnap {
  rowCount: number;
  rowMapConsistent: boolean;
  disclosureOpenLen: number;
  disclosureTouchedLen: number;
  findOpen: boolean;
  findTotal: number;
  findActiveIdx: number;
  findActiveInBounds: boolean;
  findHasDeletedMatch: boolean;
  outlineLen: number;
  userRowCount: number;
  outlineParity: boolean;
  railVisible: boolean;
  width: number;
  hasActivePrompt: boolean;
  promptKind?: string;
  promptStepIdx: number;
  lruTotalBytes: number;
  lruMaxBytes: number;
  lruLen: number;
  reactiveErrors: number;
  reactiveDetail?: string;
}

interface ChatState {
  steps: number;
  didClear: boolean;
  checkedTokens: boolean;
  checkedMeta: boolean;
}

const chatHost = createGoHost<ChatAct, ChatReply, ChatSnap>("chat_state_cards_openui");

export const chatStateCardsOpenUITest = test<ChatAct, ChatState, { chat: typeof chatHost }>({
  id: "chat-state-cards-perf-openui",
  description:
    "Verify Chat streaming disclosures & Find interactions, reactive TurnDiffRollup, ActivePrompt & Shell IPC rollback epochs, " +
    "ImageLRU cap/shrink, markdownMeta GC, Factory Precision tokens/radii/contrast, and Bot-only OpenUI gating",
  bug: "planted_chat_disclosure_bug",
  maxSteps: 14,
  concurrency: 2,
  hosts: { chat: chatHost },
  state: () => ({ steps: 0, didClear: false, checkedTokens: false, checkedMeta: false }),
  choices(w): Choice<ChatAct>[] {
    const snap = w.snapshots.chat;
    const out: Choice<ChatAct>[] = [
      choice<ChatAct>({ op: "append_disclosure_row", kind: "reasoning_row", rowId: "r-reuse" }, 5),
      choice<ChatAct>({ op: "append_disclosure_row", kind: "thinking_blk" }, 3),
      choice<ChatAct>({ op: "append_disclosure_row", kind: "reasoning_blk" }, 3),
      choice<ChatAct>({ op: "append_disclosure_row", kind: "diff_blk" }, 2),
      choice<ChatAct>({ op: "stream_token_delta", text: " +tok" }, 6),
      choice<ChatAct>({ op: "manual_toggle_disclosure" }, 6),
      choice<ChatAct>({ op: "finish_stream_row" }, 5),
      choice<ChatAct>({ op: "post_delta", text: " +post" }, 2),
      choice<ChatAct>({ op: "set_prompt_approval" }, 3),
      choice<ChatAct>({ op: "set_prompt_question" }, 4),
      choice<ChatAct>({ op: "prompt_d3_feedback", feedback: "" }, 2),
      choice<ChatAct>({ op: "prompt_d3_feedback", feedback: "use -short instead" }, 2),
      choice<ChatAct>({ op: "prompt_shell_rollback", failRpc: true }, 2),
      choice<ChatAct>({ op: "prompt_shell_rollback", failRpc: false }, 1),
      choice<ChatAct>({ op: "prompt_shell_stale_rollback_race" }, 2),
      choice<ChatAct>({ op: "markdown_meta_churn" }, w.state.checkedMeta ? 1 : 2),
      choice<ChatAct>({ op: "image_lru_op", lruOp: "put", url: "img://small-a", imgSide: 1024 }, 3),
      choice<ChatAct>({ op: "image_lru_op", lruOp: "put", url: "img://med-b", imgSide: 2048 }, 3),
      choice<ChatAct>({ op: "image_lru_op", lruOp: "put", url: "img://giant-c", imgSide: 4608 }, 2),
      choice<ChatAct>({ op: "image_lru_op", lruOp: "get", url: "img://small-a" }, 2),
      choice<ChatAct>({ op: "image_lru_op", lruOp: "set_cap", newLimitMb: 8 }, 2),
      choice<ChatAct>({ op: "image_lru_op", lruOp: "set_cap", newLimitMb: 64 }, 1),
      choice<ChatAct>({ op: "image_lru_op", lruOp: "clear" }, 1),
      choice<ChatAct>({ op: "find_op", kind: "open_and_search", query: "needle" }, 4),
      choice<ChatAct>({ op: "find_op", kind: "find_then_rerender_thinking" }, 3),
      choice<ChatAct>({ op: "find_op", kind: "step", stepDelta: 1 }, 2),
      choice<ChatAct>({ op: "find_op", kind: "step", stepDelta: -1 }, 1),
      choice<ChatAct>({ op: "find_op", kind: "close" }, 2),
      choice<ChatAct>({ op: "rail_op", kind: "append_user", text: "User prompt needle" }, 3),
      choice<ChatAct>({ op: "rail_op", kind: "edit_last_user" }, 2),
      choice<ChatAct>({ op: "rail_op", kind: "resize", width: 480 }, 1),
      choice<ChatAct>({ op: "rail_op", kind: "resize", width: 960 }, 1),
      choice<ChatAct>({ op: "rail_op", kind: "select_ticks_check" }, 2),
      choice<ChatAct>({ op: "turn_diff_rollup_op", inPlaceDiff: false, fileCount: 3 }, 2),
      choice<ChatAct>({ op: "turn_diff_rollup_op", inPlaceDiff: true, fileCount: 1 }, 3),
      choice<ChatAct>({ op: "check_tokens_matrix" }, w.state.checkedTokens ? 1 : 2),
      choice<ChatAct>({ op: "check_openui_gate", gateVariant: "regular_chat" }, 2),
      choice<ChatAct>({ op: "check_openui_gate", gateVariant: "bot_chat" }, 2),
      choice<ChatAct>({ op: "check_openui_gate", gateVariant: "bot_home_note" }, 2),
      choice<ChatAct>({ op: "check_openui_gate", gateVariant: "bot_home_note_nested_fence" }, 2),
      choice<ChatAct>({ op: "check_openui_gate", gateVariant: "bot_home_note_state_preserve" }, 2),
    ];
    if (snap.rowCount >= 1) {
      out.push(choice<ChatAct>({ op: "clear_or_rewind", include: false }, 3));
      out.push(choice<ChatAct>({ op: "clear_or_rewind", include: true }, 2));
    }
    if (snap.hasActivePrompt && snap.promptKind === "question") {
      out.push(choice<ChatAct>({ op: "prompt_step_nav", stepDelta: 1 }, 4));
      out.push(choice<ChatAct>({ op: "prompt_step_nav", stepDelta: -1 }, 2));
      out.push(choice<ChatAct>({ op: "prompt_pick_or_freetext", optIdx: 0 }, 2));
      out.push(choice<ChatAct>({ op: "prompt_pick_or_freetext", customText: "my-custom-flag" }, 4));
    }
    return out;
  },
  act(w, a) {
    w.state.steps += 1;
    if (a.op === "clear_or_rewind") w.state.didClear = true;
    if (a.op === "check_tokens_matrix") w.state.checkedTokens = true;
    if (a.op === "markdown_meta_churn") w.state.checkedMeta = true;
    w.hosts.chat.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as ChatReply;
    assert(!r.panicked, "chat-no-panic", `${sent.action.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "chat-action-ok", `${sent.action.op} failed: ${r.error ?? ""}`);

    switch (sent.action.op) {
      case "append_disclosure_row":
        assert(
          !r.staleDisclosureReused,
          "disclosure-no-stale-reuse",
          `Fresh streaming row inherited stale collapsed disclosure state: ${r.detail ?? ""}`,
        );
        break;
      case "stream_token_delta":
        assert(
          !r.manualResetViolated,
          "disclosure-manual-survives-stream",
          `Streaming token reset manual disclosure state: ${r.detail ?? ""}`,
        );
        break;
      case "finish_stream_row":
        assert(
          !r.manualResetViolated,
          "disclosure-manual-survives-stream-end",
          `Stream end overrode manual disclosure state: ${r.detail ?? ""}`,
        );
        assert(
          !r.autoCollapseViolated,
          "disclosure-untouched-auto-collapses",
          `Untouched thinking/reasoning disclosure failed to auto-collapse on stream end: ${r.detail ?? ""}`,
        );
        break;
      case "clear_or_rewind":
        expect(r.staleDisclosureMapLen ?? 0, "disclosure-map-pruned-on-clear-rewind").toEqual(0);
        break;
      case "prompt_pick_or_freetext":
        assert(
          !r.promptFreeTextPolluted,
          "prompt-freetext-enter-no-option-pollution",
          `Enter with custom FreeText wrongly auto-selected an option: ${r.detail ?? ""}`,
        );
        break;
      case "prompt_d3_feedback":
        assert(
          r.promptD3ContractOk === true,
          "prompt-d3-empty-vs-feedback-reject",
          `D3 prompt reject contract violated: ${r.promptD3Detail ?? ""}`,
        );
        break;
      case "prompt_shell_rollback":
        assert(
          r.promptRollbackRestored === true && r.promptRollbackStateExact === true,
          "prompt-shell-rpc-rollback-exact",
          `Shell OnResolvePrompt rollback mismatch: ${r.detail ?? ""}`,
        );
        break;
      case "prompt_shell_stale_rollback_race":
        assert(
          !r.promptStaleResurrected,
          "prompt-shell-no-stale-resurrection",
          `Delayed RPC A error resurrected superseded Prompt A: ${r.detail ?? ""}`,
        );
        break;
      case "markdown_meta_churn":
        assert(
          r.metaAllCollected === true,
          "markdown-meta-zero-leak",
          `chatMarkdownMetas retained ${r.metaSurvivors} entries after GC (${r.detail ?? ""})`,
        );
        break;
      case "image_lru_op":
        assert(
          !r.lruAccountingDrift,
          "image-lru-accounting-clean",
          `ImageLRU byte accounting drifted: ${r.detail ?? ""}`,
        );
        assert(
          !r.lruBytesExceeded,
          "image-lru-byte-cap-hard",
          `ImageLRU exceeded byte cap: ${r.detail ?? ""}`,
        );
        break;
      case "find_op":
        if (sent.action.kind === "open_and_search" || sent.action.kind === "find_then_rerender_thinking") {
          assert(
            r.findThinkingOpened === true,
            "find-reveals-finished-thinking-block",
            `Find match inside finished thinking ToolBlock failed to stay open: ${r.detail ?? ""}`,
          );
        }
        break;
      case "turn_diff_rollup_op":
        assert(
          r.diffRollupVisible === true && r.diffRollupCountParity === true,
          "turn-diff-rollup-visible-and-parity",
          `TurnDiffRollup failed parity/visibility: ${r.detail ?? ""}`,
        );
        break;
      case "check_tokens_matrix":
        assert(
          r.tokensMonotonicOk === true && r.radiiPrecisionOk === true && r.contrastOk === true,
          "tokens-scale-radii-contrast",
          `Token/radii/contrast violations: ${JSON.stringify(r.tokenViolations)}`,
        );
        break;
      case "check_openui_gate":
        assert(
          r.openuiGateOk === true,
          `openui-gate-${sent.action.gateVariant}`,
          `OpenUI gate (${sent.action.gateVariant}) failed: ${r.openuiGateDetail ?? ""}`,
        );
        break;
    }
  },
  check(w) {
    const s = w.snapshots.chat;
    assert(s.rowMapConsistent, "chat-row-map-consistent", "Rows slice desynced from rowByID");
    assert(
      s.findActiveInBounds,
      "chat-find-active-in-bounds",
      `Find ActiveIndex=${s.findActiveIdx} out of bounds for total=${s.findTotal}`,
    );
    assert(!s.findHasDeletedMatch, "chat-find-no-deleted-match", "Find result retained match for deleted/rewound row");
    assert(s.outlineParity, "chat-rail-outline-parity", `Outline len=${s.outlineLen} diverged from userRowCount=${s.userRowCount}`);
    if (s.width < 512) {
      assert(!s.railVisible, "chat-rail-hidden-narrow", `Message rail visible at narrow width ${s.width}`);
    }
    assert(s.reactiveErrors === 0, "chat-reactive-hygiene", `ChatView reactive errors: ${s.reactiveDetail ?? s.reactiveErrors}`);

    if (s.rowCount > 0) w.collect("has-rows");
    if (s.hasActivePrompt) w.collect(`prompt-${s.promptKind ?? "unknown"}`);
    if (s.findOpen) w.collect("find-open");
    if (s.lruLen > 0) w.collect("lru-populated");
    if (w.state.didClear) w.collect("post-clear-or-rewind");
  },
});

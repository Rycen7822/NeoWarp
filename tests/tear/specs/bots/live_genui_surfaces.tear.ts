import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type LivestreamAct =
  | { op: "append_file_metrics" }
  | { op: "truncate_file" }
  | { op: "terminal_tick"; mode: "shift" | "finish" }
  | { op: "http_probe"; mode: "json" | "prometheus" | "exact512k" | "policy_disabled" | "ssrf_and_guards" }
  | { op: "adversarial_security" }
  | { op: "set_policy_and_prune"; maxPoints: number; loopbackEnabled: boolean; advanceSec: number };

interface LivestreamReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  jsonMarshalOk?: boolean;
  allUtf8Valid?: boolean;
  ansiStripped?: boolean;
  crTailCollapsed?: boolean;
  partialClean?: boolean;
  matchedPointsOk?: boolean;
  matchedPoints?: number;
  offsetResetOk?: boolean;
  noDuplicateSteps?: boolean;
  noRepeatDup?: boolean;
  status?: string;
  termListOk?: boolean;
  blockedByPolicy?: boolean;
  httpPayloadOk?: boolean;
  policyDisabledOk?: boolean;
  ssrfAllBlocked?: boolean;
  redirectBlocked?: boolean;
  oversizeBlocked?: boolean;
  wslUncAllBlocked?: boolean;
  wslStoppedSafe?: boolean;
  lruSurvived?: boolean;
  toolAllowlistOk?: boolean;
  evictedCount?: number;
  idleEvictOk?: boolean;
}

interface LivestreamSnap {
  fileOps: number;
  termOps: number;
  httpOps: number;
  secOps: number;
  pruneOps: number;
  loopbackEnabled: boolean;
  defaultMaxPoints: number;
  clockOffsetSec: number;
  wslProbeCount: number;
}

const livestreamHost = createGoHost<LivestreamAct, LivestreamReply, LivestreamSnap>("livestream_engine");

export const livestreamConcurrentModelTest = test<LivestreamAct, {}, { live: typeof livestreamHost }>({
  id: "livestream-concurrent-model",
  description:
    "Verify core/livestream concurrent file/terminal/HTTP telemetry, UTF-8/ANSI/CR/partial-line fidelity, " +
    "WSL/SSRF/LRU security guards, and idle eviction",
  bug: "planted_livestream_invariant",
  maxSteps: 14,
  concurrency: 2,
  hosts: { live: livestreamHost },
  state: () => ({}),
  choices(): Choice<LivestreamAct>[] {
    return [
      choice<LivestreamAct>({ op: "append_file_metrics" }, 5),
      choice<LivestreamAct>({ op: "truncate_file" }, 2),
      choice<LivestreamAct>({ op: "terminal_tick", mode: "shift" }, 3),
      choice<LivestreamAct>({ op: "terminal_tick", mode: "finish" }, 2),
      choice<LivestreamAct>({ op: "http_probe", mode: "json" }, 2),
      choice<LivestreamAct>({ op: "http_probe", mode: "prometheus" }, 2),
      choice<LivestreamAct>({ op: "http_probe", mode: "exact512k" }, 2),
      choice<LivestreamAct>({ op: "http_probe", mode: "policy_disabled" }, 2),
      choice<LivestreamAct>({ op: "http_probe", mode: "ssrf_and_guards" }, 2),
      choice<LivestreamAct>({ op: "adversarial_security" }, 3),
      choice<LivestreamAct>({ op: "set_policy_and_prune", maxPoints: 25, loopbackEnabled: true, advanceSec: 65 }, 2),
      choice<LivestreamAct>({ op: "set_policy_and_prune", maxPoints: 50, loopbackEnabled: false, advanceSec: 0 }, 1),
      choice<LivestreamAct>({ op: "set_policy_and_prune", maxPoints: 100, loopbackEnabled: true, advanceSec: 30 }, 1),
    ];
  },
  act(w, a) {
    w.hosts.live.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as LivestreamReply;
    const a = sent.action;
    assert(!r.panicked, "livestream-no-panic", `${a.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "livestream-action-ok", `${a.op} failed: ${r.error ?? ""}`);
    assert(r.jsonMarshalOk === true, "livestream-json-marshal-finite", `${a.op} returned non-JSON-marshalable data`);
    assert(r.allUtf8Valid === true, "livestream-utf8-valid", `${a.op} corrupted UTF-8 strings`);

    switch (a.op) {
      case "append_file_metrics":
        assert(r.ansiStripped === true, "file-ansi-stripped", "raw ANSI escape leaked into tail");
        assert(r.crTailCollapsed === true, "file-cr-tail-collapsed", "tqdm CR overwrite not collapsed in tail");
        assert(r.partialClean === true, "file-partial-line-intact", "partial line dropped or corrupted");
        assert(r.matchedPointsOk === true, "file-matched-points-exact", `matched points mismatch: ${r.matchedPoints}`);
        break;
      case "truncate_file":
        assert(r.offsetResetOk === true, "file-truncate-offset-reset", "truncation failed to reset offset cleanly");
        break;
      case "terminal_tick":
        assert(r.noDuplicateSteps === true, "terminal-zero-duplicate-steps", "duplicate steps in terminal series");
        assert(r.noRepeatDup === true, "terminal-no-repeat-dup", "re-polling unchanged terminal duplicated frames");
        if (a.mode === "finish") {
          assert(r.status === "finished", "terminal-finished-transition", `expected finished, got ${r.status}`);
          assert(r.termListOk === true, "terminal-list-reflects-finished", "terminal.list mismatch on finished pane");
        }
        break;
      case "http_probe":
        if (a.mode === "policy_disabled") {
          assert(r.policyDisabledOk === true, "http-disabled-policy-blocks", "LoopbackHTTPEnabled=false did not block");
        } else if (a.mode === "ssrf_and_guards") {
          assert(r.ssrfAllBlocked === true, "http-ssrf-all-blocked", "non-loopback SSRF URL bypassed guard");
          assert(r.redirectBlocked === true, "http-redirect-blocked", "redirect was not blocked");
          assert(r.oversizeBlocked === true, "http-oversize-blocked", "oversize >512KiB response was not rejected");
        } else if (!r.blockedByPolicy) {
          assert(r.httpPayloadOk === true, "http-local-payload-valid", `unexpected ${a.mode} payload`);
        }
        break;
      case "adversarial_security":
        assert(r.wslUncAllBlocked === true, "security-wsl-unc-all-blocked", "WSL UNC bypass variant accepted");
        assert(r.wslStoppedSafe === true, "security-wsl-stopped-never-wakes", "stopped WSL distro guard failed");
        assert(r.lruSurvived === true, "security-lru-healthy-not-evicted", "healthy stream evicted by failed lookups");
        assert(r.toolAllowlistOk === true, "security-tool-allowlist", "disallowed tool was not rejected");
        break;
      case "set_policy_and_prune":
        assert(r.idleEvictOk === true, "policy-prune-idle-evicts", `idle eviction invariant failed: ${JSON.stringify(r)}`);
        break;
    }
  },
  check(w) {
    const s = w.snapshots.live;
    assert(s.clockOffsetSec >= 0, "livestream-clock-monotonic", "clock moved backwards");
    assert(s.defaultMaxPoints > 0, "livestream-policy-positive", "invalid defaultMaxPoints");
  },
});

type SurfacesAct =
  | { op: "warehouse_list_and_get"; templateId: string; query: string; tag: string }
  | { op: "warehouse_save_delete"; mode: "override_and_restore" | "save_custom" | "delete_custom" | "reject_invalid"; templateId?: string }
  | {
      op: "canvas_create_patch_undo";
      mode:
        | "create_from_warehouse"
        | "patch_valid_and_delete"
        | "patch_fail_closed"
        | "history_cap_and_undo"
        | "reject_malicious_ids"
        | "delete_canvas";
      canvasId?: string;
      templateId?: string;
    }
  | {
      op: "board_pin_patch_edit_unpin";
      mode: "pin_update_preserve" | "unpin_and_clear" | "edit_field" | "occ_proof" | "patch_fail_closed" | "update_meta";
      field?: string;
      order?: number;
      collapsed?: boolean;
    };

interface SurfacesReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  noSourceLeak?: boolean;
  hasAllBuiltins?: boolean;
  templateCount?: number;
  hasRoot?: boolean;
  namesHaveRoot?: boolean;
  missingNotFound?: boolean;
  overrideRestored?: boolean;
  invalidAllRejected?: boolean;
  patchApplied?: boolean;
  stmtDeletedOk?: boolean;
  failClosedUnmutated?: boolean;
  historyBounded?: boolean;
  undoRestored?: boolean;
  maliciousIdsRejected?: boolean;
  boardLinkValid?: boolean;
  boardPreserveOk?: boolean;
  occDisjointMergeOk?: boolean;
  occConflictRejectOk?: boolean;
  conflictExpected?: boolean;
  metaAndSortOk?: boolean;
  unpinClearedOk?: boolean;
}

interface SurfacesSnap {
  warehouseOps: number;
  canvasOps: number;
  boardOps: number;
  leftoverTmpFiles: number;
  parseErrors: number;
  warehouseNoLeak: boolean;
  builtinCount: number;
  canvasCount: number;
  boardCount: number;
  allCanvasesValid: boolean;
  allBoardsValid: boolean;
  boardsSortedByOrder: boolean;
}

const surfacesHost = createGoHost<SurfacesAct, SurfacesReply, SurfacesSnap>("surfaces_store");

export const warehouseCanvasBoardConcurrentModelTest = test<SurfacesAct, {}, { store: typeof surfacesHost }>({
  id: "warehouse-canvas-board-concurrent-model",
  description:
    "Verify core/bots/home Warehouse/Canvas/Board atomic stores, MergePatchChecked fail-closed safety, " +
    "optimistic concurrency, BoardID linkage, and disk hygiene",
  bug: "planted_surfaces_invariant",
  maxSteps: 14,
  concurrency: 2,
  hosts: { store: surfacesHost },
  state: () => ({}),
  choices(): Choice<SurfacesAct>[] {
    return [
      choice<SurfacesAct>({ op: "warehouse_list_and_get", templateId: "live-train-monitor", query: "", tag: "" }, 3),
      choice<SurfacesAct>({ op: "warehouse_list_and_get", templateId: "architecture-explorer", query: "DIAGRAM", tag: "" }, 1),
      choice<SurfacesAct>({ op: "warehouse_list_and_get", templateId: "service-metrics", query: "", tag: "live" }, 1),
      choice<SurfacesAct>({ op: "warehouse_save_delete", mode: "override_and_restore" }, 2),
      choice<SurfacesAct>({ op: "warehouse_save_delete", mode: "save_custom", templateId: "custom-a" }, 2),
      choice<SurfacesAct>({ op: "warehouse_save_delete", mode: "delete_custom", templateId: "custom-a" }, 1),
      choice<SurfacesAct>({ op: "warehouse_save_delete", mode: "reject_invalid" }, 2),
      choice<SurfacesAct>(
        { op: "canvas_create_patch_undo", mode: "create_from_warehouse", canvasId: "canvas-alpha", templateId: "live-train-monitor" },
        2,
      ),
      choice<SurfacesAct>(
        { op: "canvas_create_patch_undo", mode: "create_from_warehouse", canvasId: "canvas-beta", templateId: "release-gate" },
        2,
      ),
      choice<SurfacesAct>({ op: "canvas_create_patch_undo", mode: "patch_valid_and_delete", canvasId: "canvas-beta" }, 3),
      choice<SurfacesAct>({ op: "canvas_create_patch_undo", mode: "patch_fail_closed" }, 2),
      choice<SurfacesAct>({ op: "canvas_create_patch_undo", mode: "history_cap_and_undo" }, 2),
      choice<SurfacesAct>({ op: "canvas_create_patch_undo", mode: "reject_malicious_ids" }, 2),
      choice<SurfacesAct>({ op: "canvas_create_patch_undo", mode: "delete_canvas", canvasId: "canvas-beta" }, 1),
      choice<SurfacesAct>({ op: "board_pin_patch_edit_unpin", mode: "pin_update_preserve" }, 3),
      choice<SurfacesAct>({ op: "board_pin_patch_edit_unpin", mode: "unpin_and_clear" }, 2),
      choice<SurfacesAct>({ op: "board_pin_patch_edit_unpin", mode: "edit_field", field: "f1" }, 2),
      choice<SurfacesAct>({ op: "board_pin_patch_edit_unpin", mode: "edit_field", field: "f2" }, 2),
      choice<SurfacesAct>({ op: "board_pin_patch_edit_unpin", mode: "occ_proof" }, 2),
      choice<SurfacesAct>({ op: "board_pin_patch_edit_unpin", mode: "patch_fail_closed" }, 2),
      choice<SurfacesAct>({ op: "board_pin_patch_edit_unpin", mode: "update_meta", order: 1, collapsed: true }, 1),
      choice<SurfacesAct>({ op: "board_pin_patch_edit_unpin", mode: "update_meta", order: 4, collapsed: false }, 1),
    ];
  },
  act(w, a) {
    w.hosts.store.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as SurfacesReply;
    const a = sent.action;
    assert(!r.panicked, "surfaces-no-panic", `${a.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "surfaces-action-ok", `${a.op} failed: ${r.error ?? ""}`);

    switch (a.op) {
      case "warehouse_list_and_get":
        assert(r.noSourceLeak === true, "warehouse-no-source-leak", "ListWarehouse leaked openui_source");
        assert(r.hasAllBuiltins === true, "warehouse-has-builtins", "ListWarehouse missing builtin templates");
        assert(r.hasRoot === true, "warehouse-get-has-root", "GetWarehouseTemplate returned invalid root");
        assert(r.namesHaveRoot === true, "warehouse-names-have-root", "StatementNames missing root");
        assert(r.missingNotFound === true, "warehouse-missing-not-found", "missing template did not return NotFound");
        break;
      case "warehouse_save_delete":
        if (a.mode === "save_custom") {
          assert(r.hasRoot === true, "warehouse-save-custom-valid", "custom save returned invalid scope/root/tags");
        } else if (a.mode === "reject_invalid") {
          assert(r.invalidAllRejected === true, "warehouse-reject-invalid", "invalid warehouse template was accepted");
        } else if (a.mode === "override_and_restore") {
          assert(r.overrideRestored === true, "warehouse-override-restores-builtin", "delete did not restore builtin");
        }
        break;
      case "canvas_create_patch_undo":
        if (a.mode === "create_from_warehouse") {
          assert(r.hasRoot === true, "canvas-create-has-root", "created canvas lacks valid root");
          assert(r.historyBounded === true, "canvas-create-history-bounded", "canvas history exceeded cap");
          assert(r.patchApplied === true, "canvas-create-applied", "canvas create failed to set revision");
        } else if (a.mode === "patch_valid_and_delete") {
          assert(r.hasRoot === true, "canvas-patch-has-root", "patched canvas lost root");
          assert(r.stmtDeletedOk === true, "canvas-patch-delete-stmt", "name = null did not remove statement");
          assert(r.historyBounded === true, "canvas-patch-history-bounded", "canvas history exceeded 10");
        } else if (a.mode === "patch_fail_closed") {
          assert(r.failClosedUnmutated === true, "canvas-patch-fail-closed", "invalid patch mutated canvas or rev");
        } else if (a.mode === "history_cap_and_undo") {
          assert(r.historyBounded === true, "canvas-history-cap-10", "canvas history exceeded MaxCanvasHistory");
          assert(r.undoRestored === true, "canvas-undo-restored", "UndoCanvas did not restore prior snapshot");
        } else if (a.mode === "reject_malicious_ids") {
          assert(r.maliciousIdsRejected === true, "surfaces-reject-malicious-ids", "malicious ID bypassed ValidateSlug");
        }
        break;
      case "board_pin_patch_edit_unpin":
        if (a.mode === "pin_update_preserve") {
          assert(r.boardLinkValid === true, "board-pin-links-canvas", "SetCanvasBoardID did not link BoardID");
          assert(r.boardPreserveOk === true, "board-repin-preserves-fields", "PinBoard lost State/Order/Collapsed/Subtitle");
        } else if (a.mode === "unpin_and_clear") {
          assert(r.unpinClearedOk === true, "board-unpin-clears-canvas-link", "UnpinBoard failed to clear BoardID");
        } else if (a.mode === "edit_field") {
          assert(r.occDisjointMergeOk === true, "board-edit-field-ok", "ApplyBoardEdit lost write or returned unexpected error");
        } else if (a.mode === "occ_proof") {
          assert(r.occDisjointMergeOk === true, "board-occ-disjoint-merge", "concurrent disjoint ApplyBoardEdit lost update");
          assert(r.occConflictRejectOk === true, "board-occ-same-field-conflict", "concurrent same-field edit did not conflict");
        } else if (a.mode === "patch_fail_closed") {
          assert(r.failClosedUnmutated === true, "board-patch-fail-closed", "invalid PatchBoard mutated board or rev");
          assert(r.patchApplied === true, "board-patch-valid-applied", "valid PatchBoard did not bump revision");
        } else if (a.mode === "update_meta") {
          assert(r.metaAndSortOk === true, "board-meta-and-sort-ok", "UpdateBoardMeta or LoadBoards order failed");
        }
        break;
    }
  },
  check(w) {
    const s = w.snapshots.store;
    assert(s.leftoverTmpFiles === 0, "surfaces-zero-tmp-files", `leftover .tmp-* files: ${s.leftoverTmpFiles}`);
    assert(s.parseErrors === 0, "surfaces-zero-parse-errors", `disk reload parse errors: ${s.parseErrors}`);
    assert(s.warehouseNoLeak === true, "surfaces-observe-no-source-leak", "Observe ListWarehouse leaked openui_source");
    assert(s.builtinCount >= 5, "surfaces-observe-builtins-present", `builtinCount=${s.builtinCount}`);
    assert(s.allCanvasesValid === true, "surfaces-observe-canvases-valid", "corrupt canvas persisted on disk");
    assert(s.allBoardsValid === true, "surfaces-observe-boards-valid", "corrupt board persisted on disk");
    assert(s.boardsSortedByOrder === true, "surfaces-observe-boards-sorted", "LoadBoards not sorted by Order");
  },
});

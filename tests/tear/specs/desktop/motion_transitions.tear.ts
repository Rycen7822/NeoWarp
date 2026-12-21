import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type MotionAct =
  | { op: "set_motion_mode"; mode: "full" | "reduced" | "system" }
  | { op: "toggle_overlay"; which: "popover_top" | "popover_bottom" | "modal" | "sheet" | "float" | "collapse" | "icon_swap"; advanceMs: number }
  | { op: "chevron_toggle"; advanceMs: number }
  | { op: "slide_switch"; targetIdx: number; byPointer: boolean; advanceMs: number }
  | { op: "matched_slide_concurrent" }
  | { op: "tooltip_elem_warm_and_esc" }
  | { op: "tooltip_base_warm" }
  | { op: "delayed_bool_sequence" }
  | { op: "press_escape" }
  | { op: "settle" };

interface MotionReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  animatingAfterToggle: boolean;
  animatingAfterSettle: boolean;
  delayedPrematureFire?: boolean;
  delayedFailedToReveal?: boolean;
  delayedLeakedTimer?: boolean;
  warmTooltipReplayed?: boolean;
  warmTooltipBaseReplayed?: boolean;
  warmTooltipMissing?: boolean;
  escTooltipStuck?: boolean;
  matchedSlideDistinctOk?: boolean;
  flippedPopoverOriginOk?: boolean;
  reducedSnappedPoseOk?: boolean;
  detail?: string;
}

interface MotionSnap {
  motionMode: string;
  popoverTopOpen: boolean;
  popoverTopText: boolean;
  modalOpen: boolean;
  modalText: boolean;
  sheetOpen: boolean;
  sheetText: boolean;
  floatOpen: boolean;
  floatText: boolean;
  animating: boolean;
  timers: number;
  reactiveErrors: number;
  reactiveDetail?: string;
}

type MotionState = { settledChecks: number };

const motionHost = createGoHost<MotionAct, MotionReply, MotionSnap>("motion_transitions");

export const motionTransitionsTest = test<MotionAct, MotionState, { motion: typeof motionHost }>({
  id: "motion-system-mygo-transitions",
  description:
    "Verify M0-M6 MotionMode (full/reduced/system), flipped PopoverBase, warm Element.Tooltip & TooltipBase hops + Esc, " +
    "concurrent MatchedSlide, BindDelayedBool 150ms cancellation, rotating chevrons, and direct Show enter/exit",
  bug: "planted_motion_bug",
  maxSteps: 16,
  concurrency: 2,
  hosts: { motion: motionHost },
  state: () => ({ settledChecks: 0 }),
  choices(_w): Choice<MotionAct>[] {
    return [
      choice<MotionAct>({ op: "set_motion_mode", mode: "full" }, 2),
      choice<MotionAct>({ op: "set_motion_mode", mode: "reduced" }, 3),
      choice<MotionAct>({ op: "set_motion_mode", mode: "system" }, 1),
      choice<MotionAct>({ op: "toggle_overlay", which: "popover_top", advanceMs: 0 }, 3),
      choice<MotionAct>({ op: "toggle_overlay", which: "popover_top", advanceMs: 60 }, 2),
      choice<MotionAct>({ op: "toggle_overlay", which: "popover_bottom", advanceMs: 40 }, 2),
      choice<MotionAct>({ op: "toggle_overlay", which: "modal", advanceMs: 50 }, 3),
      choice<MotionAct>({ op: "toggle_overlay", which: "sheet", advanceMs: 50 }, 3),
      choice<MotionAct>({ op: "toggle_overlay", which: "float", advanceMs: 0 }, 2),
      choice<MotionAct>({ op: "toggle_overlay", which: "collapse", advanceMs: 40 }, 2),
      choice<MotionAct>({ op: "toggle_overlay", which: "icon_swap", advanceMs: 30 }, 2),
      choice<MotionAct>({ op: "chevron_toggle", advanceMs: 0 }, 3),
      choice<MotionAct>({ op: "slide_switch", targetIdx: 0, byPointer: true, advanceMs: 40 }, 2),
      choice<MotionAct>({ op: "slide_switch", targetIdx: 1, byPointer: false, advanceMs: 0 }, 2),
      choice<MotionAct>({ op: "slide_switch", targetIdx: 2, byPointer: true, advanceMs: 0 }, 2),
      choice<MotionAct>({ op: "matched_slide_concurrent" }, 3),
      choice<MotionAct>({ op: "tooltip_elem_warm_and_esc" }, 3),
      choice<MotionAct>({ op: "tooltip_base_warm" }, 3),
      choice<MotionAct>({ op: "delayed_bool_sequence" }, 3),
      choice<MotionAct>({ op: "press_escape" }, 2),
      choice<MotionAct>({ op: "settle" }, 3),
    ];
  },
  act(w, a) {
    if (a.op === "settle") w.state.settledChecks += 1;
    w.hosts.motion.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as MotionReply;
    assert(!r.panicked, "motion-no-panic", `${sent.action.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "motion-action-ok", `${sent.action.op} failed: ${r.error ?? ""}`);

    switch (sent.action.op) {
      case "toggle_overlay":
        if (sent.action.which === "popover_top") {
          assert(
            r.flippedPopoverOriginOk === true,
            "popover-top-flips-below-anchor",
            "Top-edge SideTop PopoverBase failed to flip below its anchor",
          );
        }
        break;
      case "chevron_toggle":
        assert(
          r.reducedSnappedPoseOk === true,
          "chevron-reduced-motion-snaps",
          `Chevron animated under MotionReduced: ${r.detail ?? ""}`,
        );
        break;
      case "matched_slide_concurrent":
        assert(
          r.matchedSlideDistinctOk === true,
          "matched-slide-concurrent-and-distinct",
          "MatchedSlide concurrent cache mismatch or ProjectsActiveSlide == BotsActiveSlide",
        );
        break;
      case "tooltip_elem_warm_and_esc":
      case "tooltip_base_warm":
        assert(!r.warmTooltipMissing, "tooltip-warm-visible", `Tooltip did not show on cold/warm hover: ${r.detail ?? ""}`);
        assert(
          !r.warmTooltipReplayed,
          "tooltip-warm-skips-replay",
          `Warm Element.Tooltip hop replayed Enter/Exit animation: ${r.detail ?? ""}`,
        );
        assert(
          !r.warmTooltipBaseReplayed,
          "tooltip-base-warm-skips-replay",
          `Warm TooltipBase hop replayed Enter animation: ${r.detail ?? ""}`,
        );
        assert(!r.escTooltipStuck, "tooltip-esc-dismisses", `Escape failed to dismiss active tooltip: ${r.detail ?? ""}`);
        assert(!r.animatingAfterSettle, "tooltip-exit-settles", "Tooltip exit animation did not settle");
        break;
      case "delayed_bool_sequence":
        assert(!r.delayedPrematureFire, "delayed-bool-no-premature-fire", `BindDelayedBool fired before 150ms: ${r.detail ?? ""}`);
        assert(!r.delayedFailedToReveal, "delayed-bool-reveals-after-150ms", `BindDelayedBool failed to reveal: ${r.detail ?? ""}`);
        assert(!r.delayedLeakedTimer, "delayed-bool-cleanup-cancels-timer", `BindDelayedBool leaked timer: ${r.detail ?? ""}`);
        break;
      case "settle":
        assert(!r.animatingAfterSettle, "motion-settles-zero-stuck-anim", `Animations stuck after 400ms settle: ${r.detail ?? ""}`);
        break;
    }
  },
  check(w) {
    const s = w.snapshots.motion;
    if (!s.popoverTopOpen) {
      assert(!s.popoverTopText, "no-stuck-popover-overlay", "Closed popover_top still shows text");
    }
    if (!s.modalOpen) {
      assert(!s.modalText, "no-stuck-modal-overlay", "Closed modal still shows text");
    }
    if (!s.sheetOpen) {
      assert(!s.sheetText, "no-stuck-sheet-overlay", "Closed sheet still shows text");
    }
    if (!s.floatOpen) {
      assert(!s.floatText, "no-stuck-float-overlay", "Closed float banner still shows text");
    }
    assert(s.reactiveErrors === 0, "motion-reactive-hygiene", `Motion sandbox reactive errors: ${s.reactiveDetail ?? s.reactiveErrors}`);

    w.collect(`mode-${s.motionMode}`);
    if (s.popoverTopOpen) w.collect("popover-open");
    if (s.modalOpen) w.collect("modal-open");
    if (s.sheetOpen) w.collect("sheet-open");
    if (s.animating) w.collect("mid-animation");
  },
});

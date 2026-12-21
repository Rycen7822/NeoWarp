import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "open_wizard" }
  | { op: "close_wizard" }
  | { op: "wizard_switch_mode"; mode: "blank" | "template" | "import" }
  | { op: "wizard_submit" }
  | { op: "check_needs_you_fold"; approvalCount: number; itemCount: number; expanded: boolean };

interface Reply {
  ok: boolean;
  error?: string;
  validationVisible: boolean;
  submittedCount: number;
  foldVisible: number;
  foldHidden: number;
  foldApprovalsVisible: number;
  untrackedCount: number;
  ownedWritesCount: number;
  staticEffectsCount: number;
}

interface Snap {
  wizardOpen: boolean;
  botsMounted: boolean;
}

interface State {
  wizardOpen: boolean;
  mode: "blank" | "template" | "import";
  prevSubmitted: number;
}

const uiHost = createGoHost<Act, Reply, Snap>("bots_ui_fold_wizard");

export default test<Act, State, { uiHost: typeof uiHost }>({
  id: "bots-fold-and-wizard-invariants",
  description:
    "Verify NeedsYou folding invariants (approvals never folded, cap 5, exact conservation), " +
    "wizard validation/mode transitions, and MyGo reactive cleanliness",
  maxSteps: 14,
  bug: "corrupt_fold",
  hosts: { uiHost },
  state: () => ({ wizardOpen: false, mode: "blank", prevSubmitted: 0 }),
  choices(w): Choice<Act>[] {
    const out: Choice<Act>[] = [
      choice<Act>({ op: "check_needs_you_fold", approvalCount: 0, itemCount: 8, expanded: false }, 2),
      choice<Act>({ op: "check_needs_you_fold", approvalCount: 3, itemCount: 7, expanded: false }, 2),
      choice<Act>({ op: "check_needs_you_fold", approvalCount: 7, itemCount: 4, expanded: false }, 2),
      choice<Act>({ op: "check_needs_you_fold", approvalCount: 2, itemCount: 6, expanded: true }, 2),
      choice<Act>({ op: "check_needs_you_fold", approvalCount: 0, itemCount: 0, expanded: false }, 1),
    ];
    if (!w.state.wizardOpen) {
      out.push(choice<Act>({ op: "open_wizard" }, 2));
    } else {
      out.push(
        choice<Act>({ op: "wizard_switch_mode", mode: "blank" }, 1),
        choice<Act>({ op: "wizard_switch_mode", mode: "template" }, 2),
        choice<Act>({ op: "wizard_switch_mode", mode: "import" }, 1),
        choice<Act>({ op: "wizard_submit" }, 2),
        choice<Act>({ op: "close_wizard" }, 1),
      );
    }
    return out;
  },
  act(w, a) {
    w.hosts.uiHost.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    assert(r.ok, "ui-op-ok", `${sent.action.op} failed: ${r.error ?? "unknown"}`);
    assert(
      r.untrackedCount === 0 && r.ownedWritesCount === 0 && r.staticEffectsCount === 0,
      "ui-reactive-clean",
      `reactive violation: untracked=${r.untrackedCount} owned=${r.ownedWritesCount} static=${r.staticEffectsCount}`,
    );
    switch (sent.action.op) {
      case "open_wizard":
        w.state.wizardOpen = true;
        w.state.mode = "blank";
        break;
      case "close_wizard":
        w.state.wizardOpen = false;
        w.state.mode = "blank";
        break;
      case "wizard_switch_mode":
        w.state.mode = sent.action.mode;
        break;
      case "wizard_submit":
        if (w.state.mode === "blank") {
          assert(
            r.validationVisible && r.submittedCount === w.state.prevSubmitted,
            "blank-submit-blocked-by-validation",
            `expected validation error on empty name, got visible=${r.validationVisible} submitted=${r.submittedCount}`,
          );
        } else if (w.state.mode === "import") {
          assert(
            r.submittedCount === w.state.prevSubmitted,
            "empty-import-submit-disabled",
            `expected empty import submit blocked, got submitted=${r.submittedCount}`,
          );
        } else {
          assert(
            r.submittedCount === w.state.prevSubmitted + 1,
            "populated-submit-dispatches-create",
            `expected submit count ${w.state.prevSubmitted + 1}, got ${r.submittedCount}`,
          );
          w.state.prevSubmitted = r.submittedCount;
        }
        break;
      case "check_needs_you_fold": {
        const total = sent.action.approvalCount + sent.action.itemCount;
        assert(
          r.foldApprovalsVisible === sent.action.approvalCount,
          "approvals-never-folded",
          `expected all ${sent.action.approvalCount} approvals visible, got ${r.foldApprovalsVisible}`,
        );
        assert(
          r.foldVisible + r.foldHidden === total,
          "fold-conserves-total",
          `visible(${r.foldVisible}) + hidden(${r.foldHidden}) != total(${total})`,
        );
        if (sent.action.expanded) {
          assert(r.foldHidden === 0, "expanded-hides-nothing", `hidden=${r.foldHidden}`);
        } else if (sent.action.approvalCount <= 5) {
          assert(
            r.foldVisible <= 5,
            "collapsed-respects-cap-5",
            `visible=${r.foldVisible} > 5 with approvals=${sent.action.approvalCount}`,
          );
        }
        break;
      }
    }
  },
  check(w) {
    assert(w.snapshots.uiHost.botsMounted, "bots-module-remains-mounted", "Bots module lost mounted context");
  },
});

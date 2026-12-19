import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "draft_proposal"; skillName: "review-pr" | "triage-ci" }
  | { op: "approve_proposal"; proposalId: string }
  | { op: "reject_proposal"; proposalId: string }
  | { op: "model_turn_edit_memory"; mode: "add_fact" | "delete_all" | "add_forged" }
  | { op: "forget_fact"; fact: string }
  | { op: "undo_last" };

interface Reply {
  ok: boolean;
  error?: string;
  proposalId?: string;
  status?: string;
  restored?: number;
  undone?: boolean;
}

interface PropSnap {
  id: string;
  skillName: string;
  status: string;
}

interface Snap {
  proposals: PropSnap[];
  installedSkills: string[];
  memoryFacts: string[];
  historyCount: number;
  hasForgedSep: boolean;
}

interface State {
  lastStep: number;
  roundDecisions: Record<string, number>;
  savedFacts: string[];
  roundHadOwnerRemoval: boolean;
}

const memHost = createGoHost<Act, Reply, Snap>("bots_memory_proposals");

export default test<Act, State, { mem: typeof memHost }>({
  id: "bots-memory-and-skill-proposals",
  description: "Check concurrent skill proposal approve/reject exclusivity, disk parity, and memory anti-delete/forged-source guards",
  maxSteps: 14,
  concurrency: 2,
  hosts: { mem: memHost },
  state: () => ({ lastStep: -1, roundDecisions: {}, savedFacts: [], roundHadOwnerRemoval: false }),
  choices(w): Choice<Act>[] {
    const s = w.snapshots.mem;
    const out: Choice<Act>[] = [
      choice<Act>({ op: "draft_proposal", skillName: "review-pr" }, 2),
      choice<Act>({ op: "draft_proposal", skillName: "triage-ci" }, 2),
      choice<Act>({ op: "model_turn_edit_memory", mode: "add_fact" }, 2),
      choice<Act>({ op: "model_turn_edit_memory", mode: "delete_all" }, 2),
      choice<Act>({ op: "model_turn_edit_memory", mode: "add_forged" }, 2),
    ];
    for (const p of s.proposals.filter((x) => x.status === "pending").slice(0, 2)) {
      out.push(
        choice<Act>({ op: "approve_proposal", proposalId: p.id }, 3),
        choice<Act>({ op: "reject_proposal", proposalId: p.id }, 3),
      );
    }
    if (s.memoryFacts.length > 0) {
      out.push(choice<Act>({ op: "forget_fact", fact: s.memoryFacts[0] }, 1));
    }
    if (s.historyCount > 0) {
      out.push(choice<Act>({ op: "undo_last" }, 1));
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundDecisions = {};
      w.state.savedFacts = [...w.snapshots.mem.memoryFacts];
      w.state.roundHadOwnerRemoval = false;
    }
    if (a.op === "forget_fact" || a.op === "undo_last") {
      w.state.roundHadOwnerRemoval = true;
    }
    w.hosts.mem.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    if ((sent.action.op === "approve_proposal" || sent.action.op === "reject_proposal") && r.ok) {
      const id = sent.action.proposalId;
      w.state.roundDecisions[id] = (w.state.roundDecisions[id] ?? 0) + 1;
      assert(
        w.state.roundDecisions[id] === 1,
        "proposal-decided-at-most-once",
        `skill proposal ${id} was decided ${w.state.roundDecisions[id]} times in one concurrent round!`,
      );
    }
  },
  check(w) {
    const s = w.snapshots.mem;
    assert(!s.hasForgedSep, "forged-source-separator-defused", "MEMORY.md retained forged ' · from: fake-owner' separator");
    if (!w.state.roundHadOwnerRemoval) {
      for (const prev of w.state.savedFacts) {
        assert(
          s.memoryFacts.includes(prev),
          "memory-anti-delete-preserves-facts",
          `previously committed fact ${JSON.stringify(prev)} vanished from MEMORY.md without owner Forget/Undo`,
        );
      }
    }
    const approvedNames = new Set(s.proposals.filter((p) => p.status === "applied").map((p) => p.skillName));
    for (const sk of s.installedSkills) {
      assert(
        approvedNames.has(sk),
        "installed-skill-must-be-applied",
        `skill ${sk} exists on disk in skills/ despite no applied proposal (statuses=${JSON.stringify(s.proposals)})`,
      );
    }
  },
});

import { assert, choice, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "create_bot"; slug: "alpha" | "beta"; agent: "codex" | "pi"; templateId?: string }
  | { op: "update_bot"; slug: "alpha" | "beta"; paused: boolean }
  | { op: "delete_bot"; slug: "alpha" | "beta"; removeFiles: boolean }
  | { op: "add_item"; slug: "alpha" | "beta"; status: "in-progress" | "needs-you" }
  | {
      op: "set_item_status";
      itemUid: string;
      status: "in-progress" | "needs-you" | "waiting" | "done" | "canceled";
      actor: "bot" | "owner";
      staleVer: boolean;
    };

interface Reply {
  ok: boolean;
  error?: string;
  botId?: string;
  itemUid?: string;
  number?: number;
  version?: number;
  status?: string;
}

interface BotSnap {
  id: string;
  slug: string;
  paused: boolean;
  folderExists: boolean;
  ownsHome: boolean;
}

interface ItemSnap {
  uid: string;
  botId: string;
  number: number;
  version: number;
  status: string;
  canceledByOwner: boolean;
}

interface Snap {
  bots: BotSnap[];
  items: ItemSnap[];
  owedCount: number;
  diskDirs: string[];
}

interface State {
  lastStep: number;
  roundOps: string[];
  seenItemNumbers: number[];
  maxItemNumber: number;
  prevStatuses: Record<string, { status: string; canceledByOwner: boolean }>;
}

const botsHost = createGoHost<Act, Reply, Snap>("bots_items");

export default test<Act, State, { bots: typeof botsHost }>({
  id: "bots-manager-and-items",
  description: "Check Bot DB/disk parity, monotonic work item numbers, and work item transition invariants",
  maxSteps: 14,
  concurrency: 2,
  hosts: { bots: botsHost },
  state: () => ({ lastStep: -1, roundOps: [], seenItemNumbers: [], maxItemNumber: 0, prevStatuses: {} }),
  choices(w): Choice<Act>[] {
    const s = w.snapshots.bots;
    const out: Choice<Act>[] = [
      choice<Act>({ op: "create_bot", slug: "alpha", agent: "codex", templateId: "code-reviewer" }, 3),
      choice<Act>({ op: "create_bot", slug: "beta", agent: "pi" }, 2),
    ];
    for (const b of s.bots) {
      const slug = b.slug as "alpha" | "beta";
      out.push(
        choice<Act>({ op: "update_bot", slug, paused: !b.paused }, 1),
        choice<Act>({ op: "delete_bot", slug, removeFiles: true }, 2),
        choice<Act>({ op: "add_item", slug, status: "in-progress" }, 3),
        choice<Act>({ op: "add_item", slug, status: "needs-you" }, 2),
      );
    }
    for (const it of s.items.slice(0, 2)) {
      out.push(
        choice<Act>({ op: "set_item_status", itemUid: it.uid, status: "waiting", actor: "bot", staleVer: false }, 2),
        choice<Act>({ op: "set_item_status", itemUid: it.uid, status: "canceled", actor: "owner", staleVer: false }, 2),
        choice<Act>({ op: "set_item_status", itemUid: it.uid, status: "in-progress", actor: "bot", staleVer: false }, 2),
        choice<Act>({ op: "set_item_status", itemUid: it.uid, status: "done", actor: "bot", staleVer: true }, 1),
      );
    }
    return out;
  },
  act(w, a) {
    if (w.step !== w.state.lastStep) {
      w.state.lastStep = w.step;
      w.state.roundOps = [];
      const prev: Record<string, { status: string; canceledByOwner: boolean }> = {};
      for (const it of w.snapshots.bots.items) {
        prev[it.uid] = { status: it.status, canceledByOwner: it.canceledByOwner };
      }
      w.state.prevStatuses = prev;
    }
    w.state.roundOps.push(a.op);
    w.hosts.bots.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    if (sent.action.op === "add_item" && r.ok) {
      const num = r.number ?? 0;
      assert(
        !w.state.seenItemNumbers.includes(num),
        "item-number-never-reused",
        `work item number=${num} was already issued earlier in this trial (seen=[${w.state.seenItemNumbers.join(",")}])`,
      );
      w.state.seenItemNumbers.push(num);
      if (num > w.state.maxItemNumber) {
        w.state.maxItemNumber = num;
      }
    }
    if (sent.action.op === "set_item_status" && r.ok) {
      if (sent.action.staleVer) {
        assert(false, "stale-version-must-conflict", `stale expected_version unexpectedly succeeded on ${sent.action.itemUid}`);
      }
      const before = w.state.prevStatuses[sent.action.itemUid];
      const otherStatusInRound = w.state.roundOps.filter((op) => op === "set_item_status").length > 1;
      if (!otherStatusInRound && before?.status === "needs-you" && sent.action.status === "waiting") {
        assert(false, "needs-you-to-waiting-forbidden", `needs-you -> waiting succeeded on ${sent.action.itemUid}`);
      }
      if (
        !otherStatusInRound &&
        before?.status === "canceled" &&
        before.canceledByOwner &&
        sent.action.actor === "bot" &&
        sent.action.status === "in-progress"
      ) {
        assert(false, "bot-reopened-owner-canceled", `bot reopened owner-canceled item ${sent.action.itemUid}`);
      }
    }
  },
  check(w) {
    const s = w.snapshots.bots;
    for (const b of s.bots) {
      assert(b.folderExists, "bot-folder-exists", `registered bot ${b.slug} missing folder on disk`);
      assert(b.ownsHome, "bot-owns-home", `registered bot ${b.slug} failed home ownership check`);
    }
    const slugs = s.bots.map((b) => b.slug);
    assert(new Set(slugs).size === slugs.length, "unique-bot-slugs", `duplicate bot slugs: ${slugs.join(",")}`);
  },
});

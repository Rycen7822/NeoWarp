import type { AgentProtocolTier } from "../../../packages/plugin-sdk/src/index.ts";
import type {
  AgentEvent,
  AgentEventKind,
  AgentProviderId,
  AgentToolChangePayload,
  ToolChangeRecord,
} from "./types.ts";

/** Matches internal/domain/session.go MaxDiffBytes (64 KiB). */
export const MAX_TOOL_DIFF_BYTES = 64 * 1024;

export function buildToolChangeRecord(opts: {
  readonly path: string;
  readonly diff: string;
  readonly toolName: string;
  readonly toolCallId?: string;
}): ToolChangeRecord | undefined {
  const path = opts.path.trim();
  if (path.length === 0) {
    return undefined;
  }
  let additions = 0;
  let deletions = 0;
  for (const line of opts.diff.split("\n")) {
    if (line.startsWith("+") && !line.startsWith("+++")) {
      additions += 1;
    } else if (line.startsWith("-") && !line.startsWith("---")) {
      deletions += 1;
    }
  }
  if (additions + deletions === 0) {
    return undefined;
  }

  let diff = opts.diff;
  let truncated = false;
  if (Buffer.byteLength(diff, "utf8") > MAX_TOOL_DIFF_BYTES) {
    truncated = true;
    const rawBuf = Buffer.from(diff, "utf8").subarray(0, MAX_TOOL_DIFF_BYTES);
    const sliced = rawBuf.toString("utf8");
    const lastNl = sliced.lastIndexOf("\n");
    diff = lastNl >= 0 ? sliced.slice(0, lastNl + 1) : sliced;
  }

  const record: {
    path: string;
    diff: string;
    additions: number;
    deletions: number;
    truncated: boolean;
    toolName: string;
    toolCallId?: string;
  } = {
    path,
    diff,
    additions,
    deletions,
    truncated,
    toolName: opts.toolName,
  };
  if (opts.toolCallId !== undefined && opts.toolCallId.length > 0) {
    record.toolCallId = opts.toolCallId;
  }
  return record;
}

/**
 * Creates a strictly tagged tool-change payload. Tool-change events are ALWAYS
 * emitted separately from Git worktree truth (`gitWorktreeTruth: false`).
 */
export function createToolChangePayload(change: ToolChangeRecord): AgentToolChangePayload {
  return {
    source: "agent_tool_observation",
    gitWorktreeTruth: false,
    change,
  };
}

/**
 * Parses Codex `apply_patch` unified patch bodies into bounded ToolChangeRecords.
 */
export function parseCodexApplyPatch(
  patchBody: string,
  toolCallId?: string,
): readonly ToolChangeRecord[] {
  const results: ToolChangeRecord[] = [];
  let curPath = "";
  let lines: string[] = [];

  const flush = (): void => {
    if (curPath.length === 0) {
      return;
    }
    const opts: { path: string; diff: string; toolName: string; toolCallId?: string } = {
      path: curPath,
      diff: `${lines.join("\n")}\n`,
      toolName: "apply_patch",
    };
    if (toolCallId !== undefined) {
      opts.toolCallId = toolCallId;
    }
    const rec = buildToolChangeRecord(opts);
    if (rec !== undefined) {
      results.push(rec);
    }
    curPath = "";
    lines = [];
  };

  for (const rawLine of patchBody.split(/\r?\n/)) {
    if (rawLine.startsWith("*** ")) {
      if (rawLine.startsWith("*** Move to: ")) {
        curPath = rawLine.slice("*** Move to: ".length).trim();
        continue;
      }
      flush();
      if (rawLine.startsWith("*** Update File: ")) {
        curPath = rawLine.slice("*** Update File: ".length).trim();
      } else if (rawLine.startsWith("*** Add File: ")) {
        curPath = rawLine.slice("*** Add File: ".length).trim();
      }
    } else if (curPath.length > 0) {
      lines.push(rawLine);
    }
  }
  flush();
  return results;
}

/**
 * Builds a unified replacement diff from oldText/newText tool arguments
 * (used by Claude Edit/MultiEdit, Pi edit, and Hermes structured edit tools).
 */
export function buildReplacementToolChange(opts: {
  readonly path: string;
  readonly oldText: string;
  readonly newText: string;
  readonly toolName: string;
  readonly toolCallId?: string;
}): ToolChangeRecord | undefined {
  if (opts.oldText === opts.newText) {
    return undefined;
  }
  const diffLines: string[] = ["@@ replacement @@"];
  for (const line of opts.oldText.split(/\r?\n/)) {
    diffLines.push(`-${line}`);
  }
  for (const line of opts.newText.split(/\r?\n/)) {
    diffLines.push(`+${line}`);
  }
  const args: { path: string; diff: string; toolName: string; toolCallId?: string } = {
    path: opts.path,
    diff: `${diffLines.join("\n")}\n`,
    toolName: opts.toolName,
  };
  if (opts.toolCallId !== undefined) {
    args.toolCallId = opts.toolCallId;
  }
  return buildToolChangeRecord(args);
}

/**
 * Dedicated per-session stream of structured agent events and separated
 * tool-change observations (never merged with Git worktree status/diffs).
 */
export class SessionEventStream {
  readonly adapterId: string;
  readonly provider: AgentProviderId;
  readonly sessionId: string;
  readonly protocolTier: AgentProtocolTier;

  private seq = 0;
  private readonly toolObservations: ToolChangeRecord[] = [];
  private readonly now: () => number;

  constructor(opts: {
    readonly adapterId: string;
    readonly provider: AgentProviderId;
    readonly sessionId: string;
    readonly protocolTier: AgentProtocolTier;
    readonly now?: () => number;
  }) {
    this.adapterId = opts.adapterId;
    this.provider = opts.provider;
    this.sessionId = opts.sessionId;
    this.protocolTier = opts.protocolTier;
    this.now = opts.now ?? (() => Date.now());
  }

  get observations(): readonly ToolChangeRecord[] {
    return this.toolObservations;
  }

  emit(kind: AgentEventKind, payload: Readonly<Record<string, unknown>>): AgentEvent {
    const event: AgentEvent = {
      adapterId: this.adapterId,
      provider: this.provider,
      sessionId: this.sessionId,
      seq: this.seq,
      timestampMs: this.now(),
      protocolTier: this.protocolTier,
      kind,
      payload,
    };
    this.seq += 1;
    return event;
  }

  emitToolChange(change: ToolChangeRecord): AgentEvent {
    this.toolObservations.push(change);
    const payload = createToolChangePayload(change);
    return this.emit("tool_change", {
      source: payload.source,
      gitWorktreeTruth: payload.gitWorktreeTruth,
      change: payload.change,
    });
  }
}

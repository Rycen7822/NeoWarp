export const DEFAULT_MAX_ITERATIONS = 5;
export const HARD_MAX_ITERATIONS = 20;
export const DEFAULT_MAX_EVIDENCE_BYTES = 16 * 1024;
export const DEFAULT_MAX_EXCERPT_BYTES = 4 * 1024;

export interface VerificationCommand {
  readonly name: string;
  readonly argv: readonly string[];
  readonly cwd?: string;
  readonly timeoutMs?: number;
}

export interface CommandExecResult {
  readonly exitCode: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly durationMs: number;
  readonly timedOut?: boolean;
}

export type CommandRunner = (
  cmd: VerificationCommand,
  signal: AbortSignal,
) => Promise<CommandExecResult>;

export interface CommandCheckEvidence {
  readonly name: string;
  readonly argv: readonly string[];
  readonly exitCode: number;
  readonly passed: boolean;
  readonly timedOut: boolean;
  readonly durationMs: number;
  readonly stderrExcerpt: string;
  readonly stdoutExcerpt: string;
  readonly truncated: boolean;
}

/**
 * Bounded failure-evidence context passed into the next retry iteration.
 * Keeps total UTF-8 size strictly bounded while preserving failing command
 * exit codes and output tails.
 */
export interface FailureEvidence {
  readonly iteration: number;
  readonly failedChecks: readonly CommandCheckEvidence[];
  readonly summary: string;
  readonly totalBytes: number;
  readonly truncated: boolean;
}

export interface AgentTurnInput {
  readonly sessionId: string;
  readonly goal: string;
  readonly workspaceRoot: string;
  readonly iteration: number;
  readonly maxIterations: number;
  readonly previousFailure?: FailureEvidence;
}

export interface AgentTurnOutput {
  readonly summary: string;
  readonly changedFiles: readonly string[];
  readonly markdownDelta?: string;
}

export type AgentTurnExecutor = (
  input: AgentTurnInput,
  signal: AbortSignal,
) => Promise<AgentTurnOutput>;

export interface IterationRecord {
  readonly iteration: number;
  readonly turnSummary: string;
  readonly changedFiles: readonly string[];
  readonly checks: readonly CommandCheckEvidence[];
  readonly allPassed: boolean;
  readonly failureEvidence?: FailureEvidence;
}

export type VerificationLoopStatus = "succeeded" | "failed" | "cancelled";

export interface VerificationLoopResult {
  readonly sessionId: string;
  readonly status: VerificationLoopStatus;
  readonly iterations: readonly IterationRecord[];
  readonly finalFailure?: FailureEvidence;
}

export interface VerificationLoopCallbacks {
  readonly onMarkdownChunk?: (chunk: string) => void;
  readonly onIterationComplete?: (record: IterationRecord, totalIterations: number) => Promise<void> | void;
}

export interface VerificationLoopOptions {
  readonly sessionId: string;
  readonly goal: string;
  readonly workspaceRoot: string;
  readonly commands: readonly VerificationCommand[];
  readonly maxIterations?: number;
  readonly maxEvidenceBytes?: number;
  readonly maxExcerptBytes?: number;
  readonly executeTurn: AgentTurnExecutor;
  readonly runCommand: CommandRunner;
  readonly signal?: AbortSignal;
  readonly callbacks?: VerificationLoopCallbacks;
}

/**
 * Truncates UTF-8 text keeping the tail (where compiler/test failure summaries
 * appear) so byte length never exceeds maxBytes.
 */
export function truncateTailUtf8(text: string, maxBytes: number): {
  readonly text: string;
  readonly truncated: boolean;
} {
  if (maxBytes <= 0) {
    return { text: "", truncated: text.length > 0 };
  }
  const buf = Buffer.from(text, "utf8");
  if (buf.length <= maxBytes) {
    return { text, truncated: false };
  }
  const marker = "...[truncated]\n";
  const markerBytes = Buffer.byteLength(marker, "utf8");
  if (maxBytes <= markerBytes) {
    return { text: buf.subarray(buf.length - maxBytes).toString("utf8"), truncated: true };
  }
  const keepBytes = maxBytes - markerBytes;
  let start = buf.length - keepBytes;
  // Advance past UTF-8 continuation bytes (10xxxxxx) so we never split a codepoint.
  while (start < buf.length && (buf[start]! & 0xc0) === 0x80) {
    start += 1;
  }
  return {
    text: `${marker}${buf.subarray(start).toString("utf8")}`,
    truncated: true,
  };
}

/**
 * Builds bounded FailureEvidence from failing verification commands so retry
 * prompts remain compact and deterministic.
 */
export function buildFailureEvidence(
  iteration: number,
  checks: readonly CommandCheckEvidence[],
  maxEvidenceBytes = DEFAULT_MAX_EVIDENCE_BYTES,
): FailureEvidence {
  const failed = checks.filter((c) => !c.passed);
  const summaryParts = failed.map(
    (c) => `${c.name} exited with code ${c.exitCode}${c.timedOut ? " (timeout)" : ""}`,
  );
  const summary =
    summaryParts.length > 0
      ? `Iteration ${iteration} verification failed: ${summaryParts.join("; ")}`
      : `Iteration ${iteration} verification failed`;

  const bounded: CommandCheckEvidence[] = [];
  let usedBytes = Buffer.byteLength(summary, "utf8");
  let truncated = failed.some((c) => c.truncated);

  for (const check of failed) {
    const headerCost = Buffer.byteLength(`${check.name}:${check.argv.join(" ")}:${check.exitCode}`, "utf8");
    const remaining = Math.max(0, maxEvidenceBytes - usedBytes - headerCost);
    if (remaining === 0 && bounded.length > 0) {
      truncated = true;
      break;
    }
    const stderrBudget = Math.floor(remaining * 0.7);
    const stdoutBudget = Math.max(0, remaining - stderrBudget);
    const stderrSlice = truncateTailUtf8(check.stderrExcerpt, stderrBudget);
    const stdoutSlice = truncateTailUtf8(check.stdoutExcerpt, stdoutBudget);
    const checkTruncated = check.truncated || stderrSlice.truncated || stdoutSlice.truncated;
    if (checkTruncated) {
      truncated = true;
    }
    const entry: CommandCheckEvidence = {
      name: check.name,
      argv: check.argv,
      exitCode: check.exitCode,
      passed: false,
      timedOut: check.timedOut,
      durationMs: check.durationMs,
      stderrExcerpt: stderrSlice.text,
      stdoutExcerpt: stdoutSlice.text,
      truncated: checkTruncated,
    };
    bounded.push(entry);
    usedBytes +=
      headerCost +
      Buffer.byteLength(entry.stderrExcerpt, "utf8") +
      Buffer.byteLength(entry.stdoutExcerpt, "utf8");
  }

  return {
    iteration,
    failedChecks: bounded,
    summary,
    totalBytes: usedBytes,
    truncated,
  };
}

/**
 * Executes the single-agent coding + objective verification loop.
 * Progression is driven strictly by real build/test command exit codes.
 */
export async function runVerificationLoop(
  options: VerificationLoopOptions,
): Promise<VerificationLoopResult> {
  if (options.commands.length === 0) {
    throw new RangeError("verification loop requires at least one verification command");
  }
  const rawMax = options.maxIterations ?? DEFAULT_MAX_ITERATIONS;
  const maxIterations = Math.min(Math.max(1, Math.floor(rawMax)), HARD_MAX_ITERATIONS);
  const maxEvidenceBytes = options.maxEvidenceBytes ?? DEFAULT_MAX_EVIDENCE_BYTES;
  const maxExcerptBytes = options.maxExcerptBytes ?? DEFAULT_MAX_EXCERPT_BYTES;
  const controller = new AbortController();
  const externalSignal = options.signal;
  const onExternalAbort = () => controller.abort(externalSignal?.reason);
  if (externalSignal !== undefined) {
    if (externalSignal.aborted) {
      controller.abort(externalSignal.reason);
    } else {
      externalSignal.addEventListener("abort", onExternalAbort, { once: true });
    }
  }

  const iterations: IterationRecord[] = [];
  let previousFailure: FailureEvidence | undefined;

  try {
    for (let iter = 1; iter <= maxIterations; iter += 1) {
      if (controller.signal.aborted) {
        return {
          sessionId: options.sessionId,
          status: "cancelled",
          iterations,
          ...(previousFailure !== undefined ? { finalFailure: previousFailure } : {}),
        };
      }

      options.callbacks?.onMarkdownChunk?.(
        `\n### Iteration ${iter}/${maxIterations}\n`,
      );

      const turnInput: AgentTurnInput = {
        sessionId: options.sessionId,
        goal: options.goal,
        workspaceRoot: options.workspaceRoot,
        iteration: iter,
        maxIterations,
        ...(previousFailure !== undefined ? { previousFailure } : {}),
      };
      const turn = await options.executeTurn(turnInput, controller.signal);

      if (controller.signal.aborted) {
        return {
          sessionId: options.sessionId,
          status: "cancelled",
          iterations,
          ...(previousFailure !== undefined ? { finalFailure: previousFailure } : {}),
        };
      }

      if (turn.markdownDelta !== undefined && turn.markdownDelta.length > 0) {
        options.callbacks?.onMarkdownChunk?.(`${turn.markdownDelta}\n`);
      } else {
        options.callbacks?.onMarkdownChunk?.(`- Change: ${turn.summary}\n`);
      }

      const checks: CommandCheckEvidence[] = [];
      let allPassed = true;

      for (const cmd of options.commands) {
        if (controller.signal.aborted) {
          return {
            sessionId: options.sessionId,
            status: "cancelled",
            iterations,
            ...(previousFailure !== undefined ? { finalFailure: previousFailure } : {}),
          };
        }
        const res = await options.runCommand(cmd, controller.signal);
        const timedOut = res.timedOut === true;
        // Objective truth: exit code 0 and not timed out.
        const passed = res.exitCode === 0 && !timedOut;
        if (!passed) {
          allPassed = false;
        }
        const stderrSlice = truncateTailUtf8(res.stderr, maxExcerptBytes);
        const stdoutSlice = truncateTailUtf8(res.stdout, maxExcerptBytes);
        checks.push({
          name: cmd.name,
          argv: cmd.argv,
          exitCode: res.exitCode,
          passed,
          timedOut,
          durationMs: res.durationMs,
          stderrExcerpt: stderrSlice.text,
          stdoutExcerpt: stdoutSlice.text,
          truncated: stderrSlice.truncated || stdoutSlice.truncated,
        });
        options.callbacks?.onMarkdownChunk?.(
          `- Verify \`${cmd.name}\`: ${passed ? "PASS" : "FAIL"} (exit=${res.exitCode}, ${res.durationMs}ms)\n`,
        );
      }

      const failureEvidence = allPassed
        ? undefined
        : buildFailureEvidence(iter, checks, maxEvidenceBytes);

      const record: IterationRecord = {
        iteration: iter,
        turnSummary: turn.summary,
        changedFiles: turn.changedFiles,
        checks,
        allPassed,
        ...(failureEvidence !== undefined ? { failureEvidence } : {}),
      };
      iterations.push(record);
      await options.callbacks?.onIterationComplete?.(record, maxIterations);

      if (allPassed) {
        options.callbacks?.onMarkdownChunk?.(`\nVerification succeeded on iteration ${iter}.\n`);
        return {
          sessionId: options.sessionId,
          status: "succeeded",
          iterations,
        };
      }

      previousFailure = failureEvidence;
    }

    return {
      sessionId: options.sessionId,
      status: "failed",
      iterations,
      ...(previousFailure !== undefined ? { finalFailure: previousFailure } : {}),
    };
  } finally {
    if (externalSignal !== undefined) {
      externalSignal.removeEventListener("abort", onExternalAbort);
    }
  }
}

import {
  isTerminalSlurmState,
  slurmStateToRunnerState,
  type RunnerJobState,
  type SlurmJobStatus,
} from "./slurm.ts";

export interface ProcessIdentity {
  readonly pid: number;
  readonly startTime: number;
}

export function sameProcessIdentity(a: ProcessIdentity, b: ProcessIdentity): boolean {
  return a.pid > 0 && a.startTime > 0 && a.pid === b.pid && a.startTime === b.startTime;
}

export function isTerminalRunnerState(state: RunnerJobState): boolean {
  return (
    state === "exited" ||
    state === "failed" ||
    state === "cancelled" ||
    state === "lost"
  );
}

export interface JournalRecord {
  readonly jobId: string;
  readonly operationId: string;
  readonly fenceToken: number;
  readonly remoteJobId?: string;
  readonly pid?: number;
  readonly processStartTime?: number;
  readonly startedAt?: string;
  readonly exitCode?: number;
  readonly state: RunnerJobState;
}

export type ReconcileAction =
  | "noop"
  | "advance_state"
  | "mark_lost"
  | "fence_conflict"
  | "terminal_mismatch";

export interface ReconcileEntry {
  readonly jobId: string;
  readonly localRecord?: JournalRecord;
  readonly remoteRecord?: JournalRecord;
  readonly clusterStatus?: SlurmJobStatus;
  readonly action: ReconcileAction;
  readonly mergedRecord?: JournalRecord;
  readonly reason: string;
}

export interface ReconcileReport {
  readonly reconciledAt: string;
  readonly entries: readonly ReconcileEntry[];
  readonly hasConflicts: boolean;
}

export interface AmbiguousDisconnectDecision {
  readonly disposition: "outcome_unknown";
  readonly shouldBlindRetry: false;
  readonly requiresReconcile: true;
  readonly markedLostJobIds: readonly string[];
  readonly cause: string;
}

function recordIdentity(rec: JournalRecord): ProcessIdentity {
  return {
    pid: rec.pid ?? 0,
    startTime: rec.processStartTime ?? 0,
  };
}

function withState(rec: JournalRecord, state: RunnerJobState, exitCode?: number): JournalRecord {
  const next: {
    jobId: string;
    operationId: string;
    fenceToken: number;
    remoteJobId?: string;
    pid?: number;
    processStartTime?: number;
    startedAt?: string;
    exitCode?: number;
    state: RunnerJobState;
  } = {
    jobId: rec.jobId,
    operationId: rec.operationId,
    fenceToken: rec.fenceToken,
    state,
  };
  if (rec.remoteJobId !== undefined) {
    next.remoteJobId = rec.remoteJobId;
  }
  if (rec.pid !== undefined) {
    next.pid = rec.pid;
  }
  if (rec.processStartTime !== undefined) {
    next.processStartTime = rec.processStartTime;
  }
  if (rec.startedAt !== undefined) {
    next.startedAt = rec.startedAt;
  }
  if (state === "exited" && exitCode !== undefined) {
    next.exitCode = exitCode;
  }
  return next;
}

/**
 * In-memory idempotent operation journal and deterministic reconciler for
 * Slurm / remote cluster jobs. Matches jobId, operationId, fenceToken,
 * pid + processStartTime, never regresses terminal states, prevents PID reuse
 * false-positives, and never blindly retries ambiguous disconnects.
 */
export class ClusterJobJournal {
  private readonly byJob = new Map<string, JournalRecord>();
  private readonly byOperation = new Map<string, string>();

  get(jobId: string): JournalRecord | undefined {
    return this.byJob.get(jobId);
  }

  getByOperationId(operationId: string): JournalRecord | undefined {
    const jobId = this.byOperation.get(operationId);
    return jobId === undefined ? undefined : this.byJob.get(jobId);
  }

  list(): readonly JournalRecord[] {
    return [...this.byJob.values()].sort((a, b) => a.jobId.localeCompare(b.jobId));
  }

  listUnfinished(): readonly JournalRecord[] {
    return this.list().filter((rec) => !isTerminalRunnerState(rec.state));
  }

  upsert(rec: JournalRecord): void {
    const prev = this.byJob.get(rec.jobId);
    if (prev !== undefined) {
      if (isTerminalRunnerState(prev.state)) {
        throw new Error(`job "${rec.jobId}" already in terminal state "${prev.state}"`);
      }
      if (rec.fenceToken < prev.fenceToken) {
        throw new Error(
          `stale fence token for job "${rec.jobId}": ${rec.fenceToken} < ${prev.fenceToken}`,
        );
      }
      if (prev.operationId.length > 0 && rec.operationId.length > 0 && prev.operationId !== rec.operationId) {
        throw new Error(
          `operation_id mismatch for job "${rec.jobId}": "${prev.operationId}" != "${rec.operationId}"`,
        );
      }
    }
    this.byJob.set(rec.jobId, rec);
    if (rec.operationId.length > 0) {
      this.byOperation.set(rec.operationId, rec.jobId);
    }
  }

  reconcile(
    remoteRecords: readonly JournalRecord[],
    clusterStatuses: Readonly<Record<string, SlurmJobStatus>>,
    reconciledAt: string,
  ): ReconcileReport {
    const remoteById = new Map<string, JournalRecord>();
    for (const r of remoteRecords) {
      remoteById.set(r.jobId, r);
    }

    const jobIds = new Set<string>();
    for (const id of this.byJob.keys()) {
      jobIds.add(id);
    }
    for (const id of remoteById.keys()) {
      jobIds.add(id);
    }
    for (const id of Object.keys(clusterStatuses)) {
      jobIds.add(id);
    }

    const sortedIds = [...jobIds].sort((a, b) => a.localeCompare(b));
    const entries: ReconcileEntry[] = [];
    let hasConflicts = false;

    for (const jobId of sortedIds) {
      const lRec = this.byJob.get(jobId);
      const rRec = remoteById.get(jobId);
      const cStat = clusterStatuses[jobId];

      let action: ReconcileAction;
      let mergedRecord: JournalRecord | undefined;
      let reason: string;

      if (lRec === undefined && rRec !== undefined) {
        action = "advance_state";
        mergedRecord = rRec;
        reason = "adopted remote journal record missing locally";
      } else if (lRec === undefined && rRec === undefined && cStat !== undefined) {
        action = "advance_state";
        const state = slurmStateToRunnerState(cStat.state);
        const adopted: {
          jobId: string;
          operationId: string;
          fenceToken: number;
          remoteJobId: string;
          startedAt?: string;
          exitCode?: number;
          state: RunnerJobState;
        } = {
          jobId,
          operationId: "",
          fenceToken: 1,
          remoteJobId: cStat.remoteJobId,
          state,
        };
        if (cStat.startedAt !== undefined) {
          adopted.startedAt = cStat.startedAt;
        }
        if (state === "exited" && cStat.exitCode !== undefined) {
          adopted.exitCode = cStat.exitCode;
        }
        mergedRecord = adopted;
        reason = "adopted cluster status missing locally";
      } else if (lRec !== undefined && isTerminalRunnerState(lRec.state)) {
        if (rRec !== undefined && rRec.state !== lRec.state) {
          action = "terminal_mismatch";
          reason = `local terminal state "${lRec.state}" disagrees with remote "${rRec.state}"`;
          hasConflicts = true;
        } else if (
          rRec === undefined &&
          cStat !== undefined &&
          isTerminalSlurmState(cStat.state) &&
          slurmStateToRunnerState(cStat.state) !== lRec.state
        ) {
          action = "terminal_mismatch";
          reason = `local terminal state "${lRec.state}" disagrees with cluster "${cStat.state}"`;
          hasConflicts = true;
        } else {
          action = "noop";
          reason = "local terminal state already finalized";
        }
      } else if (lRec !== undefined && rRec === undefined && cStat === undefined) {
        action = "mark_lost";
        mergedRecord = withState(lRec, "lost");
        reason = "unfinished local job absent from remote journal and cluster status";
      } else if (lRec !== undefined && rRec !== undefined) {
        if (rRec.fenceToken < lRec.fenceToken) {
          action = "fence_conflict";
          reason = `remote fence ${rRec.fenceToken} < local fence ${lRec.fenceToken}`;
          hasConflicts = true;
        } else if (
          lRec.operationId.length > 0 &&
          rRec.operationId.length > 0 &&
          lRec.operationId !== rRec.operationId
        ) {
          action = "fence_conflict";
          reason = `operation_id mismatch: local "${lRec.operationId}" != remote "${rRec.operationId}"`;
          hasConflicts = true;
        } else if (
          lRec.state === "running" &&
          rRec.state === "running" &&
          recordIdentity(lRec).startTime > 0 &&
          !sameProcessIdentity(recordIdentity(lRec), recordIdentity(rRec))
        ) {
          action = "mark_lost";
          mergedRecord = withState({ ...lRec, fenceToken: rRec.fenceToken }, "lost");
          reason = "running process identity (PID+StartTime) mismatch; marked lost";
          hasConflicts = true;
        } else if (
          rRec.state === lRec.state &&
          rRec.fenceToken === lRec.fenceToken &&
          sameProcessIdentity(recordIdentity(lRec), recordIdentity(rRec))
        ) {
          action = "noop";
          reason = "local and remote journal records match";
        } else {
          let nextRec = rRec;
          if (cStat !== undefined && isTerminalSlurmState(cStat.state) && !isTerminalRunnerState(nextRec.state)) {
            nextRec = withState(nextRec, slurmStateToRunnerState(cStat.state), cStat.exitCode);
          }
          action = "advance_state";
          mergedRecord = nextRec;
          reason = `advanced local state "${lRec.state}" -> "${nextRec.state}" from remote journal`;
        }
      } else if (lRec !== undefined && cStat !== undefined) {
        const nextState = slurmStateToRunnerState(cStat.state);
        if (nextState === "lost") {
          action = "mark_lost";
          mergedRecord = withState(lRec, "lost");
          reason = "cluster status unknown; marked lost";
        } else if (nextState === lRec.state) {
          action = "noop";
          reason = "cluster status matches local state";
        } else {
          action = "advance_state";
          mergedRecord = withState(lRec, nextState, cStat.exitCode);
          reason = `advanced local state "${lRec.state}" -> "${nextState}" from cluster status`;
        }
      } else {
        action = "noop";
        reason = "no records";
      }

      if ((action === "advance_state" || action === "mark_lost") && mergedRecord !== undefined) {
        this.byJob.set(mergedRecord.jobId, mergedRecord);
        if (mergedRecord.operationId.length > 0) {
          this.byOperation.set(mergedRecord.operationId, mergedRecord.jobId);
        }
      }

      const entry: {
        jobId: string;
        localRecord?: JournalRecord;
        remoteRecord?: JournalRecord;
        clusterStatus?: SlurmJobStatus;
        action: ReconcileAction;
        mergedRecord?: JournalRecord;
        reason: string;
      } = {
        jobId,
        action,
        reason,
      };
      if (lRec !== undefined) {
        entry.localRecord = lRec;
      }
      if (rRec !== undefined) {
        entry.remoteRecord = rRec;
      }
      if (cStat !== undefined) {
        entry.clusterStatus = cStat;
      }
      if (mergedRecord !== undefined) {
        entry.mergedRecord = mergedRecord;
      }
      entries.push(entry);
    }

    return { reconciledAt, entries, hasConflicts };
  }

  /**
   * Transitions an ambiguous transport disconnect to outcome_unknown rather than
   * blindly retrying potentially live cluster jobs.
   */
  handleAmbiguousDisconnect(
    cause: string,
    markLostOnUnreachable: boolean,
  ): AmbiguousDisconnectDecision {
    const markedLostJobIds: string[] = [];
    if (markLostOnUnreachable) {
      for (const rec of this.listUnfinished()) {
        const lost = withState(rec, "lost");
        this.byJob.set(lost.jobId, lost);
        markedLostJobIds.push(lost.jobId);
      }
    }
    return {
      disposition: "outcome_unknown",
      shouldBlindRetry: false,
      requiresReconcile: true,
      markedLostJobIds,
      cause,
    };
  }
}

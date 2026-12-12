import {
  assertCanCreateOperation,
  GitHubIntegrationError,
  validateOperationRecord,
  type DuplicateCheckRecord,
  type ExternalEntityRecord,
  type OperationKind,
  type OperationRecord,
  type OperationState,
} from "./types.ts";

export interface OperationLedger {
  getByIdempotencyKey(key: string): Promise<OperationRecord | undefined>;
  getByOperationId(operationId: string): Promise<OperationRecord | undefined>;
  ensurePending(input: {
    readonly operation_id: string;
    readonly idempotency_key: string;
    readonly kind: OperationKind;
    readonly repo: string;
    readonly head_commit_sha: string;
  }): Promise<OperationRecord>;
  recordDuplicateCheck(
    operationId: string,
    check: DuplicateCheckRecord,
  ): Promise<OperationRecord>;
  beginCreate(operationId: string): Promise<OperationRecord>;
  beginMutation(operationId: string): Promise<OperationRecord>;
  markResult(
    operationId: string,
    state: OperationState,
    externalId?: string,
    externalUrl?: string,
    errorMessage?: string,
  ): Promise<OperationRecord>;
  bindExternalEntity(entity: ExternalEntityRecord): Promise<void>;
  getExternalEntity(
    kind: ExternalEntityRecord["kind"],
    repo: string,
    externalId: string,
  ): Promise<ExternalEntityRecord | undefined>;
}

export class InMemoryOperationLedger implements OperationLedger {
  private readonly byOpId = new Map<string, OperationRecord>();
  private readonly byIdempotencyKey = new Map<string, string>();
  private readonly entities = new Map<string, ExternalEntityRecord>();
  private readonly nowFn: () => Date;

  constructor(nowFn: () => Date = () => new Date()) {
    this.nowFn = nowFn;
  }

  async getByIdempotencyKey(key: string): Promise<OperationRecord | undefined> {
    const opId = this.byIdempotencyKey.get(key);
    if (opId === undefined) {
      return undefined;
    }
    return this.byOpId.get(opId);
  }

  async getByOperationId(operationId: string): Promise<OperationRecord | undefined> {
    return this.byOpId.get(operationId);
  }

  async ensurePending(input: {
    readonly operation_id: string;
    readonly idempotency_key: string;
    readonly kind: OperationKind;
    readonly repo: string;
    readonly head_commit_sha: string;
  }): Promise<OperationRecord> {
    const existing = await this.getByIdempotencyKey(input.idempotency_key);
    if (existing !== undefined) {
      if (
        existing.kind !== input.kind ||
        existing.repo !== input.repo ||
        existing.head_commit_sha !== input.head_commit_sha
      ) {
        throw new GitHubIntegrationError(
          "ERR_INVALID_OPERATION",
          `idempotency key ${input.idempotency_key} bound to different target`,
        );
      }
      return existing;
    }

    const now = this.nowFn().toISOString();
    const record: OperationRecord = {
      operation_id: input.operation_id,
      idempotency_key: input.idempotency_key,
      kind: input.kind,
      repo: input.repo,
      head_commit_sha: input.head_commit_sha,
      state: "pending",
      duplicate_check: { checked: false },
      attempts: 0,
      created_at: now,
      updated_at: now,
    };
    validateOperationRecord(record);
    this.byOpId.set(record.operation_id, record);
    this.byIdempotencyKey.set(record.idempotency_key, record.operation_id);
    return record;
  }

  async recordDuplicateCheck(
    operationId: string,
    check: DuplicateCheckRecord,
  ): Promise<OperationRecord> {
    const existing = this.requireOp(operationId);
    if (existing.state === "in_flight") {
      throw new GitHubIntegrationError(
        "ERR_OPERATION_IN_FLIGHT",
        `operation ${operationId} is already in flight`,
      );
    }
    if (
      existing.state === "succeeded" ||
      (existing.external_id !== undefined && existing.external_id.trim() !== "")
    ) {
      throw new GitHubIntegrationError(
        "ERR_OPERATION_ALREADY_APPLIED",
        `operation ${operationId} is already applied`,
      );
    }
    const now = this.nowFn().toISOString();
    const matched =
      check.matched_external_id !== undefined && check.matched_external_id.trim().length > 0;
    const nextState: OperationState =
      existing.state === "outcome_unknown"
        ? "outcome_unknown"
        : check.checked && !matched
          ? "duplicate_checked"
          : existing.state;
    const updated: OperationRecord = {
      ...existing,
      state: nextState,
      duplicate_check: check,
      updated_at: now,
    };
    validateOperationRecord(updated);
    this.byOpId.set(operationId, updated);
    return updated;
  }

  async beginCreate(operationId: string): Promise<OperationRecord> {
    const existing = this.requireOp(operationId);
    assertCanCreateOperation(existing);
    const updated: OperationRecord = {
      ...existing,
      state: "in_flight",
      attempts: existing.attempts + 1,
      updated_at: this.nowFn().toISOString(),
    };
    this.byOpId.set(operationId, updated);
    return updated;
  }

  async beginMutation(operationId: string): Promise<OperationRecord> {
    const existing = this.requireOp(operationId);
    validateOperationRecord(existing);
    if (existing.state === "in_flight") {
      throw new GitHubIntegrationError(
        "ERR_OPERATION_IN_FLIGHT",
        `operation ${operationId} is already in flight`,
      );
    }
    if (existing.state === "outcome_unknown") {
      throw new GitHubIntegrationError(
        "ERR_OUTCOME_UNKNOWN_REQUIRES_RECONCILIATION",
        `operation ${operationId} requires reconciliation`,
      );
    }
    if (existing.state === "succeeded") {
      throw new GitHubIntegrationError(
        "ERR_OPERATION_ALREADY_APPLIED",
        `operation ${operationId} is already applied`,
      );
    }
    const updated: OperationRecord = {
      ...existing,
      state: "in_flight",
      attempts: existing.attempts + 1,
      updated_at: this.nowFn().toISOString(),
    };
    this.byOpId.set(operationId, updated);
    return updated;
  }

  async markResult(
    operationId: string,
    state: OperationState,
    externalId?: string,
    externalUrl?: string,
    errorMessage?: string,
  ): Promise<OperationRecord> {
    const existing = this.requireOp(operationId);
    const updated: OperationRecord = {
      ...existing,
      state,
      ...(externalId !== undefined ? { external_id: externalId } : {}),
      ...(externalUrl !== undefined ? { external_url: externalUrl } : {}),
      ...(errorMessage !== undefined ? { last_error: errorMessage } : {}),
      updated_at: this.nowFn().toISOString(),
    };
    validateOperationRecord(updated);
    this.byOpId.set(operationId, updated);
    return updated;
  }

  async bindExternalEntity(entity: ExternalEntityRecord): Promise<void> {
    const key = `${entity.kind}:${entity.repo}:${entity.external_id}`;
    this.entities.set(key, entity);
  }

  async getExternalEntity(
    kind: ExternalEntityRecord["kind"],
    repo: string,
    externalId: string,
  ): Promise<ExternalEntityRecord | undefined> {
    return this.entities.get(`${kind}:${repo}:${externalId}`);
  }

  private requireOp(operationId: string): OperationRecord {
    const existing = this.byOpId.get(operationId);
    if (existing === undefined) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_OPERATION",
        `unknown operation ${operationId}`,
      );
    }
    return existing;
  }
}

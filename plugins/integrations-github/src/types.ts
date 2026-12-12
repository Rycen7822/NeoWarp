export const HARD_MAX_AUTO_REWORK_ROUNDS = 10;

export type GitHubPRState = "open" | "closed" | "merged";

export type GitHubReviewState =
  | "approved"
  | "changes_requested"
  | "commented"
  | "dismissed"
  | "pending";

export type CheckStatus = "queued" | "in_progress" | "completed";

export type CheckConclusion =
  | ""
  | "success"
  | "failure"
  | "neutral"
  | "cancelled"
  | "skipped"
  | "timed_out"
  | "action_required"
  | "stale";

export type OperationKind =
  | "github.pr.create"
  | "github.pr.update"
  | "github.comment.create"
  | "github.review.submit"
  | "github.check.trigger"
  | "github.pr.merge";

export type OperationState =
  | "pending"
  | "duplicate_checked"
  | "in_flight"
  | "succeeded"
  | "failed"
  | "outcome_unknown";

export type ReworkTrigger =
  | "ci_failure"
  | "review_changes_requested"
  | "merge_conflict";

export type ReworkDenyReason =
  | ""
  | "disabled"
  | "trigger_not_allowed"
  | "stale_head_commit_sha"
  | "max_rounds_reached"
  | "max_consecutive_same_error"
  | "budget_exhausted"
  | "cooldown_active";

export type GitHubIntegrationErrorCode =
  | "ERR_INVALID_COMMIT_SHA"
  | "ERR_INVALID_GITHUB_BINDING"
  | "ERR_COMMIT_SHA_MISMATCH"
  | "ERR_INVALID_OPERATION"
  | "ERR_DUPLICATE_CHECK_REQUIRED"
  | "ERR_DUPLICATE_ALREADY_EXISTS"
  | "ERR_OPERATION_IN_FLIGHT"
  | "ERR_OPERATION_ALREADY_APPLIED"
  | "ERR_OUTCOME_UNKNOWN_REQUIRES_RECONCILIATION"
  | "ERR_INVALID_AUTO_REWORK_POLICY"
  | "ERR_INVALID_REWORK_REQUEST"
  | "ERR_GITHUB_API";

export class GitHubIntegrationError extends Error {
  readonly code: GitHubIntegrationErrorCode;
  readonly statusCode?: number;

  constructor(code: GitHubIntegrationErrorCode, message: string, statusCode?: number) {
    super(message);
    this.name = "GitHubIntegrationError";
    this.code = code;
    if (statusCode !== undefined) {
      this.statusCode = statusCode;
    }
  }
}

export interface DuplicateCheckRecord {
  readonly checked: boolean;
  readonly checked_at?: string;
  readonly query_fingerprint?: string;
  readonly matched_external_id?: string;
  readonly matched_url?: string;
}

export interface OperationRecord {
  readonly operation_id: string;
  readonly idempotency_key: string;
  readonly kind: OperationKind;
  readonly repo: string;
  readonly head_commit_sha: string;
  readonly state: OperationState;
  readonly duplicate_check: DuplicateCheckRecord;
  readonly external_id?: string;
  readonly external_url?: string;
  readonly attempts: number;
  readonly last_error?: string;
  readonly created_at: string;
  readonly updated_at: string;
}

export interface ExternalEntityRecord {
  readonly entity_id: string;
  readonly kind: "github_pr" | "github_comment" | "github_review" | "github_check_run";
  readonly repo: string;
  readonly external_id: string;
  readonly url?: string;
  readonly head_commit_sha: string;
  readonly operation_id: string;
  readonly updated_at: string;
}

export interface GitHubPRBinding {
  readonly repo: string;
  readonly pr_number: number;
  readonly branch: string;
  readonly base_branch: string;
  readonly head_commit_sha: string;
  readonly base_commit_sha?: string;
  readonly draft: boolean;
  readonly state: GitHubPRState;
  readonly title?: string;
  readonly body?: string;
  readonly url?: string;
  readonly operation_id: string;
  readonly updated_at: string;
}

export interface GitHubCommentBinding {
  readonly repo: string;
  readonly pr_number: number;
  readonly comment_id: string;
  readonly in_reply_to_id: number;
  readonly head_commit_sha: string;
  readonly body: string;
  readonly url?: string;
  readonly operation_id: string;
  readonly updated_at: string;
}

export interface GitHubCICheckBinding {
  readonly repo: string;
  readonly pr_number?: number;
  readonly check_run_id: string;
  readonly name: string;
  readonly head_commit_sha: string;
  readonly status: CheckStatus;
  readonly conclusion: CheckConclusion;
  readonly details_url?: string;
  readonly completed_at?: string;
}

export type CIVerificationStatus =
  | "passed"
  | "pending"
  | "failed"
  | "stale_commit_mismatch";

export interface CIVerificationResult {
  readonly repo: string;
  readonly pr_number?: number;
  readonly expected_head_commit_sha: string;
  readonly observed_pr_head_sha?: string;
  readonly status: CIVerificationStatus;
  readonly passed: boolean;
  readonly reason?: string;
  readonly matching_checks: readonly GitHubCICheckBinding[];
  readonly passing_checks: readonly GitHubCICheckBinding[];
  readonly failing_checks: readonly GitHubCICheckBinding[];
  readonly pending_checks: readonly GitHubCICheckBinding[];
  readonly stale_checks: readonly GitHubCICheckBinding[];
  readonly missing_required_checks: readonly string[];
}

export interface AutoReworkPolicy {
  readonly enabled: boolean;
  readonly max_rounds: number;
  readonly max_consecutive_same_error: number;
  readonly cooldown_ms: number;
  readonly require_exact_head_sha: boolean;
  readonly pause_on_budget_hit: boolean;
  readonly allowed_triggers: readonly ReworkTrigger[];
}

export interface ReworkRequest {
  readonly trigger: ReworkTrigger;
  readonly pr_head_commit_sha: string;
  readonly event_head_commit_sha: string;
  readonly completed_rounds: number;
  readonly consecutive_same_error: number;
  readonly budget_exhausted: boolean;
  readonly since_last_round_ms: number;
}

export interface ReworkDecision {
  readonly allowed: boolean;
  readonly require_approval: boolean;
  readonly reason: ReworkDenyReason;
}

const VALID_OP_KINDS: ReadonlySet<string> = new Set([
  "github.pr.create",
  "github.pr.update",
  "github.comment.create",
  "github.review.submit",
  "github.check.trigger",
  "github.pr.merge",
]);

const VALID_OP_STATES: ReadonlySet<string> = new Set([
  "pending",
  "duplicate_checked",
  "in_flight",
  "succeeded",
  "failed",
  "outcome_unknown",
]);

const VALID_REWORK_TRIGGERS: ReadonlySet<string> = new Set([
  "ci_failure",
  "review_changes_requested",
  "merge_conflict",
]);

const VALID_CHECK_STATUSES: ReadonlySet<string> = new Set([
  "queued",
  "in_progress",
  "completed",
]);

const VALID_CHECK_CONCLUSIONS: ReadonlySet<string> = new Set([
  "",
  "success",
  "failure",
  "neutral",
  "cancelled",
  "skipped",
  "timed_out",
  "action_required",
  "stale",
]);

export function isValidCommitSHA(sha: string): boolean {
  if (typeof sha !== "string" || (sha.length !== 40 && sha.length !== 64)) {
    return false;
  }
  for (let i = 0; i < sha.length; i += 1) {
    const code = sha.charCodeAt(i);
    const isDigit = code >= 0x30 && code <= 0x39;
    const isLowerHex = code >= 0x61 && code <= 0x66;
    if (!isDigit && !isLowerHex) {
      return false;
    }
  }
  return true;
}

export function isValidRepoSlug(repo: string): boolean {
  if (typeof repo !== "string") {
    return false;
  }
  const parts = repo.split("/");
  if (parts.length !== 2) {
    return false;
  }
  const owner = parts[0] ?? "";
  const name = parts[1] ?? "";
  if (owner.trim().length === 0 || name.trim().length === 0) {
    return false;
  }
  if (owner !== owner.trim() || name !== name.trim()) {
    return false;
  }
  return !/[\s]/.test(repo);
}

export function isValidCheckStatus(status: string): status is CheckStatus {
  return VALID_CHECK_STATUSES.has(status);
}

export function isValidCheckConclusion(conclusion: string): conclusion is CheckConclusion {
  return VALID_CHECK_CONCLUSIONS.has(conclusion);
}

export function validateOperationRecord(op: OperationRecord): void {
  if (
    op.operation_id.trim().length === 0 ||
    op.idempotency_key.trim().length === 0 ||
    !VALID_OP_KINDS.has(op.kind) ||
    !isValidRepoSlug(op.repo) ||
    !VALID_OP_STATES.has(op.state) ||
    !Number.isInteger(op.attempts) ||
    op.attempts < 0
  ) {
    throw new GitHubIntegrationError("ERR_INVALID_OPERATION", "invalid operation record");
  }
  if (!isValidCommitSHA(op.head_commit_sha)) {
    throw new GitHubIntegrationError(
      "ERR_INVALID_COMMIT_SHA",
      `invalid head_commit_sha: ${op.head_commit_sha}`,
    );
  }
}

/**
 * Enforces idempotency and mandatory duplicate-check-before-create (ADE §7.4).
 * Only an operation in `duplicate_checked` with a clean duplicate check may create.
 */
export function assertCanCreateOperation(op: OperationRecord): void {
  validateOperationRecord(op);
  if (op.state === "outcome_unknown") {
    throw new GitHubIntegrationError(
      "ERR_OUTCOME_UNKNOWN_REQUIRES_RECONCILIATION",
      `operation ${op.operation_id} is outcome_unknown and requires reconciliation`,
    );
  }
  if (op.state === "succeeded" || (op.external_id !== undefined && op.external_id.trim() !== "")) {
    throw new GitHubIntegrationError(
      "ERR_OPERATION_ALREADY_APPLIED",
      `operation ${op.operation_id} is already applied`,
    );
  }
  if (op.state === "in_flight") {
    throw new GitHubIntegrationError(
      "ERR_OPERATION_IN_FLIGHT",
      `operation ${op.operation_id} is already in flight`,
    );
  }
  if (
    !op.duplicate_check.checked ||
    op.duplicate_check.checked_at === undefined ||
    op.duplicate_check.checked_at.trim().length === 0 ||
    op.duplicate_check.query_fingerprint === undefined ||
    op.duplicate_check.query_fingerprint.trim().length === 0
  ) {
    throw new GitHubIntegrationError(
      "ERR_DUPLICATE_CHECK_REQUIRED",
      `operation ${op.operation_id} requires a duplicate check before create`,
    );
  }
  if (
    op.duplicate_check.matched_external_id !== undefined &&
    op.duplicate_check.matched_external_id.trim().length > 0
  ) {
    throw new GitHubIntegrationError(
      "ERR_DUPLICATE_ALREADY_EXISTS",
      `duplicate external entity ${op.duplicate_check.matched_external_id} already exists`,
    );
  }
  if (op.state !== "duplicate_checked") {
    throw new GitHubIntegrationError(
      "ERR_DUPLICATE_CHECK_REQUIRED",
      `operation ${op.operation_id} must be in duplicate_checked state (got ${op.state})`,
    );
  }
}

export function isCICheckPassingFor(check: GitHubCICheckBinding, headSHA: string): boolean {
  return (
    isValidCommitSHA(check.head_commit_sha) &&
    isValidCommitSHA(headSHA) &&
    check.head_commit_sha === headSHA &&
    check.status === "completed" &&
    check.conclusion === "success"
  );
}

export function defaultAutoReworkPolicy(): AutoReworkPolicy {
  return {
    enabled: true,
    max_rounds: 3,
    max_consecutive_same_error: 2,
    cooldown_ms: 30_000,
    require_exact_head_sha: true,
    pause_on_budget_hit: true,
    allowed_triggers: ["ci_failure", "review_changes_requested"],
  };
}

export function validateAutoReworkPolicy(policy: AutoReworkPolicy): void {
  if (
    !Number.isInteger(policy.max_rounds) ||
    policy.max_rounds <= 0 ||
    policy.max_rounds > HARD_MAX_AUTO_REWORK_ROUNDS
  ) {
    throw new GitHubIntegrationError(
      "ERR_INVALID_AUTO_REWORK_POLICY",
      `max_rounds must be in [1, ${HARD_MAX_AUTO_REWORK_ROUNDS}]`,
    );
  }
  if (
    !Number.isInteger(policy.max_consecutive_same_error) ||
    policy.max_consecutive_same_error <= 0 ||
    policy.max_consecutive_same_error > policy.max_rounds
  ) {
    throw new GitHubIntegrationError(
      "ERR_INVALID_AUTO_REWORK_POLICY",
      "max_consecutive_same_error must be in [1, max_rounds]",
    );
  }
  if (!Number.isFinite(policy.cooldown_ms) || policy.cooldown_ms < 0) {
    throw new GitHubIntegrationError(
      "ERR_INVALID_AUTO_REWORK_POLICY",
      "cooldown_ms must be >= 0",
    );
  }
  if (!policy.require_exact_head_sha || !policy.pause_on_budget_hit) {
    throw new GitHubIntegrationError(
      "ERR_INVALID_AUTO_REWORK_POLICY",
      "require_exact_head_sha and pause_on_budget_hit must remain true",
    );
  }
  for (const trigger of policy.allowed_triggers) {
    if (!VALID_REWORK_TRIGGERS.has(trigger)) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_AUTO_REWORK_POLICY",
        `invalid rework trigger: ${String(trigger)}`,
      );
    }
  }
}

export function evaluateAutoReworkPolicy(
  policy: AutoReworkPolicy,
  req: ReworkRequest,
): ReworkDecision {
  validateAutoReworkPolicy(policy);
  if (
    typeof req !== "object" ||
    req === null ||
    typeof req.trigger !== "string" ||
    typeof req.pr_head_commit_sha !== "string" ||
    typeof req.event_head_commit_sha !== "string" ||
    !Number.isInteger(req.completed_rounds) ||
    req.completed_rounds < 0 ||
    !Number.isInteger(req.consecutive_same_error) ||
    req.consecutive_same_error < 0 ||
    !Number.isFinite(req.since_last_round_ms) ||
    req.since_last_round_ms < 0 ||
    typeof req.budget_exhausted !== "boolean"
  ) {
    throw new GitHubIntegrationError(
      "ERR_INVALID_REWORK_REQUEST",
      "rework request requires valid non-negative integer counters, finite cooldown, and boolean budget_exhausted",
    );
  }
  if (!policy.enabled) {
    return { allowed: false, require_approval: true, reason: "disabled" };
  }
  if (
    !VALID_REWORK_TRIGGERS.has(req.trigger) ||
    !policy.allowed_triggers.includes(req.trigger)
  ) {
    return { allowed: false, require_approval: true, reason: "trigger_not_allowed" };
  }
  if (
    !isValidCommitSHA(req.pr_head_commit_sha) ||
    !isValidCommitSHA(req.event_head_commit_sha) ||
    req.pr_head_commit_sha !== req.event_head_commit_sha
  ) {
    return { allowed: false, require_approval: false, reason: "stale_head_commit_sha" };
  }
  if (req.budget_exhausted) {
    return { allowed: false, require_approval: true, reason: "budget_exhausted" };
  }
  if (req.completed_rounds >= policy.max_rounds) {
    return { allowed: false, require_approval: true, reason: "max_rounds_reached" };
  }
  if (req.consecutive_same_error >= policy.max_consecutive_same_error) {
    return {
      allowed: false,
      require_approval: true,
      reason: "max_consecutive_same_error",
    };
  }
  if (req.completed_rounds > 0 && req.since_last_round_ms < policy.cooldown_ms) {
    return { allowed: false, require_approval: false, reason: "cooldown_active" };
  }
  return { allowed: true, require_approval: false, reason: "" };
}

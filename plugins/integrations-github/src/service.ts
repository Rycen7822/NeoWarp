import { GitHubApiClient, type GitHubPullRequestDTO } from "./client.ts";
import { InMemoryOperationLedger, type OperationLedger } from "./ledger.ts";
import {
  defaultAutoReworkPolicy,
  evaluateAutoReworkPolicy,
  GitHubIntegrationError,
  isCICheckPassingFor,
  isValidCheckConclusion,
  isValidCheckStatus,
  isValidCommitSHA,
  isValidRepoSlug,
  validateAutoReworkPolicy,
  type AutoReworkPolicy,
  type CIVerificationResult,
  type CIVerificationStatus,
  type GitHubCICheckBinding,
  type GitHubCommentBinding,
  type GitHubPRBinding,
  type OperationRecord,
  type ReworkDecision,
  type ReworkTrigger,
} from "./types.ts";

export interface CreatePRRequest {
  readonly operation_id: string;
  readonly idempotency_key: string;
  readonly repo: string;
  readonly branch: string;
  readonly base_branch: string;
  readonly head_commit_sha: string;
  readonly title: string;
  readonly body: string;
  readonly draft?: boolean;
}

export interface CreatePRResult {
  readonly binding: GitHubPRBinding;
  readonly operation: OperationRecord;
  readonly created: boolean;
  readonly reused: boolean;
}

export interface UpdatePRRequest {
  readonly operation_id: string;
  readonly idempotency_key: string;
  readonly repo: string;
  readonly pr_number: number;
  readonly expected_head_commit_sha: string;
  readonly title?: string;
  readonly body?: string;
  readonly state?: "open" | "closed";
  readonly base_branch?: string;
}

export interface UpdatePRResult {
  readonly binding: GitHubPRBinding;
  readonly operation: OperationRecord;
  readonly reused: boolean;
}

export interface ReplyReviewCommentRequest {
  readonly operation_id: string;
  readonly idempotency_key: string;
  readonly repo: string;
  readonly pr_number: number;
  readonly in_reply_to_id: number;
  readonly head_commit_sha: string;
  readonly body: string;
}

export interface ReplyReviewCommentResult {
  readonly binding: GitHubCommentBinding;
  readonly operation: OperationRecord;
  readonly created: boolean;
  readonly reused: boolean;
}

export interface VerifyCIRequest {
  readonly repo: string;
  readonly expected_head_commit_sha: string;
  readonly pr_number?: number;
  readonly check_ref?: string;
  readonly required_checks?: readonly string[];
}

export interface ReworkAttemptInput {
  readonly pr_key: string;
  readonly trigger: ReworkTrigger;
  readonly pr_head_commit_sha: string;
  readonly event_head_commit_sha: string;
  readonly error_fingerprint: string;
  readonly budget_exhausted?: boolean;
}

export interface ReworkLoopState {
  readonly completed_rounds: number;
  readonly consecutive_same_error: number;
  readonly last_error_fingerprint?: string;
  readonly last_round_at_ms?: number;
}

export interface ReworkAdvanceResult {
  readonly decision: ReworkDecision;
  readonly state: ReworkLoopState;
}

const FAILING_CONCLUSIONS: ReadonlySet<string> = new Set([
  "failure",
  "timed_out",
  "cancelled",
  "action_required",
]);

function idempotencyMarker(key: string): string {
  return `<!-- neowarp:idempotency:${key} -->`;
}

function appendMarkerIfMissing(body: string, key: string): string {
  const marker = idempotencyMarker(key);
  if (body.includes(marker)) {
    return body;
  }
  return body.length === 0 ? marker : `${body}\n\n${marker}`;
}

function toPRBinding(
  repo: string,
  dto: GitHubPullRequestDTO,
  operationId: string,
  nowISO: string,
): GitHubPRBinding {
  const baseSha = dto.base.sha;
  return {
    repo,
    pr_number: dto.number,
    branch: dto.head.ref,
    base_branch: dto.base.ref,
    head_commit_sha: dto.head.sha,
    ...(baseSha !== undefined && baseSha.length > 0 ? { base_commit_sha: baseSha } : {}),
    draft: dto.draft,
    state: dto.state,
    title: dto.title,
    body: dto.body,
    url: dto.html_url,
    operation_id: operationId,
    updated_at: nowISO,
  };
}

function isAmbiguousTransportFailure(err: unknown): boolean {
  if (!(err instanceof GitHubIntegrationError)) {
    return true;
  }
  if (err.code !== "ERR_GITHUB_API") {
    return false;
  }
  return err.statusCode === undefined || err.statusCode >= 500 || err.statusCode === 429;
}

export class BoundedAutoReworkController {
  private readonly policy: AutoReworkPolicy;
  private readonly nowMs: () => number;
  private readonly states = new Map<string, ReworkLoopState>();

  constructor(policy: AutoReworkPolicy = defaultAutoReworkPolicy(), nowMs: () => number = () => Date.now()) {
    validateAutoReworkPolicy(policy);
    this.policy = policy;
    this.nowMs = nowMs;
  }

  getPolicy(): AutoReworkPolicy {
    return this.policy;
  }

  getState(prKey: string): ReworkLoopState {
    return (
      this.states.get(prKey) ?? {
        completed_rounds: 0,
        consecutive_same_error: 0,
      }
    );
  }

  reset(prKey: string): void {
    this.states.delete(prKey);
  }

  evaluateAndAdvance(input: ReworkAttemptInput): ReworkAdvanceResult {
    if (
      typeof input !== "object" ||
      input === null ||
      typeof input.pr_key !== "string" ||
      input.pr_key.trim().length === 0 ||
      typeof input.error_fingerprint !== "string" ||
      input.error_fingerprint.trim().length === 0 ||
      typeof input.pr_head_commit_sha !== "string" ||
      typeof input.event_head_commit_sha !== "string"
    ) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_REWORK_REQUEST",
        "pr_key, error_fingerprint, pr_head_commit_sha, and event_head_commit_sha are required strings",
      );
    }
    const prev = this.getState(input.pr_key);
    const now = this.nowMs();
    const sinceLastRound =
      prev.last_round_at_ms === undefined ? 0 : Math.max(0, now - prev.last_round_at_ms);

    const sameError =
      prev.last_error_fingerprint !== undefined &&
      prev.last_error_fingerprint === input.error_fingerprint;
    const observedConsecutive = sameError ? prev.consecutive_same_error : 0;

    const decision = evaluateAutoReworkPolicy(this.policy, {
      trigger: input.trigger,
      pr_head_commit_sha: input.pr_head_commit_sha,
      event_head_commit_sha: input.event_head_commit_sha,
      completed_rounds: prev.completed_rounds,
      consecutive_same_error: observedConsecutive,
      budget_exhausted: input.budget_exhausted ?? false,
      since_last_round_ms: sinceLastRound,
    });

    if (!decision.allowed) {
      return { decision, state: prev };
    }

    const nextState: ReworkLoopState = {
      completed_rounds: prev.completed_rounds + 1,
      consecutive_same_error: sameError ? prev.consecutive_same_error + 1 : 1,
      last_error_fingerprint: input.error_fingerprint,
      last_round_at_ms: now,
    };
    this.states.set(input.pr_key, nextState);
    return { decision, state: nextState };
  }
}

export interface GitHubIntegrationServiceOptions {
  readonly api: GitHubApiClient;
  readonly ledger?: OperationLedger;
  readonly reworkPolicy?: AutoReworkPolicy;
  readonly nowFn?: () => Date;
}

export class GitHubIntegrationService {
  readonly api: GitHubApiClient;
  readonly ledger: OperationLedger;
  readonly rework: BoundedAutoReworkController;
  private readonly nowFn: () => Date;

  constructor(options: GitHubIntegrationServiceOptions) {
    this.api = options.api;
    this.nowFn = options.nowFn ?? (() => new Date());
    this.ledger = options.ledger ?? new InMemoryOperationLedger(this.nowFn);
    this.rework = new BoundedAutoReworkController(
      options.reworkPolicy ?? defaultAutoReworkPolicy(),
      () => this.nowFn().getTime(),
    );
  }

  /**
   * Creates or binds a GitHub PR with strict operation ledger idempotency and
   * mandatory remote duplicate-check before create (OpStateDuplicateChecked only).
   */
  async createPR(req: CreatePRRequest): Promise<CreatePRResult> {
    if (
      typeof req !== "object" ||
      req === null ||
      typeof req.operation_id !== "string" ||
      typeof req.idempotency_key !== "string" ||
      typeof req.repo !== "string" ||
      typeof req.branch !== "string" ||
      typeof req.base_branch !== "string" ||
      typeof req.head_commit_sha !== "string" ||
      typeof req.title !== "string" ||
      typeof req.body !== "string"
    ) {
      throw new GitHubIntegrationError("ERR_INVALID_OPERATION", "invalid createPR request fields");
    }
    this.validateRepoAndSHA(req.repo, req.head_commit_sha);
    if (req.branch.trim().length === 0 || req.base_branch.trim().length === 0) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_GITHUB_BINDING",
        "branch and base_branch are required",
      );
    }

    const op = await this.ledger.ensurePending({
      operation_id: req.operation_id,
      idempotency_key: req.idempotency_key,
      kind: "github.pr.create",
      repo: req.repo,
      head_commit_sha: req.head_commit_sha,
    });

    if (op.state === "succeeded" && op.external_id !== undefined && op.external_id.length > 0) {
      const prNum = Number.parseInt(op.external_id, 10);
      const existing = await this.api.getPullRequest(req.repo, prNum);
      return {
        binding: toPRBinding(req.repo, existing, op.operation_id, this.nowFn().toISOString()),
        operation: op,
        created: false,
        reused: true,
      };
    }

    if (op.state === "in_flight") {
      throw new GitHubIntegrationError(
        "ERR_OPERATION_IN_FLIGHT",
        `PR creation operation ${op.operation_id} is already in flight`,
      );
    }

    if (op.state === "outcome_unknown") {
      throw new GitHubIntegrationError(
        "ERR_OUTCOME_UNKNOWN_REQUIRES_RECONCILIATION",
        `PR creation operation ${op.operation_id} is outcome_unknown; call reconcilePRCreate first`,
      );
    }

    const owner = req.repo.split("/")[0] ?? "";
    const headFilter = `${owner}:${req.branch}`;
    const fingerprint = `pulls:head=${headFilter}:base=${req.base_branch}:state=open`;
    const remotePRs = await this.api.listPullRequests(req.repo, {
      head: headFilter,
      base: req.base_branch,
      state: "open",
    });

    const matched = remotePRs.find(
      (pr) =>
        (pr.head.ref === req.branch && pr.base.ref === req.base_branch) ||
        pr.body.includes(idempotencyMarker(req.idempotency_key)),
    );

    if (matched !== undefined) {
      await this.ledger.recordDuplicateCheck(op.operation_id, {
        checked: true,
        checked_at: this.nowFn().toISOString(),
        query_fingerprint: fingerprint,
        matched_external_id: String(matched.number),
        matched_url: matched.html_url,
      });
      const boundOp = await this.ledger.markResult(
        op.operation_id,
        "succeeded",
        String(matched.number),
        matched.html_url,
      );
      await this.ledger.bindExternalEntity({
        entity_id: `github_pr:${req.repo}#${matched.number}`,
        kind: "github_pr",
        repo: req.repo,
        external_id: String(matched.number),
        url: matched.html_url,
        head_commit_sha: matched.head.sha,
        operation_id: op.operation_id,
        updated_at: this.nowFn().toISOString(),
      });
      return {
        binding: toPRBinding(req.repo, matched, op.operation_id, this.nowFn().toISOString()),
        operation: boundOp,
        created: false,
        reused: true,
      };
    }

    await this.ledger.recordDuplicateCheck(op.operation_id, {
      checked: true,
      checked_at: this.nowFn().toISOString(),
      query_fingerprint: fingerprint,
    });

    await this.ledger.beginCreate(op.operation_id);

    try {
      const createdPR = await this.api.createPullRequest(req.repo, {
        title: req.title,
        body: appendMarkerIfMissing(req.body, req.idempotency_key),
        head: req.branch,
        base: req.base_branch,
        draft: req.draft ?? true,
      });
      const finalOp = await this.ledger.markResult(
        op.operation_id,
        "succeeded",
        String(createdPR.number),
        createdPR.html_url,
      );
      const nowISO = this.nowFn().toISOString();
      await this.ledger.bindExternalEntity({
        entity_id: `github_pr:${req.repo}#${createdPR.number}`,
        kind: "github_pr",
        repo: req.repo,
        external_id: String(createdPR.number),
        url: createdPR.html_url,
        head_commit_sha: createdPR.head.sha,
        operation_id: op.operation_id,
        updated_at: nowISO,
      });
      return {
        binding: toPRBinding(req.repo, createdPR, op.operation_id, nowISO),
        operation: finalOp,
        created: true,
        reused: false,
      };
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      const nextState = isAmbiguousTransportFailure(err) ? "outcome_unknown" : "failed";
      await this.ledger.markResult(op.operation_id, nextState, undefined, undefined, msg);
      throw err;
    }
  }

  /**
   * Reconciles an `outcome_unknown` PR creation operation against GitHub without
   * issuing a duplicate POST /pulls.
   */
  async reconcilePRCreate(
    idempotencyKey: string,
    branch: string,
    baseBranch: string,
  ): Promise<CreatePRResult | null> {
    if (
      typeof idempotencyKey !== "string" ||
      idempotencyKey.trim().length === 0 ||
      typeof branch !== "string" ||
      branch.trim().length === 0 ||
      typeof baseBranch !== "string" ||
      baseBranch.trim().length === 0
    ) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_OPERATION",
        "idempotencyKey, branch, and baseBranch must be non-empty strings",
      );
    }
    const op = await this.ledger.getByIdempotencyKey(idempotencyKey);
    if (op === undefined) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_OPERATION",
        `unknown idempotency_key ${idempotencyKey}`,
      );
    }
    if (op.kind !== "github.pr.create") {
      throw new GitHubIntegrationError(
        "ERR_INVALID_OPERATION",
        `operation ${op.operation_id} has kind ${op.kind}, expected github.pr.create`,
      );
    }
    if (op.state === "in_flight") {
      throw new GitHubIntegrationError(
        "ERR_OPERATION_IN_FLIGHT",
        `operation ${op.operation_id} is still in_flight and cannot be reconciled`,
      );
    }
    if (op.state === "succeeded") {
      throw new GitHubIntegrationError(
        "ERR_OPERATION_ALREADY_APPLIED",
        `operation ${op.operation_id} is already succeeded`,
      );
    }
    if (op.state !== "outcome_unknown") {
      throw new GitHubIntegrationError(
        "ERR_INVALID_OPERATION",
        `operation ${op.operation_id} is in state ${op.state}, expected outcome_unknown`,
      );
    }
    const owner = op.repo.split("/")[0] ?? "";
    const headFilter = `${owner}:${branch}`;
    const remotePRs = await this.api.listPullRequests(op.repo, {
      head: headFilter,
      base: baseBranch,
      state: "open",
    });
    const matched = remotePRs.find(
      (pr) =>
        (pr.head.ref === branch && pr.base.ref === baseBranch) ||
        pr.body.includes(idempotencyMarker(idempotencyKey)),
    );
    if (matched === undefined) {
      return null;
    }
    const nowISO = this.nowFn().toISOString();
    const resolvedOp = await this.ledger.markResult(
      op.operation_id,
      "succeeded",
      String(matched.number),
      matched.html_url,
    );
    await this.ledger.bindExternalEntity({
      entity_id: `github_pr:${op.repo}#${matched.number}`,
      kind: "github_pr",
      repo: op.repo,
      external_id: String(matched.number),
      url: matched.html_url,
      head_commit_sha: matched.head.sha,
      operation_id: op.operation_id,
      updated_at: nowISO,
    });
    return {
      binding: toPRBinding(op.repo, matched, op.operation_id, nowISO),
      operation: resolvedOp,
      created: false,
      reused: true,
    };
  }

  async updatePR(req: UpdatePRRequest): Promise<UpdatePRResult> {
    if (
      typeof req !== "object" ||
      req === null ||
      typeof req.operation_id !== "string" ||
      typeof req.idempotency_key !== "string" ||
      typeof req.repo !== "string" ||
      typeof req.expected_head_commit_sha !== "string"
    ) {
      throw new GitHubIntegrationError("ERR_INVALID_OPERATION", "invalid updatePR request fields");
    }
    this.validateRepoAndSHA(req.repo, req.expected_head_commit_sha);
    if (!Number.isInteger(req.pr_number) || req.pr_number <= 0) {
      throw new GitHubIntegrationError("ERR_INVALID_GITHUB_BINDING", "pr_number must be > 0");
    }
    if (
      req.title === undefined &&
      req.body === undefined &&
      req.state === undefined &&
      req.base_branch === undefined
    ) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_OPERATION",
        "updatePR requires at least one mutable field",
      );
    }

    const op = await this.ledger.ensurePending({
      operation_id: req.operation_id,
      idempotency_key: req.idempotency_key,
      kind: "github.pr.update",
      repo: req.repo,
      head_commit_sha: req.expected_head_commit_sha,
    });

    if (op.state === "succeeded") {
      const existing = await this.api.getPullRequest(req.repo, req.pr_number);
      return {
        binding: toPRBinding(req.repo, existing, op.operation_id, this.nowFn().toISOString()),
        operation: op,
        reused: true,
      };
    }
    if (op.state === "in_flight") {
      throw new GitHubIntegrationError(
        "ERR_OPERATION_IN_FLIGHT",
        `PR update operation ${op.operation_id} is already in flight`,
      );
    }
    if (op.state === "outcome_unknown") {
      throw new GitHubIntegrationError(
        "ERR_OUTCOME_UNKNOWN_REQUIRES_RECONCILIATION",
        `PR update operation ${op.operation_id} requires reconciliation`,
      );
    }

    const current = await this.api.getPullRequest(req.repo, req.pr_number);
    if (current.head.sha !== req.expected_head_commit_sha) {
      throw new GitHubIntegrationError(
        "ERR_COMMIT_SHA_MISMATCH",
        `PR #${req.pr_number} head SHA ${current.head.sha} != expected ${req.expected_head_commit_sha}`,
      );
    }

    await this.ledger.beginMutation(op.operation_id);
    try {
      const payload: {
        title?: string;
        body?: string;
        state?: "open" | "closed";
        base?: string;
      } = {};
      if (req.title !== undefined) {
        payload.title = req.title;
      }
      if (req.body !== undefined) {
        payload.body = req.body;
      }
      if (req.state !== undefined) {
        payload.state = req.state;
      }
      if (req.base_branch !== undefined) {
        payload.base = req.base_branch;
      }

      const updated = await this.api.updatePullRequest(req.repo, req.pr_number, payload);
      const finalOp = await this.ledger.markResult(
        op.operation_id,
        "succeeded",
        String(updated.number),
        updated.html_url,
      );
      const nowISO = this.nowFn().toISOString();
      await this.ledger.bindExternalEntity({
        entity_id: `github_pr:${req.repo}#${updated.number}`,
        kind: "github_pr",
        repo: req.repo,
        external_id: String(updated.number),
        url: updated.html_url,
        head_commit_sha: updated.head.sha,
        operation_id: op.operation_id,
        updated_at: nowISO,
      });
      return {
        binding: toPRBinding(req.repo, updated, op.operation_id, nowISO),
        operation: finalOp,
        reused: false,
      };
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      const nextState = isAmbiguousTransportFailure(err) ? "outcome_unknown" : "failed";
      await this.ledger.markResult(op.operation_id, nextState, undefined, undefined, msg);
      throw err;
    }
  }

  async replyToReviewComment(req: ReplyReviewCommentRequest): Promise<ReplyReviewCommentResult> {
    if (
      typeof req !== "object" ||
      req === null ||
      typeof req.operation_id !== "string" ||
      typeof req.idempotency_key !== "string" ||
      typeof req.repo !== "string" ||
      typeof req.head_commit_sha !== "string" ||
      typeof req.body !== "string"
    ) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_OPERATION",
        "invalid replyToReviewComment request fields",
      );
    }
    this.validateRepoAndSHA(req.repo, req.head_commit_sha);
    if (
      !Number.isInteger(req.pr_number) ||
      req.pr_number <= 0 ||
      !Number.isInteger(req.in_reply_to_id) ||
      req.in_reply_to_id <= 0 ||
      req.body.trim().length === 0
    ) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_GITHUB_BINDING",
        "valid pr_number, in_reply_to_id, and non-empty body are required",
      );
    }

    const op = await this.ledger.ensurePending({
      operation_id: req.operation_id,
      idempotency_key: req.idempotency_key,
      kind: "github.comment.create",
      repo: req.repo,
      head_commit_sha: req.head_commit_sha,
    });

    const marker = idempotencyMarker(req.idempotency_key);
    if (op.state === "succeeded" && op.external_id !== undefined && op.external_id.length > 0) {
      return {
        binding: {
          repo: req.repo,
          pr_number: req.pr_number,
          comment_id: op.external_id,
          in_reply_to_id: req.in_reply_to_id,
          head_commit_sha: req.head_commit_sha,
          body: appendMarkerIfMissing(req.body, req.idempotency_key),
          ...(op.external_url !== undefined ? { url: op.external_url } : {}),
          operation_id: op.operation_id,
          updated_at: op.updated_at,
        },
        operation: op,
        created: false,
        reused: true,
      };
    }

    if (op.state === "in_flight") {
      throw new GitHubIntegrationError(
        "ERR_OPERATION_IN_FLIGHT",
        `comment reply operation ${op.operation_id} is already in flight`,
      );
    }
    if (op.state === "outcome_unknown") {
      throw new GitHubIntegrationError(
        "ERR_OUTCOME_UNKNOWN_REQUIRES_RECONCILIATION",
        `comment reply operation ${op.operation_id} requires reconciliation`,
      );
    }

    const comments = await this.api.listReviewComments(req.repo, req.pr_number);
    const fingerprint = `pr:${req.pr_number}:reply_to:${req.in_reply_to_id}:key:${req.idempotency_key}`;
    const existingReply = comments.find(
      (c) => c.in_reply_to_id === req.in_reply_to_id && c.body.includes(marker),
    );

    if (existingReply !== undefined) {
      const nowISO = this.nowFn().toISOString();
      await this.ledger.recordDuplicateCheck(op.operation_id, {
        checked: true,
        checked_at: nowISO,
        query_fingerprint: fingerprint,
        matched_external_id: String(existingReply.id),
        matched_url: existingReply.html_url,
      });
      const boundOp = await this.ledger.markResult(
        op.operation_id,
        "succeeded",
        String(existingReply.id),
        existingReply.html_url,
      );
      await this.ledger.bindExternalEntity({
        entity_id: `github_comment:${req.repo}#${existingReply.id}`,
        kind: "github_comment",
        repo: req.repo,
        external_id: String(existingReply.id),
        url: existingReply.html_url,
        head_commit_sha: req.head_commit_sha,
        operation_id: op.operation_id,
        updated_at: nowISO,
      });
      return {
        binding: {
          repo: req.repo,
          pr_number: req.pr_number,
          comment_id: String(existingReply.id),
          in_reply_to_id: req.in_reply_to_id,
          head_commit_sha: req.head_commit_sha,
          body: existingReply.body,
          url: existingReply.html_url,
          operation_id: op.operation_id,
          updated_at: nowISO,
        },
        operation: boundOp,
        created: false,
        reused: true,
      };
    }

    await this.ledger.recordDuplicateCheck(op.operation_id, {
      checked: true,
      checked_at: this.nowFn().toISOString(),
      query_fingerprint: fingerprint,
    });
    await this.ledger.beginCreate(op.operation_id);

    try {
      const replyBody = appendMarkerIfMissing(req.body, req.idempotency_key);
      const created = await this.api.createReviewCommentReply(
        req.repo,
        req.pr_number,
        req.in_reply_to_id,
        replyBody,
      );
      const nowISO = this.nowFn().toISOString();
      const finalOp = await this.ledger.markResult(
        op.operation_id,
        "succeeded",
        String(created.id),
        created.html_url,
      );
      await this.ledger.bindExternalEntity({
        entity_id: `github_comment:${req.repo}#${created.id}`,
        kind: "github_comment",
        repo: req.repo,
        external_id: String(created.id),
        url: created.html_url,
        head_commit_sha: req.head_commit_sha,
        operation_id: op.operation_id,
        updated_at: nowISO,
      });
      return {
        binding: {
          repo: req.repo,
          pr_number: req.pr_number,
          comment_id: String(created.id),
          in_reply_to_id: req.in_reply_to_id,
          head_commit_sha: req.head_commit_sha,
          body: created.body,
          url: created.html_url,
          operation_id: op.operation_id,
          updated_at: nowISO,
        },
        operation: finalOp,
        created: true,
        reused: false,
      };
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      const nextState = isAmbiguousTransportFailure(err) ? "outcome_unknown" : "failed";
      await this.ledger.markResult(op.operation_id, nextState, undefined, undefined, msg);
      throw err;
    }
  }

  /**
   * Aggregates CI check runs strictly bound to `expected_head_commit_sha`.
   * A green check from an older commit NEVER marks a newer head commit as passed.
   */
  async verifyCIChecks(req: VerifyCIRequest): Promise<CIVerificationResult> {
    if (
      typeof req !== "object" ||
      req === null ||
      typeof req.repo !== "string" ||
      typeof req.expected_head_commit_sha !== "string"
    ) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_GITHUB_BINDING",
        "repo and expected_head_commit_sha are required strings",
      );
    }
    this.validateRepoAndSHA(req.repo, req.expected_head_commit_sha);
    if (
      req.pr_number !== undefined &&
      (typeof req.pr_number !== "number" || !Number.isInteger(req.pr_number) || req.pr_number <= 0)
    ) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_GITHUB_BINDING",
        "pr_number must be a positive integer",
      );
    }
    if (
      req.check_ref !== undefined &&
      (typeof req.check_ref !== "string" || req.check_ref.trim().length === 0)
    ) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_GITHUB_BINDING",
        "check_ref must be a non-empty string",
      );
    }
    if (req.required_checks !== undefined) {
      if (
        !Array.isArray(req.required_checks) ||
        req.required_checks.some((name) => typeof name !== "string" || name.trim().length === 0)
      ) {
        throw new GitHubIntegrationError(
          "ERR_INVALID_GITHUB_BINDING",
          "required_checks must be an array of non-empty strings",
        );
      }
    }

    let observedPRHead: string | undefined;
    if (req.pr_number !== undefined) {
      const pr = await this.api.getPullRequest(req.repo, req.pr_number);
      observedPRHead = pr.head.sha;
      if (!isValidCommitSHA(pr.head.sha) || pr.head.sha !== req.expected_head_commit_sha) {
        return {
          repo: req.repo,
          pr_number: req.pr_number,
          expected_head_commit_sha: req.expected_head_commit_sha,
          observed_pr_head_sha: pr.head.sha,
          status: "stale_commit_mismatch",
          passed: false,
          reason: `PR #${req.pr_number} head SHA ${pr.head.sha} does not match expected ${req.expected_head_commit_sha}`,
          matching_checks: [],
          passing_checks: [],
          failing_checks: [],
          pending_checks: [],
          stale_checks: [],
          missing_required_checks: [...(req.required_checks ?? [])],
        };
      }
    }

    const ref = req.check_ref ?? req.expected_head_commit_sha;
    const response = await this.api.listCheckRunsForRef(req.repo, ref);

    const matching: GitHubCICheckBinding[] = [];
    const passing: GitHubCICheckBinding[] = [];
    const failing: GitHubCICheckBinding[] = [];
    const pending: GitHubCICheckBinding[] = [];
    const stale: GitHubCICheckBinding[] = [];

    for (const run of response.check_runs) {
      const status = isValidCheckStatus(run.status) ? run.status : "queued";
      const rawConclusion = run.conclusion ?? "";
      const conclusion = isValidCheckConclusion(rawConclusion) ? rawConclusion : "";
      const runHeadSHA = typeof run.head_sha === "string" ? run.head_sha : "";
      const binding: GitHubCICheckBinding = {
        repo: req.repo,
        ...(req.pr_number !== undefined ? { pr_number: req.pr_number } : {}),
        check_run_id: String(run.id),
        name: typeof run.name === "string" ? run.name : "",
        head_commit_sha: runHeadSHA,
        status,
        conclusion,
        ...(run.details_url !== undefined ? { details_url: run.details_url } : {}),
        ...(run.completed_at !== undefined && run.completed_at !== null
          ? { completed_at: run.completed_at }
          : {}),
      };

      if (
        !isValidCommitSHA(binding.head_commit_sha) ||
        binding.head_commit_sha !== req.expected_head_commit_sha
      ) {
        stale.push(binding);
        continue;
      }

      matching.push(binding);
      if (isCICheckPassingFor(binding, req.expected_head_commit_sha)) {
        passing.push(binding);
      } else if (binding.status !== "completed") {
        pending.push(binding);
      } else if (FAILING_CONCLUSIONS.has(binding.conclusion) || binding.conclusion === "stale") {
        failing.push(binding);
      } else {
        // Completed non-success (e.g. neutral/skipped/empty): not considered passing under strict IsPassingFor.
        failing.push(binding);
      }
    }

    const requiredNames = req.required_checks ?? [];
    const matchingNames = new Set(matching.map((c) => c.name));
    const passingNames = new Set(passing.map((c) => c.name));
    const missingRequired = requiredNames.filter((name) => !passingNames.has(name));
    const uncoveredStale = stale.filter((c) => !matchingNames.has(c.name));

    let status: CIVerificationStatus;
    let passed = false;
    let reason: string | undefined;

    if (stale.length > 0 && matching.length === 0) {
      status = "stale_commit_mismatch";
      reason = `all ${stale.length} check run(s) belong to stale commit SHA(s), not ${req.expected_head_commit_sha}`;
    } else if (failing.length > 0) {
      status = "failed";
      reason = `${failing.length} check run(s) failed for ${req.expected_head_commit_sha}`;
    } else if (uncoveredStale.length > 0) {
      status = "stale_commit_mismatch";
      const staleNames = uncoveredStale.map((c) => c.name).join(", ");
      reason = `check run(s) [${staleNames}] only reported on stale commit SHA, not ${req.expected_head_commit_sha}`;
    } else if (pending.length > 0 || matching.length === 0) {
      status = "pending";
      reason =
        matching.length === 0
          ? `no check runs reported yet for ${req.expected_head_commit_sha}`
          : `${pending.length} check run(s) still pending for ${req.expected_head_commit_sha}`;
    } else if (missingRequired.length > 0) {
      const staleMatchesRequired = stale.some((c) => missingRequired.includes(c.name));
      if (staleMatchesRequired) {
        status = "stale_commit_mismatch";
        reason = `required check(s) [${missingRequired.join(", ")}] only reported on stale commit SHA`;
      } else {
        status = "pending";
        reason = `missing required passing check(s): ${missingRequired.join(", ")}`;
      }
    } else {
      status = "passed";
      passed = true;
    }

    return {
      repo: req.repo,
      ...(req.pr_number !== undefined ? { pr_number: req.pr_number } : {}),
      expected_head_commit_sha: req.expected_head_commit_sha,
      ...(observedPRHead !== undefined ? { observed_pr_head_sha: observedPRHead } : {}),
      status,
      passed,
      ...(reason !== undefined ? { reason } : {}),
      matching_checks: matching,
      passing_checks: passing,
      failing_checks: failing,
      pending_checks: pending,
      stale_checks: stale,
      missing_required_checks: missingRequired,
    };
  }

  private validateRepoAndSHA(repo: string, sha: string): void {
    if (!isValidRepoSlug(repo)) {
      throw new GitHubIntegrationError("ERR_INVALID_GITHUB_BINDING", `invalid repo slug: ${repo}`);
    }
    if (!isValidCommitSHA(sha)) {
      throw new GitHubIntegrationError("ERR_INVALID_COMMIT_SHA", `invalid commit SHA: ${sha}`);
    }
  }
}

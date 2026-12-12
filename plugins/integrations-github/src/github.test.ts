import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import http from "node:http";
import type { AddressInfo } from "node:net";
import { PassThrough } from "node:stream";
import test from "node:test";
import {
  JSONRPC_VERSION,
  PluginHostClient,
  RPC_METHODS,
  validatePluginManifest,
} from "../../../packages/plugin-sdk/src/index.ts";
import {
  attachGitHubPlugin,
  BoundedAutoReworkController,
  defaultAutoReworkPolicy,
  evaluateAutoReworkPolicy,
  GitHubApiClient,
  GitHubIntegrationError,
  GitHubIntegrationService,
  InMemoryOperationLedger,
  type GitHubCheckRunDTO,
  type GitHubPullRequestDTO,
  type GitHubReviewCommentDTO,
} from "./index.ts";

const SHA_OLD = "0123456789abcdef0123456789abcdef01234567";
const SHA_NEW = "fedcba9876543210fedcba9876543210fedcba98";
const REPO = "Rycen7822/NeoWarp";

interface FakeGitHubServer {
  readonly baseUrl: string;
  readonly pullRequests: Map<number, GitHubPullRequestDTO>;
  readonly reviewComments: Map<number, GitHubReviewCommentDTO[]>;
  readonly checkRunsByRef: Map<string, GitHubCheckRunDTO[]>;
  postPRCount: number;
  patchPRCount: number;
  postReplyCount: number;
  failNextPRCreateWith500: boolean;
  createPRBefore500: boolean;
  close(): Promise<void>;
}

async function startFakeGitHubServer(): Promise<FakeGitHubServer> {
  const pullRequests = new Map<number, GitHubPullRequestDTO>();
  const reviewComments = new Map<number, GitHubReviewCommentDTO[]>();
  const checkRunsByRef = new Map<string, GitHubCheckRunDTO[]>();
  let nextPRNumber = 42;
  let nextCommentId = 500;

  const state: FakeGitHubServer = {
    baseUrl: "",
    pullRequests,
    reviewComments,
    checkRunsByRef,
    postPRCount: 0,
    patchPRCount: 0,
    postReplyCount: 0,
    failNextPRCreateWith500: false,
    createPRBefore500: false,
    close: async () => undefined,
  };

  const server = http.createServer((req, res) => {
    const url = new URL(req.url ?? "/", "http://127.0.0.1");
    const method = req.method ?? "GET";
    const chunks: Buffer[] = [];
    req.on("data", (c: Buffer) => chunks.push(c));
    req.on("end", () => {
      const rawBody = Buffer.concat(chunks).toString("utf8");
      const json = rawBody.length > 0 ? (JSON.parse(rawBody) as Record<string, unknown>) : {};
      const send = (status: number, payload: unknown): void => {
        res.statusCode = status;
        res.setHeader("content-type", "application/json");
        res.end(JSON.stringify(payload));
      };

      const pullsPath = `/repos/${REPO}/pulls`;
      if (method === "GET" && url.pathname === pullsPath) {
        const headParam = url.searchParams.get("head") ?? "";
        const baseParam = url.searchParams.get("base") ?? "";
        const headBranch = headParam.includes(":") ? headParam.split(":")[1] : headParam;
        const list = [...pullRequests.values()].filter((pr) => {
          if (headBranch && pr.head.ref !== headBranch) {
            return false;
          }
          if (baseParam && pr.base.ref !== baseParam) {
            return false;
          }
          return true;
        });
        send(200, list);
        return;
      }

      if (method === "POST" && url.pathname === pullsPath) {
        state.postPRCount += 1;
        const createItem = (): GitHubPullRequestDTO => {
          const num = nextPRNumber;
          nextPRNumber += 1;
          const dto: GitHubPullRequestDTO = {
            number: num,
            state: "open",
            draft: Boolean(json["draft"]),
            title: String(json["title"] ?? ""),
            body: String(json["body"] ?? ""),
            html_url: `https://github.com/${REPO}/pull/${num}`,
            head: { ref: String(json["head"] ?? ""), sha: SHA_OLD },
            base: { ref: String(json["base"] ?? "main"), sha: SHA_NEW },
          };
          pullRequests.set(num, dto);
          return dto;
        };
        if (state.failNextPRCreateWith500) {
          state.failNextPRCreateWith500 = false;
          if (state.createPRBefore500) {
            state.createPRBefore500 = false;
            createItem();
          }
          send(502, { message: "upstream gateway timeout after write" });
          return;
        }
        send(201, createItem());
        return;
      }

      const prMatch = url.pathname.match(/^\/repos\/Rycen7822\/NeoWarp\/pulls\/(\d+)$/);
      if (prMatch !== null) {
        const num = Number.parseInt(prMatch[1] ?? "0", 10);
        const existing = pullRequests.get(num);
        if (existing === undefined) {
          send(404, { message: "not found" });
          return;
        }
        if (method === "GET") {
          send(200, existing);
          return;
        }
        if (method === "PATCH") {
          state.patchPRCount += 1;
          const updated: GitHubPullRequestDTO = {
            ...existing,
            title: typeof json["title"] === "string" ? json["title"] : existing.title,
            body: typeof json["body"] === "string" ? json["body"] : existing.body,
            state:
              json["state"] === "open" || json["state"] === "closed"
                ? json["state"]
                : existing.state,
          };
          pullRequests.set(num, updated);
          send(200, updated);
          return;
        }
      }

      const commentsMatch = url.pathname.match(
        /^\/repos\/Rycen7822\/NeoWarp\/pulls\/(\d+)\/comments$/,
      );
      if (method === "GET" && commentsMatch !== null) {
        const num = Number.parseInt(commentsMatch[1] ?? "0", 10);
        send(200, reviewComments.get(num) ?? []);
        return;
      }

      const replyMatch = url.pathname.match(
        /^\/repos\/Rycen7822\/NeoWarp\/pulls\/(\d+)\/comments\/(\d+)\/replies$/,
      );
      if (method === "POST" && replyMatch !== null) {
        state.postReplyCount += 1;
        const prNum = Number.parseInt(replyMatch[1] ?? "0", 10);
        const parentId = Number.parseInt(replyMatch[2] ?? "0", 10);
        const id = nextCommentId;
        nextCommentId += 1;
        const comment: GitHubReviewCommentDTO = {
          id,
          in_reply_to_id: parentId,
          body: String(json["body"] ?? ""),
          html_url: `https://github.com/${REPO}/pull/${prNum}#discussion_r${id}`,
        };
        const arr = reviewComments.get(prNum) ?? [];
        arr.push(comment);
        reviewComments.set(prNum, arr);
        send(201, comment);
        return;
      }

      const checksMatch = url.pathname.match(
        /^\/repos\/Rycen7822\/NeoWarp\/commits\/([^/]+)\/check-runs$/,
      );
      if (method === "GET" && checksMatch !== null) {
        const ref = decodeURIComponent(checksMatch[1] ?? "");
        const runs = checkRunsByRef.get(ref) ?? [];
        send(200, { total_count: runs.length, check_runs: runs });
        return;
      }

      send(404, { message: `unhandled ${method} ${url.pathname}` });
    });
  });

  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", () => resolve()));
  const addr = server.address() as AddressInfo;
  return {
    ...state,
    get postPRCount() {
      return state.postPRCount;
    },
    set postPRCount(v: number) {
      state.postPRCount = v;
    },
    get patchPRCount() {
      return state.patchPRCount;
    },
    set patchPRCount(v: number) {
      state.patchPRCount = v;
    },
    get postReplyCount() {
      return state.postReplyCount;
    },
    set postReplyCount(v: number) {
      state.postReplyCount = v;
    },
    get failNextPRCreateWith500() {
      return state.failNextPRCreateWith500;
    },
    set failNextPRCreateWith500(v: boolean) {
      state.failNextPRCreateWith500 = v;
    },
    get createPRBefore500() {
      return state.createPRBefore500;
    },
    set createPRBefore500(v: boolean) {
      state.createPRBefore500 = v;
    },
    baseUrl: `http://127.0.0.1:${addr.port}`,
    close: () =>
      new Promise<void>((resolve, reject) =>
        server.close((err) => (err ? reject(err) : resolve())),
      ),
  };
}

test("neowarp-plugin.json manifest conforms to plugin-sdk schema", () => {
  const manifestUrl = new URL("../neowarp-plugin.json", import.meta.url);
  const raw = JSON.parse(readFileSync(manifestUrl, "utf8")) as unknown;
  const errors = validatePluginManifest(raw);
  assert.deepEqual(errors, []);
});

test("duplicate-PR prevention across retries, remote discovery, and ledger invariants", async (t) => {
  const stub = await startFakeGitHubServer();
  t.after(async () => stub.close());

  const ledger = new InMemoryOperationLedger();
  const service = new GitHubIntegrationService({
    api: new GitHubApiClient({ baseUrl: stub.baseUrl }),
    ledger,
  });

  // 1. Direct beginCreate without duplicate check MUST be rejected.
  const uncheckedOp = await ledger.ensurePending({
    operation_id: "op-unchecked",
    idempotency_key: "key-unchecked",
    kind: "github.pr.create",
    repo: REPO,
    head_commit_sha: SHA_OLD,
  });
  await assert.rejects(
    ledger.beginCreate(uncheckedOp.operation_id),
    (err: unknown) =>
      err instanceof GitHubIntegrationError && err.code === "ERR_DUPLICATE_CHECK_REQUIRED",
  );

  // 2. First create runs duplicate check -> creates PR #42.
  const first = await service.createPR({
    operation_id: "op-pr-1",
    idempotency_key: "idem-pr-1",
    repo: REPO,
    branch: "neowarp/p3-fix",
    base_branch: "main",
    head_commit_sha: SHA_OLD,
    title: "feat: P3 integration",
    body: "Automated PR body",
    draft: true,
  });
  assert.equal(first.created, true);
  assert.equal(first.reused, false);
  assert.equal(first.binding.pr_number, 42);
  assert.equal(first.operation.external_id, "42");
  assert.equal(stub.postPRCount, 1);

  // 3. Retry with same idempotency_key MUST NOT create a duplicate PR.
  const retry = await service.createPR({
    operation_id: "op-pr-1",
    idempotency_key: "idem-pr-1",
    repo: REPO,
    branch: "neowarp/p3-fix",
    base_branch: "main",
    head_commit_sha: SHA_OLD,
    title: "feat: P3 integration",
    body: "Automated PR body",
    draft: true,
  });
  assert.equal(retry.created, false);
  assert.equal(retry.reused, true);
  assert.equal(retry.binding.pr_number, 42);
  assert.equal(stub.postPRCount, 1);

  // 4. New operation targeting an already-open remote PR discovers it via mandatory duplicate check.
  const discovered = await service.createPR({
    operation_id: "op-pr-2",
    idempotency_key: "idem-pr-2",
    repo: REPO,
    branch: "neowarp/p3-fix",
    base_branch: "main",
    head_commit_sha: SHA_OLD,
    title: "feat: duplicate attempt",
    body: "Should bind PR #42",
  });
  assert.equal(discovered.created, false);
  assert.equal(discovered.reused, true);
  assert.equal(discovered.binding.pr_number, 42);
  assert.equal(stub.postPRCount, 1);

  // 5. Ambiguous 502 after remote write marks outcome_unknown -> retry blocked until reconciled.
  stub.failNextPRCreateWith500 = true;
  stub.createPRBefore500 = true;
  await assert.rejects(
    service.createPR({
      operation_id: "op-pr-ambig",
      idempotency_key: "idem-pr-ambig",
      repo: REPO,
      branch: "neowarp/ambig",
      base_branch: "main",
      head_commit_sha: SHA_OLD,
      title: "ambiguous PR",
      body: "body",
    }),
    (err: unknown) => err instanceof GitHubIntegrationError && err.code === "ERR_GITHUB_API",
  );
  const ambigOp = await ledger.getByIdempotencyKey("idem-pr-ambig");
  assert.equal(ambigOp?.state, "outcome_unknown");

  await assert.rejects(
    service.createPR({
      operation_id: "op-pr-ambig",
      idempotency_key: "idem-pr-ambig",
      repo: REPO,
      branch: "neowarp/ambig",
      base_branch: "main",
      head_commit_sha: SHA_OLD,
      title: "ambiguous PR",
      body: "body",
    }),
    (err: unknown) =>
      err instanceof GitHubIntegrationError &&
      err.code === "ERR_OUTCOME_UNKNOWN_REQUIRES_RECONCILIATION",
  );
  assert.equal(stub.postPRCount, 2);

  const reconciled = await service.reconcilePRCreate("idem-pr-ambig", "neowarp/ambig", "main");
  assert.notEqual(reconciled, null);
  assert.equal(reconciled?.binding.pr_number, 43);
  assert.equal(reconciled?.operation.state, "succeeded");
  assert.equal(stub.postPRCount, 2);
});

test("review comment reply deduplicates on retry and binds comment_id", async (t) => {
  const stub = await startFakeGitHubServer();
  t.after(async () => stub.close());

  const service = new GitHubIntegrationService({
    api: new GitHubApiClient({ baseUrl: stub.baseUrl }),
  });

  const first = await service.replyToReviewComment({
    operation_id: "op-cmt-1",
    idempotency_key: "idem-cmt-1",
    repo: REPO,
    pr_number: 42,
    in_reply_to_id: 99,
    head_commit_sha: SHA_OLD,
    body: "Fixed in latest commit.",
  });
  assert.equal(first.created, true);
  assert.equal(first.binding.comment_id, "500");
  assert.equal(stub.postReplyCount, 1);

  // Same key retry reuses without posting again.
  const retry = await service.replyToReviewComment({
    operation_id: "op-cmt-1",
    idempotency_key: "idem-cmt-1",
    repo: REPO,
    pr_number: 42,
    in_reply_to_id: 99,
    head_commit_sha: SHA_OLD,
    body: "Fixed in latest commit.",
  });
  assert.equal(retry.created, false);
  assert.equal(retry.reused, true);
  assert.equal(retry.binding.comment_id, "500");
  assert.equal(stub.postReplyCount, 1);

  // Fresh ledger still discovers existing reply via remote duplicate check.
  const freshService = new GitHubIntegrationService({
    api: new GitHubApiClient({ baseUrl: stub.baseUrl }),
  });
  const remoteDiscovered = await freshService.replyToReviewComment({
    operation_id: "op-cmt-1-replay",
    idempotency_key: "idem-cmt-1",
    repo: REPO,
    pr_number: 42,
    in_reply_to_id: 99,
    head_commit_sha: SHA_OLD,
    body: "Fixed in latest commit.",
  });
  assert.equal(remoteDiscovered.created, false);
  assert.equal(remoteDiscovered.reused, true);
  assert.equal(remoteDiscovered.binding.comment_id, "500");
  assert.equal(stub.postReplyCount, 1);
});

test("strict head_commit_sha CI verification rejects stale green checks and passes exact SHA", async (t) => {
  const stub = await startFakeGitHubServer();
  t.after(async () => stub.close());

  stub.pullRequests.set(42, {
    number: 42,
    state: "open",
    draft: false,
    title: "PR 42",
    body: "",
    html_url: `https://github.com/${REPO}/pull/42`,
    head: { ref: "neowarp/p3-fix", sha: SHA_NEW },
    base: { ref: "main", sha: SHA_OLD },
  });

  // Stale green check run recorded on SHA_OLD returned when querying branch/ref for SHA_NEW.
  stub.checkRunsByRef.set(SHA_NEW, [
    {
      id: 1001,
      name: "go-test",
      head_sha: SHA_OLD,
      status: "completed",
      conclusion: "success",
      completed_at: "2026-12-12T00:00:00Z",
    },
  ]);

  const service = new GitHubIntegrationService({
    api: new GitHubApiClient({ baseUrl: stub.baseUrl }),
  });

  // 1. Green check from older SHA_OLD MUST NEVER mark SHA_NEW as passed.
  const staleRes = await service.verifyCIChecks({
    repo: REPO,
    pr_number: 42,
    expected_head_commit_sha: SHA_NEW,
    required_checks: ["go-test"],
  });
  assert.equal(staleRes.passed, false);
  assert.equal(staleRes.status, "stale_commit_mismatch");
  assert.equal(staleRes.stale_checks.length, 1);
  assert.equal(staleRes.passing_checks.length, 0);

  // 2. PR head SHA mismatch also returns stale_commit_mismatch cleanly.
  const prHeadMismatch = await service.verifyCIChecks({
    repo: REPO,
    pr_number: 42,
    expected_head_commit_sha: SHA_OLD,
  });
  assert.equal(prHeadMismatch.passed, false);
  assert.equal(prHeadMismatch.status, "stale_commit_mismatch");
  assert.equal(prHeadMismatch.observed_pr_head_sha, SHA_NEW);

  // 2b. Mixed fresh + uncovered stale green check MUST still fail as stale_commit_mismatch.
  stub.checkRunsByRef.set(SHA_NEW, [
    {
      id: 1004,
      name: "lint",
      head_sha: SHA_NEW,
      status: "completed",
      conclusion: "success",
    },
    {
      id: 1005,
      name: "go-test",
      head_sha: SHA_OLD,
      status: "completed",
      conclusion: "success",
    },
  ]);
  const mixedStale = await service.verifyCIChecks({
    repo: REPO,
    pr_number: 42,
    expected_head_commit_sha: SHA_NEW,
  });
  assert.equal(mixedStale.passed, false);
  assert.equal(mixedStale.status, "stale_commit_mismatch");
  assert.equal(mixedStale.stale_checks.length, 1);

  // 3. Exact-SHA green checks pass cleanly.
  stub.checkRunsByRef.set(SHA_NEW, [
    {
      id: 1002,
      name: "go-test",
      head_sha: SHA_NEW,
      status: "completed",
      conclusion: "success",
      completed_at: "2026-12-12T00:05:00Z",
    },
    {
      id: 1003,
      name: "ts-test",
      head_sha: SHA_NEW,
      status: "completed",
      conclusion: "success",
      completed_at: "2026-12-12T00:05:01Z",
    },
  ]);
  const passRes = await service.verifyCIChecks({
    repo: REPO,
    pr_number: 42,
    expected_head_commit_sha: SHA_NEW,
    required_checks: ["go-test", "ts-test"],
  });
  assert.equal(passRes.passed, true);
  assert.equal(passRes.status, "passed");
  assert.equal(passRes.passing_checks.length, 2);
  assert.equal(passRes.stale_checks.length, 0);
});

test("bounded auto-rework loop enforces exact SHA, cooldown, same-error cutoff, and max rounds", () => {
  let clockMs = 1_000_000;
  const controller = new BoundedAutoReworkController(
    {
      ...defaultAutoReworkPolicy(),
      max_rounds: 3,
      max_consecutive_same_error: 2,
      cooldown_ms: 30_000,
    },
    () => clockMs,
  );

  // Stale SHA event is rejected without advancing rounds.
  const stale = controller.evaluateAndAdvance({
    pr_key: `${REPO}#42`,
    trigger: "ci_failure",
    pr_head_commit_sha: SHA_NEW,
    event_head_commit_sha: SHA_OLD,
    error_fingerprint: "lint-err-1",
  });
  assert.equal(stale.decision.allowed, false);
  assert.equal(stale.decision.reason, "stale_head_commit_sha");
  assert.equal(stale.state.completed_rounds, 0);

  // Round 1 allowed.
  const r1 = controller.evaluateAndAdvance({
    pr_key: `${REPO}#42`,
    trigger: "ci_failure",
    pr_head_commit_sha: SHA_NEW,
    event_head_commit_sha: SHA_NEW,
    error_fingerprint: "err-A",
  });
  assert.equal(r1.decision.allowed, true);
  assert.equal(r1.state.completed_rounds, 1);

  // Immediate retry blocked by cooldown.
  clockMs += 5_000;
  const cooled = controller.evaluateAndAdvance({
    pr_key: `${REPO}#42`,
    trigger: "ci_failure",
    pr_head_commit_sha: SHA_NEW,
    event_head_commit_sha: SHA_NEW,
    error_fingerprint: "err-A",
  });
  assert.equal(cooled.decision.allowed, false);
  assert.equal(cooled.decision.reason, "cooldown_active");

  // After cooldown, 2nd identical error round allowed (reaches consecutive=2).
  clockMs += 30_000;
  const r2 = controller.evaluateAndAdvance({
    pr_key: `${REPO}#42`,
    trigger: "ci_failure",
    pr_head_commit_sha: SHA_NEW,
    event_head_commit_sha: SHA_NEW,
    error_fingerprint: "err-A",
  });
  assert.equal(r2.decision.allowed, true);
  assert.equal(r2.state.consecutive_same_error, 2);

  // 3rd identical error hits consecutive same-error cutoff and requires approval.
  clockMs += 30_000;
  const repeatCut = controller.evaluateAndAdvance({
    pr_key: `${REPO}#42`,
    trigger: "ci_failure",
    pr_head_commit_sha: SHA_NEW,
    event_head_commit_sha: SHA_NEW,
    error_fingerprint: "err-A",
  });
  assert.equal(repeatCut.decision.allowed, false);
  assert.equal(repeatCut.decision.require_approval, true);
  assert.equal(repeatCut.decision.reason, "max_consecutive_same_error");

  // A new distinct error allows round 3, then max_rounds=3 stops round 4.
  const r3 = controller.evaluateAndAdvance({
    pr_key: `${REPO}#42`,
    trigger: "review_changes_requested",
    pr_head_commit_sha: SHA_NEW,
    event_head_commit_sha: SHA_NEW,
    error_fingerprint: "err-B",
  });
  assert.equal(r3.decision.allowed, true);
  assert.equal(r3.state.completed_rounds, 3);

  clockMs += 30_000;
  const maxCut = controller.evaluateAndAdvance({
    pr_key: `${REPO}#42`,
    trigger: "review_changes_requested",
    pr_head_commit_sha: SHA_NEW,
    event_head_commit_sha: SHA_NEW,
    error_fingerprint: "err-C",
  });
  assert.equal(maxCut.decision.allowed, false);
  assert.equal(maxCut.decision.require_approval, true);
  assert.equal(maxCut.decision.reason, "max_rounds_reached");
});

test("JSON-RPC plugin host activates, executes github.ci.verify, and deactivates cleanly", async (t) => {
  const stub = await startFakeGitHubServer();
  t.after(async () => stub.close());

  stub.checkRunsByRef.set(SHA_NEW, [
    {
      id: 2001,
      name: "ci",
      head_sha: SHA_NEW,
      status: "completed",
      conclusion: "success",
    },
  ]);

  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();
  const responses: Array<Record<string, unknown>> = [];
  pluginToHost.on("data", (buf: Buffer) => {
    for (const line of buf.toString("utf8").split("\n")) {
      if (line.trim().length > 0) {
        responses.push(JSON.parse(line) as Record<string, unknown>);
      }
    }
  });

  const client = new PluginHostClient({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
  });
  const handle = attachGitHubPlugin(client, { baseUrl: stub.baseUrl });
  client.start();

  const sendReq = async (id: number, method: string, params?: unknown): Promise<Record<string, unknown>> => {
    const before = responses.length;
    hostToPlugin.write(`${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id, method, params })}\n`);
    for (let i = 0; i < 50 && responses.length === before; i += 1) {
      await new Promise((r) => setTimeout(r, 10));
    }
    return responses[responses.length - 1] ?? {};
  };

  await sendReq(1, RPC_METHODS.PLUGIN_ACTIVATE);
  assert.equal(handle.isActive(), true);

  const verifyResp = await sendReq(2, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "github.ci.verify",
    args: { repo: REPO, expected_head_commit_sha: SHA_NEW },
  });
  const result = verifyResp["result"] as { passed: boolean; status: string };
  assert.equal(result.passed, true);
  assert.equal(result.status, "passed");

  const badResp = await sendReq(3, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "github.pr.create",
    args: {},
  });
  const badErr = badResp["error"] as { code: number } | undefined;
  assert.equal(badErr?.code, -32602);

  // Malformed null params, null args, and URL path-injection pr_number return INVALID_PARAMS (-32602).
  const nullParams = await sendReq(4, RPC_METHODS.PLUGIN_INVOKE_COMMAND, null);
  assert.equal((nullParams["error"] as { code: number } | undefined)?.code, -32602);

  const pathInject = await sendReq(5, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "github.ci.verify",
    args: {
      repo: REPO,
      expected_head_commit_sha: SHA_NEW,
      pr_number: "../issues",
    },
  });
  assert.equal((pathInject["error"] as { code: number } | undefined)?.code, -32602);

  await sendReq(6, RPC_METHODS.PLUGIN_DEACTIVATE);
  assert.equal(handle.isActive(), false);
  client.close();
});

test("NaN rework bypass, verifyCIChecks arg validation, and reconcilePRCreate guards fail closed", async (t) => {
  const stub = await startFakeGitHubServer();
  t.after(async () => stub.close());

  const pol = defaultAutoReworkPolicy();
  for (const badReq of [
    {
      trigger: "ci_failure" as const,
      pr_head_commit_sha: SHA_NEW,
      event_head_commit_sha: SHA_NEW,
      completed_rounds: Number.NaN,
      consecutive_same_error: 0,
      budget_exhausted: false,
      since_last_round_ms: 60_000,
    },
    {
      trigger: "ci_failure" as const,
      pr_head_commit_sha: SHA_NEW,
      event_head_commit_sha: SHA_NEW,
      completed_rounds: 0,
      consecutive_same_error: Number.NaN,
      budget_exhausted: false,
      since_last_round_ms: 60_000,
    },
    {
      trigger: "ci_failure" as const,
      pr_head_commit_sha: SHA_NEW,
      event_head_commit_sha: SHA_NEW,
      completed_rounds: 1,
      consecutive_same_error: 0,
      budget_exhausted: false,
      since_last_round_ms: Number.NaN,
    },
  ]) {
    assert.throws(
      () => evaluateAutoReworkPolicy(pol, badReq),
      (err: unknown) =>
        err instanceof GitHubIntegrationError && err.code === "ERR_INVALID_REWORK_REQUEST",
    );
  }

  const ledger = new InMemoryOperationLedger();
  const service = new GitHubIntegrationService({
    api: new GitHubApiClient({ baseUrl: stub.baseUrl }),
    ledger,
  });

  // Invalid pr_number, check_ref, required_checks rejected before HTTP call.
  await assert.rejects(
    service.verifyCIChecks({
      repo: REPO,
      expected_head_commit_sha: SHA_NEW,
      pr_number: "../issues" as unknown as number,
    }),
    (err: unknown) =>
      err instanceof GitHubIntegrationError && err.code === "ERR_INVALID_GITHUB_BINDING",
  );
  await assert.rejects(
    service.verifyCIChecks({
      repo: REPO,
      expected_head_commit_sha: SHA_NEW,
      required_checks: [""],
    }),
    (err: unknown) =>
      err instanceof GitHubIntegrationError && err.code === "ERR_INVALID_GITHUB_BINDING",
  );

  // reconcilePRCreate rejects non-PR ops and non-outcome_unknown states.
  await ledger.ensurePending({
    operation_id: "op-comment-only",
    idempotency_key: "idem-comment-only",
    kind: "github.comment.create",
    repo: REPO,
    head_commit_sha: SHA_OLD,
  });
  await assert.rejects(
    service.reconcilePRCreate("idem-comment-only", "neowarp/b", "main"),
    (err: unknown) => err instanceof GitHubIntegrationError && err.code === "ERR_INVALID_OPERATION",
  );
  await ledger.ensurePending({
    operation_id: "op-pr-pending",
    idempotency_key: "idem-pr-pending",
    kind: "github.pr.create",
    repo: REPO,
    head_commit_sha: SHA_OLD,
  });
  await assert.rejects(
    service.reconcilePRCreate("idem-pr-pending", "neowarp/b", "main"),
    (err: unknown) => err instanceof GitHubIntegrationError && err.code === "ERR_INVALID_OPERATION",
  );
});

test("concurrent createPR calls with identical idempotency_key never create duplicate PRs", async (t) => {
  const stub = await startFakeGitHubServer();
  t.after(async () => stub.close());

  const service = new GitHubIntegrationService({
    api: new GitHubApiClient({ baseUrl: stub.baseUrl }),
  });

  const req = {
    operation_id: "op-race-1",
    idempotency_key: "idem-race-1",
    repo: REPO,
    branch: "neowarp/race-branch",
    base_branch: "main",
    head_commit_sha: SHA_OLD,
    title: "race PR",
    body: "body",
  };
  const results = await Promise.allSettled([service.createPR(req), service.createPR(req)]);
  const fulfilled = results.filter((r) => r.status === "fulfilled");
  assert.ok(fulfilled.length >= 1);
  assert.equal(stub.postPRCount, 1);
});

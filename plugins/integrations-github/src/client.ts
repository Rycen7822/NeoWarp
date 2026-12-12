import {
  GitHubIntegrationError,
  isValidRepoSlug,
  type CheckConclusion,
  type CheckStatus,
  type GitHubPRState,
} from "./types.ts";

export interface GitHubApiClientOptions {
  readonly baseUrl: string;
  readonly token?: string;
  readonly timeoutMs?: number;
}

export interface GitHubPullRequestDTO {
  readonly number: number;
  readonly state: GitHubPRState;
  readonly draft: boolean;
  readonly title: string;
  readonly body: string;
  readonly html_url: string;
  readonly head: {
    readonly ref: string;
    readonly sha: string;
  };
  readonly base: {
    readonly ref: string;
    readonly sha?: string;
  };
}

export interface GitHubReviewCommentDTO {
  readonly id: number;
  readonly in_reply_to_id?: number;
  readonly body: string;
  readonly html_url: string;
  readonly commit_id?: string;
}

export interface GitHubCheckRunDTO {
  readonly id: number;
  readonly name: string;
  readonly head_sha: string;
  readonly status: CheckStatus;
  readonly conclusion: CheckConclusion | null;
  readonly details_url?: string;
  readonly completed_at?: string | null;
}

export interface GitHubCheckRunsResponse {
  readonly total_count: number;
  readonly check_runs: readonly GitHubCheckRunDTO[];
}

export class GitHubApiClient {
  private readonly baseUrl: string;
  private readonly token?: string;
  private readonly timeoutMs: number;

  constructor(options: GitHubApiClientOptions) {
    this.baseUrl = options.baseUrl.replace(/\/+$/, "");
    if (options.token !== undefined) {
      this.token = options.token;
    }
    this.timeoutMs = options.timeoutMs ?? 15_000;
  }

  async listPullRequests(
    repo: string,
    query: { readonly head?: string; readonly base?: string; readonly state?: "open" | "all" },
  ): Promise<readonly GitHubPullRequestDTO[]> {
    this.assertRepo(repo);
    const params = new URLSearchParams();
    if (query.head !== undefined && query.head.length > 0) {
      params.set("head", query.head);
    }
    if (query.base !== undefined && query.base.length > 0) {
      params.set("base", query.base);
    }
    params.set("state", query.state ?? "open");
    return this.request<readonly GitHubPullRequestDTO[]>(
      "GET",
      `/repos/${repo}/pulls?${params.toString()}`,
    );
  }

  async getPullRequest(repo: string, prNumber: number): Promise<GitHubPullRequestDTO> {
    this.assertRepo(repo);
    this.assertPositiveInt(prNumber, "pr_number");
    return this.request<GitHubPullRequestDTO>("GET", `/repos/${repo}/pulls/${prNumber}`);
  }

  async createPullRequest(
    repo: string,
    payload: {
      readonly title: string;
      readonly body: string;
      readonly head: string;
      readonly base: string;
      readonly draft: boolean;
    },
  ): Promise<GitHubPullRequestDTO> {
    this.assertRepo(repo);
    return this.request<GitHubPullRequestDTO>("POST", `/repos/${repo}/pulls`, payload);
  }

  async updatePullRequest(
    repo: string,
    prNumber: number,
    payload: {
      readonly title?: string;
      readonly body?: string;
      readonly state?: "open" | "closed";
      readonly base?: string;
    },
  ): Promise<GitHubPullRequestDTO> {
    this.assertRepo(repo);
    this.assertPositiveInt(prNumber, "pr_number");
    return this.request<GitHubPullRequestDTO>(
      "PATCH",
      `/repos/${repo}/pulls/${prNumber}`,
      payload,
    );
  }

  async listReviewComments(
    repo: string,
    prNumber: number,
  ): Promise<readonly GitHubReviewCommentDTO[]> {
    this.assertRepo(repo);
    this.assertPositiveInt(prNumber, "pr_number");
    return this.request<readonly GitHubReviewCommentDTO[]>(
      "GET",
      `/repos/${repo}/pulls/${prNumber}/comments`,
    );
  }

  async createReviewCommentReply(
    repo: string,
    prNumber: number,
    commentId: number,
    body: string,
  ): Promise<GitHubReviewCommentDTO> {
    this.assertRepo(repo);
    this.assertPositiveInt(prNumber, "pr_number");
    this.assertPositiveInt(commentId, "comment_id");
    return this.request<GitHubReviewCommentDTO>(
      "POST",
      `/repos/${repo}/pulls/${prNumber}/comments/${commentId}/replies`,
      { body },
    );
  }

  async listCheckRunsForRef(repo: string, ref: string): Promise<GitHubCheckRunsResponse> {
    this.assertRepo(repo);
    if (typeof ref !== "string" || ref.trim().length === 0) {
      throw new GitHubIntegrationError("ERR_INVALID_GITHUB_BINDING", "ref must be a non-empty string");
    }
    const encoded = encodeURIComponent(ref);
    return this.request<GitHubCheckRunsResponse>(
      "GET",
      `/repos/${repo}/commits/${encoded}/check-runs`,
    );
  }

  private assertPositiveInt(value: number, field: string): void {
    if (typeof value !== "number" || !Number.isInteger(value) || value <= 0) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_GITHUB_BINDING",
        `${field} must be a positive integer`,
      );
    }
  }

  private assertRepo(repo: string): void {
    if (!isValidRepoSlug(repo)) {
      throw new GitHubIntegrationError(
        "ERR_INVALID_GITHUB_BINDING",
        `invalid GitHub repository slug: ${repo}`,
      );
    }
  }

  private async request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const headers: Record<string, string> = {
      accept: "application/vnd.github+json",
      "user-agent": "neowarp-integrations-github/0.1.0",
    };
    if (this.token !== undefined && this.token.length > 0) {
      headers["authorization"] = `Bearer ${this.token}`;
    }
    if (body !== undefined) {
      headers["content-type"] = "application/json";
    }

    let response: Response;
    try {
      const init: RequestInit = {
        method,
        headers,
        signal: AbortSignal.timeout(this.timeoutMs),
      };
      if (body !== undefined) {
        init.body = JSON.stringify(body);
      }
      response = await fetch(`${this.baseUrl}${path}`, init);
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      throw new GitHubIntegrationError(
        "ERR_GITHUB_API",
        `GitHub API network error (${method} ${path}): ${message}`,
      );
    }

    const text = await response.text();
    if (!response.ok) {
      throw new GitHubIntegrationError(
        "ERR_GITHUB_API",
        `GitHub API ${method} ${path} failed with ${response.status}: ${text}`,
        response.status,
      );
    }
    if (text.trim().length === 0) {
      return undefined as T;
    }
    return JSON.parse(text) as T;
  }
}

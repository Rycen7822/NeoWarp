import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  EXP_REF_PREFIX,
  type CodeSnapshot,
  type ShellCommandExecutor,
} from "./types.ts";

export class DirtyPatchRejectedError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "DirtyPatchRejectedError";
  }
}

export class InvalidSnapshotRefError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "InvalidSnapshotRefError";
  }
}

/**
 * Formats the canonical isolated Git ref for a run: refs/neowarp/exp/<run_id>.
 */
export function formatExpSnapshotRef(runId: string): string {
  const trimmed = runId.trim();
  if (
    trimmed.length === 0 ||
    /[\s/]/.test(trimmed) ||
    trimmed.includes("..")
  ) {
    throw new InvalidSnapshotRefError(`invalid run_id for exp ref: "${runId}"`);
  }
  return `${EXP_REF_PREFIX}${trimmed}`;
}

/**
 * Enforces ADE §8.1 reproducible code snapshot invariant:
 * - Rejects dirty_patch mode and any snapshot marked dirty=true.
 * - Requires either clean_worktree (with commitSha or ref) or
 *   exp_ref (with refs/neowarp/exp/<run_id>).
 */
export function validateCodeSnapshot(snapshot: CodeSnapshot): void {
  if (snapshot.mode === "dirty_patch") {
    throw new DirtyPatchRejectedError(
      "bare dirty patch rejected; use clean worktree commit or refs/neowarp/exp/<run_id>",
    );
  }
  if (snapshot.dirty === true) {
    throw new DirtyPatchRejectedError(
      `${snapshot.mode} snapshot cannot have uncommitted dirty changes`,
    );
  }
  if (snapshot.mode === "clean_worktree") {
    const hasCommit = (snapshot.commitSha ?? "").trim().length > 0;
    const hasRef = (snapshot.ref ?? "").trim().length > 0;
    if (!hasCommit && !hasRef) {
      throw new InvalidSnapshotRefError("clean_worktree requires commitSha or ref");
    }
    return;
  }
  if (snapshot.mode === "exp_ref") {
    const ref = snapshot.ref ?? "";
    if (!ref.startsWith(EXP_REF_PREFIX)) {
      throw new InvalidSnapshotRefError(
        `exp_ref "${ref}" must start with "${EXP_REF_PREFIX}"`,
      );
    }
    const suffix = ref.slice(EXP_REF_PREFIX.length);
    if (suffix.length === 0 || /[\s/]/.test(suffix) || suffix.includes("..")) {
      throw new InvalidSnapshotRefError(`invalid exp_ref suffix in "${ref}"`);
    }
    return;
  }
  throw new InvalidSnapshotRefError(`unknown snapshot mode: "${String(snapshot.mode)}"`);
}

export interface CaptureSnapshotOptions {
  readonly runId: string;
  readonly workspaceRoot: string;
  readonly exec: ShellCommandExecutor;
  /**
   * When true and worktree is dirty, creates an isolated commit ref at
   * refs/neowarp/exp/<run_id> without mutating HEAD. When false, dirty
   * worktrees are rejected with DirtyPatchRejectedError.
   */
  readonly allowExpRefSnapshot?: boolean;
}

/**
 * Captures a reproducible Git CodeSnapshot for an experiment run.
 * Never permits bare dirty-patch-only runs.
 */
export async function captureCodeSnapshot(
  options: CaptureSnapshotOptions,
): Promise<CodeSnapshot> {
  const { runId, workspaceRoot, exec } = options;

  const statusRes = await exec(["git", "status", "--porcelain=v1"], workspaceRoot);
  if (statusRes.exitCode !== 0) {
    throw new InvalidSnapshotRefError(
      `git status failed (exit ${statusRes.exitCode}): ${statusRes.stderr.trim()}`,
    );
  }
  const headRes = await exec(["git", "rev-parse", "HEAD"], workspaceRoot);
  if (headRes.exitCode !== 0) {
    throw new InvalidSnapshotRefError(
      `git rev-parse HEAD failed (exit ${headRes.exitCode}): ${headRes.stderr.trim()}`,
    );
  }
  const headSha = headRes.stdout.trim();
  const isDirty = statusRes.stdout.trim().length > 0;

  if (!isDirty) {
    const snap: CodeSnapshot = {
      mode: "clean_worktree",
      commitSha: headSha,
      dirty: false,
    };
    validateCodeSnapshot(snap);
    return snap;
  }

  if (options.allowExpRefSnapshot !== true) {
    throw new DirtyPatchRejectedError(
      "worktree has uncommitted changes; commit cleanly or enable isolated refs/neowarp/exp/<run_id> snapshot",
    );
  }

  const expRef = formatExpSnapshotRef(runId);
  const tmpIndexDir = mkdtempSync(join(tmpdir(), "neowarp-git-index-"));
  const tmpIndexFile = join(tmpIndexDir, "index");
  const indexEnv: Readonly<Record<string, string>> = { GIT_INDEX_FILE: tmpIndexFile };

  let treeSha: string;
  try {
    const readTreeRes = await exec(["git", "read-tree", "HEAD"], workspaceRoot, indexEnv);
    if (readTreeRes.exitCode !== 0) {
      throw new InvalidSnapshotRefError(`git read-tree failed: ${readTreeRes.stderr.trim()}`);
    }
    const addRes = await exec(["git", "add", "-A"], workspaceRoot, indexEnv);
    if (addRes.exitCode !== 0) {
      throw new InvalidSnapshotRefError(`git add -A failed: ${addRes.stderr.trim()}`);
    }
    const treeRes = await exec(["git", "write-tree"], workspaceRoot, indexEnv);
    if (treeRes.exitCode !== 0) {
      throw new InvalidSnapshotRefError(`git write-tree failed: ${treeRes.stderr.trim()}`);
    }
    treeSha = treeRes.stdout.trim();
  } finally {
    rmSync(tmpIndexDir, { recursive: true, force: true });
  }

  const commitRes = await exec(
    [
      "git",
      "commit-tree",
      treeSha,
      "-p",
      headSha,
      "-m",
      `neowarp experiment snapshot ${runId}`,
    ],
    workspaceRoot,
  );
  if (commitRes.exitCode !== 0) {
    throw new InvalidSnapshotRefError(`git commit-tree failed: ${commitRes.stderr.trim()}`);
  }
  const snapshotSha = commitRes.stdout.trim();

  const updateRes = await exec(["git", "update-ref", expRef, snapshotSha], workspaceRoot);
  if (updateRes.exitCode !== 0) {
    throw new InvalidSnapshotRefError(`git update-ref failed: ${updateRes.stderr.trim()}`);
  }

  const snap: CodeSnapshot = {
    mode: "exp_ref",
    commitSha: snapshotSha,
    ref: expRef,
    dirty: false,
  };
  validateCodeSnapshot(snap);
  return snap;
}

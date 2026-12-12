import assert from "node:assert/strict";
import test from "node:test";
import { RPC_ERROR_CODES } from "../../../packages/plugin-sdk/src/index.ts";
import {
  assertPreservedSessionContext,
  assertResumableIdentity,
  buildExactResumeArgv,
  buildPreservedEnv,
  buildSessionIdentityContext,
  resolveProviderStoreDir,
  resolveSessionIdentity,
  SessionIdentityError,
} from "./identity.ts";
import type { SessionCandidate } from "./types.ts";

test("preserves provider ID, WSL distro, workspace dir, CLI config root, env, and session identity", () => {
  const ctx = buildSessionIdentityContext({
    provider: "codex",
    wslDistro: "Ubuntu-24.04",
    workspaceDir: "/home/dev/repo",
    homeDir: "/home/dev",
    env: { CODEX_HOME: "~/.codex-work", FOO: "bar" },
    sessionId: "0196f3a0-1111-7000-8000-000000000001",
    sessionFile: "/home/dev/.codex-work/sessions/2026/12/12/rollout-1.jsonl",
  });

  assert.equal(ctx.provider, "codex");
  assert.equal(ctx.wslDistro, "Ubuntu-24.04");
  assert.equal(ctx.workspaceDir, "/home/dev/repo");
  assert.equal(ctx.cliConfigRoot, "/home/dev/.codex-work");
  assert.equal(
    resolveProviderStoreDir("codex", ctx.cliConfigRoot),
    "/home/dev/.codex-work/sessions",
  );
  assert.deepEqual(buildPreservedEnv(ctx), {
    CODEX_HOME: "/home/dev/.codex-work",
    FOO: "bar",
  });
  assert.deepEqual(buildExactResumeArgv(ctx), [
    "codex",
    "resume",
    "0196f3a0-1111-7000-8000-000000000001",
  ]);
});

test("missing or ambiguous identity returns hard error and NEVER falls back to latest session", () => {
  const candidates: SessionCandidate[] = [
    {
      provider: "claude",
      workspaceDir: "/work/app",
      cliConfigRoot: "/home/dev/.claude",
      sessionId: "sess-older",
      updatedAtMs: 1000,
    },
    {
      provider: "claude",
      workspaceDir: "/work/app",
      cliConfigRoot: "/home/dev/.claude",
      sessionId: "sess-newest",
      updatedAtMs: 9999,
    },
  ];

  // Missing sessionId & no resumeOverride -> hard error (never picks sess-newest).
  const noId = buildSessionIdentityContext({
    provider: "claude",
    workspaceDir: "/work/app",
    homeDir: "/home/dev",
    windowsLocal: false,
  });
  assert.throws(
    () => assertResumableIdentity(noId),
    (err: unknown) =>
      err instanceof SessionIdentityError &&
      err.reason === "missing_identity" &&
      err.code === RPC_ERROR_CODES.NOT_FOUND,
  );
  assert.throws(
    () => resolveSessionIdentity(noId, candidates),
    (err: unknown) => err instanceof SessionIdentityError && err.reason === "missing_identity",
  );

  // Unknown sessionId -> hard missing_identity error (never falls back to sess-newest).
  const unknown = buildSessionIdentityContext({
    provider: "claude",
    workspaceDir: "/work/app",
    homeDir: "/home/dev",
    sessionId: "sess-does-not-exist",
    windowsLocal: false,
  });
  assert.throws(
    () => resolveSessionIdentity(unknown, candidates),
    (err: unknown) => err instanceof SessionIdentityError && err.reason === "missing_identity",
  );

  // Ambiguous distinct candidates sharing an identity -> hard ambiguous_identity error.
  const ambiguousCandidates: SessionCandidate[] = [
    {
      provider: "pi",
      workspaceDir: "/work/app",
      cliConfigRoot: "/home/dev/.pi/agent",
      sessionId: "pi-dup",
      sessionFile: "/home/dev/.pi/agent/sessions/a.jsonl",
      updatedAtMs: 1000,
    },
    {
      provider: "pi",
      workspaceDir: "/work/app",
      cliConfigRoot: "/home/dev/.pi/agent",
      sessionId: "pi-dup",
      sessionFile: "/home/dev/.pi/agent/sessions/b.jsonl",
      updatedAtMs: 9999,
    },
  ];
  const piWant = buildSessionIdentityContext({
    provider: "pi",
    workspaceDir: "/work/app",
    homeDir: "/home/dev",
    sessionId: "pi-dup",
    windowsLocal: false,
  });
  assert.throws(
    () => resolveSessionIdentity(piWant, ambiguousCandidates),
    (err: unknown) =>
      err instanceof SessionIdentityError &&
      err.reason === "ambiguous_identity" &&
      err.code === RPC_ERROR_CODES.OPERATION_CONFLICT,
  );
});

test("rejects forbidden latest-fallback tokens and mismatched host/workspace/config/provider", () => {
  for (const token of ["latest", "--last", "--continue", "-c"]) {
    assert.throws(
      () =>
        buildSessionIdentityContext({
          provider: "codex",
          workspaceDir: "/work/app",
          homeDir: "/home/dev",
          sessionId: token,
        }),
      (err: unknown) =>
        err instanceof SessionIdentityError && err.reason === "forbidden_latest_fallback",
    );
  }

  const bound = buildSessionIdentityContext({
    provider: "hermes",
    wslDistro: "Ubuntu",
    workspaceDir: "/home/dev/proj",
    cliConfigRoot: "/home/dev/.hermes",
    sessionId: "h-123",
  });

  // Wrong WSL distro -> host_mismatch.
  assert.throws(
    () =>
      assertPreservedSessionContext(
        bound,
        buildSessionIdentityContext({
          provider: "hermes",
          wslDistro: "Debian",
          workspaceDir: "/home/dev/proj",
          cliConfigRoot: "/home/dev/.hermes",
          sessionId: "h-123",
        }),
      ),
    (err: unknown) => err instanceof SessionIdentityError && err.reason === "host_mismatch",
  );

  // Wrong workspaceDir -> workspace_mismatch.
  assert.throws(
    () =>
      assertPreservedSessionContext(
        bound,
        buildSessionIdentityContext({
          provider: "hermes",
          wslDistro: "Ubuntu",
          workspaceDir: "/home/dev/other",
          cliConfigRoot: "/home/dev/.hermes",
          sessionId: "h-123",
        }),
      ),
    (err: unknown) => err instanceof SessionIdentityError && err.reason === "workspace_mismatch",
  );

  // Wrong cliConfigRoot -> config_root_mismatch.
  assert.throws(
    () =>
      assertPreservedSessionContext(
        bound,
        buildSessionIdentityContext({
          provider: "hermes",
          wslDistro: "Ubuntu",
          workspaceDir: "/home/dev/proj",
          cliConfigRoot: "/home/dev/.hermes-alt",
          sessionId: "h-123",
        }),
      ),
    (err: unknown) => err instanceof SessionIdentityError && err.reason === "config_root_mismatch",
  );

  // Invalid env var name -> invalid_env.
  assert.throws(
    () =>
      buildSessionIdentityContext({
        provider: "claude",
        workspaceDir: "/home/dev/proj",
        homeDir: "/home/dev",
        env: { "BAD-NAME": "1" },
      }),
    (err: unknown) => err instanceof SessionIdentityError && err.reason === "invalid_env",
  );
});

test("supports Pi exact sessionFile matching, Windows path normalization, and resumeOverride", () => {
  const piWant = buildSessionIdentityContext({
    provider: "pi",
    workspaceDir: "D:\\dev\\NeoWarp-go\\",
    cliConfigRoot: "D:\\cfg\\pi",
    sessionFile: "D:/cfg/pi/sessions/proj/sess-1.jsonl",
    windowsLocal: true,
  });
  const matched = resolveSessionIdentity(piWant, [
    {
      provider: "pi",
      workspaceDir: "d:/dev/neowarp-go",
      cliConfigRoot: "d:\\cfg\\pi\\",
      sessionId: "pi-exact-id",
      sessionFile: "d:\\cfg\\pi\\sessions\\proj\\sess-1.jsonl",
    },
  ]);
  assert.equal(matched.sessionId, "pi-exact-id");
  assert.deepEqual(buildExactResumeArgv(piWant), [
    "pi",
    "--session",
    "D:/cfg/pi/sessions/proj/sess-1.jsonl",
  ]);

  const withOverride = buildSessionIdentityContext({
    provider: "claude",
    workspaceDir: "/work/app",
    homeDir: "/home/dev",
    resumeOverride: "claude --resume custom-exact-id --model sonnet",
  });
  assert.deepEqual(buildExactResumeArgv(withOverride), [
    "claude --resume custom-exact-id --model sonnet",
  ]);
});

test("requires BOTH sessionId and sessionFile to match when both are provided and deduplicates host paths", () => {
  // Wrong sessionId with matching sessionFile MUST reject (never match REAL-ID).
  const mismatch = buildSessionIdentityContext({
    provider: "pi",
    workspaceDir: "/work/app",
    cliConfigRoot: "/home/dev/.pi/agent",
    sessionId: "WRONG-ID",
    sessionFile: "/home/dev/.pi/agent/sessions/a.jsonl",
    windowsLocal: false,
  });
  assert.throws(
    () =>
      resolveSessionIdentity(mismatch, [
        {
          provider: "pi",
          workspaceDir: "/work/app",
          cliConfigRoot: "/home/dev/.pi/agent",
          sessionId: "REAL-ID",
          sessionFile: "/home/dev/.pi/agent/sessions/a.jsonl",
        },
      ]),
    (err: unknown) => err instanceof SessionIdentityError && err.reason === "missing_identity",
  );

  // Duplicate sessionId disambiguated by exact sessionFile resolves unambiguously.
  const exact = buildSessionIdentityContext({
    provider: "pi",
    workspaceDir: "/work/app",
    cliConfigRoot: "/home/dev/.pi/agent",
    sessionId: "pi-dup",
    sessionFile: "/home/dev/.pi/agent/sessions/a.jsonl",
    windowsLocal: false,
  });
  const matched = resolveSessionIdentity(exact, [
    {
      provider: "pi",
      workspaceDir: "/work/app",
      cliConfigRoot: "/home/dev/.pi/agent",
      sessionId: "pi-dup",
      sessionFile: "/home/dev/.pi/agent/sessions/a.jsonl",
    },
    {
      provider: "pi",
      workspaceDir: "/work/app",
      cliConfigRoot: "/home/dev/.pi/agent",
      sessionId: "pi-dup",
      sessionFile: "/home/dev/.pi/agent/sessions/b.jsonl",
    },
  ]);
  assert.equal(matched.sessionFile, "/home/dev/.pi/agent/sessions/a.jsonl");

  // Windows path variants of the same sessionFile deduplicate cleanly via sameHostPath.
  const winWant = buildSessionIdentityContext({
    provider: "pi",
    workspaceDir: "D:\\work\\app",
    cliConfigRoot: "D:\\cfg\\pi",
    sessionId: "pi-win",
    windowsLocal: true,
  });
  const deduped = resolveSessionIdentity(winWant, [
    {
      provider: "pi",
      workspaceDir: "D:\\work\\app",
      cliConfigRoot: "D:\\cfg\\pi",
      sessionId: "pi-win",
      sessionFile: "D:\\cfg\\pi\\sessions\\a.jsonl",
    },
    {
      provider: "pi",
      workspaceDir: "d:/work/app/",
      cliConfigRoot: "d:/cfg/pi/",
      sessionId: "pi-win",
      sessionFile: "d:/cfg/pi/sessions/a.jsonl",
    },
  ]);
  assert.equal(deduped.sessionId, "pi-win");
});

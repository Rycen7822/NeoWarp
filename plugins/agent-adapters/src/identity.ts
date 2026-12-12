import { JsonRpcError, RPC_ERROR_CODES } from "../../../packages/plugin-sdk/src/index.ts";
import {
  isAgentProviderId,
  type AgentProviderId,
  type SessionCandidate,
  type SessionIdentityContext,
} from "./types.ts";

export type SessionIdentityErrorReason =
  | "invalid_provider"
  | "provider_mismatch"
  | "host_mismatch"
  | "workspace_required"
  | "workspace_mismatch"
  | "config_root_required"
  | "config_root_mismatch"
  | "invalid_env"
  | "missing_identity"
  | "ambiguous_identity"
  | "forbidden_latest_fallback";

export class SessionIdentityError extends JsonRpcError {
  readonly reason: SessionIdentityErrorReason;

  constructor(reason: SessionIdentityErrorReason, message: string, data?: unknown) {
    let code: number = RPC_ERROR_CODES.INVALID_PARAMS;
    if (reason === "missing_identity") {
      code = RPC_ERROR_CODES.NOT_FOUND;
    } else if (reason === "ambiguous_identity") {
      code = RPC_ERROR_CODES.OPERATION_CONFLICT;
    }
    super(code, message, data === undefined ? { reason } : { reason, detail: data });
    this.name = "SessionIdentityError";
    this.reason = reason;
  }
}

const PROVIDER_CONFIG_SPEC: Readonly<
  Record<AgentProviderId, { readonly envVar: string; readonly defaultRel: string; readonly subdir: string }>
> = {
  codex: { envVar: "CODEX_HOME", defaultRel: ".codex", subdir: "sessions" },
  claude: { envVar: "CLAUDE_CONFIG_DIR", defaultRel: ".claude", subdir: "projects" },
  pi: { envVar: "PI_CODING_AGENT_DIR", defaultRel: ".pi/agent", subdir: "sessions" },
  hermes: { envVar: "HERMES_HOME", defaultRel: ".hermes", subdir: "terminal-sessions" },
};

const FORBIDDEN_LATEST_TOKENS = new Set([
  "latest",
  "last",
  "--last",
  "--continue",
  "-c",
  "--latest",
]);

export function isValidEnvVarName(name: string): boolean {
  if (name.length === 0) {
    return false;
  }
  for (let i = 0; i < name.length; i += 1) {
    const ch = name.charCodeAt(i);
    const isLetter = (ch >= 65 && ch <= 90) || (ch >= 97 && ch <= 122);
    const isDigit = ch >= 48 && ch <= 57;
    const isUnderscore = ch === 95;
    if (i === 0 && !isLetter && !isUnderscore) {
      return false;
    }
    if (i > 0 && !isLetter && !isDigit && !isUnderscore) {
      return false;
    }
  }
  return true;
}

export function validateEnvironment(
  env: Readonly<Record<string, string>> | undefined,
): Readonly<Record<string, string>> {
  if (env === undefined) {
    return {};
  }
  const copy: Record<string, string> = {};
  for (const [key, value] of Object.entries(env)) {
    if (!isValidEnvVarName(key)) {
      throw new SessionIdentityError("invalid_env", `invalid environment variable name: "${key}"`);
    }
    if (typeof value !== "string") {
      throw new SessionIdentityError("invalid_env", `env value for "${key}" must be a string`);
    }
    copy[key] = value;
  }
  return copy;
}

export function isAbsoluteHostPath(p: string): boolean {
  const trimmed = p.trim();
  if (trimmed.length === 0) {
    return false;
  }
  if (trimmed.startsWith("/")) {
    return true;
  }
  if (/^[a-zA-Z]:[\\/]/.test(trimmed)) {
    return true;
  }
  if (trimmed.startsWith("\\\\")) {
    return true;
  }
  return false;
}

function trimTrailingSeparators(value: string, windows: boolean): string {
  if (windows) {
    const unified = value.replaceAll("/", "\\");
    // Preserve drive root such as C:\
    if (/^[a-zA-Z]:\\+$/.test(unified)) {
      return `${unified.slice(0, 2)}\\`;
    }
    return unified.replace(/\\+$/, "");
  }
  if (/^\/+$/.test(value)) {
    return "/";
  }
  return value.replace(/\/+$/, "");
}

/**
 * Compares two host paths using NeoWarp's host path rules (internal/domain/session.go):
 * - Local Windows hosts normalize separators and ASCII-fold case.
 * - WSL and Unix hosts compare exact paths after trimming trailing '/'.
 */
export function sameHostPath(
  a: string,
  b: string,
  wslDistro?: string,
  windowsLocal?: boolean,
): boolean {
  const isWinLocal =
    (wslDistro === undefined || wslDistro.trim().length === 0) &&
    (windowsLocal ?? process.platform === "win32");
  const normA = trimTrailingSeparators(a.trim(), isWinLocal);
  const normB = trimTrailingSeparators(b.trim(), isWinLocal);
  if (isWinLocal) {
    return normA.toLowerCase() === normB.toLowerCase();
  }
  return normA === normB;
}

function joinSlash(base: string, child: string): string {
  const b = base.replace(/[\\/]+$/, "");
  const c = child.replace(/^[\\/]+/, "");
  if (b.length === 0) {
    return `/${c}`;
  }
  return `${b}/${c}`;
}

export function resolveCliConfigRoot(opts: {
  readonly provider: AgentProviderId;
  readonly workspaceDir: string;
  readonly homeDir?: string;
  readonly cliConfigRoot?: string;
  readonly env: Readonly<Record<string, string>>;
  readonly wslDistro?: string;
  readonly windowsLocal?: boolean;
}): string {
  const spec = PROVIDER_CONFIG_SPEC[opts.provider];
  const explicit = opts.cliConfigRoot?.trim();
  const envVal = opts.env[spec.envVar]?.trim();
  const isWinLocal =
    (opts.wslDistro === undefined || opts.wslDistro.trim().length === 0) &&
    (opts.windowsLocal ?? process.platform === "win32");

  let base = explicit && explicit.length > 0 ? explicit : envVal;
  if (!base || base.length === 0) {
    const home = opts.homeDir?.trim();
    if (!home || home.length === 0) {
      throw new SessionIdentityError(
        "config_root_required",
        `cannot resolve CLI config root for ${opts.provider}: set cliConfigRoot, ${spec.envVar}, or homeDir`,
      );
    }
    if (isWinLocal && opts.provider === "hermes" && opts.env["LOCALAPPDATA"]?.trim()) {
      base = joinSlash(opts.env["LOCALAPPDATA"].trim(), "hermes");
    } else {
      base = joinSlash(home, spec.defaultRel);
    }
  } else if (base.startsWith("~")) {
    const home = opts.homeDir?.trim();
    if (!home || home.length === 0) {
      throw new SessionIdentityError(
        "config_root_required",
        `tilde CLI config root "${base}" requires homeDir`,
      );
    }
    const rest = base.slice(1).replace(/^[\\/]+/, "");
    base = rest.length === 0 ? home : joinSlash(home, rest);
  } else if (!isAbsoluteHostPath(base)) {
    base = joinSlash(opts.workspaceDir, base);
  }

  return base;
}

export function resolveProviderStoreDir(provider: AgentProviderId, cliConfigRoot: string): string {
  const spec = PROVIDER_CONFIG_SPEC[provider];
  if (provider === "pi") {
    const slash = cliConfigRoot.replaceAll("\\", "/").replace(/\/+$/, "");
    const seg = slash.slice(slash.lastIndexOf("/") + 1);
    if (seg === "sessions") {
      return cliConfigRoot;
    }
  }
  return joinSlash(cliConfigRoot, spec.subdir);
}

export function normalizeDistro(distro: string | undefined): string | undefined {
  const trimmed = distro?.trim();
  return trimmed && trimmed.length > 0 ? trimmed : undefined;
}

function assertNotLatestFallback(token: string, field: string): void {
  const lowered = token.trim().toLowerCase();
  if (FORBIDDEN_LATEST_TOKENS.has(lowered)) {
    throw new SessionIdentityError(
      "forbidden_latest_fallback",
      `${field} "${token}" is forbidden; NeoWarp never silently falls back to latest session`,
    );
  }
}

export function buildSessionIdentityContext(opts: {
  readonly provider: AgentProviderId;
  readonly wslDistro?: string;
  readonly workspaceDir: string;
  readonly homeDir?: string;
  readonly cliConfigRoot?: string;
  readonly env?: Readonly<Record<string, string>>;
  readonly sessionId?: string;
  readonly sessionFile?: string;
  readonly resumeOverride?: string;
  readonly windowsLocal?: boolean;
}): SessionIdentityContext {
  if (!isAgentProviderId(opts.provider)) {
    throw new SessionIdentityError(
      "invalid_provider",
      `unsupported agent provider: ${String(opts.provider)}`,
    );
  }
  const workspaceDir = opts.workspaceDir.trim();
  if (!isAbsoluteHostPath(workspaceDir)) {
    throw new SessionIdentityError(
      "workspace_required",
      `workspaceDir must be an absolute host path, got "${opts.workspaceDir}"`,
    );
  }
  const wslDistro = normalizeDistro(opts.wslDistro);
  if (wslDistro !== undefined && !workspaceDir.startsWith("/")) {
    throw new SessionIdentityError(
      "host_mismatch",
      `WSL session (${wslDistro}) requires a Linux absolute workspaceDir, got "${workspaceDir}"`,
    );
  }

  const env = validateEnvironment(opts.env);
  const configRootOpts: {
    provider: AgentProviderId;
    workspaceDir: string;
    env: Readonly<Record<string, string>>;
    homeDir?: string;
    cliConfigRoot?: string;
    wslDistro?: string;
    windowsLocal?: boolean;
  } = {
    provider: opts.provider,
    workspaceDir,
    env,
  };
  if (opts.homeDir !== undefined) {
    configRootOpts.homeDir = opts.homeDir;
  }
  if (opts.cliConfigRoot !== undefined) {
    configRootOpts.cliConfigRoot = opts.cliConfigRoot;
  }
  if (wslDistro !== undefined) {
    configRootOpts.wslDistro = wslDistro;
  }
  if (opts.windowsLocal !== undefined) {
    configRootOpts.windowsLocal = opts.windowsLocal;
  }
  const cliConfigRoot = resolveCliConfigRoot(configRootOpts);

  const sessionId = opts.sessionId?.trim();
  if (sessionId !== undefined && sessionId.length > 0) {
    assertNotLatestFallback(sessionId, "sessionId");
  }
  const sessionFile = opts.sessionFile?.trim();
  const resumeOverride = opts.resumeOverride?.trim();

  const ctx: {
    provider: AgentProviderId;
    wslDistro?: string;
    workspaceDir: string;
    cliConfigRoot: string;
    env: Readonly<Record<string, string>>;
    sessionId?: string;
    sessionFile?: string;
    resumeOverride?: string;
    windowsLocal?: boolean;
  } = {
    provider: opts.provider,
    workspaceDir,
    cliConfigRoot,
    env,
  };
  if (wslDistro !== undefined) {
    ctx.wslDistro = wslDistro;
  }
  if (sessionId !== undefined && sessionId.length > 0) {
    ctx.sessionId = sessionId;
  }
  if (sessionFile !== undefined && sessionFile.length > 0) {
    ctx.sessionFile = sessionFile;
  }
  if (resumeOverride !== undefined && resumeOverride.length > 0) {
    ctx.resumeOverride = resumeOverride;
  }
  if (opts.windowsLocal !== undefined) {
    ctx.windowsLocal = opts.windowsLocal;
  }
  return ctx;
}

function candidateMatchesIdentity(
  want: SessionIdentityContext,
  cand: SessionCandidate,
): boolean {
  if (cand.provider !== want.provider) {
    return false;
  }
  if (normalizeDistro(cand.wslDistro) !== normalizeDistro(want.wslDistro)) {
    return false;
  }
  if (!sameHostPath(cand.workspaceDir, want.workspaceDir, want.wslDistro, want.windowsLocal)) {
    return false;
  }
  if (!sameHostPath(cand.cliConfigRoot, want.cliConfigRoot, want.wslDistro, want.windowsLocal)) {
    return false;
  }
  const hasId = want.sessionId !== undefined && want.sessionId.length > 0;
  const hasFile = want.sessionFile !== undefined && want.sessionFile.length > 0;
  if (hasId && hasFile) {
    return (
      cand.sessionId === want.sessionId &&
      cand.sessionFile !== undefined &&
      sameHostPath(cand.sessionFile, want.sessionFile!, want.wslDistro, want.windowsLocal)
    );
  }
  if (hasId) {
    return cand.sessionId === want.sessionId;
  }
  if (want.provider === "pi" && hasFile) {
    return (
      cand.sessionFile !== undefined &&
      sameHostPath(cand.sessionFile, want.sessionFile!, want.wslDistro, want.windowsLocal)
    );
  }
  return false;
}

function sameCandidate(
  a: SessionCandidate,
  b: SessionCandidate,
  wslDistro?: string,
  windowsLocal?: boolean,
): boolean {
  if (
    a.provider !== b.provider ||
    normalizeDistro(a.wslDistro) !== normalizeDistro(b.wslDistro) ||
    a.sessionId !== b.sessionId
  ) {
    return false;
  }
  if (a.sessionFile === undefined && b.sessionFile === undefined) {
    return true;
  }
  if (a.sessionFile === undefined || b.sessionFile === undefined) {
    return false;
  }
  return sameHostPath(a.sessionFile, b.sessionFile, wslDistro, windowsLocal);
}

/**
 * Resolves `want` strictly against `candidates`.
 *
 * Rules (ADE §9.1 & internal/domain/session.go):
 * - Matches exact provider, exact WSL distro, exact workspaceDir, exact cliConfigRoot,
 *   and exact sessionId (or exact sessionFile for Pi only).
 * - Zero matches -> hard `missing_identity` error (NEVER falls back to latest).
 * - Multiple distinct matches -> hard `ambiguous_identity` error (NEVER picks most recent).
 */
export function resolveSessionIdentity(
  want: SessionIdentityContext,
  candidates: readonly SessionCandidate[],
): SessionCandidate {
  const hasExplicitId = want.sessionId !== undefined && want.sessionId.length > 0;
  const hasPiFile =
    want.provider === "pi" && want.sessionFile !== undefined && want.sessionFile.length > 0;

  if (!hasExplicitId && !hasPiFile) {
    throw new SessionIdentityError(
      "missing_identity",
      `cannot resolve ${want.provider} session without exact sessionId${
        want.provider === "pi" ? " or sessionFile" : ""
      }; never falling back to latest session`,
    );
  }

  const matched: SessionCandidate[] = [];
  for (const cand of candidates) {
    if (!candidateMatchesIdentity(want, cand)) {
      continue;
    }
    if (!matched.some((existing) => sameCandidate(existing, cand, want.wslDistro, want.windowsLocal))) {
      matched.push(cand);
    }
  }

  if (matched.length === 0) {
    throw new SessionIdentityError(
      "missing_identity",
      `no exact ${want.provider} session match found for id="${want.sessionId ?? ""}"`,
    );
  }
  if (matched.length > 1) {
    throw new SessionIdentityError(
      "ambiguous_identity",
      `ambiguous ${want.provider} session identity: ${matched.length} distinct matches found`,
      { matchCount: matched.length },
    );
  }
  return matched[0]!;
}

/**
 * Validates that a resume request preserves every binding invariant of an
 * already-known session: provider, WSL distro, workspaceDir, and cliConfigRoot.
 */
export function assertPreservedSessionContext(
  bound: SessionIdentityContext,
  requested: SessionIdentityContext,
): void {
  if (requested.provider !== bound.provider) {
    throw new SessionIdentityError(
      "provider_mismatch",
      `cannot resume ${bound.provider} session with provider ${requested.provider}`,
    );
  }
  if (normalizeDistro(requested.wslDistro) !== normalizeDistro(bound.wslDistro)) {
    throw new SessionIdentityError(
      "host_mismatch",
      `WSL distro mismatch: bound="${bound.wslDistro ?? "local"}", got="${
        requested.wslDistro ?? "local"
      }"`,
    );
  }
  if (
    !sameHostPath(
      requested.workspaceDir,
      bound.workspaceDir,
      bound.wslDistro,
      bound.windowsLocal,
    )
  ) {
    throw new SessionIdentityError(
      "workspace_mismatch",
      `workspaceDir mismatch: bound="${bound.workspaceDir}", got="${requested.workspaceDir}"`,
    );
  }
  if (
    !sameHostPath(
      requested.cliConfigRoot,
      bound.cliConfigRoot,
      bound.wslDistro,
      bound.windowsLocal,
    )
  ) {
    throw new SessionIdentityError(
      "config_root_mismatch",
      `cliConfigRoot mismatch: bound="${bound.cliConfigRoot}", got="${requested.cliConfigRoot}"`,
    );
  }
}

/**
 * Validates that a resume request carries either an explicit resumeOverride OR
 * an exact provider session identity (sessionId, or sessionFile for Pi).
 */
export function assertResumableIdentity(ctx: SessionIdentityContext): void {
  if (ctx.resumeOverride !== undefined && ctx.resumeOverride.trim().length > 0) {
    return;
  }
  if (ctx.sessionId !== undefined && ctx.sessionId.trim().length > 0) {
    assertNotLatestFallback(ctx.sessionId, "sessionId");
    return;
  }
  if (ctx.provider === "pi" && ctx.sessionFile !== undefined && ctx.sessionFile.trim().length > 0) {
    return;
  }
  throw new SessionIdentityError(
    "missing_identity",
    `resume for ${ctx.provider} requires exact sessionId${
      ctx.provider === "pi" ? ", sessionFile," : ""
    } or explicit resumeOverride; never falling back to latest session`,
  );
}

/**
 * Builds the exact provider CLI resume argv (matching internal/workspace/sessions/command.go).
 * Never emits `--continue`, `--last`, or `-c`.
 */
export function buildExactResumeArgv(ctx: SessionIdentityContext): readonly string[] {
  assertResumableIdentity(ctx);
  if (ctx.resumeOverride !== undefined && ctx.resumeOverride.trim().length > 0) {
    return [ctx.resumeOverride.trim()];
  }
  switch (ctx.provider) {
    case "codex":
      return ["codex", "resume", ctx.sessionId!];
    case "claude":
      return ["claude", "--resume", ctx.sessionId!];
    case "hermes":
      return ["hermes", "--resume", ctx.sessionId!];
    case "pi":
      return ["pi", "--session", ctx.sessionFile ?? ctx.sessionId!];
  }
}

export function buildPreservedEnv(ctx: SessionIdentityContext): Readonly<Record<string, string>> {
  const spec = PROVIDER_CONFIG_SPEC[ctx.provider];
  return {
    ...ctx.env,
    [spec.envVar]: ctx.cliConfigRoot,
  };
}

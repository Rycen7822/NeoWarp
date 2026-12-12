export type SlurmJobState =
  | "pending"
  | "running"
  | "completing"
  | "completed"
  | "failed"
  | "cancelled"
  | "timeout"
  | "node_fail"
  | "unknown";

export type RunnerJobState =
  | "starting"
  | "running"
  | "exited"
  | "failed"
  | "cancelled"
  | "lost";

export interface SlurmResources {
  readonly partition: string;
  readonly account?: string;
  readonly nodes: number;
  readonly cpusPerTask?: number;
  readonly memoryMb?: number;
  readonly gpus?: number;
  readonly gpuType?: string;
  readonly wallTimeSeconds: number;
}

export interface SlurmJobSpec {
  readonly jobId: string;
  readonly operationId: string;
  readonly fenceToken: number;
  readonly argv: readonly string[];
  readonly shell?: boolean;
  readonly cwd?: string;
  readonly env?: Readonly<Record<string, string>>;
  readonly resources: SlurmResources;
  readonly stdoutPath?: string;
  readonly stderrPath?: string;
}

export interface SlurmJobStatus {
  readonly jobId?: string;
  readonly remoteJobId: string;
  readonly state: SlurmJobState;
  readonly exitCode?: number;
  readonly nodeList?: readonly string[];
  readonly startedAt?: string;
  readonly finishedAt?: string;
  readonly reason?: string;
  readonly observedAt: string;
}

export interface SlurmSubmitResult {
  readonly jobId: string;
  readonly operationId: string;
  readonly remoteJobId: string;
  readonly state: SlurmJobState;
  readonly submittedAt: string;
  readonly deduplicated: boolean;
  readonly script?: string;
}

export interface SlurmCancelRequest {
  readonly jobId: string;
  readonly remoteJobId: string;
  readonly fenceToken: number;
  readonly reason?: string;
}

export interface SlurmCancelResult {
  readonly jobId: string;
  readonly remoteJobId: string;
  readonly cancelled: boolean;
  readonly state: SlurmJobState;
}

export interface SlurmCommandRequest {
  readonly argv: readonly string[];
  readonly stdin?: string;
}

export interface SlurmCommandResponse {
  readonly exitCode: number;
  readonly stdout: string;
  readonly stderr: string;
}

export interface SlurmCommandExecutor {
  exec(req: SlurmCommandRequest): Promise<SlurmCommandResponse>;
}

const SAFE_TOKEN_RE = /^[A-Za-z0-9._+-]+$/;
const SAFE_ENV_KEY_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;
const UNSAFE_PATH_CHARS = /[\x00\r\n;$`|&<>"'\\]/;

export function isSafeToken(value: string): boolean {
  if (value.length === 0 || value === "." || value === ".." || value.startsWith("-")) {
    return false;
  }
  return SAFE_TOKEN_RE.test(value);
}

export function isSafePosixAbsPath(value: string): boolean {
  if (!value.startsWith("/") || UNSAFE_PATH_CHARS.test(value)) {
    return false;
  }
  for (const seg of value.split("/")) {
    if (seg === "..") {
      return false;
    }
  }
  return true;
}

export function isSafeEnvKey(key: string): boolean {
  return SAFE_ENV_KEY_RE.test(key);
}

/**
 * Strictly POSIX single-quotes s so no shell expansion, command substitution,
 * or metacharacter evaluation can ever occur.
 */
export function shellQuote(value: string): string {
  if (value.includes("\0")) {
    throw new RangeError("shell value must not contain NUL byte");
  }
  if (value.length === 0) {
    return "''";
  }
  return `'${value.replaceAll("'", `'\\''`)}'`;
}

export function formatWallTime(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) {
    throw new RangeError(`wallTimeSeconds must be > 0, got ${seconds}`);
  }
  const total = Math.max(1, Math.floor(seconds));
  const hours = Math.floor(total / 3600);
  const mins = Math.floor((total % 3600) / 60);
  const secs = total % 60;
  return `${String(hours).padStart(2, "0")}:${String(mins).padStart(2, "0")}:${String(secs).padStart(2, "0")}`;
}

export function validateSlurmJobSpec(spec: SlurmJobSpec): void {
  if (!isSafeToken(spec.jobId)) {
    throw new RangeError(`invalid jobId: ${spec.jobId}`);
  }
  if (!isSafeToken(spec.operationId)) {
    throw new RangeError(`invalid operationId: ${spec.operationId}`);
  }
  if (!Number.isInteger(spec.fenceToken) || spec.fenceToken <= 0) {
    throw new RangeError(`fenceToken must be a positive integer, got ${spec.fenceToken}`);
  }
  if (spec.argv.length === 0 || (spec.argv[0]?.length ?? 0) === 0) {
    throw new RangeError("argv must contain at least one non-empty command token");
  }
  if (spec.shell && spec.argv.length !== 1) {
    throw new RangeError(`shell job requires exactly 1 script argument, got ${spec.argv.length}`);
  }
  for (let i = 0; i < spec.argv.length; i += 1) {
    if (spec.argv[i]?.includes("\0")) {
      throw new RangeError(`argv[${i}] contains NUL byte`);
    }
  }
  const res = spec.resources;
  if (!isSafeToken(res.partition)) {
    throw new RangeError(`invalid partition: ${res.partition}`);
  }
  if (res.account !== undefined && !isSafeToken(res.account)) {
    throw new RangeError(`invalid account: ${res.account}`);
  }
  if (!Number.isInteger(res.nodes) || res.nodes < 1) {
    throw new RangeError(`nodes must be >= 1, got ${res.nodes}`);
  }
  if (res.cpusPerTask !== undefined && (!Number.isInteger(res.cpusPerTask) || res.cpusPerTask < 1)) {
    throw new RangeError(`cpusPerTask must be >= 1, got ${res.cpusPerTask}`);
  }
  if (res.memoryMb !== undefined && (!Number.isInteger(res.memoryMb) || res.memoryMb < 1)) {
    throw new RangeError(`memoryMb must be >= 1, got ${res.memoryMb}`);
  }
  if (res.gpus !== undefined && (!Number.isInteger(res.gpus) || res.gpus < 0)) {
    throw new RangeError(`gpus must be >= 0, got ${res.gpus}`);
  }
  if (res.gpuType !== undefined && !isSafeToken(res.gpuType)) {
    throw new RangeError(`invalid gpuType: ${res.gpuType}`);
  }
  if (!Number.isFinite(res.wallTimeSeconds) || res.wallTimeSeconds <= 0) {
    throw new RangeError(`wallTimeSeconds must be > 0, got ${res.wallTimeSeconds}`);
  }
  if (spec.cwd !== undefined && !isSafePosixAbsPath(spec.cwd)) {
    throw new RangeError(`unsafe cwd path: ${spec.cwd}`);
  }
  if (spec.stdoutPath !== undefined && (!isSafePosixAbsPath(spec.stdoutPath) || /\s/.test(spec.stdoutPath))) {
    throw new RangeError(`unsafe stdoutPath: ${spec.stdoutPath}`);
  }
  if (spec.stderrPath !== undefined && (!isSafePosixAbsPath(spec.stderrPath) || /\s/.test(spec.stderrPath))) {
    throw new RangeError(`unsafe stderrPath: ${spec.stderrPath}`);
  }
  if (spec.env !== undefined) {
    for (const [k, v] of Object.entries(spec.env)) {
      if (!isSafeEnvKey(k)) {
        throw new RangeError(`invalid env key: ${k}`);
      }
      if (v.includes("\0")) {
        throw new RangeError(`env value for ${k} contains NUL byte`);
      }
    }
  }
}

/**
 * Generates a strictly parameterized, shell-injection-safe Slurm sbatch script.
 */
export function generateSbatchScript(spec: SlurmJobSpec): string {
  validateSlurmJobSpec(spec);
  const res = spec.resources;
  const lines: string[] = [
    "#!/bin/sh",
    `#SBATCH --job-name=${spec.jobId}`,
    `#SBATCH --partition=${res.partition}`,
  ];
  if (res.account !== undefined) {
    lines.push(`#SBATCH --account=${res.account}`);
  }
  lines.push(`#SBATCH --nodes=${res.nodes}`);
  if (res.cpusPerTask !== undefined) {
    lines.push(`#SBATCH --cpus-per-task=${res.cpusPerTask}`);
  }
  if (res.memoryMb !== undefined) {
    lines.push(`#SBATCH --mem=${res.memoryMb}M`);
  }
  if (res.gpus !== undefined && res.gpus > 0) {
    const gres = res.gpuType !== undefined ? `gpu:${res.gpuType}:${res.gpus}` : `gpu:${res.gpus}`;
    lines.push(`#SBATCH --gres=${gres}`);
  }
  lines.push(`#SBATCH --time=${formatWallTime(res.wallTimeSeconds)}`);
  if (spec.stdoutPath !== undefined) {
    lines.push(`#SBATCH --output=${spec.stdoutPath}`);
  }
  if (spec.stderrPath !== undefined) {
    lines.push(`#SBATCH --error=${spec.stderrPath}`);
  }
  lines.push(
    `#SBATCH --comment=neowarp_op=${spec.operationId},job=${spec.jobId},fence=${spec.fenceToken}`,
  );
  lines.push("set -eu");

  if (spec.env !== undefined) {
    const keys = Object.keys(spec.env).sort();
    for (const key of keys) {
      const val = spec.env[key] ?? "";
      lines.push(`export ${key}=${shellQuote(val)}`);
    }
  }
  if (spec.cwd !== undefined) {
    lines.push(`cd ${shellQuote(spec.cwd)}`);
  }
  if (spec.shell) {
    lines.push(`exec /bin/sh -c ${shellQuote(spec.argv[0] ?? "")}`);
  } else {
    const quoted = spec.argv.map((arg) => shellQuote(arg)).join(" ");
    lines.push(`exec ${quoted}`);
  }
  return `${lines.join("\n")}\n`;
}

export function parseSbatchOutput(stdout: string): string {
  const firstLine = stdout.trim().split(/\r?\n/, 1)[0]?.trim() ?? "";
  const id = firstLine.split(";", 1)[0]?.trim() ?? "";
  if (!isSafeToken(id)) {
    throw new RangeError(`invalid sbatch job id output: ${JSON.stringify(stdout)}`);
  }
  return id;
}

export function normalizeSlurmState(raw: string): SlurmJobState {
  const token = (raw.trim().toUpperCase().split(/[ +]/, 1)[0] ?? "").trim();
  switch (token) {
    case "PD":
    case "PENDING":
    case "CF":
    case "CONFIGURING":
    case "RQ":
    case "REQUEUED":
    case "RS":
    case "RESIZING":
      return "pending";
    case "R":
    case "RUNNING":
      return "running";
    case "CG":
    case "COMPLETING":
      return "completing";
    case "CD":
    case "COMPLETED":
      return "completed";
    case "CA":
    case "CANCELLED":
    case "CANCELED":
      return "cancelled";
    case "TO":
    case "TIMEOUT":
      return "timeout";
    case "NF":
    case "NODE_FAIL":
      return "node_fail";
    case "F":
    case "FAILED":
    case "BF":
    case "BOOT_FAIL":
    case "DL":
    case "DEADLINE":
    case "OOM":
    case "OUT_OF_MEMORY":
    case "PR":
    case "PREEMPTED":
      return "failed";
    default:
      return "unknown";
  }
}

export function isTerminalSlurmState(state: SlurmJobState): boolean {
  return (
    state === "completed" ||
    state === "failed" ||
    state === "cancelled" ||
    state === "timeout" ||
    state === "node_fail"
  );
}

export function slurmStateToRunnerState(state: SlurmJobState): RunnerJobState {
  switch (state) {
    case "pending":
      return "starting";
    case "running":
    case "completing":
      return "running";
    case "completed":
      return "exited";
    case "failed":
    case "timeout":
    case "node_fail":
      return "failed";
    case "cancelled":
      return "cancelled";
    default:
      return "lost";
  }
}

export function buildSqueueArgs(remoteJobId: string): readonly string[] {
  if (!isSafeToken(remoteJobId)) {
    throw new RangeError(`invalid remoteJobId: ${remoteJobId}`);
  }
  return ["squeue", "-h", "-j", remoteJobId, "-o", "%i|%T|%N|%S|%R"];
}

export function buildSacctArgs(remoteJobId: string): readonly string[] {
  if (!isSafeToken(remoteJobId)) {
    throw new RangeError(`invalid remoteJobId: ${remoteJobId}`);
  }
  return [
    "sacct",
    "-n",
    "-P",
    "-X",
    "-j",
    remoteJobId,
    "--format=JobIDRaw,State,ExitCode,NodeList,Start,End,Reason",
  ];
}

export function buildScancelArgs(remoteJobId: string): readonly string[] {
  if (!isSafeToken(remoteJobId)) {
    throw new RangeError(`invalid remoteJobId: ${remoteJobId}`);
  }
  return ["scancel", remoteJobId];
}

function parseNodeList(raw: string | undefined): readonly string[] | undefined {
  if (raw === undefined) {
    return undefined;
  }
  const nodes = raw
    .split(",")
    .map((s) => s.trim())
    .filter((s) => s.length > 0 && s !== "None" && s !== "N/A");
  return nodes.length > 0 ? nodes : undefined;
}

function parseOptionalTimestamp(raw: string | undefined): string | undefined {
  const s = raw?.trim() ?? "";
  if (s.length === 0 || s === "Unknown" || s === "N/A" || s === "None") {
    return undefined;
  }
  return s;
}

function parseExitCode(raw: string | undefined): number | undefined {
  const s = raw?.trim() ?? "";
  if (s.length === 0) {
    return undefined;
  }
  const primary = s.split(":", 1)[0]?.trim() ?? "";
  if (!/^-?\d+$/.test(primary)) {
    return undefined;
  }
  return Number.parseInt(primary, 10);
}

export function parseSqueueOutput(
  stdout: string,
  observedAt: string,
  jobId?: string,
): SlurmJobStatus[] {
  const out: SlurmJobStatus[] = [];
  for (const rawLine of stdout.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (line.length === 0) {
      continue;
    }
    const parts = line.split("|");
    if (parts.length < 2) {
      throw new RangeError(`malformed squeue line: ${line}`);
    }
    const remoteJobId = (parts[0] ?? "").trim();
    if (!isSafeToken(remoteJobId)) {
      throw new RangeError(`invalid remoteJobId in squeue: ${remoteJobId}`);
    }
    const nodeList = parseNodeList(parts[2]);
    const startedAt = parseOptionalTimestamp(parts[3]);
    const reason = (parts[4] ?? "").trim();
    const entry: {
      jobId?: string;
      remoteJobId: string;
      state: SlurmJobState;
      nodeList?: readonly string[];
      startedAt?: string;
      reason?: string;
      observedAt: string;
    } = {
      remoteJobId,
      state: normalizeSlurmState(parts[1] ?? ""),
      observedAt,
    };
    if (jobId !== undefined) {
      entry.jobId = jobId;
    }
    if (nodeList !== undefined) {
      entry.nodeList = nodeList;
    }
    if (startedAt !== undefined) {
      entry.startedAt = startedAt;
    }
    if (reason.length > 0 && reason !== "None") {
      entry.reason = reason;
    }
    out.push(entry);
  }
  return out;
}

export function parseSacctOutput(
  stdout: string,
  observedAt: string,
  jobId?: string,
): SlurmJobStatus[] {
  const out: SlurmJobStatus[] = [];
  for (const rawLine of stdout.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (line.length === 0) {
      continue;
    }
    const parts = line.split("|");
    if (parts.length < 2) {
      throw new RangeError(`malformed sacct line: ${line}`);
    }
    const remoteJobId = (parts[0] ?? "").trim();
    if (!isSafeToken(remoteJobId)) {
      throw new RangeError(`invalid remoteJobId in sacct: ${remoteJobId}`);
    }
    const exitCode = parseExitCode(parts[2]);
    const nodeList = parseNodeList(parts[3]);
    const startedAt = parseOptionalTimestamp(parts[4]);
    const finishedAt = parseOptionalTimestamp(parts[5]);
    const reason = (parts[6] ?? "").trim();
    const entry: {
      jobId?: string;
      remoteJobId: string;
      state: SlurmJobState;
      exitCode?: number;
      nodeList?: readonly string[];
      startedAt?: string;
      finishedAt?: string;
      reason?: string;
      observedAt: string;
    } = {
      remoteJobId,
      state: normalizeSlurmState(parts[1] ?? ""),
      observedAt,
    };
    if (jobId !== undefined) {
      entry.jobId = jobId;
    }
    if (exitCode !== undefined) {
      entry.exitCode = exitCode;
    }
    if (nodeList !== undefined) {
      entry.nodeList = nodeList;
    }
    if (startedAt !== undefined) {
      entry.startedAt = startedAt;
    }
    if (finishedAt !== undefined) {
      entry.finishedAt = finishedAt;
    }
    if (reason.length > 0 && reason !== "None") {
      entry.reason = reason;
    }
    out.push(entry);
  }
  return out;
}

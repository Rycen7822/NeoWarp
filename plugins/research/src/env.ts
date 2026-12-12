import { createHash } from "node:crypto";
import type { EnvFingerprint, ShellCommandExecutor } from "./types.ts";

export interface CollectEnvOptions {
  readonly workspaceRoot?: string;
  readonly interpreterPath?: string;
  readonly packageManager?: "pip" | "conda" | "auto";
  readonly packagesLockRef?: string;
  readonly envVars?: Readonly<Record<string, string | undefined>>;
  readonly exec: ShellCommandExecutor;
}

export function sha256Hex(content: string): string {
  return createHash("sha256").update(content, "utf8").digest("hex");
}

export function validateEnvFingerprint(env: EnvFingerprint): readonly string[] {
  const errors: string[] = [];
  if (env.interpreterPath.trim().length === 0) {
    errors.push("env.interpreterPath is required");
  }
  if (env.packagesFreezeHash.trim().length === 0) {
    errors.push("env.packagesFreezeHash is required");
  }
  return errors;
}

/**
 * Parses driver and CUDA version from `nvidia-smi` query or header output.
 */
export function parseNvidiaSmiOutput(output: string): {
  readonly driverVersion?: string;
  readonly cudaVersion?: string;
} {
  const driverMatch = output.match(/Driver Version:\s*([0-9][0-9A-Za-z._-]*)/i);
  const cudaMatch = output.match(/CUDA Version:\s*([0-9][0-9A-Za-z._-]*)/i);
  if (driverMatch !== null || cudaMatch !== null) {
    return {
      ...(driverMatch?.[1] !== undefined ? { driverVersion: driverMatch[1] } : {}),
      ...(cudaMatch?.[1] !== undefined ? { cudaVersion: cudaMatch[1] } : {}),
    };
  }
  // Also support CSV query form: "550.54.15, 12.4"
  const firstLine = output.trim().split(/\r?\n/)[0]?.trim() ?? "";
  if (firstLine.length > 0 && firstLine.includes(",")) {
    const parts = firstLine.split(",").map((s) => s.trim());
    const drv = parts[0] ?? "";
    const cuda = parts[1] ?? "";
    return {
      ...(drv.length > 0 ? { driverVersion: drv } : {}),
      ...(cuda.length > 0 ? { cudaVersion: cuda } : {}),
    };
  }
  return {};
}

/**
 * Collects reproducible environment fingerprint:
 * - interpreter path & venv/conda identifier
 * - pip freeze / conda export hook hashed with SHA-256
 * - CUDA / cuDNN / GPU driver versions (gracefully omitted on CPU hosts)
 */
export async function collectEnvFingerprint(
  options: CollectEnvOptions,
): Promise<EnvFingerprint> {
  const { exec, workspaceRoot } = options;
  const envVars = options.envVars ?? process.env;
  const pythonBin = options.interpreterPath ?? "python";

  // 1. Resolve exact interpreter path.
  let resolvedInterpreter = pythonBin;
  const interpRes = await exec(
    [pythonBin, "-c", "import sys; print(sys.executable)"],
    workspaceRoot,
  );
  if (interpRes.exitCode === 0 && interpRes.stdout.trim().length > 0) {
    resolvedInterpreter = interpRes.stdout.trim().split(/\r?\n/)[0]!.trim();
  }

  // 2. Detect virtual env or conda env.
  const condaEnv = envVars["CONDA_DEFAULT_ENV"] ?? envVars["CONDA_PREFIX"];
  const virtualEnv = envVars["VIRTUAL_ENV"];
  const venvOrConda = condaEnv
    ? `conda:${condaEnv}`
    : virtualEnv
      ? `venv:${virtualEnv}`
      : undefined;

  // 3. Collect package freeze via conda export or pip freeze hook.
  const mode = options.packageManager ?? "auto";
  let freezeOutput = "";
  const preferConda = mode === "conda" || (mode === "auto" && condaEnv !== undefined);

  if (preferConda) {
    const condaRes = await exec(["conda", "list", "--export"], workspaceRoot);
    if (condaRes.exitCode === 0 && condaRes.stdout.trim().length > 0) {
      freezeOutput = condaRes.stdout;
    }
  }
  if (freezeOutput.length === 0 && mode !== "conda") {
    const pipRes = await exec([resolvedInterpreter, "-m", "pip", "freeze"], workspaceRoot);
    if (pipRes.exitCode === 0 && pipRes.stdout.trim().length > 0) {
      freezeOutput = pipRes.stdout;
    }
  }
  if (freezeOutput.length === 0 && mode === "conda") {
    const condaEnvRes = await exec(["conda", "env", "export", "--no-builds"], workspaceRoot);
    if (condaEnvRes.exitCode === 0 && condaEnvRes.stdout.trim().length > 0) {
      freezeOutput = condaEnvRes.stdout;
    }
  }

  const normalizedFreeze = freezeOutput
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line.length > 0 && !line.startsWith("#"))
    .sort()
    .join("\n");
  const packagesFreezeHash = sha256Hex(normalizedFreeze);

  // 4. Probe GPU driver & CUDA via nvidia-smi.
  let driverVersion: string | undefined;
  let cudaVersion: string | undefined;
  let cudnnVersion: string | undefined;

  const smiRes = await exec(["nvidia-smi"], workspaceRoot);
  if (smiRes.exitCode === 0 && smiRes.stdout.trim().length > 0) {
    const parsed = parseNvidiaSmiOutput(smiRes.stdout);
    driverVersion = parsed.driverVersion;
    cudaVersion = parsed.cudaVersion;
  }

  // 5. Probe CUDA / cuDNN versions via Python runtime hook if available.
  const cudnnProbe = await exec(
    [
      resolvedInterpreter,
      "-c",
      "import json; " +
        "r={}; " +
        "exec('try:\\n import torch\\n r[\"cuda\"]=torch.version.cuda or \"\"\\n " +
        "c=torch.backends.cudnn.version()\\n r[\"cudnn\"]=str(c) if c else \"\"\\nexcept Exception: pass'); " +
        "print(json.dumps(r))",
    ],
    workspaceRoot,
  );
  if (cudnnProbe.exitCode === 0 && cudnnProbe.stdout.trim().length > 0) {
    try {
      const parsed = JSON.parse(cudnnProbe.stdout.trim()) as {
        cuda?: string;
        cudnn?: string;
      };
      if (parsed.cuda !== undefined && parsed.cuda.trim().length > 0) {
        cudaVersion = cudaVersion ?? parsed.cuda.trim();
      }
      if (parsed.cudnn !== undefined && parsed.cudnn.trim().length > 0) {
        cudnnVersion = parsed.cudnn.trim();
      }
    } catch {
      // Non-JSON output is ignored cleanly.
    }
  }

  return {
    interpreterPath: resolvedInterpreter,
    packagesFreezeHash,
    ...(venvOrConda !== undefined ? { venvOrConda } : {}),
    ...(options.packagesLockRef !== undefined ? { packagesLockRef: options.packagesLockRef } : {}),
    ...(cudaVersion !== undefined ? { cudaVersion } : {}),
    ...(cudnnVersion !== undefined ? { cudnnVersion } : {}),
    ...(driverVersion !== undefined ? { driverVersion } : {}),
  };
}

import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";

const repoRoot = fileURLToPath(new URL("../..", import.meta.url));
const isWindows = process.platform === "win32";
const ext = isWindows ? ".exe" : "";
const tmpDir = resolve(repoRoot, ".work", "tmp");
mkdirSync(tmpDir, { recursive: true });

const gohostBin = resolve(tmpDir, `tear-gohost${ext}`);
const daemonBin = resolve(tmpDir, `neowarpd${ext}`);

execFileSync(
  "go",
  ["build", "-tags", "mygo_nowebview", "-o", gohostBin, "./tests/tear/gohost"],
  { cwd: repoRoot, stdio: "inherit" },
);
execFileSync(
  "go",
  ["build", "-tags", "mygo_nowebview", "-o", daemonBin, "./cmd/neowarpd"],
  { cwd: repoRoot, stdio: "inherit" },
);

const extraArgs = process.argv.slice(2);
const hasTargetArg = extraArgs.some((arg) => !arg.startsWith("-"));
const tearArgs = hasTargetArg
  ? ["test", ...extraArgs]
  : ["test", "tests/tear", ...extraArgs];

const tearBin = resolve(
  repoRoot,
  "node_modules",
  ".bin",
  isWindows ? "tear.cmd" : "tear",
);
const res = spawnSync(tearBin, tearArgs, {
  cwd: repoRoot,
  stdio: "inherit",
  shell: isWindows,
  env: {
    ...process.env,
    TEAR_GOHOST_BIN: gohostBin,
    TEAR_NEOWARPD_BIN: daemonBin,
  },
});

process.exit(res.status ?? 1);

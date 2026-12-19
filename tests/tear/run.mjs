import { execFileSync, spawnSync } from "node:child_process";
import { existsSync, mkdirSync, readdirSync } from "node:fs";
import { relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const repoRoot = fileURLToPath(new URL("../..", import.meta.url));
const specsDir = resolve(repoRoot, "tests", "tear", "specs");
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

const VALUE_FLAGS = new Set([
  "--runs",
  "--time",
  "--seed",
  "--seeds",
  "--max-steps",
  "--weight",
  "--schedule",
  "--masks",
  "--quiet-runs",
  "--max-trials",
  "--max-stalls",
  "--bug-name",
  "--replay",
  "--shrink",
  "--test",
  "--record",
  "--jobs",
  "--listen",
  "--conditions",
  "--out",
  "--host",
]);

function hasExplicitTarget(args) {
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (arg === "--host" || arg.startsWith("--host=")) {
      return true;
    }
    if (arg === "--concurrency") {
      if (i + 1 < args.length && /^\d+$/.test(args[i + 1])) {
        i++;
      }
      continue;
    }
    if (VALUE_FLAGS.has(arg)) {
      i++;
      continue;
    }
    if (arg.startsWith("-")) {
      continue;
    }
    if (
      arg.endsWith(".tear.ts") ||
      arg.endsWith(".tear.tsx") ||
      arg.endsWith(".system.ts") ||
      existsSync(resolve(repoRoot, arg))
    ) {
      return true;
    }
  }
  return false;
}

function discoverSpecs(dir) {
  const found = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const fullPath = resolve(dir, entry.name);
    if (entry.isDirectory()) {
      found.push(...discoverSpecs(fullPath));
    } else if (entry.isFile() && entry.name.endsWith(".tear.ts")) {
      found.push(relative(repoRoot, fullPath).replace(/\\/g, "/"));
    }
  }
  found.sort();
  return found;
}

const extraArgs = process.argv.slice(2);
const tearArgs = hasExplicitTarget(extraArgs)
  ? ["test", ...extraArgs]
  : ["test", ...discoverSpecs(specsDir), ...extraArgs];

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

export * from "./slurm.ts";
export * from "./journal.ts";
export * from "./plugin.ts";

import path from "node:path";
import { fileURLToPath } from "node:url";
import { ClusterSlurmPlugin } from "./plugin.ts";

export function startClusterSlurmStdioPlugin(): ClusterSlurmPlugin {
  const plugin = new ClusterSlurmPlugin();
  plugin.start();
  return plugin;
}

export function isSameModulePath(a: string, b: string, platform: NodeJS.Platform = process.platform): boolean {
  const resolvedA = path.resolve(a);
  const resolvedB = path.resolve(b);
  return platform === "win32" ? resolvedA.toLowerCase() === resolvedB.toLowerCase() : resolvedA === resolvedB;
}

const isDirectEntry =
  process.argv[1] !== undefined &&
  isSameModulePath(fileURLToPath(import.meta.url), process.argv[1]);

if (isDirectEntry) {
  startClusterSlurmStdioPlugin();
}

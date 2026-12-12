export * from "./slurm.ts";
export * from "./journal.ts";
export * from "./plugin.ts";

import { isMainModule, isSameModulePath } from "./sdk.ts";
import { ClusterSlurmPlugin } from "./plugin.ts";

export { isSameModulePath };

export function startClusterSlurmStdioPlugin(): ClusterSlurmPlugin {
  const plugin = new ClusterSlurmPlugin();
  plugin.start();
  return plugin;
}

if (isMainModule(import.meta.url)) {
  startClusterSlurmStdioPlugin();
}

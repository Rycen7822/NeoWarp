export * from "./types.ts";
export * from "./security.ts";
export * from "./mlflow.ts";
export * from "./dvc.ts";
export * from "./plugin.ts";

import { fileURLToPath } from "node:url";
import { MLflowDvcPlugin } from "./plugin.ts";

const isMain =
  process.argv[1] !== undefined &&
  fileURLToPath(import.meta.url) === process.argv[1];

if (isMain) {
  const plugin = new MLflowDvcPlugin();
  plugin.start();
}

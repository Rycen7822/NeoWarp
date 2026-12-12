export * from "./types.ts";
export * from "./security.ts";
export * from "./ipynb.ts";
export * from "./kernel.ts";
export * from "./plugin.ts";

import { fileURLToPath } from "node:url";
import { NotebookCellPlugin } from "./plugin.ts";

const isMain =
  process.argv[1] !== undefined &&
  fileURLToPath(import.meta.url) === process.argv[1];

if (isMain) {
  const plugin = new NotebookCellPlugin();
  plugin.start();
}

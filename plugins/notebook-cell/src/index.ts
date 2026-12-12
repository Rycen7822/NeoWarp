export * from "./types.ts";
export * from "./security.ts";
export * from "./ipynb.ts";
export * from "./kernel.ts";
export * from "./plugin.ts";

import { isMainModule } from "../../../packages/plugin-sdk/src/index.ts";
import { NotebookCellPlugin } from "./plugin.ts";

if (isMainModule(import.meta.url)) {
  const plugin = new NotebookCellPlugin();
  plugin.start();
}

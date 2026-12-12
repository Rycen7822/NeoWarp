export * from "./types.ts";
export * from "./security.ts";
export * from "./mlflow.ts";
export * from "./dvc.ts";
export * from "./plugin.ts";

import { isMainModule } from "../../../packages/plugin-sdk/src/index.ts";
import { MLflowDvcPlugin } from "./plugin.ts";

if (isMainModule(import.meta.url)) {
  const plugin = new MLflowDvcPlugin();
  plugin.start();
}

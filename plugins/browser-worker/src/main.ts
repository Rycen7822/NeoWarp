import { isMainModule, PluginHostClient } from "../../../packages/plugin-sdk/src/index.ts";
import { BrowserWorkerPlugin } from "./server.ts";

if (isMainModule(import.meta.url)) {
  const client = new PluginHostClient();
  const plugin = new BrowserWorkerPlugin({ client });

  const shutdown = (): void => {
    void plugin.stop().finally(() => {
      process.exit(0);
    });
  };

  process.on("SIGINT", shutdown);
  process.on("SIGTERM", shutdown);

  plugin.start();
}

import { isMainModule, PluginHostClient } from "../../../packages/plugin-sdk/src/index.ts";
import { AgentAdaptersPlugin } from "./server.ts";

if (isMainModule(import.meta.url)) {
  const client = new PluginHostClient();
  const plugin = new AgentAdaptersPlugin({ client });

  const shutdown = (): void => {
    plugin.stop();
    process.exit(0);
  };

  process.on("SIGINT", shutdown);
  process.on("SIGTERM", shutdown);

  plugin.start();
}

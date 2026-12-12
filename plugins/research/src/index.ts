import { fileURLToPath } from "node:url";
import { PluginHostClient } from "./sdk.ts";
import { ResearchPlugin } from "./plugin.ts";
import { RESEARCH_PLUGIN_ID } from "./types.ts";

export * from "./types.ts";
export * from "./snapshot.ts";
export * from "./env.ts";
export * from "./metrics.ts";
export * from "./notes.ts";
export * from "./workflow.ts";
export * from "./plugin.ts";

export function startResearchPluginHost(): {
  readonly client: PluginHostClient;
  readonly plugin: ResearchPlugin;
} {
  const client = new PluginHostClient();
  const plugin = new ResearchPlugin({ client });
  client.start();
  client.log("info", "research plugin started", { pluginId: RESEARCH_PLUGIN_ID });
  return { client, plugin };
}

const isEntrypoint =
  process.argv[1] !== undefined &&
  fileURLToPath(import.meta.url).toLowerCase() === process.argv[1].toLowerCase();

if (isEntrypoint) {
  startResearchPluginHost();
}

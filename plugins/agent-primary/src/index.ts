import { isMainModule, PluginHostClient } from "./sdk.ts";
import { PrimaryAgentPlugin } from "./plugin.ts";

export * from "./negotiate.ts";
export * from "./loop.ts";
export * from "./views.ts";
export * from "./plugin.ts";

export function startPrimaryAgentHost(): {
  readonly client: PluginHostClient;
  readonly plugin: PrimaryAgentPlugin;
} {
  const client = new PluginHostClient();
  const plugin = new PrimaryAgentPlugin({ client });
  client.start();
  client.log("info", "agent-primary plugin started", {
    adapterId: plugin.descriptor.adapter_id,
    protocolTier: plugin.descriptor.protocol_tier,
  });
  return { client, plugin };
}

if (isMainModule(import.meta.url)) {
  startPrimaryAgentHost();
}

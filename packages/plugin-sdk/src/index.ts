export const PLUGIN_API_VERSION = "1" as const;

export type PluginApiVersion = typeof PLUGIN_API_VERSION;

export type DeclarativeViewKind =
  | "Tree"
  | "Table"
  | "Form"
  | "Markdown"
  | "Diff"
  | "Editor"
  | "Chart"
  | "Artifact";

export interface PluginLifecycleConfig {
  readonly group: string;
  readonly idleTimeoutMs: number;
}

export interface PluginLimitsConfig {
  readonly concurrentRequests: number;
  readonly queueBytes: number;
}

export interface PluginManifest {
  readonly id: string;
  readonly version: string;
  readonly apiVersion: PluginApiVersion;
  readonly runtime: "node";
  readonly entry: string;
  readonly activation: readonly string[];
  readonly capabilities: readonly string[];
  readonly lifecycle: PluginLifecycleConfig;
  readonly limits: PluginLimitsConfig;
}

export function isValidPluginManifest(value: unknown): value is PluginManifest {
  if (typeof value !== "object" || value === null) {
    return false;
  }
  const m = value as Record<string, unknown>;
  const lifecycle = m["lifecycle"] as Record<string, unknown> | undefined;
  const limits = m["limits"] as Record<string, unknown> | undefined;
  return (
    typeof m["id"] === "string" &&
    m["id"].length > 0 &&
    typeof m["version"] === "string" &&
    m["version"].length > 0 &&
    m["apiVersion"] === PLUGIN_API_VERSION &&
    m["runtime"] === "node" &&
    typeof m["entry"] === "string" &&
    m["entry"].length > 0 &&
    Array.isArray(m["activation"]) &&
    m["activation"].every((item) => typeof item === "string") &&
    Array.isArray(m["capabilities"]) &&
    m["capabilities"].every((item) => typeof item === "string") &&
    typeof lifecycle === "object" &&
    lifecycle !== null &&
    typeof lifecycle["group"] === "string" &&
    lifecycle["group"].length > 0 &&
    typeof lifecycle["idleTimeoutMs"] === "number" &&
    lifecycle["idleTimeoutMs"] > 0 &&
    typeof limits === "object" &&
    limits !== null &&
    typeof limits["concurrentRequests"] === "number" &&
    limits["concurrentRequests"] > 0 &&
    typeof limits["queueBytes"] === "number" &&
    limits["queueBytes"] > 0
  );
}

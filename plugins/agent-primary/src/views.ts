import {
  ALL_AGENT_CAPABILITY_NAMES,
  DEFAULT_TABLE_PAGE_LIMIT,
  StreamSequencer,
  buildMarkdownView,
  buildTableView,
  createViewPatch,
  type AgentDescriptor,
  type PluginHostClient,
  type TableColumn,
  type TableRow,
  type TableSpec,
  type ViewEnvelope,
} from "./sdk.ts";
import type { IterationRecord } from "./loop.ts";

export interface AgentViewIds {
  readonly markdownViewId: string;
  readonly statusTableViewId: string;
  readonly streamId: string;
}

const STATUS_COLUMNS: readonly TableColumn[] = [
  { id: "category", label: "Category" },
  { id: "item", label: "Item" },
  { id: "status", label: "Status" },
  { id: "detail", label: "Detail" },
];

export function buildAgentStatusTableSpec(
  descriptor: AgentDescriptor,
  iterations: readonly IterationRecord[],
  sessionState: string,
): TableSpec {
  const rows: TableRow[] = [
    {
      id: "meta:protocol",
      cells: {
        category: "protocol",
        item: descriptor.provider,
        status: descriptor.protocol_tier,
        detail: `session=${sessionState}; session/load=${descriptor.supports_session_load === true ? "enabled" : "disabled"}`,
      },
    },
  ];

  for (const cap of ALL_AGENT_CAPABILITY_NAMES) {
    const enabled = descriptor.capabilities[cap];
    rows.push({
      id: `cap:${cap}`,
      cells: {
        category: "capability",
        item: cap,
        status: enabled ? "enabled" : "disabled",
        detail: enabled ? "declared" : "explicitly disabled (never screen-scraped)",
      },
    });
  }

  for (const rec of iterations) {
    for (const chk of rec.checks) {
      rows.push({
        id: `iter:${rec.iteration}:${chk.name}`,
        cells: {
          category: `iter-${rec.iteration}`,
          item: chk.name,
          status: chk.passed ? "pass" : "fail",
          detail: `exit=${chk.exitCode} duration=${chk.durationMs}ms${chk.timedOut ? " timeout" : ""}`,
        },
      });
    }
  }

  return {
    columns: STATUS_COLUMNS,
    rows,
    pagination: {
      offset: 0,
      limit: Math.max(DEFAULT_TABLE_PAGE_LIMIT, rows.length),
      total: rows.length,
    },
  };
}

/**
 * Publishes declarative Markdown stream + Table status views for a session
 * via @neowarp/plugin-sdk.
 */
export class AgentViewPublisher {
  readonly ids: AgentViewIds;
  private readonly client: PluginHostClient;
  private readonly sequencer: StreamSequencer;
  private tableEnvelope: ViewEnvelope<"Table"> | undefined;
  private markdownOpened = false;

  constructor(client: PluginHostClient, sessionId: string) {
    this.client = client;
    this.ids = {
      markdownViewId: `agent-primary:${sessionId}:stream`,
      statusTableViewId: `agent-primary:${sessionId}:status`,
      streamId: `agent-primary:${sessionId}:md`,
    };
    this.sequencer = new StreamSequencer(this.ids.streamId, "markdown");
  }

  async openInitialViews(
    descriptor: AgentDescriptor,
    goal: string,
    sessionState: string,
  ): Promise<void> {
    const mdEnvelope = buildMarkdownView(
      this.ids.markdownViewId,
      {
        content: `# Agent Session (${descriptor.provider} / ${descriptor.protocol_tier})\n\nGoal: ${goal}\n`,
        streamId: this.ids.streamId,
      },
      `Agent Stream (${descriptor.provider})`,
    );
    await this.client.openView(mdEnvelope);
    this.markdownOpened = true;

    const tableSpec = buildAgentStatusTableSpec(descriptor, [], sessionState);
    const tableEnv = buildTableView(
      this.ids.statusTableViewId,
      tableSpec,
      `Agent Status (${descriptor.protocol_tier})`,
    );
    await this.client.openView(tableEnv);
    this.tableEnvelope = tableEnv;
  }

  appendMarkdown(text: string, eof = false): void {
    if (!this.markdownOpened || this.sequencer.isClosed) {
      return;
    }
    this.client.sendStreamChunk(this.sequencer.next(text, eof));
  }

  async updateStatusTable(
    descriptor: AgentDescriptor,
    iterations: readonly IterationRecord[],
    sessionState: string,
  ): Promise<void> {
    const tableSpec = buildAgentStatusTableSpec(descriptor, iterations, sessionState);
    if (this.tableEnvelope === undefined) {
      const env = buildTableView(
        this.ids.statusTableViewId,
        tableSpec,
        `Agent Status (${descriptor.protocol_tier})`,
      );
      await this.client.openView(env);
      this.tableEnvelope = env;
      return;
    }
    const patch = createViewPatch(this.tableEnvelope, tableSpec);
    await this.client.patchView(patch);
    this.tableEnvelope = {
      ...this.tableEnvelope,
      revision: patch.revision,
      payload: patch.payload,
    };
  }

  finishStream(): void {
    if (this.markdownOpened && !this.sequencer.isClosed) {
      this.client.sendStreamChunk(this.sequencer.next("", true));
    }
  }
}

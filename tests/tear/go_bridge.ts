import { existsSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { host, type Host, type HostCtx } from "@anomaly/tear/mbt";

const repoRoot = fileURLToPath(new URL("../..", import.meta.url));
const isWindows = process.platform === "win32";
const defaultBinPath = resolve(
  repoRoot,
  ".work",
  "tmp",
  isWindows ? "tear-gohost.exe" : "tear-gohost",
);
const defaultGhosttyDll = resolve(
  repoRoot,
  ".work",
  "tools",
  "ghostty-vt",
  "ghostty-vt.dll",
);

interface WireResponse {
  id: number;
  ok: boolean;
  result?: unknown;
  results?: unknown[];
  error?: string;
}

export class GoHostClient {
  private proc: ReturnType<typeof Bun.spawn>;
  private reader: ReadableStreamDefaultReader<Uint8Array>;
  private decoder = new TextDecoder();
  private buffer = "";
  private nextId = 1;
  private chain: Promise<unknown> = Promise.resolve();

  constructor(binPath: string) {
    const env: Record<string, string | undefined> = { ...process.env };
    if (isWindows && !env.MYGO_GHOSTTY_VT && existsSync(defaultGhosttyDll)) {
      env.MYGO_GHOSTTY_VT = defaultGhosttyDll;
    }
    this.proc = Bun.spawn([binPath], {
      cwd: repoRoot,
      stdin: "pipe",
      stdout: "pipe",
      stderr: "inherit",
      env,
    });
    this.reader = (this.proc.stdout as ReadableStream<Uint8Array>).getReader();
  }

  private async readLine(): Promise<string> {
    while (true) {
      const nl = this.buffer.indexOf("\n");
      if (nl >= 0) {
        const line = this.buffer.slice(0, nl).trim();
        this.buffer = this.buffer.slice(nl + 1);
        if (line.length > 0) return line;
        continue;
      }
      const { value, done } = await this.reader.read();
      if (done) {
        throw new Error("gohost exited unexpectedly before replying");
      }
      this.buffer += this.decoder.decode(value, { stream: true });
    }
  }

  request(payload: Record<string, unknown>): Promise<WireResponse> {
    const run = async (): Promise<WireResponse> => {
      const id = this.nextId++;
      const line = JSON.stringify({ id, ...payload }) + "\n";
      const stdin = this.proc.stdin as { write(data: string): void; flush?(): void };
      stdin.write(line);
      if (stdin.flush) stdin.flush();
      const raw = await this.readLine();
      const resp = JSON.parse(raw) as WireResponse;
      if (!resp.ok) {
        throw new Error(resp.error ?? "gohost request failed");
      }
      return resp;
    };
    const next = this.chain.then(run, run);
    this.chain = next.catch(() => {});
    return next;
  }
}

const clientsByTarget = new Map<string, GoHostClient>();

function ensureGoHostBinary(): string {
  const explicit = process.env.TEAR_GOHOST_BIN?.trim();
  if (explicit && existsSync(explicit)) {
    return explicit;
  }
  if (existsSync(defaultBinPath)) {
    return defaultBinPath;
  }
  throw new Error(
    `Go tear host binary missing at ${defaultBinPath}; build it with ` +
      "`go build -tags mygo_nowebview -o .work/tmp/tear-gohost.exe ./tests/tear/gohost`",
  );
}

function getClientForTarget(target: string): GoHostClient {
  let client = clientsByTarget.get(target);
  if (!client) {
    client = new GoHostClient(ensureGoHostBinary());
    clientsByTarget.set(target, client);
  }
  return client;
}

export function createGoHost<Act, Reply, Snap>(
  target: string,
): Host<GoHostClient, Act, Reply, Snap> {
  return host<GoHostClient, Act, Reply, Snap>({
    open: async (ctx: HostCtx) => {
      const client = getClientForTarget(target);
      await client.request({
        op: "open",
        target,
        seed: ctx.seed.toString(),
        bug: ctx.bug ?? "",
        dataDir: ctx.dataDir,
      });
      return client;
    },
    act: async (client, action) => {
      const resp = await client.request({ op: "act", action });
      return resp.result as Reply;
    },
    round: async (client, actions) => {
      const resp = await client.request({ op: "round", actions });
      return (resp.results ?? []) as Reply[];
    },
    observe: async (client) => {
      const resp = await client.request({ op: "observe" });
      return resp.result as Snap;
    },
    close: async (client) => {
      await client.request({ op: "close" });
    },
  });
}

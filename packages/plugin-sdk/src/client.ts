import path from "node:path";
import type { Readable, Writable } from "node:stream";
import { fileURLToPath } from "node:url";
import {
  JSONRPC_VERSION,
  JsonRpcError,
  MAX_CONTROL_MESSAGE_BYTES,
  RPC_ERROR_CODES,
  RPC_METHODS,
  type BotDeliverMessageRequest,
  type BotDeliverMessageResult,
  type BotItemUpdateRequest,
  type BotItemUpdateResult,
  type BotsListRequest,
  type BotsListResult,
  type BotsSubscribeRequest,
  type BotsSubscribeResult,
  type JsonRpcId,
  type JsonRpcRequest,
  type JsonRpcResponse,
} from "./rpc.ts";
import type {
  DeclarativeViewKind,
  StreamChunk,
  ViewEnvelope,
  ViewPatch,
} from "./views.ts";

export type LogLevel = "debug" | "info" | "warn" | "error";

export type RequestHandler = (params: unknown) => Promise<unknown> | unknown;
export type NotificationHandler = (params: unknown) => Promise<void> | void;

export interface HostExecRequest {
  readonly argv: readonly string[];
  readonly cwd?: string;
  readonly env?: Readonly<Record<string, string>>;
  readonly stdin?: string;
  readonly timeoutMs?: number;
}

export interface HostExecResult {
  readonly exitCode: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly durationMs: number;
  readonly timedOut: boolean;
}

interface RawHostExecResponse {
  readonly exitCode?: number;
  readonly exit_code?: number;
  readonly stdout?: string;
  readonly stderr?: string;
  readonly durationMs?: number;
  readonly duration_ms?: number;
  readonly timedOut?: boolean;
  readonly timed_out?: boolean;
}

/**
 * Compares two filesystem module paths with Windows case-insensitivity and
 * relative-path resolution.
 */
export function isSameModulePath(
  a: string,
  b: string,
  platform: NodeJS.Platform = process.platform,
): boolean {
  if (a.length === 0 || b.length === 0) {
    return false;
  }
  const resolvedA = path.resolve(a);
  const resolvedB = path.resolve(b);
  return platform === "win32"
    ? resolvedA.toLowerCase() === resolvedB.toLowerCase()
    : resolvedA === resolvedB;
}

/**
 * Reports whether the current ESM module (import.meta.url) is the direct Node
 * process entrypoint (process.argv[1]).
 */
export function isMainModule(
  metaUrl: string,
  argvPath: string | undefined = process.argv[1],
  platform: NodeJS.Platform = process.platform,
): boolean {
  if (argvPath === undefined || argvPath.length === 0) {
    return false;
  }
  return isSameModulePath(fileURLToPath(metaUrl), argvPath, platform);
}

export interface PluginHostClientOptions {
  /** Protocol input stream (defaults to process.stdin). */
  readonly input?: Readable;
  /** Protocol-only JSON-RPC output stream (defaults to process.stdout). */
  readonly output?: Writable;
  /** Diagnostic log stream, strictly separated from output (defaults to process.stderr). */
  readonly logStream?: Writable;
  /** Maximum bytes allowed per NDJSON control frame. */
  readonly maxMessageBytes?: number;
}

interface PendingCall {
  readonly resolve: (value: unknown) => void;
  readonly reject: (err: Error) => void;
  readonly timer?: ReturnType<typeof setTimeout>;
}

/**
 * Stdio JSON-RPC 2.0 client for NeoWarp TypeScript plugins.
 * stdout carries strictly bounded newline-delimited JSON-RPC frames; all
 * plugin logs are routed exclusively to stderr.
 */
export class PluginHostClient {
  private readonly input: Readable;
  private readonly output: Writable;
  private readonly logStream: Writable;
  private readonly maxMessageBytes: number;
  private readonly pending = new Map<JsonRpcId, PendingCall>();
  private readonly requestHandlers = new Map<string, RequestHandler>();
  private readonly notificationHandlers = new Map<string, NotificationHandler>();

  private nextId = 1;
  private started = false;
  private closed = false;
  private chunks: Buffer[] = [];
  private bufferedBytes = 0;
  private discardingOversized = false;

  private readonly onDataBound: (chunk: Buffer | string) => void;
  private readonly onEndBound: () => void;

  constructor(options: PluginHostClientOptions = {}) {
    this.input = options.input ?? process.stdin;
    this.output = options.output ?? process.stdout;
    this.logStream = options.logStream ?? process.stderr;
    this.maxMessageBytes = options.maxMessageBytes ?? MAX_CONTROL_MESSAGE_BYTES;
    this.onDataBound = (chunk) => this.handleChunk(chunk);
    this.onEndBound = () => this.close("host input closed");
  }

  start(): void {
    if (this.started || this.closed) {
      return;
    }
    this.started = true;
    this.input.on("data", this.onDataBound);
    this.input.on("end", this.onEndBound);
    this.input.on("close", this.onEndBound);
  }

  close(reason = "plugin host client closed"): void {
    if (this.closed) {
      return;
    }
    this.closed = true;
    if (this.started) {
      this.input.off("data", this.onDataBound);
      this.input.off("end", this.onEndBound);
      this.input.off("close", this.onEndBound);
    }
    const err = new JsonRpcError(RPC_ERROR_CODES.CANCELLED, reason);
    for (const call of this.pending.values()) {
      if (call.timer !== undefined) {
        clearTimeout(call.timer);
      }
      call.reject(err);
    }
    this.pending.clear();
  }

  /** Writes structured diagnostic logs to stderr ONLY (never protocol stdout). */
  log(level: LogLevel, message: string, fields?: Readonly<Record<string, unknown>>): void {
    const entry = fields === undefined ? { level, message } : { level, message, ...fields };
    this.logStream.write(`${JSON.stringify(entry)}\n`);
  }

  onRequest(method: string, handler: RequestHandler): void {
    this.requestHandlers.set(method, handler);
  }

  onNotification(method: string, handler: NotificationHandler): void {
    this.notificationHandlers.set(method, handler);
  }

  request<TResult = unknown>(
    method: string,
    params?: unknown,
    timeoutMs?: number,
  ): Promise<TResult> {
    if (this.closed) {
      return Promise.reject(new JsonRpcError(RPC_ERROR_CODES.CANCELLED, "client is closed"));
    }
    const id = this.nextId;
    this.nextId += 1;

    const req: JsonRpcRequest =
      params === undefined
        ? { jsonrpc: JSONRPC_VERSION, id, method }
        : { jsonrpc: JSONRPC_VERSION, id, method, params };

    return new Promise<TResult>((resolve, reject) => {
      let timer: ReturnType<typeof setTimeout> | undefined;
      if (timeoutMs !== undefined && timeoutMs > 0) {
        timer = setTimeout(() => {
          this.pending.delete(id);
          reject(new JsonRpcError(RPC_ERROR_CODES.TIMEOUT, `rpc request ${method} timed out`));
        }, timeoutMs);
      }
      const entry: PendingCall =
        timer === undefined
          ? { resolve: (v) => resolve(v as TResult), reject }
          : { resolve: (v) => resolve(v as TResult), reject, timer };
      this.pending.set(id, entry);
      try {
        this.writeFrame(req);
      } catch (err) {
        if (timer !== undefined) {
          clearTimeout(timer);
        }
        this.pending.delete(id);
        reject(err instanceof Error ? err : new Error(String(err)));
      }
    });
  }

  notify(method: string, params?: unknown): void {
    if (this.closed) {
      throw new JsonRpcError(RPC_ERROR_CODES.CANCELLED, "client is closed");
    }
    const msg: JsonRpcRequest =
      params === undefined
        ? { jsonrpc: JSONRPC_VERSION, method }
        : { jsonrpc: JSONRPC_VERSION, method, params };
    this.writeFrame(msg);
  }

  openView<K extends DeclarativeViewKind>(envelope: ViewEnvelope<K>): Promise<unknown> {
    return this.request(RPC_METHODS.VIEW_OPEN, envelope);
  }

  patchView<K extends DeclarativeViewKind>(patch: ViewPatch<K>): Promise<unknown> {
    return this.request(RPC_METHODS.VIEW_PATCH, patch);
  }

  closeView(viewId: string): Promise<unknown> {
    return this.request(RPC_METHODS.VIEW_CLOSE, { viewId });
  }

  sendStreamChunk(chunk: StreamChunk): void {
    this.notify(RPC_METHODS.VIEW_STREAM_CHUNK, chunk);
  }

  listBots(req: BotsListRequest = {}, timeoutMs?: number): Promise<BotsListResult> {
    return this.request<BotsListResult>(RPC_METHODS.HOST_BOTS_LIST, req, timeoutMs);
  }

  deliverBotMessage(
    req: BotDeliverMessageRequest,
    timeoutMs?: number,
  ): Promise<BotDeliverMessageResult> {
    return this.request<BotDeliverMessageResult>(
      RPC_METHODS.HOST_BOTS_DELIVER_MESSAGE,
      req,
      timeoutMs,
    );
  }

  updateBotItem(req: BotItemUpdateRequest, timeoutMs?: number): Promise<BotItemUpdateResult> {
    return this.request<BotItemUpdateResult>(RPC_METHODS.HOST_BOTS_ITEM_UPDATE, req, timeoutMs);
  }

  subscribeBots(req: BotsSubscribeRequest = {}, timeoutMs?: number): Promise<BotsSubscribeResult> {
    return this.request<BotsSubscribeResult>(RPC_METHODS.HOST_BOTS_SUBSCRIBE, req, timeoutMs);
  }

  private writeFrame(msg: JsonRpcRequest | JsonRpcResponse): void {
    if (this.closed) {
      throw new JsonRpcError(RPC_ERROR_CODES.CANCELLED, "client is closed");
    }
    const line = JSON.stringify(msg);
    const bytes = Buffer.byteLength(line, "utf8");
    if (bytes > this.maxMessageBytes) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.MESSAGE_TOO_LARGE,
        `frame byte size ${bytes} exceeds max ${this.maxMessageBytes}`,
      );
    }
    this.output.write(`${line}\n`);
  }

  private writeErrorFrame(
    id: JsonRpcId | null,
    code: number,
    message: string,
    data?: unknown,
  ): void {
    if (this.closed) {
      return;
    }
    const frame: JsonRpcResponse = {
      jsonrpc: JSONRPC_VERSION,
      id,
      error: data === undefined ? { code, message } : { code, message, data },
    };
    try {
      this.writeFrame(frame);
      return;
    } catch (err) {
      if (this.closed) {
        return;
      }
      if (!(err instanceof JsonRpcError) || err.code !== RPC_ERROR_CODES.MESSAGE_TOO_LARGE) {
        this.log("error", "failed to write rpc error frame", {
          code,
          error: err instanceof Error ? err.message : String(err),
        });
        return;
      }
    }
    try {
      this.writeFrame({
        jsonrpc: JSONRPC_VERSION,
        id,
        error: {
          code: RPC_ERROR_CODES.MESSAGE_TOO_LARGE,
          message: `response exceeds max ${this.maxMessageBytes} bytes`,
        },
      });
    } catch {
      if (this.closed) {
        return;
      }
      try {
        this.writeFrame({
          jsonrpc: JSONRPC_VERSION,
          id,
          error: { code: RPC_ERROR_CODES.MESSAGE_TOO_LARGE, message: "too large" },
        });
      } catch (fallbackErr) {
        this.log("error", "failed to write compact rpc error frame", {
          error: fallbackErr instanceof Error ? fallbackErr.message : String(fallbackErr),
        });
      }
    }
  }

  private handleChunk(raw: Buffer | string): void {
    const buf = typeof raw === "string" ? Buffer.from(raw, "utf8") : raw;
    let start = 0;
    while (start < buf.length && !this.closed) {
      const nl = buf.indexOf(0x0a, start);
      if (nl === -1) {
        const slice = buf.subarray(start);
        if (!this.discardingOversized) {
          const nextLen = this.bufferedBytes + slice.length;
          const trailingCR = slice.length > 0 && slice[slice.length - 1] === 0x0d;
          const allowed = trailingCR ? this.maxMessageBytes + 1 : this.maxMessageBytes;
          if (nextLen > allowed) {
            this.chunks = [];
            this.bufferedBytes = 0;
            this.discardingOversized = true;
            this.sendOversizeError();
          } else {
            this.chunks.push(Buffer.from(slice));
            this.bufferedBytes = nextLen;
          }
        }
        return;
      }

      let part = buf.subarray(start, nl);
      start = nl + 1;
      if (this.discardingOversized) {
        this.discardingOversized = false;
        continue;
      }
      let strippedBufferedCR = false;
      if (part.length > 0) {
        if (part[part.length - 1] === 0x0d) {
          part = part.subarray(0, part.length - 1);
        }
      } else if (this.chunks.length > 0) {
        const lastChunk = this.chunks[this.chunks.length - 1]!;
        if (lastChunk.length > 0 && lastChunk[lastChunk.length - 1] === 0x0d) {
          strippedBufferedCR = true;
        }
      }
      const totalLen = this.bufferedBytes - (strippedBufferedCR ? 1 : 0) + part.length;
      if (totalLen > this.maxMessageBytes) {
        this.chunks = [];
        this.bufferedBytes = 0;
        this.sendOversizeError();
        continue;
      }
      if (strippedBufferedCR) {
        const lastIdx = this.chunks.length - 1;
        this.chunks[lastIdx] = this.chunks[lastIdx]!.subarray(0, this.chunks[lastIdx]!.length - 1);
      }
      if (part.length > 0) {
        this.chunks.push(Buffer.from(part));
      }
      const full = totalLen === 0 ? Buffer.alloc(0) : Buffer.concat(this.chunks, totalLen);
      this.chunks = [];
      this.bufferedBytes = 0;
      const line = full.toString("utf8").trim();
      if (line.length > 0) {
        this.dispatchLine(line);
      }
    }
  }

  private sendOversizeError(): void {
    this.log("error", "dropped oversized inbound rpc frame", {
      maxMessageBytes: this.maxMessageBytes,
    });
    this.writeErrorFrame(
      null,
      RPC_ERROR_CODES.MESSAGE_TOO_LARGE,
      `frame exceeds max ${this.maxMessageBytes} bytes`,
    );
  }

  private dispatchLine(line: string): void {
    let parsed: unknown;
    try {
      parsed = JSON.parse(line);
    } catch {
      this.writeErrorFrame(null, RPC_ERROR_CODES.PARSE_ERROR, "invalid json");
      return;
    }
    if (typeof parsed !== "object" || parsed === null) {
      return;
    }
    const obj = parsed as Record<string, unknown>;
    if (typeof obj["method"] === "string") {
      void this.handleInboundRequest(obj as unknown as JsonRpcRequest);
      return;
    }
    this.handleInboundResponse(obj as unknown as JsonRpcResponse);
  }

  private handleInboundResponse(resp: JsonRpcResponse): void {
    if (resp.id === null || resp.id === undefined) {
      return;
    }
    const call = this.pending.get(resp.id);
    if (call === undefined) {
      return;
    }
    this.pending.delete(resp.id);
    if (call.timer !== undefined) {
      clearTimeout(call.timer);
    }
    if (resp.error !== undefined) {
      call.reject(new JsonRpcError(resp.error.code, resp.error.message, resp.error.data));
    } else {
      call.resolve(resp.result);
    }
  }

  private async handleInboundRequest(req: JsonRpcRequest): Promise<void> {
    if (req.id === undefined) {
      const handler = this.notificationHandlers.get(req.method);
      if (handler !== undefined) {
        try {
          await handler(req.params);
        } catch (err) {
          this.log("error", "notification handler failed", {
            method: req.method,
            error: err instanceof Error ? err.message : String(err),
          });
        }
      }
      return;
    }

    const handler = this.requestHandlers.get(req.method);
    if (handler === undefined) {
      this.writeErrorFrame(
        req.id,
        RPC_ERROR_CODES.METHOD_NOT_FOUND,
        `method not found: ${req.method}`,
      );
      return;
    }

    let result: unknown;
    try {
      result = await handler(req.params);
    } catch (err) {
      const code = err instanceof JsonRpcError ? err.code : RPC_ERROR_CODES.INTERNAL_ERROR;
      const message = err instanceof Error ? err.message : String(err);
      const data = err instanceof JsonRpcError ? err.data : undefined;
      this.writeErrorFrame(req.id, code, message, data);
      return;
    }

    if (this.closed) {
      return;
    }
    try {
      this.writeFrame({
        jsonrpc: JSONRPC_VERSION,
        id: req.id,
        result: result === undefined ? null : result,
      });
    } catch (err) {
      if (this.closed) {
        return;
      }
      const code = err instanceof JsonRpcError ? err.code : RPC_ERROR_CODES.INTERNAL_ERROR;
      const message = err instanceof Error ? err.message : String(err);
      this.writeErrorFrame(req.id, code, message);
    }
  }

  /**
   * Executes a command via the host's `host.runner.execute` capability proxy,
   * normalizing camelCase/snake_case response fields and failing closed (exitCode=1)
   * when an exit code is missing.
   */
  async execHostCommand(req: HostExecRequest, timeoutMs?: number): Promise<HostExecResult> {
    const start = Date.now();
    const raw = await this.request<RawHostExecResponse | undefined>(
      RPC_METHODS.HOST_RUNNER_EXECUTE,
      {
        argv: req.argv,
        ...(req.cwd !== undefined ? { cwd: req.cwd } : {}),
        ...(req.env !== undefined ? { env: req.env } : {}),
        ...(req.stdin !== undefined ? { stdin: req.stdin } : {}),
        ...(req.timeoutMs !== undefined ? { timeoutMs: req.timeoutMs } : {}),
      },
      timeoutMs,
    );
    const exitCode =
      typeof raw?.exitCode === "number"
        ? raw.exitCode
        : typeof raw?.exit_code === "number"
          ? raw.exit_code
          : 1;
    const durationMs =
      typeof raw?.durationMs === "number"
        ? raw.durationMs
        : typeof raw?.duration_ms === "number"
          ? raw.duration_ms
          : Date.now() - start;
    const timedOut = raw?.timedOut === true || raw?.timed_out === true;
    return {
      exitCode,
      stdout: typeof raw?.stdout === "string" ? raw.stdout : "",
      stderr: typeof raw?.stderr === "string" ? raw.stderr : "",
      durationMs,
      timedOut,
    };
  }
}

package extensions

// sharedHostRunnerJS is the embedded ESM multiplexer executed inside a shared
// Node.js host group process (ADE §5.2). Only trusted built-in lightweight
// plugins (isolation="shared", long_lived_connections=false,
// spawns_subprocesses=false, sse=false, mcp=false) are loaded into this runner.
//
// Protocol:
//   - stdout carries strictly newline-delimited JSON-RPC 2.0 frames.
//   - stderr carries structured diagnostic logs.
//   - Reverse plugin -> host RPC calls are wrapped with pluginId via
//     "host.shared.proxy" so Go's CapabilityProxy enforces per-plugin manifests.
const sharedHostRunnerJS = `import { pathToFileURL } from "node:url";

const JSONRPC = "2.0";
const MAX_BYTES = Number(process.env.NEOWARP_MAX_MESSAGE_BYTES || 4 * 1024 * 1024);

let nextId = 1;
const pending = new Map();
const plugins = new Map();

function log(level, message, fields = {}) {
  process.stderr.write(JSON.stringify({ level, message, ...fields }) + "\n");
}

function writeFrame(msg) {
  const line = JSON.stringify(msg);
  if (Buffer.byteLength(line, "utf8") > MAX_BYTES) {
    throw new Error("outbound frame exceeds MAX_BYTES");
  }
  process.stdout.write(line + "\n");
}

function callHostRaw(method, params) {
  const id = nextId++;
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    writeFrame({ jsonrpc: JSONRPC, id, method, params });
  });
}

function createPluginContext(pluginId, initParams) {
  const handlers = new Map();
  return {
    pluginId,
    initParams,
    handlers,
    onRequest(method, fn) {
      handlers.set(method, fn);
    },
    callHost(method, params) {
      return callHostRaw("host.shared.proxy", { pluginId, method, params });
    },
    log(level, message, fields) {
      log(level, message, { pluginId, ...(fields || {}) });
    },
  };
}

async function handleInboundRequest(req) {
  const replyResult = (result) => {
    if (req.id !== undefined) {
      writeFrame({ jsonrpc: JSONRPC, id: req.id, result: result === undefined ? null : result });
    }
  };
  const replyError = (code, message) => {
    if (req.id !== undefined) {
      writeFrame({ jsonrpc: JSONRPC, id: req.id, error: { code, message } });
    }
  };

  try {
    const p = req.params || {};
    if (req.method === "host.shared.load") {
      const { pluginId, entryPath, apiVersion, workspaceId, maxMessageBytes } = p;
      const mod = await import(pathToFileURL(entryPath).href);
      const target = mod.default && typeof mod.default === "object" ? mod.default : mod;
      const ctx = createPluginContext(pluginId, {
        pluginId,
        apiVersion,
        workspaceId,
        maxMessageBytes,
      });
      plugins.set(pluginId, { mod: target, ctx });
      replyResult({ loaded: true, pid: process.pid });
      return;
    }

    if (req.method === "host.shared.dispatch") {
      const { pluginId, method, params } = p;
      const entry = plugins.get(pluginId);
      if (!entry) {
        replyError(-32003, "plugin not loaded in shared host: " + pluginId);
        return;
      }
      if (method === "plugin.initialize") {
        if (typeof entry.mod.initialize === "function") {
          const res = await entry.mod.initialize(entry.ctx, params);
          replyResult(res ?? { ok: true, pid: process.pid });
          return;
        }
        replyResult({ ok: true, pid: process.pid });
        return;
      }
      if (method === "plugin.activate") {
        if (typeof entry.mod.activate === "function") {
          const res = await entry.mod.activate(entry.ctx, params);
          replyResult(res ?? { ok: true, pid: process.pid });
          return;
        }
        replyResult({ ok: true, pid: process.pid });
        return;
      }
      if (method === "plugin.deactivate") {
        let res = { ok: true };
        if (typeof entry.mod.deactivate === "function") {
          res = (await entry.mod.deactivate(entry.ctx, params)) ?? { ok: true };
        }
        plugins.delete(pluginId);
        replyResult(res);
        return;
      }
      if (method === "plugin.health") {
        replyResult({ state: "active", pid: process.pid, loadedPlugins: plugins.size });
        return;
      }
      const fn = entry.ctx.handlers.get(method) ||
        (typeof entry.mod.handleRequest === "function"
          ? (arg) => entry.mod.handleRequest(method, arg, entry.ctx)
          : null);
      if (!fn) {
        replyError(-32601, "method not found for plugin " + pluginId + ": " + method);
        return;
      }
      const out = await fn(params);
      replyResult(out);
      return;
    }

    replyError(-32601, "unknown shared host method: " + req.method);
  } catch (err) {
    const code = typeof err?.code === "number" ? err.code : -32603;
    const msg = err instanceof Error ? err.message : String(err);
    replyError(code, msg);
  }
}

function handleInboundResponse(resp) {
  const slot = pending.get(resp.id);
  if (!slot) {
    return;
  }
  pending.delete(resp.id);
  if (resp.error) {
    const err = new Error(resp.error.message || "rpc error");
    err.code = resp.error.code;
    err.data = resp.error.data;
    slot.reject(err);
  } else {
    slot.resolve(resp.result);
  }
}

let chunks = [];
let buffered = 0;

process.stdin.on("data", (chunk) => {
  const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk, "utf8");
  let start = 0;
  while (start < buf.length) {
    const nl = buf.indexOf(0x0a, start);
    if (nl === -1) {
      const part = buf.subarray(start);
      chunks.push(Buffer.from(part));
      buffered += part.length;
      return;
    }
    const part = buf.subarray(start, nl);
    start = nl + 1;
    chunks.push(Buffer.from(part));
    const full = Buffer.concat(chunks, buffered + part.length);
    chunks = [];
    buffered = 0;
    const line = full.toString("utf8").trim();
    if (!line) {
      continue;
    }
    let msg;
    try {
      msg = JSON.parse(line);
    } catch {
      writeFrame({ jsonrpc: JSONRPC, id: null, error: { code: -32700, message: "parse error" } });
      continue;
    }
    if (msg && typeof msg.method === "string") {
      void handleInboundRequest(msg);
    } else if (msg && msg.id !== undefined) {
      handleInboundResponse(msg);
    }
  }
});

process.stdin.on("end", () => {
  process.exit(0);
});
`

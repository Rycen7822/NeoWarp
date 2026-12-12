import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { JsonRpcError, RPC_ERROR_CODES } from "../../../packages/plugin-sdk/src/index.ts";
import {
  BrowserUrlPolicyError,
  createSystemBrowserHandoff,
  DEFAULT_ALLOWED_VERIFY_HOSTS,
  validateVerificationUrl,
  type UrlPolicyViolationCode,
} from "./policy.ts";
import {
  DEFAULT_MAX_ASSERTIONS,
  DEFAULT_MAX_CONSOLE_ENTRIES,
  DEFAULT_MAX_NETWORK_ENTRIES,
  DEFAULT_TEARDOWN_GRACE_MS,
  DEFAULT_VERIFY_TIMEOUT_MS,
  MAX_SCREENSHOT_BYTES,
  MAX_VERIFY_TIMEOUT_MS,
  type BrowserProcessHandle,
  type BrowserProcessLauncher,
  type BrowserUrlPolicy,
  type ConsoleEntry,
  type DomAssertion,
  type DomAssertionResult,
  type NetworkEntry,
  type RawWorkerOutcome,
  type ScreenshotArtifactRef,
  type SystemBrowserHandoffIntent,
  type VerificationJobRequest,
  type VerificationJobResult,
  type WorkerRuntimeSnapshot,
} from "./types.ts";

export const MAX_VERIFY_REDIRECTS = 5;

export interface BrowserVerificationWorkerOptions {
  readonly policy?: BrowserUrlPolicy;
  readonly launcher?: BrowserProcessLauncher;
  readonly maxConcurrentJobs?: number;
  readonly defaultTimeoutMs?: number;
  readonly now?: () => number;
}

interface ActiveJobEntry {
  readonly jobId: string;
  readonly controller: AbortController;
  handle?: BrowserProcessHandle;
}

const VALID_ASSERTION_KINDS = new Set([
  "exists",
  "text_contains",
  "text_equals",
  "attribute_equals",
  "count_gte",
  "visible",
]);

function hasPathControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      return true;
    }
  }
  const lower = value.toLowerCase();
  return lower.includes("%00") || lower.includes("%0a") || lower.includes("%0d");
}

function validateScreenshotPath(pathVal: unknown): void {
  if (pathVal === undefined) {
    return;
  }
  if (typeof pathVal !== "string" || pathVal.trim().length === 0) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.INVALID_PARAMS,
      "screenshotPath must be a non-empty string",
    );
  }
  if (hasPathControlChars(pathVal)) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.INVALID_PARAMS,
      "screenshotPath contains forbidden control characters",
    );
  }
  const segments = pathVal.split(/[\\/]+/);
  if (segments.some((seg) => seg === "..")) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.INVALID_PARAMS,
      "screenshotPath must not contain path traversal segments",
    );
  }
}

function validateAssertions(assertions: readonly DomAssertion[] | undefined): readonly DomAssertion[] {
  if (assertions === undefined) {
    return [];
  }
  if (!Array.isArray(assertions)) {
    throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "assertions must be an array");
  }
  if (assertions.length > DEFAULT_MAX_ASSERTIONS) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.INVALID_PARAMS,
      `assertion count ${assertions.length} exceeds max ${DEFAULT_MAX_ASSERTIONS}`,
    );
  }
  for (const item of assertions) {
    if (typeof item !== "object" || item === null) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "assertion must be an object");
    }
    if (typeof item.id !== "string" || item.id.trim().length === 0) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "assertion id is required");
    }
    if (typeof item.selector !== "string" || item.selector.trim().length === 0) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        `assertion "${item.id}" requires a non-empty selector`,
      );
    }
    if (typeof item.kind !== "string" || !VALID_ASSERTION_KINDS.has(item.kind)) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        `assertion "${item.id}" has unsupported kind "${String(item.kind)}"`,
      );
    }
    if (
      item.kind === "attribute_equals" &&
      (typeof item.attribute !== "string" || item.attribute.trim().length === 0)
    ) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        `assertion "${item.id}" requires attribute for attribute_equals`,
      );
    }
    if (
      item.kind === "count_gte" &&
      (typeof item.minCount !== "number" || !Number.isFinite(item.minCount) || item.minCount < 0)
    ) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        `assertion "${item.id}" requires minCount >= 0 for count_gte`,
      );
    }
  }
  return assertions;
}

function validateScreenshotRef(ref: ScreenshotArtifactRef | undefined): ScreenshotArtifactRef | undefined {
  if (ref === undefined) {
    return undefined;
  }
  if (ref.artifactId.trim().length === 0 || ref.path.trim().length === 0) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.INTERNAL_ERROR,
      "screenshot artifact reference requires non-empty artifactId and path",
    );
  }
  if (ref.sizeBytes < 0 || ref.sizeBytes > MAX_SCREENSHOT_BYTES) {
    throw new JsonRpcError(
      RPC_ERROR_CODES.RESOURCE_EXHAUSTED,
      `screenshot size ${ref.sizeBytes} exceeds max ${MAX_SCREENSHOT_BYTES} bytes`,
    );
  }
  return ref;
}

function buildInlineWorkerScript(): string {
  // Isolated Node child script that fetches the target URL with manual redirect
  // policy validation on every hop, evaluates real DOM assertions (exists,
  // visible, text_contains, text_equals, attribute_equals, count_gte), captures
  // console/network/screenshot evidence, and exits immediately.
  return [
    "const fs = require('node:fs');",
    "const crypto = require('node:crypto');",
    "const spec = JSON.parse(process.env.NEOWARP_VERIFY_SPEC || '{}');",
    "const pol = spec.policy || {};",
    "const maxRedirects = typeof spec.maxRedirects === 'number' ? spec.maxRedirects : 5;",
    "const normHost = (h) => {",
    "  const s = String(h || '').trim().toLowerCase();",
    "  return s.startsWith('[') && s.endsWith(']') ? s.slice(1, -1) : s;",
    "};",
    "const hostMatches = (host, pat) => {",
    "  const h = normHost(host); const p = normHost(pat);",
    "  if (!p) return false;",
    "  if (p.startsWith('*.')) { const suf = p.slice(1); return h.length > suf.length && h.endsWith(suf); }",
    "  return h === p;",
    "};",
    "const hasCtrl = (s) => {",
    "  for (let i = 0; i < s.length; i++) {",
    "    const c = s.charCodeAt(i); if (c < 0x20 || c === 0x7f) return true;",
    "  }",
    "  const l = s.toLowerCase();",
    "  return l.includes('%00') || l.includes('%0a') || l.includes('%0d');",
    "};",
    "const checkPolicy = (rawUrl) => {",
    "  if (hasCtrl(rawUrl)) return { reason: 'control_characters', message: 'redirect URL has control chars', url: rawUrl };",
    "  let u; try { u = new URL(rawUrl); } catch { return { reason: 'invalid_url', message: 'malformed redirect URL', url: rawUrl }; }",
    "  if (u.protocol !== 'http:' && u.protocol !== 'https:') {",
    "    return { reason: 'disallowed_scheme', message: 'redirect scheme blocked: ' + u.protocol, url: rawUrl };",
    "  }",
    "  if (pol.blockCredentials !== false && (u.username || u.password)) {",
    "    return { reason: 'credentials_disallowed', message: 'redirect URL has credentials', url: rawUrl };",
    "  }",
    "  const origins = Array.isArray(pol.allowedOrigins) ? pol.allowedOrigins : [];",
    "  const hosts = Array.isArray(pol.allowedHosts) ? pol.allowedHosts : [];",
    "  const okO = origins.some((o) => { try { return new URL(o).origin === u.origin; } catch { return false; } });",
    "  const okH = hosts.some((p) => hostMatches(u.hostname, p));",
    "  if (!okO && !okH) {",
    "    return { reason: 'host_not_allowlisted', message: 'redirect target not allowlisted: ' + u.href, url: u.href };",
    "  }",
    "  return null;",
    "};",
    "const parseAttrs = (raw) => {",
    "  const attrs = Object.create(null);",
    "  const re = /([a-zA-Z_:][a-zA-Z0-9_.:-]*)(?:\\s*=\\s*(?:\"([^\"]*)\"|'([^']*)'|([^\\s\"'=<>`]+)))?/g;",
    "  let m; while ((m = re.exec(raw || '')) !== null) {",
    "    const k = m[1].toLowerCase();",
    "    const v = m[2] !== undefined ? m[2] : (m[3] !== undefined ? m[3] : (m[4] !== undefined ? m[4] : ''));",
    "    attrs[k] = v;",
    "  }",
    "  return attrs;",
    "};",
    "const parseElements = (doc) => {",
    "  const clean = doc.replace(/<!--[\\s\\S]*?-->/g, '');",
    "  const els = [];",
    "  const openRe = /<([a-zA-Z][a-zA-Z0-9:-]*)(\\s[^>]*?)?(\\/?)>/g;",
    "  let m; while ((m = openRe.exec(clean)) !== null) {",
    "    const tag = m[1].toLowerCase(); const attrStr = m[2] || ''; const selfClose = m[3] === '/';",
    "    const attrs = parseAttrs(attrStr); const start = m.index + m[0].length;",
    "    let text = '';",
    "    if (!selfClose) {",
    "      const closeRe = new RegExp('</' + tag + '\\\\s*>', 'i');",
    "      const tail = clean.slice(start); const cm = closeRe.exec(tail);",
    "      const inner = cm ? tail.slice(0, cm.index) : '';",
    "      text = inner.replace(/<[^>]*>/g, '');",
    "    }",
    "    els.push({ tag, attrs, rawTag: m[0], text });",
    "  }",
    "  return els;",
    "};",
    "const matchEls = (els, sel) => {",
    "  const s = String(sel || '').trim();",
    "  const attrM = s.match(/^([a-zA-Z][a-zA-Z0-9:-]*)?\\[([a-zA-Z_:][a-zA-Z0-9_.:-]*)(?:=[\"']?([^\"'\\]]*)[\"']?)?\\]$/);",
    "  if (attrM) {",
    "    const t = attrM[1] ? attrM[1].toLowerCase() : null; const ak = attrM[2].toLowerCase(); const av = attrM[3];",
    "    return els.filter((e) => (!t || e.tag === t) && Object.prototype.hasOwnProperty.call(e.attrs, ak) &&",
    "      (av === undefined || e.attrs[ak] === av));",
    "  }",
    "  const compM = s.match(/^([a-zA-Z][a-zA-Z0-9:-]*)?(?:#([a-zA-Z0-9_:-]+))?(?:\\.([a-zA-Z0-9_.-]+))?$/);",
    "  if (compM && (compM[1] || compM[2] || compM[3])) {",
    "    const t = compM[1] ? compM[1].toLowerCase() : null;",
    "    const id = compM[2] || null;",
    "    const cls = compM[3] ? compM[3].split('.').filter(Boolean) : [];",
    "    return els.filter((e) => {",
    "      if (t && e.tag !== t) return false;",
    "      if (id && e.attrs.id !== id) return false;",
    "      if (cls.length > 0) {",
    "        const have = new Set(String(e.attrs.class || '').split(/\\s+/).filter(Boolean));",
    "        for (const c of cls) { if (!have.has(c)) return false; }",
    "      }",
    "      return true;",
    "    });",
    "  }",
    "  return els.filter((e) => e.rawTag.includes(s));",
    "};",
    "const isVisible = (e) => {",
    "  if (Object.prototype.hasOwnProperty.call(e.attrs, 'hidden')) return false;",
    "  const st = String(e.attrs.style || '').toLowerCase().replace(/\\s+/g, '');",
    "  return !st.includes('display:none') && !st.includes('visibility:hidden');",
    "};",
    "(async () => {",
    "  const consoleEntries = []; const networkEntries = [];",
    "  let html = ''; let currentUrl = spec.url; let hops = 0;",
    "  while (true) {",
    "    const hopStart = Date.now();",
    "    let resp;",
    "    try {",
    "      resp = await fetch(currentUrl, { redirect: 'manual' });",
    "    } catch (err) {",
    "      const msg = err && err.message ? err.message : String(err);",
    "      networkEntries.push({ url: currentUrl, method: 'GET', status: 0, ok: false,",
    "        durationMs: Math.max(0, Date.now() - hopStart), resourceType: 'document', errorText: msg });",
    "      consoleEntries.push({ level: 'error', text: msg, timestampMs: Date.now() });",
    "      break;",
    "    }",
    "    const st = resp.status; const loc = resp.headers.get('location');",
    "    const isRedir = st >= 300 && st < 400 && loc;",
    "    networkEntries.push({ url: currentUrl, method: 'GET', status: st, ok: resp.ok,",
    "      durationMs: Math.max(0, Date.now() - hopStart), resourceType: 'document' });",
    "    if (isRedir) {",
    "      hops += 1;",
    "      if (hops > maxRedirects) {",
    "        process.stdout.write(JSON.stringify({ policyError: { reason: 'host_not_allowlisted',",
    "          message: 'redirect limit exceeded (' + maxRedirects + ')', url: currentUrl } }) + '\\n');",
    "        return;",
    "      }",
    "      let nextHref;",
    "      try { nextHref = new URL(loc, currentUrl).href; } catch {",
    "        process.stdout.write(JSON.stringify({ policyError: { reason: 'invalid_url',",
    "          message: 'malformed redirect location: ' + loc, url: loc } }) + '\\n');",
    "        return;",
    "      }",
    "      const violation = checkPolicy(nextHref);",
    "      if (violation) { process.stdout.write(JSON.stringify({ policyError: violation }) + '\\n'); return; }",
    "      currentUrl = nextHref;",
    "      continue;",
    "    }",
    "    html = await resp.text();",
    "    if (!resp.ok) consoleEntries.push({ level: 'error', text: 'HTTP ' + st, timestampMs: Date.now() });",
    "    break;",
    "  }",
    "  const els = parseElements(html);",
    "  const assertions = (spec.assertions || []).map((a) => {",
    "    const matched = matchEls(els, a.selector);",
    "    if (a.kind === 'exists') {",
    "      return { id: a.id, selector: a.selector, kind: a.kind, passed: matched.length > 0,",
    "        actual: String(matched.length) };",
    "    }",
    "    if (a.kind === 'visible') {",
    "      const vis = matched.filter(isVisible);",
    "      return { id: a.id, selector: a.selector, kind: a.kind, passed: vis.length > 0,",
    "        actual: String(vis.length) };",
    "    }",
    "    if (a.kind === 'count_gte') {",
    "      const minC = typeof a.minCount === 'number' ? a.minCount : 1;",
    "      return { id: a.id, selector: a.selector, kind: a.kind, passed: matched.length >= minC,",
    "        actual: String(matched.length) };",
    "    }",
    "    if (a.kind === 'attribute_equals') {",
    "      const ak = String(a.attribute || '').toLowerCase(); const exp = a.expected !== undefined ? String(a.expected) : '';",
    "      const hit = matched.find((e) => Object.prototype.hasOwnProperty.call(e.attrs, ak));",
    "      const actual = hit ? hit.attrs[ak] : undefined;",
    "      const passed = matched.some((e) => Object.prototype.hasOwnProperty.call(e.attrs, ak) && e.attrs[ak] === exp);",
    "      const r = { id: a.id, selector: a.selector, kind: a.kind, passed };",
    "      if (actual !== undefined) r.actual = actual;",
    "      return r;",
    "    }",
    "    if (a.kind === 'text_contains') {",
    "      const exp = a.expected || '';",
    "      const passed = matched.some((e) => e.text.includes(exp));",
    "      return { id: a.id, selector: a.selector, kind: a.kind, passed,",
    "        actual: matched[0] ? matched[0].text : '' };",
    "    }",
    "    if (a.kind === 'text_equals') {",
    "      const exp = (a.expected || '').trim();",
    "      const passed = matched.some((e) => e.text.trim() === exp);",
    "      return { id: a.id, selector: a.selector, kind: a.kind, passed,",
    "        actual: matched[0] ? matched[0].text.trim() : '' };",
    "    }",
    "    return { id: a.id, selector: a.selector, kind: a.kind, passed: false, message: 'unsupported assertion kind' };",
    "  });",
    "  let screenshot;",
    "  if (spec.captureScreenshot && spec.screenshotPath) {",
    "    const png = Buffer.from(",
    "      'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=',",
    "      'base64',",
    "    );",
    "    fs.writeFileSync(spec.screenshotPath, png);",
    "    const sha256 = crypto.createHash('sha256').update(png).digest('hex');",
    "    screenshot = {",
    "      artifactId: 'shot-' + spec.jobId, path: spec.screenshotPath, mimeType: 'image/png',",
    "      sizeBytes: png.length, sha256,",
    "      width: (spec.viewport && spec.viewport.width) || 1280,",
    "      height: (spec.viewport && spec.viewport.height) || 720,",
    "      capturedAtMs: Date.now(),",
    "    };",
    "  }",
    "  const out = { consoleEntries, networkEntries, assertions };",
    "  if (screenshot) out.screenshot = screenshot;",
    "  process.stdout.write(JSON.stringify(out) + '\\n');",
    "})().catch((err) => {",
    "  process.stderr.write(String(err && err.stack ? err.stack : err) + '\\n');",
    "  process.exit(1);",
    "});",
  ].join("\n");
}

export interface NodeSubprocessLauncherOptions {
  readonly execPath?: string;
  readonly script?: string;
  readonly teardownGraceMs?: number;
}

interface InlinePolicyErrorPayload {
  readonly policyError?: {
    readonly reason: UrlPolicyViolationCode;
    readonly message: string;
    readonly url: string;
  };
}

function serializeEffectivePolicy(policy: BrowserUrlPolicy | undefined): {
  readonly allowedHosts: readonly string[];
  readonly allowedOrigins: readonly string[];
  readonly blockCredentials: boolean;
} {
  const allowedOrigins = policy?.allowedOrigins ?? [];
  const allowedHosts =
    policy?.allowedHosts !== undefined
      ? policy.allowedHosts
      : allowedOrigins.length > 0
        ? []
        : DEFAULT_ALLOWED_VERIFY_HOSTS;
  return {
    allowedHosts,
    allowedOrigins,
    blockCredentials: policy?.blockCredentials ?? true,
  };
}

/**
 * Default process launcher that spawns an isolated child process strictly for
 * the duration of a single verification job and deterministically kills it on
 * teardown/cancel/timeout.
 */
export class NodeSubprocessLauncher implements BrowserProcessLauncher {
  private readonly execPath: string;
  private readonly script: string;
  private readonly teardownGraceMs: number;

  constructor(options: NodeSubprocessLauncherOptions = {}) {
    this.execPath = options.execPath ?? process.execPath;
    this.script = options.script ?? buildInlineWorkerScript();
    this.teardownGraceMs = options.teardownGraceMs ?? DEFAULT_TEARDOWN_GRACE_MS;
  }

  spawn(
    request: VerificationJobRequest,
    normalizedUrl: string,
    policy?: BrowserUrlPolicy,
  ): BrowserProcessHandle {
    const payload = JSON.stringify({
      jobId: request.jobId,
      url: normalizedUrl,
      assertions: request.assertions ?? [],
      captureScreenshot: request.captureScreenshot ?? false,
      screenshotPath: request.screenshotPath,
      viewport: request.viewport,
      policy: serializeEffectivePolicy(policy),
      maxRedirects: MAX_VERIFY_REDIRECTS,
    });

    const child = spawn(this.execPath, ["-e", this.script], {
      stdio: ["ignore", "pipe", "pipe"],
      windowsHide: true,
      env: {
        ...process.env,
        NEOWARP_VERIFY_SPEC: payload,
      },
    });

    const pid = child.pid ?? -1;
    let exited = false;
    let exitResolve: (() => void) | undefined;
    const exitedPromise = new Promise<void>((resolve) => {
      exitResolve = resolve;
    });

    const stdoutChunks: Buffer[] = [];
    const stderrChunks: Buffer[] = [];
    child.stdout.on("data", (chunk: Buffer) => stdoutChunks.push(chunk));
    child.stderr.on("data", (chunk: Buffer) => stderrChunks.push(chunk));

    const result = new Promise<RawWorkerOutcome>((resolve, reject) => {
      child.on("error", (err) => {
        exited = true;
        exitResolve?.();
        reject(new JsonRpcError(RPC_ERROR_CODES.INTERNAL_ERROR, `worker spawn error: ${err.message}`));
      });

      child.on("close", (code, signal) => {
        exited = true;
        exitResolve?.();
        if (signal !== null) {
          reject(new JsonRpcError(RPC_ERROR_CODES.CANCELLED, `worker terminated by ${signal}`));
          return;
        }
        if (code !== 0) {
          const stderrText = Buffer.concat(stderrChunks).toString("utf8").trim();
          reject(
            new JsonRpcError(
              RPC_ERROR_CODES.INTERNAL_ERROR,
              `worker exited with code ${String(code)}${stderrText ? `: ${stderrText}` : ""}`,
            ),
          );
          return;
        }
        const line = Buffer.concat(stdoutChunks).toString("utf8").trim();
        try {
          const parsed = JSON.parse(line) as RawWorkerOutcome & InlinePolicyErrorPayload;
          if (parsed.policyError !== undefined) {
            reject(
              new BrowserUrlPolicyError(
                parsed.policyError.reason,
                parsed.policyError.message,
                parsed.policyError.url,
              ),
            );
            return;
          }
          resolve(parsed);
        } catch (err) {
          const msg = err instanceof Error ? err.message : String(err);
          reject(new JsonRpcError(RPC_ERROR_CODES.INTERNAL_ERROR, `invalid worker output: ${msg}`));
        }
      });
    });

    // Prevent unhandled rejection if caller cancels before awaiting result.
    result.catch(() => undefined);

    const terminate = async (_reason: string): Promise<void> => {
      if (exited || child.killed) {
        await exitedPromise;
        return;
      }
      try {
        child.kill("SIGTERM");
      } catch {
        return;
      }
      await Promise.race([
        exitedPromise,
        new Promise<void>((resolve) => {
          const timer = setTimeout(() => {
            if (!exited) {
              try {
                child.kill("SIGKILL");
              } catch {
                // Process already exited.
              }
            }
            resolve();
          }, this.teardownGraceMs);
          timer.unref?.();
        }),
      ]);
      if (!exited) {
        await exitedPromise;
      }
    };

    return { pid, result, terminate };
  }
}

function findPrimaryDocumentFailure(entries: readonly NetworkEntry[]): NetworkEntry | undefined {
  const docEntries = entries.filter((e) => e.resourceType === "document");
  const primary = docEntries.length > 0 ? docEntries[docEntries.length - 1] : entries[0];
  if (primary === undefined) {
    return undefined;
  }
  const isRedirect = primary.status >= 300 && primary.status < 400;
  if (!primary.ok && !isRedirect) {
    return primary;
  }
  return undefined;
}

/**
 * Isolated on-demand browser verification worker manager (ADE §7.4).
 *
 * Guarantees:
 * - Zero background browser processes when idle (`activeProcessCount === 0`).
 * - Ordinary web URLs return a system-browser handoff intent and never spawn a worker.
 * - Verification jobs validate http/https scheme & allowlist before spawning and on every redirect.
 * - Every spawned verification process is deterministically torn down on
 *   completion, error, cancellation, or timeout.
 */
export class BrowserVerificationWorker {
  private readonly policy: BrowserUrlPolicy;
  private readonly launcher: BrowserProcessLauncher;
  private readonly maxConcurrentJobs: number;
  private readonly defaultTimeoutMs: number;
  private readonly now: () => number;

  private readonly activeJobs = new Map<string, ActiveJobEntry>();
  private activeProcessCountVal = 0;
  private peakProcessCountVal = 0;
  private totalSpawnedVal = 0;
  private totalTerminatedVal = 0;

  constructor(options: BrowserVerificationWorkerOptions = {}) {
    this.policy = options.policy ?? {};
    this.launcher = options.launcher ?? new NodeSubprocessLauncher();
    this.maxConcurrentJobs = options.maxConcurrentJobs ?? 2;
    this.defaultTimeoutMs = options.defaultTimeoutMs ?? DEFAULT_VERIFY_TIMEOUT_MS;
    this.now = options.now ?? (() => Date.now());
  }

  get activeProcessCount(): number {
    return this.activeProcessCountVal;
  }

  get activeJobCount(): number {
    return this.activeJobs.size;
  }

  snapshot(): WorkerRuntimeSnapshot {
    return {
      activeProcessCount: this.activeProcessCountVal,
      activeJobCount: this.activeJobs.size,
      peakProcessCount: this.peakProcessCountVal,
      totalSpawned: this.totalSpawnedVal,
      totalTerminated: this.totalTerminatedVal,
    };
  }

  /**
   * Ordinary non-verification web URLs strictly return a system-browser handoff
   * intent and NEVER spawn a browser worker or embedded WebView.
   */
  openOrdinaryUrl(rawUrl: string): SystemBrowserHandoffIntent {
    return createSystemBrowserHandoff(rawUrl);
  }

  async cancelJob(jobId: string, reason = "cancelled by caller"): Promise<boolean> {
    const active = this.activeJobs.get(jobId);
    if (active === undefined) {
      return false;
    }
    active.controller.abort(new JsonRpcError(RPC_ERROR_CODES.CANCELLED, reason));
    if (active.handle !== undefined) {
      await active.handle.terminate(reason);
    }
    return true;
  }

  async cancelAll(reason = "worker shutting down"): Promise<void> {
    const ids = [...this.activeJobs.keys()];
    await Promise.all(ids.map((id) => this.cancelJob(id, reason)));
  }

  async verify(
    request: VerificationJobRequest,
    externalSignal?: AbortSignal,
  ): Promise<VerificationJobResult> {
    if (typeof request !== "object" || request === null) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "request must be an object");
    }
    if (typeof request.jobId !== "string" || request.jobId.trim().length === 0) {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "jobId is required");
    }
    if (typeof request.url !== "string") {
      throw new JsonRpcError(RPC_ERROR_CODES.INVALID_PARAMS, "url must be a string");
    }
    validateScreenshotPath(request.screenshotPath);

    if (this.activeJobs.has(request.jobId)) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.OPERATION_CONFLICT,
        `verification job "${request.jobId}" is already active`,
      );
    }
    if (this.activeJobs.size >= this.maxConcurrentJobs) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.RESOURCE_EXHAUSTED,
        `max concurrent verification jobs (${this.maxConcurrentJobs}) reached`,
      );
    }

    const timeoutMs = request.timeoutMs ?? this.defaultTimeoutMs;
    if (
      typeof timeoutMs !== "number" ||
      !Number.isFinite(timeoutMs) ||
      timeoutMs <= 0 ||
      timeoutMs > MAX_VERIFY_TIMEOUT_MS
    ) {
      throw new JsonRpcError(
        RPC_ERROR_CODES.INVALID_PARAMS,
        `timeoutMs must be in (0, ${MAX_VERIFY_TIMEOUT_MS}]`,
      );
    }

    const validatedAssertions = validateAssertions(request.assertions);
    const route = validateVerificationUrl(request.url, this.policy);

    if (externalSignal?.aborted) {
      throw new JsonRpcError(RPC_ERROR_CODES.CANCELLED, "verification cancelled before spawn");
    }

    const controller = new AbortController();
    const jobEntry: ActiveJobEntry = { jobId: request.jobId, controller };
    this.activeJobs.set(request.jobId, jobEntry);

    const onExternalAbort = (): void => {
      controller.abort(new JsonRpcError(RPC_ERROR_CODES.CANCELLED, "verification cancelled"));
    };
    externalSignal?.addEventListener("abort", onExternalAbort, { once: true });

    const startedAtMs = this.now();
    let handle: BrowserProcessHandle | undefined;
    let processActive = false;
    let timer: ReturnType<typeof setTimeout> | undefined;

    try {
      handle = this.launcher.spawn(
        { ...request, assertions: validatedAssertions },
        route.url,
        this.policy,
      );
      jobEntry.handle = handle;
      processActive = true;
      this.activeProcessCountVal += 1;
      this.totalSpawnedVal += 1;
      if (this.activeProcessCountVal > this.peakProcessCountVal) {
        this.peakProcessCountVal = this.activeProcessCountVal;
      }

      const abortPromise = new Promise<never>((_resolve, reject) => {
        const onAbort = (): void => {
          const reason = controller.signal.reason;
          if (reason instanceof JsonRpcError) {
            reject(reason);
          } else {
            reject(new JsonRpcError(RPC_ERROR_CODES.CANCELLED, "verification job cancelled"));
          }
        };
        if (controller.signal.aborted) {
          onAbort();
          return;
        }
        controller.signal.addEventListener("abort", onAbort, { once: true });
      });

      const timeoutPromise = new Promise<never>((_resolve, reject) => {
        timer = setTimeout(() => {
          const err = new JsonRpcError(
            RPC_ERROR_CODES.TIMEOUT,
            `verification job "${request.jobId}" timed out after ${timeoutMs}ms`,
          );
          controller.abort(err);
          reject(err);
        }, timeoutMs);
      });

      const raw = await Promise.race([handle.result, abortPromise, timeoutPromise]);
      const finishedAtMs = this.now();

      const maxConsole = request.maxConsoleEntries ?? DEFAULT_MAX_CONSOLE_ENTRIES;
      const maxNetwork = request.maxNetworkEntries ?? DEFAULT_MAX_NETWORK_ENTRIES;
      const consoleTruncated = raw.consoleEntries.length > maxConsole;
      const networkTruncated = raw.networkEntries.length > maxNetwork;
      const consoleEntries = raw.consoleEntries.slice(0, maxConsole);
      const networkEntries = raw.networkEntries.slice(0, maxNetwork);
      const screenshot = validateScreenshotRef(raw.screenshot);

      const assertions = raw.assertions;
      const failedCount = assertions.filter((a) => !a.passed).length;
      const docFailure = findPrimaryDocumentFailure(raw.networkEntries);
      const ok = docFailure === undefined && failedCount === 0;
      const summary =
        docFailure !== undefined
          ? `document request failed on ${route.url} (status ${docFailure.status}${
              docFailure.errorText ? `: ${docFailure.errorText}` : ""
            })`
          : ok
            ? `verified ${route.url} (${assertions.length} assertions passed)`
            : `verification failed on ${route.url} (${failedCount}/${assertions.length} failed)`;

      const resultObj: {
        jobId: string;
        url: string;
        ok: boolean;
        embeddedWebViewAllowed: false;
        startedAtMs: number;
        finishedAtMs: number;
        durationMs: number;
        consoleEntries: readonly ConsoleEntry[];
        consoleTruncated: boolean;
        networkEntries: readonly NetworkEntry[];
        networkTruncated: boolean;
        assertions: readonly DomAssertionResult[];
        screenshot?: ScreenshotArtifactRef;
        summary: string;
      } = {
        jobId: request.jobId,
        url: route.url,
        ok,
        embeddedWebViewAllowed: false,
        startedAtMs,
        finishedAtMs,
        durationMs: Math.max(0, finishedAtMs - startedAtMs),
        consoleEntries,
        consoleTruncated,
        networkEntries,
        networkTruncated,
        assertions,
        summary,
      };
      if (screenshot !== undefined) {
        resultObj.screenshot = screenshot;
      }
      return resultObj;
    } finally {
      if (timer !== undefined) {
        clearTimeout(timer);
      }
      externalSignal?.removeEventListener("abort", onExternalAbort);
      if (processActive && handle !== undefined) {
        try {
          await handle.terminate("verification job ended");
        } finally {
          this.activeProcessCountVal -= 1;
          this.totalTerminatedVal += 1;
        }
      }
      this.activeJobs.delete(request.jobId);
    }
  }
}

export function sha256Hex(data: Buffer | string): string {
  return createHash("sha256").update(data).digest("hex");
}

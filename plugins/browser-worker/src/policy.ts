import { JsonRpcError, RPC_ERROR_CODES } from "../../../packages/plugin-sdk/src/index.ts";
import type {
  BrowserUrlPolicy,
  SystemBrowserHandoffIntent,
  UrlIntentPurpose,
  UrlRouteDecision,
  VerificationRouteDecision,
} from "./types.ts";

export const DEFAULT_ALLOWED_VERIFY_HOSTS: readonly string[] = [
  "localhost",
  "127.0.0.1",
  "[::1]",
  "::1",
];

const ALLOWED_SCHEMES: ReadonlySet<string> = new Set(["http:", "https:"]);

export type UrlPolicyViolationCode =
  | "empty_url"
  | "control_characters"
  | "invalid_url"
  | "disallowed_scheme"
  | "credentials_disallowed"
  | "host_not_allowlisted";

export class BrowserUrlPolicyError extends JsonRpcError {
  readonly reason: UrlPolicyViolationCode;
  readonly rawUrl: string;

  constructor(reason: UrlPolicyViolationCode, message: string, rawUrl: string) {
    const code =
      reason === "host_not_allowlisted" || reason === "disallowed_scheme"
        ? RPC_ERROR_CODES.CAPABILITY_DENIED
        : RPC_ERROR_CODES.INVALID_PARAMS;
    super(code, message, { reason, url: rawUrl });
    this.name = "BrowserUrlPolicyError";
    this.reason = reason;
    this.rawUrl = rawUrl;
  }
}

export function hasControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      return true;
    }
  }
  const lower = value.toLowerCase();
  return lower.includes("%00") || lower.includes("%0a") || lower.includes("%0d");
}

function normalizeHostToken(host: string): string {
  const trimmed = host.trim().toLowerCase();
  if (trimmed.startsWith("[") && trimmed.endsWith("]")) {
    return trimmed.slice(1, -1);
  }
  return trimmed;
}

function matchesHostPattern(hostname: string, pattern: string): boolean {
  const normHost = normalizeHostToken(hostname);
  const normPattern = normalizeHostToken(pattern);
  if (normPattern.length === 0) {
    return false;
  }
  if (normPattern.startsWith("*.")) {
    const suffix = normPattern.slice(1); // includes leading '.'
    return normHost.length > suffix.length && normHost.endsWith(suffix);
  }
  return normHost === normPattern;
}

/**
 * Validates that rawUrl is a safe HTTP(S) URL. Explicitly blocks file://,
 * javascript:, data:, vbscript:, ftp:, control characters, and embedded credentials.
 */
export function parseSafeHttpUrl(rawUrl: string, blockCredentials = true): URL {
  if (typeof rawUrl !== "string") {
    throw new BrowserUrlPolicyError("invalid_url", "URL must be a string", String(rawUrl));
  }
  if (hasControlChars(rawUrl)) {
    throw new BrowserUrlPolicyError(
      "control_characters",
      "URL contains forbidden control characters",
      rawUrl,
    );
  }
  const trimmed = rawUrl.trim();
  if (trimmed.length === 0) {
    throw new BrowserUrlPolicyError("empty_url", "URL is required", rawUrl);
  }

  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    throw new BrowserUrlPolicyError("invalid_url", `malformed URL: ${rawUrl}`, rawUrl);
  }

  if (!ALLOWED_SCHEMES.has(parsed.protocol)) {
    throw new BrowserUrlPolicyError(
      "disallowed_scheme",
      `URL scheme "${parsed.protocol}" is blocked; only http: and https: are allowed`,
      rawUrl,
    );
  }

  if (parsed.hostname.trim().length === 0) {
    throw new BrowserUrlPolicyError("invalid_url", `URL missing hostname: ${rawUrl}`, rawUrl);
  }

  if (blockCredentials && (parsed.username.length > 0 || parsed.password.length > 0)) {
    throw new BrowserUrlPolicyError(
      "credentials_disallowed",
      "URLs containing embedded credentials are not allowed",
      rawUrl,
    );
  }

  return parsed;
}

/**
 * Validates that rawUrl is an allowed http/https target for an active
 * browser verification job against policy (defaulting to loopback hosts).
 */
export function validateVerificationUrl(
  rawUrl: string,
  policy: BrowserUrlPolicy = {},
): VerificationRouteDecision {
  const parsed = parseSafeHttpUrl(rawUrl, policy.blockCredentials ?? true);

  const allowedOrigins = policy.allowedOrigins ?? [];
  const allowedHosts =
    policy.allowedHosts !== undefined
      ? policy.allowedHosts
      : allowedOrigins.length > 0
        ? []
        : DEFAULT_ALLOWED_VERIFY_HOSTS;

  const originMatched = allowedOrigins.some((entry) => {
    try {
      return new URL(entry).origin === parsed.origin;
    } catch {
      return false;
    }
  });
  const hostMatched = allowedHosts.some((pattern) => matchesHostPattern(parsed.hostname, pattern));

  if (!originMatched && !hostMatched) {
    throw new BrowserUrlPolicyError(
      "host_not_allowlisted",
      `target host "${parsed.hostname}" is not in the browser verification allowlist`,
      rawUrl,
    );
  }

  return {
    action: "verification_job",
    url: parsed.href,
    origin: parsed.origin,
    hostname: normalizeHostToken(parsed.hostname),
    embeddedWebViewAllowed: false,
  };
}

/**
 * Creates a system-browser handoff intent for non-verification ordinary web URLs.
 * NeoWarp never opens ordinary web URLs in an embedded WebView (ADE §7.4).
 */
export function createSystemBrowserHandoff(rawUrl: string): SystemBrowserHandoffIntent {
  const parsed = parseSafeHttpUrl(rawUrl, true);
  return {
    action: "system_browser_handoff",
    url: parsed.href,
    embeddedWebViewAllowed: false,
    reason: "ordinary web URLs must open in the system browser, never an embedded WebView",
  };
}

/**
 * Routes a URL intent:
 * - Ordinary web navigation ("open" | "browse" | "external") strictly returns
 *   a system-browser handoff intent without spawning any verification worker.
 * - Target-page verification ("verify") enforces http/https + allowlist policy.
 */
export function routeUrlIntent(
  rawUrl: string,
  purpose: UrlIntentPurpose,
  policy: BrowserUrlPolicy = {},
): UrlRouteDecision {
  if (purpose !== "verify") {
    return createSystemBrowserHandoff(rawUrl);
  }
  return validateVerificationUrl(rawUrl, policy);
}

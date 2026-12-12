export const DEFAULT_VERIFY_TIMEOUT_MS = 15_000;
export const MAX_VERIFY_TIMEOUT_MS = 60_000;
export const DEFAULT_MAX_CONSOLE_ENTRIES = 200;
export const DEFAULT_MAX_NETWORK_ENTRIES = 200;
export const DEFAULT_MAX_ASSERTIONS = 64;
export const MAX_SCREENSHOT_BYTES = 4 * 1024 * 1024;
export const DEFAULT_TEARDOWN_GRACE_MS = 500;

export type UrlIntentPurpose = "open" | "browse" | "external" | "verify";

export interface BrowserUrlPolicy {
  /**
   * Allowed hostnames or patterns for target-page verification jobs.
   * Examples: "localhost", "127.0.0.1", "[::1]", "app.example.test", "*.staging.test".
   * Defaults to loopback-only hosts when omitted.
   */
  readonly allowedHosts?: readonly string[];
  /**
   * Allowed exact origins (scheme + host + optional port), e.g. "http://127.0.0.1:3000".
   * When non-empty, a target URL matching either allowedOrigins or allowedHosts is permitted.
   */
  readonly allowedOrigins?: readonly string[];
  /** Reject URLs carrying embedded userinfo (user:pass@host). Defaults to true. */
  readonly blockCredentials?: boolean;
}

export interface SystemBrowserHandoffIntent {
  readonly action: "system_browser_handoff";
  readonly url: string;
  readonly embeddedWebViewAllowed: false;
  readonly reason: string;
}

export interface VerificationRouteDecision {
  readonly action: "verification_job";
  readonly url: string;
  readonly origin: string;
  readonly hostname: string;
  readonly embeddedWebViewAllowed: false;
}

export type UrlRouteDecision = SystemBrowserHandoffIntent | VerificationRouteDecision;

export type DomAssertionKind =
  | "exists"
  | "text_contains"
  | "text_equals"
  | "attribute_equals"
  | "count_gte"
  | "visible";

export interface DomAssertion {
  readonly id: string;
  readonly selector: string;
  readonly kind: DomAssertionKind;
  readonly expected?: string;
  readonly attribute?: string;
  readonly minCount?: number;
}

export interface DomAssertionResult {
  readonly id: string;
  readonly selector: string;
  readonly kind: DomAssertionKind;
  readonly passed: boolean;
  readonly actual?: string;
  readonly message?: string;
}

export type ConsoleLevel = "log" | "info" | "warn" | "error" | "debug";

export interface ConsoleEntry {
  readonly level: ConsoleLevel;
  readonly text: string;
  readonly timestampMs: number;
  readonly sourceUrl?: string;
  readonly lineNumber?: number;
}

export interface NetworkEntry {
  readonly url: string;
  readonly method: string;
  readonly status: number;
  readonly ok: boolean;
  readonly durationMs: number;
  readonly resourceType?: string;
  readonly errorText?: string;
}

export type ScreenshotMimeType = "image/png" | "image/jpeg" | "image/webp";

export interface ScreenshotArtifactRef {
  readonly artifactId: string;
  readonly path: string;
  readonly mimeType: ScreenshotMimeType;
  readonly sizeBytes: number;
  readonly sha256: string;
  readonly width: number;
  readonly height: number;
  readonly capturedAtMs: number;
}

export interface VerificationJobRequest {
  readonly jobId: string;
  readonly url: string;
  readonly timeoutMs?: number;
  readonly assertions?: readonly DomAssertion[];
  readonly captureScreenshot?: boolean;
  readonly screenshotPath?: string;
  readonly maxConsoleEntries?: number;
  readonly maxNetworkEntries?: number;
  readonly viewport?: {
    readonly width: number;
    readonly height: number;
  };
}

export interface VerificationJobResult {
  readonly jobId: string;
  readonly url: string;
  readonly ok: boolean;
  readonly embeddedWebViewAllowed: false;
  readonly startedAtMs: number;
  readonly finishedAtMs: number;
  readonly durationMs: number;
  readonly consoleEntries: readonly ConsoleEntry[];
  readonly consoleTruncated: boolean;
  readonly networkEntries: readonly NetworkEntry[];
  readonly networkTruncated: boolean;
  readonly assertions: readonly DomAssertionResult[];
  readonly screenshot?: ScreenshotArtifactRef;
  readonly summary: string;
}

export interface WorkerRuntimeSnapshot {
  readonly activeProcessCount: number;
  readonly activeJobCount: number;
  readonly peakProcessCount: number;
  readonly totalSpawned: number;
  readonly totalTerminated: number;
}

export interface RawWorkerOutcome {
  readonly consoleEntries: readonly ConsoleEntry[];
  readonly networkEntries: readonly NetworkEntry[];
  readonly assertions: readonly DomAssertionResult[];
  readonly screenshot?: ScreenshotArtifactRef;
}

export interface BrowserProcessHandle {
  readonly pid: number;
  readonly result: Promise<RawWorkerOutcome>;
  terminate(reason: string): Promise<void>;
}

export interface BrowserProcessLauncher {
  spawn(
    request: VerificationJobRequest,
    normalizedUrl: string,
    policy?: BrowserUrlPolicy,
  ): BrowserProcessHandle;
}

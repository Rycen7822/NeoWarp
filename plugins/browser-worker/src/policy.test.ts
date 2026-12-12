import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  isValidPluginManifest,
  RPC_ERROR_CODES,
  validatePluginManifest,
} from "../../../packages/plugin-sdk/src/index.ts";
import {
  BrowserUrlPolicyError,
  createSystemBrowserHandoff,
  routeUrlIntent,
  validateVerificationUrl,
} from "./policy.ts";

const HERE = dirname(fileURLToPath(import.meta.url));

test("browser-worker manifest passes rpcv1 schema with dedicated isolation", () => {
  const raw = readFileSync(join(HERE, "..", "neowarp-plugin.json"), "utf8");
  const manifest = JSON.parse(raw) as {
    id: string;
    lifecycle: { isolation: string };
    capabilities: string[];
  };
  assert.deepEqual(validatePluginManifest(manifest), []);
  assert.equal(isValidPluginManifest(manifest), true);
  assert.equal(manifest.id, "neowarp.browser-worker");
  assert.equal(manifest.lifecycle.isolation, "dedicated");
  assert.ok(manifest.capabilities.includes("browser.verify"));
});

test("ordinary web URLs strictly return system-browser handoff and never WebView", () => {
  for (const purpose of ["open", "browse", "external"] as const) {
    const decision = routeUrlIntent("https://example.com/docs?q=1", purpose);
    assert.equal(decision.action, "system_browser_handoff");
    assert.equal(decision.embeddedWebViewAllowed, false);
    assert.equal(decision.url, "https://example.com/docs?q=1");
  }

  const handoff = createSystemBrowserHandoff("http://localhost:5173/app");
  assert.equal(handoff.action, "system_browser_handoff");
  assert.equal(handoff.embeddedWebViewAllowed, false);
});

test("URL policy strictly blocks file://, javascript:, data:, and unsafe tokens", () => {
  const blocked = [
    "file:///etc/passwd",
    "FILE:///C:/Windows/System32/cmd.exe",
    "javascript:alert(1)",
    "JAVASCRIPT:void(0)",
    "data:text/html,<script>alert(1)</script>",
    "vbscript:msgbox(1)",
    "ftp://127.0.0.1/file.txt",
    "http://user:pass@localhost:3000/",
    "http://localhost:3000/bad\nline",
    "http://localhost:3000/bad%0aline",
    "\nhttp://localhost:3000/",
    "http://localhost:3000/\r\n",
    "\thttp://localhost:3000/",
    "   ",
  ];

  for (const bad of blocked) {
    assert.throws(
      () => validateVerificationUrl(bad),
      (err: unknown) => err instanceof BrowserUrlPolicyError,
      `expected verification URL rejection for ${bad}`,
    );
    assert.throws(
      () => createSystemBrowserHandoff(bad),
      (err: unknown) => err instanceof BrowserUrlPolicyError,
      `expected ordinary URL rejection for ${bad}`,
    );
  }
});

test("verification allowlist defaults to loopback and enforces custom hosts/origins", () => {
  const localOk = validateVerificationUrl("http://127.0.0.1:4173/dashboard");
  assert.equal(localOk.action, "verification_job");
  assert.equal(localOk.embeddedWebViewAllowed, false);
  assert.equal(localOk.hostname, "127.0.0.1");

  assert.equal(validateVerificationUrl("https://localhost:8443/").hostname, "localhost");
  assert.equal(validateVerificationUrl("http://[::1]:3000/").hostname, "::1");

  assert.throws(
    () => validateVerificationUrl("https://example.com/"),
    (err: unknown) =>
      err instanceof BrowserUrlPolicyError &&
      err.reason === "host_not_allowlisted" &&
      err.code === RPC_ERROR_CODES.CAPABILITY_DENIED,
  );

  const customWildcard = validateVerificationUrl("https://pr-42.preview.test/login", {
    allowedHosts: ["*.preview.test"],
  });
  assert.equal(customWildcard.hostname, "pr-42.preview.test");

  assert.throws(
    () =>
      validateVerificationUrl("https://preview.test/login", {
        allowedHosts: ["*.preview.test"],
      }),
    (err: unknown) => err instanceof BrowserUrlPolicyError && err.reason === "host_not_allowlisted",
  );

  const originMatch = validateVerificationUrl("https://app.internal:8443/health", {
    allowedOrigins: ["https://app.internal:8443"],
  });
  assert.equal(originMatch.origin, "https://app.internal:8443");

  assert.throws(
    () =>
      validateVerificationUrl("http://app.internal:8443/health", {
        allowedOrigins: ["https://app.internal:8443"],
      }),
    (err: unknown) => err instanceof BrowserUrlPolicyError && err.reason === "host_not_allowlisted",
  );
});

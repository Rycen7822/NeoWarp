import { createHash } from "node:crypto";
import {
  DATASET_ACCESS_MODE_READ_ONLY,
  DATASET_MATERIALIZATION_ZERO_COPY,
  RESEARCH_SCHEMA_VERSION,
  RESEARCH_VERSION_1,
  SyncValidationError,
  type AuthHeaderRef,
  type DatasetFileChecksum,
  type ExperimentSyncSpec,
  type NeoWarpDatasetManifest,
} from "./types.ts";

const ALLOWED_SCHEMES = new Set(["https:", "file:", "ssh:", "s3:", "gs:", "az:"]);
const LOOPBACK_HOSTS = new Set(["localhost", "127.0.0.1", "::1", "[::1]"]);
const SHA256_HEX_REGEX = /^[0-9a-f]{64}$/;
const HEADER_NAME_REGEX = /^[A-Za-z0-9-]+$/;
const FORBIDDEN_AUTH_HEADERS = new Set([
  "host",
  "content-length",
  "transfer-encoding",
  "connection",
]);
const SECRET_REF_REGEX = /^(env|secret|keychain):[A-Za-z0-9_./-]+$/;
const QUERY_SECRET_KEY_REGEX =
  /^(token|access_token|password|passwd|secret|api_key|apikey|access_key|auth)$/i;

export function isValidSha256Hex(value: string): boolean {
  return SHA256_HEX_REGEX.test(value);
}

/**
 * Matches Go's researchv1.ComputeManifestSHA256 byte-for-byte:
 * sorted by rel_path, writing `rel_path\0size_bytes\0sha256\n`.
 */
export function computeManifestSha256(entries: readonly DatasetFileChecksum[]): string {
  const sorted = [...entries].sort((a, b) =>
    a.rel_path < b.rel_path ? -1 : a.rel_path > b.rel_path ? 1 : 0,
  );
  const hash = createHash("sha256");
  for (const entry of sorted) {
    hash.update(entry.rel_path, "utf8");
    hash.update("\0", "utf8");
    hash.update(String(entry.size_bytes), "utf8");
    hash.update("\0", "utf8");
    hash.update(entry.sha256, "utf8");
    hash.update("\n", "utf8");
  }
  return hash.digest("hex");
}

export function validateSafePath(p: string, fieldName: string): void {
  const trimmed = p.trim();
  if (trimmed.length === 0) {
    throw new SyncValidationError("INVALID_PATH", `${fieldName} is required`);
  }
  for (let i = 0; i < trimmed.length; i += 1) {
    const code = trimmed.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      throw new SyncValidationError(
        "UNSAFE_PATH",
        `${fieldName} contains control characters`,
      );
    }
  }
  const normalized = trimmed.replaceAll("\\", "/");
  for (const seg of normalized.split("/")) {
    if (seg === "..") {
      throw new SyncValidationError(
        "UNSAFE_PATH",
        `${fieldName} must not contain path traversal: ${p}`,
      );
    }
  }
}

export function validateRelativeManifestPath(relPath: string): void {
  validateSafePath(relPath, "rel_path");
  if (relPath.includes("\\")) {
    throw new SyncValidationError(
      "UNSAFE_PATH",
      `rel_path must use forward slashes: ${relPath}`,
    );
  }
  if (relPath.startsWith("/") || (relPath.length >= 2 && relPath[1] === ":")) {
    throw new SyncValidationError("UNSAFE_PATH", `rel_path must be relative: ${relPath}`);
  }
  for (const seg of relPath.split("/")) {
    if (seg === "" || seg === "." || seg === "..") {
      throw new SyncValidationError(
        "UNSAFE_PATH",
        `rel_path contains invalid segment "${seg}": ${relPath}`,
      );
    }
  }
}

export function validateAbsoluteRootPath(rootPath: string): void {
  validateSafePath(rootPath, "root_path");
  const norm = rootPath.replaceAll("\\", "/");
  const isAbsUnix = norm.startsWith("/");
  const isAbsWin =
    norm.length >= 3 &&
    /^[A-Za-z]$/.test(norm[0] ?? "") &&
    norm[1] === ":" &&
    norm[2] === "/";
  if (!isAbsUnix && !isAbsWin) {
    throw new SyncValidationError(
      "INVALID_PATH",
      `root_path must be absolute: ${rootPath}`,
    );
  }
}

/**
 * Validates that authentication uses a secret reference (never raw tokens,
 * passwords, or inline credentials) and blocks header injection.
 */
export function validateAuthHeaderRef(ref: AuthHeaderRef): void {
  if (typeof ref !== "object" || ref === null) {
    throw new SyncValidationError("INVALID_AUTH_REF", "auth_header_ref must be an object");
  }
  if (
    typeof ref.header_name !== "string" ||
    !HEADER_NAME_REGEX.test(ref.header_name) ||
    FORBIDDEN_AUTH_HEADERS.has(ref.header_name.toLowerCase())
  ) {
    throw new SyncValidationError(
      "INVALID_AUTH_REF",
      `invalid header_name: ${String(ref.header_name)}`,
    );
  }
  if (
    typeof ref.secret_ref !== "string" ||
    ref.secret_ref.includes("\r") ||
    ref.secret_ref.includes("\n") ||
    ref.secret_ref.includes("..") ||
    !SECRET_REF_REGEX.test(ref.secret_ref)
  ) {
    throw new SyncValidationError(
      "INVALID_AUTH_REF",
      "secret_ref must be a safe reference like env:VAR or secret:path (never a raw token)",
    );
  }
  if (
    ref.scheme !== undefined &&
    ref.scheme !== "Bearer" &&
    ref.scheme !== "Basic" &&
    ref.scheme !== "ApiKey"
  ) {
    throw new SyncValidationError(
      "INVALID_AUTH_REF",
      `unsupported auth scheme: ${String(ref.scheme)}`,
    );
  }
}

export function redactAuthHeaderRef(
  ref?: AuthHeaderRef,
): Readonly<Record<string, string>> | undefined {
  if (ref === undefined) {
    return undefined;
  }
  validateAuthHeaderRef(ref);
  return {
    header_name: ref.header_name,
    secret_ref: ref.secret_ref,
    ...(ref.scheme !== undefined ? { scheme: ref.scheme } : {}),
  };
}

export function validateExperimentSyncSpec(spec: ExperimentSyncSpec): void {
  if (spec.version !== RESEARCH_VERSION_1) {
    throw new SyncValidationError(
      "INVALID_SPEC",
      `unsupported version: ${String(spec.version)}`,
    );
  }
  if (spec.schema_version !== RESEARCH_SCHEMA_VERSION) {
    throw new SyncValidationError(
      "INVALID_SPEC",
      `unsupported schema_version: ${String(spec.schema_version)}`,
    );
  }
  if (spec.provider !== "mlflow" && spec.provider !== "dvc") {
    throw new SyncValidationError(
      "INVALID_SPEC",
      `unsupported provider: ${String(spec.provider)}`,
    );
  }
  if (
    spec.direction !== "push" &&
    spec.direction !== "pull" &&
    spec.direction !== "bidirectional"
  ) {
    throw new SyncValidationError(
      "INVALID_SPEC",
      `unsupported direction: ${String(spec.direction)}`,
    );
  }
  if (!spec.read_only_dataset_guard) {
    throw new SyncValidationError(
      "INVALID_SPEC",
      "read_only_dataset_guard must be true (zero dataset copying enforced)",
    );
  }
  if (typeof spec.endpoint_uri !== "string" || spec.endpoint_uri.trim().length === 0) {
    throw new SyncValidationError("INVALID_ENDPOINT", "endpoint_uri must be a non-empty string");
  }
  let parsed: URL;
  try {
    parsed = new URL(spec.endpoint_uri.trim());
  } catch {
    throw new SyncValidationError(
      "INVALID_ENDPOINT",
      `invalid endpoint_uri: ${spec.endpoint_uri}`,
    );
  }
  if (parsed.username.length > 0 || parsed.password.length > 0) {
    throw new SyncValidationError(
      "EMBEDDED_CREDENTIALS",
      "endpoint_uri must not embed credentials; use auth_header_ref instead",
    );
  }
  for (const [key] of parsed.searchParams) {
    if (QUERY_SECRET_KEY_REGEX.test(key)) {
      throw new SyncValidationError(
        "EMBEDDED_CREDENTIALS",
        `endpoint_uri must not embed credential query parameter "${key}"`,
      );
    }
  }
  const scheme = parsed.protocol.toLowerCase();
  if (scheme === "http:") {
    const host = parsed.hostname.toLowerCase();
    if (!LOOPBACK_HOSTS.has(host)) {
      throw new SyncValidationError(
        "INSECURE_ENDPOINT",
        "plaintext http endpoint_uri is only permitted on loopback",
      );
    }
  } else if (!ALLOWED_SCHEMES.has(scheme)) {
    throw new SyncValidationError(
      "INVALID_ENDPOINT",
      `unsupported endpoint_uri scheme: ${scheme}`,
    );
  }
  if (spec.auth_header_ref !== undefined) {
    validateAuthHeaderRef(spec.auth_header_ref);
  }
}

export function validateDatasetManifest(manifest: NeoWarpDatasetManifest): void {
  if (manifest.version !== RESEARCH_VERSION_1) {
    throw new SyncValidationError(
      "INVALID_DATASET",
      `unsupported version: ${String(manifest.version)}`,
    );
  }
  if (manifest.schema_version !== RESEARCH_SCHEMA_VERSION) {
    throw new SyncValidationError(
      "INVALID_DATASET",
      `unsupported schema_version: ${String(manifest.schema_version)}`,
    );
  }
  if (
    typeof manifest.dataset_id !== "string" ||
    manifest.dataset_id.trim().length === 0 ||
    typeof manifest.name !== "string" ||
    manifest.name.trim().length === 0
  ) {
    throw new SyncValidationError("INVALID_DATASET", "dataset_id and name are required");
  }
  if (typeof manifest.root_path !== "string") {
    throw new SyncValidationError("INVALID_PATH", "root_path must be a string");
  }
  validateAbsoluteRootPath(manifest.root_path);
  if (manifest.access_mode !== DATASET_ACCESS_MODE_READ_ONLY) {
    throw new SyncValidationError(
      "INVALID_DATASET",
      `access_mode must be "${DATASET_ACCESS_MODE_READ_ONLY}"`,
    );
  }
  if (manifest.materialization !== DATASET_MATERIALIZATION_ZERO_COPY) {
    throw new SyncValidationError(
      "INVALID_DATASET",
      `materialization must be "${DATASET_MATERIALIZATION_ZERO_COPY}"`,
    );
  }
  if (!isValidSha256Hex(manifest.manifest_sha256)) {
    throw new SyncValidationError(
      "INVALID_DATASET",
      "manifest_sha256 must be 64 lowercase hex chars",
    );
  }
  if (manifest.file_count < 0 || manifest.total_bytes < 0) {
    throw new SyncValidationError(
      "INVALID_DATASET",
      "file_count and total_bytes must be >= 0",
    );
  }
  if (manifest.entries !== undefined && manifest.entries.length > 0) {
    const seen = new Set<string>();
    let totalBytes = 0;
    for (const entry of manifest.entries) {
      validateRelativeManifestPath(entry.rel_path);
      if (entry.size_bytes < 0) {
        throw new SyncValidationError(
          "INVALID_DATASET",
          `negative size_bytes for ${entry.rel_path}`,
        );
      }
      if (!isValidSha256Hex(entry.sha256)) {
        throw new SyncValidationError(
          "INVALID_DATASET",
          `invalid sha256 for ${entry.rel_path}`,
        );
      }
      if (seen.has(entry.rel_path)) {
        throw new SyncValidationError(
          "INVALID_DATASET",
          `duplicate entry ${entry.rel_path}`,
        );
      }
      seen.add(entry.rel_path);
      totalBytes += entry.size_bytes;
    }
    if (manifest.file_count !== manifest.entries.length) {
      throw new SyncValidationError("INVALID_DATASET", "file_count mismatch");
    }
    if (manifest.total_bytes !== totalBytes) {
      throw new SyncValidationError("INVALID_DATASET", "total_bytes mismatch");
    }
    const want = computeManifestSha256(manifest.entries);
    if (manifest.manifest_sha256 !== want) {
      throw new SyncValidationError(
        "CHECKSUM_MISMATCH",
        `manifest_sha256 mismatch: got ${manifest.manifest_sha256}, want ${want}`,
      );
    }
  }
}

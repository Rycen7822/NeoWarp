import {
  DATASET_ACCESS_MODE_READ_ONLY,
  DATASET_MATERIALIZATION_ZERO_COPY,
  RESEARCH_SCHEMA_VERSION,
  RESEARCH_VERSION_1,
  SyncValidationError,
  type DvcFileManifest,
  type DvcLockManifest,
  type DvcLockStage,
  type DvcOutEntry,
  type ExperimentSyncResult,
  type ExperimentSyncSpec,
  type NeoWarpArtifactRef,
  type NeoWarpDatasetManifest,
  type NeoWarpExperimentSpec,
  type NeoWarpResearchRun,
  type SyncConflict,
} from "./types.ts";
import {
  isValidSha256Hex,
  validateDatasetManifest,
  validateExperimentSyncSpec,
  validateSafePath,
} from "./security.ts";

const MAX_DVC_YAML_BYTES = 2 * 1024 * 1024;
const MD5_HEX_REGEX = /^[0-9a-f]{32}(\.dir)?$/;
const NON_NEG_INT_REGEX = /^\d+$/;
const SAFE_STAGE_NAME_REGEX = /^[A-Za-z0-9_.-]+$/;
const SAFE_META_KEY_REGEX = /^[A-Za-z0-9_.-]+$/;
const FORBIDDEN_OBJECT_KEYS = new Set(["__proto__", "constructor", "prototype"]);

function assertSafeObjectKey(key: string, context: string): void {
  if (FORBIDDEN_OBJECT_KEYS.has(key)) {
    throw new SyncValidationError(
      "UNSAFE_YAML_KEY",
      `forbidden prototype key "${key}" in ${context}`,
    );
  }
}

function validateStageName(stageName: string): void {
  assertSafeObjectKey(stageName, "dvc.lock stage");
  if (!SAFE_STAGE_NAME_REGEX.test(stageName)) {
    throw new SyncValidationError(
      "INVALID_DVC",
      `invalid stageName "${stageName}": must match ${SAFE_STAGE_NAME_REGEX.source}`,
    );
  }
}

function newNullRecord(): Record<string, string> {
  return Object.create(null) as Record<string, string>;
}

function parseNonNegInt(raw: string | undefined, field: string): number {
  const val = (raw ?? "").trim();
  if (!NON_NEG_INT_REGEX.test(val)) {
    throw new SyncValidationError("INVALID_DVC", `invalid integer for ${field}: "${raw ?? ""}"`);
  }
  const n = Number(val);
  if (!Number.isSafeInteger(n) || n < 0) {
    throw new SyncValidationError("INVALID_DVC", `out-of-range integer for ${field}: "${val}"`);
  }
  return n;
}

function stripQuotes(raw: string): string {
  const s = raw.trim();
  if (
    s.length >= 2 &&
    ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'")))
  ) {
    return s.slice(1, -1);
  }
  return s;
}

function yamlScalar(value: string): string {
  if (/^[A-Za-z0-9_./:-]+$/.test(value)) {
    return value;
  }
  return JSON.stringify(value);
}

function validateDvcOutEntry(out: DvcOutEntry): void {
  validateSafePath(out.path, "dvc.out.path");
  if (out.hash === "sha256") {
    if (!isValidSha256Hex(out.checksum)) {
      throw new SyncValidationError(
        "INVALID_DVC",
        `invalid sha256 checksum for "${out.path}"`,
      );
    }
  } else if (out.hash === "md5") {
    if (!MD5_HEX_REGEX.test(out.checksum)) {
      throw new SyncValidationError(
        "INVALID_DVC",
        `invalid md5 checksum for "${out.path}"`,
      );
    }
  } else {
    throw new SyncValidationError("INVALID_DVC", `unsupported hash: ${String(out.hash)}`);
  }
  if (!Number.isInteger(out.size) || out.size < 0) {
    throw new SyncValidationError("INVALID_DVC", `invalid size for "${out.path}"`);
  }
}

/**
 * Maps a read-only zero-copy NeoWarp DatasetManifest into a DVC `.dvc`
 * manifest structure using SHA-256 checksums only (zero data copying).
 */
export function mapDatasetManifestToDvc(
  manifest: NeoWarpDatasetManifest,
): DvcFileManifest {
  validateDatasetManifest(manifest);
  const out: {
    path: string;
    hash: "sha256";
    checksum: string;
    size: number;
    nfiles?: number;
    desc?: string;
  } = {
    path: manifest.root_path,
    hash: "sha256",
    checksum: manifest.manifest_sha256,
    size: manifest.total_bytes,
    nfiles: manifest.file_count,
    desc: `NeoWarp read-only zero-copy dataset: ${manifest.name}`,
  };
  return {
    outs: [out],
    meta: {
      "neowarp.dataset_id": manifest.dataset_id,
      "neowarp.name": manifest.name,
      "neowarp.access_mode": DATASET_ACCESS_MODE_READ_ONLY,
      "neowarp.materialization": DATASET_MATERIALIZATION_ZERO_COPY,
      "neowarp.manifest_sha256": manifest.manifest_sha256,
      "neowarp.verified_at": manifest.verified_at,
    },
  };
}

/**
 * Serializes a DvcFileManifest to canonical `.dvc` YAML without external deps.
 */
export function serializeDvcFile(dvc: DvcFileManifest): string {
  const lines: string[] = ["outs:"];
  const sortedOuts = [...dvc.outs].sort((a, b) =>
    a.path < b.path ? -1 : a.path > b.path ? 1 : 0,
  );
  for (const out of sortedOuts) {
    validateDvcOutEntry(out);
    lines.push(`- ${out.hash}: ${out.checksum}`);
    lines.push(`  size: ${out.size}`);
    if (out.nfiles !== undefined) {
      lines.push(`  nfiles: ${out.nfiles}`);
    }
    lines.push(`  hash: ${out.hash}`);
    lines.push(`  path: ${yamlScalar(out.path)}`);
    if (out.desc !== undefined && out.desc.length > 0) {
      lines.push(`  desc: ${yamlScalar(out.desc)}`);
    }
  }
  const metaKeys = Object.keys(dvc.meta).sort();
  if (metaKeys.length > 0) {
    lines.push("meta:");
    for (const key of metaKeys) {
      assertSafeObjectKey(key, "dvc.meta");
      if (!SAFE_META_KEY_REGEX.test(key)) {
        throw new SyncValidationError("INVALID_DVC", `invalid meta key "${key}"`);
      }
      const val = dvc.meta[key];
      if (val !== undefined) {
        lines.push(`  ${key}: ${yamlScalar(val)}`);
      }
    }
  }
  return `${lines.join("\n")}\n`;
}

/**
 * Parses a bounded `.dvc` YAML file (supports `outs:` and `meta:` blocks).
 */
export function parseDvcFile(yamlText: string): DvcFileManifest {
  if (Buffer.byteLength(yamlText, "utf8") > MAX_DVC_YAML_BYTES) {
    throw new SyncValidationError("DVC_TOO_LARGE", ".dvc manifest exceeds byte limit");
  }
  const lines = yamlText.replaceAll("\r\n", "\n").split("\n");
  let section: "none" | "outs" | "meta" = "none";
  const rawOuts: Record<string, string>[] = [];
  const meta: Record<string, string> = newNullRecord();
  let current: Record<string, string> | null = null;

  for (const rawLine of lines) {
    const trimmed = rawLine.trim();
    if (trimmed.length === 0 || trimmed.startsWith("#")) {
      continue;
    }
    if (rawLine.startsWith("outs:")) {
      section = "outs";
      continue;
    }
    if (rawLine.startsWith("meta:")) {
      section = "meta";
      current = null;
      continue;
    }
    if (section === "outs") {
      if (trimmed.startsWith("- ")) {
        current = newNullRecord();
        rawOuts.push(current);
        const rest = trimmed.slice(2);
        const colon = rest.indexOf(":");
        if (colon > 0) {
          const key = rest.slice(0, colon).trim();
          assertSafeObjectKey(key, "dvc.out");
          current[key] = stripQuotes(rest.slice(colon + 1));
        }
      } else if (current !== null) {
        const colon = trimmed.indexOf(":");
        if (colon > 0) {
          const key = trimmed.slice(0, colon).trim();
          assertSafeObjectKey(key, "dvc.out");
          current[key] = stripQuotes(trimmed.slice(colon + 1));
        }
      }
    } else if (section === "meta") {
      const colon = trimmed.indexOf(":");
      if (colon > 0) {
        const key = trimmed.slice(0, colon).trim();
        assertSafeObjectKey(key, "dvc.meta");
        meta[key] = stripQuotes(trimmed.slice(colon + 1));
      }
    }
  }

  const outs: DvcOutEntry[] = rawOuts.map((item) => {
    const hash: "sha256" | "md5" =
      item["sha256"] !== undefined ? "sha256" : "md5";
    const checksum = item[hash] ?? "";
    const size = parseNonNegInt(item["size"] ?? "0", "dvc.out.size");
    const nfilesRaw = item["nfiles"];
    const entry: {
      path: string;
      hash: "sha256" | "md5";
      checksum: string;
      size: number;
      nfiles?: number;
      desc?: string;
    } = {
      path: item["path"] ?? "",
      hash,
      checksum,
      size,
    };
    if (nfilesRaw !== undefined) {
      entry.nfiles = parseNonNegInt(nfilesRaw, "dvc.out.nfiles");
    }
    if (item["desc"] !== undefined) {
      entry.desc = item["desc"];
    }
    validateDvcOutEntry(entry);
    return entry;
  });

  if (outs.length === 0) {
    throw new SyncValidationError("INVALID_DVC", ".dvc manifest must define at least one out");
  }
  return { outs, meta };
}

/**
 * Reconstructs a validated read-only zero-copy DatasetManifest from a `.dvc`
 * manifest (requires SHA-256 hash for NeoWarp integrity).
 */
export function mapDvcToDatasetManifest(
  dvc: DvcFileManifest,
  defaults?: { readonly datasetId?: string; readonly name?: string },
): NeoWarpDatasetManifest {
  const primary = dvc.outs[0];
  if (primary === undefined) {
    throw new SyncValidationError("INVALID_DVC", "dvc manifest has no outs");
  }
  if (primary.hash !== "sha256") {
    throw new SyncValidationError(
      "INVALID_DVC",
      `DatasetManifest requires sha256 checksum, got ${primary.hash}`,
    );
  }
  const metaAccess = dvc.meta["neowarp.access_mode"];
  if (metaAccess !== undefined && metaAccess !== DATASET_ACCESS_MODE_READ_ONLY) {
    throw new SyncValidationError(
      "INVALID_DATASET",
      `dvc manifest access_mode must be "${DATASET_ACCESS_MODE_READ_ONLY}", got "${metaAccess}"`,
    );
  }
  const metaMat = dvc.meta["neowarp.materialization"];
  if (metaMat !== undefined && metaMat !== DATASET_MATERIALIZATION_ZERO_COPY) {
    throw new SyncValidationError(
      "INVALID_DATASET",
      `dvc manifest materialization must be "${DATASET_MATERIALIZATION_ZERO_COPY}", got "${metaMat}"`,
    );
  }
  const manifest: NeoWarpDatasetManifest = {
    version: RESEARCH_VERSION_1,
    schema_version: RESEARCH_SCHEMA_VERSION,
    dataset_id:
      dvc.meta["neowarp.dataset_id"] ??
      defaults?.datasetId ??
      `dvc-${primary.checksum.slice(0, 12)}`,
    name: dvc.meta["neowarp.name"] ?? defaults?.name ?? primary.path,
    root_path: primary.path,
    access_mode: DATASET_ACCESS_MODE_READ_ONLY,
    materialization: DATASET_MATERIALIZATION_ZERO_COPY,
    manifest_sha256: primary.checksum,
    file_count: primary.nfiles ?? 1,
    total_bytes: primary.size,
    verified_at: dvc.meta["neowarp.verified_at"] ?? new Date().toISOString(),
  };
  validateDatasetManifest(manifest);
  return manifest;
}

/**
 * Builds a deterministic `dvc.lock` (schema 2.0) stage mapping from a NeoWarp
 * ExperimentSpec, ResearchRun, read-only DatasetManifests, and ArtifactRefs.
 */
export function buildDvcLockManifest(
  stages: readonly {
    readonly stageName: string;
    readonly spec: NeoWarpExperimentSpec;
    readonly run: NeoWarpResearchRun;
    readonly datasets: readonly NeoWarpDatasetManifest[];
    readonly artifacts: readonly NeoWarpArtifactRef[];
  }[],
): DvcLockManifest {
  const stageMap: Record<string, DvcLockStage> = Object.create(null) as Record<
    string,
    DvcLockStage
  >;
  for (const item of stages) {
    validateStageName(item.stageName);
    const deps: DvcOutEntry[] = item.datasets.map((ds) => {
      validateDatasetManifest(ds);
      return {
        path: ds.root_path,
        hash: "sha256" as const,
        checksum: ds.manifest_sha256,
        size: ds.total_bytes,
        nfiles: ds.file_count,
      };
    });
    deps.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));

    const outs: DvcOutEntry[] = item.artifacts
      .filter((a) => a.run_id === item.run.run_id)
      .map((a) => {
        validateSafePath(a.path, "artifact.path");
        if (!isValidSha256Hex(a.sha256)) {
          throw new SyncValidationError(
            "INVALID_ARTIFACT",
            `artifact "${a.artifact_id}" sha256 invalid`,
          );
        }
        return {
          path: a.path,
          hash: "sha256" as const,
          checksum: a.sha256,
          size: a.size_bytes,
        };
      })
      .sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));

    stageMap[item.stageName] = {
      cmd: item.spec.command.join(" "),
      deps,
      outs,
    };
  }
  return {
    schema: "2.0",
    stages: stageMap,
  };
}

function serializeDvcEntryBlock(
  entries: readonly DvcOutEntry[],
  indent: string,
): string[] {
  const lines: string[] = [];
  for (const e of entries) {
    validateDvcOutEntry(e);
    lines.push(`${indent}- path: ${yamlScalar(e.path)}`);
    lines.push(`${indent}  hash: ${e.hash}`);
    lines.push(`${indent}  ${e.hash}: ${e.checksum}`);
    lines.push(`${indent}  size: ${e.size}`);
    if (e.nfiles !== undefined) {
      lines.push(`${indent}  nfiles: ${e.nfiles}`);
    }
  }
  return lines;
}

export function serializeDvcLock(lock: DvcLockManifest): string {
  const lines: string[] = [`schema: '${lock.schema}'`, "stages:"];
  for (const stageName of Object.keys(lock.stages).sort()) {
    validateStageName(stageName);
    const stage = lock.stages[stageName];
    if (stage === undefined) {
      continue;
    }
    lines.push(`  ${stageName}:`);
    lines.push(`    cmd: ${yamlScalar(stage.cmd)}`);
    if (stage.deps.length > 0) {
      lines.push("    deps:");
      lines.push(...serializeDvcEntryBlock(stage.deps, "    "));
    }
    if (stage.outs.length > 0) {
      lines.push("    outs:");
      lines.push(...serializeDvcEntryBlock(stage.outs, "    "));
    }
  }
  return `${lines.join("\n")}\n`;
}

export function parseDvcLock(yamlText: string): DvcLockManifest {
  if (Buffer.byteLength(yamlText, "utf8") > MAX_DVC_YAML_BYTES) {
    throw new SyncValidationError("DVC_TOO_LARGE", "dvc.lock exceeds byte limit");
  }
  const lines = yamlText.replaceAll("\r\n", "\n").split("\n");
  let schema = "";
  let inStages = false;
  let currentStageName = "";
  let currentList: "none" | "deps" | "outs" = "none";
  let currentEntry: Record<string, string> | null = null;

  const rawStages = new Map<
    string,
    { cmd: string; deps: Record<string, string>[]; outs: Record<string, string>[] }
  >();

  for (const rawLine of lines) {
    const trimmed = rawLine.trim();
    if (trimmed.length === 0 || trimmed.startsWith("#")) {
      continue;
    }
    if (rawLine.startsWith("schema:")) {
      schema = stripQuotes(rawLine.slice("schema:".length));
      continue;
    }
    if (rawLine.startsWith("stages:")) {
      inStages = true;
      continue;
    }
    if (!inStages) {
      continue;
    }
    const indent = rawLine.length - rawLine.trimStart().length;
    if (indent === 2 && trimmed.endsWith(":")) {
      currentStageName = trimmed.slice(0, -1).trim();
      validateStageName(currentStageName);
      rawStages.set(currentStageName, { cmd: "", deps: [], outs: [] });
      currentList = "none";
      currentEntry = null;
      continue;
    }
    const stageObj = rawStages.get(currentStageName);
    if (stageObj === undefined) {
      continue;
    }
    if (indent === 4) {
      if (trimmed.startsWith("cmd:")) {
        stageObj.cmd = stripQuotes(trimmed.slice(4));
        currentList = "none";
        currentEntry = null;
      } else if (trimmed === "deps:") {
        currentList = "deps";
        currentEntry = null;
      } else if (trimmed === "outs:") {
        currentList = "outs";
        currentEntry = null;
      } else if (trimmed.startsWith("- ") && currentList !== "none") {
        currentEntry = newNullRecord();
        stageObj[currentList].push(currentEntry);
        const rest = trimmed.slice(2);
        const colon = rest.indexOf(":");
        if (colon > 0) {
          const key = rest.slice(0, colon).trim();
          assertSafeObjectKey(key, "dvc.lock entry");
          currentEntry[key] = stripQuotes(rest.slice(colon + 1));
        }
      }
      continue;
    }
    if (indent >= 6 && currentEntry !== null) {
      const colon = trimmed.indexOf(":");
      if (colon > 0) {
        const key = trimmed.slice(0, colon).trim();
        assertSafeObjectKey(key, "dvc.lock entry");
        currentEntry[key] = stripQuotes(trimmed.slice(colon + 1));
      }
    }
  }

  if (schema !== "2.0") {
    throw new SyncValidationError(
      "INVALID_DVC_LOCK",
      `dvc.lock schema must be "2.0", got "${schema}"`,
    );
  }

  const stages: Record<string, DvcLockStage> = Object.create(null) as Record<
    string,
    DvcLockStage
  >;
  const convert = (items: Record<string, string>[]): DvcOutEntry[] =>
    items.map((item) => {
      const hash: "sha256" | "md5" =
        item["sha256"] !== undefined ? "sha256" : "md5";
      const checksum = item[hash] ?? "";
      const size = parseNonNegInt(item["size"] ?? "0", "dvc.lock.size");
      const entry: {
        path: string;
        hash: "sha256" | "md5";
        checksum: string;
        size: number;
        nfiles?: number;
      } = {
        path: item["path"] ?? "",
        hash,
        checksum,
        size,
      };
      if (item["nfiles"] !== undefined) {
        entry.nfiles = parseNonNegInt(item["nfiles"], "dvc.lock.nfiles");
      }
      validateDvcOutEntry(entry);
      return entry;
    });

  for (const [name, raw] of rawStages) {
    stages[name] = {
      cmd: raw.cmd,
      deps: convert(raw.deps),
      outs: convert(raw.outs),
    };
  }
  return { schema: "2.0", stages };
}

export interface DvcSyncOutput {
  readonly result: ExperimentSyncResult;
  readonly exportedDvcFiles: Readonly<Record<string, string>>;
  readonly importedManifests: readonly NeoWarpDatasetManifest[];
}

/**
 * Idempotently reconciles NeoWarp DatasetManifests with DVC `.dvc` manifests.
 * Zero dataset bytes are ever read, mutated, or copied — checksums only.
 */
export function syncDvcManifests(
  spec: ExperimentSyncSpec,
  localManifests: readonly NeoWarpDatasetManifest[],
  remoteDvcFiles: Readonly<Record<string, string>>,
): DvcSyncOutput {
  validateExperimentSyncSpec(spec);
  if (spec.provider !== "dvc") {
    throw new SyncValidationError("INVALID_SPEC", "syncDvcManifests requires provider=dvc");
  }

  const localById = new Map<string, NeoWarpDatasetManifest>();
  for (const m of localManifests) {
    validateDatasetManifest(m);
    localById.set(m.dataset_id, m);
  }

  const remoteById = new Map<string, NeoWarpDatasetManifest>();
  for (const [key, yamlText] of Object.entries(remoteDvcFiles)) {
    const parsed = parseDvcFile(yamlText);
    const manifest = mapDvcToDatasetManifest(parsed, { datasetId: key });
    remoteById.set(manifest.dataset_id, manifest);
  }

  let syncedCount = 0;
  let skippedCount = 0;
  const conflicts: SyncConflict[] = [];
  const exportedDvcFiles: Record<string, string> = {};
  const importedManifests: NeoWarpDatasetManifest[] = [];

  if (spec.direction === "push" || spec.direction === "bidirectional") {
    for (const [id, local] of localById) {
      const remote = remoteById.get(id);
      if (remote !== undefined) {
        if (
          remote.manifest_sha256 === local.manifest_sha256 &&
          remote.root_path === local.root_path
        ) {
          skippedCount += 1;
          continue;
        }
        conflicts.push({
          entity_id: id,
          field: "manifest_sha256",
          reason: `local=${local.manifest_sha256} differs from dvc=${remote.manifest_sha256}`,
        });
        continue;
      }
      exportedDvcFiles[`${id}.dvc`] = serializeDvcFile(mapDatasetManifestToDvc(local));
      syncedCount += 1;
    }
  }

  if (spec.direction === "pull" || spec.direction === "bidirectional") {
    for (const [id, remote] of remoteById) {
      const local = localById.get(id);
      if (local !== undefined) {
        if (spec.direction === "pull") {
          if (
            local.manifest_sha256 === remote.manifest_sha256 &&
            local.root_path === remote.root_path
          ) {
            skippedCount += 1;
          } else {
            conflicts.push({
              entity_id: id,
              field: "manifest_sha256",
              reason: `local=${local.manifest_sha256} differs from dvc=${remote.manifest_sha256}`,
            });
          }
        }
        continue;
      }
      importedManifests.push(remote);
      syncedCount += 1;
    }
  }

  const result: {
    provider: "dvc";
    synced_count: number;
    skipped_count: number;
    conflicts: readonly SyncConflict[];
    completed_at: string;
    dry_run?: boolean;
  } = {
    provider: "dvc",
    synced_count: syncedCount,
    skipped_count: skippedCount,
    conflicts,
    completed_at: new Date().toISOString(),
  };
  if (spec.dry_run) {
    result.dry_run = true;
  }

  return {
    result,
    exportedDvcFiles: spec.dry_run ? {} : exportedDvcFiles,
    importedManifests,
  };
}

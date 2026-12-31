# NeoWarp Software Factory Developer & Operator Guide

This guide covers installing, configuring, authoring blueprints for, and operating the out-of-process **NeoWarp Software Factory** plugin (`plugins/factory/`). For the architectural rationale behind all 12 settled decisions, see [ADR 0008](adr/0008-factory-plugin-architecture.md). For wire schemas and core invariants, see [docs/protocols.md](protocols.md) and [docs/invariants.md](invariants.md).

## 1. Directory Layout

### Runtime Data Layout (`<dataDir>`)

Factory stores all binaries, declarative manifests, and control-plane state under `<dataDir>` (`%APPDATA%\neowarp-ade` for installed Windows builds, `<PORTABLE_ROOT>\data` for portable builds, or `$NEOWARP_ADE_DATA_DIR`), remaining completely isolated from `<dataDir>/automation.db`:

```text
<dataDir>/
├── automation.db                                # Core NeoWarp DB (untouched by Factory)
├── factory/                                     # Factory-exclusive 3-tier storage (local disk only)
│   ├── control.db (+ -wal / -shm)               # Tier 1: 24 STRICT tables, JSONB (<120 MiB hot set)
│   ├── logs/{factory_id}/{run_id}.ndjson[.gz]   # Tier 2: append-only stage logs (stdlib gzip)
│   ├── blobs/{sha256[:2]}/{sha256}              # Tier 2: >64 KiB read-only CAS blobs
│   ├── telemetry.db                             # Tier 3: async 500ms FTS5 trigram search index
│   ├── runs/{run_id}/history.sqlite             # Tier 3: per-run FTS5 continuity archive (<=128 MiB)
│   └── imports-cache/                           # Read-only fetched shared component cache
└── plugins/
    ├── factory/
    │   ├── neowarp-plugin-factory[.exe]         # Standalone Factory binary (serve / cli / hook / mcp)
    │   └── skills/neowarp-factory/SKILL.md      # Bot-only supervision skill
    ├── factory.d/
    │   └── factory.json                         # Frozen factory.v1 manifest
    ├── factory-runners/                         # Optional external sandbox runner binaries
    │   ├── neowarp-runner-docker[.exe]          # Tier 3 Docker container runner
    │   └── neowarp-runner-openhands[.exe]       # Tier 3-5 OpenHands / Cloud / MARS runner
    └── factory-runners.d/                       # Frozen factoryrunner.v1 runner manifests
        ├── docker.json
        └── openhands.json
```

> **Storage requirement**: `<dataDir>/factory/` must reside on a local filesystem (NVMe/SSD/HDD). Startup fails closed if `<dataDir>` points to NFS, SMB/CIFS, FUSE, SSHFS, 9P, EFS, Windows `DRIVE_REMOTE`, or UNC paths (`\\wsl$`, `\\wsl.localhost`, `\\?\UNC\`).

### Source Tree Layout

- **Thin host & frozen protocols (root `go.mod`, zero added deps)**: `protocol/factoryv1/`, `protocol/factoryrunnerv1/`, `protocol/rpcv1/factory.go`, `core/factoryhost/`, `cmd/neowarpd/factory_rpc.go`, `platform/config/schema.go` (`FactoryPluginConfig`), `platform/i18n/domain_factory.go`, `desktop/factory/`, `desktop/approvals/`, `desktop/settings/`.
- **Factory plugin sub-module (independent `plugins/factory/go.mod`)**: `plugins/factory/{blueprint,checkpoint,control,engine,model,policy,safeoutputs,prwatch,handoff,continuity,triggers,runnerhost,store,wire}/`.
- **Optional external runner sub-modules**: `plugins/runners/docker/` and `plugins/runners/openhands/` (each with its own `go.mod`).

## 2. Building & Installing

All build scripts compile with `CGO_ENABLED=0` and `GOTOOLCHAIN=local` inside each plugin's isolated Go module without modifying the root `go.mod`. Run commands from the repository root (load `. .\.work\go-env.ps1` first in PowerShell when using the repo toolchain):

### Main Factory Plugin

```powershell
# Default: installs into .work\portable\data\plugins\factory*
powershell -ExecutionPolicy Bypass -File .\scripts\ci\build_plugin_factory.ps1

# Custom NeoWarp dataDir (writes <DataDir>\plugins\factory and <DataDir>\plugins\factory.d\factory.json)
powershell -ExecutionPolicy Bypass -File .\scripts\ci\build_plugin_factory.ps1 -DataDir "D:\path\to\neowarp-data"

# Cross-compile for Linux or macOS
powershell -ExecutionPolicy Bypass -File .\scripts\ci\build_plugin_factory.ps1 -OutDir "D:\out\plugins" -GoOS linux -GoArch amd64
```

### Optional External Sandbox Runners (Tier 3–5)

By default, Factory executes stages via the built-in **Native Host Runner** (reusing `neowarp-agent`, `core/chat/adapters`, and Local/WSL 2/SSH Git worktrees). To add container or remote microVM sandboxing, build and install the optional `factoryrunner.v1` plugins:

```powershell
# Optional Tier 3 local Docker container runner -> <DataDir>\plugins\factory-runners.d\docker.json
powershell -ExecutionPolicy Bypass -File .\scripts\ci\build_runner_docker.ps1 -DataDir "D:\path\to\neowarp-data"

# Optional Tier 3-5 OpenHands REST/WS/Cloud/MARS runner -> <DataDir>\plugins\factory-runners.d\openhands.json
powershell -ExecutionPolicy Bypass -File .\scripts\ci\build_runner_openhands.ps1 -DataDir "D:\path\to\neowarp-data"
```

External runner security invariants:
- `runner.initialize` probes upstream compatibility and fails closed on incompatible versions.
- The OpenHands runner never places auth tokens in WebSocket URL query parameters (it authenticates in the first frame), replays with `after_seq` while ignoring stale `transient` snapshots, supports `pause`/`resume` during `waiting_human`, and performs zero idle background polling.

### Enabling & Configuring

1. **Desktop UI (recommended)**: Open **Settings → ADE & Plugins → Software Factory Plugin**, toggle **Enable**, and configure safety preset, Bots L1/L2 approval, Feishu L3 approval, SQLite durability/Litestream mode, and default Token/Turn quotas. Once enabled, `LeftFactories` appears in the left rail; when disabled, zero plugin processes start (`BasicModeClean = true`).
2. **Configuration file (`<dataDir>/settings.json`)**:

```json
{
  "factory_plugin": {
    "enabled": true,
    "safety_preset": "balanced",
    "allow_worker_approvals": false,
    "allow_feishu_l3_approval": false,
    "strict_durability": false,
    "litestream_mode": false,
    "default_max_concurrent": 4,
    "default_monthly_weighted_tokens": 50000000,
    "default_monthly_turns": 2000,
    "pricing_table_path": ""
  }
}
```

3. **Standalone CLI debugging**:

```powershell
neowarp-plugin-factory cli compile -dir .\path\to\repo -safety balanced
neowarp-plugin-factory cli run -data-dir .\data -factory-id demo -dir .\path\to\repo -work-dir .\path\to\repo
neowarp-plugin-factory cli status -data-dir .\data -factory-id demo
neowarp-plugin-factory cli logs -data-dir .\data -factory-id demo -stage-run-id <stage_run_id>
neowarp-plugin-factory cli benchmark -data-dir .\data -factory-id demo -dir .\path\to\repo -suite <suite_slug>
```

## 3. Blueprint Authoring (`open-factory-spec` v0.2.0 + v1.0.0)

Factory losslessly compiles both vanilla Warp `open-factory-spec` `0.2.0` repositories and NeoWarp's `1.0.0` superset. All YAML files are parsed via AST with duplicate keys rejected; symlinks, Windows reparse points, and `..` path escapes inside the blueprint tree are rejected fail-closed.

### Repository Layout

```text
<repo-root>/
├── factory.yaml                        # Root manifest: repositories, workerDefaults, scorerDefaults, hooks, blueprint
├── stages/<stage-key>.md               # Leaf stage prompt templates
├── workers/<name>/worker.md            # YAML frontmatter (role, harness, runner, budget, toolPolicy) + prompt body
├── workers/<name>/skills/**/SKILL.md   # Worker-scoped skills
├── skills/**/SKILL.md                  # Factory-scoped shared skills
├── runners/<name>.yaml                 # Reusable sandbox runner definitions
├── automations/<name>/automation.md    # Opt-in Cron / Webhook / PR triggers
├── webhooks/<name>.yaml                # Webhook HMAC/token verification + deliveryIdHeader idempotency
├── scorers/<slug>/scorer.md            # L3 asynchronous LLM-as-a-Judge evaluation rubrics
├── imports/<alias>.yaml                # Remote shared component imports
├── warp-factory-component-exports.yaml # Optional exports manifest when sharing components
└── benchmarks/<suite>/
    ├── suite.yaml                      # Suite definition, matrix configurations, and task slug list
    └── tasks/<task-slug>.yaml          # Individual benchmark tasks with 40-char SHA pinned startingRepoRefs
```

### Example `factory.yaml`

```yaml
schemaVersion: "1.0.0" # Also accepts vanilla open-factory-spec "0.2.0"
name: core-api-factory
safetyPreset: balanced # Combined monotonically with global/factory settings (strictest wins)
repositories:
  - owner: acme
    name: core-api

workerDefaults:
  harness:
    type: claude-code # Mutually exclusive with top-level model
    model: claude-sonnet-4-6
    reasoningLevel: high
  runner: native-worktree
  toolPolicy:
    mode: confirm_risky

scorerDefaults:
  model: claude-haiku-4-5 # Isolated from workerDefaults to prevent self-evaluation bias

hooks:
  - format: neowarp-hook # Top-level hooks are additive; workers cannot remove them
    repository:
      owner: acme
      name: core-api
    path: .factory/hooks
    strict: true

blueprint:
  worker: foreman
  onFailure: exit # Fail-closed default: exit | route | succeed
  maxTotalVisits: 40
  checkpoint:
    gitBranch: true
    excludeGlobs: ["node_modules/**", "dist/**", ".venv/**"]
  start:
    to: implement
  stages:
    implement:
      kind: agent
      worker: coder
      goalGate: true
      maxVisits: 4
      workspaceIsolation: worktree # worktree | container | cloud | microvm | readonly_shared | local_repo
      prompt:
        file: stages/implement.md
      checks: # L1 deterministic verification loop (5m timeout, 8 KiB stderr ring buffer)
        mode: deterministic
        maxIterations: 3
        timeout: 5m
        commands:
          - name: unit-tests
            run: "go test -p 2 -parallel 2 ./..."
      to:
        - stage: review_fanout
          condition: "outcome == 'succeeded'"
    review_fanout:
      kind: parallel
      workspaceIsolation: readonly_shared # Enforces zero working-tree mutations
      maxParallel: 2
      joinPolicy: wait_all
      branches:
        - id: security_review
          kind: agent
          worker: security-reviewer
          prompt: "Audit diff for injection, authz bypass, and secret leaks."
        - id: arch_review
          kind: prompt
          worker: arch-reviewer
          prompt: "Audit layering, error handling, and concurrency invariants."
      to: approve_release
    approve_release:
      kind: agent
      worker: foreman
      workspaceIsolation: readonly_shared
      gates:
        release_signoff:
          mode: human # Enters waiting_human, releases concurrency slot & runner, requires L3 human
          prompt: "Approve patch release?"
          questionType: multiple_choice
          options:
            - { key: A, value: approved, label: "[A] Approve" }
            - { key: R, value: revise, label: "[R] Revise" }
      to:
        - stage: end
          condition: "gate.release_signoff.value == 'approved'"
        - stage: implement
          condition: "gate.release_signoff.value == 'revise'"
```

### Example `workers/coder/worker.md`

```markdown
---
workerRole: implement
runner: native-worktree
concurrency:
  maxConcurrentRuns: 2
toolPolicy:
  mode: workspace_write
  deniedTools: ["git_push_direct", "gh_pr_merge"]
networkPolicy:
  allowedHosts: ["proxy.golang.org", "sum.golang.org"]
---
# Coder Worker

Implement changes strictly inside your isolated worktree and verify all L1 checks pass before finishing.
```

### Compilation, Freeze & Hot Reload

- When a run starts, the compiler freezes the resolved graph, prompts, defaults, and stylesheet rules into `blueprint_runs.blueprint_snapshot_jsonb` with `blueprint_sha256`. Editing `factory.yaml` mid-run never mutates in-flight runs.
- Hot reloads follow Last-Known-Good (LKG) semantics: invalid edits report lint diagnostics without crashing the plugin or replacing the last valid compiled definition.
- `retry`, L1 `checks`, `parallel`/`forEach` (capped at 200 items with random `<untrusted-{16 hex}>` delimiters and `>64 KiB` CAS offloading), L2 `review_quorum`, and `gate` execute as first-class `stage_runs` primitives rather than macro-expanded nodes.

### Remote Shared Components (`imports/`) & Supply-Chain Hardening

Declare remote shared component repositories in `imports/<alias>.yaml` and reference exported workers, skills, or stages with `extends` or `@<alias>/<name>` (backed by `warp-factory-component-exports.yaml` in the remote repo):

```yaml
# imports/platform-kit.yaml
source:
  url: https://github.com/acme/factory-components.git
  ref: 0123456789abcdef0123456789abcdef01234567 # 40-char Git SHA strongly recommended (required in strict)
# Shorthand form is also accepted:
# source: github.com:acme/factory-components@0123456789abcdef0123456789abcdef01234567
```

Supply-chain invariants enforced on every import:
1. **Read-only Git fetch**: Branches and tags are accepted in `balanced`/`permissive` with a lint `WARNING`, and rejected with `ERROR` under `strict` or `cli compile -strict-imports`.
2. **Two-stage fail-closed `skillscan`**: Every imported `skills/` file is SHA-256 cached and statically scanned; `CRITICAL` or `HIGH` findings (pipe-to-shell, reverse shells, destructive `rm`, credential exfiltration, prompt override) abort compilation and materialization.
3. **Zero external hook inheritance**: Imported shared workers never inherit external `hooks` scripts from remote repositories.

### Reproducible Benchmarks (`benchmarks/`)

Define benchmark suites under `benchmarks/<suite>/suite.yaml` listing task slugs in `tasks:`, with each task's prompt, success criteria, and exact **40-character hexadecimal Git commit SHAs** (`startingRepoRefs`) in `benchmarks/<suite>/tasks/<task-slug>.yaml`. Any branch name, tag, or abbreviated SHA fails compilation:

```yaml
# benchmarks/bugfix-core/suite.yaml
name: Core Bugfix Suite
worker: coder
configurations:
  - name: sonnet-high
    workers:
      - worker: coder
        model: claude-sonnet-4-6
tasks:
  - fix-wal-race
```

```yaml
# benchmarks/bugfix-core/tasks/fix-wal-race.yaml
title: Fix WAL contention on shutdown
prompt: "Resolve reader close ordering under load."
successCriteria: "go test -race ./store passes 10/10 runs."
startingRepoRefs:
  - github:acme/core-api@0123456789abcdef0123456789abcdef01234567
```

## 4. Safety Tiers, Bots Redline & Guardrails

### Three-Tier Monotonically Tightening Safety Policy

Effective policy is always `TightenSafetyPreset(global, factoryOverride, repoFactoryYAML)` where **`strict > balanced > permissive`** (unknown values fail closed to `strict`). A repository's `factory.yaml` can tighten policy but can never weaken an operator's global or per-factory setting.

| Tier | Remote Write Access | Protected Targets | Hooks & Publishing |
| :--- | :--- | :--- | :--- |
| **`strict`** | Coding/Review stages hold zero remote write credentials | All direct remote pushes and PR merges blocked inside agent sandboxes | Offline patch export (`GIT_ALLOW_PROTOCOL=""`, `GIT_NO_LAZY_FETCH=1`, `-c core.hooksPath=/dev/null`, `O_NOFOLLOW`, 40-char SHA + PTI digest) -> threat detection -> host privileged Safe Outputs publisher (`--force-with-lease`) |
| **`balanced`** *(default)* | Agents may push `factory/*` branches and open Draft PRs | Default/protected branch pushes, `--force`, PR merges, and edits to `AGENTS.md` / `CLAUDE.md` / `.agents/` hard-blocked | Full `ToolInspectionManager` + Shell AST orchestrator guard + `skillscan` |
| **`permissive`** | Trusted agent workspace/remote operations | Explicit blueprint human gates and L3 human redline still enforced | L3 approvals remain strictly human-only |

### Hook Gatekeeper & Approval Risk Levels (L1–L3)

- Local and WSL 2 stages invoke `neowarp-plugin-factory hook` for low-latency `PreToolUse` / `Stop` (capped at 8 blocks) policy callbacks; container and remote runners route privileged tools through a per-process 256-bit `session_mcp_proxy` (`UnbindTurn` before reuse, `503` when idle).
- **L1 / L2 (low/medium risk tool confirmation)**: Approved by humans, or by supervising Bots only when `allow_worker_approvals: true`.
- **L3 (human redline)**: `blueprint_human_gate` (`waiting_human`), quota hard-stop unlock (`budget_override_required`), PR merge / default-branch push, and skill-evolution promotion. **Bots are unconditionally rejected (`403 Forbidden`)** in both `core/factoryhost` and `plugins/factory` (plus SQLite `CHECK` and `BEFORE INSERT/UPDATE` triggers).

## 5. Token + Turn Quotas & USD Display Telemetry

To prevent billing bypass when using subscription CLIs or unpriced models, Factory enforces hard limits exclusively on **Tokens** and **Turns** across three scopes (`factory`, `project`, `agent`) and three windows (`calendar_month_utc`, `rolling_24h`, `lifetime`):

- **Weighted token formula**: `weighted_tokens = input_tokens + output_tokens + (cached_input_tokens / 10)`.
- **Atomic pre-reservation**: Before each stage run starts, the Single-Writer Actor checks `ledger_used + active_held` inside one `BEGIN IMMEDIATE` transaction across all matching scopes:
  - **80% (default `warn_percent`)**: Records a deduplicated soft warning in `budget_incidents` and emits `quota.warning`.
  - **100% (`hard_stop_enabled = 1`)**: Atomically inserts a `budget_override_required` L3 approval, opens a hard incident, pauses the breaching scope, **commits first (Commit-Before-409)**, and returns `409 Conflict`.
  - **Human recovery**: Approving an override raises limits and records an independent `budget_resume_claims` row without overwriting `stage_runs.result_jsonb`.
- **USD display telemetry only**: Costs are tracked in integer micro-cents (`1 USD = 10,000,000` units, `1e-7 USD`, zero floating point) using an optional editable local JSON pricing file (`pricing_table_path`). Reaching `display_usd_budget_micro_cents` is shown in UI charts only and never triggers automatic hard stops.

Example `pricing_table_path` JSON:

```json
{
  "snapshot_version": "2026-12-01",
  "prices": [
    {
      "provider": "anthropic",
      "model": "claude-sonnet-4-6",
      "input_per_million_micro_cents": 30000000,
      "output_per_million_micro_cents": 150000000,
      "cached_input_per_million_micro_cents": 3000000
    }
  ]
}
```

## 6. Feishu Remote Approval & Right Board Sync

### Prerequisites

1. Build and enable the Feishu channel plugin (`scripts/ci/build_channel_feishu.ps1`) under **Settings → ADE & Plugins → Channels**.
2. Pair your operator Feishu OpenID so it is listed in the channel's `AllowedSenders` allowlist (unpaired senders are rejected).
3. Enable the Factory plugin in **Settings → ADE & Plugins → Software Factory Plugin**.

### Approval Flow & L3 Desktop-Only Default

- When a stage requires approval, the plugin invokes `host.channel.prompt_approval` in addition to posting to desktop `desktop/approvals` (`SourceFactoryGate`).
- Interactive Feishu card clicks route through `core/channels/router.go`, which enforces:
  1. `channel_event_dedup` idempotent event deduplication;
  2. Paired `AllowedSenders` OpenID verification;
  3. 2-step `NeedsConfirm` digest verification on high-risk actions.
- **L3 desktop-only default**: By default, `allow_feishu_l3_approval` is `false`. Clicking approve on an L3 card in Feishu returns a clear prompt directing the operator to confirm on the NeoWarp desktop app. To permit remote Feishu L3 confirmation (after 2-step digest confirmation), explicitly enable **Allow Feishu L3 Approvals** in Settings (or set `factory_plugin.allow_feishu_l3_approval: true`).
- Approved remote decisions are audited with `caller_kind = "human_channel"` and `actor = "channel:feishu:<open_id>"`.

### Right Board CardKit 2.0 Sync

Pinning a Factory status card from `PaneFactory` to the global Right Board (`desktop/boards`) publishes a read-only OpenUI summary (active runs, pending approvals, Token/Turn quota bars, PR Watch state) via `host.board.publish_summary`, which automatically inherits NeoWarp's Feishu CardKit 2.0 board sync.

## 7. Backup (`VACUUM INTO`), Litestream PITR & PostgreSQL 17 Escape

### Hot Local Snapshots (`VACUUM INTO`)

Request a consistent, defragmented single-file snapshot of `control.db` without pausing writes via the `factory.backup.snapshot` RPC:

- Verifies both the source and destination volumes have at least **`2.2x` live database bytes** free (`ErrInsufficientDiskSpace` otherwise).
- Executes `VACUUM INTO` into a temporary file, computes its SHA-256 checksum, and atomically moves it into place (`100–500 ms` typical for `<120 MiB` `control.db`).
- If copying files offline instead of using `VACUUM INTO`, follow sealed-WAL copy rules: stop the plugin cleanly first (or verify no `-journal` exists and checksum `.db` + `-wal` before and after copying).

### Durability & Litestream Continuous PITR

- **Default (`strict_durability: false`)**: `synchronous = NORMAL` + `checkpoint_fullfsync = ON` (process crash / `SIGKILL` safe; power loss may roll back up to 30s of uncheckpointed commits without corruption).
- **Zero-RPO local power-loss (`strict_durability: true`)**: Switches `control.db` to `synchronous = FULL`.
- **Litestream continuous S3/R2 PITR (`litestream_mode: true`)**: **Required whenever running a Litestream sidecar against `control.db`.** Enabling `litestream_mode` disables Factory's built-in Checkpoint Coordinator while keeping `wal_autocheckpoint = 0`, preventing `TRUNCATE` lock contention with Litestream's long read lock.

### PostgreSQL 17 Escape Migration

SQLite WAL comfortably handles single-host fleets of **20–250 concurrent agents** (database throughput exceeds 500–1,000+ agents; containers, Git I/O, and LLM rate limits bottleneck first). Migrate to PostgreSQL 17 only if you require multi-host Active-Active HA, `>300–500` concurrent agents across a cluster, or mandatory network-attached database storage.

Because `plugins/factory/store` enforces hexagonal store ports and Tier 2 cold logs already live outside SQLite (`control.db` stays `<250 MiB`), the cutover window is **`<10 seconds`**:

1. Pause active factory dispatch (`factory.emergency_stop` or drain mode).
2. Capture a clean snapshot via `factory.backup.snapshot` (`VACUUM INTO`) or export directly via the pure-Go migration subcommand:
   ```powershell
   neowarp-plugin-factory migrate-to-postgres --data-dir "D:\path\to\neowarp-data" --out "D:\backup\factory-pg17.sql"
   ```
   The exporter snapshots `control.db` via `VACUUM INTO`, reads all 24 tables in foreign-key topological order via `store.OpenStandaloneDB`, emits deterministic PostgreSQL 17 DDL (`JSONB`, `BIGINT`, `TEXT`, constraints, indexes) plus `COPY ... FROM STDIN` data streams, and writes a row-count + SHA-256 verification manifest (zero external PG driver dependencies).
3. Load the generated SQL stream into PostgreSQL 17 (`psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f factory-pg17.sql`) and verify row counts against the manifest.
4. Point the cluster control plane at PostgreSQL `DATABASE_URL` and resume dispatch.

## 8. Troubleshooting

| Symptom / Error | Likely Cause | Resolution |
| :--- | :--- | :--- |
| Startup fails with `network filesystem` (`ErrNetworkFilesystem`) | `<dataDir>` is on NFS, SMB/CIFS, FUSE, `DRIVE_REMOTE`, or Windows UNC (`\\wsl$`, `\\wsl.localhost`) | Move `<dataDir>` (`NEOWARP_ADE_DATA_DIR`) to a local NVMe/SSD volume. For WSL repositories, keep `<dataDir>` local and execute stages via `NativeHostRunner` / WSL bridge. |
| `wal_checkpoint_starved` or growing `control.db-wal` | A stuck read query is pinning WAL frames, or `litestream_mode: true` is enabled without a running Litestream sidecar | Check stderr for `>250ms` reader slow-query stack traces (reads auto-cancel at `5s`). If not running Litestream, set `litestream_mode: false` so the built-in Checkpoint Coordinator resumes `PASSIVE`/`TRUNCATE`. |
| `409 Conflict` on `factory.issue.checkout` or `factory.quota.reserve` | Another live run holds the issue lock, or a Token/Turn scope hit 100% hard stop (Commit-Before-409) | Inspect `holder_run_id` on checkout conflicts. For quota hard stops, check `factory.approval.list` (`budget_override_required`) and approve a limit increase from desktop UI. |
| `403 Forbidden` on `factory.approval.decide` | A Bot attempted an L3 approval, or a Feishu approval targeted L3 while `allow_feishu_l3_approval` is `false` | L3 approvals (`waiting_human`, quota unlock, PR merge/default branch push, skill evolution) must be decided by a human—use desktop `Approvals` or opt in to Feishu L3 in Settings. |
| Blueprint compile fails on `imports/` or `benchmarks/` | Duplicate YAML key, symlink/reparse point in tree, unpinned import ref under `strict`, `skillscan` `CRITICAL`/`HIGH` finding, or non-40-char benchmark SHA | Run `neowarp-plugin-factory cli compile -dir <repo>` to inspect structured diagnostics; pin imports and benchmark `startingRepoRefs` to full 40-char commit SHAs and remove flagged skill commands. |
| Factory paused or blocked (`automatic_run_brakes` `open`, `unattended_work_limit`, or `unprovable` recovery) | Repeated pre-start failures (`>=12` in 10m at `>=80%` failure or `5` consecutive refusals), unattended restart cap, or OS could not prove a previous worker PID exited | Inspect `factory.brake.status` and host process list, fix underlying runner/provider failures, then reset the brake or manually confirm/resume as a human operator. |
| Windows file-in-use error during backup or upgrade | External tool opened `control.db` directly or process terminated ungracefully | Never open `control.db` read-write from outside `neowarp-plugin-factory`; use `factory.backup.snapshot` for hot backups and `daemon.drain` / `factory.shutdown` for reader-first clean close. |
| External Docker / OpenHands runner ignored or fails init | Missing manifest in `<dataDir>/plugins/factory-runners.d/*.json`, symlinked plugin dir, or incompatible upstream server version | Rebuild with `build_runner_{docker,openhands}.ps1`, ensure `plugins/` and `factory-runners.d/` are regular non-symlink directories, and check `runner.initialize` compatibility diagnostics in stderr. |

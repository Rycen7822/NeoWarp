# ADR 0008: Software Factory Out-of-Process Plugin Architecture

## Context

NeoWarp ADE adds an autonomous, blueprint-driven Software Factory control
plane without bloating core binaries (`cmd/neowarp`, `cmd/neowarpd`),
degrading base terminal cold-start (`BasicModeClean = true`), mutating the
existing 45-table `automation.db`, or introducing external databases or web
runtimes. Twelve architectural decisions lock the plugin boundary, wire
contracts, isolated SQLite WAL engine, quota model, security guardrails,
remote approval path, and native MyGo desktop surface.

## Decisions

1. **Out-of-process plugin boundary and zero root-module dependencies
   (`plugins/factory/`, `core/factoryhost/`, `protocol/factoryv1/`,
   `tests/arch/arch_test.go`)**
   - The Software Factory runs as a standalone out-of-process binary
     (`plugins/factory/` -> `<dataDir>/plugins/factory/neowarp-plugin-factory[.exe]`)
     discovered via declarative manifests in `<dataDir>/plugins/factory.d/*.json`.
   - `plugins/factory/go.mod` is an independent Go module; the repository root
     `go.mod` adds zero new third-party dependencies.
   - `tests/arch/arch_test.go` enforces that `core/*`, `protocol/factory*v1`,
     `cmd/neowarp`, and `cmd/neowarpd` never import `plugins/*`, that
     `core/factoryhost`, `protocol/factoryv1`, and `protocol/factoryrunnerv1`
     stay headless (zero MyGo/UI/terminal/WebView dependencies), and that no
     package outside `plugins/factory/store` calls `*sql.DB.Close()`.
   - When the plugin is uninstalled or disabled (`factory_plugin.enabled = false`),
     `neowarpd` spawns zero Factory processes (`BasicModeClean = true`,
     `ade_optional_procs = 0`). During Windows side-by-side upgrades
     (`daemon.drain`, ADR 0007), `core/factoryhost` sends
     `factory.shutdown(reason="sxs_drain")` so the plugin drains its SQLite
     handles cleanly without terminating live `neowarp-agent` sessions,
     allowing the new instance to reattach within 5s via `AfterSeq`.

2. **First-class Factory surface and isolated Bots supervision
   (`core/factoryhost/capabilities.go`, `plugins/factory/factory.json`,
   `plugins/factory/skills/neowarp-factory/SKILL.md`)**
   - Factory is a first-class NeoWarp module (`LeftFactories` rail entry and
     `PaneFactory` view) whose state and database stay completely decoupled
     from regular Chat sessions.
   - When the Factory plugin is enabled, Bots receive a scoped supervision MCP
     server (`neowarp-plugin-factory mcp` over the relay HTTP bridge,
     WSL2-compatible) and the dedicated `neowarp-factory` skill exposing
     `start`/`status`/`pause`/`resume`/`retry`/`summary`. Regular Chat and
     bare harnesses never receive Factory Bot MCP tools or skills.

3. **Dual-enforced L3 human approval redline
   (`core/factoryhost/host.go`, `protocol/factoryv1/types.go`,
   `plugins/factory/store/migrations/schema.sql`)**
   - Bots may approve low-risk L1/L2 tool confirmations only when
     `allow_worker_approvals` is explicitly enabled.
   - High-impact L3 actions—`blueprint_human_gate` (`waiting_human`), quota
     hard-stop unlock (`budget_override_required`), PR merge / default-branch
     push, and skill-evolution promotion—strictly require a verified human
     caller (`human_desktop` or `human_channel`).
   - This redline is dual-enforced: `core/factoryhost.GuardApprovalDecision` /
     `ValidateL3Caller` rejects `caller_kind = "bot"` with `403 Forbidden`
     before proxying, and the plugin re-enforces it in both Go handlers and
     SQLite schema invariants (`CHECK` constraint plus
     `trg_approvals_no_bot_l3_insert` / `trg_approvals_no_bot_l3_update`).

4. **Frozen bidirectional `protocol/factoryv1` and pluggable
   `protocol/factoryrunnerv1` (`protocol/factoryv1/`,
   `protocol/factoryrunnerv1/`, `plugins/factory/runnerhost/`,
   `plugins/runners/{docker,openhands}/`)**
   - `neowarpd` (`core/factoryhost`) and `neowarp-plugin-factory` communicate
     over `protocol/factoryv1` (bidirectional stdio JSONL JSON-RPC 2.0 on
     `jsonlrpc.Peer`). Plugin-to-host reverse RPCs (`host.agent.*`,
     `host.workspace.*`, `host.secret.lookup`, `host.channel.prompt_approval`,
     `host.board.publish_summary`) reuse native `runtime/agenthost`,
     `core/chat/adapters`, `core/projects`, `core/workspace/git` (Local,
     WSL 2, SSH), OS-sealed credential stores, channels, and boards.
   - Stage execution uses a single runner abstraction backed by the built-in
     `NativeHostRunner` and optional out-of-process Tier 3–5 sandbox runner
     plugins speaking frozen `protocol/factoryrunnerv1` (discovered from
     `<dataDir>/plugins/factory-runners.d/*.json`, e.g. `plugins/runners/docker`
     and `plugins/runners/openhands`, each with its own `go.mod`).
   - External runners enforce fail-closed upstream compatibility probes on
     `runner.initialize`, zero auth tokens in WebSocket URL query strings
     (first-frame auth only for OpenHands), `after_seq` replay ignoring stale
     `transient` snapshots, `pause`/`resume` zero-compute parking during
     `waiting_human`, offline `export_patch`, clean `destroy`, and zero idle
     background polling.

5. **Isolated three-tier SQLite WAL engine and PostgreSQL 17 escape
   (`plugins/factory/store/`)**
   - Factory persists exclusively under `<dataDir>/factory/` (completely
     separate from `<dataDir>/automation.db`):
     - **Tier 1 (`control.db`)**: `<120 MiB` hot working set, 24 `STRICT`
       tables with `JSONB` (`user_version = 1`), zero raw token/log streaming.
     - **Tier 2 (`logs/` & `blobs/`)**: append-only
       `logs/{factory_id}/{run_id}.ndjson[.gz]` (stdlib `compress/gzip`) and
       content-addressed SHA-256 `blobs/` for payloads `>64 KiB`.
     - **Tier 3 (`telemetry.db` & `runs/{run_id}/history.sqlite`)**: async
       500ms-batched FTS5 `trigram` search and per-run `<=128 MiB` FTS5
       continuity archives.
   - All writes serialize through a Single-Writer Actor (`MaxOpenConns = 1`)
     executing `BEGIN IMMEDIATE` (eliminating `SQLITE_BUSY_SNAPSHOT`) with
     Lane 0 immediate control writes and Lane 1 150ms/64-item coalesced
     telemetry; a 4–8 connection `mode=ro` + `PRAGMA query_only=ON` reader
     pool logs stack warnings `>250ms` and cancels queries `>5s`.
   - A dedicated Checkpoint Coordinator (`wal_autocheckpoint = 0`, 50ms
     write-signal debounce) probes `PRAGMA wal_checkpoint(NOOP)`, runs
     non-blocking `PASSIVE` at `>=4000` frames or `30s`, attempts `TRUNCATE`
     (`busy_timeout = 500ms`) at `>=16000` frames or `5s` reader idle, and
     flags `wal_checkpoint_starved` after `>10s` busy.
   - Startup fails closed on network filesystems (`statfs` rejecting NFS,
     SMB/CIFS, FUSE, SSHFS, 9P, EFS on Unix; `GetDriveTypeW` rejecting
     `DRIVE_REMOTE` and UNC paths including `\\wsl$`, `\\wsl.localhost`, and
     `\\?\UNC\` on Windows).
   - Windows enforces `mmap_size = 0` and strict reader-first close order
     (drain/close readers -> stop Checkpoint Coordinator ->
     `CheckpointTruncate` -> close writer). Auxiliary SQLite handles
     (`runs/{run_id}/history.sqlite`, PG snapshot export) open exclusively
     through `plugins/factory/store` (`OpenStandaloneDB`) so `store` remains
     the sole `*sql.DB.Close()` owner across `plugins/factory/`.
   - Default `synchronous = NORMAL` + `checkpoint_fullfsync = ON` can switch
     to `strict_durability = true` (`synchronous = FULL`); enabling
     `litestream_mode = true` disables the built-in Checkpoint Coordinator
     while retaining `wal_autocheckpoint = 0` so Litestream owns checkpoints.
     Hexagonal store ports preserve a `<10s` cutover path to PostgreSQL 17
     via `VACUUM INTO` + streaming import when multi-host HA is required.

6. **Three-tier monotonically tightening safety policy
   (`protocol/factoryv1/types.go`, `plugins/factory/policy/`,
   `plugins/factory/safeoutputs/`)**
   - Settings expose `strict`, `balanced` (default), and `permissive` with
     optional per-factory overrides. Global config, per-factory override, and
     repo `factory.yaml` combine via `TightenSafetyPreset`
     (`strict > balanced > permissive`; unknown values fail closed to `strict`),
     guaranteeing repository configs can never weaken operator guardrails.
   - `strict` runs coding/review stages without remote write credentials,
     exports offline patches (`GIT_ALLOW_PROTOCOL=""`, `GIT_NO_LAZY_FETCH=1`,
     `-c core.hooksPath=/dev/null`, `O_NOFOLLOW`/reparse rejection, 40-char
     SHA + PTI digest), runs threat/secret detection, and publishes via a
     host privileged publisher (`--force-with-lease`).
   - `balanced` permits pushing `factory/*` branches and opening Draft PRs
     while hard-blocking default/protected branch pushes, `--force`, PR
     merges, and edits to protected instruction files (`AGENTS.md`,
     `CLAUDE.md`, `.agents/`). `permissive` trusts agent actions while
     retaining explicit human gates and the L3 human redline.

7. **Three-tier Token+Turn pre-reservation, USD display-only telemetry, and
   Paperclip control invariants (`plugins/factory/control/`)**
   - Budget hard stops enforce `weighted_tokens`
     (`input + output + cached_input/10`) and `turns` across `factory`,
     `project`, and `agent` scopes so subscription CLIs or unpriced models
     cannot bypass limits.
   - Atomic `BEGIN IMMEDIATE` pre-reservations aggregate ledger usage plus
     active holds: `80%` records a deduplicated soft warning; `100%` writes
     the `budget_override_required` approval, incident, and scope `paused`
     state and **commits before returning `409 Conflict`** (Commit-Before-409).
     Human override writes an independent `budget_resume_claims` record
     without mutating `stage_runs.result_jsonb`.
   - USD cost is tracked in fixed-point `int64` micro-cents
     (`UnitsPerUSD = 10_000_000`, `1e-7 USD`, zero `float64`) via an editable
     local pricing table strictly for UI display telemetry; USD thresholds
     never trigger automatic hard stops.
   - The control plane inherits atomic issue `checkout` CAS (stale reclamation
     preserving `pausing`), wakeup coalescing / `deferred_issue_execution`
     FIFO promotion, 4-tier fair dispatch with zero-slot `waiting_human` /
     `waiting_gate`, monotonic boot-epoch leases (startup `INSERT` separated
     from pure-`UPDATE` renewals), fail-closed `proveRunProcessGone`
     (`alive`/`gone`/`unprovable`), 13-dimension `config_fingerprint` session
     freshness, and 5-layer runaway brakes (Unattended Work Limit, Automatic
     Run Brake, Issue Re-Wake Throttle, Silence Watchdog excluding
     `waiting_human`/`waiting_gate`, and Commit-Before-Cleanup Emergency STOP
     `<10ms`).

8. **Complete `open-factory-spec` v0.2.0 + v1.0.0 without macro lowering
   (`plugins/factory/blueprint/`, `plugins/factory/engine/`,
   `plugins/factory/checkpoint/`)**
   - The compiler losslessly loads vanilla `open-factory-spec` v0.2.0 and
     v1.0.0 repos (`factory.yaml`, `stages/*.md`, `workers/`, `skills/`,
     `runners/`, `automations/`, `webhooks/`, `scorers/`, `benchmarks/`),
     rejecting duplicate YAML keys, symlinks, and path escapes, isolating
     `workerDefaults` from `scorerDefaults`, enforcing `model`/`harness`
     mutual exclusion and additive top-level `hooks`, and retaining
     Last-Known-Good configs on hot-reload errors.
   - `retry`, L1 deterministic `checks` (5m timeout, 8 KiB stderr ring
     buffer, self-repair), `parallel`/`forEach` (explicit `workspaceIsolation`,
     `<untrusted-{16 hex}>` fencing, per-branch checkpoints), L2 cross-model
     read-only `review_quorum` (`ReadOnlyEnforcement`), zero-slot `gate`, and
     L3 async `scorers/` remain first-class `stage_runs` primitives
     (`stage_key`, `ordinal`, `visit_num`, `attempt_num`, `branch_index`)
     rather than macro-expanded synthetic nodes. Each run freezes
     `blueprint_snapshot_jsonb` + `blueprint_sha256` at start, commits
     idempotent Git Trailer checkpoints with `effect_ledger` dedup, and
     supports `fork`/`rewind` time travel.
   - `benchmarks/<suite>/suite.yaml` requires exact 40-character hexadecimal
     Git commit SHAs on every `startingRepoRefs` entry for reproducible runs.

9. **`imports/` supply-chain hardening (`plugins/factory/blueprint/imports.go`,
   `plugins/factory/policy/skillscan.go`)**
   - Remote shared components declared in `imports/<alias>.yaml` (`extends`,
     `@<alias>/<name>`, `warp-factory-component-exports.yaml`) use read-only
     Git fetch; unpinned branch/tag refs emit a lint `WARNING` (and fail
     closed with `ERROR` under `strict` / `--strict-imports`).
   - All imported `skills/` pass two-stage fail-closed `skillscan` cached by
     content SHA-256 (blocking `CRITICAL`/`HIGH` findings).
   - Imported shared workers **never** inherit external `hooks` scripts,
     preventing supply-chain command injection via imported blueprints.

10. **Hook gatekeeper reuse and plugin-local pure-Go dependencies
    (`plugins/factory/main.go`, `plugins/factory/go.mod`,
    `plugins/factory/policy/`)**
    - Local and WSL 2 lifecycle hooks invoke `neowarp-plugin-factory hook`
      (reusing the plugin binary with zero extra installer binaries); container
      and remote sandboxes fall back to a per-process 256-bit
      `session_mcp_proxy` (`UnbindTurn` before pool return, `503` while idle).
    - Pure-Go `gopkg.in/yaml.v3` and `mvdan.cc/sh/v3` (Shell AST read-only
      orchestrator guard) live exclusively in `plugins/factory/go.mod` under
      `CGO_ENABLED=0`; cold stage logs compress via stdlib `compress/gzip`.
      Defense-in-depth combines a 5-layer monotonic `ToolInspectionManager`
      (`Security`, `Egress`, `Adversary`, `Permission`, `Repetition`),
      container-outside `0600` Ed25519 `promptsigner`, and `skillscan`.

11. **Opt-in background autonomy and Feishu CardKit 2.0 remote approval
    (`plugins/factory/{triggers,prwatch,handoff,continuity}/`,
    `core/channels/router.go`, `cmd/neowarpd/factory_rpc.go`)**
    - Per-factory `cron_enabled` and `webhook_enabled` default to `false`
      (extending ADR 0007). Enabled triggers enforce SQLite `event_claims` TTL
      deduplication, HMAC signature verification, and `deliveryIdHeader`
      idempotency. Edge-triggered `prwatch.Judge` (`baby_sit` caps, stale
      bot-approval revocation), zero-LLM `handoffnote.Build()` (32K chars /
      96 KiB, `HomeDir` redaction), per-run `history.sqlite` FTS5, and
      tool-receipt `acceptance_checks` sustain unattended runs safely.
    - Pending approvals surface in desktop `desktop/approvals`
      (`SourceFactoryGate`), pinned Right Board cards synced to Feishu
      CardKit 2.0, and interactive Feishu approval cards. Feishu callbacks
      route through `core/channels/router.go` (`channel_event_dedup`, paired
      `AllowedSenders` OpenID allowlist, 2-step `NeedsConfirm` digest check).
    - Remote Feishu L3 approval is disabled by default
      (`allow_feishu_l3_approval = false`, desktop-only L3 default) and must
      be explicitly opted in under Settings.

12. **100% Native MyGo Desktop UI (`desktop/factory/`,
    `desktop/declarative/diagram/`, `desktop/approvals/`,
    `desktop/settings/`, `platform/i18n/domain_factory.go`)**
    - `LeftFactories` appears only when the Factory plugin is enabled, keeping
      disabled installs visually clean.
    - `PaneFactory` projects `blueprint_snapshot_jsonb` + `stage_runs` onto a
      60 FPS native Sugiyama DAG (`desktop/declarative/diagram` with
      `OnSelectNode`, `ReduceMotion`-aware status badges, and active edge
      highlights), linking directly in split panes to live native
      `desktop/chat`, Option-C `desktop/review`, L1 8 KiB stderr, L2 quorum
      findings, `Fork & Rewind`, quota/brake charts (`desktop/declarative/chart`),
      Emergency STOP confirmation, and Right Board pinning (`desktop/boards`).
    - All Factory UI surfaces preserve zero WebView2/WebKit, zero GUI SQLite,
      100% `platform/i18n` EN/ZH keys, `theme.DerivedPalette` tokens (zero
      hardcoded RGB/Hex), and bounded `uiCtx.Post` signal marshaling
      (extending ADR 0005 and ADR 0006).

## Consequences

- Core NeoWarp binaries and base terminal startup incur zero dependency,
  memory, or process overhead when the Factory plugin is absent or disabled.
- Control-plane durability, monotonic safety presets, Token+Turn pre-reserved
  budgets, supply-chain hardening, and dual-enforced L3 human redlines fail
  closed across desktop, Bot, Feishu, and external sandbox boundaries.
- See [docs/factory.md](../factory.md) for installation, blueprint authoring,
  Feishu setup, backup/PostgreSQL migration, and operator troubleshooting.

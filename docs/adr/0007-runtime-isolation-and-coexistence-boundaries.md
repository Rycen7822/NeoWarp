# ADR 0007: Runtime Isolation, Coexistence, and Storage Boundaries

## Context

NeoWarp ADE runs side-by-side with legacy Rust NeoWarp v0.2.x on Windows,
manages versioned payloads through a lightweight shim, coordinates shared
Windows/WSL2 GPUs and in-distro runners, hosts TypeScript extensions, tracks
external research datasets, and schedules opt-in triggers. Non-obvious
boundaries protect legacy installs, live upgrades, host domains, and cold-
start overhead.

## Decisions

1. **Windows coexistence installer, `--drain-handoff`/`UpgradeDrain`, and
   stdlib-only shim (`packaging/windows/neowarp-ade.iss`,
   `cmd/neowarp-shim/main.go`, `handoff.go`, `internal/scheduler/engine.go`,
   `sqlite_store.go`)**
   - The Windows installer isolates `AppId=neowarp-ade-{#ReleaseChannel}`,
     `DefaultDirName`, `AppMutex`, `AppUserModelID`, `SOFTWARE\NeoWarpADE\*`,
     `App Paths\neowarp-ade.exe`, Explorer `NeoWarpADE*` verbs, and
     `%APPDATA%`/`%LOCALAPPDATA%\neowarp-ade` so install, upgrade, and
     uninstall never mutate legacy Rust NeoWarp v0.2.x.
   - `CloseApplications=no` stages payloads under `{app}\versions\<ver>\`
     beside running older binaries. Before `--shim-switch-version` swaps
     `current.json`, the installer runs `--drain-handoff`, signaling
     `neowarpd` (`UpgradeDrain`) to stop claiming new tasks, wait boundedly
     for in-flight work, checkpoint/truncate WAL, and call
     `ReleaseWriterLock` for zero-leak daemon replacement.
   - `cmd/neowarp-shim` stays stdlib-only (enforced by
     `TestShimImportsStdlibOnly`), injects verified version-confined
     `MYGO_GHOSTTY_VT` and `NEOWARP_CONPTY_DLL` paths in `BuildChildEnv`,
     and enables portable mode automatically when a sibling non-symlink
     `data/` directory exists and `NEOWARP_ADE_DATA_DIR` is unset.

2. **Base terminal JSON-only config isolation and read-only 0.2.0 import
   (`internal/config/schema.go`, `store.go`,
   `internal/workspace/sessions/importer.go`)**
   - Base terminal mode persists `settings.json` and `layout.json` solely
     via local atomic JSON files under `neowarp-ade` (`DefaultDataDirName`),
     with zero SQLite or daemon coupling and `.corrupt.<ts>` backup
     preservation on malformed files (extending ADR 0001).
   - `Import020` performs a read-only, idempotent one-way import of legacy
     NeoWarp 0.2.0 `project_sessions.json` into ADE's isolated data
     directory and never modifies the 0.2.0 source directory or third-party
     CLI stores.

3. **Whole-host single-slot degraded GPU fallback
   (`internal/scheduler/gpu/discovery.go`,
   `internal/scheduler/broker/contract.go`)**
   - Cross-host GPU discovery unifies Windows and WSL2 NVIDIA GPUs by
     canonical NVML UUID. If NVML UUID probing fails, is empty, or is
     unparseable on any probed host, `Discover` degrades the entire physical
     machine to one shared slot (`gpu:host:<id>:shared-slot-0`) with
     `DegradedMode=true` and `UIWarningFlag=true` so Windows and WSL2 jobs
     cannot collide on VRAM.

4. **WSL ext4 staging, host-domain isolation, `\\wsl$` ban, and
   non-destructive lifecycle (`internal/runner/wsl/deploy.go`, `probe.go`,
   `supervisor.go`, `internal/workspace/contract.go`,
   `internal/desktop/files/model.go`)**
   - Static Linux `neowarp-runner` binaries stage atomically into ext4
     (`~/.cache/neowarp/bin/<ver>-<sha256[:12]>/neowarp-runner`) and refuse
     `/mnt/` DrvFs execution.
   - Probing never starts stopped WSL distros, lifecycle control never runs
     `wsl --shutdown` or `wsl --terminate` (closing stdin requests a clean
     exit), and `Supervisor` halts reconnect retries on `LossVMStopped`.
   - Extending ADR 0001, `PathMapper`, `FileWatcher`, `GitService`, and
     `files.OSDirReader` enforce host-domain path isolation and reject
     Windows `\\wsl$` / `\\wsl.localhost` recursive scans in favor of
     in-distro execution.

5. **Extension host data-only discovery, env scrubbing, and
   `VersionRef`/`RuntimeRef` separation (`internal/extensions/doc.go`,
   `manifest.go`, `runtime.go`, `lifecycle.go`)**
   - Manifest discovery and registration are strictly data-only (zero
     startup Node.js spawns), activation never downloads Node.js from the
     network (failing fast with `ErrRuntimeNotInstalled`), and child
     environments scrub `NODE_OPTIONS`, `NODE_PATH`, `NODE_EXTRA_CA_CERTS`,
     `TS_NODE_OPTIONS`, preload, and untrusted proxy variables.
   - `VersionRef` (pinning installed version files on disk) and `RuntimeRef`
     (keeping live Node.js host processes alive) are strictly separated.
   - Extending ADR 0001, shared Node host groups are allowed only for
     trusted built-in stateless plugins (`isolation="shared"`,
     `long_lived_connections=false`, `spawns_subprocesses=false`, no `sse`
     or `mcp`); all other plugins run in isolated processes reaped when
     `RuntimeRef` drops to zero.

6. **Zero-copy read-only external dataset registry
   (`internal/store/datasets/doc.go`, `registry.go`)**
   - External datasets register strictly zero-copy and read-only without
     copying dataset bytes into ADE storage. Escaping symlinks and traversal
     segments are rejected, streaming SHA-256 verification reuses one
     fixed-size buffer, and manifest index writes use checksummed temp-file
     + fsync + atomic rename persistence.

7. **Opt-in zero-daemon triggers and deterministic schedule stagger
   (`internal/scheduler/triggers/doc.go`, `dispatcher.go`, `schedule.go`,
   `protocol/integrationsv1/trigger.go`)**
   - Trigger managers keep `DaemonCount() == 0` and launch zero background
     workers or OS daemons until the user opts in and starts them.
   - Recurring schedules with interval `>= MinSpreadGap` (15m) apply a
     deterministic FNV-1a + Murmur3 stagger in `[0, MaxScheduleSpread)`
     (3m) via `ScheduleSpread`; one-shot `--once` triggers (`OnceSpec`) are
     never staggered (`Spread() == 0`).

8. **Exact session identity and `FileDiff`/`ToolChange` separation
   (`internal/domain/session.go`, `internal/workspace/sessions/command.go`,
   `discovery.go`, `tool_changes.go`, `internal/workspace/contract.go`)**
   - `ResolveIdentity` and `BuildResumeCommand` require an explicit resume
     command or exact confirmed provider session ID (`ErrUnconfirmedIdentity`
     otherwise), never falling back to `--continue`/`--last`/latest and
     never replaying the initial positional prompt on resume.
   - Git working-tree truth (`workspace.FileDiff`) and agent tool-claimed
     edits (`domain.ToolChange`) stay separate domain models and are never
     merged.

9. **Split orientation axis semantics
   (`internal/terminal/session/split_tree.go`)**
   - `SplitHorizontal` places `First` on the left and `Second` on the right;
     `SplitVertical` places `First` on top and `Second` on the bottom. This
     axis contract is frozen across `SplitTree`, layout geometry, and
     persisted snapshots.

## Consequences

- Side-by-side coexistence, live upgrades, and cross-host WSL/GPU workloads
  fail closed without mutating legacy installations or colliding on locks
  and VRAM.
- Cold startup avoids SQLite, Node.js, WSL, and trigger-daemon overhead
  until features are explicitly activated.

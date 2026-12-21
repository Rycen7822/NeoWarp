# ADR 0007: Runtime Isolation, Coexistence, and Storage Boundaries

## Context

NeoWarp ADE runs side-by-side with legacy Rust NeoWarp v0.2.x on Windows,
manages versioned payloads through a lightweight shim, bridges Windows/WSL2
domains, and schedules opt-in triggers. Non-obvious boundaries protect legacy
installs, live upgrades, host domains, and cold-start overhead.

## Decisions

1. **Windows coexistence installer, `--drain-handoff`/`daemon.drain`, and
   stdlib-only shim (`packaging/windows/neowarp-ade.iss`,
   `cmd/neowarp-shim/main.go`, `handoff.go`, `cmd/neowarpd/daemon.go`,
   `internal/store/db.go`)**
   - The Windows installer isolates `AppId=neowarp-ade-{#ReleaseChannel}`,
     `DefaultDirName`, `AppMutex`, `AppUserModelID`, `SOFTWARE\NeoWarpADE\*`,
     `App Paths\neowarp-ade.exe`, Explorer `NeoWarpADE*` verbs, and
     `%APPDATA%`/`%LOCALAPPDATA%\neowarp-ade` so install, upgrade, and
     uninstall never mutate legacy Rust NeoWarp v0.2.x.
   - `CloseApplications=no` stages payloads under `{app}\versions\<ver>\`
     beside running older binaries. Before `--shim-switch-version` swaps
     `current.json`, the installer runs `--drain-handoff`, signaling
     `neowarpd` (`daemon.drain`) to flush lazy services, checkpoint/truncate
     WAL, and call `ReleaseWriterLock` for zero-leak daemon replacement.
   - `cmd/neowarp-shim` stays stdlib-only (enforced by
     `TestShimImportsStdlibOnly`), injects verified version-confined
     `MYGO_GHOSTTY_VT` and `NEOWARP_CONPTY_DLL` paths in `BuildChildEnv`,
     and enables portable mode automatically when a sibling non-symlink
     `data/` directory exists and `NEOWARP_ADE_DATA_DIR` is unset.

2. **Base terminal JSON-only config isolation
   (`internal/config/schema.go`, `store.go`)**
   - Base terminal mode persists `settings.json` and `layout.json` solely
     via local atomic JSON files under `neowarp-ade` (`DefaultDataDirName`),
     with zero SQLite or daemon coupling and `.corrupt.<ts>` backup
     preservation on malformed files (extending ADR 0001).

3. **WSL non-destructive probing and host-domain `\\wsl$` ban
   (`internal/projects/wsl_probe.go`, `internal/workspace/contract.go`,
   `internal/desktop/files/model.go`)**
   - Probing (`wsl -l -v`) never starts stopped WSL distros, and lifecycle
     operations never run `wsl --shutdown` or `wsl --terminate`.
   - Extending ADR 0001, `PathMapper`, `FileWatcher`, `GitService`, and
     `files.OSDirReader` enforce host-domain path isolation and reject
     Windows `\\wsl$` / `\\wsl.localhost` recursive scans in favor of
     in-distro execution.

4. **Opt-in zero-daemon triggers and deterministic schedule stagger
   (`internal/scheduler/triggers/doc.go`, `dispatcher.go`, `schedule.go`,
   `protocol/integrationsv1/trigger.go`)**
   - Trigger managers keep `DaemonCount() == 0` and launch zero background
     workers or OS daemons until the user opts in and starts them.
   - Recurring schedules with interval `>= MinSpreadGap` (15m) apply a
     deterministic FNV-1a + Murmur3 stagger in `[0, MaxScheduleSpread)`
     (3m) via `ScheduleSpread`; one-shot `--once` triggers (`OnceSpec`) are
     never staggered (`Spread() == 0`).

5. **Exact session identity and `FileDiff`/`ToolChange` separation
   (`internal/domain/session.go`, `internal/workspace/sessions/command.go`,
   `discovery.go`, `tool_changes.go`, `internal/workspace/contract.go`)**
   - `ResolveIdentity` and `BuildResumeCommand` require an explicit resume
     command or exact confirmed provider session ID (`ErrUnconfirmedIdentity`
     otherwise), never falling back to `--continue`/`--last`/latest and
     never replaying the initial positional prompt on resume.
   - Git working-tree truth (`workspace.FileDiff`) and agent tool-claimed
     edits (`domain.ToolChange`) stay separate domain models and are never
     merged.

6. **Split orientation axis semantics
   (`internal/terminal/session/split_tree.go`)**
   - `SplitHorizontal` places `First` on the left and `Second` on the right;
     `SplitVertical` places `First` on top and `Second` on the bottom. This
     axis contract is frozen across `SplitTree`, layout geometry, and
     persisted snapshots.

## Consequences

- Side-by-side coexistence, live upgrades, and cross-host WSL workloads fail
  closed without mutating legacy installations or colliding on locks.
- Cold startup avoids SQLite, daemon, WSL, and trigger-daemon overhead until
  features are explicitly activated.

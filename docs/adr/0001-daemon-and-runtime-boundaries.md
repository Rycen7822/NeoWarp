# ADR 0001: Daemon, Extension Host, Workspace, and LSP Runtime Boundaries

## Context

NeoWarp runs a native desktop shell (`cmd/neowarp`), a background daemon (`cmd/neowarpd`), headless runners (`cmd/neowarp-runner`, `cmd/neowarp-pty-runner`), and Node.js extension hosts across local Windows/macOS/Linux, WSL2, and remote SSH domains. Several non-obvious invariants govern startup overhead, secret safety, capability isolation, and cross-domain I/O.

## Decisions

1. **Lazy background supervisors in base terminal mode (`internal/desktop/workbench.go`)**
   - Base terminal mode initializes zero heavy background supervisors (LSP, WSL runner, persistent PTY runner) at startup. Each supervisor spawns strictly on demand when its feature is activated.
2. **Daemon stdout reserved for protocol; redacted stderr logging (`cmd/neowarpd/main.go`)**
   - `neowarpd` reserves `stdout` strictly for framing/protocol messages and routes all operational logs to `stderr` exclusively through `redact.Pipeline` so plaintext secrets cannot enter daemon logs.
3. **Host-pinned extension identity and embedded shared runner (`internal/extensions/host.go`, `internal/extensions/shared_runner.go`)**
   - Dedicated Node.js plugin processes are bound to their host-assigned `pluginID` at the RPC boundary rather than trusting self-reported plugin IDs, preventing capability spoofing.
   - Lightweight trusted built-in plugins marked `"isolation": "shared"` share one embedded ESM multiplexer (`sharedHostRunnerJS`) that dynamically imports each module and dispatches JSON-RPC lifecycle/command calls by `plugin_id`.
4. **Workspace host-domain isolation and per-file diff budget (`internal/workspace/git/service.go`)**
   - Non-local hosts (WSL/remote) preview untracked files strictly inside the target execution domain via `RunnerExecutor` (`git diff --no-index`), never via local OS filesystem I/O.
   - When a combined `git diff` exceeds `MaxDiffBytes`, the service falls back to bounded per-file diffs so a single oversized file cannot starve normal files.
5. **LSP singleflight waiter refcount reservation (`internal/workspace/lsp/manager.go`)**
   - Joining `Acquire` callers increment `entry.refs` before unlocking and waiting on `entry.ready` so a concurrent release cannot tear down a freshly started server before the waiter inspects it.

## Consequences

- Base terminal cold-start remains free of daemon/plugin/LSP process overhead.
- Security and isolation invariants are centralized in architectural boundaries and enforced by `internal/archtest` and package tests.

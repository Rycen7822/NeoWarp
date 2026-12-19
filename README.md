# NeoWarp ADE

NeoWarp ADE is a native desktop terminal, development workbench, and reproducible
research environment built with **Go**, **MyGo Native UI** (zero WebView), and
on-demand **TypeScript** plugins.

## Architecture Highlights

- **Zero WebView**: All windows, sidebars, settings, diff views, and extension
  panels render through MyGo Native controls (`-tags mygo_nowebview`).
- **On-Demand Activation**: Basic terminal mode starts only the native GUI and
  user shells/ConPTY — zero Node.js, Python, LSP, daemon, or browser processes.
- **Process Isolation**:
  - `cmd/neowarp`: Interactive native desktop host.
  - `cmd/neowarpd`: Single-writer persistent daemon (`SQLite WAL` schema `v6`, scheduler, projects, chat & bots RPC).
  - `cmd/neowarp-runner`: VT-free execution runner (local & static Linux WSL).
  - `cmd/neowarp-pty-runner`: On-demand isolated interactive PTY + Mirror runner.
  - `cmd/neowarp-shim`: Stdlib-only Windows launcher and smooth-upgrade handoff shim.
- **Projects & Multi-Environment Workbench**: Unified `Bots + Projects` left
  sidebar (`Workspace` / `Files`), Local, WSL 2 (including Native Chat & model
  probing), and SSH environments, Git worktrees and plain folder projects, plus
  a project-color-grouped top tab bar.
- **Visual Baseline**: Preserved Rust `v0.2.0` design tokens and 5-scene 150% DPI
  reference screenshots live in `fixtures/ui-reference/`.

## Repository Layout

```text
cmd/
  neowarp/               Native desktop entrypoint
  neowarpd/              Persistent daemon RPC/CLI entrypoint
  neowarp-runner/        VT-free runner entrypoint (delegates to internal/runner/novt)
  neowarp-pty-runner/    Isolated persistent PTY + Mirror entrypoint
  neowarp-shim/          Stdlib-only Windows launcher and upgrade handoff shim
internal/
  bots/                  Bot runtime, home/memory, items, groups, relay, maintenance, service
  buildinfo/             Release version injection leaf
  chat/                  Headless chat engine, Local & WSL 2 CLI adapters, journal, handoff, termback
  config/                Local JSON settings schema and persistence
  desktop/               MyGo Native shell, unified Bots+Projects sidebar, tab groups, settings, kit
  diag/                  Crash diagnostics and minidump scrubbing
  domain/                Core goal, task, session, and research models
  extensions/            On-demand TS plugin host, lifecycle, and JSON-RPC proxy
  i18n/                  Localization catalogs
  ipc/                   Local Named Pipe / Unix domain socket NDJSON JSON-RPC transport
  pathguard/             OS path containment, symlink, and atomic rename safety
  procutil/              Cross-platform process-tree job reaping and safe external open
  projects/              Headless multi-env projects, Git worktrees, plain folders, WSL/SSH ops
  redact/                Cross-cutting secret redaction pipeline
  runner/                VT-free runner server (novt), PTY mirror, WSL launcher, journals
  scheduler/             Task DAG, leases, broker/GPU discovery, policy, triggers, worktrees
  store/                 SQLite WAL persistence, frozen migrations (v6: 0006_projects_workspaces)
  terminal/              Shell integration, OSC parsing, session budget, SSH commands
  workspace/             Host-scoped paths, Git diff/status/worktrees, LSP, legacy session import
protocol/                Versioned RPC, runner, view, trigger, and research schemas
packages/plugin-sdk/     TypeScript plugin SDK and manifest contracts
tests/
  arch/                  Automated Go import-graph and AST boundary enforcement
  chaos/                 Multi-subsystem resilience and security integration tests
  tear/                  Model-based testing harness (gohost + specs/{bots,chat,desktop,runtime})
packaging/windows/       Windows Inno Setup installer, portable builder, and contract tests
scripts/ci/              Line-length, comment-ratchet, Ghostty manifest, and WebView gates
docs/adr/                Architecture Decision Records (0001–0007)
assets/                  Embedded shell bootstrap scripts, fonts, icons, and ConPTY binaries
fixtures/                UI visual baseline tokens/screenshots and VT byte-stream fixtures
third_party/mygo/        Pinned upstream MyGo baseline and manifest
```

## Development and Verification

Prerequisites: Go `1.27.5+`, Node.js `26.15.0+`, pnpm `10.33.0+`.

```powershell
# Go tests (unit, architecture boundaries, packaging, and chaos suites)
go test -tags mygo_nowebview -p 2 -parallel 2 ./...

# CI static gates
go run ./scripts/ci/check_line_length.go
go run ./scripts/ci/check_comments.go
go run ./scripts/ci/check_ghostty_manifest.go

# TypeScript SDK and Tear model-based tests
pnpm run typecheck
pnpm run build
pnpm run test
pnpm run test:tear
```

## Licensing and Plugin Boundary

NeoWarp ADE is licensed under the [GNU AGPL v3](LICENSE-AGPL), retaining
[LICENSE-MIT](LICENSE-MIT) where applicable. Optional TypeScript plugins and
external tools communicate with NeoWarp across an independent-process JSON-RPC
IPC boundary. See [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) for full
component attributions and notices.

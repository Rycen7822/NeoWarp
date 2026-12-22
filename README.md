# NeoWarp ADE

NeoWarp ADE is a native desktop terminal and agentic development workbench built
with **Go** and **MyGo Native UI** (zero WebView).

## Architecture Highlights

- **Zero WebView**: All windows, sidebars, settings, diff views, chat, bots, and
  declarative panels render through MyGo Native controls (`-tags mygo_nowebview`).
- **On-Demand Activation**: Basic terminal mode starts only the native GUI and
  user shells/ConPTY — zero daemon, SQLite, LSP, Python, or browser processes.
- **Process Isolation**:
  - `cmd/neowarp`: Interactive native desktop host.
  - `cmd/neowarpd`: Single-writer persistent daemon (`SQLite WAL` unified
    `schema.sql`, approval policy, projects, chat & bots RPC).
  - `cmd/neowarp-wsl-bridge`: Static Linux WSL 2 bridge binary for native WSL
    chat and workspace operations.
  - `cmd/neowarp-shim`: Stdlib-only Windows launcher and smooth-upgrade handoff
    shim.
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
  neowarp-wsl-bridge/    Static Linux WSL 2 bridge entrypoint
  neowarp-shim/          Stdlib-only Windows launcher and upgrade handoff shim
desktop/                 MyGo Native shell, Bots+Projects sidebar, Chat/OpenUI, charts, LaTeX, SVG, Diagram, kit
core/
  bots/                  Bot runtime, home/memory, items, groups, relay, maintenance, service
  chat/                  Headless chat engine, Local & WSL 2 CLI adapters, journal, handoff, termback
  controlspec/           Agent self-control action contracts and validation
  domain/                Core session and tool-change models
  mcpserver/             Local MCP server for Agent Self-Control
  projects/              Headless multi-env projects, Git worktrees, plain folders, WSL/SSH ops
  scheduler/             L0-L3 approval policy engine and opt-in schedule triggers (policy/, triggers/)
  workspace/             Host-scoped paths, Git diff/status/worktrees, LSP, transcript/session decoders
runtime/
  terminal/              Shell integration, OSC parsing, session budget, SSH commands
  wslbridge/             Host-side WSL 2 bridge transport and protocol client
platform/
  buildinfo/             Release version injection leaf
  config/                Local JSON settings schema and persistence
  diag/                  Crash diagnostics and minidump scrubbing
  i18n/                  Localization catalogs (EN/ZH)
  ipc/                   Local Named Pipe / Unix domain socket NDJSON JSON-RPC transport
  pathguard/             OS path containment, symlink, and atomic rename safety
  procutil/              Cross-platform process-tree job reaping and safe external open
  redact/                Cross-cutting secret redaction pipeline
  store/                 SQLite WAL persistence and unified idempotent schema (migrations/schema.sql)
protocol/                Versioned JSON-RPC, declarative view, and opt-in trigger schemas
tests/
  arch/                  Automated Go import-graph and AST boundary enforcement
  integration/           Black-box contract & integration tests (protocol, projects, migrations, ci, packaging)
  tear/                  Model-based testing harness (gohost + specs/{bots,chat,desktop,runtime})
packaging/windows/       Windows Inno Setup installer and portable builder scripts
scripts/ci/              Line-length, comment-ratchet, Ghostty manifest, and WebView gates
docs/                    Architecture, protocols, invariants, and ADRs (docs/adr/)
assets/                  Embedded shell bootstrap scripts, fonts, icons, and ConPTY binaries
fixtures/                UI visual baseline tokens/screenshots and VT byte-stream fixtures
third_party/mygo/        Pinned upstream MyGo baseline and manifest
```

## Development and Verification

Prerequisites: Go `1.27.5+`, Node.js `26.15.0+`, pnpm `10.33.0+`.

```powershell
# Go tests (unit, architecture boundaries, and packaging suites)
go test -tags mygo_nowebview -p 2 -parallel 2 ./...

# CI static gates
go run ./scripts/ci/check_line_length.go
go run ./scripts/ci/check_comments.go
go run ./scripts/ci/check_ghostty_manifest.go

# Tear model-based tests
pnpm run test:tear
```

## Licensing and IPC Boundary

NeoWarp ADE is licensed under the [GNU AGPL v3](LICENSE-AGPL), retaining
[LICENSE-MIT](LICENSE-MIT) where applicable. External agent CLIs and MCP tools
communicate with NeoWarp across an independent-process JSON-RPC IPC boundary.
See [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) for full component
attributions and notices.

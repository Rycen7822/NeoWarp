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
  - `cmd/neowarpd`: Single-writer persistent task scheduler (`SQLite WAL`).
  - `cmd/neowarp-runner`: VT-free execution runner (local, static Linux WSL, remote).
  - `cmd/neowarp-pty-runner`: On-demand isolated interactive PTY + Mirror runner.
- **Visual Baseline**: Preserved Rust `v0.2.0` design tokens and 5-scene 150% DPI
  reference screenshots live in `fixtures/ui-reference/`.

## Repository Layout

```text
cmd/
  neowarp/               Native desktop entrypoint
  neowarpd/              Persistent scheduler entrypoint
  neowarp-runner/        VT-free runner (local / static Linux WSL / remote)
  neowarp-pty-runner/    Isolated persistent PTY + Mirror runner
internal/
  domain/                Core goal, task, session, and research models
  desktop/               MyGo Native views, adapters, and design system
  terminal/              Terminal adapters, Shell Integration, ConPTY policy
  workspace/             Host-scoped workspaces, paths, Git, files, env
  scheduler/             Task state machines, DAG, leases, recovery, policy
  store/                 SQLite WAL persistence, migrations, outbox, redaction
  extensions/            On-demand TS plugin host, lifecycle, and JSON-RPC
  runner/                Process trees, job journals, and multiplexed framing
protocol/                Versioned RPC, runner, and declarative view schemas
tests/                   Architecture boundary tests and Tear model suites
packages/plugin-sdk/     TypeScript plugin SDK and manifest contracts
plugins/                 Optional on-demand TypeScript plugins
third_party/mygo/        Pinned upstream MyGo baseline and manifest
assets/                  Windows ConPTY redistributables and app icons
fixtures/                UI visual baseline and pure byte-stream VT fixtures
benchmarks/              Performance and resource regression benchmarks
```

## Development and Verification

Prerequisites: Go `1.27.4+`, Node.js `26.13.0+`, pnpm `10.33.0+`.

```powershell
# Go tests (import-graph boundaries + SQLite WAL/FK smoke test)
go test -tags mygo_nowebview -p 2 -parallel 2 ./...

# TypeScript workspace checks
pnpm run typecheck
pnpm run build
pnpm run test
```

## Licensing and Plugin Boundary

NeoWarp ADE is licensed under the [GNU AGPL v3](LICENSE-AGPL), retaining
[LICENSE-MIT](LICENSE-MIT) where applicable. Optional TypeScript plugins and
external tools communicate with NeoWarp across an independent-process JSON-RPC
IPC boundary. See [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) for full
component attributions and notices.

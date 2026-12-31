# NeoWarp ADE Architecture

NeoWarp ADE is a native desktop terminal and agentic development workbench built with **Go** and **MyGo Native UI** (`-tags mygo_nowebview`, zero WebView2/WebKit/Chromium).

## Top-Level Layering

The repository is organized into four strict code layers plus entrypoints, wire contracts, and verification suites. Import boundaries are enforced automatically by `tests/arch/arch_test.go`.

```text
cmd/        Binary entrypoints (neowarp, neowarpd, neowarp-shim, neowarp-wsl-bridge)
desktop/    Native MyGo GUI shell, surfaces, design system, and declarative renderers
core/       Headless domain logic and agent services (zero UI, zero terminal VT)
runtime/    Foreground/headless PTY, shell integration, OpenSSH, and WSL 2 bridge
platform/   Cross-cutting OS, storage, IPC, config, i18n, safety, and diagnostics
protocol/   Frozen versioned wire and view schemas (rpcv1, viewsv1, integrationsv1, channelv1, botpluginv1, factoryv1, factoryrunnerv1)
plugins/    Independent out-of-process plugin Go sub-modules (channels/*, bots/*, factory/, runners/*)
tests/      Architecture guards (arch/), black-box integration suites (integration/), and Tear models (tear/)
```

### Dependency Direction Rules (`tests/arch`)

| Layer / Target | Forbidden Dependencies |
| :--- | :--- |
| `core/*` (`bots`, `chat`, `controlspec`, `domain`, `factoryhost`, `mcpserver`, `projects`, `scheduler`, `workspace`) | `mygo`, `desktop/*`, `runtime/terminal/*`, `plugins/*`, WebView/WebKit/Ghostty/GPU toolkits |
| `protocol/factoryv1`, `protocol/factoryrunnerv1` | `mygo`, `desktop/*`, `runtime/terminal/*`, `plugins/*`, WebView/WebKit/Ghostty |
| `cmd/neowarpd` | `mygo`, `desktop/*`, `runtime/terminal/*`, `plugins/*`, WebView/WebKit/Ghostty |
| `cmd/neowarp`, `desktop/*`, `runtime/terminal/*` | `mygo/internal/webview2`, `mygo/internal/web`, `mygo/plugins/automation`, WebView2/WebKit |
| `runtime/terminal/session` | `mygo`, `desktop/*` |
| `platform/config`, `platform/i18n` | `database/sql`, `modernc.org/sqlite`, `platform/store`, `cmd/neowarpd`, `platform/ipc`, `desktop/*`, `mygo` |
| `platform/ipc` | `core/domain` |

## Process Isolation & Entrypoints

- **`cmd/neowarp`**: Interactive native desktop GUI host (DX11 on Windows, Metal on macOS, Vulkan/GTK4 on Linux). Basic terminal mode launches only the GUI and user shells—zero daemon, SQLite, LSP, Python, or browser processes.
- **`cmd/neowarpd`**: Single-writer persistent daemon hosting `SQLite WAL` (`platform/store/migrations/schema.sql`), approval policy engine, projects, chat, and bots JSON-RPC over local IPC (never HTTP).
- **`cmd/neowarp-wsl-bridge`**: Static `CGO_ENABLED=0` Linux binary running inside WSL 2 for native WSL chat adapters and workspace Git/file operations without crossing the Windows UNC bridge.
- **`cmd/neowarp-shim`**: Stdlib-only Windows launcher performing SHA-256 verified payload launch, version handoff, and atomic GC of superseded version directories.

## Package Responsibilities

### `desktop/` — Native MyGo GUI
- **`desktop/`**: Root application shell (`shell.go`, `shell_view.go`), daemon lifecycle & chat wire mapping (`ade_daemon.go`, `chat_wire.go`, `bots_daemon.go`, `bots_ui_daemon.go`), and host controllers (`chat_host.go`, `bots_host.go`, `projects_host.go`, `desktop_bridge_exec.go`).
- **`desktop/theme` & `desktop/kit` & `desktop/icons`**: Unified design system aligned with `fixtures/ui-reference/ui-tokens.json`. Every surface derives colors exclusively from `theme.DerivedPalette` and geometry from `theme.LayoutRuler` / `config.FontSpec` (zero hardcoded RGB/hex literals in production UI packages).
- **`desktop/workspace`**: Active tab binary `SplitTree`, PTY/shell OSC event bridge, Warp-style prompt input, syntax highlighting, and shell-first command completion.
- **`desktop/chat` & `desktop/chat/openui`**: Virtualized O(1) transcript, three-layer work-run folding, 6-level composer dock, inline/block LaTeX math, SVG/carousel/alert Markdown fences, right-side Canvas, masked `SecretRequestCard`, and pure-Go OpenUI Lang 1.0 parser/evaluator/native renderer (Bot sessions only).
- **`desktop/declarative/{chart,mathview,svgview,diagram,dataview,previewcapture}`**: Zero-WebView native visual engines—vector charts (19 kinds + hover/legend toggle), pure-Go TeX Box-and-Glue math typesetter, XML-sanitized SVG viewer, interactive Sugiyama architecture diagrams, read-only `.ipynb`/CSV/SQLite viewers, and offscreen PNG visual self-QA capture.
- **`desktop/bots`, `desktop/factory`, `desktop/projects`, `desktop/files`, `desktop/review`, `desktop/preview`, `desktop/approvals`, `desktop/settings`, `desktop/toolbelt`**: Modular feature panels sharing `kit` and `theme`, with all UI strings localized through `platform/i18n` (AST-verified zero inline bilingual switches). `desktop/factory` mounts `LeftFactories` and `PaneFactory` only when the out-of-process Factory plugin is enabled.

### `core/` — Headless Domain & Agent Services
- **`core/chat`**: Headless session orchestration, CLI & HTTP/SSE adapters (`acp`, `agui`, `claude`, `codex`, `pi`; see [AG-UI integration guide](agui-integration.md)), append-only journal, queued steering/delivery, checkpoints, harness handoff context packs, and termback session resolution.
- **`core/bots`**: Optional local Bot runtime (`home`, `items`, `groups`, `control`, `relay`, `maintenance`, `importexport`, `service`), OS-sealed per-bot credentials (`relay.CredentialStore` for MCP tools & AG-UI endpoints), atomic JSON `HomeWidget`/`SavedTemplate` persistence, blocking/deferred `UIPromptBroker`, and zero-wiped in-memory `SecretVault`.
- **`core/workspace`**: Host-scoped path mapping (`path`), argv-only Git service (`git`), lazy refcounted LSP supervisor (`lsp`), and bounded transcript/session discovery and JSONL decoders (`sessions`).
- **`core/projects`**: Multi-environment project registry (Local, WSL 2, SSH), Git worktrees, and plain folders.
- **`core/scheduler`**: L0–L3 approval policy engine (`policy`) and opt-in schedule/webhook triggers (`triggers`).
- **`core/factoryhost`**: Thin out-of-process host for the Software Factory plugin (`plugins/factory/`), handling safe `factory.d/*.json` manifest discovery, `protocol/factoryv1` process supervision and SxS drain, reverse-RPC capability bridging (`agenthost`, `projects`/`git`, sealed secrets, channels, boards), and host-side L3 human-redline enforcement (zero SQLite, zero YAML, zero business engine).
- **`core/controlspec` & `core/mcpserver` & `core/domain`**: Agent self-control action contracts, local MCP stdio server, and canonical domain entities.

### `plugins/` — Independent Out-of-Process Plugin Modules
- **`plugins/factory/` & `plugins/runners/{docker,openhands}/`**: Standalone Go sub-modules (zero root `go.mod` dependencies) compiled via `scripts/ci/build_plugin_factory.ps1` and optional `build_runner_{docker,openhands}.ps1`, communicating over frozen `protocol/factoryv1` and `protocol/factoryrunnerv1` stdio JSONL JSON-RPC 2.0 while isolating Factory's three-tier SQLite WAL store under `<dataDir>/factory/`. See [docs/factory.md](factory.md) and [ADR 0008](adr/0008-factory-plugin-architecture.md).

### `runtime/` & `platform/`
- **`runtime/terminal`**: Shell integration scripts (`shell`, OSC 7/133), OpenSSH argv builder (`ssh`), and headless session manager/memory budgets/split tree (`session`).
- **`runtime/wslbridge`**: Host/guest framed binary transport for WSL 2 operations.
- **`platform/`**: `store` (SQLite WAL single-writer + read pool), `ipc` (Named Pipe / Unix socket / stdio NDJSON JSON-RPC), `config` (JSON settings/layout), `i18n` (EN/ZH catalogs), `pathguard` (containment/symlink/atomic write), `procutil` (OS job-object process-tree reaping & safe external open), `redact` (secret scrubbing), `diag` (crash minidump scrubbing), and `buildinfo` (release version ldflags leaf).

## Engineering Invariants & ADRs

Runtime, UI, session lifecycle, sidebar synchronization, env-scoped model catalog, and Software Factory plugin invariants are documented in [docs/invariants.md](invariants.md), [docs/factory.md](factory.md), and [docs/adr/README.md](adr/README.md) (see [ADR 0006](adr/0006-native-chat-engine-invariants.md) for native chat engine and desktop UI invariants and [ADR 0008](adr/0008-factory-plugin-architecture.md) for the out-of-process Software Factory plugin architecture).

# NeoWarp ADE Protocols & Service Contracts

This document consolidates the frozen v1 wire protocols and core service contracts across `protocol/`, `core/`, and `runtime/`.

## 1. Control-Plane RPC (`protocol/rpcv1`)

- **Transport**: Newline-delimited JSON-RPC 2.0 objects over local-only Windows Named Pipes (SDDL restricted to current user SID and `SYSTEM`) or Unix domain sockets (inside `0700` directory), plus stdio for CLI/MCP bridges. NeoWarp v1 never exposes an HTTP control-plane server.
- **Framing & Backpressure**: Every inbound frame is strictly bounded by `MaxControlMessageBytes` before JSON decoding. Overflowing a subscriber's bounded notification queue closes that slow subscriber fail-fast without dropping mid-stream sequenced events.
- **Versioning**: Frozen `rpc.v1` contract; decoders tolerate additive unknown fields for forward compatibility.

## 2. Declarative Native Views (`protocol/viewsv1`)

Maps structured plugin/agent views directly onto MyGo native controls (`Tree`, `Table`, `Form`, `Markdown`, `Diff`, `Editor`, `Chart`, `Artifact`) with zero WebView.

1. **Optimistic Concurrency & Go-Owned Local Drafts**: Discrete views carry `ViewID`, `Revision`, and `BaseRevision`. Patches whose `BaseRevision` does not match the host's current `Revision` fail with `ErrStaleRevision` / `ErrRevisionConflict` without mutating state. Focus, cursor/selection, and uncommitted drafts for `Form` and `Editor` remain Go-owned; asynchronous conflicting patches record a non-destructive pending update instead of clobbering user input.
2. **Independent Append-Only Streaming**: Live replies and logs flow over `StreamChunk` (monotonic `ChunkSeq` + cumulative byte budget) without `BaseRevision` locking, ignoring duplicates/out-of-order chunks and downgrading oversized single Markdown blocks to bounded plain text to maintain 60 Hz UI responsiveness.
3. **Native Chart Boundary**: `ChartSpec` supports native vector chart types (`line`, `bar`, `scatter`, `area`, `pie`, `donut`, `horizontal_bar`, `radar`, `radial`, `funnel`, `waterfall`, `heatmap`, `gantt`). Unsupported complex scientific or 3D visualizations must export static verified PNG/SVG files via `ArtifactSpec` (HTML/JS/WebView payloads are forbidden).
4. **Forward Compatibility & Crash Resilience**: v1 decoders ignore unknown JSON fields, tables clamp pagination windows (`Offset`/`Limit`/`Total`) with OpenType `"tnum"` tabular numerals, and plugin crash/timeout freezes the last valid static snapshot under a degraded banner with explicit `Retry` and `ForceStop` actions.

## 3. Opt-In Integrations (`protocol/integrationsv1`)

- **Version**: `integrations.v1`.
- **Opt-In Guarantee**: OS wake, schedule, and webhook triggers are strictly opt-in (`StartupDaemonEnabled == false`, `WakeMechanism == WakeNone` by default) and start zero startup daemons or background workers until explicitly configured.
- **Policy Guard**: Triggers never auto-grant L3 destructive, merge, or paid permissions.

## 4. Scheduler Policy & Git Guards (`core/scheduler/policy`)

- **Approval Levels (L0–L3)**: Read-only actions run at L0; workspace mutations and external side effects require policy evaluation and explicit human approval for L2/L3 and human questions (`AskUserQuestion`, `ExitPlanMode`).
- **Grant Reuse & Digest Binding**: `allow_once` and scoped grants bind to a canonical action + parameter digest (excluding `approval_id` and `client_mutation_id`) so approvals cannot be replayed with altered arguments. Standing rules are rejected for worker-delegated approvals.
- **Path & Git Worktree Guards**: Rejects path traversal (`..`), drive-relative Windows paths (`C:foo`), Windows alternate data streams (`file:stream`), and destructive Git operations outside authorized worktree roots.

## 5. Workspace, Git, LSP & Session Contracts (`core/workspace`)

- **WSL UNC Prohibition (`core/workspace/git`, `core/workspace/path`)**: Windows UNC paths targeting WSL (`\\wsl$\`, `\\wsl.localhost\`, and extended `\\?\UNC\...` forms) are rejected for local Git execution so WSL repositories are never scanned across the slow Windows 9P bridge; WSL operations route through `runtime/wslbridge`.
- **Argv-Only Execution**: All Git (`core/workspace/git`) and OpenSSH (`runtime/terminal/ssh`) commands execute via explicit argv slices, never shell strings. OpenSSH rejects configuration options that execute local commands (`ProxyCommand`, `LocalCommand`, etc.).
- **Lazy Refcounted LSP (`core/workspace/lsp`)**: Root marker detection (`go.mod`, `pyproject.toml`, `package.json`, etc.) only annotates language availability and never auto-starts a language server or Python runtime. Servers start on first `Acquire(ctx, lang, ws)`, share a single instance per `(language, workspaceID)`, and shut down immediately when the last reference releases.
- **Session Discovery & Decoders (`core/workspace/sessions`)**: Bounded provider discovery (`<=128 KiB`, `<=64` lines) resolves exact identity without ever falling back to the latest session. JSONL transcript readers support incremental checkpoints, truncation/replacement reset detection, corrupt-line tolerance, `FinalRead` draining on close, and nested tool-edit deduplication (preserving Pi nested `ctx.executeTool` / `codemode` sub-call outcomes even when the parent call fails).
- **Git Review Dual-View Separation (`desktop/review`)**: Working-tree truth (`ViewWorktreeTruth`) and agent tool-claimed edits (`ViewToolClaimedEdits`) use strictly independent backing stores and preserve chronological per-operation diffs without net-diff cancellation.

## 6. OpenUI & Bot Control Plane (`desktop/chat/openui`, `core/bots`)

- **Scope Isolation**: OpenUI inline rendering is enabled only on Bot sessions (`EnableOpenUI == true`) and Bot Work Item notes, never regular Chat. Regular Chat and Bot Chat both support passive read-only Markdown LaTeX (`$...$`/`$$...$$`), sanitized ```` ```svg ````, ```` ```carousel ````, and GFM alerts.
- **Bot UI Prompts & Secrets**: `UIPromptBroker` supports blocking (`await_answer`) and restart-durable deferred (`answer_later`, stored atomically in `<bot-home>/pending_ui_prompts.json`) forms with bounded `not_drawn` redraw retries (`MaxNotDrawnRetries = 2`). `SecretVault` keeps submitted secrets strictly in memory (`once`/`session`/`bot`), zero-wipes byte slices on consume/clear, blocks JSON marshaling, and never writes secret values into chat transcripts.
- **Progressive Prompting**: `core/bots/home.OpenUIGuide()` injects a concise core summary into Bot preambles while `WriteHome` maintains `OPENUI_REFERENCE.md` in each Bot home for on-demand lookup of the full 60 `@Functions` and extended component catalog.

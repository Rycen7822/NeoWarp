# NeoWarp ADE Engineering Invariants

This document captures non-obvious runtime, security, UI, and OS invariants distilled from code comments and cross-referenced with [docs/adr/](adr/README.md).

## 1. Zero-WebView2 & Design-System Purity

- Production builds require `-tags mygo_nowebview`. Desktop packages must never import `webview2`, `webkit`, `mygo/internal/web`, or `mygo/plugins/automation` (verified by `tests/arch` across Windows/macOS/Linux and `scripts/ci/check_no_webview*`). Linux binary checks match actual WebKitGTK library/package names without false-matching MyGo's benign unreferenced symtab entry `internal/linux.libWebKit`.
- Production UI packages (`desktop/declarative/*`, `desktop/chat/openui`, `desktop/kit`, `desktop/theme`, `desktop/files`, `desktop/preview`, `desktop/review`, `desktop/projects`, `desktop/bots`, `desktop/approvals`, `desktop/toolbelt`) derive all colors from `theme.DerivedPalette` / `kit.Tokens` with zero hardcoded RGB/hex literals (enforced by per-package AST tests). Chrome-only WCAG accent adjustments (softening bright light accents, lifting Campbell blue `#3B78FF` -> `#2563EB`) and warm obsidian/alabaster chrome surfaces apply strictly to built-in default chrome while leaving `Raw` terminal/ANSI colors and custom user themes untouched.
- All user-visible desktop strings live in `platform/i18n` (`EN`/`ZH` parity tests + AST guard forbidding inline bilingual helpers in `desktop/`).

## 2. MyGo Reactive UI & GC Hygiene

- **No `.Get()` inside `Element.Draw`**: `Draw` callbacks execute outside reactive tracking. Always read locked snapshots inside `Draw` and trigger repaints via `ui.Watch(sig.Get, func(...) { box.Repaint() })`.
- **No synchronous signal writes in `ui.Dynamic` or view build**: Defer side-effectful state updates via `c.Post(...)`, and wrap per-mount contexts in distinct pointer objects before `CompareAndSwap` in `ui.OnCleanup`.
- **Weak References in Global Metadata Maps**: Global `runtime.AddCleanup`-managed registries (such as `chatMarkdownMetas`) must store `weak.Pointer[T]` for any value (such as `ImageLRU`) that holds a back-pointer to the map's key (`*markdown.Options`), preventing strong reference cycles from pinning closed sessions in memory.
- **Bounded Caches & Resource Release**: Image previews enforce pre-decode dimension/byte caps and release pixel buffers immediately on close; `mathview` bounds laid-out boxes to a 512-entry LRU; `svgview` enforces a 256 KiB input cap, XML/CSS sanitization, and `<=2048px` 2x Lightbox PNG export; `previewcapture` enforces `240..1440 x 120..2400` and a 1s deadline; `desktop/toolbelt` unmounts cleanly when no external CLI agent is active.

## 3. Storage & Process Safety

- **Single `WriterDB` Ownership**: Callers outside `platform/store` must never call `Close()` on the `*sql.DB` returned by `WriterDB()` (enforced by AST scan in `tests/arch`).
- **Windows Overlapped I/O, Named Pipes & Unix Socket Path Budget (`platform/ipc`)**: `FILE_FLAG_OVERLAPPED` calls heap-allocate `windows.Overlapped` and pin buffers with `runtime.Pinner` across waits. Named pipe servers pre-create the next instance immediately after connect to avoid client gaps, and DACLs restrict access to the current user SID and `SYSTEM`. Unix socket paths cap at `72` bytes (`maxUnixSocketPathLen`) to leave `>= 31` bytes for atomic `.<pid>.<seq>.tmp` suffixes within macOS's 104-byte `sockaddr_un.sun_path` limit, falling back to `/tmp/nw-<uid>-<hash>/d.sock`.
- **Windows GUI Child Processes & Process Reaping (`platform/procutil`)**: Background helper processes launched from `-H=windowsgui` binaries set `HideWindow` / `CREATE_NO_WINDOW`. Unix process-tree reaping accounts for exited group leaders and macOS/XNU `EPERM` from `killpg(1)`.
- **Windows Crash Minidumps & In-Place Scrubbing (`platform/diag`)**: Vectored exception handlers install at the tail of the VEH chain (`First=0`) after Go's runtime handler, `MINIDUMP_EXCEPTION_INFORMATION` preserves 4-byte Win32 packing (`pshpack4`), and `ScrubBytesInPlace` redacts secrets preserving exact byte lengths so fixed-RVA `.dmp` binary offsets remain valid.
- **Windows Shim GC & OS Floor (`cmd/neowarp-shim`, `packaging/windows`)**: Version cleanup probes directory locks with an atomic rename before recursive deletion so active processes holding open handles fail fast without partial deletion. Windows installers enforce `MinVersion=10.0.18362` (Windows 10 1809) as the minimum build required for ConPTY.
- **Safe File Link Opening (`desktop/preview`)**: Untrusted terminal links never pass through a shell string; Windows uses `ShellExecuteW` and macOS/Linux pass direct argv (`open --` / `xdg-open`) after path validation. Text preview degrades files `>4 MiB` to bounded read-only slices, and SQLite preview opens strictly with `mode=ro` and `PRAGMA query_only=ON`.

## 4. Shell Integration & Terminal Runtime (`runtime/terminal`)

- **OSC 7 / OSC 133**: Bootstrap scripts (`assets/bootstrap/`) wait for the first OSC 133 marker before enabling custom prompt framing; Bash inspects every element of `PROMPT_COMMAND` (both scalar and array); Zsh preserves a leading space under `HIST_IGNORE_SPACE`; WSL Zsh init stays flattenable onto one canonical TTY line (`< 1024B` macOS, `< 4096B` WSL); WSL `WSLENV` uses a single slash (`/pu`) for path + direction flags.
- **UTF-8 OSC Safety, ConPTY Framing & Session Lifecycle (`runtime/terminal`, `desktop/workspace`)**: OSC parsers handle multi-byte UTF-8 sequences containing `0x9D` (e.g. `ѝ`, `0xD1 0x9D`) without false-terminating OSC payloads. `SealTerminalEnv` unconditionally strips host secrets/debug vars and injects `NEOWARP_*` self-control context vars only when `SelfControlEnabled` is true (propagated to WSL via single-slash `/u`/`/pu` `WSLENV`). Warp PowerShell commands and live completion requests frame payloads in printable ASCII Base64 so ConPTY delivers exact UTF-8/multi-line text and in-band completions without echo corruption. Hiding a `TerminalSession` calls `Terminal.DetachView()` immediately so background tabs never wake windows or hold native encoders; closing calls `Close()` and reaps the foreground `procutil.Job`.

## 5. Comment & Line-Length Policy (`scripts/ci`)

- **Line Length**: Every first-party source line must be `<= 150` characters (`scripts/ci/check_line_length.go`).
- **Comment Discipline**: Non-exempt inline comments are ratcheted via `scripts/ci/comments_baseline.json`; Go doc comments must stay concise (`<= 2` consecutive lines, enforced by `scripts/ci/check_comments.go`), placing extended architecture, protocol, and invariant explanations in `docs/` rather than source files.

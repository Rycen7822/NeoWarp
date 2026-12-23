# ADR 0006: Native Chat Engine and Desktop UI Invariants

## Context

NeoWarp embeds a headless native CLI chat engine (`core/chat/`) and
native MyGo desktop UI surfaces (`desktop/`). These subsystems
bridge external agent CLIs (ACP, AG-UI, Claude, Codex, Pi), a single-writer
SQLite journal, git workspace checkpoints, terminal-backed transcript
watchers, and sandboxed generative/declarative views without embedded
browsers.

## Decisions

1. **Headless native chat engine boundary (`core/chat/doc.go`)**
   - `core/chat` carries zero UI, terminal VT, or WebView dependencies
     (enforced by `tests/arch/arch_test.go`), matching the headless
     core isolation boundary in ADR 0001.

2. **Canonical SQLite journal, pagination, and coalescer barrier
   (`core/chat/journal/types.go`, `store.go`, `coalescer.go`)**
   - `TimestampLayout` (`2006-01-02T15:04:05.000000000Z`) fixes nine
     nanosecond digits so SQLite `TEXT` ordering matches chronological order.
   - `Store.ReadHistoryPage` runs in one read transaction and returns the
     head cursor, a `budgetBytes`-bounded item window (never splitting whole
     sequences or subagent groups), latest turn, and subagent roster.
   - `DeltaCoalescer.FlushAll` provides a synchronous FIFO barrier before
     writing lifecycle or approval rows so completion cannot overtake
     buffered delta text.

3. **Write-before-dispatch delivery, recovery, and thread goals
   (`core/chat/delivery/queue.go`, `recovery.go`)**
   - `ComputeQueueRevision` excludes ephemeral edit-lease state (`editing`
     vs `waiting`) so lease churn does not invalidate queued revisions.
   - `SendAll` requires exact `queue_revision` CAS, no active edit lease,
     and no pending prompt, splitting mixed-agent idle batches into
     synthetic `:split:N` cards while allowing mid-turn live steer for
     homogeneous runs.
   - `RecoverOnRestart` and `TurnVerdictFromEvidence` enforce fail-closed
     write-before-dispatch recovery (paralleling ADR 0002): unhanded queued
     submissions return to paused queue cards, dispatched pending
     submissions become `unknown` (never auto-resent or marked failed), and
     running turns become `interrupted` only with matching owner-death or
     replaced-runtime proof, otherwise staying `unverifiable`.
   - `ReconcileThreadGoal` withdraws a Thread Goal only on explicit provider
     rejection; timeout or `unknown` retains the goal pending reconciliation.

4. **Fail-closed Path A ownership, `/fork`, truthful permissions, and
   harness switching (`core/chat/handoff/ownership.go`, `fork.go`,
   `harness_switch.go`, `core/chat/delivery/permission.go`,
   `core/chat/journal/store.go`)**
   - Two-phase leases (`ReserveOwner` -> `ProveOwner`) bind fence tokens to
     PID + start-time identity (paralleling ADR 0003). Lease expiry alone
     never grants `VerdictExited`; `ReleaseOwner` clears `PossiblyWriting`
     only when `deathProven=true`.
   - `SameIDTerminalResumeEnabled` is always `false` to preserve single-
     writer safety, and `AssertNoTerminalWriter` never exempts `tmux` or
     shared servers.
   - `ExecuteFork` uses 3-tier fallback (`checkpoint -> tip -> portable`)
     with ancestor chaining and finished-turn boundary checks; `/btw` and
     `/side` drafts remain plain-text-only.
   - `chat_state.permission_mode` is explicitly persisted at `CreateSession`
     via `InitialPermissionForProvider` (`pi` is always persisted as
     `full-access`, never defaulted to `'ask'` and masked only on read).
   - `PrepareHarnessSwitch` requires no active turn and distinguishes
     populated vs. pristine sessions:
     - Populated sessions (any active conversation item after
       `context_boundary`, pending/accepted submission, active queue card,
       or pending prompt) enforce fail-closed non-widening permissions,
       append an idempotent `harnessSwitch` divider, and revert
       `A -> B -> A` to `A`'s original handle before acceptance; pending
       handoff state clears via `CommitHarnessSwitch` only after the new CLI
       accepts its first message.
     - Pristine sessions (0-turn or post-`/clear` empty) allow direct
       `provider_kind` and `permission_mode` reconfiguration (including
       switching into `pi`) without emitting a `harnessSwitch` divider or
       setting `ContextRequired`.
   - `agy` / `antigravity` canonicalization applies uniformly across live
     adapters (`core/chat/live.go`), harness handoff, and catalog guards.

5. **Non-destructive git checkpoints and 5-stage rewind
   (`core/chat/checkpoints/git_capture.go`, `git_restore.go`,
   `rewind.go`)**
   - `CaptureGitCheckpoint` snapshots the working tree via private
     `GIT_INDEX_FILE`, object quarantine, and private `lfs.storage` without
     mutating `.git/index`. `RestoreGitCheckpoint` restores only backed-up
     pathspecs via a private scratch index and `RawWorkspaceBackup`.
   - `RewindOrchestrator` runs a crash-safe 5-stage machine (`preflight ->
     prepared -> provider-succeeded -> live-only file restore -> atomic
     epoch cut`); deferred crash recovery (`RecoverRewind`) settles
     in-flight rewinds with `FilesRestored=false` and never touches disk.

6. **Deduplicated attachment staging and crash-safe GC
   (`core/chat/attachments/store.go`, `paste.go`)**
   - `Store` stages uploads in per-upload UUID directories via `.upload.part`
     atomic commits, SHA-256 content deduplication, bounded concurrency
     (`MaxConcurrentUploads = 8`), transactional claim tracking, and
     crash-safe 7d unclaimed / 1h abandoned `.part` sweeping; paste
     restoration enforces realpath containment.

7. **Path B transcript assembly and WSL-safe watching
   (`core/chat/termback/assembler.go`, `resolver.go`, `watcher.go`,
   `wsl_guard.go`)**
   - Path B canonical assembly ranks sources strictly as
     `transcript (3) > hook (2) > scrape (1)`.
   - `ResolveTranscriptPath` searches `Hook -> local store -> running WSL
     stores`, never crossing the WSL/host boundary on fallback and gating
     WSL paths through `GuardWSLPath` so stopped distros are never statted
     (paralleling ADR 0001).
   - `Watcher` applies 40ms/250ms debounce, local-only 1s reconciliation
     (disabled on WSL), FileID + size-rollback + 64B boundary replacement
     detection, a 2 MiB line cap, 40-message append batching, and Pi
     active-branch projection.

8. **CLI adapter isolation, env-scoped model catalog, and probe admission
   (`core/chat/adapters/acp/acp.go`, `codex/codex.go`, `pi/probe.go`,
   `catalog/admission.go`, `catalog/types.go`, `catalog/service.go`)**
   - ACP `Initialize` disables client `fs` and `terminal` RPC capabilities
     so external CLIs cannot bypass host boundaries.
   - Codex spawns serialize per `CODEX_HOME` (`WithCodexHomeLock`) to avoid
     OAuth refresh-token rotation races and always run a dedicated
     `app-server` process per session (never pooled on Windows).
   - Catalog `Admission` acquires 2 per-account slots before 2 global
     startup slots and yields the global slot after `YieldAfter` so stalled
     accounts cannot starve sibling accounts.
   - Model catalog scope keys (`<agent>` vs `wsl:<distro>::<agent>`) are
     strictly env-scoped (`ListModels` falls back to `SessionID`'s persisted
     binding when request env fields are omitted). Manual refresh uses
     explicit `ForceRefresh` to bypass cache TTL without mutating
     `input_stamp`. `agy` / `antigravity` canonicalization applies uniformly
     across catalog guards (`KeepsRicherListing`, `ExpiresOnClock`), live
     adapters, and handoff.
   - Pi `enabledModels` marks `Preferred` entries for the default compact
     picker list; active search queries (`query != ""`) always search across
     the full env catalog and rank preferred matches first.

9. **Zero-WebView shell and `!dev_automation` production guard
   (`desktop/mygo.go`, `shell.go`, `automation_prod.go`,
   `automation_dev.go`)**
   - Production desktop binaries require `-tags mygo_nowebview`, verify
     `EnsureZeroWebView()` at startup with native `ui.View(...)` content,
     and exclude the MyGo test automation socket via
     `//go:build !dev_automation`.

10. **OpenUI sandbox, `EnhanceDarkUIText`, and per-mount `ContextBinder`
    (`desktop/chat/openui/eval.go`, `render.go`, `stream.go`,
    `desktop/theme/derive.go`,
    `desktop/kit/context_binder.go`)**
    - OpenUI Lang 1.0 rendering is pure-Go and sandboxed: renderers never
      execute direct shell, network, or URL side effects (actions emit typed
      `ActionEvent` values to host `OnAction`), update fine-grained
      per-`$state` `ui.Signal` nodes, and preserve byte-exact
      `WriteChunk + End == ParseBatch` parity.
    - `EnhanceDarkUIText` lifts muted dark-theme chrome foreground tiers
      toward white for legibility without modifying `Raw` terminal/ANSI
      colors or light themes (complementing ADR 0004).
    - `ContextBinder` wraps each mount in an independent `*uiContextSlot`
      and clears via `CompareAndSwap(slot, nil)` so stale `ui.OnCleanup`
      callbacks from reactive remounts reusing MyGo's window `*ui.Context`
      cannot clear a newer mount (complementing ADR 0005).

11. **Declarative view host and dual-view Git review separation
    (`desktop/declarative/doc.go`, `desktop/review/doc.go`)**
    - `desktop/declarative` enforces `baseRevision` optimistic
      concurrency, Go-local Form/Editor draft ownership (recording
      non-destructive pending updates on conflicting remote patches), an
      independent monotonic `chunk_seq` Markdown stream with oversize
      downgrade, and frozen degraded snapshots on plugin crash/timeout.
    - `desktop/review` keeps Git working-tree truth
      (`ViewWorktreeTruth`) and agent tool-claimed edits
      (`ViewToolClaimedEdits`) in separate backing stores that never merge
      or overwrite each other, preserving chronological tool operation order
      without net-diff cancellation.

12. **Desktop session identity, active-tab sidebar/Files reconciliation, and
    env-scoped model freshness (`desktop/chat_host.go`, `chat_daemon.go`,
    `projects_host.go`, `desktop/projects/state.go`, `desktop/chat/dock.go`)**
    - All desktop-minted session IDs (`chat-*`, `split-chat-*`, `cover-*`)
      use `crypto/rand` randomness rather than process-local counters so
      restarts can never collide with or hijack persisted SQLite sessions.
    - The active top-level tab (`Settings` / `Blank` / `Chat` / `Terminal`)
      is the single source of truth for Projects sidebar selection and Files
      sidebar host/root: unbound tabs clear all three active sidebar IDs
      (`ActiveProjectID`, `ActiveWorkspaceID`, `ActiveChatSessionID`), and
      unbound local terminals restore local Files host/root after WSL/SSH
      tabs.
    - Fresh unsent workspace chats appear immediately in Projects via a
      key-stable open-tab draft overlay (`SetOpenChats`) deduplicated
      against persisted `Catalog` rows (`agent:<wsID>:<sessID>`), and async
      `ProjectCatalog` refreshes are generation-gated (`projectsCatalogSeq`).
    - Chat open, fork, and rebind paths establish workspace/env bindings and
      target agent/permission state before firing the first model probe, and
      desktop model freshness keys on `(ModelsAgent, ModelsEnvID)`.

## Consequences

- Chat crash recovery, ownership handoffs, and rewinds fail closed without
  corrupting user worktrees or re-sending ambiguous turns, while pristine
  sessions reconfigure cleanly and restarts never collide on session IDs.
- Desktop UI surfaces stay strictly native, sandboxed, env-scoped, and
  resilient to reactive remounts, out-of-order catalog refreshes, and
  asynchronous plugin updates.

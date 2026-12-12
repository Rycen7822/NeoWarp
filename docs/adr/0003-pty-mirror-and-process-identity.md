# ADR 0003: Persistent PTY Mirror Stream Ordering and Process Identity

## Context

`neowarp-pty-runner` hosts persistent terminal sessions independently from the desktop GUI so GUI restarts do not kill running shells or agents, streaming Ghostty VT mirror snapshots over multiplexed channels.

## Decisions

1. **Non-blocking client mirror queuing (`internal/runner/pty/client.go`)**
   - Incoming mirror frames are enqueued without blocking the mux read loop so a slow UI consumer cannot cause head-of-line blocking on Channel 0 control RPCs or sibling session channels.
2. **Channel 0 `pty.attach` ordering and lock hierarchy (`internal/runner/pty/mirror_stream.go`, `internal/runner/pty/server.go`)**
   - The server responds to `pty.attach` on Channel 0 before streaming Frame 0 on the dedicated mirror channel so clients have registered the mirror channel before receiving frames.
   - Lock acquisition strictly follows `pumpMu -> core.Mirror.mu -> core.Session.mu` and `pumpMu -> qMu` to prevent deadlocks between resize, snapshot, and teardown paths.
3. **Spawn-timestamp identity fallback (`internal/runner/pty/session.go`)**
   - When a short-lived PTY child exits before OS process-start-time inspection completes, `resolveProcessIdentity` records a deterministic spawn-timestamp fallback so journal records remain self-consistent without falsely matching later PID reuse.

## Consequences

- Mirror attach and teardown remain deadlock-free under slow consumers and fast-exiting child processes.

# Architecture Decision Records

This directory records non-obvious architectural decisions that previously lived as inline comments across the codebase.

| ADR | Topic |
| :--- | :--- |
| [0001](0001-daemon-and-runtime-boundaries.md) | Daemon logging, lazy supervisors, extension host isolation, workspace domain boundaries, and LSP singleflight refcounting |
| [0002](0002-scheduler-policy-and-storage-invariants.md) | SQLite forward-schema guard, policy grant fail-closed invalidation, frozen leases, outbox reconciliation, trigger coalescing, and redaction ordering |
| [0003](0003-pty-mirror-and-process-identity.md) | Persistent PTY mirror stream ordering, lock hierarchy, and short-lived process identity fallback |
| [0004](0004-provenance-immutability-and-theme-parity.md) | Research provenance immutability and theme blend float32 parity |
| [0005](0005-desktop-workspace-reactive-ui-boundaries.md) | Desktop workspace reactive update partitioning and frame-coalesced UI marshaling |
| [0006](0006-native-chat-engine-invariants.md) | Native chat engine invariants, zero-WebView guards, OpenUI sandbox, and desktop UI boundaries |
| [0007](0007-runtime-isolation-and-coexistence-boundaries.md) | Windows coexistence, drain handoff, WSL/GPU/extension/dataset & session isolation |

# Architecture Decision Records

This directory records non-obvious architectural decisions that previously lived as inline comments across the codebase.

| ADR | Topic |
| :--- | :--- |
| [0001](0001-daemon-and-runtime-boundaries.md) | Daemon logging, lazy supervisors, workspace boundaries, and LSP singleflight refcounting |
| [0002](0002-scheduler-policy-and-storage-invariants.md) | Unified SQLite schema, policy grant invalidation, trigger coalescing, and redaction |
| [0003](0003-pty-mirror-and-process-identity.md) | Process identity fallback rationale (legacy PTY runner removed) |
| [0004](0004-provenance-immutability-and-theme-parity.md) | Theme blend float32 parity (legacy research provenance removed) |
| [0005](0005-desktop-workspace-reactive-ui-boundaries.md) | Desktop workspace reactive update partitioning and frame-coalesced UI marshaling |
| [0006](0006-native-chat-engine-invariants.md) | Native chat engine invariants, zero-WebView guards, OpenUI sandbox, and desktop UI boundaries |
| [0007](0007-runtime-isolation-and-coexistence-boundaries.md) | Windows coexistence, drain handoff, WSL isolation, triggers, and session splits |
| [0008](0008-factory-plugin-architecture.md) | Out-of-process Software Factory plugin, SQLite WAL isolation, Token+Turn quotas, safety tiers, and L3 human redline |

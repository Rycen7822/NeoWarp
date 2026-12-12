// Package sessions implements headless project/session catalog management for
// NeoWarp ADE:
//   - Read-only one-way import of NeoWarp 0.2.0 project_sessions.json into an
//     isolated ADE data directory with SHA-256 idempotency manifests.
//   - Bounded provider discovery across Codex, Claude Code, Pi, and Hermes
//     stores (<=128 KiB, <=64 lines) using exact domain.ResolveIdentity semantics
//     that never fall back to the latest session.
//   - Incremental JSONL transcript and tool-change parsing with checkpoint,
//     truncation/replacement reset detection, partial/corrupt-line tolerance,
//     FinalRead on close, and Metis nested/fusion edit deduplication.
//   - Literal CLI command recognition and exact session resume command building.
//
// This package is strictly headless and carries zero UI, terminal, or WebView
// dependencies (verified by internal/archtest).
package sessions

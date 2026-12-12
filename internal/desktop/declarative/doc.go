// Package declarative implements NeoWarp's native declarative view host and
// the 8 v1 native view renderers defined by protocol/viewsv1 (ADE §5.3):
// Tree, Table, Form, Markdown, Diff, Editor, Chart, and Artifact.
//
// All UI surfaces derive exclusively from internal/desktop/theme semantic
// tokens and internal/desktop/kit primitives with zero embedded browser
// dependencies and zero hardcoded RGB/hex color literals.
//
// Architectural invariants enforced by this package:
//   - Optimistic concurrency via baseRevision (stale patches fail with
//     ErrRevisionConflict without mutating view state).
//   - Go-local draft ownership for Form and Editor (focus, cursor/selection,
//     and uncommitted drafts cannot be clobbered by asynchronous plugin
//     patches; conflicting patches record a non-destructive pending update).
//   - Independent append-only streaming channel (monotonic chunk_seq with
//     duplicate/out-of-order protection and oversize single-block downgrade
//     to plain bounded text chunks to preserve 60Hz responsiveness).
//   - Forward-compatible JSON decoding (unknown fields ignored) and bounded
//     table pagination window clamping with OpenType "tnum" tabular numerals.
//   - Plugin crash/timeout resilience: freezes the last known valid static
//     snapshot under a degraded banner with explicit Retry and ForceStop
//     callbacks.
package declarative

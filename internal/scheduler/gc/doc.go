// Package gc implements a headless, bounded training checkpoint garbage
// collector conforming to protocol/researchv1 and ADE §8.1.
//
// Invariants enforced by this package:
//   - Bounded retention defaulting to best (by configured primary metric and
//     max/min direction, ignoring NaN/Inf candidates) + last (most recent
//     valid checkpoint) + explicitly pinned checkpoints.
//   - Safe deduplication when best == last (retains 1 copy, never double-deletes).
//   - Strict artifact-root path containment rejecting traversal and escaping
//     symlinks before any filesystem mutation occurs.
//   - Dry-run and apply modes with immutable, tamper-evident audit trails
//     recording every retained and evicted checkpoint.
//   - Permanent preservation of failed, negative, and aborted run metadata.
package gc

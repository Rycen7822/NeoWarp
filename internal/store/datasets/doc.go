// Package datasets implements a headless, zero-copy external dataset manifest
// registry and streaming SHA-256 verifier (ADE §8.1).
//
// Invariants enforced by this package:
//   - Strictly zero-copy: external dataset bytes are never copied into the
//     application data directory or registry storage.
//   - Strictly read-only: datasets are opened read-only only; writable access
//     modes, copy materializations, and mutation requests are rejected.
//   - Path and symlink containment: symlinks escaping the canonical dataset
//     root, dangling symlinks, and directory traversal segments are rejected.
//   - Bounded memory verification: file checksums are computed incrementally
//     using a single reused fixed-size buffer.
//   - Atomic, corruption-safe index persistence: manifest index updates are
//     checksummed and written via temp-file + fsync + atomic rename.
package datasets

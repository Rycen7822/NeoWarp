// Package textindex implements an on-demand, per-workspace rebuildable
// inverted trigram text index persisted under a workspace cache directory
// (ADE §7.4).
//
// Design guarantees:
//   - Zero background daemon and zero persistent watcher goroutines.
//   - Zero vector database and zero external dependencies.
//   - Corrupt or incompatible cache files are safely deleted and rebuilt
//     transparently on demand.
//   - Bounded file size, .gitignore filtering, and binary file skipping.
//   - Headless core compliant (no GUI, terminal, or WebView imports).
package textindex

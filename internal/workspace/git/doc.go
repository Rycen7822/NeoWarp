// Package git implements workspace.GitService for local repositories and
// non-local (WSL / remote) repositories delegated to an injectable runner RPC
// executor.
//
// Architectural invariants:
//   - Zero UI or terminal imports (verified by internal/archtest).
//   - All Git commands execute via explicit argv slices; never shell strings.
//   - Windows UNC paths pointing into WSL (\\wsl$\, \\wsl.localhost\, and
//     extended-length UNC equivalents) are explicitly rejected so WSL
//     workspaces are never scanned through the Windows filesystem bridge.
//   - All diff and blob outputs are bounded by workspace.MaxReviewBytes and
//     evaluated against NeoWarp 0.2.0 diff_size_limits for auto-collapse.
package git

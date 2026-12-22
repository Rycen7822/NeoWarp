// Package preview implements NeoWarp's terminal file link parser/resolver,
// safe OS default-app opener, and right-hand bounded text/code & image preview
// panel.
//
// Invariants:
//   - Untrusted terminal links are NEVER passed to a shell command string;
//     external opening uses Win32 ShellExecuteW on Windows and direct argv
//     (open -- / xdg-open) on macOS/Linux after strict path validation.
//   - Text/code preview uses MyGo ui/editor with >4 MiB read-only/truncated
//     degradation so large files never OOM the UI.
//   - Image preview supports PNG, JPEG, GIF, and WebP with pre-decode dimension
//     and decoded-byte caps, async cancelable decoding, immediate pixel-buffer
//     release on switch/close, and graceful in-panel error cards.
//   - Structured native previews cover read-only .ipynb notebooks, CSV/TSV
//     tables with Auto-Chart, and read-only (mode=ro) SQLite inspection backed
//     by internal/desktop/declarative/dataview with raw source fallback.
//   - Zero hardcoded RGB/hex color literals; all styling derives from kit.Tokens.
package preview

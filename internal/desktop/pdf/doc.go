// Package pdf implements NeoWarp's zero-WebView, on-demand PDF inspection,
// bounded metadata/excerpt extraction, native viewer hook, and safe OS
// system-reader handoff service (ADE §8.2).
//
// Security and resource boundaries:
//   - Strict file size limits and FlateDecode decompression caps prevent OOM
//     and zip-bomb amplification.
//   - Rejects path traversal, workspace escape (including symlinks), non-PDF
//     magic headers, control bytes, dangerous URI schemes, and shell
//     metacharacters.
//   - Launches OS default PDF readers strictly via Win32 ShellExecuteW on
//     Windows or direct argv exec on macOS/Linux (never shell interpolation),
//     only when RequireExplicitUserAction is true.
//   - Releases all resident buffers deterministically on Close.
package pdf

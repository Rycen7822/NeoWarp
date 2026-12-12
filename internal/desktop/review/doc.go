// Package review implements the native MyGo Dual-View Git Review panel.
//
// Design invariants:
//   - Strict dual-view separation (NeoWarp ADE §9.1): Git working tree truth
//     (ViewWorktreeTruth) and agent tool-claimed edits (ViewToolClaimedEdits)
//     occupy independent backing stores and never overwrite or merge into each
//     other.
//   - Sequential tool operation order: independent tool operations and
//     multi-operation per-file tool diffs keep their exact chronological order
//     without net-diff cancellation.
//   - Visual parity with fixtures/ui-reference/ui-tokens.json and
//     03-git-review-diff-150dpi.png: chevron -> start-elided file path ->
//     right-pinned tabular diff stats badge -> copy relative path -> open file.
//   - Zero hardcoded RGB/hex colors: all surfaces, borders, text, and
//     editor.DiffView diff palettes derive from theme.DerivedPalette and
//     theme.DerivedPalette.Diff.
package review

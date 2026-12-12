// Package lsp provides a headless, on-demand Language Server Protocol (LSP)
// supervisor implementing workspace.LSPManager.
//
// Invariants (NeoWarp ADE §2.1, §3.3, §5.1):
//   - Zero MyGo UI, desktop, or terminal imports (enforced by internal/archtest).
//   - Detecting workspace markers (e.g. pyproject.toml, go.mod, package.json)
//     ONLY annotates language capability availability; it NEVER auto-starts a
//     language server or Python runtime.
//   - Servers start lazily on the first Acquire(ctx, lang, ws), are shared and
//     reference-counted per (language, workspaceID), and are cleanly shut down
//     as soon as the last editor reference is released.
package lsp

// Package files implements the NeoWarp virtualized Files sidebar model and
// MyGo native view.
//
// Features (NeoWarp ADE §3.3, §3.4, §4.4):
//   - Virtualized tree windowing & MyGo ui.List rendering for 10,000+ entries.
//   - Semantic file category mapping backed by internal/desktop/icons.Lookup
//     and theme.DerivedPalette (zero hardcoded RGB/hex colors).
//   - OSC 7 working-directory root/selection synchronization.
//   - Incremental subtree refresh driven by workspace.FileWatcher events.
//   - Clipboard copy-path formatting honoring workspace.PathMapper.ClipboardForm
//     (WSL absolute paths always copy as Linux absolute paths).
package files

// Package extensions implements NeoWarp's TypeScript plugin host, Node.js
// runtime manager, capability proxy, and lifecycle/isolation controller
// (ADE §5.1, §5.2).
//
// Core architectural invariants:
//   - Manifest discovery and registration are strictly data-only and never
//     spawn Node.js processes at startup.
//   - Plugin activation never downloads Node.js from the network; missing
//     runtimes fail fast with ErrRuntimeNotInstalled.
//   - Node.js child processes always start with a strictly scrubbed environment
//     (stripping NODE_OPTIONS, NODE_PATH, NODE_EXTRA_CA_CERTS, TS_NODE_OPTIONS,
//     preload, and untrusted proxy variables).
//   - VersionRef (pins installed plugin version files on disk) and RuntimeRef
//     (keeps a live Node.js host process alive) are strictly separated.
//   - Shared Node host groups are permitted only for trusted built-in plugins
//     explicitly declaring isolation="shared" with long_lived_connections=false
//     and spawns_subprocesses=false (and neither sse nor mcp). All third-party
//     or stateful plugins run in dedicated isolated processes whose entire
//     process trees are reaped when RuntimeRef drops to zero.
package extensions

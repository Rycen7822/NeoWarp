# NeoWarp TypeScript Plugins

This directory hosts optional on-demand TypeScript plugins (`agent-*`, `research`,
and external integrations) built with `esbuild` and executed by the isolated Node.js
plugin host (`internal/extensions`).

- Basic terminal and ordinary development modes start **zero** Node.js processes.
- Plugins declare capabilities and activation triggers in their manifest and
  communicate with the Go host exclusively over versioned JSON-RPC IPC.

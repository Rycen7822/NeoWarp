# NeoWarp Versioned Protocols

This directory holds versioned schemas and generated Go/TypeScript contract types for:

- `runner_v1`: single-pipe binary frame multiplexing, job journals, and ordered
  `resize` + Mirror terminal state frames.
- `rpc_v1`: JSON-RPC control plane between `neowarp`, `neowarpd`, runners, and TS
  plugin hosts.
- `views_v1`: declarative native view protocol (`Tree`, `Table`, `Form`, `Markdown`,
  `Diff`, `Editor`, `Chart`, `Artifact`) with optimistic `baseRevision` locking and
  append-only stream channels.

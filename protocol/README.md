# NeoWarp Versioned Protocols

This directory holds versioned schemas and generated Go/TypeScript contract types for:

- `runnerv1` (Go package `protocol/runnerv1`, frozen in P1b-W0): single-pipe
  length-prefixed binary frame multiplexing (8-byte header: version, kind,
  channel, length; `MaxFrameBytes` = 1 MiB), JSON-RPC 2.0 control envelope on
  channel 0 with `runner.*`, `watch.*`, `fs.read`, `git.*`, `job.*`, and `pty.*`
  methods, bulk bytes only in Data/Mirror frames (never Base64 in JSON), and
  `MirrorFrame` (`session_id / epoch / sequence / cols / rows / full`) where
  `resize` and Mirror frames share one ordered channel per session. The package
  doc (`runnerv1/doc.go`) is the normative specification.
- `rpc_v1`: JSON-RPC control plane between `neowarp`, `neowarpd`, runners, and TS
  plugin hosts.
- `views_v1`: declarative native view protocol (`Tree`, `Table`, `Form`, `Markdown`,
  `Diff`, `Editor`, `Chart`, `Artifact`) with optimistic `baseRevision` locking and
  append-only stream channels.

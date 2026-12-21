# NeoWarp Versioned Protocols

This directory holds versioned schemas and Go contract packages:

- `rpcv1` (Go package `protocol/rpcv1`, frozen in P2-W0): versioned JSON-RPC 2.0
  control plane (`APIVersion = "1"`, bounded `MaxControlMessageBytes` = 4 MiB,
  NDJSON framing over stdio / Windows Named Pipe / Unix domain socket; zero
  local HTTP server), Agent 8-capability matrix (`AgentCapabilities`) and 4
  protocol tiers (`official_rpc | acp_v1 | acp_preview | pty`), and `neowarpd`
  control-plane RPC methods (`daemon.*`, `event.*`, `approval.*`, `desktop.*`,
  `chat.*`, `bot.*`, `project.*`, `workspace.*`, `env.*`, `control.*`).
- `viewsv1` (Go package `protocol/viewsv1`, frozen in P2-W0): declarative native
  view protocol for all 8 view kinds (`Tree`, `Table`, `Form`, `Markdown`,
  `Diff`, `Editor`, `Chart`, `Artifact`) with optimistic `BaseRevision` locking
  (`ErrStaleRevision`), Go-owned local input/draft protection for `Form` and
  `Editor` (`ErrDraftProtected`), independent append-only `StreamChunk`
  channels (`StreamCursor` monotonic `ChunkSeq` + byte budget, no
  `BaseRevision`), `Table` pagination (`Offset`, `Limit`, `Total`), native
  `ChartSpec` limited to `line | bar | scatter`, and unknown-field JSON
  tolerance.
- `integrationsv1` (Go package `protocol/integrationsv1`): opt-in OS
  wake/trigger contracts (`TriggerSpec`, `OSWakePolicy`, `WakeMechanism`,
  `OSTriggerManager`) enforcing zero default startup daemon (`WakeNone`,
  `StartupDaemonEnabled == false`), mandatory local auth, and forbidden `L3`
  automated permission ceilings.

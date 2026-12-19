# NeoWarp Versioned Protocols

This directory holds versioned schemas and Go contract packages (mirrored in
`packages/plugin-sdk/` for TypeScript plugins):

- `runnerv1` (Go package `protocol/runnerv1`, frozen in P1b-W0): single-pipe
  length-prefixed binary frame multiplexing (8-byte header: version, kind,
  channel, length; `MaxFrameBytes` = 1 MiB), JSON-RPC 2.0 control envelope on
  channel 0 with `runner.*`, `watch.*`, `fs.read`, `git.*`, `job.*`, and `pty.*`
  methods, bulk bytes only in Data/Mirror frames (never Base64 in JSON), and
  `MirrorFrame` (`session_id / epoch / sequence / cols / rows / full`) where
  `resize` and Mirror frames share one ordered channel per session. The package
  doc (`runnerv1/doc.go`) is the normative specification.
- `rpcv1` (Go package `protocol/rpcv1`, frozen in P2-W0): versioned JSON-RPC 2.0
  control plane (`APIVersion = "1"`, bounded `MaxControlMessageBytes` = 4 MiB,
  NDJSON framing over stdio / Windows Named Pipe / Unix domain socket; zero
  local HTTP server), plugin `Manifest`, 6-state `PluginState`, 10 manifest
  `Capability` constants (`workspace.read`, `workspace.write`, `runner.execute`,
  `artifacts.write`, `git.read`, `git.write`, `network`, `browser.verify`,
  `bots.read`, `bots.deliver`) with host-proxy method gating, Agent 8-capability
  matrix (`AgentCapabilities`) and 4 protocol tiers
  (`official_rpc | acp_v1 | acp_preview | pty`), and `neowarpd` control-plane
  RPC methods.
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
- `researchv1` (Go package `protocol/researchv1`): pure-stdlib headless
  research and experimentation schemas (`ChartSpec` + `ArtifactFallback`,
  `ComparisonTableWindow` + `ResearchKPIReport`, `DatasetManifest` +
  `CheckpointGCPolicy`, and on-demand PDF / system reader handoff contracts)
  with zero GUI, MyGo, terminal, or WebView dependencies.

// Package researchv1 freezes version 1 of NeoWarp's headless research,
// experimentation, and scientific adapter protocol contracts.
//
// All types in this package are pure stdlib data schemas and validation
// contracts with zero GUI, MyGo, terminal, or WebView dependencies:
//
//   - ChartSpec and ArtifactFallback: versioned native chart definitions
//     (line, bar, scatter) with axes, units, and baseline markers, plus
//     PNG/SVG static image fallbacks for complex plots (zero WebView).
//   - ComparisonTableWindow and ResearchKPIReport: virtualized 10k-row
//     experiment comparison table schema with baseline deltas, "tnum"
//     numeric formatting hints, anomaly flags (failed, negative, NaN, leak),
//     and the 5 core research KPIs.
//   - DatasetManifest and CheckpointGCPolicy: external read-only zero-copy
//     dataset manifest contracts (path + SHA-256 manifest checksum only)
//     and bounded checkpoint garbage collection defaulting to best + last
//     with immutable audit events.
//   - Optional sci-adapter contracts: native cell notebook with isolated
//     kernel lifecycle (forbidding arbitrary HTML/JS widgets) and external
//     Jupyter handoff, MLflow/DVC sync adapter, and on-demand PDF / system
//     reader handoff.
package researchv1

// Version1 is the frozen wire version for researchv1 contracts.
const Version1 uint8 = 1

// SchemaVersion is the canonical schema identifier carried by versioned payloads.
const SchemaVersion = "research/v1"

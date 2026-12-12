// Package research implements the native MyGo Vibe Research Workbench UI
// (ADE §8.1, §8.2) with zero WebView dependencies and strict theme token
// derivation from internal/desktop/theme:
//
//   - Virtualized 10,000+ row experiment comparison table with O(visible_rows)
//     viewport windowing, OpenType "tnum" tabular numerals, baseline delta
//     highlighting, and explicit badges for failed, negative, interrupted,
//     NaN/Inf, and data-leak flagged runs.
//   - Native PNG/SVG artifact viewer with bounded decoding + reproducible
//     command copy panel (refs/neowarp/exp/<run_id> + EnvFingerprint).
//   - Bidirectional provenance & literature/evidence navigator enforcing
//     strict separation of ExperimentalObservation vs ModelInterpretation and
//     immutable acceptance criteria (child-hypothesis branching on discovery).
//   - 5 canonical Research KPIs dashboard panel.
//   - Clean Close()/Deactivate() teardown releasing cached memory with zero
//     lingering goroutines or timers.
package research

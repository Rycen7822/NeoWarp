// Package toolbelt implements the on-demand bottom CLI Agent Toolbelt & Rich
// Input (Ctrl+G) panel for NeoWarp ADE.
//
// The panel activates only when an external CLI Agent (Codex, Claude Code, Pi,
// Hermes, or custom CLI agent) is detected in the active terminal, hosting a
// native multiline ui/editor draft box with send-to-terminal dispatch and a
// compact Git branch/dirty status bar. When no external CLI Agent is active,
// the entire panel and ui/editor unmount cleanly so layout space and resources
// are fully reclaimed.
//
// All colors derive exclusively from theme.DerivedPalette via kit.Tokens with
// zero hardcoded RGB or hex literals.
package toolbelt

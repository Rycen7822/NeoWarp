// Package projects implements the virtualized left Projects sidebar for NeoWarp
// ADE. It shares left sidebar width with Files via kit.SidebarState /
// kit.ResizableSidebar, uses kit.PanelHeader(34px), renders Local/WSL badges,
// clean-room linear provider icons, pin toggles, 72h recency filtering with a
// History toggle, and dispatches exact session resume actions without ever
// falling back to the latest session.
//
// All colors derive exclusively from theme.DerivedPalette via kit.Tokens with
// zero hardcoded RGB or hex literals.
package projects

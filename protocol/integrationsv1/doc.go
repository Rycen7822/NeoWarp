// Package integrationsv1 freezes version 1 of the NeoWarp external integrations
// protocol covering opt-in OS wake/trigger specifications.
//
// # Core Invariants
//
//   - OS wake/trigger integration is strictly opt-in with zero default startup
//     daemon (StartupDaemonEnabled == false, WakeMechanism == WakeNone) and
//     never auto-grants L3 destructive/merge/paid permissions.
package integrationsv1

const Version = "integrations.v1"

// Package integrationsv1 freezes version 1 of the NeoWarp external integrations
// protocol covering GitHub bindings, idempotent operation ledgers, bounded
// auto-rework, MCP async task negotiation, on-demand isolated browser
// verification workers, and opt-in OS wake/trigger specifications.
//
// # Core Invariants
//
//   - GitHub PRs, reviews, and CI checks bind strictly to an exact full commit
//     SHA (head_commit_sha). Stale reviews or checks from earlier commits never
//     satisfy the current HEAD.
//   - Side-effecting external operations use an idempotent operations ledger
//     that requires an explicit duplicate check before any create call.
//   - Auto-rework loops are strictly bounded by max rounds, consecutive same
//     error limits, exact head_commit_sha matching, and budget pause rules.
//   - MCP async task negotiation leaves durable task state ownership strictly
//     in neowarpd; remote MCP servers execute tools and report progress only.
//   - Browser verification workers are spawned strictly on demand with zero
//     idle processes (MaxIdleProcesses == 0), ephemeral isolated profiles, and
//     automatic teardown after each verification run.
//   - OS wake/trigger integration is strictly opt-in with zero default startup
//     daemon (StartupDaemonEnabled == false, WakeMechanism == WakeNone) and
//     never auto-grants L3 destructive/merge/paid permissions.
package integrationsv1

// Version identifies this frozen wire contract version.
const Version = "integrations.v1"

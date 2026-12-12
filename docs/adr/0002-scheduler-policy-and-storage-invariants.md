# ADR 0002: Scheduler, Policy, Storage, and Redaction Invariants

## Context

`neowarpd` coordinates long-running agent and research tasks backed by a single-writer SQLite database (`automation.db`), exclusive GPU/resource leases, approval policies, and pre-persistence secret redaction.

## Decisions

1. **SQLite forward-schema guard before mutating PRAGMAs (`internal/store/db.go`)**
   - `Open` inspects `schema_migrations` before issuing mutating PRAGMAs (`auto_vacuum`, `WAL`) or applying migrations so an older binary fails closed instead of altering a database created by a newer schema version.
2. **Explicit grant tracking and fail-closed invalidation (`internal/scheduler/policy/engine.go`)**
   - Caller-supplied `ApprovalGrant` values are recorded in engine state so `SingleUse` consumption and revocation cannot be bypassed by replaying the same grant object.
   - If any cached grant triggers a mandatory invalidation condition (plan escalation, path escape, or budget overflow), evaluation fails closed to `DecisionRequireApproval` rather than silently falling back to another grant or project policy.
3. **Frozen `outcome_unknown` leases and outbox reconciliation (`internal/scheduler/broker/broker.go`, `internal/scheduler/engine.go`)**
   - Leases belonging to `outcome_unknown` tasks are frozen and never auto-expire until explicitly reconciled, preventing double-allocation of an exclusive GPU while the previous owner's state is uncertain.
   - Pending outbox entries always reconcile against the runner journal before re-dispatching to guarantee at-most-once side effects per fence token.
4. **Missed schedule tick coalescing (`internal/scheduler/triggers/dispatcher.go`)**
   - After large monotonic clock jumps (e.g. OS sleep/wake), missed trigger intervals coalesce into a single fire rather than issuing a catch-up burst.
5. **UTF-8 normalization and longest-first secret redaction (`internal/store/redact/contract.go`)**
   - Input bytes are normalized for valid UTF-8 before literal/regex substitution so replacements never split multi-byte runes.
   - Injected environment secrets are sorted longest-first so shorter substring matches cannot leave unredacted tails of longer secrets.

## Consequences

- Crash recovery, version skew, and approval enforcement fail closed at the cost of requiring explicit reconciliation for `outcome_unknown` tasks.

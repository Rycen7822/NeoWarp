# ADR 0002: Policy, Storage, Trigger, and Redaction Invariants

## Context

`neowarpd` coordinates native Chat, Bots, Projects, approval policies, opt-in
schedule triggers, and pre-persistence secret redaction backed by a
single-writer SQLite database (`automation.db`).

## Decisions

1. **Unified idempotent SQLite schema (`internal/store/db.go`,
   `internal/store/migrations/schema.sql`)**
   - `store.Open` configures WAL mode with a single-writer pool plus read-only
     reader pool and runs `migrations.Apply` using one idempotent `schema.sql`
     (`CREATE TABLE IF NOT EXISTS` / `CREATE INDEX IF NOT EXISTS`,
     `PRAGMA user_version = 1`), preserving existing Chat, Bots, and Projects
     tables cleanly across upgrades.
2. **Explicit grant tracking and fail-closed invalidation
   (`internal/scheduler/policy/engine.go`)**
   - Caller-supplied `ApprovalGrant` values are recorded in engine state so
     `SingleUse` consumption and revocation cannot be bypassed by replaying the
     same grant object.
   - If any cached grant triggers a mandatory invalidation condition (plan
     escalation, path escape, or budget overflow), evaluation fails closed to
     `DecisionRequireApproval` rather than silently falling back to another
     grant or project policy.
3. **Missed schedule tick coalescing
   (`internal/scheduler/triggers/dispatcher.go`)**
   - After large monotonic clock jumps (e.g. OS sleep/wake), missed trigger
     intervals coalesce into a single fire rather than issuing a catch-up burst.
4. **UTF-8 normalization and longest-first secret redaction
   (`internal/redact/contract.go`)**
   - Input bytes are normalized for valid UTF-8 before literal/regex
     substitution so replacements never split multi-byte runes.
   - Injected environment secrets are sorted longest-first so shorter substring
     matches cannot leave unredacted tails of longer secrets.

## Consequences

- Approval enforcement, schedule coalescing, and pre-persistence redaction fail
  closed while keeping SQLite schema initialization idempotent and lightweight.

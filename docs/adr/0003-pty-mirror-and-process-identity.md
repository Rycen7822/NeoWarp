# ADR 0003: Process Identity Fallback (Supersedes Removed PTY Runner)

## Context

The earlier standalone persistent PTY mirror runner subsystem referenced in
this ADR was removed as unused. This ADR retains the process-identity rationale
still referenced by Path A chat ownership leases (ADR 0006).

## Decisions

1. **PID + process-start-time identity binding**
   - Live process ownership checks must bind both PID and OS process start time
     (with a deterministic spawn-timestamp fallback if a short-lived child
     exits before OS inspection completes) so PID reuse cannot be mistaken for
     a still-running owner.

## Consequences

- Ownership handoffs and death verification fail closed against OS PID reuse
  without requiring a separate PTY mirror runner daemon.

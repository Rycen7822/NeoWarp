// Package journal implements the runner-local durable append-only JSONL job
// journal (ADE §7.1, §9.2) with fsynced writes, strictly monotonic lease
// fencing, terminal-state immutability, crash-safe partial-line recovery, and
// ProcessIdentity (PID + StartTime) reconciliation that never claims ownership
// by PID alone.
package journal

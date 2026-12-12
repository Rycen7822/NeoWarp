// Package journal implements the runner-local durable append-only JSONL job
// journal with fsynced writes, strictly monotonic lease
// fencing, terminal-state immutability, crash-safe partial-line recovery, and
// ProcessIdentity (PID + StartTime) reconciliation that never claims ownership
// by PID alone.
package journal

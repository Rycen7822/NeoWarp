// Package pty implements the persistent interactive PTY runner host,
// independent OS process isolation (Windows Job Object / Unix PGID),
// zero-overhead detached operation, and the ordered runnerv1 Mirror stream
// server and client (ADE §2.2, §4.2, §9.3).
package pty

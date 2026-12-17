// Package termback implements NeoWarp's Path B live terminal-backed chat engine:
// transcript discovery with WSL stopped-distro guards, bounded 64B-fingerprint
// file watching, transcript>hook>scrape assembly, and per-PTY serialized reverse writes.
package termback

import (
	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
)

const (
	// EscapeKey is the raw ASCII Escape byte written to a TUI PTY.
	EscapeKey = "\x1b"
	// EnterKey is the raw carriage-return byte that submits a TUI prompt.
	EnterKey = "\r"
)

// NormalizeAgent resolves CLI aliases to the canonical Path B transcript agent family.
func NormalizeAgent(agent string) string {
	return sessions.NormalizeTranscriptAgent(agent)
}

// IsSupportedAgent reports whether agent has a Path B transcript decoder.
func IsSupportedAgent(agent string) bool {
	return sessions.ChatDecoderForAgent(agent) != nil
}

// StopSendsSecondEscape reports whether interrupting agent's TUI requires a second Escape.
// Only OpenCode requires Esc-Esc; Claude Code and Codex interpret Esc-Esc at idle as Rewind.
func StopSendsSecondEscape(agent string) bool {
	return NormalizeAgent(agent) == "opencode"
}

// StopKeySequence returns the exact PTY keystrokes to stop an active TUI turn for agent.
func StopKeySequence(agent string) []string {
	if StopSendsSecondEscape(agent) {
		return []string{EscapeKey, EscapeKey}
	}
	return []string{EscapeKey}
}

// ApprovalAcceptKey returns the PTY keystroke that accepts a standard TUI approval prompt.
func ApprovalAcceptKey(agent string) string {
	if NormalizeAgent(agent) == "opencode" {
		return EnterKey
	}
	return "1"
}

// ShouldStepAskAnswer reports whether agent's interactive selector expects stepped navigation keys.
func ShouldStepAskAnswer(agent string) bool {
	switch NormalizeAgent(agent) {
	case "claude", "codex", "opencode":
		return true
	default:
		return false
	}
}

// AskRequiresTerminal reports whether agent's prompt UI must be answered directly in the terminal.
func AskRequiresTerminal(agent string) bool {
	return NormalizeAgent(agent) == "omp"
}

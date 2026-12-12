package domain

import (
	"errors"
	"runtime"
	"strings"
	"time"
)

// This file freezes the P1b session catalog contracts imported read-only from
// NeoWarp 0.2.0 project_sessions.json and consumed by Projects and Git Review.

// Provider is the CLI agent provider. Wire names match the constant values.
type Provider string

const (
	ProviderCodex  Provider = "codex"
	ProviderClaude Provider = "claude"
	ProviderPi     Provider = "pi"
	ProviderHermes Provider = "hermes"
	ProviderCustom Provider = "custom"
)

// Valid reports whether p is a known provider.
func (p Provider) Valid() bool {
	switch p {
	case ProviderCodex, ProviderClaude, ProviderPi, ProviderHermes, ProviderCustom:
		return true
	}
	return false
}

// DisplayName returns the user-facing provider name.
func (p Provider) DisplayName() string {
	switch p {
	case ProviderCodex:
		return "Codex"
	case ProviderClaude:
		return "Claude Code"
	case ProviderPi:
		return "Pi"
	case ProviderHermes:
		return "Hermes"
	}
	return "CLI"
}

// Host is where a project runs: the zero value is the local machine, a
// non-empty Distro is that exact WSL distribution.
type Host struct {
	Distro string `json:"distro,omitempty"`
}

// IsLocal reports whether h is the local machine.
func (h Host) IsLocal() bool { return h.Distro == "" }

// SamePath compares two paths under the host's path rules: on a Windows local
// host separators are unified, trailing separators ignored, and ASCII case
// folded; elsewhere paths compare exactly after trimming trailing '/'.
func (h Host) SamePath(a, b string) bool {
	return samePath(a, b, h.IsLocal() && runtime.GOOS == "windows")
}

func samePath(a, b string, windows bool) bool {
	if windows {
		a = strings.TrimRight(strings.ReplaceAll(a, "/", `\`), `\`)
		b = strings.TrimRight(strings.ReplaceAll(b, "/", `\`), `\`)
		return equalFoldASCII(a, b)
	}
	return strings.TrimRight(a, "/") == strings.TrimRight(b, "/")
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// Identity is the provider's own session identity.
type Identity struct {
	ID string `json:"id"`
	// Transcript is the host-domain transcript path; empty when unknown (Hermes, old records).
	Transcript string `json:"transcript,omitempty"`
}

// SameSession reports whether two identities name the same provider session:
// equal non-empty IDs, or, for Pi only, equal non-empty transcript paths under
// the host path rules.
func (i Identity) SameSession(other Identity, p Provider, h Host) bool {
	if i.ID != "" && i.ID == other.ID {
		return true
	}
	return p == ProviderPi && i.Transcript != "" && other.Transcript != "" && h.SamePath(i.Transcript, other.Transcript)
}

// Identity resolution errors. Callers report them; they never fall back to the latest session.
var (
	ErrIdentityMissing   = errors.New("domain: session identity not found")
	ErrAmbiguousIdentity = errors.New("domain: ambiguous session identity")
)

// ResolveIdentity finds want among bounded discovery candidates. Only exact
// SameSession matches count (no ID prefix or recency matching): exactly one
// distinct match wins, none returns ErrIdentityMissing, and several distinct
// matches return ErrAmbiguousIdentity.
func ResolveIdentity(want Identity, candidates []Identity, p Provider, h Host) (Identity, error) {
	var found Identity
	n := 0
	for _, c := range candidates {
		if !c.SameSession(want, p, h) || (n > 0 && c == found) {
			continue
		}
		found = c
		n++
	}
	switch n {
	case 0:
		return Identity{}, ErrIdentityMissing
	case 1:
		return found, nil
	}
	return Identity{}, ErrAmbiguousIdentity
}

// ActivationKind selects the Python environment activation.
type ActivationKind string

const (
	ActivationNone  ActivationKind = ""
	ActivationVenv  ActivationKind = "venv"
	ActivationConda ActivationKind = "conda"
)

// Activation records the exact Python environment of a session.
type Activation struct {
	Kind ActivationKind `json:"kind,omitempty"`
	// Venv is the VIRTUAL_ENV directory (ActivationVenv).
	Venv string `json:"venv,omitempty"`
	// Env is the CONDA_PREFIX directory and Executable the CONDA_EXE path (ActivationConda).
	Env        string `json:"env,omitempty"`
	Executable string `json:"executable,omitempty"`
}

// ActivationFromEnv derives the activation from a captured environment; Conda wins over venv.
func ActivationFromEnv(env map[string]string) Activation {
	if prefix, ok := env["CONDA_PREFIX"]; ok {
		return Activation{Kind: ActivationConda, Env: prefix, Executable: env["CONDA_EXE"]}
	}
	if venv, ok := env["VIRTUAL_ENV"]; ok {
		return Activation{Kind: ActivationVenv, Venv: venv}
	}
	return Activation{}
}

// ShellKind is the shell family of a saved session.
type ShellKind string

const (
	ShellBash       ShellKind = "bash"
	ShellZsh        ShellKind = "zsh"
	ShellFish       ShellKind = "fish"
	ShellPowerShell ShellKind = "powershell"
)

// SavedShell is the exact shell program a session was launched with.
type SavedShell struct {
	Program string    `json:"program"`
	Kind    ShellKind `json:"kind"`
}

// HideAfter is the inactivity window after which unpinned sessions leave the default list.
const HideAfter = 72 * time.Hour

// Session is one saved CLI agent session.
type Session struct {
	ID          string            `json:"id"`
	Title       string            `json:"title"`
	Provider    Provider          `json:"provider"`
	Shell       SavedShell        `json:"shell"`
	Environment map[string]string `json:"environment,omitempty"`
	Activation  Activation        `json:"activation"`
	Command     string            `json:"command"`
	// Identity is nil until the provider session is bound exactly.
	Identity *Identity `json:"identity,omitempty"`
	// ResumeCommand is the explicit resume override; empty uses the provider default.
	ResumeCommand string    `json:"resume_command,omitempty"`
	Pinned        bool      `json:"pinned,omitempty"`
	LastUsed      time.Time `json:"last_used"`
}

// Project groups sessions by host and directory.
type Project struct {
	ID          string    `json:"id"`
	Host        Host      `json:"host"`
	Directory   string    `json:"directory"`
	Pinned      bool      `json:"pinned,omitempty"`
	LastUsed    time.Time `json:"last_used"`
	ManualOrder bool      `json:"manual_order,omitempty"`
	Sessions    []Session `json:"sessions"`
}

// Catalog is the whole project/session catalog.
type Catalog struct {
	ManualOrder bool      `json:"manual_order,omitempty"`
	Projects    []Project `json:"projects"`
}

// Session returns the session with id, or nil.
func (c *Catalog) Session(id string) *Session {
	for p := range c.Projects {
		for s := range c.Projects[p].Sessions {
			if c.Projects[p].Sessions[s].ID == id {
				return &c.Projects[p].Sessions[s]
			}
		}
	}
	return nil
}

// Tool change parser limits.
const (
	MaxDiffBytes   = 64 << 10
	MaxPending     = 128
	MaxNestedEdits = 1024
)

// ToolChange is a successful edit claimed by a tool call. It is never merged
// with the Git working tree truth.
type ToolChange struct {
	Path      string `json:"path"`
	Diff      string `json:"diff"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Truncated bool   `json:"truncated,omitempty"`
}

// NewToolChange builds a change from a unified diff body. Counts cover the
// whole diff; a diff over MaxDiffBytes is cut at the last newline within the
// limit and marked Truncated. Empty paths and diffs without +/- lines yield ok == false.
func NewToolChange(path, diff string) (change ToolChange, ok bool) {
	if path == "" {
		return ToolChange{}, false
	}
	var additions, deletions int
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "+"):
			additions++
		case strings.HasPrefix(line, "-"):
			deletions++
		}
	}
	if additions+deletions == 0 {
		return ToolChange{}, false
	}
	truncated := len(diff) > MaxDiffBytes
	if truncated {
		diff = diff[:strings.LastIndexByte(diff[:MaxDiffBytes], '\n')+1]
	}
	return ToolChange{Path: path, Diff: diff, Additions: additions, Deletions: deletions, Truncated: truncated}, true
}

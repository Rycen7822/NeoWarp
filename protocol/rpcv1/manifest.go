package rpcv1

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// RuntimeKind identifies the execution runtime for a plugin manifest.
type RuntimeKind string

const (
	RuntimeNode RuntimeKind = "node"
)

// Valid reports whether r is a supported plugin runtime.
func (r RuntimeKind) Valid() bool {
	return r == RuntimeNode
}

// Capability names a host-mediated privilege declared in a plugin manifest
// .
type Capability string

const (
	CapWorkspaceRead  Capability = "workspace.read"
	CapWorkspaceWrite Capability = "workspace.write"
	CapRunnerExecute  Capability = "runner.execute"
	CapArtifactsWrite Capability = "artifacts.write"
	CapGitRead        Capability = "git.read"
	CapGitWrite       Capability = "git.write"
	CapNetwork        Capability = "network"
	CapBrowserVerify  Capability = "browser.verify"
	CapBotsRead       Capability = "bots.read"
	CapBotsDeliver    Capability = "bots.deliver"
)

// AllCapabilities returns the canonical ordered list of v1 capabilities.
func AllCapabilities() []Capability {
	return []Capability{
		CapWorkspaceRead,
		CapWorkspaceWrite,
		CapRunnerExecute,
		CapArtifactsWrite,
		CapGitRead,
		CapGitWrite,
		CapNetwork,
		CapBrowserVerify,
		CapBotsRead,
		CapBotsDeliver,
	}
}

// Valid reports whether c is a recognized v1 capability.
func (c Capability) Valid() bool {
	switch c {
	case CapWorkspaceRead, CapWorkspaceWrite, CapRunnerExecute,
		CapArtifactsWrite, CapGitRead, CapGitWrite,
		CapNetwork, CapBrowserVerify, CapBotsRead, CapBotsDeliver:
		return true
	}
	return false
}

// PluginState is the lifecycle state of a plugin process/instance.
type PluginState string

const (
	PluginInstalled PluginState = "installed"
	PluginStarting  PluginState = "starting"
	PluginActive    PluginState = "active"
	PluginDraining  PluginState = "draining"
	PluginStopped   PluginState = "stopped"
	PluginFailed    PluginState = "failed"
)

// AllPluginStates returns the canonical list of plugin lifecycle states.
func AllPluginStates() []PluginState {
	return []PluginState{
		PluginInstalled,
		PluginStarting,
		PluginActive,
		PluginDraining,
		PluginStopped,
		PluginFailed,
	}
}

// Valid reports whether s is a recognized plugin lifecycle state.
func (s PluginState) Valid() bool {
	switch s {
	case PluginInstalled, PluginStarting, PluginActive,
		PluginDraining, PluginStopped, PluginFailed:
		return true
	}
	return false
}

// CanTransitionPluginState reports whether moving a plugin from one lifecycle
// state to another is allowed:
// installed -> starting -> active -> draining -> stopped, with failure entry
// and bounded restart back through starting.
func CanTransitionPluginState(from, to PluginState) bool {
	switch from {
	case PluginInstalled:
		return to == PluginStarting
	case PluginStarting:
		return to == PluginActive || to == PluginFailed || to == PluginStopped
	case PluginActive:
		return to == PluginDraining || to == PluginFailed
	case PluginDraining:
		return to == PluginStopped || to == PluginFailed
	case PluginStopped:
		return to == PluginStarting
	case PluginFailed:
		return to == PluginStarting || to == PluginStopped
	}
	return false
}

// IsolationMode controls whether a plugin may share a lightweight Node process
// group or must run in a dedicated process.
type IsolationMode string

const (
	IsolationShared    IsolationMode = "shared"
	IsolationDedicated IsolationMode = "dedicated"
)

// LifecycleConfig controls process grouping and idle reclamation.
type LifecycleConfig struct {
	Group         string        `json:"group"`
	IdleTimeoutMs int           `json:"idleTimeoutMs"`
	Isolation     IsolationMode `json:"isolation,omitempty"`
}

// LimitsConfig bounds in-flight requests and queued RPC bytes for a plugin.
type LimitsConfig struct {
	ConcurrentRequests int `json:"concurrentRequests"`
	QueueBytes         int `json:"queueBytes"`
}

// Manifest is the static v1 plugin descriptor read at startup without launching
// Node.
type Manifest struct {
	ID           string          `json:"id"`
	Version      string          `json:"version"`
	APIVersion   string          `json:"apiVersion"`
	Runtime      RuntimeKind     `json:"runtime"`
	Entry        string          `json:"entry"`
	Activation   []string        `json:"activation"`
	Capabilities []Capability    `json:"capabilities"`
	Lifecycle    LifecycleConfig `json:"lifecycle"`
	Limits       LimitsConfig    `json:"limits"`
}

// ErrInvalidManifest is returned when a plugin manifest fails schema validation.
var ErrInvalidManifest = errors.New("rpcv1: invalid plugin manifest")

// Validate checks every field of m against the v1 manifest contract.
func (m Manifest) Validate() error {
	if strings.TrimSpace(m.ID) == "" {
		return fmt.Errorf("%w: id is required", ErrInvalidManifest)
	}
	if strings.TrimSpace(m.Version) == "" {
		return fmt.Errorf("%w: version is required", ErrInvalidManifest)
	}
	if m.APIVersion != APIVersion {
		return fmt.Errorf("%w: apiVersion=%q, want %q", ErrInvalidManifest, m.APIVersion, APIVersion)
	}
	if !m.Runtime.Valid() {
		return fmt.Errorf("%w: unsupported runtime %q", ErrInvalidManifest, m.Runtime)
	}
	if err := validateEntryPath(m.Entry); err != nil {
		return err
	}
	if len(m.Activation) > MaxActivationEvents {
		return fmt.Errorf("%w: activation count %d exceeds %d",
			ErrInvalidManifest, len(m.Activation), MaxActivationEvents)
	}
	for i, ev := range m.Activation {
		if strings.TrimSpace(ev) == "" {
			return fmt.Errorf("%w: activation[%d] is empty", ErrInvalidManifest, i)
		}
	}
	if len(m.Capabilities) > MaxCapabilities {
		return fmt.Errorf("%w: capability count %d exceeds %d",
			ErrInvalidManifest, len(m.Capabilities), MaxCapabilities)
	}
	seenCaps := make(map[Capability]struct{}, len(m.Capabilities))
	for _, capName := range m.Capabilities {
		if !capName.Valid() {
			return fmt.Errorf("%w: unknown capability %q", ErrInvalidManifest, capName)
		}
		if _, dup := seenCaps[capName]; dup {
			return fmt.Errorf("%w: duplicate capability %q", ErrInvalidManifest, capName)
		}
		seenCaps[capName] = struct{}{}
	}
	if strings.TrimSpace(m.Lifecycle.Group) == "" {
		return fmt.Errorf("%w: lifecycle.group is required", ErrInvalidManifest)
	}
	if m.Lifecycle.IdleTimeoutMs <= 0 {
		return fmt.Errorf("%w: lifecycle.idleTimeoutMs must be > 0", ErrInvalidManifest)
	}
	if m.Lifecycle.Isolation != "" &&
		m.Lifecycle.Isolation != IsolationShared &&
		m.Lifecycle.Isolation != IsolationDedicated {
		return fmt.Errorf("%w: invalid lifecycle.isolation %q", ErrInvalidManifest, m.Lifecycle.Isolation)
	}
	if m.Limits.ConcurrentRequests <= 0 || m.Limits.ConcurrentRequests > MaxConcurrentRequests {
		return fmt.Errorf("%w: limits.concurrentRequests=%d out of range [1,%d]",
			ErrInvalidManifest, m.Limits.ConcurrentRequests, MaxConcurrentRequests)
	}
	if m.Limits.QueueBytes <= 0 || m.Limits.QueueBytes > MaxQueueBytes {
		return fmt.Errorf("%w: limits.queueBytes=%d out of range [1,%d]",
			ErrInvalidManifest, m.Limits.QueueBytes, MaxQueueBytes)
	}
	return nil
}

// HasCapability reports whether m declares capName.
func (m Manifest) HasCapability(capName Capability) bool {
	for _, c := range m.Capabilities {
		if c == capName {
			return true
		}
	}
	return false
}

func validateEntryPath(entry string) error {
	trimmed := strings.TrimSpace(entry)
	if trimmed == "" {
		return fmt.Errorf("%w: entry is required", ErrInvalidManifest)
	}
	if strings.Contains(trimmed, `\`) {
		return fmt.Errorf("%w: entry %q must use forward slashes", ErrInvalidManifest, entry)
	}
	if strings.HasPrefix(trimmed, "/") {
		return fmt.Errorf("%w: entry %q must be relative", ErrInvalidManifest, entry)
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("%w: entry %q escapes plugin root", ErrInvalidManifest, entry)
	}
	return nil
}

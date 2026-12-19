package rpcv1

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

type RuntimeKind string

const (
	RuntimeNode RuntimeKind = "node"
)

func (r RuntimeKind) Valid() bool {
	return r == RuntimeNode
}

// Capability names a host-mediated privilege declared in a plugin manifest.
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

func (c Capability) Valid() bool {
	switch c {
	case CapWorkspaceRead, CapWorkspaceWrite, CapRunnerExecute,
		CapArtifactsWrite, CapGitRead, CapGitWrite,
		CapNetwork, CapBrowserVerify, CapBotsRead, CapBotsDeliver:
		return true
	}
	return false
}

type PluginState string

const (
	PluginInstalled PluginState = "installed"
	PluginStarting  PluginState = "starting"
	PluginActive    PluginState = "active"
	PluginDraining  PluginState = "draining"
	PluginStopped   PluginState = "stopped"
	PluginFailed    PluginState = "failed"
)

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

type LifecycleConfig struct {
	Group         string        `json:"group"`
	IdleTimeoutMs int           `json:"idleTimeoutMs"`
	Isolation     IsolationMode `json:"isolation,omitempty"`
}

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

var ErrInvalidManifest = errors.New("rpcv1: invalid plugin manifest")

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

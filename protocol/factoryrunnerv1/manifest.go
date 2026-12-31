// Package factoryrunnerv1 defines the frozen factoryrunner.v1 manifest and
// bidirectional JSON-RPC 2.0 wire contract for external sandbox runner plugins.
package factoryrunnerv1

// ProtocolVersion is the supported external sandbox runner plugin protocol version.
const ProtocolVersion = 1

// Supported external sandbox tier bounds (tiers 3 through 5).
const (
	MinSandboxTier = 3
	MaxSandboxTier = 5
)

// ValidSandboxTier reports whether tier lies within the external runner tier range 3..5.
func ValidSandboxTier(tier int) bool {
	return tier >= MinSandboxTier && tier <= MaxSandboxTier
}

// ConfigFieldType identifies the UI and validation type of a runner config field.
type ConfigFieldType string

const (
	ConfigFieldString ConfigFieldType = "string"
	ConfigFieldSecret ConfigFieldType = "secret"
	ConfigFieldEnum   ConfigFieldType = "enum"
	ConfigFieldNumber ConfigFieldType = "number"
	ConfigFieldBool   ConfigFieldType = "bool"
)

// Valid reports whether t is a recognized ConfigFieldType.
func (t ConfigFieldType) Valid() bool {
	switch t {
	case ConfigFieldString, ConfigFieldSecret, ConfigFieldEnum, ConfigFieldNumber, ConfigFieldBool:
		return true
	default:
		return false
	}
}

// ConfigField describes one declarative setting exposed by a runner plugin manifest.
type ConfigField struct {
	Key      string          `json:"key"`
	Type     ConfigFieldType `json:"type"`
	Enum     []string        `json:"enum,omitempty"`
	Required bool            `json:"required,omitempty"`
	Default  any             `json:"default,omitempty"`
	LabelKey string          `json:"label_key,omitempty"`
}

// Capabilities declares optional sandbox lifecycle features supported by a runner plugin.
type Capabilities struct {
	PauseResume   bool `json:"pause_resume,omitempty"`
	NetworkPolicy bool `json:"network_policy,omitempty"`
	SecretLookup  bool `json:"secret_lookup,omitempty"`
	Snapshot      bool `json:"snapshot,omitempty"`
}

// Manifest describes an external runner plugin loaded from plugins/factory-runners.d/*.json.
type Manifest struct {
	ProtocolVersion int               `json:"protocol_version"`
	ID              string            `json:"id"`
	DisplayName     string            `json:"display_name,omitempty"`
	SandboxTier     int               `json:"sandbox_tier"`
	Command         string            `json:"command"`
	Args            []string          `json:"args,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	Capabilities    Capabilities      `json:"capabilities,omitempty"`
	ConfigSchema    []ConfigField     `json:"config_schema,omitempty"`
	SourcePath      string            `json:"-"`
}

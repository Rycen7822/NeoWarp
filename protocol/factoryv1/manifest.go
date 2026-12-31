package factoryv1

// ConfigFieldType identifies the UI and validation type of a manifest config field.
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

// ConfigField describes one declarative setting rendered by host configuration UIs.
type ConfigField struct {
	Key      string          `json:"key"`
	Type     ConfigFieldType `json:"type"`
	Enum     []string        `json:"enum,omitempty"`
	Required bool            `json:"required,omitempty"`
	Default  any             `json:"default,omitempty"`
	LabelKey string          `json:"label_key,omitempty"`
}

// Capabilities declares feature groups supported by a factory plugin binary.
type Capabilities struct {
	Blueprints      bool `json:"blueprints,omitempty"`
	ControlPlane    bool `json:"control_plane,omitempty"`
	Approvals       bool `json:"approvals,omitempty"`
	ExternalRunners bool `json:"external_runners,omitempty"`
	Benchmarks      bool `json:"benchmarks,omitempty"`
	Backup          bool `json:"backup,omitempty"`
}

// BotMCPSpec declares the optional Bot-only stdio MCP server exposed by the factory plugin.
type BotMCPSpec struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
}

// Manifest describes a declarative factory plugin loaded from plugins/factory.d/*.json.
type Manifest struct {
	ProtocolVersion int               `json:"protocol_version"`
	ID              string            `json:"id"`
	DisplayName     string            `json:"display_name,omitempty"`
	Description     string            `json:"description,omitempty"`
	Command         string            `json:"command"`
	Args            []string          `json:"args,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	Capabilities    Capabilities      `json:"capabilities,omitempty"`
	ConfigSchema    []ConfigField     `json:"config_schema,omitempty"`
	BotMCP          *BotMCPSpec       `json:"bot_mcp,omitempty"`
	SkillDir        string            `json:"skill_dir,omitempty"`
	SourcePath      string            `json:"-"`
}

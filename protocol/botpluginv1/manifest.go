// Package botpluginv1 defines the platform-agnostic botplugin.v1 manifest and
// lifecycle contract for out-of-process Bot extension plugins under plugins/bots.d/.
package botpluginv1

// ProtocolVersion is the supported declarative Bot plugin protocol version.
const ProtocolVersion = 1

type ConfigFieldType string

const (
	ConfigFieldString ConfigFieldType = "string"
	ConfigFieldEnum   ConfigFieldType = "enum"
	ConfigFieldNumber ConfigFieldType = "number"
	ConfigFieldBool   ConfigFieldType = "bool"
)

func (t ConfigFieldType) Valid() bool {
	switch t {
	case ConfigFieldString, ConfigFieldEnum, ConfigFieldNumber, ConfigFieldBool:
		return true
	default:
		return false
	}
}

// ConfigField describes one declarative setting rendered generically by Settings UI.
type ConfigField struct {
	Key        string            `json:"key"`
	Type       ConfigFieldType   `json:"type"`
	Enum       []string          `json:"enum,omitempty"`
	EnumLabels map[string]string `json:"enum_labels,omitempty"`
	Required   bool              `json:"required,omitempty"`
	Default    any               `json:"default,omitempty"`
	Label      string            `json:"label,omitempty"`
	Desc       string            `json:"description,omitempty"`
}

// MCPSpec declares an optional stdio MCP server provided by an enabled Bot plugin.
type MCPSpec struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
}

// Manifest describes an external Bot extension plugin loaded from plugins/bots.d/*.json.
type Manifest struct {
	ProtocolVersion int               `json:"protocol_version"`
	ID              string            `json:"id"`
	DisplayName     string            `json:"display_name,omitempty"`
	Description     string            `json:"description,omitempty"`
	Command         string            `json:"command"`
	Args            []string          `json:"args,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	ConfigSchema    []ConfigField     `json:"config_schema,omitempty"`
	MCP             *MCPSpec          `json:"mcp,omitempty"`
	SkillDir        string            `json:"skill_dir,omitempty"`
	SourcePath      string            `json:"-"`
}

// StatusItem reports one generic target or subsystem row returned by a plugin.
type StatusItem struct {
	ID     string `json:"id"`
	Label  string `json:"label,omitempty"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	Error  string `json:"error,omitempty"`
}

// StatusResult is the generic JSON payload returned by `<plugin> status`.
type StatusResult struct {
	State   string       `json:"state"`
	Message string       `json:"message,omitempty"`
	Error   string       `json:"error,omitempty"`
	Items   []StatusItem `json:"items,omitempty"`
}

// ApplyResult is the generic JSON payload returned by `<plugin> apply`.
type ApplyResult struct {
	OK      bool         `json:"ok"`
	Enabled bool         `json:"enabled"`
	State   string       `json:"state"`
	Message string       `json:"message,omitempty"`
	Error   string       `json:"error,omitempty"`
	Items   []StatusItem `json:"items,omitempty"`
}

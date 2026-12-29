// Package channelv1 defines the platform-agnostic channel.v1 wire contract for
// out-of-process channel plugins, Surface IR snapshots, and JSON-RPC 2.0 payloads.
package channelv1

// ProtocolVersion is the supported stdio JSONL channel plugin protocol version.
const ProtocolVersion = 1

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

// Capabilities declares optional channel features supported by a channel plugin.
type Capabilities struct {
	RealtimeSurface bool `json:"realtime_surface,omitempty"`
	NativeChart     bool `json:"native_chart,omitempty"`
	StreamingChat   bool `json:"streaming_chat,omitempty"`
	ImageUpload     bool `json:"image_upload,omitempty"`
	ApprovalCard    bool `json:"approval_card,omitempty"`
}

// Limits declares rate and payload constraints respected by host scheduling.
type Limits struct {
	MinUpdateIntervalMs int `json:"min_update_interval_ms,omitempty"`
	MaxChartPoints      int `json:"max_chart_points,omitempty"`
	MaxChartsPerSurface int `json:"max_charts_per_surface,omitempty"`
	MaxTablesPerSurface int `json:"max_tables_per_surface,omitempty"`
}

// Manifest describes a declarative channel plugin loaded from plugins/channels.d/*.json.
type Manifest struct {
	ProtocolVersion int               `json:"protocol_version"`
	ID              string            `json:"id"`
	DisplayName     string            `json:"display_name,omitempty"`
	Command         string            `json:"command"`
	Args            []string          `json:"args,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	Capabilities    Capabilities      `json:"capabilities,omitempty"`
	Limits          Limits            `json:"limits,omitempty"`
	ConfigSchema    []ConfigField     `json:"config_schema,omitempty"`
	SourcePath      string            `json:"-"`
}

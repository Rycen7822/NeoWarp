// Package controlspec defines the single source of truth for NeoWarp's
// CLI and stateless loopback HTTP MCP control-plane operations, role presets,
// risk classifications, capability-gated discovery rendering, and idempotency
// receipt tracking.
package controlspec

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Preset identifies the caller role controlling which operations are exposed.
type Preset string

const (
	// PresetBot grants full ADE self-control and orchestration to NeoWarp Bots.
	PresetBot Preset = "bot"
	// PresetPlugin grants ADE self-control and declarative views to trusted plugins.
	PresetPlugin Preset = "plugin"
	// PresetOrchestrator grants the trimmed Bot-derived orchestration preset.
	PresetOrchestrator Preset = "orchestrator"
	// PresetChatAgent grants plugin-gated self-control to standard Chat agents.
	PresetChatAgent Preset = "chat-agent"
	// PresetTerminalCLI grants plugin-gated self-control to terminal CLI callers.
	PresetTerminalCLI Preset = "terminal-cli"
	// PresetExternal grants sub-toggle-gated self-control to local external clients.
	PresetExternal Preset = "external"
)

// Valid reports whether p is a recognized control-plane preset.
func (p Preset) Valid() bool {
	switch p {
	case PresetBot, PresetPlugin, PresetOrchestrator,
		PresetChatAgent, PresetTerminalCLI, PresetExternal:
		return true
	}
	return false
}

// IsBotOrPlugin reports whether p belongs to the privileged Bot/plugin group
// that remains available independent of the standard-agent self-control toggle.
func (p Preset) IsBotOrPlugin() bool {
	switch p {
	case PresetBot, PresetPlugin, PresetOrchestrator:
		return true
	}
	return false
}

// RiskLevel defines the 4-tier control-plane risk hierarchy (L0-L3).
type RiskLevel string

const (
	// RiskL0 covers silent read-only inspection and non-focusing previews/status.
	RiskL0 RiskLevel = "L0"
	// RiskL1 covers silent background mutations such as background panes or views.
	RiskL1 RiskLevel = "L1"
	// RiskL2 covers interactive or state-changing actions requiring confirmation.
	RiskL2 RiskLevel = "L2"
	// RiskL3 covers destructive or high-privilege actions requiring explicit approval.
	RiskL3 RiskLevel = "L3"
)

// Valid reports whether r is a recognized risk level.
func (r RiskLevel) Valid() bool {
	switch r {
	case RiskL0, RiskL1, RiskL2, RiskL3:
		return true
	}
	return false
}

// Rank returns the ordinal risk rank (0..3), or -1 for invalid values.
func (r RiskLevel) Rank() int {
	switch r {
	case RiskL0:
		return 0
	case RiskL1:
		return 1
	case RiskL2:
		return 2
	case RiskL3:
		return 3
	default:
		return -1
	}
}

// Operation describes a single control-plane action shared by CLI and MCP.
type Operation struct {
	Name              string         `json:"name"`
	Group             string         `json:"group"`
	CLIPath           []string       `json:"cli_path"`
	MCPName           string         `json:"mcp_name,omitempty"`
	Summary           string         `json:"summary"`
	InputSchema       map[string]any `json:"input_schema"`
	Risk              RiskLevel      `json:"risk"`
	RequiresConfirm   bool           `json:"requires_confirm"`
	ReadOnly          bool           `json:"read_only"`
	Destructive       bool           `json:"destructive"`
	Idempotent        bool           `json:"idempotent"`
	Presets           []Preset       `json:"presets"`
	CLIOnly           bool           `json:"cli_only,omitempty"`
	CrossProjectGuard bool           `json:"cross_project_guard"`
}

// AllowsPreset reports whether op is exposed to preset.
func (op Operation) AllowsPreset(preset Preset) bool {
	return slices.Contains(op.Presets, preset)
}

// EffectiveRequiresConfirm returns true when op requires confirmation by
// default or when the caller explicitly requests focus escalation.
func (op Operation) EffectiveRequiresConfirm(args map[string]any) bool {
	if op.RequiresConfirm {
		return true
	}
	if focus, ok := args["focus"].(bool); ok && focus {
		return true
	}
	return false
}

// Capabilities describes live host features and caller identity used to filter
// machine-readable agent context and Markdown skill guides.
type Capabilities struct {
	Version                  string `json:"version,omitempty"`
	Preset                   Preset `json:"preset"`
	BotsEnabled              bool   `json:"bots_enabled"`
	SelfControlPluginEnabled bool   `json:"self_control_plugin_enabled"`
	ExternalClientsEnabled   bool   `json:"external_clients_enabled"`
	DesktopAttached          bool   `json:"desktop_attached"`
	WSLBridgeEnabled         bool   `json:"wsl_bridge_enabled"`
	BrowserEnabled           bool   `json:"browser_enabled"`
	ProjectID                string `json:"project_id,omitempty"`
	WorkspaceID              string `json:"workspace_id,omitempty"`
	SessionID                string `json:"session_id,omitempty"`
}

// EffectivePreset returns caps.Preset or PresetTerminalCLI when unset.
func (caps Capabilities) EffectivePreset() Preset {
	if caps.Preset == "" {
		return PresetTerminalCLI
	}
	return caps.Preset
}

// ControlEnabled reports whether live policy permits control-plane operations
// for caps.EffectivePreset().
func (caps Capabilities) ControlEnabled() bool {
	switch caps.EffectivePreset() {
	case PresetBot, PresetOrchestrator:
		return caps.BotsEnabled
	case PresetPlugin:
		return caps.BotsEnabled || caps.SelfControlPluginEnabled
	case PresetChatAgent, PresetTerminalCLI:
		return caps.SelfControlPluginEnabled
	case PresetExternal:
		return caps.SelfControlPluginEnabled && caps.ExternalClientsEnabled
	default:
		return false
	}
}

// Catalog returns a deep copy of all registered control-plane operations.
func Catalog() []Operation {
	out := make([]Operation, len(catalogEntries))
	for i, op := range catalogEntries {
		out[i] = cloneOperation(op)
	}
	return out
}

// LookupByName finds an operation by its canonical dot-separated name.
func LookupByName(name string) (Operation, bool) {
	idx, ok := nameIndex[strings.TrimSpace(name)]
	if !ok {
		return Operation{}, false
	}
	return cloneOperation(catalogEntries[idx]), true
}

// LookupByMCP finds a non-CLI-only operation by its MCP tool name.
func LookupByMCP(mcpName string) (Operation, bool) {
	idx, ok := mcpIndex[strings.TrimSpace(mcpName)]
	if !ok {
		return Operation{}, false
	}
	return cloneOperation(catalogEntries[idx]), true
}

// LookupByCLI finds an operation by its exact CLI command path segments.
func LookupByCLI(path []string) (Operation, bool) {
	key := cliPathKey(path)
	if key == "" {
		return Operation{}, false
	}
	idx, ok := cliIndex[key]
	if !ok {
		return Operation{}, false
	}
	return cloneOperation(catalogEntries[idx]), true
}

// OperationsForPreset returns all catalog operations exposed to preset.
func OperationsForPreset(preset Preset) []Operation {
	if !preset.Valid() {
		return nil
	}
	var out []Operation
	for _, op := range catalogEntries {
		if op.AllowsPreset(preset) {
			out = append(out, cloneOperation(op))
		}
	}
	return out
}

// VerifyParity validates catalog uniqueness, schema integrity, 1:1 CLI<->MCP
// parity for non-CLIOnly entries, S3 browser exclusion, and D5 role isolation.
func VerifyParity() error {
	return verifyCatalog(catalogEntries)
}

func verifyCatalog(ops []Operation) error {
	if len(ops) == 0 {
		return errors.New("controlspec: catalog is empty")
	}
	seenName := make(map[string]struct{}, len(ops))
	seenMCP := make(map[string]struct{}, len(ops))
	seenCLI := make(map[string]struct{}, len(ops))

	for _, op := range ops {
		if strings.TrimSpace(op.Name) == "" {
			return errors.New("controlspec: operation name is empty")
		}
		if strings.HasPrefix(op.Name, "browser.") || op.Group == "browser" {
			return fmt.Errorf("controlspec: browser operation %q is deferred and forbidden", op.Name)
		}
		if _, dup := seenName[op.Name]; dup {
			return fmt.Errorf("controlspec: duplicate operation name %q", op.Name)
		}
		seenName[op.Name] = struct{}{}

		if strings.TrimSpace(op.Group) == "" {
			return fmt.Errorf("controlspec: operation %q has empty group", op.Name)
		}
		if strings.TrimSpace(op.Summary) == "" {
			return fmt.Errorf("controlspec: operation %q has empty summary", op.Name)
		}
		if !op.Risk.Valid() {
			return fmt.Errorf("controlspec: operation %q has invalid risk %q", op.Name, op.Risk)
		}
		if len(op.CLIPath) == 0 {
			return fmt.Errorf("controlspec: operation %q has empty cli_path", op.Name)
		}
		for _, seg := range op.CLIPath {
			if seg == "" || strings.ContainsAny(seg, " \t\r\n") {
				return fmt.Errorf("controlspec: operation %q has invalid cli_path segment %q", op.Name, seg)
			}
		}
		cliKey := cliPathKey(op.CLIPath)
		if _, dup := seenCLI[cliKey]; dup {
			return fmt.Errorf("controlspec: duplicate cli_path %q", cliKey)
		}
		seenCLI[cliKey] = struct{}{}

		if op.CLIOnly {
			if op.MCPName != "" {
				return fmt.Errorf("controlspec: cli-only operation %q must not define mcp_name", op.Name)
			}
		} else {
			wantMCP := "neowarp_" + strings.ReplaceAll(op.Name, ".", "_")
			if op.MCPName != wantMCP {
				return fmt.Errorf("controlspec: operation %q mcp_name=%q want %q", op.Name, op.MCPName, wantMCP)
			}
			if _, dup := seenMCP[op.MCPName]; dup {
				return fmt.Errorf("controlspec: duplicate mcp_name %q", op.MCPName)
			}
			seenMCP[op.MCPName] = struct{}{}
		}

		if err := validateInputSchema(op.Name, op.InputSchema); err != nil {
			return err
		}
		if err := validateOperationPresets(op); err != nil {
			return err
		}
	}

	for _, restricted := range []Preset{PresetChatAgent, PresetTerminalCLI} {
		for _, op := range ops {
			if !op.AllowsPreset(restricted) {
				continue
			}
			if strings.HasPrefix(op.Name, "view.") || strings.HasPrefix(op.Name, "bot.orchestration.") {
				return fmt.Errorf("controlspec: preset %q must not expose %q", restricted, op.Name)
			}
		}
	}
	return nil
}

func validateInputSchema(opName string, schema map[string]any) error {
	if schema == nil {
		return fmt.Errorf("controlspec: operation %q has nil input_schema", opName)
	}
	if typ, _ := schema["type"].(string); typ != "object" {
		return fmt.Errorf("controlspec: operation %q input_schema type must be object", opName)
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("controlspec: operation %q input_schema must define properties map", opName)
	}
	if _, forbidden := props["cross_project_approved"]; forbidden {
		return fmt.Errorf("controlspec: operation %q must not expose client-controlled cross_project_approved", opName)
	}
	if reqRaw, hasReq := schema["required"]; hasReq {
		reqs, ok := reqRaw.([]string)
		if !ok {
			return fmt.Errorf("controlspec: operation %q required must be []string", opName)
		}
		for _, field := range reqs {
			if _, exists := props[field]; !exists {
				return fmt.Errorf("controlspec: operation %q required field %q missing from properties", opName, field)
			}
		}
	}
	if _, err := json.Marshal(schema); err != nil {
		return fmt.Errorf("controlspec: operation %q input_schema marshal failed: %w", opName, err)
	}
	return nil
}

func validateOperationPresets(op Operation) error {
	if len(op.Presets) == 0 {
		return fmt.Errorf("controlspec: operation %q has no presets", op.Name)
	}
	seen := make(map[Preset]struct{}, len(op.Presets))
	for _, p := range op.Presets {
		if !p.Valid() {
			return fmt.Errorf("controlspec: operation %q has invalid preset %q", op.Name, p)
		}
		if _, dup := seen[p]; dup {
			return fmt.Errorf("controlspec: operation %q has duplicate preset %q", op.Name, p)
		}
		seen[p] = struct{}{}

		if strings.HasPrefix(op.Name, "view.") || op.Group == "view" {
			if p != PresetBot && p != PresetPlugin {
				return fmt.Errorf("controlspec: D5 violation: %q must only allow bot/plugin, got %q", op.Name, p)
			}
		}
		if strings.HasPrefix(op.Name, "bot.orchestration.") {
			if p != PresetBot && p != PresetOrchestrator {
				return fmt.Errorf("controlspec: %q must only allow bot/orchestrator, got %q", op.Name, p)
			}
		}
	}
	return nil
}

func cliPathKey(path []string) string {
	if len(path) == 0 {
		return ""
	}
	parts := make([]string, len(path))
	for i, seg := range path {
		trimmed := strings.TrimSpace(seg)
		if trimmed == "" {
			return ""
		}
		parts[i] = trimmed
	}
	return strings.Join(parts, "\x00")
}

func cloneOperation(op Operation) Operation {
	cp := op
	if op.CLIPath != nil {
		cp.CLIPath = slices.Clone(op.CLIPath)
	}
	if op.Presets != nil {
		cp.Presets = slices.Clone(op.Presets)
	}
	if op.InputSchema != nil {
		cp.InputSchema = cloneMap(op.InputSchema)
	}
	return cp
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = cloneValue(v)
	}
	return out
}

func cloneValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return cloneMap(typed)
	case []string:
		return slices.Clone(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = cloneValue(item)
		}
		return out
	default:
		return typed
	}
}

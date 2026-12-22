package controlspec

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	// DefaultSkillTopic is the canonical full ADE control-plane skill topic.
	DefaultSkillTopic = "neowarp-ade"
	// PluginDisabledNotice explains how to enable standard-agent self-control.
	PluginDisabledNotice = "Agent Self-Control plugin is disabled. Enable it in Settings -> ADE & Plugins to grant access."
)

var (
	// ErrInvalidPreset indicates an unrecognized preset value.
	ErrInvalidPreset = errors.New("controlspec: invalid preset")
	// ErrUnknownSkillTopic indicates a requested skill guide topic is unavailable.
	ErrUnknownSkillTopic = errors.New("controlspec: unknown or disabled skill topic")
)

// AgentContextDocument is the machine-readable schema payload returned by
// RenderAgentContext.
type AgentContextDocument struct {
	SchemaVersion        string       `json:"schema_version"`
	Version              string       `json:"version,omitempty"`
	Preset               Preset       `json:"preset"`
	SelfControlAvailable bool         `json:"self_control_available"`
	DesktopAttached      bool         `json:"desktop_attached"`
	WSLBridgeEnabled     bool         `json:"wsl_bridge_enabled"`
	Notice               string       `json:"notice,omitempty"`
	Operations           []Operation  `json:"operations"`
	Capabilities         Capabilities `json:"capabilities"`
}

// RenderAgentContext renders a machine-readable JSON document describing the
// operations permitted under live host capabilities and caller preset.
func RenderAgentContext(caps Capabilities) ([]byte, error) {
	preset := caps.EffectivePreset()
	if !preset.Valid() {
		return nil, fmt.Errorf("%w: %q", ErrInvalidPreset, preset)
	}
	effectiveCaps := caps
	effectiveCaps.Preset = preset
	effectiveCaps.BrowserEnabled = false

	controlEnabled := effectiveCaps.ControlEnabled()
	ops := visibleOperations(preset, controlEnabled)

	doc := AgentContextDocument{
		SchemaVersion:        "1",
		Version:              effectiveCaps.Version,
		Preset:               preset,
		SelfControlAvailable: controlEnabled,
		DesktopAttached:      effectiveCaps.DesktopAttached,
		WSLBridgeEnabled:     effectiveCaps.WSLBridgeEnabled,
		Operations:           ops,
		Capabilities:         effectiveCaps,
	}
	if !controlEnabled {
		doc.Notice = PluginDisabledNotice
	}
	return json.MarshalIndent(doc, "", "  ")
}

// AvailableSkillTopics returns the capability-gated list of skill topics
// accessible under caps.
func AvailableSkillTopics(caps Capabilities) []string {
	preset := caps.EffectivePreset()
	if !preset.Valid() {
		return nil
	}
	topics := []string{DefaultSkillTopic}
	if !caps.ControlEnabled() {
		return topics
	}
	topics = append(topics, "terminal", "files", "ui")
	if preset == PresetBot || preset == PresetPlugin {
		topics = append(topics, "views")
	}
	if preset == PresetBot || preset == PresetOrchestrator {
		topics = append(topics, "orchestration")
	}
	if caps.WSLBridgeEnabled {
		topics = append(topics, "wsl")
	}
	return topics
}

// RenderSkillGuide renders a capability-gated Markdown guide for topic.
// Disabled features (such as browser automation or self-control when off) are
// omitted so agents never see unavailable tools.
func RenderSkillGuide(topic string, caps Capabilities) (string, error) {
	preset := caps.EffectivePreset()
	if !preset.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidPreset, preset)
	}
	normTopic := strings.ToLower(strings.TrimSpace(topic))
	if normTopic == "" {
		normTopic = DefaultSkillTopic
	}
	if normTopic == "browser" || strings.HasPrefix(normTopic, "browser.") {
		return "", fmt.Errorf("%w: %q", ErrUnknownSkillTopic, topic)
	}

	controlEnabled := caps.ControlEnabled()
	switch normTopic {
	case DefaultSkillTopic:
		return renderMainGuide(preset, caps, controlEnabled), nil
	case "terminal":
		if !controlEnabled {
			return "", fmt.Errorf("%w: %q", ErrUnknownSkillTopic, topic)
		}
		return renderGroupGuide("NeoWarp Terminal & Tab Control", preset, []string{"terminal", "tab"}), nil
	case "files":
		if !controlEnabled {
			return "", fmt.Errorf("%w: %q", ErrUnknownSkillTopic, topic)
		}
		return renderGroupGuide("NeoWarp File Preview & Diff Control", preset, []string{"file"}), nil
	case "ui":
		if !controlEnabled {
			return "", fmt.Errorf("%w: %q", ErrUnknownSkillTopic, topic)
		}
		return renderGroupGuide("NeoWarp Non-Focusing UI Telemetry", preset, []string{"ui"}), nil
	case "views":
		if !controlEnabled || (preset != PresetBot && preset != PresetPlugin) {
			return "", fmt.Errorf("%w: %q", ErrUnknownSkillTopic, topic)
		}
		return renderGroupGuide("NeoWarp Declarative Right-Pane Views", preset, []string{"view"}), nil
	case "orchestration":
		if !controlEnabled || (preset != PresetBot && preset != PresetOrchestrator) {
			return "", fmt.Errorf("%w: %q", ErrUnknownSkillTopic, topic)
		}
		return renderGroupGuide("NeoWarp Bot Orchestration", preset, []string{"bot.orchestration"}), nil
	case "wsl":
		if !controlEnabled || !caps.WSLBridgeEnabled {
			return "", fmt.Errorf("%w: %q", ErrUnknownSkillTopic, topic)
		}
		return renderWSLGuide(), nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownSkillTopic, topic)
	}
}

func visibleOperations(preset Preset, controlEnabled bool) []Operation {
	all := OperationsForPreset(preset)
	if controlEnabled {
		return all
	}
	var out []Operation
	for _, op := range all {
		if op.CLIOnly {
			out = append(out, op)
		}
	}
	return out
}

func renderMainGuide(preset Preset, caps Capabilities, controlEnabled bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# NeoWarp ADE Control Guide (%s)\n\n", preset)
	if !controlEnabled {
		b.WriteString("Self-control operations are currently disabled for this caller.\n\n")
		b.WriteString(PluginDisabledNotice + "\n\n")
		b.WriteString("## Available Maintenance Commands\n\n")
		writeOpsMarkdown(&b, visibleOperations(preset, false))
		return b.String()
	}

	b.WriteString("## Guardrails\n\n")
	b.WriteString("- Background-first: file previews, diffs, tabs, and splits run without stealing focus unless `--focus` is confirmed.\n")
	b.WriteString("- Project scope isolation: operations target your bound project/workspace; cross-project targets require explicit approval.\n")
	b.WriteString("- Anti-recursion: sending messages to your own session is forbidden.\n")
	b.WriteString("- Idempotency: pass `client_mutation_id` on mutating calls so retries safely replay receipts.\n")
	if !caps.DesktopAttached {
		b.WriteString("- Desktop shell is currently detached; UI actions will report renderer unavailable until attached.\n")
	}
	b.WriteString("\n")

	if caps.WSLBridgeEnabled {
		b.WriteString("## WSL2 Bridge\n\n")
		b.WriteString("Use the local WSL Unix socket for CLI commands or the loopback `/ade/mcp` endpoint without opening host firewall ports.\n\n")
	}

	b.WriteString("## Available Operations\n\n")
	writeOpsMarkdown(&b, visibleOperations(preset, true))
	return b.String()
}

func renderGroupGuide(title string, preset Preset, groups []string) string {
	groupSet := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		groupSet[g] = struct{}{}
	}
	var ops []Operation
	for _, op := range OperationsForPreset(preset) {
		if _, ok := groupSet[op.Group]; ok {
			ops = append(ops, op)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", title)
	writeOpsMarkdown(&b, ops)
	return b.String()
}

func renderWSLGuide() string {
	var b strings.Builder
	b.WriteString("# NeoWarp WSL2 Bridge Guide\n\n")
	b.WriteString("- CLI calls route over the guest `0600` Unix socket to the host `neowarpd` via stdio framing.\n")
	b.WriteString("- MCP calls route over guest loopback `/ade/mcp` with the session Bearer token and no `Origin` header.\n")
	b.WriteString("- Cross-project path boundaries are enforced identically to native host callers.\n")
	return b.String()
}

func writeOpsMarkdown(b *strings.Builder, ops []Operation) {
	for _, op := range ops {
		cliCmd := "neowarpd " + strings.Join(op.CLIPath, " ")
		if op.CLIOnly {
			fmt.Fprintf(b, "- `%s` (CLI: `%s`, risk: `%s`): %s\n", op.Name, cliCmd, op.Risk, op.Summary)
			continue
		}
		confirmTag := ""
		if op.RequiresConfirm {
			confirmTag = ", confirm"
		}
		fmt.Fprintf(
			b,
			"- `%s` (CLI: `%s`, MCP: `%s`, risk: `%s`%s): %s\n",
			op.Name, cliCmd, op.MCPName, op.Risk, confirmTag, op.Summary,
		)
	}
}

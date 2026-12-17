// Package acp implements NeoWarp's pure-Go Agent Client Protocol (ACP)
// JSON-RPC 2.0 adapter, declarative 22-CLI launch registry, and full
// Antigravity (agy) dialect.
package acp

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
)

// ModelDiscoveryMode specifies how an ACP CLI exposes its available models.
type ModelDiscoveryMode string

const (
	ModelDiscoverySession     ModelDiscoveryMode = "session"
	ModelDiscoveryInitialize  ModelDiscoveryMode = "initialize"
	ModelDiscoveryCommand     ModelDiscoveryMode = "command"
	ModelDiscoveryUnavailable ModelDiscoveryMode = "unavailable"
)

// LaunchSpec declaratively defines how an ACP CLI is launched and adapted.
type LaunchSpec struct {
	Agent                  string
	Command                string
	BaseArgs               []string
	FullAccessFlag         string
	AddDirFlag             string
	MinVersion             string
	Env                    map[string]string
	ClientCapabilities     map[string]any
	PermissionValues       map[adapters.PermissionMode]string
	FullAccessAnswersReqs  bool
	PromptSteers           bool
	CompactionUsageIsStale bool
	WithheldCommands       []string
	ModelDiscovery         ModelDiscoveryMode
	ModelListingArgs       []string
	SupportsResumeMethod   bool
	PrivateTempDir         bool
}

var registrySpecs = []LaunchSpec{
	{
		Agent:          "antigravity",
		Command:        "agy",
		BaseArgs:       []string{"acp"},
		FullAccessFlag: AgySkipPermissionsFlag,
		AddDirFlag:     "--add-dir",
		MinVersion:     AntigravityMinVersion,
		Env:            map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true"},
		ClientCapabilities: map[string]any{
			"elicitation": map[string]any{"form": map[string]any{}},
		},
		PermissionValues: map[adapters.PermissionMode]string{
			adapters.PermissionAsk:         "default",
			adapters.PermissionAcceptEdits: "accept-edits",
			adapters.PermissionAuto:        "auto",
			adapters.PermissionFullAccess:  "default",
		},
		FullAccessAnswersReqs:  true,
		PromptSteers:           true,
		CompactionUsageIsStale: true,
		WithheldCommands:       []string{"logout"},
		ModelDiscovery:         ModelDiscoverySession,
		SupportsResumeMethod:   true,
		PrivateTempDir:         true,
	},
	{
		Agent:          "grok",
		Command:        "grok",
		BaseArgs:       []string{"agent", "stdio"},
		FullAccessFlag: "--always-approve",
		ModelDiscovery: ModelDiscoveryInitialize,
	},
	{
		Agent:                 "opencode",
		Command:               "opencode",
		BaseArgs:              []string{"acp"},
		Env:                   map[string]string{"OPENCODE_CLIENT": "acp", "OPENCODE_ENABLE_QUESTION_TOOL": "false"},
		FullAccessAnswersReqs: true,
		ModelDiscovery:        ModelDiscoveryCommand,
		ModelListingArgs:      []string{"models", "--verbose"},
	},
	{
		Agent:                 "opencode2",
		Command:               "opencode2",
		BaseArgs:              []string{"acp"},
		Env:                   map[string]string{"OPENCODE_CLIENT": "acp", "OPENCODE_ENABLE_QUESTION_TOOL": "false"},
		FullAccessAnswersReqs: true,
		ModelDiscovery:        ModelDiscoverySession,
	},
	{
		Agent:                 "omp",
		Command:               "omp",
		BaseArgs:              []string{"acp"},
		MinVersion:            "17.0.5",
		Env:                   map[string]string{"PI_NO_PTY": "1"},
		FullAccessAnswersReqs: true,
		ModelDiscovery:        ModelDiscoverySession,
	},
	{Agent: "copilot", Command: "copilot", BaseArgs: []string{"--acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "kimi", Command: "kimi", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "cursor", Command: "cursor-agent", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "hermes", Command: "hermes", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "kiro", Command: "kiro-cli", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "goose", Command: "goose", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "auggie", Command: "auggie", BaseArgs: []string{"--acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "kilo", Command: "kilo", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "mimo", Command: "mimo", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "gemini", Command: "gemini", BaseArgs: []string{"--experimental-acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "droid", Command: "droid", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "qwen-code", Command: "qwen", BaseArgs: []string{"--acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "cline", Command: "cline", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "devin", Command: "devin", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "codebuddy", Command: "codebuddy", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "dsh", Command: "dsh", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
	{Agent: "qoder-cn", Command: "qodercli", BaseArgs: []string{"acp"}, ModelDiscovery: ModelDiscoverySession},
}

// AllSpecs returns a copy of the 22 declarative ACP CLI launch specifications.
func AllSpecs() []LaunchSpec {
	out := make([]LaunchSpec, len(registrySpecs))
	copy(out, registrySpecs)
	return out
}

// LookupSpec looks up a declarative ACP launch specification by agent name.
func LookupSpec(agent string) (LaunchSpec, bool) {
	needle := strings.ToLower(strings.TrimSpace(agent))
	if needle == "agy" {
		needle = "antigravity"
	}
	for _, spec := range registrySpecs {
		if spec.Agent == needle {
			return spec, true
		}
	}
	return LaunchSpec{}, false
}

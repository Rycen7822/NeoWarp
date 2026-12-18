// Package acp implements NeoWarp's pure-Go Agent Client Protocol (ACP)
// JSON-RPC 2.0 adapter, declarative 22-CLI launch registry, per-CLI standing
// instruction delivery, and full Antigravity (agy) dialect.
package acp

import (
	"errors"
	"fmt"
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

// LaunchSpec declaratively defines how an ACP CLI is launched, configured, and adapted.
type LaunchSpec struct {
	Agent                  string
	Command                string
	BaseArgs               []string
	FullAccessFlag         string
	FullAccessBeforeArg    string
	AddDirFlag             string
	MinVersion             string
	AccountHomeEnv         string
	Env                    map[string]string
	ScrubEnv               []string
	ClientCapabilities     map[string]any
	PermissionValues       map[adapters.PermissionMode]string
	FullAccessAnswersReqs  bool
	PromptSteers           bool
	LaunchesWithModel      bool
	Compaction             bool
	CompactionInstructions bool
	CompactionUsageIsStale bool
	HistoryCatchUp         string
	AuthMethods            []string
	WithheldCommands       []string
	ModelDiscovery         ModelDiscoveryMode
	ModelListingArgs       []string
	ModelUnavailableReason string
	Instructions           InstructionSpec
	IgnoreTerminalCommand  bool
	AbsoluteMCPCommands    bool
	BotToolsUnsupported    bool
	KeepsEverySession      bool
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
		AccountHomeEnv: "GEMINI_DIR",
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
		Compaction:             true,
		CompactionUsageIsStale: true,
		WithheldCommands:       []string{"logout"},
		ModelDiscovery:         ModelDiscoverySession,
		Instructions: InstructionSpec{
			Strategy:        InstructionSessionMeta,
			EachStart:       false,
			Target:          "antigravity.systemPrompt.append",
			RequiresInitCap: true,
		},
		SupportsResumeMethod: true,
		PrivateTempDir:       true,
	},
	{
		Agent:               "grok",
		Command:             "grok",
		BaseArgs:            []string{"agent", "stdio"},
		FullAccessFlag:      "--always-approve",
		FullAccessBeforeArg: "stdio",
		AccountHomeEnv:      "GROK_HOME",
		HistoryCatchUp:      "prompt-id",
		AuthMethods:         []string{"xai.api_key", "cached_token"},
		Compaction:          true,
		ModelDiscovery:      ModelDiscoveryInitialize,
		Instructions: InstructionSpec{
			Strategy:  InstructionSessionMeta,
			EachStart: false,
			Target:    "rules",
		},
	},
	{
		Agent:                 "opencode",
		Command:               "opencode",
		BaseArgs:              []string{"acp"},
		AccountHomeEnv:        "XDG_DATA_HOME",
		Env:                   map[string]string{"OPENCODE_CLIENT": "acp", "OPENCODE_ENABLE_QUESTION_TOOL": "false"},
		FullAccessAnswersReqs: true,
		HistoryCatchUp:        "user-message-id",
		Compaction:            true,
		ModelDiscovery:        ModelDiscoveryCommand,
		ModelListingArgs:      []string{"models", "--verbose"},
		Instructions: InstructionSpec{
			Strategy:  InstructionInlineConfigEnv,
			EachStart: true,
			Target:    "OPENCODE_CONFIG_CONTENT",
		},
	},
	{
		Agent:                 "opencode2",
		Command:               "opencode2",
		BaseArgs:              []string{"acp"},
		AccountHomeEnv:        "XDG_DATA_HOME",
		Env:                   map[string]string{"OPENCODE_CLIENT": "acp", "OPENCODE_ENABLE_QUESTION_TOOL": "false"},
		FullAccessAnswersReqs: true,
		HistoryCatchUp:        "user-message-id",
		Compaction:            true,
		ModelDiscovery:        ModelDiscoverySession,
		Instructions: InstructionSpec{
			Strategy:  InstructionInlineConfigEnv,
			EachStart: true,
			Target:    "OPENCODE_CONFIG_CONTENT",
		},
	},
	{
		Agent:                  "omp",
		Command:                "omp",
		BaseArgs:               []string{"acp"},
		MinVersion:             "17.0.5",
		AccountHomeEnv:         "PI_CODING_AGENT_DIR",
		Env:                    map[string]string{"PI_NO_PTY": "1"},
		FullAccessAnswersReqs:  true,
		LaunchesWithModel:      true,
		Compaction:             true,
		CompactionInstructions: true,
		ModelDiscovery:         ModelDiscoverySession,
		Instructions: InstructionSpec{
			Strategy:  InstructionArgFileEq,
			EachStart: true,
			Target:    "--append-system-prompt",
		},
	},
	{
		Agent:          "copilot",
		Command:        "copilot",
		BaseArgs:       []string{"--acp"},
		AddDirFlag:     "--add-dir",
		MinVersion:     "1.0.88",
		AccountHomeEnv: "COPILOT_HOME",
		ScrubEnv:       []string{"COPILOT_ALLOW_ALL", "COPILOT_ASSISTED_APPROVAL"},
		PermissionValues: map[adapters.PermissionMode]string{
			adapters.PermissionAsk:        "off",
			adapters.PermissionAuto:       "auto",
			adapters.PermissionFullAccess: "on",
		},
		FullAccessAnswersReqs:  true,
		Compaction:             true,
		CompactionInstructions: true,
		KeepsEverySession:      true,
		PrivateTempDir:         true,
		ModelDiscovery:         ModelDiscoverySession,
		Instructions: InstructionSpec{
			Strategy:  InstructionEnvDirFile,
			EachStart: true,
			Target:    "COPILOT_CUSTOM_INSTRUCTIONS_DIRS",
		},
	},
	{
		Agent:          "kimi",
		Command:        "kimi",
		BaseArgs:       []string{"acp"},
		MinVersion:     "2.5.0",
		AccountHomeEnv: "KIMI_CODE_HOME",
		Env:            map[string]string{"KIMI_CODE_NO_AUTO_UPDATE": "1"},
		PermissionValues: map[adapters.PermissionMode]string{
			adapters.PermissionAsk:        "default",
			adapters.PermissionAuto:       "yolo",
			adapters.PermissionFullAccess: "auto",
		},
		Compaction:             true,
		CompactionInstructions: true,
		ModelDiscovery:         ModelDiscoverySession,
		Instructions: InstructionSpec{
			Strategy:  InstructionWorkspaceFile,
			EachStart: false,
			Target:    ".kimi-code/AGENTS.md",
		},
	},
	{
		Agent:                 "cursor",
		Command:               "cursor-agent",
		BaseArgs:              []string{"--disable-auto-update", "acp"},
		AccountHomeEnv:        "CURSOR_CONFIG_DIR",
		FullAccessAnswersReqs: true,
		KeepsEverySession:     true,
		ModelDiscovery:        ModelDiscoveryInitialize,
		Instructions: InstructionSpec{
			Strategy:  InstructionAroundSessionOpen,
			EachStart: true,
			Target:    ".cursor/rules/neowarp-opening.mdc",
		},
	},
	{
		Agent:          "hermes",
		Command:        "hermes",
		BaseArgs:       []string{"acp"},
		MinVersion:     "0.23.0",
		AccountHomeEnv: "HERMES_HOME",
		PermissionValues: map[adapters.PermissionMode]string{
			adapters.PermissionAsk:         "ask",
			adapters.PermissionAcceptEdits: "workspace_session",
			adapters.PermissionFullAccess:  "session",
		},
		FullAccessAnswersReqs:  true,
		Compaction:             true,
		CompactionInstructions: true,
		KeepsEverySession:      true,
		PrivateTempDir:         true,
		ModelDiscovery:         ModelDiscoverySession,
		Instructions: InstructionSpec{
			Strategy:  InstructionWorkspaceFile,
			EachStart: false,
			Target:    ".hermes.md",
		},
	},
	{
		Agent:                 "kiro",
		Command:               "kiro-cli",
		BaseArgs:              []string{"acp", "--agent-engine", "v3", "--auth-method", "cli"},
		MinVersion:            "3.1.0",
		AccountHomeEnv:        "KIRO_HOME",
		FullAccessAnswersReqs: true,
		IgnoreTerminalCommand: true,
		ModelDiscovery:        ModelDiscoveryCommand,
		ModelListingArgs:      []string{"chat", "--list-models", "--format", "json"},
		Instructions: InstructionSpec{
			Strategy:  InstructionSessionMeta,
			EachStart: false,
			Target:    "kiro.steering",
		},
	},
	{
		Agent:          "goose",
		Command:        "goose",
		BaseArgs:       []string{"acp"},
		MinVersion:     "1.42.0",
		AccountHomeEnv: "GOOSE_PATH_ROOT",
		PermissionValues: map[adapters.PermissionMode]string{
			adapters.PermissionAsk:        "approve",
			adapters.PermissionAuto:       "smart_approve",
			adapters.PermissionFullAccess: "auto",
		},
		Compaction:     true,
		ModelDiscovery: ModelDiscoverySession,
		Instructions: InstructionSpec{
			Strategy:  InstructionWorkspaceFile,
			EachStart: true,
			Target:    ".goosehints",
		},
	},
	{
		Agent:               "aug",
		Command:             "auggie",
		BaseArgs:            []string{"--acp"},
		MinVersion:          "1.2.0",
		AccountHomeEnv:      "AUGMENT_CACHE_DIR",
		BotToolsUnsupported: true,
		KeepsEverySession:   true,
		PrivateTempDir:      true,
		ModelDiscovery:      ModelDiscoverySession,
		Instructions: InstructionSpec{
			Strategy:  InstructionArgFileEq,
			EachStart: true,
			Target:    "--append-system-prompt",
		},
	},
	{
		Agent:                 "kilo",
		Command:               "kilo",
		BaseArgs:              []string{"acp"},
		AccountHomeEnv:        "XDG_DATA_HOME",
		Env:                   map[string]string{"KILO_ENABLE_QUESTION_TOOL": "false"},
		FullAccessAnswersReqs: true,
		HistoryCatchUp:        "user-message-id",
		Compaction:            true,
		ModelDiscovery:        ModelDiscoveryCommand,
		ModelListingArgs:      []string{"models", "--verbose"},
		Instructions: InstructionSpec{
			Strategy:  InstructionInlineConfigEnv,
			EachStart: true,
			Target:    "KILO_CONFIG_CONTENT",
		},
	},
	{
		Agent:                 "mimo-code",
		Command:               "mimo",
		BaseArgs:              []string{"acp"},
		AccountHomeEnv:        "XDG_DATA_HOME",
		Env:                   map[string]string{"MIMOCODE_ENABLE_QUESTION_TOOL": "false"},
		FullAccessAnswersReqs: true,
		HistoryCatchUp:        "user-message-id",
		Compaction:            true,
		ModelDiscovery:        ModelDiscoveryCommand,
		ModelListingArgs:      []string{"models", "--verbose"},
		Instructions: InstructionSpec{
			Strategy:  InstructionInlineConfigEnv,
			EachStart: true,
			Target:    "MIMOCODE_CONFIG_CONTENT",
		},
	},
	{
		Agent:                  "gemini",
		Command:                "gemini",
		BaseArgs:               []string{"--acp", "--approval-mode", "default"},
		MinVersion:             "0.68.0",
		AccountHomeEnv:         "GEMINI_CLI_HOME",
		Env:                    map[string]string{"NO_BROWSER": "true"},
		FullAccessAnswersReqs:  true,
		KeepsEverySession:      true,
		ModelDiscovery:         ModelDiscoveryUnavailable,
		ModelUnavailableReason: "Gemini lists its models only inside a signed-in session",
		Instructions: InstructionSpec{
			Strategy:  InstructionWorkspaceFile,
			EachStart: true,
			Target:    "GEMINI.md",
			ExtraEnv:  map[string]string{"GEMINI_CLI_TRUST_WORKSPACE": "true"},
		},
	},
	{
		Agent:          "droid",
		Command:        "droid",
		BaseArgs:       []string{"exec", "--output-format", "acp"},
		MinVersion:     "0.236.0",
		AccountHomeEnv: "FACTORY_HOME_OVERRIDE",
		Env: map[string]string{
			"DROID_DISABLE_AUTO_UPDATE":         "true",
			"FACTORY_DROID_AUTO_UPDATE_ENABLED": "false",
		},
		PermissionValues: map[adapters.PermissionMode]string{
			adapters.PermissionAsk:        "normal",
			adapters.PermissionAuto:       "auto-medium",
			adapters.PermissionFullAccess: "auto-high",
		},
		Compaction:             true,
		KeepsEverySession:      true,
		SupportsResumeMethod:   true,
		ModelDiscovery:         ModelDiscoveryUnavailable,
		ModelUnavailableReason: "Droid lists its models only inside a session it cannot delete",
		Instructions: InstructionSpec{
			Strategy:  InstructionArgFilePair,
			EachStart: true,
			Target:    "--append-system-prompt-file",
		},
	},
	{
		Agent:          "qwen-code",
		Command:        "qwen",
		BaseArgs:       []string{"--acp"},
		MinVersion:     "0.16.0",
		AccountHomeEnv: "QWEN_HOME",
		PermissionValues: map[adapters.PermissionMode]string{
			adapters.PermissionAsk:         "default",
			adapters.PermissionAcceptEdits: "auto-edit",
			adapters.PermissionAuto:        "auto",
			adapters.PermissionFullAccess:  "yolo",
		},
		Compaction:             true,
		CompactionInstructions: true,
		KeepsEverySession:      true,
		ModelDiscovery:         ModelDiscoveryCommand,
		ModelListingArgs:       []string{"--list-models"},
		Instructions: InstructionSpec{
			Strategy:  InstructionWorkspaceFile,
			EachStart: true,
			Target:    "QWEN.md",
		},
	},
	{
		Agent:                  "cline",
		Command:                "cline",
		BaseArgs:               []string{"--acp"},
		MinVersion:             "3.0.66",
		AccountHomeEnv:         "CLINE_DIR",
		Env:                    map[string]string{"CLINE_SESSION_BACKEND_MODE": "local"},
		FullAccessAnswersReqs:  true,
		BotToolsUnsupported:    true,
		KeepsEverySession:      true,
		ModelDiscovery:         ModelDiscoveryUnavailable,
		ModelUnavailableReason: "Cline lists its models only inside a session it cannot delete",
		Instructions: InstructionSpec{
			Strategy:  InstructionWorkspaceFile,
			EachStart: true,
			Target:    ".cline/rules/neowarp.md",
		},
	},
	{
		Agent:          "devin",
		Command:        "devin",
		BaseArgs:       []string{"acp", "--process-model", "in-process"},
		MinVersion:     "3000.14.30821",
		AccountHomeEnv: "DEVIN_HOME",
		PermissionValues: map[adapters.PermissionMode]string{
			adapters.PermissionAsk:         "ask",
			adapters.PermissionAcceptEdits: "accept-edits",
			adapters.PermissionAuto:        "smart",
			adapters.PermissionFullAccess:  "bypass",
		},
		BotToolsUnsupported: true,
		Compaction:          true,
		ModelDiscovery:      ModelDiscoverySession,
		Instructions: InstructionSpec{
			Strategy:  InstructionWorkspaceFile,
			EachStart: false,
			Target:    "AGENTS.local.md",
		},
	},
	{
		Agent:          "codebuddy",
		Command:        "codebuddy",
		BaseArgs:       []string{"--acp"},
		MinVersion:     "2.121.0",
		AccountHomeEnv: "CODEBUDDY_HOME",
		PermissionValues: map[adapters.PermissionMode]string{
			adapters.PermissionAsk:         "default",
			adapters.PermissionAcceptEdits: "acceptEdits",
			adapters.PermissionAuto:        "auto",
			adapters.PermissionFullAccess:  "fullAccess",
		},
		Compaction:             true,
		CompactionInstructions: true,
		KeepsEverySession:      true,
		ModelDiscovery:         ModelDiscoveryUnavailable,
		ModelUnavailableReason: "CodeBuddy lists its models only inside a session it cannot delete",
		Instructions: InstructionSpec{
			Strategy:  InstructionWorkspaceFile,
			EachStart: true,
			Target:    "CODEBUDDY.local.md",
		},
	},
	{
		Agent:                 "dsh",
		Command:               "dsh",
		BaseArgs:              []string{"--profile", "acp"},
		MinVersion:            "0.2.0",
		AccountHomeEnv:        "DSH_HOME",
		ScrubEnv:              []string{"DSH_PERMISSION_MODE"},
		FullAccessAnswersReqs: true,
		IgnoreTerminalCommand: true,
		AbsoluteMCPCommands:   true,
		KeepsEverySession:     true,
		SupportsResumeMethod:  true,
		PrivateTempDir:        true,
		ModelDiscovery:        ModelDiscoverySession,
		Instructions: InstructionSpec{
			Strategy:  InstructionPatchPlugin,
			EachStart: true,
			Target:    "--patch",
		},
	},
	{
		Agent:               "qoder-cn",
		Command:             "qoderclicn",
		BaseArgs:            []string{"--acp"},
		AccountHomeEnv:      "QODERCN_CONFIG_DIR",
		AbsoluteMCPCommands: true,
		ModelDiscovery:      ModelDiscoveryCommand,
		ModelListingArgs:    []string{"--list-models"},
		Instructions: InstructionSpec{
			Strategy:  InstructionArgFilePair,
			EachStart: true,
			Target:    "--append-system-prompt-file",
		},
	},
}

// AllSpecs returns a copy of the 22 declarative ACP CLI launch specifications.
func AllSpecs() []LaunchSpec {
	out := make([]LaunchSpec, len(registrySpecs))
	copy(out, registrySpecs)
	return out
}

// LookupSpec looks up a declarative ACP launch specification by canonical agent
// name or alias ("agy" -> "antigravity", "auggie" -> "aug", "mimo" -> "mimo-code").
func LookupSpec(agent string) (LaunchSpec, bool) {
	needle := strings.ToLower(strings.TrimSpace(agent))
	switch needle {
	case "agy":
		needle = "antigravity"
	case "auggie":
		needle = "aug"
	case "mimo":
		needle = "mimo-code"
	}
	for _, spec := range registrySpecs {
		if spec.Agent == needle {
			return spec, true
		}
	}
	return LaunchSpec{}, false
}

// ValidateSpec checks that a LaunchSpec declares complete command, model
// discovery, and instruction delivery invariants.
func ValidateSpec(spec LaunchSpec) error {
	if strings.TrimSpace(spec.Agent) == "" || strings.TrimSpace(spec.Command) == "" || len(spec.BaseArgs) == 0 {
		return fmt.Errorf("acp: spec %q missing agent, command, or base args", spec.Agent)
	}
	switch spec.ModelDiscovery {
	case ModelDiscoverySession, ModelDiscoveryInitialize:
	case ModelDiscoveryCommand:
		if len(spec.ModelListingArgs) == 0 {
			return fmt.Errorf("acp: spec %q uses command model discovery without listing args", spec.Agent)
		}
	case ModelDiscoveryUnavailable:
		if strings.TrimSpace(spec.ModelUnavailableReason) == "" {
			return fmt.Errorf("acp: spec %q uses unavailable model discovery without reason", spec.Agent)
		}
	default:
		return fmt.Errorf("acp: spec %q has invalid model discovery mode %q", spec.Agent, spec.ModelDiscovery)
	}
	switch spec.Instructions.Strategy {
	case InstructionSessionMeta, InstructionArgFileEq, InstructionArgFilePair,
		InstructionInlineConfigEnv, InstructionEnvDirFile, InstructionWorkspaceFile,
		InstructionAroundSessionOpen, InstructionPatchPlugin:
		if strings.TrimSpace(spec.Instructions.Target) == "" {
			return fmt.Errorf("acp: spec %q instruction strategy %q missing target", spec.Agent, spec.Instructions.Strategy)
		}
	default:
		return fmt.Errorf("acp: spec %q has invalid instruction strategy %q", spec.Agent, spec.Instructions.Strategy)
	}
	return nil
}

// ValidateRegistry validates all 22 ACP CLI specifications for uniqueness and completeness.
func ValidateRegistry() error {
	seen := make(map[string]bool, len(registrySpecs))
	for _, spec := range registrySpecs {
		if seen[spec.Agent] {
			return errors.New("acp: duplicate agent spec " + spec.Agent)
		}
		seen[spec.Agent] = true
		if err := ValidateSpec(spec); err != nil {
			return err
		}
	}
	return nil
}

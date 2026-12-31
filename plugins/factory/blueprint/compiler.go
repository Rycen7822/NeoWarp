package blueprint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// DiagnosticSeverity classifies static blueprint lint findings.
type DiagnosticSeverity string

const (
	SeverityError   DiagnosticSeverity = "error"
	SeverityWarning DiagnosticSeverity = "warning"
)

// Diagnostic records one static validation error or warning with location metadata.
type Diagnostic struct {
	Severity DiagnosticSeverity `json:"severity"`
	Code     string             `json:"code"`
	Path     string             `json:"path,omitempty"`
	Line     int                `json:"line,omitempty"`
	Message  string             `json:"message"`
}

// LintError wraps one or more static compilation error diagnostics.
type LintError struct {
	Diagnostics []Diagnostic
}

// Error formats all error diagnostics into a concise multi-line summary.
func (e *LintError) Error() string {
	var parts []string
	for _, d := range e.Diagnostics {
		if d.Severity == SeverityError {
			if d.Line > 0 {
				parts = append(parts, fmt.Sprintf("%s:%d [%s]: %s", d.Path, d.Line, d.Code, d.Message))
			} else if d.Path != "" {
				parts = append(parts, fmt.Sprintf("%s [%s]: %s", d.Path, d.Code, d.Message))
			} else {
				parts = append(parts, fmt.Sprintf("[%s]: %s", d.Code, d.Message))
			}
		}
	}
	if len(parts) == 0 {
		return "blueprint compilation failed"
	}
	return "blueprint lint errors:\n  " + strings.Join(parts, "\n  ")
}

// HarnessConfig selects an explicit execution harness and model configuration.
type HarnessConfig struct {
	Type           string `json:"type"`
	Model          string `json:"model"`
	ReasoningLevel string `json:"reasoning_level,omitempty"`
	Auth           string `json:"auth,omitempty"`
}

// HookSource declares a hook directory attached to a factory or worker.
type HookSource struct {
	Format        string   `json:"format"`
	Repository    *RepoRef `json:"repository,omitempty"`
	Path          string   `json:"path"`
	Strict        bool     `json:"strict"`
	OnAsk         string   `json:"on_ask,omitempty"`
	AllowDeferred bool     `json:"allow_deferred,omitempty"`
	SourceOrigin  string   `json:"source_origin,omitempty"`
}

// RepoRef identifies a repository attached to a Factory.
type RepoRef struct {
	Owner     string `json:"owner"`
	Name      string `json:"name"`
	CodeForge string `json:"code_forge,omitempty"`
	Deferred  bool   `json:"deferred,omitempty"`
}

// NetworkPolicy declares allowed egress hosts or DenyAll when explicitly empty.
type NetworkPolicy struct {
	AllowedHosts []string `json:"allowed_hosts,omitempty"`
	DenyAll      bool     `json:"deny_all,omitempty"`
}

// WorkerBudgetConfig declares optional per-worker quota ceilings and display reference.
type WorkerBudgetConfig struct {
	MaxWeightedTokens int64   `json:"max_weighted_tokens,omitempty"`
	MaxTurns          int64   `json:"max_turns,omitempty"`
	MaxCostMicroCents int64   `json:"max_cost_micro_cents,omitempty"`
	SoftWarnRatio     float64 `json:"soft_warn_ratio,omitempty"`
}

// ToolPolicyConfig configures worker tool permissions and explicit deny lists.
type ToolPolicyConfig struct {
	Mode        string   `json:"mode,omitempty"`
	DeniedTools []string `json:"denied_tools,omitempty"`
}

// CompiledSkill represents a resolved SKILL.md artifact with SHA-256 verification metadata.
type CompiledSkill struct {
	Name        string `json:"name"`
	RelPath     string `json:"rel_path"`
	Content     string `json:"content"`
	SHA256      string `json:"sha256"`
	Source      string `json:"source"`
	ScanVerdict string `json:"scan_verdict"`
}

// CompiledWorker is the resolved worker IR after inheritance and supply-chain hardening.
type CompiledWorker struct {
	Name              string                     `json:"name"`
	Role              string                     `json:"role"`
	Description       string                     `json:"description,omitempty"`
	Model             string                     `json:"model,omitempty"`
	Harness           *HarnessConfig             `json:"harness,omitempty"`
	Runner            string                     `json:"runner,omitempty"`
	MaxConcurrentRuns int                        `json:"max_concurrent_runs"`
	Budget            *WorkerBudgetConfig        `json:"budget,omitempty"`
	ToolPolicy        *ToolPolicyConfig          `json:"tool_policy,omitempty"`
	Secrets           []string                   `json:"secrets,omitempty"`
	MCPServers        map[string]MCPServerConfig `json:"mcp_servers,omitempty"`
	RequiredRepos     []RepoRef                  `json:"required_repos,omitempty"`
	Hooks             []HookSource               `json:"hooks,omitempty"`
	NetworkPolicy     *NetworkPolicy             `json:"network_policy,omitempty"`
	SpawnableBy       []string                   `json:"spawnable_by,omitempty"`
	SystemPrompt      string                     `json:"system_prompt,omitempty"`
	Skills            []CompiledSkill            `json:"skills,omitempty"`
	FromImport        string                     `json:"from_import,omitempty"`
	Extensions        map[string]any             `json:"extensions,omitempty"`
}

// CompiledTransition represents one ordered outgoing stage edge in the frozen blueprint IR.
type CompiledTransition struct {
	Stage         string         `json:"stage"`
	Condition     string         `json:"condition,omitempty"`
	When          string         `json:"when,omitempty"`
	Label         string         `json:"label,omitempty"`
	Weight        int            `json:"weight,omitempty"`
	Unconditional bool           `json:"unconditional,omitempty"`
	Extensions    map[string]any `json:"extensions,omitempty"`
}

// CompiledGateOption represents one selectable choice on a human approval gate.
type CompiledGateOption struct {
	Key   string `json:"key" yaml:"key"`
	Value string `json:"value" yaml:"value"`
	Label string `json:"label" yaml:"label"`
}

// CompiledGate defines an ordered human pause gate on a blueprint stage.
type CompiledGate struct {
	Name             string               `json:"name"`
	Mode             string               `json:"mode"`
	When             string               `json:"when,omitempty"`
	Prompt           string               `json:"prompt"`
	Outputs          string               `json:"outputs,omitempty"`
	QuestionType     string               `json:"question_type,omitempty"`
	Options          []CompiledGateOption `json:"options,omitempty"`
	Timeout          string               `json:"timeout,omitempty"`
	OnTimeout        string               `json:"on_timeout,omitempty"`
	DefaultChoice    string               `json:"default_choice,omitempty"`
	RequiredQuorum   int                  `json:"required_quorum"`
	AllowSelfApprove bool                 `json:"allow_self_approve,omitempty"`
}

// CheckCommand declares one shell verification command for L1 stage checks.
type CheckCommand struct {
	Name string `json:"name" yaml:"name"`
	Run  string `json:"run" yaml:"run"`
}

// CompiledChecks defines the deterministic or hybrid L1 Shell check loop for a stage.
type CompiledChecks struct {
	Mode             string         `json:"mode"`
	MaxIterations    int            `json:"max_iterations"`
	Timeout          string         `json:"timeout,omitempty"`
	TimeoutMS        int64          `json:"timeout_ms"`
	TimeoutAction    string         `json:"timeout_action"`
	OnFailureCleanup string         `json:"on_failure_cleanup,omitempty"`
	Commands         []CheckCommand `json:"commands"`
}

// StageConcurrency configures expression-partitioned concurrency limits for a stage.
type StageConcurrency struct {
	Key string `json:"key" yaml:"key"`
	Max int    `json:"max" yaml:"max"`
}

// StageRetry configures stage retry preset and retry cap.
type StageRetry struct {
	Preset     string `json:"preset,omitempty" yaml:"preset"`
	MaxRetries int    `json:"max_retries,omitempty" yaml:"maxRetries"`
}

// CompiledStage is one immutable stage node in FrozenBlueprint.
type CompiledStage struct {
	Key                string               `json:"key"`
	DisplayName        string               `json:"display_name,omitempty"`
	Description        string               `json:"description,omitempty"`
	Kind               string               `json:"kind"`
	Worker             string               `json:"worker"`
	Classes            []string             `json:"classes,omitempty"`
	Model              string               `json:"model,omitempty"`
	Harness            *HarnessConfig       `json:"harness,omitempty"`
	ReasoningLevel     string               `json:"reasoning_level,omitempty"`
	Runner             string               `json:"runner,omitempty"`
	WorkspaceIsolation string               `json:"workspace_isolation"`
	GoalGate           bool                 `json:"goal_gate,omitempty"`
	OnFailure          string               `json:"on_failure"`
	RetryTarget        string               `json:"retry_target,omitempty"`
	MaxVisits          int                  `json:"max_visits,omitempty"`
	Fidelity           string               `json:"fidelity"`
	ThreadID           string               `json:"thread_id,omitempty"`
	Concurrency        *StageConcurrency    `json:"concurrency,omitempty"`
	Retry              *StageRetry          `json:"retry,omitempty"`
	Prompt             string               `json:"prompt,omitempty"`
	PromptFile         string               `json:"prompt_file,omitempty"`
	Script             string               `json:"script,omitempty"`
	Inputs             string               `json:"inputs,omitempty"`
	Outputs            string               `json:"outputs,omitempty"`
	OutputsSchema      map[string]any       `json:"outputs_schema,omitempty"`
	Checks             *CompiledChecks      `json:"checks,omitempty"`
	Gates              []CompiledGate       `json:"gates,omitempty"`
	Transitions        []CompiledTransition `json:"transitions,omitempty"`
	MaxParallel        int                  `json:"max_parallel,omitempty"`
	JoinPolicy         string               `json:"join_policy,omitempty"`
	Branches           []CompiledStage      `json:"branches,omitempty"`
	ParentScope        string               `json:"parent_scope,omitempty"`
	Extensions         map[string]any       `json:"extensions,omitempty"`
}

// CompiledRunner is the resolved runner environment IR.
type CompiledRunner struct {
	Name                         string         `json:"name"`
	Description                  string         `json:"description,omitempty"`
	OS                           string         `json:"os"`
	Arch                         string         `json:"arch,omitempty"`
	DockerImage                  string         `json:"docker_image,omitempty"`
	RegistryCredentialSecretName string         `json:"registry_credential_secret_name,omitempty"`
	MacVersion                   string         `json:"mac_version,omitempty"`
	SetupCommands                []string       `json:"setup_commands,omitempty"`
	VCPUs                        int            `json:"vcpus,omitempty"`
	MemoryGB                     int            `json:"memory_gb,omitempty"`
	ComputerUse                  bool           `json:"computer_use,omitempty"`
	Extensions                   map[string]any `json:"extensions,omitempty"`
}

// CompiledAutomation is the resolved automation trigger IR.
type CompiledAutomation struct {
	Name          string              `json:"name"`
	DisplayName   string              `json:"display_name,omitempty"`
	Enabled       bool                `json:"enabled"`
	Worker        string              `json:"worker,omitempty"`
	Stage         string              `json:"stage,omitempty"`
	Prompt        string              `json:"prompt,omitempty"`
	Triggers      []AutomationTrigger `json:"triggers"`
	RequiredRepos []RepoRef           `json:"required_repos,omitempty"`
	Extensions    map[string]any      `json:"extensions,omitempty"`
}

// CompiledWebhook is the resolved inbound webhook ingress IR.
type CompiledWebhook struct {
	Name             string         `json:"name"`
	AuthMode         string         `json:"auth_mode"`
	SignatureScheme  string         `json:"signature_scheme,omitempty"`
	SecretName       string         `json:"secret_name"`
	DeliveryIDHeader string         `json:"delivery_id_header,omitempty"`
	Enabled          bool           `json:"enabled"`
	Extensions       map[string]any `json:"extensions,omitempty"`
}

// CompiledScorer is the resolved async L3 scorer IR isolated from workerDefaults.
type CompiledScorer struct {
	Slug         string         `json:"slug"`
	Name         string         `json:"name"`
	Description  string         `json:"description,omitempty"`
	Workers      []string       `json:"workers,omitempty"`
	Stages       []string       `json:"stages,omitempty"`
	ScopeMode    string         `json:"scope_mode,omitempty"`
	Output       string         `json:"output"`
	Labels       []ScorerLabel  `json:"labels"`
	PassingScore float64        `json:"passing_score"`
	SamplingRate float64        `json:"sampling_rate"`
	Model        string         `json:"model,omitempty"`
	Runner       string         `json:"runner,omitempty"`
	Rubric       string         `json:"rubric"`
	Extensions   map[string]any `json:"extensions,omitempty"`
}

// CompiledCheckpointConfig controls Git branch checkpoints and excluded build globs.
type CompiledCheckpointConfig struct {
	GitBranch    bool     `json:"git_branch" yaml:"gitBranch"`
	ExcludeGlobs []string `json:"exclude_globs,omitempty" yaml:"excludeGlobs"`
}

// FrozenBlueprint is the canonical compile-time immutable IR stored in blueprint_snapshot_jsonb.
type FrozenBlueprint struct {
	SchemaVersion    string                         `json:"schema_version"`
	FactoryName      string                         `json:"factory_name"`
	Description      string                         `json:"description,omitempty"`
	SafetyPreset     model.SafetyPreset             `json:"safety_preset"`
	Repositories     []RepoRef                      `json:"repositories"`
	CodeForges       []string                       `json:"code_forges,omitempty"`
	ForemanWorker    string                         `json:"foreman_worker"`
	RootWorker       string                         `json:"root_worker,omitempty"`
	StartTransitions []CompiledTransition           `json:"start_transitions,omitempty"`
	OnFailure        string                         `json:"on_failure"`
	MaxTotalVisits   int                            `json:"max_total_visits"`
	DefaultFidelity  string                         `json:"default_fidelity"`
	DefaultRetry     StageRetry                     `json:"default_retry,omitempty"`
	Checkpoint       CompiledCheckpointConfig       `json:"checkpoint"`
	Stages           map[string]*CompiledStage      `json:"stages,omitempty"`
	StageOrder       []string                       `json:"stage_order,omitempty"`
	Workers          map[string]*CompiledWorker     `json:"workers"`
	Runners          map[string]*CompiledRunner     `json:"runners,omitempty"`
	Automations      map[string]*CompiledAutomation `json:"automations,omitempty"`
	Webhooks         map[string]*CompiledWebhook    `json:"webhooks,omitempty"`
	Scorers          map[string]*CompiledScorer     `json:"scorers,omitempty"`
	Benchmarks       map[string]*BenchmarkSuite     `json:"benchmarks,omitempty"`
	FactoryHooks     []HookSource                   `json:"factory_hooks,omitempty"`
	Skills           []CompiledSkill                `json:"skills,omitempty"`
	Extensions       map[string]any                 `json:"extensions,omitempty"`
	SHA256           string                         `json:"-"`
	SnapshotJSON     []byte                         `json:"-"`
}

// Stage returns the compiled stage by key.
func (f *FrozenBlueprint) Stage(key string) (*CompiledStage, bool) {
	if f == nil || f.Stages == nil {
		return nil, false
	}
	st, ok := f.Stages[key]
	return st, ok
}

// Worker returns the compiled worker by name.
func (f *FrozenBlueprint) Worker(name string) (*CompiledWorker, bool) {
	if f == nil || f.Workers == nil {
		return nil, false
	}
	w, ok := f.Workers[name]
	return w, ok
}

// Benchmark looks up a compiled benchmark suite by slug or display name.
func (f *FrozenBlueprint) Benchmark(slugOrName string) (*BenchmarkSuite, bool) {
	if f == nil || f.Benchmarks == nil {
		return nil, false
	}
	if b, ok := f.Benchmarks[slugOrName]; ok {
		return b, true
	}
	for _, b := range f.Benchmarks {
		if b.Name == slugOrName {
			return b, true
		}
	}
	return nil, false
}

// CompileOptions configures safety tightening, import resolution, and skill scanning.
type CompileOptions struct {
	GlobalSafetyPreset    model.SafetyPreset
	FactorySafetyOverride model.SafetyPreset
	StrictImports         bool
	ImportCacheDir        string
	ImportBaseDir         string
	SkillScanner          SkillScanner
}

// CompileResult holds the compiled FrozenBlueprint and all lint diagnostics.
type CompileResult struct {
	Blueprint   *FrozenBlueprint `json:"blueprint,omitempty"`
	Diagnostics []Diagnostic     `json:"diagnostics,omitempty"`
}

// HasErrors reports whether any diagnostic has SeverityError.
func (r *CompileResult) HasErrors() bool {
	if r == nil {
		return false
	}
	for _, d := range r.Diagnostics {
		if d.Severity == SeverityError {
			return true
		}
	}
	return false
}

// Compiler compiles open-factory-spec v0.2.0 and v1.0.0 repositories into FrozenBlueprint IR.
type Compiler struct {
	opts CompileOptions
}

// NewCompiler constructs a blueprint compiler with the given options.
func NewCompiler(opts CompileOptions) *Compiler {
	return &Compiler{opts: opts}
}

// CompileDir loads, validates, hardens imports, and compiles the Factory tree at rootDir.
func (c *Compiler) CompileDir(ctx context.Context, rootDir string) (*CompileResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tree, err := loadFactoryTree(rootDir, true)
	if err != nil {
		return nil, err
	}

	var diags []Diagnostic
	f := tree.factory

	if f.schemaVersion != "0.2.0" && f.schemaVersion != "1.0.0" {
		addErr(&diags, "INVALID_SCHEMA_VERSION", tree.factoryFile, 0,
			fmt.Sprintf("schemaVersion must be '0.2.0' or '1.0.0', got %q", f.schemaVersion))
	}
	if f.name == "" {
		addErr(&diags, "FACTORY_NAME_REQUIRED", tree.factoryFile, 0, "factory.yaml requires non-empty name")
	}
	if len(f.repositories) == 0 {
		addErr(&diags, "FACTORY_REPOS_REQUIRED", tree.factoryFile, 0, "factory.yaml requires at least one repository")
	}
	if f.hasWorkerDefs && f.hasAgentDefs {
		addErr(&diags, "WORKER_DEFAULTS_CONFLICT", tree.factoryFile, 0,
			"workerDefaults and deprecated agentDefaults are mutually exclusive")
	}
	if !f.hasWorkerDefs && !f.hasAgentDefs && len(f.extends) == 0 {
		addErr(&diags, "WORKER_DEFAULTS_REQUIRED", tree.factoryFile, 0,
			"factory.yaml must declare workerDefaults, agentDefaults, or extends")
	}
	if len(f.codeForges) > 1 {
		for _, r := range f.repositories {
			if r.CodeForge == "" {
				addErr(&diags, "REPO_CODE_FORGE_REQUIRED", tree.factoryFile, 0,
					fmt.Sprintf("repository %s/%s must declare codeForge when multiple codeForges exist", r.Owner, r.Name))
			}
		}
	}

	repoSafety := extractRepoSafetyPreset(f)
	effectiveSafety := model.TightenSafetyPreset(c.opts.GlobalSafetyPreset, c.opts.FactorySafetyOverride, repoSafety)

	resolvedImps, cleanupImps, err := resolveImports(ctx, tree, c.opts, effectiveSafety, &diags)
	if err != nil {
		return nil, err
	}
	defer cleanupImps()

	if f.workerDefaults != nil && f.workerDefaults.hasModel && f.workerDefaults.hasHarness {
		addErr(&diags, "MODEL_XOR_HARNESS", tree.factoryFile, 0,
			"workerDefaults cannot declare both model and harness")
	}

	effWD, effSD, effHooks := applyFactorySettingsExtends(f, tree.factoryFile, resolvedImps, &diags)

	validateHooks(effHooks, f.repositories, tree.factoryFile, &diags)
	if effWD != nil {
		validateHooks(effWD.hooks, f.repositories, tree.factoryFile, &diags)
	}

	factorySkills := collectFactorySkills(tree.skills, resolvedImps)
	compiledRunners := compileRunners(tree, resolvedImps, &diags)
	compiledWorkers, foremanName := compileWorkers(
		tree, resolvedImps, effWD, effHooks, factorySkills, compiledRunners, f.repositories, &diags,
	)

	bp := &FrozenBlueprint{
		SchemaVersion:   f.schemaVersion,
		FactoryName:     f.name,
		Description:     f.description,
		SafetyPreset:    effectiveSafety,
		Repositories:    f.repositories,
		CodeForges:      f.codeForges,
		ForemanWorker:   foremanName,
		OnFailure:       "exit",
		MaxTotalVisits:  40,
		DefaultFidelity: "compact",
		Workers:         compiledWorkers,
		Runners:         compiledRunners,
		FactoryHooks:    effHooks,
		Skills:          factorySkills,
		Extensions:      nonEmptyMap(f.extensions),
	}

	if f.blueprint != nil {
		compileBlueprintGraph(tree, resolvedImps, bp, effWD, &diags)
	}

	bp.Automations = compileAutomations(tree, resolvedImps, bp, &diags)
	bp.Webhooks = compileWebhooks(tree, &diags)
	bp.Scorers = compileScorers(tree, resolvedImps, effSD, bp, &diags)
	bp.Benchmarks = compileBenchmarks(tree.benchmarks, bp.Workers, bp.Stages, f.blueprint != nil, &diags)

	res := &CompileResult{Diagnostics: diags}
	if res.HasErrors() {
		return res, &LintError{Diagnostics: diags}
	}

	snapJSON, err := json.Marshal(bp)
	if err != nil {
		return res, fmt.Errorf("marshal frozen blueprint: %w", err)
	}
	sum := sha256.Sum256(snapJSON)
	bp.SHA256 = hex.EncodeToString(sum[:])
	bp.SnapshotJSON = snapJSON
	res.Blueprint = bp
	return res, nil
}

// CompileAndPersist compiles rootDir and idempotently stores the frozen IR in blueprint_definitions.
func (c *Compiler) CompileAndPersist(
	ctx context.Context, st *store.Store, factoryID, rootDir string,
) (*CompileResult, string, error) {
	if st == nil || strings.TrimSpace(factoryID) == "" {
		return nil, "", fmt.Errorf("blueprint: store and factory_id are required")
	}
	res, err := c.CompileDir(ctx, rootDir)
	if err != nil {
		return res, "", err
	}
	bp := res.Blueprint
	defID := model.NewUUIDv7()
	now := model.NowMS()
	var persistedID string

	err = st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO blueprint_definitions (
			     id, factory_id, name, schema_version, content_sha256, compiled_ir_jsonb, created_at_ms
			 ) VALUES (?, ?, ?, ?, ?, jsonb(?), ?)
			 ON CONFLICT(factory_id, name, content_sha256) DO NOTHING`,
			defID, factoryID, bp.FactoryName, bp.SchemaVersion, bp.SHA256, string(bp.SnapshotJSON), now,
		); err != nil {
			return fmt.Errorf("insert blueprint_definition: %w", err)
		}
		return tx.QueryRowContext(
			wctx,
			`SELECT id FROM blueprint_definitions WHERE factory_id = ? AND name = ? AND content_sha256 = ?`,
			factoryID, bp.FactoryName, bp.SHA256,
		).Scan(&persistedID)
	})
	if err != nil {
		return res, "", err
	}
	return res, persistedID, nil
}

// LoadDefinition loads and deserializes a persisted FrozenBlueprint from blueprint_definitions.
func LoadDefinition(ctx context.Context, st *store.Store, definitionID string) (*FrozenBlueprint, error) {
	if st == nil || strings.TrimSpace(definitionID) == "" {
		return nil, store.ErrInvalidArgument
	}
	var rawJSON, contentSHA string
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		return tx.QueryRowContext(
			rctx,
			`SELECT json(compiled_ir_jsonb), content_sha256 FROM blueprint_definitions WHERE id = ?`,
			definitionID,
		).Scan(&rawJSON, &contentSHA)
	})
	if err != nil {
		return nil, err
	}
	var bp FrozenBlueprint
	if err := json.Unmarshal([]byte(rawJSON), &bp); err != nil {
		return nil, fmt.Errorf("unmarshal blueprint_definition %s: %w", definitionID, err)
	}
	bp.SHA256 = contentSHA
	bp.SnapshotJSON = []byte(rawJSON)
	return &bp, nil
}

func extractRepoSafetyPreset(f *rawFactoryDoc) model.SafetyPreset {
	if f.safetyPreset != "" {
		return model.SafetyPreset(f.safetyPreset)
	}
	if ext, ok := f.extensions["x-neowarp"].(map[string]any); ok {
		if sp, ok := ext["safetyPreset"].(string); ok && strings.TrimSpace(sp) != "" {
			return model.SafetyPreset(strings.TrimSpace(sp))
		}
	}
	return ""
}

func applyFactorySettingsExtends(
	f *rawFactoryDoc,
	factoryPath string,
	imps map[string]*resolvedImportAlias,
	diags *[]Diagnostic,
) (*rawWorkerDefaults, *rawScorerDefaults, []HookSource) {
	effWD := &rawWorkerDefaults{}
	effSD := &rawScorerDefaults{}
	var effHooks []HookSource

	for _, ref := range f.extends {
		alias, name, ok := splitAliasRef(ref)
		if !ok {
			addErr(diags, "INVALID_EXTENDS_REF", factoryPath, 0,
				fmt.Sprintf("invalid factory extends ref %q (expected <alias>/<name>)", ref))
			continue
		}
		ra, exists := imps[alias]
		if !exists {
			addErr(diags, "UNKNOWN_IMPORT_ALIAS", factoryPath, 0,
				fmt.Sprintf("factory extends references unknown import alias %q", alias))
			continue
		}
		sd, exists := ra.settings[name]
		if !exists {
			addErr(diags, "SETTINGS_NOT_FOUND", factoryPath, 0,
				fmt.Sprintf("shared settings %q not found in import %q", name, alias))
			continue
		}
		if sd.hasWorkerDefs && sd.hasAgentDefs {
			addErr(diags, "WORKER_DEFAULTS_CONFLICT", sd.path, 0,
				"shared settings cannot declare both workerDefaults and agentDefaults")
			continue
		}
		if sd.workerDefaults != nil && sd.workerDefaults.hasModel && sd.workerDefaults.hasHarness {
			addErr(diags, "MODEL_XOR_HARNESS", sd.path, 0,
				"shared settings workerDefaults cannot declare both model and harness")
			continue
		}
		mergeWorkerDefaults(effWD, sd.workerDefaults)
		if sd.scorerDefaults != nil {
			mergeScorerDefaults(effSD, sd.scorerDefaults)
		}
	}

	mergeWorkerDefaults(effWD, f.workerDefaults)
	if f.scorerDefaults != nil {
		mergeScorerDefaults(effSD, f.scorerDefaults)
	}
	effHooks = append(effHooks, f.hooks...)
	return effWD, effSD, effHooks
}

func mergeWorkerDefaults(dst, src *rawWorkerDefaults) {
	if src == nil {
		return
	}
	if src.hasModel {
		dst.hasModel = true
		dst.model = src.model
		dst.hasHarness = false
		dst.harness = nil
	}
	if src.hasHarness {
		dst.hasHarness = true
		dst.harness = cloneHarness(src.harness)
		dst.hasModel = false
		dst.model = ""
	}
	if src.runner != "" {
		dst.runner = src.runner
	}
	if src.hasSecrets {
		dst.hasSecrets = true
		dst.secrets = append([]string(nil), src.secrets...)
	}
	if src.hasMCP {
		dst.hasMCP = true
		dst.mcpServers = cloneMCP(src.mcpServers)
	}
	if src.hasHooks {
		dst.hasHooks = true
		dst.hooks = append([]HookSource(nil), src.hooks...)
	}
	if src.budget != nil {
		b := *src.budget
		dst.budget = &b
	}
	if src.toolPolicy != nil {
		tp := *src.toolPolicy
		dst.toolPolicy = &tp
	}
	if src.networkPolicy != nil {
		np := *src.networkPolicy
		dst.networkPolicy = &np
	}
}

func mergeScorerDefaults(dst, src *rawScorerDefaults) {
	if src == nil {
		return
	}
	if src.model != "" {
		dst.model = src.model
	}
	if src.runner != "" {
		dst.runner = src.runner
	}
	if len(src.secrets) > 0 {
		dst.secrets = append([]string(nil), src.secrets...)
	}
	if len(src.mcpServers) > 0 {
		dst.mcpServers = cloneMCP(src.mcpServers)
	}
}

func collectFactorySkills(local []rawSkillFile, imps map[string]*resolvedImportAlias) []CompiledSkill {
	byName := make(map[string]CompiledSkill)
	for _, alias := range sortedImportKeys(imps) {
		for _, sk := range imps[alias].skills {
			byName[sk.Name] = sk
		}
	}
	for _, sk := range local {
		byName[sk.name] = CompiledSkill{
			Name:        sk.name,
			RelPath:     sk.relPath,
			Content:     string(sk.content),
			SHA256:      sk.sha256,
			Source:      sk.source,
			ScanVerdict: "local_unscanned",
		}
	}
	out := make([]CompiledSkill, 0, len(byName))
	for _, sk := range byName {
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func compileRunners(
	tree *rawFactoryTree,
	imps map[string]*resolvedImportAlias,
	diags *[]Diagnostic,
) map[string]*CompiledRunner {
	pool := make(map[string]*rawRunnerDoc)
	extended := make(map[string]bool)
	for _, r := range tree.runners {
		if r.extends != "" {
			extended[r.extends] = true
		}
	}
	for _, alias := range sortedImportKeys(imps) {
		for name, r := range imps[alias].runners {
			canon := "@" + alias + "/" + name
			if _, hasOverride := tree.runners[canon]; !hasOverride && !extended[alias+"/"+name] {
				pool[canon] = r
			}
		}
	}
	for name, r := range tree.runners {
		pool[name] = r
	}

	out := make(map[string]*CompiledRunner, len(pool))
	for name, r := range pool {
		resolved, ok := resolveRunnerChain(name, r, tree.runners, imps, diags)
		if !ok {
			continue
		}
		osName := resolved.os
		if osName == "" {
			osName = "linux"
		}
		switch osName {
		case "linux":
			if resolved.dockerImage == "" {
				addErr(diags, "RUNNER_DOCKER_IMAGE_REQUIRED", resolved.path, 0,
					fmt.Sprintf("linux runner %q requires platform.linux.dockerImage", name))
			}
			if resolved.hasMac {
				addErr(diags, "RUNNER_PLATFORM_CONFLICT", resolved.path, 0,
					fmt.Sprintf("linux runner %q must not declare platform.mac", name))
			}
		case "macos":
			if resolved.hasLinux {
				addErr(diags, "RUNNER_PLATFORM_CONFLICT", resolved.path, 0,
					fmt.Sprintf("macos runner %q must not declare platform.linux", name))
			}
		case "windows":
			if resolved.hasLinux || resolved.hasMac {
				addErr(diags, "RUNNER_PLATFORM_CONFLICT", resolved.path, 0,
					fmt.Sprintf("windows runner %q must not declare platform.linux or platform.mac", name))
			}
		default:
			addErr(diags, "RUNNER_INVALID_OS", resolved.path, 0,
				fmt.Sprintf("runner %q has invalid platform.os %q", name, osName))
		}
		out[name] = &CompiledRunner{
			Name:                         name,
			Description:                  resolved.description,
			OS:                           osName,
			Arch:                         resolved.arch,
			DockerImage:                  resolved.dockerImage,
			RegistryCredentialSecretName: resolved.registryCredentialSecretName,
			MacVersion:                   resolved.macVersion,
			SetupCommands:                resolved.setupCommands,
			VCPUs:                        resolved.vcpus,
			MemoryGB:                     resolved.memoryGB,
			ComputerUse:                  resolved.computerUse,
			Extensions:                   nonEmptyMap(resolved.extensions),
		}
	}
	return out
}

func resolveRunnerChain(
	name string,
	r *rawRunnerDoc,
	locals map[string]*rawRunnerDoc,
	imps map[string]*resolvedImportAlias,
	diags *[]Diagnostic,
) (*rawRunnerDoc, bool) {
	visited := map[string]bool{name: true}
	var chain []*rawRunnerDoc
	cur := r
	for cur != nil {
		chain = append(chain, cur)
		ref := cur.extends
		if ref == "" && strings.HasPrefix(name, "@") && cur == r {
			ref = strings.TrimPrefix(name, "@")
		}
		if ref == "" {
			break
		}
		if visited[ref] {
			addErr(diags, "EXTENDS_CYCLE", cur.path, 0, fmt.Sprintf("cyclic runner extends detected at %q", ref))
			return nil, false
		}
		visited[ref] = true
		next := lookupImportedRunner(ref, locals, imps)
		if next == nil {
			if cur == r && cur.extends == "" {
				break
			}
			addErr(diags, "RUNNER_EXTENDS_NOT_FOUND", cur.path, 0,
				fmt.Sprintf("runner %q extends unknown ref %q", name, ref))
			return nil, false
		}
		cur = next
	}
	merged := &rawRunnerDoc{name: name, path: r.path, extensions: make(map[string]any)}
	for i := len(chain) - 1; i >= 0; i-- {
		s := chain[i]
		if s.description != "" {
			merged.description = s.description
		}
		if s.os != "" {
			merged.os = s.os
		}
		if s.arch != "" {
			merged.arch = s.arch
		}
		if s.hasLinux {
			merged.hasLinux = true
			merged.dockerImage = s.dockerImage
			merged.registryCredentialSecretName = s.registryCredentialSecretName
		}
		if s.hasMac {
			merged.hasMac = true
			merged.macVersion = s.macVersion
		}
		if len(s.setupCommands) > 0 {
			merged.setupCommands = append([]string(nil), s.setupCommands...)
		}
		if s.vcpus > 0 {
			merged.vcpus = s.vcpus
		}
		if s.memoryGB > 0 {
			merged.memoryGB = s.memoryGB
		}
		if s.computerUse {
			merged.computerUse = true
		}
		for k, v := range s.extensions {
			merged.extensions[k] = v
		}
	}
	return merged, true
}

func lookupImportedRunner(
	ref string, locals map[string]*rawRunnerDoc, imps map[string]*resolvedImportAlias,
) *rawRunnerDoc {
	if r, ok := locals[ref]; ok {
		return r
	}
	alias, name, ok := splitAliasRef(ref)
	if !ok {
		return nil
	}
	if ra, exists := imps[alias]; exists {
		return ra.runners[name]
	}
	return nil
}

func compileWorkers(
	tree *rawFactoryTree,
	imps map[string]*resolvedImportAlias,
	effWD *rawWorkerDefaults,
	factoryHooks []HookSource,
	factorySkills []CompiledSkill,
	runners map[string]*CompiledRunner,
	factoryRepos []RepoRef,
	diags *[]Diagnostic,
) (map[string]*CompiledWorker, string) {
	extended := make(map[string]bool)
	for _, w := range tree.workers {
		if w.extends != "" {
			extended[w.extends] = true
		}
	}

	effectiveRaw := make(map[string]*rawWorkerDoc)
	for _, alias := range sortedImportKeys(imps) {
		for name, w := range imps[alias].workers {
			canon := "@" + alias + "/" + name
			if _, hasOverride := tree.workers[canon]; !hasOverride && !extended[alias+"/"+name] {
				effectiveRaw[canon] = w
			}
		}
	}
	for name, w := range tree.workers {
		effectiveRaw[name] = w
	}

	out := make(map[string]*CompiledWorker, len(effectiveRaw))
	var foremen []string

	names := make([]string, 0, len(effectiveRaw))
	for name := range effectiveRaw {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		rw := effectiveRaw[name]
		cw, ok := resolveWorker(name, rw, tree, imps, effWD, factoryHooks, factorySkills, runners, factoryRepos, diags)
		if !ok {
			continue
		}
		out[name] = cw
		if cw.Role == "foreman" {
			foremen = append(foremen, name)
		}
	}

	if len(out) == 0 {
		addErr(diags, "WORKERS_REQUIRED", tree.factoryFile, 0, "factory must define at least one effective worker")
		return out, ""
	}
	if len(foremen) == 0 {
		addErr(diags, "FOREMAN_REQUIRED", tree.factoryFile, 0, "factory must have exactly one worker with workerRole: foreman (found 0)")
		return out, ""
	}
	if len(foremen) > 1 {
		addErr(diags, "MULTIPLE_FOREMEN", tree.factoryFile, 0,
			fmt.Sprintf("factory must have exactly one foreman worker (found %v)", foremen))
	}

	for name, w := range out {
		if rw, ok := tree.workers[name]; ok && rw.hasSpawnableBy {
			if tree.factory.blueprint != nil {
				addErr(diags, "SPAWNABLE_BY_WITH_BLUEPRINT", rw.path, 0,
					fmt.Sprintf("worker %q must not declare spawnableBy when factory.yaml defines a blueprint", name))
			}
			for _, sp := range w.SpawnableBy {
				if _, exists := out[sp]; !exists {
					addErr(diags, "UNKNOWN_SPAWNABLE_BY", rw.path, 0,
						fmt.Sprintf("worker %q spawnableBy references unknown worker %q", name, sp))
				}
			}
		}
	}

	return out, foremen[0]
}

func resolveWorker(
	name string,
	rw *rawWorkerDoc,
	tree *rawFactoryTree,
	imps map[string]*resolvedImportAlias,
	effWD *rawWorkerDefaults,
	factoryHooks []HookSource,
	factorySkills []CompiledSkill,
	runners map[string]*CompiledRunner,
	factoryRepos []RepoRef,
	diags *[]Diagnostic,
) (*CompiledWorker, bool) {
	if rw.hasModel && rw.hasHarness {
		addErr(diags, "MODEL_XOR_HARNESS", rw.path, 0, fmt.Sprintf("worker %q cannot declare both model and harness", name))
		return nil, false
	}

	visited := map[string]bool{name: true}
	var chain []*rawWorkerDoc
	cur := rw
	for cur != nil {
		chain = append(chain, cur)
		ref := cur.extends
		if ref == "" && strings.HasPrefix(name, "@") && cur == rw && cur.fromImport == "" {
			ref = strings.TrimPrefix(name, "@")
		}
		if ref == "" {
			break
		}
		if visited[ref] {
			addErr(diags, "EXTENDS_CYCLE", cur.path, 0, fmt.Sprintf("cyclic worker extends detected at %q", ref))
			return nil, false
		}
		visited[ref] = true
		next := lookupWorkerBase(ref, tree.workers, imps)
		if next == nil {
			if cur == rw && cur.extends == "" {
				break
			}
			addErr(diags, "WORKER_EXTENDS_NOT_FOUND", cur.path, 0,
				fmt.Sprintf("worker %q extends unknown ref %q", name, ref))
			return nil, false
		}
		cur = next
	}

	cw := &CompiledWorker{
		Name:              name,
		Role:              "custom",
		MaxConcurrentRuns: 1,
		Extensions:        make(map[string]any),
	}

	if effWD != nil {
		if effWD.hasModel {
			cw.Model = effWD.model
		}
		if effWD.hasHarness {
			cw.Harness = cloneHarness(effWD.harness)
		}
		cw.Runner = effWD.runner
		if effWD.hasSecrets {
			cw.Secrets = append([]string(nil), effWD.secrets...)
		}
		if effWD.hasMCP {
			cw.MCPServers = cloneMCP(effWD.mcpServers)
		}
		if effWD.budget != nil {
			b := *effWD.budget
			cw.Budget = &b
		}
		if effWD.toolPolicy != nil {
			tp := *effWD.toolPolicy
			cw.ToolPolicy = &tp
		}
		if effWD.networkPolicy != nil {
			np := *effWD.networkPolicy
			cw.NetworkPolicy = &np
		}
	}

	var workerHooks []HookSource
	if effWD != nil && effWD.hasHooks {
		workerHooks = append(workerHooks, effWD.hooks...)
	}

	skillMap := make(map[string]CompiledSkill)
	for _, sk := range factorySkills {
		skillMap[sk.Name] = sk
	}

	for i := len(chain) - 1; i >= 0; i-- {
		layer := chain[i]
		if layer.fromImport != "" {
			cw.FromImport = layer.fromImport
		}
		if layer.description != "" {
			cw.Description = layer.description
		}
		if layer.hasWorkerRole && layer.workerRole != "" {
			cw.Role = layer.workerRole
		}
		if layer.hasModel {
			cw.Model = layer.model
			cw.Harness = nil
		}
		if layer.hasHarness {
			cw.Model = ""
			cw.Harness = mergeHarness(cw.Harness, layer.harness)
		}
		if layer.hasRunner {
			cw.Runner = layer.runner
		}
		if layer.maxConcurrentRuns > 0 {
			cw.MaxConcurrentRuns = layer.maxConcurrentRuns
		}
		if layer.budget != nil {
			b := *layer.budget
			cw.Budget = &b
		}
		if layer.toolPolicy != nil {
			tp := *layer.toolPolicy
			cw.ToolPolicy = &tp
		}
		if layer.hasSecrets {
			cw.Secrets = append([]string(nil), layer.secrets...)
		}
		if layer.hasMCP {
			cw.MCPServers = cloneMCP(layer.mcpServers)
		}
		if len(layer.requiredRepos) > 0 {
			cw.RequiredRepos = append([]RepoRef(nil), layer.requiredRepos...)
		}
		if layer.hasNetworkPolicy {
			np := *layer.networkPolicy
			cw.NetworkPolicy = &np
		}
		if layer.hasSpawnableBy {
			cw.SpawnableBy = append([]string(nil), layer.spawnableBy...)
		}
		if layer.fromImport == "" && layer.hasHooks {
			validateHooks(layer.hooks, factoryRepos, layer.path, diags)
			workerHooks = append([]HookSource(nil), layer.hooks...)
		}
		if layer.fromImport != "" {
			cw.SystemPrompt = layer.body
		} else if layer.extends != "" {
			if layer.body != "" {
				if cw.SystemPrompt != "" {
					cw.SystemPrompt = cw.SystemPrompt + "\n\n" + layer.body
				} else {
					cw.SystemPrompt = layer.body
				}
			}
		} else if layer.body != "" {
			cw.SystemPrompt = layer.body
		}
		for _, sk := range layer.skills {
			verdict := "local_unscanned"
			if layer.fromImport != "" {
				verdict = "passed"
			}
			skillMap[sk.name] = CompiledSkill{
				Name:        sk.name,
				RelPath:     sk.relPath,
				Content:     string(sk.content),
				SHA256:      sk.sha256,
				Source:      sk.source,
				ScanVerdict: verdict,
			}
		}
		for k, v := range layer.extensions {
			cw.Extensions[k] = v
		}
	}

	cw.Hooks = append(workerHooks, factoryHooks...)
	cw.Extensions = nonEmptyMap(cw.Extensions)

	for _, sk := range skillMap {
		cw.Skills = append(cw.Skills, sk)
	}
	sort.Slice(cw.Skills, func(i, j int) bool { return cw.Skills[i].Name < cw.Skills[j].Name })

	if cw.Runner != "" {
		if _, ok := runners[cw.Runner]; !ok {
			if _, okAt := runners["@"+cw.Runner]; !okAt {
				addWarn(diags, "WORKER_RUNNER_UNDECLARED", rw.path, 0,
					fmt.Sprintf("worker %q references runner %q not declared under runners/", name, cw.Runner))
			}
		}
	}
	validateRequiredRepos(cw.RequiredRepos, factoryRepos, rw.path, diags)
	return cw, true
}

func lookupWorkerBase(
	ref string, locals map[string]*rawWorkerDoc, imps map[string]*resolvedImportAlias,
) *rawWorkerDoc {
	if w, ok := locals[ref]; ok {
		return w
	}
	alias, name, ok := splitAliasRef(ref)
	if !ok {
		return nil
	}
	if ra, exists := imps[alias]; exists {
		return ra.workers[name]
	}
	return nil
}

func compileBlueprintGraph(
	tree *rawFactoryTree,
	imps map[string]*resolvedImportAlias,
	bp *FrozenBlueprint,
	effWD *rawWorkerDefaults,
	diags *[]Diagnostic,
) {
	rawBP := tree.factory.blueprint
	if rawBP.extends != "" {
		if rawBP.worker != "" || len(rawBP.start) > 0 || len(rawBP.stages) > 0 {
			addErr(diags, "BLUEPRINT_EXTENDS_CONFLICT", rawBP.path, 0,
				"blueprint with extends cannot also declare worker, start, or stages")
			return
		}
		resolved := resolveImportedBlueprint(rawBP.extends, rawBP.path, imps, map[string]bool{}, diags)
		if resolved == nil {
			return
		}
		applyBlueprintCustomizations(resolved, rawBP.params, rawBP.staffing, rawBP.workerReplaces, rawBP.gateOverrides)
		rawBP = resolved
	}

	if rawBP.onFailure != "" {
		bp.OnFailure = rawBP.onFailure
	}
	if !validOnFailure(bp.OnFailure) {
		addErr(diags, "INVALID_ON_FAILURE", rawBP.path, 0,
			fmt.Sprintf("blueprint onFailure %q must be exit, route, or succeed", bp.OnFailure))
	}
	if rawBP.maxTotalVisits > 0 {
		bp.MaxTotalVisits = rawBP.maxTotalVisits
	}
	if rawBP.defaultFidelity != "" {
		bp.DefaultFidelity = rawBP.defaultFidelity
	}
	bp.DefaultRetry = rawBP.defaultRetry
	bp.Checkpoint = rawBP.checkpoint
	bp.RootWorker = resolveWorkerAlias(rawBP.worker, bp.Workers)

	if bp.RootWorker == "" {
		addErr(diags, "BLUEPRINT_WORKER_REQUIRED", rawBP.path, 0, "blueprint requires root worker")
	} else if bp.ForemanWorker != "" && bp.RootWorker != bp.ForemanWorker {
		addErr(diags, "BLUEPRINT_ROOT_NOT_FOREMAN", rawBP.path, 0,
			fmt.Sprintf("blueprint root worker %q must resolve to foreman %q", bp.RootWorker, bp.ForemanWorker))
	}

	styleRules, err := parseModelStylesheet(rawBP.modelStylesheet)
	if err != nil {
		addErr(diags, "INVALID_MODEL_STYLESHEET", rawBP.path, 0, err.Error())
	}

	bp.Stages = make(map[string]*CompiledStage)
	bp.StartTransitions = compileTransitions(rawBP.start, rawBP.path, diags)

	if len(bp.StartTransitions) == 0 {
		addErr(diags, "BLUEPRINT_START_REQUIRED", rawBP.path, 0, "blueprint.start.to requires at least one transition")
	}
	for _, tr := range bp.StartTransitions {
		if tr.Stage == "end" {
			addErr(diags, "START_CANNOT_TARGET_END", rawBP.path, 0, "blueprint.start.to cannot target 'end'")
		}
	}

	seenStages := make(map[string]bool)
	compileScopeStages(
		tree, imps, bp, rawBP.stages, rawBP.stageOrder, bp.RootWorker, "", effWD, styleRules, seenStages, diags,
	)

	validateScopeGraph(bp, rawBP.start, rawBP.stages, rawBP.path, diags)
}

func resolveImportedBlueprint(
	ref, path string,
	imps map[string]*resolvedImportAlias,
	visited map[string]bool,
	diags *[]Diagnostic,
) *rawBlueprintDoc {
	if visited[ref] {
		addErr(diags, "EXTENDS_CYCLE", path, 0, fmt.Sprintf("cyclic blueprint extends detected at %q", ref))
		return nil
	}
	visited[ref] = true
	alias, name, ok := splitAliasRef(ref)
	if !ok {
		addErr(diags, "INVALID_EXTENDS_REF", path, 0, fmt.Sprintf("invalid blueprint extends ref %q", ref))
		return nil
	}
	ra, exists := imps[alias]
	if !exists {
		addErr(diags, "UNKNOWN_IMPORT_ALIAS", path, 0, fmt.Sprintf("unknown import alias %q", alias))
		return nil
	}
	base, exists := ra.blueprints[name]
	if !exists {
		addErr(diags, "BLUEPRINT_NOT_FOUND", path, 0,
			fmt.Sprintf("shared blueprint %q not found in import %q", name, alias))
		return nil
	}
	if base.extends != "" {
		return resolveImportedBlueprint(base.extends, base.path, imps, visited, diags)
	}
	clone := *base
	clone.stages = make(map[string]*rawStageDef, len(base.stages))
	for k, v := range base.stages {
		vc := *v
		clone.stages[k] = &vc
	}
	return &clone
}

func applyBlueprintCustomizations(
	bp *rawBlueprintDoc,
	params map[string]map[string]string,
	staffing map[string]string,
	workerReplaces map[string]string,
	gateOverrides map[string]map[string]*rawGateDef,
) {
	if f, ok := staffing["foreman"]; ok && f != "" {
		bp.worker = f
	}
	for key, st := range bp.stages {
		if w, ok := staffing[key]; ok && w != "" {
			st.worker = w
		}
		if repl, ok := workerReplaces[st.worker]; ok && repl != "" {
			st.worker = repl
		}
		if pMap, ok := params[key]; ok {
			for pk, pv := range pMap {
				st.promptText = strings.ReplaceAll(st.promptText, "{{"+pk+"}}", pv)
			}
		}
		if gMap, ok := gateOverrides[key]; ok {
			var kept []rawGateDef
			handled := make(map[string]bool)
			for _, g := range st.gates {
				if ov, ok := gMap[g.name]; ok {
					handled[g.name] = true
					if ov.removed {
						continue
					}
					if ov.hasWhen {
						g.when = ov.when
					}
					if ov.prompt != "" {
						g.prompt = ov.prompt
					}
					if ov.outputs != "" {
						g.outputs = ov.outputs
					}
				}
				kept = append(kept, g)
			}
			for gName, ov := range gMap {
				if !handled[gName] && !ov.removed {
					kept = append(kept, *ov)
				}
			}
			st.gates = kept
		}
	}
}

func compileScopeStages(
	tree *rawFactoryTree,
	imps map[string]*resolvedImportAlias,
	bp *FrozenBlueprint,
	stages map[string]*rawStageDef,
	order []string,
	enclosingWorker string,
	parentScope string,
	effWD *rawWorkerDefaults,
	styleRules []styleRule,
	seenStages map[string]bool,
	diags *[]Diagnostic,
) {
	for _, key := range order {
		st := stages[key]
		if err := validateStageName(key); err != nil {
			addErr(diags, "INVALID_STAGE_NAME", tree.factoryFile, st.line, err.Error())
			continue
		}
		if seenStages[key] {
			addErr(diags, "DUPLICATE_STAGE_NAME", tree.factoryFile, st.line,
				fmt.Sprintf("duplicate stage name %q across blueprint", key))
			continue
		}
		seenStages[key] = true

		if st.extends != "" {
			if st.worker != "" || st.hasPrompt || st.hasStart || len(st.stages) > 0 {
				addErr(diags, "STAGE_EXTENDS_CONFLICT", tree.factoryFile, st.line,
					fmt.Sprintf("stage %q with extends cannot also declare worker, prompt, start, or stages", key))
				continue
			}
			subBP := resolveImportedBlueprint(st.extends, tree.factoryFile, imps, map[string]bool{}, diags)
			if subBP == nil {
				continue
			}
			applyBlueprintCustomizations(subBP, st.params, st.staffing, st.workerReplaces, st.gateOverrides)
			st.worker = subBP.worker
			st.start = subBP.start
			st.stages = subBP.stages
			st.stageOrder = subBP.stageOrder
		}

		compiled := compileSingleStage(tree, bp, st, enclosingWorker, parentScope, effWD, styleRules, diags)
		bp.Stages[key] = compiled
		bp.StageOrder = append(bp.StageOrder, key)

		if len(st.stages) > 0 {
			if compiled.Worker == bp.ForemanWorker {
				addErr(diags, "NESTED_SCOPE_FOREMAN", tree.factoryFile, st.line,
					fmt.Sprintf("nested scope %q cannot be staffed by root foreman %q", key, bp.ForemanWorker))
			}
			if compiled.Worker == enclosingWorker {
				addErr(diags, "NESTED_SCOPE_WORKER_CYCLE", tree.factoryFile, st.line,
					fmt.Sprintf("nested scope %q cannot be staffed by its own enclosing worker %q", key, enclosingWorker))
			}
			compileScopeStages(
				tree, imps, bp, st.stages, st.stageOrder, compiled.Worker, key, effWD, styleRules, seenStages, diags,
			)
		}
	}
}

func compileSingleStage(
	tree *rawFactoryTree,
	bp *FrozenBlueprint,
	st *rawStageDef,
	enclosingWorker string,
	parentScope string,
	effWD *rawWorkerDefaults,
	styleRules []styleRule,
	diags *[]Diagnostic,
) *CompiledStage {
	kind := st.kind
	if kind == "" {
		switch {
		case len(st.stages) > 0:
			kind = "scope"
		case len(st.branches) > 0:
			kind = "parallel"
		case st.script != "":
			kind = "command"
		default:
			kind = "agent"
		}
	}
	if !validStageKind(kind) {
		addErr(diags, "INVALID_STAGE_KIND", tree.factoryFile, st.line,
			fmt.Sprintf("stage %q has invalid kind %q", st.key, kind))
	}

	if st.hasModel && st.hasHarness {
		addErr(diags, "MODEL_XOR_HARNESS", tree.factoryFile, st.line,
			fmt.Sprintf("stage %q cannot declare both model and harness", st.key))
	}

	workerName := resolveWorkerAlias(st.worker, bp.Workers)
	if workerName == "" {
		workerName = enclosingWorker
	}
	worker := bp.Workers[workerName]
	if worker == nil && kind != "command" && kind != "parallel" {
		addErr(diags, "UNKNOWN_STAGE_WORKER", tree.factoryFile, st.line,
			fmt.Sprintf("stage %q references unknown worker %q", st.key, st.worker))
	}

	isolation := st.workspaceIsolation
	if isolation == "" {
		switch kind {
		case "prompt", "fan_in":
			isolation = "readonly_shared"
		default:
			isolation = "worktree"
		}
	}
	if !validWorkspaceIsolation(isolation) {
		addErr(diags, "INVALID_WORKSPACE_ISOLATION", tree.factoryFile, st.line,
			fmt.Sprintf("stage %q has invalid workspaceIsolation %q", st.key, isolation))
	}

	onFailure := st.onFailure
	if onFailure == "" {
		onFailure = bp.OnFailure
	}
	if !validOnFailure(onFailure) {
		addErr(diags, "INVALID_ON_FAILURE", tree.factoryFile, st.line,
			fmt.Sprintf("stage %q has invalid onFailure %q", st.key, onFailure))
	}

	fidelity := st.fidelity
	if fidelity == "" {
		fidelity = bp.DefaultFidelity
	}

	promptText := st.promptText
	if st.promptFile != "" {
		rawPrompt, err := readFileNoSymlink(tree.rootDir, st.promptFile)
		if err != nil {
			addErr(diags, "PROMPT_FILE_UNREADABLE", tree.factoryFile, st.line,
				fmt.Sprintf("stage %q prompt file %q: %v", st.key, st.promptFile, err))
		} else {
			promptText = string(normalizeNewlines(rawPrompt))
		}
	}

	outSchema := st.outputsSchema
	if st.outputsSchemaRef != "" {
		rawSch, err := readFileNoSymlink(tree.rootDir, st.outputsSchemaRef)
		if err != nil {
			addErr(diags, "SCHEMA_FILE_UNREADABLE", tree.factoryFile, st.line,
				fmt.Sprintf("stage %q outputsSchemaRef %q: %v", st.key, st.outputsSchemaRef, err))
		} else {
			var parsed map[string]any
			if err := json.Unmarshal(rawSch, &parsed); err != nil {
				addErr(diags, "SCHEMA_FILE_INVALID", tree.factoryFile, st.line,
					fmt.Sprintf("stage %q outputsSchemaRef %q: %v", st.key, st.outputsSchemaRef, err))
			} else {
				outSchema = parsed
			}
		}
	}

	resModel, resHarness, resReasoning, resRunner := resolveStageModelCascade(st, kind, worker, effWD, styleRules)

	if st.checks != nil && st.checks.Timeout != "" {
		if d, err := time.ParseDuration(st.checks.Timeout); err == nil && d > 0 {
			st.checks.TimeoutMS = d.Milliseconds()
		} else {
			addErr(diags, "INVALID_CHECK_TIMEOUT", tree.factoryFile, st.line,
				fmt.Sprintf("stage %q checks.timeout %q is invalid duration", st.key, st.checks.Timeout))
		}
	}

	var gates []CompiledGate
	for _, g := range st.gates {
		if g.when != "" {
			if err := ValidateCondition(g.when); err != nil {
				addWarn(diags, "GATE_WHEN_NON_EXPR", tree.factoryFile, st.line,
					fmt.Sprintf("stage %q gate %q when treated as semantic condition", st.key, g.name))
			}
		}
		gates = append(gates, CompiledGate{
			Name:             g.name,
			Mode:             g.mode,
			When:             g.when,
			Prompt:           g.prompt,
			Outputs:          g.outputs,
			QuestionType:     g.questionType,
			Options:          g.options,
			Timeout:          g.timeout,
			OnTimeout:        g.onTimeout,
			DefaultChoice:    g.defaultChoice,
			RequiredQuorum:   max(g.requiredQuorum, 1),
			AllowSelfApprove: g.allowSelfApprove,
		})
	}

	var branches []CompiledStage
	for _, br := range st.branches {
		cb := compileSingleStage(tree, bp, br, workerName, st.key, effWD, styleRules, diags)
		branches = append(branches, *cb)
	}

	return &CompiledStage{
		Key:                st.key,
		DisplayName:        st.displayName,
		Description:        st.description,
		Kind:               kind,
		Worker:             workerName,
		Classes:            st.classes,
		Model:              resModel,
		Harness:            resHarness,
		ReasoningLevel:     resReasoning,
		Runner:             resRunner,
		WorkspaceIsolation: isolation,
		GoalGate:           st.goalGate,
		OnFailure:          onFailure,
		RetryTarget:        st.retryTarget,
		MaxVisits:          st.maxVisits,
		Fidelity:           fidelity,
		ThreadID:           st.threadID,
		Concurrency:        st.concurrency,
		Retry:              st.retry,
		Prompt:             promptText,
		PromptFile:         st.promptFile,
		Script:             st.script,
		Inputs:             st.inputs,
		Outputs:            st.outputs,
		OutputsSchema:      outSchema,
		Checks:             st.checks,
		Gates:              gates,
		Transitions:        compileTransitions(st.to, tree.factoryFile, diags),
		MaxParallel:        st.maxParallel,
		JoinPolicy:         st.joinPolicy,
		Branches:           branches,
		ParentScope:        parentScope,
		Extensions:         nonEmptyMap(st.extensions),
	}
}

func compileTransitions(raw []rawTransitionDef, path string, diags *[]Diagnostic) []CompiledTransition {
	out := make([]CompiledTransition, 0, len(raw))
	for _, r := range raw {
		if r.stage == "" {
			addErr(diags, "TRANSITION_STAGE_REQUIRED", path, r.line, "transition requires target stage")
			continue
		}
		if r.condition != "" {
			if err := ValidateCondition(r.condition); err != nil {
				addErr(diags, "INVALID_CONDITION_EXPR", path, r.line,
					fmt.Sprintf("invalid transition condition %q: %v", r.condition, err))
			}
		}
		out = append(out, CompiledTransition{
			Stage:         r.stage,
			Condition:     r.condition,
			When:          r.when,
			Label:         r.label,
			Weight:        r.weight,
			Unconditional: r.unconditional,
			Extensions:    nonEmptyMap(r.extensions),
		})
	}
	return out
}

func validateScopeGraph(
	bp *FrozenBlueprint,
	startEdges []rawTransitionDef,
	scopeStages map[string]*rawStageDef,
	path string,
	diags *[]Diagnostic,
) {
	adj := make(map[string][]string, len(scopeStages))
	for key, rs := range scopeStages {
		cs := bp.Stages[key]
		if cs == nil {
			continue
		}
		for _, tr := range cs.Transitions {
			if tr.Stage != "end" {
				if _, ok := scopeStages[tr.Stage]; !ok {
					addErr(diags, "UNKNOWN_TRANSITION_TARGET", path, rs.line,
						fmt.Sprintf("stage %q transitions to unknown sibling stage %q", key, tr.Stage))
					continue
				}
			}
			adj[key] = append(adj[key], tr.Stage)
		}
		if cs.RetryTarget != "" {
			if _, ok := scopeStages[cs.RetryTarget]; !ok {
				addErr(diags, "UNKNOWN_RETRY_TARGET", path, rs.line,
					fmt.Sprintf("stage %q retryTarget %q does not exist in scope", key, cs.RetryTarget))
			}
		}
		if cs.GoalGate && cs.MaxVisits <= 0 && bp.MaxTotalVisits <= 0 {
			addErr(diags, "UNBOUNDED_GOAL_GATE", path, rs.line,
				fmt.Sprintf("goalGate stage %q requires maxVisits or blueprint.maxTotalVisits", key))
		}
		if len(rs.stages) > 0 {
			validateScopeGraph(bp, rs.start, rs.stages, path, diags)
		}
	}

	queue := make([]string, 0, len(startEdges))
	visited := make(map[string]bool)
	for _, se := range startEdges {
		if _, ok := scopeStages[se.stage]; !ok {
			addErr(diags, "UNKNOWN_START_TARGET", path, se.line,
				fmt.Sprintf("start.to references unknown stage %q", se.stage))
			continue
		}
		if !visited[se.stage] {
			visited[se.stage] = true
			queue = append(queue, se.stage)
		}
	}

	endReachable := false
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range adj[cur] {
			if nxt == "end" {
				endReachable = true
				continue
			}
			if !visited[nxt] {
				visited[nxt] = true
				queue = append(queue, nxt)
			}
		}
	}
	if len(scopeStages) > 0 && !endReachable {
		addErr(diags, "END_UNREACHABLE", path, 0, "blueprint 'end' is not reachable from 'start'")
	}
	for key := range scopeStages {
		if cs := bp.Stages[key]; cs != nil && cs.GoalGate && !visited[key] {
			addErr(diags, "UNREACHABLE_GOAL_GATE", path, 0,
				fmt.Sprintf("goalGate stage %q is unreachable from start", key))
		}
	}
}

type styleRule struct {
	selector    string
	specificity int
	order       int
	props       map[string]string
}

var reCSSRule = regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`)

func parseModelStylesheet(src string) ([]styleRule, error) {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return nil, nil
	}
	matches := reCSSRule.FindAllStringSubmatch(trimmed, -1)
	if len(matches) == 0 {
		return nil, fmt.Errorf("modelStylesheet has no valid CSS rules")
	}
	var rules []styleRule
	idx := 0
	for _, m := range matches {
		selGroup := strings.TrimSpace(m[1])
		body := strings.TrimSpace(m[2])
		props := make(map[string]string)
		for _, decl := range strings.Split(body, ";") {
			decl = strings.TrimSpace(decl)
			if decl == "" {
				continue
			}
			colon := strings.Index(decl, ":")
			if colon <= 0 {
				return nil, fmt.Errorf("invalid stylesheet declaration %q", decl)
			}
			pk := strings.TrimSpace(decl[:colon])
			pv := strings.TrimSpace(decl[colon+1:])
			props[pk] = pv
		}
		for _, rawSel := range strings.Split(selGroup, ",") {
			sel := strings.TrimSpace(rawSel)
			if sel == "" {
				continue
			}
			spec := 1
			switch {
			case sel == "*":
				spec = 0
			case strings.HasPrefix(sel, "#"):
				spec = 3
			case strings.HasPrefix(sel, "."):
				spec = 2
			}
			rules = append(rules, styleRule{
				selector:    sel,
				specificity: spec,
				order:       idx,
				props:       props,
			})
			idx++
		}
	}
	return rules, nil
}

func resolveStageModelCascade(
	st *rawStageDef,
	kind string,
	worker *CompiledWorker,
	effWD *rawWorkerDefaults,
	rules []styleRule,
) (modelName string, harness *HarnessConfig, reasoning string, runner string) {
	if effWD != nil {
		modelName = effWD.model
		if effWD.harness != nil {
			harness = cloneHarness(effWD.harness)
			reasoning = harness.ReasoningLevel
		}
		runner = effWD.runner
	}
	if worker != nil {
		if worker.Model != "" {
			modelName = worker.Model
			harness = nil
		}
		if worker.Harness != nil {
			modelName = ""
			harness = cloneHarness(worker.Harness)
			if harness.ReasoningLevel != "" {
				reasoning = harness.ReasoningLevel
			}
		}
		if worker.Runner != "" {
			runner = worker.Runner
		}
	}

	var matched []styleRule
	for _, r := range rules {
		if styleRuleMatches(r.selector, st.key, kind, st.classes) {
			matched = append(matched, r)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].specificity != matched[j].specificity {
			return matched[i].specificity < matched[j].specificity
		}
		return matched[i].order < matched[j].order
	})
	for _, r := range matched {
		if hType := r.props["harness"]; hType != "" {
			if harness == nil {
				harness = &HarnessConfig{}
			}
			harness.Type = hType
		}
		if m := r.props["model"]; m != "" {
			if harness != nil {
				harness.Model = m
				modelName = m
			} else {
				modelName = m
			}
		}
		if rl := r.props["reasoningLevel"]; rl != "" {
			reasoning = rl
			if harness != nil {
				harness.ReasoningLevel = rl
			}
		}
		if rn := r.props["runner"]; rn != "" {
			runner = rn
		}
	}

	if st.hasModel {
		modelName = st.model
		harness = nil
	}
	if st.hasHarness {
		harness = mergeHarness(harness, st.harness)
		if harness.Model != "" {
			modelName = harness.Model
		}
		if harness.ReasoningLevel != "" {
			reasoning = harness.ReasoningLevel
		}
	}
	if st.runner != "" {
		runner = st.runner
	}
	if modelName == "" && harness != nil {
		modelName = harness.Model
	}
	return modelName, harness, reasoning, runner
}

func styleRuleMatches(sel, stageKey, kind string, classes []string) bool {
	if sel == "*" {
		return true
	}
	if strings.HasPrefix(sel, "#") {
		return strings.TrimPrefix(sel, "#") == stageKey
	}
	if strings.HasPrefix(sel, ".") {
		want := strings.TrimPrefix(sel, ".")
		for _, c := range classes {
			if c == want {
				return true
			}
		}
		return false
	}
	return sel == kind
}

func compileAutomations(
	tree *rawFactoryTree,
	imps map[string]*resolvedImportAlias,
	bp *FrozenBlueprint,
	diags *[]Diagnostic,
) map[string]*CompiledAutomation {
	pool := make(map[string]*rawAutomationDoc)
	for _, alias := range sortedImportKeys(imps) {
		for name, a := range imps[alias].automations {
			canon := "@" + alias + "/" + name
			if _, ok := tree.automations[canon]; !ok {
				pool[canon] = a
			}
		}
	}
	for name, a := range tree.automations {
		pool[name] = a
	}

	out := make(map[string]*CompiledAutomation, len(pool))
	for name, a := range pool {
		if len(a.triggers) == 0 && a.extends == "" {
			addErr(diags, "AUTOMATION_TRIGGERS_REQUIRED", a.path, 0,
				fmt.Sprintf("automation %q requires at least one trigger", name))
		}
		if a.worker != "" && a.stage != "" {
			addErr(diags, "AUTOMATION_TARGET_CONFLICT", a.path, 0,
				fmt.Sprintf("automation %q cannot declare both worker and stage", name))
		}
		if a.stage != "" {
			if tree.factory.blueprint == nil {
				addErr(diags, "AUTOMATION_STAGE_NO_BLUEPRINT", a.path, 0,
					fmt.Sprintf("automation %q targets stage %q without a blueprint", name, a.stage))
			} else if _, ok := bp.Stages[a.stage]; !ok {
				addErr(diags, "AUTOMATION_UNKNOWN_STAGE", a.path, 0,
					fmt.Sprintf("automation %q targets unknown stage %q", name, a.stage))
			}
			if a.hasModel || a.hasHarness || a.runner != "" || a.hasSecrets || a.hasMCP || len(a.requiredRepos) > 0 {
				addErr(diags, "AUTOMATION_STAGE_OVERRIDES_FORBIDDEN", a.path, 0,
					fmt.Sprintf("stage-targeted automation %q cannot declare per-run overrides", name))
			}
		}
		unnamedSchedules := 0
		for _, tr := range a.triggers {
			isSched := tr.Provider == "schedule" && tr.Event == "cron_fired"
			if isSched && (!tr.HasSchedule || tr.ScheduleCron == "") {
				addErr(diags, "SCHEDULE_CRON_REQUIRED", a.path, 0,
					fmt.Sprintf("schedule trigger in automation %q requires schedule.cron", name))
			}
			if !isSched && tr.HasSchedule {
				addErr(diags, "UNEXPECTED_SCHEDULE_FIELD", a.path, 0,
					fmt.Sprintf("non-schedule trigger in automation %q must not declare schedule", name))
			}
			if isSched && tr.ScheduleName == "" {
				unnamedSchedules++
			}
		}
		if unnamedSchedules > 1 {
			addErr(diags, "MULTIPLE_UNNAMED_SCHEDULES", a.path, 0,
				fmt.Sprintf("automation %q may have at most one unnamed inline schedule", name))
		}
		validateRequiredRepos(a.requiredRepos, bp.Repositories, a.path, diags)
		worker := a.worker
		if worker == "" && a.stage == "" {
			worker = bp.ForemanWorker
		}
		out[name] = &CompiledAutomation{
			Name:          name,
			DisplayName:   a.displayName,
			Enabled:       a.enabled,
			Worker:        worker,
			Stage:         a.stage,
			Prompt:        a.body,
			Triggers:      a.triggers,
			RequiredRepos: a.requiredRepos,
			Extensions:    nonEmptyMap(a.extensions),
		}
	}
	return out
}

func compileWebhooks(tree *rawFactoryTree, diags *[]Diagnostic) map[string]*CompiledWebhook {
	out := make(map[string]*CompiledWebhook, len(tree.webhooks))
	for name, w := range tree.webhooks {
		if w.secretName == "" {
			addErr(diags, "WEBHOOK_SECRET_REQUIRED", w.path, 0,
				fmt.Sprintf("webhook %q requires secretName", name))
		}
		switch w.authMode {
		case "token", "url-token":
			if w.signatureScheme != "" {
				addErr(diags, "WEBHOOK_UNEXPECTED_SIG_SCHEME", w.path, 0,
					fmt.Sprintf("webhook %q with authMode=%s must not set signatureScheme", name, w.authMode))
			}
		case "signature":
			if w.signatureScheme == "" {
				addErr(diags, "WEBHOOK_SIG_SCHEME_REQUIRED", w.path, 0,
					fmt.Sprintf("webhook %q with authMode=signature requires signatureScheme", name))
			}
		default:
			addErr(diags, "WEBHOOK_INVALID_AUTH_MODE", w.path, 0,
				fmt.Sprintf("webhook %q has invalid authMode %q", name, w.authMode))
		}
		hdr := strings.ToLower(strings.TrimSpace(w.deliveryIDHeader))
		if hdr == "authorization" || hdr == "cookie" || hdr == "proxy-authorization" {
			addErr(diags, "WEBHOOK_CREDENTIAL_HEADER", w.path, 0,
				fmt.Sprintf("webhook %q deliveryIdHeader cannot name credential header %q", name, w.deliveryIDHeader))
		}
		out[name] = &CompiledWebhook{
			Name:             name,
			AuthMode:         w.authMode,
			SignatureScheme:  w.signatureScheme,
			SecretName:       w.secretName,
			DeliveryIDHeader: w.deliveryIDHeader,
			Enabled:          w.enabled,
			Extensions:       nonEmptyMap(w.extensions),
		}
	}
	return out
}

func compileScorers(
	tree *rawFactoryTree,
	imps map[string]*resolvedImportAlias,
	effSD *rawScorerDefaults,
	bp *FrozenBlueprint,
	diags *[]Diagnostic,
) map[string]*CompiledScorer {
	pool := make(map[string]*rawScorerDoc)
	for _, alias := range sortedImportKeys(imps) {
		for slug, sc := range imps[alias].scorers {
			canon := "@" + alias + "/" + slug
			if _, ok := tree.scorers[canon]; !ok {
				pool[canon] = sc
			}
		}
	}
	for slug, sc := range tree.scorers {
		pool[slug] = sc
	}

	out := make(map[string]*CompiledScorer, len(pool))
	seenNames := make(map[string]bool)
	for slug, sc := range pool {
		if sc.name == "" {
			addErr(diags, "SCORER_NAME_REQUIRED", sc.path, 0, fmt.Sprintf("scorer %q requires name", slug))
		} else if seenNames[sc.name] {
			addErr(diags, "SCORER_DUPLICATE_NAME", sc.path, 0, fmt.Sprintf("duplicate scorer name %q", sc.name))
		}
		seenNames[sc.name] = true

		if strings.TrimSpace(sc.rubric) == "" && sc.extends == "" {
			addErr(diags, "SCORER_RUBRIC_REQUIRED", sc.path, 0, fmt.Sprintf("scorer %q requires non-empty rubric body", slug))
		}
		targets := 0
		if len(sc.workers) > 0 {
			targets++
		}
		if len(sc.stages) > 0 {
			targets++
		}
		if sc.scopeMode != "" {
			targets++
		}
		if sc.extends == "" && targets != 1 {
			addErr(diags, "SCORER_TARGET_XOR", sc.path, 0,
				fmt.Sprintf("scorer %q must declare exactly one of workers, stages, or scopeMode", slug))
		} else if targets > 1 {
			addErr(diags, "SCORER_TARGET_XOR", sc.path, 0,
				fmt.Sprintf("scorer %q cannot declare multiple target scopes", slug))
		}
		if len(sc.labels) < 2 && sc.extends == "" {
			addErr(diags, "SCORER_LABELS_MIN", sc.path, 0, fmt.Sprintf("scorer %q requires at least 2 labels", slug))
		} else if len(sc.labels) >= 2 {
			hasPass, hasFail := false, false
			seenVal := make(map[string]bool)
			for _, lb := range sc.labels {
				if seenVal[lb.Value] {
					addErr(diags, "SCORER_DUPLICATE_LABEL", sc.path, 0,
						fmt.Sprintf("scorer %q has duplicate label %q", slug, lb.Value))
				}
				seenVal[lb.Value] = true
				if lb.Score >= sc.passingScore {
					hasPass = true
				} else {
					hasFail = true
				}
			}
			if !hasPass || !hasFail {
				addErr(diags, "SCORER_LABEL_THRESHOLD", sc.path, 0,
					fmt.Sprintf("scorer %q labels must span both >= and < passingScore %.2f", slug, sc.passingScore))
			}
		}

		scModel := sc.model
		scRunner := sc.runner
		if effSD != nil {
			if scModel == "" {
				scModel = effSD.model
			}
			if scRunner == "" {
				scRunner = effSD.runner
			}
		}
		out[slug] = &CompiledScorer{
			Slug:         slug,
			Name:         sc.name,
			Description:  sc.description,
			Workers:      sc.workers,
			Stages:       sc.stages,
			ScopeMode:    sc.scopeMode,
			Output:       sc.output,
			Labels:       sc.labels,
			PassingScore: sc.passingScore,
			SamplingRate: sc.samplingRate,
			Model:        scModel,
			Runner:       scRunner,
			Rubric:       sc.rubric,
			Extensions:   nonEmptyMap(sc.extensions),
		}
	}
	return out
}

func validateHooks(hooks []HookSource, factoryRepos []RepoRef, path string, diags *[]Diagnostic) {
	for _, h := range hooks {
		if h.Path == "" {
			addErr(diags, "HOOK_PATH_REQUIRED", path, 0, "hook source requires path")
			continue
		}
		if h.Repository != nil {
			if strings.HasPrefix(h.Path, "/") || strings.Contains(h.Path, `\`) || strings.Contains(h.Path, "..") {
				addErr(diags, "HOOK_INVALID_REPO_PATH", path, 0,
					fmt.Sprintf("hook path %q with repository must be relative with '/' and no '..'", h.Path))
			}
			if !repoDeclared(*h.Repository, factoryRepos) {
				addErr(diags, "HOOK_UNKNOWN_REPO", path, 0,
					fmt.Sprintf("hook repository %s/%s is not declared in factory.yaml repositories",
						h.Repository.Owner, h.Repository.Name))
			}
		} else {
			if h.AllowDeferred {
				addErr(diags, "HOOK_DEFERRED_REQUIRES_REPO", path, 0, "hook allowDeferred requires repository")
			}
			if !filepath.IsAbs(h.Path) && !strings.HasPrefix(h.Path, "/") {
				addErr(diags, "HOOK_ABSOLUTE_PATH_REQUIRED", path, 0,
					fmt.Sprintf("hook path %q without repository must be an absolute path", h.Path))
			}
		}
	}
}

func validateRequiredRepos(reqs, declared []RepoRef, path string, diags *[]Diagnostic) {
	for _, r := range reqs {
		if !repoDeclared(r, declared) {
			addErr(diags, "UNKNOWN_REQUIRED_REPO", path, 0,
				fmt.Sprintf("requiredRepo %s/%s is not declared in factory.yaml repositories", r.Owner, r.Name))
		}
	}
}

func repoDeclared(target RepoRef, declared []RepoRef) bool {
	for _, d := range declared {
		if d.Owner == target.Owner && d.Name == target.Name {
			if target.CodeForge == "" || d.CodeForge == "" || d.CodeForge == target.CodeForge {
				return true
			}
		}
	}
	return false
}

func validateStageName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("stage name must be non-empty")
	}
	if strings.Contains(name, "/") {
		return fmt.Errorf("stage name %q must not contain '/'", name)
	}
	switch name {
	case "start", "end", "foreman":
		return fmt.Errorf("stage name %q is reserved", name)
	}
	return nil
}

func validStageKind(k string) bool {
	switch k {
	case "agent", "prompt", "command", "parallel", "fan_in", "scope":
		return true
	default:
		return false
	}
}

func validWorkspaceIsolation(v string) bool {
	switch v {
	case "local_repo", "readonly_shared", "worktree", "container", "cloud", "microvm":
		return true
	default:
		return false
	}
}

func validOnFailure(v string) bool {
	return v == "exit" || v == "route" || v == "succeed"
}

func resolveWorkerAlias(ref string, workers map[string]*CompiledWorker) string {
	if ref == "" {
		return ""
	}
	if _, ok := workers[ref]; ok {
		return ref
	}
	if _, ok := workers["@"+ref]; ok {
		return "@" + ref
	}
	return ref
}

func splitAliasRef(ref string) (alias, name string, ok bool) {
	clean := strings.TrimPrefix(strings.TrimSpace(ref), "@")
	idx := strings.Index(clean, "/")
	if idx <= 0 || idx >= len(clean)-1 {
		return "", "", false
	}
	return clean[:idx], clean[idx+1:], true
}

func cloneHarness(h *HarnessConfig) *HarnessConfig {
	if h == nil {
		return nil
	}
	cp := *h
	return &cp
}

func mergeHarness(base, over *HarnessConfig) *HarnessConfig {
	if over == nil {
		return cloneHarness(base)
	}
	if base == nil || (over.Type != "" && base.Type != "" && over.Type != base.Type) {
		return cloneHarness(over)
	}
	out := *base
	if over.Type != "" {
		out.Type = over.Type
	}
	if over.Model != "" {
		out.Model = over.Model
	}
	if over.ReasoningLevel != "" {
		out.ReasoningLevel = over.ReasoningLevel
	}
	if over.Auth != "" {
		out.Auth = over.Auth
	}
	return &out
}

func cloneMCP(src map[string]MCPServerConfig) map[string]MCPServerConfig {
	if src == nil {
		return nil
	}
	dst := make(map[string]MCPServerConfig, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func sortedImportKeys(m map[string]*resolvedImportAlias) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func addErr(diags *[]Diagnostic, code, path string, line int, msg string) {
	*diags = append(*diags, Diagnostic{
		Severity: SeverityError,
		Code:     code,
		Path:     path,
		Line:     line,
		Message:  msg,
	})
}

func addWarn(diags *[]Diagnostic, code, path string, line int, msg string) {
	*diags = append(*diags, Diagnostic{
		Severity: SeverityWarning,
		Code:     code,
		Path:     path,
		Line:     line,
		Message:  msg,
	})
}

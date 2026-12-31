package blueprint

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ErrSymlinkRejected indicates a symlink or reparse point was encountered in a Factory tree.
var ErrSymlinkRejected = errors.New("blueprint: symlink rejected")

// ErrPathEscape indicates a relative path attempted to escape the Factory root directory.
var ErrPathEscape = errors.New("blueprint: path escapes factory root")

// ErrDuplicateYAMLKey indicates a YAML mapping declared the same key more than once.
var ErrDuplicateYAMLKey = errors.New("blueprint: duplicate YAML key")

// MCPServerConfig describes a stdio or remote HTTP MCP server attached to a worker.
type MCPServerConfig struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

type rawFactoryTree struct {
	rootDir     string
	factoryFile string
	factory     *rawFactoryDoc
	workers     map[string]*rawWorkerDoc
	skills      []rawSkillFile
	runners     map[string]*rawRunnerDoc
	automations map[string]*rawAutomationDoc
	webhooks    map[string]*rawWebhookDoc
	scorers     map[string]*rawScorerDoc
	imports     map[string]*rawImportDoc
	benchmarks  map[string]*rawBenchmarkSuite
	exports     *rawComponentExports
	settings    map[string]*rawSettingsDoc
	blueprints  map[string]*rawBlueprintDoc
}

type rawFactoryDoc struct {
	schemaVersion  string
	name           string
	description    string
	safetyPreset   string
	codeForges     []string
	repositories   []RepoRef
	secrets        []string
	mcpServers     map[string]MCPServerConfig
	hooks          []HookSource
	networkPolicy  *NetworkPolicy
	extends        []string
	hasWorkerDefs  bool
	hasAgentDefs   bool
	workerDefaults *rawWorkerDefaults
	scorerDefaults *rawScorerDefaults
	blueprint      *rawBlueprintDoc
	extensions     map[string]any
}

type rawWorkerDefaults struct {
	model         string
	hasModel      bool
	harness       *HarnessConfig
	hasHarness    bool
	runner        string
	secrets       []string
	hasSecrets    bool
	mcpServers    map[string]MCPServerConfig
	hasMCP        bool
	hooks         []HookSource
	hasHooks      bool
	budget        *WorkerBudgetConfig
	toolPolicy    *ToolPolicyConfig
	networkPolicy *NetworkPolicy
	extensions    map[string]any
}

type rawScorerDefaults struct {
	model      string
	runner     string
	secrets    []string
	mcpServers map[string]MCPServerConfig
	extensions map[string]any
}

type rawSettingsDoc struct {
	name           string
	path           string
	secrets        []string
	mcpServers     map[string]MCPServerConfig
	hooks          []HookSource
	networkPolicy  *NetworkPolicy
	hasWorkerDefs  bool
	hasAgentDefs   bool
	workerDefaults *rawWorkerDefaults
	scorerDefaults *rawScorerDefaults
}

type rawWorkerDoc struct {
	name              string
	path              string
	extends           string
	params            map[string]string
	description       string
	workerRole        string
	hasWorkerRole     bool
	spawnableBy       []string
	hasSpawnableBy    bool
	model             string
	hasModel          bool
	harness           *HarnessConfig
	hasHarness        bool
	runner            string
	hasRunner         bool
	maxConcurrentRuns int
	budget            *WorkerBudgetConfig
	toolPolicy        *ToolPolicyConfig
	secrets           []string
	hasSecrets        bool
	mcpServers        map[string]MCPServerConfig
	hasMCP            bool
	requiredRepos     []RepoRef
	hooks             []HookSource
	hasHooks          bool
	networkPolicy     *NetworkPolicy
	hasNetworkPolicy  bool
	body              string
	skills            []rawSkillFile
	extensions        map[string]any
	fromImport        string
}

type rawSkillFile struct {
	name    string
	relPath string
	absPath string
	content []byte
	sha256  string
	source  string
}

type rawBlueprintDoc struct {
	path            string
	extends         string
	params          map[string]map[string]string
	staffing        map[string]string
	workerReplaces  map[string]string
	gateOverrides   map[string]map[string]*rawGateDef
	worker          string
	onFailure       string
	maxTotalVisits  int
	defaultFidelity string
	defaultRetry    StageRetry
	checkpoint      CompiledCheckpointConfig
	modelStylesheet string
	start           []rawTransitionDef
	stages          map[string]*rawStageDef
	stageOrder      []string
	extensions      map[string]any
}

type rawStageDef struct {
	key                string
	displayName        string
	description        string
	kind               string
	worker             string
	extends            string
	params             map[string]map[string]string
	staffing           map[string]string
	workerReplaces     map[string]string
	gateOverrides      map[string]map[string]*rawGateDef
	classes            []string
	model              string
	hasModel           bool
	harness            *HarnessConfig
	hasHarness         bool
	runner             string
	workspaceIsolation string
	goalGate           bool
	onFailure          string
	retryTarget        string
	maxVisits          int
	fidelity           string
	threadID           string
	concurrency        *StageConcurrency
	retry              *StageRetry
	promptText         string
	promptFile         string
	hasPrompt          bool
	script             string
	inputs             string
	outputs            string
	outputsSchema      map[string]any
	outputsSchemaRef   string
	checks             *CompiledChecks
	gates              []rawGateDef
	to                 []rawTransitionDef
	hasTo              bool
	start              []rawTransitionDef
	hasStart           bool
	stages             map[string]*rawStageDef
	stageOrder         []string
	maxParallel        int
	joinPolicy         string
	branches           []*rawStageDef
	line               int
	extensions         map[string]any
}

type rawTransitionDef struct {
	stage         string
	condition     string
	when          string
	label         string
	weight        int
	unconditional bool
	line          int
	extensions    map[string]any
}

type rawGateDef struct {
	name             string
	removed          bool
	mode             string
	when             string
	hasWhen          bool
	prompt           string
	outputs          string
	questionType     string
	options          []CompiledGateOption
	timeout          string
	onTimeout        string
	defaultChoice    string
	requiredQuorum   int
	allowSelfApprove bool
}

type rawRunnerDoc struct {
	name                         string
	path                         string
	extends                      string
	description                  string
	os                           string
	arch                         string
	dockerImage                  string
	registryCredentialSecretName string
	macVersion                   string
	hasLinux                     bool
	hasMac                       bool
	setupCommands                []string
	vcpus                        int
	memoryGB                     int
	computerUse                  bool
	extensions                   map[string]any
}

type rawAutomationDoc struct {
	name          string
	path          string
	extends       string
	displayName   string
	enabled       bool
	worker        string
	stage         string
	model         string
	hasModel      bool
	harness       *HarnessConfig
	hasHarness    bool
	runner        string
	secrets       []string
	hasSecrets    bool
	hasMCP        bool
	requiredRepos []RepoRef
	triggers      []AutomationTrigger
	body          string
	extensions    map[string]any
}

// AutomationTrigger represents one event or cron schedule trigger in automation.md.
type AutomationTrigger struct {
	Provider     string         `json:"provider"`
	Event        string         `json:"event"`
	Filter       map[string]any `json:"filter,omitempty"`
	ScheduleName string         `json:"schedule_name,omitempty"`
	ScheduleCron string         `json:"schedule_cron,omitempty"`
	HasSchedule  bool           `json:"has_schedule,omitempty"`
}

type rawWebhookDoc struct {
	name             string
	path             string
	authMode         string
	signatureScheme  string
	secretName       string
	deliveryIDHeader string
	enabled          bool
	extensions       map[string]any
}

// ScorerLabel defines one classification bucket and score in scorer.md.
type ScorerLabel struct {
	Value       string  `json:"value"`
	Score       float64 `json:"score"`
	Description string  `json:"description,omitempty"`
}

type rawScorerDoc struct {
	slug         string
	path         string
	extends      string
	name         string
	description  string
	workers      []string
	stages       []string
	scopeMode    string
	output       string
	labels       []ScorerLabel
	passingScore float64
	hasPassing   bool
	samplingRate float64
	model        string
	runner       string
	rubric       string
	extensions   map[string]any
}

func loadFactoryTree(rootDir string, requireFactoryYAML bool) (*rawFactoryTree, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve factory root: %w", err)
	}
	if err := rejectSymlink(absRoot); err != nil {
		return nil, err
	}

	tree := &rawFactoryTree{
		rootDir:     absRoot,
		workers:     make(map[string]*rawWorkerDoc),
		runners:     make(map[string]*rawRunnerDoc),
		automations: make(map[string]*rawAutomationDoc),
		webhooks:    make(map[string]*rawWebhookDoc),
		scorers:     make(map[string]*rawScorerDoc),
		imports:     make(map[string]*rawImportDoc),
		benchmarks:  make(map[string]*rawBenchmarkSuite),
		settings:    make(map[string]*rawSettingsDoc),
		blueprints:  make(map[string]*rawBlueprintDoc),
	}

	factoryPath := filepath.Join(absRoot, "factory.yaml")
	if _, err := os.Lstat(factoryPath); err == nil {
		raw, err := readFileNoSymlink(absRoot, factoryPath)
		if err != nil {
			return nil, err
		}
		doc, err := parseFactoryYAML(factoryPath, raw)
		if err != nil {
			return nil, err
		}
		tree.factoryFile = factoryPath
		tree.factory = doc
	} else if requireFactoryYAML {
		return nil, fmt.Errorf("missing required factory.yaml at %s: %w", absRoot, err)
	}

	exportsPath := filepath.Join(absRoot, "warp-factory-component-exports.yaml")
	if _, err := os.Lstat(exportsPath); err == nil {
		raw, err := readFileNoSymlink(absRoot, exportsPath)
		if err != nil {
			return nil, err
		}
		exp, err := parseComponentExportsYAML(exportsPath, raw)
		if err != nil {
			return nil, err
		}
		tree.exports = exp
	}

	if err := loadWorkersDir(absRoot, tree.workers); err != nil {
		return nil, err
	}
	skills, err := loadSkillsDir(absRoot, filepath.Join(absRoot, "skills"), "local")
	if err != nil {
		return nil, err
	}
	tree.skills = skills

	if err := loadRunnersDir(absRoot, tree.runners); err != nil {
		return nil, err
	}
	if err := loadAutomationsDir(absRoot, tree.automations); err != nil {
		return nil, err
	}
	if err := loadWebhooksDir(absRoot, tree.webhooks); err != nil {
		return nil, err
	}
	if err := loadScorersDir(absRoot, tree.scorers); err != nil {
		return nil, err
	}
	if err := loadImportsDir(absRoot, tree.imports); err != nil {
		return nil, err
	}
	if err := loadSettingsDir(absRoot, tree.settings); err != nil {
		return nil, err
	}
	if err := loadSharedBlueprintsDir(absRoot, tree.blueprints); err != nil {
		return nil, err
	}
	benches, err := loadBenchmarks(absRoot)
	if err != nil {
		return nil, err
	}
	tree.benchmarks = benches
	return tree, nil
}

func parseStrictYAMLMapping(raw []byte, path string) (*yaml.Node, error) {
	norm := normalizeNewlines(raw)
	var doc yaml.Node
	if err := yaml.Unmarshal(norm, &doc); err != nil {
		return nil, fmt.Errorf("%s: parse yaml: %w", path, err)
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return &yaml.Node{Kind: yaml.MappingNode}, nil
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return &yaml.Node{Kind: yaml.MappingNode}, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: expected YAML mapping at document root", path, root.Line)
	}
	if err := checkDuplicateYAMLKeys(root, path); err != nil {
		return nil, err
	}
	return root, nil
}

func checkDuplicateYAMLKeys(node *yaml.Node, path string) error {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.MappingNode:
		seen := make(map[string]int, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			k := node.Content[i]
			v := node.Content[i+1]
			if prevLine, dup := seen[k.Value]; dup {
				return fmt.Errorf("%w: %s:%d: duplicate key %q (first declared at line %d)",
					ErrDuplicateYAMLKey, path, k.Line, k.Value, prevLine)
			}
			seen[k.Value] = k.Line
			if err := checkDuplicateYAMLKeys(v, path); err != nil {
				return err
			}
		}
	case yaml.SequenceNode, yaml.DocumentNode:
		for _, child := range node.Content {
			if err := checkDuplicateYAMLKeys(child, path); err != nil {
				return err
			}
		}
	}
	return nil
}

func parseFrontmatterMarkdown(raw []byte, path string) (*yaml.Node, string, error) {
	norm := string(normalizeNewlines(raw))
	if !strings.HasPrefix(norm, "---\n") && norm != "---" {
		return nil, "", fmt.Errorf("%s:1: missing opening YAML frontmatter fence '---'", path)
	}
	rest := norm[4:]
	lines := strings.Split(rest, "\n")
	closeIdx := -1
	for i, ln := range lines {
		if strings.TrimRight(ln, " \t") == "---" {
			closeIdx = i
			break
		}
	}
	if closeIdx < 0 {
		return nil, "", fmt.Errorf("%s: missing closing YAML frontmatter fence '---'", path)
	}
	fmText := strings.Join(lines[:closeIdx], "\n")
	body := strings.TrimSpace(strings.Join(lines[closeIdx+1:], "\n"))
	if strings.TrimSpace(fmText) == "" {
		return &yaml.Node{Kind: yaml.MappingNode}, body, nil
	}
	node, err := parseStrictYAMLMapping([]byte(fmText), path)
	if err != nil {
		return nil, "", err
	}
	return node, body, nil
}

func normalizeNewlines(raw []byte) []byte {
	s := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(s, []byte("\r"), []byte("\n"))
}

func isSymlinkOrReparse(mode fs.FileMode) bool {
	if mode&os.ModeSymlink != 0 {
		return true
	}
	return runtime.GOOS == "windows" && mode&os.ModeIrregular != 0
}

func rejectSymlink(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if isSymlinkOrReparse(info.Mode()) {
		return fmt.Errorf("%w: %s", ErrSymlinkRejected, path)
	}
	return nil
}

func resolveSafeUnderRoot(rootDir, relOrAbs string) (string, error) {
	if strings.ContainsRune(relOrAbs, '\x00') {
		return "", fmt.Errorf("%w: NUL byte in path", ErrPathEscape)
	}
	var target string
	if filepath.IsAbs(relOrAbs) {
		target = filepath.Clean(relOrAbs)
	} else {
		target = filepath.Clean(filepath.Join(rootDir, filepath.FromSlash(relOrAbs)))
	}
	rel, err := filepath.Rel(rootDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: %q escapes %q", ErrPathEscape, relOrAbs, rootDir)
	}
	cur := rootDir
	if rel != "." {
		for _, seg := range strings.Split(rel, string(filepath.Separator)) {
			cur = filepath.Join(cur, seg)
			info, err := os.Lstat(cur)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return "", err
			}
			if isSymlinkOrReparse(info.Mode()) {
				return "", fmt.Errorf("%w: %s", ErrSymlinkRejected, cur)
			}
		}
	}
	return target, nil
}

func readFileNoSymlink(rootDir, path string) ([]byte, error) {
	safe, err := resolveSafeUnderRoot(rootDir, path)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(safe)
	if err != nil {
		return nil, err
	}
	if isSymlinkOrReparse(info.Mode()) {
		return nil, fmt.Errorf("%w: %s", ErrSymlinkRejected, safe)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("blueprint: %s is not a regular file", safe)
	}
	return os.ReadFile(safe)
}

func readDirNoSymlink(rootDir, dir string) ([]os.DirEntry, bool, error) {
	safe, err := resolveSafeUnderRoot(rootDir, dir)
	if err != nil {
		return nil, false, err
	}
	info, err := os.Lstat(safe)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if isSymlinkOrReparse(info.Mode()) {
		return nil, false, fmt.Errorf("%w: %s", ErrSymlinkRejected, safe)
	}
	if !info.IsDir() {
		return nil, false, fmt.Errorf("blueprint: %s is not a directory", safe)
	}
	entries, err := os.ReadDir(safe)
	if err != nil {
		return nil, false, err
	}
	for _, e := range entries {
		if isSymlinkOrReparse(e.Type()) {
			return nil, false, fmt.Errorf("%w: %s", ErrSymlinkRejected, filepath.Join(safe, e.Name()))
		}
	}
	return entries, true, nil
}

func loadSkillsDir(rootDir, dir, source string) ([]rawSkillFile, error) {
	if _, exists, err := readDirNoSymlink(rootDir, dir); err != nil || !exists {
		return nil, err
	}
	var out []rawSkillFile
	var walk func(cur string) error
	walk = func(cur string) error {
		entries, exists, err := readDirNoSymlink(rootDir, cur)
		if err != nil || !exists {
			return err
		}
		for _, e := range entries {
			full := filepath.Join(cur, e.Name())
			if e.IsDir() {
				if err := walk(full); err != nil {
					return err
				}
				continue
			}
			if e.Name() != "SKILL.md" {
				continue
			}
			content, err := readFileNoSymlink(rootDir, full)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, full)
			relSlash := filepath.ToSlash(rel)
			skillName := extractSkillName(content, filepath.Base(filepath.Dir(full)))
			sum := sha256.Sum256(content)
			out = append(out, rawSkillFile{
				name:    skillName,
				relPath: relSlash,
				absPath: full,
				content: content,
				sha256:  hex.EncodeToString(sum[:]),
				source:  source,
			})
		}
		return nil
	}
	if err := walk(dir); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].relPath < out[j].relPath })
	return out, nil
}

func extractSkillName(content []byte, fallback string) string {
	fm, _, err := parseFrontmatterMarkdown(content, "SKILL.md")
	if err == nil && fm != nil {
		for i := 0; i < len(fm.Content); i += 2 {
			if fm.Content[i].Value == "name" {
				if v := strings.TrimSpace(fm.Content[i+1].Value); v != "" {
					return v
				}
			}
		}
	}
	return fallback
}

func loadWorkersDir(rootDir string, dst map[string]*rawWorkerDoc) error {
	base := filepath.Join(rootDir, "workers")
	entries, exists, err := readDirNoSymlink(rootDir, base)
	if err != nil || !exists {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), "@") {
			aliasDir := filepath.Join(base, e.Name())
			subEntries, _, err := readDirNoSymlink(rootDir, aliasDir)
			if err != nil {
				return err
			}
			for _, se := range subEntries {
				if !se.IsDir() {
					continue
				}
				name := e.Name() + "/" + se.Name()
				wDir := filepath.Join(aliasDir, se.Name())
				wDoc, err := loadSingleWorker(rootDir, name, wDir)
				if err != nil {
					return err
				}
				dst[name] = wDoc
			}
			continue
		}
		wDir := filepath.Join(base, e.Name())
		wDoc, err := loadSingleWorker(rootDir, e.Name(), wDir)
		if err != nil {
			return err
		}
		dst[e.Name()] = wDoc
	}
	return nil
}

func loadSingleWorker(rootDir, name, wDir string) (*rawWorkerDoc, error) {
	file := filepath.Join(wDir, "worker.md")
	raw, err := readFileNoSymlink(rootDir, file)
	if err != nil {
		return nil, err
	}
	doc, err := parseWorkerMD(name, file, raw)
	if err != nil {
		return nil, err
	}
	skills, err := loadSkillsDir(rootDir, filepath.Join(wDir, "skills"), "worker:"+name)
	if err != nil {
		return nil, err
	}
	doc.skills = skills
	return doc, nil
}

func loadRunnersDir(rootDir string, dst map[string]*rawRunnerDoc) error {
	base := filepath.Join(rootDir, "runners")
	entries, exists, err := readDirNoSymlink(rootDir, base)
	if err != nil || !exists {
		return err
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "@") {
			subDir := filepath.Join(base, e.Name())
			subs, _, err := readDirNoSymlink(rootDir, subDir)
			if err != nil {
				return err
			}
			for _, se := range subs {
				if se.IsDir() || !isYAMLFile(se.Name()) {
					continue
				}
				name := e.Name() + "/" + trimYAMLExt(se.Name())
				p := filepath.Join(subDir, se.Name())
				raw, err := readFileNoSymlink(rootDir, p)
				if err != nil {
					return err
				}
				r, err := parseRunnerYAML(name, p, raw)
				if err != nil {
					return err
				}
				dst[name] = r
			}
			continue
		}
		if e.IsDir() || !isYAMLFile(e.Name()) {
			continue
		}
		name := trimYAMLExt(e.Name())
		p := filepath.Join(base, e.Name())
		raw, err := readFileNoSymlink(rootDir, p)
		if err != nil {
			return err
		}
		r, err := parseRunnerYAML(name, p, raw)
		if err != nil {
			return err
		}
		dst[name] = r
	}
	return nil
}

func loadAutomationsDir(rootDir string, dst map[string]*rawAutomationDoc) error {
	base := filepath.Join(rootDir, "automations")
	entries, exists, err := readDirNoSymlink(rootDir, base)
	if err != nil || !exists {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), "@") {
			subDir := filepath.Join(base, e.Name())
			subs, _, err := readDirNoSymlink(rootDir, subDir)
			if err != nil {
				return err
			}
			for _, se := range subs {
				if !se.IsDir() {
					continue
				}
				name := e.Name() + "/" + se.Name()
				p := filepath.Join(subDir, se.Name(), "automation.md")
				raw, err := readFileNoSymlink(rootDir, p)
				if err != nil {
					return err
				}
				a, err := parseAutomationMD(name, p, raw)
				if err != nil {
					return err
				}
				dst[name] = a
			}
			continue
		}
		p := filepath.Join(base, e.Name(), "automation.md")
		raw, err := readFileNoSymlink(rootDir, p)
		if err != nil {
			return err
		}
		a, err := parseAutomationMD(e.Name(), p, raw)
		if err != nil {
			return err
		}
		dst[e.Name()] = a
	}
	return nil
}

func loadWebhooksDir(rootDir string, dst map[string]*rawWebhookDoc) error {
	base := filepath.Join(rootDir, "webhooks")
	entries, exists, err := readDirNoSymlink(rootDir, base)
	if err != nil || !exists {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !isYAMLFile(e.Name()) {
			continue
		}
		name := trimYAMLExt(e.Name())
		p := filepath.Join(base, e.Name())
		raw, err := readFileNoSymlink(rootDir, p)
		if err != nil {
			return err
		}
		w, err := parseWebhookYAML(name, p, raw)
		if err != nil {
			return err
		}
		dst[name] = w
	}
	return nil
}

func loadScorersDir(rootDir string, dst map[string]*rawScorerDoc) error {
	base := filepath.Join(rootDir, "scorers")
	entries, exists, err := readDirNoSymlink(rootDir, base)
	if err != nil || !exists {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), "@") {
			subDir := filepath.Join(base, e.Name())
			subs, _, err := readDirNoSymlink(rootDir, subDir)
			if err != nil {
				return err
			}
			for _, se := range subs {
				if !se.IsDir() {
					continue
				}
				slug := e.Name() + "/" + se.Name()
				p := filepath.Join(subDir, se.Name(), "scorer.md")
				raw, err := readFileNoSymlink(rootDir, p)
				if err != nil {
					return err
				}
				s, err := parseScorerMD(slug, p, raw)
				if err != nil {
					return err
				}
				dst[slug] = s
			}
			continue
		}
		p := filepath.Join(base, e.Name(), "scorer.md")
		raw, err := readFileNoSymlink(rootDir, p)
		if err != nil {
			return err
		}
		s, err := parseScorerMD(e.Name(), p, raw)
		if err != nil {
			return err
		}
		dst[e.Name()] = s
	}
	return nil
}

func loadSettingsDir(rootDir string, dst map[string]*rawSettingsDoc) error {
	base := filepath.Join(rootDir, "settings")
	entries, exists, err := readDirNoSymlink(rootDir, base)
	if err != nil || !exists {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !isYAMLFile(e.Name()) {
			continue
		}
		name := trimYAMLExt(e.Name())
		p := filepath.Join(base, e.Name())
		raw, err := readFileNoSymlink(rootDir, p)
		if err != nil {
			return err
		}
		sd, err := parseSettingsYAML(name, p, raw)
		if err != nil {
			return err
		}
		dst[name] = sd
	}
	return nil
}

func loadSharedBlueprintsDir(rootDir string, dst map[string]*rawBlueprintDoc) error {
	base := filepath.Join(rootDir, "blueprints")
	entries, exists, err := readDirNoSymlink(rootDir, base)
	if err != nil || !exists {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !isYAMLFile(e.Name()) {
			continue
		}
		name := trimYAMLExt(e.Name())
		p := filepath.Join(base, e.Name())
		raw, err := readFileNoSymlink(rootDir, p)
		if err != nil {
			return err
		}
		root, err := parseStrictYAMLMapping(raw, p)
		if err != nil {
			return err
		}
		bp, err := decodeBlueprintNode(root, p)
		if err != nil {
			return err
		}
		dst[name] = bp
	}
	return nil
}

func isYAMLFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".yaml" || ext == ".yml"
}

func trimYAMLExt(name string) string {
	return strings.TrimSuffix(name, filepath.Ext(name))
}

func decodeStringSlice(node *yaml.Node, path, field string) ([]string, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s:%d: %s must be a sequence", path, node.Line, field)
	}
	out := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		out = append(out, item.Value)
	}
	return out, nil
}

func decodeHarnessConfig(node *yaml.Node, path string) (*HarnessConfig, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: harness must be a mapping", path, node.Line)
	}
	h := &HarnessConfig{}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			continue
		}
		if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
			continue
		}
		switch k {
		case "type":
			h.Type = strings.TrimSpace(v.Value)
		case "model":
			h.Model = strings.TrimSpace(v.Value)
		case "reasoningLevel":
			h.ReasoningLevel = strings.TrimSpace(v.Value)
		case "auth":
			h.Auth = strings.TrimSpace(v.Value)
		default:
			return nil, fmt.Errorf("%s:%d: unknown harness key %q", path, node.Content[i].Line, k)
		}
	}
	return h, nil
}

func decodeRepoRefs(node *yaml.Node, path string) ([]RepoRef, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s:%d: repositories must be a sequence", path, node.Line)
	}
	out := make([]RepoRef, 0, len(node.Content))
	for _, item := range node.Content {
		if item.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s:%d: repository entry must be a mapping", path, item.Line)
		}
		var r RepoRef
		for i := 0; i < len(item.Content); i += 2 {
			k, v := item.Content[i].Value, item.Content[i+1]
			if strings.HasPrefix(k, "x-") {
				continue
			}
			switch k {
			case "owner":
				r.Owner = strings.TrimSpace(v.Value)
			case "name":
				r.Name = strings.TrimSpace(v.Value)
			case "codeForge":
				r.CodeForge = strings.TrimSpace(v.Value)
			case "deferred":
				var b bool
				_ = v.Decode(&b)
				r.Deferred = b
			default:
				return nil, fmt.Errorf("%s:%d: unknown repository key %q", path, item.Content[i].Line, k)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func decodeHooks(node *yaml.Node, path, origin string) ([]HookSource, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s:%d: hooks must be a sequence", path, node.Line)
	}
	out := make([]HookSource, 0, len(node.Content))
	for _, item := range node.Content {
		if item.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s:%d: hook entry must be a mapping", path, item.Line)
		}
		hs := HookSource{OnAsk: "deny", SourceOrigin: origin}
		for i := 0; i < len(item.Content); i += 2 {
			k, v := item.Content[i].Value, item.Content[i+1]
			if strings.HasPrefix(k, "x-") {
				continue
			}
			switch k {
			case "format":
				hs.Format = strings.TrimSpace(v.Value)
			case "path":
				hs.Path = strings.TrimSpace(v.Value)
			case "strict":
				_ = v.Decode(&hs.Strict)
			case "onAsk":
				hs.OnAsk = strings.TrimSpace(v.Value)
			case "allowDeferred":
				_ = v.Decode(&hs.AllowDeferred)
			case "repository":
				if v.Kind != yaml.MappingNode {
					return nil, fmt.Errorf("%s:%d: hook repository must be a mapping", path, v.Line)
				}
				ref := &RepoRef{}
				for j := 0; j < len(v.Content); j += 2 {
					rk, rv := v.Content[j].Value, v.Content[j+1]
					switch rk {
					case "owner":
						ref.Owner = strings.TrimSpace(rv.Value)
					case "name":
						ref.Name = strings.TrimSpace(rv.Value)
					case "codeForge":
						ref.CodeForge = strings.TrimSpace(rv.Value)
					}
				}
				hs.Repository = ref
			default:
				return nil, fmt.Errorf("%s:%d: unknown hook key %q", path, item.Content[i].Line, k)
			}
		}
		out = append(out, hs)
	}
	return out, nil
}

func decodeNetworkPolicy(node *yaml.Node, path string) (*NetworkPolicy, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: networkPolicy must be a mapping", path, node.Line)
	}
	np := &NetworkPolicy{}
	if len(node.Content) == 0 {
		np.DenyAll = true
		return np, nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			continue
		}
		switch k {
		case "allowedHosts":
			hosts, err := decodeStringSlice(v, path, "allowedHosts")
			if err != nil {
				return nil, err
			}
			np.AllowedHosts = hosts
		default:
			var ignored any
			_ = v.Decode(&ignored)
		}
	}
	return np, nil
}

func decodeMCPServers(node *yaml.Node, path string) (map[string]MCPServerConfig, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: mcpServers must be a mapping", path, node.Line)
	}
	out := make(map[string]MCPServerConfig, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		name, v := node.Content[i].Value, node.Content[i+1]
		var cfg MCPServerConfig
		if err := v.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("%s:%d: decode mcpServer %q: %w", path, v.Line, name, err)
		}
		out[name] = cfg
	}
	return out, nil
}

func decodeBudgetConfig(node *yaml.Node, path string) (*WorkerBudgetConfig, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: budget must be a mapping", path, node.Line)
	}
	b := &WorkerBudgetConfig{}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		switch k {
		case "maxWeightedTokens":
			_ = v.Decode(&b.MaxWeightedTokens)
		case "maxTurns":
			_ = v.Decode(&b.MaxTurns)
		case "maxCostMicroCents":
			_ = v.Decode(&b.MaxCostMicroCents)
		case "softWarnRatio":
			_ = v.Decode(&b.SoftWarnRatio)
		}
	}
	return b, nil
}

func decodeToolPolicy(node *yaml.Node, path string) (*ToolPolicyConfig, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: toolPolicy must be a mapping", path, node.Line)
	}
	tp := &ToolPolicyConfig{}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		switch k {
		case "mode":
			tp.Mode = strings.TrimSpace(v.Value)
		case "deniedTools":
			list, err := decodeStringSlice(v, path, "deniedTools")
			if err != nil {
				return nil, err
			}
			tp.DeniedTools = list
		}
	}
	return tp, nil
}

func decodeWorkerDefaultsNode(node *yaml.Node, path string) (*rawWorkerDefaults, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: workerDefaults must be a mapping", path, node.Line)
	}
	wd := &rawWorkerDefaults{extensions: make(map[string]any)}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			wd.extensions[k] = ext
			continue
		}
		switch k {
		case "model":
			if v.Tag != "!!null" {
				wd.hasModel = true
				wd.model = strings.TrimSpace(v.Value)
			}
		case "harness":
			if v.Tag != "!!null" {
				h, err := decodeHarnessConfig(v, path)
				if err != nil {
					return nil, err
				}
				wd.hasHarness = true
				wd.harness = h
			}
		case "runner":
			if v.Tag != "!!null" {
				wd.runner = strings.TrimSpace(v.Value)
			}
		case "secrets":
			list, err := decodeStringSlice(v, path, "secrets")
			if err != nil {
				return nil, err
			}
			wd.hasSecrets = true
			wd.secrets = list
		case "mcpServers":
			m, err := decodeMCPServers(v, path)
			if err != nil {
				return nil, err
			}
			wd.hasMCP = true
			wd.mcpServers = m
		case "hooks":
			hs, err := decodeHooks(v, path, "worker_defaults")
			if err != nil {
				return nil, err
			}
			wd.hasHooks = true
			wd.hooks = hs
		case "budget":
			b, err := decodeBudgetConfig(v, path)
			if err != nil {
				return nil, err
			}
			wd.budget = b
		case "toolPolicy":
			tp, err := decodeToolPolicy(v, path)
			if err != nil {
				return nil, err
			}
			wd.toolPolicy = tp
		case "networkPolicy":
			np, err := decodeNetworkPolicy(v, path)
			if err != nil {
				return nil, err
			}
			wd.networkPolicy = np
		default:
			return nil, fmt.Errorf("%s:%d: unknown workerDefaults key %q", path, node.Content[i].Line, k)
		}
	}
	return wd, nil
}

func parseFactoryYAML(path string, raw []byte) (*rawFactoryDoc, error) {
	root, err := parseStrictYAMLMapping(raw, path)
	if err != nil {
		return nil, err
	}
	doc := &rawFactoryDoc{extensions: make(map[string]any)}
	for i := 0; i < len(root.Content); i += 2 {
		k, v := root.Content[i].Value, root.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			doc.extensions[k] = ext
			continue
		}
		switch k {
		case "schemaVersion":
			doc.schemaVersion = strings.TrimSpace(v.Value)
		case "name":
			doc.name = strings.TrimSpace(v.Value)
		case "description":
			doc.description = v.Value
		case "safetyPreset":
			doc.safetyPreset = strings.TrimSpace(v.Value)
		case "codeForges":
			list, err := decodeStringSlice(v, path, "codeForges")
			if err != nil {
				return nil, err
			}
			doc.codeForges = list
		case "repositories":
			repos, err := decodeRepoRefs(v, path)
			if err != nil {
				return nil, err
			}
			doc.repositories = repos
		case "secrets":
			list, err := decodeStringSlice(v, path, "secrets")
			if err != nil {
				return nil, err
			}
			doc.secrets = list
		case "mcpServers":
			m, err := decodeMCPServers(v, path)
			if err != nil {
				return nil, err
			}
			doc.mcpServers = m
		case "hooks":
			hs, err := decodeHooks(v, path, "factory")
			if err != nil {
				return nil, err
			}
			doc.hooks = hs
		case "networkPolicy":
			np, err := decodeNetworkPolicy(v, path)
			if err != nil {
				return nil, err
			}
			doc.networkPolicy = np
		case "cloudProviders", "integrations":
			var ignored any
			_ = v.Decode(&ignored)
		case "extends":
			if v.Kind == yaml.ScalarNode {
				doc.extends = []string{strings.TrimSpace(v.Value)}
			} else {
				list, err := decodeStringSlice(v, path, "extends")
				if err != nil {
					return nil, err
				}
				doc.extends = list
			}
		case "workerDefaults":
			wd, err := decodeWorkerDefaultsNode(v, path)
			if err != nil {
				return nil, err
			}
			doc.hasWorkerDefs = true
			doc.workerDefaults = wd
		case "agentDefaults":
			wd, err := decodeWorkerDefaultsNode(v, path)
			if err != nil {
				return nil, err
			}
			doc.hasAgentDefs = true
			if !doc.hasWorkerDefs {
				doc.workerDefaults = wd
			}
		case "scorerDefaults":
			if v.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("%s:%d: scorerDefaults must be a mapping", path, v.Line)
			}
			sd := &rawScorerDefaults{extensions: make(map[string]any)}
			for j := 0; j < len(v.Content); j += 2 {
				sk, sv := v.Content[j].Value, v.Content[j+1]
				if strings.HasPrefix(sk, "x-") {
					var ext any
					_ = sv.Decode(&ext)
					sd.extensions[sk] = ext
					continue
				}
				switch sk {
				case "model":
					sd.model = strings.TrimSpace(sv.Value)
				case "runner":
					sd.runner = strings.TrimSpace(sv.Value)
				case "secrets":
					sd.secrets, err = decodeStringSlice(sv, path, "scorerDefaults.secrets")
					if err != nil {
						return nil, err
					}
				case "mcpServers":
					sd.mcpServers, err = decodeMCPServers(sv, path)
					if err != nil {
						return nil, err
					}
				default:
					return nil, fmt.Errorf("%s:%d: unknown scorerDefaults key %q", path, v.Content[j].Line, sk)
				}
			}
			doc.scorerDefaults = sd
		case "blueprint":
			bp, err := decodeBlueprintNode(v, path)
			if err != nil {
				return nil, err
			}
			doc.blueprint = bp
		default:
			return nil, fmt.Errorf("%s:%d: unknown factory.yaml key %q", path, root.Content[i].Line, k)
		}
	}
	return doc, nil
}

func parseSettingsYAML(name, path string, raw []byte) (*rawSettingsDoc, error) {
	root, err := parseStrictYAMLMapping(raw, path)
	if err != nil {
		return nil, err
	}
	sd := &rawSettingsDoc{name: name, path: path}
	for i := 0; i < len(root.Content); i += 2 {
		k, v := root.Content[i].Value, root.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			continue
		}
		switch k {
		case "schemaVersion", "name", "repositories", "codeForges", "blueprint":
			return nil, fmt.Errorf("%s:%d: settings block cannot declare factory identity key %q",
				path, root.Content[i].Line, k)
		case "secrets":
			sd.secrets, err = decodeStringSlice(v, path, "secrets")
			if err != nil {
				return nil, err
			}
		case "mcpServers":
			sd.mcpServers, err = decodeMCPServers(v, path)
			if err != nil {
				return nil, err
			}
		case "hooks":
			sd.hooks, err = decodeHooks(v, path, "settings")
			if err != nil {
				return nil, err
			}
		case "networkPolicy":
			sd.networkPolicy, err = decodeNetworkPolicy(v, path)
			if err != nil {
				return nil, err
			}
		case "workerDefaults":
			sd.hasWorkerDefs = true
			sd.workerDefaults, err = decodeWorkerDefaultsNode(v, path)
			if err != nil {
				return nil, err
			}
		case "agentDefaults":
			sd.hasAgentDefs = true
			if !sd.hasWorkerDefs {
				sd.workerDefaults, err = decodeWorkerDefaultsNode(v, path)
				if err != nil {
					return nil, err
				}
			}
		case "scorerDefaults":
			if v.Kind == yaml.MappingNode {
				sc := &rawScorerDefaults{extensions: make(map[string]any)}
				for j := 0; j < len(v.Content); j += 2 {
					switch v.Content[j].Value {
					case "model":
						sc.model = strings.TrimSpace(v.Content[j+1].Value)
					case "runner":
						sc.runner = strings.TrimSpace(v.Content[j+1].Value)
					}
				}
				sd.scorerDefaults = sc
			}
		default:
			return nil, fmt.Errorf("%s:%d: unknown settings key %q", path, root.Content[i].Line, k)
		}
	}
	return sd, nil
}

func parseWorkerMD(name, path string, raw []byte) (*rawWorkerDoc, error) {
	fm, body, err := parseFrontmatterMarkdown(raw, path)
	if err != nil {
		return nil, err
	}
	doc := &rawWorkerDoc{
		name:              name,
		path:              path,
		body:              body,
		maxConcurrentRuns: 1,
		params:            make(map[string]string),
		extensions:        make(map[string]any),
	}
	for i := 0; i < len(fm.Content); i += 2 {
		k, v := fm.Content[i].Value, fm.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			doc.extensions[k] = ext
			continue
		}
		switch k {
		case "extends":
			doc.extends = strings.TrimSpace(v.Value)
		case "params":
			if v.Kind == yaml.MappingNode {
				for j := 0; j < len(v.Content); j += 2 {
					pk, pv := v.Content[j].Value, v.Content[j+1]
					if pv.Kind == yaml.ScalarNode {
						doc.params[pk] = pv.Value
					} else if pv.Kind == yaml.MappingNode {
						for m := 0; m < len(pv.Content); m += 2 {
							if pv.Content[m].Value == "text" {
								doc.params[pk] = pv.Content[m+1].Value
							}
						}
					}
				}
			}
		case "description":
			doc.description = v.Value
		case "workerRole":
			doc.hasWorkerRole = true
			if v.Tag == "!!null" {
				doc.workerRole = "custom"
			} else {
				doc.workerRole = strings.TrimSpace(v.Value)
			}
		case "spawnableBy":
			list, err := decodeStringSlice(v, path, "spawnableBy")
			if err != nil {
				return nil, err
			}
			doc.hasSpawnableBy = true
			doc.spawnableBy = list
		case "model":
			if v.Tag != "!!null" {
				doc.hasModel = true
				doc.model = strings.TrimSpace(v.Value)
			}
		case "harness":
			if v.Tag != "!!null" {
				h, err := decodeHarnessConfig(v, path)
				if err != nil {
					return nil, err
				}
				doc.hasHarness = true
				doc.harness = h
			}
		case "runner":
			if v.Tag != "!!null" {
				doc.hasRunner = true
				doc.runner = strings.TrimSpace(v.Value)
			}
		case "concurrency":
			if v.Kind == yaml.MappingNode {
				for j := 0; j < len(v.Content); j += 2 {
					if v.Content[j].Value == "maxConcurrentRuns" {
						_ = v.Content[j+1].Decode(&doc.maxConcurrentRuns)
					}
				}
			}
		case "budget":
			b, err := decodeBudgetConfig(v, path)
			if err != nil {
				return nil, err
			}
			doc.budget = b
		case "toolPolicy":
			tp, err := decodeToolPolicy(v, path)
			if err != nil {
				return nil, err
			}
			doc.toolPolicy = tp
		case "secrets":
			list, err := decodeStringSlice(v, path, "secrets")
			if err != nil {
				return nil, err
			}
			doc.hasSecrets = true
			doc.secrets = list
		case "mcpServers":
			m, err := decodeMCPServers(v, path)
			if err != nil {
				return nil, err
			}
			doc.hasMCP = true
			doc.mcpServers = m
		case "requiredRepos":
			repos, err := decodeRepoRefs(v, path)
			if err != nil {
				return nil, err
			}
			doc.requiredRepos = repos
		case "hooks":
			hs, err := decodeHooks(v, path, "worker")
			if err != nil {
				return nil, err
			}
			doc.hasHooks = true
			doc.hooks = hs
		case "networkPolicy":
			if v.Tag != "!!null" {
				np, err := decodeNetworkPolicy(v, path)
				if err != nil {
					return nil, err
				}
				doc.hasNetworkPolicy = true
				doc.networkPolicy = np
			}
		default:
			return nil, fmt.Errorf("%s:%d: unknown worker.md key %q", path, fm.Content[i].Line, k)
		}
	}
	return doc, nil
}

func parseRunnerYAML(name, path string, raw []byte) (*rawRunnerDoc, error) {
	root, err := parseStrictYAMLMapping(raw, path)
	if err != nil {
		return nil, err
	}
	doc := &rawRunnerDoc{name: name, path: path, extensions: make(map[string]any)}
	for i := 0; i < len(root.Content); i += 2 {
		k, v := root.Content[i].Value, root.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			doc.extensions[k] = ext
			continue
		}
		switch k {
		case "extends":
			doc.extends = strings.TrimSpace(v.Value)
		case "description":
			doc.description = v.Value
		case "setupCommands":
			list, err := decodeStringSlice(v, path, "setupCommands")
			if err != nil {
				return nil, err
			}
			doc.setupCommands = list
		case "instanceShape":
			if v.Kind == yaml.MappingNode {
				for j := 0; j < len(v.Content); j += 2 {
					switch v.Content[j].Value {
					case "vcpus":
						_ = v.Content[j+1].Decode(&doc.vcpus)
					case "memoryGb":
						_ = v.Content[j+1].Decode(&doc.memoryGB)
					}
				}
			}
		case "capabilities":
			if v.Kind == yaml.MappingNode {
				for j := 0; j < len(v.Content); j += 2 {
					if v.Content[j].Value == "computerUse" {
						_ = v.Content[j+1].Decode(&doc.computerUse)
					}
				}
			}
		case "platform":
			if v.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("%s:%d: platform must be a mapping", path, v.Line)
			}
			for j := 0; j < len(v.Content); j += 2 {
				pk, pv := v.Content[j].Value, v.Content[j+1]
				switch pk {
				case "os":
					doc.os = strings.TrimSpace(pv.Value)
				case "arch":
					doc.arch = strings.TrimSpace(pv.Value)
				case "linux":
					doc.hasLinux = true
					if pv.Kind == yaml.MappingNode {
						for m := 0; m < len(pv.Content); m += 2 {
							switch pv.Content[m].Value {
							case "dockerImage":
								doc.dockerImage = strings.TrimSpace(pv.Content[m+1].Value)
							case "registryCredentialSecretName":
								doc.registryCredentialSecretName = strings.TrimSpace(pv.Content[m+1].Value)
							}
						}
					}
				case "mac":
					doc.hasMac = true
					if pv.Kind == yaml.MappingNode {
						for m := 0; m < len(pv.Content); m += 2 {
							if pv.Content[m].Value == "version" {
								doc.macVersion = strings.TrimSpace(pv.Content[m+1].Value)
							}
						}
					}
				}
			}
		default:
			return nil, fmt.Errorf("%s:%d: unknown runner key %q", path, root.Content[i].Line, k)
		}
	}
	return doc, nil
}

func parseAutomationMD(name, path string, raw []byte) (*rawAutomationDoc, error) {
	fm, body, err := parseFrontmatterMarkdown(raw, path)
	if err != nil {
		return nil, err
	}
	doc := &rawAutomationDoc{name: name, path: path, enabled: true, body: body, extensions: make(map[string]any)}
	for i := 0; i < len(fm.Content); i += 2 {
		k, v := fm.Content[i].Value, fm.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			doc.extensions[k] = ext
			continue
		}
		switch k {
		case "extends":
			doc.extends = strings.TrimSpace(v.Value)
		case "displayName":
			doc.displayName = strings.TrimSpace(v.Value)
		case "enabled":
			_ = v.Decode(&doc.enabled)
		case "worker":
			doc.worker = strings.TrimSpace(v.Value)
		case "stage":
			doc.stage = strings.TrimSpace(v.Value)
		case "model":
			if v.Tag != "!!null" {
				doc.hasModel = true
				doc.model = strings.TrimSpace(v.Value)
			}
		case "harness":
			if v.Tag != "!!null" {
				h, err := decodeHarnessConfig(v, path)
				if err != nil {
					return nil, err
				}
				doc.hasHarness = true
				doc.harness = h
			}
		case "runner":
			if v.Tag != "!!null" {
				doc.runner = strings.TrimSpace(v.Value)
			}
		case "secrets":
			doc.secrets, err = decodeStringSlice(v, path, "secrets")
			if err != nil {
				return nil, err
			}
			doc.hasSecrets = true
		case "mcpServers":
			doc.hasMCP = true
		case "requiredRepos":
			doc.requiredRepos, err = decodeRepoRefs(v, path)
			if err != nil {
				return nil, err
			}
		case "triggers":
			if v.Kind != yaml.SequenceNode {
				return nil, fmt.Errorf("%s:%d: triggers must be a sequence", path, v.Line)
			}
			for _, ti := range v.Content {
				if ti.Kind != yaml.MappingNode {
					return nil, fmt.Errorf("%s:%d: trigger entry must be a mapping", path, ti.Line)
				}
				var tr AutomationTrigger
				for j := 0; j < len(ti.Content); j += 2 {
					tk, tv := ti.Content[j].Value, ti.Content[j+1]
					switch tk {
					case "provider":
						tr.Provider = strings.TrimSpace(tv.Value)
					case "event":
						tr.Event = strings.TrimSpace(tv.Value)
					case "filter":
						_ = tv.Decode(&tr.Filter)
					case "schedule":
						tr.HasSchedule = true
						if tv.Kind == yaml.MappingNode {
							for m := 0; m < len(tv.Content); m += 2 {
								switch tv.Content[m].Value {
								case "name":
									tr.ScheduleName = strings.TrimSpace(tv.Content[m+1].Value)
								case "cron":
									tr.ScheduleCron = strings.TrimSpace(tv.Content[m+1].Value)
								}
							}
						}
					}
				}
				doc.triggers = append(doc.triggers, tr)
			}
		default:
			return nil, fmt.Errorf("%s:%d: unknown automation.md key %q", path, fm.Content[i].Line, k)
		}
	}
	return doc, nil
}

func parseWebhookYAML(name, path string, raw []byte) (*rawWebhookDoc, error) {
	root, err := parseStrictYAMLMapping(raw, path)
	if err != nil {
		return nil, err
	}
	doc := &rawWebhookDoc{
		name:       name,
		path:       path,
		authMode:   "token",
		enabled:    true,
		extensions: make(map[string]any),
	}
	for i := 0; i < len(root.Content); i += 2 {
		k, v := root.Content[i].Value, root.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			doc.extensions[k] = ext
			continue
		}
		switch k {
		case "authMode":
			doc.authMode = strings.TrimSpace(v.Value)
		case "signatureScheme":
			doc.signatureScheme = strings.TrimSpace(v.Value)
		case "secretName":
			doc.secretName = strings.TrimSpace(v.Value)
		case "deliveryIdHeader":
			doc.deliveryIDHeader = strings.TrimSpace(v.Value)
		case "enabled":
			_ = v.Decode(&doc.enabled)
		default:
			return nil, fmt.Errorf("%s:%d: unknown webhook key %q", path, root.Content[i].Line, k)
		}
	}
	return doc, nil
}

func parseScorerMD(slug, path string, raw []byte) (*rawScorerDoc, error) {
	fm, body, err := parseFrontmatterMarkdown(raw, path)
	if err != nil {
		return nil, err
	}
	doc := &rawScorerDoc{
		slug:         slug,
		path:         path,
		output:       "classification",
		samplingRate: 100,
		rubric:       body,
		extensions:   make(map[string]any),
	}
	for i := 0; i < len(fm.Content); i += 2 {
		k, v := fm.Content[i].Value, fm.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			doc.extensions[k] = ext
			continue
		}
		switch k {
		case "extends":
			doc.extends = strings.TrimSpace(v.Value)
		case "name":
			doc.name = strings.TrimSpace(v.Value)
		case "description":
			doc.description = v.Value
		case "workers":
			doc.workers, err = decodeStringSlice(v, path, "workers")
			if err != nil {
				return nil, err
			}
		case "stages":
			doc.stages, err = decodeStringSlice(v, path, "stages")
			if err != nil {
				return nil, err
			}
		case "scopeMode":
			doc.scopeMode = strings.TrimSpace(v.Value)
		case "output":
			doc.output = strings.TrimSpace(v.Value)
		case "labels":
			if err := v.Decode(&doc.labels); err != nil {
				return nil, fmt.Errorf("%s:%d: decode labels: %w", path, v.Line, err)
			}
		case "passingScore":
			doc.hasPassing = true
			_ = v.Decode(&doc.passingScore)
		case "samplingRate":
			_ = v.Decode(&doc.samplingRate)
		case "model":
			doc.model = strings.TrimSpace(v.Value)
		case "runner":
			doc.runner = strings.TrimSpace(v.Value)
		case "secrets", "mcpServers":
			var ignored any
			_ = v.Decode(&ignored)
		default:
			return nil, fmt.Errorf("%s:%d: unknown scorer.md key %q", path, fm.Content[i].Line, k)
		}
	}
	return doc, nil
}

func decodeBlueprintNode(node *yaml.Node, path string) (*rawBlueprintDoc, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: blueprint must be a mapping", path, node.Line)
	}
	bp := &rawBlueprintDoc{
		path:            path,
		onFailure:       "exit",
		maxTotalVisits:  40,
		defaultFidelity: "compact",
		stages:          make(map[string]*rawStageDef),
		extensions:      make(map[string]any),
	}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			bp.extensions[k] = ext
			continue
		}
		switch k {
		case "extends":
			bp.extends = strings.TrimSpace(v.Value)
		case "params":
			bp.params = decodeBlueprintParams(v)
		case "staffing":
			_ = v.Decode(&bp.staffing)
		case "workers":
			_ = v.Decode(&bp.workerReplaces)
		case "gateOverrides":
			bp.gateOverrides = decodeGateOverrides(v)
		case "worker":
			bp.worker = strings.TrimSpace(v.Value)
		case "onFailure":
			bp.onFailure = strings.TrimSpace(v.Value)
		case "maxTotalVisits":
			_ = v.Decode(&bp.maxTotalVisits)
		case "defaultFidelity":
			bp.defaultFidelity = strings.TrimSpace(v.Value)
		case "defaultRetry":
			_ = v.Decode(&bp.defaultRetry)
		case "checkpoint":
			_ = v.Decode(&bp.checkpoint)
		case "modelStylesheet":
			bp.modelStylesheet = v.Value
		case "start":
			if v.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("%s:%d: blueprint.start must be a mapping", path, v.Line)
			}
			for j := 0; j < len(v.Content); j += 2 {
				if v.Content[j].Value == "to" {
					edges, err := decodeEdges(v.Content[j+1], path)
					if err != nil {
						return nil, err
					}
					bp.start = edges
				}
			}
		case "stages":
			stages, order, err := decodeStagesMap(v, path)
			if err != nil {
				return nil, err
			}
			bp.stages = stages
			bp.stageOrder = order
		default:
			return nil, fmt.Errorf("%s:%d: unknown blueprint key %q", path, node.Content[i].Line, k)
		}
	}
	return bp, nil
}

func decodeStagesMap(node *yaml.Node, path string) (map[string]*rawStageDef, []string, error) {
	if node.Kind != yaml.MappingNode {
		return nil, nil, fmt.Errorf("%s:%d: stages must be a mapping", path, node.Line)
	}
	stages := make(map[string]*rawStageDef, len(node.Content)/2)
	order := make([]string, 0, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i].Value
		val := node.Content[i+1]
		st, err := decodeStageNode(key, val, path)
		if err != nil {
			return nil, nil, err
		}
		stages[key] = st
		order = append(order, key)
	}
	return stages, order, nil
}

func decodeStageNode(key string, node *yaml.Node, path string) (*rawStageDef, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: stage %q must be a mapping", path, node.Line, key)
	}
	st := &rawStageDef{
		key:        key,
		line:       node.Line,
		stages:     make(map[string]*rawStageDef),
		extensions: make(map[string]any),
	}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			st.extensions[k] = ext
			continue
		}
		switch k {
		case "id":
			if st.key == "" {
				st.key = strings.TrimSpace(v.Value)
			}
		case "displayName":
			if v.Tag != "!!null" {
				st.displayName = strings.TrimSpace(v.Value)
			}
		case "description":
			st.description = v.Value
		case "kind":
			st.kind = strings.TrimSpace(v.Value)
		case "worker":
			st.worker = strings.TrimSpace(v.Value)
		case "extends":
			st.extends = strings.TrimSpace(v.Value)
		case "params":
			st.params = decodeBlueprintParams(v)
		case "staffing":
			_ = v.Decode(&st.staffing)
		case "workers":
			_ = v.Decode(&st.workerReplaces)
		case "gateOverrides":
			st.gateOverrides = decodeGateOverrides(v)
		case "class":
			if v.Kind == yaml.ScalarNode {
				st.classes = []string{strings.TrimSpace(v.Value)}
			} else {
				cls, err := decodeStringSlice(v, path, "class")
				if err != nil {
					return nil, err
				}
				st.classes = cls
			}
		case "model":
			if v.Tag != "!!null" {
				st.hasModel = true
				st.model = strings.TrimSpace(v.Value)
			}
		case "harness":
			if v.Tag != "!!null" {
				h, err := decodeHarnessConfig(v, path)
				if err != nil {
					return nil, err
				}
				st.hasHarness = true
				st.harness = h
			}
		case "runner":
			st.runner = strings.TrimSpace(v.Value)
		case "workspaceIsolation":
			st.workspaceIsolation = strings.TrimSpace(v.Value)
		case "goalGate":
			_ = v.Decode(&st.goalGate)
		case "onFailure":
			st.onFailure = strings.TrimSpace(v.Value)
		case "retryTarget":
			st.retryTarget = strings.TrimSpace(v.Value)
		case "maxVisits":
			_ = v.Decode(&st.maxVisits)
		case "fidelity":
			st.fidelity = strings.TrimSpace(v.Value)
		case "threadId":
			st.threadID = strings.TrimSpace(v.Value)
		case "concurrency":
			var c StageConcurrency
			_ = v.Decode(&c)
			st.concurrency = &c
		case "retry":
			var r StageRetry
			_ = v.Decode(&r)
			st.retry = &r
		case "prompt":
			st.hasPrompt = true
			if v.Kind == yaml.ScalarNode {
				st.promptText = v.Value
			} else if v.Kind == yaml.MappingNode {
				for j := 0; j < len(v.Content); j += 2 {
					if v.Content[j].Value == "file" {
						st.promptFile = strings.TrimSpace(v.Content[j+1].Value)
					}
				}
			} else {
				return nil, fmt.Errorf("%s:%d: prompt must be string or {file: ...}", path, v.Line)
			}
		case "script":
			st.script = v.Value
		case "inputs":
			st.inputs = v.Value
		case "outputs":
			st.outputs = v.Value
		case "outputsSchema":
			_ = v.Decode(&st.outputsSchema)
		case "outputsSchemaRef":
			st.outputsSchemaRef = strings.TrimSpace(v.Value)
		case "checks":
			ck, err := decodeChecksNode(v, path)
			if err != nil {
				return nil, err
			}
			st.checks = ck
		case "gates":
			gates, err := decodeGatesNode(v, path)
			if err != nil {
				return nil, err
			}
			st.gates = gates
		case "to":
			edges, err := decodeEdges(v, path)
			if err != nil {
				return nil, err
			}
			st.hasTo = true
			st.to = edges
		case "start":
			st.hasStart = true
			if v.Kind == yaml.MappingNode {
				for j := 0; j < len(v.Content); j += 2 {
					if v.Content[j].Value == "to" {
						edges, err := decodeEdges(v.Content[j+1], path)
						if err != nil {
							return nil, err
						}
						st.start = edges
					}
				}
			}
		case "stages":
			sub, order, err := decodeStagesMap(v, path)
			if err != nil {
				return nil, err
			}
			st.stages = sub
			st.stageOrder = order
		case "maxParallel":
			_ = v.Decode(&st.maxParallel)
		case "joinPolicy":
			st.joinPolicy = strings.TrimSpace(v.Value)
		case "branches":
			if v.Kind != yaml.SequenceNode {
				return nil, fmt.Errorf("%s:%d: branches must be a sequence", path, v.Line)
			}
			for _, bNode := range v.Content {
				br, err := decodeStageNode("", bNode, path)
				if err != nil {
					return nil, err
				}
				st.branches = append(st.branches, br)
			}
		case "quorumPolicy":
			var qp any
			_ = v.Decode(&qp)
			st.extensions["quorumPolicy"] = qp
		default:
			return nil, fmt.Errorf("%s:%d: unknown stage %q key %q", path, node.Content[i].Line, key, k)
		}
	}
	return st, nil
}

func decodeEdges(node *yaml.Node, path string) ([]rawTransitionDef, error) {
	if node.Kind == yaml.ScalarNode {
		target := strings.TrimSpace(node.Value)
		return []rawTransitionDef{{stage: target, unconditional: true, line: node.Line}}, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s:%d: to must be a stage string or transition sequence", path, node.Line)
	}
	edges := make([]rawTransitionDef, 0, len(node.Content))
	for _, item := range node.Content {
		if item.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s:%d: transition entry must be a mapping", path, item.Line)
		}
		tr := rawTransitionDef{line: item.Line, extensions: make(map[string]any)}
		for i := 0; i < len(item.Content); i += 2 {
			k, v := item.Content[i].Value, item.Content[i+1]
			if strings.HasPrefix(k, "x-") {
				var ext any
				_ = v.Decode(&ext)
				tr.extensions[k] = ext
				continue
			}
			switch k {
			case "stage":
				tr.stage = strings.TrimSpace(v.Value)
			case "condition":
				tr.condition = strings.TrimSpace(v.Value)
			case "when":
				tr.when = strings.TrimSpace(v.Value)
			case "label":
				tr.label = strings.TrimSpace(v.Value)
			case "weight":
				_ = v.Decode(&tr.weight)
			default:
				return nil, fmt.Errorf("%s:%d: unknown transition key %q", path, item.Content[i].Line, k)
			}
		}
		if tr.condition == "" && tr.when == "" && tr.label == "" {
			tr.unconditional = true
		}
		edges = append(edges, tr)
	}
	return edges, nil
}

func decodeChecksNode(node *yaml.Node, path string) (*CompiledChecks, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: checks must be a mapping", path, node.Line)
	}
	ck := &CompiledChecks{
		Mode:          "deterministic",
		MaxIterations: 3,
		Timeout:       "5m",
		TimeoutMS:     300_000,
		TimeoutAction: "iterate",
	}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		switch k {
		case "mode":
			ck.Mode = strings.TrimSpace(v.Value)
		case "maxIterations":
			_ = v.Decode(&ck.MaxIterations)
		case "timeout":
			ck.Timeout = strings.TrimSpace(v.Value)
		case "timeoutAction":
			ck.TimeoutAction = strings.TrimSpace(v.Value)
		case "onFailureCleanup":
			ck.OnFailureCleanup = v.Value
		case "commands":
			if v.Kind != yaml.SequenceNode {
				return nil, fmt.Errorf("%s:%d: checks.commands must be a sequence", path, v.Line)
			}
			for _, ci := range v.Content {
				var cmd CheckCommand
				if ci.Kind == yaml.ScalarNode {
					cmd = CheckCommand{Name: "check", Run: ci.Value}
				} else {
					_ = ci.Decode(&cmd)
				}
				ck.Commands = append(ck.Commands, cmd)
			}
		}
	}
	return ck, nil
}

func decodeGatesNode(node *yaml.Node, path string) ([]rawGateDef, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: gates must be a mapping", path, node.Line)
	}
	out := make([]rawGateDef, 0, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		name := node.Content[i].Value
		g, err := decodeSingleGate(name, node.Content[i+1], path)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

func decodeSingleGate(name string, node *yaml.Node, path string) (rawGateDef, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return rawGateDef{name: name, removed: true}, nil
	}
	if node.Kind != yaml.MappingNode {
		return rawGateDef{}, fmt.Errorf("%s:%d: gate %q must be a mapping", path, node.Line, name)
	}
	g := rawGateDef{name: name, mode: "human", requiredQuorum: 1, onTimeout: "fail"}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		switch k {
		case "mode":
			g.mode = strings.TrimSpace(v.Value)
		case "when":
			g.hasWhen = true
			g.when = strings.TrimSpace(v.Value)
		case "prompt":
			g.prompt = v.Value
		case "outputs":
			g.outputs = v.Value
		case "questionType":
			g.questionType = strings.TrimSpace(v.Value)
		case "options":
			_ = v.Decode(&g.options)
		case "timeout":
			g.timeout = strings.TrimSpace(v.Value)
		case "onTimeout":
			g.onTimeout = strings.TrimSpace(v.Value)
		case "defaultChoice":
			g.defaultChoice = strings.TrimSpace(v.Value)
		case "approvers":
			if v.Kind == yaml.MappingNode {
				for j := 0; j < len(v.Content); j += 2 {
					switch v.Content[j].Value {
					case "quorum":
						_ = v.Content[j+1].Decode(&g.requiredQuorum)
					case "allowSelfApprove":
						_ = v.Content[j+1].Decode(&g.allowSelfApprove)
					}
				}
			}
		}
	}
	return g, nil
}

func decodeBlueprintParams(node *yaml.Node) map[string]map[string]string {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	out := make(map[string]map[string]string)
	for i := 0; i < len(node.Content); i += 2 {
		stage := node.Content[i].Value
		sub := node.Content[i+1]
		if sub.Kind != yaml.MappingNode {
			continue
		}
		pm := make(map[string]string)
		for j := 0; j < len(sub.Content); j += 2 {
			pk, pv := sub.Content[j].Value, sub.Content[j+1]
			if pv.Kind == yaml.ScalarNode {
				pm[pk] = pv.Value
			} else if pv.Kind == yaml.MappingNode {
				for m := 0; m < len(pv.Content); m += 2 {
					if pv.Content[m].Value == "text" {
						pm[pk] = pv.Content[m+1].Value
					}
				}
			}
		}
		out[stage] = pm
	}
	return out
}

func decodeGateOverrides(node *yaml.Node) map[string]map[string]*rawGateDef {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	out := make(map[string]map[string]*rawGateDef)
	for i := 0; i < len(node.Content); i += 2 {
		stage := node.Content[i].Value
		sub := node.Content[i+1]
		if sub.Kind != yaml.MappingNode {
			continue
		}
		gm := make(map[string]*rawGateDef)
		for j := 0; j < len(sub.Content); j += 2 {
			gName := sub.Content[j].Value
			g, err := decodeSingleGate(gName, sub.Content[j+1], "gateOverrides")
			if err == nil {
				gc := g
				gm[gName] = &gc
			}
		}
		out[stage] = gm
	}
	return out
}

func nonEmptyMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	return m
}

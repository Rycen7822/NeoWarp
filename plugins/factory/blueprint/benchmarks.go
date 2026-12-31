package blueprint

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	reCommitSHA40     = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	reShorthandRefSHA = regexp.MustCompile(`^([^\s/:@]+):([^\s/:@]+(?:/[^\s/:@]+)*)/([^\s/:@]+)@([^\s]+)$`)
)

// StartingRepoRef pins a benchmark task repository to an exact 40-char Git commit SHA.
type StartingRepoRef struct {
	CodeForge string `json:"code_forge"`
	Owner     string `json:"owner"`
	Repo      string `json:"repo"`
	Ref       string `json:"ref"`
}

// BenchmarkTask defines one reproducible benchmark trial inside a suite.
type BenchmarkTask struct {
	Slug             string            `json:"slug"`
	Title            string            `json:"title"`
	Prompt           string            `json:"prompt"`
	SuccessCriteria  string            `json:"success_criteria"`
	Tags             []string          `json:"tags,omitempty"`
	StartingRepoRefs []StartingRepoRef `json:"starting_repo_refs,omitempty"`
	Extensions       map[string]any    `json:"extensions,omitempty"`
}

// BenchmarkWorkerOverride overrides model or harness for a worker in one matrix variant.
type BenchmarkWorkerOverride struct {
	Worker  string         `json:"worker"`
	Model   string         `json:"model,omitempty"`
	Harness *HarnessConfig `json:"harness,omitempty"`
}

// BenchmarkConfig defines one named comparison configuration in a benchmark suite.
type BenchmarkConfig struct {
	Name    string                    `json:"name"`
	Workers []BenchmarkWorkerOverride `json:"workers,omitempty"`
}

// CorrectnessScorerOverride overrides the runner or model for a suite's correctness scorer.
type CorrectnessScorerOverride struct {
	Runner string `json:"runner,omitempty"`
	Model  string `json:"model,omitempty"`
}

// BenchmarkSuite is the compiled, SHA-validated benchmark suite IR.
type BenchmarkSuite struct {
	Slug              string                     `json:"slug"`
	Name              string                     `json:"name"`
	Description       string                     `json:"description,omitempty"`
	Worker            string                     `json:"worker,omitempty"`
	Stage             string                     `json:"stage,omitempty"`
	ScopeMode         string                     `json:"scope_mode,omitempty"`
	CorrectnessScorer *CorrectnessScorerOverride `json:"correctness_scorer,omitempty"`
	Configurations    []BenchmarkConfig          `json:"configurations,omitempty"`
	Tasks             []BenchmarkTask            `json:"tasks,omitempty"`
	Extensions        map[string]any             `json:"extensions,omitempty"`
}

type rawBenchmarkSuite struct {
	slug              string
	path              string
	name              string
	description       string
	worker            string
	stage             string
	scopeMode         string
	correctnessScorer *CorrectnessScorerOverride
	configurations    []rawBenchmarkConfig
	taskSlugs         []string
	tasks             map[string]*rawBenchmarkTask
	extensions        map[string]any
}

type rawBenchmarkConfig struct {
	name    string
	workers []rawBenchmarkWorkerOverride
}

type rawBenchmarkWorkerOverride struct {
	worker     string
	model      string
	hasModel   bool
	harness    *HarnessConfig
	hasHarness bool
}

type rawBenchmarkTask struct {
	slug             string
	path             string
	title            string
	prompt           string
	successCriteria  string
	tags             []string
	startingRepoRefs []rawStartingRepoRef
	extensions       map[string]any
}

type rawStartingRepoRef struct {
	rawShorthand string
	codeForge    string
	owner        string
	repo         string
	ref          string
	line         int
}

func loadBenchmarks(rootDir string) (map[string]*rawBenchmarkSuite, error) {
	base := filepath.Join(rootDir, "benchmarks")
	entries, exists, err := readDirNoSymlink(rootDir, base)
	if err != nil || !exists {
		return nil, err
	}
	suites := make(map[string]*rawBenchmarkSuite)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		slug := entry.Name()
		suiteDir := filepath.Join(base, slug)
		if err := rejectSymlink(suiteDir); err != nil {
			return nil, err
		}
		suiteFile := filepath.Join(suiteDir, "suite.yaml")
		raw, err := readFileNoSymlink(rootDir, suiteFile)
		if err != nil {
			return nil, err
		}
		suite, err := parseBenchmarkSuiteYAML(slug, suiteFile, raw)
		if err != nil {
			return nil, err
		}
		tasksDir := filepath.Join(suiteDir, "tasks")
		taskEntries, tasksExist, err := readDirNoSymlink(rootDir, tasksDir)
		if err != nil {
			return nil, err
		}
		if tasksExist {
			for _, te := range taskEntries {
				if te.IsDir() || !isYAMLFile(te.Name()) {
					continue
				}
				tSlug := trimYAMLExt(te.Name())
				tPath := filepath.Join(tasksDir, te.Name())
				tRaw, err := readFileNoSymlink(rootDir, tPath)
				if err != nil {
					return nil, err
				}
				task, err := parseBenchmarkTaskYAML(tSlug, tPath, tRaw)
				if err != nil {
					return nil, err
				}
				suite.tasks[tSlug] = task
			}
		}
		suites[slug] = suite
	}
	return suites, nil
}

func parseBenchmarkSuiteYAML(slug, path string, raw []byte) (*rawBenchmarkSuite, error) {
	root, err := parseStrictYAMLMapping(raw, path)
	if err != nil {
		return nil, err
	}
	suite := &rawBenchmarkSuite{
		slug:       slug,
		path:       path,
		tasks:      make(map[string]*rawBenchmarkTask),
		extensions: make(map[string]any),
	}
	for i := 0; i < len(root.Content); i += 2 {
		k, v := root.Content[i].Value, root.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			suite.extensions[k] = ext
			continue
		}
		switch k {
		case "name":
			suite.name = strings.TrimSpace(v.Value)
		case "description":
			suite.description = v.Value
		case "worker":
			suite.worker = strings.TrimSpace(v.Value)
		case "stage":
			suite.stage = strings.TrimSpace(v.Value)
		case "scopeMode":
			suite.scopeMode = strings.TrimSpace(v.Value)
		case "correctnessScorer":
			cs, err := decodeCorrectnessScorer(v, path)
			if err != nil {
				return nil, err
			}
			suite.correctnessScorer = cs
		case "configurations":
			cfgs, err := decodeBenchmarkConfigs(v, path)
			if err != nil {
				return nil, err
			}
			suite.configurations = cfgs
		case "tasks":
			list, err := decodeStringSlice(v, path, "tasks")
			if err != nil {
				return nil, err
			}
			suite.taskSlugs = list
		default:
			return nil, fmt.Errorf("%s:%d: unknown benchmark suite key %q", path, root.Content[i].Line, k)
		}
	}
	return suite, nil
}

func decodeCorrectnessScorer(node *yaml.Node, path string) (*CorrectnessScorerOverride, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: correctnessScorer must be a mapping", path, node.Line)
	}
	out := &CorrectnessScorerOverride{}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			continue
		}
		switch k {
		case "runner":
			out.Runner = strings.TrimSpace(v.Value)
		case "model":
			out.Model = strings.TrimSpace(v.Value)
		default:
			return nil, fmt.Errorf("%s:%d: unknown correctnessScorer key %q", path, node.Content[i].Line, k)
		}
	}
	return out, nil
}

func decodeBenchmarkConfigs(node *yaml.Node, path string) ([]rawBenchmarkConfig, error) {
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s:%d: configurations must be a sequence", path, node.Line)
	}
	out := make([]rawBenchmarkConfig, 0, len(node.Content))
	for _, item := range node.Content {
		if item.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s:%d: configuration entry must be a mapping", path, item.Line)
		}
		var cfg rawBenchmarkConfig
		for i := 0; i < len(item.Content); i += 2 {
			k, v := item.Content[i].Value, item.Content[i+1]
			if strings.HasPrefix(k, "x-") {
				continue
			}
			switch k {
			case "name":
				cfg.name = strings.TrimSpace(v.Value)
			case "workers":
				if v.Kind != yaml.SequenceNode {
					return nil, fmt.Errorf("%s:%d: configuration.workers must be a sequence", path, v.Line)
				}
				for _, wi := range v.Content {
					ov, err := decodeBenchmarkWorkerOverride(wi, path)
					if err != nil {
						return nil, err
					}
					cfg.workers = append(cfg.workers, ov)
				}
			default:
				return nil, fmt.Errorf("%s:%d: unknown configuration key %q", path, item.Content[i].Line, k)
			}
		}
		out = append(out, cfg)
	}
	return out, nil
}

func decodeBenchmarkWorkerOverride(node *yaml.Node, path string) (rawBenchmarkWorkerOverride, error) {
	if node.Kind != yaml.MappingNode {
		return rawBenchmarkWorkerOverride{}, fmt.Errorf("%s:%d: worker override must be a mapping", path, node.Line)
	}
	var ov rawBenchmarkWorkerOverride
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			continue
		}
		switch k {
		case "worker":
			ov.worker = strings.TrimSpace(v.Value)
		case "model":
			ov.hasModel = true
			ov.model = strings.TrimSpace(v.Value)
		case "harness":
			ov.hasHarness = true
			h, err := decodeHarnessConfig(v, path)
			if err != nil {
				return ov, err
			}
			ov.harness = h
		default:
			return ov, fmt.Errorf("%s:%d: unknown worker override key %q", path, node.Content[i].Line, k)
		}
	}
	return ov, nil
}

func parseBenchmarkTaskYAML(slug, path string, raw []byte) (*rawBenchmarkTask, error) {
	root, err := parseStrictYAMLMapping(raw, path)
	if err != nil {
		return nil, err
	}
	task := &rawBenchmarkTask{
		slug:       slug,
		path:       path,
		extensions: make(map[string]any),
	}
	for i := 0; i < len(root.Content); i += 2 {
		k, v := root.Content[i].Value, root.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			task.extensions[k] = ext
			continue
		}
		switch k {
		case "title":
			task.title = strings.TrimSpace(v.Value)
		case "prompt":
			task.prompt = v.Value
		case "successCriteria":
			task.successCriteria = v.Value
		case "tags":
			tags, err := decodeStringSlice(v, path, "tags")
			if err != nil {
				return nil, err
			}
			task.tags = tags
		case "startingRepoRefs":
			if v.Kind != yaml.SequenceNode {
				return nil, fmt.Errorf("%s:%d: startingRepoRefs must be a sequence", path, v.Line)
			}
			for _, item := range v.Content {
				ref, err := decodeStartingRepoRef(item, path)
				if err != nil {
					return nil, err
				}
				task.startingRepoRefs = append(task.startingRepoRefs, ref)
			}
		default:
			return nil, fmt.Errorf("%s:%d: unknown benchmark task key %q", path, root.Content[i].Line, k)
		}
	}
	return task, nil
}

func decodeStartingRepoRef(node *yaml.Node, path string) (rawStartingRepoRef, error) {
	if node.Kind == yaml.ScalarNode {
		return rawStartingRepoRef{rawShorthand: strings.TrimSpace(node.Value), line: node.Line}, nil
	}
	if node.Kind != yaml.MappingNode {
		return rawStartingRepoRef{}, fmt.Errorf("%s:%d: startingRepoRefs entry must be string or mapping", path, node.Line)
	}
	out := rawStartingRepoRef{line: node.Line}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			continue
		}
		switch k {
		case "codeForge":
			out.codeForge = strings.TrimSpace(v.Value)
		case "owner":
			out.owner = strings.TrimSpace(v.Value)
		case "repo":
			out.repo = strings.TrimSpace(v.Value)
		case "ref":
			out.ref = strings.TrimSpace(v.Value)
		default:
			return out, fmt.Errorf("%s:%d: unknown startingRepoRef key %q", path, node.Content[i].Line, k)
		}
	}
	return out, nil
}

func compileBenchmarks(
	rawSuites map[string]*rawBenchmarkSuite,
	workers map[string]*CompiledWorker,
	stages map[string]*CompiledStage,
	hasBlueprint bool,
	diags *[]Diagnostic,
) map[string]*BenchmarkSuite {
	out := make(map[string]*BenchmarkSuite, len(rawSuites))
	seenNames := make(map[string]string)

	slugs := make([]string, 0, len(rawSuites))
	for slug := range rawSuites {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)

	for _, slug := range slugs {
		rs := rawSuites[slug]
		if rs.name == "" {
			addErr(diags, "BENCHMARK_NAME_REQUIRED", rs.path, 0, "benchmark suite requires non-empty name")
		} else if prev, dup := seenNames[rs.name]; dup {
			addErr(diags, "BENCHMARK_DUPLICATE_NAME", rs.path, 0,
				fmt.Sprintf("duplicate benchmark suite name %q (also in %s)", rs.name, prev))
		} else {
			seenNames[rs.name] = rs.slug
		}

		targetCount := 0
		if rs.worker != "" {
			targetCount++
			if _, ok := workers[rs.worker]; !ok {
				addErr(diags, "BENCHMARK_UNKNOWN_WORKER", rs.path, 0,
					fmt.Sprintf("benchmark suite %q references unknown worker %q", slug, rs.worker))
			}
		}
		if rs.stage != "" {
			targetCount++
			if !hasBlueprint {
				addErr(diags, "BENCHMARK_STAGE_REQUIRES_BLUEPRINT", rs.path, 0,
					fmt.Sprintf("benchmark suite %q targets stage %q without a blueprint", slug, rs.stage))
			} else if _, ok := stages[rs.stage]; !ok {
				addErr(diags, "BENCHMARK_UNKNOWN_STAGE", rs.path, 0,
					fmt.Sprintf("benchmark suite %q references unknown stage %q", slug, rs.stage))
			}
		}
		if rs.scopeMode != "" {
			targetCount++
			if rs.scopeMode != "task" {
				addErr(diags, "BENCHMARK_INVALID_SCOPE", rs.path, 0,
					fmt.Sprintf("benchmark suite %q scopeMode must be 'task', got %q", slug, rs.scopeMode))
			}
		}
		if targetCount != 1 {
			addErr(diags, "BENCHMARK_TARGET_XOR", rs.path, 0,
				fmt.Sprintf("benchmark suite %q must declare exactly one of worker, stage, or scopeMode", slug))
		}

		compiledCfgs := make([]BenchmarkConfig, 0, len(rs.configurations))
		seenCfg := make(map[string]bool)
		for _, rc := range rs.configurations {
			if rc.name == "" {
				addErr(diags, "BENCHMARK_CONFIG_NAME_REQUIRED", rs.path, 0, "benchmark configuration requires name")
			} else if seenCfg[rc.name] {
				addErr(diags, "BENCHMARK_DUPLICATE_CONFIG", rs.path, 0,
					fmt.Sprintf("duplicate configuration name %q in suite %q", rc.name, slug))
			}
			seenCfg[rc.name] = true

			var overrides []BenchmarkWorkerOverride
			for _, ov := range rc.workers {
				if _, ok := workers[ov.worker]; !ok {
					addErr(diags, "BENCHMARK_CONFIG_UNKNOWN_WORKER", rs.path, 0,
						fmt.Sprintf("configuration %q references unknown worker %q", rc.name, ov.worker))
				}
				if ov.hasModel == ov.hasHarness {
					addErr(diags, "BENCHMARK_MODEL_XOR_HARNESS", rs.path, 0,
						fmt.Sprintf("configuration %q worker %q must set exactly one of model or harness", rc.name, ov.worker))
				}
				overrides = append(overrides, BenchmarkWorkerOverride{
					Worker:  ov.worker,
					Model:   ov.model,
					Harness: ov.harness,
				})
			}
			compiledCfgs = append(compiledCfgs, BenchmarkConfig{Name: rc.name, Workers: overrides})
		}

		seenTaskSlug := make(map[string]bool)
		compiledTasks := make([]BenchmarkTask, 0, len(rs.taskSlugs))
		for _, tSlug := range rs.taskSlugs {
			if seenTaskSlug[tSlug] {
				addErr(diags, "BENCHMARK_DUPLICATE_TASK", rs.path, 0,
					fmt.Sprintf("task slug %q listed more than once in suite %q", tSlug, slug))
				continue
			}
			seenTaskSlug[tSlug] = true
			rt, ok := rs.tasks[tSlug]
			if !ok {
				addErr(diags, "BENCHMARK_MISSING_TASK_FILE", rs.path, 0,
					fmt.Sprintf("suite %q references missing task file tasks/%s.yaml", slug, tSlug))
				continue
			}
			compiledTasks = append(compiledTasks, compileBenchmarkTask(rt, diags))
		}
		for tSlug, rt := range rs.tasks {
			if !seenTaskSlug[tSlug] {
				addErr(diags, "BENCHMARK_UNLISTED_TASK_FILE", rt.path, 0,
					fmt.Sprintf("task file tasks/%s.yaml is not listed in suite %q tasks", tSlug, slug))
			}
		}

		out[slug] = &BenchmarkSuite{
			Slug:              slug,
			Name:              rs.name,
			Description:       rs.description,
			Worker:            rs.worker,
			Stage:             rs.stage,
			ScopeMode:         rs.scopeMode,
			CorrectnessScorer: rs.correctnessScorer,
			Configurations:    compiledCfgs,
			Tasks:             compiledTasks,
			Extensions:        nonEmptyMap(rs.extensions),
		}
	}
	return out
}

func compileBenchmarkTask(rt *rawBenchmarkTask, diags *[]Diagnostic) BenchmarkTask {
	if strings.TrimSpace(rt.title) == "" {
		addErr(diags, "BENCHMARK_TASK_TITLE_REQUIRED", rt.path, 0, "benchmark task requires title")
	}
	if strings.TrimSpace(rt.prompt) == "" {
		addErr(diags, "BENCHMARK_TASK_PROMPT_REQUIRED", rt.path, 0, "benchmark task requires prompt")
	}
	if strings.TrimSpace(rt.successCriteria) == "" {
		addErr(diags, "BENCHMARK_TASK_CRITERIA_REQUIRED", rt.path, 0, "benchmark task requires successCriteria")
	}

	refs := make([]StartingRepoRef, 0, len(rt.startingRepoRefs))
	for _, rr := range rt.startingRepoRefs {
		if rr.rawShorthand != "" {
			m := reShorthandRefSHA.FindStringSubmatch(rr.rawShorthand)
			if len(m) != 5 {
				addErr(diags, "BENCHMARK_INVALID_REPO_REF", rt.path, rr.line,
					fmt.Sprintf("invalid startingRepoRef shorthand %q (expected host:owner/repo@<40-char-sha>)", rr.rawShorthand))
				continue
			}
			if !reCommitSHA40.MatchString(m[4]) {
				addErr(diags, "BENCHMARK_UNPINNED_REF", rt.path, rr.line,
					fmt.Sprintf("benchmark startingRepoRef %q must pin an exact 40-char hex commit SHA", rr.rawShorthand))
				continue
			}
			refs = append(refs, StartingRepoRef{
				CodeForge: m[1],
				Owner:     m[2],
				Repo:      m[3],
				Ref:       strings.ToLower(m[4]),
			})
			continue
		}
		if rr.codeForge == "" || rr.owner == "" || rr.repo == "" {
			addErr(diags, "BENCHMARK_INVALID_REPO_REF", rt.path, rr.line,
				"startingRepoRef mapping requires codeForge, owner, repo, and ref")
			continue
		}
		if !reCommitSHA40.MatchString(rr.ref) {
			addErr(diags, "BENCHMARK_UNPINNED_REF", rt.path, rr.line,
				fmt.Sprintf("benchmark startingRepoRef ref %q must be an exact 40-char hex commit SHA", rr.ref))
			continue
		}
		refs = append(refs, StartingRepoRef{
			CodeForge: rr.codeForge,
			Owner:     rr.owner,
			Repo:      rr.repo,
			Ref:       strings.ToLower(rr.ref),
		})
	}
	return BenchmarkTask{
		Slug:             rt.slug,
		Title:            rt.title,
		Prompt:           rt.prompt,
		SuccessCriteria:  rt.successCriteria,
		Tags:             rt.tags,
		StartingRepoRefs: refs,
		Extensions:       nonEmptyMap(rt.extensions),
	}
}

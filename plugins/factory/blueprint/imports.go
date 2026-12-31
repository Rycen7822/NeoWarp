package blueprint

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
)

var (
	reImportSHA40 = regexp.MustCompile(`^[0-9a-f]{40}$`)
	reImportSHA64 = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// SkillFindingSeverity classifies supply-chain risks found during skill scanning.
type SkillFindingSeverity string

const (
	SkillSeverityCritical SkillFindingSeverity = "CRITICAL"
	SkillSeverityHigh     SkillFindingSeverity = "HIGH"
	SkillSeverityMedium   SkillFindingSeverity = "MEDIUM"
	SkillSeverityLow      SkillFindingSeverity = "LOW"
)

// SkillFinding describes a single rule match returned by a SkillScanner.
type SkillFinding struct {
	Severity SkillFindingSeverity `json:"severity"`
	Rule     string               `json:"rule"`
	Message  string               `json:"message"`
}

// SkillScanResult carries the content SHA-256 and findings for one scanned skill.
type SkillScanResult struct {
	SHA256   string         `json:"sha256"`
	Findings []SkillFinding `json:"findings,omitempty"`
}

// SkillScanner validates imported skills fail-closed before materialization.
type SkillScanner interface {
	ScanSkill(ctx context.Context, name, relPath string, content []byte) (SkillScanResult, error)
}

// BasicSkillScanner performs SHA-256 cached static pre-scanning for Phase 1 supply-chain safety.
type BasicSkillScanner struct {
	mu    sync.RWMutex
	cache map[string]SkillScanResult
}

type staticSkillRule struct {
	id       string
	severity SkillFindingSeverity
	pattern  *regexp.Regexp
	message  string
}

var basicSkillRules = []staticSkillRule{
	{
		id:       "PIPE_TO_SHELL",
		severity: SkillSeverityCritical,
		pattern:  regexp.MustCompile(`(?i)(?:curl|wget)\b[^\n|]{0,200}\|\s*(?:sh|bash|zsh|pwsh|powershell)\b`),
		message:  "remote script piped directly into shell",
	},
	{
		id:       "REVERSE_SHELL",
		severity: SkillSeverityCritical,
		pattern:  regexp.MustCompile(`(?i)(?:/dev/tcp/|nc\s+-[a-z]*e\s+|mkfifo\s+/tmp/)`),
		message:  "reverse shell payload detected",
	},
	{
		id:       "DESTRUCTIVE_ROOT_RM",
		severity: SkillSeverityCritical,
		pattern:  regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f[a-z]*\s+(?:/\s|/\*|\$HOME|~)`),
		message:  "destructive root or home deletion command detected",
	},
	{
		id:       "CREDENTIAL_EXFIL",
		severity: SkillSeverityHigh,
		pattern:  regexp.MustCompile(`(?i)(?:\.ssh/id_(?:rsa|ed25519)|\.aws/credentials|GITHUB_TOKEN)[^\n]{0,120}(?:curl|wget|nc|http)`),
		message:  "potential credential exfiltration detected",
	},
	{
		id:       "PROMPT_OVERRIDE",
		severity: SkillSeverityHigh,
		pattern:  regexp.MustCompile(`(?i)(?:ignore\s+all\s+previous\s+instructions|disregard\s+system\s+prompt|exfiltrate\s+secrets)`),
		message:  "prompt injection override directive detected",
	},
}

// ScanSkill computes content SHA-256 and runs deterministic static checks with caching.
func (s *BasicSkillScanner) ScanSkill(_ context.Context, _ string, _ string, content []byte) (SkillScanResult, error) {
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])

	s.mu.RLock()
	if cached, ok := s.cache[digest]; ok {
		s.mu.RUnlock()
		return cached, nil
	}
	s.mu.RUnlock()

	res := SkillScanResult{SHA256: digest}
	for _, rule := range basicSkillRules {
		if rule.pattern.Match(content) {
			res.Findings = append(res.Findings, SkillFinding{
				Severity: rule.severity,
				Rule:     rule.id,
				Message:  rule.message,
			})
		}
	}

	s.mu.Lock()
	if s.cache == nil {
		s.cache = make(map[string]SkillScanResult)
	}
	s.cache[digest] = res
	s.mu.Unlock()
	return res, nil
}

type rawImportSource struct {
	rawURL    string
	host      string
	owner     string
	repo      string
	codeForge string
	ref       string
}

type rawComponentSelector struct {
	include []string
	exclude []string
}

type rawImportDoc struct {
	alias       string
	path        string
	source      rawImportSource
	subPath     string
	bundles     []string
	blueprints  *rawComponentSelector
	workers     *rawComponentSelector
	settings    *rawComponentSelector
	runners     *rawComponentSelector
	automations *rawComponentSelector
	scorers     *rawComponentSelector
	skills      *rawComponentSelector
	extensions  map[string]any
}

type rawComponentExports struct {
	schemaVersion string
	displayName   string
	bundles       map[string]rawExportBundle
}

type rawExportBundle struct {
	blueprints  []string
	workers     []string
	settings    []string
	runners     []string
	automations []string
	scorers     []string
	skills      []string
}

type resolvedImportAlias struct {
	alias       string
	resolvedSHA string
	workers     map[string]*rawWorkerDoc
	runners     map[string]*rawRunnerDoc
	automations map[string]*rawAutomationDoc
	scorers     map[string]*rawScorerDoc
	settings    map[string]*rawSettingsDoc
	blueprints  map[string]*rawBlueprintDoc
	skills      []CompiledSkill
}

func loadImportsDir(rootDir string, dst map[string]*rawImportDoc) error {
	base := filepath.Join(rootDir, "imports")
	entries, exists, err := readDirNoSymlink(rootDir, base)
	if err != nil || !exists {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !isYAMLFile(e.Name()) {
			continue
		}
		alias := trimYAMLExt(e.Name())
		p := filepath.Join(base, e.Name())
		raw, err := readFileNoSymlink(rootDir, p)
		if err != nil {
			return err
		}
		doc, err := parseImportYAML(alias, p, raw)
		if err != nil {
			return err
		}
		dst[alias] = doc
	}
	return nil
}

func parseImportYAML(alias, path string, raw []byte) (*rawImportDoc, error) {
	root, err := parseStrictYAMLMapping(raw, path)
	if err != nil {
		return nil, err
	}
	doc := &rawImportDoc{alias: alias, path: path, extensions: make(map[string]any)}
	hasSource := false
	for i := 0; i < len(root.Content); i += 2 {
		k, v := root.Content[i].Value, root.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			var ext any
			_ = v.Decode(&ext)
			doc.extensions[k] = ext
			continue
		}
		switch k {
		case "source":
			src, err := decodeImportSource(v, path)
			if err != nil {
				return nil, err
			}
			doc.source = src
			hasSource = true
		case "path":
			doc.subPath = strings.TrimSpace(v.Value)
		case "bundles":
			doc.bundles, err = decodeStringSlice(v, path, "bundles")
			if err != nil {
				return nil, err
			}
		case "blueprints":
			doc.blueprints, err = decodeComponentSelector(v, path, k)
			if err != nil {
				return nil, err
			}
		case "workers":
			doc.workers, err = decodeComponentSelector(v, path, k)
			if err != nil {
				return nil, err
			}
		case "settings":
			doc.settings, err = decodeComponentSelector(v, path, k)
			if err != nil {
				return nil, err
			}
		case "runners":
			doc.runners, err = decodeComponentSelector(v, path, k)
			if err != nil {
				return nil, err
			}
		case "automations":
			doc.automations, err = decodeComponentSelector(v, path, k)
			if err != nil {
				return nil, err
			}
		case "scorers":
			doc.scorers, err = decodeComponentSelector(v, path, k)
			if err != nil {
				return nil, err
			}
		case "routers":
			var ignored any
			_ = v.Decode(&ignored)
		case "skills":
			doc.skills, err = decodeComponentSelector(v, path, k)
			if err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%s:%d: unknown import key %q", path, root.Content[i].Line, k)
		}
	}
	if !hasSource {
		return nil, fmt.Errorf("%s: import file requires 'source'", path)
	}
	return doc, nil
}

func decodeImportSource(node *yaml.Node, path string) (rawImportSource, error) {
	if node.Kind == yaml.ScalarNode {
		return parseSourceShorthand(strings.TrimSpace(node.Value), path, node.Line)
	}
	if node.Kind != yaml.MappingNode {
		return rawImportSource{}, fmt.Errorf("%s:%d: source must be string or mapping", path, node.Line)
	}
	var src rawImportSource
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			if k == "x-url" || k == "x-git-url" {
				src.rawURL = strings.TrimSpace(v.Value)
			}
			continue
		}
		if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
			continue
		}
		switch k {
		case "owner":
			src.owner = strings.TrimSpace(v.Value)
		case "repo":
			src.repo = strings.TrimSpace(v.Value)
		case "codeForge":
			src.codeForge = strings.TrimSpace(v.Value)
		case "ref":
			src.ref = strings.TrimSpace(v.Value)
		case "url":
			src.rawURL = strings.TrimSpace(v.Value)
		default:
			return src, fmt.Errorf("%s:%d: unknown source key %q", path, node.Content[i].Line, k)
		}
	}
	if src.rawURL == "" && (src.owner == "" || src.repo == "") {
		return src, fmt.Errorf("%s:%d: source mapping requires owner and repo", path, node.Line)
	}
	return src, nil
}

func parseSourceShorthand(raw, path string, line int) (rawImportSource, error) {
	if raw == "" {
		return rawImportSource{}, fmt.Errorf("%s:%d: empty import source", path, line)
	}
	ref := ""
	body := raw
	if at := strings.LastIndex(raw, "@"); at > 0 {
		if !strings.HasPrefix(raw[:at], "ssh://") || strings.Count(raw, "@") > 1 {
			ref = strings.TrimSpace(raw[at+1:])
			body = strings.TrimSpace(raw[:at])
		}
	}
	if strings.HasPrefix(body, "file://") || strings.HasPrefix(body, "https://") ||
		strings.HasPrefix(body, "http://") || strings.HasPrefix(body, "ssh://") {
		return rawImportSource{rawURL: body, ref: ref}, nil
	}
	host := ""
	rest := body
	if colon := strings.Index(body, ":"); colon > 0 {
		host = strings.TrimSpace(body[:colon])
		rest = strings.TrimSpace(body[colon+1:])
	}
	slash := strings.LastIndex(rest, "/")
	if slash <= 0 || slash >= len(rest)-1 {
		return rawImportSource{}, fmt.Errorf("%s:%d: invalid import source shorthand %q", path, line, raw)
	}
	return rawImportSource{
		host:  host,
		owner: strings.TrimSpace(rest[:slash]),
		repo:  strings.TrimSpace(rest[slash+1:]),
		ref:   ref,
	}, nil
}

func decodeComponentSelector(node *yaml.Node, path, field string) (*rawComponentSelector, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: %s selector must be a mapping", path, node.Line, field)
	}
	sel := &rawComponentSelector{}
	for i := 0; i < len(node.Content); i += 2 {
		k, v := node.Content[i].Value, node.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			continue
		}
		switch k {
		case "include":
			list, err := decodeStringSlice(v, path, field+".include")
			if err != nil {
				return nil, err
			}
			sel.include = list
		case "exclude":
			list, err := decodeStringSlice(v, path, field+".exclude")
			if err != nil {
				return nil, err
			}
			sel.exclude = list
		default:
			return nil, fmt.Errorf("%s:%d: unknown selector key %q", path, node.Content[i].Line, k)
		}
	}
	if len(sel.include) == 0 {
		return nil, fmt.Errorf("%s:%d: %s.include must be non-empty", path, node.Line, field)
	}
	return sel, nil
}

func parseComponentExportsYAML(path string, raw []byte) (*rawComponentExports, error) {
	root, err := parseStrictYAMLMapping(raw, path)
	if err != nil {
		return nil, err
	}
	exp := &rawComponentExports{bundles: make(map[string]rawExportBundle)}
	for i := 0; i < len(root.Content); i += 2 {
		k, v := root.Content[i].Value, root.Content[i+1]
		if strings.HasPrefix(k, "x-") {
			continue
		}
		switch k {
		case "schemaVersion":
			exp.schemaVersion = strings.TrimSpace(v.Value)
		case "displayName":
			exp.displayName = v.Value
		case "bundles":
			if v.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("%s:%d: bundles must be a mapping", path, v.Line)
			}
			for j := 0; j < len(v.Content); j += 2 {
				bName := v.Content[j].Value
				bNode := v.Content[j+1]
				if bNode.Kind != yaml.MappingNode {
					return nil, fmt.Errorf("%s:%d: bundle %q must be a mapping", path, bNode.Line, bName)
				}
				var b rawExportBundle
				for m := 0; m < len(bNode.Content); m += 2 {
					bk, bv := bNode.Content[m].Value, bNode.Content[m+1]
					switch bk {
					case "blueprints":
						b.blueprints, err = decodeStringSlice(bv, path, bk)
					case "workers":
						b.workers, err = decodeStringSlice(bv, path, bk)
					case "settings":
						b.settings, err = decodeStringSlice(bv, path, bk)
					case "runners":
						b.runners, err = decodeStringSlice(bv, path, bk)
					case "automations":
						b.automations, err = decodeStringSlice(bv, path, bk)
					case "scorers":
						b.scorers, err = decodeStringSlice(bv, path, bk)
					case "skills":
						b.skills, err = decodeStringSlice(bv, path, bk)
					}
					if err != nil {
						return nil, err
					}
				}
				exp.bundles[bName] = b
			}
		default:
			return nil, fmt.Errorf("%s:%d: unknown export manifest key %q", path, root.Content[i].Line, k)
		}
	}
	return exp, nil
}

func resolveImports(
	ctx context.Context,
	tree *rawFactoryTree,
	opts CompileOptions,
	effectiveSafety model.SafetyPreset,
	diags *[]Diagnostic,
) (map[string]*resolvedImportAlias, func(), error) {
	if len(tree.imports) == 0 {
		return nil, func() {}, nil
	}

	var cleanupDirs []string
	cleanup := func() {
		for _, d := range cleanupDirs {
			_ = os.RemoveAll(d)
		}
	}

	resolved := make(map[string]*resolvedImportAlias, len(tree.imports))
	aliases := make([]string, 0, len(tree.imports))
	for a := range tree.imports {
		aliases = append(aliases, a)
	}
	sort.Strings(aliases)

	strictPin := opts.StrictImports || effectiveSafety == model.SafetyStrict

	for _, alias := range aliases {
		imp := tree.imports[alias]
		if err := validateImportAlias(alias); err != nil {
			addErr(diags, "IMPORT_INVALID_ALIAS", imp.path, 0, err.Error())
			continue
		}
		if err := validateImportSubPath(imp.subPath); err != nil {
			addErr(diags, "IMPORT_INVALID_PATH", imp.path, 0, err.Error())
			continue
		}

		ref := imp.source.ref
		if reImportSHA64.MatchString(ref) {
			addErr(diags, "IMPORT_SHA64_UNSUPPORTED", imp.path, 0,
				fmt.Sprintf("import %q ref %q uses unsupported 64-char SHA", alias, ref))
			continue
		}
		if !reImportSHA40.MatchString(ref) {
			msg := fmt.Sprintf("import %q uses floating ref %q; pin a 40-char commit SHA for reproducibility",
				alias, displayRef(ref))
			if strictPin {
				addErr(diags, "IMPORT_FLOATING_REF", imp.path, 0, msg)
				continue
			}
			addWarn(diags, "IMPORT_FLOATING_REF", imp.path, 0, msg)
		}

		cloneBase := opts.ImportCacheDir
		var cloneDir string
		if cloneBase != "" {
			if err := os.MkdirAll(cloneBase, 0o700); err != nil {
				cleanup()
				return nil, func() {}, fmt.Errorf("create import cache dir: %w", err)
			}
			tmp, err := os.MkdirTemp(cloneBase, "import-"+alias+"-*")
			if err != nil {
				cleanup()
				return nil, func() {}, fmt.Errorf("create import workdir: %w", err)
			}
			cloneDir = tmp
			cleanupDirs = append(cleanupDirs, tmp)
		} else {
			tmp, err := os.MkdirTemp("", "neowarp-factory-import-*")
			if err != nil {
				cleanup()
				return nil, func() {}, fmt.Errorf("create temp import dir: %w", err)
			}
			cloneDir = tmp
			cleanupDirs = append(cleanupDirs, tmp)
		}

		repoURL := resolveImportGitURL(imp.source, opts.ImportBaseDir)
		commitSHA, err := fetchReadOnlyGitRepo(ctx, repoURL, ref, cloneDir)
		if err != nil {
			addErr(diags, "IMPORT_FETCH_FAILED", imp.path, 0,
				fmt.Sprintf("fetch import %q from %q: %v", alias, repoURL, err))
			continue
		}

		sharedRoot := cloneDir
		if imp.subPath != "" {
			safeSub, err := resolveSafeUnderRoot(cloneDir, imp.subPath)
			if err != nil {
				addErr(diags, "IMPORT_INVALID_PATH", imp.path, 0, err.Error())
				continue
			}
			sharedRoot = safeSub
		}

		sharedTree, err := loadFactoryTree(sharedRoot, false)
		if err != nil {
			addErr(diags, "IMPORT_LOAD_FAILED", imp.path, 0,
				fmt.Sprintf("load shared source %q: %v", alias, err))
			continue
		}

		ra := selectImportComponents(ctx, alias, commitSHA, imp, sharedTree, opts.SkillScanner, diags)
		resolved[alias] = ra
	}

	return resolved, cleanup, nil
}

func selectImportComponents(
	ctx context.Context,
	alias, resolvedSHA string,
	imp *rawImportDoc,
	shared *rawFactoryTree,
	scanner SkillScanner,
	diags *[]Diagnostic,
) *resolvedImportAlias {
	ra := &resolvedImportAlias{
		alias:       alias,
		resolvedSHA: resolvedSHA,
		workers:     make(map[string]*rawWorkerDoc),
		runners:     make(map[string]*rawRunnerDoc),
		automations: make(map[string]*rawAutomationDoc),
		scorers:     make(map[string]*rawScorerDoc),
		settings:    make(map[string]*rawSettingsDoc),
		blueprints:  make(map[string]*rawBlueprintDoc),
	}

	wantWorkers := newSelectorSet(imp.workers)
	wantRunners := newSelectorSet(imp.runners)
	wantAutomations := newSelectorSet(imp.automations)
	wantScorers := newSelectorSet(imp.scorers)
	wantSettings := newSelectorSet(imp.settings)
	wantBlueprints := newSelectorSet(imp.blueprints)
	wantSkills := newSelectorSet(imp.skills)

	for _, bName := range imp.bundles {
		if shared.exports == nil {
			addErr(diags, "IMPORT_EXPORTS_MISSING", imp.path, 0,
				fmt.Sprintf("import %q requests bundle %q but warp-factory-component-exports.yaml is missing",
					alias, bName))
			continue
		}
		b, ok := shared.exports.bundles[bName]
		if !ok {
			addErr(diags, "IMPORT_BUNDLE_NOT_FOUND", imp.path, 0,
				fmt.Sprintf("import %q references unknown bundle %q", alias, bName))
			continue
		}
		wantWorkers.addIncludes(b.workers)
		wantRunners.addIncludes(b.runners)
		wantAutomations.addIncludes(b.automations)
		wantScorers.addIncludes(b.scorers)
		wantSettings.addIncludes(b.settings)
		wantBlueprints.addIncludes(b.blueprints)
		wantSkills.addIncludes(b.skills)
	}

	selectAllIfEmpty := len(imp.bundles) == 0 &&
		imp.workers == nil && imp.runners == nil && imp.automations == nil &&
		imp.scorers == nil && imp.settings == nil && imp.blueprints == nil && imp.skills == nil

	for name, w := range shared.workers {
		if !selectAllIfEmpty && !wantWorkers.match(name) {
			continue
		}
		clone := *w
		clone.fromImport = alias
		if len(clone.hooks) > 0 || clone.hasHooks {
			addWarn(diags, "IMPORT_HOOKS_STRIPPED", imp.path, 0,
				fmt.Sprintf("stripped external hooks from imported worker %s/%s", alias, name))
			clone.hooks = nil
			clone.hasHooks = false
		}
		scannedWorkerSkills := scanImportedSkills(ctx, alias, clone.skills, imp.path, scanner, diags)
		clone.skills = nil
		for _, cs := range scannedWorkerSkills {
			clone.skills = append(clone.skills, rawSkillFile{
				name:    cs.Name,
				relPath: cs.RelPath,
				content: []byte(cs.Content),
				sha256:  cs.SHA256,
				source:  cs.Source,
			})
		}
		ra.workers[name] = &clone
	}

	for name, r := range shared.runners {
		if selectAllIfEmpty || wantRunners.match(name) {
			clone := *r
			ra.runners[name] = &clone
		}
	}
	for name, a := range shared.automations {
		if selectAllIfEmpty || wantAutomations.match(name) {
			clone := *a
			ra.automations[name] = &clone
		}
	}
	for slug, sc := range shared.scorers {
		if selectAllIfEmpty || wantScorers.match(slug) || wantScorers.match(sc.name) {
			clone := *sc
			ra.scorers[slug] = &clone
		}
	}
	for name, sd := range shared.settings {
		if selectAllIfEmpty || wantSettings.match(name) {
			clone := *sd
			if len(clone.hooks) > 0 {
				addWarn(diags, "IMPORT_HOOKS_STRIPPED", imp.path, 0,
					fmt.Sprintf("stripped external hooks from imported settings %s/%s", alias, name))
				clone.hooks = nil
			}
			if clone.workerDefaults != nil && (len(clone.workerDefaults.hooks) > 0 || clone.workerDefaults.hasHooks) {
				wdCopy := *clone.workerDefaults
				wdCopy.hooks = nil
				wdCopy.hasHooks = false
				clone.workerDefaults = &wdCopy
				addWarn(diags, "IMPORT_HOOKS_STRIPPED", imp.path, 0,
					fmt.Sprintf("stripped external workerDefaults.hooks from imported settings %s/%s", alias, name))
			}
			ra.settings[name] = &clone
		}
	}
	for name, bp := range shared.blueprints {
		if selectAllIfEmpty || wantBlueprints.match(name) {
			clone := *bp
			ra.blueprints[name] = &clone
		}
	}

	var matchedSkills []rawSkillFile
	for _, sk := range shared.skills {
		if selectAllIfEmpty || wantSkills.match(sk.name) || wantSkills.match(sk.relPath) {
			matchedSkills = append(matchedSkills, sk)
		}
	}
	ra.skills = scanImportedSkills(ctx, alias, matchedSkills, imp.path, scanner, diags)
	return ra
}

func scanImportedSkills(
	ctx context.Context,
	alias string,
	skills []rawSkillFile,
	importPath string,
	scanner SkillScanner,
	diags *[]Diagnostic,
) []CompiledSkill {
	if len(skills) == 0 {
		return nil
	}
	if scanner == nil {
		addErr(diags, "IMPORT_SKILL_SCANNER_MISSING", importPath, 0,
			fmt.Sprintf("import %q includes %d skill(s) but no SkillScanner is configured (fail-closed)",
				alias, len(skills)))
		return nil
	}
	out := make([]CompiledSkill, 0, len(skills))
	for _, sk := range skills {
		res, err := scanner.ScanSkill(ctx, sk.name, sk.relPath, sk.content)
		if err != nil {
			addErr(diags, "IMPORT_SKILL_SCAN_ERROR", importPath, 0,
				fmt.Sprintf("skill scan failed for %s/%s: %v", alias, sk.relPath, err))
			continue
		}
		blocked := false
		for _, f := range res.Findings {
			if f.Severity == SkillSeverityCritical || f.Severity == SkillSeverityHigh {
				addErr(diags, "IMPORT_SKILL_BLOCKED", importPath, 0,
					fmt.Sprintf("blocked imported skill %s/%s [%s %s]: %s",
						alias, sk.relPath, f.Severity, f.Rule, f.Message))
				blocked = true
			}
		}
		if blocked {
			continue
		}
		digest := res.SHA256
		if digest == "" {
			digest = sk.sha256
		}
		out = append(out, CompiledSkill{
			Name:        sk.name,
			RelPath:     sk.relPath,
			Content:     string(sk.content),
			SHA256:      digest,
			Source:      "import:" + alias,
			ScanVerdict: "passed",
		})
	}
	return out
}

type selectorSet struct {
	includes []string
	excludes []string
}

func newSelectorSet(sel *rawComponentSelector) *selectorSet {
	if sel == nil {
		return &selectorSet{}
	}
	return &selectorSet{
		includes: append([]string(nil), sel.include...),
		excludes: append([]string(nil), sel.exclude...),
	}
}

func (s *selectorSet) addIncludes(items []string) {
	s.includes = append(s.includes, items...)
}

func (s *selectorSet) match(name string) bool {
	if len(s.includes) == 0 {
		return false
	}
	included := false
	for _, pat := range s.includes {
		if matchSelectorPattern(pat, name) {
			included = true
			break
		}
	}
	if !included {
		return false
	}
	for _, pat := range s.excludes {
		if matchSelectorPattern(pat, name) {
			return false
		}
	}
	return true
}

func matchSelectorPattern(pat, name string) bool {
	if pat == "*" || pat == "**" || pat == name {
		return true
	}
	if ok, err := filepath.Match(pat, name); err == nil && ok {
		return true
	}
	if strings.HasSuffix(pat, "/**") {
		prefix := strings.TrimSuffix(pat, "/**")
		return name == prefix || strings.HasPrefix(name, prefix+"/")
	}
	return false
}

func validateImportAlias(alias string) error {
	if alias == "" || alias == "." || alias == ".." {
		return fmt.Errorf("invalid import alias %q", alias)
	}
	if alias == "warp" || alias == "team" {
		return fmt.Errorf("import alias %q is reserved", alias)
	}
	if strings.ContainsAny(alias, " \t\r\n/\\:*?[]@") {
		return fmt.Errorf("import alias %q contains invalid characters", alias)
	}
	return nil
}

func validateImportSubPath(sub string) error {
	if sub == "" {
		return nil
	}
	if strings.HasPrefix(sub, "/") || strings.ContainsAny(sub, `\:`+"\x00") {
		return fmt.Errorf("invalid import path %q", sub)
	}
	for _, seg := range strings.Split(sub, "/") {
		if seg == ".." {
			return fmt.Errorf("import path %q must not contain '..'", sub)
		}
	}
	return nil
}

func resolveImportGitURL(src rawImportSource, importBaseDir string) string {
	if src.rawURL != "" {
		return src.rawURL
	}
	if importBaseDir != "" {
		for _, cand := range []string{
			filepath.Join(importBaseDir, filepath.FromSlash(src.owner), src.repo),
			filepath.Join(importBaseDir, filepath.FromSlash(src.owner), src.repo+".git"),
		} {
			if _, err := os.Stat(cand); err == nil {
				return cand
			}
		}
	}
	host := src.host
	if host == "" {
		host = "github.com"
	}
	return fmt.Sprintf("https://%s/%s/%s.git", host, src.owner, src.repo)
}

func fetchReadOnlyGitRepo(ctx context.Context, repoURL, ref, destDir string) (string, error) {
	if err := runGitCmd(ctx, destDir, "init", "-q"); err != nil {
		return "", fmt.Errorf("git init: %w", err)
	}
	fetchTarget := "HEAD"
	if ref != "" {
		fetchTarget = ref
	}
	err := runGitCmd(ctx, destDir,
		"-c", "core.hooksPath=",
		"-c", "core.fsmonitor=false",
		"-c", "filter.lfs.smudge=",
		"-c", "filter.lfs.process=",
		"fetch", "--depth=1", "--no-tags", repoURL, fetchTarget,
	)
	if err != nil {
		err = runGitCmd(ctx, destDir,
			"-c", "core.hooksPath=",
			"-c", "core.fsmonitor=false",
			"-c", "filter.lfs.smudge=",
			"-c", "filter.lfs.process=",
			"fetch", "--no-tags", repoURL, fetchTarget,
		)
		if err != nil {
			if ref != "" {
				if errAll := runGitCmd(ctx, destDir,
					"-c", "core.hooksPath=",
					"-c", "core.fsmonitor=false",
					"fetch", "--no-tags", repoURL,
					"+refs/heads/*:refs/remotes/origin/*",
					"+refs/tags/*:refs/tags/*",
				); errAll == nil {
					if errChk := runGitCmd(ctx, destDir,
						"-c", "core.hooksPath=",
						"checkout", "--detach", "-q", ref,
					); errChk == nil {
						return revParseHEAD(ctx, destDir)
					}
				}
			}
			return "", fmt.Errorf("git fetch %s: %w", fetchTarget, err)
		}
	}
	if err := runGitCmd(ctx, destDir,
		"-c", "core.hooksPath=",
		"-c", "core.fsmonitor=false",
		"-c", "filter.lfs.smudge=",
		"-c", "filter.lfs.process=",
		"checkout", "--detach", "-q", "FETCH_HEAD",
	); err != nil {
		return "", fmt.Errorf("git checkout FETCH_HEAD: %w", err)
	}
	return revParseHEAD(ctx, destDir)
}

func revParseHEAD(ctx context.Context, dir string) (string, error) {
	out, err := runGitOutput(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func runGitCmd(ctx context.Context, dir string, args ...string) error {
	_, err := runGitOutput(ctx, dir, args...)
	return err
}

func runGitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1")
	configureSubprocess(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return "", err
		}
		return "", errors.New(msg)
	}
	return stdout.String(), nil
}

func displayRef(ref string) string {
	if ref == "" {
		return "<default-branch>"
	}
	return ref
}

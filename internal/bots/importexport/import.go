package importexport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

// MaxImportReadBytes caps any single imported text file read at 512 KiB.
const MaxImportReadBytes = 512 * 1024

// Import sentinel errors.
var (
	ErrImportRefused        = errors.New("bots/importexport: file is on never-read refusal list")
	ErrImportSymlinkRefused = errors.New("bots/importexport: symlink or reparse point refused on import")
	ErrImportFileTooLarge   = errors.New("bots/importexport: file exceeds 512 KiB import read limit")
	ErrImportBinaryFile     = errors.New("bots/importexport: binary file refused on text import")
)

var (
	reNeverReadName = regexp.MustCompile(
		`(?i)^(\.env.*|auth\.json|(openclaw|clawdbot|moltbot)\.json|config\.ya?ml|auth-profiles.*|` +
			`.*\.(pem|key|p12|keychain|keychain-db|sqlite|db|db-wal|db-shm)|.*(secret|token|credential|password).*)$`,
	)
	reNeverReadFolder = regexp.MustCompile(
		`(?i)^(credentials|devices|identity|sessions|vault|mcp-tokens|logs|sandboxes|codex-home|\.git|node_modules)$`,
	)
)

// ImportApp identifies a supported external bot host for safe read-only import.
type ImportApp string

const (
	AppOrca     ImportApp = "orca"
	AppOpenClaw ImportApp = "openclaw"
	AppHermes   ImportApp = "hermes"
	AppOpenBot  ImportApp = "openbot"
	AppFolder   ImportApp = "folder"
)

// ImportSource describes one auto-detected or user-supplied external bot directory.
type ImportSource struct {
	App  ImportApp `json:"app"`
	Name string    `json:"name"`
	Dir  string    `json:"dir"`
}

// SafeReadResult is the redacted content returned by ReadSafeImportFile.
type SafeReadResult struct {
	Path         string `json:"path"`
	Text         string `json:"text"`
	LeftOutLines int    `json:"left_out_lines"`
	BytesRead    int    `json:"bytes_read"`
}

// ImportedSkill holds one sanitized skill ready for user confirmation.
type ImportedSkill struct {
	Name  string            `json:"name"`
	Files map[string]string `json:"files"`
}

// ImportedSchedule holds one imported automation schedule, ALWAYS defaulting to Disabled=true.
type ImportedSchedule struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Timezone string `json:"timezone,omitempty"`
	Prompt   string `json:"prompt"`
	Disabled bool   `json:"disabled"`
}

// ImportPlanItem summarizes one user-facing review entry ("comes", "changed", or "stays").
type ImportPlanItem struct {
	Group string `json:"group"`
	What  string `json:"what"`
	To    string `json:"to,omitempty"`
	Why   string `json:"why"`
}

// ImportPlan is the structured confirmation plan produced by BuildImportPlan.
type ImportPlan struct {
	App          ImportApp          `json:"app"`
	Name         string             `json:"name"`
	SourceDir    string             `json:"source_dir"`
	Soul         string             `json:"soul,omitempty"`
	Memories     map[string]string  `json:"memories,omitempty"`
	Skills       []ImportedSkill    `json:"skills,omitempty"`
	Schedules    []ImportedSchedule `json:"schedules,omitempty"`
	Items        []ImportPlanItem   `json:"items"`
	LeftOutLines int                `json:"left_out_lines"`
	RefusedPaths []string           `json:"refused_paths,omitempty"`
}

// CheckImportReadRefusal returns a refusal reason if any folder segment or the
// final filename matches the never-read secret/credential/vault/DB lists.
func CheckImportReadRefusal(relPath string) string {
	norm := strings.ReplaceAll(relPath, `\`, "/")
	rawParts := strings.Split(norm, "/")
	var parts []string
	for _, p := range rawParts {
		if p != "" && p != "." {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	for _, seg := range parts {
		if reNeverReadFolder.MatchString(seg) {
			return "folder holds keys, logins, or chat history"
		}
	}
	name := parts[len(parts)-1]
	if reNeverReadName.MatchString(name) {
		return "file may hold keys, tokens, or credentials"
	}
	return ""
}

// ReadSafeImportFile reads a single text file inside rootDir after verifying
// strict root containment, symlink/junction refusal, never-read lists, 512 KiB
// size limit, and line-level secret redaction.
func ReadSafeImportFile(rootDir, relPath string) (SafeReadResult, error) {
	canonicalRoot, err := pathguard.ResolveRootDir(rootDir, "import root")
	if err != nil {
		return SafeReadResult{}, err
	}
	cleanRel, err := sanitizeImportRelPath(relPath)
	if err != nil {
		return SafeReadResult{}, err
	}
	if reason := CheckImportReadRefusal(cleanRel); reason != "" {
		return SafeReadResult{}, fmt.Errorf("%w (%s): %s", ErrImportRefused, cleanRel, reason)
	}
	target, err := resolveContainedNoSymlink(canonicalRoot, cleanRel)
	if err != nil {
		return SafeReadResult{}, err
	}
	return readCappedRedactedText(target, cleanRel)
}

// DetectImportSources inspects standard local paths for Orca, OpenClaw, Hermes,
// and OpenBot bot directories without modifying any external app files.
func DetectImportSources(homeDir, appDataDir string) []ImportSource {
	var sources []ImportSource
	seen := make(map[string]bool)
	add := func(app ImportApp, name, dir string) {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			return
		}
		clean := filepath.Clean(dir)
		if seen[clean] {
			return
		}
		seen[clean] = true
		if strings.TrimSpace(name) == "" {
			name = filepath.Base(clean)
		}
		sources = append(sources, ImportSource{App: app, Name: name, Dir: clean})
	}

	if strings.TrimSpace(homeDir) != "" {
		addSubdirs := func(app ImportApp, parent string) {
			entries, err := os.ReadDir(parent)
			if err != nil {
				return
			}
			for _, e := range entries {
				if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
					add(app, e.Name(), filepath.Join(parent, e.Name()))
				}
			}
		}
		addSubdirs(AppOrca, filepath.Join(homeDir, ".orca", "bots"))

		for _, dirName := range []string{".openclaw", ".clawdbot", ".moltbot"} {
			base := filepath.Join(homeDir, dirName)
			add(AppOpenClaw, "main", filepath.Join(base, "workspace"))
			if entries, err := os.ReadDir(base); err == nil {
				for _, e := range entries {
					if e.IsDir() && strings.HasPrefix(e.Name(), "workspace-") {
						add(AppOpenClaw, strings.TrimPrefix(e.Name(), "workspace-"), filepath.Join(base, e.Name()))
					}
				}
			}
		}

		hermesBase := filepath.Join(homeDir, ".hermes")
		add(AppHermes, "hermes", hermesBase)
		addSubdirs(AppHermes, filepath.Join(hermesBase, "profiles"))

		addSubdirs(AppOpenBot, filepath.Join(homeDir, "OpenBot", "Agents"))
		add(AppOpenBot, "openbot", filepath.Join(homeDir, ".config", "OpenBot"))
		add(AppOpenBot, "openbot", filepath.Join(homeDir, "Library", "Application Support", "OpenBot"))
	}
	if strings.TrimSpace(appDataDir) != "" {
		add(AppOpenBot, "openbot", filepath.Join(appDataDir, "OpenBot"))
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].App != sources[j].App {
			return sources[i].App < sources[j].App
		}
		return sources[i].Dir < sources[j].Dir
	})
	return sources
}

// BuildImportPlan safely inspects source.Dir read-only, redacts secrets, refuses
// sensitive files/symlinks, forces every imported schedule to Disabled=true,
// and returns a structured ImportPlan for owner confirmation.
func BuildImportPlan(source ImportSource) (*ImportPlan, error) {
	canonicalRoot, err := pathguard.ResolveRootDir(source.Dir, "import source")
	if err != nil {
		return nil, err
	}
	app := source.App
	if app == "" {
		app = AppFolder
	}
	name := strings.TrimSpace(source.Name)
	if name == "" {
		name = filepath.Base(canonicalRoot)
	}
	plan := &ImportPlan{
		App:       app,
		Name:      name,
		SourceDir: canonicalRoot,
		Memories:  make(map[string]string),
	}

	if entries, err := os.ReadDir(canonicalRoot); err == nil {
		for _, e := range entries {
			if CheckImportReadRefusal(e.Name()) != "" {
				plan.RefusedPaths = append(plan.RefusedPaths, e.Name())
			}
		}
	}

	var soulParts []string
	for _, rel := range []string{"SOUL.md", "IDENTITY.md", "AGENTS.md", "CLAUDE.md"} {
		if res, ok := plan.readRel(rel); ok && strings.TrimSpace(res.Text) != "" {
			soulParts = append(soulParts, strings.TrimSpace(res.Text))
			if rel == "SOUL.md" {
				break
			}
		}
	}
	if len(soulParts) > 0 {
		plan.Soul = strings.Join(soulParts, "\n\n")
		plan.Items = append(plan.Items, ImportPlanItem{
			Group: "comes",
			What:  "Bot persona",
			To:    "SOUL.md",
			Why:   "Imported from existing persona files with secrets redacted.",
		})
	}

	for _, rel := range []string{"MEMORY.md", "USER.md", "memories/MEMORY.md", "memories/USER.md"} {
		if res, ok := plan.readRel(rel); ok && strings.TrimSpace(res.Text) != "" {
			plan.Memories[rel] = res.Text
		}
	}
	for _, memDir := range []string{"memory", "memories"} {
		plan.collectMemoryFiles(memDir)
	}
	if len(plan.Memories) > 0 {
		plan.Items = append(plan.Items, ImportPlanItem{
			Group: "comes",
			What:  fmt.Sprintf("%d memory file(s)", len(plan.Memories)),
			To:    "MEMORY.md / memory/",
			Why:   "Facts and notes kept with secret lines left out.",
		})
	}

	bundled := readBundledSkillNames(canonicalRoot)
	for _, skillRoot := range []string{"skills", ".agents/skills", ".claude/skills"} {
		plan.collectSkills(skillRoot, bundled)
	}
	if len(plan.Skills) > 0 {
		plan.Items = append(plan.Items, ImportPlanItem{
			Group: "comes",
			What:  fmt.Sprintf("%d ability(ies)", len(plan.Skills)),
			To:    "skills/",
			Why:   "Safe Markdown/text abilities imported without scripts or bundled defaults.",
		})
	}

	plan.collectSchedules()
	if len(plan.Schedules) > 0 {
		plan.Items = append(plan.Items, ImportPlanItem{
			Group: "changed",
			What:  fmt.Sprintf("%d automation(s)", len(plan.Schedules)),
			To:    "paused automations",
			Why:   "Imported disabled so nothing runs twice while the old bot is still active.",
		})
	}

	sort.Strings(plan.RefusedPaths)
	plan.RefusedPaths = dedupeSorted(plan.RefusedPaths)
	if len(plan.RefusedPaths) > 0 || plan.LeftOutLines > 0 {
		plan.Items = append(plan.Items, ImportPlanItem{
			Group: "stays",
			What:  "Keys, logins, and secret lines",
			Why:   "Never copied. Re-authenticate inside NeoWarp after import.",
		})
	}
	return plan, nil
}

func (p *ImportPlan) readRel(rel string) (SafeReadResult, bool) {
	res, err := ReadSafeImportFile(p.SourceDir, rel)
	if err != nil {
		if errors.Is(err, ErrImportRefused) || errors.Is(err, ErrImportSymlinkRefused) {
			p.RefusedPaths = append(p.RefusedPaths, rel)
		}
		return SafeReadResult{}, false
	}
	p.LeftOutLines += res.LeftOutLines
	return res, true
}

func (p *ImportPlan) collectMemoryFiles(memDir string) {
	dirPath, err := resolveContainedNoSymlink(p.SourceDir, memDir)
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		rel := memDir + "/" + e.Name()
		if _, exists := p.Memories[rel]; exists {
			continue
		}
		if res, ok := p.readRel(rel); ok && strings.TrimSpace(res.Text) != "" {
			p.Memories[rel] = res.Text
		}
	}
}

func (p *ImportPlan) collectSkills(skillRoot string, bundled map[string]bool) {
	dirPath, err := resolveContainedNoSymlink(p.SourceDir, skillRoot)
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return
	}
	seen := make(map[string]bool, len(p.Skills))
	for _, s := range p.Skills {
		seen[s.Name] = true
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || bundled[e.Name()] || seen[e.Name()] {
			continue
		}
		skillRel := skillRoot + "/" + e.Name()
		skillMdRel := skillRel + "/SKILL.md"
		mdRes, ok := p.readRel(skillMdRel)
		if !ok {
			continue
		}
		files := map[string]string{"SKILL.md": mdRes.Text}
		if subDir, err := resolveContainedNoSymlink(p.SourceDir, skillRel); err == nil {
			if subEntries, err := os.ReadDir(subDir); err == nil {
				for _, se := range subEntries {
					if se.IsDir() || se.Name() == "SKILL.md" || !IsSafeSkillDocument(se.Name()) {
						continue
					}
					if docRes, ok := p.readRel(skillRel + "/" + se.Name()); ok {
						files[se.Name()] = docRes.Text
					}
				}
			}
		}
		seen[e.Name()] = true
		p.Skills = append(p.Skills, ImportedSkill{Name: e.Name(), Files: files})
	}
}

func (p *ImportPlan) collectSchedules() {
	res, ok := p.readRel("cron/jobs.json")
	if !ok {
		return
	}
	var raw any
	if json.Unmarshal([]byte(res.Text), &raw) != nil {
		return
	}
	var list []any
	switch v := raw.(type) {
	case []any:
		list = v
	case map[string]any:
		list, _ = v["jobs"].([]any)
	}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if m["script"] != nil || m["no_agent"] == true {
			continue
		}
		name, _ := m["name"].(string)
		sched := stringOrNested(m["schedule"])
		prompt := firstNonBlank(
			stringVal(m["prompt"]),
			stringVal(m["message"]),
			nestedString(m["payload"], "message"),
		)
		tz := stringVal(m["timezone"])
		if strings.TrimSpace(name) == "" && strings.TrimSpace(prompt) == "" {
			continue
		}
		if strings.TrimSpace(name) == "" {
			name = "imported-schedule"
		}
		p.Schedules = append(p.Schedules, ImportedSchedule{
			Name:     WithoutUnsafeText(strings.TrimSpace(name)),
			Schedule: strings.TrimSpace(sched),
			Timezone: strings.TrimSpace(tz),
			Prompt:   prompt,
			Disabled: true,
		})
	}
}

func readBundledSkillNames(canonicalRoot string) map[string]bool {
	out := make(map[string]bool)
	res, err := ReadSafeImportFile(canonicalRoot, "skills/.bundled_manifest")
	if err != nil {
		return out
	}
	for _, line := range strings.Split(res.Text, "\n") {
		if name, _, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && name != "" {
			out[name] = true
		}
	}
	return out
}

func sanitizeImportRelPath(relPath string) (string, error) {
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", pathguard.ErrTraversal
	}
	norm := strings.ReplaceAll(trimmed, `\`, "/")
	if strings.HasPrefix(norm, "/") || filepath.IsAbs(trimmed) || filepath.VolumeName(trimmed) != "" {
		return "", pathguard.ErrTraversal
	}
	var segs []string
	for _, s := range strings.Split(norm, "/") {
		if s == "" || s == "." {
			continue
		}
		if s == ".." {
			return "", pathguard.ErrTraversal
		}
		segs = append(segs, s)
	}
	if len(segs) == 0 {
		return "", pathguard.ErrTraversal
	}
	return strings.Join(segs, "/"), nil
}

func resolveContainedNoSymlink(canonicalRoot, cleanRel string) (string, error) {
	cur := canonicalRoot
	for _, seg := range strings.Split(cleanRel, "/") {
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			return "", err
		}
		if pathguard.IsSymlinkOrReparsePoint(info) {
			return "", fmt.Errorf("%w: %s", ErrImportSymlinkRefused, cleanRel)
		}
	}
	resolved, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return "", err
	}
	if !pathguard.IsStrictlyWithinRoot(canonicalRoot, resolved) {
		return "", fmt.Errorf("%w: %s escapes root", pathguard.ErrTraversal, cleanRel)
	}
	return resolved, nil
}

var (
	errRegularFileIsDir  = errors.New("target is a directory")
	errRegularFileTooBig = errors.New("file exceeds size limit")
)

func readBoundedRegularFile(absPath string, maxBytes int64) ([]byte, int64, error) {
	info, err := os.Lstat(absPath)
	if err != nil {
		return nil, 0, err
	}
	if info.IsDir() {
		return nil, 0, errRegularFileIsDir
	}
	if info.Size() > maxBytes {
		return nil, info.Size(), errRegularFileTooBig
	}
	f, err := os.Open(absPath)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, 0, errRegularFileTooBig
	}
	return raw, info.Size(), nil
}

func readCappedRedactedText(absPath, relPath string) (SafeReadResult, error) {
	raw, size, err := readBoundedRegularFile(absPath, MaxImportReadBytes)
	if errors.Is(err, errRegularFileIsDir) {
		return SafeReadResult{}, errors.New("bots/importexport: target is a directory")
	}
	if errors.Is(err, errRegularFileTooBig) {
		if size > 0 {
			return SafeReadResult{}, fmt.Errorf("%w: %s (%d bytes)", ErrImportFileTooLarge, relPath, size)
		}
		return SafeReadResult{}, fmt.Errorf("%w: %s", ErrImportFileTooLarge, relPath)
	}
	if err != nil {
		return SafeReadResult{}, err
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return SafeReadResult{}, fmt.Errorf("%w: %s", ErrImportBinaryFile, relPath)
	}
	redacted, leftOut := RedactBotText(string(raw))
	return SafeReadResult{
		Path:         relPath,
		Text:         redacted,
		LeftOutLines: leftOut,
		BytesRead:    len(raw),
	}, nil
}

func stringVal(v any) string {
	s, _ := v.(string)
	return s
}

func stringOrNested(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if m, ok := v.(map[string]any); ok {
		if expr, ok := m["expr"].(string); ok {
			return expr
		}
		if cron, ok := m["cron"].(string); ok {
			return cron
		}
	}
	return ""
}

func nestedString(v any, key string) string {
	if m, ok := v.(map[string]any); ok {
		s, _ := m[key].(string)
		return s
	}
	return ""
}

func firstNonBlank(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func dedupeSorted(sorted []string) []string {
	if len(sorted) <= 1 {
		return sorted
	}
	out := sorted[:0]
	for _, s := range sorted {
		if len(out) == 0 || out[len(out)-1] != s {
			out = append(out, s)
		}
	}
	return out
}

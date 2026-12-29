package home

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	// OpenUISkillName is the managed built-in declarative generative UI skill slug in skills/.system/.
	OpenUISkillName = "declarative-generative-ui"
	// BotCollabSkillName is the managed built-in cross-session Bot collaboration skill slug in skills/.system/.
	BotCollabSkillName     = "bot-collaboration"
	SystemSkillsDirName    = ".system"
	SystemSkillsMarkerFile = ".neowarp-system-skills.marker"
)

//go:embed prompts/openui_guide.md
var embeddedOpenUIGuide string

//go:embed all:skills/declarative-generative-ui
var embeddedOpenUISkillFS embed.FS

//go:embed all:skills/bot-collaboration
var embeddedBotCollabSkillFS embed.FS

type homeOverlayState struct {
	openUIGuide       string
	hasOpenUIGuide    bool
	openUISkillFiles  map[string]string
	extraSystemSkills map[string]map[string]string
	starterSkillMD    map[string]string
	starterSkillDesc  map[string]string
	warehouseBuiltins map[string]WarehouseTemplate
}

var (
	homeOverlayMu      sync.RWMutex
	homeOverlayDataDir string
	homeOverlay        homeOverlayState
)

// SetOverlayDataDir configures the data directory for OpenUI, skill, and warehouse overlays
// and immediately loads overrides from <dataDir>/plugins/{openui,warehouse}.
func SetOverlayDataDir(dataDir string) error {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		homeOverlayMu.Lock()
		homeOverlayDataDir = ""
		homeOverlay = homeOverlayState{}
		homeOverlayMu.Unlock()
		return nil
	}
	next, err := loadHomeOverlayState(trimmed)
	homeOverlayMu.Lock()
	homeOverlayDataDir = trimmed
	homeOverlay = next
	homeOverlayMu.Unlock()
	return err
}

// ReloadOverrides reloads OpenUI docs, system skills, starter skills, and warehouse overlays
// from the configured overlay data directory without restarting the process.
func ReloadOverrides() error {
	homeOverlayMu.RLock()
	dataDir := homeOverlayDataDir
	homeOverlayMu.RUnlock()
	if dataDir == "" {
		homeOverlayMu.Lock()
		homeOverlay = homeOverlayState{}
		homeOverlayMu.Unlock()
		return nil
	}
	next, err := loadHomeOverlayState(dataDir)
	homeOverlayMu.Lock()
	if homeOverlayDataDir == dataDir {
		homeOverlay = next
	}
	homeOverlayMu.Unlock()
	return err
}

func loadHomeOverlayState(dataDir string) (homeOverlayState, error) {
	var state homeOverlayState
	var errs []error

	openUIDir := filepath.Join(dataDir, "plugins", "openui")
	if guide, ok, err := readOpenUIGuideOverride(openUIDir); err != nil {
		errs = append(errs, err)
	} else if ok {
		state.openUIGuide = guide
		state.hasOpenUIGuide = true
	}

	openUIFiles, extraSkills, starterMD, err := loadOpenUISkillsOverride(openUIDir)
	if err != nil {
		errs = append(errs, err)
	}
	state.openUISkillFiles = openUIFiles
	state.extraSystemSkills = extraSkills
	state.starterSkillMD = starterMD

	if descMap, err := loadStarterSkillDescOverride(openUIDir); err != nil {
		errs = append(errs, err)
	} else {
		state.starterSkillDesc = descMap
	}

	if whMap, err := loadWarehouseOverlays(dataDir); err != nil {
		errs = append(errs, err)
		state.warehouseBuiltins = whMap
	} else {
		state.warehouseBuiltins = whMap
	}

	return state, errors.Join(errs...)
}

func readOpenUIGuideOverride(openUIDir string) (string, bool, error) {
	candidates := []string{
		filepath.Join(openUIDir, "openui_guide.md"),
		filepath.Join(openUIDir, "prompts", "openui_guide.md"),
	}
	for _, path := range candidates {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", false, fmt.Errorf("bots/home: stat %s: %w", path, err)
		}
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", false, fmt.Errorf("bots/home: read %s: %w", path, err)
		}
		text := strings.TrimRight(normalizeLF(string(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))), "\n")
		if strings.TrimSpace(text) == "" {
			continue
		}
		return text, true, nil
	}
	return "", false, nil
}

func loadOpenUISkillsOverride(openUIDir string) (map[string]string, map[string]map[string]string, map[string]string, error) {
	skillsRoot := filepath.Join(openUIDir, "skills")
	info, err := os.Lstat(skillsRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("bots/home: stat %s: %w", skillsRoot, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, nil, nil, nil
	}

	openUIFiles := make(map[string]string)
	extraSkills := make(map[string]map[string]string)
	starterMD := make(map[string]string)
	var errs []error

	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("bots/home: read %s: %w", skillsRoot, err)
	}
	var canonicalOpenUIDir string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(skillsRoot, name)
		linfo, lerr := os.Lstat(full)
		if lerr != nil || linfo.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if !linfo.IsDir() {
			raw, rerr := os.ReadFile(full)
			if rerr != nil {
				errs = append(errs, fmt.Errorf("bots/home: read %s: %w", full, rerr))
				continue
			}
			openUIFiles[name] = normalizeLF(string(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})))
			continue
		}
		if name == "references" {
			files, werr := readRegularTreeLF(full)
			if werr != nil {
				errs = append(errs, werr)
			}
			for rel, body := range files {
				openUIFiles["references/"+rel] = body
			}
			continue
		}
		if name == OpenUISkillName {
			canonicalOpenUIDir = full
			continue
		}
		if ValidateSlug(name) != nil {
			continue
		}
		files, werr := readRegularTreeLF(full)
		if werr != nil {
			errs = append(errs, werr)
		}
		if md, ok := files["SKILL.md"]; ok && strings.TrimSpace(md) != "" {
			extraSkills[name] = files
			starterMD[name] = md
		}
	}
	if canonicalOpenUIDir != "" {
		files, werr := readRegularTreeLF(canonicalOpenUIDir)
		if werr != nil {
			errs = append(errs, werr)
		}
		for rel, body := range files {
			openUIFiles[rel] = body
		}
	}

	if len(openUIFiles) == 0 {
		openUIFiles = nil
	}
	if len(extraSkills) == 0 {
		extraSkills = nil
	}
	if len(starterMD) == 0 {
		starterMD = nil
	}
	return openUIFiles, extraSkills, starterMD, errors.Join(errs...)
}

func readRegularTreeLF(root string) (map[string]string, error) {
	out := make(map[string]string)
	var errs []error
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		if p == root {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			errs = append(errs, fmt.Errorf("bots/home: read %s: %w", p, rerr))
			return nil
		}
		out[filepath.ToSlash(rel)] = normalizeLF(string(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})))
		return nil
	})
	return out, errors.Join(errs...)
}

func loadStarterSkillDescOverride(openUIDir string) (map[string]string, error) {
	path := filepath.Join(openUIDir, "starter_skills.json")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bots/home: stat %s: %w", path, err)
	}
	if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("bots/home: read %s: %w", path, err)
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	if len(trimmed) == 0 {
		return nil, nil
	}
	var parsed map[string]string
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, fmt.Errorf("bots/home: parse %s: %w", path, err)
	}
	out := make(map[string]string, len(parsed))
	for k, v := range parsed {
		slug := strings.TrimSpace(k)
		desc := strings.TrimSpace(v)
		if slug != "" && desc != "" && ValidateSlug(slug) == nil {
			out[slug] = desc
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func normalizeLF(text string) string {
	return strings.ReplaceAll(text, "\r\n", "\n")
}

// OpenUIGuide returns the compact OpenUI Lang 1.0 summary injected only into Bot
// sessions (never regular Chat); full references live under skills/.system/declarative-generative-ui/.
func OpenUIGuide() string {
	homeOverlayMu.RLock()
	if homeOverlay.hasOpenUIGuide {
		guide := homeOverlay.openUIGuide
		homeOverlayMu.RUnlock()
		return guide
	}
	homeOverlayMu.RUnlock()
	return strings.TrimRight(normalizeLF(embeddedOpenUIGuide), "\n")
}

// OpenUIGuideExample returns the fenced OpenUI snippet embedded inside OpenUIGuide.
func OpenUIGuideExample() string {
	guide := OpenUIGuide()
	start := strings.Index(guide, "```openui\n")
	if start < 0 {
		return ""
	}
	rest := guide[start:]
	end := strings.Index(rest[len("```openui\n"):], "\n```")
	if end < 0 {
		return ""
	}
	return rest[:len("```openui\n")+end+len("\n```")]
}

// OpenUISkillFiles returns every managed file inside skills/.system/declarative-generative-ui/ keyed by slash path.
func OpenUISkillFiles() map[string]string {
	out := make(map[string]string, 8)
	const root = "skills/" + OpenUISkillName
	_ = fs.WalkDir(embeddedOpenUISkillFS, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, rerr := embeddedOpenUISkillFS.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		rel := strings.TrimPrefix(p, root+"/")
		out[rel] = normalizeLF(string(raw))
		return nil
	})
	homeOverlayMu.RLock()
	for rel, body := range homeOverlay.openUISkillFiles {
		out[rel] = body
	}
	homeOverlayMu.RUnlock()
	return out
}

// BotCollabSkillFiles returns every managed file inside skills/.system/bot-collaboration/ keyed by slash path.
func BotCollabSkillFiles() map[string]string {
	out := make(map[string]string, 2)
	const root = "skills/" + BotCollabSkillName
	_ = fs.WalkDir(embeddedBotCollabSkillFS, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, rerr := embeddedBotCollabSkillFS.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		rel := strings.TrimPrefix(p, root+"/")
		out[rel] = normalizeLF(string(raw))
		return nil
	})
	return out
}

func allSystemSkillTrees() map[string]map[string]string {
	trees := map[string]map[string]string{
		OpenUISkillName:    OpenUISkillFiles(),
		BotCollabSkillName: BotCollabSkillFiles(),
	}
	homeOverlayMu.RLock()
	for name, files := range homeOverlay.extraSystemSkills {
		trees[name] = maps.Clone(files)
	}
	homeOverlayMu.RUnlock()
	return trees
}

func fingerprintSystemSkillTrees(trees map[string]map[string]string) string {
	h := sha256.New()
	for _, skillName := range slices.Sorted(maps.Keys(trees)) {
		files := trees[skillName]
		for _, rel := range slices.Sorted(maps.Keys(files)) {
			h.Write([]byte(skillName))
			h.Write([]byte{'/'})
			h.Write([]byte(rel))
			h.Write([]byte{0})
			h.Write([]byte(files[rel]))
			h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SystemSkillsFingerprint returns the deterministic SHA-256 fingerprint of all active system skills.
func SystemSkillsFingerprint() string {
	return fingerprintSystemSkillTrees(allSystemSkillTrees())
}

// InstallSystemSkills materializes active system skills into <rootDir>/skills/.system/
// using a fingerprint marker skip and atomic directory swap (matching Codex's .system model).
func InstallSystemSkills(rootDir string) (string, error) {
	rootDir = strings.TrimSpace(rootDir)
	if rootDir == "" {
		return "", nil
	}
	unlock := pathguard.LockPath(rootDir)
	defer unlock()

	skillsDir := filepath.Join(rootDir, "skills")
	systemDir := filepath.Join(skillsDir, SystemSkillsDirName)
	markerPath := filepath.Join(systemDir, SystemSkillsMarkerFile)
	trees := allSystemSkillTrees()
	wantFP := fingerprintSystemSkillTrees(trees)

	if cur, err := os.ReadFile(markerPath); err == nil && strings.TrimSpace(string(cur)) == wantFP {
		allPresent := true
		for skillName := range trees {
			skillMD := filepath.Join(systemDir, skillName, "SKILL.md")
			if fi, serr := os.Stat(skillMD); serr != nil || !fi.Mode().IsRegular() {
				allPresent = false
				break
			}
		}
		if allPresent {
			return systemDir, nil
		}
	}

	if err := os.MkdirAll(skillsDir, 0o700); err != nil {
		return "", err
	}
	stageDir := filepath.Join(skillsDir, ".system-stage-"+newShortID(wantFP))
	backupDir := filepath.Join(skillsDir, ".system-bak-"+newShortID(wantFP))
	_ = os.RemoveAll(stageDir)

	for _, skillName := range slices.Sorted(maps.Keys(trees)) {
		files := trees[skillName]
		for _, rel := range slices.Sorted(maps.Keys(files)) {
			dst := filepath.Join(stageDir, skillName, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				_ = os.RemoveAll(stageDir)
				return "", err
			}
			if err := pathguard.WriteFileAtomic(dst, []byte(files[rel]), 0o600); err != nil {
				_ = os.RemoveAll(stageDir)
				return "", err
			}
		}
	}
	if err := pathguard.WriteFileAtomic(filepath.Join(stageDir, SystemSkillsMarkerFile), []byte(wantFP+"\n"), 0o600); err != nil {
		_ = os.RemoveAll(stageDir)
		return "", err
	}

	hadExisting := false
	if _, err := os.Lstat(systemDir); err == nil {
		hadExisting = true
		_ = os.RemoveAll(backupDir)
		if err := os.Rename(systemDir, backupDir); err != nil {
			_ = os.RemoveAll(stageDir)
			return "", err
		}
	}
	if err := os.Rename(stageDir, systemDir); err != nil {
		_ = os.RemoveAll(stageDir)
		if hadExisting {
			_ = os.Rename(backupDir, systemDir)
		}
		return "", err
	}
	if hadExisting {
		_ = os.RemoveAll(backupDir)
	}
	return systemDir, nil
}

func writeManagedOpenUISkill(folder string) error {
	_, err := InstallSystemSkills(folder)
	return err
}

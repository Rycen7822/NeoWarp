package home

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	// OpenUISkillName is the managed built-in declarative generative UI skill slug in skills/.system/.
	OpenUISkillName               = "declarative-generative-ui"
	SystemSkillsDirName           = ".system"
	SystemSkillsMarkerFile        = ".neowarp-system-skills.marker"
	legacyOpenUIReferenceFileName = "OPENUI_REFERENCE.md"
)

//go:embed prompts/openui_guide.md
var embeddedOpenUIGuide string

//go:embed all:skills/declarative-generative-ui
var embeddedOpenUISkillFS embed.FS

func normalizeLF(text string) string {
	return strings.ReplaceAll(text, "\r\n", "\n")
}

// OpenUIGuide returns the compact OpenUI Lang 1.0 summary injected only into Bot
// sessions (never regular Chat); full references live under skills/.system/declarative-generative-ui/.
func OpenUIGuide() string {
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
	return out
}

// SystemSkillsFingerprint returns the deterministic SHA-256 fingerprint of all embedded system skills.
func SystemSkillsFingerprint() string {
	files := OpenUISkillFiles()
	h := sha256.New()
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		h.Write([]byte(OpenUISkillName))
		h.Write([]byte{'/'})
		h.Write([]byte(rel))
		h.Write([]byte{0})
		h.Write([]byte(files[rel]))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// InstallSystemSkills materializes embedded system skills into <rootDir>/skills/.system/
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
	wantFP := SystemSkillsFingerprint()

	if cur, err := os.ReadFile(markerPath); err == nil && strings.TrimSpace(string(cur)) == wantFP {
		skillMD := filepath.Join(systemDir, OpenUISkillName, "SKILL.md")
		if fi, serr := os.Stat(skillMD); serr == nil && fi.Mode().IsRegular() {
			return systemDir, nil
		}
	}

	if err := os.MkdirAll(skillsDir, 0o700); err != nil {
		return "", err
	}
	stageDir := filepath.Join(skillsDir, ".system-stage-"+newShortID(wantFP))
	backupDir := filepath.Join(skillsDir, ".system-bak-"+newShortID(wantFP))
	_ = os.RemoveAll(stageDir)

	files := OpenUISkillFiles()
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		dst := filepath.Join(stageDir, OpenUISkillName, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			_ = os.RemoveAll(stageDir)
			return "", err
		}
		if err := pathguard.WriteFileAtomic(dst, []byte(files[rel]), 0o600); err != nil {
			_ = os.RemoveAll(stageDir)
			return "", err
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
	if _, err := InstallSystemSkills(folder); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(folder, legacyOpenUIReferenceFileName))
	return nil
}

package home

import (
	"embed"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	// OpenUISkillName is the managed built-in OpenUI skill directory under <botHome>/skills/.
	OpenUISkillName               = "neowarp-openui"
	legacyOpenUIReferenceFileName = "OPENUI_REFERENCE.md"
)

//go:embed prompts/openui_guide.md
var embeddedOpenUIGuide string

//go:embed all:skills/neowarp-openui
var embeddedOpenUISkillFS embed.FS

func normalizeLF(text string) string {
	return strings.ReplaceAll(text, "\r\n", "\n")
}

// OpenUIGuide returns the compact OpenUI Lang 1.0 summary injected only into Bot
// sessions (never regular Chat); full references live under skills/neowarp-openui/.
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

// OpenUISkillFiles returns every managed file inside skills/neowarp-openui/ keyed by slash path.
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

func writeManagedOpenUISkill(folder string) error {
	skillRoot := filepath.Join(folder, "skills", OpenUISkillName)
	files := OpenUISkillFiles()
	expectedRefs := make(map[string]bool, len(files))
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		if strings.HasPrefix(rel, "references/") {
			expectedRefs[path.Base(rel)] = true
		}
		dst := filepath.Join(skillRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		body := files[rel]
		if cur, err := os.ReadFile(dst); err == nil && string(cur) == body {
			continue
		}
		if err := pathguard.WriteFileAtomic(dst, []byte(body), 0o600); err != nil {
			return err
		}
	}
	refsDir := filepath.Join(skillRoot, "references")
	if entries, err := os.ReadDir(refsDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") && !expectedRefs[e.Name()] {
				_ = os.Remove(filepath.Join(refsDir, e.Name()))
			}
		}
	}
	_ = os.Remove(filepath.Join(folder, legacyOpenUIReferenceFileName))
	return nil
}

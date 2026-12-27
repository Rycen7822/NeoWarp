package home

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const maxStarterSkillNameLen = 64

var starterSkillDescriptions = map[string]string{
	"pr-review":     "Structured PR diff review checklist",
	"test-triage":   "Isolate flaky and failing test causes",
	"work-items":    "Keep work item statuses and links current",
	"release-notes": "Draft changelog notes from merged commits",
	"code-audit":    "Trace call graphs and architecture boundaries",
}

// NormalizeSelectedSkills trims, validates, and deduplicates starter skill slugs.
func NormalizeSelectedSkills(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		slug := strings.TrimSpace(item)
		if slug == "" {
			continue
		}
		if len(slug) > maxStarterSkillNameLen {
			return nil, fmt.Errorf("%w: skill name length %d", ErrInvalidSlug, len(slug))
		}
		if err := ValidateSlug(slug); err != nil {
			return nil, err
		}
		if _, dup := seen[slug]; dup {
			continue
		}
		seen[slug] = struct{}{}
		out = append(out, slug)
	}
	return out, nil
}

// InstallStarterSkills writes starter SKILL.md files for each validated skill
// slug strictly inside botFolder/skills/<slug>/.
func InstallStarterSkills(botFolder string, skills []string) error {
	root, err := pathguard.ResolveRootDir(botFolder, "bot home")
	if err != nil {
		return err
	}
	for _, slug := range skills {
		skillDir := filepath.Join(root, "skills", slug)
		skillMD := filepath.Join(skillDir, "SKILL.md")
		if !pathguard.IsStrictlyWithinRoot(root, skillDir) || !pathguard.IsStrictlyWithinRoot(root, skillMD) {
			return fmt.Errorf("%w: %s", pathguard.ErrTraversal, slug)
		}
		if err := os.MkdirAll(skillDir, 0o700); err != nil {
			return err
		}
		if err := pathguard.WriteFileAtomic(skillMD, []byte(RenderStarterSkillMD(slug)), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// RenderStarterSkillMD renders the frontmatter and starter body for a built-in skill slug.
func RenderStarterSkillMD(slug string) string {
	homeOverlayMu.RLock()
	if md := homeOverlay.starterSkillMD[slug]; md != "" {
		homeOverlayMu.RUnlock()
		return md
	}
	desc := homeOverlay.starterSkillDesc[slug]
	homeOverlayMu.RUnlock()
	if desc == "" {
		desc = starterSkillDescriptions[slug]
	}
	if desc == "" {
		desc = "Starter skill " + slug
	}
	return strings.Join([]string{
		"---",
		"name: " + slug,
		"description: " + strconv.Quote(desc),
		"---",
		"",
		"# " + slug,
		"",
		desc + ".",
		"",
	}, "\n")
}

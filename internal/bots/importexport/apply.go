package importexport

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

// ParseImportApp resolves a user-supplied external app name into an ImportApp.
func ParseImportApp(raw string) (ImportApp, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(AppFolder):
		return AppFolder, nil
	case string(AppOrca):
		return AppOrca, nil
	case string(AppOpenClaw):
		return AppOpenClaw, nil
	case string(AppHermes):
		return AppHermes, nil
	case string(AppOpenBot):
		return AppOpenBot, nil
	default:
		return "", fmt.Errorf("unsupported import app %q", raw)
	}
}

// TruncateImportPreview trims text to at most maxRunes runes, appending "..." when truncated.
func TruncateImportPreview(text string, maxRunes int) string {
	trimmed := strings.TrimSpace(text)
	if maxRunes <= 0 || utf8.RuneCountInString(trimmed) <= maxRunes {
		return trimmed
	}
	var b strings.Builder
	count := 0
	for _, r := range trimmed {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String() + "..."
}

// ResolveImportSlug returns explicitSlug if provided, or derives a collision-free
// slug from fallbackName using isTaken to probe existing bot slugs.
func ResolveImportSlug(explicitSlug, fallbackName string, isTaken func(slug string) bool) string {
	if trimmed := strings.TrimSpace(explicitSlug); trimmed != "" {
		return trimmed
	}
	base := home.DeriveSlug(fallbackName, "bot")
	if isTaken == nil || !isTaken(base) {
		return base
	}
	for i := 2; i <= 100; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !isTaken(cand) {
			return cand
		}
	}
	return home.DeriveSlug("", "bot")
}

// InstallImportedSkills sanitizes and writes imported skills into botFolder/skills/<name>/,
// returning the count of installed skills.
func InstallImportedSkills(botFolder string, skills []ImportedSkill) (int, error) {
	if len(skills) == 0 {
		return 0, nil
	}
	root, err := pathguard.ResolveRootDir(botFolder, "bot home")
	if err != nil {
		return 0, err
	}
	imported := 0
	for _, sk := range skills {
		if home.ValidateSlug(sk.Name) != nil {
			continue
		}
		rawMD, hasMD := sk.Files["SKILL.md"]
		if !hasMD {
			continue
		}
		sanitizedMD, _, ok := SanitizeSkillMD(rawMD, sk.Name)
		if !ok {
			if strings.HasPrefix(strings.TrimLeft(rawMD, "\ufeff \t\r\n"), "---") {
				continue
			}
			sanitizedMD = "---\nname: " + sk.Name + "\n---\n" + WithoutHiddenCharacters(rawMD)
		}
		skillDir := filepath.Join(root, "skills", sk.Name)
		skillMD := filepath.Join(skillDir, "SKILL.md")
		if !pathguard.IsStrictlyWithinRoot(root, skillDir) || !pathguard.IsStrictlyWithinRoot(root, skillMD) {
			return imported, fmt.Errorf("%w: %s", pathguard.ErrTraversal, sk.Name)
		}
		if err := os.MkdirAll(skillDir, 0o700); err != nil {
			return imported, err
		}
		if err := pathguard.WriteFileAtomic(skillMD, []byte(sanitizedMD), 0o600); err != nil {
			return imported, err
		}
		for rel, content := range sk.Files {
			if rel == "SKILL.md" || !IsSafeSkillDocument(rel) {
				continue
			}
			target := filepath.Join(skillDir, filepath.FromSlash(rel))
			if !pathguard.IsStrictlyWithinRoot(skillDir, target) {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return imported, err
			}
			clean := WithoutHiddenCharacters(content)
			if err := pathguard.WriteFileAtomic(target, []byte(clean), 0o600); err != nil {
				return imported, err
			}
		}
		imported++
	}
	return imported, nil
}

// CopyVerifiedArchiveFiles copies verified skill, memory, and avatar files
// from a staged unpacked archive directory strictly into botFolder.
func CopyVerifiedArchiveFiles(stageDir, botFolder string, entries []TransportFileEntry) error {
	stageRoot, err := pathguard.ResolveRootDir(stageDir, "import stage")
	if err != nil {
		return err
	}
	botRoot, err := pathguard.ResolveRootDir(botFolder, "bot home")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Role, "skill:") && entry.Role != "memory" && entry.Role != "avatar" {
			continue
		}
		src := filepath.Join(stageRoot, filepath.FromSlash(entry.Path))
		dst := filepath.Join(botRoot, filepath.FromSlash(entry.Path))
		if !pathguard.IsStrictlyWithinRoot(stageRoot, src) || !pathguard.IsStrictlyWithinRoot(botRoot, dst) {
			return fmt.Errorf("%w: %s", pathguard.ErrTraversal, entry.Path)
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := pathguard.WriteFileAtomic(dst, raw, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// DiscoverExportMemoryTopics returns sorted valid memory topic slugs found in botFolder/memory/.
func DiscoverExportMemoryTopics(botFolder string) []string {
	entries, err := os.ReadDir(filepath.Join(botFolder, "memory"))
	if err != nil {
		return nil
	}
	var topics []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		topic := strings.TrimSuffix(e.Name(), ".md")
		if home.ValidateSlug(topic) == nil {
			topics = append(topics, topic)
		}
	}
	sort.Strings(topics)
	return topics
}

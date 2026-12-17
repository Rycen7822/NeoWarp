package importexport

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

const (
	// BotPackageSchemaVersion is the schema version of BotPackageV1.
	BotPackageSchemaVersion = 1
	// TransportManifestPath is always the first entry in a Bot package archive.
	TransportManifestPath = "bot-package-manifest.json"
	// BotPackageManifestPath is the sanitized bot metadata entry inside the archive.
	BotPackageManifestPath = "bot.json"
	// BotPackageSoulPath is the bot persona document inside the archive.
	BotPackageSoulPath = "SOUL.md"
	// BotPackageAvatarPath is the metadata-stripped PNG avatar entry inside the archive.
	BotPackageAvatarPath = "avatar.png"

	// MaxArchiveFiles caps the number of file entries in one .tar.gz bot package.
	MaxArchiveFiles = 256
	// MaxArchiveSingleFileBytes caps any single extracted file at 2 MiB.
	MaxArchiveSingleFileBytes = 2 * 1024 * 1024
	// MaxArchiveTotalBytes caps total uncompressed bytes extracted from one archive at 16 MiB.
	MaxArchiveTotalBytes = 16 * 1024 * 1024
	// MaxArchiveCompressedBytes caps compressed archive input size at 16 MiB.
	MaxArchiveCompressedBytes = 16 * 1024 * 1024
)

// Package export and extraction sentinel errors.
var (
	ErrExportBlockedBySecret  = errors.New("bots/importexport: export blocked because secret was detected")
	ErrPackageInvalid         = errors.New("bots/importexport: invalid bot package archive")
	ErrPackagePathDisallowed  = errors.New("bots/importexport: archive entry path is not allowed")
	ErrPackageSymlinkRejected = errors.New("bots/importexport: archive contains non-regular or symlink entry")
	ErrPackageLimitExceeded   = errors.New("bots/importexport: archive exceeded file or byte limit")
	ErrPackageDigestMismatch  = errors.New("bots/importexport: archive file digest mismatch")
)

var (
	reSafeSlug      = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	reSkillDocExt   = regexp.MustCompile(`(?i)\.(?:md|markdown|txt)$`)
	autoLoadedSkill = map[string]bool{
		"claude.md": true,
		"agents.md": true,
		"gemini.md": true,
	}
)

// PackageSkillRef declares one skill included in BotPackageV1.
type PackageSkillRef struct {
	Name string `json:"name"`
}

// PackageTool declares one credential-free MCP tool address in BotPackageV1.
type PackageTool struct {
	Name    string   `json:"name"`
	URL     string   `json:"url,omitempty"`
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
}

// PackageSchedule declares one schedule template inside BotPackageV1.
type PackageSchedule struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Timezone string `json:"timezone,omitempty"`
	Prompt   string `json:"prompt"`
	Disabled bool   `json:"disabled"`
}

// PackageMemoryRef declares one explicitly opted-in memory topic in BotPackageV1.
type PackageMemoryRef struct {
	Topic string `json:"topic"`
}

// BotPackageV1 is the sanitized bot.json manifest carried inside offline .tar.gz exports.
type BotPackageV1 struct {
	SchemaVersion int                `json:"schema_version"`
	Name          string             `json:"name"`
	Purpose       string             `json:"purpose,omitempty"`
	AgentHint     string             `json:"agent_hint,omitempty"`
	HasAvatar     bool               `json:"has_avatar,omitempty"`
	SetupNote     string             `json:"setup_note,omitempty"`
	Skills        []PackageSkillRef  `json:"skills,omitempty"`
	Tools         []PackageTool      `json:"tools,omitempty"`
	Schedules     []PackageSchedule  `json:"schedules,omitempty"`
	Memory        []PackageMemoryRef `json:"memory,omitempty"`
}

// TransportFileEntry describes one verified file inside a Bot package archive.
type TransportFileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Role   string `json:"role"`
}

// TransportManifest is the leading integrity inventory (bot-package-manifest.json).
type TransportManifest struct {
	SchemaVersion int                  `json:"schema_version"`
	Kind          string               `json:"kind"`
	DisplayName   string               `json:"display_name"`
	Files         []TransportFileEntry `json:"files"`
	BotDigest     string               `json:"bot_digest"`
}

// ExportOptions configures ExportBotPackage. Memory is strictly OFF by default
// unless topic slugs are explicitly listed in IncludeMemoryTopics.
type ExportOptions struct {
	BotDir              string
	ArchivePath         string
	Name                string
	Purpose             string
	AgentHint           string
	SetupNote           string
	Tools               []PackageTool
	Schedules           []PackageSchedule
	IncludeSkills       []string
	IncludeMemoryTopics []string
	IncludeAvatar       bool
}

// ExportResult describes a verified, atomically published .tar.gz Bot package.
type ExportResult struct {
	ArchivePath     string            `json:"archive_path"`
	ArchiveSHA256   string            `json:"archive_sha256"`
	CompressedBytes int64             `json:"compressed_bytes"`
	Manifest        TransportManifest `json:"manifest"`
	Bot             BotPackageV1      `json:"bot"`
	NotIncluded     []string          `json:"not_included,omitempty"`
	Flags           []TextFlag        `json:"flags,omitempty"`
}

// ImportArchiveExpect optionally pins expected integrity digests during archive import.
type ImportArchiveExpect struct {
	BotDigest     string
	ArchiveSHA256 string
}

// ImportedPackage is the verified output of ImportBotPackageArchive.
type ImportedPackage struct {
	Manifest        TransportManifest `json:"manifest"`
	Bot             BotPackageV1      `json:"bot"`
	ArchiveSHA256   string            `json:"archive_sha256"`
	CompressedBytes int64             `json:"compressed_bytes"`
}

// IsSafeSkillDocument reports whether relPath inside skills/<name>/ is an allowed
// plain Markdown/text document (excluding scripts, agents/, dotfiles, and auto-loaded files).
func IsSafeSkillDocument(relPath string) bool {
	if relPath == "SKILL.md" {
		return true
	}
	norm := strings.ReplaceAll(relPath, `\`, "/")
	segs := strings.Split(norm, "/")
	if len(segs) == 0 || strings.EqualFold(segs[0], "agents") {
		return false
	}
	for _, s := range segs {
		if s == "" || s == "." || s == ".." || strings.HasPrefix(s, ".") {
			return false
		}
	}
	base := strings.ToLower(segs[len(segs)-1])
	if autoLoadedSkill[base] {
		return false
	}
	return reSkillDocExt.MatchString(base)
}

// SanitizeSkillMD rebuilds a SKILL.md document keeping ONLY frontmatter name
// (matching expectedName) and optional plain-string description, dropping all
// privilege/tool/hook keys and rejecting YAML aliases, anchors, or duplicate keys.
func SanitizeSkillMD(text, expectedName string) (string, []string, bool) {
	if !reSafeSlug.MatchString(expectedName) {
		return "", nil, false
	}
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	lines := strings.Split(norm, "\n")
	if len(lines) < 3 || strings.TrimRight(lines[0], " \t") != "---" {
		return "", nil, false
	}
	endIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], " \t") == "---" {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return "", nil, false
	}

	seen := make(map[string]bool)
	var nameVal string
	var descVal string
	var hasDesc bool
	var dropped []string
	lastKeyDropped := false

	for _, rawLine := range lines[1:endIdx] {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(rawLine, " ") || strings.HasPrefix(rawLine, "\t") {
			if !lastKeyDropped {
				return "", nil, false
			}
			continue
		}
		key, val, ok := strings.Cut(rawLine, ":")
		if !ok {
			return "", nil, false
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if key == "" || key == "<<" || seen[key] {
			return "", nil, false
		}
		if strings.HasPrefix(val, "&") || strings.HasPrefix(val, "*") || strings.HasPrefix(val, "!") {
			return "", nil, false
		}
		seen[key] = true
		switch key {
		case "name":
			parsed, ok := parseSimpleYAMLScalar(val)
			if !ok {
				return "", nil, false
			}
			nameVal = parsed
			lastKeyDropped = false
		case "description":
			parsed, ok := parseSimpleYAMLScalar(val)
			if !ok {
				return "", nil, false
			}
			descVal = parsed
			hasDesc = true
			lastKeyDropped = false
		default:
			dropped = append(dropped, key)
			lastKeyDropped = true
		}
	}
	if nameVal != expectedName {
		return "", nil, false
	}

	var fm strings.Builder
	fm.WriteString("---\n")
	fm.WriteString("name: ")
	fm.WriteString(expectedName)
	fm.WriteByte('\n')
	if hasDesc {
		cleanDesc := collapseSpaces(WithoutHiddenCharacters(descVal))
		if cleanDesc != "" {
			fm.WriteString("description: ")
			fm.WriteString(strconv.Quote(cleanDesc))
			fm.WriteByte('\n')
		}
	}
	fm.WriteString("---\n")
	fm.WriteString(WithoutHiddenCharacters(strings.Join(lines[endIdx+1:], "\n")))
	return fm.String(), dropped, true
}

// ExportBotPackage builds a sanitized offline .tar.gz Bot package from opts.BotDir,
// hard-blocking if any secret is detected, verifies by roundtrip extraction, and
// atomically renames the archive into opts.ArchivePath.
func ExportBotPackage(opts ExportOptions) (*ExportResult, error) {
	canonicalRoot, err := pathguard.ResolveRootDir(opts.BotDir, "bot directory")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.ArchivePath) == "" {
		return nil, errors.New("bots/importexport: archive path is required")
	}
	botName := strings.TrimSpace(WithoutUnsafeText(opts.Name))
	if botName == "" {
		botName = filepath.Base(canonicalRoot)
	}

	files := make(map[string][]byte)
	textFiles := make(map[string]string)
	var notIncluded []string

	soulBytes, err := readContainedFileBytes(canonicalRoot, BotPackageSoulPath, MaxArchiveSingleFileBytes)
	if err != nil {
		return nil, fmt.Errorf("bots/importexport: read SOUL.md: %w", err)
	}
	soulText, ok := decodePlainUTF8(soulBytes)
	if !ok {
		return nil, fmt.Errorf("%w: SOUL.md is not valid UTF-8 text", ErrPackageInvalid)
	}
	soulClean := WithoutHiddenCharacters(soulText)
	files[BotPackageSoulPath] = []byte(soulClean)
	textFiles[BotPackageSoulPath] = soulClean

	var skillRefs []PackageSkillRef
	skillNames := opts.IncludeSkills
	if skillNames == nil {
		skillNames = discoverBotSkillNames(canonicalRoot)
	}
	sort.Strings(skillNames)
	for _, skillName := range dedupeSorted(skillNames) {
		if !reSafeSlug.MatchString(skillName) {
			notIncluded = append(notIncluded, skillName)
			continue
		}
		skillDir, sErr := resolveContainedNoSymlink(canonicalRoot, "skills/"+skillName)
		if sErr != nil {
			notIncluded = append(notIncluded, skillName)
			continue
		}
		mdBytes, mdErr := readContainedFileBytes(canonicalRoot, "skills/"+skillName+"/SKILL.md", MaxArchiveSingleFileBytes)
		if mdErr != nil {
			notIncluded = append(notIncluded, skillName)
			continue
		}
		mdText, ok := decodePlainUTF8(mdBytes)
		if !ok {
			notIncluded = append(notIncluded, skillName)
			continue
		}
		sanitizedMD, droppedKeys, valid := SanitizeSkillMD(mdText, skillName)
		if !valid {
			notIncluded = append(notIncluded, skillName)
			continue
		}
		for _, k := range droppedKeys {
			notIncluded = append(notIncluded, k+" in "+skillName)
		}
		mdPkgPath := "skills/" + skillName + "/SKILL.md"
		files[mdPkgPath] = []byte(sanitizedMD)
		textFiles[mdPkgPath] = sanitizedMD
		skillRefs = append(skillRefs, PackageSkillRef{Name: skillName})

		collectExportSkillDocs(canonicalRoot, skillDir, skillName, "", files, textFiles, &notIncluded)
	}

	var memRefs []PackageMemoryRef
	if len(opts.IncludeMemoryTopics) > 0 {
		topics := append([]string(nil), opts.IncludeMemoryTopics...)
		sort.Strings(topics)
		for _, topic := range dedupeSorted(topics) {
			if !reSafeSlug.MatchString(topic) {
				notIncluded = append(notIncluded, "memory/"+topic+".md")
				continue
			}
			rel := "memory/" + topic + ".md"
			raw, mErr := readContainedFileBytes(canonicalRoot, rel, MaxArchiveSingleFileBytes)
			if mErr != nil {
				notIncluded = append(notIncluded, rel)
				continue
			}
			txt, ok := decodePlainUTF8(raw)
			if !ok {
				notIncluded = append(notIncluded, rel)
				continue
			}
			clean := WithoutHiddenCharacters(txt)
			files[rel] = []byte(clean)
			textFiles[rel] = clean
			memRefs = append(memRefs, PackageMemoryRef{Topic: topic})
		}
	}

	var cleanTools []PackageTool
	for _, tool := range opts.Tools {
		if strings.TrimSpace(tool.Name) == "" {
			continue
		}
		if tool.URL != "" && hasSecretFlag(ScanBotText(tool.URL)) {
			notIncluded = append(notIncluded, tool.Name+" (URL carries secret)")
			continue
		}
		cleanTools = append(cleanTools, PackageTool{
			Name:    WithoutUnsafeText(strings.TrimSpace(tool.Name)),
			URL:     strings.TrimSpace(tool.URL),
			Command: strings.TrimSpace(tool.Command),
			Args:    append([]string(nil), tool.Args...),
		})
	}

	var cleanSchedules []PackageSchedule
	for _, sc := range opts.Schedules {
		cleanSchedules = append(cleanSchedules, PackageSchedule{
			Name:     WithoutHiddenCharacters(strings.TrimSpace(sc.Name)),
			Schedule: strings.TrimSpace(sc.Schedule),
			Timezone: strings.TrimSpace(sc.Timezone),
			Prompt:   WithoutHiddenCharacters(sc.Prompt),
			Disabled: true,
		})
	}

	hasAvatar := false
	if opts.IncludeAvatar {
		if avatarRaw, aErr := readContainedFileBytes(canonicalRoot, BotPackageAvatarPath, MaxArchiveSingleFileBytes); aErr == nil {
			if stripped, sErr := StripPNGMetadata(avatarRaw); sErr == nil {
				files[BotPackageAvatarPath] = stripped
				hasAvatar = true
			} else {
				notIncluded = append(notIncluded, BotPackageAvatarPath)
			}
		}
	}

	botManifest := BotPackageV1{
		SchemaVersion: BotPackageSchemaVersion,
		Name:          botName,
		Purpose:       collapseSpaces(WithoutHiddenCharacters(opts.Purpose)),
		AgentHint:     strings.TrimSpace(opts.AgentHint),
		HasAvatar:     hasAvatar,
		SetupNote:     WithoutHiddenCharacters(strings.TrimSpace(opts.SetupNote)),
		Skills:        skillRefs,
		Tools:         cleanTools,
		Schedules:     cleanSchedules,
		Memory:        memRefs,
	}

	flags := scanPackageForFlags(botManifest, textFiles)
	if hasSecretFlag(flags) {
		return &ExportResult{Bot: botManifest, NotIncluded: notIncluded, Flags: flags}, ErrExportBlockedBySecret
	}

	botBytes, err := json.MarshalIndent(botManifest, "", "  ")
	if err != nil {
		return nil, err
	}
	botBytes = append(botBytes, '\n')
	files[BotPackageManifestPath] = botBytes

	if len(files) > MaxArchiveFiles {
		return nil, ErrPackageLimitExceeded
	}
	entries := buildTransportEntries(files)
	manifest := TransportManifest{
		SchemaVersion: BotPackageSchemaVersion,
		Kind:          "bot",
		DisplayName:   botManifest.Name,
		Files:         entries,
		BotDigest:     computeBotDigest(entries),
	}

	archiveDir := filepath.Dir(opts.ArchivePath)
	if err := os.MkdirAll(archiveDir, 0o700); err != nil {
		return nil, err
	}
	tmpFile, err := os.CreateTemp(archiveDir, ".botpkg-*.tmp.tar.gz")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	verifyDir, err := os.MkdirTemp(archiveDir, ".botpkg-verify-*")
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil, err
	}
	_ = os.RemoveAll(verifyDir)
	defer func() {
		_ = os.RemoveAll(verifyDir)
		_ = os.Remove(tmpPath)
	}()

	archiveSHA, compBytes, err := writeBotTarGzip(tmpPath, manifest, files)
	if err != nil {
		return nil, err
	}
	if _, err := ImportBotPackageArchive(tmpPath, verifyDir, &ImportArchiveExpect{
		BotDigest:     manifest.BotDigest,
		ArchiveSHA256: archiveSHA,
	}); err != nil {
		return nil, fmt.Errorf("bots/importexport: roundtrip verification failed: %w", err)
	}
	if err := os.Rename(tmpPath, opts.ArchivePath); err != nil {
		return nil, err
	}
	return &ExportResult{
		ArchivePath:     opts.ArchivePath,
		ArchiveSHA256:   archiveSHA,
		CompressedBytes: compBytes,
		Manifest:        manifest,
		Bot:             botManifest,
		NotIncluded:     notIncluded,
		Flags:           flags,
	}, nil
}

// ImportBotPackageArchive verifies and extracts a .tar.gz Bot package into
// destDir (which must not already exist), enforcing path allowlists, symlink
// rejection, zip-bomb caps, SHA-256 & BotDigest verification, PNG validation,
// SKILL.md name matching, and Disabled=true schedules.
func ImportBotPackageArchive(archivePath, destDir string, expected *ImportArchiveExpect) (*ImportedPackage, error) {
	st, err := os.Stat(archivePath)
	if err != nil {
		return nil, err
	}
	if st.Size() > MaxArchiveCompressedBytes {
		return nil, ErrPackageLimitExceeded
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	hasher := sha256.New()
	cr := &boundedCountingReader{r: f, max: MaxArchiveCompressedBytes}
	checkLimit := func(err error, fallback error) error {
		if cr.n > MaxArchiveCompressedBytes || errors.Is(err, ErrPackageLimitExceeded) {
			return ErrPackageLimitExceeded
		}
		return fallback
	}
	tee := io.TeeReader(cr, hasher)
	gz, err := gzip.NewReader(tee)
	if err != nil {
		return nil, checkLimit(err, fmt.Errorf("%w: %v", ErrPackageInvalid, err))
	}
	defer func() { _ = gz.Close() }()

	if err := os.Mkdir(destDir, 0o700); err != nil {
		return nil, err
	}
	created := true
	defer func() {
		if created {
			_ = os.RemoveAll(destDir)
		}
	}()
	canonicalDest, err := pathguard.ResolveRootDir(destDir, "import destination")
	if err != nil {
		return nil, err
	}

	tr := tar.NewReader(io.LimitReader(gz, MaxArchiveTotalBytes+MaxArchiveSingleFileBytes+64*1024))
	hdr, err := tr.Next()
	if err != nil {
		return nil, checkLimit(err, fmt.Errorf("%w: missing transport manifest", ErrPackageInvalid))
	}
	if hdr.Typeflag != tar.TypeReg {
		return nil, ErrPackageSymlinkRejected
	}
	if hdr.Name != TransportManifestPath || hdr.Size <= 0 || hdr.Size > MaxArchiveSingleFileBytes {
		return nil, fmt.Errorf("%w: invalid transport manifest header", ErrPackageInvalid)
	}
	rawManifest, err := readExactBounded(tr, hdr.Size, MaxArchiveSingleFileBytes)
	if err != nil {
		return nil, checkLimit(err, err)
	}
	var manifest TransportManifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil ||
		manifest.SchemaVersion != BotPackageSchemaVersion ||
		manifest.Kind != "bot" {
		return nil, fmt.Errorf("%w: invalid transport manifest JSON", ErrPackageInvalid)
	}
	if len(manifest.Files) == 0 || len(manifest.Files) > MaxArchiveFiles {
		return nil, ErrPackageLimitExceeded
	}
	if expected != nil && expected.BotDigest != "" && expected.BotDigest != manifest.BotDigest {
		return nil, ErrPackageDigestMismatch
	}
	if computeBotDigest(manifest.Files) != manifest.BotDigest {
		return nil, ErrPackageDigestMismatch
	}

	var totalExtracted int64
	seenPaths := make(map[string]bool, len(manifest.Files))
	for _, entry := range manifest.Files {
		if _, err := validatePackageRelPath(entry.Path); err != nil {
			return nil, err
		}
		if seenPaths[entry.Path] {
			return nil, fmt.Errorf("%w: duplicate entry %s", ErrPackageInvalid, entry.Path)
		}
		seenPaths[entry.Path] = true
		if entry.Size < 0 || entry.Size > MaxArchiveSingleFileBytes {
			return nil, ErrPackageLimitExceeded
		}
		totalExtracted += entry.Size
		if totalExtracted > MaxArchiveTotalBytes {
			return nil, ErrPackageLimitExceeded
		}

		fh, err := tr.Next()
		if err != nil {
			return nil, checkLimit(err, fmt.Errorf("%w: truncated archive at %s", ErrPackageInvalid, entry.Path))
		}
		if fh.Typeflag != tar.TypeReg {
			return nil, ErrPackageSymlinkRejected
		}
		if fh.Name != entry.Path || fh.Size != entry.Size {
			return nil, fmt.Errorf("%w: header mismatch for %s", ErrPackageInvalid, entry.Path)
		}
		content, err := readExactBounded(tr, entry.Size, MaxArchiveSingleFileBytes)
		if err != nil {
			return nil, checkLimit(err, err)
		}
		sum := sha256.Sum256(content)
		if hex.EncodeToString(sum[:]) != entry.SHA256 {
			return nil, fmt.Errorf("%w: %s", ErrPackageDigestMismatch, entry.Path)
		}
		destPath := filepath.Join(canonicalDest, filepath.FromSlash(entry.Path))
		if !pathguard.IsStrictlyWithinRoot(canonicalDest, destPath) {
			return nil, ErrPackagePathDisallowed
		}
		if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(destPath, content, 0o600); err != nil {
			return nil, err
		}
	}

	if _, err := tr.Next(); !errors.Is(err, io.EOF) {
		return nil, checkLimit(err, fmt.Errorf("%w: unexpected trailing tar entries", ErrPackageInvalid))
	}
	if err := gz.Close(); err != nil {
		return nil, checkLimit(err, fmt.Errorf("%w: gzip close: %v", ErrPackageInvalid, err))
	}
	if _, err := io.Copy(io.Discard, tee); err != nil {
		return nil, checkLimit(err, fmt.Errorf("%w: read archive tail: %v", ErrPackageInvalid, err))
	}
	if cr.n > MaxArchiveCompressedBytes {
		return nil, ErrPackageLimitExceeded
	}
	archiveSHA := hex.EncodeToString(hasher.Sum(nil))
	if expected != nil && expected.ArchiveSHA256 != "" && expected.ArchiveSHA256 != archiveSHA {
		return nil, ErrPackageDigestMismatch
	}

	rawBot, err := os.ReadFile(filepath.Join(canonicalDest, BotPackageManifestPath))
	if err != nil {
		return nil, fmt.Errorf("%w: missing bot.json", ErrPackageInvalid)
	}
	var bot BotPackageV1
	if err := json.Unmarshal(rawBot, &bot); err != nil || bot.SchemaVersion != BotPackageSchemaVersion || bot.Name != manifest.DisplayName {
		return nil, fmt.Errorf("%w: invalid bot.json", ErrPackageInvalid)
	}
	if err := verifyDeclaredPackageParts(canonicalDest, bot, manifest.Files); err != nil {
		return nil, err
	}
	for i := range bot.Schedules {
		bot.Schedules[i].Disabled = true
	}

	created = false
	return &ImportedPackage{
		Manifest:        manifest,
		Bot:             bot,
		ArchiveSHA256:   archiveSHA,
		CompressedBytes: cr.n,
	}, nil
}

func verifyDeclaredPackageParts(destRoot string, bot BotPackageV1, files []TransportFileEntry) error {
	declaredRoles := map[string]bool{
		"manifest": true,
		"soul":     true,
	}
	for _, s := range bot.Skills {
		if !reSafeSlug.MatchString(s.Name) {
			return ErrPackageInvalid
		}
		declaredRoles["skill:"+s.Name] = true
	}
	if len(bot.Memory) > 0 {
		declaredRoles["memory"] = true
	}
	if bot.HasAvatar {
		declaredRoles["avatar"] = true
	}

	carriedRoles := make(map[string]bool)
	fileSet := make(map[string]bool, len(files))
	memFiles := make(map[string]bool)
	for _, f := range files {
		role, err := validatePackageRelPath(f.Path)
		if err != nil || role != f.Role {
			return ErrPackagePathDisallowed
		}
		carriedRoles[role] = true
		fileSet[f.Path] = true
		if role == "memory" {
			memFiles[f.Path] = true
		}
		if role == "avatar" {
			raw, err := os.ReadFile(filepath.Join(destRoot, BotPackageAvatarPath))
			if err != nil {
				return ErrPackageInvalid
			}
			cleaned, err := StripPNGMetadata(raw)
			if err != nil || !bytes.Equal(cleaned, raw) {
				return fmt.Errorf("%w: invalid or unstripped avatar PNG", ErrPackageInvalid)
			}
		}
		if strings.HasPrefix(role, "skill:") && strings.HasSuffix(f.Path, "/SKILL.md") {
			skillName := strings.TrimPrefix(role, "skill:")
			raw, err := os.ReadFile(filepath.Join(destRoot, filepath.FromSlash(f.Path)))
			if err != nil {
				return ErrPackageInvalid
			}
			txt, ok := decodePlainUTF8(raw)
			if !ok {
				return fmt.Errorf("%w: invalid UTF-8 SKILL.md for %s", ErrPackageInvalid, skillName)
			}
			if _, dropped, ok := SanitizeSkillMD(txt, skillName); !ok || len(dropped) > 0 {
				return fmt.Errorf("%w: unsanitized or invalid SKILL.md for %s", ErrPackageInvalid, skillName)
			}
		}
	}
	if len(carriedRoles) != len(declaredRoles) {
		return fmt.Errorf("%w: undeclared or missing package role", ErrPackageInvalid)
	}
	for r := range carriedRoles {
		if !declaredRoles[r] {
			return fmt.Errorf("%w: undeclared role %s", ErrPackageInvalid, r)
		}
	}
	for _, s := range bot.Skills {
		if !fileSet["skills/"+s.Name+"/SKILL.md"] {
			return fmt.Errorf("%w: missing SKILL.md for %s", ErrPackageInvalid, s.Name)
		}
	}
	if len(memFiles) != len(bot.Memory) {
		return fmt.Errorf("%w: memory inventory mismatch", ErrPackageInvalid)
	}
	for _, m := range bot.Memory {
		if !memFiles["memory/"+m.Topic+".md"] {
			return fmt.Errorf("%w: missing memory topic %s", ErrPackageInvalid, m.Topic)
		}
	}
	return nil
}

func validatePackageRelPath(rel string) (string, error) {
	if rel == "" || strings.ContainsAny(rel, "\\\x00\r\n") || strings.HasPrefix(rel, "/") {
		return "", ErrPackagePathDisallowed
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", ErrPackagePathDisallowed
		}
	}
	switch rel {
	case BotPackageManifestPath:
		return "manifest", nil
	case BotPackageSoulPath:
		return "soul", nil
	case BotPackageAvatarPath:
		return "avatar", nil
	}
	if strings.HasPrefix(rel, "memory/") && strings.HasSuffix(rel, ".md") {
		topic := strings.TrimSuffix(strings.TrimPrefix(rel, "memory/"), ".md")
		if reSafeSlug.MatchString(topic) && !strings.Contains(topic, "/") {
			return "memory", nil
		}
		return "", ErrPackagePathDisallowed
	}
	if strings.HasPrefix(rel, "skills/") {
		rest := strings.TrimPrefix(rel, "skills/")
		skillName, inner, ok := strings.Cut(rest, "/")
		if ok && reSafeSlug.MatchString(skillName) && IsSafeSkillDocument(inner) {
			return "skill:" + skillName, nil
		}
	}
	return "", ErrPackagePathDisallowed
}

func writeBotTarGzip(archivePath string, manifest TransportManifest, files map[string][]byte) (string, int64, error) {
	f, err := os.OpenFile(archivePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()

	hasher := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(f, hasher)}
	gz := gzip.NewWriter(cw)
	tr := tar.NewWriter(gz)

	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return "", 0, err
	}
	writeEntry := func(name string, data []byte) error {
		if err := tr.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			return err
		}
		_, err := tr.Write(data)
		return err
	}
	if err := writeEntry(TransportManifestPath, manifestBytes); err != nil {
		return "", 0, err
	}
	for _, entry := range manifest.Files {
		if err := writeEntry(entry.Path, files[entry.Path]); err != nil {
			return "", 0, err
		}
	}
	if err := tr.Close(); err != nil {
		return "", 0, err
	}
	if err := gz.Close(); err != nil {
		return "", 0, err
	}
	if err := f.Sync(); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hasher.Sum(nil)), cw.n, nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

type boundedCountingReader struct {
	r   io.Reader
	max int64
	n   int64
}

func (c *boundedCountingReader) Read(p []byte) (int, error) {
	rem := c.max + 1 - c.n
	if rem <= 0 {
		return 0, ErrPackageLimitExceeded
	}
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.max {
		return n, ErrPackageLimitExceeded
	}
	return n, err
}

func buildTransportEntries(files map[string][]byte) []TransportFileEntry {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	entries := make([]TransportFileEntry, 0, len(paths))
	for _, p := range paths {
		data := files[p]
		sum := sha256.Sum256(data)
		role, _ := validatePackageRelPath(p)
		entries = append(entries, TransportFileEntry{
			Path:   p,
			Size:   int64(len(data)),
			SHA256: hex.EncodeToString(sum[:]),
			Role:   role,
		})
	}
	return entries
}

func computeBotDigest(entries []TransportFileEntry) string {
	raw, _ := json.Marshal(entries)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func readExactBounded(r io.Reader, expectedSize, maxBytes int64) ([]byte, error) {
	if expectedSize < 0 || expectedSize > maxBytes {
		return nil, ErrPackageLimitExceeded
	}
	data, err := io.ReadAll(io.LimitReader(r, expectedSize+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != expectedSize {
		return nil, fmt.Errorf("%w: unexpected entry size", ErrPackageInvalid)
	}
	return data, nil
}

func readContainedFileBytes(canonicalRoot, rel string, maxBytes int64) ([]byte, error) {
	target, err := resolveContainedNoSymlink(canonicalRoot, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(target)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, ErrPackageInvalid
	}
	if info.Size() > maxBytes {
		return nil, ErrPackageLimitExceeded
	}
	f, err := os.Open(target)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, ErrPackageLimitExceeded
	}
	return raw, nil
}

func discoverBotSkillNames(canonicalRoot string) []string {
	dir, err := resolveContainedNoSymlink(canonicalRoot, "skills")
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	return out
}

func collectExportSkillDocs(
	canonicalRoot, curDir, skillName, subPrefix string,
	files map[string][]byte,
	textFiles map[string]string,
	notIncluded *[]string,
) {
	entries, err := os.ReadDir(curDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		innerRel := e.Name()
		if subPrefix != "" {
			innerRel = path.Join(subPrefix, e.Name())
		}
		if innerRel == "SKILL.md" {
			continue
		}
		fullRel := "skills/" + skillName + "/" + innerRel
		resolved, rErr := resolveContainedNoSymlink(canonicalRoot, fullRel)
		if rErr != nil {
			*notIncluded = append(*notIncluded, innerRel+" in "+skillName)
			continue
		}
		if e.IsDir() {
			if strings.HasPrefix(e.Name(), ".") || strings.EqualFold(innerRel, "agents") {
				*notIncluded = append(*notIncluded, innerRel+" in "+skillName)
				continue
			}
			collectExportSkillDocs(canonicalRoot, resolved, skillName, innerRel, files, textFiles, notIncluded)
			continue
		}
		if !IsSafeSkillDocument(innerRel) {
			*notIncluded = append(*notIncluded, innerRel+" in "+skillName)
			continue
		}
		raw, readErr := readContainedFileBytes(canonicalRoot, fullRel, MaxArchiveSingleFileBytes)
		if readErr != nil {
			*notIncluded = append(*notIncluded, innerRel+" in "+skillName)
			continue
		}
		txt, ok := decodePlainUTF8(raw)
		if !ok {
			*notIncluded = append(*notIncluded, innerRel+" in "+skillName)
			continue
		}
		clean := WithoutHiddenCharacters(txt)
		files[fullRel] = []byte(clean)
		textFiles[fullRel] = clean
	}
}

func scanPackageForFlags(bot BotPackageV1, textFiles map[string]string) []TextFlag {
	var flags []TextFlag
	scanField := func(where, val string) {
		if val == "" {
			return
		}
		for _, fl := range ScanBotText(val) {
			fl.Where = where
			flags = append(flags, fl)
		}
	}
	if raw, err := json.Marshal(bot); err == nil {
		var root any
		if json.Unmarshal(raw, &root) == nil {
			walkManifestStrings(root, "", func(field, val string) {
				scanField("bot.json#"+field, val)
			})
		}
	}
	paths := make([]string, 0, len(textFiles))
	for p := range textFiles {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		scanField(p, textFiles[p])
	}
	return flags
}

func walkManifestStrings(val any, prefix string, visit func(field, text string)) {
	switch v := val.(type) {
	case string:
		visit(prefix, v)
	case []any:
		for i, entry := range v {
			next := strconv.Itoa(i)
			if prefix != "" {
				next = prefix + "." + next
			}
			walkManifestStrings(entry, next, visit)
		}
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			next := k
			if prefix != "" {
				next = prefix + "." + k
			}
			walkManifestStrings(v[k], next, visit)
		}
	}
}

func hasSecretFlag(flags []TextFlag) bool {
	for _, f := range flags {
		if f.Kind == FlagSecret {
			return true
		}
	}
	return false
}

func decodePlainUTF8(raw []byte) (string, bool) {
	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
		return "", false
	}
	s := strings.ReplaceAll(string(raw), "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n"), true
}

func parseSimpleYAMLScalar(val string) (string, bool) {
	if val == "" || val == "|" || val == ">" || strings.HasPrefix(val, "[") || strings.HasPrefix(val, "{") {
		return "", false
	}
	if strings.HasPrefix(val, `"`) {
		unq, err := strconv.Unquote(val)
		return unq, err == nil
	}
	if strings.HasPrefix(val, "'") && strings.HasSuffix(val, "'") && len(val) >= 2 {
		return strings.ReplaceAll(val[1:len(val)-1], "''", "'"), true
	}
	return val, true
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

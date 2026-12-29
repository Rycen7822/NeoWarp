package home

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const skillCopyManifestFile = ".neowarp-skill-copies.json"

type SkillSyncOptions struct {
	Agent           string
	Platform        string
	SystemSkillsDir string
	ExtraSkillDirs  []string
}

type SkillSyncResult struct {
	UsedCopyMode bool
	CopiedSkills []string
	PrunedSkills []string
	LinkedDirs   []string
	PiSkillDirs  []string
}

type skillCopyManifest struct {
	Version int                       `json:"version"`
	Entries map[string]skillCopyEntry `json:"entries"`
}

type skillCopyEntry struct {
	Digest        string `json:"digest"`
	PendingBackup string `json:"pending_backup,omitempty"`
}

// BotOwnSkillFolders returns sorted real paths to <home>/skills/<name> folders
// containing a regular SKILL.md, used for passing explicit --skill flags to Pi.
func BotOwnSkillFolders(homeDir string) ([]string, error) {
	return scanSkillSubfolders(homeDir, "skills")
}

// SystemSkillFolders returns sorted real paths to <rootDir>/skills/.system/<name>
// folders containing a regular SKILL.md.
func SystemSkillFolders(rootDir string) ([]string, error) {
	return scanSkillSubfolders(rootDir, filepath.Join("skills", SystemSkillsDirName))
}

func scanSkillSubfolders(rootDir, relSub string) ([]string, error) {
	if strings.TrimSpace(rootDir) == "" {
		return nil, nil
	}
	realRoot, err := filepath.EvalSymlinks(rootDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return scanSkillDirEntries(filepath.Join(realRoot, relSub))
}

func scanSkillDirEntries(skillsRoot string) ([]string, error) {
	info, err := os.Lstat(skillsRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, err
	}
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return nil, err
	}
	var folders []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(skillsRoot, e.Name())
		linfo, lerr := os.Lstat(dir)
		if lerr != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.IsDir() {
			continue
		}
		skillMD := filepath.Join(dir, "SKILL.md")
		if fi, serr := os.Lstat(skillMD); serr == nil && fi.Mode()&os.ModeSymlink == 0 && fi.Mode().IsRegular() {
			folders = append(folders, dir)
		}
	}
	sort.Strings(folders)
	return folders, nil
}

func normalizeExtraSkillFolders(dirs []string) []string {
	if len(dirs) == 0 {
		return nil
	}
	var out []string
	for _, raw := range dirs {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		name := filepath.Base(clean)
		if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
			continue
		}
		linfo, err := os.Lstat(clean)
		if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.IsDir() {
			continue
		}
		skillMD := filepath.Join(clean, "SKILL.md")
		if fi, serr := os.Lstat(skillMD); serr != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		if realDir, rerr := filepath.EvalSymlinks(clean); rerr == nil && realDir != "" {
			out = append(out, realDir)
		} else {
			out = append(out, clean)
		}
	}
	sort.Strings(out)
	return out
}

func mergeScopedSkillFolders(layers ...[]string) []string {
	total := 0
	for _, layer := range layers {
		total += len(layer)
	}
	if total == 0 {
		return nil
	}
	byName := make(map[string]string, total)
	for _, layer := range layers {
		for _, dir := range layer {
			name := filepath.Base(dir)
			if name == "" || name == "." || name == ".." {
				continue
			}
			byName[name] = dir
		}
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, byName[name])
	}
	return out
}

// SyncOwnSkills exposes skills/<name>/SKILL.md (plus system and extra skills)
// to .claude/skills and .agents/skills, with own skills taking highest priority.
func SyncOwnSkills(homeDir string, opts SkillSyncOptions) (SkillSyncResult, error) {
	unlock := pathguard.LockPath(homeDir)
	defer unlock()

	platform := opts.Platform
	if platform == "" {
		platform = runtime.GOOS
	}
	ownSkills, err := BotOwnSkillFolders(homeDir)
	if err != nil {
		return SkillSyncResult{}, err
	}
	var sysSkills []string
	if sysDir := strings.TrimSpace(opts.SystemSkillsDir); sysDir != "" {
		if realSys, rerr := filepath.EvalSymlinks(sysDir); rerr == nil {
			sysSkills, _ = scanSkillDirEntries(realSys)
		}
	} else {
		sysSkills, _ = SystemSkillFolders(homeDir)
	}
	extraSkills := normalizeExtraSkillFolders(opts.ExtraSkillDirs)
	skills := mergeScopedSkillFolders(sysSkills, extraSkills, ownSkills)

	res := SkillSyncResult{PiSkillDirs: skills}
	useCopyMode := platform == "windows" &&
		(strings.EqualFold(opts.Agent, "antigravity") || strings.EqualFold(opts.Agent, "agy"))
	res.UsedCopyMode = useCopyMode

	agentsTarget := filepath.Join(homeDir, ".agents", "skills")
	claudeTarget := filepath.Join(homeDir, ".claude", "skills")
	skillsSrc := filepath.Join(homeDir, "skills")
	forceManaged := len(sysSkills) > 0 || len(extraSkills) > 0

	if useCopyMode {
		copied, pruned, err := syncManagedCopies(skillsSrc, agentsTarget, skills)
		if err != nil {
			return res, err
		}
		res.CopiedSkills = copied
		res.PrunedSkills = pruned
		if err := ensureDirLinkOrCopy(skillsSrc, claudeTarget, skills, forceManaged); err == nil {
			res.LinkedDirs = append(res.LinkedDirs, claudeTarget)
		}
		return res, nil
	}

	for _, target := range []string{claudeTarget, agentsTarget} {
		if err := ensureDirLinkOrCopy(skillsSrc, target, skills, forceManaged); err != nil {
			return res, err
		}
		res.LinkedDirs = append(res.LinkedDirs, target)
	}
	return res, nil
}

// SyncTargetSkills copies managed skillFolders into targetDir's .agents/skills and
// .claude/skills directories using manifest-tracked copies with automatic pruning.
func SyncTargetSkills(targetDir string, skillFolders []string) (SkillSyncResult, error) {
	cleanTarget := strings.TrimSpace(targetDir)
	if cleanTarget == "" {
		return SkillSyncResult{}, nil
	}
	unlock := pathguard.LockPath(cleanTarget)
	defer unlock()

	valid := normalizeExtraSkillFolders(skillFolders)
	agentsTarget := filepath.Join(cleanTarget, ".agents", "skills")
	claudeTarget := filepath.Join(cleanTarget, ".claude", "skills")

	copied, pruned, err := syncManagedCopies("", agentsTarget, valid)
	if err != nil {
		return SkillSyncResult{UsedCopyMode: true}, err
	}
	res := SkillSyncResult{
		UsedCopyMode: true,
		CopiedSkills: copied,
		PrunedSkills: pruned,
		PiSkillDirs:  valid,
	}
	if _, _, cerr := syncManagedCopies("", claudeTarget, valid); cerr == nil {
		res.LinkedDirs = append(res.LinkedDirs, claudeTarget)
	}
	return res, nil
}

func ensureDirLinkOrCopy(skillsSrc, target string, skillFolders []string, forceManagedDir bool) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	if forceManagedDir {
		_, _, err := syncManagedCopies(skillsSrc, target, skillFolders)
		return err
	}
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if dest, rerr := os.Readlink(target); rerr == nil && filepath.Clean(dest) == filepath.Clean(skillsSrc) {
				return nil
			}
			_ = os.Remove(target)
		} else {
			_, _, err := syncManagedCopies(skillsSrc, target, skillFolders)
			return err
		}
	}
	if err := os.Symlink(skillsSrc, target); err == nil {
		return nil
	}
	_, _, err := syncManagedCopies(skillsSrc, target, skillFolders)
	return err
}

func syncManagedCopies(skillsSrc, targetDir string, skillFolders []string) (copied, pruned []string, err error) {
	if info, lerr := os.Lstat(targetDir); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(targetDir); err != nil {
			return nil, nil, err
		}
	}
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		return nil, nil, err
	}
	manifestPath := filepath.Join(targetDir, skillCopyManifestFile)
	manifest, err := loadSkillCopyManifest(manifestPath)
	if err != nil {
		return nil, nil, err
	}

	if err := recoverPendingBackups(targetDir, &manifest, manifestPath); err != nil {
		return nil, nil, err
	}

	desired := make(map[string]string, len(skillFolders))
	for _, folder := range skillFolders {
		name := filepath.Base(folder)
		desired[name] = folder
	}

	prunedDirty := false
	for name, entry := range manifest.Entries {
		if _, stillWanted := desired[name]; stillWanted {
			continue
		}
		dst := filepath.Join(targetDir, name)
		removed := false
		if _, statErr := os.Stat(dst); errors.Is(statErr, os.ErrNotExist) {
			removed = true
		} else if curDigest, derr := dirTreeDigest(dst); derr == nil && curDigest == entry.Digest {
			if os.RemoveAll(dst) == nil {
				removed = true
			}
		}
		delete(manifest.Entries, name)
		prunedDirty = true
		if removed {
			pruned = append(pruned, name)
		}
	}
	sort.Strings(pruned)
	if prunedDirty {
		if err := saveSkillCopyManifest(manifestPath, manifest); err != nil {
			return copied, pruned, err
		}
	}

	names := make([]string, 0, len(desired))
	for name := range desired {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		src := desired[name]
		srcDigest, err := dirTreeDigest(src)
		if err != nil {
			return copied, pruned, err
		}
		dst := filepath.Join(targetDir, name)
		prev, tracked := manifest.Entries[name]
		if tracked && prev.Digest == srcDigest {
			if curDigest, derr := dirTreeDigest(dst); derr == nil && curDigest == srcDigest {
				continue
			}
		}
		if _, statErr := os.Stat(dst); statErr == nil && !tracked {
			continue
		}
		if err := atomicCopySwap(src, dst, targetDir, name, srcDigest, &manifest, manifestPath); err != nil {
			return copied, pruned, err
		}
		copied = append(copied, name)
	}

	if !prunedDirty && len(copied) == 0 {
		if _, statErr := os.Stat(manifestPath); errors.Is(statErr, os.ErrNotExist) {
			if err := saveSkillCopyManifest(manifestPath, manifest); err != nil {
				return copied, pruned, err
			}
		}
	}
	return copied, pruned, nil
}

func recoverPendingBackups(targetDir string, manifest *skillCopyManifest, manifestPath string) error {
	if entries, err := os.ReadDir(targetDir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".stage-") {
				_ = os.RemoveAll(filepath.Join(targetDir, e.Name()))
			}
		}
	}
	dirty := false
	for name, entry := range manifest.Entries {
		if entry.PendingBackup == "" {
			continue
		}
		backupPath := filepath.Join(targetDir, entry.PendingBackup)
		dstPath := filepath.Join(targetDir, name)
		_, dstErr := os.Stat(dstPath)
		_, bakErr := os.Stat(backupPath)
		if errors.Is(dstErr, os.ErrNotExist) && bakErr == nil {
			if err := os.Rename(backupPath, dstPath); err != nil {
				return err
			}
		} else if bakErr == nil {
			_ = os.RemoveAll(backupPath)
		}
		entry.PendingBackup = ""
		manifest.Entries[name] = entry
		dirty = true
	}
	if dirty {
		return saveSkillCopyManifest(manifestPath, *manifest)
	}
	return nil
}

func atomicCopySwap(
	src, dst, targetDir, name, digest string,
	manifest *skillCopyManifest,
	manifestPath string,
) error {
	stageName := ".stage-" + newShortID(name)
	stagePath := filepath.Join(targetDir, stageName)
	backupName := ".bak-" + newShortID(name)
	backupPath := filepath.Join(targetDir, backupName)

	_ = os.RemoveAll(stagePath)
	if err := copyDirTree(src, stagePath); err != nil {
		_ = os.RemoveAll(stagePath)
		return err
	}

	hadExisting := false
	prevEntry, hadPrevEntry := manifest.Entries[name]
	restoreManifestEntry := func() {
		if hadPrevEntry {
			manifest.Entries[name] = prevEntry
		} else {
			delete(manifest.Entries, name)
		}
		_ = saveSkillCopyManifest(manifestPath, *manifest)
	}
	if _, err := os.Stat(dst); err == nil {
		hadExisting = true
		entry := prevEntry
		entry.PendingBackup = backupName
		manifest.Entries[name] = entry
		if err := saveSkillCopyManifest(manifestPath, *manifest); err != nil {
			_ = os.RemoveAll(stagePath)
			return err
		}
		if err := os.Rename(dst, backupPath); err != nil {
			_ = os.RemoveAll(stagePath)
			restoreManifestEntry()
			return err
		}
	}

	if err := os.Rename(stagePath, dst); err != nil {
		_ = os.RemoveAll(stagePath)
		if hadExisting {
			_ = os.Rename(backupPath, dst)
			restoreManifestEntry()
		}
		return err
	}
	if hadExisting {
		_ = os.RemoveAll(backupPath)
	}
	manifest.Entries[name] = skillCopyEntry{Digest: digest}
	return saveSkillCopyManifest(manifestPath, *manifest)
}

func loadSkillCopyManifest(path string) (skillCopyManifest, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return skillCopyManifest{Version: 1, Entries: make(map[string]skillCopyEntry)}, nil
	}
	if err != nil {
		return skillCopyManifest{}, err
	}
	var m skillCopyManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return skillCopyManifest{}, fmt.Errorf("bots/home: parse skill copy manifest: %w", err)
	}
	if m.Entries == nil {
		m.Entries = make(map[string]skillCopyEntry)
	}
	return m, nil
}

func saveSkillCopyManifest(path string, m skillCopyManifest) error {
	m.Version = 1
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return pathguard.WriteFileAtomic(path, append(raw, '\n'), 0o600)
}

func copyDirTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		outPath := filepath.Join(dst, rel)
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(outPath, 0o700)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func dirTreeDigest(root string) (string, error) {
	var relFiles []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		relFiles = append(relFiles, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(relFiles)
	h := sha256.New()
	for _, rel := range relFiles {
		h.Write([]byte(rel))
		h.Write([]byte{0})
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		h.Write(data)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

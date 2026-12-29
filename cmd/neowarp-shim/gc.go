package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const gcStagingPrefix = ".gc-"

type shimHostLeaseRecord struct {
	PID           int    `json:"pid"`
	Version       string `json:"version"`
	ExePath       string `json:"exe_path"`
	StartedAtUnix int64  `json:"started_at_unix"`
}

type shimGUIHealthRecord struct {
	Version string `json:"version"`
	PID     int    `json:"pid"`
}

func resolveVersionFromExePath(exePath string) string {
	normalized := strings.ReplaceAll(strings.TrimSpace(exePath), `\`, "/")
	if normalized == "" {
		return ""
	}
	parts := strings.Split(normalized, "/")
	for i := len(parts) - 3; i >= 0; i-- {
		if !strings.EqualFold(parts[i], versionsDirName) {
			continue
		}
		ver := strings.TrimSpace(parts[i+1])
		tail := strings.TrimSpace(parts[i+2])
		if ver == "" || tail == "" || ver == "." || ver == ".." ||
			strings.HasPrefix(ver, ".") || strings.Contains(ver, "..") || len(ver) > 64 {
			continue
		}
		return ver
	}
	return ""
}

func collectLeaseDataDirs(appRoot string, extraDataDirs []string) []string {
	candidates := make([]string, 0, len(extraDataDirs)+3)
	candidates = append(candidates, extraDataDirs...)
	candidates = append(candidates, strings.TrimSpace(os.Getenv(envDataDir)))
	candidates = append(candidates, detectPortableDataDir(appRoot))
	candidates = append(candidates, resolveShimDataDir(appRoot))

	seen := make(map[string]struct{}, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, dir := range candidates {
		trimmed := strings.TrimSpace(dir)
		if trimmed == "" {
			continue
		}
		if abs, err := filepath.Abs(trimmed); err == nil {
			trimmed = abs
		}
		clean := filepath.Clean(trimmed)
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func collectLiveHostLeaseVersions(appRoot string, extraDataDirs ...string) []string {
	dataDirs := collectLeaseDataDirs(appRoot, extraDataDirs)
	seenVer := make(map[string]struct{})
	var out []string
	for _, dataDir := range dataDirs {
		if raw, err := os.ReadFile(filepath.Join(dataDir, "run", "gui-health.json")); err == nil {
			var gh shimGUIHealthRecord
			if json.Unmarshal(raw, &gh) == nil && gh.PID > 0 && isSameProcess(gh.PID, "", 0) {
				if ver := strings.TrimSpace(gh.Version); ver != "" && ver != "1.0.0-dev" {
					key := strings.ToLower(ver)
					if _, ok := seenVer[key]; !ok {
						seenVer[key] = struct{}{}
						out = append(out, ver)
					}
				}
			}
		}
		leaseDir := filepath.Join(dataDir, "run", "active-hosts")
		entries, err := os.ReadDir(leaseDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(leaseDir, entry.Name()))
			if err != nil {
				continue
			}
			var lease shimHostLeaseRecord
			if json.Unmarshal(raw, &lease) != nil || lease.PID <= 0 {
				continue
			}
			if !isSameProcess(lease.PID, lease.ExePath, lease.StartedAtUnix) {
				continue
			}
			ver := strings.TrimSpace(lease.Version)
			if ver == "" || ver == "1.0.0-dev" {
				ver = resolveVersionFromExePath(lease.ExePath)
			}
			if ver == "" {
				continue
			}
			key := strings.ToLower(ver)
			if _, ok := seenVer[key]; ok {
				continue
			}
			seenVer[key] = struct{}{}
			out = append(out, ver)
		}
	}
	return out
}

func isVersionProtectedByLiveLease(appRoot string, extraDataDirs []string, version string) bool {
	target := strings.ToLower(strings.TrimSpace(version))
	if target == "" {
		return false
	}
	for _, v := range collectLiveHostLeaseVersions(appRoot, extraDataDirs...) {
		if strings.ToLower(v) == target {
			return true
		}
	}
	return false
}

// GCSkip records an unreferenced directory that could not be removed (e.g. locked/in-use).
type GCSkip struct {
	Version string `json:"version"`
	Reason  string `json:"reason"`
}

type GCResult struct {
	Kept    []string `json:"kept"`
	Removed []string `json:"removed"`
	Skipped []GCSkip `json:"skipped"`
}

// CleanupOldVersions removes unreferenced versions/ directories while preserving keepVersions.
// Directories are probed via atomic rename first so locked/in-use versions are skipped safely.
func CleanupOldVersions(appRoot string, keepVersions ...string) (GCResult, error) {
	return cleanupOldVersionsWithDataDirs(appRoot, nil, keepVersions...)
}

func cleanupOldVersionsWithDataDirs(
	appRoot string,
	extraDataDirs []string,
	keepVersions ...string,
) (GCResult, error) {
	var res GCResult
	absRoot, err := filepath.Abs(appRoot)
	if err != nil {
		return res, fmt.Errorf("resolve app root: %w", err)
	}
	versionsDir := filepath.Join(absRoot, versionsDirName)
	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, nil
		}
		return res, fmt.Errorf("read %s: %w", versionsDir, err)
	}

	keep := make(map[string]struct{}, len(keepVersions)+6)
	for _, v := range keepVersions {
		if v != "" {
			keep[strings.ToLower(v)] = struct{}{}
		}
	}
	if curPtr, curErr := ReadCurrentPointer(absRoot); curErr == nil {
		if curPtr.Version != "" {
			keep[strings.ToLower(curPtr.Version)] = struct{}{}
		}
		if curPtr.PreviousVersion != "" {
			keep[strings.ToLower(curPtr.PreviousVersion)] = struct{}{}
		}
	} else if !errors.Is(curErr, os.ErrNotExist) {
		return res, fmt.Errorf("read live current pointer before gc: %w", curErr)
	}
	for _, v := range collectLiveHostLeaseVersions(absRoot, extraDataDirs...) {
		keep[strings.ToLower(v)] = struct{}{}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	pid := os.Getpid()
	for idx, entry := range entries {
		name := entry.Name()
		fullPath := filepath.Join(versionsDir, name)

		if _, protected := keep[strings.ToLower(name)]; protected {
			res.Kept = append(res.Kept, name)
			continue
		}

		info, lstatErr := os.Lstat(fullPath)
		if lstatErr != nil {
			res.Skipped = append(res.Skipped, GCSkip{
				Version: name,
				Reason:  lstatErr.Error(),
			})
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			res.Skipped = append(res.Skipped, GCSkip{
				Version: name,
				Reason:  "symlink entry skipped for safety",
			})
			continue
		}
		if !info.IsDir() {
			continue
		}

		if strings.HasPrefix(name, gcStagingPrefix) {
			if rmErr := os.RemoveAll(fullPath); rmErr != nil {
				res.Skipped = append(res.Skipped, GCSkip{
					Version: name,
					Reason:  rmErr.Error(),
				})
			} else {
				res.Removed = append(res.Removed, name)
			}
			continue
		}

		if isVersionProtectedByLiveLease(absRoot, extraDataDirs, name) {
			res.Kept = append(res.Kept, name)
			continue
		}

		stagedPath := filepath.Join(
			versionsDir,
			fmt.Sprintf("%s%s-%d-%d", gcStagingPrefix, name, pid, idx),
		)
		if renErr := os.Rename(fullPath, stagedPath); renErr != nil {
			res.Skipped = append(res.Skipped, GCSkip{
				Version: name,
				Reason:  fmt.Sprintf("in-use or locked: %v", renErr),
			})
			continue
		}
		if isVersionProtectedByCurrentPointer(absRoot, name) || isVersionProtectedByLiveLease(absRoot, extraDataDirs, name) {
			_ = os.Rename(stagedPath, fullPath)
			res.Kept = append(res.Kept, name)
			continue
		}
		if lockReason := detectLockedBinaryInDir(stagedPath); lockReason != "" {
			_ = os.Rename(stagedPath, fullPath)
			res.Skipped = append(res.Skipped, GCSkip{
				Version: name,
				Reason:  lockReason,
			})
			continue
		}
		if rmErr := os.RemoveAll(stagedPath); rmErr != nil {
			_ = os.Rename(stagedPath, fullPath)
			res.Skipped = append(res.Skipped, GCSkip{
				Version: name,
				Reason:  fmt.Sprintf("remove failed: %v", rmErr),
			})
			continue
		}
		res.Removed = append(res.Removed, name)
	}
	return res, nil
}

func isVersionProtectedByCurrentPointer(appRoot, version string) bool {
	target := strings.ToLower(strings.TrimSpace(version))
	if target == "" {
		return false
	}
	ptr, err := ReadCurrentPointer(appRoot)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	return strings.EqualFold(ptr.Version, target) || strings.EqualFold(ptr.PreviousVersion, target)
}

func detectLockedBinaryInDir(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext != ".exe" && ext != ".dll" {
			continue
		}
		p := filepath.Join(dir, e.Name())
		f, oerr := os.OpenFile(p, os.O_RDWR, 0)
		if oerr != nil {
			return fmt.Sprintf("binary in use (%s): %v", e.Name(), oerr)
		}
		_ = f.Close()
	}
	return ""
}

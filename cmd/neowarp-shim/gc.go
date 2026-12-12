package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const gcStagingPrefix = ".gc-"

// GCSkip records an unreferenced directory that could not be removed (e.g. locked/in-use).
type GCSkip struct {
	Version string `json:"version"`
	Reason  string `json:"reason"`
}

// GCResult summarizes CleanupOldVersions outcomes.
type GCResult struct {
	Kept    []string `json:"kept"`
	Removed []string `json:"removed"`
	Skipped []GCSkip `json:"skipped"`
}

// CleanupOldVersions removes unreferenced directories inside {appRoot}/versions/.
// Active and rollback versions are preserved. Locked or in-use directories are
// probed via atomic rename first so partial deletion never corrupts a running old
// version; locked directories are skipped cleanly without returning an error.
func CleanupOldVersions(appRoot string, keepVersions ...string) (GCResult, error) {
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

	keep := make(map[string]struct{}, len(keepVersions))
	for _, v := range keepVersions {
		if v != "" {
			keep[strings.ToLower(v)] = struct{}{}
		}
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

		// Never recursively traverse symlinks or junctions pointing outside versions/.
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

		// Leftover staged .gc-* dirs from an interrupted run can be removed directly.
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

		// Probe with atomic rename before deletion. On Windows, renaming a directory
		// containing any open handle or running executable fails immediately without
		// deleting any files inside the live version directory.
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
		if rmErr := os.RemoveAll(stagedPath); rmErr != nil {
			// Best-effort restore if deletion failed after staging rename.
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

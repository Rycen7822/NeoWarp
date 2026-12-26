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

func collectLiveHostLeaseVersions(appRoot string) []string {
	dataDir := resolveShimDataDir(appRoot)
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	leaseDir := filepath.Join(dataDir, "run", "active-hosts")
	entries, err := os.ReadDir(leaseDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(leaseDir, entry.Name()))
		if err != nil {
			continue
		}
		var lease struct {
			PID     int    `json:"pid"`
			Version string `json:"version"`
		}
		if json.Unmarshal(raw, &lease) != nil || lease.PID <= 0 || strings.TrimSpace(lease.Version) == "" {
			continue
		}
		if isProcessAlive(lease.PID) {
			out = append(out, strings.TrimSpace(lease.Version))
		}
	}
	return out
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

	keep := make(map[string]struct{}, len(keepVersions)+4)
	for _, v := range keepVersions {
		if v != "" {
			keep[strings.ToLower(v)] = struct{}{}
		}
	}
	for _, v := range collectLiveHostLeaseVersions(absRoot) {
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

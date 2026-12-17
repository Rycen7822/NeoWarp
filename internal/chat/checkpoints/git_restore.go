package checkpoints

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// HasGitCheckpointRef reports whether checkpointRef resolves to a valid commit in target.
func HasGitCheckpointRef(ctx context.Context, target GitTarget, checkpointRef string) (bool, error) {
	oid, err := resolveCheckpointCommit(ctx, target, checkpointRef)
	return oid != "", err
}

// DeleteGitCheckpointRefs deletes hidden checkpoint refs from target's repository.
func DeleteGitCheckpointRefs(ctx context.Context, target GitTarget, refs []string) error {
	if len(refs) == 0 {
		return nil
	}
	var stdin strings.Builder
	for _, ref := range refs {
		if strings.HasPrefix(ref, CheckpointRefPrefix+"/") {
			stdin.WriteString("delete ")
			stdin.WriteString(ref)
			stdin.WriteByte('\n')
		}
	}
	if stdin.Len() == 0 {
		return nil
	}
	_, err := runGit(ctx, target, []string{"update-ref", "--stdin"}, nil, stdin.String(), true)
	return err
}

// RestoreGitCheckpoint restores target's working tree to checkpointRef using a private
// scratch index and RawWorkspaceBackup, strictly restoring backed-up pathspecs only.
func RestoreGitCheckpoint(
	ctx context.Context,
	target GitTarget,
	checkpointRef string,
	opts RestoreOptions,
) (bool, error) {
	commitOID, err := resolveCheckpointCommit(ctx, target, checkpointRef)
	if err != nil {
		return false, err
	}
	if commitOID == "" {
		return false, nil
	}
	repo, err := probeRepository(ctx, target)
	if err != nil {
		return false, err
	}
	cfgOut, err := readCaptureConfig(ctx, target)
	if err != nil {
		return false, err
	}
	lfsFilters := listLfsFilterNames(cfgOut)
	sparseCheckout := parseGitBool(lastNullConfigValue(cfgOut, "core.sparsecheckout"))

	tmpIdxFile, err := os.CreateTemp(repo.gitCommonDir, "neowarp-restore-index-*")
	if err != nil {
		return false, err
	}
	scratchIndex := tmpIdxFile.Name()
	_ = tmpIdxFile.Close()
	_ = os.Remove(scratchIndex)
	defer func() {
		_ = os.Remove(scratchIndex)
		_ = os.Remove(scratchIndex + ".lock")
	}()

	scratchEnv := map[string]string{
		"GIT_INDEX_FILE": scratchIndex,
	}
	indexArgs := append([]string(nil), checkpointIndexConfig...)
	indexArgs = append(indexArgs, disableLfsFilterArgs(lfsFilters)...)
	worktreeArgs := append([]string(nil), indexArgs...)
	worktreeArgs = append(worktreeArgs, checkpointLongPathsArgs(target.WSLDistro)...)
	worktreeArgs = append(worktreeArgs, "-c", "core.autocrlf=false", "-c", "core.safecrlf=false")

	readArgs := append([]string(nil), indexArgs...)
	if sparseCheckout {
		readArgs = append(readArgs, "-c", "index.sparse=true", "-c", "advice.sparseIndexExpanded=false", "read-tree", "--reset", commitOID)
	} else {
		readArgs = append(readArgs, "read-tree", commitOID)
	}
	if _, err := runGit(ctx, target, readArgs, scratchEnv, "", false); err != nil {
		return false, err
	}

	refreshArgs := append([]string(nil), worktreeArgs...)
	refreshArgs = append(refreshArgs, "update-index", "-q", "--refresh")
	_, _ = runGit(ctx, target, refreshArgs, scratchEnv, "", true)

	diffArgs := append([]string(nil), worktreeArgs...)
	diffArgs = append(diffArgs, "diff-files", "--raw", "-z", "--", ".")
	diffRes, err := runGit(ctx, target, diffArgs, scratchEnv, "", true)
	if err != nil {
		return false, err
	}
	if diffRes.ExitCode != 0 {
		return false, fmt.Errorf("checkpoints: diff-files failed: %s", strings.TrimSpace(diffRes.Stderr))
	}
	diffPaths := parseDiffFilesRawPaths(diffRes.Stdout)

	if len(diffPaths) > 0 {
		if opts.Backup != nil {
			for _, rel := range diffPaths {
				if err := opts.Backup.CapturePath(repo.topLevel, rel); err != nil {
					return false, err
				}
			}
			if err := opts.Backup.VerifyPreRestoreUnchanged(); err != nil {
				return false, err
			}
		}
		restoreArgs := append([]string(nil), worktreeArgs...)
		restoreArgs = append(restoreArgs,
			"restore", "--no-recurse-submodules",
			"--source", commitOID,
			"--worktree", "--staged",
		)
		if !sparseCheckout {
			restoreArgs = append(restoreArgs, "--ignore-skip-worktree-bits")
		}
		restoreArgs = append(restoreArgs, "--pathspec-from-file=-", "--pathspec-file-nul")
		var pathspecs strings.Builder
		for _, rel := range diffPaths {
			pathspecs.WriteString(":(top,literal)")
			pathspecs.WriteString(rel)
			pathspecs.WriteByte(0)
		}
		if _, err := runGit(ctx, target, restoreArgs, scratchEnv, pathspecs.String(), false); err != nil {
			return false, err
		}
	}

	otherArgs := append([]string(nil), worktreeArgs...)
	otherArgs = append(otherArgs, "ls-files", "--full-name", "--others", "--exclude-standard", "-z", "--", ".")
	otherRes, err := runGit(ctx, target, otherArgs, scratchEnv, "", true)
	if err != nil {
		return false, err
	}
	if otherRes.ExitCode == 0 && otherRes.Stdout != "" {
		for _, rel := range strings.Split(otherRes.Stdout, "\x00") {
			if rel == "" {
				continue
			}
			if opts.Backup != nil {
				if _, err := opts.Backup.MoveOutPath(repo.topLevel, rel, true); err != nil {
					return false, err
				}
			} else {
				_, hostPath, _, err := resolveContainedPath(repo.topLevel, rel)
				if err != nil {
					return false, err
				}
				if err := os.RemoveAll(hostPath); err != nil {
					return false, err
				}
			}
		}
	}

	if opts.IncludeSubmodules {
		subs, err := listPopulatedSubmodules(ctx, target, repo.topLevel)
		if err != nil {
			return false, err
		}
		for _, subCWD := range subs {
			subTarget := target
			subTarget.CWD = subCWD
			subExists, err := HasGitCheckpointRef(ctx, subTarget, checkpointRef)
			if err != nil {
				return false, err
			}
			if !subExists {
				continue
			}
			ok, err := RestoreGitCheckpoint(ctx, subTarget, checkpointRef, RestoreOptions{
				IncludeSubmodules: false,
				Backup:            opts.Backup,
			})
			if err != nil {
				return false, err
			}
			if !ok {
				return false, fmt.Errorf("checkpoints: missing submodule checkpoint ref for %s", filepath.Base(subCWD))
			}
		}
	}
	return true, nil
}

func resolveCheckpointCommit(ctx context.Context, target GitTarget, checkpointRef string) (string, error) {
	res, err := runGit(ctx, target, []string{"rev-parse", "--verify", "--quiet", checkpointRef + "^{commit}"}, nil, "", true)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", nil
	}
	oid := strings.TrimSpace(res.Stdout)
	if !reHexOID.MatchString(oid) {
		return "", nil
	}
	return oid, nil
}

func parseDiffFilesRawPaths(stdout string) []string {
	if stdout == "" {
		return nil
	}
	tokens := strings.Split(stdout, "\x00")
	var out []string
	seen := make(map[string]bool)
	for i := 0; i+1 < len(tokens); i += 2 {
		meta := tokens[i]
		rel := tokens[i+1]
		if !strings.HasPrefix(meta, ":") || rel == "" {
			continue
		}
		if strings.HasPrefix(meta, ":160000 ") {
			continue
		}
		if !seen[rel] {
			seen[rel] = true
			out = append(out, rel)
		}
	}
	return out
}

func isTimeoutErr(err error) bool {
	return errors.Is(err, context.DeadlineExceeded)
}

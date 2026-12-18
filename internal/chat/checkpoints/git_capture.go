package checkpoints

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	wspath "github.com/Rycen7822/NeoWarp/internal/workspace/path"
)

var (
	reHexOID     = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
	reFanoutDir  = regexp.MustCompile(`^[0-9a-f]{2}$`)
	reLooseObj   = regexp.MustCompile(`^(?:[0-9a-f]{38}|[0-9a-f]{62})$`)
	rePackFile   = regexp.MustCompile(`^pack-(?:[0-9a-f]{40}|[0-9a-f]{64})\.pack$`)
	reSparseFlag = regexp.MustCompile(`--(?:\[no-\])?sparse\b`)
	reIndexLock  = regexp.MustCompile(`(?i)index\.lock|Another git process seems to be running`)
)

var checkpointIndexConfig = []string{
	"-c", "core.fsmonitor=false",
	"-c", "sparse.expectFilesOutsideOfPatterns=false",
	"-c", "core.splitIndex=false",
	"-c", "splitIndex.sharedIndexExpire=never",
	"-c", "core.ignorestat=false",
}

// CheckpointScopeRefPrefix returns the per-session hidden ref prefix.
func CheckpointScopeRefPrefix(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return CheckpointRefPrefix + "/" + hex.EncodeToString(sum[:])[:24] + "/"
}

// TurnCheckpointRef computes the deterministic hidden Git ref for (sessionID, itemID).
func TurnCheckpointRef(sessionID, itemID string) string {
	sum := sha256.Sum256([]byte(itemID))
	return CheckpointScopeRefPrefix(sessionID) + "turn-" + hex.EncodeToString(sum[:])[:20]
}

// IsGitIndexLockedError reports whether err indicates a contended .git/index.lock.
func IsGitIndexLockedError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, ErrGitIndexLocked) || reIndexLock.MatchString(err.Error())
}

type localGitRunner struct {
	wslDistro string
}

func prepareWSLGitCommand(distro string, req GitExecRequest, hostEnv []string) (procspawn.PreparedWSL, error) {
	return procspawn.PrepareWSLCommand(procspawn.WSLSpec{
		Distro:   distro,
		GuestCWD: toWSLGuestPath(req.Dir, distro),
		Program:  "git",
		Args:     req.Args,
		Env:      req.Env,
		Input:    req.Stdin,
	}, hostEnv)
}

func (r localGitRunner) Run(ctx context.Context, req GitExecRequest) (GitExecResult, error) {
	var cmd *exec.Cmd
	if r.wslDistro != "" {
		prepared, err := prepareWSLGitCommand(r.wslDistro, req, os.Environ())
		if err != nil {
			return GitExecResult{}, err
		}
		cmd = exec.CommandContext(ctx, prepared.Program, prepared.Args...)
		procutil.HideWindow(cmd)
		cmd.Dir = prepared.HostDir
		cmd.Env = prepared.HostEnv
		if prepared.Stdin != "" {
			cmd.Stdin = strings.NewReader(prepared.Stdin)
		}
	} else {
		cmd = exec.CommandContext(ctx, "git", req.Args...)
		procutil.HideWindow(cmd)
		cmd.Dir = req.Dir
		if len(req.Env) > 0 {
			cmd.Env = mergeEnvCaseAware(os.Environ(), req.Env)
		}
		if req.Stdin != "" {
			cmd.Stdin = strings.NewReader(req.Stdin)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := GitExecResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
		if req.AllowNonZeroExit {
			return res, nil
		}
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = exitErr.Error()
		}
		if reIndexLock.MatchString(msg) {
			return res, fmt.Errorf("%w: %s", ErrGitIndexLocked, msg)
		}
		return res, fmt.Errorf("git %s failed (exit %d): %s", strings.Join(req.Args, " "), res.ExitCode, msg)
	}
	return res, err
}

func runGit(ctx context.Context, target GitTarget, args []string, env map[string]string, stdin string, allowNonZero bool) (GitExecResult, error) {
	runner := target.Runner
	dir := target.CWD
	if target.WSLDistro != "" {
		dir = toWSLGuestPath(target.CWD, target.WSLDistro)
	}
	if runner == nil {
		runner = localGitRunner{wslDistro: target.WSLDistro}
	}
	return runner.Run(ctx, GitExecRequest{
		Dir:              dir,
		Args:             args,
		Env:              env,
		Stdin:            stdin,
		AllowNonZeroExit: allowNonZero,
	})
}

// CaptureGitCheckpoint snapshots target's working tree to checkpointRef using a private
// index, private object quarantine, and private lfs.storage without modifying .git/index.
func CaptureGitCheckpoint(
	ctx context.Context,
	target GitTarget,
	checkpointRef string,
	opts CaptureOptions,
) (CaptureResult, error) {
	if strings.TrimSpace(target.CWD) == "" || strings.TrimSpace(checkpointRef) == "" {
		return CaptureResult{}, ErrInvalidArgument
	}
	repo, err := probeRepository(ctx, target)
	if err != nil {
		return CaptureResult{}, err
	}
	cfgOut, err := readCaptureConfig(ctx, target)
	if err != nil {
		return CaptureResult{}, err
	}
	autocrlf := isAutocrlfActive(lastNullConfigValue(cfgOut, "core.autocrlf"))
	lfsFilters := listLfsFilterNames(cfgOut)

	if repo.headExists && !autocrlf {
		if cleanHead, ok := checkCleanHead(ctx, target, lfsFilters); ok {
			commitOID, err := captureCleanHeadCommit(ctx, target, checkpointRef, cleanHead, lfsFilters)
			if err != nil {
				return CaptureResult{}, err
			}
			if opts.IncludeSubmodules {
				if err := capturePopulatedSubmodules(ctx, target, repo.topLevel, checkpointRef); err != nil {
					return CaptureResult{}, err
				}
			}
			return CaptureResult{CommitOID: commitOID, GitCommonDir: repo.gitCommonDir, CleanHead: true}, nil
		}
	}

	commitOID, err := capturePrivateIndex(ctx, target, repo, checkpointRef, cfgOut, autocrlf, lfsFilters)
	if err != nil {
		return CaptureResult{}, err
	}
	if opts.IncludeSubmodules {
		if err := capturePopulatedSubmodules(ctx, target, repo.topLevel, checkpointRef); err != nil {
			return CaptureResult{}, err
		}
	}
	return CaptureResult{CommitOID: commitOID, GitCommonDir: repo.gitCommonDir}, nil
}

type repoProbe struct {
	gitCommonDir string
	indexPath    string
	topLevel     string
	head         string
	headExists   bool
}

func probeRepository(ctx context.Context, target GitTarget) (repoProbe, error) {
	res, err := runGit(ctx, target, []string{
		"rev-parse", "--path-format=absolute",
		"--git-common-dir", "--git-path", "index", "--show-toplevel",
	}, nil, "", true)
	if err != nil {
		return repoProbe{}, err
	}
	if res.ExitCode != 0 {
		return repoProbe{}, ErrNotGitRepo
	}
	lines := splitTrimmedLines(res.Stdout)
	if len(lines) < 3 {
		return repoProbe{}, ErrNotGitRepo
	}
	headRes, err := runGit(ctx, target, []string{"rev-parse", "--verify", "--quiet", "HEAD"}, nil, "", true)
	if err != nil {
		return repoProbe{}, err
	}
	head := strings.TrimSpace(headRes.Stdout)
	return repoProbe{
		gitCommonDir: lines[0],
		indexPath:    lines[1],
		topLevel:     lines[2],
		head:         head,
		headExists:   headRes.ExitCode == 0 && reHexOID.MatchString(head),
	}, nil
}

func readCaptureConfig(ctx context.Context, target GitTarget) (string, error) {
	res, err := runGit(ctx, target, []string{
		"config", "--null", "--get-regexp",
		`^(core\.autocrlf|core\.sparsecheckout|filter\..*\.(clean|process|smudge))$`,
	}, nil, "", true)
	if err != nil {
		return "", err
	}
	return res.Stdout, nil
}

func checkCleanHead(ctx context.Context, target GitTarget, lfsFilters []string) (string, bool) {
	args := []string{"-c", "core.fsmonitor=false"}
	args = append(args, disableLfsFilterArgs(lfsFilters)...)
	args = append(args, "status", "--porcelain=v2", "--branch", "--untracked-files=normal", "--ignore-submodules=none")
	res, err := runGit(ctx, target, args, map[string]string{"GIT_OPTIONAL_LOCKS": "0"}, "", true)
	if err != nil || res.ExitCode != 0 {
		return "", false
	}
	head := ""
	for _, rawLine := range strings.Split(res.Stdout, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "# ") {
			return "", false
		}
		if oid, ok := strings.CutPrefix(line, "# branch.oid "); ok {
			head = strings.TrimSpace(oid)
		}
	}
	if !reHexOID.MatchString(head) {
		return "", false
	}
	if hasFlaggedIndexEntries(ctx, target) {
		return "", false
	}
	return head, true
}

func hasFlaggedIndexEntries(ctx context.Context, target GitTarget) bool {
	args := append([]string(nil), checkpointIndexConfig...)
	args = append(args, "ls-files", "-v", "-z")
	res, err := runGit(ctx, target, args, map[string]string{"GIT_OPTIONAL_LOCKS": "0"}, "", true)
	if err != nil || res.ExitCode != 0 {
		return true
	}
	for _, rec := range strings.Split(res.Stdout, "\x00") {
		if len(rec) < 2 {
			continue
		}
		tag := rec[0]
		if (tag >= 'a' && tag <= 'z') || tag == 'S' {
			return true
		}
	}
	return false
}

func captureCleanHeadCommit(
	ctx context.Context,
	target GitTarget,
	checkpointRef, head string,
	lfsFilters []string,
) (string, error) {
	res, err := runGit(
		ctx, target,
		[]string{"commit-tree", head + "^{tree}", "-p", head},
		checkpointIdentityEnv(),
		formatCheckpointMessage(checkpointRef, lfsFilters),
		false,
	)
	if err != nil {
		return "", err
	}
	commitOID := strings.TrimSpace(res.Stdout)
	if commitOID == "" {
		return "", errors.New("checkpoints: git commit-tree returned empty oid")
	}
	if _, err := runGit(ctx, target, []string{"update-ref", checkpointRef, commitOID}, nil, "", false); err != nil {
		return "", err
	}
	return commitOID, nil
}

func capturePrivateIndex(
	ctx context.Context,
	target GitTarget,
	repo repoProbe,
	checkpointRef, cfgOut string,
	autocrlf bool,
	lfsFilters []string,
) (string, error) {
	sharedObjects := joinRepoPath(target.WSLDistro, repo.gitCommonDir, "objects")
	privateObjects, tempIndexPath, cleanupTmp, err := allocateCaptureTemp(ctx, target, repo.gitCommonDir, sharedObjects)
	if err != nil {
		return "", err
	}
	defer cleanupTmp()

	privateLfs := joinRepoPath(target.WSLDistro, privateObjects, "lfs")
	lfsStorageCfg := []string{"-c", "lfs.storage=" + privateLfs}
	commitEnv := checkpointIdentityEnv()
	commitEnv["GIT_INDEX_FILE"] = tempIndexPath
	commitEnv["GIT_OBJECT_DIRECTORY"] = privateObjects
	commitEnv["GIT_QUARANTINE_PATH"] = privateObjects
	commitEnv["GIT_ALTERNATE_OBJECT_DIRECTORIES"] = quoteGitAlternatePath(sharedObjects)

	sparseCheckout := parseGitBool(lastNullConfigValue(cfgOut, "core.sparsecheckout"))
	if sparseCheckout {
		help, _ := runGit(ctx, target, []string{"add", "-h"}, nil, "", true)
		sparseCheckout = reSparseFlag.MatchString(help.Stdout + help.Stderr)
	}

	if repo.headExists {
		seeded := false
		if !autocrlf && target.WSLDistro == "" {
			seeded = seedPrivateIndex(ctx, target, repo.indexPath, tempIndexPath, lfsFilters, commitEnv)
		}
		if !seeded {
			if target.WSLDistro == "" {
				_ = os.Remove(tempIndexPath)
			}
			readArgs := append([]string(nil), checkpointIndexConfig...)
			readArgs = append(readArgs, lfsStorageCfg...)
			readArgs = append(readArgs, disableLfsFilterArgs(lfsFilters)...)
			if sparseCheckout {
				readArgs = append(readArgs, "-c", "index.sparse=true", "read-tree", "--reset", "HEAD")
			} else {
				readArgs = append(readArgs, "read-tree", "HEAD")
			}
			if _, err := runGit(ctx, target, readArgs, commitEnv, "", false); err != nil {
				return "", err
			}
		}
	}

	addArgs := append([]string(nil), checkpointIndexConfig...)
	addArgs = append(addArgs, checkpointLongPathsArgs(target.WSLDistro)...)
	addArgs = append(addArgs, lfsStorageCfg...)
	addArgs = append(addArgs, disableLfsFilterArgs(lfsFilters)...)
	addArgs = append(addArgs, "add", "-A")
	if sparseCheckout {
		addArgs = append(addArgs, "--sparse")
	}
	addArgs = append(addArgs, "--", ".")
	if _, err := runGit(ctx, target, addArgs, commitEnv, "", false); err != nil {
		return "", err
	}

	wtArgs := append([]string(nil), checkpointIndexConfig...)
	wtArgs = append(wtArgs, lfsStorageCfg...)
	wtArgs = append(wtArgs, disableLfsFilterArgs(lfsFilters)...)
	wtArgs = append(wtArgs, "write-tree")
	wtRes, err := runGit(ctx, target, wtArgs, commitEnv, "", false)
	if err != nil {
		return "", err
	}
	treeOID := strings.TrimSpace(wtRes.Stdout)
	if treeOID == "" {
		return "", errors.New("checkpoints: git write-tree returned empty oid")
	}

	ctArgs := []string{"commit-tree", treeOID}
	if repo.headExists {
		ctArgs = append(ctArgs, "-p", repo.head)
	}
	ctRes, err := runGit(ctx, target, ctArgs, commitEnv, formatCheckpointMessage(checkpointRef, lfsFilters), false)
	if err != nil {
		return "", err
	}
	commitOID := strings.TrimSpace(ctRes.Stdout)
	if commitOID == "" {
		return "", errors.New("checkpoints: git commit-tree returned empty oid")
	}

	if err := publishPrivateObjectsForTarget(ctx, target, privateObjects, sharedObjects); err != nil {
		return "", err
	}
	if _, err := runGit(ctx, target, []string{"update-ref", checkpointRef, commitOID}, nil, "", false); err != nil {
		return "", err
	}
	return commitOID, nil
}

func seedPrivateIndex(
	ctx context.Context,
	target GitTarget,
	userIndexPath, tempIndexPath string,
	lfsFilters []string,
	env map[string]string,
) bool {
	if userIndexPath == "" {
		return false
	}
	info, err := os.Stat(userIndexPath)
	if err != nil || info.IsDir() {
		return false
	}
	seedTime := info.ModTime().Add(-time.Second).Truncate(time.Second)
	if seedTime.Unix() <= 0 {
		return false
	}
	if err := copyRegularFile(userIndexPath, tempIndexPath, 0o600); err != nil {
		return false
	}
	args := append([]string(nil), checkpointIndexConfig...)
	args = append(args, disableLfsFilterArgs(lfsFilters)...)
	args = append(args, "read-tree", "--reset", "HEAD")
	if _, err := runGit(ctx, target, args, env, "", false); err != nil {
		return false
	}
	_ = os.Chtimes(tempIndexPath, seedTime, seedTime)
	return true
}

func publishPrivateObjects(ctx context.Context, privateObjects, sharedObjects string) error {
	entries, err := os.ReadDir(privateObjects)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := entry.Name()
		if !entry.IsDir() || (name != "pack" && !reFanoutDir.MatchString(name)) {
			continue
		}
		srcDir := filepath.Join(privateObjects, name)
		dstDir := filepath.Join(sharedObjects, name)
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			return err
		}
		children, err := os.ReadDir(srcDir)
		if err != nil {
			return err
		}
		if name != "pack" {
			for _, child := range children {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if !child.IsDir() && reLooseObj.MatchString(child.Name()) {
					if err := linkOrMoveObject(filepath.Join(srcDir, child.Name()), filepath.Join(dstDir, child.Name())); err != nil {
						return err
					}
				}
			}
			continue
		}
		fileSet := make(map[string]bool, len(children))
		for _, child := range children {
			if !child.IsDir() {
				fileSet[child.Name()] = true
			}
		}
		for fname := range fileSet {
			if !rePackFile.MatchString(fname) {
				continue
			}
			base := strings.TrimSuffix(fname, ".pack")
			if !fileSet[base+".idx"] {
				continue
			}
			for _, ext := range []string{".keep", ".promisor", ".rev", ".idx", ".pack"} {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				f := base + ext
				if fileSet[f] {
					if err := linkOrMoveObject(filepath.Join(srcDir, f), filepath.Join(dstDir, f)); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func linkOrMoveObject(src, dst string) error {
	if err := os.Link(src, dst); err == nil || errors.Is(err, os.ErrExist) {
		return nil
	}
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	return os.Rename(src, dst)
}

func capturePopulatedSubmodules(ctx context.Context, target GitTarget, topLevel, checkpointRef string) error {
	if target.WSLDistro == "" {
		if _, err := os.Stat(filepath.Join(topLevel, ".gitmodules")); err != nil {
			return nil
		}
	}
	subs, err := listPopulatedSubmodules(ctx, target, topLevel)
	if err != nil {
		return err
	}
	for _, subCWD := range subs {
		subTarget := target
		subTarget.CWD = subCWD
		if _, err := CaptureGitCheckpoint(ctx, subTarget, checkpointRef, CaptureOptions{IncludeSubmodules: false}); err != nil {
			return err
		}
	}
	return nil
}

func listPopulatedSubmodules(ctx context.Context, target GitTarget, topLevel string) ([]string, error) {
	res, err := runGit(ctx, target, []string{"ls-files", "--full-name", "--stage", "-z"}, nil, "", true)
	if err != nil || res.ExitCode != 0 {
		return nil, err
	}
	var out []string
	for _, rec := range strings.Split(res.Stdout, "\x00") {
		if !strings.HasPrefix(rec, "160000 ") {
			continue
		}
		_, rel, ok := strings.Cut(rec, "\t")
		if !ok || rel == "" {
			continue
		}
		if target.WSLDistro != "" {
			subDir := path.Join(topLevel, rel)
			subTarget := target
			subTarget.CWD = subDir
			topRes, err := runGit(ctx, subTarget, []string{"rev-parse", "--show-toplevel"}, nil, "", true)
			if err == nil && topRes.ExitCode == 0 {
				subTop := strings.TrimSpace(topRes.Stdout)
				if subTop != "" && subTop != topLevel {
					out = append(out, subDir)
				}
			}
			continue
		}
		subDir := filepath.Join(topLevel, filepath.FromSlash(rel))
		if _, err := os.Stat(filepath.Join(subDir, ".git")); err == nil {
			out = append(out, subDir)
		}
	}
	return out, nil
}

func allocateCaptureTemp(
	ctx context.Context,
	target GitTarget,
	gitCommonDir, sharedObjects string,
) (privateObjects, tempIndexPath string, cleanup func(), err error) {
	if target.WSLDistro != "" {
		if target.Runner != nil {
			stamp := fmt.Sprintf("%d", time.Now().UnixNano())
			privateObjects = path.Join("/tmp", "neowarp-checkpoint-obj-"+stamp)
			tempIndexPath = path.Join("/tmp", "neowarp-checkpoint-idx-"+stamp)
			return privateObjects, tempIndexPath, func() {}, nil
		}
		script := `mkdir -p "$1" 2>/dev/null; base="$1"; [ -d "$base" ] || base="${TMPDIR:-/tmp}"; mktemp -d "$base/tmp_objdir-neowarp-checkpoint-XXXXXX"`
		out, err := runWSLScript(ctx, target.WSLDistro, "", script, sharedObjects)
		if err != nil {
			return "", "", func() {}, err
		}
		privateObjects = strings.TrimSpace(out)
		if privateObjects == "" {
			return "", "", func() {}, errors.New("checkpoints: wsl mktemp returned empty path")
		}
		tempIndexPath = path.Join(privateObjects, "checkpoint-index")
		cleanup = func() {
			_, _ = runWSLScript(context.Background(), target.WSLDistro, "", `rm -rf -- "$1"`, privateObjects)
		}
		return privateObjects, tempIndexPath, cleanup, nil
	}

	privateObjects, err = os.MkdirTemp(sharedObjects, "tmp_objdir-neowarp-checkpoint-")
	if err != nil {
		return "", "", func() {}, err
	}
	tmpIdxFile, err := os.CreateTemp(gitCommonDir, "neowarp-checkpoint-index-*")
	if err != nil {
		_ = os.RemoveAll(privateObjects)
		return "", "", func() {}, err
	}
	tempIndexPath = tmpIdxFile.Name()
	_ = tmpIdxFile.Close()
	_ = os.Remove(tempIndexPath)
	cleanup = func() {
		_ = os.Remove(tempIndexPath)
		_ = os.Remove(tempIndexPath + ".lock")
		_ = os.RemoveAll(privateObjects)
	}
	return privateObjects, tempIndexPath, cleanup, nil
}

func publishPrivateObjectsForTarget(ctx context.Context, target GitTarget, privateObjects, sharedObjects string) error {
	if target.WSLDistro == "" {
		return publishPrivateObjects(ctx, privateObjects, sharedObjects)
	}
	if target.Runner != nil {
		return nil
	}
	script := `
src="$1"; dst="$2"
for d in "$src"/[0-9a-f][0-9a-f]; do
	[ -d "$d" ] || continue
	b=$(basename "$d")
	mkdir -p "$dst/$b"
	for f in "$d"/*; do
		[ -f "$f" ] || continue
		t="$dst/$b/$(basename "$f")"
		[ -e "$t" ] || ln "$f" "$t" 2>/dev/null || mv "$f" "$t"
	done
done
if [ -d "$src/pack" ]; then
	mkdir -p "$dst/pack"
	for p in "$src"/pack/pack-*.pack; do
		[ -f "$p" ] || continue
		base=${p%.pack}
		[ -f "${base}.idx" ] || continue
		for ext in .keep .promisor .rev .idx .pack; do
			f="${base}${ext}"
			[ -f "$f" ] || continue
			t="$dst/pack/$(basename "$f")"
			[ -e "$t" ] || ln "$f" "$t" 2>/dev/null || mv "$f" "$t"
		done
	done
fi
`
	_, err := runWSLScript(ctx, target.WSLDistro, "", script, privateObjects, sharedObjects)
	return err
}

func runWSLScript(ctx context.Context, distro, guestCWD, script string, args ...string) (string, error) {
	prepared, err := procspawn.PrepareWSLCommand(procspawn.WSLSpec{
		Distro:   distro,
		GuestCWD: guestCWD,
		Script:   script,
		Args:     args,
	}, os.Environ())
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, prepared.Program, prepared.Args...)
	procutil.HideWindow(cmd)
	cmd.Dir = prepared.HostDir
	cmd.Env = prepared.HostEnv
	if prepared.Stdin != "" {
		cmd.Stdin = strings.NewReader(prepared.Stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("wsl %s helper failed: %s", distro, msg)
	}
	return stdout.String(), nil
}

func joinRepoPath(wslDistro, base, elem string) string {
	if wslDistro != "" {
		return path.Join(base, elem)
	}
	return filepath.Join(base, elem)
}

func toWSLGuestPath(p, distro string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if u, ok := wspath.ParseWSLUNC(trimmed); ok {
		return u.LinuxPath
	}
	if strings.HasPrefix(trimmed, "/") {
		return path.Clean(trimmed)
	}
	if len(trimmed) >= 2 && trimmed[1] == ':' &&
		((trimmed[0] >= 'a' && trimmed[0] <= 'z') || (trimmed[0] >= 'A' && trimmed[0] <= 'Z')) {
		drive := strings.ToLower(trimmed[:1])
		rest := strings.ReplaceAll(trimmed[2:], `\`, "/")
		if !strings.HasPrefix(rest, "/") {
			rest = "/" + rest
		}
		return path.Clean("/mnt/" + drive + rest)
	}
	return strings.ReplaceAll(trimmed, `\`, "/")
}

func wslHostPath(distro, guestPath string) string {
	if distro == "" || guestPath == "" {
		return guestPath
	}
	if wspath.IsWSLUNC(guestPath) {
		return guestPath
	}
	if strings.HasPrefix(guestPath, "/") {
		cleaned := path.Clean(guestPath)
		if cleaned == "/" {
			return `\\wsl.localhost\` + distro + `\`
		}
		return `\\wsl.localhost\` + distro + strings.ReplaceAll(cleaned, "/", `\`)
	}
	return guestPath
}

func checkpointIdentityEnv() map[string]string {
	return map[string]string{
		"GIT_AUTHOR_NAME":     "NeoWarp",
		"GIT_AUTHOR_EMAIL":    "neowarp@users.noreply.github.com",
		"GIT_COMMITTER_NAME":  "NeoWarp",
		"GIT_COMMITTER_EMAIL": "neowarp@users.noreply.github.com",
	}
}

func checkpointLongPathsArgs(wslDistro string) []string {
	if runtime.GOOS == "windows" && wslDistro == "" {
		return []string{"-c", "core.longpaths=true"}
	}
	return nil
}

func quoteGitAlternatePath(p string) string {
	escaped := strings.ReplaceAll(strings.ReplaceAll(p, `\`, `\\`), `"`, `\"`)
	return `"` + escaped + `"`
}

func formatCheckpointMessage(ref string, lfsFilters []string) string {
	var sb strings.Builder
	sb.WriteString("neowarp checkpoint ")
	sb.WriteString(ref)
	sb.WriteByte('\n')
	if len(lfsFilters) > 0 {
		sb.WriteString("\nNeoWarp-Lfs-Filters: ")
		sb.WriteString(strings.Join(lfsFilters, ","))
		sb.WriteByte('\n')
	}
	return sb.String()
}

func lastNullConfigValue(raw, key string) string {
	var val string
	for _, rec := range strings.Split(raw, "\x00") {
		if rec == "" {
			continue
		}
		k, v, ok := strings.Cut(rec, "\n")
		if !ok {
			k = rec
			v = ""
		}
		if strings.EqualFold(k, key) {
			val = v
		}
	}
	return val
}

func listLfsFilterNames(raw string) []string {
	seen := make(map[string]bool)
	var names []string
	for _, rec := range strings.Split(raw, "\x00") {
		if rec == "" {
			continue
		}
		k, v, ok := strings.Cut(rec, "\n")
		if !ok || !strings.Contains(strings.ToLower(v), "git-lfs") {
			continue
		}
		lowerKey := strings.ToLower(k)
		if !strings.HasPrefix(lowerKey, "filter.") {
			continue
		}
		rest := k[len("filter."):]
		dot := strings.LastIndexByte(rest, '.')
		if dot <= 0 {
			continue
		}
		name := rest[:dot]
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

func disableLfsFilterArgs(filters []string) []string {
	if len(filters) == 0 {
		return nil
	}
	args := make([]string, 0, len(filters)*8)
	for _, name := range filters {
		args = append(args,
			"-c", "filter."+name+".clean=",
			"-c", "filter."+name+".smudge=",
			"-c", "filter."+name+".process=",
			"-c", "filter."+name+".required=false",
		)
	}
	return args
}

func isAutocrlfActive(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "true", "input":
		return true
	default:
		return false
	}
}

func parseGitBool(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "true", "yes", "on", "1":
		return true
	default:
		return false
	}
}

func splitTrimmedLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

func copyRegularFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func mergeEnvCaseAware(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			out = append(out, entry)
			continue
		}
		replaced := false
		for okKey := range overrides {
			if (runtime.GOOS == "windows" && strings.EqualFold(k, okKey)) || k == okKey {
				replaced = true
				break
			}
		}
		if !replaced {
			out = append(out, entry)
		}
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

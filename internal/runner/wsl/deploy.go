package wsl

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
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/runner"
)

// Deployment errors.
var (
	ErrInvalidArtifact  = errors.New("wsl: invalid runner artifact")
	ErrChecksumMismatch = errors.New("wsl: runner artifact sha256 mismatch")
	ErrForbiddenDrvFS   = errors.New("wsl: refusing to execute runner from /mnt/ DrvFs")
	ErrInvalidDistro    = errors.New("wsl: invalid distro name")
)

const runnerBinaryName = "neowarp-runner"

// Artifact is a bundled or embedded static Linux neowarp-runner binary to deploy
// into a WSL distribution's ext4 cache (~/.cache/neowarp/bin/<ver>-<sha256[:12]>/neowarp-runner).
type Artifact struct {
	Version string
	Binary  []byte
	// SHA256 optionally pins the expected lowercase hex SHA-256 of Binary.
	SHA256 string
}

// Validate checks Artifact integrity and returns the computed lowercase hex SHA-256.
func (a Artifact) Validate() (string, error) {
	if !isSafeToken(a.Version) {
		return "", fmt.Errorf("%w: invalid version %q", ErrInvalidArtifact, a.Version)
	}
	if len(a.Binary) == 0 {
		return "", fmt.Errorf("%w: empty binary", ErrInvalidArtifact)
	}
	sum := sha256.Sum256(a.Binary)
	hexSum := hex.EncodeToString(sum[:])
	if a.SHA256 != "" && !strings.EqualFold(a.SHA256, hexSum) {
		return "", fmt.Errorf("%w: got %s want %s", ErrChecksumMismatch, hexSum, a.SHA256)
	}
	return hexSum, nil
}

// Tag returns the content-addressed directory name "<ver>-<sha256[:12]>".
func (a Artifact) Tag() (string, error) {
	hexSum, err := a.Validate()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%s", a.Version, hexSum[:12]), nil
}

// DeployExecutor runs a command with optional stdin and captures stdout/stderr.
type DeployExecutor interface {
	ExecWithStdin(ctx context.Context, name string, args []string, stdin io.Reader) (stdout, stderr []byte, err error)
}

type execDeployExecutor struct{}

func (execDeployExecutor) ExecWithStdin(
	ctx context.Context,
	name string,
	args []string,
	stdin io.Reader,
) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	procutil.HideWindow(cmd)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// RunnerDeployer ensures neowarp-runner is staged in the target distro's ext4 cache.
type RunnerDeployer interface {
	Deploy(ctx context.Context, distro string) (string, error)
}

// DeployOptions configures a WSL Deployer.
type DeployOptions struct {
	WSLExe      string
	Executor    DeployExecutor
	AutoCleanup bool
}

// Deployer stages a verified static Linux neowarp-runner binary into WSL ext4
// via atomic rename inside ~/.cache/neowarp/bin/<ver>-<sha256[:12]>/neowarp-runner.
type Deployer struct {
	artifact    Artifact
	sha256Hex   string
	tag         string
	wslExe      string
	exec        DeployExecutor
	autoCleanup bool
}

var _ RunnerDeployer = (*Deployer)(nil)

// NewDeployer validates artifact and constructs a Deployer.
func NewDeployer(artifact Artifact, opts DeployOptions) (*Deployer, error) {
	hexSum, err := artifact.Validate()
	if err != nil {
		return nil, err
	}
	if opts.WSLExe == "" {
		opts.WSLExe = "wsl.exe"
	}
	if opts.Executor == nil {
		opts.Executor = execDeployExecutor{}
	}
	binCopy := append([]byte(nil), artifact.Binary...)
	artifact.Binary = binCopy
	artifact.SHA256 = hexSum
	return &Deployer{
		artifact:    artifact,
		sha256Hex:   hexSum,
		tag:         fmt.Sprintf("%s-%s", artifact.Version, hexSum[:12]),
		wslExe:      opts.WSLExe,
		exec:        opts.Executor,
		autoCleanup: opts.AutoCleanup,
	}, nil
}

// Tag returns the content-hash version directory "<ver>-<sha256[:12]>".
func (d *Deployer) Tag() string { return d.tag }

// SHA256 returns the verified lowercase hex SHA-256 digest of the artifact.
func (d *Deployer) SHA256() string { return d.sha256Hex }

// checkExt4Script checks if the content-addressed runner is already present and executable.
const checkExt4Script = `set -eu
tag="$1"
target="$HOME/.cache/neowarp/bin/$tag/neowarp-runner"
if [ -x "$target" ]; then
  printf '%s\n' "$target"
  exit 0
fi
exit 3
`

// stageExt4Script writes stdin to a temp file in ext4, validates byte count and
// optional sha256sum, marks it 0755, and atomically renames it into place.
const stageExt4Script = `set -eu
tag="$1"
expected_size="$2"
expected_sha="$3"
dir="$HOME/.cache/neowarp/bin/$tag"
target="$dir/neowarp-runner"
if [ -x "$target" ]; then
  printf '%s\n' "$target"
  exit 0
fi
mkdir -p "$dir"
tmp="$dir/.neowarp-runner.tmp.$$"
trap 'rm -f "$tmp"' EXIT INT TERM
cat > "$tmp"
actual_size=$(wc -c < "$tmp" | tr -d '[:space:]')
if [ "$actual_size" != "$expected_size" ]; then
  echo "size mismatch: got $actual_size want $expected_size" >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  actual_sha=$(sha256sum "$tmp" | awk '{print $1}')
  if [ "$actual_sha" != "$expected_sha" ]; then
    echo "sha256 mismatch: got $actual_sha want $expected_sha" >&2
    exit 1
  fi
fi
chmod 0755 "$tmp"
mv -f "$tmp" "$target"
trap - EXIT INT TERM
printf '%s\n' "$target"
`

// cleanupExt4Script removes old version directories under ~/.cache/neowarp/bin
// that are neither in the keep list nor referenced by any live /proc/<pid>/exe.
const cleanupExt4Script = `set -eu
base="$HOME/.cache/neowarp/bin"
[ -d "$base" ] || exit 0
for dir in "$base"/*; do
  [ -d "$dir" ] || continue
  name=$(basename "$dir")
  keep=0
  for arg in "$@"; do
    if [ "$name" = "$arg" ]; then
      keep=1
      break
    fi
  done
  [ "$keep" -eq 1 ] && continue
  bin="$dir/neowarp-runner"
  in_use=0
  for exe in /proc/[0-9]*/exe; do
    target=$(readlink "$exe" 2>/dev/null || true)
    case "$target" in
      "$bin"|"$bin (deleted)")
        in_use=1
        break
        ;;
    esac
  done
  if [ "$in_use" -eq 0 ]; then
    rm -rf "$dir"
    printf '%s\n' "$name"
  fi
done
`

// Deploy ensures the static Linux binary is staged in ext4 inside distro and
// returns its absolute Linux path (~/.cache/neowarp/bin/<ver>-<sha256[:12]>/neowarp-runner).
func (d *Deployer) Deploy(ctx context.Context, distro string) (string, error) {
	if err := validateDistroName(distro); err != nil {
		return "", err
	}

	// Fast path: avoid streaming binary bytes if already atomically staged.
	checkArgs := []string{
		"--distribution", distro,
		"--exec", "/bin/sh", "-c", checkExt4Script, "neowarp-check", d.tag,
	}
	if out, _, err := d.exec.ExecWithStdin(ctx, d.wslExe, checkArgs, nil); err == nil {
		runnerPath := strings.TrimSpace(string(out))
		if err := ValidateExt4RunnerPath(runnerPath, d.tag); err == nil {
			if d.autoCleanup {
				_, _ = d.CleanupOldVersions(ctx, distro, []string{d.tag})
			}
			return runnerPath, nil
		}
	}

	stageArgs := []string{
		"--distribution", distro,
		"--exec", "/bin/sh", "-c", stageExt4Script, "neowarp-deploy",
		d.tag,
		strconv.Itoa(len(d.artifact.Binary)),
		d.sha256Hex,
	}
	out, stderr, err := d.exec.ExecWithStdin(ctx, d.wslExe, stageArgs, bytes.NewReader(d.artifact.Binary))
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg != "" {
			return "", fmt.Errorf("wsl: deploy runner into %s: %w (%s)", distro, err, msg)
		}
		return "", fmt.Errorf("wsl: deploy runner into %s: %w", distro, err)
	}
	runnerPath := strings.TrimSpace(string(out))
	if err := ValidateExt4RunnerPath(runnerPath, d.tag); err != nil {
		return "", err
	}
	if d.autoCleanup {
		_, _ = d.CleanupOldVersions(ctx, distro, []string{d.tag})
	}
	return runnerPath, nil
}

// CleanupOldVersions removes unreferenced old version directories under
// ~/.cache/neowarp/bin inside distro while keeping keepTags and live executables.
func (d *Deployer) CleanupOldVersions(ctx context.Context, distro string, keepTags []string) ([]string, error) {
	if err := validateDistroName(distro); err != nil {
		return nil, err
	}
	args := []string{
		"--distribution", distro,
		"--exec", "/bin/sh", "-c", cleanupExt4Script, "neowarp-cleanup",
	}
	for _, tag := range keepTags {
		if isSafeToken(tag) {
			args = append(args, tag)
		}
	}
	out, stderr, err := d.exec.ExecWithStdin(ctx, d.wslExe, args, nil)
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg != "" {
			return nil, fmt.Errorf("wsl: cleanup old versions in %s: %w (%s)", distro, err, msg)
		}
		return nil, fmt.Errorf("wsl: cleanup old versions in %s: %w", distro, err)
	}
	var removed []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			removed = append(removed, s)
		}
	}
	sort.Strings(removed)
	return removed, nil
}

// ValidateExt4RunnerPath checks that runnerPath is an absolute Linux ext4 path
// matching the expected content-hash tag and never resides under /mnt/.
func ValidateExt4RunnerPath(runnerPath, expectedTag string) error {
	if !strings.HasPrefix(runnerPath, "/") {
		return fmt.Errorf("%w: non-absolute runner path %q", ErrInvalidArtifact, runnerPath)
	}
	if strings.HasPrefix(runnerPath, "/mnt/") || runnerPath == "/mnt" {
		return fmt.Errorf("%w: %q", ErrForbiddenDrvFS, runnerPath)
	}
	suffix := "/.cache/neowarp/bin/" + expectedTag + "/" + runnerBinaryName
	if !strings.HasSuffix(runnerPath, suffix) {
		return fmt.Errorf("%w: runner path %q does not end with %q", ErrInvalidArtifact, runnerPath, suffix)
	}
	return nil
}

// StageLocalCache performs atomic content-addressed staging into a local directory
// layout mirroring `<home>/.cache/neowarp/bin/<ver>-<sha256[:12]>/neowarp-runner`.
// Useful for local runners and filesystem-backed unit tests.
func StageLocalCache(homeDir string, artifact Artifact) (string, error) {
	hexSum, err := artifact.Validate()
	if err != nil {
		return "", err
	}
	tag := fmt.Sprintf("%s-%s", artifact.Version, hexSum[:12])
	dir := filepath.Join(homeDir, ".cache", "neowarp", "bin", tag)
	target := filepath.Join(dir, runnerBinaryName)

	if st, err := os.Stat(target); err == nil && !st.IsDir() && st.Size() == int64(len(artifact.Binary)) {
		if existing, readErr := os.ReadFile(target); readErr == nil {
			sum := sha256.Sum256(existing)
			if hex.EncodeToString(sum[:]) == hexSum {
				return target, nil
			}
		}
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".neowarp-runner.tmp.*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(artifact.Binary); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return "", err
	}
	cleanupTmp = false
	return target, nil
}

// CleanupLocalCache removes unreferenced old version directories under
// `<home>/.cache/neowarp/bin`, preserving keepTags and any directory whose
// runner binary path appears in activeExes.
func CleanupLocalCache(homeDir string, keepTags, activeExes []string) ([]string, error) {
	base := filepath.Join(homeDir, ".cache", "neowarp", "bin")
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	keep := make(map[string]struct{}, len(keepTags))
	for _, t := range keepTags {
		keep[t] = struct{}{}
	}
	active := make(map[string]struct{}, len(activeExes))
	for _, exe := range activeExes {
		active[filepath.Clean(exe)] = struct{}{}
	}

	var removed []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if _, ok := keep[name]; ok {
			continue
		}
		dir := filepath.Join(base, name)
		binPath := filepath.Clean(filepath.Join(dir, runnerBinaryName))
		if _, inUse := active[binPath]; inUse {
			continue
		}
		if err := removeVersionDir(dir); err != nil {
			return removed, err
		}
		removed = append(removed, name)
	}
	sort.Strings(removed)
	return removed, nil
}

func removeVersionDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if err := removeVersionDir(p); err != nil {
				return err
			}
			continue
		}
		if err := os.Remove(p); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}

func validateDistroName(distro string) error {
	if err := runner.ValidateDistroName(distro); err != nil {
		return fmt.Errorf("%w: %q", ErrInvalidDistro, distro)
	}
	return nil
}

func isSafeToken(s string) bool {
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, "-") {
		return false
	}
	for i := range len(s) {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == '+'
		if !ok {
			return false
		}
	}
	return true
}

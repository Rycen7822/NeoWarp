package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

// Deployment verification errors.
var (
	ErrChecksumMismatch   = errors.New("remote: runner binary sha256 mismatch")
	ErrUnverifiedArtifact = errors.New("remote: unverified or unsigned runner artifact")
	ErrUnsafeRemotePath   = errors.New("remote: unsafe remote path")
)

// ArtifactResolver provides verified local bytes for a BinaryArtifactSpec.
type ArtifactResolver interface {
	Resolve(ctx context.Context, spec BinaryArtifactSpec) ([]byte, error)
}

// ArtifactResolverFunc adapts a function to ArtifactResolver.
type ArtifactResolverFunc func(ctx context.Context, spec BinaryArtifactSpec) ([]byte, error)

// Resolve invokes f(ctx, spec).
func (f ArtifactResolverFunc) Resolve(ctx context.Context, spec BinaryArtifactSpec) ([]byte, error) {
	return f(ctx, spec)
}

// SignatureVerifier validates cryptographic signatures on runner artifacts.
type SignatureVerifier interface {
	VerifySignature(ctx context.Context, spec BinaryArtifactSpec, binary []byte) error
}

// SignatureVerifierFunc adapts a function to SignatureVerifier.
type SignatureVerifierFunc func(ctx context.Context, spec BinaryArtifactSpec, binary []byte) error

// VerifySignature invokes f(ctx, spec, binary).
func (f SignatureVerifierFunc) VerifySignature(
	ctx context.Context,
	spec BinaryArtifactSpec,
	binary []byte,
) error {
	return f(ctx, spec, binary)
}

// RemoteExec executes an argv command on a validated remote EndpointSpec with
// optional stdin and returns captured stdout/stderr.
type RemoteExec interface {
	Exec(
		ctx context.Context,
		endpoint EndpointSpec,
		remoteArgv []string,
		stdin io.Reader,
	) (stdout, stderr []byte, err error)
}

// SSHRemoteExec runs remote commands over hardened OpenSSH argv without shell
// interpolation of connection parameters.
type SSHRemoteExec struct {
	SSHBinary string
}

// Exec validates endpoint and runs remoteArgv over SSH.
func (s SSHRemoteExec) Exec(
	ctx context.Context,
	endpoint EndpointSpec,
	remoteArgv []string,
	stdin io.Reader,
) ([]byte, []byte, error) {
	if err := endpoint.Validate(); err != nil {
		return nil, nil, err
	}
	if endpoint.Transport != TransportSSHTunnel || endpoint.SSH == nil {
		return nil, nil, fmt.Errorf(
			"%w: SSHRemoteExec requires ssh_tunnel endpoint",
			ErrInsecureTransport,
		)
	}
	args, err := BuildSSHArgs(*endpoint.SSH, remoteArgv)
	if err != nil {
		return nil, nil, err
	}
	bin := s.SSHBinary
	if bin == "" {
		bin = "ssh"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	procutil.HideWindow(cmd)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// RemoteDeployerOptions configures a RemoteDeployer.
type RemoteDeployerOptions struct {
	Artifacts         ArtifactResolver
	Exec              RemoteExec
	SignatureVerifier SignatureVerifier
	RequireSignature  bool
	AutoCleanup       bool
	Now               func() time.Time
}

// RemoteDeployer performs controlled, checksummed, atomic deployment of static
// neowarp-runner binaries onto remote hosts with mandatory SHA-256 verification
// before execution and cleanup of unreferenced old versions.
type RemoteDeployer struct {
	artifacts        ArtifactResolver
	exec             RemoteExec
	sigVerifier      SignatureVerifier
	requireSignature bool
	autoCleanup      bool
	now              func() time.Time
}

var _ Deployer = (*RemoteDeployer)(nil)

// NewRemoteDeployer constructs a RemoteDeployer.
func NewRemoteDeployer(opts RemoteDeployerOptions) (*RemoteDeployer, error) {
	if opts.Artifacts == nil {
		return nil, fmt.Errorf("%w: artifact resolver is required", ErrInvalidDeploySpec)
	}
	if opts.RequireSignature && opts.SignatureVerifier == nil {
		return nil, fmt.Errorf(
			"%w: signature_verifier is required when require_signature is true",
			ErrUnverifiedArtifact,
		)
	}
	if opts.Exec == nil {
		opts.Exec = SSHRemoteExec{}
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	return &RemoteDeployer{
		artifacts:        opts.Artifacts,
		exec:             opts.Exec,
		sigVerifier:      opts.SignatureVerifier,
		requireSignature: opts.RequireSignature,
		autoCleanup:      opts.AutoCleanup,
		now:              opts.Now,
	}, nil
}

const remoteHashHelper = `compute_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    echo "no sha256 tool available on remote host" >&2
    return 127
  fi
}
`

const remoteVerifyScript = "set -eu\n" + remoteHashHelper + `target="$1"
if [ ! -x "$target" ] || [ ! -f "$target" ]; then
  echo "runner binary missing or not executable: $target" >&2
  exit 3
fi
actual=$(compute_sha256 "$target")
printf '%s\n' "$actual"
`

const remoteStageScript = "set -eu\n" + remoteHashHelper + `install_root="$1"
tag="$2"
expected_size="$3"
expected_sha="$4"
dir="$install_root/$tag"
target="$dir/neowarp-runner"
mkdir -p "$dir"
tmp="$dir/.neowarp-runner.tmp.$$"
trap 'rm -f "$tmp"' EXIT INT TERM
cat > "$tmp"
actual_size=$(wc -c < "$tmp" | tr -d '[:space:]')
if [ "$actual_size" != "$expected_size" ]; then
  echo "size mismatch: got $actual_size want $expected_size" >&2
  exit 1
fi
actual_sha=$(compute_sha256 "$tmp")
if [ "$actual_sha" != "$expected_sha" ]; then
  echo "sha256 mismatch: got $actual_sha want $expected_sha" >&2
  exit 2
fi
chmod 0755 "$tmp"
mv -f "$tmp" "$target"
trap - EXIT INT TERM
printf '%s %s\n' "$target" "$actual_sha"
`

const remoteCleanupScript = `set -eu
base="$1"
shift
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

// Deploy verifies the local runner artifact's SHA-256 and optional signature,
// stages it atomically onto the remote host, enforces mandatory remote SHA-256
// verification before exec, and optionally cleans up unreferenced old versions.
func (d *RemoteDeployer) Deploy(ctx context.Context, req DeployRequest) (DeployResult, error) {
	if err := req.Validate(); err != nil {
		return DeployResult{}, err
	}
	runnerPath, err := req.ExpectedRunnerPath()
	if err != nil {
		return DeployResult{}, err
	}
	tag, err := req.Artifact.ContentAddressedTag()
	if err != nil {
		return DeployResult{}, err
	}
	if d.requireSignature && strings.TrimSpace(req.Artifact.SignatureRef) == "" {
		return DeployResult{}, fmt.Errorf(
			"%w: signature_ref is required for %s",
			ErrUnverifiedArtifact, tag,
		)
	}

	binary, err := d.artifacts.Resolve(ctx, req.Artifact)
	if err != nil {
		return DeployResult{}, fmt.Errorf("%w: resolve binary: %v", ErrUnverifiedArtifact, err)
	}
	if len(binary) == 0 || int64(len(binary)) != req.Artifact.SizeBytes {
		return DeployResult{}, fmt.Errorf(
			"%w: binary size %d != declared %d",
			ErrUnverifiedArtifact, len(binary), req.Artifact.SizeBytes,
		)
	}
	localSum := sha256.Sum256(binary)
	localHex := hex.EncodeToString(localSum[:])
	if localHex != req.Artifact.SHA256 {
		return DeployResult{}, fmt.Errorf(
			"%w: local artifact got %s want %s",
			ErrChecksumMismatch, localHex, req.Artifact.SHA256,
		)
	}
	if d.sigVerifier != nil {
		if err := d.sigVerifier.VerifySignature(ctx, req.Artifact, binary); err != nil {
			return DeployResult{}, fmt.Errorf(
				"%w: signature verification failed: %v",
				ErrUnverifiedArtifact, err,
			)
		}
	}

	// Fast path: reuse an existing remote binary ONLY if its live remote SHA-256 matches.
	if err := d.Verify(ctx, req.Endpoint, runnerPath, req.Artifact.SHA256); err == nil {
		if d.autoCleanup {
			_, _ = d.CleanupOldVersions(ctx, req.Endpoint, req.InstallRoot, []string{tag})
		}
		return DeployResult{
			HostID:         req.Endpoint.HostID,
			RunnerPath:     runnerPath,
			VerifiedSHA256: req.Artifact.SHA256,
			AlreadyPresent: true,
			DeployedAt:     d.now(),
		}, nil
	} else if errors.Is(err, ErrChecksumMismatch) {
		return DeployResult{}, err
	}

	installRoot := strings.TrimRight(req.InstallRoot, "/")
	stageArgv := []string{
		"/bin/sh", "-c", remoteStageScript, "neowarp-remote-deploy",
		installRoot,
		tag,
		strconv.FormatInt(req.Artifact.SizeBytes, 10),
		req.Artifact.SHA256,
	}
	out, stderr, err := d.exec.Exec(ctx, req.Endpoint, stageArgv, bytes.NewReader(binary))
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if strings.Contains(strings.ToLower(msg), "sha256 mismatch") {
			return DeployResult{}, fmt.Errorf("%w: remote %s", ErrChecksumMismatch, msg)
		}
		if msg != "" {
			return DeployResult{}, fmt.Errorf("remote: deploy to %s: %w (%s)", req.Endpoint.HostID, err, msg)
		}
		return DeployResult{}, fmt.Errorf("remote: deploy to %s: %w", req.Endpoint.HostID, err)
	}

	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) != 2 {
		return DeployResult{}, fmt.Errorf(
			"%w: unexpected deploy response %q",
			ErrUnverifiedArtifact, strings.TrimSpace(string(out)),
		)
	}
	remotePath, remoteSHA := fields[0], strings.ToLower(fields[1])
	if remotePath != runnerPath {
		return DeployResult{}, fmt.Errorf(
			"%w: remote path %q != expected %q",
			ErrUnsafeRemotePath, remotePath, runnerPath,
		)
	}
	if remoteSHA != req.Artifact.SHA256 {
		return DeployResult{}, fmt.Errorf(
			"%w: remote verified %s != expected %s",
			ErrChecksumMismatch, remoteSHA, req.Artifact.SHA256,
		)
	}

	if d.autoCleanup {
		_, _ = d.CleanupOldVersions(ctx, req.Endpoint, req.InstallRoot, []string{tag})
	}
	return DeployResult{
		HostID:         req.Endpoint.HostID,
		RunnerPath:     runnerPath,
		VerifiedSHA256: remoteSHA,
		AlreadyPresent: false,
		DeployedAt:     d.now(),
	}, nil
}

// Verify checks endpoint security, runnerPath safety, and computes the remote
// file's SHA-256, rejecting missing binaries, unsafe paths, or checksum mismatches.
func (d *RemoteDeployer) Verify(
	ctx context.Context,
	endpoint EndpointSpec,
	runnerPath string,
	expectedSHA256 string,
) error {
	if err := endpoint.Validate(); err != nil {
		return err
	}
	if err := ValidateRemoteRunnerPath(runnerPath); err != nil {
		return err
	}
	if !isHexSHA256(expectedSHA256) {
		return fmt.Errorf("%w: expected sha256 must be 64 lowercase hex chars", ErrInvalidDeploySpec)
	}

	verifyArgv := []string{
		"/bin/sh", "-c", remoteVerifyScript, "neowarp-remote-verify", runnerPath,
	}
	out, stderr, err := d.exec.Exec(ctx, endpoint, verifyArgv, nil)
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg != "" {
			return fmt.Errorf("remote: verify %s on %s: %w (%s)", runnerPath, endpoint.HostID, err, msg)
		}
		return fmt.Errorf("remote: verify %s on %s: %w", runnerPath, endpoint.HostID, err)
	}
	actual := strings.ToLower(strings.TrimSpace(string(out)))
	if !isHexSHA256(actual) {
		return fmt.Errorf(
			"%w: remote checksum response %q is not a valid sha256",
			ErrUnverifiedArtifact, actual,
		)
	}
	if actual != expectedSHA256 {
		return fmt.Errorf(
			"%w: remote %s has sha256 %s, want %s",
			ErrChecksumMismatch, runnerPath, actual, expectedSHA256,
		)
	}
	return nil
}

// CleanupOldVersions deletes unreferenced version directories under installRoot
// on endpoint, keeping keepTags and any binary still referenced by /proc/*/exe.
func (d *RemoteDeployer) CleanupOldVersions(
	ctx context.Context,
	endpoint EndpointSpec,
	installRoot string,
	keepTags []string,
) ([]string, error) {
	if err := endpoint.Validate(); err != nil {
		return nil, err
	}
	if err := validatePOSIXAbsPath(installRoot); err != nil {
		return nil, fmt.Errorf("%w: install_root: %v", ErrUnsafeRemotePath, err)
	}
	base := strings.TrimRight(installRoot, "/")
	if base == "" {
		return nil, fmt.Errorf("%w: refusing to clean root directory '/'", ErrUnsafeRemotePath)
	}
	argv := []string{"/bin/sh", "-c", remoteCleanupScript, "neowarp-remote-cleanup", base}
	for _, tag := range keepTags {
		if !isSafeToken(tag) {
			return nil, fmt.Errorf("%w: invalid keep tag %q", ErrInvalidDeploySpec, tag)
		}
		argv = append(argv, tag)
	}
	out, stderr, err := d.exec.Exec(ctx, endpoint, argv, nil)
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg != "" {
			return nil, fmt.Errorf("remote: cleanup %s: %w (%s)", endpoint.HostID, err, msg)
		}
		return nil, fmt.Errorf("remote: cleanup %s: %w", endpoint.HostID, err)
	}
	var removed []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if tag := strings.TrimSpace(line); tag != "" {
			removed = append(removed, tag)
		}
	}
	sort.Strings(removed)
	return removed, nil
}

// ValidateRemoteRunnerPath rejects non-absolute, traversal, shell-metacharacter,
// or non-canonical remote runner paths.
func ValidateRemoteRunnerPath(runnerPath string) error {
	if err := validatePOSIXAbsPath(runnerPath); err != nil {
		return fmt.Errorf("%w: %v", ErrUnsafeRemotePath, err)
	}
	if !strings.HasSuffix(runnerPath, "/"+runnerBinaryName) {
		return fmt.Errorf(
			"%w: runner path %q must end with /%s",
			ErrUnsafeRemotePath, runnerPath, runnerBinaryName,
		)
	}
	return nil
}

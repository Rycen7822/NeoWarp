package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

const maxStderrBytes = 64 << 10

// Sentinel errors returned by the workspace Git service.
var (
	// ErrWSLDirectScanForbidden is returned whenever a caller supplies a
	// Windows WSL UNC path (\\wsl$\, \\wsl.localhost\, or extended UNC form).
	// WSL repositories must execute inside the distro via RunnerExecutor.
	ErrWSLDirectScanForbidden = errors.New(
		"git: direct Windows UNC scan of WSL workspace is forbidden; delegate to in-WSL runner",
	)
	// ErrRunnerRequired is returned when a non-local host has no RunnerExecutor.
	ErrRunnerRequired = errors.New("git: runner executor is required for WSL and remote hosts")
	// ErrInvalidRoot is returned for empty or malformed repository roots.
	ErrInvalidRoot = errors.New("git: invalid repository root")
	// ErrInvalidRef is returned for invalid or flag-like refs and object specs.
	ErrInvalidRef = errors.New("git: invalid git ref or object spec")
	// ErrInvalidPath is returned for unsafe or non-relative repository paths.
	ErrInvalidPath = errors.New("git: invalid repository-relative path")
)

// ExecRequest describes one argv-based command executed inside a workspace host.
// Argv is passed directly to exec; shell command strings are never constructed.
type ExecRequest struct {
	Host     workspace.Host
	Root     string
	Argv     []string
	Env      []string
	MaxBytes int
}

// ExecResult holds the bounded output and exit status of an executed command.
type ExecResult struct {
	Stdout    []byte
	Stderr    []byte
	ExitCode  int
	Truncated bool
}

// RunnerExecutor delegates argv-based Git commands to a non-local execution
// domain (in-WSL neowarp-runner or remote runner RPC).
type RunnerExecutor interface {
	Exec(ctx context.Context, req ExecRequest) (ExecResult, error)
}

// RunnerExecutorFunc adapts a function to RunnerExecutor.
type RunnerExecutorFunc func(ctx context.Context, req ExecRequest) (ExecResult, error)

// Exec calls f(ctx, req).
func (f RunnerExecutorFunc) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	return f(ctx, req)
}

// IsWSLUNCPath reports whether p is a Windows UNC or extended-length UNC path
// targeting the WSL filesystem bridge (\\wsl$\ or \\wsl.localhost\).
func IsWSLUNCPath(p string) bool {
	if p == "" {
		return false
	}
	norm := strings.ToLower(strings.ReplaceAll(p, "/", `\`))
	prefixes := []string{
		`\\wsl$\`,
		`\\wsl.localhost\`,
		`\\?\unc\wsl$\`,
		`\\?\unc\wsl.localhost\`,
		`\\.\unc\wsl$\`,
		`\\.\unc\wsl.localhost\`,
		`\\?\wsl$\`,
		`\\?\wsl.localhost\`,
		`\\.\wsl$\`,
		`\\.\wsl.localhost\`,
	}
	for _, pref := range prefixes {
		if strings.HasPrefix(norm, pref) {
			return true
		}
	}
	// Also reject bare share roots without trailing slash.
	return norm == `\\wsl$` ||
		norm == `\\wsl.localhost` ||
		norm == `\\?\unc\wsl$` ||
		norm == `\\?\unc\wsl.localhost`
}

// ValidateRoot enforces host-domain root path invariants and unconditionally
// rejects Windows WSL UNC scan attempts.
func ValidateRoot(host workspace.Host, root string) error {
	if err := host.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(root) == "" || strings.ContainsRune(root, 0) {
		return ErrInvalidRoot
	}
	if IsWSLUNCPath(root) {
		return fmt.Errorf("%w: %q", ErrWSLDirectScanForbidden, root)
	}
	if host.Kind == workspace.HostWSL || host.Kind == workspace.HostRemote {
		if workspace.ClassifyPath(root) != workspace.PathLinux {
			return fmt.Errorf(
				"%w: %s host requires Linux absolute root, got %q",
				workspace.ErrForeignPath, host.Kind, root,
			)
		}
	}
	return nil
}

// ValidateRef rejects empty refs, control bytes, and leading '-' option flags.
func ValidateRef(ref string) error {
	if ref == "" || strings.TrimSpace(ref) != ref {
		return fmt.Errorf("%w: empty or padded ref", ErrInvalidRef)
	}
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("%w: ref %q must not start with '-'", ErrInvalidRef, ref)
	}
	for i := 0; i < len(ref); i++ {
		if ref[i] <= 0x20 || ref[i] == 0x7f {
			return fmt.Errorf("%w: invalid byte in ref", ErrInvalidRef)
		}
	}
	return nil
}

// ValidateBlobSpec verifies "<rev>:<path>" syntax and blocks flag injection.
func ValidateBlobSpec(spec string) error {
	if spec == "" || strings.HasPrefix(spec, "-") {
		return fmt.Errorf("%w: invalid blob spec %q", ErrInvalidRef, spec)
	}
	if strings.ContainsRune(spec, 0) {
		return fmt.Errorf("%w: NUL byte in blob spec", ErrInvalidRef)
	}
	rev, relPath, ok := strings.Cut(spec, ":")
	if !ok || rev == "" || relPath == "" {
		return fmt.Errorf("%w: blob spec %q must be <rev>:<path>", ErrInvalidRef, spec)
	}
	if err := ValidateRef(rev); err != nil {
		return err
	}
	return ValidateRelativePath(relPath)
}

// ValidateRelativePath ensures a repository-relative path contains only normal
// segments (no absolute prefix, drive letter, NUL byte, or parent traversal).
func ValidateRelativePath(rel string) error {
	if rel == "" || strings.ContainsRune(rel, 0) {
		return fmt.Errorf("%w: empty or NUL path", ErrInvalidPath)
	}
	if workspace.ClassifyPath(rel) != workspace.PathOther {
		return fmt.Errorf("%w: non-relative path %q", ErrInvalidPath, rel)
	}
	norm := strings.ReplaceAll(rel, `\`, "/")
	if strings.HasPrefix(norm, "/") {
		return fmt.Errorf("%w: leading slash in %q", ErrInvalidPath, rel)
	}
	if len(norm) >= 2 && norm[1] == ':' {
		return fmt.Errorf("%w: drive prefix in %q", ErrInvalidPath, rel)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: parent traversal in %q", ErrInvalidPath, rel)
		}
	}
	cleaned := path.Clean(norm)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("%w: invalid normalized path %q", ErrInvalidPath, rel)
	}
	return nil
}

type limitedWriter struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
	onLimit   func()
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.limit <= 0 {
		return w.buf.Write(p)
	}
	rem := w.limit - w.buf.Len()
	if rem <= 0 {
		if !w.truncated {
			w.truncated = true
			if w.onLimit != nil {
				w.onLimit()
			}
		}
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = w.buf.Write(p[:rem])
		if !w.truncated {
			w.truncated = true
			if w.onLimit != nil {
				w.onLimit()
			}
		}
		return len(p), nil
	}
	return w.buf.Write(p)
}

// execLocal runs req.Argv directly via exec.CommandContext (no shell) inside
// req.Root, bounding stdout to req.MaxBytes and killing the process if ctx is
// cancelled or output exceeds the budget.
func execLocal(ctx context.Context, req ExecRequest) (ExecResult, error) {
	if len(req.Argv) == 0 || req.Argv[0] == "" {
		return ExecResult{}, fmt.Errorf("git: empty argv")
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = workspace.MaxReviewBytes
	}

	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, req.Argv[0], req.Argv[1:]...)
	procutil.HideWindow(cmd)
	cmd.Dir = req.Root
	if len(req.Env) > 0 {
		cmd.Env = append(os.Environ(), req.Env...)
	}

	stdout := &limitedWriter{
		limit:   maxBytes,
		onLimit: cancel,
	}
	stderr := &limitedWriter{
		limit: maxStderrBytes,
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	res := ExecResult{
		Stdout:    stdout.buf.Bytes(),
		Stderr:    stderr.buf.Bytes(),
		Truncated: stdout.truncated,
	}

	if stdout.truncated {
		return res, nil
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, fmt.Errorf("git exec %s: %w", req.Argv[0], err)
	}
	return res, nil
}

// readBoundedLocalFile reads up to maxBytes+1 from a local file without loading
// arbitrarily large files into memory. Symlinks are never followed outside the
// repository; their link target is returned like Git symlink blobs.
func readBoundedLocalFile(absPath string, maxBytes int) (data []byte, isDir bool, truncated bool, err error) {
	if maxBytes <= 0 {
		maxBytes = workspace.MaxReviewBytes
	}
	linfo, err := os.Lstat(absPath)
	if err != nil {
		return nil, false, false, err
	}
	if linfo.IsDir() {
		return nil, true, false, nil
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(absPath)
		if err != nil {
			return nil, false, false, err
		}
		raw := []byte(target)
		if len(raw) > maxBytes {
			return raw[:maxBytes], false, true, nil
		}
		return raw, false, false, nil
	}
	if linfo.Size() > int64(maxBytes) {
		return nil, false, true, nil
	}

	f, err := os.Open(absPath)
	if err != nil {
		return nil, false, false, err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return nil, false, false, err
	}
	if len(raw) > maxBytes {
		return raw[:maxBytes], false, true, nil
	}
	return raw, false, false, nil
}

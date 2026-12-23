package procutil

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unicode"
)

// ErrInvalidOpenTarget reports an empty, control-byte, or flag-like open target.
var ErrInvalidOpenTarget = errors.New("procutil: invalid open target")

// OpenSpec describes a shell-free OS invocation for the system default handler.
type OpenSpec struct {
	Method  string
	Command string
	Args    []string
	Target  string
}

func validateOpenTarget(target string) error {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return fmt.Errorf("%w: target is empty", ErrInvalidOpenTarget)
	}
	for _, r := range target {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return fmt.Errorf("%w: target contains control character", ErrInvalidOpenTarget)
		}
	}
	if strings.HasPrefix(target, "-") || strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("%w: target must not start with '-'", ErrInvalidOpenTarget)
	}
	return nil
}

// BuildOpenSpec validates targetPath and builds a shell-free OpenSpec for goos.
func BuildOpenSpec(goos, targetPath string) (OpenSpec, error) {
	if err := validateOpenTarget(targetPath); err != nil {
		return OpenSpec{}, err
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	switch goos {
	case "windows":
		return OpenSpec{
			Method: "ShellExecuteW",
			Target: targetPath,
		}, nil
	case "darwin":
		return OpenSpec{
			Method:  "argv",
			Command: "open",
			Args:    []string{"--", targetPath},
			Target:  targetPath,
		}, nil
	default:
		return OpenSpec{
			Method:  "argv",
			Command: "xdg-open",
			Args:    []string{targetPath},
			Target:  targetPath,
		}, nil
	}
}

func BuildRevealSpec(goos, targetPath string, isDir bool) (OpenSpec, error) {
	if err := validateOpenTarget(targetPath); err != nil {
		return OpenSpec{}, err
	}
	if strings.ContainsAny(targetPath, "\"") {
		return OpenSpec{}, fmt.Errorf("%w: target contains quote character", ErrInvalidOpenTarget)
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	switch goos {
	case "windows":
		if isDir {
			return OpenSpec{
				Method:  "explorer",
				Command: "explorer.exe",
				Args:    []string{targetPath},
				Target:  targetPath,
			}, nil
		}
		return OpenSpec{
			Method:  "explorer_select",
			Command: "explorer.exe",
			Args:    []string{"/select," + targetPath},
			Target:  targetPath,
		}, nil
	case "darwin":
		return OpenSpec{
			Method:  "argv",
			Command: "open",
			Args:    []string{"-R", "--", targetPath},
			Target:  targetPath,
		}, nil
	default:
		revealTarget := targetPath
		if !isDir {
			if idx := strings.LastIndexAny(strings.TrimRight(targetPath, "/"), "/"); idx > 0 {
				revealTarget = targetPath[:idx]
			} else if idx == 0 {
				revealTarget = "/"
			}
		}
		return OpenSpec{
			Method:  "argv",
			Command: "xdg-open",
			Args:    []string{revealTarget},
			Target:  revealTarget,
		}, nil
	}
}

// ExecuteOpen validates spec.Target and launches via ShellExecuteW (Windows) or direct argv exec.
func ExecuteOpen(ctx context.Context, spec OpenSpec) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if err := validateOpenTarget(spec.Target); err != nil {
		return err
	}
	return executeOpen(ctx, spec)
}

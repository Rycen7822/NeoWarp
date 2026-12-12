package pdf

import (
	"context"
	"fmt"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

// SystemOpenSpec describes the exact shell-free OS invocation used to open a
// validated PDF in the operating system's default PDF reader.
type SystemOpenSpec struct {
	Method  string
	Command string
	Args    []string
	Target  string
}

// BuildSystemOpenSpec builds a shell-free OS launch specification for a
// validated absolute PDF path (never invoking cmd /c, powershell, sh -c, or
// bash -c).
func BuildSystemOpenSpec(goos, absPDFPath string) (SystemOpenSpec, error) {
	if err := ValidatePDFPath(absPDFPath); err != nil {
		return SystemOpenSpec{}, err
	}
	switch workspace.ClassifyPath(absPDFPath) {
	case workspace.PathWindowsNative, workspace.PathLinux:
	case workspace.PathWindowsUNC:
		lower := strings.ToLower(strings.ReplaceAll(absPDFPath, `\`, "/"))
		if !strings.HasPrefix(lower, "//wsl$/") && !strings.HasPrefix(lower, "//wsl.localhost/") {
			return SystemOpenSpec{}, fmt.Errorf("%w: non-WSL UNC target %q rejected", ErrUnsafePath, absPDFPath)
		}
	default:
		return SystemOpenSpec{}, fmt.Errorf("%w: target %q must be an absolute path", ErrInvalidPath, absPDFPath)
	}

	if goos == "" {
		goos = runtime.GOOS
	}
	switch goos {
	case "windows":
		return SystemOpenSpec{
			Method: "ShellExecuteW",
			Target: absPDFPath,
		}, nil
	case "darwin":
		return SystemOpenSpec{
			Method:  "argv",
			Command: "open",
			Args:    []string{"--", absPDFPath},
			Target:  absPDFPath,
		}, nil
	default:
		return SystemOpenSpec{
			Method:  "argv",
			Command: "xdg-open",
			Args:    []string{absPDFPath},
			Target:  absPDFPath,
		}, nil
	}
}

// LaunchSystemReader launches the validated PDF using the OS default reader.
func LaunchSystemReader(ctx context.Context, spec SystemOpenSpec) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return executeSystemOpen(ctx, spec)
}

package pdf

import (
	"context"
	"fmt"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	wspath "github.com/Rycen7822/NeoWarp/internal/workspace/path"
)

// SystemOpenSpec describes the exact shell-free OS invocation used to open a
// validated PDF in the operating system's default PDF reader.
type SystemOpenSpec = procutil.OpenSpec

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
		if !wspath.IsWSLUNC(absPDFPath) {
			return SystemOpenSpec{}, fmt.Errorf("%w: non-WSL UNC target %q rejected", ErrUnsafePath, absPDFPath)
		}
	default:
		return SystemOpenSpec{}, fmt.Errorf("%w: target %q must be an absolute path", ErrInvalidPath, absPDFPath)
	}
	return procutil.BuildOpenSpec(goos, absPDFPath), nil
}

// LaunchSystemReader launches the validated PDF using the OS default reader.
func LaunchSystemReader(ctx context.Context, spec SystemOpenSpec) error {
	return procutil.ExecuteOpen(ctx, spec)
}

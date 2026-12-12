package preview

import (
	"context"
	"fmt"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	wspath "github.com/Rycen7822/NeoWarp/internal/workspace/path"
)

// ExternalOpenSpec describes the exact shell-free OS invocation used to open
// a file with the system default application.
type ExternalOpenSpec = procutil.OpenSpec

// ValidateExternalOpenPath verifies that nativePath is a safe, absolute path
// eligible for OS default-app launch without shell interpolation.
func ValidateExternalOpenPath(nativePath string) error {
	if err := ValidatePathSafety(nativePath); err != nil {
		return err
	}
	if hasDangerousScheme(nativePath) || strings.HasPrefix(strings.ToLower(nativePath), "file:") {
		return fmt.Errorf("%w: external target must be a filesystem path, not URI %q", ErrUnsafeLink, nativePath)
	}
	if strings.HasPrefix(nativePath, "-") {
		return fmt.Errorf("%w: external target must not start with '-'", ErrUnsafeLink)
	}

	switch workspace.ClassifyPath(nativePath) {
	case workspace.PathWindowsNative, workspace.PathLinux:
		return nil
	case workspace.PathWindowsUNC:
		if wspath.IsWSLUNC(nativePath) {
			return nil
		}
		return fmt.Errorf("%w: non-WSL UNC target %q rejected", ErrUnsafeLink, nativePath)
	default:
		return fmt.Errorf("%w: external target %q must be an absolute path", ErrUnsafeLink, nativePath)
	}
}

// BuildExternalOpenSpec constructs a shell-free external open specification
// for goos (never invoking cmd /c, powershell, sh -c, or bash -c).
func BuildExternalOpenSpec(goos, nativePath string) (ExternalOpenSpec, error) {
	if err := ValidateExternalOpenPath(nativePath); err != nil {
		return ExternalOpenSpec{}, err
	}
	return procutil.BuildOpenSpec(goos, nativePath), nil
}

// OpenWithOSDefault validates nativePath and launches the OS default handler
// using Win32 ShellExecuteW on Windows or direct argv exec on macOS/Linux.
func OpenWithOSDefault(nativePath string) error {
	spec, err := BuildExternalOpenSpec(runtime.GOOS, nativePath)
	if err != nil {
		return err
	}
	return procutil.ExecuteOpen(context.Background(), spec)
}

package preview

import (
	"context"
	"fmt"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/workspace"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

type ExternalOpenSpec = procutil.OpenSpec

// ValidateExternalOpenPath verifies nativePath is a safe absolute path for shell-free OS launch.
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

// BuildExternalOpenSpec constructs a shell-free OS open spec for goos (never cmd/powershell/sh).
func BuildExternalOpenSpec(goos, nativePath string) (ExternalOpenSpec, error) {
	if err := ValidateExternalOpenPath(nativePath); err != nil {
		return ExternalOpenSpec{}, err
	}
	return procutil.BuildOpenSpec(goos, nativePath)
}

// OpenWithOSDefault validates nativePath and launches the OS default handler without a shell.
func OpenWithOSDefault(nativePath string) error {
	spec, err := BuildExternalOpenSpec(runtime.GOOS, nativePath)
	if err != nil {
		return err
	}
	return procutil.ExecuteOpen(context.Background(), spec)
}

func BuildExternalRevealSpec(goos, nativePath string, isDir bool) (ExternalOpenSpec, error) {
	if err := ValidateExternalOpenPath(nativePath); err != nil {
		return ExternalOpenSpec{}, err
	}
	return procutil.BuildRevealSpec(goos, nativePath, isDir)
}

func RevealInFileManager(nativePath string, isDir bool) error {
	spec, err := BuildExternalRevealSpec(runtime.GOOS, nativePath, isDir)
	if err != nil {
		return err
	}
	return procutil.ExecuteOpen(context.Background(), spec)
}

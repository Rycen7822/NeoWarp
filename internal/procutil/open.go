package procutil

import (
	"context"
	"runtime"
)

// OpenSpec describes a shell-free OS invocation used to open a validated
// filesystem path with the system default handler.
type OpenSpec struct {
	Method  string
	Command string
	Args    []string
	Target  string
}

// BuildOpenSpec builds a shell-free OpenSpec for goos (never invoking cmd /c,
// powershell, sh -c, or bash -c). Callers must validate targetPath first.
func BuildOpenSpec(goos, targetPath string) OpenSpec {
	if goos == "" {
		goos = runtime.GOOS
	}
	switch goos {
	case "windows":
		return OpenSpec{
			Method: "ShellExecuteW",
			Target: targetPath,
		}
	case "darwin":
		return OpenSpec{
			Method:  "argv",
			Command: "open",
			Args:    []string{"--", targetPath},
			Target:  targetPath,
		}
	default:
		return OpenSpec{
			Method:  "argv",
			Command: "xdg-open",
			Args:    []string{targetPath},
			Target:  targetPath,
		}
	}
}

// ExecuteOpen launches spec using Win32 ShellExecuteW on Windows or direct argv
// exec on macOS/Linux.
func ExecuteOpen(ctx context.Context, spec OpenSpec) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return executeOpen(ctx, spec)
}

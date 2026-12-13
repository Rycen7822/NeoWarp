package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	envGhosttyVT        = "MYGO_GHOSTTY_VT"
	envConPTYDLL        = "NEOWARP_CONPTY_DLL"
	envAppRoot          = "NEOWARP_ADE_APP_ROOT"
	envActiveVersion    = "NEOWARP_ADE_ACTIVE_VERSION"
	envDataDir          = "NEOWARP_ADE_DATA_DIR"
	portableDataDirName = "data"
)

// LaunchRequest captures the verified target executable, args, and environment.
type LaunchRequest struct {
	Target ResolvedTarget
	Args   []string
	Env    []string
	Detach bool
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Launcher executes the resolved versioned binary.
type Launcher func(req LaunchRequest) (int, error)

type shimDeps struct {
	appRoot       string
	stdin         io.Reader
	stdout        io.Writer
	stderr        io.Writer
	baseEnv       []string
	launcher      Launcher
	drainNotifier DrainNotifier
	hardenDLL     func() error
	setDLLDir     func(string) error
}

func main() {
	_ = HardenProcessDLLSearch()
	exePath, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "neowarp-shim: resolve executable: %v\n", err)
		os.Exit(1)
	}
	deps := shimDeps{
		appRoot:       filepath.Dir(exePath),
		stdin:         os.Stdin,
		stdout:        os.Stdout,
		stderr:        os.Stderr,
		baseEnv:       os.Environ(),
		launcher:      execLauncher,
		drainNotifier: PipeDrainNotifier{},
		hardenDLL:     HardenProcessDLLSearch,
		setDLLDir:     SetSafeDLLDirectory,
	}
	os.Exit(run(os.Args[1:], deps))
}

func run(args []string, deps shimDeps) int {
	if deps.hardenDLL != nil {
		if err := deps.hardenDLL(); err != nil {
			fmt.Fprintf(deps.stderr, "neowarp-shim: harden DLL search path: %v\n", err)
			return 1
		}
	}

	if len(args) > 0 {
		switch {
		case args[0] == "--drain-handoff":
			return runDrainHandoffCmd(args[1:], deps)
		case args[0] == "--shim-switch-version" || strings.HasPrefix(args[0], "--shim-switch-version="):
			return runSwitchVersionCmd(args, deps)
		case args[0] == "--shim-rollback":
			return runRollbackCmd(args[1:], deps)
		case args[0] == "--shim-gc":
			return runGCCmd(args[1:], deps)
		case args[0] == "--shim-info":
			return runInfoCmd(args[1:], deps)
		}
	}

	detach := false
	forwardArgs := args
	if len(forwardArgs) > 0 && forwardArgs[0] == "--shim-detach" {
		detach = true
		forwardArgs = forwardArgs[1:]
	}

	ptr, err := ReadCurrentPointer(deps.appRoot)
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: %v\n", err)
		return 1
	}
	resolved, err := ResolveAndVerify(deps.appRoot, ptr)
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: %v\n", err)
		return 1
	}
	if deps.setDLLDir != nil {
		if err := deps.setDLLDir(resolved.VersionDir); err != nil {
			fmt.Fprintf(deps.stderr, "neowarp-shim: configure DLL directory: %v\n", err)
			return 1
		}
	}

	_, _ = CleanupOldVersions(resolved.AppRoot, ptr.Version, ptr.PreviousVersion)

	childEnv := BuildChildEnv(deps.baseEnv, resolved)
	launcher := deps.launcher
	if launcher == nil {
		launcher = execLauncher
	}
	code, err := launcher(LaunchRequest{
		Target: resolved,
		Args:   forwardArgs,
		Env:    childEnv,
		Detach: detach,
		Stdin:  deps.stdin,
		Stdout: deps.stdout,
		Stderr: deps.stderr,
	})
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: launch %s: %v\n", resolved.TargetExe, err)
		if code == 0 {
			return 1
		}
	}
	return code
}

func runDrainHandoffCmd(args []string, deps shimDeps) int {
	fs := flag.NewFlagSet("neowarp-shim --drain-handoff", flag.ContinueOnError)
	fs.SetOutput(deps.stderr)
	appRoot := fs.String("app-root", deps.appRoot, "NeoWarp ADE install root")
	targetVer := fs.String("target-version", "", "target version being staged")
	pipeName := fs.String("pipe", DefaultDaemonPipeName, "neowarpd IPC pipe path")
	timeout := fs.Duration("timeout", defaultDrainTimeout, "handoff timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	res, err := RunDrainHandoff(DrainHandoffOptions{
		AppRoot:       *appRoot,
		TargetVersion: *targetVer,
		PipeName:      *pipeName,
		Timeout:       *timeout,
	}, deps.drainNotifier)
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: drain-handoff: %v\n", err)
		return 1
	}
	writeJSONLine(deps.stdout, res)
	return 0
}

func runSwitchVersionCmd(args []string, deps shimDeps) int {
	var flagArgs []string
	var versionArg string
	if strings.HasPrefix(args[0], "--shim-switch-version=") {
		versionArg = strings.TrimPrefix(args[0], "--shim-switch-version=")
		flagArgs = args[1:]
	} else if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		versionArg = args[1]
		flagArgs = args[2:]
	} else {
		flagArgs = args[1:]
	}

	fs := flag.NewFlagSet("neowarp-shim --shim-switch-version", flag.ContinueOnError)
	fs.SetOutput(deps.stderr)
	appRoot := fs.String("app-root", deps.appRoot, "NeoWarp ADE install root")
	versionFlag := fs.String("version", versionArg, "version directory to activate")
	exeSHA := fs.String("exe-sha256", "", "optional expected SHA-256 of target exe")
	vtSHA := fs.String("ghostty-sha256", "", "optional expected SHA-256 of ghostty-vt.dll")
	conptySHA := fs.String("conpty-sha256", "", "optional expected SHA-256 of conpty.dll")
	runGC := fs.Bool("gc", false, "clean up unreferenced old version directories")
	if err := fs.Parse(flagArgs); err != nil {
		return 2
	}
	ver := *versionFlag
	if ver == "" && fs.NArg() > 0 {
		ver = fs.Arg(0)
	}
	if ver == "" {
		fmt.Fprintln(deps.stderr, "neowarp-shim: --shim-switch-version requires a version")
		return 2
	}

	ptr, err := SwitchVersion(*appRoot, ver, SwitchOptions{
		TargetExeSHA256: *exeSHA,
		GhosttyVTSHA256: *vtSHA,
		ConPTYDLLSHA256: *conptySHA,
	})
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: switch-version: %v\n", err)
		return 1
	}
	var gcRes *GCResult
	if *runGC {
		r, _ := CleanupOldVersions(*appRoot, ptr.Version, ptr.PreviousVersion)
		gcRes = &r
	}
	writeJSONLine(deps.stdout, struct {
		Pointer CurrentPointer `json:"pointer"`
		GC      *GCResult      `json:"gc,omitempty"`
	}{
		Pointer: ptr,
		GC:      gcRes,
	})
	return 0
}

func runRollbackCmd(args []string, deps shimDeps) int {
	fs := flag.NewFlagSet("neowarp-shim --shim-rollback", flag.ContinueOnError)
	fs.SetOutput(deps.stderr)
	appRoot := fs.String("app-root", deps.appRoot, "NeoWarp ADE install root")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ptr, err := RollbackVersion(*appRoot, nil)
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: rollback: %v\n", err)
		return 1
	}
	writeJSONLine(deps.stdout, ptr)
	return 0
}

func runGCCmd(args []string, deps shimDeps) int {
	fs := flag.NewFlagSet("neowarp-shim --shim-gc", flag.ContinueOnError)
	fs.SetOutput(deps.stderr)
	appRoot := fs.String("app-root", deps.appRoot, "NeoWarp ADE install root")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ptr, err := ReadCurrentPointer(*appRoot)
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: gc read current.json: %v\n", err)
		return 1
	}
	res, err := CleanupOldVersions(*appRoot, ptr.Version, ptr.PreviousVersion)
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: gc: %v\n", err)
		return 1
	}
	writeJSONLine(deps.stdout, res)
	return 0
}

func runInfoCmd(args []string, deps shimDeps) int {
	fs := flag.NewFlagSet("neowarp-shim --shim-info", flag.ContinueOnError)
	fs.SetOutput(deps.stderr)
	appRoot := fs.String("app-root", deps.appRoot, "NeoWarp ADE install root")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ptr, err := ReadCurrentPointer(*appRoot)
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: info: %v\n", err)
		return 1
	}
	resolved, err := ResolveAndVerify(*appRoot, ptr)
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: info verify: %v\n", err)
		return 1
	}
	writeJSONLine(deps.stdout, struct {
		AppRoot         string `json:"app_root"`
		Version         string `json:"version"`
		PreviousVersion string `json:"previous_version,omitempty"`
		VersionDir      string `json:"version_dir"`
		TargetExe       string `json:"target_exe"`
		GhosttyVTPath   string `json:"ghostty_vt_path"`
		ConPTYPath      string `json:"conpty_path,omitempty"`
		Verified        bool   `json:"verified"`
	}{
		AppRoot:         resolved.AppRoot,
		Version:         resolved.Version,
		PreviousVersion: ptr.PreviousVersion,
		VersionDir:      resolved.VersionDir,
		TargetExe:       resolved.TargetExe,
		GhosttyVTPath:   resolved.GhosttyVTPath,
		ConPTYPath:      resolved.ConPTYPath,
		Verified:        true,
	})
	return 0
}

func detectPortableDataDir(appRoot string) string {
	if strings.TrimSpace(appRoot) == "" {
		return ""
	}
	dir, err := evalExistingDir(filepath.Join(appRoot, portableDataDirName))
	if err != nil || !isSubpathStrict(appRoot, dir) {
		return ""
	}
	return dir
}

// BuildChildEnv produces a child environment with verified absolute paths for
// MYGO_GHOSTTY_VT and NEOWARP_CONPTY_DLL strictly inside versions/<ver>/.
// Pre-existing caller values are replaced so untrusted or CWD paths cannot hijack DLLs.
// When a sibling non-symlink data/ directory exists inside appRoot and the caller
// did not set NEOWARP_ADE_DATA_DIR, portable mode is enabled automatically.
func BuildChildEnv(baseEnv []string, resolved ResolvedTarget) []string {
	overrides := map[string]string{
		envGhosttyVT:     resolved.GhosttyVTPath,
		envAppRoot:       resolved.AppRoot,
		envActiveVersion: resolved.Version,
	}
	if resolved.ConPTYPath != "" {
		overrides[envConPTYDLL] = resolved.ConPTYPath
	}

	drop := map[string]struct{}{
		strings.ToUpper(envGhosttyVT):     {},
		strings.ToUpper(envConPTYDLL):     {},
		strings.ToUpper(envAppRoot):       {},
		strings.ToUpper(envActiveVersion): {},
	}

	hasCallerDataDir := false
	out := make([]string, 0, len(baseEnv)+len(overrides)+1)
	for _, entry := range baseEnv {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			out = append(out, entry)
			continue
		}
		key := entry[:eq]
		upperKey := strings.ToUpper(key)
		if _, found := drop[upperKey]; found {
			continue
		}
		if upperKey == strings.ToUpper(envDataDir) {
			if strings.TrimSpace(entry[eq+1:]) == "" {
				continue
			}
			hasCallerDataDir = true
		}
		out = append(out, entry)
	}

	orderedKeys := []string{envGhosttyVT, envConPTYDLL, envAppRoot, envActiveVersion}
	for _, k := range orderedKeys {
		if v, ok := overrides[k]; ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	if !hasCallerDataDir {
		if portableDir := detectPortableDataDir(resolved.AppRoot); portableDir != "" {
			out = append(out, envDataDir+"="+portableDir)
		}
	}
	return out
}

func execLauncher(req LaunchRequest) (int, error) {
	cmd := exec.Command(req.Target.TargetExe, req.Args...)
	cmd.Env = req.Env
	if req.Detach {
		if err := cmd.Start(); err != nil {
			return 1, err
		}
		return 0, nil
	}
	cmd.Stdin = req.Stdin
	cmd.Stdout = req.Stdout
	cmd.Stderr = req.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 1, err
	}
	return 0, nil
}

func writeJSONLine(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

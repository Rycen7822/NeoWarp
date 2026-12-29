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

type LaunchRequest struct {
	Target ResolvedTarget
	Args   []string
	Env    []string
	Detach bool
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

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
	resolved, err := ResolveFastOrVerify(deps.appRoot, ptr)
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

	var extraDataDirs []string
	if dd := extractDataDirFlag(forwardArgs); dd != "" {
		extraDataDirs = append(extraDataDirs, dd)
	}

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
	if curPtr, curErr := ReadCurrentPointer(resolved.AppRoot); curErr == nil {
		if strings.EqualFold(curPtr.Version, ptr.Version) {
			_, _ = cleanupOldVersionsWithDataDirs(
				resolved.AppRoot, extraDataDirs, curPtr.Version, curPtr.PreviousVersion,
			)
		}
	}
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
	dataDir := fs.String("data-dir", "", "optional NeoWarp ADE data directory")
	targetVer := fs.String("target-version", "", "target version being staged")
	pipeName := fs.String("pipe", DefaultDaemonPipeName, "neowarpd IPC pipe path")
	timeout := fs.Duration("timeout", defaultDrainTimeout, "handoff timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	res, err := RunDrainHandoff(DrainHandoffOptions{
		AppRoot:       *appRoot,
		DataDir:       *dataDir,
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
	ptyProtoVer := fs.Int("pty-protocol-version", 0, "optional target PTY protocol version")
	agentProtoVer := fs.Int("agent-protocol-version", 0, "optional target agent protocol version")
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
	if *ptyProtoVer < 0 || *agentProtoVer < 0 {
		fmt.Fprintln(deps.stderr, "neowarp-shim: protocol version flags must be >= 0")
		return 2
	}

	ptr, err := SwitchVersion(*appRoot, ver, SwitchOptions{
		TargetExeSHA256:      *exeSHA,
		GhosttyVTSHA256:      *vtSHA,
		ConPTYDLLSHA256:      *conptySHA,
		PTYProtocolVersion:   *ptyProtoVer,
		AgentProtocolVersion: *agentProtoVer,
	})
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: switch-version: %v\n", err)
		return 1
	}
	PokeUpdateSignal(*appRoot)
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
	dataDir := fs.String("data-dir", "", "optional NeoWarp ADE data directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ptr, err := ReadCurrentPointer(*appRoot)
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: gc read current.json: %v\n", err)
		return 1
	}
	var extraDataDirs []string
	if dd := strings.TrimSpace(*dataDir); dd != "" {
		extraDataDirs = append(extraDataDirs, dd)
	}
	res, err := cleanupOldVersionsWithDataDirs(*appRoot, extraDataDirs, ptr.Version, ptr.PreviousVersion)
	if err != nil {
		fmt.Fprintf(deps.stderr, "neowarp-shim: gc: %v\n", err)
		return 1
	}
	writeJSONLine(deps.stdout, res)
	return 0
}

func extractDataDirFlag(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if arg == "-data-dir" || arg == "--data-dir" {
			if i+1 < len(args) {
				return strings.TrimSpace(args[i+1])
			}
			break
		}
		if strings.HasPrefix(arg, "-data-dir=") {
			return strings.TrimSpace(strings.TrimPrefix(arg, "-data-dir="))
		}
		if strings.HasPrefix(arg, "--data-dir=") {
			return strings.TrimSpace(strings.TrimPrefix(arg, "--data-dir="))
		}
	}
	return ""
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
		AppRoot              string `json:"app_root"`
		Version              string `json:"version"`
		PreviousVersion      string `json:"previous_version,omitempty"`
		VersionDir           string `json:"version_dir"`
		TargetExe            string `json:"target_exe"`
		GhosttyVTPath        string `json:"ghostty_vt_path"`
		ConPTYPath           string `json:"conpty_path,omitempty"`
		PTYProtocolVersion   int    `json:"pty_protocol_version,omitempty"`
		AgentProtocolVersion int    `json:"agent_protocol_version,omitempty"`
		Verified             bool   `json:"verified"`
	}{
		AppRoot:              resolved.AppRoot,
		Version:              resolved.Version,
		PreviousVersion:      ptr.PreviousVersion,
		VersionDir:           resolved.VersionDir,
		TargetExe:            resolved.TargetExe,
		GhosttyVTPath:        resolved.GhosttyVTPath,
		ConPTYPath:           resolved.ConPTYPath,
		PTYProtocolVersion:   ptr.PTYProtocolVersion,
		AgentProtocolVersion: ptr.AgentProtocolVersion,
		Verified:             true,
	})
	return 0
}

func detectPortableDataDir(appRoot string) string {
	if strings.TrimSpace(appRoot) == "" {
		return ""
	}
	realRoot, err := evalExistingPath(appRoot)
	if err != nil {
		return ""
	}
	dir, err := evalExistingDir(filepath.Join(realRoot, portableDataDirName))
	if err != nil || !isSubpathStrict(realRoot, dir) {
		return ""
	}
	return dir
}

// BuildChildEnv overrides managed DLL/version env vars with verified paths inside versions/<ver>/.
// If a non-symlink sibling data/ exists and NEOWARP_ADE_DATA_DIR is unset, it enables portable mode.
func BuildChildEnv(baseEnv []string, resolved ResolvedTarget) []string {
	managed := []struct {
		key string
		val string
	}{
		{envGhosttyVT, resolved.GhosttyVTPath},
		{envConPTYDLL, resolved.ConPTYPath},
		{envAppRoot, resolved.AppRoot},
		{envActiveVersion, resolved.Version},
	}

	hasCallerDataDir := false
	out := make([]string, 0, len(baseEnv)+len(managed)+1)
	for _, entry := range baseEnv {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			out = append(out, entry)
			continue
		}
		key := entry[:eq]
		dropped := false
		for _, m := range managed {
			if strings.EqualFold(key, m.key) {
				dropped = true
				break
			}
		}
		if dropped {
			continue
		}
		if strings.EqualFold(key, envDataDir) {
			if strings.TrimSpace(entry[eq+1:]) == "" {
				continue
			}
			hasCallerDataDir = true
		}
		out = append(out, entry)
	}

	for _, m := range managed {
		if m.val != "" {
			out = append(out, m.key+"="+m.val)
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

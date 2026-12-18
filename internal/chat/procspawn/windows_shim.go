package procspawn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

const (
	disableCmdShimFlag = "NEOWARP_DISABLE_CMD_SHIM_RESOLUTION"
	maxCmdShimBytes    = 64 * 1024
	defaultWinPathExt  = ".COM;.EXE;.BAT;.CMD;.VBS;.VBE;.JS;.JSE;.WSF;.WSH;.MSC"
	// MaxWindowsCmdLineChars is cmd.exe's documented 8,191-character command line ceiling.
	MaxWindowsCmdLineChars = 8191
)

// Sentinel errors returned by Windows command resolution and quoting helpers.
var (
	ErrCmdLineBreak   = errors.New("procspawn: cmd.exe cannot receive an argument containing a line break")
	ErrCmdLineTooLong = errors.New("procspawn: cmd.exe command line exceeds 8191 character limit")
	ErrEmptyProgram   = errors.New("procspawn: program is required")
)

var (
	reUnsafeShimPath = regexp.MustCompile(`[%^&|<>":\r\n]`)
	reCmdActiveChars = regexp.MustCompile(`[^!-~]|[&|<>^%!(),;=]`)
	reNpmProgShim    = regexp.MustCompile(
		`(?i)^@echo off\nGOTO start\n:find_dp0\nSET dp0=%~dp0\nEXIT /b\n:start\nSETLOCAL\nCALL :find_dp0\n` +
			`IF EXIST "(?:%~dp0|%dp0%)\\?node\.exe" \(\n` +
			`SET "_prog=(?:%~dp0|%dp0%)\\?node\.exe"\n` +
			`\) ELSE \(\n` +
			`SET "_prog=node"\n` +
			`(?:SET PATHEXT=%PATHEXT:;\.JS;=;%\n)?` +
			`\)\n` +
			`endLocal & goto #_undefined_# 2>NUL \|\| title %COMSPEC% & ` +
			`(?:set PATHEXT=%PATHEXT:;\.JS;=;% & )?"%_prog%" +"(?:%~dp0|%dp0%)\\?([^"\r\n]+)" +%\*$`,
	)
	reBranchedNodeShim = regexp.MustCompile(
		`(?i)^(?:@SETLOCAL\n)?` +
			`(?:@IF NOT DEFINED NODE_PATH \(\n@SET "NODE_PATH=([^"\r\n]*)"\n\) ELSE \(\n@SET "NODE_PATH=([^"\r\n]*)"\n\)\n)?` +
			`@?IF EXIST "(?:%~dp0|%dp0%)\\?node\.exe" \(\n` +
			`"(?:%~dp0|%dp0%)\\?node\.exe" +"(?:%~dp0|%dp0%)\\?([^"\r\n]+)" +%\*\n` +
			`\) ELSE \(\n` +
			`(?:@?SETLOCAL\n)?@?SET PATHEXT=%PATHEXT:;\.JS;=;%\n` +
			`node +"(?:%~dp0|%dp0%)\\?([^"\r\n]+)" +%\*\n\)$`,
	)
	reNpmDirectShim = regexp.MustCompile(
		`(?i)^@echo off\n(?:GOTO start\n:find_dp0\nSET dp0=%~dp0\nEXIT /b\n:start\nSETLOCAL\nCALL :find_dp0\n)?` +
			`"(?:%~dp0|%dp0%)\\?([^"\r\n]+)" +%\*$`,
	)
	rePnpmDirectShim = regexp.MustCompile(
		`(?i)^(?:@SETLOCAL\n)?@?"(?:%~dp0|%dp0%)\\?([^"\r\n]+)" +%\*$`,
	)
)

// ParsedCmdShim describes a verified npm/pnpm Windows .cmd wrapper target.
type ParsedCmdShim struct {
	Kind           string
	Script         string
	Target         string
	NodePathPrefix string
}

// CmdShimResolution is the resolved direct execution plan for a .cmd shim.
type CmdShimResolution struct {
	Program    string
	PrefixArgs []string
	Env        []string
}

// LaunchSpec configures a cross-platform CLI process launch.
type LaunchSpec struct {
	Program     string
	Args        []string
	Dir         string
	BaseEnv     []string
	EnvOverlay  map[string]string
	EnvToDelete []string
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	JobOpts     procutil.JobStartOptions
}

// ResolvedLaunch holds the final resolved binary, argv, optional Windows
// verbatim CmdLine, working directory, and cleaned environment.
type ResolvedLaunch struct {
	Program         string
	Args            []string
	VerbatimCmdLine string
	Dir             string
	Env             []string
	ViaCmdFallback  bool
}

// ParseWindowsCmdShim parses recognized npm/pnpm .cmd shim bodies into either
// a direct native executable or a node.exe + script launch.
func ParseWindowsCmdShim(contents string) (*ParsedCmdShim, bool) {
	canonical := canonicalizeCmdShim(contents)

	if m := reNpmProgShim.FindStringSubmatch(canonical); len(m) == 2 {
		if isPlainWinRelativePath(m[1]) {
			return &ParsedCmdShim{Kind: "node", Script: m[1]}, true
		}
		return nil, false
	}

	if m := reBranchedNodeShim.FindStringSubmatch(canonical); len(m) == 5 {
		nodePath, nodePathElse, script, scriptElse := m[1], m[2], m[3], m[4]
		if script != scriptElse || !isPlainWinRelativePath(script) {
			return nil, false
		}
		if nodePath == "" && nodePathElse == "" {
			return &ParsedCmdShim{Kind: "node", Script: script}, true
		}
		if strings.ContainsRune(nodePath, '%') || nodePathElse != nodePath+";%NODE_PATH%" {
			return nil, false
		}
		return &ParsedCmdShim{Kind: "node", Script: script, NodePathPrefix: nodePath}, true
	}

	for _, re := range []*regexp.Regexp{reNpmDirectShim, rePnpmDirectShim} {
		if m := re.FindStringSubmatch(canonical); len(m) == 2 {
			if isPlainWinRelativePath(m[1]) {
				return &ParsedCmdShim{Kind: "direct", Target: m[1]}, true
			}
			return nil, false
		}
	}
	return nil, false
}

func canonicalizeCmdShim(contents string) string {
	s := strings.TrimPrefix(contents, "\uFEFF")
	rawLines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return strings.Join(lines, "\n")
}

func isPlainWinRelativePath(p string) bool {
	return p != "" && !reUnsafeShimPath.MatchString(p) && !isWindowsAbsolutePath(p)
}

func isWindowsAbsolutePath(p string) bool {
	if len(p) >= 2 && ((p[0] == '\\' && p[1] == '\\') || (p[0] == '/' && p[1] == '/')) {
		return true
	}
	if len(p) >= 3 && isASCIIAlpha(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return strings.HasPrefix(p, `\`) || strings.HasPrefix(p, "/")
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// ResolveWindowsCmdShim resolves an absolute .cmd/.bat shim file directly to
// its underlying node.exe + script or native .exe/.com without cmd.exe.
func ResolveWindowsCmdShim(program string, env []string) (*CmdShimResolution, bool) {
	return resolveWindowsCmdShim(program, env, defaultIsRegularFile, os.ReadFile)
}

func resolveWindowsCmdShim(
	program string,
	env []string,
	isFile func(string) bool,
	readFile func(string) ([]byte, error),
) (*CmdShimResolution, bool) {
	if v, ok := EnvLookup(env, disableCmdShimFlag, true); ok && strings.TrimSpace(v) != "" {
		return nil, false
	}
	if !isWindowsAbsolutePath(program) {
		return nil, false
	}
	raw, err := readFile(program)
	if err != nil || len(raw) > maxCmdShimBytes {
		return nil, false
	}
	parsed, ok := ParseWindowsCmdShim(string(raw))
	if !ok {
		return nil, false
	}
	dir := winDirname(program)

	if parsed.Kind == "direct" {
		target := winResolve(dir, parsed.Target)
		lower := strings.ToLower(target)
		if !strings.HasSuffix(lower, ".exe") && !strings.HasSuffix(lower, ".com") {
			return nil, false
		}
		if !isFile(target) {
			return nil, false
		}
		return &CmdShimResolution{Program: target}, true
	}

	script := winResolve(dir, parsed.Script)
	if !isFile(script) {
		return nil, false
	}
	nodePath, ok := probeShimNode(dir, env, isFile)
	if !ok {
		return nil, false
	}
	res := &CmdShimResolution{
		Program:    nodePath,
		PrefixArgs: []string{script},
	}
	if parsed.NodePathPrefix != "" {
		existing, _ := EnvLookup(env, "NODE_PATH", true)
		nextNodePath := parsed.NodePathPrefix
		if existing != "" {
			nextNodePath = parsed.NodePathPrefix + ";" + existing
		}
		res.Env = OverlayEnv(env, map[string]string{"NODE_PATH": nextNodePath}, nil, true)
	}
	return res, true
}

func probeShimNode(dir string, env []string, isFile func(string) bool) (string, bool) {
	sibling := winJoin(dir, "node.exe")
	if isFile(sibling) {
		return sibling, true
	}
	pathVal, _ := EnvLookup(env, "PATH", true)
	pathExtVal, ok := EnvLookup(env, "PATHEXT", true)
	if !ok || strings.TrimSpace(pathExtVal) == "" {
		pathExtVal = defaultWinPathExt
	}
	var exts []string
	for _, ext := range strings.Split(pathExtVal, ";") {
		e := strings.ToLower(strings.TrimSpace(ext))
		if strings.HasPrefix(e, ".") {
			exts = append(exts, e)
		}
	}
	for _, entry := range strings.Split(pathVal, ";") {
		trimmed := strings.Trim(strings.TrimSpace(entry), `"`)
		if trimmed == "" || !isWindowsAbsolutePath(trimmed) {
			continue
		}
		for _, ext := range exts {
			cand := winJoin(trimmed, "node"+ext)
			if !isFile(cand) {
				continue
			}
			if ext == ".exe" {
				return cand, true
			}
			return "", false
		}
	}
	return "", false
}

// IsCmdInterpretedProgram reports whether program ends with .cmd or .bat.
func IsCmdInterpretedProgram(program string) bool {
	lower := strings.ToLower(program)
	return strings.HasSuffix(lower, ".cmd") || strings.HasSuffix(lower, ".bat")
}

// IsBareWindowsExecutable reports whether program is a bare executable name
// with no path separators, drive prefix, or NUL bytes.
func IsBareWindowsExecutable(program string) bool {
	return program != "" &&
		!strings.ContainsAny(program, `/\:`) &&
		!strings.ContainsRune(program, '\x00')
}

// ResolveWindowsPathExecutable resolves a bare Windows command strictly from
// absolute PATH entries and SystemRoot\System32, never searching CWD.
func ResolveWindowsPathExecutable(program string, env []string) (string, bool) {
	return resolveWindowsPathExecutable(program, env, false, defaultIsRegularFile)
}

// ResolveWindowsCommand resolves a bare Windows command including .cmd/.bat
// shims strictly from absolute PATH entries and SystemRoot\System32.
func ResolveWindowsCommand(program string, env []string) (string, bool) {
	return resolveWindowsPathExecutable(program, env, true, defaultIsRegularFile)
}

func resolveWindowsPathExecutable(
	program string,
	env []string,
	allowCmdShims bool,
	isFile func(string) bool,
) (string, bool) {
	if !IsBareWindowsExecutable(program) {
		return program, true
	}
	lower := strings.ToLower(program)
	var names []string
	if strings.HasSuffix(lower, ".com") || strings.HasSuffix(lower, ".exe") ||
		strings.HasSuffix(lower, ".cmd") || strings.HasSuffix(lower, ".bat") {
		names = []string{program}
	} else if allowCmdShims {
		names = []string{program + ".com", program + ".exe", program + ".cmd", program + ".bat"}
	} else {
		names = []string{program + ".com", program + ".exe"}
	}

	pathVal, _ := EnvLookup(env, "PATH", true)
	for _, rawEntry := range strings.Split(pathVal, ";") {
		trimmed := strings.Trim(strings.TrimSpace(rawEntry), `"`)
		if trimmed == "" || !isWindowsAbsolutePath(trimmed) {
			continue
		}
		for _, name := range names {
			cand := winJoin(trimmed, name)
			if isFile(cand) {
				return cand, true
			}
		}
	}

	sysRoot := windowsSystemRoot(env)
	for _, name := range names {
		cand := winJoin(sysRoot, "System32", name)
		if isFile(cand) {
			return cand, true
		}
	}
	return "", false
}

func windowsSystemRoot(env []string) string {
	if v, ok := EnvLookup(env, "SystemRoot", true); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if v, ok := EnvLookup(env, "WINDIR", true); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return `C:\Windows`
}

// QuoteWindowsArgumentLikeLibuv quotes an argument using MSVC/libuv argv rules.
func QuoteWindowsArgumentLikeLibuv(value string) string {
	if value == "" {
		return `""`
	}
	if !strings.ContainsAny(value, " \t\"") {
		return value
	}
	if !strings.ContainsAny(value, `"\\`) {
		return `"` + value + `"`
	}
	var b strings.Builder
	b.WriteByte('"')
	backslashes := 0
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if ch == '\\' {
			backslashes++
			continue
		}
		if ch == '"' {
			b.WriteString(strings.Repeat(`\`, backslashes*2+1))
			b.WriteByte('"')
		} else {
			b.WriteString(strings.Repeat(`\`, backslashes))
			b.WriteByte(ch)
		}
		backslashes = 0
	}
	b.WriteString(strings.Repeat(`\`, backslashes*2))
	b.WriteByte('"')
	return b.String()
}

// QuoteWindowsCmdArgument quotes an argument for cmd.exe /d /v:off /s /c using
// doubled quotes ("") and percent breaking ("^%") without caret-escaping.
func QuoteWindowsCmdArgument(value string) string {
	quotes := strings.Count(value, `"`)
	if quotes > 0 && quotes%2 == 0 && !reCmdActiveChars.MatchString(value) {
		return QuoteWindowsArgumentLikeLibuv(value)
	}
	return quoteWindowsDoubled(value, true)
}

func quoteWindowsDoubled(value string, escapePercent bool) string {
	needSpecial := strings.ContainsAny(value, `\"`) || (escapePercent && strings.ContainsRune(value, '%'))
	if !needSpecial {
		return `"` + value + `"`
	}
	var b strings.Builder
	b.WriteByte('"')
	backslashes := 0
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if ch == '\\' {
			backslashes++
			continue
		}
		if ch == '"' {
			b.WriteString(strings.Repeat(`\`, backslashes*2))
			b.WriteString(`""`)
			backslashes = 0
			continue
		}
		if escapePercent && ch == '%' {
			b.WriteString(strings.Repeat(`\`, backslashes*2))
			b.WriteString(`"^%"`)
			backslashes = 0
			continue
		}
		b.WriteString(strings.Repeat(`\`, backslashes))
		b.WriteByte(ch)
		backslashes = 0
	}
	b.WriteString(strings.Repeat(`\`, backslashes*2))
	b.WriteByte('"')
	return b.String()
}

// ValidateWindowsCmdArguments rejects CR/LF characters that cmd.exe truncates.
func ValidateWindowsCmdArguments(values []string) error {
	for _, v := range values {
		if strings.ContainsAny(v, "\r\n") {
			return ErrCmdLineBreak
		}
	}
	return nil
}

// BuildWindowsCmdShimCommandLine constructs the /d /v:off /s /c argument tail
// for a cmd.exe fallback launch without caret-escaping.
func BuildWindowsCmdShimCommandLine(program string, args []string) (string, error) {
	all := make([]string, 0, 1+len(args))
	all = append(all, program)
	all = append(all, args...)
	if err := ValidateWindowsCmdArguments(all); err != nil {
		return "", err
	}
	quoted := make([]string, len(all))
	for i, item := range all {
		quoted[i] = QuoteWindowsCmdArgument(item)
	}
	tail := `/d /v:off /s /c "` + strings.Join(quoted, " ") + `"`
	if len(tail) > MaxWindowsCmdLineChars {
		return "", ErrCmdLineTooLong
	}
	return tail, nil
}

// ResolveLaunch prepares a cross-platform launch plan (strict PATH lookup,
// .cmd shim resolution or cmd.exe fallback, sibling Node PATH pairing, and
// case-insensitive Windows environment deduplication).
func ResolveLaunch(spec LaunchSpec, goos string) (ResolvedLaunch, error) {
	return resolveLaunch(spec, goos, defaultIsRegularFile, os.ReadFile)
}

func resolveLaunch(
	spec LaunchSpec,
	goos string,
	isFile func(string) bool,
	readFile func(string) ([]byte, error),
) (ResolvedLaunch, error) {
	program := strings.TrimSpace(spec.Program)
	if program == "" {
		return ResolvedLaunch{}, ErrEmptyProgram
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	ci := goos == "windows"
	baseEnv := spec.BaseEnv
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	env := OverlayEnv(baseEnv, spec.EnvOverlay, spec.EnvToDelete, ci)
	args := append([]string(nil), spec.Args...)

	if goos != "windows" {
		env = withSiblingNodeOnPath(program, env, goos, isFile)
		return ResolvedLaunch{Program: program, Args: args, Dir: spec.Dir, Env: env}, nil
	}

	if IsBareWindowsExecutable(program) {
		if resolved, ok := resolveWindowsPathExecutable(program, env, true, isFile); ok {
			program = resolved
		} else {
			program = winJoin(windowsSystemRoot(env), "System32", program)
		}
	}

	if IsCmdInterpretedProgram(program) {
		if shim, ok := resolveWindowsCmdShim(program, env, isFile, readFile); ok {
			if shim.Env != nil {
				env = shim.Env
			}
			env = withSiblingNodeOnPath(shim.Program, env, goos, isFile)
			fullArgs := make([]string, 0, len(shim.PrefixArgs)+len(args))
			fullArgs = append(fullArgs, shim.PrefixArgs...)
			fullArgs = append(fullArgs, args...)
			return ResolvedLaunch{Program: shim.Program, Args: fullArgs, Dir: spec.Dir, Env: env}, nil
		}
		tail, err := BuildWindowsCmdShimCommandLine(program, args)
		if err != nil {
			return ResolvedLaunch{}, err
		}
		cmdExe := winJoin(windowsSystemRoot(env), "System32", "cmd.exe")
		cmdLine := fmt.Sprintf(`"%s" %s`, cmdExe, tail)
		if len(cmdLine) > MaxWindowsCmdLineChars {
			return ResolvedLaunch{}, ErrCmdLineTooLong
		}
		env = withSiblingNodeOnPath(program, env, goos, isFile)
		return ResolvedLaunch{
			Program:         cmdExe,
			VerbatimCmdLine: cmdLine,
			Dir:             spec.Dir,
			Env:             env,
			ViaCmdFallback:  true,
		}, nil
	}

	env = withSiblingNodeOnPath(program, env, goos, isFile)
	return ResolvedLaunch{Program: program, Args: args, Dir: spec.Dir, Env: env}, nil
}

// StopProcess terminates proc's job tree, waits for exit, and releases its handles.
func StopProcess(proc *procutil.JobProcess) {
	if proc == nil {
		return
	}
	_ = proc.Terminate()
	_ = proc.Wait()
	_ = proc.Close()
}

// PipedProcess pairs a started JobProcess with direct OS stdin/stdout pipes.
type PipedProcess struct {
	Process *procutil.JobProcess
	Stdin   io.WriteCloser
	Stdout  io.ReadCloser
}

// Close closes pipes, terminates the child process tree, and releases the Job.
func (p *PipedProcess) Close() error {
	if p == nil {
		return nil
	}
	if p.Stdin != nil {
		_ = p.Stdin.Close()
	}
	if p.Stdout != nil {
		_ = p.Stdout.Close()
	}
	if p.Process != nil {
		_ = p.Process.Terminate()
		_ = p.Process.Wait()
		return p.Process.Close()
	}
	return nil
}

func buildExecCmd(ctx context.Context, spec LaunchSpec) (*exec.Cmd, error) {
	resolved, err := ResolveLaunch(spec, runtime.GOOS)
	if err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	if ctx != nil {
		cmd = exec.CommandContext(ctx, resolved.Program, resolved.Args...)
	} else {
		cmd = exec.Command(resolved.Program, resolved.Args...)
	}
	if resolved.VerbatimCmdLine != "" {
		applyVerbatimCmdLine(cmd, resolved.VerbatimCmdLine)
	}
	cmd.Dir = resolved.Dir
	cmd.Env = resolved.Env
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	return cmd, nil
}

// Start resolves spec and starts the process inside a procutil Job Object
// (Windows CREATE_NO_WINDOW | CREATE_SUSPENDED; Unix Setpgid).
func Start(ctx context.Context, spec LaunchSpec) (*procutil.JobProcess, error) {
	cmd, err := buildExecCmd(ctx, spec)
	if err != nil {
		return nil, err
	}
	return procutil.StartInJob(cmd, spec.JobOpts)
}

// StartPiped resolves spec, attaches direct OS stdin/stdout pipes, and starts
// the process inside a procutil Job Object.
func StartPiped(ctx context.Context, spec LaunchSpec) (*PipedProcess, error) {
	cmd, err := buildExecCmd(ctx, spec)
	if err != nil {
		return nil, err
	}
	stdinW, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdoutR, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinW.Close()
		return nil, err
	}
	jp, err := procutil.StartInJob(cmd, spec.JobOpts)
	if err != nil {
		_ = stdinW.Close()
		_ = stdoutR.Close()
		return nil, err
	}
	return &PipedProcess{Process: jp, Stdin: stdinW, Stdout: stdoutR}, nil
}

func winDirname(p string) string {
	slash := strings.ReplaceAll(p, "/", `\`)
	slash = strings.TrimRight(slash, `\`)
	idx := strings.LastIndexByte(slash, '\\')
	if idx < 0 {
		return "."
	}
	if idx == 2 && isASCIIAlpha(slash[0]) && slash[1] == ':' {
		return slash[:3]
	}
	return slash[:idx]
}

func winJoin(parts ...string) string {
	var clean []string
	for _, p := range parts {
		if p == "" {
			continue
		}
		s := strings.ReplaceAll(p, "/", `\`)
		if len(clean) == 0 {
			clean = append(clean, strings.TrimRight(s, `\`))
		} else {
			clean = append(clean, strings.Trim(s, `\`))
		}
	}
	return strings.Join(clean, `\`)
}

func winResolve(baseDir, rel string) string {
	combined := winJoin(baseDir, rel)
	if len(combined) >= 2 && isASCIIAlpha(combined[0]) && combined[1] == ':' {
		drive := combined[:2]
		rest := strings.ReplaceAll(combined[2:], `\`, "/")
		cleaned := filepath.ToSlash(filepath.Clean(rest))
		if !strings.HasPrefix(cleaned, "/") {
			cleaned = "/" + cleaned
		}
		return drive + strings.ReplaceAll(cleaned, "/", `\`)
	}
	return combined
}

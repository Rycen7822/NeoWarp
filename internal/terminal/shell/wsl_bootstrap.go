package shell

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

const (
	// CanonicalTTYLimitLinux is the canonical TTY line buffer size on Linux/WSL
	// including the trailing carriage return (\r).
	CanonicalTTYLimitLinux = 4096
	// CanonicalTTYLimitDarwin is the canonical TTY line buffer size on macOS
	// including the trailing carriage return (\r).
	CanonicalTTYLimitDarwin = 1024

	DefaultWSLBinary = "wsl.exe"
)

// FallbackReason explains why direct local-file WSL zsh sourcing fell back to
// the short unset/streamed init path.
type FallbackReason string

const (
	FallbackNone              FallbackReason = ""
	FallbackScriptMissing     FallbackReason = "script_missing"
	FallbackLineLimitExceeded FallbackReason = "line_limit_exceeded"
)

// WSLENVEntry describes one host-to-WSL environment forwarding entry.
type WSLENVEntry struct {
	Name  string
	Flags string // Combined single-slash flag letters from {p, l, u, w}, e.g. "pu" or "u".
}

// BuildWSLENV constructs a WSLENV string using single-slash combined flags
// (e.g. "NEOWARP_INITIAL_CWD/pu"), omits entries whose host variables are unset
// in hostEnv when hostEnv != nil, and preserves any inherited WSLENV entries.
func BuildWSLENV(entries []WSLENVEntry, hostEnv map[string]string, inherited string) (string, error) {
	seen := make(map[string]struct{}, len(entries))
	parts := make([]string, 0, len(entries)+4)

	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" || strings.ContainsAny(name, "=:/\r\n\x00") {
			return "", fmt.Errorf("shell: invalid WSLENV variable name %q", entry.Name)
		}
		key := strings.ToUpper(name)
		if hostEnv != nil {
			val, ok := lookupEnvCaseInsensitive(hostEnv, name)
			if !ok || val == "" {
				seen[key] = struct{}{}
				continue
			}
		}
		flags, err := normalizeWSLENVFlags(entry.Flags)
		if err != nil {
			return "", fmt.Errorf("shell: invalid WSLENV flags for %q: %w", name, err)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if flags == "" {
			parts = append(parts, name)
		} else {
			parts = append(parts, name+"/"+flags)
		}
	}

	if inherited != "" {
		for _, raw := range strings.Split(inherited, ":") {
			item := strings.TrimSpace(raw)
			if item == "" {
				continue
			}
			varName := item
			rawFlags := ""
			if slash := strings.IndexByte(item, '/'); slash >= 0 {
				varName = strings.TrimSpace(item[:slash])
				rawFlags = strings.ReplaceAll(item[slash+1:], "/", "")
			}
			if varName == "" {
				continue
			}
			key := strings.ToUpper(varName)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			if rawFlags != "" {
				if normFlags, err := normalizeWSLENVFlags(rawFlags); err == nil {
					if normFlags == "" {
						item = varName
					} else {
						item = varName + "/" + normFlags
					}
				}
			}
			parts = append(parts, item)
		}
	}

	return strings.Join(parts, ":"), nil
}

func lookupEnvCaseInsensitive(m map[string]string, name string) (string, bool) {
	if v, ok := m[name]; ok {
		return v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

func normalizeWSLENVFlags(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", nil
	}
	if strings.Contains(cleaned, "/") {
		return "", fmt.Errorf("flags %q must not contain '/' (use combined single-slash flags like \"pu\")", raw)
	}
	const validFlags = "pluw"
	var seen [len(validFlags)]bool
	var out strings.Builder
	for i := 0; i < len(cleaned); i++ {
		idx := strings.IndexByte(validFlags, cleaned[i])
		if idx < 0 {
			return "", fmt.Errorf("unsupported WSLENV flag %q in %q", cleaned[i], raw)
		}
		if !seen[idx] {
			seen[idx] = true
			out.WriteByte(cleaned[i])
		}
	}
	return out.String(), nil
}

// ZshInitPayload holds the single-line canonical TTY init input prepared for
// WSL/local zsh fast startup.
type ZshInitPayload struct {
	// Command is the escaped single-line command without the trailing CR.
	Command string
	// WireBytes is the exact byte slice written to the PTY including trailing '\r'.
	WireBytes []byte
	// EscapedBytesWithCR is len(WireBytes) == len(Command)+1.
	EscapedBytesWithCR int
	// LineLimit is the active canonical TTY byte limit (4096 WSL/Linux, 1024 macOS).
	LineLimit int
	// BootstrapPathWSL is the converted Linux path to the staged script when direct source is used.
	BootstrapPathWSL string
	// UsedFallback is true when direct local-file sourcing could not be used.
	UsedFallback   bool
	FallbackReason FallbackReason
}

// WSLCommandPlan is the complete launch plan produced by WSLBootstrapBuilder.
type WSLCommandPlan struct {
	// Argv is the single wsl.exe invocation merging --distribution, --cd, and
	// default shell detection (or explicit shell execution).
	Argv []string
	// Env contains the merged environment variables including formatted WSLENV.
	Env    []string
	WSLENV string
	// EarlyPromptState is the initial OSC 7 + OSC 133;A sequence for immediate
	// directory and startup-state visibility.
	EarlyPromptState string
	// ZshInit holds the canonical-TTY-bounded zsh init payload when shell
	// integration is enabled for zsh or auto-detected WSL shells.
	ZshInit *ZshInitPayload
}

// WSLBootstrapBuilder builds single-command WSL launches and fast-startup zsh
// init payloads.
type WSLBootstrapBuilder struct {
	// WSLBinary overrides the wsl executable path (defaults to "wsl.exe").
	WSLBinary string
	// StagedDir is the host directory containing pre-staged bootstrap scripts.
	StagedDir string
	// TargetOS selects the canonical TTY limit ("darwin" -> 1024, otherwise -> 4096).
	TargetOS string
	// CanonicalTTYLimit overrides the platform limit when > 0.
	CanonicalTTYLimit int
	// StatFunc checks staged script existence (defaults to os.Stat).
	StatFunc func(string) (os.FileInfo, error)
	// InitScriptOverride optionally overrides the embedded wsl_zsh_init.sh source (for testing).
	InitScriptOverride string
}

// NewWSLBootstrapBuilder creates a builder targeting WSL/Linux defaults.
func NewWSLBootstrapBuilder(stagedDir string) *WSLBootstrapBuilder {
	return &WSLBootstrapBuilder{
		WSLBinary: DefaultWSLBinary,
		StagedDir: stagedDir,
		TargetOS:  "linux",
		StatFunc:  os.Stat,
	}
}

// CanonicalLineLimit returns the effective canonical TTY byte limit (including CR).
func (b *WSLBootstrapBuilder) CanonicalLineLimit() int {
	if b.CanonicalTTYLimit > 0 {
		return b.CanonicalTTYLimit
	}
	target := b.TargetOS
	if target == "" {
		target = runtime.GOOS
	}
	if strings.EqualFold(target, "darwin") {
		return CanonicalTTYLimitDarwin
	}
	return CanonicalTTYLimitLinux
}

// EarlyPromptState returns an OSC 7 + OSC 133;A initial prompt state sequence
// so the terminal can show the initial working directory during shell startup.
func (b *WSLBootstrapBuilder) EarlyPromptState(host, cwd string) string {
	dir := cwd
	if dir == "" {
		dir = "/"
	} else {
		dir = ConvertWindowsPathToWSL(dir)
	}
	return "\x1b]7;" + EncodeOSC7URI(host, dir) + "\x07\x1b]133;A;neowarp_init=1\x07"
}

// BuildZshInitInput constructs the canonical-TTY-bounded single-line init
// command for WSL zsh fast-startup. It checks whether the staged script file
// exists and whether escaped bytes + trailing CR (\r) fit within the platform
// canonical TTY limit (4096 WSL/Linux, 1024 macOS), falling back cleanly to
// ` unset _neowarp_bootstrap_path;<init>` otherwise.
func (b *WSLBootstrapBuilder) BuildZshInitInput(stagedScriptPath string) (ZshInitPayload, error) {
	rawInit := b.InitScriptOverride
	if rawInit == "" {
		data, err := WSLZshInitScript()
		if err != nil {
			return ZshInitPayload{}, err
		}
		rawInit = string(data)
	}
	initCmd := FlattenShellScript(rawInit)
	limit := b.CanonicalLineLimit()

	buildPayload := func(cmd, wslPath string, reason FallbackReason) ZshInitPayload {
		wire := make([]byte, len(cmd)+1)
		copy(wire, cmd)
		wire[len(cmd)] = '\r'
		return ZshInitPayload{
			Command:            cmd,
			WireBytes:          wire,
			EscapedBytesWithCR: len(wire),
			LineLimit:          limit,
			BootstrapPathWSL:   wslPath,
			UsedFallback:       reason != FallbackNone,
			FallbackReason:     reason,
		}
	}
	fallbackPayload := func(reason FallbackReason) ZshInitPayload {
		return buildPayload(" unset _neowarp_bootstrap_path;"+initCmd, "", reason)
	}

	if strings.TrimSpace(stagedScriptPath) == "" {
		return fallbackPayload(FallbackScriptMissing), nil
	}
	if strings.IndexByte(stagedScriptPath, 0) >= 0 {
		return ZshInitPayload{}, ErrContainsNUL
	}
	if !regularFileExists(b.StatFunc, stagedScriptPath) {
		return fallbackPayload(FallbackScriptMissing), nil
	}

	wslPath := ConvertWindowsPathToWSL(stagedScriptPath)
	escapedPath, err := EscapeSingleQuotedPOSIX(wslPath)
	if err != nil {
		return ZshInitPayload{}, err
	}

	prefix := " _neowarp_bootstrap_path='" + escapedPath + "';"
	if len(prefix)+len(initCmd)+1 > limit {
		return fallbackPayload(FallbackLineLimitExceeded), nil
	}

	return buildPayload(prefix+initCmd, wslPath, FallbackNone), nil
}

// BuildCommand builds a single wsl.exe launch command combining distribution
// selection, --cd <dir> (or --cd ~), default shell detection, early-directory
// OSC 7/133 emission, safe single-quote escaping, and proper single-slash WSLENV.
func (b *WSLBootstrapBuilder) BuildCommand(spec terminal.SessionLaunchSpec) (WSLCommandPlan, error) {
	if strings.IndexByte(spec.WSLDistro, 0) >= 0 || strings.IndexByte(spec.CWD, 0) >= 0 {
		return WSLCommandPlan{}, ErrContainsNUL
	}
	if strings.HasPrefix(spec.WSLDistro, "-") {
		return WSLCommandPlan{}, fmt.Errorf("shell: invalid WSL distro name %q", spec.WSLDistro)
	}
	if spec.Shell != terminal.ShellUnknown && !spec.Shell.Valid() {
		return WSLCommandPlan{}, fmt.Errorf("shell: unsupported shell kind %q", spec.Shell)
	}
	if spec.Shell == terminal.ShellPwsh || spec.Shell == terminal.ShellCmd {
		return WSLCommandPlan{}, fmt.Errorf("shell: %q is not a supported WSL shell", spec.Shell)
	}

	wslBin := b.WSLBinary
	if wslBin == "" {
		wslBin = DefaultWSLBinary
	}
	if strings.IndexByte(wslBin, 0) >= 0 {
		return WSLCommandPlan{}, ErrContainsNUL
	}

	argv := make([]string, 0, 16)
	argv = append(argv, wslBin)
	if spec.WSLDistro != "" {
		argv = append(argv, "--distribution", spec.WSLDistro)
	}

	cdTarget := "~"
	if strings.TrimSpace(spec.CWD) != "" {
		cdTarget = ConvertWindowsPathToWSL(spec.CWD)
	}
	argv = append(argv, "--cd", cdTarget, "--shell-type", "standard")

	staged := ResolveStagedScripts(b.StagedDir)
	bashWSLPath := b.resolveExistingWSLPath(staged.Bash)
	zshWSLPath := b.resolveExistingWSLPath(staged.Zsh)
	fishWSLPath := b.resolveExistingWSLPath(staged.Fish)

	var zshInit *ZshInitPayload
	if spec.ShellIntegration && (spec.Shell == terminal.ShellUnknown || spec.Shell == terminal.ShellZsh) {
		payload, err := b.BuildZshInitInput(staged.Zsh)
		if err != nil {
			return WSLCommandPlan{}, err
		}
		zshInit = &payload
	}

	launcherScript, scriptArgs, err := buildWSLLauncherScript(
		spec.Shell,
		spec.ShellIntegration,
		bashWSLPath,
		zshWSLPath,
		fishWSLPath,
	)
	if err != nil {
		return WSLCommandPlan{}, err
	}

	argv = append(argv, "--exec", "/bin/sh", "-c", launcherScript, "neowarp")
	argv = append(argv, scriptArgs...)

	mergedEnv, wslenv, err := buildWSLEnvSlice(spec)
	if err != nil {
		return WSLCommandPlan{}, err
	}

	hostLabel := spec.WSLDistro
	if hostLabel == "" {
		hostLabel = "wsl"
	}
	earlyDir := spec.CWD
	if earlyDir == "" {
		earlyDir = "/"
	}

	return WSLCommandPlan{
		Argv:             argv,
		Env:              mergedEnv,
		WSLENV:           wslenv,
		EarlyPromptState: b.EarlyPromptState(hostLabel, earlyDir),
		ZshInit:          zshInit,
	}, nil
}

func (b *WSLBootstrapBuilder) resolveExistingWSLPath(hostPath string) string {
	if !regularFileExists(b.StatFunc, hostPath) {
		return ""
	}
	return ConvertWindowsPathToWSL(hostPath)
}

func buildWSLLauncherScript(
	explicitShell terminal.ShellKind,
	shellIntegration bool,
	bashScriptWSL, zshScriptWSL, fishScriptWSL string,
) (string, []string, error) {
	if !shellIntegration {
		bashScriptWSL, zshScriptWSL, fishScriptWSL = "", "", ""
	}

	for _, p := range []string{bashScriptWSL, zshScriptWSL, fishScriptWSL} {
		if strings.IndexByte(p, 0) >= 0 {
			return "", nil, ErrContainsNUL
		}
	}

	script := strings.Join([]string{
		`_nw_host=$(command -p hostname 2>/dev/null || command -p uname -n 2>/dev/null || printf 'localhost')`,
		`_nw_pwd=${PWD:-/}`,
		`if [ "${NEOWARP_INPUT_MODE:-}" = "warp" ]; then printf '\033[?25l'; fi`,
		`printf '\033]7;file://%s%s\007\033]133;A;neowarp_init=1\007' "$_nw_host" "$_nw_pwd"`,
		`if [ -n "$1" ]; then _nw_sel=$(command -v "$1" 2>/dev/null || printf '%s' "$1"); else`,
		`  _nw_sel=$(${SHELL:-/bin/sh} -c 'printenv SHELL' </dev/null 2>/dev/null || true)`,
		`  _nw_sel=${_nw_sel%%'
'*}`,
		`  [ -x "$_nw_sel" ] || _nw_sel=${SHELL:-/bin/sh}`,
		`fi`,
		`[ -x "$_nw_sel" ] || _nw_sel=/bin/sh`,
		`case "$_nw_sel" in`,
		`  *zsh*)`,
		`    if [ -n "$3" ] && [ -r "$3" ]; then`,
		`      _nw_zd="${XDG_RUNTIME_DIR:-/tmp}/neowarp-zdotdir-$(id -u)"`,
		`      if mkdir -p "$_nw_zd" 2>/dev/null && chmod 700 "$_nw_zd" 2>/dev/null; then`,
		`        _nw_p="$$"`,
		`        printf '%s\n' \`,
		`          'if [[ -n "${NEOWARP_ORIG_ZDOTDIR:-}" ]]; then ZDOTDIR="$NEOWARP_ORIG_ZDOTDIR"; else unset ZDOTDIR; fi' \`,
		`          'if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then typeset -g POWERLEVEL9K_INSTANT_PROMPT=off; fi' \`,
		`          'if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then typeset -g POWERLEVEL9K_DISABLE_INSTANT_PROMPT=true; fi' \`,
		`          '[[ -r "${ZDOTDIR:-$HOME}/.zshenv" ]] && source "${ZDOTDIR:-$HOME}/.zshenv"' \`,
		`          'NEOWARP_ORIG_ZDOTDIR="${ZDOTDIR:-}"' \`,
		`          '[[ -n "${NEOWARP_WRAP_ZDOTDIR:-}" ]] && ZDOTDIR="$NEOWARP_WRAP_ZDOTDIR"' \`,
		`          > "$_nw_zd/.zshenv.tmp.$_nw_p" && mv -f "$_nw_zd/.zshenv.tmp.$_nw_p" "$_nw_zd/.zshenv"`,
		`        printf '%s\n' \`,
		`          'if [[ -n "${NEOWARP_ORIG_ZDOTDIR:-}" ]]; then ZDOTDIR="$NEOWARP_ORIG_ZDOTDIR"; else unset ZDOTDIR; fi' \`,
		`          '[[ -r "${ZDOTDIR:-$HOME}/.zprofile" ]] && source "${ZDOTDIR:-$HOME}/.zprofile"' \`,
		`          '[[ -n "${NEOWARP_WRAP_ZDOTDIR:-}" ]] && ZDOTDIR="$NEOWARP_WRAP_ZDOTDIR"' \`,
		`          > "$_nw_zd/.zprofile.tmp.$_nw_p" && mv -f "$_nw_zd/.zprofile.tmp.$_nw_p" "$_nw_zd/.zprofile"`,
		`        printf '%s\n' \`,
		`          'if [[ -n "${NEOWARP_ORIG_ZDOTDIR:-}" ]]; then ZDOTDIR="$NEOWARP_ORIG_ZDOTDIR"; else unset ZDOTDIR; fi' \`,
		`          'unset NEOWARP_WRAP_ZDOTDIR NEOWARP_ORIG_ZDOTDIR' \`,
		`          'if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then typeset -g POWERLEVEL9K_INSTANT_PROMPT=off; fi' \`,
		`          'if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then typeset -g POWERLEVEL9K_DISABLE_INSTANT_PROMPT=true; fi' \`,
		`          '[[ -r "${ZDOTDIR:-$HOME}/.zshrc" ]] && source "${ZDOTDIR:-$HOME}/.zshrc"' \`,
		`          '[[ -n "${NEOWARP_ZSH_INIT:-}" && -r "$NEOWARP_ZSH_INIT" ]] && source "$NEOWARP_ZSH_INIT"' \`,
		`          'unset NEOWARP_ZSH_INIT' \`,
		`          > "$_nw_zd/.zshrc.tmp.$_nw_p" && mv -f "$_nw_zd/.zshrc.tmp.$_nw_p" "$_nw_zd/.zshrc"`,
		`        NEOWARP_ORIG_ZDOTDIR="${ZDOTDIR:-}" NEOWARP_WRAP_ZDOTDIR="$_nw_zd" NEOWARP_ZSH_INIT="$3" ` +
			`ZDOTDIR="$_nw_zd" exec "$_nw_sel" -l -g`,
		`      fi`,
		`    fi`,
		`    exec "$_nw_sel" -l -g`,
		`    ;;`,
		`  *bash*)`,
		`    if [ -n "$2" ] && [ -r "$2" ]; then`,
		`      NEOWARP_BASH_INIT="$2" exec "$_nw_sel" -c ` +
			`'exec "$1" --rcfile <(printf "%s\n" ` +
			`"[ -r /etc/bash.bashrc ] && . /etc/bash.bashrc" ` +
			`"[ -r \"\$HOME/.bashrc\" ] && . \"\$HOME/.bashrc\"" ` +
			`"[ -r \"\$NEOWARP_BASH_INIT\" ] && . \"\$NEOWARP_BASH_INIT\"") -i' bash "$_nw_sel"`,
		`    fi`,
		`    exec "$_nw_sel" -l`,
		`    ;;`,
		`  *fish*)`,
		`    if [ -n "$4" ] && [ -r "$4" ]; then`,
		`      NEOWARP_FISH_INIT="$4" exec "$_nw_sel" --login --init-command ` +
			`'if test -n "$NEOWARP_FISH_INIT" -a -r "$NEOWARP_FISH_INIT"; source "$NEOWARP_FISH_INIT"; end'`,
		`    fi`,
		`    exec "$_nw_sel" --login`,
		`    ;;`,
		`  *) exec "$_nw_sel" ;;`,
		`esac`,
	}, "\n")

	explicit := ""
	if explicitShell != terminal.ShellUnknown {
		explicit = string(explicitShell)
	}
	return script, []string{explicit, bashScriptWSL, zshScriptWSL, fishScriptWSL}, nil
}

func buildWSLEnvSlice(spec terminal.SessionLaunchSpec) ([]string, string, error) {
	envMap := make(map[string]string, len(spec.Env)+4)
	order := make([]string, 0, len(spec.Env)+4)
	var inheritedWSLENV string

	setEnv := func(k, v string) {
		for _, existing := range order {
			if strings.EqualFold(existing, k) {
				envMap[existing] = v
				return
			}
		}
		order = append(order, k)
		envMap[k] = v
	}

	for _, kv := range spec.Env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		k, v := kv[:eq], kv[eq+1:]
		if strings.EqualFold(k, "WSLENV") {
			if inheritedWSLENV != "" && v != "" {
				inheritedWSLENV += ":" + v
			} else if v != "" {
				inheritedWSLENV = v
			}
			continue
		}
		setEnv(k, v)
	}

	if _, ok := lookupEnvCaseInsensitive(envMap, "TERM"); !ok {
		setEnv("TERM", "xterm-256color")
	}
	if _, ok := lookupEnvCaseInsensitive(envMap, "TERM_PROGRAM"); !ok {
		setEnv("TERM_PROGRAM", "NeoWarp")
	}
	if spec.SessionID != "" {
		setEnv("NEOWARP_SESSION_ID", spec.SessionID)
	}
	if strings.TrimSpace(spec.CWD) != "" {
		setEnv("NEOWARP_INITIAL_CWD", spec.CWD)
	}

	entries := []WSLENVEntry{
		{Name: "TERM_PROGRAM", Flags: "u"},
		{Name: "NEOWARP_SESSION_ID", Flags: "u"},
	}
	if _, ok := lookupEnvCaseInsensitive(envMap, "NEOWARP_INPUT_MODE"); ok {
		entries = append(entries, WSLENVEntry{Name: "NEOWARP_INPUT_MODE", Flags: "u"})
	}
	if strings.TrimSpace(spec.CWD) != "" {
		// Windows paths need path translation (/p) + Win32->WSL direction (/u): single-slash /pu.
		if isWindowsHostPath(spec.CWD) {
			entries = append(entries, WSLENVEntry{Name: "NEOWARP_INITIAL_CWD", Flags: "pu"})
		} else {
			entries = append(entries, WSLENVEntry{Name: "NEOWARP_INITIAL_CWD", Flags: "u"})
		}
	}

	wslenv, err := BuildWSLENV(entries, envMap, inheritedWSLENV)
	if err != nil {
		return nil, "", err
	}
	if wslenv != "" {
		setEnv("WSLENV", wslenv)
	}

	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+envMap[k])
	}
	return out, wslenv, nil
}

func isWindowsHostPath(p string) bool {
	if strings.HasPrefix(p, `\\`) {
		return true
	}
	return len(p) >= 2 && isASCIILetter(p[0]) && p[1] == ':'
}

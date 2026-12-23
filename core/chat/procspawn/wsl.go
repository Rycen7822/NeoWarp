package procspawn

import (
	"errors"
	"sort"
	"strings"
)

// MaxWSLCommandLineChars is the safe Windows command-line budget before
// spilling a WSL script payload onto stdin.
const MaxWSLCommandLineChars = 30000

const (
	wslStripWindowsMountPathScript = `lp=$(exec 2>/dev/null; for f in /etc/profile "$HOME/.profile"; do ` +
		`[ -r "$f" ] && . "$f" >/dev/null 2>&1; done; printf '%s' "$PATH"); ` +
		`p=; r="${lp:-$PATH}:"; while [ -n "$r" ]; do d=${r%%:*}; r=${r#*:}; ` +
		`case "$d" in ""|/mnt/[A-Za-z]|/mnt/[A-Za-z]/*) ;; *) p="${p:+$p:}$d" ;; esac; done; ` +
		`if [ -n "${NEOWARP_PATH_PREPEND:-}" ]; then p="${NEOWARP_PATH_PREPEND}${p:+:$p}"; unset NEOWARP_PATH_PREPEND; fi; ` +
		`PATH="$p"; export PATH; exec "$@"`
	wslStripWindowsMountPathWithCWDScript = `cd "$1" || exit $?; shift; ` + wslStripWindowsMountPathScript
)

var (
	ErrInvalidWSLCWD         = errors.New("procspawn: WSL cwd must be a guest POSIX path starting with /")
	ErrInvalidWSLProgram     = errors.New("procspawn: WSL program must be a single binary without shell metacharacters")
	ErrWSLScriptStdinOverlap = errors.New("procspawn: WSL script exceeds argv budget and cannot share stdin with input")
)

type WSLSpec struct {
	Distro             string
	User               string
	GuestCWD           string
	Program            string
	Script             string
	Shell              string
	Args               []string
	Env                map[string]string
	Input              string
	StripWindowsMounts bool
}

type PreparedWSL struct {
	Program string
	Args    []string
	HostDir string
	HostEnv []string
	Stdin   string
	Spilled bool
}

// PrepareWSLCommand builds a wsl.exe launch with WSL_UTF8=1, stripped WSLENV,
// host Dir=SystemRoot, guest cd via sh -c, and 30,000-char stdin spillover.
func PrepareWSLCommand(spec WSLSpec, hostEnv []string) (PreparedWSL, error) {
	if spec.GuestCWD != "" && !strings.HasPrefix(spec.GuestCWD, "/") {
		return PreparedWSL{}, ErrInvalidWSLCWD
	}
	if spec.Script == "" {
		if err := validateWSLProgram(spec.Program); err != nil {
			return PreparedWSL{}, err
		}
	} else if spec.Shell != "" {
		if err := validateWSLProgram(spec.Shell); err != nil {
			return PreparedWSL{}, err
		}
	}

	wslExe := winJoin(windowsSystemRoot(hostEnv), "System32", "wsl.exe")
	argvForm := buildWSLGuestArgv(spec, false)
	fullArgs := buildWSLExecArgs(spec.Distro, spec.User, argvForm)
	spilled := false
	stdin := spec.Input

	if spec.Script != "" && estimateCommandLineLen(wslExe, fullArgs) > MaxWSLCommandLineChars {
		if spec.Input != "" {
			return PreparedWSL{}, ErrWSLScriptStdinOverlap
		}
		spilled = true
		stdin = spec.Script
		argvForm = buildWSLGuestArgv(spec, true)
		fullArgs = buildWSLExecArgs(spec.Distro, spec.User, argvForm)
	}

	return PreparedWSL{
		Program: wslExe,
		Args:    fullArgs,
		HostDir: windowsSystemRoot(hostEnv),
		HostEnv: buildWSLHostEnv(hostEnv, spec.Env),
		Stdin:   stdin,
		Spilled: spilled,
	}, nil
}

// FilterWSLPathExcludingWindowsMounts strips /mnt/<drive> Windows mount entries
// from a Linux PATH so WSL CLI detection never resolves host Windows binaries.
func FilterWSLPathExcludingWindowsMounts(pathVal string) string {
	if pathVal == "" {
		return ""
	}
	var kept []string
	for _, entry := range strings.Split(pathVal, ":") {
		if entry == "" || isWSLWindowsMountPath(entry) {
			continue
		}
		kept = append(kept, entry)
	}
	return strings.Join(kept, ":")
}

func isWSLWindowsMountPath(p string) bool {
	if !strings.HasPrefix(p, "/mnt/") || len(p) < 6 {
		return false
	}
	drive := p[5]
	if !isASCIIAlpha(drive) {
		return false
	}
	return len(p) == 6 || p[6] == '/'
}

func validateWSLProgram(program string) error {
	trimmed := strings.TrimSpace(program)
	if trimmed == "" || strings.HasPrefix(trimmed, "-") || strings.ContainsAny(trimmed, ";&|<>$`\r\n=") {
		return ErrInvalidWSLProgram
	}
	if len(strings.Fields(trimmed)) != 1 {
		return ErrInvalidWSLProgram
	}
	return nil
}

func buildWSLGuestArgv(spec WSLSpec, viaStdin bool) []string {
	var cmd []string
	if spec.Script == "" {
		cmd = make([]string, 0, 1+len(spec.Args))
		cmd = append(cmd, spec.Program)
		cmd = append(cmd, spec.Args...)
	} else {
		shell := spec.Shell
		if shell == "" {
			shell = "sh"
		}
		if viaStdin {
			cmd = append([]string{shell, "-s", "--"}, spec.Args...)
		} else {
			cmd = append([]string{shell, "-c", spec.Script, "--"}, spec.Args...)
		}
	}
	if spec.StripWindowsMounts {
		if spec.GuestCWD != "" {
			out := make([]string, 0, 5+len(cmd))
			out = append(out, "sh", "-c", wslStripWindowsMountPathWithCWDScript, "neowarp-wsl", spec.GuestCWD)
			return append(out, cmd...)
		}
		out := make([]string, 0, 4+len(cmd))
		out = append(out, "sh", "-c", wslStripWindowsMountPathScript, "neowarp-wsl")
		return append(out, cmd...)
	}
	if spec.GuestCWD == "" {
		return cmd
	}
	out := make([]string, 0, 5+len(cmd))
	out = append(out, "sh", "-c", `cd "$1" && shift && exec "$@"`, "neowarp-wsl", spec.GuestCWD)
	out = append(out, cmd...)
	return out
}

func buildWSLExecArgs(distro, user string, guestArgv []string) []string {
	var args []string
	if strings.TrimSpace(distro) != "" {
		args = append(args, "-d", strings.TrimSpace(distro))
	}
	if strings.TrimSpace(user) != "" {
		args = append(args, "-u", strings.TrimSpace(user))
	}
	args = append(args, "--exec")
	return append(args, guestArgv...)
}

func isReservedWSLEnvKey(name string) bool {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "PATH", "HOME", "TMP", "TEMP", "WSLENV", "WSL_UTF8":
		return true
	default:
		return false
	}
}

func buildWSLHostEnv(hostEnv []string, extra map[string]string) []string {
	overrides := make(map[string]string, len(extra)+2)
	for k, v := range extra {
		if isReservedWSLEnvKey(k) {
			continue
		}
		overrides[k] = v
	}
	overrides["WSL_UTF8"] = "1"

	existingWSLENV, _ := EnvLookup(hostEnv, "WSLENV", true)
	seen := make(map[string]struct{})
	var wslKeys []string
	addKey := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		name := raw
		if slash := strings.IndexByte(name, '/'); slash >= 0 {
			name = name[:slash]
		}
		if isReservedWSLEnvKey(name) {
			return
		}
		upper := strings.ToUpper(name)
		if _, dup := seen[upper]; dup {
			return
		}
		seen[upper] = struct{}{}
		wslKeys = append(wslKeys, raw)
	}

	for _, tok := range strings.Split(existingWSLENV, ":") {
		addKey(tok)
	}
	extraKeys := make([]string, 0, len(extra))
	for k := range extra {
		extraKeys = append(extraKeys, k)
	}
	sort.Strings(extraKeys)
	for _, k := range extraKeys {
		addKey(k)
	}
	if len(wslKeys) > 0 {
		overrides["WSLENV"] = strings.Join(wslKeys, ":")
	} else {
		return OverlayEnv(hostEnv, overrides, []string{"WSLENV"}, true)
	}
	return OverlayEnv(hostEnv, overrides, nil, true)
}

func estimateCommandLineLen(program string, args []string) int {
	total := len(QuoteWindowsArgumentLikeLibuv(program))
	for _, a := range args {
		total += 1 + len(QuoteWindowsArgumentLikeLibuv(a))
	}
	return total
}

func filterWSLENVDeleting(raw string, deleteKeys []string) string {
	drop := make(map[string]struct{}, len(deleteKeys))
	for _, k := range deleteKeys {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			drop[strings.ToUpper(trimmed)] = struct{}{}
		}
	}
	var kept []string
	for _, tok := range strings.Split(raw, ":") {
		trimmed := strings.TrimSpace(tok)
		if trimmed == "" {
			continue
		}
		name := trimmed
		if slash := strings.IndexByte(name, '/'); slash >= 0 {
			name = name[:slash]
		}
		if _, remove := drop[strings.ToUpper(strings.TrimSpace(name))]; remove {
			continue
		}
		kept = append(kept, trimmed)
	}
	return strings.Join(kept, ":")
}

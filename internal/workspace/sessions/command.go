package sessions

import (
	"errors"
	"fmt"
	"path"
	"runtime"
	"sort"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

// LaunchIntent chooses whether to start a fresh session or resume an existing one.
type LaunchIntent uint8

const (
	LaunchNew LaunchIntent = iota
	LaunchResume
)

// Resume and command errors.
var (
	ErrUnconfirmedIdentity = errors.New("sessions: session identity is unconfirmed; set an explicit ID or resume command")
	ErrUnsupportedResume   = errors.New("sessions: resume requires an explicit resume command")
	ErrInvalidEnvVarName   = errors.New("sessions: invalid environment variable name")
	ErrEmptyCommand        = errors.New("sessions: startup command is empty")
)

// ParsedCommand is the result of recognizing a literal CLI agent launch.
type ParsedCommand struct {
	Provider    domain.Provider
	Environment map[string]string
	Identity    *domain.Identity
	Resuming    bool
}

// IsValidEnvVarName reports whether name is a valid POSIX/PowerShell env var identifier.
func IsValidEnvVarName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if c != '_' && !isLetter {
				return false
			}
		} else if c != '_' && !isLetter && !isDigit {
			return false
		}
	}
	return true
}

// ParseCommand recognizes a literal external CLI agent launch without evaluating
// arbitrary shell expressions. Help/version probes and Pi package management
// subcommands are intentionally ignored.
func ParseCommand(command string, shell domain.ShellKind) (*ParsedCommand, bool) {
	argv, env, ok := SplitCommandWords(command, shell)
	if !ok {
		return nil, false
	}
	idx, ok := AgentIndex(argv)
	if !ok {
		return nil, false
	}
	prov, ok := providerFromExecutable(argv[idx])
	if !ok {
		return nil, false
	}
	for _, arg := range argv[idx+1:] {
		switch arg {
		case "--help", "-h", "--version", "-V":
			return nil, false
		}
	}
	if prov == domain.ProviderPi && idx+1 < len(argv) {
		switch argv[idx+1] {
		case "install", "uninstall", "remove", "update", "list":
			return nil, false
		}
	}
	ident := explicitIdentity(prov, argv[idx:])
	resuming := false
	if prov == domain.ProviderCodex {
		resuming = idx+1 < len(argv) && argv[idx+1] == "resume"
	} else {
		for _, arg := range argv[idx+1:] {
			if arg == "--resume" || arg == "--continue" || arg == "--session" ||
				strings.HasPrefix(arg, "--resume=") || strings.HasPrefix(arg, "--session=") {
				resuming = true
				break
			}
			if (prov == domain.ProviderPi || prov == domain.ProviderClaude || prov == domain.ProviderHermes) &&
				(arg == "-r" || arg == "-c") {
				resuming = true
				break
			}
		}
	}
	return &ParsedCommand{
		Provider:    prov,
		Environment: env,
		Identity:    ident,
		Resuming:    resuming,
	}, true
}

// SplitCommandWords splits a literal shell command into argv and leading env
// assignments. Compound expressions and expansions are rejected.
func SplitCommandWords(command string, shell domain.ShellKind) ([]string, map[string]string, bool) {
	env := make(map[string]string)
	if shell == domain.ShellPowerShell {
		statements, ok := powershellWords(command)
		if !ok || len(statements) == 0 {
			return nil, nil, false
		}
		var argv []string
		for i, stmt := range statements {
			if i+1 == len(statements) {
				argv = append([]string(nil), stmt...)
				if len(argv) > 0 && argv[0] == "&" {
					argv = argv[1:]
				}
				continue
			}
			var name, value string
			switch len(stmt) {
			case 1:
				trimmed, found := strings.CutPrefix(stmt[0], "$env:")
				if !found {
					return nil, nil, false
				}
				var eq bool
				name, value, eq = strings.Cut(trimmed, "=")
				if !eq {
					return nil, nil, false
				}
			case 3:
				if stmt[1] != "=" {
					return nil, nil, false
				}
				var found bool
				name, found = strings.CutPrefix(stmt[0], "$env:")
				if !found {
					return nil, nil, false
				}
				value = stmt[2]
			default:
				return nil, nil, false
			}
			if !IsValidEnvVarName(name) {
				return nil, nil, false
			}
			env[name] = value
		}
		if len(argv) == 0 {
			return nil, nil, false
		}
		return argv, env, true
	}

	if strings.ContainsAny(command, "$`;|&\n><") {
		return nil, nil, false
	}
	argv, ok := posixWords(command)
	if !ok || len(argv) == 0 {
		return nil, nil, false
	}
	if len(argv) > 0 && argv[0] == "env" {
		argv = argv[1:]
	}
	for len(argv) > 0 {
		name, value, eq := strings.Cut(argv[0], "=")
		if !eq {
			break
		}
		if !IsValidEnvVarName(name) {
			return nil, nil, false
		}
		env[name] = value
		argv = argv[1:]
	}
	if len(argv) == 0 {
		return nil, nil, false
	}
	return argv, env, true
}

// AgentIndex finds the executable index of a supported CLI agent in argv,
// unwrapping known `uv run` and `conda run` wrappers.
func AgentIndex(argv []string) (int, bool) {
	if len(argv) == 0 {
		return 0, false
	}
	if _, ok := providerFromExecutable(argv[0]); ok {
		return 0, true
	}
	wrapper := normalizeExecutable(argv[0])
	if (wrapper != "uv" && wrapper != "conda") || len(argv) < 3 || argv[1] != "run" {
		return 0, false
	}
	idx := 2
	for idx < len(argv) {
		arg := argv[idx]
		if arg == "--" {
			idx++
			break
		}
		if !strings.HasPrefix(arg, "-") {
			break
		}
		flag, _, joined := strings.Cut(arg, "=")
		switch {
		case wrapper == "uv" && isOneOf(flag, "--project", "--python", "--with", "--with-editable"):
			if joined {
				idx++
			} else {
				idx += 2
			}
		case wrapper == "conda" && isOneOf(flag, "--name", "-n", "--prefix", "-p"):
			if joined {
				idx++
			} else {
				idx += 2
			}
		case wrapper == "uv" && isOneOf(flag, "--active", "--no-sync", "--frozen", "--locked", "--offline", "--no-project"):
			idx++
		case wrapper == "conda" && isOneOf(flag, "--no-capture-output", "--live-stream"):
			idx++
		default:
			return 0, false
		}
	}
	if idx >= len(argv) {
		return 0, false
	}
	if _, ok := providerFromExecutable(argv[idx]); ok {
		return idx, true
	}
	return 0, false
}

// BuildResumeCommand builds the exact resume command for session.
// Explicit session.ResumeCommand always wins. Otherwise an exact bound Identity
// is required; missing identity returns ErrUnconfirmedIdentity and NEVER falls
// back to --continue/--last/latest.
func BuildResumeCommand(session domain.Session) (string, error) {
	if trimmed := strings.TrimSpace(session.ResumeCommand); trimmed != "" {
		return session.ResumeCommand, nil
	}
	if session.Identity == nil || strings.TrimSpace(session.Identity.ID) == "" {
		return "", ErrUnconfirmedIdentity
	}
	if session.Provider == domain.ProviderCustom {
		return "", fmt.Errorf("%w: custom CLI provider", ErrUnsupportedResume)
	}
	argv, _, ok := SplitCommandWords(session.Command, session.Shell.Kind)
	if !ok {
		return "", fmt.Errorf("%w: shell expression cannot be rewritten safely", ErrUnsupportedResume)
	}
	parsed, ok := ParseCommand(session.Command, session.Shell.Kind)
	if !ok || parsed.Provider != session.Provider {
		return "", fmt.Errorf("%w: startup CLI does not match provider %s", ErrUnsupportedResume, session.Provider)
	}
	idx, ok := AgentIndex(argv)
	if !ok {
		return "", fmt.Errorf("%w: could not locate CLI executable", ErrUnsupportedResume)
	}
	resumed := append([]string(nil), argv[:idx+1]...)
	switch session.Provider {
	case domain.ProviderCodex:
		resumed = append(resumed, "resume", session.Identity.ID)
	case domain.ProviderClaude, domain.ProviderHermes:
		resumed = append(resumed, "--resume", session.Identity.ID)
	case domain.ProviderPi:
		target := session.Identity.ID
		if session.Identity.Transcript != "" {
			target = session.Identity.Transcript
		}
		resumed = append(resumed, "--session", target)
	default:
		return "", fmt.Errorf("%w: unknown provider %q", ErrUnsupportedResume, session.Provider)
	}

	skipResumeID := false
	for i := idx + 1; i < len(argv); i++ {
		arg := argv[i]
		if arg == "resume" && session.Provider == domain.ProviderCodex {
			skipResumeID = true
			continue
		}
		if skipResumeID && !strings.HasPrefix(arg, "-") {
			skipResumeID = false
			continue
		}
		if (session.Provider == domain.ProviderPi && isOneOf(arg, "-r", "--resume", "-c")) ||
			((session.Provider == domain.ProviderClaude || session.Provider == domain.ProviderHermes) && arg == "-c") {
			continue
		}
		if isOneOf(arg, "--resume", "--session") ||
			((session.Provider == domain.ProviderClaude || session.Provider == domain.ProviderHermes) && arg == "-r") {
			if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
				i++
			} else if arg == "--session" {
				return "", fmt.Errorf("%w: missing original session selector", ErrUnsupportedResume)
			}
			continue
		}
		if strings.HasPrefix(arg, "--resume=") || strings.HasPrefix(arg, "--session=") ||
			arg == "--last" || arg == "--continue" {
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			// Initial positional prompt is never replayed on resume.
			continue
		}
		flag, _, hasEq := strings.Cut(arg, "=")
		takesValue := flagTakesValue(session.Provider, flag)
		isSwitch := flagIsSwitch(session.Provider, flag)
		if !takesValue && !isSwitch {
			return "", fmt.Errorf("%w: unsupported option %s", ErrUnsupportedResume, flag)
		}
		resumed = append(resumed, arg)
		if takesValue && !hasEq {
			if i+1 >= len(argv) {
				return "", fmt.Errorf("%w: missing value for option %s", ErrUnsupportedResume, flag)
			}
			i++
			resumed = append(resumed, argv[i])
		}
	}

	quoted := make([]string, len(resumed))
	for i, arg := range resumed {
		quoted[i] = quoteShellArg(arg, session.Shell.Kind)
	}
	cmd := strings.Join(quoted, " ")
	if session.Shell.Kind == domain.ShellPowerShell {
		return "& " + cmd, nil
	}
	return cmd, nil
}

// BuildLaunchScript builds the shell command sequence to enter project.Directory,
// apply session environment & Python activation (Venv/Conda), and run either the
// new startup command or exact resume command.
func BuildLaunchScript(project domain.Project, session domain.Session, intent LaunchIntent) (string, error) {
	kind := session.Shell.Kind
	quote := func(v string) string { return quoteShellArg(v, kind) }
	isWinLocal := runtime.GOOS == "windows" && project.Host.IsLocal()
	normPath := func(v string) string {
		if isWinLocal && kind != domain.ShellPowerShell {
			return strings.ReplaceAll(v, `\`, "/")
		}
		return v
	}

	env := make(map[string]string, len(session.Environment))
	for k, v := range session.Environment {
		env[k] = v
	}
	if _, explicit, ok := SplitCommandWords(session.Command, kind); ok {
		for k, v := range explicit {
			env[k] = v
		}
	}

	var steps []string
	if kind == domain.ShellPowerShell {
		steps = append(steps, "Set-Location -LiteralPath "+quote(project.Directory))
	} else {
		steps = append(steps, "cd -- "+quote(normPath(project.Directory)))
	}

	envKeys := make([]string, 0, len(env))
	for k := range env {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	for _, name := range envKeys {
		if !IsValidEnvVarName(name) {
			return "", fmt.Errorf("%w: %s", ErrInvalidEnvVarName, name)
		}
		val := env[name]
		switch kind {
		case domain.ShellPowerShell:
			steps = append(steps, fmt.Sprintf("$env:%s=%s", name, quote(val)))
		case domain.ShellFish:
			steps = append(steps, fmt.Sprintf("set -gx %s %s", name, quote(val)))
		default:
			steps = append(steps, fmt.Sprintf("export %s=%s", name, quote(val)))
		}
	}

	switch session.Activation.Kind {
	case domain.ActivationVenv:
		suffix := "bin/activate"
		switch {
		case kind == domain.ShellPowerShell && isWinLocal:
			suffix = "Scripts/Activate.ps1"
		case kind == domain.ShellPowerShell:
			suffix = "bin/Activate.ps1"
		case kind == domain.ShellFish:
			suffix = "bin/activate.fish"
		case isWinLocal:
			suffix = "Scripts/activate"
		}
		file := strings.TrimRight(normPath(session.Activation.Venv), `/\`) + "/" + suffix
		if kind == domain.ShellPowerShell {
			steps = append(steps, ". "+quote(file))
		} else {
			steps = append(steps, "source "+quote(file))
		}
	case domain.ActivationConda:
		exe := session.Activation.Executable
		if exe == "" {
			exe = "conda"
		}
		qExe := quote(exe)
		qEnv := quote(session.Activation.Env)
		switch kind {
		case domain.ShellPowerShell:
			steps = append(steps,
				fmt.Sprintf("$__neowarp_hook=& %s 'shell.powershell' 'hook'", qExe),
				"if (!$? -or $LASTEXITCODE -ne 0) { throw 'Conda initialization failed' }",
				"Invoke-Expression ($__neowarp_hook -join [Environment]::NewLine)",
				fmt.Sprintf("conda activate %s", qEnv),
				"if (!$? -or $LASTEXITCODE -ne 0) { throw 'Conda activation failed' }",
			)
		case domain.ShellFish:
			steps = append(steps,
				fmt.Sprintf("%s shell.fish hook | source", qExe),
				"test $pipestatus[1] -eq 0",
				fmt.Sprintf("conda activate %s", qEnv),
			)
		default:
			sh := "bash"
			if kind == domain.ShellZsh {
				sh = "zsh"
			}
			steps = append(steps,
				fmt.Sprintf("__neowarp_hook=$(%s shell.%s hook)", qExe, sh),
				`eval "$__neowarp_hook"`,
				fmt.Sprintf("conda activate %s", qEnv),
				"unset __neowarp_hook",
			)
		}
	}

	var cmd string
	var err error
	if intent == LaunchResume {
		cmd, err = BuildResumeCommand(session)
		if err != nil {
			return "", err
		}
	} else {
		cmd = session.Command
	}
	if strings.TrimSpace(cmd) == "" {
		return "", ErrEmptyCommand
	}

	switch kind {
	case domain.ShellPowerShell:
		return fmt.Sprintf(
			"& { $ErrorActionPreference='Stop'; try { %s; %s } catch { Write-Error -ErrorRecord $_ -ErrorAction Continue } }",
			strings.Join(steps, "; "), cmd,
		), nil
	case domain.ShellFish:
		return fmt.Sprintf("%s; and begin\n%s\nend", strings.Join(steps, "; and "), cmd), nil
	default:
		return fmt.Sprintf("%s && {\n%s\n}", strings.Join(steps, " && "), cmd), nil
	}
}

func quoteShellArg(value string, kind domain.ShellKind) string {
	switch kind {
	case domain.ShellPowerShell:
		return "'" + strings.ReplaceAll(value, "'", "''") + "'"
	case domain.ShellFish:
		escaped := strings.ReplaceAll(value, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, "'", `\'`)
		return "'" + escaped + "'"
	default:
		return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
	}
}

func piSessionIsPath(value string) bool {
	return strings.ContainsAny(value, `/\`) || strings.HasSuffix(value, ".jsonl")
}

func normalizeExecutable(cmd string) string {
	slash := strings.ReplaceAll(cmd, `\`, "/")
	base := strings.ToLower(path.Base(slash))
	for _, ext := range []string{".exe", ".cmd", ".ps1"} {
		base = strings.TrimSuffix(base, ext)
	}
	return base
}

func providerFromExecutable(cmd string) (domain.Provider, bool) {
	switch normalizeExecutable(cmd) {
	case "codex":
		return domain.ProviderCodex, true
	case "claude":
		return domain.ProviderClaude, true
	case "pi":
		return domain.ProviderPi, true
	case "hermes":
		return domain.ProviderHermes, true
	default:
		return "", false
	}
}

func explicitIdentity(prov domain.Provider, argv []string) *domain.Identity {
	var val string
	switch prov {
	case domain.ProviderCodex:
		for i := 0; i+1 < len(argv); i++ {
			if argv[i] == "resume" {
				val = argv[i+1]
				break
			}
		}
	case domain.ProviderClaude, domain.ProviderHermes:
		if v, ok := optionValue(argv, "--resume"); ok {
			val = v
		} else if v, ok := optionValue(argv, "-r"); ok {
			val = v
		}
	case domain.ProviderPi:
		if v, ok := optionValue(argv, "--session"); ok {
			val = v
		}
	}
	if val == "" || strings.HasPrefix(val, "-") {
		return nil
	}
	id := &domain.Identity{ID: val}
	if prov == domain.ProviderPi && piSessionIsPath(val) {
		id.Transcript = val
	}
	return id
}

func optionValue(argv []string, name string) (string, bool) {
	prefix := name + "="
	for i, arg := range argv {
		if arg == name {
			if i+1 < len(argv) {
				return argv[i+1], true
			}
			return "", false
		}
		if val, ok := strings.CutPrefix(arg, prefix); ok {
			return val, true
		}
	}
	return "", false
}

func flagTakesValue(prov domain.Provider, flag string) bool {
	switch prov {
	case domain.ProviderCodex:
		return isOneOf(flag,
			"-m", "--model", "-p", "--profile", "-c", "--config",
			"-s", "--sandbox", "-a", "--ask-for-approval",
			"-C", "--cd", "--add-dir", "--enable", "--disable",
		)
	case domain.ProviderClaude:
		return isOneOf(flag,
			"--model", "--permission-mode", "--allowedTools",
			"--disallowedTools", "--add-dir", "--effort",
		)
	case domain.ProviderPi:
		return isOneOf(flag, "--model", "--provider", "--thinking", "--tools")
	case domain.ProviderHermes:
		return isOneOf(flag, "-m", "--model", "--provider")
	default:
		return false
	}
}

func flagIsSwitch(prov domain.Provider, flag string) bool {
	switch prov {
	case domain.ProviderCodex:
		return isOneOf(flag,
			"--oss", "--search", "--no-alt-screen", "--no-daemon",
			"--approve-for-me", "--dangerously-bypass-approvals-and-sandbox",
		)
	case domain.ProviderClaude:
		return isOneOf(flag, "--dangerously-skip-permissions", "--verbose")
	default:
		return false
	}
}

func isOneOf(v string, items ...string) bool {
	for _, it := range items {
		if v == it {
			return true
		}
	}
	return false
}

// posixWords splits simple POSIX-quoted words without performing expansions.
func posixWords(command string) ([]string, bool) {
	var words []string
	var cur strings.Builder
	started := false
	var quote rune
	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		switch {
		case quote == '\'':
			if ch == '\'' {
				quote = 0
			} else {
				cur.WriteRune(ch)
			}
		case quote == '"':
			if ch == '"' {
				quote = 0
			} else if ch == '\\' {
				if i+1 >= len(runes) {
					return nil, false
				}
				i++
				cur.WriteRune(runes[i])
			} else {
				cur.WriteRune(ch)
			}
		case ch == '\'' || ch == '"':
			quote = ch
			started = true
		case ch == '\\':
			if i+1 >= len(runes) {
				return nil, false
			}
			i++
			cur.WriteRune(runes[i])
			started = true
		case unicode.IsSpace(ch):
			if started || cur.Len() > 0 {
				words = append(words, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteRune(ch)
			started = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if started || cur.Len() > 0 {
		words = append(words, cur.String())
	}
	return words, true
}

// powershellWords is a literal PowerShell tokenizer that rejects expressions and substitutions.
func powershellWords(command string) ([][]string, bool) {
	var statements [][]string
	var words []string
	var cur strings.Builder
	started := false
	var quote rune
	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		switch {
		case quote == '\'' && ch == '\'' && i+1 < len(runes) && runes[i+1] == '\'':
			i++
			cur.WriteRune('\'')
		case quote != 0 && ch == quote:
			quote = 0
		case quote == '\'':
			cur.WriteRune(ch)
		case ch == '`':
			if i+1 >= len(runes) {
				return nil, false
			}
			i++
			escaped := runes[i]
			if (escaped >= 'a' && escaped <= 'z') || (escaped >= 'A' && escaped <= 'Z') || escaped == '\n' {
				return nil, false
			}
			cur.WriteRune(escaped)
			started = true
		case quote == 0 && ch == '$' && cur.Len() == 0 && len(words) == 0 &&
			i+4 < len(runes) && string(runes[i+1:i+5]) == "env:":
			cur.WriteRune(ch)
			started = true
		case ch == '$' || ch == '(' || ch == ')' || ch == '|' || ch == '>' || ch == '<' || ch == '\n':
			return nil, false
		case quote == 0 && (ch == '@' || ch == '[' || ch == ']' || ch == '{' || ch == '}' || ch == ','):
			return nil, false
		case quote == 0 && (ch == '\'' || ch == '"'):
			quote = ch
			started = true
		case quote == 0 && ch == ';':
			if started || cur.Len() > 0 {
				words = append(words, cur.String())
				cur.Reset()
			}
			if len(words) == 0 {
				return nil, false
			}
			statements = append(statements, words)
			words = nil
			started = false
		case quote == 0 && unicode.IsSpace(ch):
			if started || cur.Len() > 0 {
				words = append(words, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteRune(ch)
			started = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if started || cur.Len() > 0 {
		words = append(words, cur.String())
	}
	if len(words) > 0 {
		statements = append(statements, words)
	}
	return statements, true
}

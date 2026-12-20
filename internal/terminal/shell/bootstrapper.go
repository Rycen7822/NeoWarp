package shell

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

// Bootstrapper prepares SessionLaunchSpec commands and environment variables
// for local shells and WSL2 distributions while preserving user prompts and
// shell configuration.
type Bootstrapper struct {
	WSL       *WSLBootstrapBuilder
	StagedDir string
	StatFunc  func(string) (os.FileInfo, error)
}

var _ terminal.ShellBootstrapper = (*Bootstrapper)(nil)

func NewBootstrapper(stagedDir string) *Bootstrapper {
	return &Bootstrapper{
		WSL:       NewWSLBootstrapBuilder(stagedDir),
		StagedDir: stagedDir,
		StatFunc:  os.Stat,
	}
}

// PrepareLaunch returns a copy of spec augmented with shell integration and WSL
// fast-startup settings when enabled.
func (b *Bootstrapper) PrepareLaunch(
	ctx context.Context,
	spec terminal.SessionLaunchSpec,
) (terminal.SessionLaunchSpec, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return terminal.SessionLaunchSpec{}, err
		}
	}

	out := spec.Clone()
	if out.SSH != nil {
		return out, nil
	}

	if out.Host == terminal.HostWSL {
		builder := b.WSL
		if builder == nil {
			builder = NewWSLBootstrapBuilder(b.StagedDir)
		}
		plan, err := builder.BuildCommand(out)
		if err != nil {
			return terminal.SessionLaunchSpec{}, err
		}
		if len(out.Command) == 0 {
			out.Command = plan.Argv
		}
		out.Env = plan.Env
		return out, nil
	}

	if !out.ShellIntegration {
		return out, nil
	}

	out.Env = ensureEnvDefault(out.Env, "TERM_PROGRAM", "NeoWarp")
	overrideExe := ""
	if len(out.Command) > 0 {
		if !isBareLocalShellCommand(out.Shell, out.Command) {
			return out, nil
		}
		overrideExe = out.Command[0]
	}

	staged := ResolveStagedScripts(b.StagedDir)
	scriptPath := staged.PathForShell(out.Shell)
	if !regularFileExists(b.StatFunc, scriptPath) {
		return out, nil
	}
	if absPath, absErr := filepath.Abs(scriptPath); absErr == nil && absPath != "" {
		scriptPath = absPath
	}

	cmd, err := buildLocalShellCommand(out.Shell, overrideExe, scriptPath)
	if err != nil {
		return terminal.SessionLaunchSpec{}, err
	}
	if len(cmd) > 0 {
		out.Command = cmd
	}
	return out, nil
}

func isBareLocalShellCommand(kind terminal.ShellKind, cmd []string) bool {
	if len(cmd) == 0 || strings.TrimSpace(cmd[0]) == "" {
		return false
	}
	switch kind {
	case terminal.ShellPwsh, terminal.ShellZsh, terminal.ShellFish:
		return len(cmd) == 1
	case terminal.ShellBash:
		return len(cmd) == 1 || (len(cmd) == 3 && cmd[1] == "--login" && cmd[2] == "-i")
	default:
		return false
	}
}

func regularFileExists(statFn func(string) (os.FileInfo, error), path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	if statFn == nil {
		statFn = os.Stat
	}
	info, err := statFn(path)
	return err == nil && info != nil && !info.IsDir()
}

func buildLocalShellCommand(kind terminal.ShellKind, overrideExe, scriptPath string) ([]string, error) {
	switch kind {
	case terminal.ShellPwsh:
		quoted, err := QuotePowerShell(scriptPath)
		if err != nil {
			return nil, err
		}
		exe := strings.TrimSpace(overrideExe)
		if exe == "" {
			exe = "pwsh"
			if runtime.GOOS == "windows" {
				if _, err := exec.LookPath("pwsh"); err != nil {
					if _, psErr := exec.LookPath("powershell"); psErr == nil {
						exe = "powershell"
					}
				}
			}
		}
		return []string{exe, "-NoLogo", "-NoExit", "-ExecutionPolicy", "Bypass", "-Command", ". " + quoted}, nil

	case terminal.ShellBash:
		if strings.IndexByte(scriptPath, 0) >= 0 {
			return nil, ErrContainsNUL
		}
		exe := strings.TrimSpace(overrideExe)
		if exe == "" {
			exe = "bash"
		}
		initPath := scriptPath
		if runtime.GOOS == "windows" {
			initPath = filepath.ToSlash(scriptPath)
		}
		const bashWrap = `export NEOWARP_BASH_INIT="$1"; exec "$2" --rcfile <(printf '%s\n' ` +
			`'[ -r /etc/bash.bashrc ] && . /etc/bash.bashrc' ` +
			`'[ -r "$HOME/.bashrc" ] && . "$HOME/.bashrc"' ` +
			`'[ -r "$NEOWARP_BASH_INIT" ] && . "$NEOWARP_BASH_INIT"') -i`
		return []string{exe, "-c", bashWrap, "neowarp-bash", initPath, exe}, nil

	case terminal.ShellFish:
		quoted, err := QuoteFish(scriptPath)
		if err != nil {
			return nil, err
		}
		exe := strings.TrimSpace(overrideExe)
		if exe == "" {
			exe = "fish"
		}
		return []string{exe, "--login", "--init-command", "source " + quoted}, nil

	case terminal.ShellZsh:
		if strings.IndexByte(scriptPath, 0) >= 0 {
			return nil, ErrContainsNUL
		}
		exe := strings.TrimSpace(overrideExe)
		if exe == "" {
			exe = "zsh"
		}
		const zshWrap = `_nw_zd="${XDG_RUNTIME_DIR:-/tmp}/neowarp-zdotdir-$(id -u)"; ` +
			`if mkdir -p "$_nw_zd" 2>/dev/null && chmod 700 "$_nw_zd" 2>/dev/null; then ` +
			`_nw_p="$$"; ` +
			`printf '%s\n' ` +
			`'if [[ -n "${NEOWARP_ORIG_ZDOTDIR:-}" ]]; then ZDOTDIR="$NEOWARP_ORIG_ZDOTDIR"; else unset ZDOTDIR; fi' ` +
			`'if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then typeset -g POWERLEVEL9K_INSTANT_PROMPT=off; fi' ` +
			`'if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then typeset -g POWERLEVEL9K_DISABLE_INSTANT_PROMPT=true; fi' ` +
			`'[[ -r "${ZDOTDIR:-$HOME}/.zshenv" ]] && source "${ZDOTDIR:-$HOME}/.zshenv"' ` +
			`'NEOWARP_ORIG_ZDOTDIR="${ZDOTDIR:-}"' ` +
			`'[[ -n "${NEOWARP_WRAP_ZDOTDIR:-}" ]] && ZDOTDIR="$NEOWARP_WRAP_ZDOTDIR"' ` +
			`> "$_nw_zd/.zshenv.tmp.$_nw_p" && mv -f "$_nw_zd/.zshenv.tmp.$_nw_p" "$_nw_zd/.zshenv"; ` +
			`printf '%s\n' ` +
			`'if [[ -n "${NEOWARP_ORIG_ZDOTDIR:-}" ]]; then ZDOTDIR="$NEOWARP_ORIG_ZDOTDIR"; else unset ZDOTDIR; fi' ` +
			`'[[ -r "${ZDOTDIR:-$HOME}/.zprofile" ]] && source "${ZDOTDIR:-$HOME}/.zprofile"' ` +
			`'[[ -n "${NEOWARP_WRAP_ZDOTDIR:-}" ]] && ZDOTDIR="$NEOWARP_WRAP_ZDOTDIR"' ` +
			`> "$_nw_zd/.zprofile.tmp.$_nw_p" && mv -f "$_nw_zd/.zprofile.tmp.$_nw_p" "$_nw_zd/.zprofile"; ` +
			`printf '%s\n' ` +
			`'if [[ -n "${NEOWARP_ORIG_ZDOTDIR:-}" ]]; then ZDOTDIR="$NEOWARP_ORIG_ZDOTDIR"; else unset ZDOTDIR; fi' ` +
			`'unset NEOWARP_WRAP_ZDOTDIR NEOWARP_ORIG_ZDOTDIR' ` +
			`'if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then typeset -g POWERLEVEL9K_INSTANT_PROMPT=off; fi' ` +
			`'if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then typeset -g POWERLEVEL9K_DISABLE_INSTANT_PROMPT=true; fi' ` +
			`'[[ -r "${ZDOTDIR:-$HOME}/.zshrc" ]] && source "${ZDOTDIR:-$HOME}/.zshrc"' ` +
			`'[[ -n "${NEOWARP_ZSH_INIT:-}" && -r "$NEOWARP_ZSH_INIT" ]] && source "$NEOWARP_ZSH_INIT"' ` +
			`'unset NEOWARP_ZSH_INIT' ` +
			`> "$_nw_zd/.zshrc.tmp.$_nw_p" && mv -f "$_nw_zd/.zshrc.tmp.$_nw_p" "$_nw_zd/.zshrc"; ` +
			`NEOWARP_ORIG_ZDOTDIR="${ZDOTDIR:-}" NEOWARP_WRAP_ZDOTDIR="$_nw_zd" NEOWARP_ZSH_INIT="$1" ` +
			`ZDOTDIR="$_nw_zd" exec "$2" -l -g; fi; exec "$2" -l -g`
		return []string{"/bin/sh", "-c", zshWrap, "neowarp-zsh", scriptPath, exe}, nil

	default:
		return nil, nil
	}
}

func ensureEnvDefault(env []string, key, value string) []string {
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq > 0 && strings.EqualFold(kv[:eq], key) {
			return env
		}
	}
	return append(env, key+"="+value)
}

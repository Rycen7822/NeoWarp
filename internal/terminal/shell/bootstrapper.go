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
// shell configuration (ADE §4.4).
type Bootstrapper struct {
	WSL       *WSLBootstrapBuilder
	StagedDir string
	StatFunc  func(string) (os.FileInfo, error)
}

var _ terminal.ShellBootstrapper = (*Bootstrapper)(nil)

// NewBootstrapper creates a ShellBootstrapper backed by stagedDir.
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

	out := cloneLaunchSpec(spec)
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
	if len(out.Command) > 0 {
		return out, nil
	}

	staged := ResolveStagedScripts(b.StagedDir)
	scriptPath := staged.PathForShell(out.Shell)
	if !b.fileExists(scriptPath) {
		return out, nil
	}
	if absPath, absErr := filepath.Abs(scriptPath); absErr == nil && absPath != "" {
		scriptPath = absPath
	}

	cmd, err := buildLocalShellCommand(out.Shell, scriptPath)
	if err != nil {
		return terminal.SessionLaunchSpec{}, err
	}
	out.Command = cmd
	return out, nil
}

func (b *Bootstrapper) fileExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	statFn := b.StatFunc
	if statFn == nil {
		statFn = os.Stat
	}
	info, err := statFn(path)
	return err == nil && info != nil && !info.IsDir()
}

func buildLocalShellCommand(kind terminal.ShellKind, scriptPath string) ([]string, error) {
	switch kind {
	case terminal.ShellPwsh:
		quoted, err := QuotePowerShell(scriptPath)
		if err != nil {
			return nil, err
		}
		exe := "pwsh"
		if runtime.GOOS == "windows" {
			if _, err := exec.LookPath("pwsh"); err != nil {
				if _, psErr := exec.LookPath("powershell"); psErr == nil {
					exe = "powershell"
				}
			}
		}
		return []string{exe, "-NoLogo", "-NoExit", "-ExecutionPolicy", "Bypass", "-Command", ". " + quoted}, nil

	case terminal.ShellBash:
		if strings.IndexByte(scriptPath, 0) >= 0 {
			return nil, ErrContainsNUL
		}
		// Pass scriptPath as positional $1 (never interpolated) and source
		// user rc files before NeoWarp's lightweight hooks.
		const bashWrap = `export NEOWARP_BASH_INIT="$1"; exec bash --rcfile <(printf '%s\n' ` +
			`'[ -r /etc/bash.bashrc ] && . /etc/bash.bashrc' ` +
			`'[ -r "$HOME/.bashrc" ] && . "$HOME/.bashrc"' ` +
			`'[ -r "$NEOWARP_BASH_INIT" ] && . "$NEOWARP_BASH_INIT"') -i`
		return []string{"bash", "-c", bashWrap, "neowarp-bash", scriptPath}, nil

	case terminal.ShellFish:
		quoted, err := QuoteFish(scriptPath)
		if err != nil {
			return nil, err
		}
		return []string{"fish", "--login", "--init-command", "source " + quoted}, nil

	case terminal.ShellZsh:
		return []string{"zsh", "-l", "-g"}, nil

	default:
		return nil, nil
	}
}

func cloneLaunchSpec(spec terminal.SessionLaunchSpec) terminal.SessionLaunchSpec {
	out := spec
	if spec.Command != nil {
		out.Command = append([]string(nil), spec.Command...)
	}
	if spec.Env != nil {
		out.Env = append([]string(nil), spec.Env...)
	}
	if spec.SSH != nil {
		sshCopy := *spec.SSH
		if spec.SSH.ExtraArgs != nil {
			sshCopy.ExtraArgs = append([]string(nil), spec.SSH.ExtraArgs...)
		}
		out.SSH = &sshCopy
	}
	return out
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

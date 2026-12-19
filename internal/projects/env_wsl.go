package projects

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/runner/wsl"
	wsgit "github.com/Rycen7822/NeoWarp/internal/workspace/git"
)

const wslFilterPathScript = `_p=""; _o=$IFS; IFS=:; for _d in $PATH; do ` +
	`case "$_d" in /mnt/[A-Za-z]|/mnt/[A-Za-z]/*|"") ;; *) _p="${_p:+$_p:}$_d" ;; esac; ` +
	`done; IFS=$_o; export PATH="$_p"; exec "$@"`

// WSLDistroLister abstracts internal/runner/wsl.Probe for listing WSL distributions
// without waking stopped distros.
type WSLDistroLister interface {
	ListDistros(ctx context.Context) ([]wsl.DistroInfo, error)
}

// WSLEnvID returns the canonical runtime_environments ID for a WSL 2 distro.
func WSLEnvID(distro string) string {
	return "wsl:" + strings.TrimSpace(distro)
}

// ParseWSLEnvID extracts the WSL distro name from a "wsl:<distro>" environment ID.
func ParseWSLEnvID(envID string) (string, bool) {
	if !strings.HasPrefix(envID, "wsl:") {
		return "", false
	}
	distro := strings.TrimSpace(strings.TrimPrefix(envID, "wsl:"))
	if distro == "" {
		return "", false
	}
	return distro, true
}

// DiscoverWSLEnvironments probes WSL 2 distributions via probe without waking
// stopped distros, filtering out WSL 1 and docker-desktop* utility distros.
func DiscoverWSLEnvironments(
	ctx context.Context,
	probe WSLDistroLister,
	now string,
) ([]Environment, error) {
	if probe == nil {
		return nil, nil
	}
	rows, err := probe.ListDistros(ctx)
	if err != nil {
		return nil, err
	}
	var out []Environment
	for _, d := range rows {
		name := strings.TrimSpace(d.Name)
		if name == "" || d.Version != "2" || isExcludedWSLDistro(name) {
			continue
		}
		out = append(out, Environment{
			ID:             WSLEnvID(name),
			Kind:           EnvKindWSL,
			Label:          name,
			WSLDistro:      name,
			WSLState:       string(d.State),
			WSLDefault:     d.Default,
			AutoDiscovered: true,
			CreatedAt:      now,
			UpdatedAt:      now,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].WSLDefault != out[j].WSLDefault {
			return out[i].WSLDefault
		}
		return strings.ToLower(out[i].Label) < strings.ToLower(out[j].Label)
	})
	return out, nil
}

func isExcludedWSLDistro(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return lower == "docker-desktop" || strings.HasPrefix(lower, "docker-desktop-")
}

func runWSLProcess(
	ctx context.Context,
	distro, guestCWD string,
	guestArgv []string,
	extraEnv map[string]string,
	maxBytes int,
) (wsgit.ExecResult, error) {
	if len(guestArgv) == 0 {
		return wsgit.ExecResult{}, fmt.Errorf("%w: empty wsl command", ErrInvalidArgument)
	}
	prepared, err := procspawn.PrepareWSLCommand(procspawn.WSLSpec{
		Distro:   distro,
		GuestCWD: guestCWD,
		Script:   wslFilterPathScript,
		Args:     guestArgv,
		Env:      extraEnv,
	}, os.Environ())
	if err != nil {
		return wsgit.ExecResult{}, err
	}
	return execBoundedCommand(ctx, prepared.Program, prepared.Args, prepared.HostDir, prepared.HostEnv, prepared.Stdin, maxBytes)
}

func execBoundedCommand(
	ctx context.Context,
	program string,
	args []string,
	dir string,
	env []string,
	stdin string,
	maxBytes int,
) (wsgit.ExecResult, error) {
	if maxBytes <= 0 {
		maxBytes = 2 << 20
	}
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, program, args...)
	procutil.HideWindow(cmd)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = env
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}

	stdout := &boundedBuffer{limit: maxBytes, onLimit: cancel}
	stderr := &boundedBuffer{limit: 64 << 10}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	res := wsgit.ExecResult{
		Stdout:    stdout.buf.Bytes(),
		Stderr:    stderr.buf.Bytes(),
		Truncated: stdout.truncated,
	}
	if stdout.truncated {
		return res, nil
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, fmt.Errorf("exec %s: %w", program, err)
	}
	return res, nil
}

type boundedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
	onLimit   func()
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return b.buf.Write(p)
	}
	rem := b.limit - b.buf.Len()
	if len(p) <= rem {
		return b.buf.Write(p)
	}
	if rem > 0 {
		_, _ = b.buf.Write(p[:rem])
	}
	if !b.truncated {
		b.truncated = true
		if b.onLimit != nil {
			b.onLimit()
		}
	}
	return len(p), nil
}

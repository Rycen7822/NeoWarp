package projects

import (
	"context"
	"errors"
	"strings"

	"github.com/Rycen7822/NeoWarp/platform/wslprobe"
)

type DistroState = wslprobe.DistroState

const (
	DistroRunning = wslprobe.DistroRunning
	DistroStopped = wslprobe.DistroStopped
	DistroUnknown = wslprobe.DistroUnknown
)

// CommandRunner executes a read-only external probe command and returns stdout.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execCommandRunner struct{}

func (execCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return wslprobe.RunHidden(ctx, name, args...)
}

type DistroInfo = wslprobe.DistroInfo

// WSLProbe queries `wsl.exe --list` without ever starting a stopped
// distribution or invoking `--shutdown` / `--terminate`.
type WSLProbe struct {
	wslExe    string
	cmd       CommandRunner
	customCmd bool
}

var _ WSLDistroLister = (*WSLProbe)(nil)

// NewWSLProbe creates a WSLProbe using wslExe (default "wsl.exe") and cmd (default os/exec).
func NewWSLProbe(wslExe string, cmd CommandRunner) *WSLProbe {
	if wslExe == "" {
		wslExe = "wsl.exe"
	}
	customCmd := cmd != nil
	if cmd == nil {
		cmd = execCommandRunner{}
	}
	return &WSLProbe{wslExe: wslExe, cmd: cmd, customCmd: customCmd}
}

// ListDistros returns all distributions reported by `wsl.exe --list --verbose`
// without ever starting stopped distributions.
func (p *WSLProbe) ListDistros(ctx context.Context) ([]DistroInfo, error) {
	if !p.customCmd {
		return wslprobe.ListDistrosCached(ctx, p.wslExe, wslprobe.DefaultCacheTTL)
	}
	raw, err := p.cmd.Run(ctx, p.wslExe, "--list", "--verbose")
	if err != nil {
		return nil, err
	}
	return ParseWSLListVerbose(raw), nil
}

// DistroState inspects distro state without starting it.
func (p *WSLProbe) DistroState(ctx context.Context, distro string) (DistroState, error) {
	if strings.TrimSpace(distro) == "" {
		return DistroUnknown, errors.New("wsl: empty distro name")
	}
	rows, err := p.ListDistros(ctx)
	if err != nil {
		return DistroUnknown, err
	}
	for _, row := range rows {
		if !strings.EqualFold(row.Name, distro) {
			continue
		}
		if row.State != DistroUnknown {
			return row.State, nil
		}
		return p.probeQuietFallback(ctx, distro)
	}
	return DistroUnknown, nil
}

func (p *WSLProbe) probeQuietFallback(ctx context.Context, distro string) (DistroState, error) {
	runningRaw, err := p.cmd.Run(ctx, p.wslExe, "--list", "--running", "--quiet")
	if err == nil {
		for _, name := range ParseWSLListQuiet(runningRaw) {
			if strings.EqualFold(name, distro) {
				return DistroRunning, nil
			}
		}
	}
	allRaw, err := p.cmd.Run(ctx, p.wslExe, "--list", "--quiet")
	if err != nil {
		return DistroUnknown, err
	}
	for _, name := range ParseWSLListQuiet(allRaw) {
		if strings.EqualFold(name, distro) {
			return DistroStopped, nil
		}
	}
	return DistroUnknown, nil
}

func ParseWSLListVerbose(raw []byte) []DistroInfo {
	return wslprobe.ParseListVerbose(raw)
}

func ParseWSLListQuiet(raw []byte) []string {
	return wslprobe.ParseListQuiet(raw)
}

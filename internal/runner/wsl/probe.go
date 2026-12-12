// Package wsl implements WSL runner content-hash ext4 deployment, distro state
// probing, and a per-distro reference-counted shared transport supervisor.
package wsl

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"unicode/utf16"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/runner"
)

// CommandRunner executes a read-only external probe command and returns stdout.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execCommandRunner struct{}

func (execCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	procutil.HideWindow(cmd)
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(DecodeWSLOutput(stderr.Bytes()))
		if msg != "" {
			return nil, fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return nil, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

// DistroInfo is one parsed row from `wsl.exe --list --verbose`.
type DistroInfo struct {
	Name    string
	State   runner.DistroState
	Raw     string
	Version string
	Default bool
}

// Probe implements runner.WSLProbe by querying `wsl.exe --list` without ever
// starting a stopped distribution or invoking `--shutdown` / `--terminate`.
type Probe struct {
	wslExe string
	cmd    CommandRunner
}

var _ runner.WSLProbe = (*Probe)(nil)

// NewProbe creates a Probe using wslExe (default "wsl.exe") and cmd (default os/exec).
func NewProbe(wslExe string, cmd CommandRunner) *Probe {
	if wslExe == "" {
		wslExe = "wsl.exe"
	}
	if cmd == nil {
		cmd = execCommandRunner{}
	}
	return &Probe{wslExe: wslExe, cmd: cmd}
}

// DistroState inspects distro state without starting it.
func (p *Probe) DistroState(ctx context.Context, distro string) (runner.DistroState, error) {
	if strings.TrimSpace(distro) == "" {
		return runner.DistroUnknown, errors.New("wsl: empty distro name")
	}
	raw, err := p.cmd.Run(ctx, p.wslExe, "--list", "--verbose")
	if err != nil {
		return runner.DistroUnknown, err
	}
	rows := ParseWSLListVerbose(raw)
	for _, row := range rows {
		if !strings.EqualFold(row.Name, distro) {
			continue
		}
		if row.State != runner.DistroUnknown {
			return row.State, nil
		}
		// Localized or unrecognized state word: fall back to locale-neutral --quiet flags.
		return p.probeQuietFallback(ctx, distro)
	}
	return runner.DistroUnknown, nil
}

func (p *Probe) probeQuietFallback(ctx context.Context, distro string) (runner.DistroState, error) {
	runningRaw, err := p.cmd.Run(ctx, p.wslExe, "--list", "--running", "--quiet")
	if err == nil {
		for _, name := range ParseWSLListQuiet(runningRaw) {
			if strings.EqualFold(name, distro) {
				return runner.DistroRunning, nil
			}
		}
	}
	allRaw, err := p.cmd.Run(ctx, p.wslExe, "--list", "--quiet")
	if err != nil {
		return runner.DistroUnknown, err
	}
	for _, name := range ParseWSLListQuiet(allRaw) {
		if strings.EqualFold(name, distro) {
			return runner.DistroStopped, nil
		}
	}
	return runner.DistroUnknown, nil
}

// DecodeWSLOutput decodes wsl.exe output that may be UTF-16LE (with or without BOM) or UTF-8.
func DecodeWSLOutput(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeUTF16LE(raw[2:])
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		return string(raw[3:])
	}
	if looksLikeUTF16LE(raw) {
		return decodeUTF16LE(raw)
	}
	return string(raw)
}

func looksLikeUTF16LE(raw []byte) bool {
	if len(raw) < 2 || len(raw)%2 != 0 {
		return false
	}
	n := len(raw)
	if n > 64 {
		n = 64
	}
	oddZero := 0
	evenZero := 0
	pairs := n / 2
	for i := 0; i < n; i += 2 {
		if raw[i] == 0 {
			evenZero++
		}
		if raw[i+1] == 0 {
			oddZero++
		}
	}
	return oddZero > pairs/2 && evenZero == 0
}

func decodeUTF16LE(raw []byte) string {
	n := len(raw) / 2
	u16 := make([]uint16, 0, n)
	for i := 0; i+1 < len(raw); i += 2 {
		v := binary.LittleEndian.Uint16(raw[i : i+2])
		if v == 0 {
			continue
		}
		u16 = append(u16, v)
	}
	return string(utf16.Decode(u16))
}

// ParseWSLListVerbose parses the table emitted by `wsl.exe --list --verbose`.
func ParseWSLListVerbose(raw []byte) []DistroInfo {
	text := strings.ReplaceAll(DecodeWSLOutput(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	var out []DistroInfo
	headerSkipped := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !headerSkipped {
			headerSkipped = true
			// Header row ends with non-digit column label (e.g. "VERSION").
			fields := strings.Fields(trimmed)
			if len(fields) >= 3 && !isDigits(fields[len(fields)-1]) {
				continue
			}
		}
		info, ok := parseVerboseRow(trimmed)
		if ok {
			out = append(out, info)
		}
	}
	return out
}

func parseVerboseRow(trimmed string) (DistroInfo, bool) {
	isDefault := false
	if strings.HasPrefix(trimmed, "*") {
		isDefault = true
		trimmed = strings.TrimSpace(trimmed[1:])
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 3 {
		return DistroInfo{}, false
	}
	version := fields[len(fields)-1]
	if !isDigits(version) {
		return DistroInfo{}, false
	}
	rawState := fields[len(fields)-2]
	// Reconstruct distro name (supporting rare spaces in distro names) by stripping trailing state+version.
	idxVer := strings.LastIndex(trimmed, version)
	beforeVer := strings.TrimRight(trimmed[:idxVer], " \t")
	idxState := strings.LastIndex(beforeVer, rawState)
	if idxState <= 0 {
		return DistroInfo{}, false
	}
	name := strings.TrimSpace(beforeVer[:idxState])
	if name == "" {
		return DistroInfo{}, false
	}
	return DistroInfo{
		Name:    name,
		State:   parseDistroStateWord(rawState),
		Raw:     rawState,
		Version: version,
		Default: isDefault,
	}, true
}

func parseDistroStateWord(word string) runner.DistroState {
	switch strings.ToLower(strings.TrimSpace(word)) {
	case "running":
		return runner.DistroRunning
	case "stopped":
		return runner.DistroStopped
	default:
		return runner.DistroUnknown
	}
}

// ParseWSLListQuiet parses the distro-per-line output of `wsl.exe --list --quiet`.
func ParseWSLListQuiet(raw []byte) []string {
	text := strings.ReplaceAll(DecodeWSLOutput(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	var names []string
	for _, line := range lines {
		name := strings.TrimSpace(line)
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

package wslprobe

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

type DistroState string

const (
	DistroRunning DistroState = "running"
	DistroStopped DistroState = "stopped"
	DistroUnknown DistroState = "unknown"
)

type DistroInfo struct {
	Name    string
	State   DistroState
	Raw     string
	Version string
	Default bool
}

// RunHidden executes wslExe with hidden window and WSL_UTF8=1, returning stdout bytes.
func RunHidden(ctx context.Context, wslExe string, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	exe := strings.TrimSpace(wslExe)
	if exe == "" {
		exe = "wsl.exe"
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	procutil.HideWindow(cmd)
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(DecodeOutput(stderr.Bytes()))
		if msg != "" {
			return nil, fmt.Errorf("%s %s: %w (%s)", exe, strings.Join(args, " "), err, msg)
		}
		return nil, fmt.Errorf("%s %s: %w", exe, strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

// ParseListVerbose parses output of `wsl.exe --list --verbose` without waking stopped distros.
func ParseListVerbose(raw []byte) []DistroInfo {
	text := strings.ReplaceAll(DecodeOutput(raw), "\r\n", "\n")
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
			fields := strings.Fields(trimmed)
			if len(fields) >= 3 && !isDigits(fields[len(fields)-1]) {
				continue
			}
		}
		if info, ok := parseVerboseRow(trimmed); ok {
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

func parseDistroStateWord(word string) DistroState {
	switch strings.ToLower(strings.TrimSpace(word)) {
	case "running":
		return DistroRunning
	case "stopped":
		return DistroStopped
	default:
		return DistroUnknown
	}
}

// ParseListQuiet parses output of `wsl.exe --list --quiet` or `--running --quiet`.
func ParseListQuiet(raw []byte) []string {
	text := strings.ReplaceAll(DecodeOutput(raw), "\r\n", "\n")
	var names []string
	for _, line := range strings.Split(text, "\n") {
		if name := strings.TrimSpace(line); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// DecodeOutput decodes UTF-16LE (with or without BOM) or UTF-8 bytes returned by wsl.exe.
func DecodeOutput(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return DecodeUTF16LE(raw[2:])
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		return string(raw[3:])
	}
	if looksLikeUTF16LE(raw) {
		return DecodeUTF16LE(raw)
	}
	if !utf8.Valid(raw) && bytes.IndexByte(raw, 0) >= 0 {
		return string(bytes.ReplaceAll(raw, []byte{0}, nil))
	}
	return string(raw)
}

func looksLikeUTF16LE(raw []byte) bool {
	if len(raw) < 2 || len(raw)%2 != 0 {
		return false
	}
	n := min(len(raw), 64)
	oddZero, evenZero := 0, 0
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

// DecodeUTF16LE decodes little-endian UTF-16 bytes while stripping embedded NUL code units.
func DecodeUTF16LE(raw []byte) string {
	u16 := make([]uint16, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		if v := binary.LittleEndian.Uint16(raw[i : i+2]); v != 0 {
			u16 = append(u16, v)
		}
	}
	return string(utf16.Decode(u16))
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

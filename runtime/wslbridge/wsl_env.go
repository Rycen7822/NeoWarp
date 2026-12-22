package wslbridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

// WSLENVEntry describes one host-to-WSL environment forwarding entry.
type WSLENVEntry struct {
	Name  string
	Value string
	Flags string
}

func clearedWSLENVKeys(vars []WSLENVEntry) map[string]struct{} {
	nonEmpty := make(map[string]struct{}, len(vars))
	for _, entry := range vars {
		name := strings.TrimSpace(entry.Name)
		if name == "" || strings.ContainsAny(name, "=:/\r\n\x00") {
			continue
		}
		if entry.Value != "" {
			nonEmpty[strings.ToUpper(name)] = struct{}{}
		}
	}
	var cleared map[string]struct{}
	for _, entry := range vars {
		name := strings.TrimSpace(entry.Name)
		if name == "" || entry.Value != "" || strings.ContainsAny(name, "=:/\r\n\x00") {
			continue
		}
		key := strings.ToUpper(name)
		if _, active := nonEmpty[key]; active {
			continue
		}
		if cleared == nil {
			cleared = make(map[string]struct{}, 2)
		}
		cleared[key] = struct{}{}
	}
	return cleared
}

// BuildWSLENV merges vars into an existing WSLENV string using single-slash
// flags (such as /u, /p, /pu) without duplicating keys, clobbering existing
// entries, or forwarding variables with empty host values.
func BuildWSLENV(existing string, vars []WSLENVEntry) string {
	cleared := clearedWSLENVKeys(vars)
	seen := make(map[string]struct{}, len(vars)+4)
	parts := make([]string, 0, len(vars)+4)

	for _, raw := range strings.Split(existing, ":") {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		varName := item
		rawFlags := ""
		hasSlash := false
		if slash := strings.IndexByte(item, '/'); slash >= 0 {
			varName = item[:slash]
			rawFlags = item[slash+1:]
			hasSlash = true
		}
		varName = strings.TrimSpace(varName)
		if varName == "" {
			continue
		}
		key := strings.ToUpper(varName)
		if _, drop := cleared[key]; drop {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if hasSlash {
			flags := normalizeWSLENVFlags(rawFlags)
			if flags == "" {
				parts = append(parts, varName)
			} else {
				parts = append(parts, varName+"/"+flags)
			}
		} else {
			parts = append(parts, varName)
		}
	}

	for _, entry := range vars {
		name := strings.TrimSpace(entry.Name)
		if name == "" || strings.ContainsAny(name, "=:/\r\n\x00") {
			continue
		}
		if entry.Value == "" {
			continue
		}
		key := strings.ToUpper(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		flags := normalizeWSLENVFlags(entry.Flags)
		if flags == "" {
			parts = append(parts, name)
		} else {
			parts = append(parts, name+"/"+flags)
		}
	}

	return strings.Join(parts, ":")
}

func normalizeWSLENVFlags(raw string) string {
	const valid = "pluw"
	var seen [len(valid)]bool
	var out strings.Builder
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch == '/' || ch == ' ' || ch == '\t' {
			continue
		}
		if ch >= 'A' && ch <= 'Z' {
			ch += 'a' - 'A'
		}
		idx := strings.IndexByte(valid, ch)
		if idx < 0 || seen[idx] {
			continue
		}
		seen[idx] = true
		out.WriteByte(ch)
	}
	return out.String()
}

// ApplyWSLENV merges non-empty vars and the computed WSLENV value into baseEnv
// without mutating the caller's slice.
func ApplyWSLENV(baseEnv []string, vars []WSLENVEntry) []string {
	cleared := clearedWSLENVKeys(vars)
	out := make([]string, 0, len(baseEnv)+len(vars)+1)
	existingWSLENV := ""
	indexByKey := make(map[string]int, len(baseEnv))

	for _, kv := range baseEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			out = append(out, kv)
			continue
		}
		upper := strings.ToUpper(k)
		if upper == "WSLENV" {
			if v != "" {
				if existingWSLENV == "" {
					existingWSLENV = v
				} else {
					existingWSLENV += ":" + v
				}
			}
			continue
		}
		if _, drop := cleared[upper]; drop {
			continue
		}
		indexByKey[upper] = len(out)
		out = append(out, kv)
	}

	for _, entry := range vars {
		name := strings.TrimSpace(entry.Name)
		if name == "" || entry.Value == "" || strings.ContainsAny(name, "=:/\r\n\x00") {
			continue
		}
		upper := strings.ToUpper(name)
		kv := name + "=" + entry.Value
		if idx, ok := indexByKey[upper]; ok {
			out[idx] = kv
		} else {
			indexByKey[upper] = len(out)
			out = append(out, kv)
		}
	}

	merged := BuildWSLENV(existingWSLENV, vars)
	if merged != "" {
		out = append(out, "WSLENV="+merged)
	}
	return out
}

// DistroState describes the observed runtime state of a WSL distribution.
type DistroState string

const (
	// DistroStateRunning indicates the distribution is currently running.
	DistroStateRunning DistroState = "running"
	// DistroStateStopped indicates the distribution is stopped or not running.
	DistroStateStopped DistroState = "stopped"
	// DistroStateUnknown indicates the distribution state could not be determined.
	DistroStateUnknown DistroState = "unknown"
)

// DistroStateProbe inspects WSL distribution state without starting stopped
// distributions.
type DistroStateProbe interface {
	DistroState(ctx context.Context, distro string) (DistroState, error)
}

// DistroStateProbeFunc adapts a function to DistroStateProbe.
type DistroStateProbeFunc func(ctx context.Context, distro string) (DistroState, error)

// DistroState invokes f.
func (f DistroStateProbeFunc) DistroState(ctx context.Context, distro string) (DistroState, error) {
	return f(ctx, distro)
}

// ExecDistroStateProbe queries `wsl.exe --list --running --quiet` with
// HideWindow enabled so stopped distributions are never woken.
type ExecDistroStateProbe struct {
	WSLExe string
}

// DistroState returns DistroStateRunning if distro appears in the running list,
// or DistroStateStopped otherwise.
func (p ExecDistroStateProbe) DistroState(ctx context.Context, distro string) (DistroState, error) {
	if strings.TrimSpace(distro) == "" {
		return DistroStateUnknown, errors.New("wslbridge: empty distro name")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	exe := strings.TrimSpace(p.WSLExe)
	if exe == "" {
		exe = "wsl.exe"
	}
	cmd := exec.CommandContext(ctx, exe, "--list", "--running", "--quiet")
	procutil.HideWindow(cmd)
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(decodeWSLText(stderr.Bytes()))
		if msg != "" {
			return DistroStateUnknown, fmt.Errorf("wslbridge: probe running distros: %w (%s)", err, msg)
		}
		return DistroStateUnknown, fmt.Errorf("wslbridge: probe running distros: %w", err)
	}
	for _, line := range strings.Split(strings.ReplaceAll(decodeWSLText(stdout.Bytes()), "\r\n", "\n"), "\n") {
		if strings.EqualFold(strings.TrimSpace(line), strings.TrimSpace(distro)) {
			return DistroStateRunning, nil
		}
	}
	return DistroStateStopped, nil
}

// IsDistroRunning reports whether distro is currently running using probe
// (defaulting to ExecDistroStateProbe when nil) without ever booting a stopped
// distribution.
func IsDistroRunning(ctx context.Context, probe DistroStateProbe, distro string) (bool, error) {
	if strings.TrimSpace(distro) == "" {
		return false, errors.New("wslbridge: empty distro name")
	}
	if probe == nil {
		probe = ExecDistroStateProbe{}
	}
	state, err := probe.DistroState(ctx, distro)
	if err != nil {
		return false, err
	}
	return state == DistroStateRunning, nil
}

// ShouldSpawnBridge enforces gateSpawns for background health checks: when
// gateSpawns is true, it only permits spawning if distro is already running.
func ShouldSpawnBridge(ctx context.Context, probe DistroStateProbe, distro string, gateSpawns bool) (bool, error) {
	if !gateSpawns {
		return true, nil
	}
	return IsDistroRunning(ctx, probe, distro)
}

func decodeWSLText(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeUTF16LE(raw[2:])
	}
	if bytes.IndexByte(raw, 0) >= 0 && len(raw)%2 == 0 {
		return decodeUTF16LE(raw)
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(raw) {
		return string(raw)
	}
	return string(bytes.ReplaceAll(raw, []byte{0}, nil))
}

func decodeUTF16LE(raw []byte) string {
	n := len(raw) / 2
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	return string(utf16.Decode(u16))
}

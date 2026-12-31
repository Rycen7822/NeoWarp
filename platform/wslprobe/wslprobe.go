package wslprobe

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

const DefaultCacheTTL = 2 * time.Second

type distrosCacheEntry struct {
	at      time.Time
	distros []DistroInfo
}

type distrosFlight struct {
	done    chan struct{}
	distros []DistroInfo
	err     error
}

type runningCacheEntry struct {
	at    time.Time
	names []string
}

type runningFlight struct {
	done  chan struct{}
	names []string
	err   error
}

var (
	probeCacheMu   sync.Mutex
	distrosCache   = make(map[string]distrosCacheEntry)
	distrosFlights = make(map[string]*distrosFlight)
	runningCache   = make(map[string]runningCacheEntry)
	runningFlights = make(map[string]*runningFlight)
)

func normalizeWSLExeKey(wslExe string) string {
	exe := strings.TrimSpace(wslExe)
	if exe == "" {
		return "wsl.exe"
	}
	return exe
}

func ListDistrosCached(ctx context.Context, wslExe string, ttl time.Duration) ([]DistroInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	exe := normalizeWSLExeKey(wslExe)
	key := strings.ToLower(exe)
	now := time.Now()

	probeCacheMu.Lock()
	if ent, ok := distrosCache[key]; ok && now.Sub(ent.at) < ttl {
		out := slices.Clone(ent.distros)
		probeCacheMu.Unlock()
		return out, nil
	}
	if fl, ok := distrosFlights[key]; ok {
		probeCacheMu.Unlock()
		select {
		case <-fl.done:
			if fl.err != nil {
				return nil, fl.err
			}
			return slices.Clone(fl.distros), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	fl := &distrosFlight{done: make(chan struct{})}
	distrosFlights[key] = fl
	probeCacheMu.Unlock()

	go func() {
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		raw, err := RunHidden(probeCtx, exe, "--list", "--verbose")
		cancel()
		var parsed []DistroInfo
		if err == nil {
			parsed = ParseListVerbose(raw)
		}
		probeCacheMu.Lock()
		fl.distros = parsed
		fl.err = err
		if err == nil {
			distrosCache[key] = distrosCacheEntry{at: time.Now(), distros: parsed}
		}
		delete(distrosFlights, key)
		probeCacheMu.Unlock()
		close(fl.done)
	}()

	select {
	case <-fl.done:
		if fl.err != nil {
			return nil, fl.err
		}
		return slices.Clone(fl.distros), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func ListRunningQuietCached(ctx context.Context, wslExe string, ttl time.Duration) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	exe := normalizeWSLExeKey(wslExe)
	key := strings.ToLower(exe)
	now := time.Now()

	probeCacheMu.Lock()
	if ent, ok := runningCache[key]; ok && now.Sub(ent.at) < ttl {
		out := slices.Clone(ent.names)
		probeCacheMu.Unlock()
		return out, nil
	}
	if fl, ok := runningFlights[key]; ok {
		probeCacheMu.Unlock()
		select {
		case <-fl.done:
			if fl.err != nil {
				return nil, fl.err
			}
			return slices.Clone(fl.names), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	fl := &runningFlight{done: make(chan struct{})}
	runningFlights[key] = fl
	probeCacheMu.Unlock()

	go func() {
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		raw, err := RunHidden(probeCtx, exe, "--list", "--running", "--quiet")
		cancel()
		var parsed []string
		if err == nil {
			parsed = ParseListQuiet(raw)
		}
		probeCacheMu.Lock()
		fl.names = parsed
		fl.err = err
		if err == nil {
			runningCache[key] = runningCacheEntry{at: time.Now(), names: parsed}
		}
		delete(runningFlights, key)
		probeCacheMu.Unlock()
		close(fl.done)
	}()

	select {
	case <-fl.done:
		if fl.err != nil {
			return nil, fl.err
		}
		return slices.Clone(fl.names), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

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

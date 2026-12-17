// Package procspawn provides pure-Go cross-platform CLI process resolution,
// Windows .cmd shim bypass, anti-CWD-hijack PATH lookup, case-insensitive env
// deduplication, sibling Node PATH pairing, and WSL launch hygiene atop
// internal/procutil.StartInJob.
package procspawn

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// EnvLookup returns the first matching value for key in an environ slice.
func EnvLookup(env []string, key string, caseInsensitive bool) (string, bool) {
	for _, entry := range env {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			continue
		}
		k := entry[:eq]
		if (caseInsensitive && strings.EqualFold(k, key)) || (!caseInsensitive && k == key) {
			return entry[eq+1:], true
		}
	}
	return "", false
}

// OverlayEnv merges overrides onto base while removing deleteKeys and
// deduplicating keys (case-insensitively on Windows so inherited alternate-case
// keys cannot shadow explicit overrides).
func OverlayEnv(base []string, overrides map[string]string, deleteKeys []string, caseInsensitive bool) []string {
	norm := func(k string) string {
		if caseInsensitive {
			return strings.ToUpper(k)
		}
		return k
	}
	drop := make(map[string]struct{}, len(deleteKeys)+len(overrides))
	for _, k := range deleteKeys {
		if k != "" {
			drop[norm(k)] = struct{}{}
		}
	}
	for k := range overrides {
		if k != "" {
			drop[norm(k)] = struct{}{}
		}
	}

	out := make([]string, 0, len(base)+len(overrides))
	seen := make(map[string]struct{}, len(base))
	for _, entry := range base {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			continue
		}
		nk := norm(entry[:eq])
		if _, removed := drop[nk]; removed {
			continue
		}
		if _, dup := seen[nk]; dup {
			continue
		}
		seen[nk] = struct{}{}
		out = append(out, entry)
	}

	overrideKeys := make([]string, 0, len(overrides))
	for k := range overrides {
		if k != "" {
			overrideKeys = append(overrideKeys, k)
		}
	}
	sort.Strings(overrideKeys)
	for _, k := range overrideKeys {
		nk := norm(k)
		if _, dup := seen[nk]; dup {
			continue
		}
		seen[nk] = struct{}{}
		out = append(out, k+"="+overrides[k])
	}
	return out
}

// WithSiblingNodeOnPath prepends executable's directory to PATH when a sibling
// node runtime exists alongside a JS CLI (e.g. nvm/fnm/volta installations).
func WithSiblingNodeOnPath(executable string, env []string, goos string) []string {
	return withSiblingNodeOnPath(executable, env, goos, defaultIsRegularFile)
}

func withSiblingNodeOnPath(
	executable string,
	env []string,
	goos string,
	isFile func(string) bool,
) []string {
	if strings.TrimSpace(executable) == "" {
		return env
	}
	dir := filepath.Dir(executable)
	if dir == "" || dir == "." {
		return env
	}
	nodeName := "node"
	sep := ":"
	ci := false
	if goos == "windows" {
		nodeName = "node.exe"
		sep = ";"
		ci = true
	}
	if !isFile(filepath.Join(dir, nodeName)) {
		return env
	}
	curPath, _ := EnvLookup(env, "PATH", ci)
	if pathAlreadyStartsWith(curPath, dir, sep, ci) {
		return env
	}
	nextPath := dir
	if curPath != "" {
		nextPath = dir + sep + curPath
	}
	return OverlayEnv(env, map[string]string{"PATH": nextPath}, nil, ci)
}

func pathAlreadyStartsWith(pathVal, dir, sep string, ci bool) bool {
	if pathVal == "" {
		return false
	}
	first := pathVal
	if idx := strings.Index(pathVal, sep); idx >= 0 {
		first = pathVal[:idx]
	}
	first = strings.Trim(strings.TrimSpace(first), `"`)
	if ci {
		return strings.EqualFold(filepath.Clean(first), filepath.Clean(dir))
	}
	return filepath.Clean(first) == filepath.Clean(dir)
}

func defaultIsRegularFile(p string) bool {
	st, err := os.Stat(p)
	if err == nil {
		return !st.IsDir()
	}
	if os.IsNotExist(err) {
		return false
	}
	lst, lerr := os.Lstat(p)
	return lerr == nil && !lst.IsDir()
}

package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	// MaxHashedConfigBytes caps SHA-256 hashing of config files; larger files fall back to stat.
	MaxHashedConfigBytes = 1 << 20
	maxWrapperReadBytes  = 16384
)

var (
	reCatalogEnv = regexp.MustCompile(
		`(?i)^(?:OPENAI|CODEX|ANTHROPIC|CLAUDE|OPENCODE|PI|GROK|XAI|GEMINI|GOOGLE|AWS|AZURE|ANTIGRAVITY|AGY)_|` +
			`_(?:API_KEY|AUTH_TOKEN|ACCESS_TOKEN|BASE_URL|ENDPOINT)$`,
	)
	reCmdJSWrapper = regexp.MustCompile(`(?i)["']?((?:%~dp0|%dp0%)[\\/]?[^"'%*\r\n]+?\.[cm]?js)["']?`)
	reCmdExeWrap   = regexp.MustCompile(`(?i)["']?((?:%~dp0|%dp0%)[\\/]?[^"'%*\r\n]+?\.exe)["']?`)
	reJSStubTarget = regexp.MustCompile(`(?:createRequire\([^)]*\)|require|import)\s*\(\s*["'](\.[^"'\r\n]+?\.[cm]?js)["']\s*\)`)
	rePosixBasedir = regexp.MustCompile(`(?i)^(?:\$basedir(?:_abs|_win)?|\$\{basedir(?:_abs|_win)?\})([\\/].+)$`)
	packageSubdirs = map[string]struct{}{
		"bundle": {}, "dist": {}, "bin": {}, "lib": {}, "cli": {}, "build": {}, "out": {},
	}
)

// InputStampSpec describes the local inputs that determine whether a cached CLI
// model listing is still fresh without spawning the CLI.
type InputStampSpec struct {
	ExecutablePath string
	ConfigPaths    []string
	Env            []string
	ExtraParts     []string
}

// ComputeInputStamp computes a deterministic SHA-256 fingerprint over the
// resolved executable, wrapper/stub targets, owning package.json, whitelisted
// auth environment variables, and bounded config file contents.
func ComputeInputStamp(spec InputStampSpec) (string, error) {
	parts := make([]string, 0, 8+len(spec.ConfigPaths)+len(spec.ExtraParts))
	if exe := strings.TrimSpace(spec.ExecutablePath); exe != "" {
		exeStamps := stampExecutable(exe)
		parts = append(parts, exeStamps...)
	}

	sortedConfigs := append([]string(nil), spec.ConfigPaths...)
	sort.Strings(sortedConfigs)
	for _, cfgPath := range sortedConfigs {
		if strings.TrimSpace(cfgPath) == "" {
			continue
		}
		parts = append(parts, stampConfigFile(cfgPath))
	}

	envEntries := filterAndHashCatalogEnv(spec.Env)
	parts = append(parts, envEntries...)
	parts = append(parts, spec.ExtraParts...)

	raw, err := json.Marshal(parts)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func stampExecutable(exePath string) []string {
	resolved := resolveRealOrClean(exePath)
	stamps := []string{"exe:" + fileStatStamp(resolved)}
	effective := resolved
	if target := resolveWrapperTarget(resolved); target != "" && target != resolved {
		resolvedTarget := resolveRealOrClean(target)
		stamps = append(stamps, "wrap:"+fileStatStamp(resolvedTarget))
		effective = resolvedTarget
		if stubTarget := resolveJSStubTarget(resolvedTarget); stubTarget != "" && stubTarget != resolvedTarget {
			resolvedStub := resolveRealOrClean(stubTarget)
			stamps = append(stamps, "stub:"+fileStatStamp(resolvedStub))
			effective = resolvedStub
		}
	}
	if pkgPath := findOwningPackageJSON(effective); pkgPath != "" {
		stamps = append(stamps, "pkg:"+stampConfigFile(pkgPath))
	}
	return stamps
}

func resolveRealOrClean(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(real)
	}
	return filepath.Clean(p)
}

func fileStatStamp(p string) string {
	info, err := os.Stat(p)
	if err != nil {
		return p + ":missing"
	}
	return p + ":" + strconv.FormatInt(info.Size(), 10) + ":" + strconv.FormatInt(info.ModTime().UTC().UnixNano(), 10)
}

func stampConfigFile(p string) string {
	resolved := resolveRealOrClean(p)
	info, err := os.Stat(resolved)
	if err != nil {
		return "cfg:" + resolved + ":missing"
	}
	if !info.Mode().IsRegular() || info.Size() > MaxHashedConfigBytes {
		return "cfg-stat:" + fileStatStamp(resolved)
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "cfg-stat:" + fileStatStamp(resolved)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, MaxHashedConfigBytes+1)); err != nil {
		return "cfg-stat:" + fileStatStamp(resolved)
	}
	return "cfg-sha:" + resolved + ":" + hex.EncodeToString(h.Sum(nil))
}

func resolveWrapperTarget(wrapperPath string) string {
	text, ok := readSmallTextFile(wrapperPath, maxWrapperReadBytes)
	if !ok {
		return ""
	}
	dir := filepath.Dir(wrapperPath)
	if strings.HasPrefix(text, "#!") {
		lines := strings.Split(text, "\n")
		for i := len(lines) - 1; i >= 1; i-- {
			trimmed := strings.TrimSpace(lines[i])
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			fields := strings.Fields(trimmed)
			if len(fields) < 2 || fields[0] != "exec" {
				continue
			}
			for _, tok := range fields[1:] {
				unq := strings.Trim(tok, `"'`)
				if m := rePosixBasedir.FindStringSubmatch(unq); len(m) == 2 {
					return filepath.Clean(filepath.Join(dir, m[1]))
				}
			}
		}
		return matchJSStubTarget(wrapperPath, text)
	}
	if m := reCmdJSWrapper.FindStringSubmatch(text); len(m) == 2 {
		return expandCmdDP0(m[1], dir)
	}
	for _, m := range reCmdExeWrap.FindAllStringSubmatch(text, -1) {
		cand := expandCmdDP0(m[1], dir)
		base := strings.ToLower(filepath.Base(cand))
		if cand != "" && base != "node.exe" && base != "nodejs.exe" && base != "bun.exe" && base != "deno.exe" {
			return cand
		}
	}
	if isJSFile(wrapperPath) {
		return matchJSStubTarget(wrapperPath, text)
	}
	return ""
}

func isJSFile(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".js", ".mjs", ".cjs":
		return true
	default:
		return false
	}
}

func matchJSStubTarget(stubPath, text string) string {
	if m := reJSStubTarget.FindStringSubmatch(text); len(m) == 2 {
		return filepath.Clean(filepath.Join(filepath.Dir(stubPath), m[1]))
	}
	return ""
}

func resolveJSStubTarget(stubPath string) string {
	if !isJSFile(stubPath) {
		return ""
	}
	text, ok := readSmallTextFile(stubPath, maxWrapperReadBytes)
	if !ok {
		return ""
	}
	return matchJSStubTarget(stubPath, text)
}

func expandCmdDP0(token, wrapperDir string) string {
	s := token
	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "%~dp0"):
		s = s[5:]
	case strings.HasPrefix(lower, "%dp0%"):
		s = s[5:]
	default:
		return ""
	}
	s = strings.TrimLeft(s, `\/`)
	if strings.ContainsAny(s, "%$`") {
		return ""
	}
	return filepath.Clean(filepath.Join(wrapperDir, filepath.FromSlash(strings.ReplaceAll(s, `\`, "/"))))
}

func findOwningPackageJSON(targetPath string) string {
	dir := filepath.Dir(targetPath)
	for depth := 0; depth <= 2; depth++ {
		cand := filepath.Join(dir, "package.json")
		if info, err := os.Stat(cand); err == nil && info.Mode().IsRegular() {
			return cand
		}
		base := strings.ToLower(filepath.Base(dir))
		if _, ok := packageSubdirs[base]; !ok {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func readSmallTextFile(p string, maxBytes int64) (string, bool) {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxBytes {
		return "", false
	}
	raw, err := os.ReadFile(p)
	if err != nil || bytes.IndexByte(raw, 0) >= 0 {
		return "", false
	}
	return string(raw), true
}

func filterAndHashCatalogEnv(env []string) []string {
	merged := make(map[string]string)
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !reCatalogEnv.MatchString(k) {
			continue
		}
		merged[strings.ToUpper(k)] = v
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		sum := sha256.Sum256([]byte(merged[k]))
		out = append(out, "env:"+k+"="+hex.EncodeToString(sum[:]))
	}
	return out
}

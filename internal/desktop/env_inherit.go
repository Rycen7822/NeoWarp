package desktop

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/config"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/wslbridge"
)

type LocalShellProfile struct {
	ID      string
	Label   string
	Kind    termcontract.ShellKind
	Command []string
}

var allowedInheritedLiveEnvKeys = map[string]struct{}{
	"CONDA_DEFAULT_ENV":      {},
	"CONDA_PREFIX":           {},
	"CONDA_SHLVL":            {},
	"CONDA_PROMPT_MODIFIER":  {},
	"VIRTUAL_ENV":            {},
	"UV_PROJECT_ENVIRONMENT": {},
	"UV_PYTHON":              {},
	"NVM_BIN":                {},
	"NVM_DIR":                {},
	"NODE_ENV":               {},
	"NPM_CONFIG_PREFIX":      {},
	"NPM_CONFIG_CACHE":       {},
	"PNPM_HOME":              {},
	"FNM_MULTISHELL_PATH":    {},
	"VOLTA_HOME":             {},
	"PYENV_VERSION":          {},
	"GOROOT":                 {},
	"GOPATH":                 {},
	"RUSTUP_TOOLCHAIN":       {},
}

var (
	localShellProfilesMu   sync.RWMutex
	localShellProfilesPATH string
	localShellProfilesBase []LocalShellProfile
)

func DetectLocalShellProfiles(st config.Settings) []LocalShellProfile {
	pathVal := os.Getenv("PATH")
	localShellProfilesMu.RLock()
	cached := localShellProfilesBase
	hit := cached != nil && localShellProfilesPATH == pathVal
	localShellProfilesMu.RUnlock()

	if !hit {
		cached = scanLocalShellProfiles()
		localShellProfilesMu.Lock()
		localShellProfilesPATH = pathVal
		localShellProfilesBase = cached
		localShellProfilesMu.Unlock()
	}

	profiles := make([]LocalShellProfile, len(cached), len(cached)+1)
	copy(profiles, cached)
	if custom := strings.TrimSpace(st.CustomShellPath); custom != "" {
		profiles = append(profiles, LocalShellProfile{
			ID:      "custom",
			Label:   "Custom Shell",
			Kind:    inferShellKindFromPath(custom),
			Command: []string{custom},
		})
	}
	return profiles
}

func scanLocalShellProfiles() []LocalShellProfile {
	type shellCandidate struct {
		id    string
		label string
		bin   string
		kind  termcontract.ShellKind
	}
	var candidates []shellCandidate
	if runtime.GOOS == "windows" {
		candidates = []shellCandidate{
			{id: "pwsh", label: "PowerShell 7", bin: "pwsh", kind: termcontract.ShellPwsh},
			{id: "powershell", label: "Windows PowerShell", bin: "powershell", kind: termcontract.ShellPwsh},
			{id: "cmd", label: "Command Prompt", bin: "cmd.exe", kind: termcontract.ShellCmd},
		}
	} else {
		candidates = []shellCandidate{
			{id: "zsh", label: "Zsh", bin: "zsh", kind: termcontract.ShellZsh},
			{id: "bash", label: "Bash", bin: "bash", kind: termcontract.ShellBash},
			{id: "fish", label: "Fish", bin: "fish", kind: termcontract.ShellFish},
			{id: "pwsh", label: "PowerShell 7", bin: "pwsh", kind: termcontract.ShellPwsh},
		}
	}

	profiles := make([]LocalShellProfile, 0, len(candidates)+1)
	for _, c := range candidates {
		if p, err := exec.LookPath(c.bin); err == nil {
			profiles = append(profiles, LocalShellProfile{
				ID:      c.id,
				Label:   c.label,
				Kind:    c.kind,
				Command: []string{p},
			})
		}
	}
	if runtime.GOOS == "windows" {
		if gb := detectGitBashPath(); gb != "" {
			profiles = append(profiles, LocalShellProfile{
				ID:      "git-bash",
				Label:   "Git Bash",
				Kind:    termcontract.ShellBash,
				Command: []string{gb, "--login", "-i"},
			})
		}
	}
	return profiles
}

func detectGitBashPath() string {
	var candidates []string
	if gitPath, err := exec.LookPath("git"); err == nil && strings.TrimSpace(gitPath) != "" {
		gitDir := filepath.Dir(gitPath)
		candidates = append(candidates,
			filepath.Join(filepath.Dir(gitDir), "bin", "bash.exe"),
			filepath.Join(gitDir, "bash.exe"),
		)
	}
	candidates = append(candidates,
		`C:\Program Files\Git\bin\bash.exe`,
		`C:\Program Files (x86)\Git\bin\bash.exe`,
	)
	for _, cand := range candidates {
		if envFileExists(cand) {
			return cand
		}
	}
	return ""
}

func inferShellKindFromPath(p string) termcontract.ShellKind {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")))
	switch base {
	case "pwsh", "pwsh.exe", "powershell", "powershell.exe":
		return termcontract.ShellPwsh
	case "bash", "bash.exe":
		return termcontract.ShellBash
	case "zsh":
		return termcontract.ShellZsh
	case "fish":
		return termcontract.ShellFish
	case "cmd", "cmd.exe":
		return termcontract.ShellCmd
	case "sh":
		return termcontract.ShellSh
	default:
		return termcontract.ShellUnknown
	}
}

func ResolveInheritedEnv(
	cwd string,
	host termcontract.HostTarget,
	liveEnv map[string]string,
	baseEnv map[string]string,
) (map[string]string, []string) {
	out := make(map[string]string)
	for k, v := range baseEnv {
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		if strings.EqualFold(key, "PATH") {
			out["PATH"] = v
			continue
		}
		out[key] = v
	}

	if host == termcontract.HostWSL {
		return resolveInheritedWSLEnv(out, liveEnv)
	}

	for k, v := range liveEnv {
		key := strings.TrimSpace(k)
		if key == "" || v == "" || !isAllowedInheritedLiveKey(key) {
			continue
		}
		if runtime.GOOS == "windows" && isPOSIXPathEnvValue(v) {
			continue
		}
		out[key] = v
	}

	cleanCWD := strings.TrimSpace(cwd)
	prependPaths := make([]string, 0, 10)
	badges := make([]string, 0, 6)
	badgeSeen := make(map[string]bool)
	addBadge := func(b string) {
		b = strings.TrimSpace(b)
		if b == "" || badgeSeen[b] {
			return
		}
		badgeSeen[b] = true
		badges = append(badges, b)
	}

	condaPrefix := strings.TrimSpace(lookupEnvCI(liveEnv, "CONDA_PREFIX"))
	if runtime.GOOS == "windows" && isPOSIXPathEnvValue(condaPrefix) {
		condaPrefix = ""
	}
	condaFromDir := false
	if condaPrefix == "" && cleanCWD != "" {
		cand := filepath.Join(cleanCWD, ".conda")
		if envDirExists(cand) {
			condaPrefix = cand
			condaFromDir = true
		}
	}
	if condaPrefix == "" {
		if baseEnv != nil {
			condaPrefix = strings.TrimSpace(lookupEnvCI(baseEnv, "CONDA_PREFIX"))
		} else {
			condaPrefix = strings.TrimSpace(os.Getenv("CONDA_PREFIX"))
		}
	}
	if condaPrefix != "" {
		out["CONDA_PREFIX"] = condaPrefix
		condaName := strings.TrimSpace(lookupEnvCI(liveEnv, "CONDA_DEFAULT_ENV"))
		if condaName == "" && !condaFromDir {
			condaName = strings.TrimSpace(lookupEnvCI(out, "CONDA_DEFAULT_ENV"))
			if condaName == "" && baseEnv == nil {
				condaName = strings.TrimSpace(os.Getenv("CONDA_DEFAULT_ENV"))
			}
		}
		if condaName == "" {
			condaName = filepath.Base(condaPrefix)
		}
		out["CONDA_DEFAULT_ENV"] = condaName
		if strings.TrimSpace(lookupEnvCI(out, "CONDA_SHLVL")) == "" {
			shlvl := ""
			if baseEnv == nil {
				shlvl = strings.TrimSpace(os.Getenv("CONDA_SHLVL"))
			}
			if shlvl == "" {
				shlvl = "1"
			}
			out["CONDA_SHLVL"] = shlvl
		}
		if runtime.GOOS == "windows" {
			prependPaths = append(prependPaths,
				condaPrefix,
				filepath.Join(condaPrefix, "Scripts"),
				filepath.Join(condaPrefix, "Library", "bin"),
			)
		} else {
			prependPaths = append(prependPaths, filepath.Join(condaPrefix, "bin"))
		}
		addBadge("conda:" + condaName)
	}

	venvDir := strings.TrimSpace(lookupEnvCI(liveEnv, "VIRTUAL_ENV"))
	if runtime.GOOS == "windows" && isPOSIXPathEnvValue(venvDir) {
		venvDir = ""
	}
	if venvDir == "" && cleanCWD != "" {
		for _, sub := range []string{".venv", "venv"} {
			cand := filepath.Join(cleanCWD, sub)
			if envDirExists(cand) {
				venvDir = cand
				break
			}
		}
	}
	if venvDir == "" {
		venvDir = strings.TrimSpace(lookupEnvCI(out, "VIRTUAL_ENV"))
	}
	hasUVMarker := strings.TrimSpace(lookupEnvCI(out, "UV_PROJECT_ENVIRONMENT")) != "" ||
		strings.TrimSpace(lookupEnvCI(out, "UV_PYTHON")) != "" ||
		(cleanCWD != "" && (envFileExists(filepath.Join(cleanCWD, "uv.lock")) ||
			envFileExists(filepath.Join(cleanCWD, "pyproject.toml"))))
	if venvDir != "" {
		out["VIRTUAL_ENV"] = venvDir
		if hasUVMarker && strings.TrimSpace(lookupEnvCI(out, "UV_PROJECT_ENVIRONMENT")) == "" {
			out["UV_PROJECT_ENVIRONMENT"] = venvDir
		}
		if runtime.GOOS == "windows" {
			prependPaths = append(prependPaths, filepath.Join(venvDir, "Scripts"))
		} else {
			prependPaths = append(prependPaths, filepath.Join(venvDir, "bin"))
		}
		if hasUVMarker {
			addBadge("uv/.venv")
		} else {
			addBadge(".venv")
		}
	}

	if cleanCWD != "" {
		nmBin := filepath.Join(cleanCWD, "node_modules", ".bin")
		if envDirExists(nmBin) {
			prependPaths = append(prependPaths, nmBin)
			addBadge("npm")
		}
	}
	if nvmBin := strings.TrimSpace(lookupEnvCI(out, "NVM_BIN")); nvmBin != "" && envDirExists(nvmBin) {
		prependPaths = append(prependPaths, nvmBin)
		addBadge("nvm")
	} else if strings.TrimSpace(lookupEnvCI(out, "NVM_DIR")) != "" {
		addBadge("nvm")
	}
	if fnmDir := strings.TrimSpace(lookupEnvCI(out, "FNM_MULTISHELL_PATH")); fnmDir != "" && envDirExists(fnmDir) {
		prependPaths = append(prependPaths, fnmDir)
		addBadge("fnm")
	}
	if pnpmHome := strings.TrimSpace(lookupEnvCI(out, "PNPM_HOME")); pnpmHome != "" && envDirExists(pnpmHome) {
		prependPaths = append(prependPaths, pnpmHome)
		addBadge("pnpm")
	}
	if voltaHome := strings.TrimSpace(lookupEnvCI(out, "VOLTA_HOME")); voltaHome != "" {
		voltaBin := filepath.Join(voltaHome, "bin")
		if envDirExists(voltaBin) {
			prependPaths = append(prependPaths, voltaBin)
			addBadge("volta")
		}
	}

	if len(prependPaths) > 0 {
		existingPath := lookupEnvCI(out, "PATH")
		if existingPath == "" && baseEnv == nil {
			existingPath = os.Getenv("PATH")
		}
		out["PATH"] = prependUniquePathEntries(prependPaths, existingPath)
	}

	return out, badges
}

func resolveInheritedWSLEnv(out map[string]string, liveEnv map[string]string) (map[string]string, []string) {
	wslKeys := make([]string, 0, len(liveEnv))
	for k, v := range liveEnv {
		key := strings.TrimSpace(k)
		if key == "" || v == "" || !isAllowedInheritedLiveKey(key) || isWindowsPathEnvValue(v) {
			continue
		}
		out[key] = v
		wslKeys = append(wslKeys, key)
	}
	sort.Strings(wslKeys)
	var wslenvKeys []string
	for k := range out {
		if strings.EqualFold(k, "WSLENV") {
			wslenvKeys = append(wslenvKeys, k)
		}
	}
	if len(wslKeys) > 0 || len(wslenvKeys) > 0 {
		sort.Strings(wslenvKeys)
		wslenvParts := make([]string, 0, len(wslenvKeys))
		for _, k := range wslenvKeys {
			if trimmed := strings.TrimSpace(out[k]); trimmed != "" {
				wslenvParts = append(wslenvParts, trimmed)
			}
			delete(out, k)
		}
		entries := make([]wslbridge.WSLENVEntry, 0, len(wslKeys))
		for _, k := range wslKeys {
			entries = append(entries, wslbridge.WSLENVEntry{Name: k, Value: out[k], Flags: "u"})
		}
		if merged := wslbridge.BuildWSLENV(strings.Join(wslenvParts, ":"), entries); merged != "" {
			out["WSLENV"] = merged
		}
	}

	badges := make([]string, 0, 5)
	addBadge := func(b string) {
		for _, existing := range badges {
			if existing == b {
				return
			}
		}
		badges = append(badges, b)
	}
	if condaName := strings.TrimSpace(lookupEnvCI(out, "CONDA_DEFAULT_ENV")); condaName != "" {
		addBadge("conda:" + condaName)
	} else if condaPrefix := strings.TrimSpace(lookupEnvCI(out, "CONDA_PREFIX")); condaPrefix != "" {
		addBadge("conda:" + path.Base(strings.ReplaceAll(condaPrefix, `\`, "/")))
	}
	if strings.TrimSpace(lookupEnvCI(out, "UV_PROJECT_ENVIRONMENT")) != "" {
		addBadge("uv/.venv")
	} else if strings.TrimSpace(lookupEnvCI(out, "VIRTUAL_ENV")) != "" {
		addBadge("venv")
	}
	if strings.TrimSpace(lookupEnvCI(out, "NVM_BIN")) != "" || strings.TrimSpace(lookupEnvCI(out, "NVM_DIR")) != "" {
		addBadge("nvm")
	}
	if strings.TrimSpace(lookupEnvCI(out, "PNPM_HOME")) != "" {
		addBadge("pnpm")
	}
	if strings.TrimSpace(lookupEnvCI(out, "FNM_MULTISHELL_PATH")) != "" {
		addBadge("fnm")
	}
	if strings.TrimSpace(lookupEnvCI(out, "VOLTA_HOME")) != "" {
		addBadge("volta")
	}
	return out, badges
}

func isSensitiveInheritedKey(upper string) bool {
	for _, tok := range []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "AUTH", "CREDENTIAL", "API_KEY", "PRIVATE_KEY"} {
		if strings.Contains(upper, tok) {
			return true
		}
	}
	return false
}

func isAllowedInheritedLiveKey(key string) bool {
	if _, ok := allowedInheritedLiveEnvKeys[key]; ok {
		return true
	}
	upper := strings.ToUpper(key)
	if isSensitiveInheritedKey(upper) {
		return false
	}
	return strings.HasPrefix(upper, "NPM_CONFIG_") ||
		strings.HasPrefix(upper, "NVM_") ||
		strings.HasPrefix(upper, "UV_")
}

func isWindowsPathEnvValue(v string) bool {
	s := strings.TrimSpace(v)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if strings.HasPrefix(s, `\\`) {
		return true
	}
	if len(s) >= 2 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' {
		return !strings.HasPrefix(s[1:], "://")
	}
	return false
}

func isPOSIXPathEnvValue(v string) bool {
	s := strings.TrimSpace(v)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//")
}

func prependUniquePathEntries(prepend []string, existing string) string {
	sep := string(os.PathListSeparator)
	seen := make(map[string]bool, len(prepend)+16)
	merged := make([]string, 0, len(prepend)+16)
	addEntry := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		clean := filepath.Clean(trimmed)
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(clean)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		merged = append(merged, clean)
	}
	for _, p := range prepend {
		addEntry(p)
	}
	for _, p := range strings.Split(existing, sep) {
		addEntry(p)
	}
	return strings.Join(merged, sep)
}

func lookupEnvCI(m map[string]string, key string) string {
	if len(m) == 0 {
		return ""
	}
	if v, ok := m[key]; ok {
		return v
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func envDirExists(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func envFileExists(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func envMapToSlice(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		if strings.TrimSpace(k) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

func standaloneHomeDir(st config.Settings) string {
	if st.EffectiveWorkingDirMode() == config.WorkingDirCustom && strings.TrimSpace(st.CustomWorkingDir) != "" {
		return strings.TrimSpace(st.CustomWorkingDir)
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return home
	}
	return ""
}

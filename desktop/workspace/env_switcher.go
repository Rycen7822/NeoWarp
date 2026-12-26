package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

type nodeEnvCatalog struct {
	Manager  string
	Versions []string
}

var condaBaseDirs = []string{"miniconda3", "anaconda3", "miniforge3", "mambaforge", ".conda"}

const envDiscoveryCacheTTL = 12 * time.Second

type condaCacheKey struct {
	isWSL       bool
	distro      string
	home        string
	condaPrefix string
	condaActive string
}

type condaCacheEntry struct {
	names     []string
	installed bool
	expiresAt time.Time
}

type nodeCacheKey struct {
	isWSL     bool
	distro    string
	home      string
	nvmDir    string
	nvmBin    string
	voltaHome string
	fnmPath   string
	activeVer string
}

type nodeCacheEntry struct {
	cat       nodeEnvCatalog
	expiresAt time.Time
}

var envDiscoveryCache struct {
	mu    sync.RWMutex
	conda map[condaCacheKey]condaCacheEntry
	node  map[nodeCacheKey]nodeCacheEntry
}

func discoverCondaEnvs(
	spec terminal.SessionLaunchSpec,
	env PaneEnvInfo,
	liveEnv map[string]string,
) ([]string, bool) {
	if spec.SSH != nil {
		return nil, false
	}
	key := condaCacheKey{
		isWSL:       spec.Host == terminal.HostWSL,
		distro:      strings.ToLower(strings.TrimSpace(spec.WSLDistro)),
		home:        strings.TrimSpace(env.Home),
		condaPrefix: strings.TrimSpace(liveEnv["CONDA_PREFIX"]),
		condaActive: strings.TrimSpace(liveEnv["CONDA_DEFAULT_ENV"]),
	}
	now := time.Now()
	envDiscoveryCache.mu.RLock()
	if ent, ok := envDiscoveryCache.conda[key]; ok && now.Before(ent.expiresAt) {
		out := append([]string(nil), ent.names...)
		inst := ent.installed
		envDiscoveryCache.mu.RUnlock()
		return out, inst
	}
	envDiscoveryCache.mu.RUnlock()

	names, ok := discoverCondaEnvsUncached(spec, env, liveEnv)
	envDiscoveryCache.mu.Lock()
	if envDiscoveryCache.conda == nil {
		envDiscoveryCache.conda = make(map[condaCacheKey]condaCacheEntry, 8)
	}
	envDiscoveryCache.conda[key] = condaCacheEntry{
		names:     append([]string(nil), names...),
		installed: ok,
		expiresAt: time.Now().Add(envDiscoveryCacheTTL),
	}
	envDiscoveryCache.mu.Unlock()
	return names, ok
}

func discoverCondaEnvsUncached(
	spec terminal.SessionLaunchSpec,
	env PaneEnvInfo,
	liveEnv map[string]string,
) ([]string, bool) {
	if spec.SSH != nil {
		return nil, false
	}
	var envDirs []string
	var envTxtPath string
	isWSL := spec.Host == terminal.HostWSL

	seenDirs := make(map[string]bool, 8)
	addDir := func(p string) {
		clean := strings.TrimSpace(p)
		if clean == "" {
			return
		}
		k := strings.ToLower(filepath.Clean(clean))
		if seenDirs[k] {
			return
		}
		seenDirs[k] = true
		envDirs = append(envDirs, clean)
	}

	if isWSL && spec.WSLDistro != "" {
		home := strings.TrimRight(strings.TrimSpace(env.Home), "/")
		if home != "" {
			for _, sub := range condaBaseDirs {
				addDir(resolveWSLPathToHost(home+"/"+sub+"/envs", spec.WSLDistro))
			}
			envTxtPath = resolveWSLPathToHost(home+"/.conda/environments.txt", spec.WSLDistro)
		}
		if cp := strings.TrimRight(strings.TrimSpace(liveEnv["CONDA_PREFIX"]), "/"); strings.HasPrefix(cp, "/") {
			if idx := strings.LastIndex(cp, "/envs/"); idx >= 0 {
				addDir(resolveWSLPathToHost(cp[:idx+5], spec.WSLDistro))
			} else {
				addDir(resolveWSLPathToHost(cp+"/envs", spec.WSLDistro))
			}
		}
	} else {
		home := resolveLocalHome(env.Home)
		if home != "" {
			for _, sub := range condaBaseDirs {
				addDir(filepath.Join(home, sub, "envs"))
			}
			envTxtPath = filepath.Join(home, ".conda", "environments.txt")
		}
		if cp := strings.TrimSpace(liveEnv["CONDA_PREFIX"]); cp != "" {
			parent := filepath.Dir(cp)
			if strings.EqualFold(filepath.Base(parent), "envs") {
				addDir(parent)
			} else {
				addDir(filepath.Join(cp, "envs"))
			}
		}
	}

	installed := strings.TrimSpace(liveEnv["CONDA_DEFAULT_ENV"]) != "" ||
		strings.TrimSpace(liveEnv["CONDA_PREFIX"]) != ""
	seen := make(map[string]bool, 16)
	var names []string
	addName := func(n string) {
		n = strings.TrimSpace(n)
		if n == "" || strings.HasPrefix(n, ".") || seen[n] {
			return
		}
		seen[n] = true
		names = append(names, n)
	}

	dirEntries := make([][]os.DirEntry, len(envDirs))
	dirOK := make([]bool, len(envDirs))
	var envTxtData []byte
	var envTxtOK bool

	var wg sync.WaitGroup
	for i, dir := range envDirs {
		wg.Add(1)
		go func(idx int, d string) {
			defer wg.Done()
			if entries, err := os.ReadDir(d); err == nil {
				dirEntries[idx] = entries
				dirOK[idx] = true
			}
		}(i, dir)
	}
	if envTxtPath != "" {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			if data, err := os.ReadFile(p); err == nil {
				envTxtData = data
				envTxtOK = true
			}
		}(envTxtPath)
	}
	wg.Wait()

	for i, entries := range dirEntries {
		if !dirOK[i] {
			continue
		}
		installed = true
		for _, e := range entries {
			if e.IsDir() {
				addName(e.Name())
			}
		}
	}
	if envTxtOK {
		installed = true
		rootPaths := make(map[string]bool, len(envDirs)+1)
		for _, d := range envDirs {
			normDir := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(d), `\`, "/"), "/")
			if idx := strings.LastIndex(strings.ToLower(normDir), "/envs"); idx > 0 && idx+5 == len(normDir) {
				rootPaths[strings.ToLower(normDir[:idx])] = true
			}
		}
		if cp := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(liveEnv["CONDA_PREFIX"]), `\`, "/"), "/"); cp != "" {
			if idx := strings.LastIndex(strings.ToLower(cp), "/envs/"); idx > 0 {
				rootPaths[strings.ToLower(cp[:idx])] = true
			} else {
				rootPaths[strings.ToLower(cp)] = true
			}
		}
		for _, line := range strings.Split(string(envTxtData), "\n") {
			if clean := strings.TrimSpace(line); clean != "" {
				addName(condaEnvNameFromPath(clean, rootPaths))
			}
		}
	}

	if active := strings.TrimSpace(liveEnv["CONDA_DEFAULT_ENV"]); active != "" {
		addName(active)
	}
	if !installed {
		return nil, false
	}
	addName("base")
	sort.Slice(names, func(i, j int) bool {
		if names[i] == "base" {
			return true
		}
		if names[j] == "base" {
			return false
		}
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})
	return names, true
}

func discoverNodeVersions(
	spec terminal.SessionLaunchSpec,
	env PaneEnvInfo,
	liveEnv map[string]string,
) nodeEnvCatalog {
	if spec.SSH != nil {
		return nodeEnvCatalog{}
	}
	key := nodeCacheKey{
		isWSL:     spec.Host == terminal.HostWSL,
		distro:    strings.ToLower(strings.TrimSpace(spec.WSLDistro)),
		home:      strings.TrimSpace(env.Home),
		nvmDir:    strings.TrimSpace(liveEnv["NVM_DIR"]),
		nvmBin:    strings.TrimSpace(liveEnv["NVM_BIN"]),
		voltaHome: strings.TrimSpace(liveEnv["VOLTA_HOME"]),
		fnmPath:   strings.TrimSpace(liveEnv["FNM_MULTISHELL_PATH"]),
		activeVer: strings.TrimSpace(env.NodeVersion),
	}
	now := time.Now()
	envDiscoveryCache.mu.RLock()
	if ent, ok := envDiscoveryCache.node[key]; ok && now.Before(ent.expiresAt) {
		out := nodeEnvCatalog{
			Manager:  ent.cat.Manager,
			Versions: append([]string(nil), ent.cat.Versions...),
		}
		envDiscoveryCache.mu.RUnlock()
		return out
	}
	envDiscoveryCache.mu.RUnlock()

	cat := discoverNodeVersionsUncached(spec, env, liveEnv)
	envDiscoveryCache.mu.Lock()
	if envDiscoveryCache.node == nil {
		envDiscoveryCache.node = make(map[nodeCacheKey]nodeCacheEntry, 8)
	}
	envDiscoveryCache.node[key] = nodeCacheEntry{
		cat: nodeEnvCatalog{
			Manager:  cat.Manager,
			Versions: append([]string(nil), cat.Versions...),
		},
		expiresAt: time.Now().Add(envDiscoveryCacheTTL),
	}
	envDiscoveryCache.mu.Unlock()
	return cat
}

func discoverNodeVersionsUncached(
	spec terminal.SessionLaunchSpec,
	env PaneEnvInfo,
	liveEnv map[string]string,
) nodeEnvCatalog {
	if spec.SSH != nil {
		return nodeEnvCatalog{}
	}
	isWSL := spec.Host == terminal.HostWSL
	type mgrRoot struct {
		manager string
		dir     string
	}
	var roots []mgrRoot
	addRoot := func(mgr, dir string) {
		if clean := strings.TrimSpace(dir); clean != "" {
			roots = append(roots, mgrRoot{manager: mgr, dir: clean})
		}
	}

	if isWSL && spec.WSLDistro != "" {
		addWSLRoot := func(mgr, p string) {
			addRoot(mgr, resolveWSLPathToHost(p, spec.WSLDistro))
		}
		home := strings.TrimRight(strings.TrimSpace(env.Home), "/")
		if nvmDir := strings.TrimRight(strings.TrimSpace(liveEnv["NVM_DIR"]), "/"); strings.HasPrefix(nvmDir, "/") {
			addWSLRoot("nvm", nvmDir+"/versions/node")
		}
		if nvmBin := strings.TrimRight(strings.TrimSpace(liveEnv["NVM_BIN"]), "/"); nvmBin != "" {
			if idx := strings.Index(nvmBin, "/versions/node/"); idx >= 0 {
				addWSLRoot("nvm", nvmBin[:idx+len("/versions/node")])
			}
		}
		if home != "" {
			addWSLRoot("nvm", home+"/.nvm/versions/node")
			addWSLRoot("fnm", home+"/.local/share/fnm/node-versions")
			addWSLRoot("fnm", home+"/.fnm/node-versions")
			addWSLRoot("volta", home+"/.volta/tools/image/node")
		}
		if fnmPath := strings.TrimRight(strings.TrimSpace(liveEnv["FNM_MULTISHELL_PATH"]), "/"); fnmPath != "" {
			if idx := strings.Index(fnmPath, "/node-versions/"); idx >= 0 {
				addWSLRoot("fnm", fnmPath[:idx+len("/node-versions")])
			}
		}
		if fnmDir := strings.TrimRight(strings.TrimSpace(liveEnv["FNM_DIR"]), "/"); strings.HasPrefix(fnmDir, "/") {
			addWSLRoot("fnm", fnmDir+"/node-versions")
		}
		if volta := strings.TrimRight(strings.TrimSpace(liveEnv["VOLTA_HOME"]), "/"); strings.HasPrefix(volta, "/") {
			addWSLRoot("volta", volta+"/tools/image/node")
		}
	} else {
		home := resolveLocalHome(env.Home)
		if nvmDir := strings.TrimSpace(liveEnv["NVM_DIR"]); nvmDir != "" {
			addRoot("nvm", filepath.Join(nvmDir, "versions", "node"))
		}
		if runtime.GOOS == "windows" {
			addRoot("nvm", os.Getenv("NVM_HOME"))
			if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
				addRoot("nvm", filepath.Join(appData, "nvm"))
			}
			if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
				addRoot("nvm", filepath.Join(localAppData, "nvm"))
			}
		}
		if home != "" {
			addRoot("nvm", filepath.Join(home, ".nvm", "versions", "node"))
		}
		if fnmPath := strings.TrimSpace(liveEnv["FNM_MULTISHELL_PATH"]); fnmPath != "" {
			norm := strings.ReplaceAll(fnmPath, `\`, "/")
			if idx := strings.Index(norm, "/node-versions/"); idx >= 0 {
				addRoot("fnm", filepath.FromSlash(norm[:idx+len("/node-versions")]))
			}
		}
		if fnmDir := strings.TrimSpace(liveEnv["FNM_DIR"]); fnmDir != "" {
			addRoot("fnm", filepath.Join(fnmDir, "node-versions"))
		} else if fnmDir := strings.TrimSpace(os.Getenv("FNM_DIR")); fnmDir != "" {
			addRoot("fnm", filepath.Join(fnmDir, "node-versions"))
		}
		if runtime.GOOS == "windows" {
			if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
				addRoot("fnm", filepath.Join(appData, "fnm", "node-versions"))
			}
		}
		if home != "" {
			addRoot("fnm", filepath.Join(home, ".local", "share", "fnm", "node-versions"))
			addRoot("fnm", filepath.Join(home, ".fnm", "node-versions"))
		}
		if volta := strings.TrimSpace(liveEnv["VOLTA_HOME"]); volta != "" {
			addRoot("volta", filepath.Join(volta, "tools", "image", "node"))
		} else if volta := strings.TrimSpace(os.Getenv("VOLTA_HOME")); volta != "" {
			addRoot("volta", filepath.Join(volta, "tools", "image", "node"))
		} else if home != "" {
			addRoot("volta", filepath.Join(home, ".volta", "tools", "image", "node"))
		}
	}

	preferredMgr := preferredNodeManager(liveEnv)
	if preferredMgr != "" {
		prioritized := make([]mgrRoot, 0, len(roots))
		for _, r := range roots {
			if r.manager == preferredMgr {
				prioritized = append(prioritized, r)
			}
		}
		for _, r := range roots {
			if r.manager != preferredMgr {
				prioritized = append(prioritized, r)
			}
		}
		roots = prioritized
	}

	seenDirs := make(map[string]bool, len(roots))
	seenVers := make(map[string]bool, 16)
	var chosenMgr string
	var versions []string

	for _, r := range roots {
		cleanDir := filepath.Clean(r.dir)
		keyDir := strings.ToLower(cleanDir)
		if seenDirs[keyDir] {
			continue
		}
		seenDirs[keyDir] = true
		if chosenMgr != "" && r.manager != chosenMgr {
			continue
		}
		entries, err := os.ReadDir(cleanDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			ver, ok := normalizeNodeVersionTag(e.Name())
			if !ok || seenVers[ver] {
				continue
			}
			if chosenMgr == "" {
				chosenMgr = r.manager
			}
			seenVers[ver] = true
			versions = append(versions, ver)
		}
	}

	if activeVer, ok := normalizeNodeVersionTag(env.NodeVersion); ok && !seenVers[activeVer] {
		versions = append(versions, activeVer)
	}
	if chosenMgr == "" {
		if preferredMgr != "" {
			chosenMgr = preferredMgr
		} else {
			chosenMgr = "nvm"
		}
	}
	sort.Slice(versions, func(i, j int) bool {
		return compareSemverDesc(versions[i], versions[j])
	})
	return nodeEnvCatalog{Manager: chosenMgr, Versions: versions}
}

func normalizeNodeVersionTag(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	parts := strings.Split(trimmed, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return "", false
	}
	for _, p := range parts {
		if p == "" {
			return "", false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return "", false
			}
		}
	}
	return "v" + trimmed, true
}

func parseSemverTuple(v string) [3]int {
	trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "v"), "V")
	parts := strings.Split(trimmed, ".")
	var out [3]int
	for i := 0; i < len(parts) && i < 3; i++ {
		n, _ := strconv.Atoi(parts[i])
		out[i] = n
	}
	return out
}

func compareSemverDesc(a, b string) bool {
	ta := parseSemverTuple(a)
	tb := parseSemverTuple(b)
	for i := 0; i < 3; i++ {
		if ta[i] != tb[i] {
			return ta[i] > tb[i]
		}
	}
	return a > b
}

func condaEnvNameFromPath(rawPath string, rootPaths map[string]bool) string {
	norm := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(rawPath), `\`, "/"), "/")
	if norm == "" {
		return ""
	}
	if rootPaths[strings.ToLower(norm)] {
		return "base"
	}
	base := norm
	parentBase := ""
	if idx := strings.LastIndexByte(norm, '/'); idx >= 0 {
		base = norm[idx+1:]
		parent := norm[:idx]
		if pIdx := strings.LastIndexByte(parent, '/'); pIdx >= 0 {
			parentBase = parent[pIdx+1:]
		} else {
			parentBase = parent
		}
	}
	if !strings.EqualFold(parentBase, "envs") && isCondaRootDirName(base) {
		return "base"
	}
	return base
}

func isCondaRootDirName(name string) bool {
	for _, sub := range condaBaseDirs {
		if strings.EqualFold(name, sub) {
			return true
		}
	}
	return false
}

func preferredNodeManager(liveEnv map[string]string) string {
	switch {
	case strings.TrimSpace(liveEnv["FNM_MULTISHELL_PATH"]) != "":
		return "fnm"
	case strings.TrimSpace(liveEnv["VOLTA_HOME"]) != "" && strings.TrimSpace(liveEnv["NVM_BIN"]) == "":
		return "volta"
	case strings.TrimSpace(liveEnv["NVM_BIN"]) != "" || strings.TrimSpace(liveEnv["NVM_DIR"]) != "":
		return "nvm"
	case strings.TrimSpace(liveEnv["FNM_DIR"]) != "":
		return "fnm"
	default:
		return ""
	}
}

func buildCondaActivateCommand(envName string, shellKind terminal.ShellKind, isWSL bool) string {
	clean := strings.TrimSpace(envName)
	if clean == "" {
		return ""
	}
	for _, r := range clean {
		if r < 0x20 || r == 0x7f ||
			(r >= 0x2018 && r <= 0x201d) ||
			r == 0x2028 || r == 0x2029 {
			return ""
		}
	}
	plainSafe := clean[0] != '-'
	spaceSafe := clean[0] != '-'
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		isWord := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' ||
			c == '/' || c == '@' || c == '+'
		if isWord {
			continue
		}
		plainSafe = false
		if c != ' ' {
			spaceSafe = false
		}
	}
	if plainSafe {
		return "conda activate " + clean
	}
	if spaceSafe {
		return `conda activate "` + clean + `"`
	}
	if !isWSL && shellKind == terminal.ShellCmd {
		return ""
	}
	isPowerShell := !isWSL && (shellKind == terminal.ShellPwsh ||
		shellKind == "powershell" ||
		(shellKind == terminal.ShellUnknown && runtime.GOOS == "windows"))
	if isPowerShell {
		return "conda activate '" + strings.ReplaceAll(clean, "'", "''") + "'"
	}
	if shellKind == terminal.ShellFish {
		esc := strings.ReplaceAll(clean, `\`, `\\`)
		esc = strings.ReplaceAll(esc, `'`, `\'`)
		return "conda activate '" + esc + "'"
	}
	return "conda activate '" + strings.ReplaceAll(clean, "'", `'\''`) + "'"
}

func buildNodeSwitchCommand(manager, version string, isWSL bool) string {
	ver := strings.TrimSpace(version)
	if ver == "" {
		return ""
	}
	switch manager {
	case "fnm":
		return "fnm use " + ver
	case "volta":
		return "volta install node@" + strings.TrimPrefix(ver, "v")
	default:
		if !isWSL && runtime.GOOS == "windows" {
			return "nvm use " + strings.TrimPrefix(ver, "v")
		}
		return "nvm use " + ver
	}
}

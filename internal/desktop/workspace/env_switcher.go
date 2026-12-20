package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

type nodeEnvCatalog struct {
	Manager  string
	Versions []string
}

var condaBaseDirs = []string{"miniconda3", "anaconda3", "miniforge3", "mambaforge", ".conda"}

func discoverCondaEnvs(
	spec terminal.SessionLaunchSpec,
	env PaneEnvInfo,
	liveEnv map[string]string,
) ([]string, bool) {
	var envDirs []string
	var envTxtPath string
	isWSL := spec.Host == terminal.HostWSL

	addDir := func(p string) {
		if clean := strings.TrimSpace(p); clean != "" {
			envDirs = append(envDirs, clean)
		}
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

	for _, dir := range envDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		installed = true
		for _, e := range entries {
			if e.IsDir() {
				addName(e.Name())
			}
		}
	}
	if envTxtPath != "" {
		if data, err := os.ReadFile(envTxtPath); err == nil {
			installed = true
			for _, line := range strings.Split(string(data), "\n") {
				if clean := strings.TrimSpace(line); clean != "" {
					addName(cleanEnvBaseName(clean))
				}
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
		if volta := strings.TrimRight(strings.TrimSpace(liveEnv["VOLTA_HOME"]), "/"); strings.HasPrefix(volta, "/") {
			addWSLRoot("volta", volta+"/tools/image/node")
		}
	} else {
		home := resolveLocalHome(env.Home)
		if nvmDir := strings.TrimSpace(liveEnv["NVM_DIR"]); nvmDir != "" {
			addRoot("nvm", filepath.Join(nvmDir, "versions", "node"))
		}
		if runtime.GOOS == "windows" {
			for _, candidate := range []string{
				os.Getenv("NVM_HOME"),
				filepath.Join(os.Getenv("APPDATA"), "nvm"),
				filepath.Join(os.Getenv("LOCALAPPDATA"), "nvm"),
			} {
				addRoot("nvm", candidate)
			}
		}
		if home != "" {
			addRoot("nvm", filepath.Join(home, ".nvm", "versions", "node"))
		}
		if fnmDir := strings.TrimSpace(os.Getenv("FNM_DIR")); fnmDir != "" {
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
		switch {
		case strings.TrimSpace(liveEnv["FNM_MULTISHELL_PATH"]) != "":
			chosenMgr = "fnm"
		case strings.TrimSpace(liveEnv["VOLTA_HOME"]) != "":
			chosenMgr = "volta"
		default:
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

func buildCondaActivateCommand(envName string) string {
	clean := strings.TrimSpace(envName)
	if clean == "" {
		return ""
	}
	if strings.ContainsAny(clean, " \t") {
		return `conda activate "` + clean + `"`
	}
	return "conda activate " + clean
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

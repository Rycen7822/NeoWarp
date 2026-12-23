package bots

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

var (
	ErrInvalidWorkEnv    = errors.New("bots: invalid execution environment")
	ErrInvalidWorkingDir = errors.New("bots: invalid working directory")
	ErrInvalidRuntimeEnv = errors.New("bots: invalid runtime environment")
)

const (
	RuntimeKindConda = "conda"
	RuntimeKindUV    = "uv"
	RuntimeKindVenv  = "venv"
)

type DiscoveredRuntimeEnv struct {
	Spec   string
	Kind   string
	Label  string
	Detail string
	Prefix string
}

type RuntimeEnvDiscoveryOptions struct {
	HomeDirs []string
	LiveEnv  map[string]string
	GOOS     string
	WSLRoot  string
}

var defaultCondaRoots = []string{"miniconda3", "anaconda3", "miniforge3", "mambaforge", ".conda"}

func ParseWSLDistro(envID string) (string, bool) {
	trimmed := strings.TrimSpace(envID)
	if !strings.HasPrefix(trimmed, "wsl:") {
		return "", false
	}
	distro := strings.TrimSpace(strings.TrimPrefix(trimmed, "wsl:"))
	if distro == "" {
		return "", false
	}
	return distro, true
}

func NormalizeEnvID(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "local") {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("%w: %q", ErrInvalidWorkEnv, raw)
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "wsl:") {
		distro := strings.TrimSpace(trimmed[4:])
		if distro == "" || strings.ContainsAny(distro, `/\`) {
			return "", fmt.Errorf("%w: %q", ErrInvalidWorkEnv, raw)
		}
		return "wsl:" + distro, nil
	}
	return "", fmt.Errorf("%w: unsupported environment %q", ErrInvalidWorkEnv, raw)
}

func NormalizeWorkingDir(envID, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("%w: contains control characters", ErrInvalidWorkingDir)
	}
	if distro, isWSL := ParseWSLDistro(envID); isWSL {
		if converted, ok := convertWindowsPathToWSL(distro, trimmed); ok {
			trimmed = converted
		}
		if !strings.HasPrefix(trimmed, "/") {
			return "", fmt.Errorf("%w: WSL path must start with / (got %q)", ErrInvalidWorkingDir, raw)
		}
		return path.Clean(trimmed), nil
	}
	return filepath.Clean(trimmed), nil
}

func NormalizeRuntimeEnv(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "none") {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("%w: contains control characters", ErrInvalidRuntimeEnv)
	}
	colon := strings.IndexByte(trimmed, ':')
	if colon <= 0 {
		return "", fmt.Errorf("%w: expected conda:<name|path>, uv:<path>, or venv:<path>", ErrInvalidRuntimeEnv)
	}
	kind := strings.ToLower(strings.TrimSpace(trimmed[:colon]))
	val := strings.TrimSpace(trimmed[colon+1:])
	if val == "" {
		return "", fmt.Errorf("%w: empty target for %s", ErrInvalidRuntimeEnv, kind)
	}
	switch kind {
	case RuntimeKindConda, RuntimeKindUV, RuntimeKindVenv:
		return kind + ":" + val, nil
	default:
		return "", fmt.Errorf("%w: unsupported kind %q", ErrInvalidRuntimeEnv, kind)
	}
}

func ParseRuntimeEnv(spec string) (kind, value string, ok bool) {
	norm, err := NormalizeRuntimeEnv(spec)
	if err != nil || norm == "" {
		return "", "", false
	}
	colon := strings.IndexByte(norm, ':')
	if colon <= 0 {
		return "", "", false
	}
	return norm[:colon], norm[colon+1:], true
}

func EffectiveWorkingDir(envID, workingDir, fallbackFolder string) string {
	if clean := strings.TrimSpace(workingDir); clean != "" {
		return clean
	}
	if _, isWSL := ParseWSLDistro(envID); isWSL {
		return ""
	}
	return strings.TrimSpace(fallbackFolder)
}

func DiscoverRuntimeEnvs(envID, workingDir string, opts RuntimeEnvDiscoveryOptions) []DiscoveredRuntimeEnv {
	distro, isWSL := ParseWSLDistro(envID)
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	seen := make(map[string]bool, 16)
	var out []DiscoveredRuntimeEnv
	add := func(item DiscoveredRuntimeEnv) {
		key := strings.ToLower(strings.TrimSpace(item.Spec))
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, item)
	}

	if isWSL {
		discoverWSLProjectVenvs(distro, workingDir, opts.WSLRoot, add)
		discoverWSLCondaEnvs(distro, workingDir, opts.HomeDirs, opts.WSLRoot, add)
		return out
	}
	discoverLocalProjectVenvs(workingDir, goos, add)
	discoverLocalCondaEnvs(opts.HomeDirs, opts.LiveEnv, goos, add)
	return out
}

// ResolveRuntimeEnvOverlay builds child env overrides (including PATH prepend entries)
// for a Bot's configured conda, uv, or venv environment on local host or WSL2.
func ResolveRuntimeEnvOverlay(
	envID, workingDir, runtimeEnv string,
	opts RuntimeEnvDiscoveryOptions,
) (env map[string]string, pathPrepend []string) {
	kind, val, ok := ParseRuntimeEnv(runtimeEnv)
	if !ok {
		return nil, nil
	}
	distro, isWSL := ParseWSLDistro(envID)
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}

	switch kind {
	case RuntimeKindConda:
		prefix, name := resolveCondaTarget(envID, workingDir, val, opts)
		env = map[string]string{
			"CONDA_DEFAULT_ENV": name,
		}
		if prefix != "" {
			env["CONDA_PREFIX"] = prefix
			pathPrepend = condaBinDirs(prefix, isWSL, goos)
		}
		return env, pathPrepend

	case RuntimeKindUV, RuntimeKindVenv:
		venvPath := resolveVenvTarget(workingDir, val, isWSL, distro)
		if venvPath == "" {
			return nil, nil
		}
		env = map[string]string{
			"VIRTUAL_ENV": venvPath,
		}
		if kind == RuntimeKindUV {
			env["UV_PROJECT_ENVIRONMENT"] = venvPath
		}
		return env, venvBinDirs(venvPath, isWSL, goos)
	}
	return nil, nil
}

func resolveCondaTarget(envID, workingDir, val string, opts RuntimeEnvDiscoveryOptions) (prefix, name string) {
	_, isWSL := ParseWSLDistro(envID)
	if isWSL {
		if strings.HasPrefix(val, "/") {
			clean := path.Clean(val)
			return clean, condaNameFromPrefix(clean, true)
		}
	} else if filepath.IsAbs(val) {
		clean := filepath.Clean(val)
		return clean, condaNameFromPrefix(clean, false)
	}
	for _, cand := range DiscoverRuntimeEnvs(envID, workingDir, opts) {
		if cand.Kind != RuntimeKindConda {
			continue
		}
		if strings.EqualFold(cand.Spec, RuntimeKindConda+":"+val) || strings.EqualFold(cand.Label, val) {
			return cand.Prefix, val
		}
	}
	return "", val
}

func resolveVenvTarget(workingDir, val string, isWSL bool, distro string) string {
	cleanVal := strings.TrimSpace(val)
	if cleanVal == "" {
		return ""
	}
	if isWSL {
		if converted, ok := convertWindowsPathToWSL(distro, cleanVal); ok {
			cleanVal = converted
		}
		if strings.HasPrefix(cleanVal, "/") {
			return path.Clean(cleanVal)
		}
		if strings.HasPrefix(workingDir, "/") {
			return path.Clean(path.Join(workingDir, cleanVal))
		}
		return cleanVal
	}
	if filepath.IsAbs(cleanVal) {
		return filepath.Clean(cleanVal)
	}
	if cleanWD := strings.TrimSpace(workingDir); cleanWD != "" {
		return filepath.Clean(filepath.Join(cleanWD, cleanVal))
	}
	return filepath.Clean(cleanVal)
}

func condaBinDirs(prefix string, isWSL bool, goos string) []string {
	if isWSL || goos != "windows" {
		return []string{path.Join(prefix, "bin")}
	}
	return []string{
		prefix,
		filepath.Join(prefix, "Scripts"),
		filepath.Join(prefix, "Library", "bin"),
	}
}

func venvBinDirs(venvPath string, isWSL bool, goos string) []string {
	if isWSL || goos != "windows" {
		return []string{path.Join(venvPath, "bin")}
	}
	return []string{filepath.Join(venvPath, "Scripts")}
}

func discoverLocalProjectVenvs(workingDir, goos string, add func(DiscoveredRuntimeEnv)) {
	wd := strings.TrimSpace(workingDir)
	if wd == "" {
		return
	}
	hasUVLock := fileExists(filepath.Join(wd, "uv.lock"))
	for _, rel := range []string{".venv", "venv"} {
		full := filepath.Join(wd, rel)
		if !isVenvDir(full, false, goos) {
			continue
		}
		kind := RuntimeKindVenv
		label := rel
		if hasUVLock || (rel == ".venv" && fileExists(filepath.Join(wd, "pyproject.toml"))) {
			kind = RuntimeKindUV
			label = "uv (" + rel + ")"
		}
		add(DiscoveredRuntimeEnv{
			Spec:   kind + ":" + full,
			Kind:   kind,
			Label:  label,
			Detail: full,
			Prefix: full,
		})
	}
}

func discoverWSLProjectVenvs(distro, workingDir, wslRoot string, add func(DiscoveredRuntimeEnv)) {
	wd := strings.TrimSpace(workingDir)
	if !strings.HasPrefix(wd, "/") {
		return
	}
	hostWD := wslGuestToHostPath(distro, wd, wslRoot)
	if hostWD == "" {
		return
	}
	hasUVLock := fileExists(filepath.Join(hostWD, "uv.lock"))
	hasPyproject := fileExists(filepath.Join(hostWD, "pyproject.toml"))
	for _, rel := range []string{".venv", "venv"} {
		hostVenv := filepath.Join(hostWD, rel)
		if !isVenvDir(hostVenv, true, "linux") {
			continue
		}
		guestVenv := path.Join(wd, rel)
		kind := RuntimeKindVenv
		label := rel
		if hasUVLock || (rel == ".venv" && hasPyproject) {
			kind = RuntimeKindUV
			label = "uv (" + rel + ")"
		}
		add(DiscoveredRuntimeEnv{
			Spec:   kind + ":" + guestVenv,
			Kind:   kind,
			Label:  label,
			Detail: guestVenv,
			Prefix: guestVenv,
		})
	}
}

func discoverLocalCondaEnvs(homeDirs []string, liveEnv map[string]string, goos string, add func(DiscoveredRuntimeEnv)) {
	homes := homeDirs
	if len(homes) == 0 {
		if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" {
			homes = []string{h}
		}
	}
	envMap := liveEnv
	if envMap == nil {
		envMap = map[string]string{
			"CONDA_PREFIX": os.Getenv("CONDA_PREFIX"),
			"CONDA_EXE":    os.Getenv("CONDA_EXE"),
			"LOCALAPPDATA": os.Getenv("LOCALAPPDATA"),
			"ProgramData":  os.Getenv("ProgramData"),
		}
	}

	var roots []string
	seenRoots := map[string]bool{}
	addRoot := func(p string) {
		clean := strings.TrimSpace(p)
		if clean == "" {
			return
		}
		clean = filepath.Clean(clean)
		key := strings.ToLower(clean)
		if seenRoots[key] {
			return
		}
		seenRoots[key] = true
		roots = append(roots, clean)
	}

	var envTxtPaths []string
	for _, h := range homes {
		if strings.TrimSpace(h) == "" {
			continue
		}
		for _, sub := range defaultCondaRoots {
			addRoot(filepath.Join(h, sub))
		}
		envTxtPaths = append(envTxtPaths, filepath.Join(h, ".conda", "environments.txt"))
	}
	if goos == "windows" {
		for _, base := range []string{envMap["LOCALAPPDATA"], envMap["ProgramData"]} {
			if strings.TrimSpace(base) == "" {
				continue
			}
			for _, sub := range []string{"miniconda3", "anaconda3", "miniforge3", "mambaforge"} {
				addRoot(filepath.Join(base, sub))
			}
		}
	}
	if cp := strings.TrimSpace(envMap["CONDA_PREFIX"]); cp != "" {
		parent := filepath.Dir(cp)
		if strings.EqualFold(filepath.Base(parent), "envs") {
			addRoot(filepath.Dir(parent))
		} else {
			addRoot(cp)
		}
	}
	if exe := strings.TrimSpace(envMap["CONDA_EXE"]); exe != "" {
		addRoot(filepath.Dir(filepath.Dir(exe)))
	}

	type foundEnv struct {
		name   string
		prefix string
	}
	byName := map[string]foundEnv{}
	record := func(name, prefix string) {
		cleanName := strings.TrimSpace(name)
		cleanPrefix := filepath.Clean(strings.TrimSpace(prefix))
		if cleanName == "" || strings.HasPrefix(cleanName, ".") || cleanPrefix == "" {
			return
		}
		if _, exists := byName[strings.ToLower(cleanName)]; !exists {
			byName[strings.ToLower(cleanName)] = foundEnv{name: cleanName, prefix: cleanPrefix}
		}
	}

	for _, r := range roots {
		if isCondaRootDir(r, false, goos) {
			record("base", r)
		}
		entries, err := os.ReadDir(filepath.Join(r, "envs"))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				record(e.Name(), filepath.Join(r, "envs", e.Name()))
			}
		}
	}
	for _, txt := range envTxtPaths {
		raw, err := os.ReadFile(txt)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			p := strings.TrimSpace(line)
			if p == "" || strings.HasPrefix(p, "#") {
				continue
			}
			if info, err := os.Stat(p); err != nil || !info.IsDir() {
				continue
			}
			record(condaNameFromPrefix(p, false), p)
		}
	}

	ordered := make([]foundEnv, 0, len(byName))
	for _, item := range byName {
		ordered = append(ordered, item)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].name == "base" {
			return true
		}
		if ordered[j].name == "base" {
			return false
		}
		return strings.ToLower(ordered[i].name) < strings.ToLower(ordered[j].name)
	})
	for _, item := range ordered {
		add(DiscoveredRuntimeEnv{
			Spec:   RuntimeKindConda + ":" + item.name,
			Kind:   RuntimeKindConda,
			Label:  "conda: " + item.name,
			Detail: item.prefix,
			Prefix: item.prefix,
		})
	}
}

func discoverWSLCondaEnvs(
	distro, workingDir string,
	homeDirs []string,
	wslRoot string,
	add func(DiscoveredRuntimeEnv),
) {
	homes := collectWSLGuestHomes(distro, workingDir, homeDirs, wslRoot)
	type foundEnv struct {
		name   string
		prefix string
	}
	byName := map[string]foundEnv{}
	record := func(name, prefix string) {
		cleanName := strings.TrimSpace(name)
		cleanPrefix := path.Clean(strings.TrimSpace(prefix))
		if cleanName == "" || strings.HasPrefix(cleanName, ".") || !strings.HasPrefix(cleanPrefix, "/") {
			return
		}
		if _, exists := byName[strings.ToLower(cleanName)]; !exists {
			byName[strings.ToLower(cleanName)] = foundEnv{name: cleanName, prefix: cleanPrefix}
		}
	}

	for _, gh := range homes {
		for _, sub := range defaultCondaRoots {
			guestRoot := path.Join(gh, sub)
			hostRoot := wslGuestToHostPath(distro, guestRoot, wslRoot)
			if hostRoot == "" {
				continue
			}
			if isCondaRootDir(hostRoot, true, "linux") {
				record("base", guestRoot)
			}
			entries, err := os.ReadDir(filepath.Join(hostRoot, "envs"))
			if err == nil {
				for _, e := range entries {
					if e.IsDir() {
						record(e.Name(), path.Join(guestRoot, "envs", e.Name()))
					}
				}
			}
		}
		hostTxt := wslGuestToHostPath(distro, path.Join(gh, ".conda", "environments.txt"), wslRoot)
		if hostTxt == "" {
			continue
		}
		raw, err := os.ReadFile(hostTxt)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			gp := strings.TrimSpace(line)
			if !strings.HasPrefix(gp, "/") {
				continue
			}
			hp := wslGuestToHostPath(distro, gp, wslRoot)
			if hp == "" {
				continue
			}
			if info, err := os.Stat(hp); err != nil || !info.IsDir() {
				continue
			}
			record(condaNameFromPrefix(gp, true), gp)
		}
	}

	ordered := make([]foundEnv, 0, len(byName))
	for _, item := range byName {
		ordered = append(ordered, item)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].name == "base" {
			return true
		}
		if ordered[j].name == "base" {
			return false
		}
		return strings.ToLower(ordered[i].name) < strings.ToLower(ordered[j].name)
	})
	for _, item := range ordered {
		add(DiscoveredRuntimeEnv{
			Spec:   RuntimeKindConda + ":" + item.name,
			Kind:   RuntimeKindConda,
			Label:  "conda: " + item.name,
			Detail: item.prefix,
			Prefix: item.prefix,
		})
	}
}

func collectWSLGuestHomes(distro, workingDir string, explicit []string, wslRoot string) []string {
	seen := map[string]bool{}
	var out []string
	addHome := func(p string) {
		clean := path.Clean(strings.TrimSpace(p))
		if !strings.HasPrefix(clean, "/") || clean == "/" || seen[clean] {
			return
		}
		seen[clean] = true
		out = append(out, clean)
	}
	for _, h := range explicit {
		addHome(h)
	}
	if strings.HasPrefix(workingDir, "/home/") {
		parts := strings.Split(strings.TrimPrefix(path.Clean(workingDir), "/home/"), "/")
		if len(parts) > 0 && parts[0] != "" {
			addHome("/home/" + parts[0])
		}
	}
	if len(explicit) == 0 {
		if hostHomes := wslGuestToHostPath(distro, "/home", wslRoot); hostHomes != "" {
			if entries, err := os.ReadDir(hostHomes); err == nil {
				for _, e := range entries {
					if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
						addHome("/home/" + e.Name())
					}
				}
			}
		}
	}
	return out
}

func wslGuestToHostPath(distro, guestPath, wslRoot string) string {
	cleanGuest := path.Clean(strings.TrimSpace(guestPath))
	if !strings.HasPrefix(cleanGuest, "/") {
		return ""
	}
	rel := strings.TrimPrefix(cleanGuest, "/")
	if strings.TrimSpace(wslRoot) != "" {
		if rel == "" {
			return filepath.Clean(wslRoot)
		}
		return filepath.Join(wslRoot, filepath.FromSlash(rel))
	}
	if runtime.GOOS != "windows" || strings.TrimSpace(distro) == "" {
		return ""
	}
	base := `\\wsl.localhost\` + strings.TrimSpace(distro)
	if rel == "" {
		return base
	}
	return base + `\` + strings.ReplaceAll(rel, "/", `\`)
}

func convertWindowsPathToWSL(distro, raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	norm := strings.ReplaceAll(trimmed, "/", `\`)
	lower := strings.ToLower(norm)
	for _, prefix := range []string{`\\wsl.localhost\`, `\\wsl$\`} {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		rest := norm[len(prefix):]
		slash := strings.IndexByte(rest, '\\')
		if slash < 0 {
			if strings.EqualFold(rest, distro) {
				return "/", true
			}
			return "", false
		}
		candDistro := rest[:slash]
		if !strings.EqualFold(candDistro, distro) {
			return "", false
		}
		tail := strings.ReplaceAll(rest[slash:], `\`, "/")
		if !strings.HasPrefix(tail, "/") {
			tail = "/" + tail
		}
		return path.Clean(tail), true
	}
	if len(norm) >= 2 && norm[1] == ':' && ((norm[0] >= 'a' && norm[0] <= 'z') || (norm[0] >= 'A' && norm[0] <= 'Z')) {
		drive := strings.ToLower(norm[:1])
		tail := strings.ReplaceAll(norm[2:], `\`, "/")
		if tail == "" {
			return "/mnt/" + drive, true
		}
		if !strings.HasPrefix(tail, "/") {
			tail = "/" + tail
		}
		return path.Clean("/mnt/" + drive + tail), true
	}
	return "", false
}

func condaNameFromPrefix(p string, posix bool) string {
	var base, parent string
	if posix {
		clean := path.Clean(p)
		base = path.Base(clean)
		parent = path.Base(path.Dir(clean))
	} else {
		clean := filepath.Clean(p)
		base = filepath.Base(clean)
		parent = filepath.Base(filepath.Dir(clean))
	}
	if strings.EqualFold(parent, "envs") && base != "" && base != "." && base != "/" {
		return base
	}
	for _, root := range defaultCondaRoots {
		if strings.EqualFold(base, root) {
			return "base"
		}
	}
	if base == "" || base == "." || base == "/" {
		return "base"
	}
	return base
}

func isCondaRootDir(dir string, isWSL bool, goos string) bool {
	if isWSL || goos != "windows" {
		return fileExists(filepath.Join(dir, "bin", "conda")) || fileExists(filepath.Join(dir, "conda-meta", "history"))
	}
	return fileExists(filepath.Join(dir, "Scripts", "conda.exe")) ||
		fileExists(filepath.Join(dir, "condabin", "conda.bat")) ||
		fileExists(filepath.Join(dir, "conda-meta", "history"))
}

func isVenvDir(dir string, isWSL bool, goos string) bool {
	if fileExists(filepath.Join(dir, "pyvenv.cfg")) {
		return true
	}
	if isWSL || goos != "windows" {
		return fileExists(filepath.Join(dir, "bin", "python")) || fileExists(filepath.Join(dir, "bin", "python3"))
	}
	return fileExists(filepath.Join(dir, "Scripts", "python.exe"))
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

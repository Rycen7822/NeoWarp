package bots

import (
	"crypto/sha256"
	"encoding/hex"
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
		if converted, ok := ConvertWindowsPathToWSL(distro, trimmed); ok {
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

func EffectiveBotWorkingDir(
	envID, workingDir, botID, fallbackFolder string,
	opts ...RuntimeEnvDiscoveryOptions,
) string {
	if clean := strings.TrimSpace(workingDir); clean != "" {
		return clean
	}
	if _, isWSL := ParseWSLDistro(envID); isWSL {
		var opt RuntimeEnvDiscoveryOptions
		if len(opts) > 0 {
			opt = opts[0]
		}
		return DefaultWSLBotWorkingDir(envID, botID, opt)
	}
	return strings.TrimSpace(fallbackFolder)
}

func DefaultWSLBotWorkingDir(envID, botID string, opts RuntimeEnvDiscoveryOptions) string {
	distro, isWSL := ParseWSLDistro(envID)
	if !isWSL {
		return ""
	}
	cleanID := sanitizeBotDirToken(botID)
	if cleanID == "" {
		return ""
	}
	if homeDir := resolveDefaultWSLGuestHome(distro, opts.HomeDirs, opts.WSLRoot); homeDir != "" {
		return path.Join(homeDir, "neowarp", "bot", cleanID)
	}
	return "~/neowarp/bot/" + cleanID
}

func EnsureWSLBotWorkingDir(envID, guestDir string, opts RuntimeEnvDiscoveryOptions) {
	distro, isWSL := ParseWSLDistro(envID)
	if !isWSL || !strings.HasPrefix(strings.TrimSpace(guestDir), "/") {
		return
	}
	if hostPath := wslGuestToHostPath(distro, guestDir, opts.WSLRoot); hostPath != "" {
		_ = os.MkdirAll(hostPath, 0o755)
	}
}

func DefaultWSLBotWorkingHostDir(envID, botID string, opts RuntimeEnvDiscoveryOptions) string {
	distro, isWSL := ParseWSLDistro(envID)
	if !isWSL {
		return ""
	}
	guestDir := DefaultWSLBotWorkingDir(envID, botID, opts)
	if !strings.HasPrefix(strings.TrimSpace(guestDir), "/") {
		return ""
	}
	return wslGuestToHostPath(distro, guestDir, opts.WSLRoot)
}

func SanitizeSessionDirToken(sessionID string) string {
	clean := strings.TrimSpace(sessionID)
	if clean == "" {
		return ""
	}
	var sb strings.Builder
	sb.Grow(len(clean))
	changed := false
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('_')
			changed = true
		}
	}
	token := strings.Trim(sb.String(), "_")
	if token == "" || token == "." || token == ".." {
		token = "sess"
		changed = true
	}
	if len(token) > 48 {
		token = token[:48]
		changed = true
	}
	if changed {
		sum := sha256.Sum256([]byte(clean))
		token += "-" + hex.EncodeToString(sum[:])[:8]
	}
	return token
}

func SessionScratchDir(envID, workingDir, sessionID string) string {
	ws := strings.TrimSpace(workingDir)
	tok := SanitizeSessionDirToken(sessionID)
	if ws == "" || tok == "" {
		return ""
	}
	if _, isWSL := ParseWSLDistro(envID); isWSL {
		if !strings.HasPrefix(ws, "/") {
			return ""
		}
		return path.Join(path.Clean(ws), ".neowarp", "sessions", tok)
	}
	return filepath.Join(filepath.Clean(ws), ".neowarp", "sessions", tok)
}

func SessionTempDir(envID, workingDir, sessionID string) string {
	base := SessionScratchDir(envID, workingDir, sessionID)
	if base == "" {
		return ""
	}
	if _, isWSL := ParseWSLDistro(envID); isWSL {
		return path.Join(base, "tmp")
	}
	return filepath.Join(base, "tmp")
}

func EnsureSessionScratchDir(
	envID, workingDir, sessionID string,
	opts RuntimeEnvDiscoveryOptions,
) (sessionDir, tmpDir string) {
	sessionDir = SessionScratchDir(envID, workingDir, sessionID)
	tmpDir = SessionTempDir(envID, workingDir, sessionID)
	if sessionDir == "" || tmpDir == "" {
		return "", ""
	}
	if distro, isWSL := ParseWSLDistro(envID); isWSL {
		if hostTmp := wslGuestToHostPath(distro, tmpDir, opts.WSLRoot); hostTmp != "" {
			_ = os.MkdirAll(hostTmp, 0o755)
		}
		return sessionDir, tmpDir
	}
	_ = os.MkdirAll(tmpDir, 0o755)
	return sessionDir, tmpDir
}

func RemoveSessionScratchDir(
	envID, workingDir, sessionID string,
	opts RuntimeEnvDiscoveryOptions,
) error {
	sessionDir := SessionScratchDir(envID, workingDir, sessionID)
	if sessionDir == "" {
		return nil
	}
	target := sessionDir
	if distro, isWSL := ParseWSLDistro(envID); isWSL {
		target = wslGuestToHostPath(distro, sessionDir, opts.WSLRoot)
		if target == "" {
			return nil
		}
	}
	if err := os.RemoveAll(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func sanitizeBotDirToken(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" || clean == "." || clean == ".." {
		return ""
	}
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' {
			continue
		}
		return ""
	}
	return clean
}

func resolveDefaultWSLGuestHome(distro string, explicit []string, wslRoot string) string {
	for _, h := range explicit {
		clean := path.Clean(strings.TrimSpace(h))
		if strings.HasPrefix(clean, "/") && clean != "/" {
			return clean
		}
	}
	if user := readWSLConfDefaultUser(distro, wslRoot); user != "" {
		cand := "/home/" + user
		if user == "root" {
			cand = "/root"
		}
		if hostCand := wslGuestToHostPath(distro, cand, wslRoot); hostCand != "" {
			if info, err := os.Stat(hostCand); err == nil && info.IsDir() {
				return cand
			}
		}
	}
	homes := collectWSLGuestHomes(distro, "", nil, wslRoot)
	if len(homes) == 0 {
		return ""
	}
	sort.Strings(homes)
	return homes[0]
}

func readWSLConfDefaultUser(distro, wslRoot string) string {
	confPath := wslGuestToHostPath(distro, "/etc/wsl.conf", wslRoot)
	if confPath == "" {
		return ""
	}
	raw, err := os.ReadFile(confPath)
	if err != nil {
		return ""
	}
	inUser := false
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section := strings.ToLower(strings.TrimSpace(trimmed[1 : len(trimmed)-1]))
			inUser = section == "user"
			continue
		}
		if !inUser {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "default") {
			continue
		}
		if user := sanitizeBotDirToken(strings.Trim(strings.TrimSpace(v), `"'`)); user != "" {
			return user
		}
	}
	return ""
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
		if wd := strings.TrimSpace(workingDir); strings.HasPrefix(wd, "/") {
			if hostWD := wslGuestToHostPath(distro, wd, opts.WSLRoot); hostWD != "" {
				discoverProjectVenvs(hostWD, wd, true, "linux", add)
			}
		}
		discoverWSLCondaEnvs(distro, workingDir, opts.HomeDirs, opts.WSLRoot, add)
		return out
	}
	discoverProjectVenvs(workingDir, workingDir, false, goos, add)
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
	var found []DiscoveredRuntimeEnv
	add := func(item DiscoveredRuntimeEnv) { found = append(found, item) }
	if isWSL {
		distro, _ := ParseWSLDistro(envID)
		discoverWSLCondaEnvs(distro, workingDir, opts.HomeDirs, opts.WSLRoot, add)
	} else {
		goos := opts.GOOS
		if goos == "" {
			goos = runtime.GOOS
		}
		discoverLocalCondaEnvs(opts.HomeDirs, opts.LiveEnv, goos, add)
	}
	for _, cand := range found {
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
		if converted, ok := ConvertWindowsPathToWSL(distro, cleanVal); ok {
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

func discoverProjectVenvs(hostWD, displayWD string, isWSL bool, goos string, add func(DiscoveredRuntimeEnv)) {
	hostWD = strings.TrimSpace(hostWD)
	displayWD = strings.TrimSpace(displayWD)
	if hostWD == "" || displayWD == "" {
		return
	}
	hasUVLock := fileExists(filepath.Join(hostWD, "uv.lock"))
	hasPyproject := fileExists(filepath.Join(hostWD, "pyproject.toml"))
	for _, rel := range []string{".venv", "venv"} {
		hostVenv := filepath.Join(hostWD, rel)
		if !isVenvDir(hostVenv, isWSL, goos) {
			continue
		}
		displayVenv := filepath.Join(displayWD, rel)
		if isWSL {
			displayVenv = path.Join(displayWD, rel)
		}
		kind := RuntimeKindVenv
		label := rel
		if hasUVLock || (rel == ".venv" && hasPyproject) {
			kind = RuntimeKindUV
			label = "uv (" + rel + ")"
		}
		add(DiscoveredRuntimeEnv{
			Spec:   kind + ":" + displayVenv,
			Kind:   kind,
			Label:  label,
			Detail: displayVenv,
			Prefix: displayVenv,
		})
	}
}

type condaRootSpec struct {
	hostDir    string
	displayDir string
}

func collectCondaEnvs(
	roots []condaRootSpec,
	envTxtPaths []string,
	isWSL bool,
	goos string,
	mapTxtPrefix func(string) (hostPath, displayPath string, ok bool),
	add func(DiscoveredRuntimeEnv),
) {
	type foundEnv struct {
		name   string
		prefix string
	}
	byName := map[string]foundEnv{}
	record := func(name, prefix string) {
		cleanName := strings.TrimSpace(name)
		cleanPrefix := strings.TrimSpace(prefix)
		if isWSL {
			if !strings.HasPrefix(cleanPrefix, "/") {
				return
			}
			cleanPrefix = path.Clean(cleanPrefix)
		} else {
			cleanPrefix = filepath.Clean(cleanPrefix)
		}
		if cleanName == "" || strings.HasPrefix(cleanName, ".") || cleanPrefix == "" {
			return
		}
		key := strings.ToLower(cleanName)
		if _, exists := byName[key]; !exists {
			byName[key] = foundEnv{name: cleanName, prefix: cleanPrefix}
		}
	}

	for _, r := range roots {
		if r.hostDir == "" || r.displayDir == "" {
			continue
		}
		if isCondaRootDir(r.hostDir, isWSL, goos) {
			record("base", r.displayDir)
		}
		entries, err := os.ReadDir(filepath.Join(r.hostDir, "envs"))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			disp := filepath.Join(r.displayDir, "envs", e.Name())
			if isWSL {
				disp = path.Join(r.displayDir, "envs", e.Name())
			}
			record(e.Name(), disp)
		}
	}
	for _, txt := range envTxtPaths {
		if txt == "" {
			continue
		}
		raw, err := os.ReadFile(txt)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			p := strings.TrimSpace(line)
			if p == "" || strings.HasPrefix(p, "#") {
				continue
			}
			hp, disp, ok := mapTxtPrefix(p)
			if !ok || hp == "" {
				continue
			}
			if info, err := os.Stat(hp); err != nil || !info.IsDir() {
				continue
			}
			record(condaNameFromPrefix(disp, isWSL), disp)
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

	var roots []condaRootSpec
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
		roots = append(roots, condaRootSpec{hostDir: clean, displayDir: clean})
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

	collectCondaEnvs(roots, envTxtPaths, false, goos, func(p string) (string, string, bool) {
		return p, p, true
	}, add)
}

func discoverWSLCondaEnvs(
	distro, workingDir string,
	homeDirs []string,
	wslRoot string,
	add func(DiscoveredRuntimeEnv),
) {
	homes := collectWSLGuestHomes(distro, workingDir, homeDirs, wslRoot)
	var roots []condaRootSpec
	var envTxtPaths []string
	for _, gh := range homes {
		for _, sub := range defaultCondaRoots {
			guestRoot := path.Join(gh, sub)
			if hostRoot := wslGuestToHostPath(distro, guestRoot, wslRoot); hostRoot != "" {
				roots = append(roots, condaRootSpec{hostDir: hostRoot, displayDir: guestRoot})
			}
		}
		if hostTxt := wslGuestToHostPath(distro, path.Join(gh, ".conda", "environments.txt"), wslRoot); hostTxt != "" {
			envTxtPaths = append(envTxtPaths, hostTxt)
		}
	}
	collectCondaEnvs(roots, envTxtPaths, true, "linux", func(gp string) (string, string, bool) {
		if !strings.HasPrefix(gp, "/") {
			return "", "", false
		}
		hp := wslGuestToHostPath(distro, gp, wslRoot)
		return hp, gp, hp != ""
	}, add)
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

func ParseWSLUNCPath(raw string) (distro, guestPath string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", false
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
			cleanDistro := strings.TrimSpace(rest)
			if cleanDistro == "" {
				return "", "", false
			}
			return cleanDistro, "/", true
		}
		cleanDistro := strings.TrimSpace(rest[:slash])
		if cleanDistro == "" {
			return "", "", false
		}
		tail := strings.ReplaceAll(rest[slash:], `\`, "/")
		if !strings.HasPrefix(tail, "/") {
			tail = "/" + tail
		}
		return cleanDistro, path.Clean(tail), true
	}
	return "", "", false
}

func ConvertWindowsPathToWSL(distro, raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if uncDistro, guestPath, ok := ParseWSLUNCPath(trimmed); ok {
		if distro == "" || strings.EqualFold(uncDistro, distro) {
			return guestPath, true
		}
		return "", false
	}
	norm := strings.ReplaceAll(trimmed, "/", `\`)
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

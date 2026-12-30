package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf16"
)

const (
	targetIDLocal      = "local"
	targetKindLocal    = "local"
	targetKindWSL      = "wsl"
	targetModeAuto     = "auto"
	targetModeLocal    = "local"
	targetModeWSL      = "wsl"
	deliveryModeAsUser = "as_user"
	deliveryModeNotify = "notify"
	runtimePlugin      = "plugin"
	runtimePython      = "python"
	wslPython3Path     = "/usr/bin/python3"
)

type pluginSettings struct {
	TargetMode          string `json:"target_mode,omitempty"`
	DefaultDeliveryMode string `json:"default_delivery_mode,omitempty"`
}

func normalizeTargetMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case targetModeLocal:
		return targetModeLocal
	case targetModeWSL:
		return targetModeWSL
	default:
		return targetModeAuto
	}
}

func normalizeDeliveryMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case deliveryModeNotify:
		return deliveryModeNotify
	default:
		return deliveryModeAsUser
	}
}

type targetEnv struct {
	ID                  string
	Key                 string
	Label               string
	Kind                string
	Distro              string
	ConfigDir           string
	PluginDir           string
	AntigravityDataDir  string
	SidecarQueueRoot    string
	SidecarAgyDataDir   string
	SidecarCommand      string
	SidecarArgs         []string
	SidecarRuntime      string
	RuntimeMissingError string
}

type discoverOptions struct {
	DataDir             string
	TargetMode          string
	InstalledTargets    []string
	LocalHomeDir        string
	WSLRoot             string
	RunningDistrosFn    func(ctx context.Context) ([]string, error)
	SidecarBinary       string
	LocalPythonPath     string
	DisableGoSidecar    bool
	IncludeMissingLocal bool
}

func queueRoot(dataDir string) string {
	return filepath.Join(strings.TrimSpace(dataDir), "bridges", "agy-app")
}

func buildDiscoverOptions(
	dataDir, targetMode string,
	installed []string,
	override *discoverOptions,
) discoverOptions {
	if override != nil {
		cp := *override
		if cp.DataDir == "" {
			cp.DataDir = dataDir
		}
		cp.TargetMode = normalizeTargetMode(targetMode)
		cp.InstalledTargets = installed
		return cp
	}
	exe, _ := os.Executable()
	return discoverOptions{
		DataDir:          dataDir,
		TargetMode:       normalizeTargetMode(targetMode),
		InstalledTargets: installed,
		SidecarBinary:    exe,
	}
}

func sanitizeTargetKey(targetID string) string {
	raw := strings.TrimSpace(targetID)
	if raw == "" || strings.EqualFold(raw, targetIDLocal) {
		return targetIDLocal
	}
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._")
	if out == "" {
		return "target"
	}
	return out
}

func parseWSLTargetID(targetID string) (string, bool) {
	trimmed := strings.TrimSpace(targetID)
	if len(trimmed) <= 4 || !strings.EqualFold(trimmed[:4], "wsl:") {
		return "", false
	}
	distro := strings.TrimSpace(trimmed[4:])
	if distro == "" || strings.ContainsAny(distro, `/\:*?"<>|`) {
		return "", false
	}
	return distro, true
}

func discoverTargets(ctx context.Context, opts discoverOptions) []targetEnv {
	mode := normalizeTargetMode(opts.TargetMode)
	wantLocal := mode == targetModeAuto || mode == targetModeLocal
	wantWSL := (mode == targetModeAuto || mode == targetModeWSL) &&
		(runtime.GOOS == "windows" || strings.TrimSpace(opts.WSLRoot) != "" || opts.RunningDistrosFn != nil)

	installedSet := make(map[string]struct{}, len(opts.InstalledTargets))
	for _, raw := range opts.InstalledTargets {
		if id := strings.TrimSpace(raw); id != "" {
			installedSet[strings.ToLower(id)] = struct{}{}
		}
	}

	var out []targetEnv
	seen := make(map[string]struct{})
	addTarget := func(t targetEnv) {
		k := strings.ToLower(t.ID)
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		out = append(out, t)
	}

	if wantLocal {
		if t, ok := buildLocalTarget(opts); ok {
			addTarget(t)
		}
	}
	if wantWSL {
		for _, distro := range probeRunningWSLDistros(ctx, opts) {
			id := "wsl:" + distro
			_, wasInstalled := installedSet[strings.ToLower(id)]
			if t, ok := buildWSLTarget(distro, opts, wasInstalled); ok {
				addTarget(t)
			}
		}
		for _, raw := range opts.InstalledTargets {
			distro, isWSL := parseWSLTargetID(raw)
			if !isWSL {
				continue
			}
			id := "wsl:" + distro
			if _, exists := seen[strings.ToLower(id)]; exists {
				continue
			}
			if t, ok := buildWSLTarget(distro, opts, true); ok {
				addTarget(t)
			}
		}
	}
	return out
}

func buildLocalTarget(opts discoverOptions) (targetEnv, bool) {
	homeDir := strings.TrimSpace(opts.LocalHomeDir)
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil || strings.TrimSpace(homeDir) == "" {
			return targetEnv{}, false
		}
	}
	cfgDir := filepath.Join(homeDir, ".gemini", "config")
	agyDir := filepath.Join(homeDir, ".gemini", "antigravity")
	_, wasInstalled := containsIgnoreCase(opts.InstalledTargets, targetIDLocal)
	if !opts.IncludeMissingLocal && !wasInstalled && !isExistingDir(cfgDir) && !isExistingDir(agyDir) {
		return targetEnv{}, false
	}
	label := "Local"
	switch runtime.GOOS {
	case "windows":
		label = "Windows (local)"
	case "darwin":
		label = "macOS (local)"
	case "linux":
		label = "Linux (local)"
	}
	qRoot := queueRoot(opts.DataDir)
	t := targetEnv{
		ID:                 targetIDLocal,
		Key:                targetIDLocal,
		Label:              label,
		Kind:               targetKindLocal,
		ConfigDir:          cfgDir,
		PluginDir:          filepath.Join(cfgDir, "plugins", pluginID),
		AntigravityDataDir: agyDir,
		SidecarQueueRoot:   qRoot,
		SidecarAgyDataDir:  agyDir,
	}
	resolveLocalRuntime(&t, opts)
	return t, true
}

func resolveLocalRuntime(t *targetEnv, opts discoverOptions) {
	if !opts.DisableGoSidecar {
		bin := strings.TrimSpace(opts.SidecarBinary)
		if bin != "" && isUsablePluginBinary(bin) {
			t.SidecarCommand = bin
			t.SidecarArgs = []string{"sidecar", "--config", "bridge_config.json"}
			t.SidecarRuntime = runtimePlugin
			return
		}
	}
	py := strings.TrimSpace(opts.LocalPythonPath)
	if py == "" {
		py = resolveLocalPython()
	}
	if py != "" {
		t.SidecarCommand = py
		t.SidecarArgs = []string{"-u", "bridge.py"}
		t.SidecarRuntime = runtimePython
		return
	}
	t.RuntimeMissingError = "neither plugin sidecar binary nor Python 3 is available on this host"
}

func isUsablePluginBinary(p string) bool {
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return false
	}
	base := strings.ToLower(filepath.Base(p))
	return !strings.Contains(base, ".test")
}

func resolveLocalPython() string {
	candidates := []string{"python3", "python"}
	if runtime.GOOS == "windows" {
		candidates = []string{"python", "python3"}
	}
	for _, name := range candidates {
		p, err := exec.LookPath(name)
		if err != nil || strings.TrimSpace(p) == "" {
			continue
		}
		if runtime.GOOS == "windows" && strings.Contains(strings.ToLower(filepath.Clean(p)), `\microsoft\windowsapps\`) {
			continue
		}
		return p
	}
	return ""
}

func probeRunningWSLDistros(ctx context.Context, opts discoverOptions) []string {
	if opts.RunningDistrosFn != nil {
		list, err := opts.RunningDistrosFn(ctx)
		if err != nil {
			return nil
		}
		return list
	}
	if runtime.GOOS != "windows" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "wsl.exe", "--list", "--running", "--quiet")
	hideCommandWindow(cmd)
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(decodeWSLText(stdout.Bytes()), "\r\n", "\n"), "\n") {
		if name := strings.TrimSpace(line); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func decodeWSLText(raw []byte) string {
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		raw = raw[2:]
		n := len(raw) / 2
		u16 := make([]uint16, n)
		for i := 0; i < n; i++ {
			u16[i] = binary.LittleEndian.Uint16(raw[i*2 : i*2+2])
		}
		return string(utf16.Decode(u16))
	}
	return strings.ReplaceAll(string(raw), "\x00", "")
}

func buildWSLTarget(distro string, opts discoverOptions, includeIfMissing bool) (targetEnv, bool) {
	guestHome := resolveWSLGuestHome(distro, opts.WSLRoot)
	if guestHome == "" {
		if !includeIfMissing {
			return targetEnv{}, false
		}
		return targetEnv{
			ID:                  "wsl:" + distro,
			Key:                 sanitizeTargetKey("wsl:" + distro),
			Label:               fmt.Sprintf("WSL · %s", distro),
			Kind:                targetKindWSL,
			Distro:              distro,
			RuntimeMissingError: fmt.Sprintf("WSL distro %q is not reachable or has no user home directory", distro),
		}, true
	}
	guestCfg := path.Join(guestHome, ".gemini", "config")
	guestAgy := path.Join(guestHome, ".gemini", "antigravity")
	hostCfg := wslGuestToHost(distro, guestCfg, opts.WSLRoot)
	hostAgy := wslGuestToHost(distro, guestAgy, opts.WSLRoot)
	if !includeIfMissing && !isExistingDir(hostCfg) && !isExistingDir(hostAgy) {
		return targetEnv{}, false
	}
	qRoot := queueRoot(opts.DataDir)
	sidecarQRoot := qRoot
	if strings.TrimSpace(opts.WSLRoot) == "" {
		if mapped := windowsPathToWSL(qRoot); mapped != "" {
			sidecarQRoot = mapped
		}
	}
	return targetEnv{
		ID:                 "wsl:" + distro,
		Key:                sanitizeTargetKey("wsl:" + distro),
		Label:              fmt.Sprintf("WSL · %s", distro),
		Kind:               targetKindWSL,
		Distro:             distro,
		ConfigDir:          hostCfg,
		PluginDir:          filepath.Join(hostCfg, "plugins", pluginID),
		AntigravityDataDir: hostAgy,
		SidecarQueueRoot:   sidecarQRoot,
		SidecarAgyDataDir:  guestAgy,
		SidecarCommand:     wslPython3Path,
		SidecarArgs:        []string{"-u", "bridge.py"},
		SidecarRuntime:     runtimePython,
	}, true
}

func windowsPathToWSL(hostPath string) string {
	clean := filepath.Clean(strings.TrimSpace(hostPath))
	if len(clean) >= 2 && clean[1] == ':' {
		drive := strings.ToLower(string(clean[0]))
		rest := filepath.ToSlash(clean[2:])
		if !strings.HasPrefix(rest, "/") {
			rest = "/" + rest
		}
		return "/mnt/" + drive + rest
	}
	return ""
}

func resolveWSLGuestHome(distro, wslRoot string) string {
	if user := readWSLConfDefaultUser(distro, wslRoot); user != "" {
		cand := "/home/" + user
		if user == "root" {
			cand = "/root"
		}
		if host := wslGuestToHost(distro, cand, wslRoot); host != "" && isExistingDir(host) {
			return cand
		}
	}
	hostHomes := wslGuestToHost(distro, "/home", wslRoot)
	if hostHomes == "" {
		return ""
	}
	entries, err := os.ReadDir(hostHomes)
	if err != nil {
		return ""
	}
	var homes []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			homes = append(homes, "/home/"+e.Name())
		}
	}
	sort.Strings(homes)
	for _, h := range homes {
		if isExistingDir(wslGuestToHost(distro, path.Join(h, ".gemini", "config"), wslRoot)) {
			return h
		}
	}
	if len(homes) > 0 {
		return homes[0]
	}
	return ""
}

func readWSLConfDefaultUser(distro, wslRoot string) string {
	confPath := wslGuestToHost(distro, "/etc/wsl.conf", wslRoot)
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
			inUser = strings.EqualFold(strings.TrimSpace(trimmed[1:len(trimmed)-1]), "user")
			continue
		}
		if !inUser {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "default") {
			continue
		}
		user := strings.Trim(strings.TrimSpace(v), `"'`)
		if user != "" && !strings.ContainsAny(user, `/\ `) && user != "." && user != ".." {
			return user
		}
	}
	return ""
}

func wslGuestToHost(distro, guestPath, wslRoot string) string {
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

func isExistingDir(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func containsIgnoreCase(list []string, target string) (int, bool) {
	for i, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), strings.TrimSpace(target)) {
			return i, true
		}
	}
	return -1, false
}

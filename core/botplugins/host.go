package botplugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/botpluginv1"
)

const (
	defaultStatusTimeout = 6 * time.Second
	defaultApplyTimeout  = 15 * time.Second
)

// CallerContext carries caller Bot metadata injected into enabled plugin MCP processes.
type CallerContext struct {
	BotID     string
	BotName   string
	SessionID string
}

// Host manages manifest discovery, one-shot lifecycle calls, and Bot MCP/skill resolution.
type Host struct {
	dataDir   string
	mu        sync.RWMutex
	manifests map[string]botpluginv1.Manifest
}

// NewHost creates a Bot plugin host bound to dataDir without spawning any plugin process.
func NewHost(dataDir string) *Host {
	return &Host{
		dataDir:   strings.TrimSpace(dataDir),
		manifests: make(map[string]botpluginv1.Manifest),
	}
}

// Reload rescans <dataDir>/plugins/bots.d/*.json and replaces the active manifest map.
func (h *Host) Reload() (int, error) {
	list, err := DiscoverManifests(h.dataDir)
	next := make(map[string]botpluginv1.Manifest, len(list))
	for _, m := range list {
		next[m.ID] = m
	}
	h.mu.Lock()
	h.manifests = next
	h.mu.Unlock()
	return len(next), err
}

// Manifests returns a sorted snapshot of discovered plugin manifests.
func (h *Host) Manifests() []botpluginv1.Manifest {
	h.mu.RLock()
	ids := slices.Sorted(maps.Keys(h.manifests))
	out := make([]botpluginv1.Manifest, 0, len(ids))
	for _, id := range ids {
		out = append(out, h.manifests[id])
	}
	h.mu.RUnlock()
	return out
}

// Get returns a discovered manifest by normalized plugin ID.
func (h *Host) Get(pluginID string) (botpluginv1.Manifest, bool) {
	id := strings.ToLower(strings.TrimSpace(pluginID))
	h.mu.RLock()
	m, ok := h.manifests[id]
	h.mu.RUnlock()
	return m, ok
}

// Status runs `<plugin> status` once and returns its generic status payload.
func (h *Host) Status(
	ctx context.Context,
	m botpluginv1.Manifest,
	cfg config.BotPluginConfig,
) (botpluginv1.StatusResult, error) {
	settingsJSON := encodeSettingsJSON(m, cfg.Settings)
	args := append(slices.Clone(m.Args),
		"status",
		"--data-dir", h.dataDir,
		"--enabled", strconv.FormatBool(cfg.Enabled),
		"--settings", settingsJSON,
	)
	raw, err := h.runOnce(ctx, m, args, defaultStatusTimeout)
	if err != nil {
		return botpluginv1.StatusResult{State: "error", Error: err.Error()}, err
	}
	var res botpluginv1.StatusResult
	if jerr := json.Unmarshal(bytes.TrimSpace(raw), &res); jerr != nil {
		return botpluginv1.StatusResult{State: "error", Error: fmt.Sprintf("invalid status json: %v", jerr)}, jerr
	}
	if strings.TrimSpace(res.State) == "" {
		res.State = "not_installed"
	}
	return res, nil
}

// Apply runs `<plugin> apply` once to install, update, or uninstall plugin assets.
func (h *Host) Apply(
	ctx context.Context,
	m botpluginv1.Manifest,
	cfg config.BotPluginConfig,
	reinstall bool,
) (botpluginv1.ApplyResult, error) {
	settingsJSON := encodeSettingsJSON(m, cfg.Settings)
	args := append(slices.Clone(m.Args),
		"apply",
		"--data-dir", h.dataDir,
		"--enabled", strconv.FormatBool(cfg.Enabled),
		"--reinstall", strconv.FormatBool(reinstall),
		"--settings", settingsJSON,
	)
	raw, err := h.runOnce(ctx, m, args, defaultApplyTimeout)
	if err != nil {
		return botpluginv1.ApplyResult{OK: false, Enabled: cfg.Enabled, State: "error", Error: err.Error()}, err
	}
	var res botpluginv1.ApplyResult
	if jerr := json.Unmarshal(bytes.TrimSpace(raw), &res); jerr != nil {
		return botpluginv1.ApplyResult{
			OK:      false,
			Enabled: cfg.Enabled,
			State:   "error",
			Error:   fmt.Sprintf("invalid apply json: %v", jerr),
		}, jerr
	}
	if strings.TrimSpace(res.State) == "" {
		if res.OK {
			res.State = "online"
		} else {
			res.State = "error"
		}
	}
	return res, nil
}

// ResolveMCPServers returns stdio MCP specs for all enabled Bot plugins declaring an MCP section.
func (h *Host) ResolveMCPServers(
	configs map[string]config.BotPluginConfig,
	caller CallerContext,
) []adapters.MCPServerSpec {
	manifests := h.Manifests()
	if len(manifests) == 0 {
		return nil
	}
	var out []adapters.MCPServerSpec
	for _, m := range manifests {
		if m.MCP == nil {
			continue
		}
		cfg := configs[m.ID]
		if !cfg.Enabled {
			continue
		}
		cmdPath, err := ResolvePluginPath(h.dataDir, m.Command)
		if err != nil {
			continue
		}
		if info, serr := os.Stat(cmdPath); serr != nil || info.IsDir() {
			continue
		}
		args := append(slices.Clone(m.Args), m.MCP.Args...)
		env := make(map[string]string, len(m.Env)+len(m.MCP.Env)+5)
		for k, v := range m.Env {
			env[k] = v
		}
		for k, v := range m.MCP.Env {
			env[k] = v
		}
		env["NEOWARP_DATA_DIR"] = h.dataDir
		env["NEOWARP_PLUGIN_ID"] = m.ID
		env["NEOWARP_PLUGIN_SETTINGS"] = encodeSettingsJSON(m, cfg.Settings)
		if strings.TrimSpace(caller.BotID) != "" {
			env["NEOWARP_BOT_ID"] = strings.TrimSpace(caller.BotID)
		}
		if strings.TrimSpace(caller.BotName) != "" {
			env["NEOWARP_BOT_NAME"] = strings.TrimSpace(caller.BotName)
		}
		if strings.TrimSpace(caller.SessionID) != "" {
			env["NEOWARP_SESSION_ID"] = strings.TrimSpace(caller.SessionID)
		}
		out = append(out, adapters.MCPServerSpec{
			Name:    m.MCP.Name,
			Command: cmdPath,
			Args:    args,
			Env:     env,
		})
	}
	return out
}

// ResolveSkillDirs returns individual skill directories (containing SKILL.md) for enabled plugins.
func (h *Host) ResolveSkillDirs(configs map[string]config.BotPluginConfig) []string {
	manifests := h.Manifests()
	if len(manifests) == 0 {
		return nil
	}
	var out []string
	for _, m := range manifests {
		if m.SkillDir == "" || !configs[m.ID].Enabled {
			continue
		}
		root, err := ResolvePluginPath(h.dataDir, m.SkillDir)
		if err != nil {
			continue
		}
		if info, serr := os.Stat(filepath.Join(root, "SKILL.md")); serr == nil && !info.IsDir() {
			out = append(out, root)
			continue
		}
		entries, rerr := os.ReadDir(root)
		if rerr != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			cand := filepath.Join(root, e.Name())
			if info, serr := os.Stat(filepath.Join(cand, "SKILL.md")); serr == nil && !info.IsDir() {
				out = append(out, cand)
			}
		}
	}
	return out
}

func (h *Host) runOnce(
	ctx context.Context,
	m botpluginv1.Manifest,
	args []string,
	timeout time.Duration,
) ([]byte, error) {
	cmdPath, err := ResolvePluginPath(h.dataDir, m.Command)
	if err != nil {
		return nil, err
	}
	if _, serr := os.Stat(cmdPath); serr != nil {
		return nil, fmt.Errorf("botplugins: binary %s unavailable: %w", cmdPath, serr)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, cmdPath, args...)
	procutil.HideWindow(cmd)
	cmd.Dir = filepath.Dir(cmdPath)
	env := os.Environ()
	for k, v := range m.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("botplugins: %s timed out", m.ID)
		}
		if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
			return stdout.Bytes(), nil
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("botplugins: %s failed: %s", m.ID, msg)
	}
	return stdout.Bytes(), nil
}

func encodeSettingsJSON(m botpluginv1.Manifest, settings map[string]any) string {
	merged := make(map[string]any, len(m.ConfigSchema)+len(settings))
	for _, f := range m.ConfigSchema {
		if f.Default != nil {
			merged[f.Key] = f.Default
		}
	}
	for k, v := range settings {
		if tk := strings.TrimSpace(k); tk != "" {
			merged[tk] = v
		}
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

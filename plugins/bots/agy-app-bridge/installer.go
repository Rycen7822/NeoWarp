package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	managedBy            = "neowarp"
	pluginID             = "neowarp-agy-bridge"
	sidecarName          = "neowarp-bridge"
	managedMarkerFile    = ".neowarp-managed.json"
	schemaVersion        = 1
	heartbeatFreshness   = 45 * time.Second
	defaultHeartbeatSec  = 15
	uninstallWaitTimeout = 1500 * time.Millisecond

	stateNotInstalled = "not_installed"
	stateWaiting      = "waiting"
	stateOnline       = "online"
	stateDrifted      = "drifted"
	stateError        = "error"
)

//go:embed assets/bridge.py
var embeddedBridgePy string

var (
	errUnmanagedPluginExists = errors.New("agy-app-bridge: plugin directory exists without valid NeoWarp managed marker")
	errSymlinkPathRejected   = errors.New("agy-app-bridge: symlink detected in plugin installation path")
	errRuntimeUnavailable    = errors.New("agy-app-bridge: sidecar runtime unavailable")
)

type pluginManifest struct {
	Name        string `json:"name"`
	Author      string `json:"author"`
	Description string `json:"description"`
}

type sidecarManifest struct {
	DisplayName   string   `json:"display_name"`
	Description   string   `json:"description"`
	Command       string   `json:"command"`
	Args          []string `json:"args"`
	RestartPolicy string   `json:"restart_policy"`
}

type bridgeConfig struct {
	TargetID             string `json:"target_id"`
	TargetKey            string `json:"target_key"`
	QueueRoot            string `json:"queue_root"`
	AntigravityDataDir   string `json:"antigravity_data_dir"`
	HeartbeatIntervalSec int    `json:"heartbeat_interval_sec"`
}

type managedMarker struct {
	ManagedBy   string `json:"managed_by"`
	PluginID    string `json:"plugin_id"`
	SchemaVer   int    `json:"schema_version"`
	AssetHash   string `json:"asset_hash"`
	TargetID    string `json:"target_id"`
	BridgeDir   string `json:"bridge_dir"`
	Runtime     string `json:"runtime,omitempty"`
	InstalledAt string `json:"installed_at"`
}

type persistedPluginState struct {
	InstalledTargets []string `json:"installed_targets,omitempty"`
}

type targetStatus struct {
	ID                 string `json:"id"`
	Label              string `json:"label,omitempty"`
	State              string `json:"state"`
	Detail             string `json:"detail,omitempty"`
	Error              string `json:"error,omitempty"`
	SidecarOnline      bool   `json:"sidecar_online,omitempty"`
	AgentAPIAvailable  bool   `json:"agentapi_available,omitempty"`
	Runtime            string `json:"runtime,omitempty"`
	LastHeartbeatAt    string `json:"last_heartbeat_at,omitempty"`
	LastHeartbeatAgoMs int64  `json:"last_heartbeat_ago_ms,omitempty"`
}

func pluginStatePath(dataDir string) string {
	return filepath.Join(queueRoot(dataDir), "state.json")
}

func loadPersistedState(dataDir string) persistedPluginState {
	raw, err := os.ReadFile(pluginStatePath(dataDir))
	if err != nil {
		return persistedPluginState{}
	}
	var st persistedPluginState
	_ = json.Unmarshal(raw, &st)
	return st
}

func savePersistedState(dataDir string, st persistedPluginState) error {
	raw, err := marshalPrettyJSON(st)
	if err != nil {
		return err
	}
	return writeFileAtomic(pluginStatePath(dataDir), raw, 0o600)
}

func inspectTarget(dataDir string, t targetEnv, now time.Time) targetStatus {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	st := targetStatus{
		ID:      t.ID,
		Label:   t.Label,
		State:   stateNotInstalled,
		Detail:  t.PluginDir,
		Runtime: t.SidecarRuntime,
	}
	if t.RuntimeMissingError != "" {
		st.State = stateError
		st.Error = t.RuntimeMissingError
		return st
	}
	if strings.TrimSpace(t.PluginDir) == "" {
		st.State = stateError
		st.Error = "plugin directory could not be resolved"
		return st
	}
	if err := verifyNoSymlinkPath(t.ConfigDir, t.PluginDir); err != nil {
		st.State = stateError
		st.Error = err.Error()
		return st
	}

	info, err := os.Lstat(t.PluginDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st
		}
		st.State = stateError
		st.Error = err.Error()
		return st
	}
	if !info.IsDir() {
		st.State = stateError
		st.Error = errUnmanagedPluginExists.Error()
		return st
	}
	marker, err := readManagedMarker(t.PluginDir)
	if err != nil {
		st.State = stateError
		st.Error = err.Error()
		return st
	}
	expectedFiles, expectedHash, err := buildTargetAssets(t)
	if err != nil {
		st.State = stateError
		st.Error = err.Error()
		return st
	}
	drifted := marker.AssetHash != expectedHash || !diskMatchesFiles(t.PluginDir, expectedFiles)

	hb, hbErr := readHeartbeat(dataDir, t.Key)
	if hbErr == nil && hb.UpdatedAtTime != nil {
		age := now.Sub(*hb.UpdatedAtTime)
		if age < 0 {
			age = 0
		}
		st.LastHeartbeatAt = hb.UpdatedAt
		st.LastHeartbeatAgoMs = age.Milliseconds()
		st.AgentAPIAvailable = hb.AgentAPIAvailable
		if hb.Runtime != "" {
			st.Runtime = hb.Runtime
		}
		if age <= heartbeatFreshness {
			st.SidecarOnline = true
		}
	}

	switch {
	case drifted:
		st.State = stateDrifted
	case st.SidecarOnline:
		st.State = stateOnline
	default:
		st.State = stateWaiting
	}
	return st
}

func installTarget(dataDir string, t targetEnv, now time.Time) (managedMarker, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if t.RuntimeMissingError != "" {
		return managedMarker{}, fmt.Errorf("%w: %s", errRuntimeUnavailable, t.RuntimeMissingError)
	}
	if strings.TrimSpace(t.PluginDir) == "" || strings.TrimSpace(t.ConfigDir) == "" {
		return managedMarker{}, errors.New("agy-app-bridge: empty plugin destination")
	}
	if err := verifyNoSymlinkPath(t.ConfigDir, t.PluginDir); err != nil {
		return managedMarker{}, err
	}
	if info, err := os.Lstat(t.PluginDir); err == nil {
		if !info.IsDir() {
			return managedMarker{}, errUnmanagedPluginExists
		}
		if _, merr := readManagedMarker(t.PluginDir); merr != nil {
			return managedMarker{}, merr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return managedMarker{}, err
	}

	_ = clearUninstallSignal(dataDir, t.Key)
	if err := ensureQueueDirs(dataDir, t.Key); err != nil {
		return managedMarker{}, err
	}

	files, hash, err := buildTargetAssets(t)
	if err != nil {
		return managedMarker{}, err
	}
	if err := os.MkdirAll(filepath.Join(t.PluginDir, "sidecars", sidecarName), 0o755); err != nil {
		return managedMarker{}, err
	}
	for rel, content := range files {
		dst := filepath.Join(t.PluginDir, filepath.FromSlash(rel))
		mode := os.FileMode(0o644)
		if strings.HasSuffix(rel, ".py") {
			mode = 0o755
		}
		if err := writeFileAtomic(dst, content, mode); err != nil {
			return managedMarker{}, err
		}
	}
	marker := managedMarker{
		ManagedBy:   managedBy,
		PluginID:    pluginID,
		SchemaVer:   schemaVersion,
		AssetHash:   hash,
		TargetID:    t.ID,
		BridgeDir:   t.SidecarQueueRoot,
		Runtime:     t.SidecarRuntime,
		InstalledAt: now.UTC().Format(time.RFC3339),
	}
	markerRaw, err := marshalPrettyJSON(marker)
	if err != nil {
		return managedMarker{}, err
	}
	if err := writeFileAtomic(filepath.Join(t.PluginDir, managedMarkerFile), markerRaw, 0o644); err != nil {
		return managedMarker{}, err
	}
	return marker, nil
}

func uninstallTarget(ctx context.Context, dataDir string, t targetEnv) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(t.PluginDir) == "" {
		if t.RuntimeMissingError != "" {
			return errors.New(t.RuntimeMissingError)
		}
		return errors.New("agy-app-bridge: empty plugin directory")
	}
	if err := verifyNoSymlinkPath(t.ConfigDir, t.PluginDir); err != nil {
		return err
	}
	info, err := os.Lstat(t.PluginDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			_ = clearUninstallSignal(dataDir, t.Key)
			_ = removeHeartbeat(dataDir, t.Key)
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return errUnmanagedPluginExists
	}
	if _, err := readManagedMarker(t.PluginDir); err != nil {
		return err
	}

	_ = writeUninstallSignal(dataDir, t.Key)
	waitForSidecarStop(ctx, dataDir, t.Key, uninstallWaitTimeout)

	var removeErr error
	for attempt := 0; attempt < 5; attempt++ {
		removeErr = os.RemoveAll(t.PluginDir)
		if removeErr == nil {
			break
		}
		if _, statErr := os.Lstat(t.PluginDir); errors.Is(statErr, os.ErrNotExist) {
			removeErr = nil
			break
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 120 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	if removeErr != nil {
		return fmt.Errorf("agy-app-bridge: remove managed plugin %s: %w", t.PluginDir, removeErr)
	}
	_ = removeHeartbeat(dataDir, t.Key)
	_ = clearUninstallSignal(dataDir, t.Key)
	return nil
}

func waitForSidecarStop(ctx context.Context, dataDir, targetKey string, maxWait time.Duration) {
	hbPath := heartbeatPath(dataDir, targetKey)
	if _, err := os.Stat(hbPath); errors.Is(err, os.ErrNotExist) {
		return
	}
	deadline := time.Now().Add(maxWait)
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		if _, err := os.Stat(hbPath); errors.Is(err, os.ErrNotExist) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func buildTargetAssets(t targetEnv) (map[string][]byte, string, error) {
	cfg := bridgeConfig{
		TargetID:             t.ID,
		TargetKey:            t.Key,
		QueueRoot:            t.SidecarQueueRoot,
		AntigravityDataDir:   t.SidecarAgyDataDir,
		HeartbeatIntervalSec: defaultHeartbeatSec,
	}
	pluginJSON, err := marshalPrettyJSON(pluginManifest{
		Name:        pluginID,
		Author:      "NeoWarp",
		Description: "Official Sidecar bridge allowing NeoWarp Bots to notify Antigravity App sessions via agentapi.",
	})
	if err != nil {
		return nil, "", err
	}
	sidecarJSON, err := marshalPrettyJSON(sidecarManifest{
		DisplayName:   "NeoWarp Bridge",
		Description:   "Local file-queue bridge enabling NeoWarp Bots to notify Antigravity App sessions via agentapi.",
		Command:       t.SidecarCommand,
		Args:          t.SidecarArgs,
		RestartPolicy: "on-failure",
	})
	if err != nil {
		return nil, "", err
	}
	bridgeCfgJSON, err := marshalPrettyJSON(cfg)
	if err != nil {
		return nil, "", err
	}
	files := map[string][]byte{
		"plugin.json": pluginJSON,
		"sidecars/" + sidecarName + "/sidecar.json":       sidecarJSON,
		"sidecars/" + sidecarName + "/bridge_config.json": bridgeCfgJSON,
		"sidecars/" + sidecarName + "/bridge.py":          []byte(normalizeLF(embeddedBridgePy)),
	}
	return files, computeFilesHash(t.ID, files), nil
}

func computeFilesHash(targetID string, files map[string][]byte) string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	_, _ = h.Write([]byte(targetID + "\n"))
	for _, k := range keys {
		_, _ = h.Write([]byte(k + "\n"))
		_, _ = h.Write(files[k])
		_, _ = h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func readManagedMarker(pluginDir string) (managedMarker, error) {
	markerPath := filepath.Join(pluginDir, managedMarkerFile)
	info, err := os.Lstat(markerPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return managedMarker{}, errUnmanagedPluginExists
		}
		return managedMarker{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return managedMarker{}, errSymlinkPathRejected
	}
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		return managedMarker{}, err
	}
	var m managedMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		return managedMarker{}, fmt.Errorf("%w: %v", errUnmanagedPluginExists, err)
	}
	if m.ManagedBy != managedBy || m.PluginID != pluginID {
		return managedMarker{}, errUnmanagedPluginExists
	}
	return m, nil
}

func diskMatchesFiles(pluginDir string, expected map[string][]byte) bool {
	for rel, want := range expected {
		p := filepath.Join(pluginDir, filepath.FromSlash(rel))
		info, err := os.Lstat(p)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
			return false
		}
		got, err := os.ReadFile(p)
		if err != nil || normalizeLF(string(got)) != normalizeLF(string(want)) {
			return false
		}
	}
	return true
}

func verifyNoSymlinkPath(configDir, pluginDir string) error {
	cleanCfg := filepath.Clean(configDir)
	cleanPlugin := filepath.Clean(pluginDir)
	pluginsDir := filepath.Join(cleanCfg, "plugins")
	for _, p := range []string{cleanCfg, pluginsDir, cleanPlugin} {
		if p == "" || p == "." {
			continue
		}
		info, err := os.Lstat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", errSymlinkPathRejected, p)
		}
	}
	return nil
}

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".neowarp-agy-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(perm); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		if runtime.GOOS == "windows" {
			_ = os.Remove(dst)
			if rerr := os.Rename(tmpPath, dst); rerr != nil {
				return rerr
			}
		} else {
			return err
		}
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(dst, perm)
	}
	ok = true
	return nil
}

func marshalPrettyJSON(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func normalizeLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// Package botplugins implements NeoWarp's vendor-agnostic external Bot plugin host,
// manifest discovery under <dataDir>/plugins/bots.d/*.json, and lifecycle/MCP/skill wiring.
package botplugins

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/protocol/botpluginv1"
)

const (
	maxManifestBytes = 1 << 20
	maxIDLength      = 64
)

var (
	ErrInvalidManifest     = errors.New("botplugins: invalid manifest")
	ErrUnsupportedProtocol = errors.New("botplugins: unsupported protocol version")
)

// PluginDir returns the declarative bots.d manifest directory under dataDir.
func PluginDir(dataDir string) string {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return ""
	}
	return filepath.Join(trimmed, "plugins", "bots.d")
}

// NormalizeManifest validates and normalizes m against botplugin.v1 safety rules.
func NormalizeManifest(m botpluginv1.Manifest) (botpluginv1.Manifest, error) {
	if m.ProtocolVersion != botpluginv1.ProtocolVersion {
		return botpluginv1.Manifest{}, fmt.Errorf(
			"%w: got %d, want %d", ErrUnsupportedProtocol, m.ProtocolVersion, botpluginv1.ProtocolVersion,
		)
	}
	id, err := normalizePluginID(m.ID)
	if err != nil {
		return botpluginv1.Manifest{}, err
	}
	cmd := strings.TrimSpace(m.Command)
	if cmd == "" || strings.ContainsAny(cmd, "\x00\r\n") {
		return botpluginv1.Manifest{}, fmt.Errorf("%w: invalid command", ErrInvalidManifest)
	}
	args := make([]string, 0, len(m.Args))
	for _, a := range m.Args {
		if strings.ContainsRune(a, '\x00') {
			return botpluginv1.Manifest{}, fmt.Errorf("%w: arg contains NUL byte", ErrInvalidManifest)
		}
		args = append(args, a)
	}
	env, err := normalizeEnvMap(m.Env)
	if err != nil {
		return botpluginv1.Manifest{}, err
	}
	schema, err := normalizeConfigSchema(m.ConfigSchema)
	if err != nil {
		return botpluginv1.Manifest{}, err
	}
	var mcpSpec *botpluginv1.MCPSpec
	if m.MCP != nil {
		name := strings.TrimSpace(m.MCP.Name)
		if name == "" || strings.ContainsAny(name, " \t\r\n\x00/\\") {
			return botpluginv1.Manifest{}, fmt.Errorf("%w: invalid mcp.name %q", ErrInvalidManifest, m.MCP.Name)
		}
		transport := strings.ToLower(strings.TrimSpace(m.MCP.Transport))
		if transport == "" {
			transport = "stdio"
		}
		if transport != "stdio" {
			return botpluginv1.Manifest{}, fmt.Errorf("%w: unsupported mcp.transport %q", ErrInvalidManifest, m.MCP.Transport)
		}
		mcpEnv, merr := normalizeEnvMap(m.MCP.Env)
		if merr != nil {
			return botpluginv1.Manifest{}, merr
		}
		mcpSpec = &botpluginv1.MCPSpec{
			Name:      name,
			Transport: transport,
			Args:      slices.Clone(m.MCP.Args),
			Env:       mcpEnv,
		}
	}
	skillDir := strings.TrimSpace(m.SkillDir)
	if strings.ContainsAny(skillDir, "\x00\r\n") {
		return botpluginv1.Manifest{}, fmt.Errorf("%w: invalid skill_dir", ErrInvalidManifest)
	}
	display := strings.TrimSpace(m.DisplayName)
	if display == "" {
		display = id
	}
	return botpluginv1.Manifest{
		ProtocolVersion: botpluginv1.ProtocolVersion,
		ID:              id,
		DisplayName:     display,
		Description:     strings.TrimSpace(m.Description),
		Command:         cmd,
		Args:            args,
		Env:             env,
		ConfigSchema:    schema,
		MCP:             mcpSpec,
		SkillDir:        skillDir,
		SourcePath:      m.SourcePath,
	}, nil
}

// DiscoverManifests scans <dataDir>/plugins/bots.d/*.json and returns sorted valid manifests.
func DiscoverManifests(dataDir string) ([]botpluginv1.Manifest, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return nil, nil
	}
	pluginsRoot := filepath.Join(trimmed, "plugins")
	if _, err := checkRegularDir(pluginsRoot, "plugins root", true); err != nil {
		return nil, err
	}

	dir := filepath.Join(pluginsRoot, "bots.d")
	exists, err := checkRegularDir(dir, "bots.d", true)
	if err != nil || !exists {
		return nil, err
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("botplugins: read bots.d: %w", err)
	}

	byID := make(map[string]botpluginv1.Manifest)
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if !strings.EqualFold(filepath.Ext(name), ".json") || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
			continue
		}
		fullPath := filepath.Join(dir, name)
		info, lerr := os.Lstat(fullPath)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() || info.Size() > maxManifestBytes {
			continue
		}
		raw, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			errs = append(errs, fmt.Errorf("botplugins: read %s: %w", name, rerr))
			continue
		}
		var parsed botpluginv1.Manifest
		if jerr := json.Unmarshal(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}), &parsed); jerr != nil {
			errs = append(errs, fmt.Errorf("botplugins: parse %s: %w", name, jerr))
			continue
		}
		parsed.SourcePath = fullPath
		norm, nerr := NormalizeManifest(parsed)
		if nerr != nil {
			errs = append(errs, fmt.Errorf("botplugins: %s: %w", name, nerr))
			continue
		}
		byID[norm.ID] = norm
	}

	ids := slices.Sorted(maps.Keys(byID))
	out := make([]botpluginv1.Manifest, 0, len(ids))
	for _, id := range ids {
		out = append(out, byID[id])
	}
	return out, errors.Join(errs...)
}

func checkRegularDir(path, label string, allowMissing bool) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && allowMissing {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("botplugins: stat %s: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("%w: %s is not a regular directory", ErrInvalidManifest, label)
	}
	return true, nil
}

func isPluginIDChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
}

func normalizePluginID(raw string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if id == "" || len(id) > maxIDLength {
		return "", fmt.Errorf("%w: id must be 1..%d chars", ErrInvalidManifest, maxIDLength)
	}
	for i := 0; i < len(id); i++ {
		if !isPluginIDChar(id[i]) {
			return "", fmt.Errorf("%w: invalid id character %q", ErrInvalidManifest, id[i])
		}
	}
	return id, nil
}

func normalizeEnvMap(src map[string]string) (map[string]string, error) {
	if len(src) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		ck := strings.TrimSpace(k)
		if ck == "" || strings.ContainsAny(ck, "=\x00\r\n") || strings.ContainsRune(v, '\x00') {
			return nil, fmt.Errorf("%w: invalid env entry %q", ErrInvalidManifest, k)
		}
		out[ck] = v
	}
	return out, nil
}

func normalizeConfigSchema(in []botpluginv1.ConfigField) ([]botpluginv1.ConfigField, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]botpluginv1.ConfigField, 0, len(in))
	for _, f := range in {
		k := strings.TrimSpace(f.Key)
		if k == "" || !f.Type.Valid() {
			return nil, fmt.Errorf("%w: invalid config_schema field %q", ErrInvalidManifest, f.Key)
		}
		if _, dup := seen[k]; dup {
			return nil, fmt.Errorf("%w: duplicate config_schema key %q", ErrInvalidManifest, k)
		}
		seen[k] = struct{}{}
		cp := botpluginv1.ConfigField{
			Key:        k,
			Type:       f.Type,
			Enum:       slices.Clone(f.Enum),
			EnumLabels: maps.Clone(f.EnumLabels),
			Required:   f.Required,
			Default:    f.Default,
			Label:      strings.TrimSpace(f.Label),
			Desc:       strings.TrimSpace(f.Desc),
		}
		if cp.Label == "" {
			cp.Label = k
		}
		out = append(out, cp)
	}
	return out, nil
}

// ResolvePluginPath resolves a manifest-relative path safely inside <dataDir>/plugins/.
func ResolvePluginPath(dataDir, raw string) (string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return "", fmt.Errorf("%w: empty path", ErrInvalidManifest)
	}
	if filepath.IsAbs(clean) {
		return filepath.Clean(clean), nil
	}
	pluginsRoot := filepath.Clean(filepath.Join(strings.TrimSpace(dataDir), "plugins"))
	joined := filepath.Clean(filepath.Join(pluginsRoot, filepath.FromSlash(clean)))
	rel, err := filepath.Rel(pluginsRoot, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: relative path %q escapes plugins directory", ErrInvalidManifest, raw)
	}
	return joined, nil
}

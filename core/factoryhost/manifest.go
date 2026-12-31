// Package factoryhost implements the thin out-of-process Factory plugin host,
// safe manifest discovery, process supervision, reverse-RPC dispatch, and L3 guard.
package factoryhost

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

	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
)

const (
	maxManifestBytes = 1 << 20
	maxIDLength      = 64
)

var (
	ErrInvalidManifest     = errors.New("factoryhost: invalid manifest")
	ErrUnsupportedProtocol = errors.New("factoryhost: unsupported protocol version")
)

// PluginDir returns the declarative factory.d manifest directory under dataDir.
func PluginDir(dataDir string) string {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return ""
	}
	return filepath.Join(trimmed, "plugins", "factory.d")
}

// ValidateManifest validates m against factory.v1 schema and path safety rules.
func ValidateManifest(m factoryv1.Manifest) error {
	_, err := NormalizeManifest(m)
	return err
}

// NormalizeManifest validates and returns a normalized defensive copy of m.
func NormalizeManifest(m factoryv1.Manifest) (factoryv1.Manifest, error) {
	if m.ProtocolVersion != factoryv1.ProtocolVersion {
		return factoryv1.Manifest{}, fmt.Errorf(
			"%w: got %d, want %d", ErrUnsupportedProtocol, m.ProtocolVersion, factoryv1.ProtocolVersion,
		)
	}
	id, err := normalizePluginID(m.ID)
	if err != nil {
		return factoryv1.Manifest{}, err
	}
	cmd := strings.TrimSpace(m.Command)
	if err := validateCommandPath(cmd); err != nil {
		return factoryv1.Manifest{}, err
	}
	args, err := normalizeArgs(m.Args)
	if err != nil {
		return factoryv1.Manifest{}, err
	}
	env, err := normalizeEnvMap(m.Env)
	if err != nil {
		return factoryv1.Manifest{}, err
	}
	schema, err := normalizeConfigSchema(m.ConfigSchema)
	if err != nil {
		return factoryv1.Manifest{}, err
	}
	botMCP, err := normalizeBotMCP(m.BotMCP)
	if err != nil {
		return factoryv1.Manifest{}, err
	}
	skillDir := strings.TrimSpace(m.SkillDir)
	if skillDir != "" {
		if strings.ContainsAny(skillDir, "\x00\r\n") {
			return factoryv1.Manifest{}, fmt.Errorf("%w: skill_dir contains control characters", ErrInvalidManifest)
		}
		if !isAbsoluteCommandPath(skillDir) && hasTraversalSegment(skillDir) {
			return factoryv1.Manifest{}, fmt.Errorf("%w: relative skill_dir %q must not traverse directories", ErrInvalidManifest, skillDir)
		}
	}
	displayName := strings.TrimSpace(m.DisplayName)
	if displayName == "" {
		displayName = id
	}
	return factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              id,
		DisplayName:     displayName,
		Description:     strings.TrimSpace(m.Description),
		Command:         cmd,
		Args:            args,
		Env:             env,
		Capabilities:    m.Capabilities,
		ConfigSchema:    schema,
		BotMCP:          botMCP,
		SkillDir:        skillDir,
		SourcePath:      m.SourcePath,
	}, nil
}

// DiscoverManifests scans <dataDir>/plugins/factory.d/*.json and returns sorted valid manifests.
func DiscoverManifests(dataDir string) ([]factoryv1.Manifest, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return nil, nil
	}
	pluginsRoot := filepath.Join(trimmed, "plugins")
	if info, err := os.Lstat(pluginsRoot); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fmt.Errorf("%w: plugins root is not a regular directory", ErrInvalidManifest)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("factoryhost: stat plugins root %s: %w", pluginsRoot, err)
	}

	factoryDir := filepath.Join(pluginsRoot, "factory.d")
	dirInfo, err := os.Lstat(factoryDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("factoryhost: stat factory.d %s: %w", factoryDir, err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return nil, fmt.Errorf("%w: factory.d is not a regular directory", ErrInvalidManifest)
	}

	entries, err := os.ReadDir(factoryDir)
	if err != nil {
		return nil, fmt.Errorf("factoryhost: read factory.d %s: %w", factoryDir, err)
	}

	byID := make(map[string]factoryv1.Manifest)
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if !strings.EqualFold(filepath.Ext(name), ".json") {
			continue
		}
		if !isSafeFilename(name) {
			errs = append(errs, fmt.Errorf("%w: unsafe manifest filename %q", ErrInvalidManifest, name))
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			errs = append(errs, fmt.Errorf("%w: symlink manifest %q is forbidden", ErrInvalidManifest, name))
			continue
		}
		if entry.IsDir() {
			continue
		}
		fullPath := filepath.Join(factoryDir, name)
		if !isWithinDir(factoryDir, fullPath) {
			errs = append(errs, fmt.Errorf("%w: manifest path escapes directory %q", ErrInvalidManifest, name))
			continue
		}
		info, lerr := os.Lstat(fullPath)
		if lerr != nil {
			errs = append(errs, fmt.Errorf("factoryhost: lstat %s: %w", name, lerr))
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			errs = append(errs, fmt.Errorf("%w: symlink manifest %q is forbidden", ErrInvalidManifest, name))
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > maxManifestBytes {
			errs = append(errs, fmt.Errorf("%w: manifest %s exceeds %d bytes", ErrInvalidManifest, name, maxManifestBytes))
			continue
		}
		rawBytes, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			errs = append(errs, fmt.Errorf("factoryhost: read manifest %s: %w", name, rerr))
			continue
		}
		items, perr := parseManifestDocument(rawBytes)
		if perr != nil {
			errs = append(errs, fmt.Errorf("factoryhost: parse manifest %s: %w", name, perr))
			continue
		}
		for idx, item := range items {
			item.SourcePath = fullPath
			norm, verr := NormalizeManifest(item)
			if verr != nil {
				errs = append(errs, fmt.Errorf("factoryhost: manifest %s[%d]: %w", name, idx, verr))
				continue
			}
			byID[norm.ID] = norm
		}
	}

	if len(byID) == 0 {
		return nil, errors.Join(errs...)
	}
	ids := slices.Sorted(maps.Keys(byID))
	out := make([]factoryv1.Manifest, 0, len(ids))
	for _, id := range ids {
		out = append(out, CloneManifest(byID[id]))
	}
	return out, errors.Join(errs...)
}

// ResolveCommandPath resolves m.Command safely relative to its manifest directory or plugins root.
func ResolveCommandPath(m factoryv1.Manifest) (string, error) {
	cmd := strings.TrimSpace(m.Command)
	if err := validateCommandPath(cmd); err != nil {
		return "", err
	}
	if isAbsoluteCommandPath(cmd) || !strings.ContainsAny(cmd, `/\`) {
		return cmd, nil
	}
	if strings.TrimSpace(m.SourcePath) == "" {
		return cmd, nil
	}
	baseDir := filepath.Dir(m.SourcePath)
	relSlash := filepath.FromSlash(strings.ReplaceAll(cmd, `\`, "/"))
	resolved := filepath.Join(baseDir, relSlash)
	if !isWithinDir(baseDir, resolved) {
		return "", fmt.Errorf("%w: relative command %q escapes manifest directory", ErrInvalidManifest, cmd)
	}
	if ok, err := checkRegularCommandFile(resolved); err != nil {
		return "", err
	} else if ok {
		return resolved, nil
	}
	if strings.EqualFold(filepath.Base(baseDir), "factory.d") {
		pluginsRoot := filepath.Dir(baseDir)
		alt := filepath.Join(pluginsRoot, relSlash)
		if isWithinDir(pluginsRoot, alt) {
			if ok, err := checkRegularCommandFile(alt); err != nil {
				return "", err
			} else if ok {
				return alt, nil
			}
		}
	}
	return resolved, nil
}

// CloneManifest returns a defensive deep copy of m.
func CloneManifest(m factoryv1.Manifest) factoryv1.Manifest {
	m.Args = slices.Clone(m.Args)
	m.Env = maps.Clone(m.Env)
	if len(m.ConfigSchema) > 0 {
		schema := make([]factoryv1.ConfigField, len(m.ConfigSchema))
		for i, f := range m.ConfigSchema {
			f.Enum = slices.Clone(f.Enum)
			schema[i] = f
		}
		m.ConfigSchema = schema
	}
	if m.BotMCP != nil {
		cp := *m.BotMCP
		cp.Args = slices.Clone(m.BotMCP.Args)
		cp.Env = maps.Clone(m.BotMCP.Env)
		m.BotMCP = &cp
	}
	return m
}

func checkRegularCommandFile(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%w: relative command target %q must not be a symlink", ErrInvalidManifest, path)
	}
	if info.IsDir() {
		return false, fmt.Errorf("%w: command target %q is a directory", ErrInvalidManifest, path)
	}
	return true, nil
}

func normalizeArgs(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(in))
	for _, arg := range in {
		if strings.ContainsRune(arg, '\x00') {
			return nil, fmt.Errorf("%w: command arg contains NUL byte", ErrInvalidManifest)
		}
		out = append(out, arg)
	}
	return out, nil
}

func normalizeEnvMap(in map[string]string) (map[string]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		ck := strings.TrimSpace(k)
		if ck == "" || strings.ContainsAny(ck, "=\x00\r\n") {
			return nil, fmt.Errorf("%w: invalid env key %q", ErrInvalidManifest, k)
		}
		if strings.ContainsRune(v, '\x00') {
			return nil, fmt.Errorf("%w: env value for %q contains NUL byte", ErrInvalidManifest, ck)
		}
		out[ck] = v
	}
	return out, nil
}

func normalizeBotMCP(in *factoryv1.BotMCPSpec) (*factoryv1.BotMCPSpec, error) {
	if in == nil {
		return nil, nil
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || strings.ContainsAny(name, " \t\r\n\x00/\\") {
		return nil, fmt.Errorf("%w: invalid bot_mcp.name %q", ErrInvalidManifest, in.Name)
	}
	transport := strings.ToLower(strings.TrimSpace(in.Transport))
	if transport == "" {
		transport = "stdio"
	}
	if transport != "stdio" {
		return nil, fmt.Errorf("%w: unsupported bot_mcp.transport %q", ErrInvalidManifest, in.Transport)
	}
	args, err := normalizeArgs(in.Args)
	if err != nil {
		return nil, err
	}
	env, err := normalizeEnvMap(in.Env)
	if err != nil {
		return nil, err
	}
	return &factoryv1.BotMCPSpec{
		Name:      name,
		Transport: transport,
		Args:      args,
		Env:       env,
	}, nil
}

func normalizeConfigSchema(fields []factoryv1.ConfigField) ([]factoryv1.ConfigField, error) {
	if len(fields) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(fields))
	out := make([]factoryv1.ConfigField, 0, len(fields))
	for _, f := range fields {
		key := strings.TrimSpace(f.Key)
		if !isValidSlug(key) {
			return nil, fmt.Errorf("%w: invalid config_schema key %q", ErrInvalidManifest, f.Key)
		}
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("%w: duplicate config_schema key %q", ErrInvalidManifest, key)
		}
		seen[key] = struct{}{}
		ft := factoryv1.ConfigFieldType(strings.ToLower(strings.TrimSpace(string(f.Type))))
		if !ft.Valid() {
			return nil, fmt.Errorf("%w: invalid config_schema type %q for key %q", ErrInvalidManifest, f.Type, key)
		}
		var enumVals []string
		if ft == factoryv1.ConfigFieldEnum {
			for _, item := range f.Enum {
				if trimmed := strings.TrimSpace(item); trimmed != "" {
					enumVals = append(enumVals, trimmed)
				}
			}
			if len(enumVals) == 0 {
				return nil, fmt.Errorf("%w: enum config_schema field %q requires non-empty enum values", ErrInvalidManifest, key)
			}
		}
		out = append(out, factoryv1.ConfigField{
			Key:      key,
			Type:     ft,
			Enum:     enumVals,
			Required: f.Required,
			Default:  f.Default,
			LabelKey: strings.TrimSpace(f.LabelKey),
		})
	}
	return out, nil
}

func parseManifestDocument(data []byte) ([]factoryv1.Manifest, error) {
	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimSpace(trimmed)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: empty manifest document", ErrInvalidManifest)
	}
	switch trimmed[0] {
	case '{':
		var single factoryv1.Manifest
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return nil, err
		}
		return []factoryv1.Manifest{single}, nil
	case '[':
		var list []factoryv1.Manifest
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		if len(list) == 0 {
			return nil, fmt.Errorf("%w: empty manifest array", ErrInvalidManifest)
		}
		return list, nil
	default:
		return nil, fmt.Errorf("%w: root must be a JSON object or array", ErrInvalidManifest)
	}
}

func normalizePluginID(raw string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if !isValidSlug(id) {
		return "", fmt.Errorf("%w: invalid plugin id %q", ErrInvalidManifest, raw)
	}
	return id, nil
}

func validateCommandPath(cmd string) error {
	if cmd == "" {
		return fmt.Errorf("%w: command is required", ErrInvalidManifest)
	}
	if strings.ContainsAny(cmd, "\x00\r\n") {
		return fmt.Errorf("%w: command contains control characters", ErrInvalidManifest)
	}
	if !isAbsoluteCommandPath(cmd) && hasTraversalSegment(cmd) {
		return fmt.Errorf("%w: relative command path %q must not traverse directories", ErrInvalidManifest, cmd)
	}
	return nil
}

func isAbsoluteCommandPath(p string) bool {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return true
	}
	return len(p) >= 3 && isASCIIAlpha(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func hasTraversalSegment(p string) bool {
	normalized := strings.ReplaceAll(p, `\`, "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isSafeFilename(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\:`+"\x00") || strings.Contains(name, "..") {
		return false
	}
	return filepath.Base(name) == name
}

func isWithinDir(baseDir, candidate string) bool {
	rel, err := filepath.Rel(baseDir, candidate)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

func isValidSlug(s string) bool {
	if len(s) == 0 || len(s) > maxIDLength || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLower && !isDigit {
			return false
		}
		if !isLower && !isDigit && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

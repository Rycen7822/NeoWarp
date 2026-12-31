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
	if trimmed := strings.TrimSpace(dataDir); trimmed != "" {
		return filepath.Join(trimmed, "plugins", "factory.d")
	}
	return ""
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
	id := strings.ToLower(strings.TrimSpace(m.ID))
	if !isValidSlug(id) {
		return factoryv1.Manifest{}, fmt.Errorf("%w: invalid plugin id %q", ErrInvalidManifest, m.ID)
	}
	cmd := strings.TrimSpace(m.Command)
	if err := validateManifestPath(cmd, "command", true); err != nil {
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
	if err := validateManifestPath(skillDir, "skill_dir", false); err != nil {
		return factoryv1.Manifest{}, err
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
	if exists, err := checkRegularDir(pluginsRoot, "plugins root"); err != nil || !exists {
		return nil, err
	}
	factoryDir := filepath.Join(pluginsRoot, "factory.d")
	if exists, err := checkRegularDir(factoryDir, "factory.d"); err != nil || !exists {
		return nil, err
	}
	entries, err := os.ReadDir(factoryDir)
	if err != nil {
		return nil, fmt.Errorf("factoryhost: read factory.d %s: %w", factoryDir, err)
	}

	byID := make(map[string]factoryv1.Manifest)
	var errs []error
	for _, entry := range entries {
		items, lerr := loadManifestEntry(factoryDir, entry)
		if lerr != nil {
			errs = append(errs, lerr)
		}
		for _, item := range items {
			byID[item.ID] = item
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
	if err := validateManifestPath(cmd, "command", true); err != nil {
		return "", err
	}
	if isAbsoluteCommandPath(cmd) || !strings.ContainsAny(cmd, `/\`) || strings.TrimSpace(m.SourcePath) == "" {
		return cmd, nil
	}
	baseDir := filepath.Dir(m.SourcePath)
	relSlash := filepath.FromSlash(strings.ReplaceAll(cmd, `\`, "/"))
	resolved, found, err := resolveCommandInDir(baseDir, relSlash, cmd)
	if err != nil || found {
		return resolved, err
	}
	if strings.EqualFold(filepath.Base(baseDir), "factory.d") {
		if alt, ok, aerr := resolveCommandInDir(filepath.Dir(baseDir), relSlash, cmd); aerr != nil {
			return "", aerr
		} else if ok {
			return alt, nil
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

func checkRegularDir(dir, label string) (bool, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("factoryhost: stat %s %s: %w", label, dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("%w: %s is not a regular directory", ErrInvalidManifest, label)
	}
	return true, nil
}

func loadManifestEntry(factoryDir string, entry os.DirEntry) ([]factoryv1.Manifest, error) {
	name := entry.Name()
	if !strings.EqualFold(filepath.Ext(name), ".json") {
		return nil, nil
	}
	if !isSafeFilename(name) {
		return nil, fmt.Errorf("%w: unsafe manifest filename %q", ErrInvalidManifest, name)
	}
	if entry.Type()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: symlink manifest %q is forbidden", ErrInvalidManifest, name)
	}
	if entry.IsDir() {
		return nil, nil
	}
	fullPath := filepath.Join(factoryDir, name)
	if !isWithinDir(factoryDir, fullPath) {
		return nil, fmt.Errorf("%w: manifest path escapes directory %q", ErrInvalidManifest, name)
	}
	info, err := os.Lstat(fullPath)
	if err != nil {
		return nil, fmt.Errorf("factoryhost: lstat %s: %w", name, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: symlink manifest %q is forbidden", ErrInvalidManifest, name)
	}
	if !info.Mode().IsRegular() {
		return nil, nil
	}
	if info.Size() > maxManifestBytes {
		return nil, fmt.Errorf("%w: manifest %s exceeds %d bytes", ErrInvalidManifest, name, maxManifestBytes)
	}
	rawBytes, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, fmt.Errorf("factoryhost: read manifest %s: %w", name, err)
	}
	items, err := parseManifestDocument(rawBytes)
	if err != nil {
		return nil, fmt.Errorf("factoryhost: parse manifest %s: %w", name, err)
	}
	var valid []factoryv1.Manifest
	var errs []error
	for idx, item := range items {
		item.SourcePath = fullPath
		norm, verr := NormalizeManifest(item)
		if verr != nil {
			errs = append(errs, fmt.Errorf("factoryhost: manifest %s[%d]: %w", name, idx, verr))
			continue
		}
		valid = append(valid, norm)
	}
	return valid, errors.Join(errs...)
}

func resolveCommandInDir(baseDir, relSlash, rawCmd string) (string, bool, error) {
	resolved := filepath.Join(baseDir, relSlash)
	if !isWithinDir(baseDir, resolved) {
		return "", false, fmt.Errorf("%w: relative command %q escapes manifest directory", ErrInvalidManifest, rawCmd)
	}
	info, err := os.Lstat(resolved)
	if errors.Is(err, os.ErrNotExist) {
		return resolved, false, nil
	}
	if err != nil {
		return "", false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("%w: relative command target %q must not be a symlink", ErrInvalidManifest, resolved)
	}
	if info.IsDir() {
		return "", false, fmt.Errorf("%w: command target %q is a directory", ErrInvalidManifest, resolved)
	}
	return resolved, true, nil
}

func validateManifestPath(raw, label string, required bool) error {
	if raw == "" {
		if required {
			return fmt.Errorf("%w: %s is required", ErrInvalidManifest, label)
		}
		return nil
	}
	if strings.ContainsAny(raw, "\x00\r\n") {
		return fmt.Errorf("%w: %s contains control characters", ErrInvalidManifest, label)
	}
	if !isAbsoluteCommandPath(raw) && hasTraversalSegment(raw) {
		return fmt.Errorf("%w: relative %s %q must not traverse directories", ErrInvalidManifest, label, raw)
	}
	return nil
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
	return &factoryv1.BotMCPSpec{Name: name, Transport: transport, Args: args, Env: env}, nil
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
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}))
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

func isAbsoluteCommandPath(p string) bool {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return true
	}
	return len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func hasTraversalSegment(p string) bool {
	return slices.Contains(strings.Split(strings.ReplaceAll(p, `\`, "/"), "/"), "..")
}

func isSafeFilename(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\:`+"\x00") || strings.Contains(name, "..") {
		return false
	}
	return filepath.Base(name) == name
}

func isWithinDir(baseDir, candidate string) bool {
	rel, err := filepath.Rel(baseDir, candidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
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
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !alnum {
			return false
		}
		if !alnum && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

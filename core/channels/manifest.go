// Package channels implements the platform-agnostic channel plugin host, manifest discovery,
// OS-sealed secret storage, SQLite state store, WatchManager, and inbound command Router.
package channels

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
)

const (
	maxManifestBytes = 1 << 20
	maxIDLength      = 64
)

var (
	ErrInvalidManifest     = errors.New("channels: invalid manifest")
	ErrUnsupportedProtocol = errors.New("channels: unsupported protocol version")
)

// PluginDir returns the declarative channels.d manifest directory under dataDir.
func PluginDir(dataDir string) string {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return ""
	}
	return filepath.Join(trimmed, "plugins", "channels.d")
}

// ValidateManifest validates m against channel.v1 schema and path safety rules.
func ValidateManifest(m channelv1.Manifest) error {
	_, err := NormalizeManifest(m)
	return err
}

// NormalizeManifest validates and returns a normalized defensive copy of m.
func NormalizeManifest(m channelv1.Manifest) (channelv1.Manifest, error) {
	if m.ProtocolVersion != channelv1.ProtocolVersion {
		return channelv1.Manifest{}, fmt.Errorf(
			"%w: got %d, want %d", ErrUnsupportedProtocol, m.ProtocolVersion, channelv1.ProtocolVersion,
		)
	}
	id := strings.ToLower(strings.TrimSpace(m.ID))
	if !isValidSlug(id) {
		return channelv1.Manifest{}, fmt.Errorf("%w: invalid channel id %q", ErrInvalidManifest, m.ID)
	}
	cmd := strings.TrimSpace(m.Command)
	if err := validateCommandPath(cmd); err != nil {
		return channelv1.Manifest{}, err
	}
	args := make([]string, 0, len(m.Args))
	for _, arg := range m.Args {
		if strings.ContainsRune(arg, '\x00') {
			return channelv1.Manifest{}, fmt.Errorf("%w: command arg contains NUL byte", ErrInvalidManifest)
		}
		args = append(args, arg)
	}
	var env map[string]string
	if len(m.Env) > 0 {
		env = make(map[string]string, len(m.Env))
		for k, v := range m.Env {
			ck := strings.TrimSpace(k)
			if ck == "" || strings.ContainsAny(ck, "=\x00\r\n") {
				return channelv1.Manifest{}, fmt.Errorf("%w: invalid env key %q", ErrInvalidManifest, k)
			}
			if strings.ContainsRune(v, '\x00') {
				return channelv1.Manifest{}, fmt.Errorf("%w: env value for %q contains NUL byte", ErrInvalidManifest, ck)
			}
			env[ck] = v
		}
	}
	if m.Limits.MinUpdateIntervalMs < 0 || m.Limits.MaxChartPoints < 0 ||
		m.Limits.MaxChartsPerSurface < 0 || m.Limits.MaxTablesPerSurface < 0 {
		return channelv1.Manifest{}, fmt.Errorf("%w: limits must be non-negative", ErrInvalidManifest)
	}
	schema, err := normalizeConfigSchema(m.ConfigSchema)
	if err != nil {
		return channelv1.Manifest{}, err
	}
	displayName := strings.TrimSpace(m.DisplayName)
	if displayName == "" {
		displayName = id
	}
	return channelv1.Manifest{
		ProtocolVersion: channelv1.ProtocolVersion,
		ID:              id,
		DisplayName:     displayName,
		Command:         cmd,
		Args:            args,
		Env:             env,
		Capabilities:    m.Capabilities,
		Limits:          m.Limits,
		ConfigSchema:    schema,
		SourcePath:      m.SourcePath,
	}, nil
}

// DiscoverManifests scans <dataDir>/plugins/channels.d/*.json and returns sorted valid manifests.
func DiscoverManifests(dataDir string) ([]channelv1.Manifest, error) {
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
		return nil, fmt.Errorf("channels: stat plugins root %s: %w", pluginsRoot, err)
	}

	channelsDir := filepath.Join(pluginsRoot, "channels.d")
	dirInfo, err := os.Lstat(channelsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("channels: stat channels.d %s: %w", channelsDir, err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return nil, fmt.Errorf("%w: channels.d is not a regular directory", ErrInvalidManifest)
	}

	entries, err := os.ReadDir(channelsDir)
	if err != nil {
		return nil, fmt.Errorf("channels: read channels.d %s: %w", channelsDir, err)
	}

	byID := make(map[string]channelv1.Manifest)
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
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		fullPath := filepath.Join(channelsDir, name)
		if !isWithinDir(channelsDir, fullPath) {
			errs = append(errs, fmt.Errorf("%w: manifest path escapes directory %q", ErrInvalidManifest, name))
			continue
		}
		info, lerr := os.Lstat(fullPath)
		if lerr != nil {
			errs = append(errs, fmt.Errorf("channels: lstat %s: %w", name, lerr))
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > maxManifestBytes {
			errs = append(errs, fmt.Errorf("%w: manifest %s exceeds %d bytes", ErrInvalidManifest, name, maxManifestBytes))
			continue
		}
		rawBytes, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			errs = append(errs, fmt.Errorf("channels: read manifest %s: %w", name, rerr))
			continue
		}
		items, perr := parseManifestDocument(rawBytes)
		if perr != nil {
			errs = append(errs, fmt.Errorf("channels: parse manifest %s: %w", name, perr))
			continue
		}
		for idx, item := range items {
			item.SourcePath = fullPath
			norm, verr := NormalizeManifest(item)
			if verr != nil {
				errs = append(errs, fmt.Errorf("channels: manifest %s[%d]: %w", name, idx, verr))
				continue
			}
			byID[norm.ID] = norm
		}
	}

	if len(byID) == 0 {
		return nil, errors.Join(errs...)
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]channelv1.Manifest, 0, len(ids))
	for _, id := range ids {
		out = append(out, CloneManifest(byID[id]))
	}
	return out, errors.Join(errs...)
}

// ResolveCommandPath resolves m.Command relative to its manifest directory when relative.
func ResolveCommandPath(m channelv1.Manifest) (string, error) {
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
	if _, err := os.Stat(resolved); err == nil {
		return resolved, nil
	}
	if strings.EqualFold(filepath.Base(baseDir), "channels.d") {
		pluginsRoot := filepath.Dir(baseDir)
		alt := filepath.Join(pluginsRoot, relSlash)
		if isWithinDir(pluginsRoot, alt) {
			if _, err := os.Stat(alt); err == nil {
				return alt, nil
			}
		}
	}
	return resolved, nil
}

// CloneManifest returns a defensive copy of m.
func CloneManifest(m channelv1.Manifest) channelv1.Manifest {
	m.Args = slices.Clone(m.Args)
	m.Env = maps.Clone(m.Env)
	if len(m.ConfigSchema) > 0 {
		schema := make([]channelv1.ConfigField, len(m.ConfigSchema))
		for i, f := range m.ConfigSchema {
			f.Enum = slices.Clone(f.Enum)
			schema[i] = f
		}
		m.ConfigSchema = schema
	}
	return m
}

func normalizeConfigSchema(fields []channelv1.ConfigField) ([]channelv1.ConfigField, error) {
	if len(fields) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(fields))
	out := make([]channelv1.ConfigField, 0, len(fields))
	for _, f := range fields {
		key := strings.TrimSpace(f.Key)
		if !isValidSlug(key) {
			return nil, fmt.Errorf("%w: invalid config_schema key %q", ErrInvalidManifest, f.Key)
		}
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("%w: duplicate config_schema key %q", ErrInvalidManifest, key)
		}
		seen[key] = struct{}{}
		ft := channelv1.ConfigFieldType(strings.ToLower(strings.TrimSpace(string(f.Type))))
		if !ft.Valid() {
			return nil, fmt.Errorf("%w: invalid config_schema type %q for key %q", ErrInvalidManifest, f.Type, key)
		}
		var enumVals []string
		if ft == channelv1.ConfigFieldEnum {
			for _, item := range f.Enum {
				if trimmed := strings.TrimSpace(item); trimmed != "" {
					enumVals = append(enumVals, trimmed)
				}
			}
			if len(enumVals) == 0 {
				return nil, fmt.Errorf("%w: enum config_schema field %q requires non-empty enum values", ErrInvalidManifest, key)
			}
		}
		out = append(out, channelv1.ConfigField{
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

func parseManifestDocument(data []byte) ([]channelv1.Manifest, error) {
	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimSpace(trimmed)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: empty manifest document", ErrInvalidManifest)
	}
	switch trimmed[0] {
	case '{':
		var single channelv1.Manifest
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return nil, err
		}
		return []channelv1.Manifest{single}, nil
	case '[':
		var list []channelv1.Manifest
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

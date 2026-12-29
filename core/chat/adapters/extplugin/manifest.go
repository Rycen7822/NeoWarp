// Package extplugin loads declarative external harness adapter plugins from
// <dataDir>/plugins/adapters.d/*.json and bridges them over stdio JSONL RPC.
package extplugin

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
	"sync"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const (
	// ProtocolVersion is the supported stdio JSONL external adapter protocol version.
	ProtocolVersion = 1

	maxManifestBytes = 1 << 20
	maxIDLength      = 64
)

// WorkdirMode controls the working directory used when spawning a plugin process.
type WorkdirMode string

const (
	WorkdirSession  WorkdirMode = "session"
	WorkdirManifest WorkdirMode = "manifest"
	WorkdirPlugin   WorkdirMode = "plugin"
	WorkdirInherit  WorkdirMode = "inherit"
	WorkdirTemp     WorkdirMode = "temp"
)

var (
	ErrInvalidManifest       = errors.New("extplugin: invalid manifest")
	ErrReservedID            = errors.New("extplugin: built-in adapter id is reserved")
	ErrUnsupportedProtocol   = errors.New("extplugin: unsupported protocol version")
	ErrUnsupportedCapability = errors.New("extplugin: capability not supported by adapter")
	ErrPluginClosed          = errors.New("extplugin: session closed")
)

var builtinReservedIDs = map[string]struct{}{
	"acp":         {},
	"agui":        {},
	"agy":         {},
	"antigravity": {},
	"aug":         {},
	"auggie":      {},
	"claude":      {},
	"cline":       {},
	"codebuddy":   {},
	"codex":       {},
	"copilot":     {},
	"cursor":      {},
	"devin":       {},
	"droid":       {},
	"dsh":         {},
	"gemini":      {},
	"goose":       {},
	"grok":        {},
	"hermes":      {},
	"kilo":        {},
	"kimi":        {},
	"kiro":        {},
	"mimo":        {},
	"mimo-code":   {},
	"omp":         {},
	"opencode":    {},
	"opencode2":   {},
	"pi":          {},
	"qoder-cn":    {},
	"qwen-code":   {},
}

// Capabilities declares optional protocol features supported by an external adapter.
type Capabilities struct {
	Streaming      bool `json:"streaming,omitempty"`
	Compaction     bool `json:"compaction,omitempty"`
	PlanMode       bool `json:"plan_mode,omitempty"`
	ModelSelection bool `json:"model_selection,omitempty"`
	ModeSelection  bool `json:"mode_selection,omitempty"`
	Reasoning      bool `json:"reasoning,omitempty"`
	Rewind         bool `json:"rewind,omitempty"`
	Commands       bool `json:"commands,omitempty"`
	Title          bool `json:"title,omitempty"`
}

// Manifest describes a declarative external chat harness adapter plugin.
type Manifest struct {
	ProtocolVersion int               `json:"protocol_version"`
	ID              string            `json:"id"`
	DisplayName     string            `json:"display_name,omitempty"`
	Aliases         []string          `json:"aliases,omitempty"`
	Command         string            `json:"command"`
	Args            []string          `json:"args,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	WorkdirMode     WorkdirMode       `json:"workdir_mode,omitempty"`
	Capabilities    Capabilities      `json:"capabilities,omitempty"`
	OverrideBuiltin bool              `json:"override_builtin,omitempty"`
	SourcePath      string            `json:"-"`
}

var (
	registryMu        sync.RWMutex
	registryDataDir   string
	registryManifests map[string]Manifest
	registryAliases   map[string]string
)

// PluginDir returns the adapters.d manifest directory under dataDir.
func PluginDir(dataDir string) string {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return ""
	}
	return filepath.Join(trimmed, "plugins", "adapters.d")
}

// IsReservedBuiltinID reports whether id matches a built-in provider or alias.
func IsReservedBuiltinID(id string) bool {
	_, ok := builtinReservedIDs[strings.ToLower(strings.TrimSpace(id))]
	return ok
}

// SetPluginDir sets the data directory containing plugins/adapters.d/*.json and loads manifests.
// Passing an empty dataDir clears the active external adapter registry.
func SetPluginDir(dataDir string) (int, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		registryMu.Lock()
		registryDataDir = ""
		registryManifests = nil
		registryAliases = nil
		registryMu.Unlock()
		return 0, nil
	}
	manifests, aliases, err := loadManifestsFromDir(trimmed)
	registryMu.Lock()
	registryDataDir = trimmed
	registryManifests = manifests
	registryAliases = aliases
	registryMu.Unlock()
	return len(manifests), err
}

// Reload rescans plugins/adapters.d/*.json from the currently configured data directory.
func Reload() (int, error) {
	registryMu.RLock()
	dataDir := registryDataDir
	registryMu.RUnlock()
	if dataDir == "" {
		registryMu.Lock()
		registryManifests = nil
		registryAliases = nil
		registryMu.Unlock()
		return 0, nil
	}
	manifests, aliases, err := loadManifestsFromDir(dataDir)
	registryMu.Lock()
	if registryDataDir == dataDir {
		registryManifests = manifests
		registryAliases = aliases
	}
	registryMu.Unlock()
	return len(manifests), err
}

// Lookup resolves a registered external adapter manifest by canonical ID or alias.
func Lookup(provider string) (Manifest, bool) {
	needle := strings.ToLower(strings.TrimSpace(provider))
	if needle == "" {
		return Manifest{}, false
	}
	registryMu.RLock()
	defer registryMu.RUnlock()
	if m, ok := registryManifests[needle]; ok {
		return cloneManifest(m), true
	}
	if canonical, ok := registryAliases[needle]; ok {
		if m, exists := registryManifests[canonical]; exists {
			return cloneManifest(m), true
		}
	}
	return Manifest{}, false
}

// NewAdapter constructs an adapters.Adapter for a registered external plugin ID or alias.
func NewAdapter(provider string) (adapters.Adapter, bool) {
	m, ok := Lookup(provider)
	if !ok {
		return nil, false
	}
	return NewAdapterFromManifest(m), true
}

// NewAdapterFromManifest constructs an external Adapter backed by a defensive copy of m.
func NewAdapterFromManifest(m Manifest) *Adapter {
	return &Adapter{Manifest: cloneManifest(m)}
}

// List returns a sorted defensive copy of all registered external adapter manifests.
func List() []Manifest {
	registryMu.RLock()
	if len(registryManifests) == 0 {
		registryMu.RUnlock()
		return nil
	}
	ids := make([]string, 0, len(registryManifests))
	for id := range registryManifests {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Manifest, 0, len(ids))
	for _, id := range ids {
		out = append(out, cloneManifest(registryManifests[id]))
	}
	registryMu.RUnlock()
	return out
}

// ValidateManifest normalizes and validates m against schema and security rules.
func ValidateManifest(m Manifest) error {
	_, err := normalizeManifest(m)
	return err
}

func loadManifestsFromDir(dataDir string) (map[string]Manifest, map[string]string, error) {
	pluginsRoot := filepath.Join(dataDir, "plugins")
	if info, err := os.Lstat(pluginsRoot); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, nil, fmt.Errorf("%w: plugins root is not a regular directory", ErrInvalidManifest)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("extplugin: stat plugins root %s: %w", pluginsRoot, err)
	}

	adaptersDir := filepath.Join(pluginsRoot, "adapters.d")
	dirInfo, err := os.Lstat(adaptersDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("extplugin: stat adapters dir %s: %w", adaptersDir, err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return nil, nil, fmt.Errorf("%w: adapters.d is not a regular directory", ErrInvalidManifest)
	}

	entries, err := os.ReadDir(adaptersDir)
	if err != nil {
		return nil, nil, fmt.Errorf("extplugin: read adapters dir %s: %w", adaptersDir, err)
	}

	manifests := make(map[string]Manifest)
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
		fullPath := filepath.Join(adaptersDir, name)
		if !isWithinDir(adaptersDir, fullPath) {
			errs = append(errs, fmt.Errorf("%w: manifest path escapes directory %q", ErrInvalidManifest, name))
			continue
		}
		info, lerr := os.Lstat(fullPath)
		if lerr != nil {
			errs = append(errs, fmt.Errorf("extplugin: lstat %s: %w", name, lerr))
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
			errs = append(errs, fmt.Errorf("extplugin: read manifest %s: %w", name, rerr))
			continue
		}
		items, perr := parseManifestDocument(rawBytes)
		if perr != nil {
			errs = append(errs, fmt.Errorf("extplugin: parse manifest %s: %w", name, perr))
			continue
		}
		for idx, item := range items {
			item.SourcePath = fullPath
			norm, verr := normalizeManifest(item)
			if verr != nil {
				errs = append(errs, fmt.Errorf("extplugin: manifest %s[%d]: %w", name, idx, verr))
				continue
			}
			manifests[norm.ID] = norm
		}
	}

	if len(manifests) == 0 {
		return nil, nil, errors.Join(errs...)
	}
	aliases := buildAliasIndex(manifests)
	return manifests, aliases, errors.Join(errs...)
}

func buildAliasIndex(manifests map[string]Manifest) map[string]string {
	ids := make([]string, 0, len(manifests))
	for id := range manifests {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	aliases := make(map[string]string)
	for _, id := range ids {
		m := manifests[id]
		for _, al := range m.Aliases {
			if _, isCanonical := manifests[al]; isCanonical {
				continue
			}
			aliases[al] = id
		}
	}
	if len(aliases) == 0 {
		return nil
	}
	return aliases
}

func parseManifestDocument(data []byte) ([]Manifest, error) {
	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimSpace(trimmed)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: empty manifest document", ErrInvalidManifest)
	}
	switch trimmed[0] {
	case '{':
		var single Manifest
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return nil, err
		}
		return []Manifest{single}, nil
	case '[':
		var list []Manifest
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

func normalizeManifest(m Manifest) (Manifest, error) {
	if m.ProtocolVersion != ProtocolVersion {
		return Manifest{}, fmt.Errorf("%w: got %d, want %d", ErrUnsupportedProtocol, m.ProtocolVersion, ProtocolVersion)
	}
	id := strings.ToLower(strings.TrimSpace(m.ID))
	if !isValidSlug(id) {
		return Manifest{}, fmt.Errorf("%w: invalid adapter id %q", ErrInvalidManifest, m.ID)
	}
	if IsReservedBuiltinID(id) && !m.OverrideBuiltin {
		return Manifest{}, fmt.Errorf("%w: %q requires override_builtin=true", ErrReservedID, id)
	}

	aliases, err := normalizeAliases(id, m.Aliases, m.OverrideBuiltin)
	if err != nil {
		return Manifest{}, err
	}

	cmd := strings.TrimSpace(m.Command)
	if err := validateCommandPath(cmd); err != nil {
		return Manifest{}, err
	}
	args := make([]string, 0, len(m.Args))
	for _, arg := range m.Args {
		if strings.ContainsRune(arg, '\x00') {
			return Manifest{}, fmt.Errorf("%w: command argument contains NUL byte", ErrInvalidManifest)
		}
		args = append(args, arg)
	}

	var env map[string]string
	if len(m.Env) > 0 {
		env = make(map[string]string, len(m.Env))
		for k, v := range m.Env {
			cleanKey := strings.TrimSpace(k)
			if cleanKey == "" || strings.ContainsAny(cleanKey, "=\x00\r\n") {
				return Manifest{}, fmt.Errorf("%w: invalid env key %q", ErrInvalidManifest, k)
			}
			if strings.ContainsRune(v, '\x00') {
				return Manifest{}, fmt.Errorf("%w: env value for %q contains NUL byte", ErrInvalidManifest, cleanKey)
			}
			env[cleanKey] = v
		}
	}

	wdMode, err := normalizeWorkdirMode(m.WorkdirMode)
	if err != nil {
		return Manifest{}, err
	}

	displayName := strings.TrimSpace(m.DisplayName)
	if displayName == "" {
		displayName = id
	}

	return Manifest{
		ProtocolVersion: ProtocolVersion,
		ID:              id,
		DisplayName:     displayName,
		Aliases:         aliases,
		Command:         cmd,
		Args:            args,
		Env:             env,
		WorkdirMode:     wdMode,
		Capabilities:    m.Capabilities,
		OverrideBuiltin: m.OverrideBuiltin,
		SourcePath:      m.SourcePath,
	}, nil
}

func normalizeAliases(canonical string, raw []string, overrideBuiltin bool) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		al := strings.ToLower(strings.TrimSpace(item))
		if al == "" || al == canonical {
			continue
		}
		if !isValidSlug(al) {
			return nil, fmt.Errorf("%w: invalid alias %q", ErrInvalidManifest, item)
		}
		if IsReservedBuiltinID(al) && !overrideBuiltin {
			return nil, fmt.Errorf("%w: alias %q requires override_builtin=true", ErrReservedID, al)
		}
		if _, dup := seen[al]; dup {
			continue
		}
		seen[al] = struct{}{}
		out = append(out, al)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func normalizeWorkdirMode(raw WorkdirMode) (WorkdirMode, error) {
	switch WorkdirMode(strings.ToLower(strings.TrimSpace(string(raw)))) {
	case "", WorkdirSession:
		return WorkdirSession, nil
	case WorkdirManifest:
		return WorkdirManifest, nil
	case WorkdirPlugin:
		return WorkdirPlugin, nil
	case WorkdirInherit:
		return WorkdirInherit, nil
	case WorkdirTemp:
		return WorkdirTemp, nil
	default:
		return "", fmt.Errorf("%w: invalid workdir_mode %q", ErrInvalidManifest, raw)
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

func cloneManifest(m Manifest) Manifest {
	m.Aliases = slices.Clone(m.Aliases)
	m.Args = slices.Clone(m.Args)
	m.Env = maps.Clone(m.Env)
	return m
}

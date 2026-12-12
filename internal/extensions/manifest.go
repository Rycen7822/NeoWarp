package extensions

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// ManifestFileName is the canonical static descriptor file for NeoWarp plugins.
const ManifestFileName = "neowarp-plugin.json"

// PluginOrigin identifies the trust tier of a plugin, assigned strictly by the
// host based on installation root (never self-asserted by untrusted manifests).
type PluginOrigin string

const (
	OriginBuiltIn    PluginOrigin = "builtin"
	OriginThirdParty PluginOrigin = "third_party"
)

// Valid reports whether o is a recognized plugin origin.
func (o PluginOrigin) Valid() bool {
	return o == OriginBuiltIn || o == OriginThirdParty
}

// DiscoveryRoot pairs a filesystem directory with its host-assigned trust tier.
type DiscoveryRoot struct {
	Path   string
	Origin PluginOrigin
}

// PluginManifest extends rpcv1.Manifest with host isolation trait declarations
// parsed from neowarp-plugin.json without starting Node.js.
type PluginManifest struct {
	rpcv1.Manifest

	// ProtocolVersion optionally duplicates apiVersion for manifests that specify
	// it explicitly; if present, it must match rpcv1.APIVersion.
	ProtocolVersion string `json:"protocolVersion,omitempty"`

	// Isolation traits evaluated by ResolveIsolationPolicy (ADE §5.2).
	LongLivedConnections bool     `json:"long_lived_connections,omitempty"`
	SpawnsSubprocesses   bool     `json:"spawns_subprocesses,omitempty"`
	SSE                  bool     `json:"sse,omitempty"`
	MCP                  bool     `json:"mcp,omitempty"`
	Protocols            []string `json:"protocols,omitempty"`
}

// UnmarshalJSON parses neowarp-plugin.json accepting both canonical rpcv1
// schema fields and snake_case / camelCase isolation flags (either top-level or
// nested inside lifecycle).
func (m *PluginManifest) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID                   string                `json:"id"`
		Version              string                `json:"version"`
		APIVersion           string                `json:"apiVersion"`
		ProtocolVersion      string                `json:"protocolVersion"`
		Runtime              rpcv1.RuntimeKind     `json:"runtime"`
		Entry                string                `json:"entry"`
		Activation           []string              `json:"activation"`
		Capabilities         []rpcv1.Capability    `json:"capabilities"`
		Isolation            rpcv1.IsolationMode   `json:"isolation"`
		LongLivedConnections bool                  `json:"long_lived_connections"`
		LongLivedCamel       bool                  `json:"longLivedConnections"`
		SpawnsSubprocesses   bool                  `json:"spawns_subprocesses"`
		SpawnsSubCamel       bool                  `json:"spawnsSubprocesses"`
		SSE                  bool                  `json:"sse"`
		MCP                  bool                  `json:"mcp"`
		Protocols            []string              `json:"protocols"`
		Limits               rpcv1.LimitsConfig    `json:"limits"`
		Lifecycle            rawLifecycleExtension `json:"lifecycle"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}

	iso := raw.Lifecycle.Isolation
	if iso == "" {
		iso = raw.Isolation
	}
	apiVer := raw.APIVersion
	if apiVer == "" && raw.ProtocolVersion != "" {
		apiVer = raw.ProtocolVersion
	}

	sse := raw.SSE || raw.Lifecycle.SSE
	mcp := raw.MCP || raw.Lifecycle.MCP
	for _, proto := range raw.Protocols {
		switch strings.ToLower(strings.TrimSpace(proto)) {
		case "sse":
			sse = true
		case "mcp":
			mcp = true
		}
	}

	*m = PluginManifest{
		Manifest: rpcv1.Manifest{
			ID:           raw.ID,
			Version:      raw.Version,
			APIVersion:   apiVer,
			Runtime:      raw.Runtime,
			Entry:        raw.Entry,
			Activation:   raw.Activation,
			Capabilities: raw.Capabilities,
			Lifecycle: rpcv1.LifecycleConfig{
				Group:         raw.Lifecycle.Group,
				IdleTimeoutMs: raw.Lifecycle.IdleTimeoutMs,
				Isolation:     iso,
			},
			Limits: raw.Limits,
		},
		ProtocolVersion: raw.ProtocolVersion,
		LongLivedConnections: raw.LongLivedConnections || raw.LongLivedCamel ||
			raw.Lifecycle.LongLivedConnections || raw.Lifecycle.LongLivedCamel,
		SpawnsSubprocesses: raw.SpawnsSubprocesses || raw.SpawnsSubCamel ||
			raw.Lifecycle.SpawnsSubprocesses || raw.Lifecycle.SpawnsSubCamel,
		SSE:       sse,
		MCP:       mcp,
		Protocols: raw.Protocols,
	}
	return nil
}

type rawLifecycleExtension struct {
	Group                string              `json:"group"`
	IdleTimeoutMs        int                 `json:"idleTimeoutMs"`
	Isolation            rpcv1.IsolationMode `json:"isolation"`
	LongLivedConnections bool                `json:"long_lived_connections"`
	LongLivedCamel       bool                `json:"longLivedConnections"`
	SpawnsSubprocesses   bool                `json:"spawns_subprocesses"`
	SpawnsSubCamel       bool                `json:"spawnsSubprocesses"`
	SSE                  bool                `json:"sse"`
	MCP                  bool                `json:"mcp"`
}

// Validate checks both the core rpcv1.Manifest contract and protocol version
// coherence.
func (m PluginManifest) Validate() error {
	if m.ProtocolVersion != "" && m.ProtocolVersion != rpcv1.APIVersion {
		return fmt.Errorf("%w: protocolVersion=%q, want %q",
			ErrInvalidManifest, m.ProtocolVersion, rpcv1.APIVersion)
	}
	if err := m.Manifest.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	return nil
}

// ParseManifest parses and validates a neowarp-plugin.json document.
func ParseManifest(data []byte) (PluginManifest, error) {
	var m PluginManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return PluginManifest{}, err
	}
	if err := m.Validate(); err != nil {
		return PluginManifest{}, err
	}
	return m, nil
}

// LoadManifestFile reads, parses, and validates a neowarp-plugin.json file.
func LoadManifestFile(manifestPath string) (PluginManifest, error) {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return PluginManifest{}, fmt.Errorf("%w: read %s: %v", ErrInvalidManifest, manifestPath, err)
	}
	return ParseManifest(data)
}

// IsolationDecision records the resolved process isolation mode for a plugin.
type IsolationDecision struct {
	Requested rpcv1.IsolationMode
	Effective rpcv1.IsolationMode
	HostGroup string
	Forced    bool
	Reason    string
}

// RegisteredPlugin is an immutable manifest registration record stored in
// Registry. Creating or inspecting RegisteredPlugin never launches Node.js.
type RegisteredPlugin struct {
	Manifest     PluginManifest
	RootDir      string
	ManifestPath string
	EntryPath    string
	Origin       PluginOrigin
	Isolation    IsolationDecision
}

// ResolveIsolationPolicy enforces ADE §5.2 host isolation rules:
//   - Shared Node host groups are permitted ONLY for built-in plugins declaring
//     isolation="shared", long_lived_connections=false, spawns_subprocesses=false,
//     sse=false, and mcp=false.
//   - Third-party plugins and any plugin declaring sse, mcp,
//     long_lived_connections, or spawns_subprocesses MUST run in a dedicated
//     isolated Node process.
func ResolveIsolationPolicy(manifest PluginManifest, origin PluginOrigin) IsolationDecision {
	requested := manifest.Lifecycle.Isolation
	if requested == "" {
		requested = rpcv1.IsolationDedicated
	}

	if origin != OriginBuiltIn {
		return IsolationDecision{
			Requested: requested,
			Effective: rpcv1.IsolationDedicated,
			HostGroup: dedicatedHostKey(manifest.ID),
			Forced:    requested == rpcv1.IsolationShared,
			Reason:    "third-party plugin requires dedicated process isolation",
		}
	}
	if manifest.SSE {
		return IsolationDecision{
			Requested: requested,
			Effective: rpcv1.IsolationDedicated,
			HostGroup: dedicatedHostKey(manifest.ID),
			Forced:    requested == rpcv1.IsolationShared,
			Reason:    "plugin declares sse capability/protocol",
		}
	}
	if manifest.MCP {
		return IsolationDecision{
			Requested: requested,
			Effective: rpcv1.IsolationDedicated,
			HostGroup: dedicatedHostKey(manifest.ID),
			Forced:    requested == rpcv1.IsolationShared,
			Reason:    "plugin declares mcp capability/protocol",
		}
	}
	if manifest.LongLivedConnections {
		return IsolationDecision{
			Requested: requested,
			Effective: rpcv1.IsolationDedicated,
			HostGroup: dedicatedHostKey(manifest.ID),
			Forced:    requested == rpcv1.IsolationShared,
			Reason:    "plugin declares long_lived_connections",
		}
	}
	if manifest.SpawnsSubprocesses {
		return IsolationDecision{
			Requested: requested,
			Effective: rpcv1.IsolationDedicated,
			HostGroup: dedicatedHostKey(manifest.ID),
			Forced:    requested == rpcv1.IsolationShared,
			Reason:    "plugin declares spawns_subprocesses",
		}
	}
	if requested == rpcv1.IsolationShared {
		return IsolationDecision{
			Requested: requested,
			Effective: rpcv1.IsolationShared,
			HostGroup: manifest.Lifecycle.Group,
			Forced:    false,
			Reason:    "built-in lightweight plugin eligible for shared host group",
		}
	}
	return IsolationDecision{
		Requested: requested,
		Effective: rpcv1.IsolationDedicated,
		HostGroup: dedicatedHostKey(manifest.ID),
		Forced:    false,
		Reason:    "dedicated isolation requested or default",
	}
}

func dedicatedHostKey(pluginID string) string {
	return "dedicated:" + pluginID
}

// Registry stores discovered and registered plugin manifests strictly decoupled
// from runtime process activation. It performs zero Node.js spawns.
type Registry struct {
	mu      sync.RWMutex
	plugins map[string]RegisteredPlugin
}

// NewRegistry creates an empty manifest registry.
func NewRegistry() *Registry {
	return &Registry{
		plugins: make(map[string]RegisteredPlugin),
	}
}

// Discover scans each root directory for neowarp-plugin.json manifests (either
// directly in root.Path or one level down in immediate subdirectories), parses
// and validates every manifest, and registers them without launching Node.js.
func (r *Registry) Discover(roots ...DiscoveryRoot) ([]RegisteredPlugin, error) {
	var discovered []RegisteredPlugin
	for _, root := range roots {
		if !root.Origin.Valid() {
			return nil, fmt.Errorf("%w: invalid origin %q", ErrInvalidManifest, root.Origin)
		}
		if strings.TrimSpace(root.Path) == "" {
			continue
		}
		absRoot, err := filepath.Abs(root.Path)
		if err != nil {
			return nil, fmt.Errorf("extensions: abs %s: %w", root.Path, err)
		}
		info, err := os.Stat(absRoot)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("extensions: stat %s: %w", absRoot, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%w: discovery root %s is not a directory", ErrInvalidManifest, absRoot)
		}

		directManifest := filepath.Join(absRoot, ManifestFileName)
		if st, err := os.Stat(directManifest); err == nil && !st.IsDir() {
			reg, err := r.RegisterFromDir(absRoot, root.Origin)
			if err != nil {
				return nil, err
			}
			discovered = append(discovered, reg)
			continue
		}

		entries, err := os.ReadDir(absRoot)
		if err != nil {
			return nil, fmt.Errorf("extensions: readdir %s: %w", absRoot, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			subDir := filepath.Join(absRoot, entry.Name())
			manifestPath := filepath.Join(subDir, ManifestFileName)
			st, err := os.Stat(manifestPath)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("extensions: stat %s: %w", manifestPath, err)
			}
			if st.IsDir() {
				continue
			}
			reg, err := r.RegisterFromDir(subDir, root.Origin)
			if err != nil {
				return nil, err
			}
			discovered = append(discovered, reg)
		}
	}
	return discovered, nil
}

// RegisterFromDir loads neowarp-plugin.json from pluginDir, validates the
// manifest and entry path confinement, and registers the plugin.
func (r *Registry) RegisterFromDir(pluginDir string, origin PluginOrigin) (RegisteredPlugin, error) {
	if !origin.Valid() {
		return RegisteredPlugin{}, fmt.Errorf("%w: invalid origin %q", ErrInvalidManifest, origin)
	}
	absDir, err := filepath.Abs(pluginDir)
	if err != nil {
		return RegisteredPlugin{}, fmt.Errorf("extensions: abs %s: %w", pluginDir, err)
	}
	manifestPath := filepath.Join(absDir, ManifestFileName)
	manifest, err := LoadManifestFile(manifestPath)
	if err != nil {
		return RegisteredPlugin{}, err
	}
	return r.registerValidated(manifest, absDir, manifestPath, origin)
}

// Register validates and stores manifest rooted at pluginDir.
func (r *Registry) Register(manifest PluginManifest, pluginDir string, origin PluginOrigin) (RegisteredPlugin, error) {
	if !origin.Valid() {
		return RegisteredPlugin{}, fmt.Errorf("%w: invalid origin %q", ErrInvalidManifest, origin)
	}
	if err := manifest.Validate(); err != nil {
		return RegisteredPlugin{}, err
	}
	absDir, err := filepath.Abs(pluginDir)
	if err != nil {
		return RegisteredPlugin{}, fmt.Errorf("extensions: abs %s: %w", pluginDir, err)
	}
	manifestPath := filepath.Join(absDir, ManifestFileName)
	return r.registerValidated(manifest, absDir, manifestPath, origin)
}

func (r *Registry) registerValidated(
	manifest PluginManifest,
	absDir string,
	manifestPath string,
	origin PluginOrigin,
) (RegisteredPlugin, error) {
	entryPath, err := resolveSafeEntry(absDir, manifest.Entry)
	if err != nil {
		return RegisteredPlugin{}, err
	}

	reg := RegisteredPlugin{
		Manifest:     cloneManifest(manifest),
		RootDir:      absDir,
		ManifestPath: manifestPath,
		EntryPath:    entryPath,
		Origin:       origin,
		Isolation:    ResolveIsolationPolicy(manifest, origin),
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.plugins[reg.Manifest.ID]; exists {
		return RegisteredPlugin{}, fmt.Errorf("%w: %s", ErrPluginAlreadyRegistered, reg.Manifest.ID)
	}
	r.plugins[reg.Manifest.ID] = reg
	return reg, nil
}

// Unregister removes pluginID from the registry.
func (r *Registry) Unregister(pluginID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.plugins[pluginID]; !ok {
		return false
	}
	delete(r.plugins, pluginID)
	return true
}

// Get returns the registered plugin metadata for pluginID.
func (r *Registry) Get(pluginID string) (RegisteredPlugin, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	reg, ok := r.plugins[pluginID]
	if !ok {
		return RegisteredPlugin{}, false
	}
	reg.Manifest = cloneManifest(reg.Manifest)
	return reg, true
}

// List returns all registered plugins sorted deterministically by ID.
func (r *Registry) List() []RegisteredPlugin {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]RegisteredPlugin, 0, len(r.plugins))
	for _, reg := range r.plugins {
		reg.Manifest = cloneManifest(reg.Manifest)
		out = append(out, reg)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Manifest.ID < out[j].Manifest.ID
	})
	return out
}

// MatchActivation returns registered plugins whose activation list matches
// event (exact match or wildcard "*"), sorted by plugin ID.
func (r *Registry) MatchActivation(event string) []RegisteredPlugin {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var matched []RegisteredPlugin
	for _, reg := range r.plugins {
		for _, ev := range reg.Manifest.Activation {
			if ev == "*" || ev == event {
				reg.Manifest = cloneManifest(reg.Manifest)
				matched = append(matched, reg)
				break
			}
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		return matched[i].Manifest.ID < matched[j].Manifest.ID
	})
	return matched
}

func resolveSafeEntry(rootDir, entry string) (string, error) {
	if strings.IndexByte(entry, 0) >= 0 || strings.Contains(entry, ":") ||
		filepath.VolumeName(entry) != "" {
		return "", fmt.Errorf("%w: entry %q contains forbidden characters", ErrInvalidManifest, entry)
	}
	candidate := filepath.Join(rootDir, filepath.FromSlash(entry))
	absEntry, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("%w: resolve entry %q: %v", ErrInvalidManifest, entry, err)
	}
	rel, err := filepath.Rel(rootDir, absEntry)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: entry %q escapes plugin root", ErrInvalidManifest, entry)
	}
	st, err := os.Stat(absEntry)
	if err != nil {
		return "", fmt.Errorf("%w: entry %q missing: %v", ErrInvalidManifest, entry, err)
	}
	if st.IsDir() {
		return "", fmt.Errorf("%w: entry %q is a directory", ErrInvalidManifest, entry)
	}

	// Verify symlink targets cannot escape the plugin directory either.
	realRoot, rootErr := filepath.EvalSymlinks(rootDir)
	realEntry, entryErr := filepath.EvalSymlinks(absEntry)
	if rootErr == nil && entryErr == nil {
		realRel, relErr := filepath.Rel(realRoot, realEntry)
		if relErr != nil || realRel == ".." || strings.HasPrefix(realRel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("%w: entry %q symlink escapes plugin root", ErrInvalidManifest, entry)
		}
	}
	return absEntry, nil
}

func cloneManifest(m PluginManifest) PluginManifest {
	m.Activation = append([]string(nil), m.Activation...)
	m.Capabilities = append([]rpcv1.Capability(nil), m.Capabilities...)
	m.Protocols = append([]string(nil), m.Protocols...)
	return m
}

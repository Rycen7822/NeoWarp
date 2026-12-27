package acp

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
)

var builtinAgentAliases = map[string]string{
	"agy":    "antigravity",
	"auggie": "aug",
	"mimo":   "mimo-code",
}

var (
	registryOverlayMu      sync.RWMutex
	registryOverlayDataDir string
	registryOverlaySpecs   map[string]LaunchSpec
	registryOverlayAliases map[string]string
)

// SetOverlayDir sets the data directory containing plugins/acp.d/*.json and loads overlays.
// Passing an empty dataDir clears active overlays and restores built-in defaults only.
func SetOverlayDir(dataDir string) (int, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		registryOverlayMu.Lock()
		registryOverlayDataDir = ""
		registryOverlaySpecs = nil
		registryOverlayAliases = nil
		registryOverlayMu.Unlock()
		return 0, nil
	}
	specs, aliases, err := loadRegistryOverlaysFromDir(trimmed)
	registryOverlayMu.Lock()
	registryOverlayDataDir = trimmed
	registryOverlaySpecs = specs
	registryOverlayAliases = aliases
	registryOverlayMu.Unlock()
	return len(specs), err
}

// ReloadRegistryOverlays reloads ACP dialect overlays from the configured data directory.
func ReloadRegistryOverlays() (int, error) {
	registryOverlayMu.RLock()
	dataDir := registryOverlayDataDir
	registryOverlayMu.RUnlock()
	if dataDir == "" {
		registryOverlayMu.Lock()
		registryOverlaySpecs = nil
		registryOverlayAliases = nil
		registryOverlayMu.Unlock()
		return 0, nil
	}
	specs, aliases, err := loadRegistryOverlaysFromDir(dataDir)
	registryOverlayMu.Lock()
	if registryOverlayDataDir == dataDir {
		registryOverlaySpecs = specs
		registryOverlayAliases = aliases
	}
	registryOverlayMu.Unlock()
	return len(specs), err
}

func listActiveSpecs() []LaunchSpec {
	registryOverlayMu.RLock()
	overlays := registryOverlaySpecs
	out := make([]LaunchSpec, 0, len(registrySpecs)+len(overlays))
	seen := make(map[string]struct{}, len(registrySpecs))
	for _, base := range registrySpecs {
		seen[base.Agent] = struct{}{}
		if ov, ok := overlays[base.Agent]; ok {
			out = append(out, cloneLaunchSpec(ov))
		} else {
			out = append(out, cloneLaunchSpec(base))
		}
	}
	if len(overlays) > 0 {
		extra := make([]string, 0, len(overlays))
		for id := range overlays {
			if _, ok := seen[id]; !ok {
				extra = append(extra, id)
			}
		}
		sort.Strings(extra)
		for _, id := range extra {
			out = append(out, cloneLaunchSpec(overlays[id]))
		}
	}
	registryOverlayMu.RUnlock()
	return out
}

func lookupActiveSpec(agent string) (LaunchSpec, bool) {
	needle := strings.ToLower(strings.TrimSpace(agent))
	if needle == "" {
		return LaunchSpec{}, false
	}
	registryOverlayMu.RLock()
	if target, ok := registryOverlayAliases[needle]; ok {
		needle = target
	} else if target, ok := builtinAgentAliases[needle]; ok {
		needle = target
	}
	if ov, ok := registryOverlaySpecs[needle]; ok {
		spec := cloneLaunchSpec(ov)
		registryOverlayMu.RUnlock()
		return spec, true
	}
	registryOverlayMu.RUnlock()

	for _, base := range registrySpecs {
		if base.Agent == needle {
			return cloneLaunchSpec(base), true
		}
	}
	return LaunchSpec{}, false
}

type rawOverlaySpecEntry struct {
	fallbackAgent string
	raw           json.RawMessage
}

func loadRegistryOverlaysFromDir(dataDir string) (map[string]LaunchSpec, map[string]string, error) {
	overlayDir := filepath.Join(dataDir, "plugins", "acp.d")
	entries, err := os.ReadDir(overlayDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("acp: read overlay dir %s: %w", overlayDir, err)
	}

	merged := make(map[string]LaunchSpec, len(registrySpecs))
	for _, base := range registrySpecs {
		merged[base.Agent] = cloneLaunchSpec(base)
	}
	aliases := maps.Clone(builtinAgentAliases)
	activeOverlays := make(map[string]LaunchSpec)
	var errs []error

	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
			continue
		}
		fullPath := filepath.Join(overlayDir, entry.Name())
		info, lerr := os.Lstat(fullPath)
		if lerr != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		rawBytes, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			errs = append(errs, fmt.Errorf("acp: read overlay %s: %w", entry.Name(), rerr))
			continue
		}
		items, perr := parseOverlayDocument(rawBytes)
		if perr != nil {
			errs = append(errs, fmt.Errorf("acp: parse overlay %s: %w", entry.Name(), perr))
			continue
		}
		for idx, item := range items {
			spec, aerr := applyOverlaySpecEntry(merged, aliases, item)
			if aerr != nil {
				errs = append(errs, fmt.Errorf("acp: overlay %s[%d]: %w", entry.Name(), idx, aerr))
				continue
			}
			merged[spec.Agent] = cloneLaunchSpec(spec)
			activeOverlays[spec.Agent] = cloneLaunchSpec(spec)
			for _, al := range spec.Aliases {
				if _, isCanonical := merged[al]; !isCanonical {
					aliases[al] = spec.Agent
				}
			}
		}
	}

	if len(activeOverlays) == 0 {
		return nil, nil, errors.Join(errs...)
	}
	customAliases := make(map[string]string)
	for k, v := range aliases {
		if builtinAgentAliases[k] != v {
			customAliases[k] = v
		}
	}
	if len(customAliases) == 0 {
		customAliases = nil
	}
	return activeOverlays, customAliases, errors.Join(errs...)
}

func parseOverlayDocument(data []byte) ([]rawOverlaySpecEntry, error) {
	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimSpace(trimmed)
	if len(trimmed) == 0 {
		return nil, nil
	}
	switch trimmed[0] {
	case '[':
		var list []json.RawMessage
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		out := make([]rawOverlaySpecEntry, 0, len(list))
		for _, item := range list {
			itemTrimmed := bytes.TrimSpace(item)
			if len(itemTrimmed) == 0 || itemTrimmed[0] != '{' {
				return nil, errors.New("spec array entry must be a JSON object")
			}
			out = append(out, rawOverlaySpecEntry{raw: itemTrimmed})
		}
		return out, nil
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, err
		}
		if len(obj) == 0 {
			return nil, errors.New("empty JSON object")
		}
		if wrapped, ok := obj["specs"]; ok && len(obj) == 1 {
			return parseOverlayDocument(wrapped)
		}
		if isSingleSpecObject(obj) {
			return []rawOverlaySpecEntry{{raw: trimmed}}, nil
		}
		keys := slices.Sorted(maps.Keys(obj))
		out := make([]rawOverlaySpecEntry, 0, len(keys))
		for _, k := range keys {
			val := bytes.TrimSpace(obj[k])
			if len(val) == 0 || val[0] != '{' {
				return []rawOverlaySpecEntry{{raw: trimmed}}, nil
			}
			out = append(out, rawOverlaySpecEntry{fallbackAgent: k, raw: val})
		}
		return out, nil
	default:
		return nil, errors.New("overlay root must be a JSON object or array")
	}
}

func isSingleSpecObject(obj map[string]json.RawMessage) bool {
	if raw, ok := obj["agent"]; ok && isJSONString(raw) {
		return true
	}
	if raw, ok := obj["command"]; ok && isJSONString(raw) {
		return true
	}
	if raw, ok := obj["base_args"]; ok && isJSONArray(raw) {
		return true
	}
	if raw, ok := obj["model_discovery"]; ok && isJSONString(raw) {
		return true
	}
	return false
}

func isJSONString(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '"'
}

func isJSONArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '['
}

func applyOverlaySpecEntry(
	merged map[string]LaunchSpec,
	aliases map[string]string,
	item rawOverlaySpecEntry,
) (LaunchSpec, error) {
	var peek struct {
		Agent string `json:"agent"`
	}
	if err := json.Unmarshal(item.raw, &peek); err != nil {
		return LaunchSpec{}, err
	}
	agentID := strings.ToLower(strings.TrimSpace(peek.Agent))
	if agentID == "" {
		agentID = strings.ToLower(strings.TrimSpace(item.fallbackAgent))
	}
	if agentID == "" {
		return LaunchSpec{}, errors.New("missing agent identifier")
	}
	if canonical, ok := aliases[agentID]; ok {
		agentID = canonical
	}

	var spec LaunchSpec
	if existing, ok := merged[agentID]; ok {
		spec = cloneLaunchSpec(existing)
	}
	if err := json.Unmarshal(item.raw, &spec); err != nil {
		return LaunchSpec{}, err
	}
	spec.Agent = agentID
	spec.Command = strings.TrimSpace(spec.Command)
	spec.Aliases = normalizeAgentAliases(agentID, spec.Aliases)
	if err := ValidateSpec(spec); err != nil {
		return LaunchSpec{}, err
	}
	return spec, nil
}

func normalizeAgentAliases(canonical string, raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		al := strings.ToLower(strings.TrimSpace(item))
		if al == "" || al == canonical {
			continue
		}
		if _, dup := seen[al]; dup {
			continue
		}
		seen[al] = struct{}{}
		out = append(out, al)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneLaunchSpec(spec LaunchSpec) LaunchSpec {
	spec.BaseArgs = slices.Clone(spec.BaseArgs)
	spec.Env = maps.Clone(spec.Env)
	spec.ScrubEnv = slices.Clone(spec.ScrubEnv)
	spec.ClientCapabilities = cloneAnyMap(spec.ClientCapabilities)
	spec.PermissionValues = maps.Clone(spec.PermissionValues)
	spec.AuthMethods = slices.Clone(spec.AuthMethods)
	spec.WithheldCommands = slices.Clone(spec.WithheldCommands)
	spec.ModelListingArgs = slices.Clone(spec.ModelListingArgs)
	spec.Aliases = slices.Clone(spec.Aliases)
	spec.Instructions.ExtraEnv = maps.Clone(spec.Instructions.ExtraEnv)
	return spec
}

func cloneAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = cloneAnyValue(v)
	}
	return dst
}

func cloneAnyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneAnyMap(x)
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = cloneAnyValue(x[i])
		}
		return out
	default:
		return v
	}
}

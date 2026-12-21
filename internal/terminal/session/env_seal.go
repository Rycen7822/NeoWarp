package session

import (
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/wslbridge"
)

const (
	EnvIPCEndpoint         = "NEOWARP_IPC_ENDPOINT"
	EnvWorkspaceID         = "NEOWARP_WORKSPACE_ID"
	EnvTabID               = "NEOWARP_TAB_ID"
	EnvPaneID              = "NEOWARP_PANE_ID"
	EnvTerminalLifecycleID = "NEOWARP_TERMINAL_LIFECYCLE_ID"
	EnvCLIPath             = "NEOWARP_CLI_PATH"
)

// SealEnvOptions controls denylist scrubbing and D7-gated self-control context
// injection for newly launched local and WSL2 terminal sessions.
type SealEnvOptions struct {
	SelfControlEnabled bool
	IPCEndpoint        string
	WorkspaceID        string
	TabID              string
	PaneID             string
	LifecycleID        string
	CLIPath            string
	WSLDistro          string
	IsWSL              bool
	ExtraDenylist      []string
}

// EnvSealProvider resolves sealing options right before a terminal session
// launches. Returning a zero value leaves SelfControlEnabled false so secrets
// and self-control context variables are still scrubbed.
type EnvSealProvider func(tabID, paneID string, spec terminal.SessionLaunchSpec) SealEnvOptions

var denylistedEnvKeys = map[string]struct{}{
	"OAUTH_REFRESH_TOKEN":           {},
	"REFRESH_TOKEN":                 {},
	"NEOWARP_AUTH_TOKEN":            {},
	"NEOWARP_BOT_TOOLS_TOKEN":       {},
	"NEOWARP_MCP_TOKEN":             {},
	"NEOWARP_MCP_URL":               {},
	"NEOWARP_DAEMON_TOKEN":          {},
	"NEOWARP_EXTERNAL_TOKEN":        {},
	"NEOWARP_SESSION_TOKEN":         {},
	"NEOWARP_RELAY_TOKEN":           {},
	"NEOWARP_BOT_TOKEN":             {},
	"NEOWARP_API_TOKEN":             {},
	"NEOWARP_INTERNAL_DEBUG":        {},
	"NEOWARP_DEBUG_TOKEN":           {},
	"NEOWARP_DEBUG_SECRET":          {},
	"NEOWARP_PI_BOT_TOOLS":          {},
	"NEOWARP_MCP_STDIO_TARGET":      {},
	"NEOWARP_DISABLE_LIVE_ADAPTERS": {},
	"NEOWARP_AGUI_URL":              {},
	"NEOWARP_CONPTY_DLL":            {},
	"NEOWARP_ADE_APP_ROOT":          {},
	"NEOWARP_ADE_ACTIVE_VERSION":    {},
	"MYGO_GPU":                      {},
	"MYGO_D3D11_MODE":               {},
	"MYGO_GHOSTTY_VT":               {},
}

var selfControlContextKeys = map[string]struct{}{
	EnvIPCEndpoint:         {},
	EnvWorkspaceID:         {},
	EnvTabID:               {},
	EnvPaneID:              {},
	EnvTerminalLifecycleID: {},
	EnvCLIPath:             {},
}

// SealTerminalEnv scrubs sensitive host tokens and internal debug variables
// from base without mutating it. Self-control NEOWARP_* context variables are
// injected only when opts.SelfControlEnabled is true (D7 gate) and stripped
// otherwise. For WSL shells with self-control enabled, context variables are
// propagated via single-slash WSLENV flags (/u and /pu).
func SealTerminalEnv(base []string, opts SealEnvOptions) []string {
	var extraDeny map[string]struct{}
	if len(opts.ExtraDenylist) > 0 {
		extraDeny = make(map[string]struct{}, len(opts.ExtraDenylist))
		for _, raw := range opts.ExtraDenylist {
			if k := strings.ToUpper(strings.TrimSpace(raw)); k != "" {
				extraDeny[k] = struct{}{}
			}
		}
	}

	var wslenvParts []string
	out := make([]string, 0, len(base)+len(selfControlContextKeys)+1)
	for _, kv := range base {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			out = append(out, kv)
			continue
		}
		upper := strings.ToUpper(strings.TrimSpace(k))
		if upper == "" || isDenylistedEnvKey(upper, extraDeny) || isSelfControlContextKey(upper) {
			continue
		}
		if upper == "WSLENV" {
			if cleaned := scrubWSLENV(v, extraDeny); cleaned != "" {
				wslenvParts = append(wslenvParts, cleaned)
			}
			continue
		}
		out = append(out, kv)
	}
	if len(wslenvParts) > 0 {
		if merged := wslbridge.BuildWSLENV(strings.Join(wslenvParts, ":"), nil); merged != "" {
			out = append(out, "WSLENV="+merged)
		}
	}

	if !opts.SelfControlEnabled {
		if len(out) == 0 && base == nil {
			return nil
		}
		return out
	}

	entries := selfControlWSLENVEntries(opts)
	if opts.IsWSL || strings.TrimSpace(opts.WSLDistro) != "" {
		return wslbridge.ApplyWSLENV(out, entries)
	}
	for _, e := range entries {
		if e.Value != "" {
			out = append(out, e.Name+"="+e.Value)
		}
	}
	return out
}

func selfControlWSLENVEntries(opts SealEnvOptions) []wslbridge.WSLENVEntry {
	cliPath := cleanAbsCLIPath(opts.CLIPath)
	return []wslbridge.WSLENVEntry{
		{Name: EnvIPCEndpoint, Value: strings.TrimSpace(opts.IPCEndpoint), Flags: "u"},
		{Name: EnvWorkspaceID, Value: strings.TrimSpace(opts.WorkspaceID), Flags: "u"},
		{Name: EnvTabID, Value: strings.TrimSpace(opts.TabID), Flags: "u"},
		{Name: EnvPaneID, Value: strings.TrimSpace(opts.PaneID), Flags: "u"},
		{Name: EnvTerminalLifecycleID, Value: strings.TrimSpace(opts.LifecycleID), Flags: "u"},
		{Name: EnvCLIPath, Value: cliPath, Flags: "pu"},
	}
}

func cleanAbsCLIPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if abs, err := filepath.Abs(trimmed); err == nil && abs != "" {
		return abs
	}
	return filepath.Clean(trimmed)
}

func isDenylistedEnvKey(upper string, extra map[string]struct{}) bool {
	if _, ok := denylistedEnvKeys[upper]; ok {
		return true
	}
	if strings.HasSuffix(upper, "_OAUTH_REFRESH_TOKEN") {
		return true
	}
	if len(extra) > 0 {
		_, ok := extra[upper]
		return ok
	}
	return false
}

func isSelfControlContextKey(upper string) bool {
	_, ok := selfControlContextKeys[upper]
	return ok
}

func scrubWSLENV(raw string, extra map[string]struct{}) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	parts := strings.Split(raw, ":")
	kept := make([]string, 0, len(parts))
	for _, item := range parts {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		name := trimmed
		if slash := strings.IndexByte(trimmed, '/'); slash >= 0 {
			name = trimmed[:slash]
		}
		upper := strings.ToUpper(strings.TrimSpace(name))
		if upper == "" || isDenylistedEnvKey(upper, extra) || isSelfControlContextKey(upper) {
			continue
		}
		kept = append(kept, trimmed)
	}
	return strings.Join(kept, ":")
}

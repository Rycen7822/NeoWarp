// Package mcpserver implements NeoWarp's stateless loopback Streamable HTTP
// MCP endpoint (/ade/mcp) with per-session 256-bit Bearer authentication,
// D7 live plugin policy revocation, D4 scope and anti-recursion enforcement,
// and idempotency receipt replay backed by internal/controlspec.
package mcpserver

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/controlspec"
)

var (
	// ErrInvalidPreset indicates an unrecognized controlspec.Preset.
	ErrInvalidPreset = errors.New("mcpserver: invalid caller preset")
	// ErrPluginDisabled indicates standard-agent self-control is disabled in settings.
	ErrPluginDisabled = errors.New("mcpserver: agent self-control plugin is disabled in Settings -> ADE & Plugins")
	// ErrExternalDisabled indicates local external client access is disabled in settings.
	ErrExternalDisabled = errors.New("mcpserver: external local MCP clients are disabled in Settings -> ADE & Plugins")
	// ErrUnauthorized indicates missing, malformed, unknown, or revoked Bearer credentials.
	ErrUnauthorized = errors.New("mcpserver: invalid or revoked bearer token")
	// ErrDispatcherUnavailable indicates no control-plane Dispatcher was configured.
	ErrDispatcherUnavailable = errors.New("mcpserver: control-plane dispatcher unavailable")
)

// CallerIdentity binds a minted Bearer token to a verified NeoWarp caller scope.
type CallerIdentity struct {
	TokenID              string             `json:"token_id,omitempty"`
	Preset               controlspec.Preset `json:"preset"`
	Initiator            string             `json:"initiator,omitempty"`
	SessionID            string             `json:"session_id,omitempty"`
	BotID                string             `json:"bot_id,omitempty"`
	WorkerID             string             `json:"worker_id,omitempty"`
	ProjectID            string             `json:"project_id,omitempty"`
	WorkspaceID          string             `json:"workspace_id,omitempty"`
	TabID                string             `json:"tab_id,omitempty"`
	PaneID               string             `json:"pane_id,omitempty"`
	CrossProjectApproved bool               `json:"-"`
}

func (c CallerIdentity) receiptCallerKey() string {
	switch {
	case strings.TrimSpace(c.SessionID) != "":
		return "session:" + strings.TrimSpace(c.SessionID)
	case strings.TrimSpace(c.TokenID) != "":
		return "token:" + strings.TrimSpace(c.TokenID)
	default:
		return "preset:" + string(c.Preset)
	}
}

type tokenEntry struct {
	id        string
	hash      [sha256.Size]byte
	identity  CallerIdentity
	createdAt time.Time
}

type tokenRegistry struct {
	mu              sync.RWMutex
	nowFn           func() time.Time
	pluginEnabled   bool
	externalEnabled bool
	entries         map[string]*tokenEntry
}

func newTokenRegistry(pluginEnabled, externalEnabled bool, nowFn func() time.Time) *tokenRegistry {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	if !pluginEnabled {
		externalEnabled = false
	}
	return &tokenRegistry{
		nowFn:           nowFn,
		pluginEnabled:   pluginEnabled,
		externalEnabled: externalEnabled,
		entries:         make(map[string]*tokenEntry),
	}
}

func (r *tokenRegistry) setPolicy(pluginEnabled, externalEnabled bool) {
	if !pluginEnabled {
		externalEnabled = false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pluginEnabled = pluginEnabled
	r.externalEnabled = externalEnabled
	for id, entry := range r.entries {
		if !presetAllowedByPolicy(entry.identity.Preset, pluginEnabled, externalEnabled) {
			delete(r.entries, id)
		}
	}
}

func (r *tokenRegistry) policy() (pluginEnabled, externalEnabled bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.pluginEnabled, r.externalEnabled
}

func (r *tokenRegistry) mint(identity CallerIdentity) (string, string, error) {
	if !identity.Preset.Valid() {
		return "", "", fmt.Errorf("%w: %q", ErrInvalidPreset, identity.Preset)
	}
	var rawBytes [32]byte
	if _, err := rand.Read(rawBytes[:]); err != nil {
		return "", "", fmt.Errorf("mcpserver: generate token: %w", err)
	}
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return "", "", fmt.Errorf("mcpserver: generate token id: %w", err)
	}
	rawToken := base64.RawURLEncoding.EncodeToString(rawBytes[:])
	tokenID := hex.EncodeToString(idBytes[:])
	digest := sha256.Sum256([]byte(rawToken))

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := checkPresetPolicy(identity.Preset, r.pluginEnabled, r.externalEnabled); err != nil {
		return "", "", err
	}
	stored := identity
	stored.TokenID = tokenID
	r.entries[tokenID] = &tokenEntry{
		id:        tokenID,
		hash:      digest,
		identity:  stored,
		createdAt: r.nowFn().UTC(),
	}
	return rawToken, tokenID, nil
}

func (r *tokenRegistry) authenticate(rawToken string) (CallerIdentity, error) {
	trimmed := strings.TrimSpace(rawToken)
	if trimmed == "" {
		return CallerIdentity{}, ErrUnauthorized
	}
	gotHash := sha256.Sum256([]byte(trimmed))

	r.mu.RLock()
	defer r.mu.RUnlock()

	var matched *tokenEntry
	for _, entry := range r.entries {
		if subtle.ConstantTimeCompare(entry.hash[:], gotHash[:]) == 1 {
			matched = entry
		}
	}
	if matched == nil {
		return CallerIdentity{}, ErrUnauthorized
	}
	if err := checkPresetPolicy(matched.identity.Preset, r.pluginEnabled, r.externalEnabled); err != nil {
		return CallerIdentity{}, err
	}
	return matched.identity, nil
}

func (r *tokenRegistry) authorizePreset(preset controlspec.Preset) error {
	r.mu.RLock()
	pluginEnabled := r.pluginEnabled
	externalEnabled := r.externalEnabled
	r.mu.RUnlock()
	return checkPresetPolicy(preset, pluginEnabled, externalEnabled)
}

func (r *tokenRegistry) revokeToken(tokenID string) bool {
	id := strings.TrimSpace(tokenID)
	if id == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.entries[id]; !ok {
		return false
	}
	delete(r.entries, id)
	return true
}

func (r *tokenRegistry) revokeSession(sessionID string) int {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	removed := 0
	for id, entry := range r.entries {
		if entry.identity.SessionID == sid {
			delete(r.entries, id)
			removed++
		}
	}
	return removed
}

func (r *tokenRegistry) revokeAllNonBot() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	removed := 0
	for id, entry := range r.entries {
		if !entry.identity.Preset.IsBotOrPlugin() {
			delete(r.entries, id)
			removed++
		}
	}
	return removed
}

func (r *tokenRegistry) resetExternalToken() (string, error) {
	var rawBytes [32]byte
	if _, err := rand.Read(rawBytes[:]); err != nil {
		return "", fmt.Errorf("mcpserver: generate external token: %w", err)
	}
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return "", fmt.Errorf("mcpserver: generate external token id: %w", err)
	}
	rawToken := base64.RawURLEncoding.EncodeToString(rawBytes[:])
	tokenID := hex.EncodeToString(idBytes[:])
	digest := sha256.Sum256([]byte(rawToken))

	r.mu.Lock()
	defer r.mu.Unlock()
	for id, entry := range r.entries {
		if entry.identity.Preset == controlspec.PresetExternal {
			delete(r.entries, id)
		}
	}
	if err := checkPresetPolicy(controlspec.PresetExternal, r.pluginEnabled, r.externalEnabled); err != nil {
		return "", err
	}
	r.entries[tokenID] = &tokenEntry{
		id:   tokenID,
		hash: digest,
		identity: CallerIdentity{
			TokenID:   tokenID,
			Preset:    controlspec.PresetExternal,
			Initiator: "external",
		},
		createdAt: r.nowFn().UTC(),
	}
	return rawToken, nil
}

func (r *tokenRegistry) count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.entries)
}

func presetAllowedByPolicy(preset controlspec.Preset, pluginEnabled, externalEnabled bool) bool {
	return checkPresetPolicy(preset, pluginEnabled, externalEnabled) == nil
}

func checkPresetPolicy(preset controlspec.Preset, pluginEnabled, externalEnabled bool) error {
	switch preset {
	case controlspec.PresetBot, controlspec.PresetPlugin, controlspec.PresetOrchestrator:
		return nil
	case controlspec.PresetChatAgent, controlspec.PresetTerminalCLI:
		if !pluginEnabled {
			return ErrPluginDisabled
		}
		return nil
	case controlspec.PresetExternal:
		if !pluginEnabled {
			return ErrPluginDisabled
		}
		if !externalEnabled {
			return ErrExternalDisabled
		}
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidPreset, preset)
	}
}

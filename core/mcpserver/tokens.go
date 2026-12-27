// Package mcpserver implements NeoWarp's stateless loopback MCP endpoint (/ade/mcp)
// with 256-bit Bearer auth, D7 live revocation, D4 scope guards, and receipt replay.
package mcpserver

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/controlspec"
)

var (
	ErrInvalidPreset         = errors.New("mcpserver: invalid caller preset")
	ErrPluginDisabled        = errors.New("mcpserver: agent self-control plugin is disabled in Settings -> ADE & Plugins")
	ErrExternalDisabled      = errors.New("mcpserver: external local MCP clients are disabled in Settings -> ADE & Plugins")
	ErrUnauthorized          = errors.New("mcpserver: invalid or revoked bearer token")
	ErrDispatcherUnavailable = errors.New("mcpserver: control-plane dispatcher unavailable")
)

// CallerIdentity binds a minted Bearer token to a verified NeoWarp caller scope.
type CallerIdentity struct {
	TokenID                  string             `json:"token_id,omitempty"`
	Preset                   controlspec.Preset `json:"preset"`
	Initiator                string             `json:"initiator,omitempty"`
	SessionID                string             `json:"session_id,omitempty"`
	BotID                    string             `json:"bot_id,omitempty"`
	WorkerID                 string             `json:"worker_id,omitempty"`
	ProjectID                string             `json:"project_id,omitempty"`
	WorkspaceID              string             `json:"workspace_id,omitempty"`
	TabID                    string             `json:"tab_id,omitempty"`
	PaneID                   string             `json:"pane_id,omitempty"`
	CrossProjectApproved     bool               `json:"-"`
	CrossProjectAuthVerified bool               `json:"-"`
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

// PersistedTokenRecord stores a SHA-256 Bearer token digest and its verified caller identity.
type PersistedTokenRecord struct {
	ID        string         `json:"id"`
	HashHex   string         `json:"hash_hex"`
	Identity  CallerIdentity `json:"identity"`
	CreatedAt time.Time      `json:"created_at"`
}

// TokenStore persists SHA-256 token hash records across process restarts without storing raw secrets.
type TokenStore interface {
	Load() ([]PersistedTokenRecord, error)
	Save(records []PersistedTokenRecord) error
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
	store           TokenStore
	pluginEnabled   bool
	externalEnabled bool
	entries         map[string]*tokenEntry
}

func newTokenRegistry(pluginEnabled, externalEnabled bool, nowFn func() time.Time) *tokenRegistry {
	return newTokenRegistryWithStore(pluginEnabled, externalEnabled, nowFn, nil)
}

func newTokenRegistryWithStore(
	pluginEnabled, externalEnabled bool,
	nowFn func() time.Time,
	store TokenStore,
) *tokenRegistry {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	if !pluginEnabled {
		externalEnabled = false
	}
	r := &tokenRegistry{
		nowFn:           nowFn,
		store:           store,
		pluginEnabled:   pluginEnabled,
		externalEnabled: externalEnabled,
		entries:         make(map[string]*tokenEntry),
	}
	if store != nil {
		if recs, err := store.Load(); err == nil {
			for _, rec := range recs {
				id := strings.TrimSpace(rec.ID)
				if id == "" || !rec.Identity.Preset.Valid() {
					continue
				}
				rawHash, herr := hex.DecodeString(strings.TrimSpace(rec.HashHex))
				if herr != nil || len(rawHash) != sha256.Size {
					continue
				}
				var digest [sha256.Size]byte
				copy(digest[:], rawHash)
				ident := rec.Identity
				ident.TokenID = id
				ident.CrossProjectApproved = false
				ident.CrossProjectAuthVerified = false
				r.entries[id] = &tokenEntry{
					id:        id,
					hash:      digest,
					identity:  ident,
					createdAt: rec.CreatedAt,
				}
			}
		}
	}
	return r
}

func (r *tokenRegistry) snapshotRecordsLocked() []PersistedTokenRecord {
	out := make([]PersistedTokenRecord, 0, len(r.entries))
	for _, e := range r.entries {
		out = append(out, PersistedTokenRecord{
			ID:        e.id,
			HashHex:   hex.EncodeToString(e.hash[:]),
			Identity:  e.identity,
			CreatedAt: e.createdAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (r *tokenRegistry) snapshotRecords() []PersistedTokenRecord {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.snapshotRecordsLocked()
}

func (r *tokenRegistry) persistRecords(recs []PersistedTokenRecord) {
	if r.store == nil {
		return
	}
	_ = r.store.Save(recs)
}

func (r *tokenRegistry) setPolicy(pluginEnabled, externalEnabled bool) {
	if !pluginEnabled {
		externalEnabled = false
	}
	r.mu.Lock()
	r.pluginEnabled = pluginEnabled
	r.externalEnabled = externalEnabled
	changed := false
	for id, entry := range r.entries {
		if !presetAllowedByPolicy(entry.identity.Preset, pluginEnabled, externalEnabled) {
			delete(r.entries, id)
			changed = true
		}
	}
	var snap []PersistedTokenRecord
	if changed && r.store != nil {
		snap = r.snapshotRecordsLocked()
	}
	r.mu.Unlock()
	if changed {
		r.persistRecords(snap)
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
	if err := checkPresetPolicy(identity.Preset, r.pluginEnabled, r.externalEnabled); err != nil {
		r.mu.Unlock()
		return "", "", err
	}
	stored := identity
	stored.TokenID = tokenID
	stored.CrossProjectAuthVerified = false
	r.entries[tokenID] = &tokenEntry{
		id:        tokenID,
		hash:      digest,
		identity:  stored,
		createdAt: r.nowFn().UTC(),
	}
	var snap []PersistedTokenRecord
	if r.store != nil {
		snap = r.snapshotRecordsLocked()
	}
	r.mu.Unlock()
	r.persistRecords(snap)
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
	if _, ok := r.entries[id]; !ok {
		r.mu.Unlock()
		return false
	}
	delete(r.entries, id)
	var snap []PersistedTokenRecord
	if r.store != nil {
		snap = r.snapshotRecordsLocked()
	}
	r.mu.Unlock()
	r.persistRecords(snap)
	return true
}

func (r *tokenRegistry) revokeSession(sessionID string) int {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return 0
	}
	r.mu.Lock()
	removed := 0
	for id, entry := range r.entries {
		if entry.identity.SessionID == sid {
			delete(r.entries, id)
			removed++
		}
	}
	var snap []PersistedTokenRecord
	if removed > 0 && r.store != nil {
		snap = r.snapshotRecordsLocked()
	}
	r.mu.Unlock()
	if removed > 0 {
		r.persistRecords(snap)
	}
	return removed
}

func (r *tokenRegistry) revokeAllNonBot() int {
	r.mu.Lock()
	removed := 0
	for id, entry := range r.entries {
		if !entry.identity.Preset.IsBotOrPlugin() {
			delete(r.entries, id)
			removed++
		}
	}
	var snap []PersistedTokenRecord
	if removed > 0 && r.store != nil {
		snap = r.snapshotRecordsLocked()
	}
	r.mu.Unlock()
	if removed > 0 {
		r.persistRecords(snap)
	}
	return removed
}

func (r *tokenRegistry) resetExternalTokenWithID() (string, string, error) {
	var rawBytes [32]byte
	if _, err := rand.Read(rawBytes[:]); err != nil {
		return "", "", fmt.Errorf("mcpserver: generate external token: %w", err)
	}
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return "", "", fmt.Errorf("mcpserver: generate external token id: %w", err)
	}
	rawToken := base64.RawURLEncoding.EncodeToString(rawBytes[:])
	tokenID := hex.EncodeToString(idBytes[:])
	digest := sha256.Sum256([]byte(rawToken))

	r.mu.Lock()
	removed := false
	for id, entry := range r.entries {
		if entry.identity.Preset == controlspec.PresetExternal {
			delete(r.entries, id)
			removed = true
		}
	}
	if err := checkPresetPolicy(controlspec.PresetExternal, r.pluginEnabled, r.externalEnabled); err != nil {
		var snap []PersistedTokenRecord
		if removed && r.store != nil {
			snap = r.snapshotRecordsLocked()
		}
		r.mu.Unlock()
		if removed {
			r.persistRecords(snap)
		}
		return "", "", err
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
	var snap []PersistedTokenRecord
	if r.store != nil {
		snap = r.snapshotRecordsLocked()
	}
	r.mu.Unlock()
	r.persistRecords(snap)
	return rawToken, tokenID, nil
}

func (r *tokenRegistry) externalTokenID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var bestID string
	var bestAt time.Time
	for id, entry := range r.entries {
		if entry.identity.Preset != controlspec.PresetExternal {
			continue
		}
		if bestID == "" || entry.createdAt.After(bestAt) {
			bestID = id
			bestAt = entry.createdAt
		}
	}
	return bestID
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

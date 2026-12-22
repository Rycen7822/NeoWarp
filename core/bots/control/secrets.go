package control

import (
	"errors"
	"fmt"
	"strings"
	"sync"
)

// SecretScope defines the retention lifetime of a secret stored in SecretVault.
type SecretScope string

const (
	// SecretScopeOnce retains a secret for a single Consume read and then wipes it.
	SecretScopeOnce SecretScope = "once"
	// SecretScopeSession retains a secret in memory until the owning session closes.
	SecretScopeSession SecretScope = "session"
	// SecretScopeBot retains a secret in memory for a bot until cleared or daemon exit.
	SecretScopeBot SecretScope = "bot"
)

var (
	// ErrInvalidSecretScope indicates an unrecognized SecretScope value.
	ErrInvalidSecretScope = errors.New("bots/control: invalid secret scope")
	// ErrSecretNotFound indicates no secret is stored for the requested scope and key.
	ErrSecretNotFound = errors.New("bots/control: secret not found")
)

// SecretStoreRequest identifies a secret value to store under a retention scope.
type SecretStoreRequest struct {
	BotID     string      `json:"bot_id"`
	SessionID string      `json:"session_id,omitempty"`
	Key       string      `json:"key"`
	Value     string      `json:"value"`
	Scope     SecretScope `json:"scope"`
}

// SecretReceipt is the redacted confirmation returned after storing a secret.
// It intentionally contains no secret value and is safe to serialize over RPC.
type SecretReceipt struct {
	OK    bool        `json:"ok"`
	Key   string      `json:"key"`
	Scope SecretScope `json:"scope"`
}

type secretEntryKey struct {
	scope     SecretScope
	botID     string
	sessionID string
	key       string
}

// SecretVault holds scoped secrets strictly in memory (once, session, bot) and
// zero-wipes secret buffers on single-use consume, overwrite, session close, or bot clear.
type SecretVault struct {
	mu      sync.Mutex
	entries map[secretEntryKey][]byte
}

// NewSecretVault constructs an empty in-memory SecretVault.
func NewSecretVault() *SecretVault {
	return &SecretVault{
		entries: make(map[secretEntryKey][]byte),
	}
}

// NormalizeSecretScope canonicalizes raw into a supported SecretScope.
func NormalizeSecretScope(raw SecretScope) (SecretScope, error) {
	switch strings.ToLower(strings.TrimSpace(string(raw))) {
	case string(SecretScopeOnce):
		return SecretScopeOnce, nil
	case string(SecretScopeSession):
		return SecretScopeSession, nil
	case string(SecretScopeBot):
		return SecretScopeBot, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidSecretScope, strings.TrimSpace(string(raw)))
	}
}

// Store saves req.Value in memory under req.Scope and returns a redacted receipt
// that never echoes the secret value.
func (v *SecretVault) Store(req SecretStoreRequest) (SecretReceipt, error) {
	if v == nil {
		return SecretReceipt{}, fmt.Errorf("%w: secret vault is nil", ErrInvalidArgument)
	}
	scope, err := NormalizeSecretScope(req.Scope)
	if err != nil {
		return SecretReceipt{}, err
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		return SecretReceipt{}, fmt.Errorf("%w: secret key is required", ErrInvalidArgument)
	}
	if req.Value == "" {
		return SecretReceipt{}, fmt.Errorf("%w: secret value is required", ErrInvalidArgument)
	}
	botID := strings.TrimSpace(req.BotID)
	sessionID := strings.TrimSpace(req.SessionID)
	switch scope {
	case SecretScopeBot:
		if botID == "" {
			return SecretReceipt{}, fmt.Errorf("%w: bot_id is required for bot secret scope", ErrInvalidArgument)
		}
		sessionID = ""
	case SecretScopeSession:
		if sessionID == "" {
			return SecretReceipt{}, fmt.Errorf("%w: session_id is required for session secret scope", ErrInvalidArgument)
		}
	case SecretScopeOnce:
		if botID == "" && sessionID == "" {
			return SecretReceipt{}, fmt.Errorf("%w: bot_id or session_id is required for once secret scope", ErrInvalidArgument)
		}
	}

	buf := []byte(req.Value)
	ek := secretEntryKey{
		scope:     scope,
		botID:     botID,
		sessionID: sessionID,
		key:       key,
	}

	v.mu.Lock()
	if prev, exists := v.entries[ek]; exists {
		clear(prev)
	}
	v.entries[ek] = buf
	v.mu.Unlock()

	return SecretReceipt{
		OK:    true,
		Key:   key,
		Scope: scope,
	}, nil
}

// Consume retrieves the secret for (botID, sessionID, key) in precedence order
// once -> session -> bot without logging it. A once-scoped secret is immediately
// zero-wiped and deleted on first read.
func (v *SecretVault) Consume(botID, sessionID, key string) (string, SecretScope, error) {
	if v == nil {
		return "", "", ErrSecretNotFound
	}
	wantBot := strings.TrimSpace(botID)
	wantSess := strings.TrimSpace(sessionID)
	wantKey := strings.TrimSpace(key)
	if wantKey == "" {
		return "", "", fmt.Errorf("%w: secret key is required", ErrInvalidArgument)
	}

	candidates := []secretEntryKey{
		{scope: SecretScopeOnce, botID: wantBot, sessionID: wantSess, key: wantKey},
	}
	if wantSess != "" && wantBot != "" {
		candidates = append(candidates,
			secretEntryKey{scope: SecretScopeOnce, botID: "", sessionID: wantSess, key: wantKey},
			secretEntryKey{scope: SecretScopeOnce, botID: wantBot, sessionID: "", key: wantKey},
		)
	}
	if wantSess != "" {
		candidates = append(candidates,
			secretEntryKey{scope: SecretScopeSession, botID: wantBot, sessionID: wantSess, key: wantKey},
		)
		if wantBot != "" {
			candidates = append(candidates,
				secretEntryKey{scope: SecretScopeSession, botID: "", sessionID: wantSess, key: wantKey},
			)
		}
	}
	if wantBot != "" {
		candidates = append(candidates,
			secretEntryKey{scope: SecretScopeBot, botID: wantBot, sessionID: "", key: wantKey},
		)
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	for _, cand := range candidates {
		buf, ok := v.entries[cand]
		if !ok {
			continue
		}
		val := string(buf)
		if cand.scope == SecretScopeOnce {
			clear(buf)
			delete(v.entries, cand)
		}
		return val, cand.scope, nil
	}
	return "", "", ErrSecretNotFound
}

// ClearSession zero-wipes and deletes all session-scoped and once-scoped secrets
// belonging to sessionID while leaving bot-scoped secrets intact.
func (v *SecretVault) ClearSession(sessionID string) int {
	if v == nil {
		return 0
	}
	wantSess := strings.TrimSpace(sessionID)
	if wantSess == "" {
		return 0
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	removed := 0
	for k, buf := range v.entries {
		if k.sessionID == wantSess && (k.scope == SecretScopeSession || k.scope == SecretScopeOnce) {
			clear(buf)
			delete(v.entries, k)
			removed++
		}
	}
	return removed
}

// ClearBot zero-wipes and deletes all secrets (once, session, and bot scopes)
// associated with botID.
func (v *SecretVault) ClearBot(botID string) int {
	if v == nil {
		return 0
	}
	wantBot := strings.TrimSpace(botID)
	if wantBot == "" {
		return 0
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	removed := 0
	for k, buf := range v.entries {
		if k.botID == wantBot {
			clear(buf)
			delete(v.entries, k)
			removed++
		}
	}
	return removed
}

// ClearAll zero-wipes and removes every secret stored in the vault.
func (v *SecretVault) ClearAll() {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for k, buf := range v.entries {
		clear(buf)
		delete(v.entries, k)
	}
}

// MarshalJSON refuses serialization so secret contents can never leak into JSON payloads.
func (*SecretVault) MarshalJSON() ([]byte, error) {
	return nil, errors.New("bots/control: SecretVault cannot be serialized")
}

// String returns a redacted representation so fmt formatting never leaks secret contents.
func (*SecretVault) String() string {
	return "SecretVault{redacted}"
}

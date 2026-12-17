// Package relay implements NeoWarp's loopback BotToolRelay, OS-sealed v2 tool
// credential store, OAuth 2.1 singleflight token refresh, Antigravity MCP
// tools/list schema normalization, and zero-leak 4-adapter MCP injection.
package relay

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/bots/home"
)

// Sentinel errors returned by the sealed credential store and OS keyrings.
var (
	ErrKeystoreUnavailable      = errors.New("bots/relay: OS credential keystore unavailable")
	ErrUnsealedNotAllowed       = errors.New("bots/relay: unsealed plaintext credential refused")
	ErrCredentialTampered       = errors.New("bots/relay: credential envelope binding mismatch")
	ErrCredentialManagedByOAuth = errors.New("bots/relay: credential is managed by OAuth sign-in")
	ErrCredentialNotOAuth       = errors.New("bots/relay: credential is not an OAuth sign-in")
	ErrCredentialRaced          = errors.New("bots/relay: credentials file changed concurrently")
	ErrCredentialUnreadable     = errors.New("bots/relay: credentials file is unreadable")
	ErrKeychainNotFound         = errors.New("bots/relay: OS keychain entry not found")
)

// Sealer encrypts and decrypts opaque credential envelope payloads using the
// host operating system's secure credential storage.
type Sealer interface {
	Available() bool
	Seal(plain []byte) ([]byte, error)
	Unseal(ciphertext []byte) ([]byte, error)
}

// CredentialKind identifies the payload type stored inside a v2 sealed envelope.
type CredentialKind string

const (
	CredentialKindHeaders CredentialKind = "headers"
	CredentialKindOAuth   CredentialKind = "oauth"
)

// OAuthTokens holds an OAuth 2.1 access/refresh token pair.
type OAuthTokens struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int64  `json:"expires_in,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

// OAuthClient holds dynamic or static OAuth client registration credentials.
type OAuthClient struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
}

// OAuthRecord stores all sealed OAuth 2.1 sign-in state for one bot tool.
type OAuthRecord struct {
	Resource      string       `json:"resource"`
	Issuer        string       `json:"issuer,omitempty"`
	TokenEndpoint string       `json:"token_endpoint,omitempty"`
	Scope         string       `json:"scope,omitempty"`
	Client        *OAuthClient `json:"client,omitempty"`
	Tokens        *OAuthTokens `json:"tokens,omitempty"`
	ObtainedAt    int64        `json:"obtained_at,omitempty"`
	Lost          string       `json:"lost,omitempty"`
	Problem       string       `json:"problem,omitempty"`
}

// CredentialEntry is the decrypted payload of one sealed credential slot.
type CredentialEntry struct {
	Kind     CredentialKind    `json:"kind"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers,omitempty"`
	Grant    int               `json:"grant,omitempty"`
	Revision int               `json:"revision,omitempty"`
	OAuth    *OAuthRecord      `json:"oauth,omitempty"`
}

// SealedEnvelope binds a CredentialEntry to its owning bot directory and ID.
type SealedEnvelope struct {
	BotDir       string          `json:"bot_dir"`
	CredentialID string          `json:"credential_id"`
	Entry        CredentialEntry `json:"entry"`
}

// OAuthEntry is an opened OAuth credential slot returned by CredentialStore.
type OAuthEntry struct {
	URL      string
	Grant    int
	Revision int
	Record   OAuthRecord
}

// HeadersEntry is an opened static-header credential slot returned by CredentialStore.
type HeadersEntry struct {
	URL     string
	Headers map[string]string
}

// CredentialStore manages per-bot v2 sealed credential files on disk with atomic
// 0600 writes and strict BotDir + CredentialID + URL binding verification.
type CredentialStore struct {
	rootDir string
	sealer  Sealer

	mu        sync.Mutex
	botLocks  map[string]*sync.Mutex
	onEndedFn func(botDir, credentialID string)
}

// NewCredentialStore creates a v2 sealed credential store rooted at
// <dataDir>/bot-tool-credentials. When sealer is nil, DefaultSealer() is used.
func NewCredentialStore(dataDir string, sealer Sealer) *CredentialStore {
	if sealer == nil {
		sealer = DefaultSealer()
	}
	return &CredentialStore{
		rootDir:  filepath.Join(filepath.Clean(dataDir), "bot-tool-credentials"),
		sealer:   sealer,
		botLocks: make(map[string]*sync.Mutex),
	}
}

// SetOnCredentialEnded registers a callback invoked whenever a credential is
// deleted, replaced across OAuth grants/URLs, or forgotten.
func (s *CredentialStore) SetOnCredentialEnded(fn func(botDir, credentialID string)) {
	s.mu.Lock()
	s.onEndedFn = fn
	s.mu.Unlock()
}

// CredentialsPath returns <dataDir>/bot-tool-credentials/<sha256(canonical(abs(botDir)))[:32]>.json.
func (s *CredentialStore) CredentialsPath(botDir string) (string, error) {
	abs, err := normalizeBotDir(botDir)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonicalBotDirKey(abs)))
	name := hex.EncodeToString(sum[:])[:32] + ".json"
	return filepath.Join(s.rootDir, name), nil
}

// NewCredentialID generates a URL-safe random credential identifier.
func NewCredentialID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// PutHeaders seals and atomically stores static HTTP headers bound to (botDir, id, toolURL).
func (s *CredentialStore) PutHeaders(botDir, id, toolURL string, headers map[string]string) error {
	if !s.sealer.Available() {
		return ErrKeystoreUnavailable
	}
	absDir, err := normalizeBotDir(botDir)
	if err != nil {
		return err
	}
	if strings.TrimSpace(id) == "" || strings.TrimSpace(toolURL) == "" {
		return errors.New("bots/relay: credential id and tool url are required")
	}
	var endedID string
	defer func() {
		if endedID != "" {
			s.emitEnded(absDir, endedID)
		}
	}()
	unlock := s.lockBot(absDir)
	defer unlock()

	path, err := s.CredentialsPath(absDir)
	if err != nil {
		return err
	}
	raw, file, err := s.readFile(path)
	if err != nil {
		return err
	}
	if _, unparsed := file.unparsed[id]; unparsed {
		return ErrCredentialUnreadable
	}
	changedExisting := false
	if existingEnv, ok := file.envelopes[id]; ok {
		existing, openErr := s.openEnvelope(absDir, id, existingEnv)
		if openErr != nil {
			return openErr
		}
		if existing.Kind == CredentialKindOAuth {
			return ErrCredentialManagedByOAuth
		}
		changedExisting = existing.URL != toolURL || !stringMapsEqual(existing.Headers, headers)
	}
	entry := CredentialEntry{
		Kind:    CredentialKindHeaders,
		URL:     toolURL,
		Headers: cloneStringMap(headers),
	}
	sealed, err := s.sealEnvelope(absDir, id, entry)
	if err != nil {
		return err
	}
	file.envelopes[id] = sealed
	if err := s.publishFile(path, raw, file); err != nil {
		return err
	}
	if changedExisting {
		endedID = id
	}
	return nil
}

// CommitOAuth atomically updates or deletes an OAuth credential slot under the
// bot's credential lock. Returning next == nil deletes the slot; returning
// unchanged == true skips writing.
func (s *CredentialStore) CommitOAuth(
	botDir, id string,
	statusOnly bool,
	change func(current *OAuthEntry) (next *OAuthEntry, changed bool, err error),
) (*OAuthEntry, error) {
	absDir, err := normalizeBotDir(botDir)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(id) == "" {
		return nil, errors.New("bots/relay: credential id is required")
	}
	var endedID string
	defer func() {
		if endedID != "" {
			s.emitEnded(absDir, endedID)
		}
	}()
	unlock := s.lockBot(absDir)
	defer unlock()

	path, err := s.CredentialsPath(absDir)
	if err != nil {
		return nil, err
	}
	raw, file, err := s.readFile(path)
	if err != nil {
		return nil, err
	}
	if _, unparsed := file.unparsed[id]; unparsed {
		return nil, ErrCredentialUnreadable
	}

	var current *OAuthEntry
	if existingEnv, ok := file.envelopes[id]; ok {
		opened, openErr := s.openEnvelope(absDir, id, existingEnv)
		if openErr != nil {
			return nil, openErr
		}
		if opened.Kind != CredentialKindOAuth {
			return nil, ErrCredentialNotOAuth
		}
		rec := OAuthRecord{Resource: opened.URL}
		if opened.OAuth != nil {
			rec = cloneOAuthRecord(*opened.OAuth)
		}
		current = &OAuthEntry{
			URL:      opened.URL,
			Grant:    opened.Grant,
			Revision: opened.Revision,
			Record:   rec,
		}
	}

	next, changed, err := change(current)
	if err != nil || !changed {
		return current, err
	}

	if next == nil {
		if _, ok := file.envelopes[id]; !ok {
			return nil, nil
		}
		delete(file.envelopes, id)
		if err := s.publishFile(path, raw, file); err != nil {
			return nil, err
		}
		endedID = id
		return nil, nil
	}

	if !s.sealer.Available() {
		return nil, ErrKeystoreUnavailable
	}
	rev := 1
	if current != nil {
		if statusOnly {
			rev = current.Revision
		} else {
			rev = current.Revision + 1
		}
	}
	recCopy := cloneOAuthRecord(next.Record)
	entry := CredentialEntry{
		Kind:     CredentialKindOAuth,
		URL:      next.URL,
		Grant:    next.Grant,
		Revision: rev,
		OAuth:    &recCopy,
	}
	sealed, err := s.sealEnvelope(absDir, id, entry)
	if err != nil {
		return nil, err
	}
	file.envelopes[id] = sealed
	if err := s.publishFile(path, raw, file); err != nil {
		return nil, err
	}
	if current != nil && (next.Grant != current.Grant || next.URL != current.URL) {
		endedID = id
	}
	out := *next
	out.Revision = rev
	out.Record = recCopy
	return &out, nil
}

// GetHeaders opens and verifies a static-header credential against botDir, id, and expectedURL.
func (s *CredentialStore) GetHeaders(botDir, id, expectedURL string) (*HeadersEntry, error) {
	entry, err := s.openVerified(botDir, id, expectedURL)
	if err != nil {
		return nil, err
	}
	if entry.Kind != CredentialKindHeaders {
		return nil, ErrCredentialManagedByOAuth
	}
	return &HeadersEntry{
		URL:     entry.URL,
		Headers: cloneStringMap(entry.Headers),
	}, nil
}

// GetOAuth opens and verifies an OAuth credential against botDir, id, and expectedURL.
func (s *CredentialStore) GetOAuth(botDir, id, expectedURL string) (*OAuthEntry, error) {
	entry, err := s.openVerified(botDir, id, expectedURL)
	if err != nil {
		return nil, err
	}
	if entry.Kind != CredentialKindOAuth {
		return nil, ErrCredentialNotOAuth
	}
	rec := OAuthRecord{Resource: entry.URL}
	if entry.OAuth != nil {
		rec = cloneOAuthRecord(*entry.OAuth)
	}
	return &OAuthEntry{
		URL:      entry.URL,
		Grant:    entry.Grant,
		Revision: entry.Revision,
		Record:   rec,
	}, nil
}

// GetAny opens and verifies any v2 credential slot against botDir, id, and expectedURL.
func (s *CredentialStore) GetAny(botDir, id, expectedURL string) (*CredentialEntry, error) {
	return s.openVerified(botDir, id, expectedURL)
}

// Has reports whether a slot (readable or unreadable) exists under id for botDir.
func (s *CredentialStore) Has(botDir, id string) (bool, error) {
	path, err := s.CredentialsPath(botDir)
	if err != nil {
		return false, err
	}
	_, file, err := s.readFile(path)
	if err != nil {
		return false, err
	}
	_, okEnv := file.envelopes[id]
	_, okRaw := file.unparsed[id]
	return okEnv || okRaw, nil
}

// Delete removes one readable credential slot and emits a credential-ended event.
func (s *CredentialStore) Delete(botDir, id string) error {
	absDir, err := normalizeBotDir(botDir)
	if err != nil {
		return err
	}
	var endedID string
	defer func() {
		if endedID != "" {
			s.emitEnded(absDir, endedID)
		}
	}()
	unlock := s.lockBot(absDir)
	defer unlock()

	path, err := s.CredentialsPath(absDir)
	if err != nil {
		return err
	}
	raw, file, err := s.readFile(path)
	if err != nil {
		return err
	}
	env, ok := file.envelopes[id]
	if !ok {
		return nil
	}
	if _, openErr := s.openEnvelope(absDir, id, env); openErr != nil {
		return nil
	}
	delete(file.envelopes, id)
	if err := s.publishFile(path, raw, file); err != nil {
		return err
	}
	endedID = id
	return nil
}

// ForgetBot deletes the entire credentials file for botDir and fires ended callbacks.
func (s *CredentialStore) ForgetBot(botDir string) error {
	absDir, err := normalizeBotDir(botDir)
	if err != nil {
		return err
	}
	var endedIDs []string
	defer func() {
		for _, id := range endedIDs {
			s.emitEnded(absDir, id)
		}
	}()
	unlock := s.lockBot(absDir)
	defer unlock()

	path, err := s.CredentialsPath(absDir)
	if err != nil {
		return err
	}
	var ids []string
	if _, file, readErr := s.readFile(path); readErr == nil {
		for id := range file.envelopes {
			ids = append(ids, id)
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	endedIDs = ids
	return nil
}

// ToolsFileURL reads <botDir>/tools.json (rejecting plaintext secrets) and returns
// the configured URL for credentialID, or empty string when absent.
func ToolsFileURL(botDir, credentialID string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(botDir, "tools.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := home.ValidateToolsJSONNoSecrets(raw); err != nil {
		return "", err
	}
	var doc struct {
		Servers []struct {
			URL        string `json:"url"`
			Credential string `json:"credential"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", err
	}
	for _, srv := range doc.Servers {
		if srv.Credential == credentialID && strings.TrimSpace(srv.URL) != "" {
			return srv.URL, nil
		}
	}
	return "", nil
}

func (s *CredentialStore) openVerified(botDir, id, expectedURL string) (*CredentialEntry, error) {
	absDir, err := normalizeBotDir(botDir)
	if err != nil {
		return nil, err
	}
	path, err := s.CredentialsPath(absDir)
	if err != nil {
		return nil, err
	}
	_, file, err := s.readFile(path)
	if err != nil {
		return nil, err
	}
	env, ok := file.envelopes[id]
	if !ok {
		if _, bad := file.unparsed[id]; bad {
			return nil, ErrCredentialUnreadable
		}
		return nil, os.ErrNotExist
	}
	entry, err := s.openEnvelope(absDir, id, env)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(expectedURL) == "" || entry.URL != expectedURL {
		return nil, fmt.Errorf("%w: url mismatch", ErrCredentialTampered)
	}
	return entry, nil
}

func (s *CredentialStore) sealEnvelope(absDir, id string, entry CredentialEntry) (string, error) {
	if !s.sealer.Available() {
		return "", ErrKeystoreUnavailable
	}
	payload, err := json.Marshal(SealedEnvelope{
		BotDir:       absDir,
		CredentialID: id,
		Entry:        entry,
	})
	if err != nil {
		return "", err
	}
	ciphertext, err := s.sealer.Seal(payload)
	if err != nil {
		return "", err
	}
	return "sealed:" + base64.StdEncoding.EncodeToString(ciphertext), nil
}

func (s *CredentialStore) openEnvelope(absDir, id, envelope string) (*CredentialEntry, error) {
	prefix, body, ok := strings.Cut(envelope, ":")
	if !ok {
		return nil, ErrCredentialUnreadable
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return nil, ErrCredentialUnreadable
	}
	var plain []byte
	switch prefix {
	case "sealed":
		if !s.sealer.Available() {
			return nil, ErrKeystoreUnavailable
		}
		plain, err = s.sealer.Unseal(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCredentialUnreadable, err)
		}
	case "plain":
		if s.sealer.Available() {
			return nil, ErrUnsealedNotAllowed
		}
		return nil, ErrKeystoreUnavailable
	default:
		return nil, ErrCredentialUnreadable
	}
	var opened SealedEnvelope
	if err := json.Unmarshal(plain, &opened); err != nil {
		return nil, ErrCredentialUnreadable
	}
	if !sameBotDir(opened.BotDir, absDir) || opened.CredentialID != id {
		return nil, fmt.Errorf("%w: bot_dir or credential_id mismatch", ErrCredentialTampered)
	}
	if opened.Entry.URL == "" || (opened.Entry.Kind != CredentialKindHeaders && opened.Entry.Kind != CredentialKindOAuth) {
		return nil, ErrCredentialUnreadable
	}
	return &opened.Entry, nil
}

type storedCredentialsFile struct {
	envelopes map[string]string
	unparsed  map[string]any
}

func (s *CredentialStore) readFile(path string) ([]byte, *storedCredentialsFile, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, &storedCredentialsFile{
			envelopes: make(map[string]string),
			unparsed:  make(map[string]any),
		}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var doc struct {
		Version     int            `json:"version"`
		Credentials map[string]any `json:"credentials"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Version != 2 || doc.Credentials == nil {
		return nil, nil, ErrCredentialUnreadable
	}
	out := &storedCredentialsFile{
		envelopes: make(map[string]string, len(doc.Credentials)),
		unparsed:  make(map[string]any),
	}
	for k, v := range doc.Credentials {
		if str, ok := v.(string); ok && isEnvelopeString(str) {
			out.envelopes[k] = str
		} else {
			out.unparsed[k] = v
		}
	}
	return raw, out, nil
}

func (s *CredentialStore) publishFile(path string, expectedRaw []byte, file *storedCredentialsFile) error {
	if len(file.envelopes) == 0 && len(file.unparsed) == 0 {
		cur, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if string(cur) != string(expectedRaw) {
			return ErrCredentialRaced
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	creds := make(map[string]any, len(file.envelopes)+len(file.unparsed))
	for k, v := range file.unparsed {
		creds[k] = v
	}
	for k, v := range file.envelopes {
		creds[k] = v
	}
	serialized, err := json.MarshalIndent(map[string]any{
		"version":     2,
		"credentials": creds,
	}, "", "  ")
	if err != nil {
		return err
	}
	serialized = append(serialized, '\n')

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	cur, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if (expectedRaw == nil && err == nil) || (expectedRaw != nil && string(cur) != string(expectedRaw)) {
		return ErrCredentialRaced
	}
	return writeAtomicSecretFile(path, serialized)
}

func writeAtomicSecretFile(path string, content []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".cred-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(path, 0o600)
	}
	ok = true
	return nil
}

func (s *CredentialStore) lockBot(absDir string) func() {
	key := canonicalBotDirKey(absDir)
	s.mu.Lock()
	mu := s.botLocks[key]
	if mu == nil {
		mu = &sync.Mutex{}
		s.botLocks[key] = mu
	}
	s.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func (s *CredentialStore) emitEnded(absDir, id string) {
	s.mu.Lock()
	fn := s.onEndedFn
	s.mu.Unlock()
	if fn != nil {
		fn(absDir, id)
	}
}

func normalizeBotDir(botDir string) (string, error) {
	trimmed := strings.TrimSpace(botDir)
	if trimmed == "" {
		return "", errors.New("bots/relay: bot directory is required")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func canonicalBotDirKey(absDir string) string {
	clean := filepath.Clean(absDir)
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

func sameBotDir(a, b string) bool {
	return canonicalBotDirKey(a) == canonicalBotDirKey(b)
}

func stringMapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		if vb, ok := b[k]; !ok || va != vb {
			return false
		}
	}
	return true
}

func isEnvelopeString(s string) bool {
	prefix, body, ok := strings.Cut(s, ":")
	if !ok || (prefix != "sealed" && prefix != "plain") {
		return false
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		valid := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '='
		if !valid {
			return false
		}
	}
	return true
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneOAuthRecord(r OAuthRecord) OAuthRecord {
	out := r
	if r.Client != nil {
		cp := *r.Client
		out.Client = &cp
	}
	if r.Tokens != nil {
		cp := *r.Tokens
		out.Tokens = &cp
	}
	return out
}

type aesGCMSealer struct {
	mu      sync.Mutex
	loadKey func() ([]byte, error)
	aead    cipher.AEAD
}

func newAESGCMSealer(loadKey func() ([]byte, error)) *aesGCMSealer {
	return &aesGCMSealer{loadKey: loadKey}
}

func (a *aesGCMSealer) ensureAEAD() (cipher.AEAD, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.aead != nil {
		return a.aead, nil
	}
	key, err := a.loadKey()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrKeystoreUnavailable, err)
	}
	if len(key) != 32 {
		return nil, ErrKeystoreUnavailable
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	a.aead = gcm
	return gcm, nil
}

func (a *aesGCMSealer) Available() bool {
	_, err := a.ensureAEAD()
	return err == nil
}

func (a *aesGCMSealer) Seal(plain []byte) ([]byte, error) {
	gcm, err := a.ensureAEAD()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plain, nil), nil
}

func (a *aesGCMSealer) Unseal(ciphertext []byte) ([]byte, error) {
	gcm, err := a.ensureAEAD()
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	if len(ciphertext) < ns {
		return nil, ErrCredentialUnreadable
	}
	return gcm.Open(nil, ciphertext[:ns], ciphertext[ns:], nil)
}

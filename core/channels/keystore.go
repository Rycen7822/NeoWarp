package channels

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const secretStoreFileName = "channel_secrets.sealed.json"

var (
	ErrKeystoreUnavailable = errors.New("channels: OS credential keystore unavailable")
	ErrUnsealedNotAllowed  = errors.New("channels: unsealed plaintext secret refused")
	ErrSecretTampered      = errors.New("channels: secret envelope binding mismatch")
	ErrSecretUnreadable    = errors.New("channels: secret file or slot is unreadable")
	ErrSecretRaced         = errors.New("channels: secret file changed concurrently")
)

// Sealer encrypts and decrypts secret envelope payloads using OS secure storage.
type Sealer interface {
	Available() bool
	Seal(plain []byte) ([]byte, error)
	Unseal(ciphertext []byte) ([]byte, error)
}

type sealedSecretEnvelope struct {
	ChannelID string `json:"channel_id"`
	Key       string `json:"key"`
	Value     string `json:"value"`
}

type storedSecretsFile struct {
	channels map[string]map[string]string
	unparsed map[string]any
}

// SecretStore manages OS-sealed per-channel secrets in <dataDir>/channel_secrets.sealed.json.
type SecretStore struct {
	path   string
	sealer Sealer
	mu     sync.Mutex
}

// NewSecretStore creates a fail-closed secret store under dataDir using sealer (or DefaultSealer).
func NewSecretStore(dataDir string, sealer Sealer) *SecretStore {
	if sealer == nil {
		sealer = DefaultSealer()
	}
	return &SecretStore{
		path:   filepath.Join(filepath.Clean(dataDir), secretStoreFileName),
		sealer: sealer,
	}
}

// Path returns the absolute or cleaned file path of channel_secrets.sealed.json.
func (s *SecretStore) Path() string {
	return s.path
}

// Available reports whether the underlying OS sealer can seal and unseal secrets.
func (s *SecretStore) Available() bool {
	return s != nil && s.sealer != nil && s.sealer.Available()
}

// Set seals and atomically stores one secret bound to (channelID, key).
func (s *SecretStore) Set(channelID, key, value string) error {
	return s.SetAll(channelID, map[string]string{key: value})
}

// SetAll seals and atomically stores multiple secret key/value pairs for channelID.
func (s *SecretStore) SetAll(channelID string, secrets map[string]string) error {
	if !s.Available() {
		return ErrKeystoreUnavailable
	}
	cid, err := normalizeChannelKey(channelID)
	if err != nil {
		return err
	}
	if len(secrets) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, file, err := s.readFile()
	if err != nil {
		return err
	}
	slot := file.channels[cid]
	if slot == nil {
		slot = make(map[string]string, len(secrets))
		file.channels[cid] = slot
	}
	for rawKey, val := range secrets {
		k := strings.TrimSpace(rawKey)
		if k == "" {
			return fmt.Errorf("%w: empty secret key", ErrInvalidManifest)
		}
		sealed, serr := s.sealEnvelope(cid, k, val)
		if serr != nil {
			return serr
		}
		slot[k] = sealed
	}
	return s.publishFile(raw, file)
}

// Get unseals and verifies a single secret bound to (channelID, key).
func (s *SecretStore) Get(channelID, key string) (string, error) {
	if !s.Available() {
		return "", ErrKeystoreUnavailable
	}
	cid, err := normalizeChannelKey(channelID)
	if err != nil {
		return "", err
	}
	k := strings.TrimSpace(key)
	if k == "" {
		return "", os.ErrNotExist
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	_, file, err := s.readFile()
	if err != nil {
		return "", err
	}
	slot := file.channels[cid]
	if slot == nil {
		return "", os.ErrNotExist
	}
	env, ok := slot[k]
	if !ok {
		return "", os.ErrNotExist
	}
	return s.openEnvelope(cid, k, env)
}

// GetChannelSecrets unseals and verifies all stored secrets for channelID.
func (s *SecretStore) GetChannelSecrets(channelID string) (map[string]string, error) {
	if !s.Available() {
		return nil, ErrKeystoreUnavailable
	}
	cid, err := normalizeChannelKey(channelID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	_, file, err := s.readFile()
	if err != nil {
		return nil, err
	}
	slot := file.channels[cid]
	if len(slot) == 0 {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(slot))
	for k, env := range slot {
		val, oerr := s.openEnvelope(cid, k, env)
		if oerr != nil {
			return nil, oerr
		}
		out[k] = val
	}
	return out, nil
}

// HasKeys returns the sorted secret key names present for channelID without unsealing values.
func (s *SecretStore) HasKeys(channelID string) ([]string, error) {
	cid, err := normalizeChannelKey(channelID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	_, file, err := s.readFile()
	if err != nil {
		return nil, err
	}
	slot := file.channels[cid]
	if len(slot) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(slot))
	for k := range slot {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// Delete removes one secret key from channelID atomically.
func (s *SecretStore) Delete(channelID, key string) error {
	cid, err := normalizeChannelKey(channelID)
	if err != nil {
		return err
	}
	k := strings.TrimSpace(key)
	if k == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, file, err := s.readFile()
	if err != nil {
		return err
	}
	slot := file.channels[cid]
	if _, ok := slot[k]; !ok {
		return nil
	}
	delete(slot, k)
	if len(slot) == 0 {
		delete(file.channels, cid)
	}
	return s.publishFile(raw, file)
}

// DeleteChannel removes all stored secrets for channelID atomically.
func (s *SecretStore) DeleteChannel(channelID string) error {
	cid, err := normalizeChannelKey(channelID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, file, err := s.readFile()
	if err != nil {
		return err
	}
	if _, ok := file.channels[cid]; !ok {
		return nil
	}
	delete(file.channels, cid)
	return s.publishFile(raw, file)
}

func (s *SecretStore) sealEnvelope(channelID, key, value string) (string, error) {
	if !s.Available() {
		return "", ErrKeystoreUnavailable
	}
	payload, err := json.Marshal(sealedSecretEnvelope{
		ChannelID: channelID,
		Key:       key,
		Value:     value,
	})
	if err != nil {
		return "", err
	}
	ciphertext, err := s.sealer.Seal(payload)
	clear(payload)
	if err != nil {
		return "", err
	}
	return "sealed:" + base64.StdEncoding.EncodeToString(ciphertext), nil
}

func (s *SecretStore) openEnvelope(channelID, key, envelope string) (string, error) {
	prefix, body, ok := strings.Cut(envelope, ":")
	if !ok {
		return "", ErrSecretUnreadable
	}
	switch prefix {
	case "sealed":
		if !s.Available() {
			return "", ErrKeystoreUnavailable
		}
		raw, err := base64.StdEncoding.DecodeString(body)
		if err != nil {
			return "", ErrSecretUnreadable
		}
		plain, err := s.sealer.Unseal(raw)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrSecretUnreadable, err)
		}
		defer clear(plain)
		var opened sealedSecretEnvelope
		if err := json.Unmarshal(plain, &opened); err != nil {
			return "", ErrSecretUnreadable
		}
		if opened.ChannelID != channelID || opened.Key != key {
			return "", fmt.Errorf("%w: channel_id or key mismatch", ErrSecretTampered)
		}
		return opened.Value, nil
	case "plain":
		if s.Available() {
			return "", ErrUnsealedNotAllowed
		}
		return "", ErrKeystoreUnavailable
	default:
		return "", ErrSecretUnreadable
	}
}

func (s *SecretStore) readFile() ([]byte, *storedSecretsFile, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, &storedSecretsFile{
			channels: make(map[string]map[string]string),
			unparsed: make(map[string]any),
		}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var doc struct {
		Version  int            `json:"version"`
		Channels map[string]any `json:"channels"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Version != 1 || doc.Channels == nil {
		return nil, nil, ErrSecretUnreadable
	}
	out := &storedSecretsFile{
		channels: make(map[string]map[string]string, len(doc.Channels)),
		unparsed: make(map[string]any),
	}
	for cid, rawSlot := range doc.Channels {
		m, ok := rawSlot.(map[string]any)
		if !ok {
			out.unparsed[cid] = rawSlot
			continue
		}
		slot := make(map[string]string, len(m))
		for k, v := range m {
			str, ok := v.(string)
			if !ok {
				return nil, nil, ErrSecretUnreadable
			}
			slot[k] = str
		}
		out.channels[cid] = slot
	}
	return raw, out, nil
}

func (s *SecretStore) publishFile(expectedRaw []byte, file *storedSecretsFile) error {
	if len(file.channels) == 0 && len(file.unparsed) == 0 {
		if err := verifyExpectedSecretRaw(s.path, expectedRaw); err != nil {
			return err
		}
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	payload := make(map[string]any, len(file.channels)+len(file.unparsed))
	for k, v := range file.unparsed {
		payload[k] = v
	}
	for cid, slot := range file.channels {
		if len(slot) > 0 {
			payload[cid] = slot
		}
	}
	serialized, err := json.MarshalIndent(map[string]any{
		"version":  1,
		"channels": payload,
	}, "", "  ")
	if err != nil {
		return err
	}
	serialized = append(serialized, '\n')
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	if err := verifyExpectedSecretRaw(s.path, expectedRaw); err != nil {
		return err
	}
	return writeAtomicSecretFile(s.path, serialized)
}

func verifyExpectedSecretRaw(path string, expectedRaw []byte) error {
	cur, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if (expectedRaw == nil && err == nil) || (expectedRaw != nil && string(cur) != string(expectedRaw)) {
		return ErrSecretRaced
	}
	return nil
}

func writeAtomicSecretFile(path string, content []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".chan-secret-*.tmp")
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
	if err := pathguard.RenameAtomic(tmpPath, path); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(path, 0o600)
	}
	ok = true
	return nil
}

func normalizeChannelKey(channelID string) (string, error) {
	cid := strings.ToLower(strings.TrimSpace(channelID))
	if !isValidSlug(cid) {
		return "", fmt.Errorf("%w: invalid channel id %q", ErrInvalidManifest, channelID)
	}
	return cid, nil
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
		return nil, ErrSecretUnreadable
	}
	return gcm.Open(nil, ciphertext[:ns], ciphertext[ns:], nil)
}

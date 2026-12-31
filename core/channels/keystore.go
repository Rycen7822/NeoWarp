package channels

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/platform/keystore"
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
type Sealer = keystore.Sealer

// DefaultSealer returns the OS-backed credential sealer for channel secrets.
func DefaultSealer() Sealer {
	return keystore.NewOSSealer(keystore.Config{
		DarwinService:  "com.neowarp.channels",
		LinuxService:   "neowarp-channels",
		LinuxLabel:     "NeoWarp Channels Key",
		Account:        "seal-key-v1",
		ErrUnavailable: ErrKeystoreUnavailable,
		ErrUnreadable:  ErrSecretUnreadable,
	})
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
	return slices.Sorted(maps.Keys(slot)), nil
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
	return pathguard.WriteFileAtomic(path, content, 0o600)
}

func normalizeChannelKey(channelID string) (string, error) {
	cid := strings.ToLower(strings.TrimSpace(channelID))
	if !isValidSlug(cid) {
		return "", fmt.Errorf("%w: invalid channel id %q", ErrInvalidManifest, channelID)
	}
	return cid, nil
}

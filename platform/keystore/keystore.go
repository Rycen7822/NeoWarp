package keystore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
)

var (
	ErrUnavailable = errors.New("keystore: OS credential keystore unavailable")
	ErrUnreadable  = errors.New("keystore: sealed payload is unreadable")
)

// Sealer encrypts and decrypts opaque secret payloads using OS-backed secure storage.
type Sealer interface {
	Available() bool
	Seal(plain []byte) ([]byte, error)
	Unseal(ciphertext []byte) ([]byte, error)
}

// Config identifies the OS keystore slot and optional domain error sentinels for a Sealer.
type Config struct {
	DarwinService  string
	LinuxService   string
	LinuxLabel     string
	Account        string
	ErrUnavailable error
	ErrUnreadable  error
}

func (c Config) unavailableErr() error {
	if c.ErrUnavailable != nil {
		return c.ErrUnavailable
	}
	return ErrUnavailable
}

func (c Config) unreadableErr() error {
	if c.ErrUnreadable != nil {
		return c.ErrUnreadable
	}
	return ErrUnreadable
}

// IsDarwinKeychainNotFound reports whether err represents a macOS Keychain item-not-found error.
func IsDarwinKeychainNotFound(err error) bool {
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 44 {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "could not be found") || strings.Contains(msg, "not be found")
}

// NewAESGCMSealer wraps a lazy 32-byte master key loader with AES-256-GCM sealing.
func NewAESGCMSealer(loadKey func() ([]byte, error), errUnavailable, errUnreadable error) Sealer {
	if errUnavailable == nil {
		errUnavailable = ErrUnavailable
	}
	if errUnreadable == nil {
		errUnreadable = ErrUnreadable
	}
	return &aesGCMSealer{
		loadKey:        loadKey,
		errUnavailable: errUnavailable,
		errUnreadable:  errUnreadable,
	}
}

type aesGCMSealer struct {
	mu             sync.Mutex
	loadKey        func() ([]byte, error)
	errUnavailable error
	errUnreadable  error
	aead           cipher.AEAD
}

func (a *aesGCMSealer) ensureAEAD() (cipher.AEAD, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.aead != nil {
		return a.aead, nil
	}
	key, err := a.loadKey()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", a.errUnavailable, err)
	}
	if len(key) != 32 {
		return nil, a.errUnavailable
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
		return nil, a.errUnreadable
	}
	return gcm.Open(nil, ciphertext[:ns], ciphertext[ns:], nil)
}

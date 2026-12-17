//go:build darwin

package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const (
	darwinKeychainService = "com.neowarp.bot-tools"
	darwinKeychainAccount = "seal-key-v1"
	darwinKeychainTimeout = 3 * time.Second
)

// DefaultSealer returns a macOS Keychain-backed AES-256-GCM sealer using
// the system security CLI with a hard 3-second timeout and exit-44 classification.
func DefaultSealer() Sealer {
	return newAESGCMSealer(loadOrCreateDarwinKey)
}

// IsKeychainNotFoundError reports whether err represents macOS Keychain
// item-not-found (exit code 44 or "could not be found").
func IsKeychainNotFoundError(err error) bool {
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

func loadOrCreateDarwinKey() ([]byte, error) {
	encoded, err := runDarwinSecurity("find-generic-password", "-s", darwinKeychainService, "-a", darwinKeychainAccount, "-w")
	if err == nil {
		key, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if decErr == nil && len(key) == 32 {
			return key, nil
		}
		return nil, errors.New("invalid keychain master key payload")
	}
	if !IsKeychainNotFoundError(err) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	secret := base64.StdEncoding.EncodeToString(key)
	_, addErr := runDarwinSecurity("add-generic-password", "-U", "-s", darwinKeychainService, "-a", darwinKeychainAccount, "-w", secret)
	if addErr != nil {
		return nil, addErr
	}
	return key, nil
}

func runDarwinSecurity(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), darwinKeychainTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "security", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

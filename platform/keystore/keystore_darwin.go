//go:build darwin

package keystore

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

const darwinKeychainTimeout = 3 * time.Second

// NewOSSealer returns a macOS Keychain-backed AES-256-GCM sealer piping secrets via stdin.
func NewOSSealer(cfg Config) Sealer {
	service := cfg.DarwinService
	account := cfg.Account
	return NewAESGCMSealer(func() ([]byte, error) {
		return loadOrCreateDarwinKey(service, account)
	}, cfg.unavailableErr(), cfg.unreadableErr())
}

func loadOrCreateDarwinKey(service, account string) ([]byte, error) {
	encoded, err := runDarwinSecurity("", "find-generic-password", "-s", service, "-a", account, "-w")
	if err == nil {
		key, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if decErr == nil && len(key) == 32 {
			return key, nil
		}
		return nil, errors.New("invalid keychain master key payload")
	}
	if !IsDarwinKeychainNotFound(err) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	secret := base64.StdEncoding.EncodeToString(key)
	stdinCmd := fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n", service, account, secret)
	if _, addErr := runDarwinSecurity(stdinCmd, "-i"); addErr != nil {
		return nil, addErr
	}
	return key, nil
}

func runDarwinSecurity(stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), darwinKeychainTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "security", args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

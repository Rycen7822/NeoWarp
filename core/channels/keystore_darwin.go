//go:build darwin

package channels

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
	darwinKeychainService = "com.neowarp.channels"
	darwinKeychainAccount = "seal-key-v1"
	darwinKeychainTimeout = 3 * time.Second
)

// DefaultSealer returns a macOS Keychain-backed AES-256-GCM sealer.
func DefaultSealer() Sealer {
	return newAESGCMSealer(loadOrCreateDarwinKey)
}

func isDarwinKeychainNotFound(err error) bool {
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
	if !isDarwinKeychainNotFound(err) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	secret := base64.StdEncoding.EncodeToString(key)
	stdinCmd := fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n",
		darwinKeychainService, darwinKeychainAccount, secret)
	if _, addErr := runDarwinSecurityStdin(stdinCmd, "-i"); addErr != nil {
		return nil, addErr
	}
	return key, nil
}

func runDarwinSecurity(args ...string) (string, error) {
	return runDarwinSecurityStdin("", args...)
}

func runDarwinSecurityStdin(stdin string, args ...string) (string, error) {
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

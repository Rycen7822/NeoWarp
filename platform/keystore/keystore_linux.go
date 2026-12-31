//go:build linux

package keystore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

const linuxSecretTimeout = 3 * time.Second

// NewOSSealer returns a Linux Secret Service-backed AES-256-GCM sealer.
func NewOSSealer(cfg Config) Sealer {
	service := cfg.LinuxService
	account := cfg.Account
	label := cfg.LinuxLabel
	return NewAESGCMSealer(func() ([]byte, error) {
		return loadOrCreateLinuxKey(service, account, label)
	}, cfg.unavailableErr(), cfg.unreadableErr())
}

func loadOrCreateLinuxKey(service, account, label string) ([]byte, error) {
	if strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) == "" {
		return nil, errors.New("DBUS_SESSION_BUS_ADDRESS not set")
	}
	bin, err := exec.LookPath("secret-tool")
	if err != nil {
		return nil, err
	}
	encoded, stderr, err := runLinuxSecretTool(bin, "", "lookup", "service", service, "account", account)
	if err == nil && strings.TrimSpace(encoded) != "" {
		key, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if decErr == nil && len(key) == 32 {
			return key, nil
		}
		return nil, errors.New("invalid secret service master key")
	}
	if err != nil && strings.TrimSpace(stderr) != "" {
		return nil, errors.New(strings.TrimSpace(stderr))
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	secret := base64.StdEncoding.EncodeToString(key) + "\n"
	_, _, storeErr := runLinuxSecretTool(
		bin,
		secret,
		"store",
		"--label="+label,
		"service", service,
		"account", account,
	)
	if storeErr != nil {
		return nil, storeErr
	}
	return key, nil
}

func runLinuxSecretTool(bin, stdin string, args ...string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), linuxSecretTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), stderr.String(), errors.New(strings.TrimSpace(stderr.String()) + " " + err.Error())
	}
	return stdout.String(), stderr.String(), nil
}

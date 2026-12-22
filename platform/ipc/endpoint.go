package ipc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	pipePrefix           = `\\.\pipe\neowarp-ade-`
	mutexPrefix          = `Local\NeoWarpADE_Daemon_`
	uiWakeEventPrefix    = `Local\NeoWarpADE_UIWake_`
	maxUnixSocketPathLen = 72
)

var (
	ErrInstanceAlreadyRunning = errors.New("ipc: another neowarpd instance is already running for this data directory")
	ErrInvalidEndpoint        = errors.New("ipc: invalid endpoint")
	ErrClientClosed           = errors.New("ipc: client closed")
)

type TransportKind string

const (
	TransportNamedPipe  TransportKind = "named_pipe"
	TransportUnixSocket TransportKind = "unix"
	TransportStdio      TransportKind = "stdio"
)

type Endpoint struct {
	Kind    TransportKind
	Address string
}

type Listener interface {
	net.Listener
	Endpoint() Endpoint
}

// InstanceLock enforces single-instance ownership of a data directory to prevent split-brain writers.
type InstanceLock interface {
	Release() error
	Name() string
}

func resolveCleanDataDir(dataDir string) (string, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty data directory", ErrInvalidEndpoint)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("ipc: resolve data directory: %w", err)
	}
	return filepath.Clean(abs), nil
}

// DataDirHash computes a deterministic 16-hex-char identifier for dataDir.
func DataDirHash(dataDir string) (string, error) {
	clean, err := resolveCleanDataDir(dataDir)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		clean = strings.ToLower(clean)
	}
	sum := sha256.Sum256([]byte(clean))
	return hex.EncodeToString(sum[:8]), nil
}

func DefaultPipeName(dataDir string) (string, error) {
	h, err := DataDirHash(dataDir)
	if err != nil {
		return "", err
	}
	return pipePrefix + h, nil
}

func DefaultMutexName(dataDir string) (string, error) {
	h, err := DataDirHash(dataDir)
	if err != nil {
		return "", err
	}
	return mutexPrefix + h, nil
}

// DefaultUIWakeEventName returns the per-user Windows Named Event name for zero-poll UI wake.
func DefaultUIWakeEventName(dataDir string) (string, error) {
	h, err := DataDirHash(dataDir)
	if err != nil {
		return "", err
	}
	return uiWakeEventPrefix + h, nil
}

func resolveUnixSocketPath(absDataDir string, uid int) (string, error) {
	return resolveUnixNamedSocketPath(absDataDir, uid, "neowarpd.sock", "d.sock")
}

func resolveUnixWakeSocketPath(absDataDir string, uid int) (string, error) {
	return resolveUnixNamedSocketPath(absDataDir, uid, "ui-wake.sock", "w.sock")
}

func resolveUnixNamedSocketPath(absDataDir string, uid int, longName, shortName string) (string, error) {
	trimmed := strings.TrimSpace(absDataDir)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty data directory", ErrInvalidEndpoint)
	}
	clean := path.Clean(strings.ReplaceAll(trimmed, `\`, "/"))
	candidate := path.Join(clean, "run", longName)
	if len(candidate) <= maxUnixSocketPathLen {
		return candidate, nil
	}
	if uid < 0 {
		uid = 0
	}
	sum := sha256.Sum256([]byte(clean))
	hashHex := hex.EncodeToString(sum[:8])
	return fmt.Sprintf("/tmp/nw-%d-%s/%s", uid, hashHex, shortName), nil
}

// DefaultSocketPath returns a 0700-dir Unix socket path for dataDir, falling back
// to a short 0700 /tmp dir when <dataDir>/run/neowarpd.sock exceeds 72 bytes.
func DefaultSocketPath(dataDir string) (string, error) {
	clean, err := resolveCleanDataDir(dataDir)
	if err != nil {
		return "", err
	}
	return resolveUnixSocketPath(clean, os.Getuid())
}

// DefaultUIWakeSocketPath returns the 0600 Unix domain socket path for zero-poll UI wake.
func DefaultUIWakeSocketPath(dataDir string) (string, error) {
	clean, err := resolveCleanDataDir(dataDir)
	if err != nil {
		return "", err
	}
	return resolveUnixWakeSocketPath(clean, os.Getuid())
}

func DefaultLockPath(dataDir string) (string, error) {
	clean, err := resolveCleanDataDir(dataDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(clean, "run", "neowarpd.lock"), nil
}

func DefaultEndpoint(dataDir string) (Endpoint, error) {
	if runtime.GOOS == "windows" {
		pipe, err := DefaultPipeName(dataDir)
		if err != nil {
			return Endpoint{}, err
		}
		return Endpoint{Kind: TransportNamedPipe, Address: pipe}, nil
	}
	sock, err := DefaultSocketPath(dataDir)
	if err != nil {
		return Endpoint{}, err
	}
	return Endpoint{Kind: TransportUnixSocket, Address: sock}, nil
}

type localAddr struct {
	network string
	address string
}

func (a localAddr) Network() string { return a.network }
func (a localAddr) String() string  { return a.address }

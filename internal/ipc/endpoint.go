package ipc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	pipePrefix  = `\\.\pipe\neowarp-ade-`
	mutexPrefix = `Local\NeoWarpADE_Daemon_`
)

// Sentinel errors returned by IPC listeners, dialers, and instance locks.
var (
	ErrInstanceAlreadyRunning = errors.New("ipc: another neowarpd instance is already running for this data directory")
	ErrInvalidEndpoint        = errors.New("ipc: invalid endpoint")
	ErrClientClosed           = errors.New("ipc: client closed")
)

// TransportKind identifies a supported local IPC transport.
type TransportKind string

const (
	TransportNamedPipe  TransportKind = "named_pipe"
	TransportUnixSocket TransportKind = "unix"
	TransportStdio      TransportKind = "stdio"
)

// Endpoint describes a local IPC address.
type Endpoint struct {
	Kind    TransportKind
	Address string
}

// Listener extends net.Listener with transport metadata.
type Listener interface {
	net.Listener
	Endpoint() Endpoint
}

// InstanceLock enforces single-instance ownership of a neowarpd data directory
// to prevent split-brain database writers (ADE §7.1, §11.2).
type InstanceLock interface {
	Release() error
	Name() string
}

// DataDirHash computes a deterministic 16-hex-char identifier for dataDir.
func DataDirHash(dataDir string) (string, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty data directory", ErrInvalidEndpoint)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("ipc: resolve data directory: %w", err)
	}
	clean := filepath.Clean(abs)
	if runtime.GOOS == "windows" {
		clean = strings.ToLower(clean)
	}
	sum := sha256.Sum256([]byte(clean))
	return hex.EncodeToString(sum[:8]), nil
}

// DefaultPipeName returns the per-data-dir Windows Named Pipe path.
func DefaultPipeName(dataDir string) (string, error) {
	h, err := DataDirHash(dataDir)
	if err != nil {
		return "", err
	}
	return pipePrefix + h, nil
}

// DefaultMutexName returns the per-user Windows Named Mutex name for dataDir.
func DefaultMutexName(dataDir string) (string, error) {
	h, err := DataDirHash(dataDir)
	if err != nil {
		return "", err
	}
	return mutexPrefix + h, nil
}

// DefaultSocketPath returns the Unix domain socket path inside a 0700 subdir.
func DefaultSocketPath(dataDir string) (string, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty data directory", ErrInvalidEndpoint)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("ipc: resolve data directory: %w", err)
	}
	return filepath.Join(abs, "run", "neowarpd.sock"), nil
}

// DefaultLockPath returns the Unix flock file path inside the 0700 run subdir.
func DefaultLockPath(dataDir string) (string, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty data directory", ErrInvalidEndpoint)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("ipc: resolve data directory: %w", err)
	}
	return filepath.Join(abs, "run", "neowarpd.lock"), nil
}

// DefaultEndpoint returns the platform-native local IPC endpoint for dataDir.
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

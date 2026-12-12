//go:build !windows

package ipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var unixTmpSeq atomic.Uint64

type unixInstanceLock struct {
	mu   sync.Mutex
	file *os.File
	path string
}

// CheckSecurityDescriptor reports the Unix directory permission policy.
func CheckSecurityDescriptor() (string, error) {
	return "unix:dir=0700,socket=0600", nil
}

// AcquireInstanceLock acquires an exclusive non-blocking flock under a 0700
// subdirectory of dataDir to prevent split-brain daemons on Unix hosts.
func AcquireInstanceLock(dataDir string) (InstanceLock, error) {
	lockPath, err := DefaultLockPath(dataDir)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(lockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ipc: mkdir %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ipc: chmod 0700 %s: %w", dir, err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("ipc: open lock %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrInstanceAlreadyRunning
		}
		return nil, fmt.Errorf("ipc: flock %s: %w", lockPath, err)
	}
	return &unixInstanceLock{file: f, path: lockPath}, nil
}

func (l *unixInstanceLock) Name() string { return l.path }

func (l *unixInstanceLock) Release() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	err := l.file.Close()
	l.file = nil
	return err
}

type unixListener struct {
	net.Listener
	path   string
	closed sync.Once
}

func (l *unixListener) Endpoint() Endpoint {
	return Endpoint{Kind: TransportUnixSocket, Address: l.path}
}

func (l *unixListener) Close() error {
	var err error
	l.closed.Do(func() {
		err = l.Listener.Close()
		_ = os.Remove(l.path)
	})
	return err
}

// Listen creates a local Unix domain socket inside a 0700 directory using
// atomic bind-and-rename so no partial socket inode is exposed.
func Listen(ep Endpoint) (Listener, error) {
	if ep.Kind == "" {
		ep.Kind = TransportUnixSocket
	}
	if ep.Kind != TransportUnixSocket || ep.Address == "" {
		return nil, fmt.Errorf("%w: unix host requires unix socket address", ErrInvalidEndpoint)
	}
	return ListenUnix(ep.Address)
}

// ListenUnix binds a Unix domain socket at socketPath inside a 0700 directory
// using a temporary socket inode atomically renamed into place.
func ListenUnix(socketPath string) (Listener, error) {
	abs, err := filepath.Abs(socketPath)
	if err != nil {
		return nil, fmt.Errorf("ipc: abs socket path: %w", err)
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ipc: mkdir %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ipc: chmod 0700 %s: %w", dir, err)
	}

	// Reject binding over an actively listening socket.
	if probe, err := net.DialTimeout("unix", abs, 200*time.Millisecond); err == nil {
		_ = probe.Close()
		return nil, ErrInstanceAlreadyRunning
	}

	tmpPath := fmt.Sprintf("%s.%d.%d.tmp", abs, os.Getpid(), unixTmpSeq.Add(1))
	_ = os.Remove(tmpPath)

	ln, err := net.Listen("unix", tmpPath)
	if err != nil {
		return nil, fmt.Errorf("ipc: listen unix %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("ipc: chmod socket 0600: %w", err)
	}
	if err := os.Rename(tmpPath, abs); err != nil {
		_ = ln.Close()
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("ipc: atomic bind rename: %w", err)
	}
	if uln, ok := ln.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false)
	}
	return &unixListener{Listener: ln, path: abs}, nil
}

// Dial connects a JSON-RPC 2.0 client to a local Unix domain socket.
func Dial(ctx context.Context, ep Endpoint, cfg ClientConfig) (*Client, error) {
	if ep.Kind == "" {
		ep.Kind = TransportUnixSocket
	}
	if ep.Kind != TransportUnixSocket || ep.Address == "" {
		return nil, fmt.Errorf("%w: unix host requires unix socket address", ErrInvalidEndpoint)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", ep.Address)
	if err != nil {
		return nil, err
	}
	return NewClient(conn, cfg), nil
}

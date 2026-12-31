//go:build !windows

package ipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var unixTmpSeq atomic.Uint64

func isShortTmpSocketDir(dir string) bool {
	return filepath.Dir(dir) == "/tmp" && strings.HasPrefix(filepath.Base(dir), "nw-")
}

func checkUnixSocketDirOwnerAndType(dir string) (os.FileInfo, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("ipc: lstat %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("ipc: insecure socket dir %s: symlink rejected", dir)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("ipc: insecure socket dir %s: not a directory", dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("ipc: stat metadata unavailable for %s", dir)
	}
	if want := os.Getuid(); int(st.Uid) != want {
		return nil, fmt.Errorf("ipc: insecure socket dir %s: owned by uid %d, want %d", dir, st.Uid, want)
	}
	return info, nil
}

func verifySecureUnixSocketDir(dir string) error {
	info, err := checkUnixSocketDirOwnerAndType(dir)
	if err != nil {
		return err
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("ipc: insecure socket dir %s: mode %04o, want 0700", dir, perm)
	}
	return nil
}

func ensureSecureUnixSocketDir(dir string) error {
	parent := filepath.Dir(dir)
	if parent != "" && parent != dir {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return fmt.Errorf("ipc: mkdir parent %s: %w", parent, err)
		}
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("ipc: mkdir %s: %w", dir, err)
	}
	info, err := checkUnixSocketDirOwnerAndType(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("ipc: chmod 0700 %s: %w", dir, err)
		}
	}
	return verifySecureUnixSocketDir(dir)
}

type unixInstanceLock struct {
	mu   sync.Mutex
	file *os.File
	path string
}

func CheckSecurityDescriptor() (string, error) {
	return "unix:dir=0700,socket=0600", nil
}

// AcquireInstanceLock takes an exclusive non-blocking flock inside a 0700 run subdir.
func AcquireInstanceLock(dataDir string) (InstanceLock, error) {
	lockPath, err := DefaultLockPath(dataDir)
	if err != nil {
		return nil, err
	}
	return acquireUnixLockPath(lockPath)
}

func AcquireNamedInstanceLock(dataDir, role string) (InstanceLock, error) {
	lockPath, err := NamedLockPath(dataDir, role)
	if err != nil {
		return nil, err
	}
	return acquireUnixLockPath(lockPath)
}

func acquireUnixLockPath(lockPath string) (InstanceLock, error) {
	dir := filepath.Dir(lockPath)
	if err := ensureSecureUnixSocketDir(dir); err != nil {
		return nil, err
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
	path       string
	cleanupDir string
	sockInfo   os.FileInfo
	closed     sync.Once
}

func (l *unixListener) Endpoint() Endpoint {
	return Endpoint{Kind: TransportUnixSocket, Address: l.path}
}

func (l *unixListener) Close() error {
	var err error
	l.closed.Do(func() {
		if l.sockInfo == nil {
			_ = os.Remove(l.path)
		} else if cur, serr := os.Lstat(l.path); serr == nil && os.SameFile(cur, l.sockInfo) {
			_ = os.Remove(l.path)
		}
		if l.cleanupDir != "" {
			_ = os.Remove(l.cleanupDir)
		}
		err = l.Listener.Close()
	})
	return err
}

func Listen(ep Endpoint) (Listener, error) {
	if ep.Kind == "" {
		ep.Kind = TransportUnixSocket
	}
	if ep.Kind != TransportUnixSocket || ep.Address == "" {
		return nil, fmt.Errorf("%w: unix host requires unix socket address", ErrInvalidEndpoint)
	}
	return ListenUnix(ep.Address)
}

// ListenUnix binds inside a 0700 dir via a temporary socket atomically renamed into place.
func ListenUnix(socketPath string) (Listener, error) {
	abs, err := filepath.Abs(socketPath)
	if err != nil {
		return nil, fmt.Errorf("ipc: abs socket path: %w", err)
	}
	dir := filepath.Dir(abs)
	if err := ensureSecureUnixSocketDir(dir); err != nil {
		return nil, err
	}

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
	sockInfo, _ := os.Lstat(tmpPath)
	if err := os.Rename(tmpPath, abs); err != nil {
		_ = ln.Close()
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("ipc: atomic bind rename: %w", err)
	}
	if uln, ok := ln.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false)
	}
	cleanupDir := ""
	if isShortTmpSocketDir(dir) {
		cleanupDir = dir
	}
	return &unixListener{Listener: ln, path: abs, cleanupDir: cleanupDir, sockInfo: sockInfo}, nil
}

func Dial(ctx context.Context, ep Endpoint, cfg ClientConfig) (*Client, error) {
	if ep.Kind == "" {
		ep.Kind = TransportUnixSocket
	}
	if ep.Kind != TransportUnixSocket || ep.Address == "" {
		return nil, fmt.Errorf("%w: unix host requires unix socket address", ErrInvalidEndpoint)
	}
	abs, err := filepath.Abs(ep.Address)
	if err != nil {
		return nil, fmt.Errorf("ipc: abs socket path: %w", err)
	}
	if err := verifySecureUnixSocketDir(filepath.Dir(abs)); err != nil {
		return nil, err
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", abs)
	if err != nil {
		return nil, err
	}
	return NewClient(conn, cfg), nil
}

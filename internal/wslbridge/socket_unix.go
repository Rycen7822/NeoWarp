//go:build !windows

package wslbridge

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

type unixSocketListener struct {
	net.Listener
	path      string
	closeOnce sync.Once
}

func (l *unixSocketListener) Close() error {
	var err error
	l.closeOnce.Do(func() {
		err = l.Listener.Close()
		_ = os.Remove(l.path)
	})
	return err
}

func listenUnixSocket(socketPath string) (net.Listener, error) {
	dir := filepath.Dir(socketPath)
	if err := ensureSecureSocketDir(dir); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("wslbridge: refuse removing non-socket path %s", socketPath)
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, fmt.Errorf("wslbridge: remove stale socket %s: %w", socketPath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("wslbridge: lstat socket %s: %w", socketPath, err)
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("wslbridge: listen unix %s: %w", socketPath, err)
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("wslbridge: chmod 0600 %s: %w", socketPath, err)
	}
	return &unixSocketListener{Listener: ln, path: socketPath}, nil
}

func ensureSecureSocketDir(dir string) error {
	parent := filepath.Dir(dir)
	if parent != "" && parent != dir {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return fmt.Errorf("wslbridge: mkdir parent %s: %w", parent, err)
		}
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("wslbridge: mkdir %s: %w", dir, err)
	}
	info, err := checkSecureSocketDir(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("wslbridge: chmod 0700 %s: %w", dir, err)
		}
		info, err = checkSecureSocketDir(dir)
		if err != nil {
			return err
		}
		if info.Mode().Perm() != 0o700 {
			return fmt.Errorf("wslbridge: insecure socket dir %s: mode %04o", dir, info.Mode().Perm())
		}
	}
	return nil
}

func checkSecureSocketDir(dir string) (os.FileInfo, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("wslbridge: lstat %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("wslbridge: insecure socket dir %s: symlink rejected", dir)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("wslbridge: insecure socket dir %s: not a directory", dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("wslbridge: stat metadata unavailable for %s", dir)
	}
	if want := os.Getuid(); int(st.Uid) != want {
		return nil, fmt.Errorf("wslbridge: insecure socket dir %s: uid %d != %d", dir, st.Uid, want)
	}
	return info, nil
}

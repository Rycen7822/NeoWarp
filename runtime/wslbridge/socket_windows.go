//go:build windows

package wslbridge

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
)

type windowsUnixListener struct {
	net.Listener
	path      string
	closeOnce sync.Once
}

func (l *windowsUnixListener) Close() error {
	var err error
	l.closeOnce.Do(func() {
		err = l.Listener.Close()
		_ = os.Remove(l.path)
	})
	return err
}

func listenUnixSocket(socketPath string) (net.Listener, error) {
	dir := filepath.Dir(socketPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("wslbridge: mkdir %s: %w", dir, err)
	}
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("wslbridge: remove stale socket %s: %w", socketPath, err)
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("wslbridge: listen unix %s: %w", socketPath, err)
	}
	return &windowsUnixListener{Listener: ln, path: socketPath}, nil
}

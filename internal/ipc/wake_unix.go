//go:build !windows

package ipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

type uiWakeListener struct {
	ln   Listener
	path string
}

func openUIWake(dataDir string) (*uiWakeListener, error) {
	sockPath, err := DefaultUIWakeSocketPath(dataDir)
	if err != nil {
		return nil, err
	}
	ln, err := ListenUnix(sockPath)
	if err != nil {
		return nil, err
	}
	return &uiWakeListener{ln: ln, path: sockPath}, nil
}

func (w *uiWakeListener) wait(ctx context.Context, onWake func()) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil
	}
	done := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = w.ln.Close()
		case <-done:
		}
	}()
	defer func() {
		close(done)
		_ = w.ln.Close()
		<-watchDone
	}()

	for {
		conn, err := w.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("ipc: accept ui wake %s: %w", w.path, err)
		}
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil
		}
		if onWake != nil {
			onWake()
		}
	}
}

func (w *uiWakeListener) close() error {
	return w.ln.Close()
}

// SignalUIWake connects to and immediately closes the 0600 Unix domain wake
// socket for dataDir so an attached desktop UI wakes without polling. When no
// waiter is listening, SignalUIWake returns nil.
func SignalUIWake(dataDir string) error {
	sockPath, err := DefaultUIWakeSocketPath(dataDir)
	if err != nil {
		return err
	}
	dir := filepath.Dir(sockPath)
	if _, statErr := os.Lstat(dir); errors.Is(statErr, os.ErrNotExist) {
		return nil
	}
	if err := verifySecureUnixSocketDir(dir); err != nil {
		return err
	}
	conn, err := net.DialTimeout("unix", sockPath, 500*time.Millisecond)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return nil
		}
		return fmt.Errorf("ipc: signal ui wake %s: %w", sockPath, err)
	}
	_ = conn.Close()
	return nil
}

// WaitUIWake listens without polling on a 0600 Unix domain wake socket for
// dataDir, invoking onWake whenever a peer connects until ctx is cancelled.
func WaitUIWake(ctx context.Context, dataDir string, onWake func()) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := DefaultUIWakeSocketPath(dataDir); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	w, err := openUIWake(dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = w.close() }()
	return w.wait(ctx, onWake)
}

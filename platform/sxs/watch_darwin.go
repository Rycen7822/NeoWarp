//go:build darwin

package sxs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// WatchUpdateDir emits notifications when files inside appRoot change until ctx is canceled.
func WatchUpdateDir(ctx context.Context, appRoot string) (<-chan struct{}, error) {
	trimmed := strings.TrimSpace(appRoot)
	if trimmed == "" {
		return nil, fmt.Errorf("watch update dir: empty app root")
	}
	absRoot, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("watch update dir: %w", err)
	}
	kq, err := syscall.Kqueue()
	if err != nil {
		return nil, fmt.Errorf("kqueue: %w", err)
	}
	dirFD, err := syscall.Open(absRoot, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		_ = syscall.Close(kq)
		return nil, fmt.Errorf("open(%s): %w", absRoot, err)
	}
	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		_ = syscall.Close(dirFD)
		_ = syscall.Close(kq)
		return nil, fmt.Errorf("pipe: %w", err)
	}
	changes := []syscall.Kevent_t{
		{
			Ident:  uint64(dirFD),
			Filter: syscall.EVFILT_VNODE,
			Flags:  syscall.EV_ADD | syscall.EV_CLEAR,
			Fflags: syscall.NOTE_WRITE | syscall.NOTE_RENAME | syscall.NOTE_ATTRIB | syscall.NOTE_EXTEND,
		},
		{
			Ident:  uint64(pipeR.Fd()),
			Filter: syscall.EVFILT_READ,
			Flags:  syscall.EV_ADD | syscall.EV_CLEAR,
		},
	}
	if _, err := syscall.Kevent(kq, changes, nil, nil); err != nil {
		_ = pipeR.Close()
		_ = pipeW.Close()
		_ = syscall.Close(dirFD)
		_ = syscall.Close(kq)
		return nil, fmt.Errorf("kevent register: %w", err)
	}

	ch := make(chan struct{}, 1)
	watchDone := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			_, _ = pipeW.Write([]byte{1})
		case <-watchDone:
		}
	}()

	go func() {
		defer close(ch)
		defer func() {
			close(watchDone)
			<-cancelDone
			_ = pipeR.Close()
			_ = pipeW.Close()
			_ = syscall.Close(dirFD)
			_ = syscall.Close(kq)
		}()
		var events [4]syscall.Kevent_t
		stopIdent := uint64(pipeR.Fd())
		for {
			n, kerr := syscall.Kevent(kq, nil, events[:], nil)
			if kerr != nil {
				if errors.Is(kerr, syscall.EINTR) {
					continue
				}
				return
			}
			for i := 0; i < n; i++ {
				if events[i].Ident == stopIdent {
					return
				}
			}
			if ctx.Err() != nil {
				return
			}
			if n > 0 {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}()
	return ch, nil
}

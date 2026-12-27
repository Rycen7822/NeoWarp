//go:build linux

package sxs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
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
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("inotify_init1: %w", err)
	}
	mask := uint32(syscall.IN_MOVED_TO | syscall.IN_CLOSE_WRITE | syscall.IN_CREATE | syscall.IN_ATTRIB)
	if _, err := syscall.InotifyAddWatch(fd, absRoot, mask); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("inotify_add_watch(%s): %w", absRoot, err)
	}

	f := os.NewFile(uintptr(fd), "sxs-inotify")
	ch := make(chan struct{}, 1)
	watchDone := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			_ = f.SetReadDeadline(time.Now())
		case <-watchDone:
		}
	}()

	go func() {
		defer close(ch)
		defer func() {
			close(watchDone)
			<-cancelDone
			_ = f.Close()
		}()
		buf := make([]byte, 4096)
		for {
			n, rerr := f.Read(buf)
			if n > 0 {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
			if rerr != nil {
				return
			}
		}
	}()
	return ch, nil
}

//go:build windows

package ipc

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"

	"golang.org/x/sys/windows"
)

type uiWakeListener struct {
	name      string
	wakeEv    windows.Handle
	stopEv    windows.Handle
	closeOnce sync.Once
}

func openUIWake(dataDir string) (*uiWakeListener, error) {
	eventName, err := DefaultUIWakeEventName(dataDir)
	if err != nil {
		return nil, err
	}
	sa, sd, _, err := ownerOnlySecurityDescriptor()
	if err != nil {
		return nil, err
	}
	namePtr, err := windows.UTF16PtrFromString(eventName)
	if err != nil {
		return nil, fmt.Errorf("ipc: encode ui wake event name: %w", err)
	}
	wakeEv, err := windows.CreateEvent(sa, 0, 0, namePtr)
	runtime.KeepAlive(sd)
	if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return nil, fmt.Errorf("ipc: CreateEvent %q: %w", eventName, err)
	}
	if wakeEv == 0 || wakeEv == windows.InvalidHandle {
		return nil, fmt.Errorf("ipc: CreateEvent %q returned invalid handle", eventName)
	}
	stopEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(wakeEv)
		return nil, fmt.Errorf("ipc: CreateEvent stop handle: %w", err)
	}
	return &uiWakeListener{
		name:   eventName,
		wakeEv: wakeEv,
		stopEv: stopEv,
	}, nil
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
			_ = windows.SetEvent(w.stopEv)
		case <-done:
		}
	}()
	defer func() {
		close(done)
		<-watchDone
	}()

	handles := []windows.Handle{w.stopEv, w.wakeEv}
	for {
		if ctx.Err() != nil {
			return nil
		}
		ev, werr := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
		if werr != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("ipc: WaitForMultipleObjects %q: %w", w.name, werr)
		}
		switch ev {
		case windows.WAIT_OBJECT_0:
			return nil
		case windows.WAIT_OBJECT_0 + 1:
			if ctx.Err() != nil {
				return nil
			}
			if onWake != nil {
				onWake()
			}
		default:
			return fmt.Errorf("ipc: WaitForMultipleObjects %q unexpected status %d", w.name, ev)
		}
	}
}

func (w *uiWakeListener) close() error {
	var err error
	w.closeOnce.Do(func() {
		err = errors.Join(
			windows.CloseHandle(w.stopEv),
			windows.CloseHandle(w.wakeEv),
		)
	})
	return err
}

// SignalUIWake triggers the per-dataDir owner-only Windows Named Event so an
// attached desktop UI wakes immediately without polling. When no waiter has
// created the event yet, SignalUIWake returns nil.
func SignalUIWake(dataDir string) error {
	eventName, err := DefaultUIWakeEventName(dataDir)
	if err != nil {
		return err
	}
	namePtr, err := windows.UTF16PtrFromString(eventName)
	if err != nil {
		return fmt.Errorf("ipc: encode ui wake event name: %w", err)
	}
	h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, namePtr)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return nil
		}
		return fmt.Errorf("ipc: OpenEvent %q: %w", eventName, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	if err := windows.SetEvent(h); err != nil {
		return fmt.Errorf("ipc: SetEvent %q: %w", eventName, err)
	}
	return nil
}

// WaitUIWake waits without polling on an owner-only auto-reset Windows Named
// Event for dataDir, invoking onWake on each signal until ctx is cancelled.
func WaitUIWake(ctx context.Context, dataDir string, onWake func()) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := DefaultUIWakeEventName(dataDir); err != nil {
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

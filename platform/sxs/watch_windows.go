//go:build windows

package sxs

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	winFileNotifyChangeFileName  = 0x00000001
	winFileNotifyChangeSize      = 0x00000008
	winFileNotifyChangeLastWrite = 0x00000010
	winWaitObject0               = 0x00000000
	winWaitInfinite              = 0xFFFFFFFF
)

var (
	watchKernel32DLL                = syscall.NewLazyDLL("kernel32.dll")
	procFindFirstChangeNotification = watchKernel32DLL.NewProc("FindFirstChangeNotificationW")
	procFindNextChangeNotification  = watchKernel32DLL.NewProc("FindNextChangeNotification")
	procFindCloseChangeNotification = watchKernel32DLL.NewProc("FindCloseChangeNotification")
	procCreateEventW                = watchKernel32DLL.NewProc("CreateEventW")
	procSetEvent                    = watchKernel32DLL.NewProc("SetEvent")
	procWaitForMultipleObjects      = watchKernel32DLL.NewProc("WaitForMultipleObjects")
	procCloseHandle                 = watchKernel32DLL.NewProc("CloseHandle")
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
	pathPtr, err := syscall.UTF16PtrFromString(absRoot)
	if err != nil {
		return nil, fmt.Errorf("watch update dir: %w", err)
	}
	filter := uintptr(winFileNotifyChangeFileName | winFileNotifyChangeSize | winFileNotifyChangeLastWrite)
	changeHandle, _, callErr := procFindFirstChangeNotification.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		0,
		filter,
	)
	if changeHandle == uintptr(syscall.InvalidHandle) || changeHandle == 0 {
		return nil, fmt.Errorf("FindFirstChangeNotificationW(%s): %w", absRoot, callErr)
	}
	stopEvent, _, evErr := procCreateEventW.Call(0, 1, 0, 0)
	if stopEvent == 0 {
		_, _, _ = procFindCloseChangeNotification.Call(changeHandle)
		return nil, fmt.Errorf("CreateEventW: %w", evErr)
	}

	ch := make(chan struct{}, 1)
	watchDone := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			_, _, _ = procSetEvent.Call(stopEvent)
		case <-watchDone:
		}
	}()

	go func() {
		defer close(ch)
		defer func() {
			close(watchDone)
			<-cancelDone
			_, _, _ = procFindCloseChangeNotification.Call(changeHandle)
			_, _, _ = procCloseHandle.Call(stopEvent)
		}()
		handles := [2]uintptr{stopEvent, changeHandle}
		for {
			r, _, _ := procWaitForMultipleObjects.Call(
				2,
				uintptr(unsafe.Pointer(&handles[0])),
				0,
				winWaitInfinite,
			)
			if r == winWaitObject0 {
				return
			}
			if r != winWaitObject0+1 {
				return
			}
			ok, _, _ := procFindNextChangeNotification.Call(changeHandle)
			select {
			case ch <- struct{}{}:
			default:
			}
			if ok == 0 {
				return
			}
		}
	}()
	return ch, nil
}

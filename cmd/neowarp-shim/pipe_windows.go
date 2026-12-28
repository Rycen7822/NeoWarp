//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	winProcessQueryLimitedInfo   = 0x1000
	winStatusStillActive         = 259
	winErrorInsufficientBuffer   = syscall.Errno(122)
	processStartTimeToleranceSec = int64(5)
	winSecuritySQOSPresent       = 0x00100000
	winSecurityIdentification    = 0x00010000
	winErrorSemTimeout           = syscall.Errno(121)
	winErrorPipeBusy             = syscall.Errno(231)
	winErrorNoData               = syscall.Errno(232)
	winErrorPipeNotConnected     = syscall.Errno(233)
	winWaitObject0               = uint32(syscall.WAIT_OBJECT_0)
	winWaitTimeout               = uint32(syscall.WAIT_TIMEOUT)
	winWaitFailed                = uint32(0xFFFFFFFF)
	pipeBusyWaitSliceMs          = 25
)

func resolveDaemonEndpoint(explicitPipe, appRoot, explicitDataDir string) string {
	trimmed := strings.TrimSpace(explicitPipe)
	if trimmed != "" && trimmed != DefaultDaemonPipeName {
		return trimmed
	}
	if dd := strings.TrimSpace(explicitDataDir); dd != "" {
		if abs, err := filepath.Abs(dd); err == nil {
			clean := filepath.Clean(abs)
			if resolved, rerr := filepath.EvalSymlinks(clean); rerr == nil && strings.TrimSpace(resolved) != "" {
				clean = filepath.Clean(resolved)
			}
			sum := sha256.Sum256([]byte(strings.ToLower(clean)))
			return daemonPipePrefix + hex.EncodeToString(sum[:8])
		}
	}
	return resolveDaemonPipeName(explicitPipe, appRoot)
}

func isProcessAlive(pid int) bool {
	h, ok := openAliveProcess(pid)
	if !ok {
		return false
	}
	_ = syscall.CloseHandle(h)
	return true
}

func isSameProcess(pid int, exePath string, startedAtUnix int64) bool {
	h, ok := openAliveProcess(pid)
	if !ok {
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()

	if startedAtUnix > 0 {
		actualStart := handleStartTimeUnix(h)
		if actualStart > 0 {
			diff := actualStart - startedAtUnix
			if diff < -processStartTimeToleranceSec || diff > processStartTimeToleranceSec {
				return false
			}
		}
	}
	if wantExe := normalizeWinProcessPath(exePath); wantExe != "" {
		actualExe := normalizeWinProcessPath(handleExePath(h))
		if actualExe == "" || actualExe != wantExe {
			return false
		}
	}
	return true
}

func openAliveProcess(pid int) (syscall.Handle, bool) {
	if pid <= 0 {
		return 0, false
	}
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return 0, false
	}
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil || code != winStatusStillActive {
		_ = syscall.CloseHandle(h)
		return 0, false
	}
	return h, true
}

func handleStartTimeUnix(h syscall.Handle) int64 {
	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return 0
	}
	if creation.HighDateTime == 0 && creation.LowDateTime == 0 {
		return 0
	}
	ns := creation.Nanoseconds()
	if ns <= 0 {
		return 0
	}
	return ns / int64(time.Second)
}

func handleExePath(h syscall.Handle) string {
	for size := uint32(1024); size <= 32768; size *= 2 {
		buf := make([]uint16, size)
		n := size
		r1, _, callErr := procQueryFullProcessImageNameW.Call(
			uintptr(h),
			0,
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&n)),
		)
		if r1 != 0 && n > 0 {
			return syscall.UTF16ToString(buf[:n])
		}
		if !errors.Is(callErr, winErrorInsufficientBuffer) {
			return ""
		}
	}
	return ""
}

func normalizeWinProcessPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, `\\?\UNC\`) {
		trimmed = `\\` + strings.TrimPrefix(trimmed, `\\?\UNC\`)
	} else if strings.HasPrefix(trimmed, `\\?\`) {
		trimmed = strings.TrimPrefix(trimmed, `\\?\`)
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		trimmed = abs
	}
	cleaned := filepath.Clean(trimmed)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
		cleaned = filepath.Clean(resolved)
	}
	return strings.ToLower(cleaned)
}

var (
	procQueryFullProcessImageNameW = kernel32DLL.NewProc("QueryFullProcessImageNameW")
	procWaitNamedPipe              = kernel32DLL.NewProc("WaitNamedPipeW")
	procCreateEvent                = kernel32DLL.NewProc("CreateEventW")
	procResetEvent                 = kernel32DLL.NewProc("ResetEvent")
	procSetEvent                   = kernel32DLL.NewProc("SetEvent")
	procWaitForMultipleObjects     = kernel32DLL.NewProc("WaitForMultipleObjects")
	procGetOverlappedResult        = kernel32DLL.NewProc("GetOverlappedResult")
	procCancelIoEx                 = kernel32DLL.NewProc("CancelIoEx")
)

func openDrainPipe(ctx context.Context, pipeName string) (drainPipeConn, error) {
	namePtr, err := syscall.UTF16PtrFromString(pipeName)
	if err != nil {
		return nil, err
	}
	flags := uint32(syscall.FILE_FLAG_OVERLAPPED | winSecuritySQOSPresent | winSecurityIdentification)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h, err := syscall.CreateFile(
			namePtr,
			syscall.GENERIC_READ|syscall.GENERIC_WRITE,
			0,
			nil,
			syscall.OPEN_EXISTING,
			flags,
			0,
		)
		if err == nil {
			return newOverlappedPipe(h)
		}
		if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(err, syscall.ERROR_PATH_NOT_FOUND) {
			return nil, fmt.Errorf("%w: %v", os.ErrNotExist, err)
		}
		if errors.Is(err, winErrorPipeBusy) {
			waitMs, expired := pipeWaitSliceMs(ctx)
			if expired {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return nil, ctxErr
				}
				return nil, context.DeadlineExceeded
			}
			ok, waitErr := winWaitNamedPipe(namePtr, waitMs)
			if ok {
				continue
			}
			if errors.Is(waitErr, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(waitErr, syscall.ERROR_PATH_NOT_FOUND) {
				return nil, fmt.Errorf("%w: %v", os.ErrNotExist, waitErr)
			}
			if !errors.Is(waitErr, winErrorSemTimeout) {
				sleepDur := time.Duration(waitMs) * time.Millisecond
				if sleepDur > 10*time.Millisecond {
					sleepDur = 10 * time.Millisecond
				}
				timer := time.NewTimer(sleepDur)
				select {
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				case <-timer.C:
				}
			}
			continue
		}
		return nil, err
	}
}

func pipeWaitSliceMs(ctx context.Context) (uint32, bool) {
	dl, ok := ctx.Deadline()
	if !ok {
		return pipeBusyWaitSliceMs, false
	}
	rem := time.Until(dl)
	if rem <= 0 {
		return 0, true
	}
	ms := rem.Milliseconds()
	if ms <= 0 {
		ms = 1
	}
	if ms > pipeBusyWaitSliceMs {
		ms = pipeBusyWaitSliceMs
	}
	return uint32(ms), false
}

type overlappedPipe struct {
	handle     syscall.Handle
	closeEvent syscall.Handle
	readEvent  syscall.Handle
	writeEvent syscall.Handle

	closed   atomic.Bool
	deadline atomic.Int64

	readMu  sync.Mutex
	writeMu sync.Mutex
	readOv  *syscall.Overlapped
	writeOv *syscall.Overlapped
}

func newOverlappedPipe(h syscall.Handle) (*overlappedPipe, error) {
	closeEv, err := winCreateEvent(true, false)
	if err != nil {
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	readEv, err := winCreateEvent(true, false)
	if err != nil {
		_ = syscall.CloseHandle(closeEv)
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	writeEv, err := winCreateEvent(true, false)
	if err != nil {
		_ = syscall.CloseHandle(readEv)
		_ = syscall.CloseHandle(closeEv)
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	return &overlappedPipe{
		handle:     h,
		closeEvent: closeEv,
		readEvent:  readEv,
		writeEvent: writeEv,
		readOv:     &syscall.Overlapped{HEvent: readEv},
		writeOv:    &syscall.Overlapped{HEvent: writeEv},
	}, nil
}

func (p *overlappedPipe) Read(buf []byte) (int, error) {
	return p.doOverlappedIO(&p.readMu, p.readEvent, p.readOv, buf, true, syscall.ReadFile)
}

func (p *overlappedPipe) Write(buf []byte) (int, error) {
	return p.doOverlappedIO(&p.writeMu, p.writeEvent, p.writeOv, buf, false, syscall.WriteFile)
}

func (p *overlappedPipe) SetDeadline(t time.Time) error {
	if t.IsZero() {
		p.deadline.Store(0)
	} else {
		p.deadline.Store(t.UnixNano())
	}
	return nil
}

func (p *overlappedPipe) Close() error {
	if !p.closed.CompareAndSwap(false, true) {
		return nil
	}
	_ = winSetEvent(p.closeEvent)
	_ = winCancelIoEx(p.handle, nil)

	p.readMu.Lock()
	p.writeMu.Lock()
	err := syscall.CloseHandle(p.handle)
	_ = syscall.CloseHandle(p.readEvent)
	_ = syscall.CloseHandle(p.writeEvent)
	_ = syscall.CloseHandle(p.closeEvent)
	p.writeMu.Unlock()
	p.readMu.Unlock()
	return err
}

func (p *overlappedPipe) doOverlappedIO(
	mu *sync.Mutex,
	ioEvent syscall.Handle,
	ov *syscall.Overlapped,
	buf []byte,
	isRead bool,
	ioFn func(syscall.Handle, []byte, *uint32, *syscall.Overlapped) error,
) (int, error) {
	mu.Lock()
	defer mu.Unlock()
	if p.closed.Load() {
		return 0, os.ErrClosed
	}
	if len(buf) == 0 {
		return 0, nil
	}
	timeoutMs, expired := pipeDeadlineTimeoutMs(p.deadline.Load())
	if expired {
		return 0, os.ErrDeadlineExceeded
	}
	if err := winResetEvent(ioEvent); err != nil {
		return 0, err
	}
	*ov = syscall.Overlapped{HEvent: ioEvent}
	var pinner runtime.Pinner
	pinner.Pin(ov)
	pinner.Pin(&buf[0])
	defer pinner.Unpin()

	var n uint32
	err := ioFn(p.handle, buf, &n, ov)
	return p.finishOverlapped(ov, ioEvent, n, err, timeoutMs, isRead)
}

func (p *overlappedPipe) finishOverlapped(
	ov *syscall.Overlapped,
	ioEvent syscall.Handle,
	immediate uint32,
	ioErr error,
	timeoutMs uint32,
	isRead bool,
) (int, error) {
	if ioErr == nil {
		return int(immediate), nil
	}
	if isBrokenPipeErr(ioErr) {
		if isRead {
			return int(immediate), io.EOF
		}
		return int(immediate), ioErr
	}
	if !errors.Is(ioErr, syscall.ERROR_IO_PENDING) {
		return int(immediate), ioErr
	}

	handles := []syscall.Handle{ioEvent, p.closeEvent}
	var hPin runtime.Pinner
	hPin.Pin(&handles[0])
	defer hPin.Unpin()

	ev, werr := winWaitForMultipleObjects(handles, timeoutMs)
	if werr != nil {
		n, _ := cancelPipeOverlapped(p.handle, ov)
		return int(n), werr
	}
	switch ev {
	case winWaitObject0:
		var n uint32
		if gerr := winGetOverlappedResult(p.handle, ov, &n, false); gerr != nil {
			if isRead && isBrokenPipeErr(gerr) {
				return int(n), io.EOF
			}
			return int(n), gerr
		}
		return int(n), nil
	case winWaitObject0 + 1:
		_, _ = cancelPipeOverlapped(p.handle, ov)
		return 0, os.ErrClosed
	case winWaitTimeout:
		n, gerr := cancelPipeOverlapped(p.handle, ov)
		if gerr == nil && n > 0 {
			return int(n), nil
		}
		return 0, os.ErrDeadlineExceeded
	default:
		_, _ = cancelPipeOverlapped(p.handle, ov)
		return 0, os.ErrClosed
	}
}

func cancelPipeOverlapped(h syscall.Handle, ov *syscall.Overlapped) (uint32, error) {
	_ = winCancelIoEx(h, ov)
	var n uint32
	err := winGetOverlappedResult(h, ov, &n, true)
	return n, err
}

func pipeDeadlineTimeoutMs(ns int64) (uint32, bool) {
	if ns == 0 {
		return syscall.INFINITE, false
	}
	rem := time.Until(time.Unix(0, ns))
	if rem <= 0 {
		return 0, true
	}
	ms := rem.Milliseconds()
	if ms <= 0 {
		ms = 1
	}
	if ms > int64(syscall.INFINITE-1) {
		return syscall.INFINITE - 1, false
	}
	return uint32(ms), false
}

func isBrokenPipeErr(err error) bool {
	return errors.Is(err, syscall.ERROR_BROKEN_PIPE) ||
		errors.Is(err, winErrorPipeNotConnected) ||
		errors.Is(err, winErrorNoData)
}

func winWaitNamedPipe(namePtr *uint16, timeoutMs uint32) (bool, error) {
	r1, _, callErr := procWaitNamedPipe.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(timeoutMs))
	if r1 == 0 {
		return false, callErr
	}
	return true, nil
}

func winCreateEvent(manualReset, initialState bool) (syscall.Handle, error) {
	var mr, is uintptr
	if manualReset {
		mr = 1
	}
	if initialState {
		is = 1
	}
	r1, _, callErr := procCreateEvent.Call(0, mr, is, 0)
	if r1 == 0 {
		return 0, callErr
	}
	return syscall.Handle(r1), nil
}

func winResetEvent(h syscall.Handle) error {
	r1, _, callErr := procResetEvent.Call(uintptr(h))
	if r1 == 0 {
		return callErr
	}
	return nil
}

func winSetEvent(h syscall.Handle) error {
	r1, _, callErr := procSetEvent.Call(uintptr(h))
	if r1 == 0 {
		return callErr
	}
	return nil
}

func winWaitForMultipleObjects(handles []syscall.Handle, timeoutMs uint32) (uint32, error) {
	if len(handles) == 0 {
		return winWaitFailed, syscall.EINVAL
	}
	r1, _, callErr := procWaitForMultipleObjects.Call(
		uintptr(len(handles)),
		uintptr(unsafe.Pointer(&handles[0])),
		0,
		uintptr(timeoutMs),
	)
	if uint32(r1) == winWaitFailed {
		return winWaitFailed, callErr
	}
	return uint32(r1), nil
}

func winGetOverlappedResult(h syscall.Handle, ov *syscall.Overlapped, n *uint32, wait bool) error {
	var bWait uintptr
	if wait {
		bWait = 1
	}
	r1, _, callErr := procGetOverlappedResult.Call(
		uintptr(h),
		uintptr(unsafe.Pointer(ov)),
		uintptr(unsafe.Pointer(n)),
		bWait,
	)
	if r1 == 0 {
		return callErr
	}
	return nil
}

func winCancelIoEx(h syscall.Handle, ov *syscall.Overlapped) error {
	r1, _, callErr := procCancelIoEx.Call(uintptr(h), uintptr(unsafe.Pointer(ov)))
	if r1 == 0 {
		return callErr
	}
	return nil
}

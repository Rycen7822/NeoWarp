//go:build windows

package ipc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	pipeBufSize               = 64 << 10
	winSecuritySQOSPresent    = 0x00100000
	winSecurityIdentification = 0x00010000
	winWaitTimeout            = uint32(syscall.WAIT_TIMEOUT)
)

var (
	kernel32DLL      = windows.NewLazySystemDLL("kernel32.dll")
	procWaitNamedPip = kernel32DLL.NewProc("WaitNamedPipeW")

	userSIDMu     sync.Mutex
	cachedUserSID string
)

func CurrentUserSID() (string, error) {
	userSIDMu.Lock()
	if cachedUserSID != "" {
		sid := cachedUserSID
		userSIDMu.Unlock()
		return sid, nil
	}
	userSIDMu.Unlock()

	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return "", fmt.Errorf("ipc: open current process token: %w", err)
	}
	defer func() { _ = token.Close() }()

	tu, err := token.GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("ipc: get token user: %w", err)
	}
	if tu == nil || tu.User.Sid == nil {
		return "", errors.New("ipc: empty token user sid")
	}
	sid := tu.User.Sid.String()
	userSIDMu.Lock()
	if cachedUserSID == "" {
		cachedUserSID = sid
	}
	userSIDMu.Unlock()
	return sid, nil
}

// BuildOwnerOnlySDDL returns a protected DACL granting Generic All only to SYSTEM (SY) and userSID.
func BuildOwnerOnlySDDL(userSID string) string {
	return fmt.Sprintf("D:P(A;;GA;;;SY)(A;;GA;;;%s)", userSID)
}

// CheckSecurityDescriptor validates that the owner-only SDDL parses for the current user.
func CheckSecurityDescriptor() (string, error) {
	sid, err := CurrentUserSID()
	if err != nil {
		return "", err
	}
	sddl := BuildOwnerOnlySDDL(sid)
	if _, err := windows.SecurityDescriptorFromString(sddl); err != nil {
		return "", fmt.Errorf("ipc: parse sddl %q: %w", sddl, err)
	}
	return sddl, nil
}

func ownerOnlySecurityDescriptor() (*windows.SecurityAttributes, *windows.SECURITY_DESCRIPTOR, string, error) {
	sid, err := CurrentUserSID()
	if err != nil {
		return nil, nil, "", err
	}
	sddl := BuildOwnerOnlySDDL(sid)
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, nil, "", fmt.Errorf("ipc: build security descriptor from %q: %w", sddl, err)
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
		InheritHandle:      0,
	}
	return sa, sd, sddl, nil
}

// InspectHandleSDDL queries a kernel handle's live DACL SDDL and control flags via GetSecurityInfo.
func InspectHandleSDDL(h windows.Handle) (string, windows.SECURITY_DESCRIPTOR_CONTROL, error) {
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", 0, fmt.Errorf("ipc: GetSecurityInfo: %w", err)
	}
	ctrl, _, err := sd.Control()
	if err != nil {
		return "", 0, fmt.Errorf("ipc: security descriptor control: %w", err)
	}
	return sd.String(), ctrl, nil
}

type winInstanceLock struct {
	mu     sync.Mutex
	handle windows.Handle
	name   string
}

// AcquireInstanceLock acquires an owner-only per-user Windows Named Mutex for dataDir.
func AcquireInstanceLock(dataDir string) (InstanceLock, error) {
	name, err := DefaultMutexName(dataDir)
	if err != nil {
		return nil, err
	}
	return AcquireNamedMutex(name)
}

func AcquireNamedInstanceLock(dataDir, role string) (InstanceLock, error) {
	name, err := NamedMutexName(dataDir, role)
	if err != nil {
		return nil, err
	}
	return AcquireNamedMutex(name)
}

// AcquireNamedMutex creates an owner-only named mutex, returning ErrInstanceAlreadyRunning if it exists.
func AcquireNamedMutex(mutexName string) (InstanceLock, error) {
	if strings.TrimSpace(mutexName) == "" {
		return nil, fmt.Errorf("%w: empty mutex name", ErrInvalidEndpoint)
	}
	sa, sd, _, err := ownerOnlySecurityDescriptor()
	if err != nil {
		return nil, err
	}
	namePtr, err := windows.UTF16PtrFromString(mutexName)
	if err != nil {
		return nil, fmt.Errorf("ipc: encode mutex name: %w", err)
	}
	h, err := windows.CreateMutex(sa, true, namePtr)
	runtime.KeepAlive(sd)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 && h != windows.InvalidHandle {
			_ = windows.CloseHandle(h)
		}
		return nil, ErrInstanceAlreadyRunning
	}
	if err != nil {
		return nil, fmt.Errorf("ipc: CreateMutex %q: %w", mutexName, err)
	}
	return &winInstanceLock{handle: h, name: mutexName}, nil
}

func (l *winInstanceLock) Name() string { return l.name }

func (l *winInstanceLock) Release() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.handle == 0 || l.handle == windows.InvalidHandle {
		return nil
	}
	h := l.handle
	l.handle = 0
	_ = windows.ReleaseMutex(h)
	return windows.CloseHandle(h)
}

// NamedPipeListener serves a local Windows Named Pipe with FILE_FLAG_FIRST_PIPE_INSTANCE,
// PIPE_REJECT_REMOTE_CLIENTS, and an explicit owner-only SDDL DACL.
type NamedPipeListener struct {
	pipeName   string
	sddl       string
	closeEvent windows.Handle
	eventRefs  atomic.Int32
	closed     atomic.Bool

	mu            sync.Mutex
	pendingHandle windows.Handle
	inspectHandle windows.Handle
}

func Listen(ep Endpoint) (Listener, error) {
	if ep.Kind == "" {
		ep.Kind = TransportNamedPipe
	}
	if ep.Kind != TransportNamedPipe || ep.Address == "" {
		return nil, fmt.Errorf("%w: windows host requires named pipe address", ErrInvalidEndpoint)
	}
	return ListenNamedPipe(ep.Address)
}

// ListenNamedPipe creates the first pipeName instance with FIRST_PIPE_INSTANCE and owner-only SDDL.
func ListenNamedPipe(pipeName string) (*NamedPipeListener, error) {
	if !strings.HasPrefix(strings.ToLower(pipeName), `\\.\pipe\`) {
		return nil, fmt.Errorf("%w: pipe name must start with \\\\.\\pipe\\ (got %q)", ErrInvalidEndpoint, pipeName)
	}
	h, sddl, err := createPipeInstance(pipeName, true)
	if err != nil {
		return nil, err
	}
	closeEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("ipc: CreateEvent: %w", err)
	}
	ln := &NamedPipeListener{
		pipeName:      pipeName,
		sddl:          sddl,
		closeEvent:    closeEv,
		pendingHandle: h,
		inspectHandle: h,
	}
	ln.eventRefs.Store(1)
	return ln, nil
}

func createPipeInstance(pipeName string, first bool) (windows.Handle, string, error) {
	sa, sd, sddl, err := ownerOnlySecurityDescriptor()
	if err != nil {
		return 0, "", err
	}
	namePtr, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return 0, "", fmt.Errorf("ipc: encode pipe name: %w", err)
	}
	openMode := uint32(windows.PIPE_ACCESS_DUPLEX | windows.FILE_FLAG_OVERLAPPED)
	if first {
		openMode |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	pipeMode := uint32(
		windows.PIPE_TYPE_BYTE | windows.PIPE_READMODE_BYTE |
			windows.PIPE_WAIT | windows.PIPE_REJECT_REMOTE_CLIENTS,
	)
	h, err := windows.CreateNamedPipe(
		namePtr,
		openMode,
		pipeMode,
		windows.PIPE_UNLIMITED_INSTANCES,
		pipeBufSize,
		pipeBufSize,
		0,
		sa,
	)
	runtime.KeepAlive(sd)
	if err != nil {
		if first && (errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PIPE_BUSY)) {
			return 0, "", fmt.Errorf("%w: %v", ErrInstanceAlreadyRunning, err)
		}
		return 0, "", fmt.Errorf("ipc: CreateNamedPipe %q: %w", pipeName, err)
	}
	return h, sddl, nil
}

func (l *NamedPipeListener) Endpoint() Endpoint {
	return Endpoint{Kind: TransportNamedPipe, Address: l.pipeName}
}

func (l *NamedPipeListener) Addr() net.Addr {
	return localAddr{network: string(TransportNamedPipe), address: l.pipeName}
}

func (l *NamedPipeListener) ConfiguredSDDL() string { return l.sddl }

func (l *NamedPipeListener) SecurityDescriptorSDDL() (string, windows.SECURITY_DESCRIPTOR_CONTROL, error) {
	l.mu.Lock()
	h := l.inspectHandle
	l.mu.Unlock()
	if h == 0 || h == windows.InvalidHandle {
		return "", 0, net.ErrClosed
	}
	return InspectHandleSDDL(h)
}

func (l *NamedPipeListener) acquireCloseEvent() bool {
	for {
		if l.closed.Load() {
			return false
		}
		cur := l.eventRefs.Load()
		if cur <= 0 {
			return false
		}
		if l.eventRefs.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func (l *NamedPipeListener) releaseCloseEvent() {
	if l.eventRefs.Add(-1) == 0 {
		_ = windows.CloseHandle(l.closeEvent)
	}
}

func (l *NamedPipeListener) Accept() (net.Conn, error) {
	if !l.acquireCloseEvent() {
		return nil, net.ErrClosed
	}
	defer l.releaseCloseEvent()

	for {
		if l.closed.Load() {
			return nil, net.ErrClosed
		}
		h, err := l.takeNextHandle()
		if err != nil {
			return nil, err
		}
		conn, retry, err := l.acceptHandle(h)
		if retry {
			continue
		}
		return conn, err
	}
}

func isTransientPipeClientDisconnect(err error) bool {
	return errors.Is(err, windows.ERROR_NO_DATA) || errors.Is(err, windows.ERROR_BROKEN_PIPE)
}

func (l *NamedPipeListener) replenishPendingHandle() {
	if l.closed.Load() {
		return
	}
	nextH, _, cerr := createPipeInstance(l.pipeName, false)
	if cerr != nil {
		return
	}
	l.mu.Lock()
	if l.closed.Load() {
		l.mu.Unlock()
		_ = windows.CloseHandle(nextH)
		return
	}
	if l.pendingHandle != 0 {
		l.mu.Unlock()
		_ = windows.CloseHandle(nextH)
		return
	}
	l.pendingHandle = nextH
	l.inspectHandle = nextH
	l.mu.Unlock()
}

func (l *NamedPipeListener) acceptHandle(h windows.Handle) (net.Conn, bool, error) {
	connectEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		l.replenishPendingHandle()
		_ = windows.CloseHandle(h)
		return nil, false, fmt.Errorf("ipc: connect event: %w", err)
	}
	defer func() { _ = windows.CloseHandle(connectEv) }()

	ov := &windows.Overlapped{HEvent: connectEv}
	var pinner runtime.Pinner
	pinner.Pin(ov)
	defer pinner.Unpin()
	err = windows.ConnectNamedPipe(h, ov)
	switch {
	case err == nil, errors.Is(err, windows.ERROR_PIPE_CONNECTED):
	case errors.Is(err, windows.ERROR_IO_PENDING):
		ev, werr := windows.WaitForMultipleObjects(
			[]windows.Handle{connectEv, l.closeEvent}, false, windows.INFINITE,
		)
		if werr != nil || ev == windows.WAIT_OBJECT_0+1 {
			_, _ = cancelOverlapped(h, ov)
			_ = windows.CloseHandle(h)
			return nil, false, net.ErrClosed
		}
		var n uint32
		if gerr := windows.GetOverlappedResult(h, ov, &n, false); gerr != nil {
			if l.closed.Load() {
				_ = windows.CloseHandle(h)
				return nil, false, net.ErrClosed
			}
			if isTransientPipeClientDisconnect(gerr) {
				l.replenishPendingHandle()
				_ = windows.CloseHandle(h)
				return nil, true, nil
			}
			l.replenishPendingHandle()
			_ = windows.CloseHandle(h)
			return nil, false, fmt.Errorf("ipc: ConnectNamedPipe result: %w", gerr)
		}
	default:
		if l.closed.Load() {
			_ = windows.CloseHandle(h)
			return nil, false, net.ErrClosed
		}
		if isTransientPipeClientDisconnect(err) {
			l.replenishPendingHandle()
			_ = windows.CloseHandle(h)
			return nil, true, nil
		}
		l.replenishPendingHandle()
		_ = windows.CloseHandle(h)
		return nil, false, fmt.Errorf("ipc: ConnectNamedPipe: %w", err)
	}

	l.replenishPendingHandle()
	conn, err := newWinPipeConn(h, l.pipeName, true)
	return conn, false, err
}

func (l *NamedPipeListener) takeNextHandle() (windows.Handle, error) {
	l.mu.Lock()
	if l.closed.Load() {
		l.mu.Unlock()
		return 0, net.ErrClosed
	}
	if l.pendingHandle != 0 {
		h := l.pendingHandle
		l.pendingHandle = 0
		l.mu.Unlock()
		return h, nil
	}
	l.mu.Unlock()

	h, _, err := createPipeInstance(l.pipeName, false)
	if err != nil {
		return 0, err
	}
	l.mu.Lock()
	if l.closed.Load() {
		l.mu.Unlock()
		_ = windows.CloseHandle(h)
		return 0, net.ErrClosed
	}
	l.inspectHandle = h
	l.mu.Unlock()
	return h, nil
}

func (l *NamedPipeListener) Close() error {
	if !l.closed.CompareAndSwap(false, true) {
		return nil
	}
	_ = windows.SetEvent(l.closeEvent)
	l.mu.Lock()
	h := l.pendingHandle
	l.pendingHandle = 0
	l.inspectHandle = 0
	l.mu.Unlock()
	if h != 0 && h != windows.InvalidHandle {
		_ = windows.CloseHandle(h)
	}
	l.releaseCloseEvent()
	return nil
}

func Dial(ctx context.Context, ep Endpoint, cfg ClientConfig) (*Client, error) {
	if ep.Kind == "" {
		ep.Kind = TransportNamedPipe
	}
	if ep.Kind != TransportNamedPipe || ep.Address == "" {
		return nil, fmt.Errorf("%w: windows host requires named pipe address", ErrInvalidEndpoint)
	}
	conn, err := DialNamedPipe(ctx, ep.Address)
	if err != nil {
		return nil, err
	}
	return NewClient(conn, cfg), nil
}

// DialNamedPipe connects to pipeName using overlapped I/O.
func DialNamedPipe(ctx context.Context, pipeName string) (net.Conn, error) {
	namePtr, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return nil, fmt.Errorf("ipc: encode pipe name: %w", err)
	}
	flags := uint32(windows.FILE_FLAG_OVERLAPPED | winSecuritySQOSPresent | winSecurityIdentification)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h, err := windows.CreateFile(
			namePtr,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			0,
			nil,
			windows.OPEN_EXISTING,
			flags,
			0,
		)
		if err == nil {
			return newWinPipeConn(h, pipeName, false)
		}
		if errors.Is(err, windows.ERROR_PIPE_BUSY) {
			waitNamedPipe(namePtr, 50)
			continue
		}
		return nil, fmt.Errorf("ipc: dial pipe %q: %w", pipeName, err)
	}
}

func waitNamedPipe(namePtr *uint16, timeoutMs uint32) {
	_, _, _ = procWaitNamedPip.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(timeoutMs))
}

type winPipeConn struct {
	handle     windows.Handle
	pipeName   string
	serverSide bool

	closeEvent windows.Handle
	readEvent  windows.Handle
	writeEvent windows.Handle

	closed        atomic.Bool
	readDeadline  atomic.Int64
	writeDeadline atomic.Int64

	readMu      sync.Mutex
	writeMu     sync.Mutex
	readOv      *windows.Overlapped
	writeOv     *windows.Overlapped
	readN       uint32
	writeN      uint32
	readEvents  [2]windows.Handle
	writeEvents [2]windows.Handle
}

func newWinPipeConn(h windows.Handle, pipeName string, serverSide bool) (*winPipeConn, error) {
	closeEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	readEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(closeEv)
		_ = windows.CloseHandle(h)
		return nil, err
	}
	writeEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(readEv)
		_ = windows.CloseHandle(closeEv)
		_ = windows.CloseHandle(h)
		return nil, err
	}
	return &winPipeConn{
		handle:      h,
		pipeName:    pipeName,
		serverSide:  serverSide,
		closeEvent:  closeEv,
		readEvent:   readEv,
		writeEvent:  writeEv,
		readOv:      &windows.Overlapped{HEvent: readEv},
		writeOv:     &windows.Overlapped{HEvent: writeEv},
		readEvents:  [2]windows.Handle{readEv, closeEv},
		writeEvents: [2]windows.Handle{writeEv, closeEv},
	}, nil
}

func (c *winPipeConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	if len(p) == 0 {
		return 0, nil
	}
	timeoutMs, expired := deadlineTimeoutMs(c.readDeadline.Load())
	if expired {
		return 0, os.ErrDeadlineExceeded
	}
	if err := windows.ResetEvent(c.readEvent); err != nil {
		return 0, err
	}
	*c.readOv = windows.Overlapped{HEvent: c.readEvent}
	var pinner runtime.Pinner
	pinner.Pin(c.readOv)
	pinner.Pin(&p[0])
	defer pinner.Unpin()
	c.readN = 0
	err := windows.ReadFile(c.handle, p, &c.readN, c.readOv)
	return c.finishOverlapped(c.readOv, c.readEvents[:], c.readN, err, timeoutMs, true)
}

func (c *winPipeConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	if len(p) == 0 {
		return 0, nil
	}
	timeoutMs, expired := deadlineTimeoutMs(c.writeDeadline.Load())
	if expired {
		return 0, os.ErrDeadlineExceeded
	}
	if err := windows.ResetEvent(c.writeEvent); err != nil {
		return 0, err
	}
	*c.writeOv = windows.Overlapped{HEvent: c.writeEvent}
	var pinner runtime.Pinner
	pinner.Pin(c.writeOv)
	pinner.Pin(&p[0])
	defer pinner.Unpin()
	c.writeN = 0
	err := windows.WriteFile(c.handle, p, &c.writeN, c.writeOv)
	return c.finishOverlapped(c.writeOv, c.writeEvents[:], c.writeN, err, timeoutMs, false)
}

func cancelOverlapped(h windows.Handle, ov *windows.Overlapped) (uint32, error) {
	_ = windows.CancelIoEx(h, ov)
	var n uint32
	err := windows.GetOverlappedResult(h, ov, &n, true)
	return n, err
}

func (c *winPipeConn) finishOverlapped(
	ov *windows.Overlapped,
	waitHandles []windows.Handle,
	immediate uint32,
	ioErr error,
	timeoutMs uint32,
	isRead bool,
) (int, error) {
	if ioErr == nil {
		return int(immediate), nil
	}
	if isBrokenPipe(ioErr) {
		if isRead {
			return int(immediate), io.EOF
		}
		return int(immediate), ioErr
	}
	if !errors.Is(ioErr, windows.ERROR_IO_PENDING) {
		return int(immediate), ioErr
	}

	ev, werr := windows.WaitForMultipleObjects(waitHandles, false, timeoutMs)
	if werr != nil {
		n, _ := cancelOverlapped(c.handle, ov)
		return int(n), werr
	}
	switch ev {
	case windows.WAIT_OBJECT_0:
		var n uint32
		if gerr := windows.GetOverlappedResult(c.handle, ov, &n, false); gerr != nil {
			if isRead && isBrokenPipe(gerr) {
				return int(n), io.EOF
			}
			return int(n), gerr
		}
		return int(n), nil
	case windows.WAIT_OBJECT_0 + 1:
		_, _ = cancelOverlapped(c.handle, ov)
		return 0, net.ErrClosed
	case winWaitTimeout:
		n, gerr := cancelOverlapped(c.handle, ov)
		if gerr == nil && n > 0 {
			return int(n), nil
		}
		return 0, os.ErrDeadlineExceeded
	default:
		_, _ = cancelOverlapped(c.handle, ov)
		return 0, net.ErrClosed
	}
}

func (c *winPipeConn) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	_ = windows.SetEvent(c.closeEvent)
	_ = windows.CancelIoEx(c.handle, nil)

	c.readMu.Lock()
	c.writeMu.Lock()
	if c.serverSide {
		_ = windows.DisconnectNamedPipe(c.handle)
	}
	err := windows.CloseHandle(c.handle)
	_ = windows.CloseHandle(c.readEvent)
	_ = windows.CloseHandle(c.writeEvent)
	_ = windows.CloseHandle(c.closeEvent)
	c.writeMu.Unlock()
	c.readMu.Unlock()
	return err
}

func (c *winPipeConn) LocalAddr() net.Addr {
	return localAddr{network: string(TransportNamedPipe), address: c.pipeName}
}

func (c *winPipeConn) RemoteAddr() net.Addr {
	return localAddr{network: string(TransportNamedPipe), address: c.pipeName}
}

func (c *winPipeConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	_ = c.SetWriteDeadline(t)
	return nil
}

func storeDeadline(dst *atomic.Int64, t time.Time) error {
	if t.IsZero() {
		dst.Store(0)
	} else {
		dst.Store(t.UnixNano())
	}
	return nil
}

func (c *winPipeConn) SetReadDeadline(t time.Time) error {
	return storeDeadline(&c.readDeadline, t)
}

func (c *winPipeConn) SetWriteDeadline(t time.Time) error {
	return storeDeadline(&c.writeDeadline, t)
}

func deadlineTimeoutMs(ns int64) (uint32, bool) {
	if ns == 0 {
		return windows.INFINITE, false
	}
	rem := time.Until(time.Unix(0, ns))
	if rem <= 0 {
		return 0, true
	}
	ms := rem.Milliseconds()
	if ms <= 0 {
		ms = 1
	}
	if ms > int64(windows.INFINITE-1) {
		return windows.INFINITE - 1, false
	}
	return uint32(ms), false
}

func isBrokenPipe(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) ||
		errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) ||
		errors.Is(err, windows.ERROR_NO_DATA)
}

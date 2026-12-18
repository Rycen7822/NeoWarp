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
)

// CurrentUserSID returns the string SID of the current process user token.
func CurrentUserSID() (string, error) {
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
	return tu.User.Sid.String(), nil
}

// BuildOwnerOnlySDDL returns a protected DACL granting Generic All strictly to
// LocalSystem (SY) and userSID.
func BuildOwnerOnlySDDL(userSID string) string {
	return fmt.Sprintf("D:P(A;;GA;;;SY)(A;;GA;;;%s)", userSID)
}

// CheckSecurityDescriptor verifies that the owner-only SDDL can be constructed
// and parsed into a valid Windows security descriptor for the current user.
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

// InspectHandleSDDL queries the live kernel object's DACL and returns its SDDL
// representation and control flags via GetSecurityInfo.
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

// AcquireInstanceLock creates an owner-only per-user Windows Named Mutex
// (`Local\NeoWarpADE_Daemon_<hash>`) to prevent split-brain daemons.
func AcquireInstanceLock(dataDir string) (InstanceLock, error) {
	name, err := DefaultMutexName(dataDir)
	if err != nil {
		return nil, err
	}
	return AcquireNamedMutex(name)
}

// AcquireNamedMutex acquires a Windows named mutex with an explicit owner-only
// security descriptor and fails with ErrInstanceAlreadyRunning if it already
// exists.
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

// NamedPipeListener listens on a local Windows Named Pipe hardened with
// FILE_FLAG_FIRST_PIPE_INSTANCE, PIPE_REJECT_REMOTE_CLIENTS, and an explicit
// owner-only SDDL security descriptor.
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

// Listen binds the Windows Named Pipe described by ep.
func Listen(ep Endpoint) (Listener, error) {
	if ep.Kind == "" {
		ep.Kind = TransportNamedPipe
	}
	if ep.Kind != TransportNamedPipe || ep.Address == "" {
		return nil, fmt.Errorf("%w: windows host requires named pipe address", ErrInvalidEndpoint)
	}
	return ListenNamedPipe(ep.Address)
}

// ListenNamedPipe creates the first instance of pipeName with
// FILE_FLAG_FIRST_PIPE_INSTANCE and an explicit owner-only SDDL DACL.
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

// Endpoint returns the listener's Named Pipe endpoint metadata.
func (l *NamedPipeListener) Endpoint() Endpoint {
	return Endpoint{Kind: TransportNamedPipe, Address: l.pipeName}
}

// Addr returns the listener's local network address.
func (l *NamedPipeListener) Addr() net.Addr {
	return localAddr{network: string(TransportNamedPipe), address: l.pipeName}
}

// ConfiguredSDDL returns the explicit SDDL applied to every pipe instance.
func (l *NamedPipeListener) ConfiguredSDDL() string { return l.sddl }

// SecurityDescriptorSDDL queries the live kernel DACL of the active named pipe
// handle via GetSecurityInfo.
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

// Accept waits for the next client connection on the Named Pipe.
func (l *NamedPipeListener) Accept() (net.Conn, error) {
	if !l.acquireCloseEvent() {
		return nil, net.ErrClosed
	}
	defer l.releaseCloseEvent()
	if l.closed.Load() {
		return nil, net.ErrClosed
	}

	h, err := l.takeNextHandle()
	if err != nil {
		return nil, err
	}

	connectEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("ipc: connect event: %w", err)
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
			_ = windows.CancelIoEx(h, ov)
			var n uint32
			_ = windows.GetOverlappedResult(h, ov, &n, true)
			_ = windows.CloseHandle(h)
			return nil, net.ErrClosed
		}
		var n uint32
		if gerr := windows.GetOverlappedResult(h, ov, &n, false); gerr != nil {
			_ = windows.CloseHandle(h)
			if l.closed.Load() {
				return nil, net.ErrClosed
			}
			return nil, fmt.Errorf("ipc: ConnectNamedPipe result: %w", gerr)
		}
	default:
		_ = windows.CloseHandle(h)
		if l.closed.Load() {
			return nil, net.ErrClosed
		}
		return nil, fmt.Errorf("ipc: ConnectNamedPipe: %w", err)
	}

	// Pre-create the next pipe instance immediately to avoid client gaps.
	if !l.closed.Load() {
		if nextH, _, cerr := createPipeInstance(l.pipeName, false); cerr == nil {
			l.mu.Lock()
			if l.closed.Load() {
				l.mu.Unlock()
				_ = windows.CloseHandle(nextH)
			} else {
				l.pendingHandle = nextH
				l.inspectHandle = nextH
				l.mu.Unlock()
			}
		}
	}

	return newWinPipeConn(h, l.pipeName, true)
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

// Close stops accepting new pipe connections and releases idle pipe handles.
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

// Dial connects a JSON-RPC 2.0 client to a local Windows Named Pipe.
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

// DialNamedPipe opens a client connection to pipeName using overlapped I/O.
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

	readMu  sync.Mutex
	writeMu sync.Mutex
	readOv  *windows.Overlapped
	writeOv *windows.Overlapped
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
		handle:     h,
		pipeName:   pipeName,
		serverSide: serverSide,
		closeEvent: closeEv,
		readEvent:  readEv,
		writeEvent: writeEv,
		readOv:     &windows.Overlapped{HEvent: readEv},
		writeOv:    &windows.Overlapped{HEvent: writeEv},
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
	var n uint32
	err := windows.ReadFile(c.handle, p, &n, c.readOv)
	return c.finishOverlapped(c.readOv, c.readEvent, n, err, timeoutMs, true)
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
	var n uint32
	err := windows.WriteFile(c.handle, p, &n, c.writeOv)
	return c.finishOverlapped(c.writeOv, c.writeEvent, n, err, timeoutMs, false)
}

func (c *winPipeConn) finishOverlapped(
	ov *windows.Overlapped,
	ioEvent windows.Handle,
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

	ev, werr := windows.WaitForMultipleObjects(
		[]windows.Handle{ioEvent, c.closeEvent}, false, timeoutMs,
	)
	if werr != nil {
		_ = windows.CancelIoEx(c.handle, ov)
		var n uint32
		_ = windows.GetOverlappedResult(c.handle, ov, &n, true)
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
		_ = windows.CancelIoEx(c.handle, ov)
		var n uint32
		_ = windows.GetOverlappedResult(c.handle, ov, &n, true)
		return 0, net.ErrClosed
	case winWaitTimeout:
		_ = windows.CancelIoEx(c.handle, ov)
		var n uint32
		gerr := windows.GetOverlappedResult(c.handle, ov, &n, true)
		if gerr == nil && n > 0 {
			return int(n), nil
		}
		return 0, os.ErrDeadlineExceeded
	default:
		_ = windows.CancelIoEx(c.handle, ov)
		var n uint32
		_ = windows.GetOverlappedResult(c.handle, ov, &n, true)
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

func (c *winPipeConn) SetReadDeadline(t time.Time) error {
	if t.IsZero() {
		c.readDeadline.Store(0)
	} else {
		c.readDeadline.Store(t.UnixNano())
	}
	return nil
}

func (c *winPipeConn) SetWriteDeadline(t time.Time) error {
	if t.IsZero() {
		c.writeDeadline.Store(0)
	} else {
		c.writeDeadline.Store(t.UnixNano())
	}
	return nil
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

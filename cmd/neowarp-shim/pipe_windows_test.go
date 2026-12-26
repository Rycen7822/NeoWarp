//go:build windows

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

const (
	testPipeAccessDuplex   = 0x00000003
	testPipeTypeByte       = 0x00000000
	testPipeReadmodeByte   = 0x00000000
	testPipeWait           = 0x00000000
	testErrorPipeConnected = syscall.Errno(535)
)

var (
	procTestCreateNamedPipe     = kernel32DLL.NewProc("CreateNamedPipeW")
	procTestConnectNamedPipe    = kernel32DLL.NewProc("ConnectNamedPipe")
	procTestDisconnectNamedPipe = kernel32DLL.NewProc("DisconnectNamedPipe")
)

func createTestNamedPipeServer(t *testing.T, pipeName string, maxInstances uint32) syscall.Handle {
	t.Helper()
	namePtr, err := syscall.UTF16PtrFromString(pipeName)
	if err != nil {
		t.Fatalf("UTF16PtrFromString: %v", err)
	}
	r1, _, callErr := procTestCreateNamedPipe.Call(
		uintptr(unsafe.Pointer(namePtr)),
		uintptr(testPipeAccessDuplex|syscall.FILE_FLAG_OVERLAPPED),
		uintptr(testPipeTypeByte|testPipeReadmodeByte|testPipeWait),
		uintptr(maxInstances),
		65536,
		65536,
		0,
		0,
	)
	h := syscall.Handle(r1)
	if h == syscall.InvalidHandle || h == 0 {
		t.Fatalf("CreateNamedPipeW(%s): %v", pipeName, callErr)
	}
	return h
}

func acceptTestNamedPipe(h syscall.Handle, stopCh <-chan struct{}) error {
	ev, err := winCreateEvent(true, false)
	if err != nil {
		return err
	}
	defer func() { _ = syscall.CloseHandle(ev) }()

	ov := &syscall.Overlapped{HEvent: ev}
	var pinner runtime.Pinner
	pinner.Pin(ov)
	defer pinner.Unpin()
	r1, _, callErr := procTestConnectNamedPipe.Call(uintptr(h), uintptr(unsafe.Pointer(ov)))
	if r1 != 0 || errors.Is(callErr, testErrorPipeConnected) {
		return nil
	}
	if !errors.Is(callErr, syscall.ERROR_IO_PENDING) {
		return callErr
	}
	done := make(chan error, 1)
	go func() {
		var n uint32
		done <- winGetOverlappedResult(h, ov, &n, true)
	}()
	select {
	case err := <-done:
		return err
	case <-stopCh:
		_ = winCancelIoEx(h, ov)
		<-done
		return context.Canceled
	}
}

func TestPipeDrainNotifierRetriesOnPipeBusy(t *testing.T) {
	pipeName := fmt.Sprintf(`\\.\pipe\neowarp-shim-busy-%d-%d`, os.Getpid(), time.Now().UnixNano())
	srvHandle := createTestNamedPipeServer(t, pipeName, 1)
	stopCh := make(chan struct{})
	defer close(stopCh)

	firstConnected := make(chan struct{})
	releaseFirst := make(chan struct{})
	srvErrCh := make(chan error, 1)

	go func() {
		defer func() {
			_, _, _ = procTestDisconnectNamedPipe.Call(uintptr(srvHandle))
			_ = syscall.CloseHandle(srvHandle)
		}()
		if err := acceptTestNamedPipe(srvHandle, stopCh); err != nil {
			srvErrCh <- fmt.Errorf("accept first: %w", err)
			return
		}
		close(firstConnected)
		<-releaseFirst
		_, _, _ = procTestDisconnectNamedPipe.Call(uintptr(srvHandle))

		if err := acceptTestNamedPipe(srvHandle, stopCh); err != nil {
			srvErrCh <- fmt.Errorf("accept second: %w", err)
			return
		}
		conn, err := newOverlappedPipe(srvHandle)
		if err != nil {
			srvErrCh <- fmt.Errorf("wrap second: %w", err)
			return
		}
		defer func() {
			_ = syscall.CloseHandle(conn.readEvent)
			_ = syscall.CloseHandle(conn.writeEvent)
			_ = syscall.CloseHandle(conn.closeEvent)
		}()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		r := bufio.NewReader(conn)
		line1, err := r.ReadBytes('\n')
		if err != nil {
			srvErrCh <- fmt.Errorf("read hello: %w", err)
			return
		}
		var req1 shimRPCRequest
		if err := json.Unmarshal(line1, &req1); err != nil || req1.Method != "rpc.hello" {
			srvErrCh <- fmt.Errorf("unexpected first req: %q err=%v", string(line1), err)
			return
		}
		if _, err := conn.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"apiVersion":"1","server":"neowarpd"}}` + "\n")); err != nil {
			srvErrCh <- fmt.Errorf("write hello: %w", err)
			return
		}
		line2, err := r.ReadBytes('\n')
		if err != nil {
			srvErrCh <- fmt.Errorf("read drain: %w", err)
			return
		}
		var req2 shimRPCRequest
		if err := json.Unmarshal(line2, &req2); err != nil || req2.Method != "daemon.drain" {
			srvErrCh <- fmt.Errorf("unexpected second req: %q err=%v", string(line2), err)
			return
		}
		if _, err := conn.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"drained_cleanly":true,"writer_lock_released":true}}` + "\n")); err != nil {
			srvErrCh <- fmt.Errorf("write drain: %w", err)
			return
		}
		srvErrCh <- nil
	}()

	holder, err := openDrainPipe(context.Background(), pipeName)
	if err != nil {
		t.Fatalf("open holder client: %v", err)
	}
	<-firstConnected

	type drainOut struct {
		res DrainHandoffResult
		err error
	}
	resCh := make(chan drainOut, 1)
	go func() {
		res, err := RunDrainHandoff(DrainHandoffOptions{
			PipeName:      pipeName,
			TargetVersion: "1.0.0-alpha.2",
			Timeout:       3 * time.Second,
		}, PipeDrainNotifier{})
		resCh <- drainOut{res: res, err: err}
	}()

	time.Sleep(80 * time.Millisecond)
	_ = holder.Close()
	close(releaseFirst)

	select {
	case out := <-resCh:
		if out.err != nil {
			t.Fatalf("RunDrainHandoff failed after ERROR_PIPE_BUSY retry: %v", out.err)
		}
		if out.res.Status != "drained" {
			t.Fatalf("status = %q, want drained", out.res.Status)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for busy pipe retry")
	}

	if err := <-srvErrCh; err != nil {
		t.Fatalf("mock pipe server error: %v", err)
	}
}

func TestPipeDrainNotifierTimeoutDoesNotHang(t *testing.T) {
	pipeName := fmt.Sprintf(`\\.\pipe\neowarp-shim-stall-%d-%d`, os.Getpid(), time.Now().UnixNano())
	srvHandle := createTestNamedPipeServer(t, pipeName, 1)
	stopCh := make(chan struct{})
	srvDone := make(chan struct{})

	go func() {
		defer close(srvDone)
		defer func() {
			_, _, _ = procTestDisconnectNamedPipe.Call(uintptr(srvHandle))
			_ = syscall.CloseHandle(srvHandle)
		}()
		if err := acceptTestNamedPipe(srvHandle, stopCh); err != nil {
			return
		}
		conn, err := newOverlappedPipe(srvHandle)
		if err != nil {
			return
		}
		defer func() {
			_ = syscall.CloseHandle(conn.readEvent)
			_ = syscall.CloseHandle(conn.writeEvent)
			_ = syscall.CloseHandle(conn.closeEvent)
		}()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		r := bufio.NewReader(conn)
		if _, err := r.ReadBytes('\n'); err != nil {
			return
		}
		_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"apiVersion":"1","server":"neowarpd"}}` + "\n"))
		_, _ = r.ReadBytes('\n')
		<-stopCh
	}()

	start := time.Now()
	_, err := RunDrainHandoff(DrainHandoffOptions{
		PipeName:      pipeName,
		TargetVersion: "1.0.0-alpha.2",
		Timeout:       200 * time.Millisecond,
	}, PipeDrainNotifier{})
	elapsed := time.Since(start)

	close(stopCh)
	select {
	case <-srvDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stalled pipe server failed to shut down")
	}

	if err == nil {
		t.Fatal("expected timeout error from stalled daemon pipe, got nil")
	}
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected deadline error, got %v", err)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("RunDrainHandoff hung beyond timeout: elapsed=%v", elapsed)
	}
}

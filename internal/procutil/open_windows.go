//go:build windows

package procutil

import (
	"context"
	"fmt"
	"syscall"
	"unsafe"
)

const swShowNormal uintptr = 1

var (
	shell32DLL    = syscall.NewLazyDLL("shell32.dll")
	shellExecuteW = shell32DLL.NewProc("ShellExecuteW")
)

func executeOpen(_ context.Context, spec OpenSpec) error {
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(spec.Target)
	if err != nil {
		return err
	}
	// Pass lpParameters = nil so Windows resolves the file association directly
	// without invoking cmd.exe or interpreting any shell metacharacters.
	ret, _, callErr := shellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		0,
		0,
		swShowNormal,
	)
	if ret <= 32 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return fmt.Errorf("procutil: ShellExecuteW failed (code %d): %w", ret, callErr)
		}
		return fmt.Errorf("procutil: ShellExecuteW failed with code %d", ret)
	}
	return nil
}

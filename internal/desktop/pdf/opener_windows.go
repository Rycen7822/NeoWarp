//go:build windows

package pdf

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

func executeSystemOpen(ctx context.Context, spec SystemOpenSpec) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(spec.Target)
	if err != nil {
		return err
	}
	// lpParameters is nil so Windows opens the PDF directly via file association
	// without invoking cmd.exe or interpreting shell metacharacters.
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
			return fmt.Errorf("pdf: ShellExecuteW failed (code %d): %w", ret, callErr)
		}
		return fmt.Errorf("pdf: ShellExecuteW failed with code %d", ret)
	}
	return nil
}

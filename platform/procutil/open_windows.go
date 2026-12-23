//go:build windows

package procutil

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"
)

const swShowNormal uintptr = 1

var (
	shell32DLL    = syscall.NewLazyDLL("shell32.dll")
	shellExecuteW = shell32DLL.NewProc("ShellExecuteW")
)

func executeOpen(ctx context.Context, spec OpenSpec) error {
	if spec.Method == "explorer" || spec.Method == "explorer_select" {
		if strings.ContainsAny(spec.Target, "\"") {
			return fmt.Errorf("%w: target contains quote character", ErrInvalidOpenTarget)
		}
		if ctx == nil {
			ctx = context.Background()
		}
		cmd := exec.CommandContext(ctx, "explorer.exe")
		cmdLine := `explorer.exe "` + spec.Target + `"`
		if spec.Method == "explorer_select" {
			cmdLine = `explorer.exe /select,"` + spec.Target + `"`
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: cmdLine}
		return cmd.Start()
	}
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(spec.Target)
	if err != nil {
		return err
	}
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

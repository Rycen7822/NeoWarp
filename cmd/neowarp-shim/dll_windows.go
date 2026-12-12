//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	kernel32DLL         = syscall.NewLazyDLL("kernel32.dll")
	procSetDllDirectory = kernel32DLL.NewProc("SetDllDirectoryW")
	procGetDllDirectory = kernel32DLL.NewProc("GetDllDirectoryW")
)

// HardenProcessDLLSearch removes the current working directory from the
// Windows DLL search order by calling SetDllDirectoryW("").
func HardenProcessDLLSearch() error {
	empty, err := syscall.UTF16PtrFromString("")
	if err != nil {
		return err
	}
	r1, _, callErr := procSetDllDirectory.Call(uintptr(unsafe.Pointer(empty)))
	if r1 == 0 {
		return fmt.Errorf("SetDllDirectoryW(\"\"): %w", callErr)
	}
	return nil
}

// SetSafeDLLDirectory restricts the Windows DLL search directory strictly to
// versionDir (an existing absolute path) and excludes the current working directory.
func SetSafeDLLDirectory(versionDir string) error {
	if !filepath.IsAbs(versionDir) {
		return fmt.Errorf("SetSafeDLLDirectory requires absolute path, got %q", versionDir)
	}
	clean := filepath.Clean(versionDir)
	info, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("stat DLL directory %s: %w", clean, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("DLL directory is not a directory: %s", clean)
	}
	ptr, err := syscall.UTF16PtrFromString(clean)
	if err != nil {
		return fmt.Errorf("encode DLL directory %s: %w", clean, err)
	}
	r1, _, callErr := procSetDllDirectory.Call(uintptr(unsafe.Pointer(ptr)))
	if r1 == 0 {
		return fmt.Errorf("SetDllDirectoryW(%s): %w", clean, callErr)
	}
	return nil
}

// GetSafeDLLDirectory queries the active Win32 DLL directory via GetDllDirectoryW.
func GetSafeDLLDirectory() (string, error) {
	needed, _, callErr := procGetDllDirectory.Call(0, 0)
	if needed == 0 {
		if errno, ok := callErr.(syscall.Errno); ok && errno != 0 {
			return "", fmt.Errorf("GetDllDirectoryW size: %w", errno)
		}
		return "", nil
	}
	buf := make([]uint16, needed+1)
	n, _, callErr := procGetDllDirectory.Call(
		uintptr(len(buf)),
		uintptr(unsafe.Pointer(&buf[0])),
	)
	if n == 0 {
		return "", fmt.Errorf("GetDllDirectoryW read: %w", callErr)
	}
	return syscall.UTF16ToString(buf[:n]), nil
}

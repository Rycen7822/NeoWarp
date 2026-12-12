//go:build windows

package store

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	kernel32DLL        = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeExW = kernel32DLL.NewProc("GetDiskFreeSpaceExW")
)

func defaultFreeDiskSpace(path string) (uint64, error) {
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, fmt.Errorf("utf16 path %q: %w", path, err)
	}
	var freeBytesAvailable uint64
	var totalBytes uint64
	var totalFreeBytes uint64

	r1, _, callErr := procGetDiskFreeExW.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeBytesAvailable)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFreeBytes)),
	)
	if r1 == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return 0, fmt.Errorf("GetDiskFreeSpaceExW(%q): %w", path, callErr)
		}
		return 0, fmt.Errorf("GetDiskFreeSpaceExW(%q) failed", path)
	}
	return freeBytesAvailable, nil
}

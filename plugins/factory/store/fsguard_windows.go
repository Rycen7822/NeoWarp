//go:build windows

package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	winDriveUnknown   = 0
	winDriveNoRootDir = 1
	winDriveRemote    = 4
)

var (
	kernel32DLL         = syscall.NewLazyDLL("kernel32.dll")
	procGetDriveTypeW   = kernel32DLL.NewProc("GetDriveTypeW")
	procGetVolPathNameW = kernel32DLL.NewProc("GetVolumePathNameW")
	procGetDiskFreeExW  = kernel32DLL.NewProc("GetDiskFreeSpaceExW")
)

func checkPlatformFS(existingPath string) error {
	if IsNetworkPathSyntax(existingPath) {
		return fmt.Errorf("%w: UNC path %q", ErrNetworkFilesystem, existingPath)
	}
	root := resolveWindowsVolumeRoot(existingPath)
	if IsNetworkPathSyntax(root) {
		return fmt.Errorf("%w: remote volume %q", ErrNetworkFilesystem, root)
	}
	rootPtr, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return fmt.Errorf("%w: invalid path %q: %v", ErrNetworkFilesystem, root, err)
	}
	driveType, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(rootPtr)))
	switch uint32(driveType) {
	case winDriveRemote:
		return fmt.Errorf("%w: DRIVE_REMOTE for %q", ErrNetworkFilesystem, existingPath)
	case winDriveUnknown, winDriveNoRootDir:
		return fmt.Errorf("%w: unverified drive type %d for %q", ErrNetworkFilesystem, driveType, existingPath)
	default:
		return nil
	}
}

func resolveWindowsVolumeRoot(path string) string {
	srcPtr, err := syscall.UTF16PtrFromString(path)
	if err == nil {
		buf := make([]uint16, len(path)+64)
		r1, _, _ := procGetVolPathNameW.Call(
			uintptr(unsafe.Pointer(srcPtr)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
		)
		if r1 != 0 {
			if resolved := syscall.UTF16ToString(buf); resolved != "" {
				return resolved
			}
		}
	}
	vol := filepath.VolumeName(path)
	if vol != "" && !strings.HasSuffix(vol, `\`) {
		vol += `\`
	}
	return vol
}

func platformFreeDiskBytes(existingDir string) (uint64, error) {
	ptr, err := syscall.UTF16PtrFromString(existingDir)
	if err != nil {
		return 0, err
	}
	var freeAvail, totalBytes, totalFree uint64
	r1, _, callErr := procGetDiskFreeExW.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r1 == 0 {
		return 0, fmt.Errorf("GetDiskFreeSpaceExW(%q): %w", existingDir, callErr)
	}
	return freeAvail, nil
}

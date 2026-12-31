//go:build windows

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	winProcessQueryLimitedInfo     uint32        = 0x1000
	winStatusStillActive           uint32        = 259
	winErrorAccessDenied           syscall.Errno = 5
	winErrorInvalidParameter       syscall.Errno = 87
	winJobBasicAccountingInfoClass uintptr       = 1
)

var (
	winKernel32DLL            = syscall.NewLazyDLL("kernel32.dll")
	procWinQueryInfoJobObject = winKernel32DLL.NewProc("QueryInformationJobObject")
	procWinIsProcessInJob     = winKernel32DLL.NewProc("IsProcessInJob")
	winHostHashOnce           sync.Once
	winHostHashVal            string
)

type winJobBasicAccountingInfo struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

// CurrentProcessSpaceHash returns the Windows host+MachineGuid SHA-256 hash for PID proofs.
func CurrentProcessSpaceHash() string {
	winHostHashOnce.Do(func() {
		winHostHashVal = computeWindowsProcessSpaceHash()
	})
	return winHostHashVal
}

// DefaultProcessProbe builds a native Windows probe using GetProcessTimes (100ns) and Job Objects.
func DefaultProcessProbe(
	bootID string,
	leaseFn func(ctx context.Context, bootID string, touchedAtMS int64) (ControllerInstanceState, error),
) ProcessProbe {
	return ProcessProbe{
		BootID:             bootID,
		HostHash:           CurrentProcessSpaceHash(),
		StartPrecisionMS:   1,
		PIDExists:          windowsPIDExists,
		ReadStartedAtMS:    windowsProcessStartTimeMS,
		ReadStartedAt100ns: windowsProcessStartTime100ns,
		WindowsJobActive:   windowsJobObjectActive,
		ControllerLease:    leaseFn,
	}
}

// CurrentProcessStartTimeMS returns this process's Windows creation timestamp in Unix ms.
func CurrentProcessStartTimeMS() (int64, error) {
	return windowsProcessStartTimeMS(os.Getpid())
}

// CurrentProcessStartTime100ns returns this process's exact 100ns Windows FILETIME creation stamp.
func CurrentProcessStartTime100ns() (int64, error) {
	return windowsProcessStartTime100ns(os.Getpid())
}

func computeWindowsProcessSpaceHash() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return UnknownProcessSpace
	}
	guid := readWindowsMachineGUID()
	if guid == "" {
		return UnknownProcessSpace
	}
	sum := sha256.Sum256([]byte("windows\x00" + strings.ToLower(strings.TrimSpace(host)) + "\x00" + guid))
	return hex.EncodeToString(sum[:])[:32]
}

func readWindowsMachineGUID() string {
	subkey, err := syscall.UTF16PtrFromString(`SOFTWARE\Microsoft\Cryptography`)
	if err != nil {
		return ""
	}
	var key syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, subkey, 0, syscall.KEY_READ, &key); err != nil {
		return ""
	}
	defer func() { _ = syscall.RegCloseKey(key) }()

	valName, err := syscall.UTF16PtrFromString("MachineGuid")
	if err != nil {
		return ""
	}
	var valType uint32
	buf := make([]uint16, 128)
	bufLen := uint32(len(buf) * 2)
	if err := syscall.RegQueryValueEx(key, valName, nil, &valType, (*byte)(unsafe.Pointer(&buf[0])), &bufLen); err != nil {
		return ""
	}
	n := int(bufLen / 2)
	if n > len(buf) {
		n = len(buf)
	}
	return strings.ToLower(strings.TrimSpace(syscall.UTF16ToString(buf[:n])))
}

func windowsPIDExists(pid int) (bool, error) {
	if pid <= 0 {
		return false, nil
	}
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		if errors.Is(err, winErrorInvalidParameter) {
			return false, nil
		}
		if errors.Is(err, winErrorAccessDenied) {
			return true, nil
		}
		return false, err
	}
	defer func() { _ = syscall.CloseHandle(h) }()

	var exitCode uint32
	if err := syscall.GetExitCodeProcess(h, &exitCode); err != nil {
		return false, err
	}
	return exitCode == winStatusStillActive, nil
}

func windowsProcessStartTime100ns(pid int) (int64, error) {
	ft, err := windowsProcessCreationFiletime(pid)
	if err != nil {
		return 0, err
	}
	return (int64(ft.HighDateTime) << 32) | int64(ft.LowDateTime), nil
}

func windowsProcessStartTimeMS(pid int) (int64, error) {
	ft, err := windowsProcessCreationFiletime(pid)
	if err != nil {
		return 0, err
	}
	ns := ft.Nanoseconds()
	if ns <= 0 {
		return 0, fmt.Errorf("invalid creation time for pid %d", pid)
	}
	return ns / int64(time.Millisecond), nil
}

func windowsProcessCreationFiletime(pid int) (syscall.Filetime, error) {
	if pid <= 0 {
		return syscall.Filetime{}, fmt.Errorf("invalid pid %d", pid)
	}
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return syscall.Filetime{}, err
	}
	defer func() { _ = syscall.CloseHandle(h) }()

	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return syscall.Filetime{}, err
	}
	if creation.HighDateTime == 0 && creation.LowDateTime == 0 {
		return syscall.Filetime{}, fmt.Errorf("zero creation time for pid %d", pid)
	}
	return creation, nil
}

func windowsJobObjectActive(jobHandle uintptr, pid int) (bool, bool) {
	if jobHandle == 0 {
		return false, false
	}
	var info winJobBasicAccountingInfo
	var retLen uint32
	r1, _, _ := procWinQueryInfoJobObject.Call(
		jobHandle,
		winJobBasicAccountingInfoClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r1 == 0 {
		return false, false
	}
	if info.ActiveProcesses > 0 {
		return true, true
	}
	if pid > 0 {
		hProc, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
		if err == nil {
			var inJob int32
			r2, _, _ := procWinIsProcessInJob.Call(uintptr(hProc), jobHandle, uintptr(unsafe.Pointer(&inJob)))
			_ = syscall.CloseHandle(hProc)
			if r2 != 0 && inJob != 0 {
				return true, true
			}
		}
	}
	return false, true
}

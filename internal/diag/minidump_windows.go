//go:build windows

package diag

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var (
	modKernel32                     = syscall.NewLazyDLL("kernel32.dll")
	modDbghelp                      = syscall.NewLazyDLL("dbghelp.dll")
	procAddVectoredExceptionHandler = modKernel32.NewProc("AddVectoredExceptionHandler")
	procRemoveVectoredExceptionHdlr = modKernel32.NewProc("RemoveVectoredExceptionHandler")
	procGetModuleHandleExW          = modKernel32.NewProc("GetModuleHandleExW")
	procGetModuleFileNameW          = modKernel32.NewProc("GetModuleFileNameW")
	procGetCurrentProcess           = modKernel32.NewProc("GetCurrentProcess")
	procGetCurrentProcessId         = modKernel32.NewProc("GetCurrentProcessId")
	procGetCurrentThreadId          = modKernel32.NewProc("GetCurrentThreadId")
	procTerminateProcess            = modKernel32.NewProc("TerminateProcess")
	procSetErrorMode                = modKernel32.NewProc("SetErrorMode")
	procRaiseException              = modKernel32.NewProc("RaiseException")
	procMiniDumpWriteDump           = modDbghelp.NewProc("MiniDumpWriteDump")
)

const (
	excAccessViolation uint32  = 0xC0000005
	excInPageError     uint32  = 0xC0000006
	excIllegalInsn     uint32  = 0xC000001D
	excIntDivideByZero uint32  = 0xC0000094
	excStackOverflow   uint32  = 0xC00000FD
	excContinueSearch  uintptr = 0

	getModuleFromAddress     = 0x00000004
	getModuleUnchangedRefCnt = 0x00000002
	miniDumpNormal           = 0x00000000
)

type winExceptionRecord struct {
	ExceptionCode        uint32
	ExceptionFlags       uint32
	ExceptionRecord      *winExceptionRecord
	ExceptionAddress     uintptr
	NumberParameters     uint32
	_                    uint32
	ExceptionInformation [15]uintptr
}

type winExceptionPointers struct {
	ExceptionRecord *winExceptionRecord
	ContextRecord   uintptr
}

type nativeHandlerEntry struct {
	id         uint64
	handle     uintptr
	selfModule uintptr
	reporter   *FileReporter
	entered    atomic.Bool
}

var (
	vehMu               sync.Mutex
	vehCallbackPtr      uintptr
	vehNextID           uint64
	vehStack            []*nativeHandlerEntry
	activeNativeHandler atomic.Pointer[nativeHandlerEntry]
)

// NativeHandlerSupported reports whether this OS supports native FFI crash
// minidump capture via InstallNativeHandler.
func NativeHandlerSupported() bool {
	return true
}

func installNativeHandler(r *FileReporter) (func(), error) {
	if err := procAddVectoredExceptionHandler.Find(); err != nil {
		return nil, fmt.Errorf("diag: AddVectoredExceptionHandler unavailable: %w", err)
	}
	if err := procRemoveVectoredExceptionHdlr.Find(); err != nil {
		return nil, fmt.Errorf("diag: RemoveVectoredExceptionHandler unavailable: %w", err)
	}

	var selfMod uintptr
	ret, _, _ := procGetModuleHandleExW.Call(0, 0, uintptr(unsafe.Pointer(&selfMod)))
	if ret == 0 {
		selfMod = 0
	}

	vehMu.Lock()
	if vehCallbackPtr == 0 {
		vehCallbackPtr = syscall.NewCallback(nativeVEHCallback)
	}
	// First=0 installs at the tail of the VEH chain after Go's own exceptiontramp
	// so Go nil-pointer panics are handled natively by Go runtime (avoiding
	// cgocallback exitsyscall crashes), while non-Go native FFI exceptions (e.g.
	// libghostty-vt or D3D11) pass through Go's VEH and reach our handler before
	// SEH and Go's lastcontinuehandler abort the process.
	handle, _, callErr := procAddVectoredExceptionHandler.Call(0, vehCallbackPtr)
	if handle == 0 {
		vehMu.Unlock()
		return nil, fmt.Errorf("diag: AddVectoredExceptionHandler failed: %w", callErr)
	}

	vehNextID++
	entry := &nativeHandlerEntry{
		id:         vehNextID,
		handle:     handle,
		selfModule: selfMod,
		reporter:   r,
	}
	vehStack = append(vehStack, entry)
	activeNativeHandler.Store(entry)
	vehMu.Unlock()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			vehMu.Lock()
			defer vehMu.Unlock()
			_, _, _ = procRemoveVectoredExceptionHdlr.Call(entry.handle)
			for i := len(vehStack) - 1; i >= 0; i-- {
				if vehStack[i].id == entry.id {
					vehStack = append(vehStack[:i], vehStack[i+1:]...)
					break
				}
			}
			if len(vehStack) > 0 {
				activeNativeHandler.Store(vehStack[len(vehStack)-1])
			} else {
				activeNativeHandler.Store(nil)
			}
		})
	}
	return cleanup, nil
}

func nativeVEHCallback(ep *winExceptionPointers) uintptr {
	entry := activeNativeHandler.Load()
	if entry == nil || entry.reporter == nil || ep == nil || ep.ExceptionRecord == nil {
		return excContinueSearch
	}
	rec := ep.ExceptionRecord
	excName, fatal := classifyFatalNativeException(rec.ExceptionCode)
	if !fatal {
		return excContinueSearch
	}

	modBase, modPath := moduleForAddress(rec.ExceptionAddress)
	// Defense-in-depth: never intercept exceptions inside the main Go image.
	if modBase != 0 && entry.selfModule != 0 && modBase == entry.selfModule {
		return excContinueSearch
	}
	if !entry.entered.CompareAndSwap(false, true) {
		return excContinueSearch
	}

	captureNativeCrash(entry.reporter, rec, excName, modBase, modPath, uintptr(unsafe.Pointer(ep)))

	if entry.reporter.terminateOnNativeCrash {
		_, _, _ = procTerminateProcess.Call(currentProcessHandle(), uintptr(rec.ExceptionCode))
	}
	return excContinueSearch
}

func captureNativeCrash(
	r *FileReporter,
	rec *winExceptionRecord,
	excName string,
	modBase uintptr,
	modPath string,
	excPtrs uintptr,
) {
	pid, _, _ := procGetCurrentProcessId.Call()
	tid, _, _ := procGetCurrentThreadId.Call()
	ts := r.now().UTC()
	crashID := r.nextCrashID("native", ts)

	var rva uintptr
	if modBase != 0 && rec.ExceptionAddress >= modBase {
		rva = rec.ExceptionAddress - modBase
	}
	modName := filepath.Base(modPath)
	if modName == "" || modName == "." {
		modName = "unknown"
	}

	msg := formatNativeCrashMessage(rec, excName, modName, rva)
	environ := r.collectEnviron()

	var dumpPath string
	if err := os.MkdirAll(r.crashDir, 0o700); err == nil {
		candidate := filepath.Join(r.crashDir, crashID+".dmp")
		if _, err := writeMinidump(candidate, uint32(pid), uint32(tid), excPtrs); err == nil {
			_ = scrubBinaryFileInPlace(candidate, r.sanitizer, environ)
			dumpPath = candidate
		}
	}

	report := CrashReport{
		ID:            crashID,
		Kind:          CrashKindNativeAV,
		Timestamp:     ts,
		AppVersion:    r.appVersion,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		Message:       msg,
		ExceptionCode: rec.ExceptionCode,
		Module:        modName,
		MinidumpPath:  dumpPath,
		Environment:   environToMap(environ),
	}
	sanitized := r.sanitizeReport(report, environ)
	_, _ = r.writeSanitizedReport(context.Background(), sanitized)
}

func formatNativeCrashMessage(
	rec *winExceptionRecord,
	excName string,
	modName string,
	rva uintptr,
) string {
	base := fmt.Sprintf(
		"%s (0x%08X) at 0x%016X module=%s rva=0x%X",
		excName, rec.ExceptionCode, uint64(rec.ExceptionAddress), modName, uint64(rva),
	)
	if rec.ExceptionCode == excAccessViolation && rec.NumberParameters >= 2 {
		op := fmt.Sprintf("op_%d", rec.ExceptionInformation[0])
		switch rec.ExceptionInformation[0] {
		case 0:
			op = "read"
		case 1:
			op = "write"
		case 8:
			op = "dep_violation"
		}
		return fmt.Sprintf("%s access=%s target=0x%016X", base, op, uint64(rec.ExceptionInformation[1]))
	}
	return base
}

func classifyFatalNativeException(code uint32) (string, bool) {
	switch code {
	case excAccessViolation:
		return "EXCEPTION_ACCESS_VIOLATION", true
	case excInPageError:
		return "EXCEPTION_IN_PAGE_ERROR", true
	case excIllegalInsn:
		return "EXCEPTION_ILLEGAL_INSTRUCTION", true
	case excIntDivideByZero:
		return "EXCEPTION_INT_DIVIDE_BY_ZERO", true
	case excStackOverflow:
		return "EXCEPTION_STACK_OVERFLOW", true
	default:
		return "", false
	}
}

func moduleForAddress(addr uintptr) (uintptr, string) {
	flags := uintptr(getModuleFromAddress | getModuleUnchangedRefCnt)
	var base uintptr
	ret, _, _ := procGetModuleHandleExW.Call(flags, addr, uintptr(unsafe.Pointer(&base)))
	if ret == 0 || base == 0 {
		return 0, ""
	}
	var buf [512]uint16
	n, _, _ := procGetModuleFileNameW.Call(
		base,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if n == 0 {
		return base, ""
	}
	return base, syscall.UTF16ToString(buf[:n])
}

func currentProcessHandle() uintptr {
	h, _, _ := procGetCurrentProcess.Call()
	return h
}

func writeMinidump(path string, pid, tid uint32, excPtrs uintptr) (int64, error) {
	if err := procMiniDumpWriteDump.Find(); err != nil {
		return 0, fmt.Errorf("diag: MiniDumpWriteDump unavailable: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	var excParamPtr uintptr
	var mei64 [16]byte
	var mei32 [12]byte
	if excPtrs != 0 {
		// MINIDUMP_EXCEPTION_INFORMATION uses 4-byte packing (#include <pshpack4.h>).
		if unsafe.Sizeof(uintptr(0)) == 8 {
			binary.LittleEndian.PutUint32(mei64[0:4], tid)
			binary.LittleEndian.PutUint64(mei64[4:12], uint64(excPtrs))
			binary.LittleEndian.PutUint32(mei64[12:16], 0)
			excParamPtr = uintptr(unsafe.Pointer(&mei64[0]))
		} else {
			binary.LittleEndian.PutUint32(mei32[0:4], tid)
			binary.LittleEndian.PutUint32(mei32[4:8], uint32(excPtrs))
			binary.LittleEndian.PutUint32(mei32[8:12], 0)
			excParamPtr = uintptr(unsafe.Pointer(&mei32[0]))
		}
	}

	ret, _, callErr := procMiniDumpWriteDump.Call(
		currentProcessHandle(),
		uintptr(pid),
		f.Fd(),
		uintptr(miniDumpNormal),
		excParamPtr,
		0,
		0,
	)
	if ret == 0 {
		return 0, fmt.Errorf("diag: MiniDumpWriteDump failed: %w", callErr)
	}
	_ = f.Sync()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func hasActiveNativeHandler() bool {
	return activeNativeHandler.Load() != nil
}

func writeSelfMinidump(path string, sanitizer Sanitizer, environ []string) (int64, error) {
	pid, _, _ := procGetCurrentProcessId.Call()
	tid, _, _ := procGetCurrentThreadId.Call()
	n, err := writeMinidump(path, uint32(pid), uint32(tid), 0)
	if err != nil {
		return 0, err
	}
	if err := scrubBinaryFileInPlace(path, sanitizer, environ); err != nil {
		return n, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return n, err
	}
	return info.Size(), nil
}

func suppressWindowsErrorDialogsForTest() {
	const (
		semFailCriticalErrors = 0x0001
		semNoGPFaultErrorBox  = 0x0002
		semNoOpenFileErrorBox = 0x8000
	)
	_, _, _ = procSetErrorMode.Call(uintptr(
		semFailCriticalErrors | semNoGPFaultErrorBox | semNoOpenFileErrorBox,
	))
}

func raiseNativeAVForTest() {
	params := [2]uintptr{0, 0x1000}
	_, _, _ = procRaiseException.Call(
		uintptr(excAccessViolation),
		0,
		uintptr(len(params)),
		uintptr(unsafe.Pointer(&params[0])),
	)
}

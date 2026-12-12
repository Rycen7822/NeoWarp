//go:build windows

package extensions

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

var (
	kernel32DLL                  = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32DLL.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32DLL.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32DLL.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = kernel32DLL.NewProc("TerminateJobObject")
	procQueryInfoJobObject       = kernel32DLL.NewProc("QueryInformationJobObject")
)

const (
	jobObjectBasicAccountingInfoClass = 1
	jobObjectExtendedLimitInfoClass   = 9
	jobObjectLimitKillOnJobClose      = 0x00002000

	winProcessTerminate        = 0x0001
	winProcessSetQuota         = 0x0100
	winProcessQueryLimitedInfo = 0x1000
	winStatusStillActive       = 259
	winErrInvalidParameter     = syscall.Errno(87)

	winCreateNewProcessGroup = 0x00000200
	winCreateNoWindow        = 0x08000000
)

type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

type jobObjectBasicAccountingInformation struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

type processTree struct {
	mu     sync.Mutex
	handle syscall.Handle
	closed bool
}

func prepareProcessCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= winCreateNewProcessGroup | winCreateNoWindow
}

func newProcessTree() (*processTree, error) {
	h, _, err := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return nil, fmt.Errorf("extensions: CreateJobObjectW: %w", err)
	}
	handle := syscall.Handle(h)

	var info jobObjectExtendedLimitInformation
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r, _, err := procSetInformationJobObject.Call(
		uintptr(handle),
		jobObjectExtendedLimitInfoClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r == 0 {
		_ = syscall.CloseHandle(handle)
		return nil, fmt.Errorf("extensions: SetInformationJobObject(KILL_ON_JOB_CLOSE): %w", err)
	}
	return &processTree{handle: handle}, nil
}

func (p *processTree) Attach(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("extensions: invalid pid %d", pid)
	}
	hProc, err := syscall.OpenProcess(
		winProcessSetQuota|winProcessTerminate|winProcessQueryLimitedInfo,
		false,
		uint32(pid),
	)
	if err != nil {
		return fmt.Errorf("extensions: OpenProcess(%d): %w", pid, err)
	}
	defer func() { _ = syscall.CloseHandle(hProc) }()

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.handle == 0 {
		return nil
	}
	r, _, err := procAssignProcessToJobObject.Call(uintptr(p.handle), uintptr(hProc))
	if r == 0 {
		return fmt.Errorf("extensions: AssignProcessToJobObject(%d): %w", pid, err)
	}
	return nil
}

func (p *processTree) ActiveProcesses() (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.handle == 0 {
		return 0, true
	}
	var info jobObjectBasicAccountingInformation
	var retLen uint32
	r, _, _ := procQueryInfoJobObject.Call(
		uintptr(p.handle),
		jobObjectBasicAccountingInfoClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r == 0 {
		return 0, false
	}
	return int(info.ActiveProcesses), true
}

func (p *processTree) Kill() error {
	p.mu.Lock()
	if p.closed || p.handle == 0 {
		p.mu.Unlock()
		return nil
	}
	h := p.handle
	p.handle = 0
	p.closed = true
	p.mu.Unlock()

	var termErr error
	if r, _, err := procTerminateJobObject.Call(uintptr(h), 1); r == 0 {
		termErr = fmt.Errorf("extensions: TerminateJobObject: %w", err)
	}
	closeErr := syscall.CloseHandle(h)
	if termErr != nil {
		return termErr
	}
	return closeErr
}

func (p *processTree) Close() error {
	return p.Kill()
}

// IsProcessAlive reports whether an OS process with pid is currently running.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		if errors.Is(err, winErrInvalidParameter) {
			return false
		}
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()

	var exitCode uint32
	if err := syscall.GetExitCodeProcess(h, &exitCode); err != nil {
		return false
	}
	return exitCode == winStatusStillActive
}

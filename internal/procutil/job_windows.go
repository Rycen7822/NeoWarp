//go:build windows

package procutil

import (
	"fmt"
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
	procIsProcessInJob           = kernel32DLL.NewProc("IsProcessInJob")
)

const (
	jobObjectBasicAccountingInfoClass = 1
	jobObjectExtendedLimitInfoClass   = 9
	jobObjectLimitBreakawayOK         = 0x00000800
	jobObjectLimitSilentBreakawayOK   = 0x00001000
	jobObjectLimitKillOnJobClose      = 0x00002000

	winProcessTerminate        = 0x0001
	winProcessSetQuota         = 0x0100
	winProcessQueryLimitedInfo = 0x1000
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

// Job owns an unnamed Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so closing or terminating deterministically
// reaps every assigned process and descendant.
type Job struct {
	mu     sync.Mutex
	handle syscall.Handle
	closed bool
}

// NewJob creates an unnamed Windows Job Object with KILL_ON_JOB_CLOSE.
func NewJob() (*Job, error) {
	h, _, err := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return nil, fmt.Errorf("procutil: CreateJobObjectW: %w", err)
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
		return nil, fmt.Errorf("procutil: SetInformationJobObject(KILL_ON_JOB_CLOSE): %w", err)
	}
	return &Job{handle: handle}, nil
}

// AssignProcess opens pid and assigns it (plus future descendants) to this Job.
func (j *Job) AssignProcess(pid int) error {
	if pid <= 0 {
		return ErrInvalidPID
	}
	hProc, err := syscall.OpenProcess(
		winProcessSetQuota|winProcessTerminate|winProcessQueryLimitedInfo,
		false,
		uint32(pid),
	)
	if err != nil {
		return fmt.Errorf("procutil: OpenProcess(%d): %w", pid, err)
	}
	defer func() { _ = syscall.CloseHandle(hProc) }()
	return j.AssignHandle(uintptr(hProc))
}

// AssignHandle assigns an existing Windows process handle to this Job.
func (j *Job) AssignHandle(processHandle uintptr) error {
	if processHandle == 0 {
		return ErrInvalidPID
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.handle == 0 {
		return ErrJobClosed
	}
	r, _, err := procAssignProcessToJobObject.Call(uintptr(j.handle), processHandle)
	if r == 0 {
		return fmt.Errorf("procutil: AssignProcessToJobObject: %w", err)
	}
	return nil
}

// ActiveProcessCount queries the Windows kernel for the live process count in j.
func (j *Job) ActiveProcessCount() (uint32, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.handle == 0 {
		return 0, nil
	}
	var info jobObjectBasicAccountingInformation
	var retLen uint32
	r, _, err := procQueryInfoJobObject.Call(
		uintptr(j.handle),
		jobObjectBasicAccountingInfoClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r == 0 {
		return 0, fmt.Errorf("procutil: QueryInformationJobObject: %w", err)
	}
	return info.ActiveProcesses, nil
}

// Terminate forcefully terminates all processes in the Job and closes it.
func (j *Job) Terminate(exitCode uint32) error {
	j.mu.Lock()
	if j.closed || j.handle == 0 {
		j.mu.Unlock()
		return nil
	}
	h := j.handle
	j.handle = 0
	j.closed = true
	j.mu.Unlock()

	var termErr error
	if r, _, err := procTerminateJobObject.Call(uintptr(h), uintptr(exitCode)); r == 0 {
		termErr = fmt.Errorf("procutil: TerminateJobObject: %w", err)
	}
	closeErr := syscall.CloseHandle(h)
	if termErr != nil {
		return termErr
	}
	return closeErr
}

// Close closes the Job handle, triggering KILL_ON_JOB_CLOSE. Safe to repeat.
func (j *Job) Close() error {
	j.mu.Lock()
	if j.closed || j.handle == 0 {
		j.mu.Unlock()
		return nil
	}
	h := j.handle
	j.handle = 0
	j.closed = true
	j.mu.Unlock()
	return syscall.CloseHandle(h)
}

// Closed reports whether Close or Terminate has already been called.
func (j *Job) Closed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closed
}

// CanBreakawayFromCurrentJob reports whether the current process belongs to a
// Windows Job Object that permits CREATE_BREAKAWAY_FROM_JOB.
func CanBreakawayFromCurrentJob() bool {
	curProc, err := syscall.GetCurrentProcess()
	if err != nil {
		return false
	}
	var inJob int32
	r, _, _ := procIsProcessInJob.Call(uintptr(curProc), 0, uintptr(unsafe.Pointer(&inJob)))
	if r == 0 || inJob == 0 {
		return false
	}
	var info jobObjectExtendedLimitInformation
	var retLen uint32
	r, _, _ = procQueryInfoJobObject.Call(
		0,
		jobObjectExtendedLimitInfoClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r == 0 {
		return false
	}
	mask := uint32(jobObjectLimitBreakawayOK | jobObjectLimitSilentBreakawayOK)
	return info.BasicLimitInformation.LimitFlags&mask != 0
}

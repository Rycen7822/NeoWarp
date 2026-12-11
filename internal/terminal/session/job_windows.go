//go:build windows

package session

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
)

const (
	jobObjectBasicAccountingInformationClass = 1
	jobObjectExtendedLimitInformationClass   = 9
	jobObjectLimitKillOnJobClose             = 0x00002000

	processTerminate               = 0x0001
	processSetQuota                = 0x0100
	processQueryLimitedInformation = 0x1000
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

// ProcessJob owns a per-session Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so closing a foreground terminal tab
// deterministically reaps its entire child/grandchild process tree while
// persistent neowarpd and runner sessions remain outside the job.
type ProcessJob struct {
	mu     sync.Mutex
	handle syscall.Handle
	closed bool
}

// NewProcessJob creates an unnamed Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE.
func NewProcessJob() (*ProcessJob, error) {
	h, _, err := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return nil, fmt.Errorf("session: CreateJobObjectW: %w", err)
	}
	handle := syscall.Handle(h)

	var info jobObjectExtendedLimitInformation
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r, _, err := procSetInformationJobObject.Call(
		uintptr(handle),
		jobObjectExtendedLimitInformationClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r == 0 {
		_ = syscall.CloseHandle(handle)
		return nil, fmt.Errorf("session: SetInformationJobObject(KILL_ON_JOB_CLOSE): %w", err)
	}
	return &ProcessJob{handle: handle}, nil
}

// AssignProcess opens pid with PROCESS_SET_QUOTA|PROCESS_TERMINATE and assigns
// it to the Windows Job Object. All descendant processes spawned by pid inherit
// job membership automatically.
func (j *ProcessJob) AssignProcess(pid int) error {
	if pid <= 0 {
		return ErrInvalidPID
	}
	hProc, err := syscall.OpenProcess(
		processSetQuota|processTerminate|processQueryLimitedInformation,
		false,
		uint32(pid),
	)
	if err != nil {
		return fmt.Errorf("session: OpenProcess(%d): %w", pid, err)
	}
	defer func() { _ = syscall.CloseHandle(hProc) }()
	return j.AssignHandle(uintptr(hProc))
}

// AssignHandle assigns an existing Windows process handle to the Job Object.
func (j *ProcessJob) AssignHandle(processHandle uintptr) error {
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
		return fmt.Errorf("session: AssignProcessToJobObject: %w", err)
	}
	return nil
}

// ActiveProcessCount queries the Windows kernel for the number of currently
// alive processes assigned to this Job Object.
func (j *ProcessJob) ActiveProcessCount() (uint32, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.handle == 0 {
		return 0, nil
	}
	var info jobObjectBasicAccountingInformation
	var retLen uint32
	r, _, err := procQueryInfoJobObject.Call(
		uintptr(j.handle),
		jobObjectBasicAccountingInformationClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r == 0 {
		return 0, fmt.Errorf("session: QueryInformationJobObject: %w", err)
	}
	return info.ActiveProcesses, nil
}

// Terminate explicitly terminates every process in the Job Object with exitCode
// and closes the job handle.
func (j *ProcessJob) Terminate(exitCode uint32) error {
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
		termErr = fmt.Errorf("session: TerminateJobObject: %w", err)
	}
	closeErr := syscall.CloseHandle(h)
	if termErr != nil {
		return termErr
	}
	return closeErr
}

// Close closes the Job Object handle, triggering JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
// to reap all foreground processes and descendants assigned to this job.
// Safe to call multiple times.
func (j *ProcessJob) Close() error {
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
func (j *ProcessJob) Closed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closed
}

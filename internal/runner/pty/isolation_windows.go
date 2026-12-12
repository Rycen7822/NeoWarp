//go:build windows

package pty

import (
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

	winCreateNewProcessGroup  = 0x00000200
	winCreateNoWindow         = 0x08000000
	winCreateBreakawayFromJob = 0x01000000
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

// SessionJob owns an independent per-session Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE. Because neowarp-pty-runner owns this Job
// Object independently from the GUI, GUI disconnect does not affect the session,
// while cancelling or closing the session deterministically reaps only its own
// process tree.
type SessionJob struct {
	mu     sync.Mutex
	handle syscall.Handle
	closed bool
}

// NewSessionJob creates an independent unnamed Windows Job Object configured
// with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE.
func NewSessionJob() (*SessionJob, error) {
	h, _, err := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return nil, fmt.Errorf("pty: CreateJobObjectW: %w", err)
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
		return nil, fmt.Errorf("pty: SetInformationJobObject(KILL_ON_JOB_CLOSE): %w", err)
	}
	return &SessionJob{handle: handle}, nil
}

// AssignProcess assigns pid (and all its future descendants) to this Job Object.
func (j *SessionJob) AssignProcess(pid int) error {
	if pid <= 0 {
		return ErrInvalidPID
	}
	hProc, err := syscall.OpenProcess(
		winProcessSetQuota|winProcessTerminate|winProcessQueryLimitedInfo,
		false,
		uint32(pid),
	)
	if err != nil {
		return fmt.Errorf("pty: OpenProcess(%d): %w", pid, err)
	}
	defer func() { _ = syscall.CloseHandle(hProc) }()

	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.handle == 0 {
		return ErrSessionJobClosed
	}
	r, _, err := procAssignProcessToJobObject.Call(uintptr(j.handle), uintptr(hProc))
	if r == 0 {
		return fmt.Errorf("pty: AssignProcessToJobObject(%d): %w", pid, err)
	}
	return nil
}

// ActiveProcessCount returns the number of live processes in this Job Object.
func (j *SessionJob) ActiveProcessCount() (uint32, error) {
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
		return 0, fmt.Errorf("pty: QueryInformationJobObject: %w", err)
	}
	return info.ActiveProcesses, nil
}

// Terminate forcefully terminates all processes in the Job Object and closes it.
func (j *SessionJob) Terminate(exitCode uint32) error {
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
		termErr = fmt.Errorf("pty: TerminateJobObject: %w", err)
	}
	closeErr := syscall.CloseHandle(h)
	if termErr != nil {
		return termErr
	}
	return closeErr
}

// Close closes the Job Object handle, triggering KILL_ON_JOB_CLOSE for this
// session's processes only. Safe to call multiple times.
func (j *SessionJob) Close() error {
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
func (j *SessionJob) Closed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closed
}

// PrepareDetachedCmd configures cmd to start in its own Windows process group
// (and breaks away from a parent Job Object when permitted) so a persistent
// runner survives GUI exit.
func PrepareDetachedCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	flags := uint32(winCreateNewProcessGroup | winCreateNoWindow)
	if canBreakawayFromCurrentJob() {
		flags |= winCreateBreakawayFromJob
	}
	cmd.SysProcAttr.CreationFlags |= flags
}

// StartDetachedCmd configures cmd with detached Windows creation flags and starts it.
func StartDetachedCmd(cmd *exec.Cmd) error {
	PrepareDetachedCmd(cmd)
	return cmd.Start()
}

func canBreakawayFromCurrentJob() bool {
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

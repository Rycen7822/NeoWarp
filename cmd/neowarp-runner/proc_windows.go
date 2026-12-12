//go:build windows

package main

import (
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	modKernel32Proc             = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW        = modKernel32Proc.NewProc("CreateJobObjectW")
	procSetInformationJobObject = modKernel32Proc.NewProc("SetInformationJobObject")
	procAssignProcessToJobObj   = modKernel32Proc.NewProc("AssignProcessToJobObject")
	procTerminateJobObject      = modKernel32Proc.NewProc("TerminateJobObject")
)

const (
	jobObjectExtendedLimitInformationClass = 9
	jobObjectLimitKillOnJobClose           = 0x00002000
	processSetQuota                        = 0x0100
	processTerminate                       = 0x0001
	processQueryLimitedInfo                = 0x1000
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

func buildShellCommand(script string) *exec.Cmd {
	comspec := os.Getenv("ComSpec")
	if comspec == "" {
		comspec = "cmd.exe"
	}
	cmd := exec.Command(comspec)
	quoted := comspec
	if strings.Contains(comspec, " ") {
		quoted = `"` + comspec + `"`
	}
	// Pass raw Windows cmd.exe /d /s /c command line cleanly.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: quoted + ` /d /s /c "` + script + `"`,
	}
	return cmd
}

func configureProcessGroup(_ *exec.Cmd) {}

type processGroup struct {
	mu     sync.Mutex
	job    syscall.Handle
	proc   *os.Process
	closed bool
	killed bool
}

func attachProcessGroup(cmd *exec.Cmd) *processGroup {
	pg := &processGroup{proc: cmd.Process}
	if cmd.Process == nil || cmd.Process.Pid <= 0 {
		return pg
	}
	jobHandle, _, _ := procCreateJobObjectW.Call(0, 0)
	if jobHandle == 0 {
		return pg
	}
	var info jobObjectExtendedLimitInformation
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r1, _, _ := procSetInformationJobObject.Call(
		jobHandle,
		jobObjectExtendedLimitInformationClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r1 == 0 {
		_ = syscall.CloseHandle(syscall.Handle(jobHandle))
		return pg
	}
	procHandle, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = syscall.CloseHandle(syscall.Handle(jobHandle))
		return pg
	}
	r2, _, _ := procAssignProcessToJobObj.Call(jobHandle, uintptr(procHandle))
	_ = syscall.CloseHandle(procHandle)
	if r2 == 0 {
		_ = syscall.CloseHandle(syscall.Handle(jobHandle))
		return pg
	}
	pg.job = syscall.Handle(jobHandle)
	return pg
}

func (pg *processGroup) Kill() {
	if pg == nil {
		return
	}
	pg.mu.Lock()
	defer pg.mu.Unlock()
	if pg.killed {
		return
	}
	pg.killed = true
	if !pg.closed && pg.job != 0 {
		_, _, _ = procTerminateJobObject.Call(uintptr(pg.job), 1)
		return
	}
	if pg.proc != nil {
		_ = pg.proc.Kill()
	}
}

func (pg *processGroup) Close() {
	if pg == nil {
		return
	}
	pg.mu.Lock()
	if pg.closed {
		pg.mu.Unlock()
		return
	}
	pg.closed = true
	job := pg.job
	pg.job = 0
	pg.mu.Unlock()

	if job != 0 {
		_ = syscall.CloseHandle(job)
	}
}

func readProcessStartTime(proc *os.Process) uint64 {
	if proc == nil || proc.Pid <= 0 {
		return 0
	}
	h, err := syscall.OpenProcess(processQueryLimitedInfo, false, uint32(proc.Pid))
	if err != nil {
		return 0
	}
	defer syscall.CloseHandle(h)

	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return 0
	}
	return uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime)
}

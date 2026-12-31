//go:build windows

package runnerhost

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

const (
	winCreateNoWindow            uint32        = 0x08000000
	winCreateSuspended           uint32        = 0x00000004
	winJobExtendedLimitInfoClass uintptr       = 9
	winJobLimitKillOnJobClose    uint32        = 0x00002000
	winProcessTerminate          uint32        = 0x0001
	winProcessSetQuota           uint32        = 0x0100
	winProcessQueryLimitedInfo   uint32        = 0x1000
	winTH32CSSnapThread          uint32        = 0x00000004
	winThreadSuspendResume       uint32        = 0x0002
	winErrorBadLength            syscall.Errno = 24
	winErrorNoMoreFiles          syscall.Errno = 18
)

var (
	k32DLL                       = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = k32DLL.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = k32DLL.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = k32DLL.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = k32DLL.NewProc("TerminateJobObject")
	procCreateToolhelp32Snapshot = k32DLL.NewProc("CreateToolhelp32Snapshot")
	procThread32First            = k32DLL.NewProc("Thread32First")
	procThread32Next             = k32DLL.NewProc("Thread32Next")
	procOpenThread               = k32DLL.NewProc("OpenThread")
	procResumeThread             = k32DLL.NewProc("ResumeThread")
)

type winJobBasicLimitInfo struct {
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

type winIOCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type winJobExtendedLimitInfo struct {
	BasicLimitInformation winJobBasicLimitInfo
	IoInfo                winIOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

type winThreadEntry32 struct {
	Size           uint32
	Usage          uint32
	ThreadID       uint32
	OwnerProcessID uint32
	BasePri        int32
	DeltaPri       int32
	Flags          uint32
}

type windowsChild struct {
	cmd    *exec.Cmd
	mu     sync.Mutex
	job    syscall.Handle
	closed bool
}

func buildShellCommand(command string, args []string, shell bool) *exec.Cmd {
	if shell {
		return exec.Command("cmd.exe", "/d", "/c", command)
	}
	return exec.Command(command, args...)
}

func startManagedCommand(cmd *exec.Cmd) (managedChild, error) {
	job, err := createKillOnCloseJob()
	if err != nil {
		return nil, err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= winCreateNoWindow | winCreateSuspended

	if err := cmd.Start(); err != nil {
		_ = syscall.CloseHandle(job)
		return nil, err
	}
	pid := cmd.Process.Pid
	if err := assignProcessToJob(job, pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = syscall.CloseHandle(job)
		return nil, err
	}
	if err := resumeProcessThreads(uint32(pid)); err != nil {
		_, _, _ = procTerminateJobObject.Call(uintptr(job), 1)
		_ = syscall.CloseHandle(job)
		_ = cmd.Wait()
		return nil, err
	}
	return &windowsChild{cmd: cmd, job: job}, nil
}

func (c *windowsChild) PID() int {
	if c.cmd == nil || c.cmd.Process == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

func (c *windowsChild) KillTree() error {
	c.mu.Lock()
	h := c.job
	c.job = 0
	c.closed = true
	c.mu.Unlock()
	if h != 0 {
		_, _, _ = procTerminateJobObject.Call(uintptr(h), 1)
		return syscall.CloseHandle(h)
	}
	if c.cmd != nil && c.cmd.Process != nil {
		return c.cmd.Process.Kill()
	}
	return nil
}

func (c *windowsChild) Wait() error {
	return c.cmd.Wait()
}

func (c *windowsChild) Close() error {
	c.mu.Lock()
	h := c.job
	c.job = 0
	c.closed = true
	c.mu.Unlock()
	if h != 0 {
		return syscall.CloseHandle(h)
	}
	return nil
}

func createKillOnCloseJob() (syscall.Handle, error) {
	h, _, err := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return 0, fmt.Errorf("CreateJobObjectW: %w", err)
	}
	job := syscall.Handle(h)
	var info winJobExtendedLimitInfo
	info.BasicLimitInformation.LimitFlags = winJobLimitKillOnJobClose
	r, _, err := procSetInformationJobObject.Call(
		uintptr(job),
		winJobExtendedLimitInfoClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r == 0 {
		_ = syscall.CloseHandle(job)
		return 0, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	return job, nil
}

func assignProcessToJob(job syscall.Handle, pid int) error {
	hProc, err := syscall.OpenProcess(
		winProcessSetQuota|winProcessTerminate|winProcessQueryLimitedInfo,
		false,
		uint32(pid),
	)
	if err != nil {
		return fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	defer func() { _ = syscall.CloseHandle(hProc) }()
	r, _, callErr := procAssignProcessToJobObject.Call(uintptr(job), uintptr(hProc))
	if r == 0 {
		return fmt.Errorf("AssignProcessToJobObject: %w", callErr)
	}
	return nil
}

func resumeProcessThreads(pid uint32) error {
	var snap uintptr
	var err error
	for i := 0; i < 5; i++ {
		snap, _, err = procCreateToolhelp32Snapshot.Call(uintptr(winTH32CSSnapThread), 0)
		if snap != uintptr(syscall.InvalidHandle) && snap != 0 {
			break
		}
		if !errors.Is(err, winErrorBadLength) {
			break
		}
	}
	if snap == uintptr(syscall.InvalidHandle) || snap == 0 {
		return fmt.Errorf("CreateToolhelp32Snapshot: %w", err)
	}
	defer func() { _ = syscall.CloseHandle(syscall.Handle(snap)) }()

	var te winThreadEntry32
	te.Size = uint32(unsafe.Sizeof(te))
	r, _, ferr := procThread32First.Call(snap, uintptr(unsafe.Pointer(&te)))
	if r == 0 {
		return fmt.Errorf("Thread32First: %w", ferr)
	}

	resumed := 0
	for {
		if te.OwnerProcessID == pid {
			hThread, _, oerr := procOpenThread.Call(uintptr(winThreadSuspendResume), 0, uintptr(te.ThreadID))
			if hThread == 0 {
				return fmt.Errorf("OpenThread(%d): %w", te.ThreadID, oerr)
			}
			prev, _, rerr := procResumeThread.Call(hThread)
			_ = syscall.CloseHandle(syscall.Handle(hThread))
			if uint32(prev) == ^uint32(0) {
				return fmt.Errorf("ResumeThread(%d): %w", te.ThreadID, rerr)
			}
			resumed++
		}
		te.Size = uint32(unsafe.Sizeof(te))
		next, _, nerr := procThread32Next.Call(snap, uintptr(unsafe.Pointer(&te)))
		if next == 0 {
			if errors.Is(nerr, winErrorNoMoreFiles) {
				break
			}
			return fmt.Errorf("Thread32Next: %w", nerr)
		}
	}
	if resumed == 0 {
		return fmt.Errorf("no suspended thread found for pid %d", pid)
	}
	return nil
}

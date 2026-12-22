//go:build windows

package livestream

import (
	"context"
	"errors"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const winStatusStillActive uint32 = 259

var (
	psapiDLL                = windows.NewLazySystemDLL("psapi.dll")
	procGetProcessMemoryInf = psapiDLL.NewProc("GetProcessMemoryInfo")
)

type processMemoryCountersEx struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
	privateUsage               uintptr
}

func collectProcessTree(
	_ context.Context,
	pid int,
	name string,
	includeChildren bool,
	now time.Time,
) (rawProcessSample, []rawProcessSample, bool) {
	needSnap := pid <= 0 || includeChildren
	var all []rawProcessSample
	ppidMap := make(map[int][]int)
	nameByPID := make(map[int]string)

	if needSnap {
		all = snapshotWindowsProcesses()
		for _, p := range all {
			ppidMap[p.ppid] = append(ppidMap[p.ppid], p.pid)
			nameByPID[p.pid] = p.name
		}
	}

	targetPID := pid
	if targetPID <= 0 {
		resolved, ok := selectProcessByName(all, name)
		if !ok {
			return rawProcessSample{}, nil, false
		}
		targetPID = resolved
	}

	target, ok := sampleWindowsProcess(targetPID, nameByPID[targetPID], now)
	if !ok {
		return rawProcessSample{}, nil, false
	}

	if !includeChildren {
		return target, nil, true
	}

	descPIDs := collectDescendantPIDs(targetPID, ppidMap)
	children := make([]rawProcessSample, 0, len(descPIDs))
	for _, cpid := range descPIDs {
		if ch, ok := sampleWindowsProcess(cpid, nameByPID[cpid], now); ok {
			children = append(children, ch)
		}
	}
	return target, children, true
}

func snapshotWindowsProcesses() []rawProcessSample {
	var snap windows.Handle
	var err error
	for range 5 {
		snap, err = windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
		if err == nil || !errors.Is(err, windows.ERROR_BAD_LENGTH) {
			break
		}
	}
	if err != nil {
		return nil
	}
	defer func() { _ = windows.CloseHandle(snap) }()

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return nil
	}

	var out []rawProcessSample
	for {
		out = append(out, rawProcessSample{
			pid:  int(pe.ProcessID),
			ppid: int(pe.ParentProcessID),
			name: windows.UTF16ToString(pe.ExeFile[:]),
		})
		pe.Size = uint32(unsafe.Sizeof(pe))
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return out
}

func sampleWindowsProcess(pid int, fallbackName string, now time.Time) (rawProcessSample, bool) {
	if pid <= 0 {
		return rawProcessSample{}, false
	}
	h, err := windows.OpenProcess(
		windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ,
		false,
		uint32(pid),
	)
	if err != nil {
		h, err = windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			return rawProcessSample{}, false
		}
	}
	defer func() { _ = windows.CloseHandle(h) }()

	var exitCode uint32
	if err := windows.GetExitCodeProcess(h, &exitCode); err != nil || exitCode != winStatusStillActive {
		return rawProcessSample{}, false
	}

	var creation, exit, kernel, user windows.Filetime
	var cpuTime time.Duration
	var uptime float64
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err == nil {
		cpuTime = filetimeToDuration(kernel) + filetimeToDuration(user)
		if startNS := creation.Nanoseconds(); startNS > 0 {
			uptime = now.Sub(time.Unix(0, startNS)).Seconds()
			if uptime < 0 {
				uptime = 0
			}
		}
	}

	var pmc processMemoryCountersEx
	pmc.cb = uint32(unsafe.Sizeof(pmc))
	var rssMB, privMB float64
	if r, _, _ := procGetProcessMemoryInf.Call(
		uintptr(h),
		uintptr(unsafe.Pointer(&pmc)),
		uintptr(pmc.cb),
	); r != 0 {
		rssMB = float64(pmc.workingSetSize) / (1024 * 1024)
		privBytes := pmc.privateUsage
		if privBytes == 0 {
			privBytes = pmc.pagefileUsage
		}
		privMB = float64(privBytes) / (1024 * 1024)
	}

	procName := fallbackName
	if procName == "" {
		procName = queryWindowsProcessName(h)
	}
	return rawProcessSample{
		pid:           pid,
		name:          procName,
		cpuTime:       cpuTime,
		rssMB:         rssMB,
		privateMB:     privMB,
		uptimeSeconds: uptime,
	}, true
}

func queryWindowsProcessName(h windows.Handle) string {
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil || size == 0 {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:size]))
}

func filetimeToDuration(ft windows.Filetime) time.Duration {
	ticks := (uint64(ft.HighDateTime) << 32) | uint64(ft.LowDateTime)
	return time.Duration(ticks) * 100 * time.Nanosecond
}

//go:build windows

package desktop

import "syscall"

var (
	memKernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procSetProcessWorkingSetSize = memKernel32.NewProc("SetProcessWorkingSetSize")
)

func trimProcessWorkingSet() {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return
	}
	allOnes := ^uintptr(0)
	_, _, _ = procSetProcessWorkingSetSize.Call(uintptr(h), allOnes, allOnes)
}

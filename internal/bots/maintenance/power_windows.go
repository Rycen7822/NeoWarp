//go:build windows

package maintenance

import (
	"context"
	"runtime"
	"sync"
	"syscall"
)

const (
	esContinuous     uintptr = 0x80000000
	esSystemRequired uintptr = 0x00000001
)

var (
	kernel32DLL              = syscall.NewLazyDLL("kernel32.dll")
	procSetThreadExecState   = kernel32DLL.NewProc("SetThreadExecutionState")
	winHoldMu                sync.Mutex
	winHoldCount             int
	winHoldStopCh            chan struct{}
	winHoldDoneCh            chan struct{}
	winSetExecStateForTestFn func(flags uintptr) uintptr
)

// HoldIdleSleep prevents Windows idle system sleep using kernel32
// SetThreadExecutionState on a dedicated OS thread until the returned release
// callback is invoked. Zero CGO, safe for concurrent callers.
func HoldIdleSleep() func() {
	winHoldMu.Lock()
	winHoldCount++
	if winHoldCount == 1 {
		stopCh := make(chan struct{})
		doneCh := make(chan struct{})
		readyCh := make(chan struct{})
		winHoldStopCh = stopCh
		winHoldDoneCh = doneCh
		go runWinIdleHoldThread(readyCh, stopCh, doneCh)
		<-readyCh
	}
	winHoldMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			winHoldMu.Lock()
			if winHoldCount > 0 {
				winHoldCount--
			}
			var stopCh, doneCh chan struct{}
			if winHoldCount == 0 && winHoldStopCh != nil {
				stopCh = winHoldStopCh
				doneCh = winHoldDoneCh
				winHoldStopCh = nil
				winHoldDoneCh = nil
			}
			winHoldMu.Unlock()
			if stopCh != nil {
				close(stopCh)
				<-doneCh
			}
		})
	}
}

// ReadPlatformFullWake always reports full wake on Windows because Modern
// Standby freezes desktop processes rather than running dark-wake ticks.
func ReadPlatformFullWake(_ context.Context) (bool, bool, error) {
	return true, true, nil
}

func runWinIdleHoldThread(readyCh, stopCh, doneCh chan struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(doneCh)
	callSetThreadExecState(esContinuous | esSystemRequired)
	close(readyCh)
	<-stopCh
	callSetThreadExecState(esContinuous)
}

func callSetThreadExecState(flags uintptr) uintptr {
	if fn := winSetExecStateForTestFn; fn != nil {
		return fn(flags)
	}
	if err := procSetThreadExecState.Find(); err != nil {
		return 0
	}
	ret, _, _ := procSetThreadExecState.Call(flags)
	return ret
}

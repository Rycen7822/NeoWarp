//go:build windows

package procutil

import (
	"runtime"
	"testing"
	"unsafe"
)

func TestWindowsJobObjectStructLayout(t *testing.T) {
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		if got := unsafe.Sizeof(jobObjectBasicLimitInformation{}); got != 64 {
			t.Fatalf("sizeof(JOBOBJECT_BASIC_LIMIT_INFORMATION) = %d, want 64", got)
		}
		if got := unsafe.Sizeof(jobObjectExtendedLimitInformation{}); got != 144 {
			t.Fatalf("sizeof(JOBOBJECT_EXTENDED_LIMIT_INFORMATION) = %d, want 144", got)
		}
	}
}

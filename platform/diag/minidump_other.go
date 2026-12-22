//go:build !windows

package diag

import (
	"fmt"
	"runtime"
)

// NativeHandlerSupported reports whether this OS supports native FFI crash
// minidump capture via InstallNativeHandler.
func NativeHandlerSupported() bool {
	return false
}

func installNativeHandler(_ *FileReporter) (func(), error) {
	return func() {}, nil
}

func hasActiveNativeHandler() bool {
	return false
}

func writeSelfMinidump(_ string, _ Sanitizer, _ []string) (int64, error) {
	return 0, fmt.Errorf("diag: native minidump unsupported on %s", runtime.GOOS)
}

func suppressWindowsErrorDialogsForTest() {}

func raiseNativeAVForTest() {}

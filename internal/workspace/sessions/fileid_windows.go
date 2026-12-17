//go:build windows

package sessions

import (
	"fmt"
	"os"
	"syscall"
)

func fileIdentityFromHandle(f *os.File, info os.FileInfo) string {
	var data syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &data); err == nil {
		return fmt.Sprintf("%x:%x:%x", data.VolumeSerialNumber, data.FileIndexHigh, data.FileIndexLow)
	}
	return fmt.Sprintf("win:%s:%d", info.Name(), info.Size())
}

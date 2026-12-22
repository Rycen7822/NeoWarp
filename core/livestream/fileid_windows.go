//go:build windows

package livestream

import (
	"os"

	"golang.org/x/sys/windows"
)

type fileIdentity struct {
	dev   uint64
	ino   uint64
	valid bool
}

func fileIdentityFromFile(f *os.File) fileIdentity {
	if f == nil {
		return fileIdentity{}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return fileIdentity{}
	}
	return fileIdentity{
		dev:   uint64(info.VolumeSerialNumber),
		ino:   (uint64(info.FileIndexHigh) << 32) | uint64(info.FileIndexLow),
		valid: true,
	}
}

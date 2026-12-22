//go:build !windows

package livestream

import (
	"os"
	"syscall"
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
	fi, err := f.Stat()
	if err != nil {
		return fileIdentity{}
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fileIdentity{}
	}
	return fileIdentity{
		dev:   uint64(st.Dev),
		ino:   uint64(st.Ino),
		valid: true,
	}
}

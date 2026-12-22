//go:build linux || darwin || freebsd || openbsd || netbsd

package sessions

import (
	"fmt"
	"os"
	"syscall"
)

func fileIdentityFromHandle(_ *os.File, info os.FileInfo) string {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return fmt.Sprintf("%d:%d", uint64(st.Dev), uint64(st.Ino))
	}
	return fmt.Sprintf("unix:%s:%d", info.Name(), info.Size())
}

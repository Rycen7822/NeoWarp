//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd

package sessions

import (
	"fmt"
	"os"
)

func fileIdentityFromHandle(_ *os.File, info os.FileInfo) string {
	return fmt.Sprintf("other:%s:%d", info.Name(), info.Size())
}

//go:build unix || linux || darwin || freebsd || openbsd || netbsd

package store

import (
	"fmt"
	"syscall"
)

func defaultFreeDiskSpace(path string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, fmt.Errorf("statfs(%q): %w", path, err)
	}
	if stat.Bsize <= 0 {
		return 0, fmt.Errorf("statfs(%q): invalid block size %d", path, stat.Bsize)
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), nil
}

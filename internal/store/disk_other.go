//go:build !windows && !unix && !linux && !darwin && !freebsd && !openbsd && !netbsd

package store

import "errors"

func defaultFreeDiskSpace(string) (uint64, error) {
	return 0, errors.New("free disk space inspection unsupported on this platform")
}

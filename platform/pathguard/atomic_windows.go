//go:build windows

package pathguard

import (
	"errors"
	"os"
	"syscall"
	"time"
)

const (
	winErrSharingViolation syscall.Errno = 32
	winErrLockViolation    syscall.Errno = 33
)

// RenameAtomic atomically replaces dst with src, retrying transient Windows
// sharing, lock, and access-denied errors with bounded exponential backoff.
func RenameAtomic(src, dst string) error {
	backoffs := [...]time.Duration{
		time.Millisecond,
		2 * time.Millisecond,
		4 * time.Millisecond,
		8 * time.Millisecond,
		16 * time.Millisecond,
	}
	var err error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		err = os.Rename(src, dst)
		if err == nil || !isRetryableWinRenameErr(err) || attempt == len(backoffs) {
			return err
		}
		time.Sleep(backoffs[attempt])
	}
	return err
}

func isRetryableWinRenameErr(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return errno == syscall.ERROR_ACCESS_DENIED ||
		errno == winErrSharingViolation ||
		errno == winErrLockViolation
}

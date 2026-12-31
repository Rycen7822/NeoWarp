//go:build windows

package safeoutputs

import (
	"fmt"
	"os"
	"syscall"
)

const winFileAttributeReparsePoint uint32 = 0x0400

func isReparseOrSymlink(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true, nil
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return true, err
	}
	attrs, err := syscall.GetFileAttributes(p)
	if err != nil {
		return false, err
	}
	return attrs&winFileAttributeReparsePoint != 0, nil
}

func openRegularNoFollow(path string) (*os.File, error) {
	reparse, err := isReparseOrSymlink(path)
	if err != nil {
		return nil, err
	}
	if reparse {
		return nil, fmt.Errorf("%w: reparse point or symlink %q", ErrSymlinkEscape, path)
	}
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: non-regular file %q", ErrSymlinkEscape, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		_ = f.Close()
		return nil, fmt.Errorf("%w: snapshot replaced concurrently %q", ErrSymlinkEscape, path)
	}
	return f, nil
}

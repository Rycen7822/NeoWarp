//go:build !unix && !windows

package safeoutputs

import (
	"fmt"
	"os"
)

func isReparseOrSymlink(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	return info.Mode()&os.ModeSymlink != 0, nil
}

func openRegularNoFollow(path string) (*os.File, error) {
	reparse, err := isReparseOrSymlink(path)
	if err != nil {
		return nil, err
	}
	if reparse {
		return nil, fmt.Errorf("%w: symlink %q", ErrSymlinkEscape, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%w: non-regular file %q", ErrSymlinkEscape, path)
	}
	return f, nil
}

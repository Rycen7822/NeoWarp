//go:build darwin

package store

import (
	"fmt"
	"strings"
	"syscall"
)

const darwinMntLocal = 0x00001000

func checkPlatformFS(existingPath string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(existingPath, &st); err != nil {
		return fmt.Errorf("%w: statfs %q: %v", ErrNetworkFilesystem, existingPath, err)
	}
	fsType := strings.ToLower(darwinFSTypeName(st.Fstypename[:]))
	for _, bad := range []string{"nfs", "smb", "cifs", "afp", "webdav", "fuse", "sshfs", "9p", "efs", "autofs"} {
		if strings.Contains(fsType, bad) {
			return fmt.Errorf("%w: %s on %q", ErrNetworkFilesystem, fsType, existingPath)
		}
	}
	if st.Flags&darwinMntLocal == 0 {
		return fmt.Errorf("%w: non-local mount %q (%s)", ErrNetworkFilesystem, existingPath, fsType)
	}
	return nil
}

func darwinFSTypeName(raw []int8) string {
	buf := make([]byte, 0, len(raw))
	for _, c := range raw {
		if c == 0 {
			break
		}
		buf = append(buf, byte(c))
	}
	return string(buf)
}

func platformFreeDiskBytes(existingDir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(existingDir, &st); err != nil {
		return 0, fmt.Errorf("statfs %q: %w", existingDir, err)
	}
	if st.Bsize <= 0 {
		return 0, fmt.Errorf("invalid statfs block size %d", st.Bsize)
	}
	return st.Bavail * uint64(st.Bsize), nil
}

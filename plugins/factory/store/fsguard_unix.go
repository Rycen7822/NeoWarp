//go:build linux

package store

import (
	"fmt"
	"syscall"
)

var rejectedLinuxFSMagic = map[int64]string{
	0x6969:     "nfs",
	0x517B:     "smb",
	0xFE534D42: "smb2",
	0xFF534D42: "cifs",
	0x65735546: "fuse",
	0x65735543: "fusectl",
	0x01021997: "9p",
	0x00C36400: "ceph",
	0x5346414F: "afs",
	0x6B414653: "afs",
	0x73757245: "coda",
	0x564C:     "ncp",
	0x7461636F: "ocfs2",
}

func checkPlatformFS(existingPath string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(existingPath, &st); err != nil {
		return fmt.Errorf("%w: statfs %q: %v", ErrNetworkFilesystem, existingPath, err)
	}
	if name, bad := rejectedLinuxFSMagic[int64(st.Type)]; bad {
		return fmt.Errorf("%w: %s (magic=0x%x) on %q", ErrNetworkFilesystem, name, uint64(st.Type), existingPath)
	}
	return nil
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
